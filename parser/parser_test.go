package parser_test

import (
	"errors"
	"fmt"
	"io"
	"math/rand"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/ast/expression/composite"
	"github.com/jokruger/kavun/ast/expression/scalar"
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/internal/ast/pos"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/parser"
)

var testFileSet = ast.NewFileSet()

type scanResult struct {
	Token   token.Token
	Literal string
	Line    int
	Column  int
}

func scanExpect(t *testing.T, input string, mode parser.ScanMode, expected ...scanResult) {
	testFile := testFileSet.AddFile("test", -1, len(input))

	s := parser.NewScanner(
		testFile,
		[]byte(input),
		func(_ ast.SourceFilePos, msg string) { require.Fail(t, msg) },
		mode,
	)

	for idx, e := range expected {
		tok, literal, at := s.Scan()

		filePos := testFile.Position(at)

		require.Equal(t, e.Token, tok, "[%d] expected: %s, actual: %s", idx, e.Token.String(), tok.String())
		require.Equal(t, e.Literal, literal)
		require.Equal(t, e.Line, filePos.Line)
		require.Equal(t, e.Column, filePos.Column)
	}

	tok, _, _ := s.Scan()
	require.Equal(t, token.Token(tokens.EOF), tok, "more tokens left")
	require.Equal(t, 0, s.ErrorCount())
}

func countLines(s string) int {
	if s == "" {
		return 0
	}
	n := 1
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			n++
		}
	}
	return n
}

type pfn func(int, int) pos.Pos              // position conversion function
type expectedFn func(at pfn) []ast.Statement // callback function to return expected results

type parseTracer struct {
	out []string
}

func (o *parseTracer) Write(p []byte) (n int, err error) {
	o.out = append(o.out, string(p))
	return len(p), nil
}

func expectParse(t *testing.T, input string, fn expectedFn) {
	testFileSet := ast.NewFileSet()
	testFile := testFileSet.AddFile("test", -1, len(input))

	var ok bool
	defer func() {
		if !ok {
			// print trace
			tr := &parseTracer{}
			p := parser.NewParser(testFile, []byte(input), tr)
			actual, _ := p.ParseFile()
			if actual != nil {
				t.Logf("Parsed:\n%s", actual.String())
			}
			t.Logf("Trace:\n%s", strings.Join(tr.out, ""))
		}
	}()

	p := parser.NewParser(testFile, []byte(input), nil)
	actual, err := p.ParseFile()
	require.NoError(t, err)

	expected := fn(func(line, column int) pos.Pos {
		return pos.Pos(int(testFile.LineStart(line)) + (column - 1))
	})
	require.Equal(t, len(expected), len(actual.Stmts))

	for i := 0; i < len(expected); i++ {
		equalStmt(t, expected[i], actual.Stmts[i])
	}

	ok = true
}

func expectParseError(t *testing.T, input string) {
	testFileSet := ast.NewFileSet()
	testFile := testFileSet.AddFile("test", -1, len(input))

	var ok bool
	defer func() {
		if !ok {
			// print trace
			tr := &parseTracer{}
			p := parser.NewParser(testFile, []byte(input), tr)
			_, _ = p.ParseFile()
			t.Logf("Trace:\n%s", strings.Join(tr.out, ""))
		}
	}()

	p := parser.NewParser(testFile, []byte(input), nil)
	_, err := p.ParseFile()
	require.Error(t, err)
	ok = true
}

func expectParseString(t *testing.T, input, expected string) {
	var ok bool
	defer func() {
		if !ok {
			// print trace
			tr := &parseTracer{}
			_, _ = parseSource("test", []byte(input), tr)
			t.Logf("Trace:\n%s", strings.Join(tr.out, ""))
		}
	}()

	actual, err := parseSource("test", []byte(input), nil)
	require.NoError(t, err)
	require.Equal(t, expected, actual.String())
	ok = true
}

func stmts(s ...ast.Statement) []ast.Statement {
	return s
}

func exprStmt(x ast.Expression) *statement.Expression {
	return &statement.Expression{Expr: x}
}

func assignStmt(lhs, rhs []ast.Expression, token token.Token, at pos.Pos) *statement.Assign {
	return &statement.Assign{LHS: lhs, RHS: rhs, Token: token, TokenPos: at}
}

func emptyStmt(implicit bool, at pos.Pos) *statement.Empty {
	return &statement.Empty{Implicit: implicit, Semicolon: at}
}

func returnStmt(at pos.Pos, result ast.Expression) *statement.Return {
	if result == nil {
		return &statement.Return{ReturnPos: at}
	}
	return &statement.Return{Results: []ast.Expression{result}, ReturnPos: at}
}

func forStmt(
	init ast.Statement,
	cond ast.Expression,
	post ast.Statement,
	body *statement.Block,
	at pos.Pos,
) *statement.For {
	return &statement.For{
		Cond: cond, Init: init, Post: post, Body: body, ForPos: at,
	}
}

func forInStmt(
	key, value *expression.Identifier,
	seq ast.Expression,
	body *statement.Block,
	at pos.Pos,
) *statement.ForIn {
	return &statement.ForIn{
		Key: key, Value: value, Iterable: seq, Body: body, ForPos: at,
	}
}

func ifStmt(
	init ast.Statement,
	cond ast.Expression,
	body *statement.Block,
	elseStmt ast.Statement,
	at pos.Pos,
) *statement.If {
	return &statement.If{
		Init: init, Cond: cond, Body: body, Else: elseStmt, IfPos: at,
	}
}

func incDecStmt(
	expr ast.Expression,
	tok token.Token,
	at pos.Pos,
) *statement.IncDec {
	return &statement.IncDec{Expr: expr, Token: tok, TokenPos: at}
}

func funcType(params *expression.Identifiers, at pos.Pos) *expression.FunctionType {
	return &expression.FunctionType{Params: params, FuncPos: at}
}

func blockStmt(lbrace, rbrace pos.Pos, list ...ast.Statement) *statement.Block {
	return &statement.Block{Stmts: list, LBrace: lbrace, RBrace: rbrace}
}

func ident(name string, at pos.Pos) *expression.Identifier {
	return &expression.Identifier{Name: name, NamePos: at}
}

func identList(
	opening, closing pos.Pos,
	varArgs bool,
	list ...*expression.Identifier,
) *expression.Identifiers {
	return &expression.Identifiers{
		VarArgs: varArgs, List: list, LParen: opening, RParen: closing,
	}
}

func binaryExpr(
	x, y ast.Expression,
	op token.Token,
	at pos.Pos,
) *expression.Binary {
	return &expression.Binary{LHS: x, RHS: y, Token: op, TokenPos: at}
}

func conditional(
	cond, then, els ast.Expression,
	ifPos, thenPos, elsePos pos.Pos,
) *expression.Conditional {
	return &expression.Conditional{
		IfPos: ifPos, Cond: cond, ThenPos: thenPos, Then: then, ElsePos: elsePos, Else: els,
	}
}

func unaryExpr(x ast.Expression, op token.Token, at pos.Pos) *expression.Unary {
	return &expression.Unary{Expr: x, Token: op, TokenPos: at}
}

func importExpr(moduleName string, at pos.Pos) *expression.Import {
	return &expression.Import{
		ModuleName: moduleName, Token: tokens.Import, TokenPos: at,
	}
}

func exprs(list ...ast.Expression) []ast.Expression {
	return list
}

func intLit(value int64, at pos.Pos) *scalar.Int {
	return &scalar.Int{Value: value, ValuePos: at}
}

func floatLit(value float64, at pos.Pos) *scalar.Float {
	return &scalar.Float{Value: value, ValuePos: at}
}

func stringLit(value string, at pos.Pos) *scalar.String {
	return &scalar.String{Value: value, ValuePos: at}
}

func charLit(value rune, at pos.Pos) *scalar.Rune {
	return &scalar.Rune{Value: value, ValuePos: at, Literal: fmt.Sprintf("'%c'", value)}
}

func byteLit(value byte, at pos.Pos) *scalar.Byte {
	return &scalar.Byte{Value: value, ValuePos: at, Literal: fmt.Sprintf("'%c'", value)}
}

func timeLit(value time.Time, at pos.Pos, literal string) *scalar.Time {
	return &scalar.Time{Value: value, ValuePos: at, Literal: literal}
}

func uuidLit(value uuid.UUID, at pos.Pos, literal string) *scalar.UUID {
	return &scalar.UUID{Value: value, ValuePos: at, Literal: literal}
}

func dateLit(value civil.Date, at pos.Pos, literal string) *scalar.Date {
	return &scalar.Date{Value: value, ValuePos: at, Literal: literal}
}

func boolLit(value bool, at pos.Pos) *scalar.Bool {
	return &scalar.Bool{Value: value, ValuePos: at}
}

func undefinedLit(at pos.Pos) *scalar.Undefined {
	return &scalar.Undefined{TokenPos: at}
}

func arrayLit(lbracket, rbracket pos.Pos, list ...ast.Expression) *composite.Array {
	return &composite.Array{LBrack: lbracket, RBrack: rbracket, Elements: list}
}

func dictElementLit(key string, keyPos pos.Pos, colonPos pos.Pos, value ast.Expression) *composite.RecordElement {
	return &composite.RecordElement{
		Key: key, KeyPos: keyPos, ColonPos: colonPos, Value: value,
	}
}

func dictLit(lbrace, rbrace pos.Pos, list ...*composite.RecordElement) *composite.Record {
	return &composite.Record{LBrace: lbrace, RBrace: rbrace, Elements: list}
}

func funcLit(funcType *expression.FunctionType, body *statement.Block) *expression.Function {
	return &expression.Function{Type: funcType, Body: body}
}

func parenExpr(x ast.Expression, lparen, rparen pos.Pos) *expression.Parenthesis {
	return &expression.Parenthesis{Expr: x, LParen: lparen, RParen: rparen}
}

func callExpr(f ast.Expression, lparen, rparen, ellipsis pos.Pos, args ...ast.Expression) *expression.Call {
	return &expression.Call{Func: f, LParen: lparen, RParen: rparen, Ellipsis: ellipsis, Args: args}
}

func methodCallExpr(obj ast.Expression, methodName string, methodPos pos.Pos, lparen, rparen, ellipsis pos.Pos, args ...ast.Expression) *expression.MethodCall {
	return &expression.MethodCall{Object: obj, MethodName: methodName, MethodPos: methodPos, LParen: lparen, RParen: rparen, Ellipsis: ellipsis, Args: args}
}

func indexExpr(x, index ast.Expression, lbrack, rbrack pos.Pos) *expression.Index {
	return &expression.Index{Expr: x, Index: index, LBrack: lbrack, RBrack: rbrack}
}

func sliceExpr(x, low, high ast.Expression, lbrack, rbrack pos.Pos) *expression.Slice {
	return &expression.Slice{Expr: x, Low: low, High: high, LBrack: lbrack, RBrack: rbrack}
}

func sliceExprStep(x, low, high, step ast.Expression, lbrack, rbrack pos.Pos) *expression.Slice {
	return &expression.Slice{Expr: x, Low: low, High: high, Step: step, LBrack: lbrack, RBrack: rbrack}
}

func selectorExpr(x, sel ast.Expression) *expression.Selector {
	return &expression.Selector{Expr: x, Sel: sel}
}

func softIndexExpr(x, index ast.Expression, lbrack, rbrack pos.Pos) *expression.Index {
	return &expression.Index{Expr: x, Index: index, LBrack: lbrack, RBrack: rbrack, Soft: true}
}

func softSelectorExpr(x, sel ast.Expression) *expression.Selector {
	return &expression.Selector{Expr: x, Sel: sel, Soft: true}
}

// typeName is one name of a type expression, starting at `at`.
func typeName(name string, at pos.Pos) ast.TypeName {
	return ast.TypeName{Name: name, NamePos: at, NameEnd: at + pos.Pos(len(name))}
}

func typeExpr(names ...ast.TypeName) *ast.TypeExpr {
	return &ast.TypeExpr{Names: names}
}

// declTarget is a declared target: the type, then the form — "" (a plain name), "?" (soft) or "..." (rest, its
// '...' at ellipsis) — then the name.
func declTarget(te *ast.TypeExpr, form string, name *expression.Identifier, ellipsis ...pos.Pos) *expression.UnpackTarget {
	t := &expression.UnpackTarget{From: te.Pos(), Type: te, Name: name, Soft: form == "?" || form == "...?"}
	if len(ellipsis) > 0 {
		t.Ellipsis = ellipsis[0]
	}
	return t
}

func equalStmt(t *testing.T, expected, actual ast.Statement) {
	if expected == nil || reflect.ValueOf(expected).IsNil() {
		require.Nil(t, actual, "expected nil, but got not nil")
		return
	}
	require.NotNil(t, actual, "expected not nil, but got nil")
	require.IsType(t, expected, actual)

	switch expected := expected.(type) {
	case *statement.Expression:
		equalExpr(t, expected.Expr, actual.(*statement.Expression).Expr)
	case *statement.Empty:
		require.Equal(t, expected.Implicit, actual.(*statement.Empty).Implicit)
		require.Equal(t, expected.Semicolon, actual.(*statement.Empty).Semicolon)
	case *statement.Block:
		require.Equal(t, expected.LBrace, actual.(*statement.Block).LBrace)
		require.Equal(t, expected.RBrace, actual.(*statement.Block).RBrace)
		equalStmts(t, expected.Stmts, actual.(*statement.Block).Stmts)
	case *statement.Assign:
		equalExprs(t, expected.LHS, actual.(*statement.Assign).LHS)
		equalExprs(t, expected.RHS, actual.(*statement.Assign).RHS)
		require.Equal(t, int(expected.Token), int(actual.(*statement.Assign).Token))
		require.Equal(t, int(expected.TokenPos), int(actual.(*statement.Assign).TokenPos))
	case *statement.If:
		equalStmt(t, expected.Init, actual.(*statement.If).Init)
		equalExpr(t, expected.Cond, actual.(*statement.If).Cond)
		equalStmt(t, expected.Body, actual.(*statement.If).Body)
		equalStmt(t, expected.Else, actual.(*statement.If).Else)
		require.Equal(t, expected.IfPos, actual.(*statement.If).IfPos)
	case *statement.IncDec:
		equalExpr(t, expected.Expr, actual.(*statement.IncDec).Expr)
		require.Equal(t, expected.Token, actual.(*statement.IncDec).Token)
		require.Equal(t, expected.TokenPos, actual.(*statement.IncDec).TokenPos)
	case *statement.For:
		equalStmt(t, expected.Init, actual.(*statement.For).Init)
		equalExpr(t, expected.Cond, actual.(*statement.For).Cond)
		equalStmt(t, expected.Post, actual.(*statement.For).Post)
		equalStmt(t, expected.Body, actual.(*statement.For).Body)
		require.Equal(t, expected.ForPos, actual.(*statement.For).ForPos)
	case *statement.ForIn:
		equalExpr(t, expected.Key, actual.(*statement.ForIn).Key)
		equalExpr(t, expected.Value, actual.(*statement.ForIn).Value)
		equalExpr(t, expected.Iterable, actual.(*statement.ForIn).Iterable)
		equalStmt(t, expected.Body, actual.(*statement.ForIn).Body)
		require.Equal(t, expected.ForPos, actual.(*statement.ForIn).ForPos)
		equalForInDecl(t, expected.KeyDecl, actual.(*statement.ForIn).KeyDecl)
		equalForInDecl(t, expected.ValueDecl, actual.(*statement.ForIn).ValueDecl)
	case *statement.Return:
		equalExprs(t, expected.Results, actual.(*statement.Return).Results)
		require.Equal(t, expected.Ellipsis, actual.(*statement.Return).Ellipsis)
		require.Equal(t, expected.ReturnPos, actual.(*statement.Return).ReturnPos)
	case *statement.Branch:
		require.Equal(t, expected.Token, actual.(*statement.Branch).Token)
		require.Equal(t, expected.TokenPos, actual.(*statement.Branch).TokenPos)
	default:
		panic(fmt.Errorf("unknown type: %T", expected))
	}
}

func equalExpr(t *testing.T, expected, actual ast.Expression) {
	if expected == nil || reflect.ValueOf(expected).IsNil() {
		require.Nil(t, actual, "expected nil, but got not nil")
		return
	}
	require.NotNil(t, actual, "expected not nil, but got nil")
	require.IsType(t, expected, actual)

	switch expected := expected.(type) {
	case *expression.Identifier:
		require.Equal(t, expected.Name, actual.(*expression.Identifier).Name)
		require.Equal(t, int(expected.NamePos), int(actual.(*expression.Identifier).NamePos))
	case *scalar.Int:
		require.Equal(t, expected.Value, actual.(*scalar.Int).Value)
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.Int).ValuePos))
	case *scalar.Float:
		require.Equal(t, expected.Value, actual.(*scalar.Float).Value)
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.Float).ValuePos))
	case *scalar.Bool:
		require.Equal(t, expected.Value, actual.(*scalar.Bool).Value)
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.Bool).ValuePos))
	case *scalar.Undefined:
		require.Equal(t, int(expected.TokenPos), int(actual.(*scalar.Undefined).TokenPos))
	case *scalar.Rune:
		require.Equal(t, expected.Value, actual.(*scalar.Rune).Value)
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.Rune).ValuePos))
	case *scalar.Byte:
		require.Equal(t, expected.Value, actual.(*scalar.Byte).Value)
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.Byte).ValuePos))
	case *scalar.String:
		require.Equal(t, expected.Value, actual.(*scalar.String).Value)
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.String).ValuePos))
	case *scalar.Bytes:
		require.Equal(t, expected.Value, actual.(*scalar.Bytes).Value)
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.Bytes).ValuePos))
	case *scalar.Time:
		require.True(t, expected.Value.Equal(actual.(*scalar.Time).Value))
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.Time).ValuePos))
	case *scalar.UUID:
		require.True(t, expected.Value == actual.(*scalar.UUID).Value)
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.UUID).ValuePos))
		require.Equal(t, expected.Literal, actual.(*scalar.UUID).Literal)
	case *scalar.Regex:
		require.Equal(t, expected.Pattern, actual.(*scalar.Regex).Pattern)
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.Regex).ValuePos))
		require.Equal(t, expected.Literal, actual.(*scalar.Regex).Literal)
		// the parser keeps the pattern it compiled, so the compiler never compiles the literal again
		compiled := actual.(*scalar.Regex).Compiled
		require.True(t, compiled != nil && compiled.String() == expected.Pattern, "compiled form kept")
	case *scalar.Date:
		require.Equal(t, expected.Value.String(), actual.(*scalar.Date).Value.String())
		require.Equal(t, int(expected.ValuePos), int(actual.(*scalar.Date).ValuePos))
	case *composite.Array:
		require.Equal(t, expected.LBrack, actual.(*composite.Array).LBrack)
		require.Equal(t, expected.RBrack, actual.(*composite.Array).RBrack)
		equalExprs(t, expected.Elements, actual.(*composite.Array).Elements)
	case *composite.Record:
		require.Equal(t, expected.LBrace, actual.(*composite.Record).LBrace)
		require.Equal(t, expected.RBrace, actual.(*composite.Record).RBrace)
		equalMapElements(t, expected.Elements, actual.(*composite.Record).Elements)
	case *expression.Binary:
		equalExpr(t, expected.LHS, actual.(*expression.Binary).LHS)
		equalExpr(t, expected.RHS, actual.(*expression.Binary).RHS)
		require.Equal(t, expected.Token, actual.(*expression.Binary).Token)
		require.Equal(t, expected.TokenPos, actual.(*expression.Binary).TokenPos)
	case *expression.Unary:
		equalExpr(t, expected.Expr, actual.(*expression.Unary).Expr)
		require.Equal(t, expected.Token, actual.(*expression.Unary).Token)
		require.Equal(t, expected.TokenPos, actual.(*expression.Unary).TokenPos)
	case *expression.Function:
		equalFuncType(t, expected.Type, actual.(*expression.Function).Type)
		equalStmt(t, expected.Body, actual.(*expression.Function).Body)
	case *expression.Call:
		equalExpr(t, expected.Func, actual.(*expression.Call).Func)
		require.Equal(t, expected.LParen, actual.(*expression.Call).LParen)
		require.Equal(t, expected.RParen, actual.(*expression.Call).RParen)
		equalExprs(t, expected.Args, actual.(*expression.Call).Args)
	case *expression.MethodCall:
		equalExpr(t, expected.Object, actual.(*expression.MethodCall).Object)
		require.Equal(t, expected.MethodName, actual.(*expression.MethodCall).MethodName)
		require.Equal(t, expected.MethodPos, actual.(*expression.MethodCall).MethodPos)
		require.Equal(t, expected.LParen, actual.(*expression.MethodCall).LParen)
		require.Equal(t, expected.RParen, actual.(*expression.MethodCall).RParen)
		require.Equal(t, expected.Ellipsis, actual.(*expression.MethodCall).Ellipsis)
		equalExprs(t, expected.Args, actual.(*expression.MethodCall).Args)
		require.Equal(t, expected.Soft, actual.(*expression.MethodCall).Soft)
	case *expression.Parenthesis:
		equalExpr(t, expected.Expr, actual.(*expression.Parenthesis).Expr)
		require.Equal(t, expected.LParen, actual.(*expression.Parenthesis).LParen)
		require.Equal(t, expected.RParen, actual.(*expression.Parenthesis).RParen)
	case *expression.Index:
		equalExpr(t, expected.Expr, actual.(*expression.Index).Expr)
		equalExpr(t, expected.Index, actual.(*expression.Index).Index)
		require.Equal(t, expected.LBrack, actual.(*expression.Index).LBrack)
		require.Equal(t, expected.RBrack, actual.(*expression.Index).RBrack)
		require.Equal(t, expected.Soft, actual.(*expression.Index).Soft)
	case *expression.Slice:
		equalExpr(t, expected.Expr, actual.(*expression.Slice).Expr)
		equalExpr(t, expected.Low, actual.(*expression.Slice).Low)
		equalExpr(t, expected.High, actual.(*expression.Slice).High)
		equalExpr(t, expected.Step, actual.(*expression.Slice).Step)
		require.Equal(t, expected.SoftLow, actual.(*expression.Slice).SoftLow)
		require.Equal(t, expected.SoftHigh, actual.(*expression.Slice).SoftHigh)
		require.Equal(t, expected.LBrack, actual.(*expression.Slice).LBrack)
		require.Equal(t, expected.RBrack, actual.(*expression.Slice).RBrack)
	case *expression.Range:
		equalExpr(t, expected.Low, actual.(*expression.Range).Low)
		equalExpr(t, expected.High, actual.(*expression.Range).High)
		equalExpr(t, expected.Step, actual.(*expression.Range).Step)
	case *expression.IndexList:
		equalExpr(t, expected.Expr, actual.(*expression.IndexList).Expr)
		require.Equal(t, len(expected.Items), len(actual.(*expression.IndexList).Items))
		for i, it := range expected.Items {
			equalExpr(t, it.Key, actual.(*expression.IndexList).Items[i].Key)
			require.Equal(t, it.Soft, actual.(*expression.IndexList).Items[i].Soft)
		}
		require.Equal(t, expected.Subset, actual.(*expression.IndexList).Subset)
		require.Equal(t, expected.At, actual.(*expression.IndexList).At)
		require.Equal(t, expected.LBrack, actual.(*expression.IndexList).LBrack)
		require.Equal(t, expected.RBrack, actual.(*expression.IndexList).RBrack)
	case *expression.NameList:
		equalExpr(t, expected.Expr, actual.(*expression.NameList).Expr)
		require.True(t, reflect.DeepEqual(expected.Names, actual.(*expression.NameList).Names), "names")
		require.Equal(t, expected.LParen, actual.(*expression.NameList).LParen)
		require.Equal(t, expected.RParen, actual.(*expression.NameList).RParen)
	case *expression.Selector:
		equalExpr(t, expected.Expr, actual.(*expression.Selector).Expr)
		equalExpr(t, expected.Sel, actual.(*expression.Selector).Sel)
		require.Equal(t, expected.Soft, actual.(*expression.Selector).Soft)
	case *expression.Import:
		require.Equal(t, expected.ModuleName, actual.(*expression.Import).ModuleName)
		require.Equal(t, int(expected.TokenPos), int(actual.(*expression.Import).TokenPos))
		require.Equal(t, expected.Token, actual.(*expression.Import).Token)
	case *expression.Conditional:
		a := actual.(*expression.Conditional)
		equalExpr(t, expected.Cond, a.Cond)
		equalExpr(t, expected.Then, a.Then)
		equalExpr(t, expected.Else, a.Else)
		require.Equal(t, expected.IfPos, a.IfPos)
		require.Equal(t, expected.ThenPos, a.ThenPos)
		require.Equal(t, expected.ElsePos, a.ElsePos)
	case *expression.UnpackTarget:
		a := actual.(*expression.UnpackTarget)
		require.Equal(t, expected.From, a.From)
		require.Equal(t, expected.Ellipsis, a.Ellipsis)
		require.Equal(t, expected.Soft, a.Soft)
		equalTypeExpr(t, expected.Type, a.Type)
		equalExpr(t, expected.Name, a.Name)
	default:
		panic(fmt.Errorf("unknown type: %T", expected))
	}
}

func equalFuncType(t *testing.T, expected, actual *expression.FunctionType) {
	require.Equal(t, expected.Params.LParen, actual.Params.LParen)
	require.Equal(t, expected.Params.RParen, actual.Params.RParen)
	require.Equal(t, expected.Params.VarArgs, actual.Params.VarArgs)
	equalIdents(t, expected.Params.List, actual.Params.List)
	require.Equal(t, len(expected.Params.Params), len(actual.Params.Params))
	for i, d := range expected.Params.Params {
		a := actual.Params.Params[i]
		equalTypeExpr(t, d.Type, a.Type)
		require.Equal(t, d.Soft, a.Soft)
		equalExpr(t, d.Default, a.Default)
	}
	require.Equal(t, len(expected.Results), len(actual.Results))
	for i, r := range expected.Results {
		a := actual.Results[i]
		equalTypeExpr(t, r.Type, a.Type)
		require.Equal(t, r.Soft, a.Soft)
		if r.Name == nil {
			require.Nil(t, a.Name)
		} else {
			equalExpr(t, r.Name, a.Name)
		}
		equalExpr(t, r.Value, a.Value)
	}
}

func equalForInDecl(t *testing.T, expected, actual *statement.ForInDecl) {
	if expected == nil {
		require.Nil(t, actual, "for-in declaration")
		return
	}
	require.NotNil(t, actual, "for-in declaration")
	equalTypeExpr(t, expected.Type, actual.Type)
	require.Equal(t, expected.Soft, actual.Soft)
}

func equalTypeExpr(t *testing.T, expected, actual *ast.TypeExpr) {
	if expected == nil {
		require.Nil(t, actual, "type expression")
		return
	}
	require.NotNil(t, actual, "type expression")
	require.True(t, reflect.DeepEqual(expected.Names, actual.Names), "type expression %s, got %s", expected, actual)
}

func equalIdents(t *testing.T, expected, actual []*expression.Identifier) {
	require.Equal(t, len(expected), len(actual))
	for i := 0; i < len(expected); i++ {
		equalExpr(t, expected[i], actual[i])
	}
}

func equalExprs(t *testing.T, expected, actual []ast.Expression) {
	require.Equal(t, len(expected), len(actual))
	for i := 0; i < len(expected); i++ {
		equalExpr(t, expected[i], actual[i])
	}
}

func equalStmts(t *testing.T, expected, actual []ast.Statement) {
	require.Equal(t, len(expected), len(actual))
	for i := 0; i < len(expected); i++ {
		equalStmt(t, expected[i], actual[i])
	}
}

