package compiler

import (
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/composite"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/internal/text"
	"github.com/jokruger/kavun/vm"
)

// compilationScope represents a compiled instructions and the last two instructions that were emitted.
type compilationScope struct {
	Instructions bc.Instructions
	SymbolInit   map[string]bool
	SourceMap    map[int]core.Pos
}

// loop represents a loop construct that the compiler uses to track the current loop.
type loop struct {
	Continues []int
	Breaks    []int
}

// compileExpression compiles node; name is the static name path node is bound to ("" = none, see CompileNode).
func (c *Compiler) compileExpression(node ast.Expression, name string, read, asValue bool) (err error) {
	if declarationLeft(node) {
		return c.errorf(errs.KindInternal, node, "internal error: a declaration was not lowered")
	}
	switch node := node.(type) {
	case *scalar.Undefined:
		_, err = c.emit(node, NewPushUndefined())
		if err != nil {
			return err
		}

	case *scalar.Bool:
		_, err = c.emit(node, NewPushBool(node.Value))
		if err != nil {
			return err
		}

	case *scalar.Byte:
		_, err = c.emit(node, NewPushByte(node.Value))
		if err != nil {
			return err
		}

	case *scalar.Rune:
		_, err = c.emit(node, NewPushRune(node.Value))
		if err != nil {
			return err
		}

	case *scalar.Int:
		if node.Value >= math.MinInt32 && node.Value <= math.MaxInt32 {
			_, err = c.emit(node, NewPushInt(int32(node.Value)))
		} else {
			i := c.addStaticPrimitive(core.IntValue(node.Value))
			_, err = c.emit(node, NewLoadStaticPrimitive(i))
		}
		if err != nil {
			return err
		}

	case *scalar.Float:
		i := c.addStaticPrimitive(core.FloatValue(node.Value))
		_, err = c.emit(node, NewLoadStaticPrimitive(i))
		if err != nil {
			return err
		}

	case *scalar.Decimal:
		i := c.addStaticDecimal(node.Value)
		_, err = c.emit(node, NewLoadStaticDecimal(i))
		if err != nil {
			return err
		}

	case *scalar.Date:
		// a date is a primitive (epoch days in Data): it lives in the static pool like an int
		i := c.addStaticPrimitive(core.DateValue(node.Value))
		_, err = c.emit(node, NewLoadStaticPrimitive(i))
		if err != nil {
			return err
		}

	case *scalar.Time:
		i := c.addStaticTime(node.Value)
		_, err = c.emit(node, NewLoadStaticTime(i))
		if err != nil {
			return err
		}

	case *scalar.UUID:
		i := c.addStaticUUID(node.Value)
		_, err = c.emit(node, NewLoadStaticUUID(i))
		if err != nil {
			return err
		}

	case *scalar.Regex:
		i, rerr := c.addStaticRegex(node.Pattern, node.Compiled)
		if rerr != nil {
			// the parser compiled the pattern already; a node built otherwise is refused here
			return c.errorf(errs.KindInternal, node, "illegal regex literal: %s", rerr.Error())
		}
		_, err = c.emit(node, NewLoadStaticRegex(i))
		if err != nil {
			return err
		}

	case *scalar.Range:
		i := c.addStaticRange(core.IntRange{Start: node.Start, Stop: node.Stop, Step: node.Step})
		_, err = c.emit(node, NewLoadStaticRange(i))
		if err != nil {
			return err
		}

	case *scalar.String:
		i := c.addStaticString(node.Value)
		_, err = c.emit(node, NewLoadStaticString(i))
		if err != nil {
			return err
		}

	case *scalar.Bytes:
		var v core.Bytes
		v.Set(node.Value)
		i := c.addStaticBytes(v)
		_, err = c.emit(node, NewLoadStaticBytes(i))
		if err != nil {
			return err
		}

	case *scalar.Runes:
		var v core.Runes
		v.Set(node.Value)
		i := c.addStaticRunes(v)
		_, err = c.emit(node, NewLoadStaticRunes(i))
		if err != nil {
			return err
		}

	case *composite.Array:
		for _, elem := range node.Elements {
			c.moduleAsValue = true
			if err = c.CompileNode(elem); err != nil {
				return err
			}
		}
		_, err = c.emit(node, NewMakeArray(len(node.Elements)))
		if err != nil {
			return err
		}

	case *composite.Record:
		for _, e := range node.Elements {
			// key
			i := c.addStaticString(e.Key)
			_, err = c.emit(node, NewLoadStaticString(i))
			if err != nil {
				return err
			}
			// value: a literal key extends the name path the record is bound to
			c.pendingName = joinNamePath(name, e.Key)
			c.moduleAsValue = true
			if err = c.CompileNode(e.Value); err != nil {
				return err
			}
		}
		n := len(node.Elements) * 2
		_, err = c.emit(node, NewMakeRecord(n))
		if err != nil {
			return err
		}

	case *expression.Parenthesis:
		c.pendingName = name // parentheses group, they are not a step of the path
		c.moduleRead, c.moduleAsValue = read, asValue
		if err = c.CompileNode(node.Expr); err != nil {
			return err
		}

	case *expression.FString:
		if err = c.compileFString(node); err != nil {
			return err
		}

	case *expression.Selector: // selector on RHS side
		c.markOperandCalls(node.Expr)
		if sym := c.enumNamed(node.Expr); sym != nil {
			return c.compileEnumElement(node, sym) // status.pending
		}
		if sym := c.enumNamed(node); sym != nil {
			return c.enumValueError(node, sym, asValue) // `x := calendar.month`: a module's enum is no value either
		}
		if err := c.checkModuleRead(node.Sel, node.Expr, node.Sel.(*scalar.String).Value, node.Soft, false, ""); err != nil {
			return err // m.fooo: a name the module does not export; m.?x: no soft read of a module
		}
		c.moduleRead = true // m.x: a read of a module's export
		if err = c.CompileNode(node.Expr); err != nil {
			return err
		}
		name := node.Sel.(*scalar.String).Value
		_, err = c.emitAt(node, node.Sel.Pos(), NewAccessPropertyFlags(member.Lookup(name), c.addStaticString(name), softFlag(node.Soft)))
		if err != nil {
			return err
		}

	case *expression.Index:
		c.markOperandCalls(node.Expr)
		if sym := c.enumNamed(node.Expr); sym != nil {
			return c.enumIndexError(node, sym) // status[k]: an enum has no index
		}
		if err = c.checkModuleIndex(node.Index, node.Expr, []ast.Expression{node.Index}); err != nil {
			return err // m[k]: a module has no run-time names
		}
		if s, ok := node.Index.(*scalar.String); ok {
			if err = c.checkModuleKeys(node.Expr, []ast.Node{node.Index}, []string{s.Value}, []bool{node.Soft}); err != nil {
				return err
			}
		}
		if err = c.CompileNode(node.Expr); err != nil {
			return err
		}
		if err = c.CompileNode(node.Index); err != nil {
			return err
		}
		_, err = c.emitAt(node, node.LBrack, NewAccessIndexFlags(softFlag(node.Soft)))
		if err != nil {
			return err
		}

	case *expression.IndexList:
		return c.compileIndexList(node)

	case *expression.NameList:
		return c.compileNameList(node)

	case *expression.Slice:
		c.markOperandCalls(node.Expr)
		return c.compileSliceExpr(node)

	case *expression.Range:
		c.markOperandCalls(node.Low, node.High, node.Step)
		return c.compileRangeExpr(node)

	case *expression.Function:
		return c.compileFunctionExpr(node, name)

	case *expression.Import:
		return c.compileImportExpr(node, read, asValue)

	case *expression.Call:
		if sym := c.enumNamed(node.Func); sym != nil {
			return c.compileEnumConvert(node, sym) // status(x)
		}
		if id, sym := c.aliasCallee(node.Func); sym != nil {
			return c.aliasValueError(id, sym, true) // `money(x)`: an alias converts nothing
		}
		if err := c.checkModuleCall(node.Func); err != nil {
			return err // m(2): a module is no function
		}
		if err := c.worldNameCallError(node.Func); err != nil {
			return err // print("x") in a module's top-level code, print bound to io.print
		}
		builtinCallee := false // type_name(m): no value passing to advise
		if id, ok := node.Func.(*expression.Identifier); ok {
			if sym, _, found := c.symbolTable.Lookup(id.Name); found && sym.Scope == ScopeBuiltin {
				builtinCallee = true
			}
		}
		if id, ok := node.Func.(*expression.Identifier); ok {
			if _, _, found := c.symbolTable.Lookup(id.Name); !found {
				var arg ast.Expression
				if len(node.Args) == 1 && !node.Ellipsis.IsValid() {
					arg = node.Args[0]
				}
				if err := c.removedTypeTestError(id, id.Name, true, arg, c.operandCalls[node]); err != nil {
					return err // is_int(x): the type test x is int replaced it
				}
			}
		}
		fn, enumSym := c.enumBuiltinCall(node) // array(status); len, keys, values(status) refused
		if enumSym != nil && fn != "array" {
			return c.enumBuiltinError(node, fn, enumSym)
		}
		if err := c.checkCallCount(node.Func, nil, nil, "", node.Args, node.Ellipsis.IsValid()); err != nil {
			return err // len(): a count the builtin never accepts
		}
		enumArg := enumSym != nil
		if n := len(node.Args); !enumArg && node.Ellipsis.IsValid() && n > 0 {
			if sym := c.enumNamed(unparen(node.Args[n-1])); sym != nil {
				return c.enumValueError(unparen(node.Args[n-1]), sym, false) // f(status...): no elements to spread
			}
		}
		if err = c.CompileNode(node.Func); err != nil {
			return err
		}
		for _, arg := range node.Args {
			if enumArg {
				if _, err = c.compileEnumOperand(arg); err != nil {
					return err
				}
				continue
			}
			c.moduleAsValue = !builtinCallee
			if err = c.CompileNode(arg); err != nil {
				return err
			}
		}
		if len(node.Args) > maxCallArgs {
			return c.errorf(errs.KindLimitExceeded, node, "too many arguments in function call: %d (max: %d)", len(node.Args), maxCallArgs)
		}
		_, err = c.emitAt(node, node.LParen, NewCallFunction(len(node.Args), node.Ellipsis.IsValid()))
		if err != nil {
			return err
		}

	case *expression.MethodCall:
		c.markOperandCalls(node.Object)
		if call, sym := c.enumMethodCall(node); sym != nil {
			return c.compileEnumConvert(call, sym) // cal.month(s): a module's enum's conversion
		}
		if err := c.checkModuleRead(&expression.Identifier{Name: node.MethodName, NamePos: node.MethodPos}, node.Object, node.MethodName, node.Soft, true, ""); err != nil {
			return err // m.fooo(…): a name the module does not export; m.?f(…): no soft read of a module
		}
		if node.Soft {
			return c.compileSoftMethodCall(node)
		}
		if sym := c.enumNamed(unparen(node.Object)); sym != nil {
			// status.len(), status.format(): the elements' count and rendering, so the hint writes the elements;
			// any other member (status.string(), status.value(), …) means something array(status) does not answer
			asks := node.MethodName == "len" || node.MethodName == "format"
			return c.enumValueError(unparen(node.Object), sym, asks)
		}
		if err := c.checkCallCount(nil, node.Object, &expression.Identifier{Name: node.MethodName, NamePos: node.MethodPos}, node.MethodName, node.Args, node.Ellipsis.IsValid()); err != nil {
			return err // math.hypot(1), "a".pad_start()
		}
		c.moduleRead = true // m.f(…): a call of a module's export
		if err = c.CompileNode(node.Object); err != nil {
			return err
		}
		for _, arg := range node.Args {
			if err = c.CompileNode(arg); err != nil {
				return err
			}
		}
		if len(node.Args) > maxMemberArgs {
			return c.errorf(errs.KindLimitExceeded, node, "too many arguments in member call: %d (max: %d)", len(node.Args), maxMemberArgs)
		}
		i := c.addStaticString(node.MethodName)
		_, err = c.emitAt(node, node.MethodPos, NewCallMember(len(node.Args), member.Lookup(node.MethodName), i, node.Ellipsis.IsValid()))
		if err != nil {
			return err
		}

	case *expression.Unary:
		c.markOperandCalls(node.Expr)
		return c.compileUnaryExpr(node)

	case *expression.Binary:
		if node.Token != tokens.LAnd && node.Token != tokens.LOr { // `a && is_int(x)` reads as `a && x is int`
			c.markOperandCalls(node.LHS, node.RHS)
		}
		return c.compileBinaryExpr(node)

	case *expression.Conditional:
		return c.compileConditionalExpr(node)

	case *expression.Identifier:
		return c.compileIdentifier(node, read, asValue)

	default:
		return c.errorf(errs.KindInternal, node, "unknown expression type: %T", node)
	}

	return nil
}

func (c *Compiler) compileStatement(node ast.Statement) (err error) {
	if declarationLeft(node) {
		return c.errorf(errs.KindInternal, node, "internal error: a declaration was not lowered")
	}
	switch node := node.(type) {

	case *statement.Expression:
		// `import("x")` alone runs the module for what its body does: nothing holds the module
		_, c.moduleRead = unparen(node.Expr).(*expression.Import)
		if err = c.CompileNode(node.Expr); err != nil {
			return err
		}
		if _, err = c.emit(node, NewPop()); err != nil {
			return err
		}

	case *statement.IncDec:
		var op token.Token = tokens.AddAssign
		if node.Token == tokens.Dec {
			op = tokens.SubAssign
		}
		return c.compileAssignStmt(node, node.TokenPos, []ast.Expression{node.Expr}, []ast.Expression{&scalar.Int{Value: 1}}, op)

	case *statement.If:
		return c.compileIfStmt(node)

	case *statement.For:
		return c.compileForStmt(node)

	case *statement.ForIn:
		return c.compileForInStmt(node)

	case *statement.Branch:
		return c.compileBranchStmt(node)

	case *statement.Block:
		return c.compileBlockStmt(node)

	case *statement.Assign:
		err = c.compileAssignStmt(node, node.TokenPos, node.LHS, node.RHS, node.Token)
		if err != nil {
			return err
		}

	case *statement.Return:
		return c.compileReturnStmt(node)

	case *statement.Defer:
		return c.compileDeferStmt(node)

	case *statement.Export:
		return c.compileExportStmt(node)

	case *statement.TypeAlias:
		return c.compileTypeAlias(node)

	case *statement.Empty:
		// do nothing

	default:
		return c.errorf(errs.KindInternal, node, "unknown statement type: %T", node)
	}

	return nil
}

func (c *Compiler) compileUnaryExpr(node *expression.Unary) (err error) {
	if node.Token == tokens.Not {
		err = c.compileCondition(node.Expr) // ! reads its operand's truth value only
	} else {
		err = c.CompileNode(node.Expr)
	}
	if err != nil {
		return err
	}

	switch node.Token {
	case tokens.Not:
		_, err = c.emitAt(node, node.TokenPos, NewUnaryNot())
	case tokens.Sub:
		_, err = c.emitAt(node, node.TokenPos, NewUnaryNeg())
	case tokens.Xor:
		_, err = c.emitAt(node, node.TokenPos, NewUnaryBitNot())
	case tokens.Add:
		_, err = c.emitAt(node, node.TokenPos, NewUnaryPlus())
	default:
		return c.errorf(errs.KindInternal, node, "invalid unary operator: %s", node.Token.String())
	}

	return err
}

func (c *Compiler) compileBinaryExpr(node *expression.Binary) (err error) {
	if node.Token == tokens.LAnd || node.Token == tokens.LOr {
		return c.compileLogicalValue(node)
	}
	if node.Token == tokens.Fallback {
		return c.compileFallback(node)
	}
	if node.Token == tokens.Is {
		return c.compileTypeTest(node)
	}
	if node.Token == tokens.Equal || node.Token == tokens.NotEqual {
		if err := c.functionLiteralOperand(node); err != nil {
			return err
		}
	}
	switch node.Token {
	case tokens.Equal, tokens.NotEqual, tokens.Less, tokens.LessEq, tokens.Greater, tokens.GreaterEq:
		if err := c.checkComparedTypes(node); err != nil {
			return err
		}
	}

	if node.Token == tokens.In {
		if sym := c.enumNamed(node.RHS); sym != nil {
			return c.enumInError(node, sym) // x in status: an enum is no container
		}
	}

	if err = c.CompileNode(node.LHS); err != nil {
		return err
	}
	if err = c.CompileNode(node.RHS); err != nil {
		return err
	}

	switch node.Token {
	case tokens.Add:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Add))
	case tokens.Sub:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Sub))
	case tokens.Mul:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Mul))
	case tokens.Quo:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Quo))
	case tokens.Rem:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Rem))
	case tokens.Greater:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Greater))
	case tokens.GreaterEq:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.GreaterEq))
	case tokens.Less:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Less))
	case tokens.LessEq:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.LessEq))
	case tokens.Equal:
		_, err = c.emitAt(node, node.TokenPos, NewEqual())
	case tokens.NotEqual:
		_, err = c.emitAt(node, node.TokenPos, NewNotEqual())
	case tokens.And:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.And))
	case tokens.Or:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Or))
	case tokens.Xor:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Xor))
	case tokens.AndNot:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.AndNot))
	case tokens.Shl:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Shl))
	case tokens.Shr:
		_, err = c.emitAt(node, node.TokenPos, NewBinaryOp(tokens.Shr))
	case tokens.In:
		_, err = c.emitAt(node, node.TokenPos, NewContains())
	default:
		return c.errorf(errs.KindInternal, node, "invalid binary operator: %s", node.Token.String())
	}

	return err
}

