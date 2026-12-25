package compiler_test

import (
	"errors"
	"fmt"
	goast "go/ast"
	goparser "go/parser"
	gotoken "go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"
	"uuid"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/require"
	_ "github.com/jokruger/kavun/stdlib" // registers the builtin modules the test script imports
	"github.com/jokruger/kavun/vm"
)

func static(vs ...any) core.Static {
	primitive := func(v core.Value) core.Primitive {
		if v.Type > value.LastPrimitiveType {
			panic(fmt.Errorf("expected primitive type, got: %v", v.Type))
		}
		return core.Primitive{Type: v.Type, Data: v.Data}
	}

	static := core.Static{}
	for _, v := range vs {
		switch v := v.(type) {
		case nil:
			static.Primitives = append(static.Primitives, primitive(core.Undefined))
		case bool:
			static.Primitives = append(static.Primitives, primitive(core.BoolValue(v)))
		case byte:
			static.Primitives = append(static.Primitives, primitive(core.ByteValue(v)))
		case rune:
			static.Primitives = append(static.Primitives, primitive(core.RuneValue(v)))
		case int:
			static.Primitives = append(static.Primitives, primitive(core.IntValue(int64(v))))
		case int64:
			static.Primitives = append(static.Primitives, primitive(core.IntValue(v)))
		case float64:
			static.Primitives = append(static.Primitives, primitive(core.FloatValue(v)))
		case dec128.Dec128:
			static.Decimals = append(static.Decimals, v)
		case string:
			static.Strings = append(static.Strings, v)
		case core.Runes:
			static.Runes = append(static.Runes, v)
		case core.Bytes:
			static.Bytes = append(static.Bytes, v)
		case time.Time:
			static.Times = append(static.Times, v)
		case uuid.UUID:
			static.UUIDs = append(static.UUIDs, v)
		case *core.Regex:
			static.Regexes = append(static.Regexes, v)
		case core.FormatSpec:
			static.FormatSpecs = append(static.FormatSpecs, v)
		case core.CompiledFunction:
			static.CompiledFunctions = append(static.CompiledFunctions, v)
		case []core.UnpackTarget:
			static.Unpacks = append(static.Unpacks, v)
		case core.Value:
			static.Primitives = append(static.Primitives, primitive(v))
		default:
			panic(fmt.Sprintf("unsupported static type: %T", v))
		}
	}
	return static
}

func compiledFunction(numLocals int, numParams int, insts ...bc.Instruction) core.CompiledFunction {
	return core.CompiledFunction{FunctionProto: &core.FunctionProto{
		Instructions:  concatInsts(insts...),
		NumLocals:     numLocals,
		NumParameters: numParams,
	}}
}

func concatInsts(instructions ...bc.Instruction) bc.Instructions {
	var concat bc.Instructions
	for _, i := range instructions {
		concat = append(concat, i)
	}
	return concat
}

func bytecode(instructions bc.Instructions, static core.Static) *vm.Bytecode {
	return &vm.Bytecode{
		FileSet: ast.NewFileSet(),
		MainFunction: &core.CompiledFunction{FunctionProto: &core.FunctionProto{
			Instructions: instructions,
			MaxStack:     compiler.ComputeMaxStack(instructions),
		}},
		Static: static,
	}
}

func countOpcode(inst bc.Instructions, target bc.Opcode) int {
	count := 0
	for _, i := range inst {
		if i.Op == target {
			count++
		}
	}
	return count
}

func hasAbortCheckBeforeBackwardJump(inst bc.Instructions) bool {
	for ip := 0; ip < len(inst); {
		op := inst[ip].Op
		if op == opcodes.Jump {
			target := int(inst[ip].Op3)
			if target < ip && ip > 0 && inst[ip-1].Op == opcodes.AbortCheck {
				return true
			}
		}
		ip += 1
	}
	return false
}

// expectCompileErrorHint is expectCompileError that also pins the compile error's hint, exactly.
func expectCompileErrorHint(t *testing.T, input, expected, hint string) {
	t.Helper()
	expectCompileError(t, input, expected)
	_, _, err := traceCompile(input, nil)
	var ce *compiler.CompilerError
	require.True(t, errors.As(err, &ce), "%T %v", err, err)
	require.Equal(t, hint, ce.Hint)
}

func expectCompileError(t *testing.T, input, expected string) {
	_, trace, err := traceCompile(input, nil)

	var ok bool
	defer func() {
		if !ok {
			for _, tr := range trace {
				t.Log(tr)
			}
		}
	}()

	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), expected), "expected error string: %s, got: %s", expected, err.Error())
	ok = true
}

func expectCompile(t *testing.T, input string, expected *vm.Bytecode) {
	actual, trace, err := traceCompile(input, nil)
	require.NoError(t, err)

	if !equalBytecode(t, expected, actual) {
		t.Logf("Input:\n%s", input)
		for _, tr := range trace {
			t.Log(tr)
		}
		t.Logf("Expected Bytecode:\n%s", strings.Join(expected.MustFormatInstructions(), "\n"))
		t.Logf("Actual Bytecode:\n%s", strings.Join(actual.MustFormatInstructions(), "\n"))
		panic("bytecode mismatch")
	}
}

func equalBytecode(t *testing.T, expected, actual *vm.Bytecode) bool {
	if !expected.MainFunction.Instructions.Equal(actual.MainFunction.Instructions) {
		t.Logf("Instructions mismatch\nEXPECTED:\n%s\nACTUAL:\n%s", expected.MainFunction.Instructions.String(), actual.MainFunction.Instructions.String())
		return false
	}
	return equalStatic(t, expected.Static, actual.Static)
}

func equalStatic(t *testing.T, expected, actual core.Static) bool {
	s := expected
	other := actual

	if len(s.Primitives) != len(other.Primitives) {
		t.Logf("Primitives length mismatch: exp=%d, act=%d", len(s.Primitives), len(other.Primitives))
		return false
	}
	for i := range s.Primitives {
		if s.Primitives[i] != other.Primitives[i] {
			t.Logf("Primitive mismatch at index %d: exp=%v, act=%v", i, s.Primitives[i], other.Primitives[i])
			return false
		}
	}

	if len(s.Decimals) != len(other.Decimals) {
		t.Logf("Decimals length mismatch: exp=%d, act=%d", len(s.Decimals), len(other.Decimals))
		return false
	}
	for i := range s.Decimals {
		if !s.Decimals[i].Equal(other.Decimals[i]) {
			t.Logf("Decimal mismatch at index %d: exp=%v, act=%v", i, s.Decimals[i], other.Decimals[i])
			return false
		}
	}

	if len(s.Strings) != len(other.Strings) {
		t.Logf("Strings length mismatch: exp=%d, act=%d", len(s.Strings), len(other.Strings))
		return false
	}
	for i := range s.Strings {
		if s.Strings[i] != other.Strings[i] {
			t.Logf("String mismatch at index %d: exp=%s, act=%s", i, s.Strings[i], other.Strings[i])
			return false
		}
	}

	if len(s.Runes) != len(other.Runes) {
		t.Logf("Runes length mismatch: exp=%d, act=%d", len(s.Runes), len(other.Runes))
		return false
	}
	for i := range s.Runes {
		if len(s.Runes[i].Elements) != len(other.Runes[i].Elements) {
			t.Logf("Runes elements length mismatch at index %d: exp=%d, act=%d", i, len(s.Runes[i].Elements), len(other.Runes[i].Elements))
			return false
		}
		for j := range s.Runes[i].Elements {
			if s.Runes[i].Elements[j] != other.Runes[i].Elements[j] {
				t.Logf("Rune element mismatch at index %d, element %d: exp=%d, act=%d", i, j, s.Runes[i].Elements[j], other.Runes[i].Elements[j])
				return false
			}
		}
	}

	if len(s.Bytes) != len(other.Bytes) {
		t.Logf("Bytes length mismatch: exp=%d, act=%d", len(s.Bytes), len(other.Bytes))
		return false
	}
	for i := range s.Bytes {
		if len(s.Bytes[i].Elements) != len(other.Bytes[i].Elements) {
			t.Logf("Bytes elements length mismatch at index %d: exp=%d, act=%d", i, len(s.Bytes[i].Elements), len(other.Bytes[i].Elements))
			return false
		}
		for j := range s.Bytes[i].Elements {
			if s.Bytes[i].Elements[j] != other.Bytes[i].Elements[j] {
				t.Logf("Byte element mismatch at index %d, element %d: exp=%d, act=%d", i, j, s.Bytes[i].Elements[j], other.Bytes[i].Elements[j])
				return false
			}
		}
	}

	if len(s.Times) != len(other.Times) {
		t.Logf("Times length mismatch: exp=%d, act=%d", len(s.Times), len(other.Times))
		return false
	}
	for i := range s.Times {
		if !s.Times[i].Equal(other.Times[i]) {
			t.Logf("Time mismatch at index %d: exp=%v, act=%v", i, s.Times[i], other.Times[i])
			return false
		}
	}

	if !slices.Equal(s.UUIDs, other.UUIDs) {
		t.Logf("UUIDs mismatch: exp=%v, act=%v", s.UUIDs, other.UUIDs)
		return false
	}

	if len(s.Regexes) != len(other.Regexes) {
		t.Logf("Regexes length mismatch: exp=%d, act=%d", len(s.Regexes), len(other.Regexes))
		return false
	}
	for i := range s.Regexes {
		if s.Regexes[i].Source() != other.Regexes[i].Source() {
			t.Logf("Regex mismatch at index %d: exp=%q, act=%q", i, s.Regexes[i].Source(), other.Regexes[i].Source())
			return false
		}
	}

	if len(s.FormatSpecs) != len(other.FormatSpecs) {
		t.Logf("FormatSpecs length mismatch: exp=%d, act=%d", len(s.FormatSpecs), len(other.FormatSpecs))
		return false
	}
	for i := range s.FormatSpecs {
		if !s.FormatSpecs[i].Equal(other.FormatSpecs[i]) {
			t.Logf("FormatSpec mismatch at index %d: exp=%v, act=%v", i, s.FormatSpecs[i], other.FormatSpecs[i])
			return false
		}
	}

	if !slices.EqualFunc(s.Unpacks, other.Unpacks, slices.Equal) {
		t.Logf("Unpacks mismatch: exp=%v, act=%v", s.Unpacks, other.Unpacks)
		return false
	}

	if len(s.CompiledFunctions) != len(other.CompiledFunctions) {
		t.Logf("CompiledFunctions length mismatch: exp=%d, act=%d", len(s.CompiledFunctions), len(other.CompiledFunctions))
		return false
	}
	for i := range s.CompiledFunctions {
		if !equalCompiledFunction(t, s.CompiledFunctions[i], other.CompiledFunctions[i]) {
			t.Logf("CompiledFunction mismatch at index %d", i)
			return false
		}
	}

	return true
}

func equalCompiledFunction(t *testing.T, expected, other core.CompiledFunction) bool {
	if !expected.Instructions.Equal(other.Instructions) {
		t.Logf("CompiledFunction instructions mismatch:\nEXPECTED:\n%s\n\nACTUAL:\n%s", expected.Instructions.String(), other.Instructions.String())
		return false
	}
	return true
}