func equalMapElements(
	t *testing.T,
	expected, actual []*composite.RecordElement,
) {
	require.Equal(t, len(expected), len(actual))
	for i := 0; i < len(expected); i++ {
		require.Equal(t, expected[i].Key, actual[i].Key)
		require.Equal(t, expected[i].KeyPos, actual[i].KeyPos)
		require.Equal(t, expected[i].ColonPos, actual[i].ColonPos)
		equalExpr(t, expected[i].Value, actual[i].Value)
	}
}

func parseSource(
	filename string,
	src []byte,
	trace io.Writer,
) (res *ast.File, err error) {
	fileSet := ast.NewFileSet()
	file := fileSet.AddFile(filename, -1, len(src))
	p := parser.NewParser(file, src, trace)
	return p.ParseFile()
}

func TestScanner_Scan(t *testing.T) {
	var testCases = [...]struct {
		token   token.Token
		literal string
	}{
		{tokens.Comment, "/* a comment */"},
		{tokens.Comment, "// a comment \n"},
		{tokens.Comment, "/*\r*/"},
		{tokens.Comment, "/**\r/*/"},
		{tokens.Comment, "/**\r\r/*/"},
		{tokens.Comment, "//\r\n"},
		{tokens.Ident, "foobar"},
		{tokens.Ident, "a۰۱۸"},
		{tokens.Ident, "foo६४"},
		{tokens.Ident, "bar９８７６"},
		{tokens.Ident, "ŝ"},
		{tokens.Ident, "ŝfoo"},
		{tokens.Int, "0"},
		{tokens.Int, "1"},
		{tokens.Int, "123456789012345678890"},
		{tokens.Int, "01234567"},
		{tokens.Int, "0xcafebabe"},
		{tokens.Float, "0."},
		{tokens.Float, ".0"},
		{tokens.Float, "3.14159265"},
		{tokens.Float, "1e0"},
		{tokens.Float, "1e+100"},
		{tokens.Float, "1e-100"},
		{tokens.Float, "2.71828e-1000"},
		{tokens.Float, "1f"},
		{tokens.Float, "1.5f"},
		{tokens.Decimal, "1d"},
		{tokens.Decimal, "1.23d"},
		{tokens.Char, "'a'"},
		{tokens.ByteChar, "b'a'"},
		{tokens.Char, "'\\000'"},
		{tokens.Char, "'\\xFF'"},
		{tokens.Char, "'\\uff16'"},
		{tokens.Char, "'\\U0000ff16'"},
		{tokens.String, "`foobar`"},
		{tokens.BytesString, `b"foobar"`},
		{tokens.TimeString, `t"2024-01-01T00:00:00Z"`},
		{tokens.DateString, `d"2024-01-01"`},
		{tokens.UUIDString, `uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"`},
		{tokens.RegexString, `re"[0-9]+"`},
		{tokens.RegexString, `re"say \"hi\""`},
		{tokens.RegexString, `re"a\\"`},
		{tokens.RegexString, `re"\d\pL\x41"`},
		{tokens.RawString, `r"\d+\w"`},
		{tokens.RawString, `r"say \"hi\""`},
		{tokens.RawString, `r"a\\b"`},
		{tokens.String, "`" + `foo
	                        bar` +
			"`",
		},
		{tokens.String, "`\r`"},
		{tokens.String, "`foo\r\nbar`"},
		{tokens.Add, "+"},
		{tokens.Sub, "-"},
		{tokens.Mul, "*"},
		{tokens.Quo, "/"},
		{tokens.Rem, "%"},
		{tokens.And, "&"},
		{tokens.Or, "|"},
		{tokens.Xor, "^"},
		{tokens.Shl, "<<"},
		{tokens.Shr, ">>"},
		{tokens.AndNot, "&^"},
		{tokens.AddAssign, "+="},
		{tokens.SubAssign, "-="},
		{tokens.MulAssign, "*="},
		{tokens.QuoAssign, "/="},
		{tokens.RemAssign, "%="},
		{tokens.AndAssign, "&="},
		{tokens.OrAssign, "|="},
		{tokens.XorAssign, "^="},
		{tokens.ShlAssign, "<<="},
		{tokens.ShrAssign, ">>="},
		{tokens.AndNotAssign, "&^="},
		{tokens.LAnd, "&&"},
		{tokens.LOr, "||"},
		{tokens.Inc, "++"},
		{tokens.Dec, "--"},
		{tokens.Equal, "=="},
		{tokens.Less, "<"},
		{tokens.Greater, ">"},
		{tokens.Assign, "="},
		{tokens.Not, "!"},
		{tokens.NotEqual, "!="},
		{tokens.LessEq, "<="},
		{tokens.GreaterEq, ">="},
		{tokens.Define, ":="},
		{tokens.Ellipsis, "..."},
		{tokens.DotDot, ".."},
		{tokens.LParen, "("},
		{tokens.LBrack, "["},
		{tokens.LBrace, "{"},
		{tokens.Comma, ","},
		{tokens.Period, "."},
		{tokens.RParen, ")"},
		{tokens.RBrack, "]"},
		{tokens.RBrace, "}"},
		{tokens.Semicolon, ";"},
		{tokens.Colon, ":"},
		{tokens.Question, "?"},
		{tokens.QuestionAssign, "?="},
		{tokens.At, "@"},
		{tokens.Fallback, "??"},
		{tokens.FallbackAssign, "??="},
		{tokens.Break, "break"},
		{tokens.Continue, "continue"},
		{tokens.Else, "else"},
		{tokens.For, "for"},
		{tokens.Func, "func"},
		{tokens.If, "if"},
		{tokens.Return, "return"},
		{tokens.Export, "export"},
		{tokens.NotKw, "not"},
	}

	// combine
	var lines []string
	var lineSum int
	lineNos := make([]int, len(testCases))
	columnNos := make([]int, len(testCases))
	for i, tc := range testCases {
		// add 0-2 lines before each test case
		emptyLines := rand.Intn(3)
		for j := 0; j < emptyLines; j++ {
			lines = append(lines, strings.Repeat(" ", rand.Intn(10)))
		}

		// add test case line with some whitespaces around it
		emptyColumns := rand.Intn(10)
		lines = append(lines, fmt.Sprintf("%s%s%s",
			strings.Repeat(" ", emptyColumns),
			tc.literal,
			strings.Repeat(" ", rand.Intn(10))))

		lineNos[i] = lineSum + emptyLines + 1
		lineSum += emptyLines + countLines(tc.literal)
		columnNos[i] = emptyColumns + 1
	}

	// expected results
	var expected []scanResult
	var expectedSkipComments []scanResult
	for i, tc := range testCases {
		// expected literal
		var expectedLiteral string
		switch tc.token {
		case tokens.Comment:
			// strip CRs in comments
			expectedLiteral = string(parser.StripCR([]byte(tc.literal), tc.literal[1] == '*'))

			//-style comment literal doesn't contain newline
			if expectedLiteral[1] == '/' {
				expectedLiteral = expectedLiteral[:len(expectedLiteral)-1]
			}
		case tokens.Ident:
			expectedLiteral = tc.literal
		case tokens.ByteChar:
			expectedLiteral = tc.literal[1:]
		case tokens.RunesString, tokens.BytesString, tokens.TimeString, tokens.DateString, tokens.RawString, tokens.FString:
			expectedLiteral = tc.literal[1:]
		case tokens.UUIDString:
			expectedLiteral = tc.literal[len("uuid"):]
		case tokens.RegexString:
			expectedLiteral = tc.literal[len("re"):]
		case tokens.Semicolon:
			expectedLiteral = ";"
		default:
			if tc.token.IsLiteral() {
				// strip CRs in raw string
				expectedLiteral = tc.literal
				if expectedLiteral[0] == '`' {
					expectedLiteral = string(parser.StripCR([]byte(expectedLiteral), false))
				}
			} else if tc.token.IsKeyword() {
				expectedLiteral = tc.literal
			}
		}

		res := scanResult{
			Token:   tc.token,
			Literal: expectedLiteral,
			Line:    lineNos[i],
			Column:  columnNos[i],
		}

		expected = append(expected, res)
		if tc.token != tokens.Comment {
			expectedSkipComments = append(expectedSkipComments, res)
		}
	}

	scanExpect(t, strings.Join(lines, "\n"), parser.ScanComments|parser.DoNotInsertSemis, expected...)
	scanExpect(t, strings.Join(lines, "\n"), parser.DoNotInsertSemis, expectedSkipComments...)
}

func TestStripCR(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input  string
		expect string
	}{
		{"//\n", "//\n"},
		{"//\r\n", "//\n"},
		{"//\r\r\r\n", "//\n"},
		{"//\r*\r/\r\n", "//*/\n"},
		{"/**/", "/**/"},
		{"/*\r/*/", "/*/*/"},
		{"/*\r*/", "/**/"},
		{"/**\r/*/", "/**\r/*/"},
		{"/*\r/\r*\r/*/", "/*/*\r/*/"},
		{"/*\r\r\r\r*/", "/**/"},
	} {
		actual := string(parser.StripCR([]byte(tc.input), len(tc.input) >= 2 && tc.input[1] == '*'))
		require.Equal(t, tc.expect, actual)
	}
}

func TestParserError(t *testing.T) {
	t.Parallel()
	err := &parser.Error{Pos: ast.SourceFilePos{
		Offset: 10, Line: 1, Column: 10,
	}, Msg: "test"}
	require.Equal(t, "Parse Error: test\n\tat 1:10", err.Error())
}

func TestParseByteLiteral(t *testing.T) {
	t.Parallel()
	expectParse(t, `b'A'`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(byteLit('A', p(1, 1))))
	})

	expectParseError(t, `b''`)
	expectParseError(t, `b'AB'`)
	expectParseError(t, `b'😀'`)

	// the content is read as b"…" reads it and must come to exactly one octet
	byteOf := func(src string) byte {
		t.Helper()
		x, err := parseFirstExpr(t, src)
		require.NoError(t, err)
		return x.(*scalar.Byte).Value
	}
	for src, want := range map[string]byte{
		`b'A'`: 'A', `b'\n'`: '\n', `b'\x41'`: 'A', `b'\u0041'`: 'A', `b'\U00000041'`: 'A', `b'\101'`: 'A',
		`b'\''`: '\'', `b'\\'`: '\\', `b'"'`: '"', `b'\x00'`: 0, `b'\x7f'`: 0x7F, `b'\x80'`: 0x80, `b'\xff'`: 0xFF, `b'\377'`: 0xFF,
	} {
		require.Equal(t, want, byteOf(src), src)
	}
	oneOctet := func(src, octets string) {
		t.Helper()
		_, err := parseFirstExpr(t, src)
		require.Error(t, err)
		want := `a byte literal is one octet; write \xNN (this one is `
		require.True(t, strings.Contains(err.Error(), want) && strings.Contains(err.Error(), octets), "%s: got %s", src, err.Error())
	}
	oneOctet(`b'ÿ'`, `2 octets: \xc3\xbf`) // never the Latin-1 reading U+00FF = 255
	oneOctet(`b'é'`, `2 octets: \xc3\xa9`)
	oneOctet(`b'\u00ff'`, `2 octets: \xc3\xbf`)
	oneOctet(`b'\U000000e9'`, `2 octets: \xc3\xa9`)
	oneOctet(`b'ā'`, `2 octets: \xc4\x81`)
	oneOctet(`b'😀'`, `4 octets: \xf0\x9f\x98\x80`)
	expectParseError(t, `b'\u0100'`)
	expectParseError(t, `b'\udcff'`)
}

func TestParseTimeLiteral(t *testing.T) {
	t.Parallel()
	v := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	expectParse(t, `t"2024-01-01T00:00:00Z"`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(timeLit(v, p(1, 1), `"2024-01-01T00:00:00Z"`)))
	})

	expectParseError(t, `t"not-a-time"`)
	// the literal reads the one strict grammar: what used to be guessed is now a compile error
	expectParseError(t, `t"12/01/2026"`)
	expectParseError(t, `t"2026-8-9"`)
	expectParseError(t, `t"20260829"`)
	expectParseError(t, `t"2026-02-30"`)
	expectParseError(t, `t"Jan 2, 2026"`)
}

func TestParseDateLiteral(t *testing.T) {
	t.Parallel()
	v, _ := civil.New(2024, 1, 1)
	expectParse(t, `d"2024-01-01"`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(dateLit(v, p(1, 1), `"2024-01-01"`)))
	})

	// exactly YYYY-MM-DD: no clock, no zone, no normalization
	expectParseError(t, `d"2024-1-1"`)
	expectParseError(t, `d"2024-02-30"`)
	expectParseError(t, `d"2024-01-01T00:00:00Z"`)
	expectParseError(t, `d"01/01/2024"`)
	expectParseError(t, `d""`)
	// a bare d is still an identifier
	expectParse(t, `d`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(ident("d", p(1, 1))))
	})
}

func TestParseUUIDLiteral(t *testing.T) {
	t.Parallel()
	v := uuid.MustParse("f81d4fae-7dec-11d0-a765-00a0c91e6bf6")
	for _, s := range []string{`"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"`, `"{F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6}"`,
		`"urn:uuid:f81d4fae-7dec-11d0-a765-00a0c91e6bf6"`, `"F81D4FAE7DEC11D0A76500A0C91E6BF6"`} {
		expectParse(t, `uuid`+s, func(p pfn) []ast.Statement {
			return stmts(exprStmt(uuidLit(v, p(1, 1), s)))
		})
	}

	expectParseError(t, `uuid""`)
	expectParseError(t, `uuid" f81d4fae-7dec-11d0-a765-00a0c91e6bf6"`)
	expectParseError(t, `uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf"`)
	expectParseError(t, `uuid"URN:UUID:f81d4fae-7dec-11d0-a765-00a0c91e6bf6"`)
	// a bare uuid, or one followed by a space, is the identifier
	expectParse(t, `uuid`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(ident("uuid", p(1, 1))))
	})
}

// re"…" is raw: nothing is unescaped, a backslash pairs with the next character (so `\"` keeps the literal open
// and `\\` is one escaped backslash), and the pattern must compile — RE2's reason is the error, at the literal.
func TestParseRegexLiteral(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ src, pattern string }{
		{`re"[0-9]+"`, `[0-9]+`},
		{`re""`, ``},
		{`re"(?i)abc"`, `(?i)abc`},
		{`re"say \"hi\""`, `say \"hi\"`},
		{`re"a\\"`, `a\\`},
		{`re"\d+\.\pL"`, `\d+\.\pL`},
		{`re"일(2)삼"`, `일(2)삼`},
	} {
		expectParse(t, tc.src, func(p pfn) []ast.Statement {
			return stmts(exprStmt(&scalar.Regex{Pattern: tc.pattern, ValuePos: p(1, 1), Literal: tc.src[len("re"):]}))
		})
	}
	// the prefix needs the quote right after it: otherwise re is a name
	expectParse(t, `re`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(ident("re", p(1, 1))))
	})
	expectParseString(t, `re := 1; x := re + re"a"`, `re := 1; x := (re + re"a")`)

	for _, tc := range []struct{ src, msg string }{
		{`re"("`, "Parse Error: illegal regex literal: missing closing ): `(`\n\tat test:1:1"},
		{`x := re"a**"`, "Parse Error: illegal regex literal: invalid nested repetition operator: `**`\n\tat test:1:6"},
		{`re"\q"`, "Parse Error: illegal regex literal: invalid escape sequence: `\\q`"},
		{`re"a`, "Parse Error: regex literal not terminated\n\tat test:1:3"},
		{"re\"a\nb\"", "Parse Error: regex literal not terminated"},
		{`re"a\"`, "Parse Error: regex literal not terminated"},
		{"re\"a\\", "Parse Error: regex literal not terminated"},
		// r"…" pairs a backslash only with a quote: `\\"` is a backslash, then an escaped quote — it cannot end in one
		{`r"a`, "Parse Error: raw string literal not terminated\n\tat test:1:2"},
		{`r"a\"`, "Parse Error: raw string literal not terminated"},
		{`r"a\\"`, "Parse Error: raw string literal not terminated"},
		{"r\"a\nb\"", "Parse Error: raw string literal not terminated"},
	} {
		testFile := ast.NewFileSet().AddFile("test", -1, len(tc.src))
		_, err := parser.NewParser(testFile, []byte(tc.src), nil).ParseFile()
		require.Error(t, err, tc.src)
		require.True(t, strings.Contains(err.Error(), tc.msg), "%s: %s", tc.src, err.Error())
	}
}

func TestParserErrorList(t *testing.T) {
	t.Parallel()
	var list parser.ErrorList
	list.Add(ast.SourceFilePos{Offset: 20, Line: 2, Column: 10}, "error 2")
	list.Add(ast.SourceFilePos{Offset: 30, Line: 3, Column: 10}, "error 3")
	list.Add(ast.SourceFilePos{Offset: 10, Line: 1, Column: 10}, "error 1")
	list.Sort()
	require.Equal(t, "Parse Error: error 1\n\tat 1:10 (and 2 more errors)", list.Error())
	require.Equal(t, "Parse Error: error 1\n\tat 1:10 (and 1 more error)", list[:2].Error())
}

// A parse error is of kind syntax and spans the offending token: End is right after it (exclusive) — the token
// scanned again from the error's position — and equals Pos at the end of the file or at no token's start.
func TestParserErrorKindAndEnd(t *testing.T) {
	t.Parallel()
	cases := []struct {
		src, msg   string
		start, end string // file:line:col, character columns
		endOffset  int
	}{
		// a one-character token
		{"f(1, 2) )", "expected statement, found ')'", "test:1:9", "test:1:10", 9},
		// a multi-character token, after non-ASCII text: columns are characters, offsets octets
		{"x := \"ééé\" true false", "expected ';', found 'true'", "test:1:12", "test:1:16", 18},
		// the scanner's own error: an unterminated string spans what was scanned of it
		{"x := \"abc", "string literal not terminated", "test:1:6", "test:1:10", 9},
		// at the end of the file: no token, End is Pos
		{"x := \"ééé\" + ", "expected operand, found 'EOF'", "test:1:14", "test:1:14", 16},
	}
	for _, tc := range cases {
		f := ast.NewFileSet().AddFile("test", -1, len(tc.src))
		_, err := parser.NewParser(f, []byte(tc.src), nil).ParseFile()
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), "%s: %v", tc.src, err)
		require.Equal(t, "syntax", pe.Kind())
		require.Equal(t, tc.msg, pe.Msg, tc.src)
		require.Equal(t, tc.start, pe.Pos.String(), tc.src)
		require.Equal(t, tc.end, pe.End.String(), tc.src)
		require.Equal(t, tc.endOffset, pe.End.Offset, tc.src)
	}
}

func TestParseArray(t *testing.T) {
	t.Parallel()
	expectParse(t, "[1, 2, 3]", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				arrayLit(p(1, 1), p(1, 9),
					intLit(1, p(1, 2)),
					intLit(2, p(1, 5)),
					intLit(3, p(1, 8)))))
	})

	expectParse(t, `
[
	1,
	2,
	3
]`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				arrayLit(p(2, 1), p(6, 1),
					intLit(1, p(3, 2)),
					intLit(2, p(4, 2)),
					intLit(3, p(5, 2)))))
	})
	expectParse(t, `
[
	1,
	2,
	3

]`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				arrayLit(p(2, 1), p(7, 1),
					intLit(1, p(3, 2)),
					intLit(2, p(4, 2)),
					intLit(3, p(5, 2)))))
	})

	expectParse(t, `[1, "foo", 12.34]`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				arrayLit(p(1, 1), p(1, 17),
					intLit(1, p(1, 2)),
					stringLit("foo", p(1, 5)),
					floatLit(12.34, p(1, 12)))))
	})

	expectParse(t, "a = [1, 2, 3]", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(arrayLit(p(1, 5), p(1, 13),
					intLit(1, p(1, 6)),
					intLit(2, p(1, 9)),
					intLit(3, p(1, 12)))),
				tokens.Assign,
				p(1, 3)))
	})

	expectParse(t, "a = [1 + 2, b * 4, [4, c]]", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(arrayLit(p(1, 5), p(1, 26),
					binaryExpr(
						intLit(1, p(1, 6)),
						intLit(2, p(1, 10)),
						tokens.Add,
						p(1, 8)),
					binaryExpr(
						ident("b", p(1, 13)),
						intLit(4, p(1, 17)),
						tokens.Mul,
						p(1, 15)),
					arrayLit(p(1, 20), p(1, 25),
						intLit(4, p(1, 21)),
						ident("c", p(1, 24))))),
				tokens.Assign,
				p(1, 3)))
	})

	expectParse(t, `[1, 2, 3,]`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				arrayLit(p(1, 1), p(1, 10),
					intLit(1, p(1, 2)),
					intLit(2, p(1, 5)),
					intLit(3, p(1, 8)))))
	})
	expectParse(t, `
[
	1,
	2,
	3,
]`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				arrayLit(p(2, 1), p(6, 1),
					intLit(1, p(3, 2)),
					intLit(2, p(4, 2)),
					intLit(3, p(5, 2)))))
	})
	expectParse(t, `
[
	1,
	2,
	3,

]`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				arrayLit(p(2, 1), p(7, 1),
					intLit(1, p(3, 2)),
					intLit(2, p(4, 2)),
					intLit(3, p(5, 2)))))
	})
	expectParseError(t, `[1, 2, 3, ,]`)
}

func TestParseAssignment(t *testing.T) {
	t.Parallel()
	expectParse(t, "a = 5", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(intLit(5, p(1, 5))),
				tokens.Assign,
				p(1, 3)))
	})

	expectParse(t, "a := 5", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(intLit(5, p(1, 6))),
				tokens.Define,
				p(1, 3)))
	})

	expectParse(t, "any a", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(declTarget(typeExpr(typeName("any", p(1, 1))), "", ident("a", p(1, 5)))),
				nil,
				tokens.Assign,
				pos.NoPos))
	})

	expectParse(t, "any a = 5", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(declTarget(typeExpr(typeName("any", p(1, 1))), "", ident("a", p(1, 5)))),
				exprs(intLit(5, p(1, 9))),
				tokens.Assign,
				p(1, 7)))
	})

	expectParse(t, "a, b = 5, 10", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					ident("a", p(1, 1)),
					ident("b", p(1, 4))),
				exprs(
					intLit(5, p(1, 8)),
					intLit(10, p(1, 11))),
				tokens.Assign,
				p(1, 6)))
	})

	expectParse(t, "a, b := 5, 10", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					ident("a", p(1, 1)),
					ident("b", p(1, 4))),
				exprs(
					intLit(5, p(1, 9)),
					intLit(10, p(1, 12))),
				tokens.Define,
				p(1, 6)))
	})

	expectParse(t, "a, b = a + 2, b - 8", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					ident("a", p(1, 1)),
					ident("b", p(1, 4))),
				exprs(
					binaryExpr(
						ident("a", p(1, 8)),
						intLit(2, p(1, 12)),
						tokens.Add,
						p(1, 10)),
					binaryExpr(
						ident("b", p(1, 15)),
						intLit(8, p(1, 19)),
						tokens.Sub,
						p(1, 17))),
				tokens.Assign,
				p(1, 6)))
	})

	expectParse(t, "a = [1, 2, 3]", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(arrayLit(p(1, 5), p(1, 13),
					intLit(1, p(1, 6)),
					intLit(2, p(1, 9)),
					intLit(3, p(1, 12)))),
				tokens.Assign,
				p(1, 3)))
	})

	expectParse(t, "a = [1 + 2, b * 4, [4, c]]", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(arrayLit(p(1, 5), p(1, 26),
					binaryExpr(
						intLit(1, p(1, 6)),
						intLit(2, p(1, 10)),
						tokens.Add,
						p(1, 8)),
					binaryExpr(
						ident("b", p(1, 13)),
						intLit(4, p(1, 17)),
						tokens.Mul,
						p(1, 15)),
					arrayLit(p(1, 20), p(1, 25),
						intLit(4, p(1, 21)),
						ident("c", p(1, 24))))),
				tokens.Assign,
				p(1, 3)))
	})

	expectParse(t, "a += 5", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(intLit(5, p(1, 6))),
				tokens.AddAssign,
				p(1, 3)))
	})

	expectParse(t, "a *= 5 + 10", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(
					binaryExpr(
						intLit(5, p(1, 6)),
						intLit(10, p(1, 10)),
						tokens.Add,
						p(1, 8))),
				tokens.MulAssign,
				p(1, 3)))
	})
}

func TestParseBoolean(t *testing.T) {
	t.Parallel()
	expectParse(t, "true", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				boolLit(true, p(1, 1))))
	})

	expectParse(t, "false", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				boolLit(false, p(1, 1))))
	})

	expectParse(t, "true != false", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				binaryExpr(
					boolLit(true, p(1, 1)),
					boolLit(false, p(1, 9)),
					tokens.NotEqual,
					p(1, 6))))
	})

	expectParse(t, "!false", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				unaryExpr(
					boolLit(false, p(1, 2)),
					tokens.Not,
					p(1, 1))))
	})

	expectParse(t, `"z" not in "Hello"`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				unaryExpr(
					binaryExpr(
						stringLit("z", p(1, 1)),
						stringLit("Hello", p(1, 12)),
						tokens.In,
						p(1, 9),
					),
					tokens.Not,
					p(1, 5),
				)))
	})
}