// compileCondition compiles an expression whose value only feeds a truth test (a conditional jump or `!`), so it
// may leave any value of the same truth: a `&&` / `||` (through parentheses, nested ones included) leaves its
// deciding operand without the conversion to bool. The truth test that consumes the value reads it exactly as the
// conversion would, so what a script observes — the jump taken, the error raised — is the same.
func (c *Compiler) compileCondition(expr ast.Expression) error {
	for {
		switch e := expr.(type) {
		case *expression.Parenthesis:
			expr = e.Expr
			continue
		case *expression.Binary:
			if e.Token == tokens.LAnd || e.Token == tokens.LOr {
				return c.compileLogical(e)
			}
		}
		return c.CompileNode(expr)
	}
}

// compileLogicalValue compiles `a && b` / `a || b` where its value is used: the pair leaves the deciding operand
// and a double UnaryNot converts it to its truth value, so the expression answers a bool.
func (c *Compiler) compileLogicalValue(node *expression.Binary) error {
	if err := c.compileLogical(node); err != nil {
		return err
	}
	if _, err := c.emitAt(node, node.TokenPos, NewUnaryNot()); err != nil {
		return err
	}
	_, err := c.emitAt(node, node.TokenPos, NewUnaryNot())
	return err
}

// compileLogical compiles `a && b` / `a || b` leaving the deciding operand (AndJump / OrJump); its caller either
// converts it to a bool (compileLogicalValue) or feeds it to a truth test (compileCondition). Its operands are
// themselves read only for their truth, so they compile as conditions.
func (c *Compiler) compileLogical(node *expression.Binary) (err error) {
	// left side term
	if err = c.compileCondition(node.LHS); err != nil {
		return err
	}

	// jump position
	var jumpPos int
	if node.Token == tokens.LAnd {
		jumpPos, err = c.emit(node, NewAndJump(0))
	} else {
		jumpPos, err = c.emit(node, NewOrJump(0))
	}
	if err != nil {
		return err
	}

	// right side term
	if err = c.compileCondition(node.RHS); err != nil {
		return err
	}

	return c.changeJumpAddr(jumpPos, len(c.currentInstructions()))
}

// compileFallback compiles the absence fallback a ?? b: a, kept when it is not undefined (JumpDefined with JumpKeep),
// else popped and b evaluated in its place — b only then.
func (c *Compiler) compileFallback(node *expression.Binary) error {
	if err := c.CompileNode(node.LHS); err != nil {
		return err
	}
	jump, err := c.emitAt(node, node.TokenPos, NewJumpDefinedKeep(0))
	if err != nil {
		return err
	}
	if err := c.CompileNode(node.RHS); err != nil {
		return err
	}
	return c.changeJumpAddr(jump, len(c.currentInstructions()))
}

func (c *Compiler) compileConditionalExpr(node *expression.Conditional) (err error) {
	if err = c.compileCondition(node.Cond); err != nil {
		return err
	}

	// first jump placeholder
	jumpPos1, err := c.emit(node, NewJumpFalsy(0))
	if err != nil {
		return err
	}
	c.moduleAsValue = true // a branch answers a value: a module there is passed on
	if err = c.CompileNode(node.Then); err != nil {
		return err
	}

	// second jump placeholder
	jumpPos2, err := c.emit(node, NewJump(0))
	if err != nil {
		return err
	}

	// update first jump offset
	curPos := len(c.currentInstructions())
	if err = c.changeJumpAddr(jumpPos1, curPos); err != nil {
		return err
	}
	c.moduleAsValue = true // a branch answers a value: a module there is passed on
	if err = c.CompileNode(node.Else); err != nil {
		return err
	}

	// update second jump offset
	curPos = len(c.currentInstructions())
	if err = c.changeJumpAddr(jumpPos2, curPos); err != nil {
		return err
	}

	return nil
}

func (c *Compiler) compileIdentifier(node *expression.Identifier, read, asValue bool) (err error) {
	symbol, _, ok := c.symbolTable.Resolve(node.Name, false)
	if !ok {
		if sym := c.enumSymbol(node.Name); sym != nil {
			return c.enumValueError(node, sym, asValue) // `x := rounding`: a registered enum's name is no value
		}
		return c.unresolvedError(node, node.Name)
	}
	if symbol.Scope == ScopeAlias && symbol.Enum != nil {
		return c.enumValueError(node, symbol, asValue) // `x := status`: an enum's name is no value
	}
	if symbol.Scope == ScopeAlias {
		return c.aliasValueError(node, symbol, false)
	}
	if c.laterParams != nil && slices.Contains(c.laterParams, symbol) {
		return c.laterParamError(node, symbol)
	}
	if symbol.Module != nil && !read && c.checksLiterals() {
		return c.moduleUseError(node, node.Name, symbol.Module.key, asValue) // f(m), [m], m == n, len(m), …
	}

	switch symbol.Scope {
	case ScopeGlobal:
		_, err = c.emit(node, NewLoadGlobal(symbol.Index))
	case ScopeLocal:
		_, err = c.emit(node, NewLoadLocal(symbol.Index))
	case ScopeBuiltin:
		_, err = c.emit(node, NewLoadBuiltinFunction(symbol.Index))
	case ScopeFree:
		_, err = c.emit(node, NewLoadFree(symbol.Index))
	}
	if err != nil {
		return err
	}

	return nil
}

// compileRangeExpr compiles a bare range literal ("low..high" / "low..high:step") — a language construct, not a
// reference to the identifier "range". Unlike a hand-written range(...) call, it deliberately does NOT go through
// c.symbolTable.Resolve, so it is immune to a local `range := ...` reassignment — the same way a "b\"...\"" bytes
// literal never references the identifier "byte" and so can't be affected by reassigning byte(). It still calls the
// exact same underlying builtin as range(...) (found via BuiltinSymbols, which holds the original pre-shadowing
// bindings), so any future extension of range() — e.g. non-int argument types — applies to both forms automatically;
// there is exactly one implementation of range construction, just two ways to reach it.
func (c *Compiler) compileRangeExpr(node *expression.Range) (err error) {
	for _, e := range []ast.Expression{node.Low, node.High, node.Step} {
		if e != nil && isBarePlaceholder(e) {
			return c.errorHint(errs.KindMisplaced, e, "write a lambda, or a slice x[lo:hi] with the placeholder as its bound",
				"a placeholder cannot stand inside a range (lo..hi, lo..hi:step)")
		}
	}
	sym, ok := c.symbolTable.ResolveBuiltin("range")
	if !ok {
		return c.errorf(errs.KindUndefinedVariable, node, "unresolved reference 'range'")
	}
	if _, err = c.emit(node, NewLoadBuiltinFunction(sym.Index)); err != nil {
		return err
	}
	if err = c.CompileNode(node.Low); err != nil {
		return err
	}
	if err = c.CompileNode(node.High); err != nil {
		return err
	}
	numArgs := 2
	if node.Step != nil {
		if err = c.CompileNode(node.Step); err != nil {
			return err
		}
		numArgs = 3
	}
	_, err = c.emit(node, NewCallFunction(numArgs, false))
	return err
}

func (c *Compiler) compileSliceExpr(node *expression.Slice) (err error) {
	if err = c.CompileNode(node.Expr); err != nil {
		return err
	}
	if node.Low != nil {
		if err = c.CompileNode(node.Low); err != nil {
			return err
		}
	} else {
		_, err = c.emit(node, NewPushUndefined())
		if err != nil {
			return err
		}
	}
	if node.High != nil {
		if err = c.CompileNode(node.High); err != nil {
			return err
		}
	} else {
		_, err = c.emit(node, NewPushUndefined())
		if err != nil {
			return err
		}
	}
	if node.Step != nil {
		if err = c.CompileNode(node.Step); err != nil {
			return err
		}
		_, err = c.emitAt(node, node.LBrack, NewSliceStepFlags(sliceSoftFlags(node)))
		if err != nil {
			return err
		}
	} else {
		_, err = c.emitAt(node, node.LBrack, NewSliceFlags(sliceSoftFlags(node)))
		if err != nil {
			return err
		}
	}

	return nil
}

// sliceSoftFlags answers the Op1 flags of a slice's soft bounds, x[?lo:?hi].
func sliceSoftFlags(node *expression.Slice) uint8 {
	var flags uint8
	if node.SoftLow {
		flags |= bc.SliceSoftLow
	}
	if node.SoftHigh {
		flags |= bc.SliceSoftHigh
	}
	return flags
}

// compileFunctionExpr compiles a function literal named name — its static path, "" for an anonymous one.
func (c *Compiler) compileFunctionExpr(node *expression.Function, name string) (err error) {
	if c.recordNames {
		c.funcNames[node] = name
	} else if n, ok := c.funcNames[node]; ok {
		name = n // the name the AST as written gives it (see validatePreOptimization)
	}

	c.enterScope()

	// A function literal may itself appear inside an if/for-init expression, e.g.:
	//    `if f := func() { x := 1; x := 2 }(); ...`
	// Its own body is an unrelated scope, so compilingInit must not leak into it and suppress a genuine redeclaration
	// there.
	savedCompilingInit, savedLaterParams, savedLaterResults, savedResultValue, savedResults :=
		c.compilingInit, c.laterParams, c.laterResults, c.resultValue, c.results
	c.compilingInit, c.laterParams, c.laterResults, c.resultValue = false, nil, nil, false
	info := core.FuncInfo{Name: name, Loc: c.loc(node.Pos())}
	c.results = &funcResults{decl: node.Type.Results, fname: info.DisplayName()}
	defer func() {
		c.compilingInit, c.laterParams, c.laterResults, c.resultValue, c.results =
			savedCompilingInit, savedLaterParams, savedLaterResults, savedResultValue, savedResults
	}()

	// A name appears once per parameter list ('_' may repeat); a variadic rest counts as a parameter.
	seen := make(map[string]bool, len(node.Type.Params.List))
	for _, p := range node.Type.Params.List {
		if p.Name == "_" {
			continue
		}
		if seen[p.Name] {
			return c.errorf(errs.KindDuplicateName, p, "'%s' used more than once in parameters", p.Name)
		}
		seen[p.Name] = true
	}

	params := make([]*Symbol, len(node.Type.Params.List))
	var paramChecks []int // nil: no parameter is typed
	for i, p := range node.Type.Params.List {
		s := c.symbolTable.Define(p.Name)
		s.LocalAssigned = true // function arguments is not assigned directly.
		params[i] = s

		// a typed parameter: the VM checks the argument at the call (ParamChecks), and a store in the body or its
		// default is checked as a variable's — a rest's checks each extra argument, its variable holds the array
		d := node.Type.Params.Param(i)
		if d.Type == nil || d.Type.IsAny() {
			continue
		}
		ts, err := c.typeSetOf(d.Type, d.Soft)
		if err != nil {
			return c.typeSetError(errs.KindInvalidTypeExpression, d.Type, err, "%s", err.Error())
		}
		if node.Type.Params.VarArgs && i == len(node.Type.Params.List)-1 {
			ts.Soft = false // a rest takes no '?': each extra argument is a value
			s.Rest = true   // the variable: an array whose elements are each checked, at every store
		}
		s.Type = ts
		if paramChecks == nil {
			paramChecks = make([]int, len(node.Type.Params.List))
			for j := range paramChecks {
				paramChecks[j] = -1
			}
		}
		site := core.StoreSite{Form: core.StoreArgument, Func: c.results.fname, Name: p.Name}
		paramChecks[i] = c.sb.AddTypeCheck(core.TypeCheck{Set: *ts, Site: site})
	}

	// Named results: locals right after the parameters (FunctionProto.NamedResultSlot), in order. Each starts
	// undefined (locals start as undefined) or with its value (compileResultValues), can be referenced and assigned
	// by name in the body, and is answered by a bare `return`, the end of the body and a recovered raise — one as
	// is, several as an array.
	if len(node.Type.Results) > maxResults {
		return c.errorf(errs.KindLimitExceeded, node, "too many function results: %d (max: %d)", len(node.Type.Results), maxResults)
	}
	numParams := len(params)
	for _, r := range node.Type.Results {
		if r.Name == nil {
			continue
		}
		rn := r.Name.Name
		if rn == "_" {
			return c.errorf(errs.KindInvalidName, r.Name, "named result cannot be '_'")
		}
		// Disallow shadowing parameters and another result.
		for _, p := range node.Type.Params.List {
			if p.Name == rn {
				return c.errorf(errs.KindDuplicateName, r.Name, "named result %q conflicts with parameter name", rn)
			}
		}
		for _, other := range c.results.named {
			if other.Name == rn {
				return c.errorf(errs.KindDuplicateName, r.Name, "named result %q declared twice", rn)
			}
		}
		s := c.symbolTable.Define(rn)
		s.LocalAssigned = true
		if !r.Type.IsAny() {
			// a typed named result: every store into it is checked, as a result's ("(f) result r expects …")
			ts, err := c.typeSetOf(r.Type, r.Soft)
			if err != nil {
				return c.typeSetError(errs.KindInvalidTypeExpression, r.Type, err, "%s", err.Error())
			}
			s.Type, s.Result = ts, c.results.fname
			if r.Value == nil && !r.Soft {
				// a bare typed named result starts undefined: what the function answers is checked then
				s.Unset = true
				site := core.StoreSite{Form: core.StoreResult, Func: c.results.fname, Name: rn}
				idx := c.sb.AddTypeCheck(core.TypeCheck{Set: *ts, Site: site})
				c.results.answers = append(c.results.answers, NewCheckResult(len(c.results.named), idx))
			}
		}
		if s.Index != numParams+len(c.results.named) {
			return c.errorf(errs.KindInternal, node, "internal error: named result %q in local slot %d, expected %d", rn, s.Index,
				numParams+len(c.results.named))
		}
		c.results.named = append(c.results.named, s)
	}
	params = append(params, c.results.named...) // a default may not read them either
	if err := c.resultChecks(node.Type); err != nil {
		return err
	}

	numOptional, err := c.compileDefaults(node.Type.Params, params)
	if err != nil {
		return err
	}
	if err = c.compileResultValues(node.Type); err != nil {
		return err
	}

	if err = c.CompileNode(node.Body); err != nil {
		return err
	}
	if err = c.compileFunctionEnd(node); err != nil {
		return err
	}

	// code optimization
	if err := c.optimizeFunc(node); err != nil {
		return err
	}

	freeSymbols := c.symbolTable.FreeSymbols()
	numLocals := c.symbolTable.MaxSymbols()
	instructions, sourceMap := c.leaveScope()

	for _, s := range freeSymbols {
		switch s.Scope {
		case ScopeLocal:
			if !s.LocalAssigned {
				// Here, the closure is capturing a local variable that's
				// not yet assigned its value. One example is a local
				// recursive function:
				//
				//   func() {
				//     foo := func(x) {
				//       // ..
				//       return foo(x-1)
				//     }
				//   }
				//
				// which translate into
				//
				//   0000 GETL    0
				//   0002 CLOSURE ?     1
				//   0006 DEFL    0
				//
				// . So the local variable (0) is being captured before
				// it's assigned the value.
				//
				// Solution is to transform the code into something like
				// this:
				//
				//   func() {
				//     foo := undefined
				//     foo = func(x) {
				//       // ..
				//       return foo(x-1)
				//     }
				//   }
				//
				// that is equivalent to
				//
				//   0000 NULL
				//   0001 DEFL    0
				//   0003 GETL    0
				//   0005 CLOSURE ?     1
				//   0009 SETL    0
				//
				_, err = c.emit(node, NewPushUndefined())
				if err != nil {
					return err
				}
				_, err = c.emit(node, NewDefineLocal(s.Index))
				if err != nil {
					return err
				}
				s.LocalAssigned = true
			}
			_, err = c.emit(node, NewLoadLocalPtr(s.Index))
			if err != nil {
				return err
			}
		case ScopeFree:
			_, err = c.emit(node, NewLoadFreePtr(s.Index))
			if err != nil {
				return err
			}
		}
	}

	l := len(node.Type.Params.List)
	if l > maxParams {
		return c.errorf(errs.KindLimitExceeded, node, "too many function parameters: %d (max: %d)", l, maxParams)
	}
	sig, err := parameterSignature(node.Type.Params)
	if err != nil {
		return c.errorf(errs.KindInternal, node, "internal error: parameter list %s: %v", node.Type.Params.String(), err)
	}
	cf := core.CompiledFunction{FunctionProto: &core.FunctionProto{
		Instructions:  instructions,
		SourceMap:     sourceMap,
		NumLocals:     numLocals,
		MaxStack:      ComputeMaxStack(instructions),
		NumParameters: l,
		NumOptional:   numOptional,
		NamedResults:  len(c.results.named),
		VarArgs:       node.Type.Params.VarArgs,
		Info:          core.FuncInfo{Name: name, Loc: info.Loc, Sig: sig, Result: resultsText(node.Type)},
		ParamChecks:   paramChecks,
	}}
	if len(freeSymbols) > maxFreeVars {
		return c.errorf(errs.KindLimitExceeded, node, "too many captured variables: %d (max: %d)", len(freeSymbols), maxFreeVars)
	}
	if len(freeSymbols) > 0 {
		i := c.addStaticCompiledFunction(cf)
		_, err = c.emit(node, NewMakeClosure(i, len(freeSymbols)))
		if err != nil {
			return err
		}
	} else {
		i := c.addStaticCompiledFunction(cf)
		_, err = c.emit(node, NewLoadStaticCompiledFunction(i))
		if err != nil {
			return err
		}
	}

	return nil
}

