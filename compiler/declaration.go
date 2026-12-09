package compiler

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/composite"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
)

// Declarations by type. The parser accepts every declaration form; the compiler checks the type expressions
// (lowerDeclarations) and compiles the untyped ones — `any x`, `any x = e`, `any ?x`, `for any i = 0; …`,
// `for any k, any v in xs`, `any a, any ?b, any ...rest = v` — as the forms they are spelled as without a type:
// `x := e`, `a, ?b, ...rest := v`. A typed variable (`int x = e`, `int ?x`, `int q, any r = v`, `for int i = 0; …`,
// `for i, string s in xs`) keeps its declared targets — a target with a type stays an expression.UnpackTarget, a
// for-in name its ForInDecl — and the statement becomes the ':=' it stands for (statement.Assign.Declared); its
// symbol carries the type set, and every store into it is checked (emitTypeCheck). A parameter list keeps its
// declarations: an untyped or `any` parameter, optional (`?a`) or with a default (`a = 1`), is compiled as written
// (compileFunctionExpr), and the template quotes it. So does a result declaration of `any` results — `func(a) any
// { }`, `func(a) any r = a { }`, `func(a) any, any { }`, `func(a) any q, any ?r { }` — with `return a, b` and
// `return xs...` against it (compileReturnStmt). A typed parameter or result is refused with
// typeDeclNotImplemented.

// typeDeclNotImplemented is the compile error of a declaration form the compiler does not support yet: a parameter
// or a result of a type other than `any`.
const typeDeclNotImplemented = "type declarations are not implemented yet"

// The refusals of a return against the function's result declaration, and of a body that cannot answer its results.
const (
	oneResultMsg         = "the function declares one result: return takes one value, got %d"
	oneResultSpreadMsg   = "the function declares one result: return takes one value, not a spread"
	resultCountMsg       = "the function declares %d results: return takes %d values or one spread xs..., got %d"
	bareUnnamedReturnMsg = "the function declares %d unnamed results: return takes %d values, a bare return answers none"
	noResultsAtEndMsg    = "the function declares %d unnamed results: an empty body answers none"
)

// The refusals of a type expression, for good.
const (
	unknownTypeMsg   = "unknown type '%s'"
	anyMixMsg        = "'any' takes no other type: it accepts every value"
	undefinedListMsg = "'undefined' is never listed among types: '?' on the name lets the slot have no value"
	undefinedSlotMsg = "'undefined' is no type of a %s: it declares a function that returns no value, " +
		"func(a) undefined { … }"
	undefinedResultMsg = "'undefined' is a whole result declaration, func(a) undefined { … }: no name, no other result"
	anyValueMsg        = "'any' is a type name: it declares a slot (any x = …) and converts nothing"
)

// typeSlot is where a type expression is written.
type typeSlot int

const (
	slotVariable typeSlot = iota
	slotParameter
	slotResult      // a result of a result declaration
	slotWholeResult // the one unnamed result of a function: `undefined` may stand there alone
)

func (s typeSlot) String() string {
	if s == slotParameter {
		return "parameter"
	}
	return "variable"
}

// lowerDeclarations checks every declaration of node and rewrites the untyped ones as the forms the rest of the
// compiler knows (see the comment above). It answers the first error in source order. A node it has lowered holds
// no declaration any more, so a second run finds nothing to do.
func (c *Compiler) lowerDeclarations(node ast.Node) error {
	var first error
	var firstPos core.Pos
	report := func(err error) {
		var ce *CompilerError
		if !errors.As(err, &ce) {
			return
		}
		if pos := ce.Node.Pos(); first == nil || pos < firstPos {
			first, firstPos = err, pos
		}
	}
	stmtFn := func(s ast.Statement) (ast.Statement, bool) {
		switch n := s.(type) {
		case *statement.Assign:
			if n.IsDeclaration() && !n.Declared {
				report(c.lowerDeclStmt(n))
			}
		case *statement.ForIn:
			report(c.lowerForIn(n))
		}
		return s, false
	}
	if c.lowered == nil {
		c.lowered = make(map[*expression.Function]bool)
	}
	exprFn := func(e ast.Expression) (ast.Expression, bool) {
		if f, ok := e.(*expression.Function); ok {
			report(c.lowerFunctionType(f.Type))
			if !c.lowered[f] {
				// the body as written: the first lowering sees the AST before the optimizer folds it
				c.lowered[f] = true
				report(c.checkEmptyBody(f))
			}
		}
		return e, false
	}
	walkFile(node, stmtFn, exprFn)
	return first
}

