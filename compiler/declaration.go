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
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/vm"
)

// Declarations by type. The parser accepts every declaration form; the compiler checks the type expressions
// (lowerDeclarations) and compiles the untyped ones — `any x`, `any x = e`, `any ?x`, `for any i = 0; …`,
// `for any k, any v in xs`, `any a, any ?b, any ...rest = v` — as the forms they are spelled as without a type:
// `x := e`, `a, ?b, ...rest := v`. A typed variable (`int x = e`, `int ?x`, `int q, any r = v`, `for int i = 0; …`,
// `for i, string s in xs`) keeps its declared targets — a target with a type stays an expression.UnpackTarget, a
// for-in name its ForInDecl — and the statement becomes the ':=' it stands for (statement.Assign.Declared); its
// symbol carries the type set, and every store into it is checked (emitTypeCheck). A parameter list keeps its
// declarations: an untyped or `any` parameter, optional (`?a`) or with a default (`a = 1`), is compiled as written
// (compileFunctionExpr), and the template quotes it; a typed one (`int a`, `int ?a = 1`, `int ...xs`) also gets a
// type set — its symbol's, so a store in the body is checked, and the argument check the VM runs at the call
// (FunctionProto.ParamChecks). So does a result declaration — `func(a) any { }`, `func(a) int { }`, `func(a) int r =
// a { }`, `func(a) any, int { }`, `func(a) any q, int ?r { }`, `func(a) undefined { }` — with `return e`, `return a,
// b` and `return xs...` against it (compileReturnStmt), each value checked against its result's type.

// The refusals of a return against the function's result declaration, and of a body that cannot answer its results.
const (
	oneResultMsg         = "the function declares one result: return takes one value, got %d"
	oneResultSpreadMsg   = "the function declares one result: return takes one value, not a spread"
	resultCountMsg       = "the function declares %d results: return takes %d values or one spread xs..., got %d"
	bareUnnamedReturnMsg = "the function declares %d unnamed results: return takes %d values, a bare return answers none"
	noResultsAtEndMsg    = "the function declares %d unnamed results: an empty body answers none"
	bareTypedReturnMsg   = "the function declares a result of type %s: return takes one value, a bare return answers none"
	typedAtEndMsg        = "the function declares a result of type %s: an empty body answers none"
	noValueReturnMsg     = "the function declares no return value (undefined): return takes no value, got %d"
	noValueSpreadMsg     = "the function declares no return value (undefined): return takes no value, not a spread"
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
	enumBareMsg        = "an enum lists its elements in braces: type %s = enum { … }"
	enumKindMsg        = "'enum' is no type a script writes: an enum is declared type name = enum { … }, and its name is the type"
	moduleKindMsg      = "'module' is the type of no value: a module is a namespace, declared m := import(\"…\")"
	moduleDeclFormMsg  = "module %s = import(\"…\") declares one module name, from the import alone"
)

// enumUndefinedTypeMsg refuses `undefined` in an enum's value type.
const enumUndefinedTypeMsg = "'undefined' is no value type of an enum: an element of an untyped enum declared " +
	"without a value has the value undefined"

// typeSlot is where a type expression is written.
type typeSlot int

const (
	slotVariable typeSlot = iota
	slotParameter
	slotResult      // a result of a result declaration
	slotWholeResult // the one unnamed result of a function: `undefined` may stand there alone
	slotAlias       // what a type alias stands for (`type number = int | float`)
	slotTest        // the type of a type test (`x is int | undefined`): `undefined` is a type there
	slotEnumValue   // an enum's value type (`type http = enum int { … }`)
)