// bodySignature is the signature of a body the VM calls with no arguments: the main script and a module's body.
var bodySignature = core.MustSignature("()")

// compileDefaults compiles the prologue of a function whose parameters are params (their symbols, in order; the
// named result's last when there is one) and answers the count of its optional parameters. An omitted argument
// reaches the callee as undefined (the VM fills it); then, in parameter order:
//
//   - `x = d` stores d when the call omitted the argument (JumpPassed skips it otherwise), so an explicit undefined
//     is what x holds;
//   - `?x = d` stores d when x is undefined — omitted or passed undefined alike (JumpDefined);
//   - `?x` holds what was passed, undefined when omitted: no code.
//
// A default is evaluated at each call that needs it and may read the parameters before it; reading its own or a
// later one (or the named result) is a compile error — its value is not set yet.
func (c *Compiler) compileDefaults(list *expression.Identifiers, params []*Symbol) (numOptional int, err error) {
	for i := range list.List {
		if list.VarArgs && i == len(list.List)-1 {
			break // the rest is never optional
		}
		d := list.Param(i)
		if !d.Soft && d.Default == nil {
			continue
		}
		numOptional++
		if d.Default == nil {
			continue
		}
		var skip int
		if d.Soft {
			if _, err = c.emit(d.Default, NewLoadLocal(params[i].Index)); err != nil {
				return 0, err
			}
			skip, err = c.emit(d.Default, NewJumpDefined(0, 0))
		} else {
			skip, err = c.emit(d.Default, NewJumpPassed(i, 0))
		}
		if err != nil {
			return 0, err
		}
		c.laterParams, c.laterResults = params[i:], params[len(list.List):]
		err = c.compileStoredValue(params[i], d.Default)
		c.laterParams, c.laterResults = nil, nil
		if err != nil {
			return 0, err
		}
		if _, err = c.emit(d.Default, NewStoreLocal(params[i].Index)); err != nil {
			return 0, err
		}
		if err = c.changeJumpAddr(skip, len(c.currentInstructions())); err != nil {
			return 0, err
		}
	}
	return numOptional, nil
}

// laterParamError refuses a default that reads sym — its own parameter (c.laterParams[0]), a later one or a named
// result (c.laterResults) — or a named result's value that reads its own result or a later one: its value is not set
// when the default or the value runs. The parameter list is one scope, so the name is that slot even where a variable
// outside the function has it too; the message then says so, and the hint renames the slot, after which the default
// reads the outer variable.
func (c *Compiler) laterParamError(node ast.Node, sym *Symbol) error {
	rule := "a default may read only the parameters before it"
	name := sym.Name
	what := "parameter " + name + ", declared after this default"
	switch {
	case c.resultValue:
		rule = "a result's value may read only the parameters and the results before it"
		what = "named result " + name + ", declared after this value"
		if sym == c.laterParams[0] {
			what = "named result " + name + " itself"
		}
	case sym == c.laterParams[0]:
		what = "parameter " + name + " itself"
	case slices.Contains(c.laterResults, sym):
		what = "named result " + name + ", set only when the body runs"
	}
	outer := c.symbolTable.DefinedOutside(name)
	if outer == nil || outer.Scope == ScopeAlias { // an outer type alias is no value to read
		return c.errorf(errs.KindForwardReference, node, "%s: '%s' here is the %s", rule, name, what)
	}
	other := "outer " + name
	if outer.Scope == ScopeBuiltin {
		other = "builtin " + name
	}
	slot := "parameter"
	if slices.Contains(c.laterResults, sym) {
		slot = "result"
	}
	h := hint.Fit("rename the " + slot + " " + name + " to read the " + other + " here")
	return c.errorHint(errs.KindForwardReference, node, h, "'%s' here is the %s, not the %s: %s", name, what, other, rule)
}

// funcResults is the result declaration of the function being compiled: the results as written, the symbols of
// the named ones (none when they are unnamed), the function's display name (a refusal's), the store check of each
// typed unnamed result, and whether it declares no return value (`func(a) undefined`).
type funcResults struct {
	decl    []*expression.Result
	named   []*Symbol
	fname   string
	checks  []*resultCheck // per result: nil for an untyped one (`any`) and for a named one (its symbol's)
	noValue bool
	answers []bc.Instruction // the CheckResult of each bare typed named result (`int r`), run when the function answers
}

// emitAnswerChecks emits the checks of the bare typed named results, before the function answers them at pos.
func (c *Compiler) emitAnswerChecks(node ast.Node, pos core.Pos) error {
	for _, in := range c.results.answers {
		if _, err := c.emitAt(node, pos, in); err != nil {
			return err
		}
	}
	return nil
}

// resultCheck is the declared type of an unnamed result and its store check in the static pool.
type resultCheck struct {
	set   core.TypeSet
	site  core.StoreSite
	index int
}

// unnamedResultSite is the site a refused store into unnamed result i of k names: the function, and in a list
// (k ≥ 2) the result's 1-based position — `(f) result 2 expects …`; one unnamed result is `(f) result expects …`.
func unnamedResultSite(fname string, i, k int) core.StoreSite {
	site := core.StoreSite{Form: core.StoreResult, Func: fname}
	if k > 1 {
		site.Name = strconv.Itoa(i + 1)
	}
	return site
}

// resultChecks fills c.results with the checks of ft's typed unnamed results — `func(a) int`, `func(a) int, any` —
// and the no-return-value declaration `func(a) undefined`.
func (c *Compiler) resultChecks(ft *expression.FunctionType) error {
	c.results.checks = make([]*resultCheck, len(ft.Results))
	for i, r := range ft.Results {
		if r.Name != nil || r.Type.IsAny() {
			continue
		}
		if len(r.Type.Names) == 1 && r.Type.Names[0].Name == "undefined" {
			c.results.noValue = true
			continue
		}
		ts, err := c.typeSetOf(r.Type, false)
		if err != nil {
			return c.typeSetError(errs.KindInvalidTypeExpression, r.Type, err, "%s", err.Error())
		}
		site := unnamedResultSite(c.results.fname, i, len(ft.Results))
		c.results.checks[i] = &resultCheck{set: *ts, site: site, index: c.sb.AddTypeCheck(core.TypeCheck{Set: *ts, Site: site})}
	}
	return nil
}

// compileStoredValue compiles e — the value stored into the variable sym, a parameter's default or a named result's
// value — and, for a typed sym, the store's check: a constant accepted converted is pushed converted, a store the
// compiler proves refused is a compile error, one it proves exact needs no check (staticStore).
func (c *Compiler) compileStoredValue(sym *Symbol, e ast.Expression) error {
	if sym.Type == nil {
		return c.CompileNode(e)
	}
	if done, err := c.compileConvertedConstant(*sym.Type, e); err != nil || done {
		return err
	}
	if err := c.CompileNode(e); err != nil {
		return err
	}
	exact, err := c.staticStore(*sym.Type, symbolSite(sym), e, e)
	if err != nil || exact {
		return err
	}
	return c.emitTypeCheck(e, sym, 0, false)
}

// compileResultValue compiles e — the value `return` (at) stores into result i — with the store's check when the
// result is typed (compileStoredValue's rules, a refusal at the return); the check of a value that is not on top of the stack (`return a, b`: all are
// evaluated first) is emitted later, at depth, by emitResultCheck. It answers whether a check is still needed.
func (c *Compiler) compileResultValue(i int, e ast.Expression, at ast.Node) (check bool, err error) {
	set, site, ok := c.resultType(i)
	if !ok {
		return false, c.CompileNode(e)
	}
	if done, err := c.compileConvertedConstant(set, e); err != nil || done {
		return false, err
	}
	if err := c.CompileNode(e); err != nil {
		return false, err
	}
	exact, err := c.staticStore(set, site, e, at)
	return !exact, err
}

// resultType answers the declared type of result i and the site its refusal names; false for an untyped result.
func (c *Compiler) resultType(i int) (core.TypeSet, core.StoreSite, bool) {
	if c.results == nil || i >= len(c.results.decl) {
		return core.TypeSet{}, core.StoreSite{}, false
	}
	if len(c.results.named) > 0 {
		sym := c.results.named[i]
		if sym.Type == nil {
			return core.TypeSet{}, core.StoreSite{}, false
		}
		return *sym.Type, symbolSite(sym), true
	}
	if rc := c.results.checks[i]; rc != nil {
		return rc.set, rc.site, true
	}
	return core.TypeSet{}, core.StoreSite{}, false
}

// emitResultCheck emits the check of the value stored into result i, depth slots below the top of the stack.
func (c *Compiler) emitResultCheck(node ast.Node, i int, depth int) error {
	if len(c.results.named) > 0 {
		return c.emitTypeCheck(node, c.results.named[i], depth, false)
	}
	rc := c.results.checks[i]
	if rc == nil {
		return nil
	}
	_, err := c.emit(node, NewCheckType(depth, rc.index, false))
	return err
}

// compileFunctionEnd compiles what reaching the end of node's body answers, when it is not a plain return of the
// named results or undefined: bare typed named results are checked (CheckResult) before the return that answers
// them; several unnamed results raise (NoResults); one unnamed typed result checks the undefined the end answers — a
// certain refusal (NoResults with the result's check). The instructions stay where no statement reaches them: a raise
// a deferred function recovers resumes the function there (VM.tryRecover). Only an empty body is refused at compile
// time (checkEmptyBody); any other end is checked when the function answers.
func (c *Compiler) compileFunctionEnd(node *expression.Function) error {
	k := len(node.Type.Results)
	if len(c.results.answers) > 0 {
		// bare typed named results: checked when the end answers them (and where a recovered raise resumes)
		if err := c.emitAnswerChecks(node.Body, node.Body.RBrace); err != nil {
			return err
		}
		_, err := c.emitAt(node.Body, node.Body.RBrace, NewReturn(false))
		return err
	}
	if k == 0 || len(c.results.named) > 0 {
		return nil
	}
	var in bc.Instruction
	switch {
	case k > 1:
		in = NewNoResults(k)
	case c.results.checks[0] != nil:
		in = NewNoResultsTyped(c.results.checks[0].index)
	default:
		return nil // `any`, `undefined`: the end answers undefined
	}
	_, err := c.emitAt(node.Body, node.Body.RBrace, in)
	return err
}

// compileResultValues compiles the values of the named results that declare one (`any r = a * 2`), in order, after
// the parameters' prologue: evaluated at each call, each may read the parameters and the results before it; reading
// its own result or a later one is a compile error, as a default's reading a later parameter is.
func (c *Compiler) compileResultValues(ft *expression.FunctionType) error {
	for i, r := range ft.Results {
		if r.Value == nil {
			continue
		}
		c.laterParams, c.laterResults, c.resultValue = c.results.named[i:], c.results.named[i:], true
		err := c.compileStoredValue(c.results.named[i], r.Value)
		c.laterParams, c.laterResults, c.resultValue = nil, nil, false
		if err != nil {
			return err
		}
		if _, err = c.emit(r.Value, NewStoreLocal(c.results.named[i].Index)); err != nil {
			return err
		}
	}
	return nil
}

// resultsText answers a function's result declaration as its descriptor shows it (FuncInfo.Result): as written, a
// value by the text the parser read ("any q, any r = a * 2"); "" when none is declared.
func resultsText(ft *expression.FunctionType) string {
	if len(ft.Results) == 0 {
		return ""
	}
	list := make([]string, len(ft.Results))
	for i, r := range ft.Results {
		list[i] = r.Text()
	}
	return strings.Join(list, ", ")
}

// parameterSignature builds a function literal's signature from its parameter list, spelled as the script author
// wrote it: "()", "(a, b)", "(a, ...rest)", "(_, _)", "(any a, ?b, c = a * 2)". A bare-placeholder lambda (`_ + 1`)
// is spelled with the blanks the author wrote, not the parameter names the desugaring generated. The template goes
// through core.ParseSignature, so a parameter list it refuses is a compiler defect, answered as an error.
func parameterSignature(params *expression.Identifiers) (core.Signature, error) {
	var b strings.Builder
	b.WriteByte('(')
	for i, p := range params.List {
		if i > 0 {
			b.WriteString(", ")
		}
		d := params.Param(i)
		if d.Type != nil {
			b.WriteString(d.Type.String())
			b.WriteByte(' ')
		}
		if params.VarArgs && i == len(params.List)-1 {
			b.WriteString("...")
		}
		if d.Soft {
			b.WriteByte('?')
		}
		if isPlaceholderParam(p.Name) {
			b.WriteByte('_')
		} else {
			b.WriteString(p.Name)
		}
		if d.Default != nil {
			b.WriteString(" = ")
			b.WriteString(defaultText(d))
		}
	}
	b.WriteByte(')')
	return core.ParseSignature(b.String())
}

// defaultText answers a default as the template quotes it: the text the parser read from the source as written
// (expression.Param.DefaultText), the rendering only for a tree built without one.
func defaultText(d expression.Param) string {
	if d.DefaultText == "" {
		return d.Default.String()
	}
	return d.DefaultText
}

// moduleAllowed is the compile-time grant: every module after AllowAllModules, the named ones when a set was
// given, otherwise only the pure ones.
func (c *Compiler) moduleAllowed(def *core.ModuleDef) bool {
	switch {
	case c.allowAll:
		return true
	case c.allowedModules != nil:
		return c.allowedModules.Contains(def.Name)
	default:
		return def.Pure
	}
}

func (c *Compiler) compileImportExpr(node *expression.Import, read, asValue bool) (err error) {
	if node.ModuleName == "" {
		return c.errorf(errs.KindModuleNotFound, node, "empty module name")
	}
	if _, ok := core.LookupModule(node.ModuleName); ok {
		if err := c.builtinCollision(node); err != nil {
			return err
		}
	}
	if !read && c.checksLiterals() {
		if key := c.importKey(node); key != "" {
			return c.moduleUseError(node, node.ModuleName, key, asValue) // f(import("math")): a module is no value
		}
	}

	if def, ok := core.LookupModule(node.ModuleName); ok { // builtin module
		if !c.moduleAllowed(def) {
			return c.errorHint(errs.KindModuleNotAllowed, node, core.ModuleGrantHint(node.ModuleName, false)(), "module '%s' is not allowed to import", node.ModuleName)
		}

		_, err = c.emit(node, NewImportBuiltinModule(int(def.Type)))
		if err != nil {
			return err
		}
		c.addImport(def.Type)
	} else {
		m, err := c.loadSourceModule(node)
		if err != nil {
			return err
		}
		// the first import in a run runs the body and caches the module; every later one answers the cached module
		if m.slot > math.MaxUint16 {
			return c.errorf(errs.KindLimitExceeded, node, "too many source modules: %d", m.slot+1)
		}
		i := c.addStaticCompiledFunction(m.body)
		if _, err = c.emit(node, NewImportModule(m.slot, i)); err != nil {
			return err
		}
		if _, err = c.emit(node, NewCallFunction(0, false)); err != nil {
			return err
		}
		if _, err = c.emit(node, NewStoreModule(m.slot)); err != nil {
			return err
		}
	}

	return nil
}

func (c *Compiler) compileForStmt(stmt *statement.For) (err error) {
	c.symbolTable = c.symbolTable.Fork(true)
	defer func() {
		c.symbolTable = c.symbolTable.Parent(false)
	}()

	// init statement
	if stmt.Init != nil {
		c.compilingInit = true
		err = c.CompileNode(stmt.Init)
		c.compilingInit = false
		if err != nil {
			return err
		}
	}

	// pre-condition position
	preCondPos := len(c.currentInstructions())

	// condition expression
	postCondPos := -1
	if stmt.Cond != nil {
		if err := c.compileCondition(stmt.Cond); err != nil {
			return err
		}
		// condition jump position
		postCondPos, err = c.emit(stmt, NewJumpFalsy(0))
		if err != nil {
			return err
		}
	}

	// enter loop
	loop := c.enterLoop()

	// body statement
	if err = c.CompileNode(stmt.Body); err != nil {
		c.leaveLoop()
		return err
	}

	c.leaveLoop()

	// post-body position
	postBodyPos := len(c.currentInstructions())

	// post statement
	if stmt.Post != nil {
		if err = c.CompileNode(stmt.Post); err != nil {
			return err
		}
	}
	if _, err = c.emit(stmt, NewAbortCheck()); err != nil {
		return err
	}

	// back to condition
	if _, err = c.emit(stmt, NewJump(preCondPos)); err != nil {
		return err
	}

	// post-statement position
	postStmtPos := len(c.currentInstructions())
	if postCondPos >= 0 {
		if err = c.changeJumpAddr(postCondPos, postStmtPos); err != nil {
			return err
		}
	}

	// update all break/continue jump positions
	for _, pos := range loop.Breaks {
		if err = c.changeJumpAddr(pos, postStmtPos); err != nil {
			return err
		}
	}
	for _, pos := range loop.Continues {
		if err = c.changeJumpAddr(pos, postBodyPos); err != nil {
			return err
		}
	}

	return nil
}