// checkEmptyBody refuses the empty body, as written, of a function declaring several unnamed results: its end is
// certainly reached and answers none of them.
func (c *Compiler) checkEmptyBody(f *expression.Function) error {
	k := len(f.Type.Results)
	if k > 1 && f.Type.Results[0].Name == nil && len(f.Body.Stmts) == 0 {
		return c.errorf(f.Body, noResultsAtEndMsg, k)
	}
	return nil
}

// checkTypeExpr refuses for good what a type expression may never say in slot s: an unknown name, `any` with
// another type, `undefined` listed with others or written where it is no whole result declaration. name is the
// declared name, "" for an unnamed result.
func (c *Compiler) checkTypeExpr(te *ast.TypeExpr, s typeSlot, name string) error {
	for _, n := range te.Names {
		switch n.Name {
		case "any":
			if len(te.Names) > 1 {
				return c.errorHint(te, anyHint(name), "%s", anyMixMsg)
			}
		case "undefined":
			if len(te.Names) > 1 {
				return c.errorHint(te, undefinedListHint(te, name), "%s", undefinedListMsg)
			}
			switch s {
			case slotWholeResult:
			case slotResult:
				return c.errorHint(te, anyHint(name), "%s", undefinedResultMsg)
			default:
				return c.errorHint(te, anyHint(name), undefinedSlotMsg, s)
			}
		default:
			if _, ok := core.LookupTypeName(n.Name); !ok {
				return c.errorHint(typeNameNode{n}, unknownTypeHint(n.Name), unknownTypeMsg, n.Name)
			}
		}
	}
	return nil
}

// typeNameNode is one name of a type expression as an error's node.
type typeNameNode struct{ n ast.TypeName }

func (t typeNameNode) Pos() core.Pos  { return t.n.NamePos }
func (t typeNameNode) End() core.Pos  { return t.n.NameEnd }
func (t typeNameNode) String() string { return t.n.Name }

// anyHint writes the declaration of name with `any` (`write any x`), `write any` for an unnamed result.
func anyHint(name string) string {
	if name == "" {
		return "write any"
	}
	return hint.Fit("write any " + name)
}

// undefinedListHint writes the other types of te with '?' on the name: `int | undefined x` → `write int ?x`.
func undefinedListHint(te *ast.TypeExpr, name string) string {
	var others []string
	for _, n := range te.Names {
		if n.Name != "undefined" && n.Name != "any" {
			others = append(others, n.Name)
		}
	}
	if len(others) == 0 {
		return ""
	}
	if name == "" {
		return hint.Fit("a result that may have no value is named: " + strings.Join(others, " | ") + " ?r")
	}
	return hint.Fit("write " + strings.Join(others, " | ") + " ?" + name)
}

// unknownTypeHint is the hint of an unknown type name: a word of another language's statement (`let x = 1`,
// `throw x`) gets its row of table C; otherwise did-you-mean over the registered type names and `any`.
func unknownTypeHint(name string) string {
	if pos, h := hint.Word(name); pos == hint.WordAtStatement || pos == hint.WordAtFunction {
		return h
	}
	return hint.DidYouMean(name, append(core.TypeNames(), "any"))
}

// notImplemented is the temporary refusal of a declaration form the compiler does not support yet, at node.
func (c *Compiler) notImplemented(node ast.Node) error {
	return c.errorf(node, "%s", typeDeclNotImplemented)
}