func TestParseCall(t *testing.T) {
	t.Parallel()
	expectParse(t, "add(1, 2, 3)", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				callExpr(
					ident("add", p(1, 1)),
					p(1, 4), p(1, 12), pos.NoPos,
					intLit(1, p(1, 5)),
					intLit(2, p(1, 8)),
					intLit(3, p(1, 11)))))
	})

	expectParse(t, "add(1, 2, v...)", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				callExpr(
					ident("add", p(1, 1)),
					p(1, 4), p(1, 15), p(1, 12),
					intLit(1, p(1, 5)),
					intLit(2, p(1, 8)),
					ident("v", p(1, 11)))))
	})

	expectParse(t, "a = add(1, 2, 3)", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					ident("a", p(1, 1))),
				exprs(
					callExpr(
						ident("add", p(1, 5)),
						p(1, 8), p(1, 16), pos.NoPos,
						intLit(1, p(1, 9)),
						intLit(2, p(1, 12)),
						intLit(3, p(1, 15)))),
				tokens.Assign,
				p(1, 3)))
	})

	expectParse(t, "a, b = add(1, 2, 3)", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					ident("a", p(1, 1)),
					ident("b", p(1, 4))),
				exprs(
					callExpr(
						ident("add", p(1, 8)),
						p(1, 11), p(1, 19), pos.NoPos,
						intLit(1, p(1, 12)),
						intLit(2, p(1, 15)),
						intLit(3, p(1, 18)))),
				tokens.Assign,
				p(1, 6)))
	})

	expectParse(t, "add(a + 1, 2 * 1, (b + c))", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				callExpr(
					ident("add", p(1, 1)),
					p(1, 4), p(1, 26), pos.NoPos,
					binaryExpr(
						ident("a", p(1, 5)),
						intLit(1, p(1, 9)),
						tokens.Add,
						p(1, 7)),
					binaryExpr(
						intLit(2, p(1, 12)),
						intLit(1, p(1, 16)),
						tokens.Mul,
						p(1, 14)),
					parenExpr(
						binaryExpr(
							ident("b", p(1, 20)),
							ident("c", p(1, 24)),
							tokens.Add,
							p(1, 22)),
						p(1, 19), p(1, 25)))))
	})

	expectParseString(t, "a + add(b * c) + d", "((a + add((b * c))) + d)")
	expectParseString(t, "add(a, b, 1, 2 * 3, 4 + 5, add(6, 7 * 8))",
		"add(a, b, 1, (2 * 3), (4 + 5), add(6, (7 * 8)))")
	expectParseString(t, "f1(a) + f2(b) * f3(c)", "(f1(a) + (f2(b) * f3(c)))")
	expectParseString(t, "(f1(a) + f2(b)) * f3(c)",
		"(((f1(a) + f2(b))) * f3(c))")

	expectParse(t, "func(a, b) { a + b }(1, 2)", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				callExpr(
					funcLit(
						funcType(
							identList(
								p(1, 5), p(1, 10),
								false,
								ident("a", p(1, 6)),
								ident("b", p(1, 9))),
							p(1, 1)),
						blockStmt(
							p(1, 12), p(1, 20),
							exprStmt(
								binaryExpr(
									ident("a", p(1, 14)),
									ident("b", p(1, 18)),
									tokens.Add,
									p(1, 16))))),
					p(1, 21), p(1, 26), pos.NoPos,
					intLit(1, p(1, 22)),
					intLit(2, p(1, 25)))))
	})

	expectParse(t, `a.b()`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				methodCallExpr(
					ident("a", p(1, 1)),
					"b",
					p(1, 3),
					p(1, 4), p(1, 5), pos.NoPos)))
	})

	expectParse(t, `a.b.c()`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				methodCallExpr(
					selectorExpr(
						ident("a", p(1, 1)),
						stringLit("b", p(1, 3))),
					"c",
					p(1, 5),
					p(1, 6), p(1, 7), pos.NoPos)))
	})

	expectParse(t, `a["b"].c()`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				methodCallExpr(
					indexExpr(
						ident("a", p(1, 1)),
						stringLit("b", p(1, 3)),
						p(1, 2), p(1, 6)),
					"c",
					p(1, 8),
					p(1, 9), p(1, 10), pos.NoPos)))
	})

	expectParseError(t, `add(...a, 1)`)
	expectParseError(t, `add(a..., 1)`)
	expectParseError(t, `add(a..., b...)`)
	expectParseError(t, `add(1, a..., b...)`)
	expectParseError(t, `add(...)`)
	expectParseError(t, `add(1, ...)`)
	expectParseError(t, `add(1, ..., )`)
	expectParseError(t, `add(...a)`)
}

func TestParseChar(t *testing.T) {
	t.Parallel()
	expectParse(t, `'A'`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				charLit('A', 1)))
	})
	expectParse(t, `'あ'`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				charLit('あ', 1)))
	})

	expectParseError(t, `''`)
	expectParseError(t, `'AB'`)
	expectParseError(t, `'Aあ'`)
}

func TestParseConditional(t *testing.T) {
	t.Parallel()
	const (
		ternaryMsg            = "there is no '? :' operator"
		conditionalOperandMsg = "a conditional value inside another expression takes parentheses"
		conditionalThenMsg    = "a conditional value written in a 'then' branch takes parentheses"
		conditionalCondMsg    = "a conditional value as a condition takes parentheses"
	)
	expectParse(t, "x := if a then b else c", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("x", p(1, 1))),
				exprs(conditional(
					ident("a", p(1, 9)),
					ident("b", p(1, 16)),
					ident("c", p(1, 23)),
					p(1, 6), p(1, 11), p(1, 18))),
				tokens.Define, p(1, 3)))
	})

	// the branches and the condition are whole expressions; the form extends as far as it can
	expectParseString(t, `x := if a then b else c`, "x := (if a then b else c)")
	expectParseString(t, `x := if a + b then c - d else e * f`, "x := (if (a + b) then (c - d) else (e * f))")
	expectParseString(t, `x := if a == b then c + (d / e) else if f then g else h + i`,
		"x := (if (a == b) then (c + ((d / e))) else (if f then g else (h + i)))")
	expectParseString(t, `x := if s > 700 then "A" else if s > 600 then "B" else "C"`,
		`x := (if (s > 700) then "A" else (if (s > 600) then "B" else "C"))`)
	expectParseString(t, `x := 1 + (if a then b else c) - e`, "x := ((1 + ((if a then b else c))) - e)")
	expectParseString(t, `x := if a then (if b then c else d) else e`, "x := (if a then ((if b then c else d)) else e)")
	expectParseString(t, `x := if a then b else c ?? d`, "x := (if a then b else (c ?? d))")
	expectParseString(t, `x := if a then b else 1..3`, "x := (if a then b else 1..3)")
	expectParseString(t, `x ?= if c then 1 else 2`, `x ?= (if c then 1 else 2)`)
	expectParseString(t, `x += if c then 1 else 2`, `x += (if c then 1 else 2)`)
	expectParseString(t, `return if c then 1 else 2`, `return (if c then 1 else 2)`)
	expectParseString(t, `f(if c then 1 else 2, 3)`, `f((if c then 1 else 2), 3)`)
	expectParseString(t, `x := [if c then 1 else 2, 3]`, `x := [(if c then 1 else 2), 3]`)
	expectParseString(t, `x := {a: if c then 1 else 2}`, `x := {a: (if c then 1 else 2)}`)
	expectParseString(t, `f := x => if x > 0 then x else -x`, `f := func(x) {return (if (x > 0) then x else (-x))}`)
	expectParseString(t, `x := if c then y => y else y => -y`, `x := (if c then func(y) {return y} else func(y) {return (-y)})`)
	expectParseString(t, `x := a[(if c then 0 else 1)]`, `x := a[((if c then 0 else 1))]`)
	// a key, a slice bound, a key-list element: the slot ends where the form ends, so it is written bare
	expectParseString(t, `x := a[if c then 0 else 1]`, `x := a[(if c then 0 else 1)]`)
	expectParseString(t, `x := a[if c then 0 else 1 : 2]`, `x := a[(if c then 0 else 1):2]`)
	expectParseString(t, `x := a[1 : if c then 2 else 3]`, `x := a[1:(if c then 2 else 3)]`)
	expectParseString(t, `x := a[k, if c then 1 else 2]`, `x := a[k, (if c then 1 else 2)]`)
	expectParseString(t, `x := a@(if c then 1 else 2)`, `x := a@((if c then 1 else 2))`)
	expectParseString(t, `x := if c then a[?0] else b.?n`, `x := (if c then a[?0] else b.?n)`)
	expectParseString(t, `x := if (if a then b else c) then d else e`, `x := (if ((if a then b else c)) then d else e)`)
	expectParseString(t, `x := f"{if c then a else b:>4}"`, `x := f"{if c then a else b:>4}"`)
	// a statement's condition takes it parenthesized; a statement's init takes it bare
	expectParseString(t, `if (if a then b else c) { }`, `if ((if a then b else c)) {}`)
	expectParseString(t, `if x := if a then b else c; x { }`, `if x := (if a then b else c); x {}`)
	// at a statement's start, a condition followed by `then` is the conditional value as a statement
	expectParseString(t, `if ok then save() else log()`, `(if ok then save() else log())`)
	expectParseString(t, `if a then f() else if b then g() else h()`, `(if a then f() else (if b then g() else h()))`)
	expectParseString(t, "if ok\nthen save()\nelse log()", `(if ok then save() else log())`)
	expectParseString(t, `if ok { } else { }`, `if ok {} else {}`)
	expectParseString(t, "if ok { }\nthen := 1", "if ok {}; then := 1")
	// a line breaks before or after `then` and `else`: one arm per line
	expectParseString(t, "x := if s > 700 then \"A\"\n\telse if s > 600 then \"B\"\n\telse \"C\"",
		`x := (if (s > 700) then "A" else (if (s > 600) then "B" else "C"))`)
	expectParseString(t, "x := if a\nthen b\nelse c", `x := (if a then b else c)`)
	expectParseString(t, "x := if a then\n\tb else\n\tc", `x := (if a then b else c)`)
	expectParseString(t, "x := if a then if_b else c\ny := 1", "x := (if a then if_b else c); y := 1")
	// `then` is a contextual keyword: a name elsewhere
	expectParseString(t, `then := 1`, `then := 1`)
	expectParseString(t, `x := if then then then else r.then`, `x := (if then then then else r.then)`)
	expectParseString(t, `x := then => then`, `x := func(then) {return then}`)

	// refused: no `then`, no `else`, a newline before either
	for src, msg := range map[string]string{
		`x := if a { b } else { c }`:      "expected 'then', found '{'",
		`x := if a then b`:                "expected 'else', found newline",
		`x := if a then b else`:           "expected operand, found 'EOF'",
		"if c then a else b; x := 1 then": "expected ';', found then",
		"if c { }\nelse { }":              "expected statement, found 'else'", // the statement keeps `} else` on one line
	} {
		_, err := parseSource("test", []byte(src), nil)
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), msg), "%s: %s", src, err.Error())
	}

	// refused with parentheses as the way out (P-27): an operand of another operator, a key, or directly in a
	// `then` branch; the hint parenthesizes the conditional where that is its one reading
	for _, tc := range []struct {
		src  string
		msg  string
		col  int
		hint string
	}{
		{`x := 1 + if c then 2 else 3`, conditionalOperandMsg, 10, "parenthesize: (if c then 2 else 3)"},
		{`x := -if c then 2 else 3`, conditionalOperandMsg, 7, "parenthesize: (if c then 2 else 3)"},
		{`x := !if c then a else b.v`, conditionalOperandMsg, 7, "parenthesize: (if c then a else b.v)"},
		{`x := a ?? if c then 2 else 3`, conditionalOperandMsg, 11, "parenthesize: (if c then 2 else 3)"},
		{`x := 1 + if c then 2 else if d then 3 else 4`, conditionalOperandMsg, 10, "parenthesize: (if c then 2 else if d then 3 else 4)"},
		{`if if a then b else c { }`, conditionalCondMsg, 4, "parenthesize: (if a then b else c)"},
		{`x := if if a then b else c then d else e`, conditionalCondMsg, 9, "parenthesize: (if a then b else c)"},
		{`if if a then b else c then d else e`, conditionalCondMsg, 4, "parenthesize: (if a then b else c)"},
		{`for if a then b else c { }`, conditionalCondMsg, 5, "parenthesize: (if a then b else c)"},
		{`for i := 0; if a then b else c; i++ { }`, conditionalCondMsg, 13, "parenthesize: (if a then b else c)"},
		{`if x := 1; if a then b else c { }`, conditionalCondMsg, 12, "parenthesize: (if a then b else c)"},
		{"x := if c then\nif d then 1 else 2\nelse 3", conditionalThenMsg, 1, "parenthesize: (if d then 1 else 2)"},
		{`x := if c then if d then 1 else 2 else 3`, conditionalThenMsg, 16, "parenthesize: (if d then 1 else 2)"},
		{`x := if c then if d then 1 else if e then 2 else 3 else 4`, conditionalThenMsg, 16, "parenthesize: (if d then 1 else if e then 2 else 3)"},
		// no hint: the last branch could end inside or outside the parentheses, or the outer `else` is missing
		{`x := 1 + if c then 2 else 3 * 4`, conditionalOperandMsg, 10, ""},
		{`x := 1 + if c then 2 else 3..4`, conditionalOperandMsg, 10, ""},
		{`x := 1 + if c then 2 else if d then 3 else a ?? 4`, conditionalOperandMsg, 10, ""},
		{`x := if c then if d then 1 else 2`, conditionalThenMsg, 16, ""},
		{`x := 1 + if c then 2 < 3 < 4 else 5`, conditionalOperandMsg, 10, ""},
		{`if if a then b else c + 1 { }`, conditionalCondMsg, 4, ""},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		require.Error(t, err, tc.src)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), tc.src)
		require.Equal(t, tc.msg, pe.Msg, tc.src)
		require.Equal(t, tc.col, pe.Pos.Column, tc.src)
		require.Equal(t, tc.hint, pe.Hint, tc.src)
		if tc.hint != "" {
			require.NoError(t, hint.CheckStyle(tc.hint), tc.src)
			// followed, the hint parses
			spelling := strings.TrimPrefix(tc.hint, "parenthesize: ")
			fixed := strings.Replace(tc.src, spelling[1:len(spelling)-1], spelling, 1)
			_, err := parseSource("test", []byte(fixed), nil)
			require.NoError(t, err, fixed)
		}
	}

	// the ternary `c ? a : b` does not exist: refused at its '?', the hint writes the conditional value from the
	// source — ternaries inside it too, a `then` branch that is one parenthesized, the whole one parenthesized where
	// `if` would begin a statement or sits in a `then` branch
	for _, tc := range []struct {
		src  string
		col  int
		hint string
	}{
		{`x := c ? a : b`, 8, "write if c then a else b"},
		{`x := a + b ? c - d : e * f`, 12, "write if a + b then c - d else e * f"},
		{`x := a < b ? c < d : e == f`, 12, "write if a < b then c < d else e == f"},
		{`x := a ?? b ? c : d`, 13, "write if a ?? b then c else d"},
		{`x := c ?x : y`, 8, "write if c then x else y"},
		{`x := c ?[1] : [2]`, 8, "write if c then [1] else [2]"},
		{`x := c ?a.?b : y`, 8, "write if c then a.?b else y"},
		{`x := c ? a[?0] : b`, 8, "write if c then a[?0] else b"},
		{`x := c ? (f) => f : g => -g`, 8, "write if c then (f) => f else g => -g"},
		// `c ?f => f` reads as a lambda whose parameter is declared `c ?f` (an unparenthesized lambda parameter
		// takes a type and '?'): no ternary is seen
		{`x := c ? f => f : g => -g`, 0, ""},
		{`x := a ? b : c ? d : e`, 8, "write if a then b else if c then d else e"},
		{`x := a ? b ? c : d : e`, 8, "write if a then (if b then c else d) else e"},
		{`x := (a ? b : c) ? d : e`, 9, "write if (if a then b else c) then d else e"},
		{`x := f(a ? b : c) ? [d ? e : g] : h`, 10, "write if f(if a then b else c) then [if d then e else g] else h"},
		{`x := a ? 1 : 2 + (b ? 3 : 4)`, 8, "write if a then 1 else 2 + (if b then 3 else 4)"},
		{`x ?= c ? 1 : 2`, 8, "write if c then 1 else 2"},
		{`return c ? 1 : 2`, 10, "write if c then 1 else 2"},
		{`f(c ? 1 : 2)`, 5, "write if c then 1 else 2"},
		{`x := if a then c ? 1 : 2 else 3`, 18, "write (if c then 1 else 2)"},
		{`c ? f() : g()`, 3, "write if c then f() else g()"},
		{`if c ? a : b { }`, 6, "write (if c then a else b)"},
		{`for c ? a : b { }`, 7, "write (if c then a else b)"},
		{`x := if c ? a : b then 1 else 2`, 11, "write (if c then a else b)"},
		{`f"{c ? x : 2}"`, 0, "write if c then x else 2"},
		{`f"{c ? 1 : 2:>4}"`, 0, "write if c then 1 else 2"},
		{"x := a ?\nb :\nc", 8, "write if a then b else c"},
		// no hint: the form is incomplete, or another mistake is in it
		{`x := c ?`, 8, ""},
		{`x := c ? a`, 8, ""},
		{`x := a < b < c ? d : e`, 0, "compare each pair: a < b && b < c"},
		{"x := c ?\na < b < d : e", 8, ""},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		require.Error(t, err, tc.src)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), tc.src)
		if tc.col != 0 {
			require.Equal(t, ternaryMsg, pe.Msg, tc.src)
			require.Equal(t, tc.col, pe.Pos.Column, tc.src)
		}
		require.Equal(t, tc.hint, pe.Hint, tc.src)
		if tc.hint != "" {
			require.NoError(t, hint.CheckStyle(tc.hint), tc.src)
		}
	}
	expectParseError(t, `a ? (b : e)`)
	expectParseError(t, `(a ? b) : e`)

	// a '{' after then / else is a record literal: data, in the value and the statement form alike
	expectParseString(t, `cfg := if dev then {debug: true} else {debug: false}`, `cfg := (if dev then {debug: true} else {debug: false})`)
	expectParseString(t, `if dev then {debug: true} else {debug: false}`, `(if dev then {debug: true} else {debug: false})`)
	expectParseString(t, `x := if c then {a: {b: 1}} else if d then {} else 3`, `x := (if c then {a: {b: 1}} else (if d then {} else 3))`)
	// a record that fails to parse there names both causes, at the record's failure point; at a statement's start,
	// when every branch is in braces and the braces hold statements, the hint writes the if statement
	const note = " (a '{' after then / else starts a record; statements go in if c { … } else { … })"
	for _, tc := range []struct {
		src  string
		msg  string
		col  int
		hint string
	}{
		{`if c then { y = 2 } else { y = 3 }`, "expected ':', found '='", 15, "write if c { y = 2 } else { y = 3 }"},
		{`if c then { y = 2 }`, "expected ':', found '='", 15, "write if c { y = 2 }"},
		{`if c then {a: 1} else { y = 3 }`, "expected ':', found '='", 27, ""},
		{`if c then { y = 2 } else if d then { y = 3 } else { y = 4 }`, "expected ':', found '='", 15,
			"write if c { y = 2 } else if d { y = 3 } else { y = 4 }"},
		{"if c then {\n\ty = 2\n} else {\n\ty = 3\n}", "expected ':', found '='", 4, ""}, // the hint would take lines
		{`if c then { if d { y = 1 } } else { f() }`, "expected record key, found 'if'", 13, "write if c { if d { y = 1 } } else { f() }"},
		{`if c then { y = 2 } else 3`, "expected ':', found '='", 15, ""},
		{`if c then 1 else { y = 3 }`, "expected ':', found '='", 22, ""},
		{`x := if c then { y = 2 } else { y = 3 }`, "expected ':', found '='", 20, ""}, // a value: the statement is no fix
		{`x := if c then {a: 1, b 2} else {a: 3}`, "expected ':', found 2", 25, ""},
		{`if c then {a: 1, b 2} else {a: 3}`, "expected ':', found 2", 20, ""},
		{`x := if c then {a: {b: }} else {a: 3}`, "expected operand, found '}'", 24, ""},
		{`x := if c then {`, "expected '}', found 'EOF'", 17, ""},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		require.Error(t, err, tc.src)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), tc.src)
		require.Equal(t, tc.msg+note, pe.Msg, tc.src)
		require.Equal(t, tc.col, pe.Pos.Column, tc.src)
		require.Equal(t, tc.hint, pe.Hint, tc.src)
		if tc.hint != "" {
			require.NoError(t, hint.CheckStyle(tc.hint), tc.src)
			fixed := strings.TrimPrefix(tc.hint, "write ")
			_, err := parseSource("test", []byte(fixed), nil)
			require.NoError(t, err, fixed)
		}
	}
}

// The soft slot: a '?' right after '[' marks a single index (or the low bound of a slice), a '?' right after '.'
// marks a selector, a '?' before a slice's high bound marks it; a '?' anywhere an operand starts is refused, and so
// is a '?' on a slice step or a '?' that no index or bound follows.
func TestParseSoftSlot(t *testing.T) {
	t.Parallel()
	expectParse(t, `a[?1]`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(softIndexExpr(ident("a", p(1, 1)), intLit(1, p(1, 4)), p(1, 2), p(1, 5))))
	})
	expectParse(t, `a.?b`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(softSelectorExpr(ident("a", p(1, 1)), stringLit("b", p(1, 4)))))
	})
	expectParse(t, `a.?b.c`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(selectorExpr(softSelectorExpr(ident("a", p(1, 1)), stringLit("b", p(1, 4))), stringLit("c", p(1, 6)))))
	})
	expectParse(t, `a.?b(1)`, func(p pfn) []ast.Statement {
		mc := methodCallExpr(ident("a", p(1, 1)), "b", p(1, 4), p(1, 5), p(1, 7), pos.NoPos, intLit(1, p(1, 6)))
		mc.Soft = true
		return stmts(exprStmt(mc))
	})
	expectParse(t, `x.?a.b = 1`, func(p pfn) []ast.Statement {
		return stmts(assignStmt(
			exprs(selectorExpr(softSelectorExpr(ident("x", p(1, 1)), stringLit("a", p(1, 4))), stringLit("b", p(1, 6)))),
			exprs(intLit(1, p(1, 10))),
			tokens.Assign, p(1, 8)))
	})

	expectParseString(t, `a[?1]`, `a[?1]`)
	expectParseString(t, `a[? k + 1]`, `a[?(k + 1)]`)
	expectParseString(t, `a.?b`, `a.?b`)
	expectParseString(t, `a.?b(1, 2)`, `a.?b(1, 2)`)
	expectParseString(t, `r.?a.?b.?c`, `r.?a.?b.?c`)
	expectParseString(t, `r.?a[?0].b`, `r.?a[?0].b`)
	expectParseString(t, `_[?_]`, `_[?_]`)
	expectParseString(t, `_.?name`, `_.?name`)
	expectParseString(t, "a.\n?b", `a.?b`)
	expectParseString(t, "f\"{d[?`k`]}\"", "f\"{d[?`k`]}\"")
	expectParseString(t, `f"{r.?a:>4}"`, `f"{r.?a:>4}"`)
	expectParseString(t, `f"{r1.?a.?b:>4}"`, `f"{r1.?a.?b:>4}"`)
	expectParseString(t, `f"{if c then r.?a else b:>4}"`, `f"{if c then r.?a else b:>4}"`)
	expectParseString(t, `f"{if x > 1. then a else b}"`, `f"{if x > 1. then a else b}"`)
	expectParseString(t, `f"{if c then a else b}"`, `f"{if c then a else b}"`)
	expectParseString(t, `f"{if c then a else b:>4}"`, `f"{if c then a else b:>4}"`)
	expectParseString(t, `f"{a ?? b:>4}"`, `f"{a ?? b:>4}"`)
	expectParseString(t, `f"{x:?=10}"`, `f"{x:?=10}"`)
	expectParseString(t, `f"{a[?1:?9]}"`, `f"{a[?1:?9]}"`)
	expectParseString(t, `f"{a[1:?9]:>8}"`, `f"{a[1:?9]:>8}"`)

	// soft slots inside a conditional value
	expectParseString(t, `x := if c then a[?0] else b`, `x := (if c then a[?0] else b)`)
	expectParseString(t, `a[(if c then 0 else 1)]`, `a[((if c then 0 else 1))]`)
	expectParseString(t, `x := if c then [1] else a.?b`, `x := (if c then [1] else a.?b)`)

	// soft slice bounds: '?' before either bound, decided as a slice once the ':' (or '..') is seen
	expectParse(t, `a[?1:2]`, func(p pfn) []ast.Statement {
		s := sliceExpr(ident("a", p(1, 1)), intLit(1, p(1, 4)), intLit(2, p(1, 6)), p(1, 2), p(1, 7))
		s.SoftLow = true
		return stmts(exprStmt(s))
	})
	expectParse(t, `a[1:?2]`, func(p pfn) []ast.Statement {
		s := sliceExpr(ident("a", p(1, 1)), intLit(1, p(1, 3)), intLit(2, p(1, 6)), p(1, 2), p(1, 7))
		s.SoftHigh = true
		return stmts(exprStmt(s))
	})
	expectParseString(t, `a[?1:?2]`, `a[?1:?2]`)
	expectParseString(t, `a[:?2]`, `a[:?2]`)
	expectParseString(t, `a[?1:]`, `a[?1:]`)
	expectParseString(t, `a[?-9:2]`, `a[?(-9):2]`)
	expectParseString(t, `a[?1:?9:2]`, `a[?1:?9:2]`)
	expectParseString(t, `a[?1::-1]`, `a[?1::(-1)]`)
	expectParseString(t, `a[:?2:3]`, `a[:?2:3]`)
	expectParseString(t, `a[? i + 1 : ? j]`, `a[?(i + 1):?j]`)
	expectParseString(t, `_[?_:_]`, `_[?_:_]`)
	expectParseString(t, `_[1:?_]`, `_[1:?_]`)

	// '?' is never a value, takes no step, and marks a slot only when an index or bound follows it
	for _, src := range []string{
		`i := ?1`, `f(?x)`, `[?1]`, `?a`, `a, ?b`, `a, ?b ?= v`, `x := a, ?b`, `x := -?1`, `?1 := v`,
		`a[?]`, `a[::?2]`, `a[1:2:?3]`, `a[?:2]`, `a[?:]`, `a[:?]`, `a[1:?]`, `a[:?:2]`, `a[?..2]`, `a[?1..?2]`,
		`a[?, 1]`, `a[1, ?]`,
		`a.?`, `a.?(1)`, `a?.b`, `a?[0]`,
	} {
		expectParseError(t, src)
	}
	for src, msg := range map[string]string{
		`i := ?1`:   "'?' marks a soft index, selector or slice bound slot (x[?k], x.?name, x[?lo:?hi]) or a soft destructuring target (a, ?b := v), never a value",
		`a, ?b`:     "or a soft destructuring target (a, ?b := v), never a value",
		`a[?]`:      "'?' marks the key or slice bound that follows it (x[?k], x[?lo:?hi]); none follows",
		`a[?:]`:     "'?' marks the key or slice bound that follows it (x[?k], x[?lo:?hi]); none follows",
		`a[:?]`:     "'?' marks the key or slice bound that follows it (x[?k], x[?lo:?hi]); none follows",
		`a[?, 1]`:   "'?' marks the key or slice bound that follows it (x[?k], x[?lo:?hi]); none follows",
		`a[?1..?2]`: "inside brackets 'lo..hi' is a range — a list of keys (x[0..2] is x[0, 1])",
		`a[::?2]`:   "a slice step takes no '?'",
		`a[1:2:?3]`: "a slice step takes no '?'",
	} {
		_, err := parseSource("test", []byte(src), nil)
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), msg), "%s: %s", src, err.Error())
	}
	_, err := parseSource("test", []byte(`a[?]`), nil)
	require.True(t, strings.Contains(err.Error(), "test:1:3"), err.Error()) // at the '?'
}