func (c *Compiler) compileForInStmt(stmt *statement.ForIn) error {
	// A name appears once per binding list ('_' may repeat); the single-variable form pads the other with '_'.
	if k := stmt.Key.String(); k != "_" && k == stmt.Value.String() {
		return c.errorf(errs.KindDuplicateName, stmt.Value, "'%s' used more than once in for-in", k)
	}

	c.symbolTable = c.symbolTable.Fork(true)
	defer func() {
		c.symbolTable = c.symbolTable.Parent(false)
	}()

	// for-in statement is compiled like following:
	//
	//   for :it := iterator(iterable); :it.next();  {
	//     k, v := :it.get()  // DEFINE operator
	//
	//     ... body ...
	//   }
	//
	// ":it" is a local variable but it will not conflict with other user variables
	// because character ":" is not allowed in the variable names.

	// init
	//   :it = iterator(iterable)
	if sym := c.enumNamed(stmt.Iterable); sym != nil && !stmt.Solo {
		return c.enumForInError(stmt, sym) // for name, e in status: one name, the element
	}
	itSymbol := c.symbolTable.Define(":it")
	if ok, err := c.compileEnumOperand(stmt.Iterable); err != nil { // for e in status
		return err
	} else if !ok {
		if err := c.CompileNode(stmt.Iterable); err != nil {
			return err
		}
	}
	if _, err := c.emit(stmt, NewIterInit()); err != nil {
		return err
	}
	if itSymbol.Scope == ScopeGlobal {
		if _, err := c.emit(stmt, NewStoreGlobal(itSymbol.Index)); err != nil {
			return err
		}
	} else {
		if _, err := c.emit(stmt, NewDefineLocal(itSymbol.Index)); err != nil {
			return err
		}
	}

	// pre-condition position
	preCondPos := len(c.currentInstructions())

	// condition
	//   IterNext(:it)
	if itSymbol.Scope == ScopeGlobal {
		if _, err := c.emit(stmt, NewLoadGlobal(itSymbol.Index)); err != nil {
			return err
		}
	} else {
		if _, err := c.emit(stmt, NewLoadLocal(itSymbol.Index)); err != nil {
			return err
		}
	}
	if _, err := c.emit(stmt, NewIterNext()); err != nil {
		return err
	}

	// condition jump position
	postCondPos, err := c.emit(stmt, NewJumpFalsy(0))
	if err != nil {
		return err
	}

	// enter loop
	loop := c.enterLoop()

	// the declared types of the names (`for i, string s in xs`): each step's store is checked
	keyType, err := c.forInType(stmt.KeyDecl)
	if err != nil {
		return c.typeSetError(errs.KindInternal, stmt.Key, err, "internal error: %v", err)
	}
	valueType, err := c.forInType(stmt.ValueDecl)
	if err != nil {
		return c.typeSetError(errs.KindInternal, stmt.Value, err, "internal error: %v", err)
	}

	// assign key variable
	if stmt.Key.String() != "_" {
		keySymbol := c.symbolTable.Define(stmt.Key.String())
		keySymbol.Type = keyType
		if itSymbol.Scope == ScopeGlobal {
			if _, err := c.emit(stmt, NewLoadGlobal(itSymbol.Index)); err != nil {
				return err
			}
		} else {
			if _, err := c.emit(stmt, NewLoadLocal(itSymbol.Index)); err != nil {
				return err
			}
		}
		if _, err := c.emit(stmt, NewIterKey()); err != nil {
			return err
		}
		if err := c.emitTypeCheck(stmt.Key, keySymbol, 0, false); err != nil {
			return err
		}
		if keySymbol.Scope == ScopeGlobal {
			if _, err := c.emit(stmt, NewStoreGlobal(keySymbol.Index)); err != nil {
				return err
			}
		} else {
			keySymbol.LocalAssigned = true
			if _, err := c.emit(stmt, NewDefineLocal(keySymbol.Index)); err != nil {
				return err
			}
		}
	}

	// assign value variable
	if stmt.Value.String() != "_" {
		valueSymbol := c.symbolTable.Define(stmt.Value.String())
		valueSymbol.Type = valueType
		if itSymbol.Scope == ScopeGlobal {
			if _, err := c.emit(stmt, NewLoadGlobal(itSymbol.Index)); err != nil {
				return err
			}
		} else {
			if _, err := c.emit(stmt, NewLoadLocal(itSymbol.Index)); err != nil {
				return err
			}
		}
		if stmt.Solo {
			// the single-variable form binds the ELEMENT (the key on a map)
			if _, err := c.emit(stmt, NewIterElem()); err != nil {
				return err
			}
		} else if _, err := c.emit(stmt, NewIterValue()); err != nil {
			return err
		}
		if err := c.emitTypeCheck(stmt.Value, valueSymbol, 0, false); err != nil {
			return err
		}
		if valueSymbol.Scope == ScopeGlobal {
			if _, err := c.emit(stmt, NewStoreGlobal(valueSymbol.Index)); err != nil {
				return err
			}
		} else {
			valueSymbol.LocalAssigned = true
			if _, err := c.emit(stmt, NewDefineLocal(valueSymbol.Index)); err != nil {
				return err
			}
		}
	}

	// body statement
	if err := c.CompileNode(stmt.Body); err != nil {
		c.leaveLoop()
		return err
	}

	c.leaveLoop()

	// post-body position
	postBodyPos := len(c.currentInstructions())
	if _, err = c.emit(stmt, NewAbortCheck()); err != nil {
		return err
	}

	// back to condition
	if _, err := c.emit(stmt, NewJump(preCondPos)); err != nil {
		return err
	}

	// post-statement position
	postStmtPos := len(c.currentInstructions())
	if err := c.changeJumpAddr(postCondPos, postStmtPos); err != nil {
		return err
	}

	// update all break/continue jump positions
	for _, pos := range loop.Breaks {
		if err := c.changeJumpAddr(pos, postStmtPos); err != nil {
			return err
		}
	}
	for _, pos := range loop.Continues {
		if err := c.changeJumpAddr(pos, postBodyPos); err != nil {
			return err
		}
	}

	return nil
}

func (c *Compiler) compileIfStmt(node *statement.If) (err error) {
	// open new symbol table for the statement
	c.symbolTable = c.symbolTable.Fork(true)
	defer func() {
		c.symbolTable = c.symbolTable.Parent(false)
	}()

	if node.Init != nil {
		c.compilingInit = true
		err = c.CompileNode(node.Init)
		c.compilingInit = false
		if err != nil {
			return err
		}
	}
	if err = c.compileCondition(node.Cond); err != nil {
		return err
	}

	// first jump placeholder
	jumpPos1, err := c.emit(node, NewJumpFalsy(0))
	if err != nil {
		return err
	}
	if err = c.CompileNode(node.Body); err != nil {
		return err
	}
	if node.Else != nil {
		// second jump placeholder
		jumpPos2, err := c.emit(node, NewJump(0))
		if err != nil {
			return err
		}

		// update first jump offset
		curPos := len(c.currentInstructions())
		if err = c.changeJumpAddr(jumpPos1, curPos); err != nil {
			return err
		}

		// An "else if" chain stores the chained statement directly as node.Else (no wrapping *statement.Block),
		// one Fork shallower than a braced `else { if ... }` would be. Insert a matching synthetic block-fork here so
		// both forms behave identically: the chained if's own init reopens the name (see docs/language.md), rather than
		// being treated as a redeclaration in this if's shared header scope.
		if _, isChainedIf := node.Else.(*statement.If); isChainedIf {
			c.symbolTable = c.symbolTable.Fork(true)
			err = c.CompileNode(node.Else)
			c.symbolTable = c.symbolTable.Parent(false)
		} else {
			err = c.CompileNode(node.Else)
		}
		if err != nil {
			return err
		}

		// update second jump offset
		curPos = len(c.currentInstructions())
		if err = c.changeJumpAddr(jumpPos2, curPos); err != nil {
			return err
		}
	} else {
		// update first jump offset
		curPos := len(c.currentInstructions())
		if err = c.changeJumpAddr(jumpPos1, curPos); err != nil {
			return err
		}
	}

	return nil
}

func (c *Compiler) compileBranchStmt(node *statement.Branch) (err error) {
	switch node.Token {
	case tokens.Break:
		curLoop := c.currentLoop()
		if curLoop == nil {
			return c.errorf(errs.KindMisplaced, node, "break not allowed outside loop")
		}
		pos, err := c.emit(node, NewJump(0))
		if err != nil {
			return err
		}
		curLoop.Breaks = append(curLoop.Breaks, pos)
	case tokens.Continue:
		curLoop := c.currentLoop()
		if curLoop == nil {
			return c.errorf(errs.KindMisplaced, node, "continue not allowed outside loop")
		}
		pos, err := c.emit(node, NewJump(0))
		if err != nil {
			return err
		}
		curLoop.Continues = append(curLoop.Continues, pos)
	default:
		panic(fmt.Errorf("invalid branch statement: %s", node.Token.String()))
	}

	return nil
}

func (c *Compiler) compileBlockStmt(node *statement.Block) (err error) {
	if len(node.Stmts) == 0 {
		return nil
	}

	c.symbolTable = c.symbolTable.Fork(true)
	defer func() {
		c.symbolTable = c.symbolTable.Parent(false)
	}()

	for _, stmt := range node.Stmts {
		if err = c.CompileNode(stmt); err != nil {
			return err
		}
	}

	return nil
}

// compileReturnStmt compiles `return`, `return e`, `return a, b` and `return xs...` against the result declaration
// of the function it is in (c.results):
//
//   - no result declared: `return a, b` answers the array [a, b], `return xs...` a new array of xs's elements;
//     `return e` answers e;
//   - one result: `return e` answers e, never wrapped; a list or a spread is a compile error;
//   - k ≥ 2 results: exactly k values, or one spread whose array must hold k elements (SpreadResults, at run time);
//     named results take the values (all evaluated first, then stored) and a bare return answers them as an array;
//     unnamed ones answer a new array of the values, and a bare return is a compile error;
//   - `undefined` (no return value): any value is a compile error; a bare return answers undefined.
//
// A value stored into a typed result is checked, as any store (compileResultValue): all are evaluated, then every
// check runs before the first is stored. A bare return of one typed unnamed result answers undefined, which it
// refuses: a compile error. A named result's own stores are checked, so answering it needs no check.
func (c *Compiler) compileReturnStmt(node *statement.Return) (err error) {
	if c.moduleName != "" && c.scopeIndex == 0 {
		return c.errorf(errs.KindMisplaced, node, "%s", moduleReturnMsg) // a module's body answers its exports
	}
	if c.symbolTable.Parent(true) == nil {
		return c.errorf(errs.KindMisplaced, node, "return not allowed outside function")
	}

	var k int
	var named []*Symbol
	if c.results != nil {
		k, named = len(c.results.decl), c.results.named
	}
	m := len(node.Results)
	spread := node.Ellipsis.IsValid()
	switch {
	case c.results != nil && c.results.noValue && spread:
		return c.errorf(errs.KindResultCount, node, noValueSpreadMsg)
	case c.results != nil && c.results.noValue && m > 0:
		return c.errorf(errs.KindResultCount, node, noValueReturnMsg, m)
	case k == 1 && m == 0 && len(named) == 0 && c.results.checks[0] != nil:
		return c.errorHint(errs.KindResultCount, node, "return a value: return …", bareTypedReturnMsg, c.results.checks[0].set.String())
	case spread && k == 1:
		return c.errorf(errs.KindResultCount, node, oneResultSpreadMsg)
	case k == 1 && m > 1:
		return c.errorf(errs.KindResultCount, node, oneResultMsg, m)
	case k > 1 && !spread && m == 0 && len(named) == 0:
		return c.errorf(errs.KindResultCount, node, bareUnnamedReturnMsg, k, k)
	case k > 1 && !spread && m > 0 && m != k:
		return c.errorf(errs.KindResultCount, node, resultCountMsg, k, k, m)
	}

	if m == 0 {
		if c.results != nil {
			if err = c.emitAnswerChecks(node, node.Pos()); err != nil {
				return err
			}
		}
		_, err = c.emit(node, NewReturn(false))
		return err
	}
	checks := make([]bool, m) // the values whose store into their result is still to be checked
	for i, x := range node.Results {
		if k == 0 || spread {
			c.moduleAsValue = true
			err = c.CompileNode(x)
		} else {
			checks[i], err = c.compileResultValue(i, x, node)
		}
		if err != nil {
			return err
		}
	}
	if spread && k > 1 {
		checks = make([]bool, k)
		for i := range checks {
			_, _, checks[i] = c.resultType(i)
		}
	}
	switch {
	case spread && k == 0:
		// no result declared: a new array of the elements
		if _, err = c.emit(node, NewSpreadCopy()); err != nil {
			return err
		}
		_, err = c.emit(node, NewReturn(true))
		return err
	case spread:
		if _, err = c.emit(node, NewSpreadResults(k)); err != nil {
			return err
		}
		m = k
	case k < 2 && m == 1:
		if checks[0] {
			if err = c.emitResultCheck(node, 0, 0); err != nil {
				return err
			}
		}
		_, err = c.emit(node, NewReturn(true))
		return err
	}
	// the values are on the stack, the last on top: each typed result's is checked before any is stored
	for i := range m {
		if !checks[i] {
			continue
		}
		if err = c.emitResultCheck(node, i, m-1-i); err != nil {
			return err
		}
	}
	if len(named) > 0 {
		// the values are on the stack, the last on top: store them into the named results, then answer those
		for i := len(named) - 1; i >= 0; i-- {
			if _, err = c.emit(node, NewStoreLocal(named[i].Index)); err != nil {
				return err
			}
		}
		_, err = c.emit(node, NewReturn(false))
		return err
	}
	if _, err = c.emit(node, NewMakeArray(m)); err != nil {
		return err
	}
	_, err = c.emit(node, NewReturn(true))
	return err
}

func (c *Compiler) compileDeferStmt(node *statement.Defer) (err error) {
	switch call := node.Call.(type) {
	case *expression.Call:
		// Evaluate the callee then arguments so they capture current values (Go-style: arguments are evaluated
		// immediately; the call itself is delayed until function exit).
		if err := c.checkModuleCall(call.Func); err != nil { // defer m(1): as m(1)
			return err
		}
		if sym := c.enumNamed(call.Func); sym != nil { // defer status(s): a conversion is no deferred call
			return c.enumValueError(call.Func, sym, false)
		}
		if err := c.worldNameCallError(call.Func); err != nil { // defer print("x"), print bound to io.print
			return err
		}
		if err := c.checkCallCount(call.Func, nil, nil, "", call.Args, call.Ellipsis.IsValid()); err != nil {
			return err
		}
		if err = c.CompileNode(call.Func); err != nil {
			return err
		}
		for _, arg := range call.Args {
			if err = c.CompileNode(arg); err != nil {
				return err
			}
		}
		if call.Ellipsis.IsValid() {
			return c.errorf(errs.KindNotImplemented, node, "defer with spread argument is not supported")
		}
		if len(call.Args) > maxCallArgs {
			return c.errorf(errs.KindLimitExceeded, node, "too many arguments in function call: %d (max: %d)", len(call.Args), maxCallArgs)
		}
		// the defer statement is the deferred call's trace line
		_, err = c.emitAt(node, node.Pos(), NewDefer(len(call.Args)))
		if err != nil {
			return err
		}
	case *expression.MethodCall:
		if call.Soft {
			// x.?name(args): the soft read now, then an ordinary deferred call of whatever it read
			if err = c.compileSoftMemberRead(call); err != nil {
				return err
			}
			for _, arg := range call.Args {
				if err = c.CompileNode(arg); err != nil {
					return err
				}
			}
			if call.Ellipsis.IsValid() {
				return c.errorf(errs.KindNotImplemented, node, "defer with spread argument is not supported")
			}
			if len(call.Args) > maxCallArgs {
				return c.errorf(errs.KindLimitExceeded, node, "too many arguments in function call: %d (max: %d)", len(call.Args), maxCallArgs)
			}
			_, err = c.emitAt(node, node.Pos(), NewDefer(len(call.Args)))
			return err
		}
		if _, sym := c.enumMethodCall(call); sym != nil {
			return c.enumValueError(enumMethodSelector(call), sym, false) // defer cal.month(s): as defer status(s)
		}
		if err := c.checkModuleRead(&expression.Identifier{Name: call.MethodName, NamePos: call.MethodPos}, call.Object, call.MethodName, false, true, ""); err != nil {
			return err // defer m.fooo(): a name the module does not export
		}
		if err := c.checkCallCount(nil, call.Object, &expression.Identifier{Name: call.MethodName, NamePos: call.MethodPos}, call.MethodName, call.Args, call.Ellipsis.IsValid()); err != nil {
			return err
		}
		c.moduleRead = true // defer m.f(): a deferred call of a module's export
		if err = c.CompileNode(call.Object); err != nil {
			return err
		}
		for _, arg := range call.Args {
			if err = c.CompileNode(arg); err != nil {
				return err
			}
		}
		if call.Ellipsis.IsValid() {
			return c.errorf(errs.KindNotImplemented, node, "defer with spread argument is not supported")
		}
		if len(call.Args) > maxMemberArgs {
			return c.errorf(errs.KindLimitExceeded, node, "too many arguments in member call: %d (max: %d)", len(call.Args), maxMemberArgs)
		}
		i := c.addStaticString(call.MethodName)
		_, err = c.emitAt(node, node.Pos(), NewDeferMember(len(call.Args), member.Lookup(call.MethodName), i))
		if err != nil {
			return err
		}
	default:
		return c.errorf(errs.KindMisplaced, node, "defer expression must be a call")
	}

	return nil
}