// lowerDeclStmt checks a declaring statement (`any x = e`, `int q, any r = v`, `any ?x`) and rewrites it as the
// ':=' it stands for: an `any` target as the untyped target it is spelled as without its type, a typed one kept
// (its type set is the variable's: declType).
func (c *Compiler) lowerDeclStmt(n *statement.Assign) error {
	for _, x := range n.LHS {
		t, ok := x.(*expression.UnpackTarget)
		if !ok || t.Type == nil {
			continue
		}
		if err := c.checkTypeExpr(t.Type, slotVariable, t.Name.Name); err != nil {
			return err
		}
	}

	single, bare := len(n.LHS) == 1, len(n.RHS) == 0
	if bare {
		// a typed name always holds a value of its type: declared bare, it may only be one that may have none
		for _, x := range n.LHS {
			if t, ok := x.(*expression.UnpackTarget); ok && t.Type != nil && !t.Type.IsAny() && !t.Soft {
				return c.errorHint(t, bareTypedHint(n.LHS, t), bareTypedMsg, t.String())
			}
		}
	}

	for i, x := range n.LHS {
		t, ok := x.(*expression.UnpackTarget)
		if !ok || t.Type == nil || !t.Type.IsAny() {
			continue // an undeclared target ('_'), or a typed one: kept
		}
		switch {
		case (single || bare) && !t.IsRest():
			n.LHS[i] = t.Name // `any ?x = e`: one name, '?' changes nothing on an `any` variable
		case !t.Soft && !t.IsRest():
			n.LHS[i] = t.Name
		default:
			n.LHS[i] = &expression.UnpackTarget{From: t.Name.Pos(), Ellipsis: t.Ellipsis, Soft: t.Soft, Name: t.Name}
			if t.IsRest() {
				n.LHS[i].(*expression.UnpackTarget).From = t.Ellipsis
			}
		}
	}
	if bare {
		// a bare declaration (one name or a list, `any a, any ?b`): each variable holds undefined, each time the
		// statement runs
		for _, x := range n.LHS {
			n.RHS = append(n.RHS, &scalar.Undefined{TokenPos: x.Pos()})
		}
		n.TokenPos = n.LHS[0].Pos()
	}
	n.Token = tokens.Define
	n.Declared = true
	return nil
}

// The refusal of a bare typed declaration (`int x`): a typed variable is declared with a value.
const bareTypedMsg = "'%s' declares no value: a typed variable always holds a value of its type"

// bareTypedHint writes the bare declaration list (`int x`, `int a, any b`) with a value, or with '?' on the name of
// t, its typed target without one.
func bareTypedHint(list []ast.Expression, t *expression.UnpackTarget) string {
	parts := make([]string, len(list))
	for i, x := range list {
		parts[i] = x.String()
	}
	return hint.Fit("give it a value, " + strings.Join(parts, ", ") + " = …, or write " + t.Type.String() + " ?" +
		t.Name.Name + " if it may have none")
}

// declType answers the type set a lowered declaration target declares — a typed expression.UnpackTarget — and nil
// for any other target: a name, `_`, an `any` one (lowered to its untyped form).
func declType(e ast.Expression) (*core.TypeSet, error) {
	t, ok := e.(*expression.UnpackTarget)
	if !ok || t.Type == nil || t.Type.IsAny() {
		return nil, nil
	}
	return typeSetOf(t.Type, t.Soft)
}

// typeSetOf answers the type set of a checked type expression (checkTypeExpr), soft for a '?' name.
func typeSetOf(te *ast.TypeExpr, soft bool) (*core.TypeSet, error) {
	names := make([]string, len(te.Names))
	for i, n := range te.Names {
		names[i] = n.Name
	}
	ts, err := core.NewTypeSet(soft, names...)
	if err != nil {
		return nil, err
	}
	return &ts, nil
}

// lowerForIn checks the declared names of a for-in and drops their `any` and their '?' (`for i, ?v in xs`); a typed
// name keeps its declaration (compileForInStmt checks each step's store).
func (c *Compiler) lowerForIn(n *statement.ForIn) error {
	decls := []struct {
		d    **statement.ForInDecl
		name ast.Identifier
	}{{&n.KeyDecl, n.Key}, {&n.ValueDecl, n.Value}}
	for _, e := range decls {
		if *e.d == nil || (*e.d).Type == nil {
			continue // `?v`: an undeclared name, '?' changes nothing
		}
		if err := c.checkTypeExpr((*e.d).Type, slotVariable, e.name.String()); err != nil {
			return err
		}
	}
	for _, e := range decls {
		if *e.d != nil && ((*e.d).Type == nil || (*e.d).Type.IsAny()) {
			*e.d = nil
		}
	}
	return nil
}