// A destructuring target list: `?name`, `...name` beside plain names and `_`, before '=' or ':='. An item starting
// with '?' or '...' is a target; an expression followed by '...' is refused — a target takes no size.
func TestParseUnpackTargets(t *testing.T) {
	t.Parallel()
	expectParse(t, `a, ?b := v`, func(p pfn) []ast.Statement {
		soft := &expression.UnpackTarget{From: p(1, 4), Soft: true, Name: ident("b", p(1, 5))}
		return stmts(assignStmt(exprs(ident("a", p(1, 1)), soft), exprs(ident("v", p(1, 10))), tokens.Define, p(1, 7)))
	})
	expectParse(t, `y, ...r = v`, func(p pfn) []ast.Statement {
		rest := &expression.UnpackTarget{From: p(1, 4), Ellipsis: p(1, 4), Name: ident("r", p(1, 7))}
		return stmts(assignStmt(exprs(ident("y", p(1, 1)), rest), exprs(ident("v", p(1, 11))), tokens.Assign, p(1, 9)))
	})
	expectParseString(t, `a, ?b := v`, `a, ?b := v`)
	expectParseString(t, `magic, ver, _, ...payload := data`, `magic, ver, _, ...payload := data`)
	expectParseString(t, `?a, ?b, ..._ = v`, `?a, ?b, ..._ = v`)
	expectParseString(t, `...rest := v`, `...rest := v`)
	expectParseString(t, `... rest := v`, `...rest := v`)
	expectParseString(t, `..._ := v`, `..._ := v`)
	expectParseString(t, `...?r, a := v`, `...?r, a := v`) // refused by the compiler: a rest is never soft
	expectParseString(t, `?a = v`, `?a = v`)               // refused by the compiler: a single target is never soft
	// a number before '...' is an int, never a float: 4. would need a digit after the '.'
	expectParseString(t, `x := 1..3`, `x := 1..3`)
	expectParseString(t, `f(x...)`, `f(x...)`)

	// target forms anywhere but the target list of '=' or ':='
	for src, msg := range map[string]string{
		`a, ?b`:        "or a soft destructuring target (a, ?b := v), never a value",
		`...a`:         "'...' marks a rest destructuring target (...rest) before '=' or ':=', never a value",
		`a, ...b += v`: "'...' marks a rest destructuring target",
		`?a ?= 1`:      "or a soft destructuring target (a, ?b := v), never a value",
		`?a++`:         "or a soft destructuring target (a, ?b := v), never a value",
		`x := ...a`:    "expected operand",
		`a, b := ?c`:   "never a value",
		`...5 := v`:    "expected 'IDENT', found 5",
		// a target takes no size: an expression followed by '...' is refused wherever the list stands
		`4...y, 2...m := s`: "a destructuring target is name, _, ?name or ...name ('...' comes before the rest target's name)",
		`a, 2...b`:          "a destructuring target is name, _, ?name or ...name",
		// a type expression followed by a rest target is a declared rest: `n ..._`, `n ...?a`
		`n..._, a := v`:     "'_' ignores a value: it takes no type",
		`n...?a, b = v`:     "where one target of a list declares a type, every named target declares one",
		`(n+1)...a, b := v`: "a destructuring target is name, _, ?name or ...name",
		`f(x)...a, b := v`:  "a destructuring target is name, _, ?name or ...name",
		`3...a := v`:        "a destructuring target is name, _, ?name or ...name",
		`4....5 := v`:       "a destructuring target is name, _, ?name or ...name",
		`for ...k in x {}`:  "expected identifier",
	} {
		_, err := parseSource("test", []byte(src), nil)
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), msg), "%s: %s", src, err.Error())
	}
}

// TestParseDeclarations: every declaration form of a variable, a parameter, a result and a lambda parses and
// renders as written; the forms that mix or misplace declarations are parse errors. Which names are types is the
// compiler's business: a declaration is recognized by its shape alone.
func TestParseDeclarations(t *testing.T) {
	t.Parallel()
	for _, src := range []string{
		// variables
		`x := 0`, `any x = 10`, `any x`, `int x = 10`, `int x`, `int ?x = f()`, `int ?x`, `int | string id = lookup(key)`,
		`fs.file ?f`, `acme.account a = open()`, `undefined x`, `any | int x = 1`, `any a, any ?b`, `int a, string b`,
		`for i, ?v in xs {}`, `for ?k, v in d {}`, `for ?v in xs {}`, `f := func(int _, any _) {}`,
		// destructuring
		`q, r := divmod(17, 5)`, `q, r = divmod(17, 5)`, `int q, int r = divmod(17, 5)`, `int q, any r = divmod(17, 5)`,
		`int q, _ = divmod(17, 5)`, `string name, int age = person`, `int a, int ?b = v`, `int head, int ...tail = xs`,
		`int head, any ...tail = xs`, `int a, _, ..._ = xs`,
		// headers
		`for i, string name in names {}`, `for int ?v in xs {}`, `for any k, any v in d {}`,
		// parameters
		`f := func(string s, int width, string | rune fill = ' ') string {}`, `f := func(a, ?b, c = 1, int ...rest) {}`,
		`f := func(int x, int ?y, int z = 10, int ?w = 10) {}`, `f := func(?x, x2 = 10, ?y = 10) {}`,
		`f := func(xs = []) {}`, `f := func(int ...xs) {}`, `f := func(fs.file f) {}`,
		// results
		`f := func(a) {}`, `f := func(a) any r {}`, `f := func(a) int {}`, `f := func(a) int r = 0 {}`,
		`f := func(a) int | string r = "" {}`, `f := func(a) int r {}`, `f := func(a) int ?r {}`, `f := func(a) undefined {}`,
		`f := func(int a, int b) int, int {}`, `f := func(int a, int b) int q = 0, int r = 0 {}`,
		`f := func(xs) any lo, any hi {}`, `f := func(string s) int, any {}`, `f := func(xs) record r = {} {}`,
		`f := func(a) r {}`,
		// returns
		`f := func() {return a, b}`, `f := func() {return xs...}`, `f := func() {return g()...}`,
	} {
		expectParseString(t, src, src)
	}

	// the lambda forms, as written
	for src, want := range map[string]string{
		`f := (int a, int b) => a + b`: `f := func(int a, int b) {return (a + b)}`,
		`f := int x => x * 2`:          `f := func(int x) {return (x * 2)}`,
		`f := (a, b = 1) => a + b`:     `f := func(a, b = 1) {return (a + b)}`,
		`f := int ?x => x`:             `f := func(int ?x) {return x}`,
		`f := ?x => x`:                 `f := func(?x) {return x}`,
		`f := fs.file f => f`:          `f := func(fs.file f) {return f}`,
		`f := (int | string x) => x`:   `f := func(int | string x) {return x}`,
		`f := (a, b = [1, (2)]) => a`:  `f := func(a, b = [1, (2)]) {return a}`,
		"int x\nany y = 2":             `int x; any y = 2`,
		// headers
		`for i = 0; i < 3; i++ {}`:          `for i = 0 ; (i < 3)  ; i++{}`,
		`for i := 0; i < 3; i++ {}`:         `for i := 0 ; (i < 3)  ; i++{}`,
		`for any i = 0; i < 3; i++ {}`:      `for any i = 0 ; (i < 3)  ; i++{}`,
		`for int i = 0; i < 3; i++ {}`:      `for int i = 0 ; (i < 3)  ; i++{}`,
		`if int x = f(); x {}`:              `if int x = f(); x {}`,
		`f := func(a, b = a * 2) {}`:        `f := func(a, b = (a * 2)) {}`,
		`f := func(int a) int r = a * 2 {}`: `f := func(int a) int r = (a * 2) {}`,
	} {
		expectParseString(t, src, want)
	}

	// the shapes
	expectParse(t, "int | fs.file ?x = 1", func(p pfn) []ast.Statement {
		return stmts(assignStmt(
			exprs(declTarget(typeExpr(typeName("int", p(1, 1)), typeName("fs.file", p(1, 7))), "?", ident("x", p(1, 16)))),
			exprs(intLit(1, p(1, 20))), tokens.Assign, p(1, 18)))
	})
	expectParse(t, "int a, any ...r = v", func(p pfn) []ast.Statement {
		return stmts(assignStmt(
			exprs(declTarget(typeExpr(typeName("int", p(1, 1))), "", ident("a", p(1, 5))),
				declTarget(typeExpr(typeName("any", p(1, 8))), "...", ident("r", p(1, 15)), p(1, 12))),
			exprs(ident("v", p(1, 19))), tokens.Assign, p(1, 17)))
	})
	expectParse(t, "for i, string ?s in xs {}", func(p pfn) []ast.Statement {
		s := forInStmt(ident("i", p(1, 5)), ident("s", p(1, 16)), ident("xs", p(1, 21)), blockStmt(p(1, 24), p(1, 25)), p(1, 1))
		s.ValueDecl = &statement.ForInDecl{Type: typeExpr(typeName("string", p(1, 8))), Soft: true}
		return stmts(s)
	})
	expectParse(t, "func(int a, ?b = 1, ...c) int r = 0, any ?q {}", func(p pfn) []ast.Statement {
		params := identList(p(1, 5), p(1, 25), true, ident("a", p(1, 10)), ident("b", p(1, 14)), ident("c", p(1, 24)))
		params.Params = []expression.Param{
			{Type: typeExpr(typeName("int", p(1, 6)))},
			{Soft: true, Default: intLit(1, p(1, 18))},
			{},
		}
		ft := funcType(params, p(1, 1))
		ft.Results = []*expression.Result{
			{Type: typeExpr(typeName("int", p(1, 27))), Name: ident("r", p(1, 31)), Value: intLit(0, p(1, 35))},
			{Type: typeExpr(typeName("any", p(1, 38))), Soft: true, Name: ident("q", p(1, 43))},
		}
		return stmts(exprStmt(funcLit(ft, blockStmt(p(1, 45), p(1, 46)))))
	})
	expectParse(t, "func() { return a, b }", func(p pfn) []ast.Statement {
		r := &statement.Return{ReturnPos: p(1, 10), Results: exprs(ident("a", p(1, 17)), ident("b", p(1, 20)))}
		return stmts(exprStmt(funcLit(funcType(identList(p(1, 5), p(1, 6), false), p(1, 1)), blockStmt(p(1, 8), p(1, 22), r))))
	})
	expectParse(t, "func() { return xs... }", func(p pfn) []ast.Statement {
		r := &statement.Return{ReturnPos: p(1, 10), Results: exprs(ident("xs", p(1, 17))), Ellipsis: p(1, 19)}
		return stmts(exprStmt(funcLit(funcType(identList(p(1, 5), p(1, 6), false), p(1, 1)), blockStmt(p(1, 8), p(1, 23), r))))
	})

	// a parenthesized group followed by a name is a lambda with a result declaration (refused below) only when '=>'
	// follows the type expression
	expectParseString(t, `f := (a) => a`, `f := func(a) {return a}`)
	expectParseString(t, `f := (int a) => a`, `f := func(int a) {return a}`)
	expectParseString(t, `f := (a, b = 1) => a`, `f := func(a, b = 1) {return a}`)
	expectParseString(t, `f := func(a) int { return a }`, `f := func(a) int {return a}`)
	expectParseString(t, `x := (y) == z`, `x := ((y) == z)`)
	expectParseString(t, `g((a), (b))`, `g((a), (b))`)
	expectParseString(t, `x := if (c) then a else b`, `x := (if (c) then a else b)`)

	// refused: the message, and the hint
	for _, tc := range []struct{ src, msg, hint string }{
		{`int q, r = v`, "where one target of a list declares a type, every named target declares one", "declare every name: int q, any r = …"},
		{`q, int r = v`, "where one target of a list declares a type, every named target declares one", "declare every name: any q, int r = …"},
		{`int q, ?r = v`, "where one target of a list declares a type, every named target declares one", "declare every name: int q, any ?r = …"},
		{`int q, r := v`, "':=' declares untyped names; a declared type takes '='", "write int q, any r = …"},
		{`int x := 1`, "':=' declares untyped names; a declared type takes '='", "write int x = …"},
		{`int _ = v`, "'_' ignores a value: it takes no type", ""},
		{`any a, any ...r`, "expected '='", ""},
		{`var x, var y`, "there is no 'var'", "write any x, any y"},
		{`int x += 1`, "expected '='", ""},
		{`var x`, "there is no 'var'", "write any x"},
		{`var x = f(1)`, "there is no 'var'", "write x := f(1)"},
		{`var ?x = 1`, "there is no 'var'", "write any ?x = …"},
		{`for var i = 0; i < 3; i++ {}`, "there is no 'var'", "write i := 0"},
		{`for var k, v in d {}`, "there is no 'var'", "write for k, v in …"},
		{`for i, var x in xs {}`, "there is no 'var'", "write for i, x in …"},
		{`var x, y = 1, 2`, "there is no 'var'", "write x, y := …"},
		{`var a, b := 1, 2`, "there is no 'var'", "write a, b := …"},
		{`var x, int y = 1, 2`, "there is no 'var'", "write any x, int y = …"},
		{`var ...r = xs`, "there is no 'var'", "write ...r := …"},
		{`any ...r`, "expected '='", ""},
		{`n...a := [1]`, "':=' declares untyped names; a declared type takes '='", ""},
		{`f := func(var x) {}`, "there is no 'var'", "write any x"},
		{`f := func() var r {}`, "there is no 'var'", "write any r"},
		{`f := var x => x`, "there is no 'var'", "write any x"},
		{`f := func(a, ?b, c) {}`, "optional parameters ('?name', 'name = value') come after the required ones and before the rest", ""},
		{`f := func(a = 1, c) {}`, "optional parameters ('?name', 'name = value') come after the required ones and before the rest", ""},
		{`f := func(...?a) {}`, "a rest parameter takes no '?'", ""},
		{`f := func(int ...?a) {}`, "a rest parameter takes no '?'", ""},
		{`f := func(...a = []) {}`, "a rest parameter takes no default value", ""},
		{`f := func(a) int q, any {}`, "the results are all named or all unnamed", ""},
		{`f := func(a) int, any r {}`, "the results are all named or all unnamed", ""},
		{`f := int | string x => x`, "an unparenthesized lambda parameter takes one type name", "write (int | string x) => …"},
		// a lambda takes no result declaration; a func body is a block: the hint writes the func form
		{`f := (int a) int => a * 2`, "a lambda takes no result declaration", "write func(int a) int { return a * 2 }"},
		{`xs.map((x) string => x)`, "a lambda takes no result declaration", "write func(x) string { return x }"},
		{`f := (a) int => { return a }`, "a lambda takes no result declaration", "write func(a) int { return a }"},
		{`f := () undefined => g()`, "a lambda takes no result declaration", ""}, // `return g()` refused by undefined
		{`f := () undefined => { g() }`, "a lambda takes no result declaration", "write func() undefined { g() }"},
		{`f := (int a, b = [1, (2)]) int | fs.file => -a`, "a lambda takes no result declaration",
			"write func(int a, b = [1, (2)]) int | fs.file { return -a }"},
		{"f := (a) int => {\n\treturn a\n}", "a lambda takes no result declaration", ""}, // the block is no one-line hint
		{`f := (a) int => a +`, "a lambda takes no result declaration", ""},              // a broken body gives no advice
		{`f := (aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa, bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb) int => aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa + bbbbbbbbbbbbbbbbbbbbbbbbbbbbbb`,
			"a lambda takes no result declaration", ""}, // too long for a hint
		{`f := func(a) int => a`, "a 'func' body is a block in '{ }': '=>' begins a lambda's body", "write func(a) int { return a }"},
		{`f := func(a) => a`, "a 'func' body is a block in '{ }': '=>' begins a lambda's body", "write func(a) { return a }"},
		{`f := func(a) int => { return a }`, "a 'func' body is a block in '{ }': '=>' begins a lambda's body", "write func(a) int { return a }"},
		{`f := func(a) int q = 0 => a`, "a 'func' body is a block in '{ }': '=>' begins a lambda's body", "write func(a) int q = 0 { return a }"},
		{`f := func(a) int => a +`, "a 'func' body is a block in '{ }': '=>' begins a lambda's body", ""},
		{`f := func() undefined => g()`, "a 'func' body is a block in '{ }': '=>' begins a lambda's body", ""},
		{`f := func(a) int, int => a`, "a 'func' body is a block in '{ }': '=>' begins a lambda's body", ""},
		{`f := func(a) int q, int r => a`, "a 'func' body is a block in '{ }': '=>' begins a lambda's body", ""},
		{`f := func(a) int, int => { return a, a }`, "a 'func' body is a block in '{ }': '=>' begins a lambda's body",
			"write func(a) int, int { return a, a }"},
		{`f := func() { return a, xs... }`, "a spread return takes one expression: return xs...", ""},
		{`f := func(a) ?r {}`, "expected '{'", ""},
		{`f := func(a) int = 0 {}`, "expected '{'", ""},
		{`for int ...k in x {}`, "expected identifier", ""},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), "%s: %v", tc.src, err)
		require.True(t, strings.Contains(pe.Msg, tc.msg), "%s: %s", tc.src, pe.Msg)
		require.Equal(t, tc.hint, pe.Hint, tc.src)
	}
}

// TestParseTypeAlias pins the type alias statement, `type name = <type expression>`, and `type` as an ordinary
// identifier everywhere else.
func TestParseTypeAlias(t *testing.T) {
	t.Parallel()
	// the statement: a name and a type expression, wherever a statement stands
	for src, want := range map[string]string{
		`type number = int | float | decimal`:        `type number = int | float | decimal`,
		`type f = fs.file`:                           `type f = fs.file`,
		`type n = int; n x = 1`:                      `type n = int; n x = 1`,
		`f := func() { type n = string; n s = "a" }`: `f := func() {type n = string; n s = "a"}`,
		`if c { type n = int }`:                      `if c {type n = int}`,
		"type n =\n\tint |\n\tfloat":                 `type n = int | float`,
		`type a = number | string`:                   `type a = number | string`,
		`type u = undefined`:                         `type u = undefined`, // the compiler refuses it
		`type t = t`:                                 `type t = t`,         // the compiler refuses it
	} {
		expectParseString(t, src, want)
	}
	f, err := parseSource("test", []byte(`type number = int | float`), nil)
	require.NoError(t, err)
	a, ok := f.Stmts[0].(*statement.TypeAlias)
	require.True(t, ok, "%T", f.Stmts[0])
	require.Equal(t, "number", a.Name)
	require.Equal(t, pos.Pos(f.InputFile.Base+5), a.NamePos)
	require.Equal(t, "int | float", a.Type.String())
	require.Equal(t, 2, len(a.Type.Names))

	// `type` is a keyword only in that shape: an identifier everywhere else
	for src, want := range map[string]string{
		`type := 1`:          `type := 1`,
		`type = 2`:           `type = 2`,
		`x := type`:          `x := type`,
		`type(x)`:            `type(x)`,
		`x := r.type`:        `x := r.type`,
		`x := {type: 1}`:     `x := {type: 1}`,
		`f := func(type) {}`: `f := func(type) {}`,
		`type, t := 1, 2`:    `type, t := 1, 2`,
		`x := type_name(y)`:  `x := type_name(y)`,
		`for type in xs {}`:  `for type in xs {}`,
		`type += 1`:          `type += 1`,
		"type\nt = int":      `type; t = int`, // a line break ends the statement after `type`
	} {
		expectParseString(t, src, want)
		f, err := parseSource("test", []byte(src), nil)
		require.NoError(t, err)
		for _, st := range f.Stmts {
			_, isAlias := st.(*statement.TypeAlias)
			require.False(t, isAlias, src)
		}
	}

	// refused: the message, and the hint
	for _, tc := range []struct{ src, msg, hint string }{
		{`type opt = ?`, "'?' marks a declared name that may have no value: it is no part of a type", ""},
		{`type opt = int | ?`, "'?' marks a declared name that may have no value: it is no part of a type", ""},
		{`type t = 5`, "expected type name", ""},
		{`type t = int x`, "expected ';'", ""},
		{`type n, m = int`, "a type alias statement names one alias: write a statement for each", ""},
		{`type a, b, c = int | float`, "a type alias statement names one alias: write a statement for each", ""},
		{`type fs.file = int`, "a type alias is named by one plain name: a dotted name is a type a module owns", ""},
		// no alias statement: another language's class keeps its hint
		{`type Foo { }`, "expected ';'", "there are no classes: use a record { … } with function fields"},
		{`type Person struct { a: 1 }`, "expected ';'", "there are no classes: use a record { … } with function fields"},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), "%s: %v", tc.src, err)
		require.True(t, strings.Contains(pe.Msg, tc.msg), "%s: %s", tc.src, pe.Msg)
		require.Equal(t, tc.hint, pe.Hint, tc.src)
	}

	// kept for the compiler, which refuses them with a hint where the statement written right compiles: a '?'
	// before a name of the expression, and a missing '=' (Go's `type n int`)
	for src, want := range map[string][2]string{
		`type opt = ?int`:           {"type opt = int", "1:12"},
		`type opt = int | ?string`:  {"type opt = int | string", "1:18"},
		`type opt = ?int | ?string`: {"type opt = int | string", "1:12"},
		`type n int`:                {"type n = int", ""},
		`type n int | fs.file`:      {"type n = int | fs.file", ""},
		"type n int\nn x = 1":       {"type n = int", ""},
	} {
		f, err := parseSource("test", []byte(src), nil)
		require.NoError(t, err, src)
		a, ok := f.Stmts[0].(*statement.TypeAlias)
		require.True(t, ok, "%s: %T", src, f.Stmts[0])
		require.Equal(t, want[0], a.String(), src)
		if want[1] != "" {
			require.Equal(t, want[1], fmt.Sprintf("%d:%d", f.InputFile.Position(a.SoftPos).Line, f.InputFile.Position(a.SoftPos).Column), src)
			require.True(t, a.Assign.IsValid(), src)
		} else {
			require.False(t, a.SoftPos.IsValid(), src)
			require.False(t, a.Assign.IsValid(), src)
		}
	}

	// every prefix is a parse error or a statement, never a panic
	for _, src := range []string{`type n = int | fs.file | float`, `export type t = int`, `type opt = ?int`,
		`type n, m = int`, `type fs.file = int`, `type opt = int | ?string`, `type n int | float`} {
		for i := 0; i <= len(src); i++ {
			_, _ = parseSource("test", []byte(src[:i]), nil)
		}
	}
}

// TestParseEnum pins the enum declaration, `type name = enum { a, b, … }` — elements comma separated, line breaks
// and a trailing comma allowed — and `enum` as an ordinary identifier everywhere else.
// TestParseExport pins the export statement's forms: `export a, b` names declared names; `export` before a
// declaration is the declaration, placed in the statement list before an export of the names it declares; any other
// expression is kept as a value form, for the compiler to refuse; an assignment that declares nothing is refused.
func TestParseExport(t *testing.T) {
	t.Parallel()
	for src, want := range map[string][]string{
		`export a`:                      {"export a"},
		`export a, b`:                   {"export a, b"},
		`export x := 1`:                 {"x := 1", "export x"},
		`export int n = 3`:              {"int n = 3", "export n"},
		`export a, _, b := f()`:         {"a, _, b := f()", "export a, b"},
		`export f := func(x) { x }`:     {"f := func(x) {x}", "export f"},
		`export type t = int | float`:   {"type t = int | float", "export t"},
		`export type s = enum { a, b }`: {"type s = enum { a, b }", "export s"},
		`export {a: 1}`:                 {"export {a: 1}"},
		`export func(x) { x }`:          {"export func(x) {x}"},
		`export a + b`:                  {"export (a + b)"},
	} {
		f, err := parseSource("test", []byte(src), nil)
		require.NoError(t, err, src)
		var got []string
		for _, s := range f.Stmts {
			got = append(got, s.String())
		}
		require.True(t, slices.Equal(want, got), "%s: %q", src, got)
		e, ok := f.Stmts[len(f.Stmts)-1].(*statement.Export)
		require.True(t, ok, src)
		require.Equal(t, len(want) == 2, e.Decl != nil, src)
		if len(want) == 2 {
			require.True(t, e.Decl == f.Stmts[0], src)
		}
	}
	// a ':=' whose target is no name declares nothing: kept as the assignment, which the compiler refuses as it
	// refuses `a.b := 1` ("operator ':=' not allowed with selector")
	for _, src := range []string{`export a.b := 1`, `export a[0] := 1`, `export a, b.c := 1, 2`} {
		f, err := parseSource("test", []byte(src), nil)
		require.NoError(t, err, src)
		require.Equal(t, 1, len(f.Stmts), src)
		_, ok := f.Stmts[0].(*statement.Assign)
		require.True(t, ok, "%s: %T", src, f.Stmts[0])
	}
	for src, msg := range map[string]string{
		`export x = 1`:        "export takes a declaration (export x := …) or the names a module declares (export x, y)",
		`export x += 1`:       "export takes a declaration (export x := …) or the names a module declares (export x, y)",
		`export x++`:          "export takes a declaration (export x := …) or the names a module declares (export x, y)",
		`export _ := 1`:       "the declaration exports no name: '_' declares nothing",
		`export _, _ := 1, 2`: "the declaration exports no name: '_' declares nothing",
		`export a, 1`:         "",
	} {
		_, err := parseSource("test", []byte(src), nil)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), "%s: %v", src, err)
		require.True(t, strings.Contains(pe.Msg, msg), "%s: %s", src, pe.Msg)
	}
}

func TestParseEnum(t *testing.T) {
	t.Parallel()
	for src, want := range map[string]string{
		`type status = enum { pending, shipped }`:         `type status = enum { pending, shipped }`,
		"type status = enum {\n\tpending,\n\tshipped,\n}": `type status = enum { pending, shipped }`,
		"type status = enum {\n\tpending, shipped\n}":     `type status = enum { pending, shipped }`,
		`type one = enum { a }; one x = one.a`:            `type one = enum { a }; one x = one.a`,
		`f := func() { type e = enum { a, b } }`:          `f := func() {type e = enum { a, b }}`,
		`type t = enum {}`:                                `type t = enum {}`, // the compiler refuses it
		`type t = enum { a, a }`:                          `type t = enum { a, a }`,
		// names, values and the value type
		`type level = enum { low as "Low" = 1, high as "High" = 2 }`:              `type level = enum { low as "Low" = 1, high as "High" = 2 }`,
		`type http = enum int { ok = 200, not_found = 404 }`:                      `type http = enum int { ok = 200, not_found = 404 }`,
		`type t = enum int | string { a = 1, b = "x" }`:                           `type t = enum int | string { a = 1, b = "x" }`,
		`type t = enum geo.shape { a = 1 }`:                                       `type t = enum geo.shape { a = 1 }`,
		`type p = enum { e = {mass: 1, moons: ["m"]}, m = {mass: 2, moons: []} }`: `type p = enum { e = {mass: 1, moons: ["m"]}, m = {mass: 2, moons: []} }`,
		"type t = enum {\n\ta as \"A\" = -1,\n\tb = x + 1,\n}":                    `type t = enum { a as "A" = (-1), b = (x + 1) }`, // the compiler refuses b
		`type t = enum { a as r"A" }`:                                             `type t = enum { a as "A" }`,
		`type t = enum { as, b as "as" }`:                                         `type t = enum { as, b as "as" }`,
	} {
		expectParseString(t, src, want)
	}
	f, err := parseSource("test", []byte(`type status = enum { pending, shipped }`), nil)
	require.NoError(t, err)
	a, ok := f.Stmts[0].(*statement.TypeAlias)
	require.True(t, ok, "%T", f.Stmts[0])
	require.Equal(t, "status", a.Name)
	require.True(t, a.Enum != nil)
	require.Equal(t, 2, len(a.Enum.Elements))
	require.Equal(t, "shipped", a.Enum.Elements[1].Ident.Name)
	require.Equal(t, pos.Pos(f.InputFile.Base+14), a.Enum.EnumPos)
	require.True(t, a.Enum.ValueType == nil && a.Enum.Elements[0].Name == nil && a.Enum.Elements[0].Value == nil)
	f, err = parseSource("test", []byte(`type level = enum int { low as "Low" = 1 }`), nil)
	require.NoError(t, err)
	a = f.Stmts[0].(*statement.TypeAlias)
	el := a.Enum.Elements[0]
	require.Equal(t, "int", a.Enum.ValueType.String())
	require.Equal(t, "Low", el.Name.Value)
	require.Equal(t, pos.Pos(f.InputFile.Base+28), el.As)
	require.Equal(t, "1", el.Value.String())

	// `as` is a word only in an enum's braces: an identifier everywhere else
	for src, want := range map[string]string{
		`as := 1`:              `as := 1`,
		`x := as + 1`:          `x := (as + 1)`,
		`f := func(as) {}`:     `f := func(as) {}`,
		`x := {as: 1}.as`:      `x := {as: 1}.as`,
		`type as = enum { a }`: `type as = enum { a }`,
	} {
		expectParseString(t, src, want)
	}

	// `enum` is a word only after `type name =`: an identifier everywhere else
	for src, want := range map[string]string{
		`enum := 1`:          `enum := 1`,
		`x := enum`:          `x := enum`,
		`enum(x)`:            `enum(x)`,
		`x := r.enum`:        `x := r.enum`,
		`x := {enum: 1}`:     `x := {enum: 1}`,
		`f := func(enum) {}`: `f := func(enum) {}`,
		`type t = enum`:      `type t = enum`, // the compiler refuses it: an enum lists its elements in braces
	} {
		expectParseString(t, src, want)
	}

	// refused: an enum declared anywhere but its own type statement, an element that is no name
	const place = "an enum is declared by a type statement of its own: type name = enum { … }"
	for _, tc := range []struct{ src, msg string }{
		{`type t = int | enum { a }`, place},
		{`type t = enum { a } | int`, place},
		{`f := func(enum { a } x) {}`, place},
		{`f := func(x) enum { a } { return x }`, place},
		{`type t = enum { 1 }`, "expected"},
		{`type t = enum { a b }`, "expected"},
		{`type t = enum { a, b`, "expected"},
		{`type t = enum { a.b }`, "expected"},
		{`type t = enum { a as b }`, `an element's name is a string literal: a as "name"`},
		{`type t = enum { a as u"A" }`, `an element's name is a string literal: a as "name"`},
		{`type t = enum { a as }`, `an element's name is a string literal: a as "name"`},
		{`type t = enum ?int { a = 1 }`, "an enum's value type takes no '?': every element of a typed enum has a value"},
		{`type t = enum { a = }`, "expected"},
		{`type t = enum int }`, "expected"},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), "%s: %v", tc.src, err)
		require.True(t, strings.Contains(pe.Msg, tc.msg), "%s: %s", tc.src, pe.Msg)
	}

	// every prefix is a parse error or a statement, never a panic
	for _, src := range []string{"type status = enum {\n\tpending,\n\tshipped,\n}", `export type t = enum { a }`,
		`type t = int | enum { a, b } | float`, `f := func(enum { a } x) enum { b } {}`,
		"type p = enum decimal | int {\n\te as \"E\" = {m: [1, -2.5d]},\n\tf = 3,\n}"} {
		for i := 0; i <= len(src); i++ {
			_, _ = parseSource("test", []byte(src[:i]), nil)
		}
	}
}