type compileTracer struct {
	Out []string
}

func (o *compileTracer) Write(p []byte) (n int, err error) {
	o.Out = append(o.Out, string(p))
	return len(p), nil
}

func traceCompile(input string, symbols map[string]core.Value) (res *vm.Bytecode, trace []string, err error) {
	fileSet := ast.NewFileSet()
	file := fileSet.AddFile("test", -1, len(input))

	symTable := compiler.NewSymbolTable()
	for name := range symbols {
		symTable.Define(name)
	}
	for idx, name := range vm.BuiltinFunctionNames {
		symTable.DefineBuiltin(idx, name)
	}

	tr := &compileTracer{}
	c := compiler.NewCompiler(compiler.O0(), nil, file, symTable, nil, tr)

	err = c.Compile(file, []byte(input), nil)
	err = kindChecked(err)
	res = c.Bytecode()

	trace = append(trace, fmt.Sprintf("Compiler Trace:\n%s", strings.Join(tr.Out, "")))
	trace = append(trace, fmt.Sprintf("Compiled Constants:\n%s", strings.Join(res.MustFormatStatics(), "\n")))
	trace = append(trace, fmt.Sprintf("Compiled Instructions:\n%s\n", strings.Join(res.MustFormatInstructions(), "\n")))

	return
}

func TestCompiler_CompileBytesLiteral(t *testing.T) {
	t.Parallel()
	expectCompile(t, `b"abc"`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticBytes(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(core.Bytes{Elements: []byte("abc")}),
		),
	)
}

