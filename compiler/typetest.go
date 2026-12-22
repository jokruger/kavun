package compiler

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
)

// The type test. `x is T` answers whether the value of x is of a type T lists — exactly, the value's own type: no
// conversion and no widening (`true is int` and `byte(1) is int` are false), an enum's element by identity, `function`
// for its four kinds, `module` for every module, a host type by its id. T is a type expression as a declaration writes
// it — builtin names, module-owned and host types, unions, type aliases (expanded by resolveAliases), enums — and
// `undefined` is a type there (`x is int | undefined`): a test has no slot for '?' to mark, so `x is ?int` is refused,
// its hint writing the union. The compiler resolves T into a core.TypeSet held in the static TypeChecks pool, and the
// TypeTest instruction tests the operand against it (core.TypeSet.Holds), never raising.
//
// A test the declared types decide as always false is a compile error (P-33's rule, read for the type test): the
// operand's static type (staticType: a literal, a typed variable, an enum element, a builtin's declared result, …)
// lists no type T lists (core.TypeSet.CanHold). An always-true test is allowed; an operand whose type is unknown or
// `any` is decided at run time. Reported only by a compile of the AST as written (checksLiterals), so the answer is
// the same at every optimization level.

// The refusals of a type test.
const (
	typeTestSoftMsg  = "'?' marks a declared name that may have no value: a type test lists 'undefined' as a type"
	typeTestNeverMsg = "'is' tests %s for %s: a value of %s is never a value of %s"
)

// compileTypeTest compiles the type test node, `x is T` (node.RHS is the *expression.TypeOperand T).
func (c *Compiler) compileTypeTest(node *expression.Binary) error {
	op, ok := node.RHS.(*expression.TypeOperand)
	if !ok {
		return c.errorf(errs.KindInternal, node, "internal error: a type test without a type")
	}
	ts, err := c.typeTestSet(node, op)
	if err != nil {
		return err
	}
	if err := c.checkTypeTest(node, *ts); err != nil {
		return err
	}
	if err := c.CompileNode(node.LHS); err != nil {
		return err
	}
	i := c.sb.AddTypeCheck(core.TypeCheck{Set: *ts})
	_, err = c.emitAt(node, node.TokenPos, NewTypeTest(i))
	return err
}

// typeTestSet checks the type T of the test node and answers its type set: what a type expression may never say in a
// test (checkTypeExpr, slotTest: an unknown name, `enum`, `any` with another type, a type written twice) and a '?'
// before a name.
func (c *Compiler) typeTestSet(node *expression.Binary, op *expression.TypeOperand) (*core.TypeSet, error) {
	if op.SoftPos.IsValid() {
		at := typeNameNode{ast.TypeName{Name: "?", NamePos: op.SoftPos, NameEnd: op.SoftPos + 1}}
		return nil, c.errorHint(errs.KindInvalidTypeExpression, at, c.typeTestSoftHint(node, op), "%s", typeTestSoftMsg)
	}
	if h := c.typeTestOrHint(node, op); h != "" {
		last := op.Type.Names[len(op.Type.Names)-1]
		return nil, c.errorHint(errs.KindUnknownType, typeNameNode{last}, h, unknownTypeMsg, last.Name)
	}
	if err := c.checkTypeExpr(op.Type, slotTest, ""); err != nil {
		return nil, err
	}
	return c.typeSetOf(op.Type, false)
}

// typeTestOrHint is the hint of a test whose last type name is no type but a variable (`x is int | y`): the '|' was
// meant as the operator, `(x is int) | y` — written only where that compiles and the operator can answer: the other
// names a valid type the test can hold, and y is not known to be anything but a bool. "" otherwise (no alias was
// expanded: the test as written is the one the names say).
func (c *Compiler) typeTestOrHint(node *expression.Binary, op *expression.TypeOperand) string {
	names := op.Type.Names
	if len(names) < 2 || op.Type.Written != nil {
		return ""
	}
	last := names[len(names)-1]
	if strings.Contains(last.Name, ".") || last.Enum.IsValid() {
		return ""
	}
	if _, _, msg := typeExprRefusal(op.Type, slotTest, ""); msg != fmt.Sprintf(unknownTypeMsg, last.Name) {
		return ""
	}
	if _, _, found := c.symbolTable.Lookup(last.Name); !found {
		return ""
	}
	rest := &ast.TypeExpr{Names: names[:len(names)-1]}
	if _, _, msg := typeExprRefusal(rest, slotTest, ""); msg != "" {
		return ""
	}
	ts, err := c.typeSetOf(rest, false)
	if err != nil || c.typeTestNever(node, *ts) {
		return ""
	}
	if yt, ok := c.staticType(&expression.Identifier{Name: last.Name, NamePos: last.NamePos}); ok &&
		!yt.Any && (len(yt.Members) != 1 || yt.Soft || yt.Members[0].String() != "bool") {
		return ""
	}
	parts := make([]string, len(rest.Names))
	for i, n := range rest.Names {
		parts[i] = n.Name
	}
	return hint.Fit("'|' in a type test joins types: (" + typeTestOperandText(node.LHS) + " is " +
		strings.Join(parts, " | ") + ") | " + last.Name)
}