// TestParseDeclarationPrefixes parses every prefix of declaration sources: an incomplete declaration is a parse
// error, never a panic.
func TestParseDeclarationPrefixes(t *testing.T) {
	t.Parallel()
	for _, src := range []string{
		`int | fs.file ?x = f(1)`, `int a, any ?b, any ...r = v`, `for i, string ?s in xs { }`,
		`f := func(string s, int ?w = 1, string | rune ...fill) int q = 0, any ?r { return q, r }`,
		`f := (int | string x, ?y, z = [1, (2)]) => x`, `f := int ?x => x`, `f := ?x => x`, `func() { return xs... }`,
		`var a, var ?b = v`, `f := func(a) undefined { }`, `x := c ? f => f : g => -g`,
		`f := (int a, b = [1]) int | fs.file => { return a }`, `f := func(a) int => a * 2`,
	} {
		for i := 0; i <= len(src); i++ {
			_, _ = parseSource("test", []byte(src[:i]), nil)
		}
	}
}

// x ?= y: the conditional assignment, a statement with one target, scanned as one token.
func TestParseCondAssign(t *testing.T) {
	t.Parallel()
	expectParse(t, `x ?= 1`, func(p pfn) []ast.Statement {
		return stmts(assignStmt(exprs(ident("x", p(1, 1))), exprs(intLit(1, p(1, 6))), tokens.QuestionAssign, p(1, 3)))
	})
	expectParse(t, `x ?=1`, func(p pfn) []ast.Statement {
		return stmts(assignStmt(exprs(ident("x", p(1, 1))), exprs(intLit(1, p(1, 5))), tokens.QuestionAssign, p(1, 3)))
	})
	expectParseString(t, `d["k"] ?= 0`, `d["k"] ?= 0`)
	expectParseString(t, `r.k ?= f()`, `r.k ?= f()`)
	expectParseString(t, `x ?= if c then 1 else 2`, `x ?= (if c then 1 else 2)`)

	expectParseError(t, `a, b ?= v`)
	expectParseError(t, `x ?= 1, 2`)
	expectParseError(t, `y := (x ?= 1)`)
	expectParseError(t, `x ? = 1`)
}

func TestParseForIn(t *testing.T) {
	t.Parallel()
	expectParse(t, "for x in y {}", func(p pfn) []ast.Statement {
		return stmts(
			forInStmt(
				ident("_", p(1, 5)),
				ident("x", p(1, 5)),
				ident("y", p(1, 10)),
				blockStmt(p(1, 12), p(1, 13)),
				p(1, 1)))
	})

	expectParse(t, "for _ in y {}", func(p pfn) []ast.Statement {
		return stmts(
			forInStmt(
				ident("_", p(1, 5)),
				ident("_", p(1, 5)),
				ident("y", p(1, 10)),
				blockStmt(p(1, 12), p(1, 13)),
				p(1, 1)))
	})

	expectParse(t, "for x in [1, 2, 3] {}", func(p pfn) []ast.Statement {
		return stmts(
			forInStmt(
				ident("_", p(1, 5)),
				ident("x", p(1, 5)),
				arrayLit(
					p(1, 10), p(1, 18),
					intLit(1, p(1, 11)),
					intLit(2, p(1, 14)),
					intLit(3, p(1, 17))),
				blockStmt(p(1, 20), p(1, 21)),
				p(1, 1)))
	})

	expectParse(t, "for x, y in z {}", func(p pfn) []ast.Statement {
		return stmts(
			forInStmt(
				ident("x", p(1, 5)),
				ident("y", p(1, 8)),
				ident("z", p(1, 13)),
				blockStmt(p(1, 15), p(1, 16)),
				p(1, 1)))
	})

	expectParse(t, "for x, y in {k1: 1, k2: 2} {}", func(p pfn) []ast.Statement {
		return stmts(
			forInStmt(
				ident("x", p(1, 5)),
				ident("y", p(1, 8)),
				dictLit(
					p(1, 13), p(1, 26),
					dictElementLit(
						"k1", p(1, 14), p(1, 16), intLit(1, p(1, 18))),
					dictElementLit(
						"k2", p(1, 21), p(1, 23), intLit(2, p(1, 25)))),
				blockStmt(p(1, 28), p(1, 29)),
				p(1, 1)))
	})
}

func TestParseFor(t *testing.T) {
	t.Parallel()
	expectParse(t, "for {}", func(p pfn) []ast.Statement {
		return stmts(
			forStmt(nil, nil, nil, blockStmt(p(1, 5), p(1, 6)), p(1, 1)))
	})

	expectParse(t, "for a == 5 {}", func(p pfn) []ast.Statement {
		return stmts(
			forStmt(
				nil,
				binaryExpr(
					ident("a", p(1, 5)),
					intLit(5, p(1, 10)),
					tokens.Equal,
					p(1, 7)),
				nil,
				blockStmt(p(1, 12), p(1, 13)),
				p(1, 1)))
	})

	expectParse(t, "for a := 0; a == 5;  {}", func(p pfn) []ast.Statement {
		return stmts(
			forStmt(
				assignStmt(
					exprs(ident("a", p(1, 5))),
					exprs(intLit(0, p(1, 10))),
					tokens.Define, p(1, 7)),
				binaryExpr(
					ident("a", p(1, 13)),
					intLit(5, p(1, 18)),
					tokens.Equal,
					p(1, 15)),
				nil,
				blockStmt(p(1, 22), p(1, 23)),
				p(1, 1)))
	})

	expectParse(t, "for a := 0; a < 5; a++ {}", func(p pfn) []ast.Statement {
		return stmts(
			forStmt(
				assignStmt(
					exprs(ident("a", p(1, 5))),
					exprs(intLit(0, p(1, 10))),
					tokens.Define, p(1, 7)),
				binaryExpr(
					ident("a", p(1, 13)),
					intLit(5, p(1, 17)),
					tokens.Less,
					p(1, 15)),
				incDecStmt(
					ident("a", p(1, 20)),
					tokens.Inc, p(1, 21)),
				blockStmt(p(1, 24), p(1, 25)),
				p(1, 1)))
	})

	expectParse(t, "for any i = 0; i < 2; i++ {}", func(p pfn) []ast.Statement {
		return stmts(
			forStmt(
				assignStmt(
					exprs(declTarget(typeExpr(typeName("any", p(1, 5))), "", ident("i", p(1, 9)))),
					exprs(intLit(0, p(1, 13))),
					tokens.Assign, p(1, 11)),
				binaryExpr(
					ident("i", p(1, 16)),
					intLit(2, p(1, 20)),
					tokens.Less,
					p(1, 18)),
				incDecStmt(
					ident("i", p(1, 23)),
					tokens.Inc, p(1, 24)),
				blockStmt(p(1, 27), p(1, 28)),
				p(1, 1)))
	})

	expectParse(t, "for ; a < 5; a++ {}", func(p pfn) []ast.Statement {
		return stmts(
			forStmt(
				nil,
				binaryExpr(
					ident("a", p(1, 7)),
					intLit(5, p(1, 11)),
					tokens.Less,
					p(1, 9)),
				incDecStmt(
					ident("a", p(1, 14)),
					tokens.Inc, p(1, 15)),
				blockStmt(p(1, 18), p(1, 19)),
				p(1, 1)))
	})

	expectParse(t, "for a := 0; ; a++ {}", func(p pfn) []ast.Statement {
		return stmts(
			forStmt(
				assignStmt(
					exprs(ident("a", p(1, 5))),
					exprs(intLit(0, p(1, 10))),
					tokens.Define, p(1, 7)),
				nil,
				incDecStmt(
					ident("a", p(1, 15)),
					tokens.Inc, p(1, 16)),
				blockStmt(p(1, 19), p(1, 20)),
				p(1, 1)))
	})

	expectParse(t, "for a == 5 && b != 4 {}", func(p pfn) []ast.Statement {
		return stmts(
			forStmt(
				nil,
				binaryExpr(
					binaryExpr(
						ident("a", p(1, 5)),
						intLit(5, p(1, 10)),
						tokens.Equal,
						p(1, 7)),
					binaryExpr(
						ident("b", p(1, 15)),
						intLit(4, p(1, 20)),
						tokens.NotEqual,
						p(1, 17)),
					tokens.LAnd,
					p(1, 12)),
				nil,
				blockStmt(p(1, 22), p(1, 23)),
				p(1, 1)))
	})

	expectParse(t, "for (x in y) {}", func(p pfn) []ast.Statement {
		return stmts(
			forStmt(
				nil,
				parenExpr(
					binaryExpr(
						ident("x", p(1, 6)),
						ident("y", p(1, 11)),
						tokens.In,
						p(1, 8)),
					p(1, 5),
					p(1, 12)),
				nil,
				blockStmt(p(1, 14), p(1, 15)),
				p(1, 1)))
	})
}

func TestParseFunction(t *testing.T) {
	t.Parallel()
	expectParse(t, "a = func(b, c, d) { return d }", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					ident("a", p(1, 1))),
				exprs(
					funcLit(
						funcType(
							identList(p(1, 9), p(1, 17), false,
								ident("b", p(1, 10)),
								ident("c", p(1, 13)),
								ident("d", p(1, 16))),
							p(1, 5)),
						blockStmt(p(1, 19), p(1, 30),
							returnStmt(p(1, 21), ident("d", p(1, 28)))))),
				tokens.Assign,
				p(1, 3)))
	})
}

func TestParseVariadicFunction(t *testing.T) {
	t.Parallel()
	expectParse(t, "a = func(...args) { return args }", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					ident("a", p(1, 1))),
				exprs(
					funcLit(
						funcType(
							identList(
								p(1, 9), p(1, 17),
								true,
								ident("args", p(1, 13)),
							), p(1, 5)),
						blockStmt(p(1, 19), p(1, 33),
							returnStmt(p(1, 21),
								ident("args", p(1, 28)),
							),
						),
					),
				),
				tokens.Assign,
				p(1, 3)))
	})
}

func TestParseVariadicFunctionWithArgs(t *testing.T) {
	t.Parallel()
	expectParse(t, "a = func(x, y, ...z) { return z }", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					ident("a", p(1, 1))),
				exprs(
					funcLit(
						funcType(
							identList(
								p(1, 9), p(1, 20),
								true,
								ident("x", p(1, 10)),
								ident("y", p(1, 13)),
								ident("z", p(1, 19)),
							), p(1, 5)),
						blockStmt(p(1, 22), p(1, 33),
							returnStmt(p(1, 24),
								ident("z", p(1, 31)),
							),
						),
					),
				),
				tokens.Assign,
				p(1, 3)))
	})

	expectParseError(t, "a = func(x, y, ...z, invalid) { return z }")
	expectParseError(t, "a = func(...args, invalid) { return args }")
}

func TestParseIf(t *testing.T) {
	t.Parallel()
	expectParse(t, "if a == 5 {}", func(p pfn) []ast.Statement {
		return stmts(
			ifStmt(
				nil,
				binaryExpr(
					ident("a", p(1, 4)),
					intLit(5, p(1, 9)),
					tokens.Equal,
					p(1, 6)),
				blockStmt(
					p(1, 11), p(1, 12)),
				nil,
				p(1, 1)))
	})

	expectParse(t, "if a == 5 && b != 3 {}", func(p pfn) []ast.Statement {
		return stmts(
			ifStmt(
				nil,
				binaryExpr(
					binaryExpr(
						ident("a", p(1, 4)),
						intLit(5, p(1, 9)),
						tokens.Equal,
						p(1, 6)),
					binaryExpr(
						ident("b", p(1, 14)),
						intLit(3, p(1, 19)),
						tokens.NotEqual,
						p(1, 16)),
					tokens.LAnd,
					p(1, 11)),
				blockStmt(
					p(1, 21), p(1, 22)),
				nil,
				p(1, 1)))
	})

	expectParse(t, "if any a = 5; a {}", func(p pfn) []ast.Statement {
		return stmts(
			ifStmt(
				assignStmt(
					exprs(declTarget(typeExpr(typeName("any", p(1, 4))), "", ident("a", p(1, 8)))),
					exprs(intLit(5, p(1, 12))),
					tokens.Assign,
					p(1, 10)),
				ident("a", p(1, 15)),
				blockStmt(
					p(1, 17), p(1, 18)),
				nil,
				p(1, 1)))
	})

	expectParse(t, "if a == 5 { a = 3; a = 1 }", func(p pfn) []ast.Statement {
		return stmts(
			ifStmt(
				nil,
				binaryExpr(
					ident("a", p(1, 4)),
					intLit(5, p(1, 9)),
					tokens.Equal,
					p(1, 6)),
				blockStmt(
					p(1, 11), p(1, 26),
					assignStmt(
						exprs(ident("a", p(1, 13))),
						exprs(intLit(3, p(1, 17))),
						tokens.Assign,
						p(1, 15)),
					assignStmt(
						exprs(ident("a", p(1, 20))),
						exprs(intLit(1, p(1, 24))),
						tokens.Assign,
						p(1, 22))),
				nil,
				p(1, 1)))
	})

	expectParse(t, "if a == 5 { a = 3; a = 1 } else { a = 2; a = 4 }",
		func(p pfn) []ast.Statement {
			return stmts(
				ifStmt(
					nil,
					binaryExpr(
						ident("a", p(1, 4)),
						intLit(5, p(1, 9)),
						tokens.Equal,
						p(1, 6)),
					blockStmt(
						p(1, 11), p(1, 26),
						assignStmt(
							exprs(ident("a", p(1, 13))),
							exprs(intLit(3, p(1, 17))),
							tokens.Assign,
							p(1, 15)),
						assignStmt(
							exprs(ident("a", p(1, 20))),
							exprs(intLit(1, p(1, 24))),
							tokens.Assign,
							p(1, 22))),
					blockStmt(
						p(1, 33), p(1, 48),
						assignStmt(
							exprs(ident("a", p(1, 35))),
							exprs(intLit(2, p(1, 39))),
							tokens.Assign,
							p(1, 37)),
						assignStmt(
							exprs(ident("a", p(1, 42))),
							exprs(intLit(4, p(1, 46))),
							tokens.Assign,
							p(1, 44))),
					p(1, 1)))
		})

	expectParse(t, `
if a == 5 {
	b = 3
	c = 1
} else if d == 3 {
	e = 8
	f = 3
} else {
	g = 2
	h = 4
}`, func(p pfn) []ast.Statement {
		return stmts(
			ifStmt(
				nil,
				binaryExpr(
					ident("a", p(2, 4)),
					intLit(5, p(2, 9)),
					tokens.Equal,
					p(2, 6)),
				blockStmt(
					p(2, 11), p(5, 1),
					assignStmt(
						exprs(ident("b", p(3, 2))),
						exprs(intLit(3, p(3, 6))),
						tokens.Assign,
						p(3, 4)),
					assignStmt(
						exprs(ident("c", p(4, 2))),
						exprs(intLit(1, p(4, 6))),
						tokens.Assign,
						p(4, 4))),
				ifStmt(
					nil,
					binaryExpr(
						ident("d", p(5, 11)),
						intLit(3, p(5, 16)),
						tokens.Equal,
						p(5, 13)),
					blockStmt(
						p(5, 18), p(8, 1),
						assignStmt(
							exprs(ident("e", p(6, 2))),
							exprs(intLit(8, p(6, 6))),
							tokens.Assign,
							p(6, 4)),
						assignStmt(
							exprs(ident("f", p(7, 2))),
							exprs(intLit(3, p(7, 6))),
							tokens.Assign,
							p(7, 4))),
					blockStmt(
						p(8, 8), p(11, 1),
						assignStmt(
							exprs(ident("g", p(9, 2))),
							exprs(intLit(2, p(9, 6))),
							tokens.Assign,
							p(9, 4)),
						assignStmt(
							exprs(ident("h", p(10, 2))),
							exprs(intLit(4, p(10, 6))),
							tokens.Assign,
							p(10, 4))),
					p(5, 8)),
				p(2, 1)))
	})

	expectParse(t, "if a := 3; a < b {}", func(p pfn) []ast.Statement {
		return stmts(
			ifStmt(
				assignStmt(
					exprs(ident("a", p(1, 4))),
					exprs(intLit(3, p(1, 9))),
					tokens.Define, p(1, 6)),
				binaryExpr(
					ident("a", p(1, 12)),
					ident("b", p(1, 16)),
					tokens.Less, p(1, 14)),
				blockStmt(
					p(1, 18), p(1, 19)),
				nil,
				p(1, 1)))
	})

	expectParse(t, "if a++; a < b {}", func(p pfn) []ast.Statement {
		return stmts(
			ifStmt(
				incDecStmt(ident("a", p(1, 4)), tokens.Inc, p(1, 5)),
				binaryExpr(
					ident("a", p(1, 9)),
					ident("b", p(1, 13)),
					tokens.Less, p(1, 11)),
				blockStmt(
					p(1, 15), p(1, 16)),
				nil,
				p(1, 1)))
	})

	expectParseError(t, `if {}`)
	expectParseError(t, `if a == b { } else a != b { }`)
	expectParseError(t, `if a == b { } else if { }`)
	expectParseError(t, `else { }`)
	expectParseError(t, `if ; {}`)
	expectParseError(t, `if a := 3; {}`)
	expectParseError(t, `if ; a < 3 {}`)
}

func TestParseImport(t *testing.T) {
	t.Parallel()
	expectParse(t, `a := import("mod1")`, func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(importExpr("mod1", p(1, 6))),
				tokens.Define, p(1, 3)))
	})

	expectParse(t, `import("mod1").var1`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				selectorExpr(
					importExpr("mod1", p(1, 1)),
					stringLit("var1", p(1, 16)))))
	})

	expectParse(t, `import("mod1").func1()`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				methodCallExpr(
					importExpr("mod1", p(1, 1)),
					"func1",
					p(1, 16),
					p(1, 21), p(1, 22), pos.NoPos)))
	})

	expectParse(t, `for x, y in import("mod1") {}`, func(p pfn) []ast.Statement {
		return stmts(
			forInStmt(
				ident("x", p(1, 5)),
				ident("y", p(1, 8)),
				importExpr("mod1", p(1, 13)),
				blockStmt(p(1, 28), p(1, 29)),
				p(1, 1)))
	})
}

func TestParseIndex(t *testing.T) {
	t.Parallel()
	expectParse(t, "[1, 2, 3][1]", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				indexExpr(
					arrayLit(p(1, 1), p(1, 9),
						intLit(1, p(1, 2)),
						intLit(2, p(1, 5)),
						intLit(3, p(1, 8))),
					intLit(1, p(1, 11)),
					p(1, 10), p(1, 12))))
	})

	expectParse(t, "[1, 2, 3][5 - a]", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				indexExpr(
					arrayLit(p(1, 1), p(1, 9),
						intLit(1, p(1, 2)),
						intLit(2, p(1, 5)),
						intLit(3, p(1, 8))),
					binaryExpr(
						intLit(5, p(1, 11)),
						ident("a", p(1, 15)),
						tokens.Sub,
						p(1, 13)),
					p(1, 10), p(1, 16))))
	})

	expectParse(t, "[1, 2, 3][5 : a]", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				sliceExpr(
					arrayLit(p(1, 1), p(1, 9),
						intLit(1, p(1, 2)),
						intLit(2, p(1, 5)),
						intLit(3, p(1, 8))),
					intLit(5, p(1, 11)),
					ident("a", p(1, 15)),
					p(1, 10), p(1, 16))))
	})

	expectParse(t, "[1, 2, 3][a + 3 : b - 8]", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				sliceExpr(
					arrayLit(p(1, 1), p(1, 9),
						intLit(1, p(1, 2)),
						intLit(2, p(1, 5)),
						intLit(3, p(1, 8))),
					binaryExpr(
						ident("a", p(1, 11)),
						intLit(3, p(1, 15)),
						tokens.Add,
						p(1, 13)),
					binaryExpr(
						ident("b", p(1, 19)),
						intLit(8, p(1, 23)),
						tokens.Sub,
						p(1, 21)),
					p(1, 10), p(1, 24))))
	})

	expectParse(t, "[1, 2, 3][0:3:2]", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				sliceExprStep(
					arrayLit(p(1, 1), p(1, 9),
						intLit(1, p(1, 2)),
						intLit(2, p(1, 5)),
						intLit(3, p(1, 8))),
					intLit(0, p(1, 11)),
					intLit(3, p(1, 13)),
					intLit(2, p(1, 15)),
					p(1, 10), p(1, 16))))
	})

	expectParse(t, "[1, 2, 3][::-1]", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				sliceExprStep(
					arrayLit(p(1, 1), p(1, 9),
						intLit(1, p(1, 2)),
						intLit(2, p(1, 5)),
						intLit(3, p(1, 8))),
					nil,
					nil,
					unaryExpr(
						intLit(1, p(1, 14)),
						tokens.Sub,
						p(1, 13)),
					p(1, 10), p(1, 15))))
	})

	expectParse(t, `{a: 1, b: 2}["b"]`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				indexExpr(
					dictLit(p(1, 1), p(1, 12),
						dictElementLit(
							"a", p(1, 2), p(1, 3), intLit(1, p(1, 5))),
						dictElementLit(
							"b", p(1, 8), p(1, 9), intLit(2, p(1, 11)))),
					stringLit("b", p(1, 14)),
					p(1, 13), p(1, 17))))
	})

	expectParse(t, `{a: 1, b: 2}[a + b]`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				indexExpr(
					dictLit(p(1, 1), p(1, 12),
						dictElementLit(
							"a", p(1, 2), p(1, 3), intLit(1, p(1, 5))),
						dictElementLit(
							"b", p(1, 8), p(1, 9), intLit(2, p(1, 11)))),
					binaryExpr(
						ident("a", p(1, 14)),
						ident("b", p(1, 18)),
						tokens.Add,
						p(1, 16)),
					p(1, 13), p(1, 19))))
	})
}