func TestCompiler_CompileByteCharLiteral(t *testing.T) {
	t.Parallel()
	expectCompile(t, `'A'`,
		bytecode(
			bc.Instructions{
				compiler.NewPushRune('A'),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(),
		),
	)

	expectCompile(t, `b'A'`,
		bytecode(
			bc.Instructions{
				compiler.NewPushByte(byte('A')),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(),
		),
	)
}

func TestCompiler_CompileTimeLiteral(t *testing.T) {
	t.Parallel()
	v := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	expectCompile(t, `t"2024-01-01T00:00:00Z"`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticTime(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(v),
		),
	)
}

// Every spelling of one uuid literal shares one pool entry.
func TestCompiler_CompileUUIDLiteral(t *testing.T) {
	t.Parallel()
	v := uuid.MustParse("f81d4fae-7dec-11d0-a765-00a0c91e6bf6")
	expectCompile(t, `uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"; uuid"{F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6}"; uuid"urn:uuid:f81d4fae-7dec-11d0-a765-00a0c91e6bf6"; uuid"f81d4fae7dec11d0a76500a0c91e6bf6"`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticUUID(0),
				compiler.NewPop(),
				compiler.NewLoadStaticUUID(0),
				compiler.NewPop(),
				compiler.NewLoadStaticUUID(0),
				compiler.NewPop(),
				compiler.NewLoadStaticUUID(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(v),
		),
	)

	expectCompileError(t, `uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf"`, "illegal uuid literal")
}

// Equal regex sources share one pool entry, compiled once; the source is kept as written (raw: `\"` stays).
func TestCompiler_CompileRegexLiteral(t *testing.T) {
	t.Parallel()
	mustRegex := func(src string) *core.Regex {
		r, err := core.NewStaticRegex(src)
		require.NoError(t, err)
		return r
	}
	expectCompile(t, `re"a+"; re"[0-9]\"x"; re"a+"`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticRegex(0),
				compiler.NewPop(),
				compiler.NewLoadStaticRegex(1),
				compiler.NewPop(),
				compiler.NewLoadStaticRegex(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(mustRegex("a+"), mustRegex(`[0-9]\"x`)),
		),
	)

	expectCompileError(t, `re"(a"`, "Parse Error: illegal regex literal: missing closing ): `(a`")
	expectCompileError(t, `re"a**"`, "Parse Error: illegal regex literal: invalid nested repetition operator: `**`")
	expectCompileError(t, `re"abc`, "Parse Error: regex literal not terminated")
}

// A uuid folded by the optimizer lands in the uuid pool, as the literal does.
func TestCompiler_FoldedUUIDIsStatic(t *testing.T) {
	t.Parallel()
	src := `a := uuid("F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6"); b := uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"; x := [a, b]`
	fileSet := ast.NewFileSet()
	file := fileSet.AddFile("test", -1, len(src))
	symbols := compiler.NewSymbolTable()
	for idx, name := range vm.BuiltinFunctionNames {
		symbols.DefineBuiltin(idx, name)
	}
	c := compiler.NewCompiler(compiler.O3(), nil, file, symbols, nil, nil)
	require.NoError(t, c.Compile(file, []byte(src), nil))
	b := c.Bytecode()
	require.True(t, slices.Equal([]uuid.UUID{uuid.MustParse("f81d4fae-7dec-11d0-a765-00a0c91e6bf6")}, b.Static.UUIDs), "pool: %v", b.Static.UUIDs)
	require.Equal(t, 2, countOpcode(b.MainFunction.Instructions, opcodes.LoadStaticUUID))
	require.Equal(t, 0, countOpcode(b.MainFunction.Instructions, opcodes.CallFunction))
}

// The static primitive pool holds only data-only primitives, as the constructors make them: decoded bytecode is
// trusted, not re-checked (docs/vm.md § Bytecode format), so the compiler's guarantee is pinned here. Anything else
// reaching the pool is a compiler defect and panics at compile time.
func TestStaticPrimitivePool(t *testing.T) {
	t.Parallel()
	src := `a := 1 << 40; b := 1.5; c := -7.25; e := [a, b, c, undefined, true, 'x', b'y']`
	fileSet := ast.NewFileSet()
	file := fileSet.AddFile("test", -1, len(src))
	symbols := compiler.NewSymbolTable()
	for idx, name := range vm.BuiltinFunctionNames {
		symbols.DefineBuiltin(idx, name)
	}
	c := compiler.NewCompiler(compiler.O3(), nil, file, symbols, nil, nil)
	require.NoError(t, c.Compile(file, []byte(src), nil))
	pool := c.Bytecode().Static.Primitives
	types := map[uint8]bool{}
	for _, p := range pool {
		require.True(t, p.Type <= value.Date, "pool holds type %d", p.Type)
		types[p.Type] = true
	}
	require.True(t, types[value.Int] && types[value.Float], "pool: %v", pool)

	for _, v := range []core.Value{vm.BuiltinFunctions["len"], core.NewStringValue("s"), core.NewArrayValue(nil, false)} {
		panicked := func() (p bool) {
			defer func() { p = recover() != nil }()
			compiler.NewStaticBuilder().AddPrimitive(v)
			return
		}()
		require.True(t, panicked, "AddPrimitive accepted %s", v.TypeName())
	}
}

// The bytecode lists every builtin module its code can import, once each, ascending by type id: the main function,
// nested functions, unreached code and source modules alike (the VM checks the list against its grant at Reset).
func TestCompilerImports(t *testing.T) {
	t.Parallel()
	src := `h := import("helpers"); f := func(x) { if x { return import("os").args() } }; m := import("math"); m2 := import("math")`
	fileSet := ast.NewFileSet()
	file := fileSet.AddFile("test", -1, len(src))
	c := compiler.NewCompiler(compiler.O0(), nil, file, nil, nil, nil)
	require.NoError(t, c.MountModules("", fstest.MapFS{"helpers.kvn": {Data: []byte(`export j := import("json").encode`)}}))
	c.AllowAllModules()
	require.NoError(t, c.Compile(file, []byte(src), nil))
	require.True(t, slices.Equal([]uint8{value.ModuleJson, value.ModuleMath, value.ModuleOs}, c.Bytecode().Imports),
		"%v", c.Bytecode().Imports)

	plain := fileSet.AddFile("plain", -1, len(`x := 1`))
	c = compiler.NewCompiler(compiler.O0(), nil, plain, nil, nil, nil)
	require.NoError(t, c.Compile(plain, []byte(`x := 1`), nil))
	require.Equal(t, 0, len(c.Bytecode().Imports))
}

func TestCompiler_Compile(t *testing.T) {
	t.Parallel()
	expectCompile(t, `1 + 2`,
		bytecode(
			bc.Instructions{
				compiler.NewPushInt(1),
				compiler.NewPushInt(2),
				compiler.NewBinaryOp(11),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `1.0 + 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(11),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `1.0; 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewPop(),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `1.0 - 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(12),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `1.0 * 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(13),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `2.0 / 1.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(14),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				2.0,
				1.0)))

	expectCompile(t, `1.0 in 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewContains(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `1.0 not in 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewContains(),
				compiler.NewUnaryNot(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `true`,
		bytecode(
			bc.Instructions{
				compiler.NewPushBool(true),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `false`,
		bytecode(
			bc.Instructions{
				compiler.NewPushBool(false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `1.0 > 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(39),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `1.0 < 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(38),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `1.0 >= 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(44),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `1.0 <= 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(43),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `1.0 == 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewEqual(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `1.0 != 2.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewNotEqual(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `true == false`,
		bytecode(
			bc.Instructions{
				compiler.NewPushBool(true),
				compiler.NewPushBool(false),
				compiler.NewEqual(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `true != false`,
		bytecode(
			bc.Instructions{
				compiler.NewPushBool(true),
				compiler.NewPushBool(false),
				compiler.NewNotEqual(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `-1.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewUnaryNeg(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0)))

	expectCompile(t, `+1.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewUnaryPlus(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0)))

	expectCompile(t, `!true`,
		bytecode(
			bc.Instructions{
				compiler.NewPushBool(true),
				compiler.NewUnaryNot(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `if true { 10.0 }; 3333.0`,
		bytecode(
			bc.Instructions{
				compiler.NewPushBool(true),
				compiler.NewJumpFalsy(4),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewPop(),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				10.0,
				3333.0)))

	expectCompile(t, `if (true) { 10.0 } else { 20.0 }; 3333.0;`,
		bytecode(
			bc.Instructions{
				compiler.NewPushBool(true),
				compiler.NewJumpFalsy(5),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewPop(),
				compiler.NewJump(7),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewPop(),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				10.0,
				20.0,
				3333.0)))

	expectCompile(t, `"kami"`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticString(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				"kami")))

	expectCompile(t, `"ka" + "mi"`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticString(0),
				compiler.NewLoadStaticString(1),
				compiler.NewBinaryOp(11),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				"ka",
				"mi")))

	expectCompile(t, `any a`,
		bytecode(
			bc.Instructions{
				compiler.NewPushUndefined(),
				compiler.NewStoreGlobal(0),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `any a = 1.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewStoreGlobal(0),
				compiler.NewSuspend(),
			},
			static(
				1.0)))

	expectCompile(t, `a := 1.0; b := 2.0; a += b`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewStoreGlobal(1),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadGlobal(1),
				compiler.NewBinaryOp(11),
				compiler.NewStoreGlobal(0),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `a := 1.0; b := 2.0; a /= b`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewStoreGlobal(1),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadGlobal(1),
				compiler.NewBinaryOp(14),
				compiler.NewStoreGlobal(0),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0)))

	expectCompile(t, `[]`,
		bytecode(
			bc.Instructions{
				compiler.NewMakeArray(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `[1.0, 2.0, 3.0]`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewMakeArray(3),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				3.0)))

	expectCompile(t, `[1.0 + 2.0, 3.0 - 4.0, 5.0 * 6.0]`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(11),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewLoadStaticPrimitive(3),
				compiler.NewBinaryOp(12),
				compiler.NewLoadStaticPrimitive(4),
				compiler.NewLoadStaticPrimitive(5),
				compiler.NewBinaryOp(13),
				compiler.NewMakeArray(3),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				3.0,
				4.0,
				5.0,
				6.0)))

	expectCompile(t, `{}`,
		bytecode(
			bc.Instructions{
				compiler.NewMakeRecord(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `{a: 2.0, b: 4.0, c: 6.0}`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticString(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticString(1),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticString(2),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewMakeRecord(6),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				"a",
				2.0,
				"b",
				4.0,
				"c",
				6.0)))

	expectCompile(t, `{a: 2.0 + 3.0, b: 5.0 * 6.0}`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticString(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(11),
				compiler.NewLoadStaticString(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewLoadStaticPrimitive(3),
				compiler.NewBinaryOp(13),
				compiler.NewMakeRecord(4),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				"a",
				2.0,
				3.0,
				"b",
				5.0,
				6.0)))

	expectCompile(t, `[1.0, 2.0, 3.0][1.0 + 1.0]`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewMakeArray(3),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewBinaryOp(11),
				compiler.NewAccessIndex(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				3.0)))

	expectCompile(t, `{a: 2.0}[2.0 - 1.0]`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticString(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewMakeRecord(2),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(12),
				compiler.NewAccessIndex(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				"a",
				2.0,
				1.0)))

	expectCompile(t, `[1.0, 2.0, 3.0][:]`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewMakeArray(3),
				compiler.NewPushUndefined(),
				compiler.NewPushUndefined(),
				compiler.NewSlice(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				3.0)))

	expectCompile(t, `[1.0, 2.0, 3.0][0.0 : 2.0]`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewMakeArray(3),
				compiler.NewLoadStaticPrimitive(3),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewSlice(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				3.0,
				0.0)))

	expectCompile(t, `[1.0, 2.0, 3.0][:2.0]`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewMakeArray(3),
				compiler.NewPushUndefined(),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewSlice(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				3.0)))

	expectCompile(t, `[1.0, 2.0, 3.0][0.0:]`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewMakeArray(3),
				compiler.NewLoadStaticPrimitive(3),
				compiler.NewPushUndefined(),
				compiler.NewSlice(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				3.0,
				0.0)))

	expectCompile(t, `[1.0, 2.0, 3.0][0.0:3.0:2.0]`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewMakeArray(3),
				compiler.NewLoadStaticPrimitive(3),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewSliceStep(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				3.0,
				0.0)))

	expectCompile(t, `f1 := func(a) { return a }; f1([1.0, 2.0]...);`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewMakeArray(2),
				compiler.NewCallFunction(1, true),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				compiledFunction(1, 1,
					compiler.NewLoadLocal(0),
					compiler.NewReturn(true)),
				1.0,
				2.0)))

	expectCompile(t, `func() { return 5.0 + 10.0 }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				5.0,
				10.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewLoadStaticPrimitive(1),
					compiler.NewBinaryOp(11),
					compiler.NewReturn(true)))))

	expectCompile(t, `func() { 5.0 + 10.0 }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				5.0,
				10.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewLoadStaticPrimitive(1),
					compiler.NewBinaryOp(11),
					compiler.NewPop(),
					compiler.NewReturn(false)))))

	expectCompile(t, `func() { 1.0; 2.0 }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewPop(),
					compiler.NewLoadStaticPrimitive(1),
					compiler.NewPop(),
					compiler.NewReturn(false)))))

	expectCompile(t, `func() { 1.0; return 2.0 }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewPop(),
					compiler.NewLoadStaticPrimitive(1),
					compiler.NewReturn(true)))))

	expectCompile(t, `func() { if(true) { return 1.0 } else { return 2.0 } }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				compiledFunction(0, 0,
					compiler.NewPushBool(true),
					compiler.NewJumpFalsy(4),
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewReturn(true),
					compiler.NewLoadStaticPrimitive(1),
					compiler.NewReturn(true)))))

	expectCompile(t, `func() { 1.0; if(true) { 2.0 } else { 3.0 }; 4.0 }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				3.0,
				4.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewPop(),
					compiler.NewPushBool(true),
					compiler.NewJumpFalsy(7),
					compiler.NewLoadStaticPrimitive(1),
					compiler.NewPop(),
					compiler.NewJump(9),
					compiler.NewLoadStaticPrimitive(2),
					compiler.NewPop(),
					compiler.NewLoadStaticPrimitive(3),
					compiler.NewPop(),
					compiler.NewReturn(false)))))

	expectCompile(t, `func() { }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				compiledFunction(0, 0,
					compiler.NewReturn(false)))))

	expectCompile(t, `func() { 24.0 }()`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewCallFunction(0, false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				24.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewPop(),
					compiler.NewReturn(false)))))

	expectCompile(t, `func() { return 24.0 }()`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewCallFunction(0, false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				24.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewReturn(true)))))

	expectCompile(t, `noArg := func() { 24.0 }; noArg();`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewCallFunction(0, false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				24.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewPop(),
					compiler.NewReturn(false)))))

	expectCompile(t, `noArg := func() { return 24.0 }; noArg();`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewCallFunction(0, false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				24.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewReturn(true)))))

	expectCompile(t, `n := 55.0; func() { n };`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				55.0,
				compiledFunction(0, 0,
					compiler.NewLoadGlobal(0),
					compiler.NewPop(),
					compiler.NewReturn(false)))))

	expectCompile(t, `func() { n := 55.0; return n }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				55.0,
				compiledFunction(1, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewDefineLocal(0),
					compiler.NewLoadLocal(0),
					compiler.NewReturn(true)))))

	expectCompile(t, `func() { a := 55.0; b := 77.0; return a + b }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				55.0,
				77.0,
				compiledFunction(2, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewDefineLocal(0),
					compiler.NewLoadStaticPrimitive(1),
					compiler.NewDefineLocal(1),
					compiler.NewLoadLocal(0),
					compiler.NewLoadLocal(1),
					compiler.NewBinaryOp(11),
					compiler.NewReturn(true)))))

	expectCompile(t, `f1 := func(a) { return a }; f1(24.0);`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewCallFunction(1, false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				compiledFunction(1, 1,
					compiler.NewLoadLocal(0),
					compiler.NewReturn(true)),
				24.0)))

	expectCompile(t, `varTest := func(...a) { return a }; varTest(1.0,2.0,3.0);`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewCallFunction(3, false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				compiledFunction(1, 1,
					compiler.NewLoadLocal(0),
					compiler.NewReturn(true)),
				1.0, 2.0, 3.0)))

	expectCompile(t, `f1 := func(a, b, c) { a; b; return c; }; f1(24.0, 25.0, 26.0);`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewCallFunction(3, false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				compiledFunction(3, 3,
					compiler.NewLoadLocal(0),
					compiler.NewPop(),
					compiler.NewLoadLocal(1),
					compiler.NewPop(),
					compiler.NewLoadLocal(2),
					compiler.NewReturn(true)),
				24.0,
				25.0,
				26.0)))

	expectCompile(t, `func() { n := 55.0; n = 23.0; return n }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				55.0,
				23.0,
				compiledFunction(1, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewDefineLocal(0),
					compiler.NewLoadStaticPrimitive(1),
					compiler.NewStoreLocal(0),
					compiler.NewLoadLocal(0),
					compiler.NewReturn(true)))))
	expectCompile(t, `len([]);`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadBuiltinFunction(0),
				compiler.NewMakeArray(0),
				compiler.NewCallFunction(1, false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `func() { return len([]) }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				compiledFunction(0, 0,
					compiler.NewLoadBuiltinFunction(0),
					compiler.NewMakeArray(0),
					compiler.NewCallFunction(1, false),
					compiler.NewReturn(true)))))

	expectCompile(t, `func(a) { func(b) { return a + b } }`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(1),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				compiledFunction(1, 1,
					compiler.NewLoadFree(0),
					compiler.NewLoadLocal(0),
					compiler.NewBinaryOp(11),
					compiler.NewReturn(true)),
				compiledFunction(1, 1,
					compiler.NewLoadLocalPtr(0),
					compiler.NewMakeClosure(0, 1),
					compiler.NewPop(),
					compiler.NewReturn(false)))))

	expectCompile(t, `
func(a) {
	return func(b) {
		return func(c) {
			return a + b + c
		}
	}
}`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(2),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				compiledFunction(1, 1,
					compiler.NewLoadFree(0),
					compiler.NewLoadFree(1),
					compiler.NewBinaryOp(11),
					compiler.NewLoadLocal(0),
					compiler.NewBinaryOp(11),
					compiler.NewReturn(true)),
				compiledFunction(1, 1,
					compiler.NewLoadFreePtr(0),
					compiler.NewLoadLocalPtr(0),
					compiler.NewMakeClosure(0, 2),
					compiler.NewReturn(true)),
				compiledFunction(1, 1,
					compiler.NewLoadLocalPtr(0),
					compiler.NewMakeClosure(1, 1),
					compiler.NewReturn(true)))))

	expectCompile(t, `
g := 55.0;

func() {
	a := 66.0;

	return func() {
		b := 77.0;

		return func() {
			c := 88.0;

			return g + a + b + c;
		}
	}
}`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadStaticCompiledFunction(2),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				55.0,
				66.0,
				77.0,
				88.0,
				compiledFunction(1, 0,
					compiler.NewLoadStaticPrimitive(3),
					compiler.NewDefineLocal(0),
					compiler.NewLoadGlobal(0),
					compiler.NewLoadFree(0),
					compiler.NewBinaryOp(11),
					compiler.NewLoadFree(1),
					compiler.NewBinaryOp(11),
					compiler.NewLoadLocal(0),
					compiler.NewBinaryOp(11),
					compiler.NewReturn(true)),
				compiledFunction(1, 0,
					compiler.NewLoadStaticPrimitive(2),
					compiler.NewDefineLocal(0),
					compiler.NewLoadFreePtr(0),
					compiler.NewLoadLocalPtr(0),
					compiler.NewMakeClosure(0, 2),
					compiler.NewReturn(true)),
				compiledFunction(1, 0,
					compiler.NewLoadStaticPrimitive(1),
					compiler.NewDefineLocal(0),
					compiler.NewLoadLocalPtr(0),
					compiler.NewMakeClosure(1, 1),
					compiler.NewReturn(true)))))

	expectCompile(t, `for i:=0.0; i<10.0; i++ {}`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(38),
				compiler.NewJumpFalsy(12),
				compiler.NewLoadGlobal(0),
				compiler.NewPushInt(1),
				compiler.NewBinaryOp(11),
				compiler.NewStoreGlobal(0),
				compiler.NewAbortCheck(),
				compiler.NewJump(2),
				compiler.NewSuspend(),
			},
			static(
				0.0,
				10.0)))

	expectCompile(t, `for any i = 0.0; i<10.0; i++ {}`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(38),
				compiler.NewJumpFalsy(12),
				compiler.NewLoadGlobal(0),
				compiler.NewPushInt(1),
				compiler.NewBinaryOp(11),
				compiler.NewStoreGlobal(0),
				compiler.NewAbortCheck(),
				compiler.NewJump(2),
				compiler.NewSuspend(),
			},
			static(
				0.0,
				10.0)))

	expectCompile(t, `m := {}; for k, v in m {}`,
		bytecode(
			bc.Instructions{
				compiler.NewMakeRecord(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewIterInit(),
				compiler.NewStoreGlobal(1),
				compiler.NewLoadGlobal(1),
				compiler.NewIterNext(),
				compiler.NewJumpFalsy(16),
				compiler.NewLoadGlobal(1),
				compiler.NewIterKey(),
				compiler.NewStoreGlobal(2),
				compiler.NewLoadGlobal(1),
				compiler.NewIterValue(),
				compiler.NewStoreGlobal(3),
				compiler.NewAbortCheck(),
				compiler.NewJump(5),
				compiler.NewSuspend(),
			},
			static()))

	expectCompile(t, `a := 0.0; a == 0.0 && a != 1.0 || a < 1.0`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewEqual(),
				compiler.NewAndJump(9),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewNotEqual(),
				compiler.NewOrJump(13),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(38),
				compiler.NewUnaryNot(),
				compiler.NewUnaryNot(),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				0.0,
				1.0)))

	// unknown module name
	expectCompileError(t, `import("user1")`, "module 'user1' not found")

	// too many errors
	expectCompileError(t, `
r["x"] = {
    $a:1,
    $b:1,
    $c:1,
    $d:1,
    $e:1,
    $f:1,
    $g:1,
    $h:1,
    $i:1,
    $j:1,
    $k:1
}
`, "Parse Error: illegal character U+0024 '$'\n\tat test:3:5 (and 10 more errors)")

	expectCompileError(t, `import("")`, "empty module name")

	expectCompileError(t, `
(func() {
	fn := fn()
})()
`, "unresolved reference 'fn")
}

func TestCompiler_AbortCheckEmission(t *testing.T) {
	t.Parallel()
	loopRes, _, err := traceCompile(`for i := 0; i < 3; i++ {}`, nil)
	require.NoError(t, err)
	require.Equal(t, 1, countOpcode(loopRes.MainFunction.Instructions, opcodes.AbortCheck))
	require.True(t, hasAbortCheckBeforeBackwardJump(loopRes.MainFunction.Instructions))

	forInRes, _, err := traceCompile(`m := {}; for k, v in m {}`, nil)
	require.NoError(t, err)
	require.Equal(t, 1, countOpcode(forInRes.MainFunction.Instructions, opcodes.AbortCheck))
	require.True(t, hasAbortCheckBeforeBackwardJump(forInRes.MainFunction.Instructions))

	linearRes, _, err := traceCompile(`a := 1; b := 2; a + b`, nil)
	require.NoError(t, err)
	require.Equal(t, 0, countOpcode(linearRes.MainFunction.Instructions, opcodes.AbortCheck))
}

// TestCompiler_LogicalToBool pins where `&&` / `||` pay for the conversion to bool (a double UNARY_NOT after the
// AND_JUMP / OR_JUMP pair): once at the root of a logical expression whose value is used, never where the value only
// feeds a truth test — an if / for / conditional-value condition, the operand of !, an operand of another && / ||.
func TestCompiler_LogicalToBool(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		src  string
		nots int
	}{
		// the value is used: one conversion at the root, nested pairs included
		{`a := 1; b := a && a`, 2},
		{`a := 1; b := a || a`, 2},
		{`a := 1; b := a && a || a`, 2},
		{`a := 1; b := (a || a) && (a || a)`, 2},
		{`a := 1; b := [a && a, a || a]`, 4},
		{`a := 1; a && a`, 2}, // an expression statement computes the value
		{`a := 1; b := if (a && a) then 1 else 2; c := if a then a && a else 2`, 2}, // a branch is a value
		// a truth test only: no conversion
		{`a := 1; if a && a || a { a = 2 }`, 0},
		{`a := 1; if (a || a) && !(a && a) { a = 2 }`, 1}, // the ! itself
		{`a := 1; for a && a { break }`, 0},
		{`a := 1; for i := 0; i < 3 && a; i++ { a = 2 }`, 0},
		{`a := 1; b := if (a && a || a) then 1 else 2`, 0},
		{`a := 1; b := !(a || a)`, 1},
		{`a := 1; if !!a { a = 2 }`, 2}, // a written ! is compiled as written
	} {
		res, trace, err := traceCompile(c.src, nil)
		require.NoError(t, err)
		require.Equal(t, c.nots, countOpcode(res.MainFunction.Instructions, opcodes.UnaryNot), c.src+"\n"+strings.Join(trace, "\n"))
	}
}

// kindChecked answers err, or — a compile error whose kind is no compile-phase kind of the errs registry — an error
// saying so that keeps none of the message, so no expectation on err passes over it.
func kindChecked(err error) error {
	var ce *compiler.CompilerError
	if errors.As(err, &ce) {
		if k, ok := errs.LookupKind(ce.Kind); !ok || !k.Has(errs.PhaseCompile) {
			return fmt.Errorf("compile error of unregistered kind %q at %s", ce.Kind, ce.Pos())
		}
	}
	return err
}

// TestCompileErrorKindSites holds every call of errorf / errorHint in the compiler's sources to the kind registry: its
// kind argument is an errs.Kind* constant naming a compile-phase kind, or one of the few expressions that pass a kind
// along (each with its reason; an entry no site uses fails). A site whose kind is computed is covered by the run-time
// check of every compile error the tests provoke (kindChecked, and the harness's in the root package).
func TestCompileErrorKindSites(t *testing.T) {
	t.Parallel()
	passed := map[string]string{
		"kind":    "checkTypeExpr: unknown_type for an unknown name, else invalid_type_expression",
		"e.Kind":  "a store the compiler proves refused: the run-time refusal's own kind (provedError, staticStore)",
		"re.Kind": "staticRestStore: the run-time refusal of a typed rest (invalid_type)",
		"f.kind":  "a module file a mount refuses: io (cannot be read) or module_ambiguous (two mounts)",
	}
	fset := gotoken.NewFileSet()
	consts := map[string]string{} // errs.Kind* constant → its value
	errsFiles, err := filepath.Glob("../errs/*.go")
	require.NoError(t, err)
	for _, name := range errsFiles {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := goparser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		for _, d := range f.Decls {
			g, ok := d.(*goast.GenDecl)
			if !ok || g.Tok != gotoken.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*goast.ValueSpec)
				for i, n := range vs.Names {
					if i < len(vs.Values) {
						if lit, ok := vs.Values[i].(*goast.BasicLit); ok && lit.Kind == gotoken.STRING {
							consts[n.Name] = strings.Trim(lit.Value, "\"`")
						}
					}
				}
			}
		}
	}
	sources, err := filepath.Glob("*.go")
	require.NoError(t, err)
	sites, used := 0, map[string]bool{}
	for _, name := range sources {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := goparser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		goast.Inspect(f, func(n goast.Node) bool {
			call, ok := n.(*goast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*goast.SelectorExpr)
			if !ok || (sel.Sel.Name != "errorf" && sel.Sel.Name != "errorHint") || len(call.Args) == 0 {
				return true
			}
			sites++
			at := fset.Position(call.Pos()).String()
			arg := call.Args[0]
			if k, ok := arg.(*goast.SelectorExpr); ok {
				if x, ok := k.X.(*goast.Ident); ok && x.Name == "errs" {
					v, ok := consts[k.Sel.Name]
					require.True(t, ok, "%s: errs.%s is no string constant of package errs", at, k.Sel.Name)
					info, ok := errs.LookupKind(v)
					require.True(t, ok && info.Has(errs.PhaseCompile), "%s: kind %q is no compile-phase kind of the registry", at, v)
					return true
				}
			}
			text := ""
			switch a := arg.(type) {
			case *goast.Ident:
				text = a.Name
			case *goast.SelectorExpr:
				if x, ok := a.X.(*goast.Ident); ok {
					text = x.Name + "." + a.Sel.Name
				}
			}
			_, ok = passed[text]
			require.True(t, ok, "%s: the kind argument is neither an errs.Kind* constant nor a listed pass-through", at)
			used[text] = true
			return true
		})
	}
	require.True(t, sites > 150, "found %d sites", sites)
	for text := range passed {
		require.True(t, used[text], "pass-through %q is used by no site: drop it", text)
	}
}