// typeTestSoftHint writes the test of a '?' type (`x is ?int`, `x is ?int | string`) as the union with `undefined`
// (`write x is int | undefined`, each name once), when that test compiles; "" otherwise.
func (c *Compiler) typeTestSoftHint(node *expression.Binary, op *expression.TypeOperand) string {
	written := op.Type.WrittenNames()
	var once []ast.TypeName
	for _, n := range written {
		if !slices.ContainsFunc(once, func(m ast.TypeName) bool { return m.Name == n.Name }) {
			once = append(once, n)
		}
	}
	if !slices.ContainsFunc(once, func(m ast.TypeName) bool { return m.Name == "undefined" }) {
		once = append(once, ast.TypeName{Name: "undefined"})
	}
	// the names the alias expansion resolved, each once, and undefined: what the written test checks
	var names []ast.TypeName
	for _, n := range op.Type.Names {
		if !slices.ContainsFunc(names, func(m ast.TypeName) bool { return m.Name == n.Name && m.Enum == n.Enum }) {
			names = append(names, n)
		}
	}
	if !slices.ContainsFunc(names, func(m ast.TypeName) bool { return m.Name == "undefined" }) {
		names = append(names, ast.TypeName{Name: "undefined"})
	}
	fixed := &ast.TypeExpr{Names: names}
	if _, _, msg := typeExprRefusal(fixed, slotTest, ""); msg != "" {
		return ""
	}
	ts, err := c.typeSetOf(fixed, false)
	if err != nil || c.typeTestNever(node, *ts) {
		return ""
	}
	parts := make([]string, len(once))
	for i, n := range once {
		parts[i] = n.Name
	}
	return hint.Fit("write " + typeTestOperandText(node.LHS) + " is " + strings.Join(parts, " | "))
}

// typeTestOperandText is the left operand of a type test as a hint writes it: its text, an operation in parentheses
// (operandText), so it is the test's operand whatever it is.
func typeTestOperandText(e ast.Expression) string {
	return operandText(e)
}

// checkTypeTest refuses the type test node when the static type of its operand makes it always false (typeTestNever).
func (c *Compiler) checkTypeTest(node *expression.Binary, ts core.TypeSet) error {
	if !c.checksLiterals() {
		return nil
	}
	if !c.typeTestNever(node, ts) {
		return nil
	}
	l, _ := c.staticType(node.LHS)
	ln, tn := core.EqualTypeNames(l, ts)
	return c.errorf(errs.KindImpossibleComparison, operatorNode{node}, typeTestNeverMsg, ln, tn, ln, tn)
}

// typeTestNever reports whether the test of node's operand for the types ts is always false: the operand's static
// type is known and lists no type ts lists (core.TypeSet.CanHold). An unknown or `any` operand is never.
func (c *Compiler) typeTestNever(node *expression.Binary, ts core.TypeSet) bool {
	l, ok := c.staticType(node.LHS)
	return ok && !ts.CanHold(l)
}

// removedTypeTestError is the compile error of a call or a reference naming a removed type-test builtin (`is_int(x)`,
// `xs.keep_if(is_int)`) where no scope defines the name: the type test `x is T` replaced them. Its hint writes the
// test from the call's one argument (`use the type test: n is int`) when that test compiles, or a function of it for a
// reference (`use the type test: x => x is int`) — none for a call of another argument count; nil when name is no
// removed builtin. A call that is an operator's operand (operand: `!is_int(x)`, `is_int(x) == true`) gets the test in
// parentheses, so the hint written in its place reads as the call did.
func (c *Compiler) removedTypeTestError(node ast.Node, name string, call bool, arg ast.Expression, operand bool) error {
	t, ok := hint.RemovedTypeTest(name)
	if !ok {
		return nil
	}
	var h string
	if call {
		if arg == nil {
			return c.errorHint(errs.KindUndefinedVariable, node, "", "unresolved reference '%s'", name)
		}
		// the test written from the argument, when it compiles: `is_string(5)` would be refused as always false
		if ts, err := core.NewTypeSet(false, t); err == nil && !c.typeTestNever(&expression.Binary{LHS: arg}, ts) {
			test := fmt.Sprintf("%s is %s", typeTestOperandText(arg), t)
			if operand {
				test = "(" + test + ")"
			}
			h = hint.Fit("use the type test: " + test)
		}
	} else {
		h = hint.Fit(fmt.Sprintf("use the type test: x => x is %s", t))
	}
	return c.errorHint(errs.KindUndefinedVariable, node, h, "unresolved reference '%s'", name)
}

// markOperandCalls records the calls among es (nil entries skipped) that are an operator's operand, written without
// parentheses — the operand of '!' or '-', of a binary operator other than && / ||, a range bound, the receiver of a
// member, selector, index or slice — where a removed type-test builtin's hint writes its test parenthesized
// (removedTypeTestError).
func (c *Compiler) markOperandCalls(es ...ast.Expression) {
	for _, e := range es {
		call, ok := e.(*expression.Call)
		if !ok || call == nil {
			continue
		}
		if c.operandCalls == nil {
			c.operandCalls = map[*expression.Call]bool{}
		}
		c.operandCalls[call] = true
	}
}