func (c *Compiler) compileAssignStmt(node ast.Node, opPos core.Pos, lhs, rhs []ast.Expression, op token.Token) error {
	for _, l := range lhs {
		if slot := softTarget(l); slot != nil {
			return c.errorf(errs.KindInvalidAssignmentTarget, slot, "cannot assign to the soft slot %s: '?' marks a read only", l.String())
		}
		if err := c.enumElementWrite(l); err != nil {
			return err // status.a = 1, cal.month.may = 1
		}
		if err := c.moduleTargetError(l, op); err != nil {
			return err // m = …, m.x = 1: a module name is bound once, and a module is read-only
		}
		if err := c.moduleStateError(l, op); err != nil {
			return err // count += 1 in a module's function: a module holds nothing that changes
		}
	}
	numLHS, numRHS := len(lhs), len(rhs)
	// a typed declaration of one name (`int x = e`, `int ?x`): the name, declared with its type
	var declTS *core.TypeSet
	if t, ok := lhs[0].(*expression.UnpackTarget); ok && numLHS == 1 && numRHS != 1 && t.Type != nil && !t.IsRest() {
		return c.errorf(errs.KindAssignmentMismatch, node, "assignment mismatch: %d name(s) on the left, %d value(s) on the right", numLHS, numRHS)
	}
	if t, ok := lhs[0].(*expression.UnpackTarget); ok && numLHS == 1 && numRHS == 1 && t.Type != nil && !t.IsRest() {
		ts, err := c.declType(t)
		if err != nil {
			return c.typeSetError(errs.KindInternal, t, err, "internal error: type %s: %v", t.Type.String(), err)
		}
		if ts != nil {
			declTS = ts
			lhs = []ast.Expression{t.Name}
		}
	}
	if t, ok := lhs[0].(*expression.UnpackTarget); ok && numLHS == 1 {
		if !t.IsRest() {
			return c.errorf(errs.KindInvalidAssignmentTarget, t, "cannot assign to %s: '?' marks a soft target of a destructuring list (a, ?b := v); a single target is never soft", t.String())
		}
		if numRHS == 1 {
			return c.compileUnpackStmt(node, lhs, rhs, op) // `...rest := v`: a list of one target
		}
	}
	switch {
	case numLHS > 1 && numRHS > 1:
		if numLHS != numRHS {
			return c.errorf(errs.KindAssignmentMismatch, node, "assignment mismatch: %d name(s) on the left, %d value(s) on the right", numLHS, numRHS)
		}
		if err := c.parallelModuleError(lhs, rhs, op); err != nil {
			return err
		}
		return c.compileParallelAssignStmt(node, lhs, rhs, op)
	case numLHS > 1: // numRHS == 1
		return c.compileUnpackStmt(node, lhs, rhs, op)
	case numRHS > 1: // numLHS == 1
		return c.errorf(errs.KindAssignmentMismatch, node, "assignment mismatch: %d name(s) on the left, %d value(s) on the right", numLHS, numRHS)
	}

	if isMultiWriteTarget(lhs[0]) {
		return c.compileMultiWriteStmt(node, lhs[0], rhs[0], op)
	}

	if op == tokens.QuestionAssign {
		return c.compileCondAssignStmt(node, opPos, lhs[0], rhs[0])
	}

	// resolve left-hand side: a plain name, or a selector/index chain rooted at one
	ident, hasSelector := assignTargetRoot(lhs[0])
	if ident == "" {
		// a slice, a call, a literal: nothing a write can reach (a slice is a read only — there is no slice write)
		return c.errorf(errs.KindInvalidAssignmentTarget, lhs[0], "%s", unrootedTargetMessage(lhs[0]))
	}

	if ident == "_" && !hasSelector && (op == tokens.Assign || op == tokens.Define) {
		// '_' is never a real variable - it discards a value. The right-hand side is still compiled/evaluated for
		// its side effects (this is the idiom already used pervasively, e.g. `_ = risky_call()`), just never stored.
		if err := c.CompileNode(rhs[0]); err != nil {
			return err
		}
		_, err := c.emit(node, NewPop())
		return err
	}

	if op == tokens.Define && hasSelector {
		// using selector on new variable does not make sense
		return c.errorf(errs.KindInvalidAssignmentOperator, node, "operator ':=' not allowed with selector")
	}

	_, isFunc := rhs[0].(*expression.Function)
	symbol, err := c.resolveAssignSymbol(node, ident, op, hasSelector, isFunc, rhs[0])
	if err != nil {
		return err
	}
	// `m := import("x")` declares the module name m; `x := m` is refused, a module name is bound by its import
	moduleImport, _ := unparen(rhs[0]).(*expression.Import)
	if op != tokens.Define || hasSelector || declTS != nil {
		moduleImport = nil
	}
	if id, ok := unparen(rhs[0]).(*expression.Identifier); ok && !hasSelector && c.checksLiterals() {
		if sym, _, found := c.symbolTable.Lookup(id.Name); found && sym.Module != nil {
			return c.moduleAliasError(rhs[0], ident, op)
		}
	}
	if isFunc && declTS != nil {
		symbol.Type = declTS // defined before its value, which may reach it (a recursive function)
	}

	// the declared type a store into the target is checked against: a typed variable's (never a part's)
	var ts *core.TypeSet
	switch {
	case hasSelector:
	case op == tokens.Define:
		ts = declTS
	case symbol != nil:
		ts = symbol.Type
	}

	// +=, -=, *=, /=
	if op != tokens.Assign && op != tokens.Define {
		if err := c.CompileNode(lhs[0]); err != nil {
			return err
		}
		c.markCompoundRead(lhs[0])
	}

	// a constant the typed target accepts converted is stored as the converted constant (`float f = 3`: 3.0); a typed
	// rest holds an array, each element checked at run time
	rest := op != tokens.Define && !hasSelector && symbol != nil && symbol.Rest
	exact := false
	if ts != nil && !rest && (op == tokens.Assign || op == tokens.Define) {
		if exact, err = c.compileConvertedConstant(*ts, rhs[0]); err != nil {
			return err
		}
	}

	// compile RHSs; a plain assignment binds the value to the target's static name path
	for _, expr := range rhs {
		if exact {
			break
		}
		if op == tokens.Assign || op == tokens.Define {
			c.pendingName = c.exportRoot(targetNamePath(lhs[0]), op)
		}
		c.moduleRead, c.moduleAsValue = moduleImport != nil, moduleImport == nil
		if err := c.CompileNode(expr); err != nil {
			return err
		}
	}

	// what the compiler knows of the stored value, read before the new name is defined (`int x = x` reads the outer x)
	if rest && op == tokens.Assign {
		if err = c.staticRestStore(symbol, rhs[0], lhs[0]); err != nil {
			return err
		}
	} else if ts != nil && !exact && (op == tokens.Assign || op == tokens.Define) {
		site := core.StoreSite{Form: core.StoreVariable, Name: ident}
		if op == tokens.Assign && symbol != nil {
			site = symbolSite(symbol) // a named result: "(f) result r expects …"
		}
		if exact, err = c.staticStore(*ts, site, rhs[0], lhs[0]); err != nil {
			return err
		}
	}

	symbol = c.defineAssignSymbolIfNeeded(ident, op, isFunc, symbol)
	if declTS != nil {
		symbol.Type = declTS
	}
	if moduleImport != nil {
		if key := c.importKey(moduleImport); key != "" { // `cal := import("calendar")`, `module cal = import("calendar")`
			symbol.Module = &moduleName{key: key, spec: moduleImport.ModuleName}
		}
	}

	switch op {
	case tokens.AddAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.Add))
	case tokens.SubAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.Sub))
	case tokens.MulAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.Mul))
	case tokens.QuoAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.Quo))
	case tokens.RemAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.Rem))
	case tokens.AndAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.And))
	case tokens.OrAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.Or))
	case tokens.AndNotAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.AndNot))
	case tokens.XorAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.Xor))
	case tokens.ShlAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.Shl))
	case tokens.ShrAssign:
		_, err = c.emitAt(node, opPos, NewBinaryOp(tokens.Shr))
	}
	if err != nil {
		return err
	}

	// a selector/index target: the value is on the stack; the target's container is read like any expression
	// (left to right, the variable loaded by the ordinary Load*), then one instruction writes into it
	switch t := lhs[0].(type) {
	case *expression.Selector:
		if err := c.CompileNode(t.Expr); err != nil {
			return err
		}
		name := t.Sel.(*scalar.String).Value
		_, err = c.emitAt(node, t.Sel.Pos(), NewAssignProperty(member.Lookup(name), c.addStaticString(name)))
		return err
	case *expression.Index:
		if err := c.CompileNode(t.Expr); err != nil {
			return err
		}
		if err := c.CompileNode(t.Index); err != nil {
			return err
		}
		in := NewAssignIndex() // a plain write: a list key at run time is the multi-write x[ks] = v
		if op != tokens.Assign {
			in = NewAssignIndexFlags(bc.WriteOneKey) // a compound write takes one key: a list raises as the write's key
		}
		_, err = c.emitAt(node, t.LBrack, in)
		return err
	}
	if ts != nil && !exact {
		if err := c.emitTypeCheck(lhs[0], symbol, 0, false); err != nil {
			return err
		}
	}
	return c.emitStoreForSymbol(node, symbol, op)
}

// markCompoundRead flags the read just emitted for the target of a compound assignment (x[k] += v, x.f++) with
// bc.ReadCompound, so a strict miss there gets the target's hint instead of the read's: the read is the last
// instruction of a selector or an index target. A plain name target has no such read.
func (c *Compiler) markCompoundRead(target ast.Expression) {
	switch target.(type) {
	case *expression.Selector, *expression.Index:
	default:
		return
	}
	insts := c.scopes[c.scopeIndex].Instructions
	if n := len(insts); n > 0 && (insts[n-1].Op == opcodes.AccessIndex || insts[n-1].Op == opcodes.AccessProperty) {
		insts[n-1].Op1 |= bc.ReadCompound
	}
}

// compileIndexList compiles the multi-read x[k1, ?k2, …]: the receiver, each item left to right, then one
// AccessIndexN carrying the soft mask — inline for up to 32 items, or for any count when no item is soft; otherwise
// a static bytes value holding one bit per item. The subset access x@(k1, ?k2, …) is the same instruction with
// bc.KeyGather. A one-item key list x[k,] is the same instruction, answering an array of one.
func (c *Compiler) compileIndexList(node *expression.IndexList) error {
	n := len(node.Items)
	if n > maxKeyItems {
		return c.errorf(errs.KindLimitExceeded, node, "too many items in a key list: %d (max: %d)", n, maxKeyItems)
	}
	keys, names, soft := make([]ast.Node, n), make([]string, n), make([]bool, n)
	for i, it := range node.Items {
		keys[i], soft[i] = it.Key, it.Soft
		if s, ok := it.Key.(*scalar.String); ok {
			names[i] = s.Value
		}
	}
	if node.Subset {
		if err := c.checkModuleSubset(node); err != nil {
			return err // m@(k): literal names the module exports
		}
		c.moduleRead = true // m@("a", "b"): a record of a module's exports
	} else {
		items := make([]ast.Expression, n)
		for i, it := range node.Items {
			items[i] = it.Key
		}
		if err := c.checkModuleIndex(node, node.Expr, items); err != nil {
			return err // m["a", "b"]: no run-time names
		}
	}
	if err := c.checkModuleKeys(node.Expr, keys, names, soft); err != nil {
		return err
	}
	if err := c.CompileNode(node.Expr); err != nil {
		return err
	}
	var mask uint32
	anySoft := false
	for i, it := range node.Items {
		if err := c.CompileNode(it.Key); err != nil {
			return err
		}
		if it.Soft {
			anySoft = true
			if i < 32 {
				mask |= 1 << i
			}
		}
	}
	static := false
	if anySoft && n > 32 {
		bits := make([]byte, (n+7)/8)
		for i, it := range node.Items {
			if it.Soft {
				bits[i>>3] |= 1 << (i & 7)
			}
		}
		mask, static = uint32(c.addStaticBytes(core.Bytes{Elements: bits})), true
	}
	in := NewAccessIndexN(n, mask, static)
	if node.Subset {
		in = NewAccessSubsetN(n, mask, static)
	}
	_, err := c.emitAt(node, node.LBrack, in)
	return err
}

// compileNameList compiles the name form x.(a, ?b): the receiver, then one AccessPropertyN over the names — each
// read as the selector x.a / x.?b reads it.
func (c *Compiler) compileNameList(node *expression.NameList) error {
	if len(node.Names) > maxKeyItems {
		return c.errorf(errs.KindLimitExceeded, node, "too many names in a name form: %d (max: %d)", len(node.Names), maxKeyItems)
	}
	keys, spelled, soft := make([]ast.Node, len(node.Names)), make([]string, len(node.Names)), make([]bool, len(node.Names))
	for i, n := range node.Names {
		keys[i], spelled[i], soft[i] = &expression.Identifier{Name: n.Name, NamePos: n.NamePos}, n.Name, n.Soft
	}
	if err := c.checkModuleKeys(node.Expr, keys, spelled, soft); err != nil {
		return err
	}
	for i, n := range node.Names {
		if err := c.checkModuleRead(keys[i], node.Expr, n.Name, n.Soft, false, "a name list"); err != nil {
			return err // import("mod").(foo, bar): a name the module does not export; m.(?x): no soft read
		}
	}
	c.moduleRead = true // m.(a, b): a read of a module's exports
	if err := c.CompileNode(node.Expr); err != nil {
		return err
	}
	names := make([]core.UnpackTarget, len(node.Names))
	for i, n := range node.Names {
		names[i] = core.UnpackTarget{Name: n.Name, Kind: core.UnpackOne, Soft: n.Soft}
	}
	_, err := c.emitAt(node, node.LParen, NewAccessPropertyN(c.sb.AddUnpack(names)))
	return err
}

// isMultiWriteTarget reports whether an assignment target is a key list x[k1, k2] / x[k,] or a name form x.(a, b) —
// the multi-write's targets; a subset access x@(…) is no target at all.
func isMultiWriteTarget(e ast.Expression) bool {
	switch t := e.(type) {
	case *expression.IndexList:
		return !t.Subset
	case *expression.NameList:
		return true
	}
	return false
}

// compileMultiWriteStmt compiles the multi-write x[k1, …, kN] = v / x[k,] = v / x.(a, b) = v: a positional unpack of v into the
// parts (core.WriteMany, core.WriteNames — exact count, all-or-nothing). Only '=' takes it: a compound operator,
// '++'/'--', '?=' and ':=' are compile errors, and so is a '?' on an item (refused before, by softTarget).
//
// Evaluation order, as the single write x[k] = v: the right-hand side, then the receiver (once), then each item
// left to right; then one instruction checks everything and writes.
func (c *Compiler) compileMultiWriteStmt(node ast.Node, target, rhs ast.Expression, op token.Token) error {
	switch {
	case op == tokens.Define:
		return c.errorHint(errs.KindInvalidAssignmentOperator, node, "write '=' instead of ':='",
			"cannot use ':=' with the key list %s: a multi-write writes the parts of an existing value", target.String())
	case op == tokens.QuestionAssign:
		return c.errorf(errs.KindInvalidAssignmentOperator, node, "cannot use '?=' with the key list %s: a conditional assignment writes one part (x[k] ?= v)", target.String())
	case op != tokens.Assign:
		spelled := op.String()
		if inc, ok := node.(*statement.IncDec); ok {
			spelled = inc.Token.String()
		}
		return c.errorf(errs.KindInvalidAssignmentOperator, node, "cannot use '%s' with the key list %s: a multi-write takes '=' only", spelled, target.String())
	}

	var recv ast.Expression
	switch t := target.(type) {
	case *expression.IndexList:
		recv = t.Expr
		if len(t.Items) > maxKeyItems {
			return c.errorf(errs.KindLimitExceeded, target, "too many items in a key list: %d (max: %d)", len(t.Items), maxKeyItems)
		}
	case *expression.NameList:
		recv = t.Expr
		if len(t.Names) > maxKeyItems {
			return c.errorf(errs.KindLimitExceeded, target, "too many names in a name form: %d (max: %d)", len(t.Names), maxKeyItems)
		}
	}
	ident, _ := assignTargetRoot(recv)
	if ident == "" {
		return c.errorf(errs.KindInvalidAssignmentTarget, target, "cannot assign to %s: the target must be a variable, or an index or a selector rooted at one", target.String())
	}
	if _, err := c.resolveAssignSymbol(node, ident, op, true, false, nil); err != nil {
		return err
	}

	// what literals prove: a key list of plain keys (no list can hide in a literal key) against an array literal
	if keys, ok := literalKeyCount(target); ok && c.checksLiterals() {
		if arr, ok := rhs.(*composite.Array); ok && int64(len(arr.Elements)) != keys {
			return c.errorf(errs.KindUnpackCount, rhs, "%s", errs.NewMultiWriteCountError(keys, fmt.Sprintf("array of length %d", len(arr.Elements))).Message)
		}
	}

	if err := c.CompileNode(rhs); err != nil {
		return err
	}
	if err := c.CompileNode(recv); err != nil {
		return err
	}
	switch t := target.(type) {
	case *expression.IndexList:
		for _, it := range t.Items {
			if err := c.CompileNode(it.Key); err != nil {
				return err
			}
		}
		_, err := c.emitAt(node, t.LBrack, NewAssignIndexN(len(t.Items)))
		return err
	case *expression.NameList:
		names := make([]core.UnpackTarget, len(t.Names))
		for i, n := range t.Names {
			names[i] = core.UnpackTarget{Name: n.Name, Kind: core.UnpackOne}
		}
		_, err := c.emitAt(node, t.LParen, NewAssignPropertyN(c.sb.AddUnpack(names)))
		return err
	}
	return nil
}