func TestCompilerErrorReport(t *testing.T) {
	t.Parallel()
	expectCompileError(t, `import("user1")`,
		"Compile Error: module 'user1' not found\n\tat test:1:1")

	_, trace, err := traceCompile(`a := 1`, nil)
	if err != nil {
		for _, tr := range trace {
			t.Log(tr)
		}
	}
	require.NoError(t, err)

	expectCompileError(t, `a := a`, "Compile Error: unresolved reference 'a'\n\tat test:1:6")
	expectCompileError(t, `a, b := 1, 2, 3`, "Compile Error: assignment mismatch: 2 name(s) on the left, 3 value(s) on the right\n\tat test:1:1")
	expectCompileError(t, `a.b := 1`, "not allowed with selector")
	expectCompileError(t, `a:=1; a:=3`, "Compile Error: 'a' redeclared in this block\n\tat test:1:7")
	expectCompileError(t, `any a = 1; any a = 3`, "Compile Error: 'a' redeclared in this block\n\tat test:1:16")
	expectCompileError(t, `if a := 1; a { a := 2 }`, "Compile Error: 'a' redeclared in this block\n\tat test:1:16")
	expectCompileError(t, `for i := 0; i < 1; i++ { i := 2 }`, "Compile Error: 'i' redeclared in this block\n\tat test:1:26")

	// A header (function/lambda parameters and named result; if-init; for-init; for-in key/value) shares one scope with
	// its own corresponding block(s) - see docs/language.md. Reusing the header's name with := or a type name directly in that
	// block is a redeclaration; only = reassigns.
	expectCompileError(t, `func(x) { x := 1 }`, "'x' redeclared in this block")
	expectCompileError(t, `func(x) { any x = 1 }`, "'x' redeclared in this block")
	expectCompileError(t, `func(x) any result { result := 1 }`, "'result' redeclared in this block")
	expectCompileError(t, `for k, v in [1, 2] { k := 1 }`, "'k' redeclared in this block")
	expectCompileError(t, `for k, v in [1, 2] { v := 1 }`, "'v' redeclared in this block")
	expectCompileError(t, `if a := 1; a { } else { a := 2 }`, "'a' redeclared in this block")

	// A block nested one level deeper than a header's own corresponding block is always a fresh scope: it can freely
	// reuse (shadow) the header's name, whether via an ordinary := or via its own nested header (if/for-init, else-if,
	// or a nested func's own parameter list).
	for _, src := range []string{
		`func(x) { if true { x := 1 } }`,
		`if a := 1; a { if a := 2; a { } } `,
		`if a := 1; a { } else if a := 2; a { }`,
	} {
		_, trace, err := traceCompile(src, nil)
		if err != nil {
			for _, tr := range trace {
				t.Log(tr)
			}
		}
		require.NoError(t, err, "expected %q to compile without error", src)
	}

	expectCompileError(t, `return 5`, "Compile Error: return not allowed outside function\n\tat test:1:1")
	expectCompileError(t, `func() { break }`, "Compile Error: break not allowed outside loop\n\tat test:1:10")
	expectCompileError(t, `func() { continue }`, "Compile Error: continue not allowed outside loop\n\tat test:1:10")
	expectCompileError(t, `func() { export x := 5 }`, "Compile Error: export not allowed inside function\n\tat test:1:10")
}