// TestParseRange covers the "low..high[:step]" range literal: as a bare expression (an *expression.Range, compiled
// as a call to range()) and inside index brackets, where "lo..hi" is the same range — a list of keys (x[1..3] reads
// x[1], x[2]), never a slice: the slice is spelled with ':' only, and '..' as a slice separator, an omitted range
// bound or a range step inside the brackets is refused.
func TestParseRange(t *testing.T) {
	t.Parallel()
	expectParse(t, "1..5", func(p pfn) []ast.Statement {
		return stmts(exprStmt(&expression.Range{
			Low:  intLit(1, p(1, 1)),
			High: intLit(5, p(1, 4)),
		}))
	})

	expectParse(t, "1..5:2", func(p pfn) []ast.Statement {
		return stmts(exprStmt(&expression.Range{
			Low:  intLit(1, p(1, 1)),
			High: intLit(5, p(1, 4)),
			Step: intLit(2, p(1, 6)),
		}))
	})

	// inside brackets "1..3" is the range expression — a list of keys, never a slice
	expectParse(t, "[1, 2, 3][1..3]", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				indexExpr(
					arrayLit(p(1, 1), p(1, 9),
						intLit(1, p(1, 2)),
						intLit(2, p(1, 5)),
						intLit(3, p(1, 8))),
					&expression.Range{Low: intLit(1, p(1, 11)), High: intLit(3, p(1, 14))},
					p(1, 10), p(1, 15))))
	})
	expectParseString(t, "a[?1..(n+1)]", "a[?1..((n + 1))]")
	expectParseString(t, "a[(1..4:2)]", "a[(1..4:2)]")

	// '..' binds tighter than '??', the comparisons, `in` / `not in`, '&&' and '||', looser than a unary operator;
	// a bound is an operand, a unary expression, a call, a selector, an index or anything parenthesized
	for _, tc := range []struct{ src, want string }{
		{`3 in 0..5`, `(3 in 0..5)`},
		{`3 not in 0..5`, `(!(3 in 0..5))`},
		{`x == 0..5`, `(x == 0..5)`},
		{`x < 0..5`, `(x < 0..5)`},
		{`0..5 == r`, `(0..5 == r)`},
		{`a && 0..5 == r`, `(a && (0..5 == r))`},
		{`a || x in 0..n`, `(a || (x in 0..n))`},
		{`-n..n`, `(-n)..n`},
		{`!b..5`, `(!b)..5`},
		{`^m..k`, `(^m)..k`},
		{`f(x)..xs.len()`, `f(x)..xs.len()`},
		{`(a+1)..(b-1)`, `((a + 1))..((b - 1))`},
		{`0..n:2`, `0..n:2`},
		{`0..n:-2`, `0..n:(-2)`},
		{`r.lo..xs[0]:d.step`, `r.lo..xs[0]:d.step`},
		{`(0..5)..7`, `(0..5)..7`},
		{`x in 0..5 && y`, `((x in 0..5) && y)`},
		// the range of keys binds the same way inside brackets and the subset access
		{`xs[1 == 0..2]`, `xs[(1 == 0..2)]`},
		{`xs[-n..n, 0]`, `xs[(-n)..n, 0]`},
		{`xs@(0..n)`, `xs@(0..n)`},
		{`xs[f(0..5:2)]`, `xs[f(0..5:2)]`},
	} {
		expectParseString(t, tc.src, tc.want)
	}

	// an operation as a bound or step, and '??' next to '..', take parentheses (P-27): the error stands at the
	// operator, and the hint writes the range alone with that part parenthesized, from the source; with two mistakes
	// in the expression there is no hint
	const boundMsg = "an operation as a range bound takes parentheses"
	const fallbackMsg = "'??' next to '&&', '||', a comparison or '..' takes parentheses"
	for _, tc := range []struct {
		src  string
		msg  string
		col  int
		hint string
	}{
		{`1..n+1`, boundMsg, 5, "parenthesize: 1..(n+1)"},
		{`1 + 1..4`, boundMsg, 3, "parenthesize: (1 + 1)..4"},
		{`0..n:k*2`, boundMsg, 7, "parenthesize: 0..n:(k*2)"},
		{`a * 2..b`, boundMsg, 3, "parenthesize: (a * 2)..b"},
		{`0..n | m`, boundMsg, 6, "parenthesize: 0..(n | m)"},
		{`0..n << 1`, boundMsg, 6, "parenthesize: 0..(n << 1)"},
		{`x in 0..n-1`, boundMsg, 10, "parenthesize: 0..(n-1)"},
		{`for i in 0..len(xs)-1 {}`, boundMsg, 20, "parenthesize: 0..(len(xs)-1)"},
		{`xs[0..1+1]`, boundMsg, 8, "parenthesize: 0..(1+1)"},
		{`xs[1+1..3, 0]`, boundMsg, 5, "parenthesize: (1+1)..3"},
		{`xs@(0..n+1)`, boundMsg, 9, "parenthesize: 0..(n+1)"},
		{`0..d.?n ?? 10`, fallbackMsg, 9, "parenthesize: 0..(d.?n ?? 10)"},
		{`d.?lo ?? 0..5`, fallbackMsg, 7, "parenthesize: (d.?lo ?? 0)..5"},
		{`1..n ?? 9`, fallbackMsg, 6, "parenthesize: 1..(n ?? 9)"},
		{`0..n ?? a ?? b`, fallbackMsg, 11, "parenthesize: 0..(n ?? a ?? b)"},
		{`0..n:k ?? 2`, fallbackMsg, 8, "parenthesize: 0..n:(k ?? 2)"},
		{`a ?? 0..5 ?? 7`, fallbackMsg, 3, "parenthesize: (a ?? 0)..(5 ?? 7)"},
		{`x == a ?? 0..5`, fallbackMsg, 8, "parenthesize: (a ?? 0)..5"},
		{`xs[a ?? 0..2]`, fallbackMsg, 6, "parenthesize: (a ?? 0)..2"},
		// two mistakes: no hint
		{`a+1..b+1`, boundMsg, 2, ""},
		{`0..n+1 ?? 5`, boundMsg, 5, ""},
		{`3 in 0..5 ?? x`, fallbackMsg, 11, ""},
		{`a ?? 0..n+1`, fallbackMsg, 3, ""},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		require.Error(t, err, tc.src)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), tc.src)
		require.Equal(t, tc.msg, pe.Msg, tc.src)
		require.Equal(t, tc.col, pe.Pos.Column, tc.src)
		require.Equal(t, tc.hint, pe.Hint, tc.src)
		if tc.hint != "" {
			require.NoError(t, hint.CheckStyle(tc.hint), tc.src)
			// the spelling parses, in place of the range it rewrites
			spelling := strings.TrimPrefix(tc.hint, "parenthesize: ")
			_, err := parseSource("test", []byte(spelling), nil)
			require.NoError(t, err, spelling)
		}
	}

	// no chaining: a second '..' is left to the enclosing form; a conditional value as a bound keeps its refusal
	for _, tc := range []struct{ src, msg string }{
		{`x := 0..5..7`, "expected ';', found '..'"},
		{`x := 3 in 0..5..7`, "expected ';', found '..'"},
		{`f(0..5..7)`, "expected ')', found '..'"},
		{`x := 0..if c then 5 else 6`, "a conditional value inside another expression takes parentheses"},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), tc.src)
		require.Equal(t, tc.msg, pe.Msg, tc.src)
	}

	// the slice is spelled with ':' only: '..' as a separator, an omitted range bound or a range step is refused
	for _, src := range []string{"a[1..3:2]", "a[..3]", "a[1..]", "a[?1..?3]", "a[0:1..3]", "a[1..:2]"} {
		_, err := parseSource("test", []byte(src), nil)
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), "inside brackets 'lo..hi' is a range — a list of keys (x[0..2] is x[0, 1])"), "%s: %s", src, err.Error())
		require.Equal(t, "spell a slice with ':': x[lo:hi], x[lo:hi:step], x[?lo:?hi]", parseErrorHint(err), src)
	}

	// a bare range has no receiver to default a missing bound against, unlike the bracketed form.
	expectParseError(t, "out = 5..")
	expectParseError(t, "out = ..5")
	expectParseError(t, "out = ..")
}

func TestParseLogical(t *testing.T) {
	t.Parallel()
	expectParse(t, "a && 5 || true", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				binaryExpr(
					binaryExpr(
						ident("a", p(1, 1)),
						intLit(5, p(1, 6)),
						tokens.LAnd,
						p(1, 3)),
					boolLit(true, p(1, 11)),
					tokens.LOr,
					p(1, 8))))
	})

	expectParse(t, "a || 5 && true", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				binaryExpr(
					ident("a", p(1, 1)),
					binaryExpr(
						intLit(5, p(1, 6)),
						boolLit(true, p(1, 11)),
						tokens.LAnd,
						p(1, 8)),
					tokens.LOr,
					p(1, 3))))
	})

	expectParse(t, "a && (5 || true)", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				binaryExpr(
					ident("a", p(1, 1)),
					parenExpr(
						binaryExpr(
							intLit(5, p(1, 7)),
							boolLit(true, p(1, 12)),
							tokens.LOr,
							p(1, 9)),
						p(1, 6), p(1, 16)),
					tokens.LAnd,
					p(1, 3))))
	})
}

func TestParseDict(t *testing.T) {
	t.Parallel()
	expectParse(t, "{ key1: 1, key2: \"2\", key3: true }", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				dictLit(p(1, 1), p(1, 34),
					dictElementLit("key1", p(1, 3), p(1, 7), intLit(1, p(1, 9))),
					dictElementLit("key2", p(1, 12), p(1, 16), stringLit("2", p(1, 18))),
					dictElementLit("key3", p(1, 23), p(1, 27), boolLit(true, p(1, 29))))))
	})

	expectParse(t, "{ \"key1\": 1 }", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				dictLit(p(1, 1), p(1, 13),
					dictElementLit("key1", p(1, 3), p(1, 9), intLit(1, p(1, 11))))))
	})

	expectParse(t, `{ key1: 1, }`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				dictLit(p(1, 1), p(1, 12),
					dictElementLit("key1", p(1, 3), p(1, 7), intLit(1, p(1, 9))))))
	})

	expectParse(t, "a = { key1: 1, key2: \"2\", key3: true }",
		func(p pfn) []ast.Statement {
			return stmts(assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(dictLit(p(1, 5), p(1, 38),
					dictElementLit("key1", p(1, 7), p(1, 11), intLit(1, p(1, 13))),
					dictElementLit("key2", p(1, 16), p(1, 20), stringLit("2", p(1, 22))),
					dictElementLit("key3", p(1, 27), p(1, 31), boolLit(true, p(1, 33))))),
				tokens.Assign,
				p(1, 3)))
		})

	expectParse(t, "a = { key1: 1, key2: \"2\", key3: { k1: `bar`, k2: 4 } }",
		func(p pfn) []ast.Statement {
			return stmts(assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(dictLit(p(1, 5), p(1, 54),
					dictElementLit("key1", p(1, 7), p(1, 11), intLit(1, p(1, 13))),
					dictElementLit("key2", p(1, 16), p(1, 20), stringLit("2", p(1, 22))),
					dictElementLit(
						"key3", p(1, 27), p(1, 31),
						dictLit(p(1, 33), p(1, 52),
							dictElementLit(
								"k1", p(1, 35),
								p(1, 37), stringLit("bar", p(1, 39))),
							dictElementLit(
								"k2", p(1, 46),
								p(1, 48), intLit(4, p(1, 50))))))),
				tokens.Assign,
				p(1, 3)))
		})

	expectParse(t, `
{
	key1: 1,
	key2: "2",
	key3: true
}`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(
			dictLit(p(2, 1), p(6, 1),
				dictElementLit(
					"key1", p(3, 2), p(3, 6), intLit(1, p(3, 8))),
				dictElementLit(
					"key2", p(4, 2), p(4, 6), stringLit("2", p(4, 8))),
				dictElementLit(
					"key3", p(5, 2), p(5, 6), boolLit(true, p(5, 8))))))
	})

	expectParse(t, `
{
	key1: 1,
	key2: "2",
	key3: true,
}`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(
			dictLit(p(2, 1), p(6, 1),
				dictElementLit(
					"key1", p(3, 2), p(3, 6), intLit(1, p(3, 8))),
				dictElementLit(
					"key2", p(4, 2), p(4, 6), stringLit("2", p(4, 8))),
				dictElementLit(
					"key3", p(5, 2), p(5, 6), boolLit(true, p(5, 8))))))
	})

	expectParse(t, `{
key1: 1,
key2: 2,
}`, func(p pfn) []ast.Statement {
		return stmts(exprStmt(
			dictLit(p(1, 1), p(4, 1),
				dictElementLit(
					"key1", p(2, 1), p(2, 5), intLit(1, p(2, 7))),
				dictElementLit(
					"key2", p(3, 1), p(3, 5), intLit(2, p(3, 7))))))
	})
}

func TestParsePrecedence(t *testing.T) {
	t.Parallel()
	expectParseString(t, `a + b + c`, `((a + b) + c)`)
	expectParseString(t, `a + b * c`, `(a + (b * c))`)
	expectParseString(t, `x = 2 * 1 + 3 / 4`, `x = ((2 * 1) + (3 / 4))`)
	expectParseString(t, `a + b in c + d`, `((a + b) in (c + d))`)
	expectParseString(t, `a || b in c`, `(a || (b in c))`)

	// one comparison with a tighter operator on a side, and comparisons joined by && / || or parenthesized:
	// one reading each (P-27), so they parse
	expectParseString(t, `flags & 4 == 0`, `((flags & 4) == 0)`)
	expectParseString(t, `a + 1 < b * 2`, `((a + 1) < (b * 2))`)
	expectParseString(t, `-x > 0`, `((-x) > 0)`)
	expectParseString(t, `a < b && b < c`, `((a < b) && (b < c))`)
	expectParseString(t, `a < b || b == c`, `((a < b) || (b == c))`)
	expectParseString(t, `(a < b) == c`, `(((a < b)) == c)`)
	expectParseString(t, `a == (b < c)`, `(a == ((b < c)))`)
	expectParseString(t, `(x > 0) & (y > 0)`, `(((x > 0)) & ((y > 0)))`)
	expectParseString(t, `(a in xs) == true`, `(((a in xs)) == true)`)
	expectParseString(t, `(a not in xs) == true`, `(((!(a in xs))) == true)`)
	expectParseString(t, `(!x) > 0`, `(((!x)) > 0)`)
	expectParseString(t, `!(x > 0)`, `(!((x > 0)))`)
	expectParseString(t, `y == (!x)`, `(y == ((!x)))`)
	expectParseString(t, `!x && y > 0`, `((!x) && (y > 0))`)
	expectParseString(t, `x := if a < b then c < d else e == f`, `x := (if (a < b) then (c < d) else (e == f))`)
	expectParseString(t, `[a < b, c < d]`, `[(a < b), (c < d)]`)
	expectParseString(t, `f(a < b) < c`, `(f((a < b)) < c)`)
	expectParseString(t, `1..5 == r`, `(1..5 == r)`)

	// the type test is a comparison: tighter than && / ||, looser than arithmetic and `??` on its left; its right
	// operand is a type expression
	expectParseString(t, `x is int`, `(x is int)`)
	expectParseString(t, `x is int | float | undefined`, `(x is int | float | undefined)`)
	expectParseString(t, `x is fin.year_fraction`, `(x is fin.year_fraction)`)
	expectParseString(t, `x + 1 is int`, `((x + 1) is int)`)
	expectParseString(t, `(a ?? b) is int`, `(((a ?? b)) is int)`)
	expectParseString(t, `x.a[0] is string`, `(x.a[0] is string)`)
	expectParseString(t, `x is int && y is string || z is bool`, `(((x is int) && (y is string)) || (z is bool))`)
	expectParseString(t, `!(x is int)`, `(!((x is int)))`)
	expectParseString(t, `(x is int) == true`, `(((x is int)) == true)`)
	expectParseString(t, `(x is int) & y`, `(((x is int)) & y)`)
	expectParseString(t, `if x is int then 1 else 2`, `(if (x is int) then 1 else 2)`)
	expectParseString(t, `[x is int, f(y is bool)]`, `[(x is int), f((y is bool))]`)
}

// A comparison whose operand is an unparenthesized comparison (a chain), or an unparenthesized '!', is a parse
// error (P-27). Comparisons are the precedence-3 set, `not in` included; the error stands at the operator that
// chains, or at the '!'; the hint writes the intended forms from the source text of the operands, or none where
// that text does not fit a hint or the forms are not clear.
func TestParseComparisonChain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		src, msg string
		col      int
		hint     string
	}{
		// one kind of order operator, or == only: the pairs joined by &&
		{`a < b < c`, "comparisons do not chain", 7, "compare each pair: a < b && b < c"},
		{`a <= b < c`, "comparisons do not chain", 8, "compare each pair: a <= b && b < c"},
		{`a > b >= c > d`, "comparisons do not chain", 7, "compare each pair: a > b && b >= c && c > d"},
		{`a == b == c`, "comparisons do not chain", 8, "compare each pair: a == b && b == c"},
		{`x < -1 < f(y, 2)`, "comparisons do not chain", 8, "compare each pair: x < -1 && -1 < f(y, 2)"},
		{`a.b + 1 < c[0] < "d"`, "comparisons do not chain", 16, `compare each pair: a.b + 1 < c[0] && c[0] < "d"`},
		// != only: both spellings
		{`a != b != c`, "comparisons do not chain", 8, "write a != b && b != c, or (a != b) != c"},
		{`a != b != c != d`, "comparisons do not chain", 8, "write a != b && b != c && c != d, or ((a != b) != c) != d"},
		// a mix of ==, != and order: both readings
		{`a < b == c`, "comparisons do not chain", 7, "write a < b && b == c, or (a < b) == c to compare the results"},
		{`a == b != c`, "comparisons do not chain", 8, "write a == b && b != c, or (a == b) != c to compare the results"},
		// order, == or !=, order: the two comparisons' results compared
		{`x > 0 == y > 0`, "comparisons do not chain", 7, "write (x > 0) == (y > 0)"},
		{`a < b != c >= d`, "comparisons do not chain", 7, "write (a < b) != (c >= d)"},
		{`x.n + 1 >= 0 == f(y) < 2`, "comparisons do not chain", 14, "write (x.n + 1 >= 0) == (f(y) < 2)"},
		// any other mix of three or more operators: no hint
		{`a < b == c == d`, "comparisons do not chain", 7, ""},
		{`a == b < c > d`, "comparisons do not chain", 8, ""},
		{`a < b == c`, "comparisons do not chain", 7, "write a < b && b == c, or (a < b) == c to compare the results"},
		{`a > b == c != d`, "comparisons do not chain", 7, ""},
		{`a < b == c < d < e`, "comparisons do not chain", 7, ""},
		// & | ^ inside the chain: each comparison parenthesized
		{`x > 0 & y > 0`, "comparisons do not chain", 11, "parenthesize each comparison: (x > 0) & (y > 0)"},
		{`x == 0 | y == 0`, "comparisons do not chain", 12, "parenthesize each comparison: (x == 0) | (y == 0)"},
		{`x > a + 1 & y > 0`, "comparisons do not chain", 15, "parenthesize each comparison: (x > a + 1) & (y > 0)"},
		{`x > 0 ^ y > 0 & z < 1`, "comparisons do not chain", 11,
			"parenthesize each comparison: (x > 0) ^ (y > 0) & (z < 1)"},
		{`x > 0 & 1 & y > 0`, "comparisons do not chain", 15, ""}, // two operators in one operand: not clear
		{`a < b < c & d > 0`, "comparisons do not chain", 7, ""},  // an operand without one: not clear
		// a side of the split operand is a bare '!': `(!y > 0)` would be the '!' error again
		{`z := x > 0 & !y > 0`, "comparisons do not chain", 17, ""},
		{`x > !a & b > 0`, "comparisons do not chain", 12, ""},
		{`x > 0 & !y + 1 > 0`, "comparisons do not chain", 16, "parenthesize each comparison: (x > 0) & (!y + 1 > 0)"},
		// a chain through in / not in: each in comparison parenthesized, compared with == / !=
		{`a in xs == true`, "comparisons do not chain", 9, "parenthesize: (a in xs) == true"},
		{`1 not in [2] == true`, "comparisons do not chain", 14, "parenthesize: (1 not in [2]) == true"},
		{`true == a in xs`, "comparisons do not chain", 11, "parenthesize: true == (a in xs)"},
		{`a == b in xs`, "comparisons do not chain", 8, "parenthesize: a == (b in xs)"},
		{`a in xs != b not in ys`, "comparisons do not chain", 9, "parenthesize: (a in xs) != (b not in ys)"},
		{`a in xs == b in ys`, "comparisons do not chain", 9, "parenthesize: (a in xs) == (b in ys)"},
		{`x > 0 == a in xs`, "comparisons do not chain", 7, "parenthesize: (x > 0) == (a in xs)"},
		// no single reading: two in comparisons sharing an operand, in next to an order comparison, other mixes
		{`a not in b not in c`, "comparisons do not chain", 12, ""},
		{`a in b in c`, "comparisons do not chain", 8, ""},
		{`a in xs < b`, "comparisons do not chain", 9, ""},
		{`a < b in xs`, "comparisons do not chain", 7, ""},
		{`a in xs == true == b`, "comparisons do not chain", 9, ""},
		{`a in xs == b in ys == true`, "comparisons do not chain", 9, ""},
		// a chain inside a larger expression, a call argument, an f-string
		{`ok := a && b < c < d`, "comparisons do not chain", 18, "compare each pair: b < c && c < d"},
		{`f(a < b < c)`, "comparisons do not chain", 9, "compare each pair: a < b && b < c"},
		// the source text too long, or an operand on more than one line: no hint (no stand-in names)
		{`aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa < bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb < c`,
			"comparisons do not chain", 85, ""},
		{"a < f(b,\nc) < d", "comparisons do not chain", 4, ""},
		{"a < b <\nc", "comparisons do not chain", 7, "compare each pair: a < b && b < c"},
		// a '!' operand in a chain: the chain, no hint
		{`!a < b < c`, "comparisons do not chain", 8, ""},

		// an unparenthesized '!' operand: both readings, or the negation parenthesized on the right
		{`!x > 0`, "a '!' operand of a comparison takes parentheses", 1, "write !(x > 0), or (!x) > 0 to compare the negation"},
		{`!x == y`, "a '!' operand of a comparison takes parentheses", 1, "write !(x == y), or (!x) == y to compare the negation"},
		{`!x in xs`, "a '!' operand of a comparison takes parentheses", 1, "write !(x in xs), or (!x) in xs to compare the negation"},
		{`!x not in xs`, "a '!' operand of a comparison takes parentheses", 1,
			"write !(x not in xs), or (!x) not in xs to compare the negation"},
		{`!f(x) <= n + 1`, "a '!' operand of a comparison takes parentheses", 1,
			"write !(f(x) <= n + 1), or (!f(x)) <= n + 1 to compare the negation"},
		{`!x == !y`, "a '!' operand of a comparison takes parentheses", 1,
			"write !(x == (!y)), or (!x) == (!y) to compare the negation"},
		{`y == !x`, "a '!' operand of a comparison takes parentheses", 6, "write y == (!x)"},
		{`y not in !x`, "a '!' operand of a comparison takes parentheses", 10, "write y not in (!x)"},
		{`!!x > 0`, "a '!' operand of a comparison takes parentheses", 1, ""}, // three readings
		{`!aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa > bbbbbbbbbbbbbbbbbbbbbbbbbbb`,
			"a '!' operand of a comparison takes parentheses", 1, ""},

		// the type test is a comparison: it chains with none, and a '!' operand takes parentheses
		{`x is int is bool`, "comparisons do not chain", 10, "parenthesize: (x is int) is bool"},
		{`x is int == true`, "comparisons do not chain", 10, "parenthesize: (x is int) == true"},
		{`true == x is int`, "comparisons do not chain", 11, "parenthesize: true == (x is int)"},
		{`x is int != y in xs`, "comparisons do not chain", 10, "parenthesize: (x is int) != (y in xs)"},
		{`x < y is bool`, "comparisons do not chain", 7, ""}, // neither reading is a question worth asking
		{`!x is int`, "a '!' operand of a comparison takes parentheses", 1, "write !(x is int)"},
		// the right operand is a type, ended by its last name: an operator after it takes parentheses
		{`x is int & y`, "a type test is an operand of '&' only in parentheses", 10, ""}, // `(x is int) & y > 0` is no fix
		{`x is int ^ y > 0`, "a type test is an operand of '^' only in parentheses", 10, ""},
		{`x is int + 1`, "a type test is an operand of '+' only in parentheses", 10, "parenthesize the type test: (x is int)"},
		{`x is int ?? false`, "a type test is an operand of '??' only in parentheses", 10, "parenthesize the type test: (x is int)"},
		{`x is int..y`, "a type test is an operand of '..' only in parentheses", 9, "parenthesize the type test: (x is int)"},
		{`a == x is int + 1`, "a type test is an operand of '+' only in parentheses", 15, ""}, // the chain is to fix first
		{`a ?? b is int`, "'??' next to '&&', '||', a comparison or '..' takes parentheses", 3, "parenthesize: (a ?? b) is int"},
		// no 'is not'; a value is no type
		{`x is not int`, "there is no 'is not': a type test is negated with '!'", 6, "write !(x is int)"},
		{`a + 1 is not int`, "there is no 'is not': a type test is negated with '!'", 10, "write !(a + 1 is int)"},
		{`a && b is not int`, "there is no 'is not': a type test is negated with '!'", 11, "write !(b is int)"},
		{`!a is not int`, "there is no 'is not': a type test is negated with '!'", 7, ""}, // `!(!a is int)` is the '!' error
		{`x is 1`, "expected type name, found 1", 6, "'is' tests a type (x is int): compare a value with =="},
		{`x is "a"`, `expected type name, found "a"`, 6, "'is' tests a type (x is int): compare a value with =="},
		{`x is true`, `expected type name, found 'true'`, 6, "'is' tests a type (x is int): compare a value with =="},
		{`x is "int"`, `expected type name, found "int"`, 6, "write x is int"},
		{`x is (int | float)`, `expected type name, found '('`, 6, "write x is int | float: a type expression takes no parentheses"},
		{`a.b + 1 is (fs.file)`, `expected type name, found '('`, 12, "write a.b + 1 is fs.file: a type expression takes no parentheses"},
		{`x is (int | int)`, `expected type name, found '('`, 6, ""}, // the names would be refused as a type
		{`a < x is (int)`, `expected type name, found '('`, 10, ""},  // the test would be a chain
		{`x is func`, `expected type name, found 'func'`, 6, ""},
		{`x is []`, `expected type name, found '['`, 6, ""},
		// a '|' in the type may have meant the operator: no chain hint that keeps it in the type
		{`x is int | y > 0`, "comparisons do not chain", 14, ""},
		// a '?' in a '!' operand's type: `!(x is ?int)` is refused again
		{`!x is ?int`, "a '!' operand of a comparison takes parentheses", 1, ""},
		// a keyword after '.' is read as a key
		{`r.is`, "expected selector, found 'is'", 3, `a keyword is no selector: write r["is"]`},
		{`f(a).b.?in`, "expected selector, found 'in'", 9, `a keyword is no selector: write f(a).b[?"in"]`},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		require.Error(t, err, tc.src)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), tc.src)
		require.Equal(t, tc.msg, pe.Msg, tc.src)
		require.Equal(t, tc.col, pe.Pos.Column, tc.src)
		require.Equal(t, tc.hint, pe.Hint, tc.src)
		if tc.hint != "" {
			require.NoError(t, hint.CheckStyle(tc.hint), tc.src)
		}
	}

	// the hint's spellings parse: the forms it writes are one reading each
	for _, src := range []string{
		`a < b && b < c`, `a != b && b != c && c != d`, `((a != b) != c) != d`, `(x > 0) == (y > 0)`,
		`(a < b) != (c >= d)`, `(x.n + 1 >= 0) == (f(y) < 2)`,
		`(x > 0) ^ (y > 0) & (z < 1)`, `(1 not in [2]) == true`, `true == (a in xs)`, `a == (b in xs)`,
		`(a in xs) != (b not in ys)`, `(x > 0) == (a in xs)`, `(x > 0) & (!y + 1 > 0)`, `b < c && c < d`,
		`!(x not in xs)`, `(!x) not in xs`, `!(x == (!y))`, `(!x) == (!y)`, `y not in (!x)`, `!(f(x) <= n + 1)`,
		`(x is int) is bool`, `(x is int) == true`, `true == (x is int)`, `(x is int) != (y in xs)`, `(a ?? b) is int`,
		`!(x is int)`, `(x is int) & y`, `(x is int) + 1`, `(x is int) ?? false`, `(x is int)..y`, `a == (x is int)`,
		`!(a + 1 is int)`, `x is int`, `x is int | float`, `a.b + 1 is fs.file`, `r["is"]`, `f(a).b[?"in"]`,
	} {
		_, err := parseSource("test", []byte(src), nil)
		require.NoError(t, err, src)
	}
}