// checksLiterals reports whether this compile reports what literals prove (a count mismatch between literal shapes,
// an unknown name on a builtin module): only a compile of the AST as written — O0, or the pre-optimization
// validation that every optimizing compile runs first (validatePreOptimization). The compile of the optimized AST
// skips them, so a rewrite that produces a literal (a folded expression) never turns a run-time raise into a
// compile error at one level and not at another.
func (c *Compiler) checksLiterals() bool {
	return c.oc == nil || c.oc.MaxPasses <= 0
}

// isPlainKeyLiteral reports whether a key-list item is a literal that can never be a list of keys: a scalar literal
// other than a range.
func isPlainKeyLiteral(e ast.Expression) bool {
	if _, ok := e.(*scalar.Range); ok {
		return false
	}
	return e.IsScalarLiteral()
}

// literalKeyCount answers the count of keys a key list or a name form names, when literals prove it: every item of a
// key list a plain key literal (an identifier or a call may be a list at run time), every name of a name form. The
// subset access never answers one (a soft miss drops a part, a repeated dict key collapses).
func literalKeyCount(e ast.Expression) (int64, bool) {
	switch t := e.(type) {
	case *expression.IndexList:
		if t.Subset {
			return 0, false
		}
		for _, it := range t.Items {
			if !isPlainKeyLiteral(it.Key) {
				return 0, false
			}
		}
		return int64(len(t.Items)), true
	case *expression.NameList:
		return int64(len(t.Names)), true
	}
	return 0, false
}

// literalPositions answers the count of positions a destructuring's right-hand side holds, when literals prove it:
// an array literal, or a key list / name form whose key count they prove (literalKeyCount) — each answers an array.
func literalPositions(e ast.Expression) (int64, bool) {
	if arr, ok := e.(*composite.Array); ok {
		return int64(len(arr.Elements)), true
	}
	return literalKeyCount(e)
}

// checkModuleKeys reports a name a builtin module does not have, read by an index, a key list, a name form or a
// subset access on import("<builtin>") with a literal name and no '?' on it — as the destructuring of a module checks
// its targets. The selector import("<builtin>").name is not checked.
func (c *Compiler) checkModuleKeys(recv ast.Expression, keys []ast.Node, names []string, soft []bool) error {
	imp, ok := recv.(*expression.Import)
	if !ok || !c.checksLiterals() {
		return nil
	}
	def, ok := core.LookupModule(imp.ModuleName)
	if !ok {
		return nil
	}
	for i, name := range names {
		if !soft[i] && name != "" && !def.HasMember(name) {
			return c.errorHint(errs.KindUnknownMember, keys[i], removedModuleMemberHint(def.Name, name), "module '%s' has no member '%s'", def.Name, name)
		}
	}
	return nil
}

// removedModuleMemberHint is the hint of a read of name by key, a member builtin module module does not have: the
// type test as a function when name is a removed type-test function of it (`fin.is_dated_rates` → `use the type
// test: x => x is fin.dated_rates`), "" otherwise.
func removedModuleMemberHint(module, name string) string {
	if t, ok := hint.RemovedModuleTypeTest(module, name); ok {
		return hint.Fit("use the type test: x => x is " + t)
	}
	return ""
}

// removedModuleTargetHint is the hint of a destructuring target name, a member builtin module module does not have:
// the target defined as the type test when name is a removed type-test function of it (`define it: is_dated_rates :=
// x => x is fin.dated_rates`), "" otherwise.
func removedModuleTargetHint(module, name string) string {
	if t, ok := hint.RemovedModuleTypeTest(module, name); ok && hint.Quotable(name) {
		return hint.Fit("define it: " + name + " := x => x is " + t)
	}
	return ""
}

// softFlag answers the read flag of a soft slot (x[?k], x.?name): bc.ReadSoft when soft.
func softFlag(soft bool) uint8 {
	if soft {
		return bc.ReadSoft
	}
	return 0
}

// softTarget answers the marked slot (the key or the name, for the error's position) when an assignment target's
// written slot — the last step, the one the assignment writes — carries '?', and nil otherwise. Only that step is
// refused: `x.?a.b = 1` reads x.?a softly and writes .b.
func softTarget(e ast.Expression) ast.Node {
	switch t := e.(type) {
	case *expression.Selector:
		if t.Soft {
			return t.Sel
		}
	case *expression.Index:
		if t.Soft {
			return t.Index
		}
	case *expression.IndexList:
		if !t.Subset {
			for _, it := range t.Items {
				if it.Soft {
					return it.Key
				}
			}
		}
	case *expression.NameList:
		for _, n := range t.Names {
			if n.Soft {
				return &expression.Identifier{Name: n.Name, NamePos: n.NamePos}
			}
		}
	}
	return nil
}

// compileSoftMemberRead compiles the read half of x.?name(args): the receiver, then the soft read of x.?name — a
// member read as a bound member, a field as its value, a miss as undefined.
func (c *Compiler) compileSoftMemberRead(node *expression.MethodCall) error {
	if err := c.checkModuleRead(&expression.Identifier{Name: node.MethodName, NamePos: node.MethodPos}, node.Object, node.MethodName, true, true, ""); err != nil {
		return err // m.?f(…): no soft read of a module
	}
	if err := c.CompileNode(node.Object); err != nil {
		return err
	}
	_, err := c.emitAt(node, node.MethodPos, NewAccessPropertyFlags(member.Lookup(node.MethodName), c.addStaticString(node.MethodName), bc.ReadSoft))
	return err
}

// compileSoftMethodCall compiles x.?name(args): the soft read x.?name, then an ordinary call of whatever it read —
// a bound member or a field's function is called, a miss calls undefined and raises as that call does. It never
// takes the member-call path (CallMember), whose miss would raise invalid_method.
func (c *Compiler) compileSoftMethodCall(node *expression.MethodCall) error {
	if err := c.compileSoftMemberRead(node); err != nil {
		return err
	}
	for _, arg := range node.Args {
		if err := c.CompileNode(arg); err != nil {
			return err
		}
	}
	if len(node.Args) > maxCallArgs {
		return c.errorf(errs.KindLimitExceeded, node, "too many arguments in function call: %d (max: %d)", len(node.Args), maxCallArgs)
	}
	_, err := c.emitAt(node, node.LParen, NewCallFunction(len(node.Args), node.Ellipsis.IsValid()))
	return err
}

// compileCondAssignStmt compiles the conditional assignment `x ?= y`: a soft read of the target, and only when it
// answers undefined, y is evaluated and written as `x = y` writes it. The target's receiver and key are evaluated
// once (the read keeps them on the stack for the write). It is an assignment: a name not declared is a compile
// error, as for `=`.
func (c *Compiler) compileCondAssignStmt(node ast.Node, opPos core.Pos, target, rhs ast.Expression) error {
	ident, hasSelector := assignTargetRoot(target)
	if ident == "" {
		return c.errorf(errs.KindInvalidAssignmentTarget, target, "%s", unrootedTargetMessage(target))
	}
	if ident == "_" && !hasSelector {
		return c.errorf(errs.KindInvalidAssignmentTarget, node, "cannot use '_' as the target of '?=': '_' is never a value")
	}
	if _, ok := target.(*expression.Identifier); ok {
		if s, _, ok := c.symbolTable.Resolve(ident, false); ok && s.Scope == ScopeBuiltin {
			return nil // a builtin is never undefined: nothing to assign, and y is not evaluated
		}
	}
	_, isFunc := rhs.(*expression.Function)
	symbol, err := c.resolveAssignSymbol(node, ident, tokens.Assign, hasSelector, isFunc, rhs)
	if err != nil {
		return err
	}

	var jump int
	switch t := target.(type) {
	case *expression.Identifier:
		if symbol.Type != nil && !symbol.Type.Soft && !symbol.Unset {
			// a typed name without '?' always holds a value: '?=' would never assign (a bare typed named result
			// starts undefined)
			decl := symbol.Type.String()
			if symbol.Rest {
				decl += " ..." + ident
			}
			return c.errorf(errs.KindInvalidAssignmentOperator, node, "cannot use '?=' with '%s': it is declared %s, so it always holds a value", ident, decl)
		}
		if err := c.CompileNode(t); err != nil {
			return err
		}
		if jump, err = c.emitAt(node, opPos, NewJumpDefined(0, 0)); err != nil {
			return err
		}
		converted := false
		if symbol.Type != nil {
			if converted, err = c.compileConvertedConstant(*symbol.Type, rhs); err != nil {
				return err
			}
		}
		if !converted {
			c.pendingName = targetNamePath(target)
			if err := c.CompileNode(rhs); err != nil {
				return err
			}
		}
		if symbol.Type != nil && !converted {
			// a store that would certainly fail if it ran is refused (D-78), though it runs only while x is undefined
			exact, err := c.staticStore(*symbol.Type, symbolSite(symbol), rhs, t)
			if err != nil {
				return err
			}
			if !exact {
				if err := c.emitTypeCheck(t, symbol, 0, false); err != nil {
					return err
				}
			}
		}
		if err := c.emitStoreForSymbol(node, symbol, tokens.Assign); err != nil {
			return err
		}
	case *expression.Selector:
		if err := c.CompileNode(t.Expr); err != nil {
			return err
		}
		name := t.Sel.(*scalar.String).Value
		id, nameIndex := member.Lookup(name), c.addStaticString(name)
		if _, err := c.emitAt(node, t.Sel.Pos(), NewAccessPropertyFlags(id, nameIndex, bc.ReadSoft|bc.ReadKeep)); err != nil {
			return err
		}
		if jump, err = c.emitAt(node, opPos, NewJumpDefined(1, 0)); err != nil {
			return err
		}
		c.pendingName = targetNamePath(target)
		if err := c.CompileNode(rhs); err != nil {
			return err
		}
		if _, err := c.emitAt(node, t.Sel.Pos(), NewAssignPropertyFlags(id, nameIndex, bc.WriteValueOnTop)); err != nil {
			return err
		}
	case *expression.Index:
		if err := c.CompileNode(t.Expr); err != nil {
			return err
		}
		if err := c.CompileNode(t.Index); err != nil {
			return err
		}
		if _, err := c.emitAt(node, t.LBrack, NewAccessIndexFlags(bc.ReadSoft|bc.ReadKeep)); err != nil {
			return err
		}
		if jump, err = c.emitAt(node, opPos, NewJumpDefined(2, 0)); err != nil {
			return err
		}
		c.pendingName = targetNamePath(target)
		if err := c.CompileNode(rhs); err != nil {
			return err
		}
		if _, err := c.emitAt(node, t.LBrack, NewAssignIndexFlags(bc.WriteValueOnTop)); err != nil {
			return err
		}
	default:
		return c.errorf(errs.KindInvalidAssignmentTarget, node, "invalid target of '?=': %s", target.String())
	}
	return c.changeJumpAddr(jump, len(c.currentInstructions()))
}

// resolveAssignSymbol resolves the symbol targeted by an assignment to ident, applying the same rules a
// single-target assignment always has: builtin shadowing, the ':=' redeclared-in-block check, and the declaration
// check — a variable is declared only by ':=' or 'var', so every other operator ('=', '?=', a compound operator,
// '++' / '--') needs ident declared already (a host binding is). rhs is the value assigned, for the hint (nil when
// there is none to show). For a `:=` to a function literal (isFunc), the symbol is defined immediately so the literal
// can reference itself recursively; otherwise the actual Define is deferred to defineAssignSymbolIfNeeded, which
// runs after the right-hand side is compiled, so a `:=` never lets its own new name leak into its own initializer.
func (c *Compiler) resolveAssignSymbol(node ast.Node, ident string, op token.Token, hasSelector bool, isFunc bool, rhs ast.Expression) (*Symbol, error) {
	symbol, depth, exists := c.symbolTable.Resolve(ident, false)
	// Builtins are pre-seeded global-like values. They may be shadowed (via :=) in any scope. They have no
	// addressable storage, so no other operator may write one.
	if exists && symbol.Scope == ScopeBuiltin {
		if op != tokens.Define {
			if op == tokens.Assign && !hasSelector {
				return nil, c.errorHint(errs.KindInvalidAssignmentTarget, node, declareHint(ident, rhs), "cannot assign to builtin '%s'", ident)
			}
			return nil, c.errorf(errs.KindInvalidAssignmentTarget, node, "cannot assign to builtin '%s'", ident)
		}
		symbol = nil
		exists = false
		depth = 0
	}
	if exists && symbol.Scope == ScopeAlias && op != tokens.Define {
		if symbol.Enum != nil {
			return nil, c.enumValueError(node, symbol, false) // `status = 1`: no value to assign to
		}
		return nil, c.aliasValueError(node, symbol, false) // `number = 1`, `number.x = 1`: an alias holds no value
	}
	if op == tokens.Define {
		// A name declared by a header (function/lambda parameters and named result; if-init; for-init;
		// for-in key/value) lives exactly one Fork above its own corresponding block's direct statements
		// (see docs/language.md). So depth<=1 catches both an ordinary same-block redeclaration (depth 0) and a header
		// name reused directly in its own block (depth 1) - a block nested one level deeper always Forks again,
		// pushing any further reuse to depth>=2, which remains a legal shadow.
		//
		// This does not apply while compiling an if/for statement's own init clause (c.compilingInit):
		// that := is establishing the header itself, one Fork below whatever encloses the if/for statement, and is
		// always free to shadow an outer name there - same as any other freshly nested scope.
		if exists && depth <= 1 && !c.compilingInit {
			return nil, c.errorf(errs.KindDuplicateName, node, "'%s' redeclared in this block", ident)
		}
		if isFunc {
			symbol = c.symbolTable.Define(ident)
		}
	} else if !exists {
		if hasSelector {
			return nil, c.unresolvedError(node, ident) // `a.b = 1`: the write reads a first
		}
		return nil, c.undeclaredError(node, ident, rhs)
	}
	return symbol, nil
}

// defineAssignSymbolIfNeeded performs the deferred symbol.Define step of a ':=' to an ordinary (non-function-literal)
// right-hand side, once the right-hand side has already been compiled.
func (c *Compiler) defineAssignSymbolIfNeeded(ident string, op token.Token, isFunc bool, symbol *Symbol) *Symbol {
	if op == tokens.Define && !isFunc {
		return c.symbolTable.Define(ident)
	}
	return symbol
}

// emitStoreForSymbol emits the store/define instruction for symbol, matching its scope (global/local/free) and,
// for locals, whether this is the local's first definition or a later assignment.
func (c *Compiler) emitStoreForSymbol(node ast.Node, symbol *Symbol, op token.Token) error {
	var err error
	switch symbol.Scope {
	case ScopeGlobal:
		_, err = c.emit(node, NewStoreGlobal(symbol.Index))

	case ScopeLocal:
		if op == tokens.Define && !symbol.LocalAssigned {
			_, err = c.emit(node, NewDefineLocal(symbol.Index))
		} else {
			_, err = c.emit(node, NewStoreLocal(symbol.Index))
		}
		// mark the symbol as local-assigned
		symbol.LocalAssigned = true

	case ScopeFree:
		_, err = c.emit(node, NewStoreFree(symbol.Index, c.addStaticString(symbol.Name)))

	default:
		return c.errorf(errs.KindInternal, node, "invalid assignment variable scope: %s", symbol.Scope)
	}
	return err
}