func (s typeSlot) String() string {
	switch s {
	case slotParameter:
		return "parameter"
	case slotAlias:
		return "type alias"
	case slotTest:
		return "type test"
	case slotEnumValue:
		return "enum value type"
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
	report(c.resolveAliases(node))
	walkFile(node, stmtFn, exprFn)
	return first
}

// checkTypeExpr refuses for good what a type expression may never say in slot s: a type written twice, an unknown
// name, `any` with another type, `undefined` listed with others or written where it is no whole result declaration.
// name is the declared name (the alias's in slotAlias), "" for an unnamed result.
func (c *Compiler) checkTypeExpr(te *ast.TypeExpr, s typeSlot, name string) error {
	if node, h, msg := typeExprRefusal(te, s, name); msg != "" {
		kind := errs.KindInvalidTypeExpression
		if n, ok := node.(typeNameNode); ok && msg == fmt.Sprintf(unknownTypeMsg, n.n.Name) {
			kind = errs.KindUnknownType
			h = unknownTypeHint(n.n.Name, c.aliases.names(n.n.NamePos)...) // the aliases visible there are candidates too
		}
		return c.errorHint(kind, node, h, "%s", msg)
	}
	return nil
}

// typeExprRefusal answers checkTypeExpr's refusal of te in slot s — the node it is about, its hint and its message
// — or an empty message for none. A type written twice is a repeat of a name as written in te (`int | int`, `n | n`);
// an alias's types repeating a type written beside it count once (`n | int` with `type n = int | float`).
func typeExprRefusal(te *ast.TypeExpr, s typeSlot, name string) (node ast.Node, h, msg string) {
	written := te.WrittenNames()
	for i, n := range written {
		if slices.ContainsFunc(written[:i], func(m ast.TypeName) bool { return m.Name == n.Name }) {
			return typeNameNode{n}, repeatedTypeHint(written), fmt.Sprintf(repeatedTypeMsg, n.Name)
		}
	}
	for _, n := range te.Names {
		switch n.Name {
		case "any":
			if len(te.Names) > 1 {
				if s == slotAlias || s == slotTest || s == slotEnumValue {
					return te, "", anyMixMsg
				}
				return te, anyHint(name), anyMixMsg
			}
		case "undefined":
			if s == slotTest {
				break // a test has no slot to mark: `undefined` is the type of the value undefined
			}
			if s == slotEnumValue {
				return te, "", enumUndefinedTypeMsg
			}
			if s == slotAlias {
				// an alias is no result declaration, and '?' belongs to a declared name
				if len(te.Names) > 1 {
					return te, "", undefinedListMsg
				}
				return te, "", fmt.Sprintf(undefinedSlotMsg, s)
			}
			if len(te.Names) > 1 {
				return te, undefinedListHint(te, name), undefinedListMsg
			}
			switch s {
			case slotWholeResult:
			case slotResult:
				return te, anyHint(name), undefinedResultMsg
			default:
				return te, anyHint(name), fmt.Sprintf(undefinedSlotMsg, s)
			}
		case value.ModuleName:
			// a module is a namespace, never a value: the one declaration naming the type is `module m = import("x")`
			return typeNameNode{n}, "", moduleKindMsg
		case value.EnumName:
			// the kind of every enum, which a native's declaration writes (an element's copy() answers an
			// `enum`); a script names an enum it declares
			if s == slotAlias && len(te.Names) == 1 {
				return typeNameNode{n}, "", fmt.Sprintf(enumBareMsg, name)
			}
			return typeNameNode{n}, "", enumKindMsg
		default:
			if n.Enum.IsValid() {
				continue // a script enum, resolved by the alias expansion
			}
			if _, ok := core.LookupTypeName(n.Name); !ok {
				return typeNameNode{n}, unknownTypeHint(n.Name), fmt.Sprintf(unknownTypeMsg, n.Name)
			}
		}
	}
	return nil, "", ""
}

// repeatedTypeHint writes the type expression of the names written with each name once: `int | float | int` → `write
// int | float`.
func repeatedTypeHint(written []ast.TypeName) string {
	var names []string
	for _, n := range written {
		if !slices.Contains(names, n.Name) {
			names = append(names, n.Name)
		}
	}
	return hint.Fit("write " + strings.Join(names, " | "))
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

// undefinedListHint writes the other types of te, as written, with '?' on the name: `int | undefined x` → `write
// int ?x`, `number | undefined x` → `write number ?x`.
func undefinedListHint(te *ast.TypeExpr, name string) string {
	var others []string
	for _, n := range te.WrittenNames() {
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
// `throw x`) gets its row of table C; otherwise did-you-mean over the registered type names, `any` and aliases, the
// type aliases visible where the name is written.
func unknownTypeHint(name string, aliases ...string) string {
	if pos, h := hint.Word(name); pos == hint.WordAtStatement || pos == hint.WordAtFunction {
		return h
	}
	if _, own, dotted := strings.Cut(name, "."); dotted {
		// `cal.month`: a module's enum is named by its module in type position, whatever variable holds the module
		var found []string
		for _, e := range core.RegisteredEnums() {
			if m, o, ok := strings.Cut(e.Name(), "."); ok && o == own && m+"."+o != name {
				found = append(found, e.Name())
			}
		}
		if len(found) == 1 {
			return hint.Fit("write the enum's own name: " + found[0])
		}
	}
	names := slices.DeleteFunc(core.TypeNames(), func(n string) bool { return n == value.EnumName }) // no script writes it
	return hint.DidYouMean(name, append(append(names, "any"), aliases...))
}

// lowerDeclStmt checks a declaring statement (`any x = e`, `int q, any r = v`, `any ?x`) and rewrites it as the
// ':=' it stands for: an `any` target as the untyped target it is spelled as without its type, a typed one kept
// (its type set is the variable's: declType).
func (c *Compiler) lowerDeclStmt(n *statement.Assign) error {
	if t, ok := n.LHS[0].(*expression.UnpackTarget); ok && len(n.LHS) == 1 && len(n.RHS) == 1 && t.Type != nil &&
		!t.Soft && !t.IsRest() && len(t.Type.Names) == 1 && t.Type.Names[0].Name == value.ModuleName {
		if _, isImport := unparen(n.RHS[0]).(*expression.Import); isImport {
			// `module m = import("x")`: the module name m, as `m := import("x")` declares it
			n.LHS[0], n.Token, n.Declared = t.Name, tokens.Define, true
			return nil
		}
	}
	for _, x := range n.LHS { // `module m, module n = …`, `module m = import("x") + 1`: the form declares one name
		if t, ok := x.(*expression.UnpackTarget); ok && t.Type != nil && !t.Soft && !t.IsRest() && len(t.Type.Names) == 1 &&
			t.Type.Names[0].Name == value.ModuleName && len(n.RHS) > 0 {
			if len(n.LHS) != 1 || len(n.RHS) != 1 { // several names or values: the form takes one of each
				return c.errorf(errs.KindAssignmentMismatch, x, moduleDeclFormMsg, t.Name.Name)
			}
			return c.errorf(errs.KindInvalidType, x, moduleDeclFormMsg, t.Name.Name) // the value is no import
		}
	}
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
				return c.errorHint(errs.KindMissingValue, t, bareTypedHint(n.LHS, t), bareTypedMsg, t.String())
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
func (c *Compiler) declType(e ast.Expression) (*core.TypeSet, error) {
	t, ok := e.(*expression.UnpackTarget)
	if !ok || t.Type == nil || t.Type.IsAny() {
		return nil, nil
	}
	return c.typeSetOf(t.Type, t.Soft)
}

// typeSetOf answers the type set of a checked type expression (checkTypeExpr), soft for a '?' name: a name the
// alias expansion resolved to a script enum (ast.TypeName.Enum) stands for that enum's type, by identity.
func (c *Compiler) typeSetOf(te *ast.TypeExpr, soft bool) (*core.TypeSet, error) {
	ts, err := typeSetOfEnums(te, soft, c.sb.EnumAt)
	var ue *undeclaredEnumError
	if errors.As(err, &ue) {
		return nil, c.errorf(errs.KindInternal, te, "%s", ue.Error())
	}
	return ts, err
}

// undeclaredEnumError is typeSetOfEnums' refusal of a name the alias expansion resolved to an enum the program does
// not declare: a defect of the compiler (an internal error), never of the source.
type undeclaredEnumError struct{ name string }

func (e *undeclaredEnumError) Error() string {
	return fmt.Sprintf("enum type %q is not declared", e.name)
}

// typeSetError is the compile error of a type expression whose type set typeSetOf could not build: err itself when
// it is one already (an internal error), else err's text, formatted by format, as a compile error of kind at node.
func (c *Compiler) typeSetError(kind string, node ast.Node, err error, format string, args ...any) error {
	var ce *CompilerError
	if errors.As(err, &ce) {
		return err
	}
	return c.errorf(kind, node, format, args...)
}

// typeSetOf answers the type set of a checked type expression naming no script enum (a host binding's).
func typeSetOf(te *ast.TypeExpr, soft bool) (*core.TypeSet, error) {
	return typeSetOfEnums(te, soft, nil)
}

// typeSetOfEnums is typeSetOf with the enum types of the program: enumAt answers the enum of the declaration at a
// position (nil: none is known, an internal error).
func typeSetOfEnums(te *ast.TypeExpr, soft bool, enumAt func(core.Pos) *core.Enum) (*core.TypeSet, error) {
	names := make([]string, len(te.Names))
	enums := false
	for i, n := range te.Names {
		names[i] = n.Name
		enums = enums || n.Enum.IsValid()
	}
	if !enums {
		ts, err := core.NewTypeSet(soft, names...)
		if err != nil {
			return nil, err
		}
		return &ts, nil
	}
	members := make([]core.TypeMember, len(te.Names))
	for i, n := range te.Names {
		if n.Enum.IsValid() {
			var e *core.Enum
			if enumAt != nil {
				e = enumAt(n.Enum)
			}
			if e == nil {
				return nil, &undeclaredEnumError{name: n.Name}
			}
			members[i] = core.EnumTypeMember(e)
			continue
		}
		one, err := core.NewTypeSet(false, n.Name)
		if err != nil {
			return nil, err
		}
		members[i] = one.Members[0]
	}
	ts := core.NewTypeSetOf(soft, members...)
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
			if n := r.Type.Names[0].Name; n != "any" && n != "undefined" && !strings.Contains(n, ".") && !r.Type.Names[0].Enum.IsValid() {
				if _, ok := core.LookupTypeName(n); !ok {
					h := namedResultHint(ft, n, c.aliases.names(r.Type.Names[0].NamePos))
					return c.errorHint(errs.KindUnknownType, typeNameNode{r.Type.Names[0]}, h, unknownTypeMsg, n)
				}
			}
		}
		if err := c.checkTypeExpr(r.Type, s, name); err != nil {
			return err
		}
	}
	return nil
}

// namedResultHint is the hint of an unknown type written as a function's one unnamed result (`func(a) r { }`): a
// close type name when there is one (`func(a) Int { }`: did you mean int?), else the named result declared with a
// type, `func(a) any r { … }`; none for `_`, which names no result. aliases are the type aliases visible there.
func namedResultHint(ft *expression.FunctionType, name string, aliases []string) string {
	if name == "_" {
		return ""
	}
	if h := unknownTypeHint(name, aliases...); h != "" {
		return h
	}
	if h := hint.Fit(fmt.Sprintf("write func%s any %s { … }", ft.Params.String(), name)); h != "" {
		return h
	}
	return hint.Fit("write any " + name + " to name the result")
}

// declarationLeft reports a declaring statement the lowering left in place — a node the compiler cannot compile,
// refused as an internal error (a defect: lowerDeclarations runs before compilation).
func declarationLeft(node ast.Node) bool {
	n, ok := node.(*statement.Assign)
	return ok && n.IsDeclaration() && !n.Declared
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
func (c *Compiler) forInType(d *statement.ForInDecl) (*core.TypeSet, error) {
	if d == nil || d.Type == nil || d.Type.IsAny() {
		return nil, nil
	}
	return c.typeSetOf(d.Type, d.Soft)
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
		return c.errorf(errs.KindLimitExceeded, node, "too many names in assignment: more than %d", maxCount+1)
	}
	i := c.sb.AddTypeCheck(core.TypeCheck{Set: *sym.Type, Site: symbolSite(sym)})
	_, err := c.emit(node, NewCheckType(depth, i, elements || sym.Rest)) // a typed rest: each element of an array
	return err
}

// symbolSite answers the site a refused store into sym names: the variable, or the named result of its function.
func symbolSite(sym *Symbol) core.StoreSite {
	if sym.Result != "" {
		return core.StoreSite{Form: core.StoreResult, Func: sym.Result, Name: sym.Name}
	}
	return core.StoreSite{Form: core.StoreVariable, Name: sym.Name}
}

// staticStore is what the compiler knows of storing the value of e into a slot declared ts — the store site, at node
// (D-31): it refuses the store when the store certainly fails — a literal or a constant expression of a refused type
// or out of range (`byte b = 300`), a literal array, record or function into a slot refusing that type, a variable
// whose declared type the slot refuses (`string s = "a"; int n = s`) — with the message the run-time check would
// raise (a source that may be undefined names it: `got int | undefined`); and it reports exact when the value
// certainly stores as is, so the check may be omitted. It refuses a store that would certainly fail if it ran,
// wherever it is written — in a branch or a function that never runs too, as the literal count checks do — and never
// one that could succeed. The refusal is reported only by a compile of the AST as written (checksLiterals), so it is
// the same at every optimization level; the optimized compile still omits a check only where the value is exact.
func (c *Compiler) staticStore(ts core.TypeSet, site core.StoreSite, e ast.Expression, node ast.Node) (exact bool, err error) {
	if v, ok := c.constantValue(e); ok {
		stored, serr := ts.Store(v, site)
		if serr != nil {
			if c.checksLiterals() {
				if e, isErr := serr.(*errs.Error); isErr && e.Hint == nil {
					if en, el := enumElementNamed(ts, v); en != nil {
						if text, binding, ok := c.enumElementSpelling(en, el); ok {
							h := hint.Fit("write the element " + text + binding)
							e.Hint = func() string { return h }
						}
					}
				}
				return false, c.provedError(node, serr)
			}
			return false, nil
		}
		return stored.Type == v.Type && stored.Data == v.Data && stored.Ptr == v.Ptr, nil
	}
	// a source of known enum types the slot lists none of: `rounding r = st.up`, `int n = rounding.up`
	if st, ok := c.staticType(e); ok && core.EnumStoreRefused(ts, st) {
		if c.checksLiterals() {
			return false, c.provedError(node, core.EnumStoreError(site, ts, st, receiverText(e)))
		}
		return false, nil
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
			e := core.StoreTypeError(site, ts, srcName) // the run-time refusal: invalid_type, or invalid_argument_type at a parameter
			return false, c.errorf(e.Kind, node, "%s", e.Message)
		}
		return false, nil
	}
	return isExact && len(ids) > 0, nil
}

// enumElementNamed answers the element `e.name` of the one enum the slot declared ts lists when the text constant v
// names one of its elements, "" otherwise: the spelling a refused text store means.
func enumElementNamed(ts core.TypeSet, v core.Value) (*core.Enum, string) {
	if v.Type != value.String {
		return nil, ""
	}
	text, _ := v.AsString()
	var found *core.Enum
	id := ""
	for _, m := range ts.Members {
		if en := m.Enum(); en != nil {
			if el, ok := en.LookupName(text); ok {
				if found != nil {
					return nil, "" // two enums name it: no one spelling
				}
				found, id = en, en.Identifier(int(el.Data))
			}
		}
	}
	return found, id
}

// staticRestStore is what the compiler knows of storing the value of e into the typed rest variable sym (its
// elements' type is sym.Type): a value it proves is no array — a constant, a record or function literal, a typed
// variable of no array type — is refused at node as the run-time check refuses it ("(t) a typed rest takes the
// elements of an array, got int"), and so is an array literal holding a constant element the type refuses ("(t)
// expects type int, got string"); reported only by a compile of the AST as written (checksLiterals). Any other value
// is checked at run time, element by element, never proved exact.
func (c *Compiler) staticRestStore(sym *Symbol, e ast.Expression, node ast.Node) error {
	if !c.checksLiterals() {
		return nil
	}
	name := sym.Name
	if arr, ok := e.(*composite.Array); ok {
		for _, x := range arr.Elements {
			if v, ok := c.constantValue(x); ok {
				if _, err := sym.Type.Store(v, symbolSite(sym)); err != nil {
					return c.provedError(node, err)
				}
			}
		}
		return nil
	}
	got := ""
	if v, ok := c.constantValue(e); ok {
		got = core.StaticTypeName(v.Type)
		if got == "" {
			got = v.TypeName()
		}
	} else if src, soft, srcName, ok := c.staticTypes(e); ok && !soft && !src.Has(value.Array) && src != (core.TypeIDSet{}) {
		got = srcName
	}
	if got == "" {
		return nil
	}
	re := errs.NewTypedRestError(name, got)
	return c.errorf(re.Kind, node, "%s", re.Message)
}

// provedError is the compile error of a store or a call the compiler proved refused: the run-time refusal's message
// and hint.
func (c *Compiler) provedError(node ast.Node, err error) error {
	if e, ok := err.(*errs.Error); ok {
		h := ""
		if e.Hint != nil {
			h = e.Hint()
		}
		return c.errorHint(e.Kind, node, h, "%s", e.Message)
	}
	return c.errorf(errs.KindInternal, node, "%s", err.Error())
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
	if v, ok := literalValue(e); ok && e.IsScalarLiteral() {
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
		if found && sym.Rest {
			return core.TypeIDsOf(value.Array), false, core.StaticTypeName(value.Array), true // a typed rest holds an array
		}
		if !found || sym.Type == nil || sym.Type.Any {
			return ids, false, "", false
		}
		for _, m := range sym.Type.Members {
			if m.Module || m.Enum() != nil {
				return ids, false, "", false // every module; one enum's elements, not every element of the kind
			}
			for _, t := range m.IDs.IDs() {
				ids.Add(t)
			}
		}
		return ids, sym.Type.Soft || sym.Unset, sym.Type.String(), true
	}
	return ids, false, "", false
}

// equalTypesMsg is the compile error of `==` / `!=` between operands whose declared types are never equal, and
// orderTypesMsg the one of `<` `<=` `>` `>=` between operands whose declared types have no order.
const (
	equalTypesMsg = "'%s' compares %s with %s: a value of one is never equal to a value of the other"
	orderTypesMsg = "'%s' orders %s and %s: values of these types have no order"
)

// checkComparedTypes refuses a comparison between two operands whose static types (staticType) decide it: `==` /
// `!=` when they can never hold equal values (core.TypeSet.CanEqual, the run-time equality's relation) — `int x = 1;
// x == "a"`, an element of one enum beside another enum's, a typed slot that cannot be undefined beside `undefined` —
// and `<` `<=` `>` `>=` when no value of one is ordered with a value of the other (CanOrder, the run-time order's),
// which could only raise. An operand whose type is unknown or `any` is decided at run time. Reported only by a
// compile of the AST as written (checksLiterals), so the answer is the same at every optimization level; the error
// is at the operator. The hint replaces a string literal naming an element of the enum on the other side by the
// element (`s == status.pending`), when that enum's name reaches it here; compares a calendar element by its number;
// and, for an order operator, converts the text beside a number (orderNumberHint).
func (c *Compiler) checkComparedTypes(node *expression.Binary) error {
	if !c.checksLiterals() {
		return nil
	}
	l, ok := c.staticType(node.LHS)
	if !ok {
		return nil
	}
	r, ok := c.staticType(node.RHS)
	if !ok {
		return nil
	}
	msg, order := equalTypesMsg, node.Token != tokens.Equal && node.Token != tokens.NotEqual
	if order {
		if l.CanOrder(r) {
			return nil
		}
		msg = orderTypesMsg
	} else if l.CanEqual(r) {
		return nil
	}
	ln, rn := core.EqualTypeNames(l, r)
	h := ""
	if en, el := c.enumElementFor(node.RHS, l); en != nil {
		if text, binding, ok := c.enumElementSpelling(en, el); ok {
			h = hint.Fit(fmt.Sprintf("compare with the element: %s %s %s", operandText(node.LHS), node.Token.String(), text) + binding)
		}
	} else if en, el := c.enumElementFor(node.LHS, r); en != nil {
		if text, binding, ok := c.enumElementSpelling(en, el); ok {
			h = hint.Fit(fmt.Sprintf("compare with the element: %s %s %s", text, node.Token.String(), operandText(node.RHS)) + binding)
		}
	} else {
		h = c.calendarNumberHint(node, l, r)
		if h == "" && order {
			h = c.orderNumberHint(node, l, r)
		}
	}
	return c.errorHint(errs.KindImpossibleComparison, operatorNode{node}, h, msg, node.Token.String(), ln, rn)
}

// orderNumberHint writes the conversion of the text in an order comparison of a number (int, float, decimal) with a
// string or runes: `compare the numbers: x < int(s)`. "" when either side may be another type or undefined, when the
// text is a constant the conversion refuses, and when the conversion's name is not the builtin's here.
func (c *Compiler) orderNumberHint(node *expression.Binary, l, r core.TypeSet) string {
	convert := func(number, text core.TypeSet, e ast.Expression) string {
		if number.Soft || text.Soft || len(number.Members) != 1 || len(text.Members) != 1 {
			return ""
		}
		if ids := text.Members[0].IDs; ids != core.TypeIDsOf(value.String) && ids != core.TypeIDsOf(value.Runes) {
			return ""
		}
		conv := ""
		switch number.Members[0].IDs {
		case core.TypeIDsOf(value.Int):
			conv = "int"
		case core.TypeIDsOf(value.Float):
			conv = "float"
		case core.TypeIDsOf(value.Decimal):
			conv = "decimal"
		default:
			return ""
		}
		if sym, _, ok := c.symbolTable.Lookup(conv); !ok || sym.Scope != ScopeBuiltin {
			return ""
		}
		if v, ok := c.constantValue(e); ok {
			if _, err := vm.BuiltinFunctions[conv].Call(nil, []core.Value{v}); err != nil {
				return ""
			}
		}
		return conv + "(" + operandText(e) + ")"
	}
	lhs, rhs := operandText(node.LHS), operandText(node.RHS)
	if t := convert(l, r, node.RHS); t != "" {
		rhs = t
	} else if t := convert(r, l, node.LHS); t != "" {
		lhs = t
	} else {
		return ""
	}
	return hint.Fit("compare the numbers: " + lhs + " " + node.Token.String() + " " + rhs)
}

// operatorNode positions an error at a binary expression's operator.
type operatorNode struct{ b *expression.Binary }

func (o operatorNode) Pos() core.Pos  { return o.b.TokenPos }
func (o operatorNode) End() core.Pos  { return o.b.TokenPos + core.Pos(len(o.b.Token.String())) }
func (o operatorNode) String() string { return o.b.Token.String() }

// operandText is an operand of a comparison as a hint writes it: its text without the parentheses written around it
// — an operand that needs them (a conditional value, an operation) renders its own.
func operandText(e ast.Expression) string {
	for {
		p, ok := e.(*expression.Parenthesis)
		if !ok {
			return e.String()
		}
		e = p.Expr
	}
}

// receiverText answers the source text of e written as the receiver of a member call (`e.string()`): as written
// for a primary expression (a name, a selector, a call, an index, a slice, an import) and for the forms whose text
// is parenthesized already (an operation, a conditional value: `(if c then a else b).string()`), parenthesized
// otherwise.
func receiverText(e ast.Expression) string {
	t := operandText(e)
	for {
		p, ok := e.(*expression.Parenthesis)
		if !ok {
			break
		}
		e = p.Expr
	}
	switch e.(type) {
	case *expression.Identifier, *expression.Selector, *expression.Call, *expression.MethodCall, *expression.Index,
		*expression.Slice, *expression.Import, *expression.Binary, *expression.Unary, *expression.Conditional:
		return t
	}
	return "(" + t + ")"
}

// enumElementFor answers the element `status.pending` that the string literal e names in the one enum ts lists
// with an element of that name, when the enum's name resolves to that enum here; "" otherwise.
func (c *Compiler) enumElementFor(e ast.Expression, ts core.TypeSet) (*core.Enum, string) {
	for {
		p, ok := e.(*expression.Parenthesis)
		if !ok {
			break
		}
		e = p.Expr
	}
	lit, ok := e.(*scalar.String)
	if !ok {
		return nil, ""
	}
	var found *core.Enum
	id := ""
	for _, m := range ts.Members {
		if en := m.Enum(); en != nil {
			if el, ok := en.LookupName(lit.Value); ok {
				if found != nil {
					return nil, "" // two enums name it: no one reading
				}
				found, id = en, en.Identifier(int(el.Data))
			}
		}
	}
	if found == nil {
		return nil, ""
	}
	if _, _, dotted := strings.Cut(found.Name(), "."); !dotted { // a module's enum is spelled through its module (enumBinding)
		if sym := c.enumSymbol(found.Name()); sym == nil || sym.Enum != found {
			return nil, ""
		}
	}
	return found, id
}

// enumElementSpelling answers how a hint writes the element el of en so that following it compiles here: a module's
// enum's element through the module as moduleEnumRef spells it (`cal.month.may`; `calendar.month.may` with the
// binding `, with calendar := import("calendar")` to add; `import("calendar").month.may`) — a source module's
// through a module variable of it visible here only, and by its own name inside the module that declares it; any
// other enum's element as it is. ok is false when no spelling compiles here.
func (c *Compiler) enumElementSpelling(en *core.Enum, el string) (text, binding string, ok bool) {
	name := en.Name()
	if key, own := c.sourceEnumKey(en); key != "" {
		ref, binding := c.moduleEnumRef(key)
		if ref == "" {
			return "", "", false
		}
		return ref + "." + own + "." + el, binding, true
	}
	if !en.IsRegistered() && c.moduleName != "" && strings.HasPrefix(name, c.moduleName+".") {
		return strings.TrimPrefix(name, c.moduleName+".") + "." + el, "", true // its own module's enum
	}
	module, rest, dotted := strings.Cut(name, ".")
	if !dotted || !en.IsRegistered() {
		return name + "." + el, "", true
	}
	ref, binding := c.moduleEnumRef(module)
	return ref + "." + rest + "." + el, binding, true
}

// calendarNumberHint is the hint of `==` / `!=` between a calendar.month or calendar.weekday and an int, which can
// never be equal (`d.month() == 12`): the element's number compared with the int, through the module as
// moduleEnumRef spells it (`calendar.month_number(d.month()) == 12`); "" for any other pair.
func (c *Compiler) calendarNumberHint(node *expression.Binary, l, r core.TypeSet) string {
	number := func(ts core.TypeSet) string {
		if len(ts.Members) != 1 {
			return ""
		}
		switch ts.Members[0].Enum() {
		case core.CalendarMonth:
			return "month_number"
		case core.CalendarWeekday:
			return "weekday_number"
		}
		return ""
	}
	isInt := func(ts core.TypeSet) bool {
		for _, m := range ts.Members {
			if m.Enum() == nil && m.IDs.Has(value.Int) {
				return true
			}
		}
		return false
	}
	lhs, rhs := operandText(node.LHS), operandText(node.RHS)
	lfn, rfn := number(l), number(r)
	switch {
	case lfn != "" && isInt(r):
		ref, binding := c.moduleEnumRef("calendar")
		return hint.Fit("compare the number: " + ref + "." + lfn + "(" + lhs + ") " + node.Token.String() + " " + rhs + binding)
	case rfn != "" && isInt(l):
		ref, binding := c.moduleEnumRef("calendar")
		return hint.Fit("compare the number: " + lhs + " " + node.Token.String() + " " + ref + "." + rfn + "(" + rhs + ")" + binding)
	}
	return ""
}

// staticType answers the type the value of e certainly has when the compiler knows it without its value — what
// checkComparedTypes compares: a literal's (a constant expression's, an f-string's, `undefined`'s), an array or record
// literal's, a range expression's (`a..b`), a typed variable's, parameter's or named result's declared type (soft
// when it may be undefined: a `?` name, a bare typed named result), a typed rest's `array`, an enum element `status.pending` or conversion
// `status(x)`, the declared result of a builtin function called by its name (`int(x)`, `len(xs)`) when it is one
// list of types, `bool` for `!x`, a comparison, `in`, `&&` and `||`, and a conditional value whose branches are both
// known (their union). Any other expression — a call of a script function, a member call, an index, an untyped or
// `any` variable — is unknown (false).
func (c *Compiler) staticType(e ast.Expression) (core.TypeSet, bool) {
	for {
		p, ok := e.(*expression.Parenthesis)
		if !ok {
			break
		}
		e = p.Expr
	}
	of := func(t uint8) (core.TypeSet, bool) {
		return core.NewTypeSetOf(false, core.TypeMember{IDs: core.TypeIDsOf(t)}), true
	}
	if v, ok := c.constantValue(e); ok {
		if v.Type == value.Enum || core.IsFunctionKind(v.Type) {
			return core.TypeSet{}, false
		}
		return of(v.Type)
	}
	switch n := e.(type) {
	case *expression.FString:
		return of(value.String)
	case *composite.Array:
		return of(value.Array)
	case *composite.Record:
		return of(value.Record)
	case *expression.Range:
		return of(value.IntRange) // a..b is range(a, b): a range, or it raises
	case *expression.Identifier:
		sym, _, found := c.symbolTable.Resolve(n.Name, false)
		if !found || sym.Scope == ScopeAlias {
			return core.TypeSet{}, false
		}
		if sym.Rest {
			return of(value.Array) // a typed rest holds an array
		}
		if sym.Type == nil || sym.Type.Any {
			return core.TypeSet{}, false
		}
		ts := *sym.Type
		ts.Soft = ts.Soft || sym.Unset
		return ts, true
	case *expression.Selector:
		if sym := c.enumNamed(n.Expr); sym != nil {
			if sel, ok := n.Sel.(*scalar.String); ok && !n.Soft {
				if _, ok := sym.Enum.Lookup(sel.Value); ok {
					return core.NewTypeSetOf(false, core.EnumTypeMember(sym.Enum)), true
				}
			}
		}
	case *expression.Call:
		if sym := c.enumNamed(n.Func); sym != nil {
			return core.NewTypeSetOf(false, core.EnumTypeMember(sym.Enum)), true
		}
		return c.builtinResultType(n)
	case *expression.MethodCall:
		if _, sym := c.enumMethodCall(n); sym != nil { // cal.month(s)
			return core.NewTypeSetOf(false, core.EnumTypeMember(sym.Enum)), true
		}
		return c.memberResultType(n)
	case *expression.Unary:
		if n.Token == tokens.Not {
			return of(value.Bool)
		}
	case *expression.Binary:
		switch n.Token {
		case tokens.Equal, tokens.NotEqual, tokens.Less, tokens.LessEq, tokens.Greater, tokens.GreaterEq, tokens.In,
			tokens.LAnd, tokens.LOr, tokens.Is:
			return of(value.Bool)
		}
	case *expression.Conditional:
		a, ok := c.staticType(n.Then)
		if !ok {
			return a, false
		}
		b, ok := c.staticType(n.Else)
		if !ok {
			return b, false
		}
		return core.NewTypeSetOf(a.Soft || b.Soft, append(slices.Clip(a.Members), b.Members...)...), true
	}
	return core.TypeSet{}, false
}

// checkCallCount refuses a call of a certain callee with a count of arguments it never accepts, which could only raise
// wrong_num_arguments: a builtin called by its name (`len()`), a function of a builtin module (`math.hypot(1)`) and a
// native member of an operand whose one type is known (`string s; s.pad_start()`, staticType). callee is the call's
// Func, or nil for the member call recv.name(args). A call that spreads its last argument, a receiver that may be
// undefined or of several types, a member called by name only and any other callee are counted when the call runs.
// Reported only by a compile of the AST as written (checksLiterals). The refusal and its hint are the run-time ones
// (core.StaticMemberCountError), at the name called.
func (c *Compiler) checkCallCount(callee, recv ast.Expression, at ast.Node, name string, args []ast.Expression, spread bool) error {
	if spread || !c.checksLiterals() {
		return nil
	}
	first := func() core.KnownArg { return c.knownArg(args) }
	var err error
	if callee != nil {
		id, ok := unparen(callee).(*expression.Identifier)
		if !ok {
			return nil
		}
		sym, _, ok := c.symbolTable.Lookup(id.Name)
		if !ok || sym.Scope != ScopeBuiltin {
			return nil
		}
		fn, ok := vm.BuiltinFunctions[id.Name]
		if !ok || fn.Data >= uint64(len(core.BuiltinFunctions)) || core.BuiltinFunctions[fn.Data] == nil {
			return nil
		}
		at = id
		err = core.StaticBuiltinCountError(core.BuiltinFunctions[fn.Data], len(args), first)
	} else {
		m, ok := c.memberOwner(recv)
		if !ok {
			return nil
		}
		err = core.StaticMemberCountError(m, member.Lookup(name), len(args), first)
	}
	if err == nil {
		return nil
	}
	return c.provedError(at, err)
}

// memberOwner answers the type whose table a member call on recv certainly reads: the module's, for a builtin module;
// the operand's, when its one type is known (staticType) and it is never undefined.
func (c *Compiler) memberOwner(recv ast.Expression) (core.TypeMember, bool) {
	if key, _, ok := c.moduleOf(recv); ok {
		def, ok := core.LookupModule(key)
		if !ok || c.moduleByKey(key) != nil {
			return core.TypeMember{}, false // a source module
		}
		return core.TypeMember{IDs: core.TypeIDsOf(def.Type)}, true
	}
	ts, ok := c.staticType(recv)
	if !ok || ts.Any || ts.Soft || len(ts.Members) != 1 || ts.Members[0].Module || len(ts.Members[0].IDs.IDs()) != 1 {
		return core.TypeMember{}, false
	}
	return ts.Members[0], true
}

// knownArg answers what is known of the first of args before the call runs (core.KnownArg): a function written in
// place or a builtin named, the constant true, its one type.
func (c *Compiler) knownArg(args []ast.Expression) (k core.KnownArg) {
	if len(args) == 0 {
		return k
	}
	switch a := unparen(args[0]).(type) {
	case *expression.Function:
		if sig, err := parameterSignature(a.Type.Params); err == nil {
			k.Function, k.Sig = true, sig
		}
		return k
	case *expression.Identifier:
		if sym, _, ok := c.symbolTable.Lookup(a.Name); ok && sym.Scope == ScopeBuiltin {
			if fn, ok := vm.BuiltinFunctions[a.Name]; ok {
				if info, ok := fn.FuncInfo(); ok {
					k.Function, k.Sig = true, info.Sig
				}
			}
			return k
		}
	}
	if v, ok := c.constantValue(args[0]); ok {
		k.True = v.Type == value.Bool && v.Data != 0
	}
	if ts, ok := c.staticType(args[0]); ok && !ts.Any && !ts.Soft && len(ts.Members) == 1 && !ts.Members[0].Module {
		if ids := ts.Members[0].IDs.IDs(); len(ids) == 1 {
			k.Type, k.TypeKnown = ids[0], true
		}
	}
	return k
}

// builtinResultType answers the declared result of a call of a builtin function by its name (not shadowed): the
// type its directive declares, when that is one list of type names (`int`, `array | dict | record`); `any` and a
// named result are unknown.
func (c *Compiler) builtinResultType(n *expression.Call) (core.TypeSet, bool) {
	id, ok := n.Func.(*expression.Identifier)
	if !ok {
		return core.TypeSet{}, false
	}
	if sym, _, ok := c.symbolTable.Lookup(id.Name); !ok || sym.Scope != ScopeBuiltin {
		return core.TypeSet{}, false
	}
	fn, ok := vm.BuiltinFunctions[id.Name]
	if !ok {
		return core.TypeSet{}, false
	}
	info, ok := fn.FuncInfo()
	if !ok {
		return core.TypeSet{}, false
	}
	return resultTypeSet(info.Result)
}

// memberResultType answers the declared result of a native member called on a receiver of one known builtin type
// (`d"2026-12-19".month()`, `date d; d.month()`): the type its directive declares (resultTypeSet) — and for `value()`
// of an element of one typed enum (`http.ok.value()`, `http h; h.value()`), the enum's value type. A soft call, a
// receiver whose type is unknown, `any` or several types, a type with no table entry of the name, are unknown — so an
// untyped receiver stays a run-time question (P-33).
func (c *Compiler) memberResultType(n *expression.MethodCall) (core.TypeSet, bool) {
	if n.Soft {
		return core.TypeSet{}, false
	}
	rt, ok := c.staticType(n.Object)
	if ok && !rt.Any && !rt.Soft && len(rt.Members) == 1 && rt.Members[0].Enum() != nil && n.MethodName == "value" {
		return rt.Members[0].Enum().ValueType() // a typed enum's element: its value type; an untyped one's is unknown
	}
	if !ok || rt.Any || len(rt.Members) != 1 || rt.Members[0].Module || rt.Members[0].Enum() != nil {
		return core.TypeSet{}, false
	}
	ids := rt.Members[0].IDs.IDs()
	if len(ids) != 1 {
		return core.TypeSet{}, false
	}
	d := &core.ValueTypes[ids[0]]
	id := member.Lookup(n.MethodName)
	if id == member.Unknown || int(id) >= len(d.Methods) || d.Methods[id].Fn == nil {
		return core.TypeSet{}, false
	}
	return resultTypeSet(d.Methods[id].Result())
}

// resultTypeSet reads a native's result declaration as a type: one list of type names (`int`, `calendar.month`,
// `array | dict | record`); none, `any`, a `?` result and named results are unknown.
func resultTypeSet(result string) (core.TypeSet, bool) {
	if result == "" || strings.ContainsAny(result, "?,") {
		return core.TypeSet{}, false
	}
	names := strings.Split(result, " | ")
	for _, name := range names {
		if strings.Contains(name, " ") {
			return core.TypeSet{}, false
		}
	}
	ts, err := core.NewTypeSet(false, names...)
	if err != nil || ts.Any {
		return core.TypeSet{}, false
	}
	return ts, true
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

// checkEmptyBody refuses the empty body, as written, of a function whose end answers none of its results: several
// unnamed results, or one unnamed typed result — which refuses the undefined the end answers (`any` and `undefined`
// take it). Its end is certainly reached. It runs on the first lowering, which sees the AST before the optimizer
// folds it, so the answer is the same at every optimization level. Any other body is checked when the function
// answers: its end raises when it is reached (compileFunctionEnd).
func (c *Compiler) checkEmptyBody(f *expression.Function) error {
	results := f.Type.Results
	k := len(results)
	if k == 0 || results[0].Name != nil {
		return nil
	}
	for _, st := range f.Body.Stmts {
		if _, empty := st.(*statement.Empty); !empty {
			return nil
		}
	}
	if k > 1 {
		return c.errorf(errs.KindResultCount, f.Body, noResultsAtEndMsg, k)
	}
	if results[0].Type.IsAny() || (len(results[0].Type.Names) == 1 && results[0].Type.Names[0].Name == "undefined") {
		return nil
	}
	ts, err := c.typeSetOf(results[0].Type, false)
	if err != nil {
		return nil // an unknown type: checkTypeExpr reports it
	}
	return c.errorf(errs.KindResultCount, f.Body, typedAtEndMsg, ts.String())
}
