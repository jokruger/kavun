package vm_test

import (
	"bytes"
	"io/fs"
	"math/rand"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/vm"
)

// disassemble compiles src (file d.kvn, O0) and answers its listing.
func disassemble(t *testing.T, src string) string {
	t.Helper()
	return disassembleMounted(t, src, nil)
}

// disassembleMounted is disassemble with source modules mounted at the root.
func disassembleMounted(t *testing.T, src string, modules fs.FS) string {
	t.Helper()
	fset := ast.NewFileSet()
	f := fset.AddFile("d.kvn", -1, len(src))
	c := compiler.NewCompiler(compiler.O0(), nil, f, nil, nil, nil)
	if modules != nil {
		require.NoError(t, c.MountModules("", modules))
	}
	require.NoError(t, c.Compile(f, []byte(src), nil))
	var out bytes.Buffer
	require.NoError(t, c.Bytecode().Disassemble(&out))
	return out.String()
}

// hasRow reports whether listing has a row whose fields, after the line column and offset, start with want's
// fields (whitespace-insensitive): `LOAD_LOCAL 0 (x)`.
func hasRow(listing, want string) bool {
	w := strings.Join(strings.Fields(want), " ")
	for _, line := range strings.Split(listing, "\n") {
		if strings.Contains(strings.Join(strings.Fields(line), " "), w) {
			return true
		}
	}
	return false
}

func TestDisassemble(t *testing.T) {
	t.Parallel()
	out := disassemble(t, `add := func(a, b = 2) { return a + b }
n := 0
for i := 0; i < 3; i++ { n += add(i) }
s := "abc".pad_start(5)
k := 7
mk := func(x) { return func(y) { return x + y + k } }
`)
	for _, want := range []string{
		"main d.kvn\n  globals 7, locals 0, max stack",
		"function #0 add d.kvn:1:8 (a, b = 2)\n  params 2 (1 optional), locals 2, free 0, max stack 2\n",
		"function #1 anonymous d.kvn:6:24 (y)\n  params 1, locals 1, free 1, max stack",
		"function #2 mk d.kvn:6:7 (x)\n",
	} {
		require.True(t, strings.Contains(out, want), "want %q in\n%s", want, out)
	}
	for _, want := range []string{
		"1 0 LOAD_STATIC_COMPILED_FUNCTION 0 (#0 add)", // a line where it changes, then offset
		"STORE_GLOBAL 0",
		"JUMP_PASSED 1, 3 (b, to 3)", // a parameter named from the template
		">> 3 LOAD_LOCAL 0 (a)",      // a jump target
		"BINARY_OP 11 (+)",
		"BINARY_OP 38 (<)",
		"JUMP_FALSY",
		"CALL_FUNCTION 0, 1 (1 arg)",
		`LOAD_STATIC_STRING 0 ("abc")`,
		"CALL_MEMBER 1, 224, 1 (.pad_start, 1 arg)",
		"PUSH_INT 7 (7)",
		"LOAD_FREE 0",
		"MAKE_CLOSURE 1, 1 (#1 anonymous, 1 free)",
		"LOAD_LOCAL_PTR 0 (x)",
		"RETURN 1 (a value)",
		"SUSPEND",
	} {
		require.True(t, hasRow(out, want), "want row %q in\n%s", want, out)
	}
	// a long constant is cut
	out = disassemble(t, `s := "`+strings.Repeat("x", 100)+`"`)
	require.True(t, hasRow(out, `LOAD_STATIC_STRING 0 ("`+strings.Repeat("x", 38)+`…)`), out)
}