// compileUnpackStmt compiles a destructuring assignment: a target list — two or more targets, or one rest target —
// and exactly one right-hand side value. See docs/language.md § Destructuring for the rule; core.Unpack is its
// run-time half. A target is a plain name, `_`, `?name`, `...name` or `..._`; a rest target is last and single, and
// never soft. `_` is never a real variable: it takes its part (a position, the rest) and binds nothing, and it may
// repeat freely.
//
// Evaluation order: the right-hand side, then the Unpack instruction —
// which checks the count (by position) or the names (by name) before it reads any part, and answers every part or
// raises — then the stores. A raise therefore leaves every target as it was.
func (c *Compiler) compileUnpackStmt(node ast.Node, lhs, rhs []ast.Expression, op token.Token) error {
	if len(rhs) != 1 {
		return c.errorf(errs.KindAssignmentMismatch, node, "destructuring assignment requires a single right-hand side expression")
	}
	if op != tokens.Define && op != tokens.Assign {
		return c.errorf(errs.KindInvalidAssignmentOperator, node, "destructuring assignment does not support operator '%s'", op.String())
	}
	if len(lhs) > maxUnpackNames {
		return c.errorf(errs.KindLimitExceeded, node, "too many names in destructuring assignment: %d (max: %d)", len(lhs), maxUnpackNames)
	}

	targets := make([]core.UnpackTarget, len(lhs))
	types := make([]*core.TypeSet, len(lhs)) // the declared type of a typed target (`int q, int ?r, int ...tail = v`)
	seen := make(map[string]bool, len(lhs))
	for i, l := range lhs {
		var name string
		switch t := l.(type) {
		case *expression.Identifier:
			name = t.Name
		case *expression.UnpackTarget:
			name = t.Name.Name
			targets[i].Soft = t.Soft
			ts, err := c.declType(t)
			if err != nil {
				return c.typeSetError(errs.KindInternal, t, err, "internal error: type %s: %v", t.Type.String(), err)
			}
			types[i] = ts
			if t.IsRest() {
				if t.Soft {
					return c.errorHint(errs.KindInvalidAssignmentTarget, l, "drop the '?': write ..."+name,
						"a rest target is never soft: '...%s' binds what is left, possibly nothing", name)
				}
				if i != len(lhs)-1 {
					return c.errorf(errs.KindInvalidAssignmentTarget, l, "'%s' must be the last target: a rest takes all that is left", t.String())
				}
				targets[i].Kind = core.UnpackRest
			}
		default:
			if isMultiWriteTarget(l) {
				return c.errorf(errs.KindInvalidAssignmentTarget, l, "destructuring target must be a plain identifier: the key list %s is a target only on its own (x[k1, k2] = v)", l.String())
			}
			return c.errorf(errs.KindInvalidAssignmentTarget, l, "destructuring target must be a plain identifier")
		}
		if name == "_" {
			continue
		}
		if seen[name] {
			return c.errorf(errs.KindDuplicateName, l, "'%s' used more than once in destructuring assignment", name)
		}
		seen[name] = true
		targets[i].Name = name
	}

	var named []int // the targets that bind, in target order
	for i, t := range targets {
		if t.Name != "" {
			named = append(named, i)
		}
	}
	symbols := make([]*Symbol, len(targets))
	for _, i := range named {
		var err error
		symbols[i], err = c.resolveAssignSymbol(lhs[i], targets[i].Name, op, false, false, nil)
		if err != nil {
			return err
		}
	}

	// what literals prove: the count of positions of an array literal, or of a key list whose key count they prove,
	// against the positions the list takes
	if got, ok := literalPositions(rhs[0]); ok && c.checksLiterals() {
		least, most, hasRest := core.UnpackBounds(targets)
		if got < least || (!hasRest && got > most) {
			h := core.UnpackCountHint
			if a, ok := node.(*statement.Assign); ok && a.Declared {
				h = core.DeclaredUnpackCountHintFor(declaredListType(lhs)) // `int a, int b = [1]`: written declared
			}
			return c.errorHint(errs.KindUnpackCount, rhs[0], h, "%s", errs.NewUnpackCountError(core.UnpackExpected(least, most, hasRest), fmt.Sprintf("array of length %d", got)).Message)
		}
	}

	// a module on the right: its exports by name, every target checked once the import compiled (its grant)
	c.moduleRead = c.isModule(rhs[0])
	if err := c.CompileNode(rhs[0]); err != nil {
		return err
	}
	if err := c.checkModuleTargets(lhs, targets, rhs[0]); err != nil {
		return err
	}

	for _, i := range named {
		symbols[i] = c.defineAssignSymbolIfNeeded(targets[i].Name, op, false, symbols[i])
		if op == tokens.Define {
			symbols[i].Type = types[i]
			symbols[i].Rest = types[i] != nil && targets[i].Kind == core.UnpackRest
		}
	}

	poolIdx := c.sb.AddUnpack(targets)
	unpack, at := NewUnpack(len(named), poolIdx), node.Pos()
	if a, ok := node.(*statement.Assign); ok && a.Declared {
		// `int a, int b = xs`: a count refusal's hint writes the targets declared, with their type when they share
		// one; the refusal is at the first target as its untyped form spells it (its name, or the '...' of a rest)
		typeIndex := -1
		if lt := declaredListType(lhs); lt != "any" {
			typeIndex = c.addStaticString(lt)
		}
		unpack = NewUnpackDeclared(len(named), poolIdx, typeIndex)
		if t, ok := lhs[0].(*expression.UnpackTarget); ok {
			at = t.Name.Pos()
			if t.IsRest() {
				at = t.Ellipsis
			}
		}
	}
	if _, err := c.emitAt(node, at, unpack); err != nil {
		return err
	}

	// the parts come in target order, the first on top of the stack; every typed target's part is checked before
	// the first store, so a refusal leaves every target as it was
	for k, i := range named {
		if symbols[i].Type != nil {
			if err := c.emitTypeCheck(targetName(lhs[i]), symbols[i], k, targets[i].Kind == core.UnpackRest); err != nil {
				return err
			}
		}
	}
	for _, i := range named {
		if err := c.emitStoreForSymbol(node, symbols[i], op); err != nil {
			return err
		}
	}

	return nil
}

// compileParallelAssignStmt compiles Go-style parallel assignment: N plain identifiers (or '_') on the left,
// matched positionally with N expressions on the right (arity already checked by the caller). All right-hand
// expressions are compiled - and thus evaluated, left to right - before any left-hand target is stored, so
// `a, b = b, a` swaps rather than clobbering: each RHS expression sees the pre-statement values, exactly like
// destructuring's deferred symbol.Define (see resolveAssignSymbol/defineAssignSymbolIfNeeded) already ensures for
// `:=` targets that shadow an outer name of the same name used on the right.
func (c *Compiler) compileParallelAssignStmt(node ast.Node, lhs, rhs []ast.Expression, op token.Token) error {
	if op != tokens.Define && op != tokens.Assign {
		return c.errorf(errs.KindInvalidAssignmentOperator, node, "parallel assignment does not support operator '%s'", op.String())
	}

	names := make([]string, len(lhs))
	types := make([]*core.TypeSet, len(lhs))  // the declared type of a typed target (`int a, int ?b = 1, 2`)
	nodes := make([]ast.Expression, len(lhs)) // each target's name, for its store's position
	seen := make(map[string]bool, len(lhs))
	for i, l := range lhs {
		if t, ok := l.(*expression.UnpackTarget); ok && t.Type != nil && !t.IsRest() {
			ts, err := c.declType(t)
			if err != nil {
				return c.typeSetError(errs.KindInternal, t, err, "internal error: type %s: %v", t.Type.String(), err)
			}
			if ts != nil {
				types[i], l = ts, t.Name
			}
		}
		id, ok := l.(*expression.Identifier)
		if !ok {
			return c.errorf(errs.KindInvalidAssignmentTarget, l, "assignment target must be a plain identifier")
		}
		nodes[i] = id
		if id.Name == "_" {
			continue
		}
		if seen[id.Name] {
			return c.errorf(errs.KindDuplicateName, l, "'%s' used more than once in assignment", id.Name)
		}
		seen[id.Name] = true
		names[i] = id.Name
	}

	symbols := make([]*Symbol, len(names))
	for i, name := range names {
		if name == "" {
			continue
		}
		var err error
		symbols[i], err = c.resolveAssignSymbol(lhs[i], name, op, false, false, rhs[i])
		if err != nil {
			return err
		}
	}

	// the declared type each value is stored into
	targetTypes := make([]*core.TypeSet, len(names))
	for i, name := range names {
		switch {
		case name == "":
		case op == tokens.Define:
			targetTypes[i] = types[i]
		default:
			targetTypes[i] = symbols[i].Type
		}
	}

	rest := make([]bool, len(names)) // an existing typed rest: an array, each element checked at run time
	for i, name := range names {
		rest[i] = name != "" && op != tokens.Define && symbols[i].Rest
	}
	converted := make([]bool, len(names)) // a constant the target accepts converted: stored as the converted constant
	for i, expr := range rhs {
		if ts := targetTypes[i]; ts != nil && !rest[i] {
			done, err := c.compileConvertedConstant(*ts, expr)
			if err != nil {
				return err
			}
			if converted[i] = done; done {
				continue
			}
		}
		c.pendingName = c.exportRoot(names[i], op) // positional: each value is bound to its own name ("" for '_')
		if err := c.CompileNode(expr); err != nil {
			return err
		}
	}

	// what the compiler knows of each stored value, read before the new names are defined
	checks := make([]bool, len(names))
	for i, name := range names {
		ts := targetTypes[i]
		if rest[i] {
			if err := c.staticRestStore(symbols[i], rhs[i], nodes[i]); err != nil {
				return err
			}
			checks[i] = true
			continue
		}
		if ts != nil && !converted[i] {
			site := core.StoreSite{Form: core.StoreVariable, Name: name}
			if op != tokens.Define {
				site = symbolSite(symbols[i])
			}
			exact, err := c.staticStore(*ts, site, rhs[i], nodes[i])
			if err != nil {
				return err
			}
			checks[i] = !exact
		}
	}

	for i, name := range names {
		if name != "" {
			symbols[i] = c.defineAssignSymbolIfNeeded(name, op, false, symbols[i])
			if op == tokens.Define {
				symbols[i].Type = types[i]
			}
		}
	}

	// every typed target's value is checked before the first store, so a refusal leaves every target as it was;
	// the values are in order, the last on top
	for i := range names {
		if checks[i] {
			if len(names)-1-i > maxCount {
				return c.errorf(errs.KindLimitExceeded, node, "too many names in assignment: %d (max: %d)", len(names), maxCount+1)
			}
			if err := c.emitTypeCheck(nodes[i], symbols[i], len(names)-1-i, false); err != nil {
				return err
			}
		}
	}

	// Stack holds RHS values in order (last-compiled on top), so store/discard from the last position backwards.
	for i := len(names) - 1; i >= 0; i-- {
		if names[i] == "" {
			if _, err := c.emit(node, NewPop()); err != nil {
				return err
			}
			continue
		}
		if err := c.emitStoreForSymbol(node, symbols[i], op); err != nil {
			return err
		}
	}

	return nil
}

func (c *Compiler) checkCyclicImports(node ast.Node, modulePath string) error {
	if c.modulePath == modulePath {
		return c.errorHint(errs.KindCyclicImport, node, hint.Fit("move the shared names into a third module"), "cyclic module import: %s", modulePath)
	} else if c.parent != nil {
		return c.parent.checkCyclicImports(node, modulePath)
	}
	return nil
}

func (c *Compiler) enterLoop() *loop {
	loop := &loop{}
	c.loops = append(c.loops, loop)
	c.loopIndex++
	if c.trace != nil {
		c.printTrace("LOOPE", c.loopIndex)
	}
	return loop
}

func (c *Compiler) leaveLoop() {
	if c.trace != nil {
		c.printTrace("LOOPL", c.loopIndex)
	}
	c.loops = c.loops[:len(c.loops)-1]
	c.loopIndex--
}

func (c *Compiler) currentLoop() *loop {
	if c.loopIndex >= 0 {
		return c.loops[c.loopIndex]
	}
	return nil
}

func (c *Compiler) currentInstructions() bc.Instructions {
	return c.scopes[c.scopeIndex].Instructions
}

func (c *Compiler) currentSourceMap() map[int]core.Pos {
	return c.scopes[c.scopeIndex].SourceMap
}

func (c *Compiler) enterScope() {
	scope := compilationScope{
		SymbolInit: make(map[string]bool),
		SourceMap:  make(map[int]core.Pos),
	}
	c.scopes = append(c.scopes, scope)
	c.scopeIndex++
	c.symbolTable = c.symbolTable.Fork(false)
	if c.trace != nil {
		c.printTrace("SCOPE", c.scopeIndex)
	}
}

func (c *Compiler) leaveScope() (instructions bc.Instructions, sourceMap map[int]core.Pos) {
	instructions = c.currentInstructions()
	sourceMap = c.currentSourceMap()
	c.scopes = c.scopes[:len(c.scopes)-1]
	c.scopeIndex--
	c.symbolTable = c.symbolTable.Parent(true)
	if c.trace != nil {
		c.printTrace("SCOPL", c.scopeIndex)
	}
	return
}

func (c *Compiler) fork(file *ast.SourceFile, modulePath string, symbolTable *SymbolTable) *Compiler {
	child := NewCompiler(c.oc, c.sb, file, symbolTable, nil, c.trace)
	child.allowedModules = c.allowedModules // the set itself: an empty grant must stay empty, not turn into nil
	child.modulePath = modulePath           // the module's name
	child.parent = c                        // parent to set to current compiler
	child.funcNames = c.funcNames
	child.recordNames = c.recordNames
	child.moduleForms = c.moduleForms
	child.moduleFiles = c.moduleFiles
	child.usage = c.usage
	child.allowAll = c.allowAll
	child.sources = c.sources
	return child
}

// moduleSymbolTable builds the root symbol table a module compiles against: builtins inherited from c, no global
// scope (modules don't see the importer's globals).
func (c *Compiler) moduleSymbolTable() *SymbolTable {
	symbolTable := NewSymbolTable()
	for _, sym := range c.symbolTable.BuiltinSymbols() {
		symbolTable.DefineBuiltin(sym.Index, sym.Name)
	}
	return symbolTable.Fork(false)
}

// newShadowCompiler builds a compiler that shares no compile state with c (own static builder, own symbol table,
// own compiled-module cache, no parent) but otherwise mirrors c's compile-time configuration, forced to O0; it reads
// the module sources through c's, so each module file is read once per compile.
func (c *Compiler) newShadowCompiler(file *ast.SourceFile, modulePath string, symbolTable *SymbolTable) *Compiler {
	shadow := NewCompiler(O0(), nil, file, symbolTable, nil, nil)
	shadow.allowedModules = c.allowedModules
	shadow.modulePath = modulePath
	shadow.allowAll = c.allowAll
	shadow.sources = c.sources // the mounts, and the files this compile read: the same source in every compile
	return shadow
}

// validatePreOptimization compiles the raw, pre-optimization AST through an isolated O0 compiler purely to surface
// name-resolution and other compile-time errors that optimization passes could otherwise discard along with
// eliminated dead/unreachable/short-circuited subtrees. The shadow compiler's output is discarded; only the error,
// if any, is used. A no-op when c has no optimization passes enabled, since then there's nothing for a pass to discard.
//
// The same compile names the function literals: each literal's static name path is read from the AST as written and
// recorded in funcNames, where the compile of the optimized AST finds it — the optimizer rewrites around a literal
// but keeps the node itself, so a function is named the same at every optimization level (an optimized-away index
// variable does not turn `obj[k] = func…` into `obj.h`).
func (c *Compiler) validatePreOptimization(file *ast.SourceFile, modulePath, moduleName string, node ast.Node, symbolTable *SymbolTable) error {
	if c.oc == nil || c.oc.MaxPasses <= 0 {
		return nil
	}
	if c.funcNames == nil {
		c.funcNames = make(map[*expression.Function]string)
	}
	if c.moduleForms == nil {
		c.moduleForms = make(map[ast.Node]string)
	}
	shadow := c.newShadowCompiler(file, modulePath, symbolTable)
	shadow.moduleName = moduleName
	shadow.funcNames = c.funcNames
	shadow.moduleForms = c.moduleForms
	shadow.moduleFiles = c.moduleFiles
	shadow.recordNames = true
	return shadow.CompileNode(node)
}

// errorf is the compile error of kind at node: kind names its situation, an entry of the errs registry reported in
// the compile phase (TestCompileErrorKinds holds every call site to it).
func (c *Compiler) errorf(kind string, node ast.Node, format string, args ...any) error {
	return &CompilerError{
		FileSet: c.file.Set(),
		Node:    node,
		Err:     fmt.Errorf(format, args...),
		Kind:    kind,
	}
}