// A slice's soft bounds are two bits in Op1 of Slice / SliceStep; a strict slice carries none.
func TestCompiler_SliceSoftBounds(t *testing.T) {
	t.Parallel()
	for src, op := range map[string]bc.Instruction{
		`a := [1]; a[0:1]`:     compiler.NewSlice(),
		`a := [1]; a[?0:1]`:    compiler.NewSliceFlags(bc.SliceSoftLow),
		`a := [1]; a[0:?1]`:    compiler.NewSliceFlags(bc.SliceSoftHigh),
		`a := [1]; a[?0:?1]`:   compiler.NewSliceFlags(bc.SliceSoftLow | bc.SliceSoftHigh),
		`a := [1]; a[?0:1:1]`:  compiler.NewSliceStepFlags(bc.SliceSoftLow),
		`a := [1]; a[0:?1:1]`:  compiler.NewSliceStepFlags(bc.SliceSoftHigh),
		`a := [1]; a[0:1:1]`:   compiler.NewSliceStep(),
		`a := [1]; a[?0:?1:1]`: compiler.NewSliceStepFlags(bc.SliceSoftLow | bc.SliceSoftHigh),
	} {
		ins := bc.Instructions{
			compiler.NewPushInt(1),
			compiler.NewMakeArray(1),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewPushInt(1),
		}
		if op.Op == opcodes.SliceStep {
			ins = append(ins, compiler.NewPushInt(1))
		}
		ins = append(ins, op, compiler.NewPop(), compiler.NewSuspend())
		expectCompile(t, src, bytecode(ins, static()))
	}
}