// lowerFunctionType checks a function's parameter and result declarations. The parameters keep theirs: an `any`
// parameter is compiled as an untyped one, and the template quotes the list as written.
func (c *Compiler) lowerFunctionType(ft *expression.FunctionType) error {
	// the refusals for good first, over the parameters and the results: `func(int a) r { }` is "unknown type 'r'"
	params := ft.Params
	for i, id := range params.List {
		d := params.Param(i)
		if d.Type != nil {
			if err := c.checkTypeExpr(d.Type, slotParameter, id.Name); err != nil {
				return err
			}
		}
	}

	whole := len(ft.Results) == 1 && ft.Results[0].Name == nil
	for _, r := range ft.Results {
		s, name := slotResult, ""
		if whole {
			s = slotWholeResult
		}
		if r.Name != nil {
			name = r.Name.Name
		}
		if whole && len(r.Type.Names) == 1 {
			// `func(a) r { }`: an identifier after ')' is a type; a named result is written `any r`
			if n := r.Type.Names[0].Name; n != "any" && n != "undefined" && !strings.Contains(n, ".") {
				if _, ok := core.LookupTypeName(n); !ok {
					return c.errorHint(typeNameNode{r.Type.Names[0]}, namedResultHint(ft, n), unknownTypeMsg, n)
				}
			}
		}
		if err := c.checkTypeExpr(r.Type, s, name); err != nil {
			return err
		}
	}

	for i := range params.List {
		if d := params.Param(i); d.Type != nil && !d.Type.IsAny() {
			return c.notImplemented(d.Type)
		}
	}

	for _, r := range ft.Results {
		if !r.Type.IsAny() {
			return c.notImplemented(r.Type)
		}
	}
	return nil
}

// namedResultHint is the hint of an unknown type written as a function's one unnamed result (`func(a) r { }`): a
// close type name when there is one (`func(a) Int { }`: did you mean int?), else the named result declared with a
// type, `func(a) any r { … }`; none for `_`, which names no result.
func namedResultHint(ft *expression.FunctionType, name string) string {
	if name == "_" {
		return ""
	}
	if h := unknownTypeHint(name); h != "" {
		return h
	}
	if h := hint.Fit(fmt.Sprintf("write func%s any %s { … }", ft.Params.String(), name)); h != "" {
		return h
	}
	return hint.Fit("write any " + name + " to name the result")
}

// declarationLeft reports a declaration the lowering left in place — a node the compiler cannot compile; it is
// refused with typeDeclNotImplemented (a defect: lowerDeclarations runs before compilation).
func declarationLeft(node ast.Node) bool {
	switch n := node.(type) {
	case *statement.Assign:
		return n.IsDeclaration() && !n.Declared
	case *expression.Function:
		for _, d := range n.Type.Params.Params {
			if d.Type != nil && !d.Type.IsAny() {
				return true
			}
		}
		for _, r := range n.Type.Results {
			if !r.Type.IsAny() {
				return true
			}
		}
	}
	return false
}

// declaredListType answers the type a declared destructuring list's count hint writes its targets with: the type
// expression every target but a rest declares, when they all declare the same one (`int a, int ?b`: int); `any`
// otherwise — and for the rest the hint always writes `any`, since the extra parts' type is unknown.
func declaredListType(lhs []ast.Expression) string {
	typ := ""
	for _, x := range lhs {
		t, ok := x.(*expression.UnpackTarget)
		if ok && t.IsRest() {
			continue
		}
		if !ok || t.Type == nil || t.Type.IsAny() {
			return "any"
		}
		if s := t.Type.String(); typ == "" {
			typ = s
		} else if s != typ {
			return "any"
		}
	}
	if typ == "" {
		return "any"
	}
	return typ
}

// forInType answers the type set a for-in name declares (`for i, string s in xs`), nil for an untyped name.
func forInType(d *statement.ForInDecl) (*core.TypeSet, error) {
	if d == nil || d.Type == nil || d.Type.IsAny() {
		return nil, nil
	}
	return typeSetOf(d.Type, d.Soft)
}