// The absence fallback a ?? b binds looser than arithmetic and chains left to right. Next to `&&`, `||` or a
// comparison it takes parentheses (P-27): unparenthesized, the mix is a parse error at the '??', and the hint writes
// the '??' parenthesized from the source text, or none where the expression has two mixes or the text does not fit.
// `x ??= v` is refused with the hint `write x ?= v`.
func TestParseFallback(t *testing.T) {
	t.Parallel()
	expectParseString(t, `a ?? b`, `(a ?? b)`)
	expectParseString(t, `a ?? b ?? c`, `((a ?? b) ?? c)`)
	expectParseString(t, `a ?? b + 1`, `(a ?? (b + 1))`)
	expectParseString(t, `a * 2 ?? b | c`, `((a * 2) ?? (b | c))`)
	expectParseString(t, `-a ?? !b`, `((-a) ?? (!b))`)
	expectParseString(t, `d.?k ?? x[?0] ?? 1`, `((d.?k ?? x[?0]) ?? 1)`)
	expectParseString(t, `(a ?? b) || c`, `(((a ?? b)) || c)`)
	expectParseString(t, `a ?? (b || c)`, `(a ?? ((b || c)))`)
	expectParseString(t, `(a ?? 0) > 5`, `(((a ?? 0)) > 5)`)
	expectParseString(t, `a == (b ?? c)`, `(a == ((b ?? c)))`)
	expectParseString(t, `x := if a ?? b then c else d`, `x := (if (a ?? b) then c else d)`)
	expectParseString(t, `f(a ?? b, c ?? d)`, `f((a ?? b), (c ?? d))`)
	expectParseString(t, `[a ?? b, (c || d) ?? e]`, `[(a ?? b), (((c || d)) ?? e)]`)

	const msg = "'??' next to '&&', '||', a comparison or '..' takes parentheses"
	for _, tc := range []struct {
		src  string
		col  int
		hint string
	}{
		// the '??' on the left, on the right; && / || / each comparison; not in: the '??' parenthesized
		{`a ?? b || c`, 3, "parenthesize: (a ?? b) || c"},
		{`a ?? b && c`, 3, "parenthesize: (a ?? b) && c"},
		{`a || b ?? c`, 8, "parenthesize: a || (b ?? c)"},
		{`a && b ?? c`, 8, "parenthesize: a && (b ?? c)"},
		{`d.?n ?? 0 > 5`, 6, "parenthesize: (d.?n ?? 0) > 5"},
		{`a ?? b == c`, 3, "parenthesize: (a ?? b) == c"},
		{`a == b ?? c`, 8, "parenthesize: a == (b ?? c)"},
		{`a != b ?? c`, 8, "parenthesize: a != (b ?? c)"},
		{`a <= b ?? c`, 8, "parenthesize: a <= (b ?? c)"},
		{`x in xs ?? d`, 9, "parenthesize: x in (xs ?? d)"},
		{`a ?? b in xs`, 3, "parenthesize: (a ?? b) in xs"},
		{`a not in xs ?? ys`, 13, "parenthesize: a not in (xs ?? ys)"},
		{`a ?? b not in xs`, 3, "parenthesize: (a ?? b) not in xs"},
		{`a ?? b && c not in xs`, 3, "parenthesize: (a ?? b) && c not in xs"},
		// '??' on both sides: each parenthesized
		{`a ?? b && c ?? d`, 3, "parenthesize: (a ?? b) && (c ?? d)"},
		// a chain is parenthesized whole
		{`a ?? b ?? c || d`, 8, "parenthesize: (a ?? b ?? c) || d"},
		{`a || b ?? c ?? d`, 13, "parenthesize: a || (b ?? c ?? d)"},
		// operands with tighter operators, calls, selectors, a '!'
		{`f(x) ?? y + 1 > g(z)`, 6, "parenthesize: (f(x) ?? y + 1) > g(z)"},
		{`r.a + 1 ?? 0 >= n`, 9, "parenthesize: (r.a + 1 ?? 0) >= n"},
		{`a ?? !b == c`, 3, "parenthesize: (a ?? !b) == c"},
		{`c == !a ?? b`, 9, "parenthesize: c == (!a ?? b)"},
		// inside a larger expression (the operator stays where it is), a call argument, a declaration
		{`a ?? b && c || d`, 3, "parenthesize: (a ?? b) && c"},
		{`p || a ?? b && c`, 8, "parenthesize: (a ?? b) && c"},
		{`ok := a ?? b || c`, 9, "parenthesize: (a ?? b) || c"},
		{`f(a ?? b || c)`, 5, "parenthesize: (a ?? b) || c"},
		// no hint: two mixes in one expression, the text too long
		{`a ?? b > 0 && c ?? d > 0`, 3, ""},
		{`a ?? b && c || d ?? e`, 18, ""},
		{`aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa ?? bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb || c`, 42, ""},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		require.Error(t, err, tc.src)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), tc.src)
		require.Equal(t, msg, pe.Msg, tc.src)
		require.Equal(t, tc.col, pe.Pos.Column, tc.src)
		require.Equal(t, tc.hint, pe.Hint, tc.src)
		if tc.hint != "" {
			require.NoError(t, hint.CheckStyle(tc.hint), tc.src)
			// the hint's spelling parses, also in place of the expression it rewrites
			spelling := strings.TrimPrefix(tc.hint, "parenthesize: ")
			_, err := parseSource("test", []byte(spelling), nil)
			require.NoError(t, err, spelling)
		}
	}

	// a comparison error beside a '??' operand: no hint, since one written from it would mix again
	for _, tc := range []struct{ src, msg string }{
		{`a < b < c ?? d`, "comparisons do not chain"},
		{`!x > a ?? b`, "a '!' operand of a comparison takes parentheses"},
		{`a ?? b == !x`, "a '!' operand of a comparison takes parentheses"},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), tc.src)
		require.Equal(t, tc.msg, pe.Msg, tc.src)
		require.Equal(t, "", pe.Hint, tc.src)
	}

	// `x ??= v` is refused: the conditional assignment is spelled `x ?= v`, and the hint writes it from the source
	for _, tc := range []struct {
		src  string
		col  int
		hint string
	}{
		{`x ??= 1`, 3, "write x ?= 1"},
		{`d.k ??= 1`, 5, "write d.k ?= 1"},
		{`d[k] ??= f(1, 2)`, 6, "write d[k] ?= f(1, 2)"},
		{`r.a.b ??= x ?? 0`, 7, "write r.a.b ?= x ?? 0"},
		{"x ??= aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", 3, ""},
	} {
		_, err := parseSource("test", []byte(tc.src), nil)
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), tc.src)
		require.Equal(t, "there is no '??=' operator", pe.Msg, tc.src)
		require.Equal(t, tc.col, pe.Pos.Column, tc.src)
		require.Equal(t, tc.hint, pe.Hint, tc.src)
		if tc.hint != "" {
			require.NoError(t, hint.CheckStyle(tc.hint), tc.src)
			spelling := strings.TrimPrefix(tc.hint, "write ")
			_, err := parseSource("test", []byte(spelling), nil)
			require.NoError(t, err, spelling)
		}
	}
}

func TestParseSelector(t *testing.T) {
	t.Parallel()
	expectParse(t, "a.b", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				selectorExpr(
					ident("a", p(1, 1)),
					stringLit("b", p(1, 3)))))
	})

	expectParse(t, "a.b.c", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				selectorExpr(
					selectorExpr(
						ident("a", p(1, 1)),
						stringLit("b", p(1, 3))),
					stringLit("c", p(1, 5)))))
	})

	expectParse(t, "{k1:1}.k1", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				selectorExpr(
					dictLit(
						p(1, 1), p(1, 6),
						dictElementLit(
							"k1", p(1, 2), p(1, 4), intLit(1, p(1, 5)))),
					stringLit("k1", p(1, 8)))))

	})
	expectParse(t, "{k1:{v1:1}}.k1.v1", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				selectorExpr(
					selectorExpr(
						dictLit(
							p(1, 1), p(1, 11),
							dictElementLit("k1", p(1, 2), p(1, 4),
								dictLit(p(1, 5), p(1, 10),
									dictElementLit(
										"v1", p(1, 6),
										p(1, 8), intLit(1, p(1, 9)))))),
						stringLit("k1", p(1, 13))),
					stringLit("v1", p(1, 16)))))
	})

	expectParse(t, "a.b = 4", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					selectorExpr(
						ident("a", p(1, 1)),
						stringLit("b", p(1, 3)))),
				exprs(intLit(4, p(1, 7))),
				tokens.Assign, p(1, 5)))
	})

	expectParse(t, "a.b.c = 4", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					selectorExpr(
						selectorExpr(
							ident("a", p(1, 1)),
							stringLit("b", p(1, 3))),
						stringLit("c", p(1, 5)))),
				exprs(intLit(4, p(1, 9))),
				tokens.Assign, p(1, 7)))
	})

	expectParse(t, "a.b.c = 4 + 5", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					selectorExpr(
						selectorExpr(
							ident("a", p(1, 1)),
							stringLit("b", p(1, 3))),
						stringLit("c", p(1, 5)))),
				exprs(
					binaryExpr(
						intLit(4, p(1, 9)),
						intLit(5, p(1, 13)),
						tokens.Add,
						p(1, 11))),
				tokens.Assign, p(1, 7)))
	})

	expectParse(t, "a[0].c = 4", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					selectorExpr(
						indexExpr(
							ident("a", p(1, 1)),
							intLit(0, p(1, 3)),
							p(1, 2), p(1, 4)),
						stringLit("c", p(1, 6)))),
				exprs(intLit(4, p(1, 10))),
				tokens.Assign, p(1, 8)))
	})

	expectParse(t, "a.b[0].c = 4", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					selectorExpr(
						indexExpr(
							selectorExpr(
								ident("a", p(1, 1)),
								stringLit("b", p(1, 3))),
							intLit(0, p(1, 5)),
							p(1, 4), p(1, 6)),
						stringLit("c", p(1, 8)))),
				exprs(intLit(4, p(1, 12))),
				tokens.Assign, p(1, 10)))
	})

	expectParse(t, "a.b[0][2].c = 4", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					selectorExpr(
						indexExpr(
							indexExpr(
								selectorExpr(
									ident("a", p(1, 1)),
									stringLit("b", p(1, 3))),
								intLit(0, p(1, 5)),
								p(1, 4), p(1, 6)),
							intLit(2, p(1, 8)),
							p(1, 7), p(1, 9)),
						stringLit("c", p(1, 11)))),
				exprs(intLit(4, p(1, 15))),
				tokens.Assign, p(1, 13)))
	})

	expectParse(t, `a.b["key1"][2].c = 4`, func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					selectorExpr(
						indexExpr(
							indexExpr(
								selectorExpr(
									ident("a", p(1, 1)),
									stringLit("b", p(1, 3))),
								stringLit("key1", p(1, 5)),
								p(1, 4), p(1, 11)),
							intLit(2, p(1, 13)),
							p(1, 12), p(1, 14)),
						stringLit("c", p(1, 16)))),
				exprs(intLit(4, p(1, 20))),
				tokens.Assign, p(1, 18)))
	})

	expectParse(t, "a[0].b[2].c = 4", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(
					selectorExpr(
						indexExpr(
							selectorExpr(
								indexExpr(
									ident("a", p(1, 1)),
									intLit(0, p(1, 3)),
									p(1, 2), p(1, 4)),
								stringLit("b", p(1, 6))),
							intLit(2, p(1, 8)),
							p(1, 7), p(1, 9)),
						stringLit("c", p(1, 11)))),
				exprs(intLit(4, p(1, 15))),
				tokens.Assign, p(1, 13)))
	})

	expectParseError(t, `a.(b.c)`)
}

func TestParseSemicolon(t *testing.T) {
	t.Parallel()
	expectParse(t, "1", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(intLit(1, p(1, 1))))
	})

	expectParse(t, "1;", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(intLit(1, p(1, 1))))
	})

	expectParse(t, "1;;", func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(intLit(1, p(1, 1))),
			emptyStmt(false, p(1, 3)))
	})

	expectParse(t, `1
`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(intLit(1, p(1, 1))))
	})

	expectParse(t, `1
;`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(intLit(1, p(1, 1))),
			emptyStmt(false, p(2, 1)))
	})

	expectParse(t, `1;
;`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(intLit(1, p(1, 1))),
			emptyStmt(false, p(2, 1)))
	})
}

func TestParseMultilineSelectorContinuation(t *testing.T) {
	t.Parallel()
	actual, err := parseSource("test", []byte(`x := [1, 2, 3]
   .sort()
   .sum()`), nil)
	require.NoError(t, err)
	require.Equal(t, "x := [1, 2, 3].sort().sum()", actual.String())

	actual, err = parseSource("test", []byte(`result := [1, 2, 3, 4]
  .filter(x => x % 2 == 0)
  .map(x => x * x)
  .sum()`), nil)
	require.NoError(t, err)
	require.Equal(t, "result := [1, 2, 3, 4].filter(func(x) {return ((x % 2) == 0)}).map(func(x) {return (x * x)}).sum()", actual.String())
}

func TestParseString(t *testing.T) {
	t.Parallel()
	expectParse(t, `a = "foo\nbar"`, func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(stringLit("foo\nbar", p(1, 5))),
				tokens.Assign,
				p(1, 3)))
	})

	expectParse(t, "a = `raw string`", func(p pfn) []ast.Statement {
		return stmts(
			assignStmt(
				exprs(ident("a", p(1, 1))),
				exprs(stringLit("raw string", p(1, 5))),
				tokens.Assign,
				p(1, 3)))
	})
}

func TestParseInt(t *testing.T) {
	t.Parallel()
	testCases := []string{
		// All valid digits
		"1234567890",
		"0b10",
		"0o12345670",
		"0x123456789abcdef0",
		"0x123456789ABCDEF0",

		// Alternative base prefixes
		"0B10",
		"0O10",
		"0X10",

		// Invalid digits
		"0b2",
		"08",
		"0o8",
		"1a",
		"0xg",

		// A decimal integer of two or more digits starting with 0 is refused (no legacy octal); 0 stays
		"0",
		"010",
		"00",
		"09",
		"0_7",
		"0010",

		// Range errors
		"9223372036854775807",
		"9223372036854775808", // invalid: range error

		// Examples from specification (https://go.dev/ref/spec#Integer_literals)
		"42",
		"4_2",
		"0600",
		"0_600",
		"0o600",
		"0O600", // second character is capital letter 'O'
		"0xBadFace",
		"0xBad_Face",
		"0x_67_7a_2f_cc_40_c6",
		"170141183460469231731687303715884105727",
		"170_141183_460469_231731_687303_715884_105727",
		"42_",        // invalid: _ must separate successive digits
		"4__2",       // invalid: only one _ at a time
		"0_xBadFace", // invalid: _ must separate successive digits
	}

	for _, num := range testCases {
		t.Run(num, func(t *testing.T) {
			expected, err := strconv.ParseInt(num, 0, 64)
			leadingZero := len(num) > 1 && num[0] == '0' && !strings.ContainsRune("xXoObB", rune(num[1])) &&
				len(strings.ReplaceAll(num, "_", "")) > 1
			if err == nil && !leadingZero {
				expectParse(t, num, func(p pfn) []ast.Statement {
					return stmts(exprStmt(intLit(expected, p(1, 1))))
				})
			} else {
				expectParseError(t, num)
			}
		})
	}
}

func TestParseFloat(t *testing.T) {
	t.Parallel()
	testCases := []string{
		// Different placements of decimal point
		".0",
		"0.",
		"0.0",
		"00.0",
		"00.00",
		"0.0.0",
		// "0..0" is deliberately not covered here: it's no longer an invalid float, it's a valid range expression
		// (0..0) — see TestParseRange.

		// Ignoring leading zeros
		"010.0",
		"00010.0",
		"08.0",
		"0a.0", // ivalid: hex character

		// Exponents
		"1e1",
		"1E1",
		"1e1.1",
		"1e+1",
		"1e-1",
		"1e+-1",
		"0x1p1",
		"0x10p1",

		// Examples from language specifcation (https://go.dev/ref/spec#Floating-point_literals)
		"0.",
		"72.40",
		"072.40", // == 72.40
		"2.71828",
		"6.67428e-11",
		"1E6",
		".25",
		".12345E+5",
		"1_5.",        // == 15.0
		"0.15e+0_2",   // == 15.0
		"0x1p-2",      // == 0.25
		"0X.8p-0",     // == 0.5
		"0X_1FFFP-16", // == 0.1249847412109375
		"0x.p1",       // invalid: mantissa has no digits
		"1p-2",        // invalid: p exponent requires hexadecimal mantissa
		"0x1.5e-2",    // invalid: hexadecimal mantissa requires p exponent
		"1_.5",        // invalid: _ must separate successive digits
		"1.5_e1",      // invalid: _ must separate successive digits
		"1.5e_1",      // invalid: _ must separate successive digits
		"1.5e1_",      // invalid: _ must separate successive digits
	}

	for _, num := range testCases {
		t.Run(num, func(t *testing.T) {
			expected, err := strconv.ParseFloat(num, 64)
			if err == nil {
				expectParse(t, num, func(p pfn) []ast.Statement {
					return stmts(exprStmt(floatLit(expected, p(1, 1))))
				})
			} else {
				expectParseError(t, num)
			}
		})
	}
}

// After an integer's digits, a '.' followed by a letter or '_' is a member access, not a decimal point:
// 30.seconds() calls a member of the int 30. So Go's 1.e+0, 0x2.p10 and 0x1.Fp+0 are not float literals here (write
// 1e+0, 0x2p10, 0x1.Fp+0 with a digit after the point), and 1._5 reads the member _5.
func TestParseMemberOnIntLiteral(t *testing.T) {
	t.Parallel()
	expectParse(t, "30.seconds()", func(p pfn) []ast.Statement {
		return stmts(exprStmt(methodCallExpr(intLit(30, p(1, 1)), "seconds", p(1, 4), p(1, 11), p(1, 12), pos.NoPos)))
	})
	for _, src := range []string{"1.e5", "0x2.p10", "1._5"} {
		expectParse(t, src, func(p pfn) []ast.Statement {
			dot := 0
			for i, c := range src {
				if c == '.' {
					dot = i
					break
				}
			}
			n, _ := strconv.ParseInt(src[:dot], 0, 64)
			return stmts(exprStmt(selectorExpr(intLit(n, p(1, 1)), stringLit(src[dot+1:], p(1, dot+2)))))
		})
	}
	expectParse(t, "1.5", func(p pfn) []ast.Statement { return stmts(exprStmt(floatLit(1.5, p(1, 1)))) })
	expectParse(t, "30.", func(p pfn) []ast.Statement { return stmts(exprStmt(floatLit(30, p(1, 1)))) })
}

func TestMismatchBrace(t *testing.T) {
	t.Parallel()
	expectParseError(t, `
io := import("io")
out := 0
if 3 == 1 {
	out = 1
}
} else {
	out = 2
}
io.print(out)
	`)
}

func TestParseNumberExpressions(t *testing.T) {
	t.Parallel()
	expectParse(t, `0x15e+2`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				binaryExpr(
					intLit(0x15e, p(1, 1)),
					intLit(2, p(1, 7)),
					tokens.Add,
					p(1, 6))))
	})

	expectParse(t, `0-_42`, func(p pfn) []ast.Statement {
		return stmts(
			exprStmt(
				binaryExpr(
					intLit(0, p(1, 1)),
					ident("_42", p(1, 3)),
					tokens.Sub,
					p(1, 2))))
	})
}

func TestIdentListString(t *testing.T) {
	t.Parallel()
	identListVar := &expression.Identifiers{
		List: []*expression.Identifier{
			{Name: "a"},
			{Name: "b"},
			{Name: "c"},
		},
		VarArgs: true,
	}

	expectedVar := "(a, b, ...c)"
	if str := identListVar.String(); str != expectedVar {
		t.Fatalf("expected string of %#v to be %s, got %s",
			identListVar, expectedVar, str)
	}

	identList := &expression.Identifiers{
		List: []*expression.Identifier{
			{Name: "a"},
			{Name: "b"},
			{Name: "c"},
		},
		VarArgs: false,
	}

	expected := "(a, b, c)"
	if str := identList.String(); str != expected {
		t.Fatalf("expected string of %#v to be %s, got %s",
			identList, expected, str)
	}
}

func TestScanner_NoSemicolonBeforeSelector(t *testing.T) {
	input := "a\n  .b"
	testFile := testFileSet.AddFile("test", -1, len(input))

	s := parser.NewScanner(
		testFile,
		[]byte(input),
		func(_ ast.SourceFilePos, msg string) { require.Fail(t, msg) },
		0,
	)

	tok, _, _ := s.Scan()
	require.Equal(t, token.Token(tokens.Ident), tok)

	tok, _, _ = s.Scan()
	require.Equal(t, token.Token(tokens.Period), tok)

	tok, _, _ = s.Scan()
	require.Equal(t, token.Token(tokens.Ident), tok)
}

// A line starting with '.' continues the chain of the line before (`.b`, `.?b`, `.(b)`, `..b`), a line starting with
// '...' never does: it is a statement of its own (`...rest := v`).
func TestScanner_LineContinuation(t *testing.T) {
	for input, want := range map[string][]token.Token{
		"a\n  .b":    {tokens.Ident, tokens.Period, tokens.Ident, tokens.Semicolon},
		"a\n.?b":     {tokens.Ident, tokens.Period, tokens.Question, tokens.Ident, tokens.Semicolon},
		"a\n.(b)":    {tokens.Ident, tokens.Period, tokens.LParen, tokens.Ident, tokens.RParen, tokens.Semicolon},
		"a\n..b":     {tokens.Ident, tokens.DotDot, tokens.Ident, tokens.Semicolon},
		"a\n...b":    {tokens.Ident, tokens.Semicolon, tokens.Ellipsis, tokens.Ident, tokens.Semicolon},
		"f()\n...b":  {tokens.Ident, tokens.LParen, tokens.RParen, tokens.Semicolon, tokens.Ellipsis, tokens.Ident, tokens.Semicolon},
		"1\n \t...b": {tokens.Int, tokens.Semicolon, tokens.Ellipsis, tokens.Ident, tokens.Semicolon},
	} {
		testFile := testFileSet.AddFile("test", -1, len(input))
		s := parser.NewScanner(testFile, []byte(input), func(_ ast.SourceFilePos, msg string) { require.Fail(t, msg) }, 0)
		for _, w := range want {
			tok, _, _ := s.Scan()
			require.Equal(t, w, tok, input)
		}
	}

	// the statements a leading '...' starts are their own
	expectParseString(t, "x := 1\n...r := v", "x := 1; ...r := v")
	expectParseString(t, "f()\n...r := v", "f(); ...r := v")
	expectParseString(t, "n()\n..._ := v", "n(); ..._ := v")
	expectParseString(t, "x := a\n  .(b, ?c)\n  .len()", "x := a.(b, ?c).len()")
	expectParseString(t, "x := a\n  .(b)\n  .(c)", "x := a.(b).(c)")
}

// A key list x[k1, ?k2, …]: two or more items, or one item and a comma (x[k,]), each a key or a list of keys (lo..hi
// a range), each optionally marked '?'; one item without the comma is the single index x[k]. The name form
// x.(a, ?b): one selector name or more. The subset access x@(k1, ?k2): the items of a key list, in parentheses.
func TestParseKeyList(t *testing.T) {
	t.Parallel()
	expectParse(t, "a[1, ?b, 2..4]", func(p pfn) []ast.Statement {
		return stmts(exprStmt(&expression.IndexList{
			Expr:   ident("a", p(1, 1)),
			LBrack: p(1, 2),
			Items: []expression.KeyItem{
				{Key: intLit(1, p(1, 3))},
				{Key: ident("b", p(1, 7)), Soft: true},
				{Key: &expression.Range{Low: intLit(2, p(1, 10)), High: intLit(4, p(1, 13))}},
			},
			RBrack: p(1, 14),
		}))
	})
	expectParse(t, "a[?1,]", func(p pfn) []ast.Statement {
		return stmts(exprStmt(&expression.IndexList{
			Expr:   ident("a", p(1, 1)),
			LBrack: p(1, 2),
			Items:  []expression.KeyItem{{Key: intLit(1, p(1, 4)), Soft: true}},
			RBrack: p(1, 6),
		}))
	})
	expectParse(t, "a.(x, ?y)", func(p pfn) []ast.Statement {
		return stmts(exprStmt(&expression.NameList{
			Expr:   ident("a", p(1, 1)),
			LParen: p(1, 3),
			Names: []expression.NameItem{
				{Name: "x", NamePos: p(1, 4)},
				{Name: "y", NamePos: p(1, 8), Soft: true},
			},
			RParen: p(1, 9),
		}))
	})
	// a key list and a name form as the target of an assignment: the multi-write (the compiler refuses every
	// operator but '=', and a '?' on an item)
	expectParseString(t, `a[0, k, 1..3] = v`, `a[0, k, 1..3] = v`)
	expectParseString(t, `a.(x, y) = [1, 2]`, `a.(x, y) = [1, 2]`)
	expectParseString(t, `a[0,] = [1]`, `a[0,] = [1]`)
	expectParseString(t, `a[0,] += v`, `a[0,] += v`)
	expectParseString(t, `a[[0, 1]] = v`, `a[[0, 1]] = v`)
	expectParseString(t, `a[0, 1] += v`, `a[0, 1] += v`)
	expectParseString(t, `a[?0, 1] = v`, `a[?0, 1] = v`)
	expectParseString(t, `a.(x, ?y) ?= v`, `a.(x, ?y) ?= v`)
	expectParseString(t, `a[0, 1]++`, `a[0, 1]++`)
	// the subset access: '@' and the items of a key list in parentheses, one item or more
	expectParse(t, "a@(?1)", func(p pfn) []ast.Statement {
		return stmts(exprStmt(&expression.IndexList{
			Expr:   ident("a", p(1, 1)),
			At:     p(1, 2),
			Subset: true,
			LBrack: p(1, 3),
			Items:  []expression.KeyItem{{Key: intLit(1, p(1, 5)), Soft: true}},
			RBrack: p(1, 6),
		}))
	})
	// the forms followed by a call: the call applies to what the form answers; x.f(a, b) stays a member call
	expectParse(t, "a.(x)(1)", func(p pfn) []ast.Statement {
		nl := &expression.NameList{Expr: ident("a", p(1, 1)), LParen: p(1, 3), Names: []expression.NameItem{{Name: "x", NamePos: p(1, 4)}}, RParen: p(1, 5)}
		return stmts(exprStmt(callExpr(nl, p(1, 6), p(1, 8), pos.NoPos, intLit(1, p(1, 7)))))
	})
	expectParse(t, "a@(x)(1)", func(p pfn) []ast.Statement {
		sub := &expression.IndexList{Expr: ident("a", p(1, 1)), At: p(1, 2), Subset: true, LBrack: p(1, 3),
			Items: []expression.KeyItem{{Key: ident("x", p(1, 4))}}, RBrack: p(1, 5)}
		return stmts(exprStmt(callExpr(sub, p(1, 6), p(1, 8), pos.NoPos, intLit(1, p(1, 7)))))
	})
	expectParse(t, "a.f(x, y)", func(p pfn) []ast.Statement {
		return stmts(exprStmt(methodCallExpr(ident("a", p(1, 1)), "f", p(1, 3), p(1, 4), p(1, 9), pos.NoPos, ident("x", p(1, 5)), ident("y", p(1, 8)))))
	})

	for src, want := range map[string]string{
		"a[1, 2]":                     "a[1, 2]",
		"a[?1, 2, ?x]":                "a[?1, 2, ?x]",
		"a[0, 1..3, [4]]":             "a[0, 1..3, [4]]",
		"a[?ks]":                      "a[?ks]",
		"a[[1, 2]]":                   "a[[1, 2]]",
		"a[1, 2,]":                    "a[1, 2]",
		"a[1]":                        "a[1]",  // one key: the single read
		"a[1,]":                       "a[1,]", // one key and a comma: a key list of one
		"a[?1,]":                      "a[?1,]",
		"a[ks,]":                      "a[ks,]",
		"a[1,\n]":                     "a[1,]",
		"_[_,]":                       "_[_,]",
		"a[1,][0]":                    "a[1,][0]",
		"a@(1)":                       "a@(1)", // one key: still a subset
		"a@(1,)":                      "a@(1)",
		"a@(?1, 2..4, ks)":            "a@(?1, 2..4, ks)",
		"a@(1,\n  2\n)":               "a@(1, 2)",
		"a@(1,\n  2,\n)":              "a@(1, 2)",
		"a @ (1)":                     "a@(1)",
		"a@(0, 1).len()":              "a@(0, 1).len()",
		"x.y@(0)":                     "x.y@(0)",
		"f()@(0)[1]":                  "f()@(0)[1]",
		"a@(0)@(0)":                   "a@(0)@(0)",
		"_@(_, 0)":                    "_@(_, 0)",
		"_@(_)":                       "_@(_)",
		"a@((if c then 1 else 2))":    "a@(((if c then 1 else 2)))",
		"a@((1), (2))":                "a@((1), (2))",
		"f(a@(1))":                    "f(a@(1))",
		"a@(\"x\", ?\"y\")":           "a@(\"x\", ?\"y\")",
		"a[1,\n  2\n]":                "a[1, 2]",
		"a[(if c then 1 else 2), 3]":  "a[((if c then 1 else 2)), 3]",
		"a[if c then 1 else 2, 3]":    "a[(if c then 1 else 2), 3]",
		"_[_, _]":                     "_[_, _]",
		"a[i, j][0]":                  "a[i, j][0]",
		"a.(x)":                       "a.(x)",
		"a.(x,)":                      "a.(x)",
		"a.(x, ?y,)":                  "a.(x, ?y)",
		"a.(x,\n y\n)":                "a.(x, y)",
		"a.(x,\n y,\n)":               "a.(x, y)",
		"a.(x, y).len()":              "a.(x, y).len()",
		"a.(x, y)[0]":                 "a.(x, y)[0]",
		"a.(x, y)(1)":                 "a.(x, y)(1)",
		"a.(x).(y)":                   "a.(x).(y)",
		"_.(a, b)":                    "_.(a, b)",
		"import(\"m\")[\"a\", \"b\"]": "import(\"m\")[\"a\", \"b\"]",
	} {
		expectParseString(t, src, want)
	}

	for src, msg := range map[string]string{
		"a[0, 2:4]":   "a key list takes keys and lists of keys, not a slice",
		"a[0:2, 4]":   "a key list takes keys and lists of keys, not a slice",
		"a[0, 1:2:3]": "a key list takes keys and lists of keys, not a slice",
		"a[0, ..2]":   "inside brackets 'lo..hi' is a range — a list of keys",
		"a@()":        "the subset access x@(k1, k2) takes one key or more",
		"a@(,)":       "expected key",
		"a@(, 1)":     "expected key",
		"a@(0:2)":     "a subset access takes keys and lists of keys, not a slice",
		"a@(1:2)":     "a subset access takes keys and lists of keys, not a slice",
		"a@(:2)":      "a subset access takes keys and lists of keys, not a slice",
		"a@(0, 2:4)":  "a key list takes keys and lists of keys, not a slice",
		"a@(..2)":     "inside brackets 'lo..hi' is a range — a list of keys",
		"a@(0, ..2)":  "inside brackets 'lo..hi' is a range — a list of keys",
		"a@(1..)":     "inside brackets 'lo..hi' is a range — a list of keys",
		// '@' takes only the parenthesised list: no bare operand, no brackets, no name form
		"a@x":          "the subset access takes its keys in parentheses",
		"a@10":         "the subset access takes its keys in parentheses",
		"a@[1, 2]":     "the subset access takes its keys in parentheses",
		"a@[0]":        "the subset access takes its keys in parentheses",
		"a@.(x, y)":    "the subset access takes its keys in parentheses",
		"a@.[x]":       "the subset access takes its keys in parentheses",
		"a@.x":         "the subset access takes its keys in parentheses",
		"a@?(0)":       "the subset access takes its keys in parentheses",
		"a @ b":        "the subset access takes its keys in parentheses",
		"@(0)":         "'@' is the subset access, written after a value",
		"x = @(0)":     "'@' is the subset access, written after a value",
		"a\n@(0)":      "'@' is the subset access, written after a value", // a line never continues with '@('
		"a@(?)":        "'?' marks the key or slice bound that follows it",
		"a[0, 1..]":    "inside brackets 'lo..hi' is a range",
		"a[,1]":        "expected operand",
		"a[,]":         "expected operand",
		"a[1,,]":       "expected key",
		"a[0:2,]":      "a key list takes keys and lists of keys, not a slice",
		"a[1, ?]":      "'?' marks the key or slice bound that follows it",
		"a[c ? 1 : 2]": "expected ']', found '?'",
		"a.()":         "the name form x.(a, b) names one name or more",
		"a.(1)":        "the name form x.(a, ?b) takes selector names only, as a parameter list does",
		"a.(\"x\")":    "the name form x.(a, ?b) takes selector names only",
		"a.(x + 1)":    "the name form x.(a, ?b) takes selector names only",
		"a.(x.y)":      "the name form x.(a, ?b) takes selector names only",
		"a.(x, 2)":     "the name form x.(a, ?b) takes selector names only",
		"a.(if)":       "the name form x.(a, ?b) takes selector names only",
		"a.(x,,)":      "the name form x.(a, ?b) takes selector names only",
		"a.?(x)":       "'?' marks one name of the name form",
		"a.?[x]":       "expected selector, found '['",
		"a.[x]":        "'.' takes a selector name or the name form in parentheses x.(a, b)",
		"a.[x, y]":     "'.' takes a selector name or the name form in parentheses x.(a, b)",
		"a.(x\n, y)":   "expected ')', found ','", // a newline ends the list, as in an array literal
		"a.(x\ny)":     "expected ')', found y",
		"a.(?)":        "the name form x.(a, ?b) takes selector names only",
	} {
		_, err := parseSource("test", []byte(src), nil)
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), msg), "%s: %s", src, err.Error())
	}
	// the advice is the error's hint, apart from the message
	for src, hint := range map[string]string{
		"a[0, 2:4]":    "write the range: x[0, 2..4]",
		"a[0:2,]":      "write the range: x[0, 2..4]",
		"a@(0:2)":      "write the range x@(lo..hi), or the slice x[lo:hi]",
		"a@x":          `write x@(k), x@(k1, ?k2) or x@(list); a record's fields by name are x@("a", "b")`,
		"a[0, 1..]":    "spell a slice with ':': x[lo:hi], x[lo:hi:step], x[?lo:?hi]",
		"a@(..2)":      "spell a slice with ':': x[lo:hi], x[lo:hi:step], x[?lo:?hi]",
		"a.(1)":        "to read keys, write the key list x[k1, k2]",
		"a.?(x)":       "write x.(?a), not x.?(a)",
		"a.[x]":        "write a key list without '.': x[k1, k2]",
		"a@()":         "",
		"@(0)":         "",
		"a[c ? 1 : 2]": "",
	} {
		_, err := parseSource("test", []byte(src), nil)
		require.Error(t, err, src)
		require.Equal(t, hint, parseErrorHint(err), src)
	}
}