// The soft slot is one bit in Op1 of the read; x.?name(args) is the soft read and an ordinary call; `x ?= y` is a
// soft read of the target that keeps its operands, a JumpDefined over the write, and a write with the value on top.
func TestCompiler_SoftSlotAndCondAssign(t *testing.T) {
	t.Parallel()
	b := member.Lookup("b")
	k := member.Lookup("k")
	expectCompile(t, `a := [1]; a[?0]`,
		bytecode(
			bc.Instructions{
				compiler.NewPushInt(1),
				compiler.NewMakeArray(1),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewPushInt(0),
				compiler.NewAccessIndexFlags(bc.ReadSoft),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))
	expectCompile(t, `a := {}; a.?b`,
		bytecode(
			bc.Instructions{
				compiler.NewMakeRecord(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewAccessPropertyFlags(b, 0, bc.ReadSoft),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static("b")))
	expectCompile(t, `a := {}; a.?b(1)`,
		bytecode(
			bc.Instructions{
				compiler.NewMakeRecord(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewAccessPropertyFlags(b, 0, bc.ReadSoft),
				compiler.NewPushInt(1),
				compiler.NewCallFunction(1, false),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static("b")))
	expectCompileError(t, `x ?= 1`, "'x' is not declared") // an assignment, never a declaration
	expectCompile(t, `x := 1; x ?= 2`,
		bytecode(
			bc.Instructions{
				compiler.NewPushInt(1),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewJumpDefined(0, 6),
				compiler.NewPushInt(2),
				compiler.NewStoreGlobal(0),
				compiler.NewSuspend(),
			},
			static()))
	expectCompile(t, `d := {}; d["k"] ?= 0`,
		bytecode(
			bc.Instructions{
				compiler.NewMakeRecord(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticString(0),
				compiler.NewAccessIndexFlags(bc.ReadSoft | bc.ReadKeep),
				compiler.NewJumpDefined(2, 8),
				compiler.NewPushInt(0),
				compiler.NewAssignIndexFlags(bc.WriteValueOnTop),
				compiler.NewSuspend(),
			},
			static("k")))
	expectCompile(t, `r := {}; r.k ?= 0`,
		bytecode(
			bc.Instructions{
				compiler.NewMakeRecord(0),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewAccessPropertyFlags(k, 0, bc.ReadSoft|bc.ReadKeep),
				compiler.NewJumpDefined(1, 7),
				compiler.NewPushInt(0),
				compiler.NewAssignPropertyFlags(k, 0, bc.WriteValueOnTop),
				compiler.NewSuspend(),
			},
			static("k")))
	// `a ?? b` is a, a JumpDefined that keeps a defined value and jumps over b, and b; a chain nests on the left
	expectCompile(t, `x := 1; x ?? 2`,
		bytecode(
			bc.Instructions{
				compiler.NewPushInt(1),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewJumpDefinedKeep(5),
				compiler.NewPushInt(2),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))
	expectCompile(t, `x := 1; x ?? 2 ?? 3`,
		bytecode(
			bc.Instructions{
				compiler.NewPushInt(1),
				compiler.NewStoreGlobal(0),
				compiler.NewLoadGlobal(0),
				compiler.NewJumpDefinedKeep(5),
				compiler.NewPushInt(2),
				compiler.NewJumpDefinedKeep(7),
				compiler.NewPushInt(3),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static()))

	// '?' marks a read: the written slot of a target never carries it
	for _, src := range []string{
		`d := {}; d[?"k"] = 1`, `r := {}; r.?k = 1`, `a := [1]; a[?0] += 1`, `a := [1]; a[?0]++`, `a := [1]; a[?0]--`,
		`r := {}; r.?k ?= 1`, `d := {}; d[?"k"] ?= 1`, `r := {}; r.a.?k = 1`,
	} {
		expectCompileError(t, src, "'?' marks a read only")
	}
	_, _, err := traceCompile(`x := {a: {}}; x.?a.b = 1`, nil) // only the written slot is refused
	require.NoError(t, err)
	expectCompileError(t, `_ ?= 1`, "cannot use '_' as the target of '?='")
	expectCompileError(t, `a.b ?= 1`, "unresolved reference 'a'")
	// a target no write can reach: not a variable, nor an index or a selector rooted at one
	for _, src := range []string{`f := func() { return {} }; f().x = 1`, `[1, 2][0] = 5`, `f := func() { return {} }; f().x ?= 1`, `[1, 2][0] ?= 5`, `4 ?= 1`} {
		expectCompileError(t, src, "the target must be a variable, or an index or a selector rooted at one")
	}
	expectCompileError(t, `f := func() { return {} }; f().x ?= 1`, "cannot assign to f().x: the target must be a variable")
	expectCompileError(t, `a := [1]; (a)[0] = 9`, "the target must be a variable, or an index or a selector rooted at one")
	expectCompileErrorHint(t, `x ?= 1`, "'x' is not declared", "declare it: x := …")
}

// A destructuring compiles to the value, the sizes left to right, one Unpack — Op1 the named targets, Op2 the sizes,
// Op3 the target list in the static pool — and a store per named target, the first target's part on top.
// A key list is one AccessIndexN: Op1 the item count, Op3 the soft mask — inline up to 32 items or when no item is
// soft, else a static bytes value. The name form is one AccessPropertyN over a static name list. A single key stays
// AccessIndex; a key list is never an assignment target.
func TestCompilerKeyList(t *testing.T) {
	t.Parallel()
	expectCompile(t, `a := [1]; k := 2; a[0, ?1, k]`, bytecode(
		concatInsts(
			compiler.NewPushInt(1),
			compiler.NewMakeArray(1),
			compiler.NewStoreGlobal(0),
			compiler.NewPushInt(2),
			compiler.NewStoreGlobal(1),
			compiler.NewLoadGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewPushInt(1),
			compiler.NewLoadGlobal(1),
			compiler.NewAccessIndexN(3, 0b010, false),
			compiler.NewPop(),
			compiler.NewSuspend(),
		),
		static()))
	expectCompile(t, `a := {}; a.(x, ?y)`, bytecode(
		concatInsts(
			compiler.NewMakeRecord(0),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewAccessPropertyN(0),
			compiler.NewPop(),
			compiler.NewSuspend(),
		),
		static([]core.UnpackTarget{{Name: "x"}, {Name: "y", Soft: true}})))

	// the mask beyond 32 items: inline when no item is soft, else a static bytes value of one bit per item
	keys := func(n int, soft func(i int) bool) string {
		var sb strings.Builder
		sb.WriteString("a := [1]; a[")
		for i := range n {
			if i > 0 {
				sb.WriteString(", ")
			}
			if soft(i) {
				sb.WriteString("?")
			}
			sb.WriteString("0")
		}
		sb.WriteString("]")
		return sb.String()
	}
	lastRead := func(src string) (bc.Instruction, core.Static) {
		t.Helper()
		b, _, err := traceCompile(src, nil)
		require.NoError(t, err)
		ins := b.MainFunction.Instructions
		return ins[len(ins)-3], b.Static
	}
	in, _ := lastRead(keys(32, func(i int) bool { return i == 31 }))
	require.True(t, in == compiler.NewAccessIndexN(32, 1<<31, false), in.String())
	in, _ = lastRead(keys(40, func(int) bool { return false }))
	require.True(t, in == compiler.NewAccessIndexN(40, 0, false), in.String())
	in, st := lastRead(keys(40, func(i int) bool { return i == 0 || i == 39 }))
	require.True(t, in == compiler.NewAccessIndexN(40, 0, true), in.String())
	require.True(t, slices.Equal(st.Bytes[0].Elements, []byte{1, 0, 0, 0, 0x80}), "%v", st.Bytes[0].Elements)
	in, st = lastRead(keys(255, func(int) bool { return true }))
	require.True(t, in == compiler.NewAccessIndexN(255, 0, true), in.String())
	require.Equal(t, 32, len(st.Bytes[0].Elements))
	expectCompileError(t, keys(256, func(int) bool { return false }), "too many items in a key list: 256 (max: 255)")

	for src, msg := range map[string]string{
		`a := [1]; a[0, 1] += 5`:      "cannot use '+=' with the key list a[0, 1]: a multi-write takes '=' only",
		`a := [1]; a[0, 1] -= 5`:      "cannot use '-=' with the key list a[0, 1]: a multi-write takes '=' only",
		`a := [1]; a[0, 1]++`:         "cannot use '++' with the key list a[0, 1]: a multi-write takes '=' only",
		`a := {}; a.(x, y)--`:         "cannot use '--' with the key list a.(x, y): a multi-write takes '=' only",
		`a := [1]; a[0, 1] ?= 5`:      "cannot use '?=' with the key list a[0, 1]: a conditional assignment writes one part",
		`a := {}; a.(x, y) ?= [1]`:    "cannot use '?=' with the key list a.(x, y)",
		`a := [1]; a[0, 1] := [1]`:    "cannot use ':=' with the key list a[0, 1]",
		`a := [1]; a[?0, 1] = [1]`:    "cannot assign to the soft slot a[?0, 1]: '?' marks a read only",
		`a := [1]; a[0, ?k] = [1]`:    "cannot assign to the soft slot a[0, ?k]: '?' marks a read only",
		`a := {}; a.(x, ?y) = [1]`:    "cannot assign to the soft slot a.(x, ?y): '?' marks a read only",
		`a := [1]; a[0, 1], b = [1]`:  "destructuring target must be a plain identifier: the key list a[0, 1] is a target only on its own",
		`a := {}; b, a.(x) = [1]`:     "destructuring target must be a plain identifier: the key list a.(x) is a target only on its own",
		`a := [1]; a[0, 1], b = 1, 2`: "assignment target must be a plain identifier",
		`f := 1; f()[0, 1] = [1, 2]`:  "cannot assign to f()[0, 1]: the target must be a variable, or an index or a selector rooted at one",
		`[1, 2][0, 1] = [1, 2]`:       "cannot assign to [1, 2][0, 1]: the target must be a variable",
		`zz[0, 1] = [1, 2]`:           "unresolved reference 'zz'",
		`zz.(a, b) = [1, 2]`:          "unresolved reference 'zz'",
		`a := [1]; a@(0) = 5`:         "cannot assign to the subset access a@(0)",
		`a := [1]; a@(0) += 5`:        "cannot assign to the subset access a@(0)",
		`a := [1]; a@(0)--`:           "cannot assign to the subset access a@(0)",
		`a := [1]; a@(0) ?= 5`:        "cannot assign to the subset access a@(0)",
		`a := {}; a@("x") = 1`:        "cannot assign to the subset access a@(\"x\")",
		`a := {}; a@("x") ?= 1`:       "cannot assign to the subset access a@(\"x\")",
		`a := [1]; a@(0,) = 5`:        "cannot assign to the subset access a@(0)",
		// a trailing comma makes one key a key list: the multi-write's rules, with one key
		`a := [1]; a[0,] += 5`:   "cannot use '+=' with the key list a[0,]: a multi-write takes '=' only",
		`a := [1]; a[0,]++`:      "cannot use '++' with the key list a[0,]: a multi-write takes '=' only",
		`a := [1]; a[0,] ?= 5`:   "cannot use '?=' with the key list a[0,]: a conditional assignment writes one part",
		`a := [1]; a[0,] := 5`:   "cannot use ':=' with the key list a[0,]",
		`a := [1]; a[?0,] = 5`:   "cannot assign to the soft slot a[?0,]: '?' marks a read only",
		`a := [1]; a[0,], b = 5`: "destructuring target must be a plain identifier: the key list a[0,] is a target only on its own",
	} {
		expectCompileError(t, src, msg)
	}

	// the subset access x@(…): the same instruction as the key list, with bc.KeyGather; one key is still a subset
	expectCompile(t, `a := [1]; a@(0, ?1)`, bytecode(
		concatInsts(
			compiler.NewPushInt(1),
			compiler.NewMakeArray(1),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewPushInt(1),
			compiler.NewAccessSubsetN(2, 0b10, false),
			compiler.NewPop(),
			compiler.NewSuspend(),
		),
		static()))
	expectCompile(t, `a := [1]; a@(0)`, bytecode(
		concatInsts(
			compiler.NewPushInt(1),
			compiler.NewMakeArray(1),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewAccessSubsetN(1, 0, false),
			compiler.NewPop(),
			compiler.NewSuspend(),
		),
		static()))
	// a trailing comma after one key: a key list of one, the multi-read and the multi-write with one item
	expectCompile(t, `a := [1]; a[?0,]`, bytecode(
		concatInsts(
			compiler.NewPushInt(1),
			compiler.NewMakeArray(1),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewAccessIndexN(1, 0b1, false),
			compiler.NewPop(),
			compiler.NewSuspend(),
		),
		static()))
	expectCompile(t, `a := [1]; a[0,] = [5]`, bytecode(
		concatInsts(
			compiler.NewPushInt(1),
			compiler.NewMakeArray(1),
			compiler.NewStoreGlobal(0),
			compiler.NewPushInt(5),
			compiler.NewMakeArray(1),
			compiler.NewLoadGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewAssignIndexN(1),
			compiler.NewSuspend(),
		),
		static()))
	in = compiler.NewAccessSubsetN(40, 3, true)
	require.True(t, in.Op2 == bc.KeyMaskStatic|bc.KeyGather, in.String())

	// the multi-write: the value, the receiver (once), each item left to right, then one AssignIndexN; the name form
	// one AssignPropertyN over its names
	expectCompile(t, `a := [1]; k := 0; a[k, 1] = [2, 3]`, bytecode(
		concatInsts(
			compiler.NewPushInt(1),
			compiler.NewMakeArray(1),
			compiler.NewStoreGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewStoreGlobal(1),
			compiler.NewPushInt(2),
			compiler.NewPushInt(3),
			compiler.NewMakeArray(2),
			compiler.NewLoadGlobal(0),
			compiler.NewLoadGlobal(1),
			compiler.NewPushInt(1),
			compiler.NewAssignIndexN(2),
			compiler.NewSuspend(),
		),
		static()))
	expectCompile(t, `a := {}; v := 0; a.(x, y) = v`, bytecode(
		concatInsts(
			compiler.NewMakeRecord(0),
			compiler.NewStoreGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewStoreGlobal(1),
			compiler.NewLoadGlobal(1),
			compiler.NewLoadGlobal(0),
			compiler.NewAssignPropertyN(0),
			compiler.NewSuspend(),
		),
		static([]core.UnpackTarget{{Name: "x"}, {Name: "y"}})))
	// a single slot: a plain write may take a list key at run time (the multi-write); a compound one takes one key,
	// and its target's read is flagged (the miss gets the target's hint)
	expectCompile(t, `a := [1]; a[0] += 1`, bytecode(
		concatInsts(
			compiler.NewPushInt(1),
			compiler.NewMakeArray(1),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewAccessIndexFlags(bc.ReadCompound),
			compiler.NewPushInt(1),
			compiler.NewBinaryOp(11), // +
			compiler.NewLoadGlobal(0),
			compiler.NewPushInt(0),
			compiler.NewAssignIndexFlags(bc.WriteOneKey),
			compiler.NewSuspend(),
		),
		static()))

	// a placeholder cannot stand inside a range
	expectCompileError(t, `a := [1]; a[_..3]`, "a placeholder cannot stand inside a range")
	expectCompileError(t, `f := 1.._`, "a placeholder cannot stand inside a range")
	// the message names no particular bound: the low, the high or the step
	for _, src := range []string{`a := [1]; a[_..3]`, `a := [1]; a[0.._]`, `f := 0..9:_`} {
		expectCompileErrorHint(t, src, "a placeholder cannot stand inside a range (lo..hi, lo..hi:step)",
			"write a lambda, or a slice x[lo:hi] with the placeholder as its bound")
	}
}

func TestCompilerUnpack(t *testing.T) {
	t.Parallel()
	expectCompile(t, `x := 0; a, _, ?b, ...d := x`, bytecode(
		concatInsts(
			compiler.NewPushInt(0),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewUnpack(3, 0),
			compiler.NewStoreGlobal(1),
			compiler.NewStoreGlobal(2),
			compiler.NewStoreGlobal(3),
			compiler.NewSuspend(),
		),
		static([]core.UnpackTarget{
			{Name: "a"},
			{},
			{Name: "b", Soft: true},
			{Name: "d", Kind: core.UnpackRest},
		})))
	// equal target lists share one pool entry
	bc, _, err := traceCompile(`a, b := [1, 2]; a, b = [3, 4]; c, ?d := [5]`, nil)
	require.NoError(t, err)
	require.Equal(t, 2, len(bc.Static.Unpacks))
	require.Equal(t, "a, b", core.FormatUnpackTargets(bc.Static.Unpacks[0]))
	require.Equal(t, "c, ?d", core.FormatUnpackTargets(bc.Static.Unpacks[1]))
	require.Equal(t, "a, _, ?b, ..._", core.FormatUnpackTargets([]core.UnpackTarget{
		{Name: "a"}, {}, {Name: "b", Soft: true}, {Kind: core.UnpackRest},
	}))

	// the stack depth: the value in, one part per named target out
	insts := concatInsts(compiler.NewPushInt(1), compiler.NewUnpack(5, 0))
	require.Equal(t, 5, compiler.ComputeMaxStack(insts))

	for src, msg := range map[string]string{
		`...r, a := x`:               "'...r' must be the last target: a rest takes all that is left",
		`a, ...?r := x`:              "a rest target is never soft",
		`?a := x`:                    "a single target is never soft",
		`a, ?a := x`:                 "'a' used more than once in destructuring assignment",
		`pi, ...r := import("math")`: "cannot destructure module 'math' with a rest target",
		`2...a, pi := x`:             "a destructuring target is name, _, ?name or ...name",
		`a, n..._ := x`:              "'_' ignores a value: it takes no type", // `n ..._`: a declared rest
		`a, b += x`:                  "expected 1 expression",
	} {
		_, _, err := traceCompile(src, map[string]core.Value{"x": core.Undefined})
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), msg), "%s: %s", src, err.Error())
	}
	_, _, err = traceCompile(`gamma, ?nope, ..._ := import("math")`, nil) // no soft read of a module: its names are known
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "module 'math' has no soft reads"), err.Error())
	_, _, err = traceCompile(`gamma, pi, ..._ := import("math")`, nil) // `..._` takes nothing it binds
	require.NoError(t, err)
}

// A variable is declared only by ':=' or 'var' (docs/language.md § Declaration and assignment): every other
// assignment to a plain name no scope declares is a compile error, wherever it stands.
func TestCompilerDeclaration(t *testing.T) {
	t.Parallel()
	const hint = "declare it: a := …"
	for _, src := range []string{
		`a = 1`, `a ?= 1`, `a += 1`, `a -= 1`, `a *= 2`, `a |= 1`, `a++`, `a--`, // top level
		`f := func() { a = 1 }`, `f := func() { a ?= 1 }`, `f := func() { a += 1 }`, `f := func() { a++ }`, // in a function
		`if true { a = 1 }`, `if true { a ?= 1 }`, `for i := 0; i < 1; i++ { a += 1 }`, `for _ in [1] { a++ }`, // in a block
		`for a = 0; a < 1; a++ {}`, `if a = 1; true {}`, // in a header's init
		`a, b = 1, 2`, `a, b = [1, 2]`, // several targets
	} {
		expectCompileErrorHint(t, src, "'a' is not declared", hint)
	}
	// declared before, in this scope or an enclosing one: '=' assigns
	for _, src := range []string{
		`a := 0; a = 1`, `any a; a = 1`, `any a = 0; a ?= 1`, `a := 0; f := func() { a = 1; a += 1; a++ }`,
		`a := 0; if true { a = 1 }`, `a := 0; for a = 0; a < 1; a++ {}`, `a := 0; b := 0; a, b = b, a`,
		`a := 0; b := 0; a, b = [1, 2]`,
	} {
		_, _, err := traceCompile(src, nil)
		require.NoError(t, err, src)
	}
	// a host binding is declared
	_, _, err := traceCompile(`a = 1; a ?= 2; a += 1; a++`, map[string]core.Value{"a": core.Undefined})
	require.NoError(t, err)
	// a declaration later in the source does not declare the name before it
	expectCompileErrorHint(t, `f := func() { a = 1 }; a := 0`, "'a' is not declared", hint)
	// the write reads the root first: an unresolved reference
	expectCompileError(t, `a.b = 1`, "unresolved reference 'a'")
	// a builtin has no storage: '=' is refused, ':=' shadows it
	expectCompileErrorHint(t, `len = 1`, "cannot assign to builtin 'len'", "declare it: len := …")
	expectCompileErrorHint(t, `len += 1`, "cannot assign to builtin 'len'", "")
	_, _, err = traceCompile(`len := 1`, nil)
	require.NoError(t, err)
	// the import is written out; a close declared name is offered beside the declaration
	expectCompileErrorHint(t, `io = import("io")`, "'io' is not declared", `declare it: io := import("io")`)
	expectCompileErrorHint(t, `total := 0; totl = total + 1`, "'totl' is not declared", "declare it: totl := …, or did you mean total?")
	expectCompileErrorHint(t, `f := func(count) { cnt += count }`, "'cnt' is not declared", "declare it: cnt := …")
}

// TestCompilerTypeCheck pins where a store into a typed variable is checked: a CheckType before every store whose
// value the compiler cannot prove exact, none for an undeclared variable (its stores are what they always were), and
// none where the value is of a declared type (a literal, a typed variable listing only declared types).
func TestCompilerTypeCheck(t *testing.T) {
	t.Parallel()
	checks := func(src string) (int, *vm.Bytecode) {
		b, trace, err := traceCompile(src, nil)
		require.NoError(t, err, "%s\n%s", src, strings.Join(trace, "\n"))
		n := countOpcode(b.MainFunction.Instructions, opcodes.CheckType)
		for _, f := range b.Static.CompiledFunctions {
			n += countOpcode(f.Instructions, opcodes.CheckType)
		}
		return n, b
	}
	for src, want := range map[string]int{
		// undeclared: never checked
		`x := 1; x = "a"; x += 1; x++; f := func() { x = 2 }; a, b := [1, 2]; a, b = 3, 4; for i, v in [1] {}`: 0,
		`any x = 1; x = "a"; any a, any ?b = [1]`:                                                              0,
		// exact: no check
		`int x = 1; x = 2; int ?y; y = undefined; string s = "a"; s = s`:   0,
		`int a = 1; int b = a; float | int c = b; function f = func() { }`: 0,
		// converted or unknown: checked
		`v := true; int x = v`: 1, `v := 1; int x = v`: 1, `int x = 1; x += 1`: 1, `int x = 1; x++`: 1,
		`int ?x; v := 1; x ?= v`: 1, `int ?a; int b = 1; b = a`: 1, `int x = 1; f := func() { v := 2; x = v }`: 1,
		`int q, int r = [1, 2]`: 2, `int q, any r = [1, 2]`: 1, `v := true; int a, int b = 1, v`: 1,
		// a constant accepted converted: stored as the converted constant, no check (a mutable result keeps it)
		`int x = true; float f = 3; decimal d = true; string s = 'a'; rune r = 97; byte b = 'A'; int ?y; y ?= true`: 0,
		`float | decimal x = 1 + 2; int a, float b = true, 2; string s = 'a'; s = 'b'`:                              0,
		`bytes b = "ab"`: 1, `runes r = "ab"`: 1,
		`for i, int v in [1] { }`: 1, `for int k, string v in ["a"] { }`: 2, `for int i = 0; i < 2; i++ { }`: 1,
		`int h, int ...t = [1, 2]`: 2,
	} {
		n, b := checks(src)
		require.Equal(t, want, n, "%s\n%s", src, strings.Join(b.MustFormatInstructions(), "\n"))
	}

	// the operands: the depth of the value below the top, the static entry, a typed rest's elements flag
	_, b := checks(`int q, string r, int ...t = [1, "a", 2]`)
	var got []bc.Instruction
	for _, in := range b.MainFunction.Instructions {
		if in.Op == opcodes.CheckType {
			got = append(got, in)
		}
	}
	require.Equal(t, 3, len(got))
	for k, in := range got {
		require.Equal(t, uint8(k), in.Op1) // q on top, then r, then t
		require.Equal(t, k == 2, in.Op2&bc.CheckElements != 0)
	}
	require.Equal(t, 3, len(b.Static.TypeChecks)) // one entry per variable: the site names it
	for k, want := range []string{"q int", "r string", "t int"} {
		tc := b.Static.TypeChecks[got[k].Op3]
		require.Equal(t, want, tc.Site.Name+" "+tc.Set.String())
		require.True(t, tc.Site.Form == core.StoreVariable, "%v", tc.Site.Form)
	}
	// the same variable stored twice shares its entry
	_, b = checks(`v := true; int x = v; x = v`)
	require.Equal(t, 1, len(b.Static.TypeChecks))

	// `float f = 3` pushes the converted constant, a float 3.0, and stores it
	n, b := checks(`float f = 3`)
	require.Equal(t, 0, n)
	insts := b.MainFunction.Instructions
	require.True(t, insts[0].Op == opcodes.LoadStaticPrimitive, "%v", insts)
	require.True(t, b.Static.Primitives[insts[0].Op3].Value() == core.FloatValue(3), "%v", b.Static.Primitives)
	require.True(t, insts[1].Op == opcodes.StoreGlobal, "%v", insts)
	n, b = checks(`int x = true`)
	require.Equal(t, 0, n)
	require.True(t, b.MainFunction.Instructions[0] == compiler.NewPushInt(1), "%v", b.MainFunction.Instructions)
}

func TestCompilerDeadCode(t *testing.T) {
	t.Parallel()
	expectCompile(t, `
func() {
	a := 4.0
	return a

	b := 5.0 // dead code from here
	c := a
	return b
}`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				4.0,
				5.0,
				compiledFunction(0, 0,
					compiler.NewLoadStaticPrimitive(0),
					compiler.NewDefineLocal(0),
					compiler.NewLoadLocal(0),
					compiler.NewReturn(true)))))

	expectCompile(t, `
func() {
	if true {
		return 5.0
		a := 4.0  // dead code from here
		b := a
		return b
	} else {
		return 4.0
		c := 5.0  // dead code from here
		d := c
		return d
	}
}`, bytecode(
		bc.Instructions{
			compiler.NewLoadStaticCompiledFunction(0),
			compiler.NewPop(),
			compiler.NewSuspend(),
		},
		static(
			5.0,
			4.0,
			compiledFunction(0, 0,
				compiler.NewPushBool(true),
				compiler.NewJumpFalsy(4),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewReturn(true),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewReturn(true)))))

	expectCompile(t, `
func() {
	a := 1.0
	for {
		if a == 5.0 {
			return 10.0
		}
		5.0 + 5.0
		return 20.0
		b := a
		return b
	}
}`, bytecode(
		bc.Instructions{
			compiler.NewLoadStaticCompiledFunction(0),
			compiler.NewPop(),
			compiler.NewSuspend(),
		},
		static(
			1.0,
			5.0,
			10.0,
			20.0,
			compiledFunction(0, 0,
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewDefineLocal(0),
				compiler.NewLoadLocal(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewEqual(),
				compiler.NewJumpFalsy(8),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewReturn(true),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(11),
				compiler.NewPop(),
				compiler.NewLoadStaticPrimitive(3),
				compiler.NewReturn(true)))))

	expectCompile(t, `
func() {
	if true {
		return 5.0
		a := 4.0  // dead code from here
		b := a
		return b
	} else {
		return 4.0
		c := 5.0  // dead code from here
		d := c
		return d
	}
}`, bytecode(
		bc.Instructions{
			compiler.NewLoadStaticCompiledFunction(0),
			compiler.NewPop(),
			compiler.NewSuspend(),
		},
		static(
			5.0,
			4.0,
			compiledFunction(0, 0,
				compiler.NewPushBool(true),
				compiler.NewJumpFalsy(4),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewReturn(true),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewReturn(true)))))

	expectCompile(t, `
func() {
	if true {
		return
	}

    return

    return 123.0
}`, bytecode(
		bc.Instructions{
			compiler.NewLoadStaticCompiledFunction(0),
			compiler.NewPop(),
			compiler.NewSuspend(),
		},
		static(
			123.0,
			compiledFunction(0, 0,
				compiler.NewPushBool(true),
				compiler.NewJumpFalsy(3),
				compiler.NewReturn(false),
				compiler.NewReturn(false)))))

	expectCompile(t, `
func() {
	return
	if true {
		return 1.0
	} else {
		return 2.0
	}
}`,
		bytecode(
			bc.Instructions{
				compiler.NewLoadStaticCompiledFunction(0),
				compiler.NewPop(),
				compiler.NewSuspend(),
			},
			static(
				1.0,
				2.0,
				compiledFunction(0, 0,
					compiler.NewReturn(false)))))
}

func TestCompilerScopes(t *testing.T) {
	t.Parallel()
	expectCompile(t, `
if a := 1.0; a {
    a = 2.0
	b := a
} else {
    a = 3.0
	b := a
}`, bytecode(
		bc.Instructions{
			compiler.NewLoadStaticPrimitive(0),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewJumpFalsy(9),
			compiler.NewLoadStaticPrimitive(1),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewStoreGlobal(1),
			compiler.NewJump(13),
			compiler.NewLoadStaticPrimitive(2),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewStoreGlobal(2),
			compiler.NewSuspend(),
		},
		static(
			1.0,
			2.0,
			3.0)))

	expectCompile(t, `
if any a = 1.0; a {
    a = 2.0
	b := a
} else {
    a = 3.0
	b := a
}`, bytecode(
		bc.Instructions{
			compiler.NewLoadStaticPrimitive(0),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewJumpFalsy(9),
			compiler.NewLoadStaticPrimitive(1),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewStoreGlobal(1),
			compiler.NewJump(13),
			compiler.NewLoadStaticPrimitive(2),
			compiler.NewStoreGlobal(0),
			compiler.NewLoadGlobal(0),
			compiler.NewStoreGlobal(2),
			compiler.NewSuspend(),
		},
		static(
			1.0,
			2.0,
			3.0)))

	expectCompile(t, `
func() {
	if a := 1.0; a {
    	a = 2.0
		b := a
	} else {
    	a = 3.0
		b := a
	}
}`, bytecode(
		bc.Instructions{
			compiler.NewLoadStaticCompiledFunction(0),
			compiler.NewPop(),
			compiler.NewSuspend(),
		},
		static(
			1.0,
			2.0,
			3.0,
			compiledFunction(0, 0,
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewDefineLocal(0),
				compiler.NewLoadLocal(0),
				compiler.NewJumpFalsy(9),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewStoreLocal(0),
				compiler.NewLoadLocal(0),
				compiler.NewDefineLocal(1),
				compiler.NewJump(13),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewStoreLocal(0),
				compiler.NewLoadLocal(0),
				compiler.NewDefineLocal(1),
				compiler.NewReturn(false)))))
}

func TestCompiler_custom_extension(t *testing.T) {
	t.Parallel()
	pathFileSource := "../testdata/issue286/test.yb"

	src, err := os.ReadFile(pathFileSource)
	require.NoError(t, err)

	// Escape hashbang
	if len(src) > 1 && string(src[:2]) == "#!" {
		copy(src, "//")
	}

	fileSet := ast.NewFileSet()
	srcFile := fileSet.AddFile(filepath.Base(pathFileSource), -1, len(src))

	c := compiler.NewCompiler(compiler.O0(), nil, srcFile, nil, nil, nil)
	root, err := os.OpenRoot(filepath.Dir(pathFileSource))
	require.NoError(t, err)
	defer root.Close()
	require.NoError(t, c.MountModules("", root.FS()))
	c.AllowAllModules() // the script imports os and io, which are not pure

	// the modules are *.yb files
	require.NoError(t, c.SetModuleFileExt(".yb"))

	err = c.Compile(srcFile, src, nil)
	require.NoError(t, err)
}

func TestCompilerNew_default_file_extension(t *testing.T) {
	t.Parallel()
	input := "{}"
	fileSet := ast.NewFileSet()
	file := fileSet.AddFile("test", -1, len(input))

	c := compiler.NewCompiler(compiler.O0(), nil, file, nil, nil, nil)
	require.Equal(t, ".kvn", c.ModuleFileExt(), "newly created compiler object must have the default extension")
}

func TestCompilerSetModuleFileExt_validation(t *testing.T) {
	t.Parallel()
	file := ast.NewFileSet().AddFile("test", -1, 0)
	c := compiler.NewCompiler(compiler.O0(), nil, file, nil, nil, nil)
	for _, test := range []struct {
		ext        string
		expect     string
		requireErr bool
	}{
		{".kvn", ".kvn", false},
		{"", ".kvn", true},
		{".", ".kvn", true},
		{"foo", ".kvn", true},
		{"foo.bar", ".kvn", true},
		{"foo.", ".kvn", true},
		{".a.b", ".kvn", true},
		{".a/b", ".kvn", true},
		{". ", ".kvn", true},
		{".\x00", ".kvn", true},
		{".a\\b", ".kvn", true},
		{".é", ".kvn", true},
		{".fin_v2", ".fin_v2", false},
		{".k-1", ".k-1", false},
		{".yb", ".yb", false},
		{".rules", ".rules", false},
	} {
		err := c.SetModuleFileExt(test.ext)
		require.Equal(t, test.requireErr, err != nil, test.ext)
		require.Equal(t, test.expect, c.ModuleFileExt(), test.ext)
	}
}

// TestFunctionInfo pins the descriptor the compiler gives each function literal: the template spelled from the
// parameter list as written, a pair that agrees with the layout dispatch reads (Arity, VarArgs), the literal's
// resolved location, its name (TestFunctionNames has the rule) and its result declaration as written ("" when none,
// a value by its source text). The main body is "()" at its file's
// start, named by the file's stem.
func TestFunctionInfo(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		src      string
		template string
		at       int    // the literal's offset in src
		result   string // FuncInfo.Result
	}{
		{`f := func() {}`, "()", 5, ""},
		{`f := func(a) { return a }`, "(a)", 5, ""},
		{`f := func(a, b) { return a + b }`, "(a, b)", 5, ""},
		{`f := func(...rest) { return rest }`, "(...rest)", 5, ""},
		{`f := func(a, ...rest) { return rest }`, "(a, ...rest)", 5, ""},
		{`f := func(_, _) { return 1 }`, "(_, _)", 5, ""},
		{`f := func(_, b, ...c) { return b }`, "(_, b, ...c)", 5, ""},
		{`f := func(ключ, x2) { return x2 }`, "(ключ, x2)", 5, ""},
		{`f := func(a) any r { r = a }`, "(a)", 5, "any r"},
		{`f := func(a) any { return a }`, "(a)", 5, "any"},
		{`f := func(a) any ?r = a  *  2 { }`, "(a)", 5, "any ?r = a * 2"},
		{`f := func(a) any q = 1 + 1, any r { }`, "(a)", 5, "any q = 1 + 1, any r"},
		{`f := func(a) any, any { return a, a }`, "(a)", 5, "any, any"},
		{`f := x => x`, "(x)", 5, ""},
		{`f := (a, b) => a`, "(a, b)", 5, ""},
		{`f := () => 1`, "()", 5, ""},
		{`f := _ + 1`, "(_)", 5, ""},
		{`f := _ + _`, "(_, _)", 5, ""},
	} {
		b := compileSrc(t, c.src)
		require.Equal(t, 1, len(b.Static.CompiledFunctions), c.src)
		fn := b.Static.CompiledFunctions[0]
		info := fn.Info
		require.Equal(t, c.template, info.Sig.Template(), c.src)
		require.Equal(t, fn.Arity(), info.Sig.Arity(), c.src)
		require.Equal(t, fn.VarArgs, info.Sig.IsVariadic(), c.src)
		require.Equal(t, "f", info.Name, c.src)
		require.Equal(t, c.result, info.Result, c.src)
		require.True(t, info.Loc == core.Loc{File: "test", Line: 1, Column: c.at + 1}, "%s: %+v", c.src, info.Loc)

		main := b.MainFunction.Info
		require.Equal(t, "()", main.Sig.Template(), c.src)
		require.Equal(t, "test", main.Name, c.src)
		require.True(t, main.Loc == core.Loc{File: "test", Line: 1, Column: 1}, "%s: %+v", c.src, main.Loc)
	}
}

// TestFunctionNames pins the static-path rule a function literal is named by: walking outward from the literal, each
// static step — the variable bound, a `.field` or constant string index target, a literal record key — adds a
// segment; the first other step (an integer or computed index, an array element, a call argument, a branch of
// `if … then … else`) ends the walk, and no segment at all is an anonymous function (""). A nested literal's body starts afresh. The
// names are the same at every optimization level. Names are compared as a sorted list over the static pool.
func TestFunctionNames(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		src   string
		names []string
	}{
		{`f := func() {}`, []string{"f"}},
		{`any f = func() {}`, []string{"f"}},
		{`f := 0; f = func() {}`, []string{"f"}},
		{`f := (func() {})`, []string{"f"}},
		{`g := x => x`, []string{"g"}},
		{`g := (a, b) => a + b`, []string{"g"}},
		{`foo := func(a, b) { return a + b }; f := foo(_, 1)`, []string{"f", "foo"}},
		{`a, b := func() {}, func(x) { return x }`, []string{"a", "b"}},
		{`_, b := func() {}, func(x) { return x }`, []string{"", "b"}},
		{`_ = func() {}`, []string{""}},
		{`x := {}; x = {a: {b: func() {}}}`, []string{"x.a.b"}},
		{`x := {"my key": func() {}}`, []string{"x.my key"}},
		{`obj := {}; obj.h = func() {}`, []string{"obj.h"}},
		{`obj := {}; obj["h"] = func() {}`, []string{"obj.h"}},
		{`obj := {}; obj.a = {b: func() {}}`, []string{"obj.a.b"}},
		{`a := {b: {}}; a.b.c = func() {}`, []string{"a.b.c"}},
		{`arr := [0]; arr[0] = func() {}`, []string{""}},
		{`arr := [{}]; arr[0].h = func() {}`, []string{"h"}},
		{`fs := [func() {}]`, []string{""}},
		{`obj := {}; k := "h"; obj[k] = func() {}`, []string{""}},
		{`x := [{h: func() {}}]`, []string{"h"}},
		{`g := func() { return {h: func() {}} }`, []string{"g", "h"}},
		{`k := func(a) { return a }; k({h: func() {}})`, []string{"h", "k"}},
		{`k := func(a) { return a }; k(func() {})`, []string{"", "k"}},
		{`h := func(c) { return if c then func() {} else func(a) { return a } }`, []string{"", "", "h"}},
		{`f := func() { g := func() {}; return func(a) { return a } }`, []string{"", "f", "g"}},
		{`x := {}; x.a = func() { return func(a) { return a } }`, []string{"", "x.a"}},
		{`func() {}()`, []string{""}},
	} {
		for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
			fileSet := ast.NewFileSet()
			srcFile := fileSet.AddFile("test", -1, len(c.src))
			comp := compiler.NewCompiler(level, nil, srcFile, nil, nil, nil)
			require.NoError(t, comp.Compile(srcFile, []byte(c.src), nil), c.src)
			b := comp.Bytecode()
			var names []string
			for _, fn := range b.Static.CompiledFunctions {
				names = append(names, fn.Info.Name)
			}
			slices.Sort(names)
			require.True(t, slices.Equal(c.names, names), "%s (passes %d): %q", c.src, level.MaxPasses, names)
			require.Equal(t, "test", b.MainFunction.Info.Name, c.src)
		}
	}
}