// targetName answers the name node of a destructuring target, for its store's position.
func targetName(e ast.Expression) ast.Node {
	if t, ok := e.(*expression.UnpackTarget); ok {
		return t.Name
	}
	return e
}

// emitTypeCheck emits the check of a store into sym — the CheckType of the value depth slots below the top, against
// sym's declared type (elements: a typed rest, each element of its array) — positioned at node. An undeclared
// variable has no type and gets nothing: its stores cost what they always did.
func (c *Compiler) emitTypeCheck(node ast.Node, sym *Symbol, depth int, elements bool) error {
	if sym == nil || sym.Type == nil {
		return nil
	}
	if depth > maxCount {
		return c.errorf(node, "too many names in assignment: more than %d", maxCount+1)
	}
	i := c.sb.AddTypeCheck(core.TypeCheck{Set: *sym.Type, Site: core.StoreSite{Form: core.StoreVariable, Name: sym.Name}})
	_, err := c.emit(node, NewCheckType(depth, i, elements))
	return err
}

// staticStore is what the compiler knows of storing the value of e into a variable named name declared ts, at node
// (D-31): it refuses the store when the store certainly fails — a literal or a constant expression of a refused type
// or out of range (`byte b = 300`), a literal array, record or function into a slot refusing that type, a variable
// whose declared type the slot refuses (`string s = "a"; int n = s`) — with the message the run-time check would
// raise (a source that may be undefined names it: `got int | undefined`); and it reports exact when the value
// certainly stores as is, so the check may be omitted. It refuses a store that would certainly fail if it ran,
// wherever it is written — in a branch or a function that never runs too, as the literal count checks do — and never
// one that could succeed. The refusal is reported only by a compile of the AST as written (checksLiterals), so it is
// the same at every optimization level; the optimized compile still omits a check only where the value is exact.
func (c *Compiler) staticStore(ts core.TypeSet, name string, e ast.Expression, node ast.Node) (exact bool, err error) {
	site := core.StoreSite{Form: core.StoreVariable, Name: name}
	if v, ok := c.constantValue(e); ok {
		stored, serr := ts.Store(v, site)
		if serr != nil {
			if c.checksLiterals() {
				return false, c.storeError(node, serr)
			}
			return false, nil
		}
		return stored.Type == v.Type && stored.Data == v.Data && stored.Ptr == v.Ptr, nil
	}
	src, soft, srcName, ok := c.staticTypes(e)
	if !ok {
		return false, nil
	}
	ids := src.IDs()
	refused, isExact := true, true
	for _, t := range ids {
		if ts.AcceptsType(t) {
			refused = false
		}
		if !ts.Any && !slices.ContainsFunc(ts.Members, func(m core.TypeMember) bool { return m.Has(t) }) {
			isExact = false
		}
	}
	if soft && !ts.Soft && !ts.Any {
		isExact = false
	}
	if soft && (ts.Soft || ts.Any) {
		refused = false
	}
	if refused && len(ids) > 0 {
		if c.checksLiterals() {
			if soft {
				srcName += " | undefined" // a '?' source: either may be what it holds
			}
			return false, c.errorf(node, "%s", errs.NewInvalidTypeError(name, "", ts.String(), srcName).Message)
		}
		return false, nil
	}
	return isExact && len(ids) > 0, nil
}

// exactStore reports whether the value of e certainly stores into ts as is (staticStore's exact), refusing nothing:
// for a store that may not happen (`x ?= e`).
func (c *Compiler) exactStore(ts core.TypeSet, e ast.Expression) bool {
	if v, ok := c.constantValue(e); ok {
		stored, err := ts.Store(v, core.StoreSite{Form: core.StoreVariable})
		return err == nil && stored.Type == v.Type && stored.Data == v.Data && stored.Ptr == v.Ptr
	}
	src, soft, _, ok := c.staticTypes(e)
	if !ok || src == (core.TypeIDSet{}) || ts.Any {
		return ok && ts.Any
	}
	if soft && !ts.Soft {
		return false
	}
	for _, t := range src.IDs() {
		if !slices.ContainsFunc(ts.Members, func(m core.TypeMember) bool { return m.Has(t) }) {
			return false
		}
	}
	return true
}