// unresolvedError is the compile error of a reference to a name no scope defines. Its hint is the lookup of an
// unknown name over the identifiers (internal/hint Table.Unknown): an identifier row of table B; then, for the name
// of a registered module, the import to write (`io.print(1)` with no `io := import("io")`); then the spelling fix,
// did-you-mean over the names visible here (locals, enclosing scopes, globals, bindings, builtins) and the keywords
// that read as values (true, false, undefined), and an identifier row through one swapped pair. The placeholder `_`
// gets none.
func (c *Compiler) unresolvedError(node ast.Node, name string) error {
	if name == "any" {
		return c.errorf(errs.KindNotAValue, node, "%s", anyValueMsg) // any(x): `any` exists in type position only
	}
	if err := c.removedTypeTestError(node, name, false, nil, false); err != nil {
		return err // xs.keep_if(is_int): the type test x is int replaced it
	}
	h := ""
	if name != "_" {
		free := func(target string) bool { return core.HintTarget(target, nil) }
		h = hint.Names.Lookup(hint.Identifier, name, free)
		if h == "" && slices.Contains(core.ModuleNames(), name) {
			h = hint.Fit(fmt.Sprintf("import it first: %s := import(%q)", name, name))
		}
		if h == "" {
			own := append(c.symbolTable.VisibleNames(), "true", "false", "undefined")
			h = hint.Names.Unknown(hint.Identifier, name, "", own, free)
		}
	}
	return c.errorHint(errs.KindUndefinedVariable, node, h, "unresolved reference '%s'", name)
}

// undeclaredError is the compile error of an assignment — '=', '?=', a compound operator, '++' / '--' — to a plain
// name no scope declares: a variable is declared only by ':=' or a type name (a host binding is declared by the
// host).
// Its hint writes the declaration (declareHint); when a declared name is close (did-you-mean over the names visible
// here) it offers that name too — a new variable or a misspelled one, the compiler cannot tell which. The
// placeholder `_` gets none.
func (c *Compiler) undeclaredError(node ast.Node, name string, rhs ast.Expression) error {
	h := ""
	if name != "_" {
		h = declareHint(name, rhs)
		if dym := hint.DidYouMean(name, c.symbolTable.VisibleNames()); dym != "" && h != "" {
			if both := hint.Fit(h + ", or " + dym); both != "" {
				h = both
			}
		}
	}
	return c.errorHint(errs.KindUndefinedVariable, node, h, "'%s' is not declared", name)
}

// declareHint is the hint of an assignment to a name that is not declared: `declare it: x := …`, the import written
// out when the value is one (`declare it: io := import("io")`); "" when the name cannot be quoted.
func declareHint(name string, rhs ast.Expression) string {
	if !hint.Quotable(name) {
		return ""
	}
	value := "…"
	if imp, ok := rhs.(*expression.Import); ok {
		value = imp.String()
	}
	return hint.Fit("declare it: " + name + " := " + value)
}

// moduleNotFoundError is the compile error of an import of a name that is neither a builtin module nor in a mount
// (message the error's text, as the caller words it): its hint is an import row of table B (a
// builtin module's former name: `fmt` → `io`), else did-you-mean over the registered module names.
func (c *Compiler) moduleNotFoundError(node ast.Node, name, message string) error {
	free := func(target string) bool { return core.HintTarget(target, nil) }
	return c.errorHint(errs.KindModuleNotFound, node, hint.Names.Unknown(hint.Import, name, "", core.ModuleNames(), free), "%s", message)
}

// placeholderOperandHint is the hint of a placeholder expression written as an operand of == / != (`_.phase ==
// "Running"`): the placeholder wraps only the node it is a direct operand of, so the comparison is outside the
// function.
const placeholderOperandHint = "write the whole test as a function: x => x.name == value"

// functionLiteralOperand refuses a function literal written as an operand of == / != (`x == func() { … }`,
// `(a => a) != f`): a function has no equality (core.EqualOperator raises it at run time for any function value);
// a literal proves it at compile time. Only a literal, parenthesized or not — a name holding a function is a
// run-time raise. A literal the placeholder pass built (`_.phase == "Running"`, `(_.a) != 1`) is refused with its
// own message and hint.
func (c *Compiler) functionLiteralOperand(node *expression.Binary) error {
	for _, e := range []ast.Expression{node.LHS, node.RHS} {
		for {
			p, ok := e.(*expression.Parenthesis)
			if !ok {
				break
			}
			e = p.Expr
		}
		if f, ok := e.(*expression.Function); ok {
			if f.Placeholder {
				return c.errorHint(errs.KindInvalidBinaryOperator, e, placeholderOperandHint, "a placeholder expression cannot be an operand of %s", node.Token.String())
			}
			return c.errorHint(errs.KindInvalidBinaryOperator, e, core.FunctionEqualityHint, "a function literal cannot be an operand of %s", node.Token.String())
		}
	}
	return nil
}

// errorHint is errorf with a hint — what to write instead — kept apart from the message.
func (c *Compiler) errorHint(kind string, node ast.Node, hint, format string, args ...any) error {
	return &CompilerError{
		FileSet: c.file.Set(),
		Node:    node,
		Err:     fmt.Errorf(format, args...),
		Kind:    kind,
		Hint:    hint,
	}
}

// addImport records a builtin module import on the root compiler, so the bytecode lists every module its code —
// source modules included — can import; the VM checks that list against its grant once, at Reset.
func (c *Compiler) addImport(t uint8) {
	for c.parent != nil {
		c = c.parent
	}
	c.imports[t] = true
}

func (c *Compiler) addStaticPrimitive(v core.Value) int {
	if c.parent != nil {
		return c.parent.addStaticPrimitive(v)
	}
	n := c.sb.AddPrimitive(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d %s", n, v.String()))
	}
	return n
}

func (c *Compiler) addStaticDecimal(v dec128.Dec128) int {
	if c.parent != nil {
		return c.parent.addStaticDecimal(v)
	}
	n := c.sb.AddDecimal(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d dec(%s)", n, v.String()))
	}
	return n
}

func (c *Compiler) addStaticString(v string) int {
	if c.parent != nil {
		return c.parent.addStaticString(v)
	}
	n := c.sb.AddString(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d %q", n, v))
	}
	return n
}

func (c *Compiler) addStaticRunes(v core.Runes) int {
	if c.parent != nil {
		return c.parent.addStaticRunes(v)
	}
	n := c.sb.AddRunes(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d %s", n, text.QuoteRunes(v.Elements)))
	}
	return n
}

func (c *Compiler) addStaticBytes(v core.Bytes) int {
	if c.parent != nil {
		return c.parent.addStaticBytes(v)
	}
	n := c.sb.AddBytes(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d b%s", n, strconv.Quote(string(v.Elements))))
	}
	return n
}

func (c *Compiler) addStaticTime(v time.Time) int {
	if c.parent != nil {
		return c.parent.addStaticTime(v)
	}
	n := c.sb.AddTime(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d time(%q)", n, v.Format(time.RFC3339Nano)))
	}
	return n
}

func (c *Compiler) addStaticUUID(v uuid.UUID) int {
	if c.parent != nil {
		return c.parent.addStaticUUID(v)
	}
	n := c.sb.AddUUID(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d uuid(%q)", n, v.String()))
	}
	return n
}

func (c *Compiler) addStaticRegex(src string, compiled *regexp.Regexp) (int, error) {
	if c.parent != nil {
		return c.parent.addStaticRegex(src, compiled)
	}
	n, err := c.sb.AddRegex(src, compiled)
	if err == nil && c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d re%q", n, src))
	}
	return n, err
}

func (c *Compiler) addStaticRange(v core.IntRange) int {
	if c.parent != nil {
		return c.parent.addStaticRange(v)
	}
	n := c.sb.AddRange(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d range(%d, %d, %d)", n, v.Start, v.Stop, v.Step))
	}
	return n
}

func (c *Compiler) addStaticFormatSpec(v core.FormatSpec) int {
	if c.parent != nil {
		return c.parent.addStaticFormatSpec(v)
	}
	n := c.sb.AddFormatSpec(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d format_spec(%q)", n, v.Text))
	}
	return n
}

func (c *Compiler) addStaticCompiledFunction(v core.CompiledFunction) int {
	if c.parent != nil {
		return c.parent.addStaticCompiledFunction(v)
	}
	n := c.sb.AddCompiledFunction(v)
	if c.trace != nil {
		c.printTrace(fmt.Sprintf("CONST %04d %s", n, core.NewStaticCompiledFunctionValue(&v).TypeName()))
	}
	return n
}

func (c *Compiler) addInstruction(i bc.Instruction) int {
	pos := len(c.scopes[c.scopeIndex].Instructions)
	c.scopes[c.scopeIndex].Instructions = append(c.scopes[c.scopeIndex].Instructions, i)
	return pos
}

func (c *Compiler) changeJumpAddr(pos int, addr int) error {
	c.scopes[c.scopeIndex].Instructions[pos].Op3 = uint32(addr)
	return nil
}

func (c *Compiler) emit(node ast.Node, i bc.Instruction) (int, error) {
	return c.emitAt(node, core.NoPos, i)
}

// emitAt is emit with the instruction attributed to at — the operator, bracket or member name of node — instead of
// node's start, so a runtime error raised by that instruction points at the step that failed (each link of `a.b.c`
// reports its own column). An invalid at falls back to node's start.
func (c *Compiler) emitAt(node ast.Node, at core.Pos, i bc.Instruction) (int, error) {
	filePos := at
	if !filePos.IsValid() && node != nil {
		filePos = node.Pos()
	}

	pos := c.addInstruction(i)
	c.scopes[c.scopeIndex].SourceMap[pos] = filePos
	if c.trace != nil {
		t, err := vm.FormatInstructions(c.scopes[c.scopeIndex].Instructions[pos:], pos)
		if err != nil {
			return 0, err
		}
		c.printTrace(fmt.Sprintf("EMIT  %s", t[0]))
	}

	return pos, nil
}

func (c *Compiler) printTrace(a ...any) {
	const (
		dots = ". . . . . . . . . . . . . . . . . . . . . . . . . . . . . . . "
		n    = len(dots)
	)

	i := 2 * c.indent
	for i > n {
		_, _ = fmt.Fprint(c.trace, dots)
		i -= n
	}
	_, _ = fmt.Fprint(c.trace, dots[0:i])
	_, _ = fmt.Fprintln(c.trace, a...)
}

// joinNamePath extends the static name path prefix by segment: "x" and "a" make "x.a"; an empty prefix (no path
// so far) answers segment alone.
func joinNamePath(prefix, segment string) string {
	if prefix == "" {
		return segment
	}
	return prefix + "." + segment
}

// targetNamePath answers the static name path of an assignment target — the name a function literal assigned to it
// takes: walking from the target's outermost step inward, each static step adds a segment — `.field`, a constant
// string index `["h"]` (the same as `.h`), the variable at the root — and the first other step (an integer or
// computed index, a call) ends the walk with the segments collected so far: `a.b.c` → "a.b.c", `obj["h"]` → "obj.h",
// `arr[i].h` → "h", `arr[0]` → "". The blank `_` names nothing.
func targetNamePath(expr ast.Expression) string {
	path := ""
	for {
		switch t := expr.(type) {
		case *expression.Identifier:
			if t.Name == "_" {
				return path
			}
			return joinSegment(t.Name, path)
		case *expression.Selector:
			sel, ok := t.Sel.(*scalar.String)
			if !ok {
				return path
			}
			path = joinSegment(sel.Value, path)
			expr = t.Expr
		case *expression.Index:
			key, ok := t.Index.(*scalar.String)
			if !ok {
				return path
			}
			path = joinSegment(key.Value, path)
			expr = t.Expr
		default:
			return path
		}
	}
}

// joinSegment prepends segment to the path collected so far (walking inward, toward the root).
func joinSegment(segment, path string) string {
	if path == "" {
		return segment
	}
	return segment + "." + path
}

// fileStem answers a file's name without its directory and extension — what the main script's file names its body
// ("q.kvn" → "q"); a source module's body is named by the module (bodyName).
func fileStem(name string) string {
	base := filepath.Base(name)
	if stem := strings.TrimSuffix(base, filepath.Ext(base)); stem != "" {
		return stem
	}
	return base
}

// bodyName answers the name of the body this compiler builds: a source module's name, else the main script's file
// stem ("q.kvn" → "q"; a script the embedder compiles has the file name Script gives it, "(main)").
func (c *Compiler) bodyName() string {
	if c.moduleName != "" {
		return c.moduleName
	}
	return fileStem(c.file.Name)
}

// loc resolves a file-set position into the location a function carries (core.Loc), the file spelled as trace
// lines spell it.
func (c *Compiler) loc(p core.Pos) core.Loc {
	fp := c.file.Set().Position(p)
	return core.Loc{File: fp.Filename, Line: fp.Line, Column: fp.Column}
}

// assignTargetRoot answers the name an assignment target is rooted at and whether the target is a selector/index
// chain on it (`a`, `a.b`, `a[k].c`). A chain rooted at anything but a name answers "" — refused by
// resolveAssignSymbol as an unresolved reference.
// unrootedTargetMessage is the compile error of an assignment target that no write can reach: one that is not a
// variable, or an index or a selector chain rooted at one (`f().x = 1`, `[1, 2][0] = 5`, `a[0:1] = v`).
func unrootedTargetMessage(target ast.Expression) string {
	switch t := target.(type) {
	case *expression.IndexList:
		if t.Subset {
			return fmt.Sprintf("cannot assign to the subset access %s: a subset is read, never assigned", target.String())
		}
	}
	return fmt.Sprintf("cannot assign to %s: the target must be a variable, or an index or a selector rooted at one", target.String())
}

func assignTargetRoot(expr ast.Expression) (name string, hasSelector bool) {
	for {
		switch term := expr.(type) {
		case *expression.Selector:
			expr, hasSelector = term.Expr, true
		case *expression.Index:
			expr, hasSelector = term.Expr, true
		case *expression.Identifier:
			return term.Name, hasSelector
		default:
			return "", hasSelector
		}
	}
}

func tracec(c *Compiler, msg string) *Compiler {
	c.printTrace(msg, "{")
	c.indent++
	return c
}

func untracec(c *Compiler) {
	c.indent--
	c.printTrace("}")
}

// optimizeFunc performs some code-level optimization for the current function instructions. It also removes unreachable
// (dead code) instructions and adds "returns" instruction if needed.
func (c *Compiler) optimizeFunc(node ast.Node) (err error) {
	// any instructions between RETURN and the function end or instructions between RETURN and jump target position are
	// considered as unreachable.

	// pass 1. eliminate dead code
	// Only jump targets discovered from already-reachable instructions may revive code.
	// This avoids reviving unreachable blocks via jumps that themselves are in dead code.
	var newInsts bc.Instructions
	posMap := make(map[int]int) // old position to new position
	reachableDsts := make(map[int]bool)
	var deadCode bool
	err = iterateInstructions(c.scopes[c.scopeIndex].Instructions, func(pos int, ci bc.Instruction) (bool, error) {
		switch {
		case reachableDsts[pos]:
			deadCode = false
		case deadCode && ci.Op != opcodes.NoResults && ci.Op != opcodes.CheckResult:
			// kept when unreachable: the end a recovered raise resumes at (VM.tryRecover)
			return true, nil
		}

		posMap[pos] = len(newInsts)
		newInsts = append(newInsts, ci)

		switch ci.Op {
		case opcodes.Jump, opcodes.JumpFalsy, opcodes.AndJump, opcodes.OrJump, opcodes.JumpDefined, opcodes.JumpPassed:
			reachableDsts[int(ci.Op3)] = true
		case opcodes.Return:
			deadCode = true
		}

		return true, nil
	})
	if err != nil {
		return err
	}

	// pass 2. update jump positions
	var li bc.Instruction
	var appendReturn bool
	endPos := len(c.scopes[c.scopeIndex].Instructions)
	newEndPost := len(newInsts)

	err = iterateInstructions(newInsts, func(pos int, ci bc.Instruction) (bool, error) {
		switch ci.Op {
		case opcodes.Jump, opcodes.JumpFalsy, opcodes.AndJump, opcodes.OrJump, opcodes.JumpDefined, opcodes.JumpPassed:
			newDst, ok := posMap[int(ci.Op3)]
			if ok {
				t := ci
				t.Op3 = uint32(newDst)
				newInsts[pos] = t
			} else if endPos == int(ci.Op3) {
				// there's a jump instruction that jumps to the end of function compiler should append "return".
				t := ci
				t.Op3 = uint32(newEndPost)
				newInsts[pos] = t
				appendReturn = true
			} else {
				return false, c.errorf(errs.KindInternal, node, "invalid jump position: %d", newDst)
			}
		}
		li = ci
		return true, nil
	})
	if err != nil {
		return err
	}
	if li.Op != opcodes.Return && li.Op != opcodes.NoResults {
		appendReturn = true
	}

	// pass 3. update source map
	newSourceMap := make(map[int]core.Pos)
	for pos, srcPos := range c.scopes[c.scopeIndex].SourceMap {
		newPos, ok := posMap[pos]
		if ok {
			newSourceMap[newPos] = srcPos
		}
	}
	c.scopes[c.scopeIndex].Instructions = newInsts
	c.scopes[c.scopeIndex].SourceMap = newSourceMap

	// append "return"
	if appendReturn {
		_, err = c.emit(node, NewReturn(false))
		if err != nil {
			return err
		}
	}

	return nil
}

func iterateInstructions(is bc.Instructions, fn func(int, bc.Instruction) (bool, error)) error {
	for pos, i := range is {
		r, err := fn(pos, i)
		if err != nil {
			return err
		}
		if !r {
			break
		}
	}
	return nil
}