// A loop has no label: the word after `break` / `continue` and the label of a loop are refused, at the label.
func TestParseLoopLabel(t *testing.T) {
	for src, msg := range map[string]string{
		"for { break a }":      "break takes no label: it leaves the innermost loop",
		"for { break a; b }":   "break takes no label: it leaves the innermost loop",
		"for { continue a\n }": "continue takes no label: it goes on with the innermost loop",
		"a: for { }":           "a loop takes no label",
		"for { a:\n for { } }": "a loop takes no label",
		"for { break a b }":    "expected ';', found a",
		"for { break 1 }":      "expected ';', found 1",
		"a: b":                 "expected ';', found ':'",
		"a.b: for { }":         "expected ';', found ':'",
	} {
		_, err := parseSource("test", []byte(src), nil)
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), msg), "%s: %s", src, err.Error())
	}
	expectParseString(t, "for { break; a }", "for {break; a}")
}

// '...' scans as its own token: a number before it is an int, never a float ('.' followed by '.' is no fraction),
// and a name before it a name.
func TestScanner_IntBeforeEllipsis(t *testing.T) {
	for input, want := range map[string][]token.Token{
		"4...y":    {tokens.Int, tokens.Ellipsis, tokens.Ident},
		"4....5":   {tokens.Int, tokens.Ellipsis, tokens.Float},
		"1..3":     {tokens.Int, tokens.DotDot, tokens.Int},
		"x...y":    {tokens.Ident, tokens.Ellipsis, tokens.Ident},
		"n ... a":  {tokens.Ident, tokens.Ellipsis, tokens.Ident},
		"0x1F...a": {tokens.Int, tokens.Ellipsis, tokens.Ident},
		"...a":     {tokens.Ellipsis, tokens.Ident},
	} {
		testFile := testFileSet.AddFile("test", -1, len(input))
		s := parser.NewScanner(testFile, []byte(input), func(_ ast.SourceFilePos, msg string) { require.Fail(t, msg) }, 0)
		for _, w := range want {
			tok, _, _ := s.Scan()
			require.Equal(t, w, tok, input)
		}
	}
}

// A reported column counts characters: a valid UTF-8 sequence one, each undecodable octet one (Offset stays the
// byte offset). The scanner reports every illegal octet, so both land on the same line.
func TestScanner_CharacterColumns(t *testing.T) {
	t.Parallel()
	src := "x := \"\xffé\xff\" // ü"
	file := ast.NewFileSet().AddFile("test", -1, len(src))
	var got []ast.SourceFilePos
	s := parser.NewScanner(file, []byte(src), func(at ast.SourceFilePos, _ string) { got = append(got, at) }, 0)
	for tok, _, _ := s.Scan(); tok != tokens.EOF; tok, _, _ = s.Scan() {
	}
	require.Equal(t, 2, len(got))
	require.Equal(t, "test:1:7", got[0].String())
	require.Equal(t, 6, got[0].Offset)
	require.Equal(t, "test:1:9", got[1].String()) // byte column 10: 'é' is two octets, one character
	require.Equal(t, 9, got[1].Offset)

	// a position past the line's non-ASCII text, and the end of the file
	require.Equal(t, 12, file.Position(file.FileSetPos(12)).Column)       // the comment's '/' (byte column 13)
	require.Equal(t, 16, file.Position(file.FileSetPos(len(src))).Column) // the end, after "ü" (byte column 18)

	// a file whose source is not known (a decoded program's) has positions without a column
	bare := ast.NewFileSet().AddFile("bare", -1, len(src))
	require.Equal(t, 0, bare.Position(bare.FileSetPos(9)).Column)
	require.Equal(t, "bare:1", bare.Position(bare.FileSetPos(9)).String())
}

// A source whose first octet is illegal — NUL, an undecodable octet, a UTF-16 byte order mark — is a parse error
// at 1:1, reported from the scanner's constructor, never a panic. A UTF-8 byte order mark at the start of a file
// is skipped and is no character of line 1.
func TestParserFirstOctet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ src, msg, at string }{
		{"\x00", "illegal character NUL", "test:1:1"},
		{"\xff", "illegal UTF-8 encoding", "test:1:1"},
		{"\xff\xfex\x00 \x00:\x00=\x001\x00", "illegal UTF-8 encoding", "test:1:1"},
		{"\ufeffx := ", "expected operand, found 'EOF'", "test:1:6"},
		{"\ufeffx := \"é\" +", "expected operand, found 'EOF'", "test:1:11"},
	} {
		f := ast.NewFileSet().AddFile("test", -1, len(tc.src))
		_, err := parser.NewParser(f, []byte(tc.src), nil).ParseFile()
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), "%q: %v", tc.src, err)
		require.Equal(t, tc.msg, pe.Msg, tc.src)
		require.Equal(t, tc.at, pe.Pos.String(), tc.src)
	}
}

// The expression of an f-string's interpolation is reported where it is written: a parse error inside {…} (one
// position, the sub-parser's), and every node's position — so a compile error's span and a run-time trace — in the
// enclosing file, by character column, past non-ASCII text, an escaped quote (\") and inside a dynamic format spec.
func TestFStringPositions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ src, msg, at string }{
		{`s := "日本"; x := f"{s} {1 + }"`, `f-string expression "1 + ": expected operand, found 'EOF'`, "test:1:28"},
		{`x := f"{\"a\" + \"b\"} {1 + }"`, `f-string expression "1 + ": expected operand, found 'EOF'`, "test:1:29"},
		{`x := f"{1:>{w +}}"`, `f-string expression "w +": expected operand, found 'EOF'`, "test:1:16"},
		{`x := f"{1 2}"`, `f-string: unexpected token "2" after expression "1 2"`, "test:1:11"},
		{"y := 1\nx := f\"é{c ? 1 : 2}\"", `f-string expression "c ? 1 ": there is no '? :' operator`, "test:2:12"},
	} {
		f := ast.NewFileSet().AddFile("test", -1, len(tc.src))
		_, err := parser.NewParser(f, []byte(tc.src), nil).ParseFile()
		var list parser.ErrorList
		require.True(t, errors.As(err, &list), "%s: %v", tc.src, err)
		require.Equal(t, 1, len(list), tc.src)
		require.Equal(t, tc.msg, list[0].Msg, tc.src)
		require.Equal(t, tc.at, list[0].Pos.String(), tc.src)
		require.Equal(t, 1, strings.Count(err.Error(), "\tat "), err.Error())
	}

	// the nodes: `nope` (and `y` in an escaped-quote interpolation, `w` in a format spec, `s` in a nested f-string)
	src := `s := "日本"; x := f"{\"a\" + s} {1 + nope:>{w}} {f\"{s}\"}"`
	set := ast.NewFileSet()
	f := set.AddFile("test", -1, len(src))
	file, err := parser.NewParser(f, []byte(src), nil).ParseFile()
	require.NoError(t, err)
	parts := file.Stmts[1].(*statement.Assign).RHS[0].(*expression.FString).Parts
	span := func(n ast.Node) string { return set.Position(n.Pos()).String() + ".." + set.Position(n.End()).String() }
	require.Equal(t, "test:1:20..test:1:29", span(parts[0].Expr))                          // \"a\" + s
	require.Equal(t, "test:1:28..test:1:29", span(parts[0].Expr.(*expression.Binary).RHS)) // s
	require.Equal(t, "test:1:36..test:1:40", span(parts[2].Expr.(*expression.Binary).RHS)) // nope
	require.Equal(t, "test:1:43..test:1:44", span(parts[2].SpecExprs[0]))                  // w
	inner := parts[4].Expr.(*expression.FString)
	require.Equal(t, "test:1:48..test:1:56", span(inner))
	require.Equal(t, "test:1:52..test:1:53", span(inner.Parts[0].Expr)) // s, in the nested f-string
}

// parseFirstExpr parses src and answers its first statement's expression, or the parse error.
// parseErrorHint answers the hint of the first parse error err holds, or "".
func parseErrorHint(err error) string {
	var pe *parser.Error
	if errors.As(err, &pe) {
		return pe.Hint
	}
	return ""
}

func parseFirstExpr(t *testing.T, src string) (ast.Expression, error) {
	t.Helper()
	fs := ast.NewFileSet()
	f := fs.AddFile("test", -1, len(src))
	file, err := parser.NewParser(f, []byte(src), nil).ParseFile()
	if err != nil {
		return nil, err
	}
	require.Equal(t, 1, len(file.Stmts))
	return file.Stmts[0].(*statement.Expression).Expr, nil
}

// The rune and runes literals spell an octet escape rune (U+DC80–U+DCFF) as \udcNN / \U0000DCNN; every other
// literal refuses it, and every literal refuses every other surrogate.
func TestParseEscapeRuneLiterals(t *testing.T) {
	t.Parallel()
	runeOf := func(src string) rune {
		t.Helper()
		x, err := parseFirstExpr(t, src)
		require.NoError(t, err)
		return x.(*scalar.Rune).Value
	}
	runesOf := func(src string) []rune {
		t.Helper()
		x, err := parseFirstExpr(t, src)
		require.NoError(t, err)
		return x.(*scalar.Runes).Value
	}
	parseErr := func(src, want string) {
		t.Helper()
		_, err := parseFirstExpr(t, src)
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), want), "%s: expected error to contain %q, got: %s", src, want, err.Error())
	}
	parseErrHint := func(src, want, hint string) {
		t.Helper()
		parseErr(src, want)
		_, err := parseFirstExpr(t, src)
		require.Equal(t, hint, parseErrorHint(err), src)
	}

	// every escape rune, both spellings, both hex cases
	for r := rune(0xDC80); r <= 0xDCFF; r++ {
		require.Equal(t, r, runeOf(fmt.Sprintf(`'\u%04x'`, r)))
		require.Equal(t, r, runeOf(fmt.Sprintf(`'\U%08X'`, r)))
		require.True(t, reflect.DeepEqual([]rune{r}, runesOf(fmt.Sprintf(`u"\u%04X"`, r))))
	}
	require.Equal(t, 'A', runeOf(`'A'`))
	require.Equal(t, rune(0xFF), runeOf(`'\xff'`)) // U+00FF, not an escape
	require.Equal(t, '\'', runeOf(`'\''`))
	require.Equal(t, rune(0xE9), runeOf(`'\u00e9'`))

	// u"…": octet runs decode as one text; an escape-rune spelling stands apart from them
	cases := []struct {
		src  string
		want []rune
	}{
		{`u""`, []rune{}},
		{`u"abc"`, []rune("abc")},
		{`u"кавун"`, []rune("кавун")},
		{`u"\xc3\xa9"`, []rune{0xE9}},               // the octets of é: one symbol
		{`u"\xff"`, []rune{0xDCFF}},                 // an undecodable octet: its escape
		{`u"\udcc3\udca9"`, []rune{0xDCC3, 0xDCA9}}, // two escapes, never fused into é
		{`u"\xc3\udca9"`, []rune{0xDCC3, 0xDCA9}},   // the run before is decoded alone
		{`u"\udcc3\xa9"`, []rune{0xDCC3, 0xDCA9}},   // and the run after
		{`u"a\u00e9\n\t\"\\\101\x41"`, []rune("aé\n\t\"\\AA")},
		{`u"\U0001F600\udcff!"`, []rune{0x1F600, 0xDCFF, '!'}},
	}
	for _, c := range cases {
		got := runesOf(c.src)
		require.True(t, reflect.DeepEqual(c.want, got), "%s: want %U, got %U", c.src, c.want, got)
	}

	// a string holds octets: the escape rune is refused with the octet's spelling as the hint
	parseErrHint(`"\udcff"`, `\udcff is an octet escape`, `write \xff in a string literal`)
	parseErrHint(`"a\U0000DC80"`, `\U0000DC80 is an octet escape`, `write \x80 in a string literal`)
	parseErrHint(`f"\udcab"`, `\udcab is an octet escape`, `write \xab in a string literal`)
	// bytes, byte, time and date literals refuse it as any surrogate
	for _, src := range []string{`b"\udcff"`, `b'\udcff'`, `t"\udcff"`, `d"\udcff"`} {
		parseErr(src, "escape sequence is invalid Unicode code point")
	}
	// every other surrogate is refused everywhere
	for _, src := range []string{`'\ud800'`, `'\udc7f'`, `'\ude00'`, `'\udfff'`, `u"\udc7f"`, `u"\ud800"`, `u"a\ude00"`, `"\ud800"`, `'\U0000D800'`} {
		parseErr(src, "escape sequence is invalid Unicode code point")
	}
	// a raw string does no escape processing
	x, err := parseFirstExpr(t, `r"\udcff"`)
	require.NoError(t, err)
	require.Equal(t, `\udcff`, x.(*scalar.String).Value)
}

// Inside an f-string's {…} the expression is written exactly as outside it, except that `"` is written `\"`:
// every other backslash sequence reaches the expression's own literal untouched.
func TestParseFStringExpressionEscapes(t *testing.T) {
	t.Parallel()
	exprOf := func(src string) ast.Expression {
		t.Helper()
		x, err := parseFirstExpr(t, src)
		require.NoError(t, err)
		fs := x.(*expression.FString)
		for _, part := range fs.Parts {
			if part.Expr != nil {
				return part.Expr
			}
		}
		t.Fatalf("%s: no expression part", src)
		return nil
	}
	require.Equal(t, '\n', exprOf(`f"{'\n':q}"`).(*scalar.Rune).Value)
	require.Equal(t, '\'', exprOf(`f"{'\''}"`).(*scalar.Rune).Value)
	require.Equal(t, '\\', exprOf(`f"{'\\'}"`).(*scalar.Rune).Value)
	require.Equal(t, '"', exprOf(`f"{'\"'}"`).(*scalar.Rune).Value)
	require.Equal(t, rune(0xDCFF), exprOf(`f"{'\udcff'}"`).(*scalar.Rune).Value)
	require.Equal(t, byte(0xFF), exprOf(`f"{b'\xff':q}"`).(*scalar.Byte).Value)
	require.Equal(t, "a\\nb", exprOf(`f"{\"a\\nb\"}"`).(*scalar.String).Value) // as "a\\nb" reads outside
	require.Equal(t, "a\nb", exprOf(`f"{\"a\nb\"}"`).(*scalar.String).Value)
	require.Equal(t, `\`, exprOf(`f"{\"\\\"}"`).(*scalar.String).Value) // a \\ before the closing \" is kept
	require.Equal(t, "\xff", exprOf(`f"{\"\xff\"}"`).(*scalar.String).Value)
	require.True(t, reflect.DeepEqual([]rune{0xDCC3, 0xDCA9}, exprOf(`f"{u\"\udcc3\udca9\"}"`).(*scalar.Runes).Value))

	// the dynamic-spec placeholder follows the same rule
	x, err := parseFirstExpr(t, `f"{1:{\"\\x\".len()}}"`)
	require.NoError(t, err)
	spec := x.(*expression.FString).Parts[0].SpecExprs[0].(*expression.MethodCall)
	require.Equal(t, `\x`, spec.Object.(*scalar.String).Value)

	// a string literal inside the expression refuses the escape rune as any string does
	_, err = parseFirstExpr(t, `f"{\"\udcff\"}"`)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), `\udcff is an octet escape`), err.Error())
	require.Equal(t, `write \xff in a string literal`, parseErrorHint(err))
	// the literal text of an f-string still refuses an escaped single quote, as a string literal does
	_, err = parseFirstExpr(t, `f"\'"`)
	require.Error(t, err)
}

// An f-string's literal text is checked by the string-literal rule and an error is reported at the escape itself,
// with the scanner's wording; the expression inside {…} is the sub-parser's, so its own raw literals pass through.
func TestParseFStringLiteralEscapeErrors(t *testing.T) {
	t.Parallel()
	parseErrAt := func(src, msg, at string) {
		t.Helper()
		_, err := parseFirstExpr(t, src)
		require.Error(t, err)
		want := "Parse Error: " + msg + "\n\tat " + at
		require.True(t, strings.HasPrefix(err.Error(), want), "%s:\nwant prefix %q\ngot        %q", src, want, err.Error())
	}
	parseErrAt(`x := f"\udcff"`, `\udcff is an octet escape`, "test:1:9")
	parseErrAt(`x := f"{1}\udc80"`, `\udc80 is an octet escape`, "test:1:12")
	for src, hint := range map[string]string{
		`x := f"\udcff"`:    `write \xff in a string literal`,
		`x := f"{1}\udc80"`: `write \x80 in a string literal`,
		`x := f"a } b"`:     "write '}}' for a literal '}'",
		`x := f"\q"`:        "",
	} {
		_, err := parseFirstExpr(t, src)
		require.Error(t, err, src)
		require.Equal(t, hint, parseErrorHint(err), src)
	}
	parseErrAt(`x := f"\'"`, "unknown escape sequence", "test:1:9")
	parseErrAt(`x := f"\q"`, "unknown escape sequence", "test:1:9")
	parseErrAt(`x := f"ab\xZZ"`, "illegal character U+005A 'Z' in escape sequence", "test:1:12")
	parseErrAt(`x := f"\ud800"`, "escape sequence is invalid Unicode code point", "test:1:9")
	parseErrAt(`x := f"\U00110000"`, "escape sequence is invalid Unicode code point", "test:1:9")
	parseErrAt(`x := f"\101\08"`, "illegal character U+0038 '8' in escape sequence", "test:1:14")
	// the same escapes in a plain string literal report at the same column, one later (no f)
	parseErrAt(`x :=  "ab\xZZ"`, "illegal character U+005A 'Z' in escape sequence", "test:1:12")

	// raw literals inside an expression are written as outside, backslashes and all
	exprOf := func(src string) ast.Expression {
		t.Helper()
		x, err := parseFirstExpr(t, src)
		require.NoError(t, err)
		return x.(*expression.FString).Parts[0].Expr
	}
	require.Equal(t, `\d`, exprOf("f\"{`\\d`}\"").(*scalar.String).Value)
	require.Equal(t, `\d+\w`, exprOf(`f"{r\"\d+\w\"}"`).(*scalar.String).Value)
	// \" and \\ still never end the f-string token early
	x, err := parseFirstExpr(t, `f"a\"b\\c{1}\n"`)
	require.NoError(t, err)
	parts := x.(*expression.FString).Parts
	require.Equal(t, "a\"b\\c", parts[0].Literal)
	require.Equal(t, "\n", parts[2].Literal)

	// the node spans the whole literal: the leading f, both quotes and the body
	x, err = parseFirstExpr(t, `f"ab{1}"`)
	require.NoError(t, err)
	require.Equal(t, 8, int(x.End()-x.Pos()))
	s, err := parseFirstExpr(t, `"ab{1}"`)
	require.NoError(t, err)
	require.Equal(t, int(s.End()-s.Pos())+1, int(x.End()-x.Pos())) // one longer than the plain string: the f
}

// TestParseBinding: a host binding is a bare name or a typed name ('?' allowed); `?name`, a rest and a value are
// refused by name, anything else as neither.
func TestParseBinding(t *testing.T) {
	t.Parallel()
	for src, want := range map[string][3]string{
		"limit":                {"", "limit", ""},
		"  limit ":             {"", "limit", ""},
		"int limit":            {"int", "limit", ""},
		"int ?limit":           {"int", "limit", "?"},
		"string | rune sep":    {"string | rune", "sep", ""},
		"fin.year_fraction yf": {"fin.year_fraction", "yf", ""},
		"any x":                {"any", "x", ""},
		"nosuchtype ?x":        {"nosuchtype", "x", "?"}, // which names are types is the caller's business
		"undefined x":          {"undefined", "x", ""},
	} {
		te, name, soft, err := parser.ParseBinding(src)
		require.NoError(t, err, src)
		if want[0] == "" {
			require.True(t, te == nil, src)
		} else {
			require.Equal(t, want[0], te.String(), src)
		}
		require.Equal(t, want[1], name.Name, src)
		require.Equal(t, want[2] == "?", soft, src)
	}
	for src, want := range map[string][2]string{
		"my-var":         {"neither a name nor a typed declaration (int limit)", ""},
		"a.b":            {"neither a name nor a typed declaration (int limit)", ""},
		"undefined":      {"neither a name nor a typed declaration (int limit)", ""},
		"":               {"neither a name nor a typed declaration (int limit)", ""},
		"int a b":        {"neither a name nor a typed declaration (int limit)", ""},
		"func":           {"neither a name nor a typed declaration (int limit)", ""},
		"?limit":         {"'?' marks a typed binding that may be unset: it needs a type", "write limit for a binding of any value"},
		"int ...xs":      {"a binding holds one value: it takes no '...'", "write array xs"},
		"int limit = 1":  {"a binding declares no value: the host sets it", "write int limit"},
		"int ?limit = 1": {"a binding declares no value: the host sets it", "write int ?limit"},
	} {
		_, _, _, err := parser.ParseBinding(src)
		var list parser.ErrorList
		require.True(t, errors.As(err, &list) && len(list) == 1, "%q: %v", src, err)
		require.Equal(t, want[0], list[0].Msg, src)
		require.Equal(t, want[1], list[0].Hint, src)
	}
}

// TestParseTypedName: a typed name is a type expression and a name, nothing else — the declaration of a module
// constant (cmd/kavun-gen).
func TestParseTypedName(t *testing.T) {
	t.Parallel()
	for src, want := range map[string][2]string{
		"float pi":             {"float", "pi"},
		"string | rune sep":    {"string | rune", "sep"},
		"fin.year_fraction yf": {"fin.year_fraction", "yf"},
	} {
		te, name, err := parser.ParseTypedName(src)
		require.NoError(t, err, src)
		require.Equal(t, want[0], te.String(), src)
		require.Equal(t, want[1], name.Name, src)
	}
	for src, want := range map[string]string{
		"pi -> float":  "expected 'IDENT', found '-'",
		"float":        "expected 'IDENT'",
		"float ?pi":    "expected 'IDENT'",
		"float pi = 1": "expected 'EOF'",
		"float pi e":   "expected 'EOF'",
	} {
		_, _, err := parser.ParseTypedName(src)
		require.True(t, err != nil && strings.Contains(err.Error(), want), "%s: %v", src, err)
	}
}