// storeError is the compile error of a store the compiler proved refused: the run-time refusal's message and hint.
func (c *Compiler) storeError(node ast.Node, err error) error {
	if e, ok := err.(*errs.Error); ok {
		h := ""
		if e.Hint != nil {
			h = e.Hint()
		}
		return c.errorHint(node, h, "%s", e.Message)
	}
	return c.errorf(node, "%s", err.Error())
}

// constantValue answers the value of e when the compiler knows it: a scalar literal, or an expression of scalar
// literals and operators (isFoldableArithmeticExpr), evaluated as the folding passes evaluate it.
func (c *Compiler) constantValue(e ast.Expression) (core.Value, bool) {
	for {
		p, ok := e.(*expression.Parenthesis)
		if !ok {
			break
		}
		e = p.Expr
	}
	if v, ok := e.LiteralToValue(); ok && e.IsScalarLiteral() {
		return v, true
	}
	if !isFoldableArithmeticExpr(e) {
		return core.Undefined, false
	}
	return evalConstantExpr(e, c.file.Set())
}

// staticTypes answers the types the value of e can have when the compiler knows them without its value: a literal
// array, record or function; a typed variable's declared members (soft: it may be undefined) — and their names in
// declared order, as a refusal's "got" writes them. A `module` member is no set of ids the compiler knows: such a
// variable answers nothing.
func (c *Compiler) staticTypes(e ast.Expression) (ids core.TypeIDSet, soft bool, name string, ok bool) {
	for {
		p, isParen := e.(*expression.Parenthesis)
		if !isParen {
			break
		}
		e = p.Expr
	}
	switch n := e.(type) {
	case *composite.Array:
		return core.TypeIDsOf(value.Array), false, core.StaticTypeName(value.Array), true
	case *composite.Record:
		return core.TypeIDsOf(value.Record), false, core.StaticTypeName(value.Record), true
	case *expression.Function:
		return core.TypeIDsOf(value.CompiledFunction), false, core.StaticTypeName(value.CompiledFunction), true
	case *expression.Identifier:
		sym, _, found := c.symbolTable.Resolve(n.Name, false)
		if !found || sym.Type == nil || sym.Type.Any {
			return ids, false, "", false
		}
		for _, m := range sym.Type.Members {
			if m.Module {
				return ids, false, "", false
			}
			for _, t := range m.IDs.IDs() {
				ids.Add(t)
			}
		}
		return ids, sym.Type.Soft, sym.Type.String(), true
	}
	return ids, false, "", false
}

// compileConvertedConstant compiles e — the value of a store into a variable declared ts — as the constant the
// variable holds, when e is a constant (constantValue) that ts accepts converted: the conversion is done here, by
// TypeSet.Store (the one conversion rule), as the folding passes compute `1 + 2`, and the converted constant is what
// is pushed, needing no check (`float f = 3` pushes 3.0). It is compile-time knowledge of a constant, so it is done
// at every optimization level. It answers false — compiling nothing — for a constant stored as is (the check is
// omitted anyway), one refused (staticStore reports it, or the run-time check raises), and a conversion whose result
// is no static literal: a mutable value (text into `bytes` / `runes`) must never be one shared constant, so those
// keep the run-time check, which builds a new value per evaluation.
func (c *Compiler) compileConvertedConstant(ts core.TypeSet, e ast.Expression) (bool, error) {
	v, ok := c.constantValue(e)
	if !ok {
		return false, nil
	}
	stored, err := ts.Store(v, core.StoreSite{Form: core.StoreVariable})
	if err != nil || (stored.Type == v.Type && stored.Data == v.Data && stored.Ptr == v.Ptr) {
		return false, nil
	}
	if stored.Type == value.Bytes || stored.Type == value.Runes {
		return false, nil // a mutable type: no shared static value
	}
	lit, ok := safeValueToLiteral(stored, e.Pos())
	if !ok {
		return false, nil
	}
	return true, c.CompileNode(lit)
}