// Every opcode has a name and its own operand decoding; a listing of any instruction, whatever its operands and
// however the pool lacks what they name, never panics.
func TestDisassembleEveryOpcode(t *testing.T) {
	t.Parallel()
	for op := range opcodes.StoreModule + 1 {
		o := bc.Opcode(op)
		require.False(t, strings.HasPrefix(o.String(), "UNKNOWN"), "opcode %d has no name", op)
		require.True(t, vm.DisasmDecodes(o), "opcode %s is not decoded", o)
		for _, in := range []bc.Instruction{{Op: o}, {Op: o, Op1: 0xff, Op2: 0xffff, Op3: 0xffffffff}} {
			proto := &core.FunctionProto{Instructions: bc.Instructions{in}}
			b := &vm.Bytecode{MainFunction: &core.CompiledFunction{FunctionProto: proto}}
			var out bytes.Buffer
			require.NoError(t, b.Disassemble(&out))
			require.True(t, strings.Contains(out.String(), o.String()), out.String())
		}
	}
	// an opcode past the table is listed by number with its raw operands
	b := &vm.Bytecode{MainFunction: &core.CompiledFunction{FunctionProto: &core.FunctionProto{
		Instructions: bc.Instructions{{Op: 200, Op1: 1, Op2: 2, Op3: 3}},
	}}}
	var out bytes.Buffer
	require.NoError(t, b.Disassemble(&out))
	require.True(t, strings.Contains(out.String(), "UNKNOWN_OPCODE 200"), out.String())
}