// TestModuleFunctionNames pins the module root of the static path: an exported top-level name is rooted at the
// module's name — its path from the mount root (`lib/math_utils`) — whether exported by its declaration or by name,
// and the module body is named by it; a module's other bindings are named as anywhere else. Same at every
// optimization level.
func TestModuleFunctionNames(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"lib/math_utils.kvn": {Data: []byte(`helper := func(x) { return x }; export square := func(x) { return helper(x) * x }; cube := x => x * x * x; export cube`)},
		"double.kvn":         {Data: []byte(`export double := func(x) { return x * 2 }`)},
		"rules.v2.kvn":       {Data: []byte(`export check := {amount: func(a) { return a > 0 }}`)},
	}
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
		src := `a := import("double"); b := import("lib/math_utils"); c := import("rules.v2")`
		fileSet := ast.NewFileSet()
		srcFile := fileSet.AddFile("q.kvn", -1, len(src))
		comp := compiler.NewCompiler(level, nil, srcFile, nil, nil, nil)
		require.NoError(t, comp.MountModules("", fsys))
		require.NoError(t, comp.Compile(srcFile, []byte(src), nil))
		b := comp.Bytecode()
		var names []string
		for _, fn := range b.Static.CompiledFunctions {
			names = append(names, fn.Info.Name)
		}
		slices.Sort(names)
		want := []string{"double", "double.double", "helper", "lib/math_utils", "lib/math_utils.cube", "lib/math_utils.square", "rules.v2", "rules.v2.check.amount"}
		require.True(t, slices.Equal(want, names), "passes %d: %q", level.MaxPasses, names)
		require.Equal(t, "q", b.MainFunction.Info.Name)
	}
}
