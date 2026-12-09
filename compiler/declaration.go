package compiler

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/internal/hint"
)

// Declarations by type. The parser accepts every declaration form; the compiler checks the type expressions
// (lowerDeclarations) and compiles the untyped ones — `any x`, `any x = e`, `any ?x`, `for any i = 0; …`,
// `for any k, any v in xs`, `any a, any ?b, any ...rest = v` — as the forms they are spelled as without a type:
// `x := e`, `a, ?b, ...rest := v`. A parameter list keeps its declarations: an untyped or `any` parameter, optional
// (`?a`) or with a default (`a = 1`), is compiled as written (compileFunctionExpr), and the template quotes it. So
// does a result declaration of `any` results — `func(a) any { }`, `func(a) any r = a { }`, `func(a) any, any { }`,
// `func(a) any q, any ?r { }` — with `return a, b` and `return xs...` against it (compileReturnStmt). Every other
// declaration that parses is refused with typeDeclNotImplemented.

// typeDeclNotImplemented is the compile error of a declaration form the compiler does not support yet: a type other
// than `any`.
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
			if n.IsDeclaration() {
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

// declaredUnpackCountHint is the hint of a destructuring declared with `any` whose literal value has more or fewer
// positions than its targets: core.UnpackCountHint, the targets written declared.
const declaredUnpackCountHint = "mark an optional position any ?y, or collect the rest with any ...rest"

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

// lowerDeclStmt checks a declaring statement (`any x = e`, `int q, any r = v`, `any ?x`) and rewrites an untyped
// one as the ':=' it stands for.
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
	for _, x := range n.LHS {
		if t, ok := x.(*expression.UnpackTarget); ok && t.Type != nil && !t.Type.IsAny() {
			return c.notImplemented(t.Type)
		}
	}

	// every declared type is `any`: the ':=' form
	single, bare := len(n.LHS) == 1, len(n.RHS) == 0
	for i, x := range n.LHS {
		t, ok := x.(*expression.UnpackTarget)
		if !ok || t.Type == nil {
			continue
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

// lowerForIn checks the declared names of a for-in and drops their `any` and their '?' (`for i, ?v in xs`).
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
		if *e.d != nil && (*e.d).Type != nil && !(*e.d).Type.IsAny() {
			return c.notImplemented((*e.d).Type)
		}
	}
	n.KeyDecl, n.ValueDecl = nil, nil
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
		return n.IsDeclaration()
	case *statement.ForIn:
		return n.KeyDecl != nil || n.ValueDecl != nil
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