// The rows name what the VM reads: a named result by its index among the named results, a free variable's name
// kept for its refusal, the skip of an initialised module; constants are spelled as the source spells them.
func TestDisassembleDecodesAsTheVMReads(t *testing.T) {
	t.Parallel()
	out := disassemble(t, `f := func(a, b) int q, string r { return }
g := func() { c := 0; inc := func() { c = c + 1 }; inc(); return c }
u := u"é\n"
x := re"a\nb\"c"
int p, int w = [1, 2]
`)
	for _, want := range []string{
		"CHECK_RESULT 0, 0 (q, int q)", // named result 0 is the slot after the parameters, not parameter a
		"CHECK_RESULT 1, 1 (r, string r)",
		"STORE_FREE 1, 0 (c)",
		`LOAD_STATIC_RUNES 0 (u"é\n")`,
		`LOAD_STATIC_REGEX 0 (re"a\nb\"c")`,
		"UNPACK 2, 5, 0 (p, w, declared int)",
	} {
		require.True(t, hasRow(out, want), "want row %q in\n%s", want, out)
	}
	require.False(t, strings.Contains(out, `uu"`), out)

	out = disassembleMounted(t, "m := import(\"lib/m\")\n", fstest.MapFS{"lib/m.kvn": {Data: []byte("export k := 1\n")}})
	for _, want := range []string{
		"IMPORT_MODULE 0, 0 (#0 lib/m, initialised: to 3)",
		">> 3 STORE_GLOBAL 0", // ip += 2 past CallFunction and StoreModule, then the loop's ip++
		"module #0 lib/m ",
	} {
		require.True(t, hasRow(out, want), "want row %q in\n%s", want, out)
	}

	// a regex the raw literal cannot spell is shown in the constructor form
	require.Equal(t, `re"a\nb\"c"`, vm.DisasmRegexLiteral(`a\nb\"c`))
	require.Equal(t, `regex("a\"b")`, vm.DisasmRegexLiteral(`a"b`))
	require.Equal(t, `regex("a\nb")`, vm.DisasmRegexLiteral("a\nb"))
	require.Equal(t, `regex("a\\")`, vm.DisasmRegexLiteral(`a\`))
}

// Text from the bytecode never reaches the listing raw: a name from data is quoted, a control character escaped.
func TestDisassembleEscapesText(t *testing.T) {
	t.Parallel()
	out := disassemble(t, `r := {"a\nb\x1b": func() {}}`)
	require.True(t, strings.Contains(out, `function #0 "r.a\nb\x1b" d.kvn:1:19 ()`+"\n"), out)
	require.True(t, hasRow(out, `LOAD_STATIC_COMPILED_FUNCTION 0 (#0 "r.a\nb\x1b")`), out)
	requireClean(t, out)

	// names in a crafted pool: bindings, file, enum-free tables
	b := &vm.Bytecode{
		Bindings: []string{"a\x1b[31m", "plain"},
		MainFunction: &core.CompiledFunction{FunctionProto: &core.FunctionProto{Instructions: bc.Instructions{
			{Op: opcodes.LoadGlobal, Op3: 0}, {Op: opcodes.LoadGlobal, Op3: 1},
			{Op: opcodes.AccessProperty, Op3: 0}, {Op: opcodes.StoreFree, Op2: 1},
			{Op: opcodes.Return, Op1: 2}, {Op: opcodes.Immutable, Op1: 2},
		}}},
		Static: core.Static{
			Strings: []string{"x\u202ey"},
			CompiledFunctions: []core.CompiledFunction{
				{FunctionProto: &core.FunctionProto{Info: core.FuncInfo{Name: "f\r", Loc: core.Loc{File: "e\x1bvil.kvn", Line: 1}, Result: "int \x07r"}}},
				{},
			},
		},
	}
	out = listing(t, b)
	requireClean(t, out)
	for _, want := range []string{
		`LOAD_GLOBAL 0 ("a\x1b[31m")`,
		"LOAD_GLOBAL 1 (plain)",
		`ACCESS_PROPERTY 0, 0, 0 (."x\u202ey")`,
		`STORE_FREE 1, 0 ("x\u202ey")`,
		"RETURN 2",              // the VM reads a value only for Op1 == 1
		"IMMUTABLE 2 (shallow)", // deep only for Op1 == 1
	} {
		require.True(t, hasRow(out, want), "want row %q in\n%s", want, out)
	}
	require.False(t, hasRow(out, "RETURN 2 (a value)"), out)
	require.True(t, strings.Contains(out, `function #0 "f\r" e\x1bvil.kvn:1 int \ar`), out)
	require.True(t, strings.Contains(out, "function #1 (no code)\n"), out) // a nil proto in the pool, not "main"
}

// requireClean fails when a listing holds a control character other than its line breaks.
func requireClean(t *testing.T, out string) {
	t.Helper()
	for i, r := range out {
		require.True(t, r == '\n' || (r >= 0x20 && r != 0x7f && r != 0x202e), "raw %U at %d in\n%s", r, i, out)
	}
}

// listing disassembles b, which must not fail.
func listing(t *testing.T, b *vm.Bytecode) string {
	t.Helper()
	var out bytes.Buffer
	require.NoError(t, b.Disassemble(&out))
	return out.String()
}

// Crafted bytecode is listed with its bad parts marked, never a panic: the known probes, then random units.
func TestDisassembleMalformed(t *testing.T) {
	t.Parallel()
	main := func(ins ...bc.Instruction) *core.CompiledFunction {
		return &core.CompiledFunction{FunctionProto: &core.FunctionProto{Instructions: ins}}
	}
	prim := bc.Instruction{Op: opcodes.LoadStaticPrimitive}
	for _, b := range []*vm.Bytecode{
		nil,
		{},
		{MainFunction: main(prim), Static: core.Static{Primitives: []core.Primitive{{Type: value.String, Data: 1}}}},
		{MainFunction: main(prim), Static: core.Static{Primitives: []core.Primitive{{Type: value.Array}}}},
		{MainFunction: main(prim), Static: core.Static{Primitives: []core.Primitive{{Type: value.Reserved9}}}},
		{MainFunction: main(bc.Instruction{Op: opcodes.LoadStaticRegex}), Static: core.Static{Regexes: []*core.Regex{{}}}},
		{MainFunction: main(), Static: core.Static{CompiledFunctions: []core.CompiledFunction{
			{FunctionProto: &core.FunctionProto{NumLocals: -1, NumParameters: -3, NamedResults: -1,
				Instructions: bc.Instructions{{Op: opcodes.CheckResult, Op1: 0xff}, {Op: opcodes.LoadLocal, Op3: 0xffffffff}}}},
			{FunctionProto: &core.FunctionProto{NumLocals: 1 << 40, NumParameters: 1 << 40, NamedResults: 1 << 40}},
		}}},
	} {
		out := listing(t, b)
		requireClean(t, out)
	}
	out := listing(t, &vm.Bytecode{MainFunction: main(prim), Static: core.Static{Primitives: []core.Primitive{{Type: value.String}}}})
	require.True(t, hasRow(out, "LOAD_STATIC_PRIMITIVE 0 (<bad constant>)"), out)
	out = listing(t, &vm.Bytecode{MainFunction: main(bc.Instruction{Op: opcodes.LoadStaticRegex}), Static: core.Static{Regexes: []*core.Regex{{}}}})
	require.True(t, hasRow(out, "LOAD_STATIC_REGEX 0 (<bad constant>)"), out)

	rng := rand.New(rand.NewSource(20261222))
	text := func() string {
		bs := make([]byte, rng.Intn(6))
		rng.Read(bs)
		return string(bs)
	}
	for range 300 {
		b := &vm.Bytecode{Bindings: []string{text(), text()}}
		for range rng.Intn(4) {
			b.Static.Strings = append(b.Static.Strings, text())
			b.Static.Primitives = append(b.Static.Primitives, core.Primitive{Type: uint8(rng.Intn(256)), Data: rng.Uint64()})
			b.Static.Runes = append(b.Static.Runes, core.Runes{Elements: []rune{rune(rng.Int31()), -1}})
			b.Static.Bytes = append(b.Static.Bytes, core.Bytes{Elements: []byte(text())})
			b.Static.Times = append(b.Static.Times, time.Unix(rng.Int63(), 0))
			b.Static.Regexes = append(b.Static.Regexes, nil, &core.Regex{})
			b.Static.Enums = append(b.Static.Enums, nil)
			b.Static.Unpacks = append(b.Static.Unpacks, []core.UnpackTarget{{Name: text(), Kind: core.UnpackKind(rng.Intn(8))}})
			b.Static.TypeChecks = append(b.Static.TypeChecks, core.TypeCheck{})
			b.Static.FormatSpecs = append(b.Static.FormatSpecs, core.FormatSpec{Text: text()})
		}
		unit := func() core.CompiledFunction {
			if rng.Intn(5) == 0 {
				return core.CompiledFunction{}
			}
			p := &core.FunctionProto{
				NumLocals: rng.Intn(9) - 4, NumParameters: rng.Intn(9) - 4, NamedResults: rng.Intn(5) - 2,
				NumOptional: rng.Intn(5) - 2, MaxStack: rng.Intn(9) - 4, VarArgs: rng.Intn(2) == 0,
				Info:      core.FuncInfo{Name: text(), Result: text(), Loc: core.Loc{File: text(), Line: rng.Intn(3)}},
				SourceMap: map[int]core.Pos{0: core.Pos(rng.Intn(100) - 10)},
			}
			for range rng.Intn(12) {
				in := bc.Instruction{Op: bc.Opcode(rng.Intn(int(opcodes.StoreModule) + 4)), Op1: uint8(rng.Intn(256)),
					Op2: uint16(rng.Intn(1 << 16)), Op3: rng.Uint32() % 8}
				if rng.Intn(4) == 0 {
					in.Op3 = rng.Uint32()
				}
				p.Instructions = append(p.Instructions, in)
			}
			return core.CompiledFunction{FunctionProto: p}
		}
		mu := unit()
		b.MainFunction = &mu
		for range rng.Intn(3) {
			b.Static.CompiledFunctions = append(b.Static.CompiledFunctions, unit())
		}
		if rng.Intn(2) == 0 {
			b.FileSet = ast.NewFileSet()
			b.FileSet.AddFile(text(), -1, rng.Intn(20))
		}
		requireClean(t, listing(t, b))
	}
}
