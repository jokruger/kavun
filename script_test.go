package kavun_test

import (
	"bytes"
	"errors"
	"math/rand"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/vm"
)

func compileError(t *testing.T, input string, vars map[string]any) {
	s := kavun.NewScript([]byte(input))
	for n := range vars {
		s.AddBindings(n)
	}
	_, err := s.Compile()
	require.Error(t, err)
}

func compile(t *testing.T, input string, vars map[string]any) *kavun.Compiled {
	s := kavun.NewScript([]byte(input))
	for n := range vars {
		s.AddBindings(n)
	}

	c, err := s.Compile()
	require.NoError(t, err)
	for n, v := range vars {
		err := c.Set(n, kavun.MustValueOf(v))
		require.NoError(t, err)
	}

	return c
}

func compiledRun(t *testing.T, c *kavun.Compiled) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	err := c.Run(machine)
	require.NoError(t, err)
}

func compiledGet(t *testing.T, c *kavun.Compiled, name string, expected any) {
	e, err := kavun.ValueOf(expected)
	require.NoError(t, err)
	v, err := c.Get(name)
	require.NoError(t, err)
	require.NotNil(t, v)
	require.Equal(t, e, v)
}

func TestScript_Run(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	s := kavun.NewScript([]byte(`a := b; c = b`), "b", "c")
	c, err := s.Compile()
	require.NoError(t, err)

	err = c.Set("b", core.IntValue(5))
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)

	r, err := c.Get("c")
	require.NoError(t, err)
	require.Equal(t, int64(5), r.Interface())

	r, err = c.Get("a")
	require.Error(t, err, "binding for variable 'a' not found")
	require.Equal(t, nil, r.Interface())
}

func TestScript_SetGet(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	s := kavun.NewScript([]byte(`a = b; c = test(b); d = test(5)`), "a", "b", "c", "d", "test")
	c, err := s.Compile()
	require.NoError(t, err)

	require.NoError(t, c.Set("b", core.IntValue(5)))           // b = 5
	require.NoError(t, c.Set("b", core.NewStringValue("foo"))) // b = "foo"  (re-define before compilation)
	require.NoError(t, err)

	require.NoError(t, c.Set("test", core.NewBuiltinClosureValue("test", core.SignatureOf(1, false), func(v core.VM, args []core.Value) (core.Value, error) {
		if len(args) > 0 {
			if args[0].Type == value.Int {
				return core.IntValue(int64(args[0].Data) + 1), nil
			}
		}
		return core.IntValue(0), nil
	})))

	require.NoError(t, c.Run(machine))

	r, err := c.Get("a")
	require.NoError(t, err)
	require.Equal(t, "foo", r.Interface())

	r, err = c.Get("b")
	require.NoError(t, err)
	require.Equal(t, "foo", r.Interface())

	r, err = c.Get("c")
	require.NoError(t, err)
	require.Equal(t, int64(0), r.Interface())

	r, err = c.Get("d")
	require.NoError(t, err)
	require.Equal(t, int64(6), r.Interface())
}

func TestScript_RecurrentRun(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	s := kavun.NewScript([]byte(`
count += 1
arr[0] += step
out = count + arr[0]
`), "count", "arr", "step", "out")

	c, err := s.Compile()
	require.NoError(t, err)

	require.NoError(t, c.Set("count", core.IntValue(0)))
	require.NoError(t, c.Set("arr", core.NewArrayValue([]core.Value{core.IntValue(10)}, false)))
	require.NoError(t, c.Set("step", core.IntValue(1)))
	require.NoError(t, c.Set("out", core.Undefined))

	// Run #1: uses initial globals.
	require.NoError(t, c.Run(machine))
	v, err := c.Get("count")
	require.NoError(t, err)
	require.Equal(t, core.IntValue(1), v)
	v, err = c.Get("arr")
	require.NoError(t, err)
	require.Equal(t, core.NewArrayValue([]core.Value{core.IntValue(11)}, false), v)
	v, err = c.Get("out")
	require.NoError(t, err)
	require.Equal(t, core.IntValue(12), v)

	// Run #2: uses updated globals from previous run.
	require.NoError(t, c.Run(machine))
	v, err = c.Get("count")
	require.NoError(t, err)
	require.Equal(t, core.IntValue(2), v)
	v, err = c.Get("arr")
	require.NoError(t, err)
	require.Equal(t, core.NewArrayValue([]core.Value{core.IntValue(12)}, false), v)
	v, err = c.Get("out")
	require.NoError(t, err)
	require.Equal(t, core.IntValue(14), v)

	// Update globals and verify recurrent runs use updated values.
	require.NoError(t, c.Set("count", core.IntValue(100)))
	require.NoError(t, c.Set("arr", core.NewArrayValue([]core.Value{core.IntValue(1)}, false)))
	require.NoError(t, c.Set("step", core.IntValue(2)))

	require.NoError(t, c.Run(machine))
	v, err = c.Get("count")
	require.NoError(t, err)
	require.Equal(t, core.IntValue(101), v)
	v, err = c.Get("arr")
	require.NoError(t, err)
	require.Equal(t, core.NewArrayValue([]core.Value{core.IntValue(3)}, false), v)
	v, err = c.Get("out")
	require.NoError(t, err)
	require.Equal(t, core.IntValue(104), v)
}

func TestScript_O3_PredeclaredGlobalsAreNotEliminated(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	s := kavun.NewScript([]byte(`
tmp := 10
res = tmp + 32
`), "res")
	s.SetOptimizationConfig(compiler.O3())

	c, err := s.Compile()
	require.NoError(t, err)

	// Host-facing globals must remain writable under O3; they are part of the
	// script/compiler interface contract.
	require.NoError(t, c.Set("res", core.Undefined))
	require.NoError(t, c.Run(machine))
	v, err := c.Get("res")
	require.NoError(t, err)
	require.Equal(t, core.IntValue(42), v)
}

// A script declares its own variables (':=' / 'var'); a binding is a variable the host declares, so '=' and every
// other assignment work on it without a declaration in the script.
func TestScript_Declaration(t *testing.T) {
	for _, src := range []string{`a = 1`, `a ?= 1`, `a += 1`, `a++`, `f := func() { a = 1 }`} {
		_, err := kavun.NewScript([]byte(src)).Compile()
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), "'a' is not declared"), err.Error())
		var ce *compiler.CompilerError
		require.True(t, errors.As(err, &ce), "%T", err)
		require.Equal(t, "declare it: a := …", ce.Hint)
	}

	// following the hint: the script declares the name
	c, err := kavun.NewScript([]byte(`a := 1; a += 1; a++; out = a`), "out").Compile()
	require.NoError(t, err)
	require.NoError(t, c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
	require.Equal(t, int64(3), c.MustGet("out").Interface())

	// the host declares a binding: the script assigns it
	s := kavun.NewScript([]byte(`a = 2; b ?= 5; a += b; a++`), "a")
	s.AddBindings("b")
	c, err = s.Compile()
	require.NoError(t, err)
	require.NoError(t, c.Set("b", core.IntValue(1)))
	require.NoError(t, c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
	require.Equal(t, int64(4), c.MustGet("a").Interface())

	// '=' on a binding is a write, never a declaration: a read before it sees the host's value at every level
	for _, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
		s := kavun.NewScript([]byte(`y := x + 1; x = 5; out = y`), "x", "out")
		s.SetOptimizationConfig(oc)
		c, err := s.Compile()
		require.NoError(t, err)
		require.NoError(t, c.Set("x", core.IntValue(1)))
		require.NoError(t, c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
		require.Equal(t, int64(2), c.MustGet("out").Interface())
		require.Equal(t, int64(5), c.MustGet("x").Interface())
	}

	// the same for every pass that tracks a variable's writes: a copy of a binding (copyPropagation), a binding the
	// script never reads after writing it (eliminateDeadAssignments), a copy of a copy, a literal written into a
	// binding read before (propagateConstants)
	for _, tc := range []struct {
		src      string
		bindings []string
		want     map[string]int64
	}{
		{`y := x; x = 6; out = y`, []string{"x", "out"}, map[string]int64{"out": 2, "x": 6}},
		{`y := x; z := y; x = 6; out = z`, []string{"x", "out"}, map[string]int64{"out": 2, "x": 6}},
		{`y := x; x = y + 4; out = y`, []string{"x", "out"}, map[string]int64{"out": 2, "x": 6}},
		{`y := x; x = 6; out = y + x`, []string{"x", "out"}, map[string]int64{"out": 8, "x": 6}},
		{`x = 6`, []string{"x"}, map[string]int64{"x": 6}},
		{`y := 3; x = y`, []string{"x"}, map[string]int64{"x": 3}},
		{`out = x; x = 7`, []string{"x", "out"}, map[string]int64{"out": 2, "x": 7}},
		{`y := x; out = y`, []string{"x", "out"}, map[string]int64{"out": 2, "x": 2}},
		{`y := x; if true { x := 6; out = y }`, []string{"x", "out"}, map[string]int64{"out": 2, "x": 2}},
	} {
		for level, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
			s := kavun.NewScript([]byte(tc.src), tc.bindings...)
			s.SetOptimizationConfig(oc)
			c, err := s.Compile()
			require.NoError(t, err, tc.src)
			require.NoError(t, c.Set("x", core.IntValue(2)), tc.src)
			require.NoError(t, c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)), tc.src)
			for name, want := range tc.want {
				require.Equal(t, want, c.MustGet(name).Interface(), tc.src+": "+name+" at O"+strconv.Itoa(level))
			}
		}
	}
	// a binding declared again at the top level is refused at every level, whatever the optimizer could drop
	for _, src := range []string{`out = x; x := 5; z := x`, `y := x; x := 5; out = y`, `x := 5`, `x := 5; out = x`} {
		for level, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
			s := kavun.NewScript([]byte(src), "x", "out")
			s.SetOptimizationConfig(oc)
			_, err := s.Compile()
			require.Error(t, err, src+" at O"+strconv.Itoa(level))
			require.True(t, strings.Contains(err.Error(), "'x' redeclared in this block"), err.Error())
		}
	}
}

func TestScript_BuiltinModules(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	s := kavun.NewScript([]byte(`math := import("math"); a = math.hypot(3, 4)`), "a")
	s.SetAllowedModules("math")
	c, err := s.Compile()
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)
	v, err := c.Get("a")
	require.NoError(t, err)
	require.Equal(t, 5.0, v.Interface())

	c, err = s.Compile()
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)
	v, err = c.Get("a")
	require.NoError(t, err)
	require.Equal(t, 5.0, v.Interface())

	// a grant that does not name the imported module refuses it at compile time
	s.SetAllowedModules("os")
	_, err = s.Compile()
	require.Error(t, err)

	s.SetAllowedModules("qqqq")
	_, err = s.Compile()
	require.Error(t, err)
}

// The module grant is checked twice: by the compiler (a compile error) and by the VM that runs the bytecode (Run
// answers module_not_allowed before the first instruction). Without a grant only the pure modules pass either gate.
func TestModuleGrant(t *testing.T) {
	compileWith := func(src string, grant func(*kavun.Script)) (*kavun.Compiled, error) {
		s := kavun.NewScript([]byte(src), "out")
		if grant != nil {
			grant(s)
		}
		return s.Compile()
	}
	runIn := func(c *kavun.Compiled, machine *vm.VM) error { return c.Run(machine) }
	newVM := func() *vm.VM { return vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize) }
	requireKind := func(err error, kind string) {
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "got %T: %v", err, err)
		require.Equal(t, kind, re.Kind)
		require.False(t, re.Fatal)
	}

	// default: pure modules only, at both gates
	c, err := compileWith(`out = import("math").hypot(3, 4)`, nil)
	require.NoError(t, err)
	require.NoError(t, runIn(c, newVM()))
	_, err = compileWith(`out = import("os")`, nil)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "module 'os' is not allowed to import"), err.Error())
	// destructuring imports: the import is what is granted, refused before any name is checked
	for _, src := range []string{`args, exit := import("os")`, `args, nope := import("os")`} {
		_, err = compileWith(src, nil)
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), "module 'os' is not allowed to import"), err.Error())
	}
	c, err = compileWith(`args, exit := import("os")`, func(s *kavun.Script) { s.SetAllowedModules("os") })
	require.NoError(t, err)
	requireKind(runIn(c, newVM()), "module_not_allowed")

	// a compile-time grant alone is not enough: the VM refuses the bytecode before running any of it
	c, err = compileWith(`out = import("os")`, func(s *kavun.Script) { s.SetAllowedModules("os") })
	require.NoError(t, err)
	err = runIn(c, newVM())
	require.Error(t, err)
	requireKind(err, "module_not_allowed")
	require.True(t, strings.Contains(err.Error(), "module 'os' is not allowed"), err.Error())
	// ... so nothing runs: not the code before the import, not a recover() around it
	for _, src := range []string{
		`out = 1; f := func() any r { defer func() { r = recover().kind() }(); return import("os") }; out = f()`,
		`out = 1; f := func(x) { if x { return import("os") } }; f(false)`, // an import never reached
	} {
		c, err = compileWith(src, func(s *kavun.Script) { s.SetAllowedModules("os") })
		require.NoError(t, err)
		requireKind(runIn(c, newVM()), "module_not_allowed")
		out, err := c.Get("out")
		require.NoError(t, err)
		require.Equal(t, core.Undefined, out)
	}

	// granted at both gates: by name, or everything
	c, err = compileWith(`out = type_name(import("os"))`, func(s *kavun.Script) { s.SetAllowedModules("os") })
	require.NoError(t, err)
	machine := newVM()
	require.NoError(t, machine.SetAllowedModules("os"))
	require.NoError(t, runIn(c, machine))
	require.NoError(t, runIn(c, machine))                 // the grant survives Reset
	require.NoError(t, machine.SetAllowedModules("math")) // a changed grant is checked again, same bytecode
	requireKind(runIn(c, machine), "module_not_allowed")
	machine.AllowAllModules()
	require.NoError(t, runIn(c, machine))
	c, err = compileWith(`out = type_name(import("clock"))`, func(s *kavun.Script) { s.AllowAllModules() })
	require.NoError(t, err)
	machine = newVM()
	machine.AllowAllModules()
	require.NoError(t, runIn(c, machine))
	machine = newVM()
	require.NoError(t, machine.SetAllowedModules("os")) // a named grant is exact: clock is not in it
	requireKind(runIn(c, machine), "module_not_allowed")

	// an unknown module name is a host mistake
	err = newVM().SetAllowedModules("nope")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "unknown module 'nope'"), err.Error())

	// bytecode compiled elsewhere and decoded is checked by the VM like any other
	file := parse(t, `x := import("os")`)
	cc := compiler.NewCompiler(compiler.O0(), nil, file.InputFile, nil, nil, nil, nil)
	cc.AllowAllModules()
	require.NoError(t, cc.CompileNode(file))
	var buf bytes.Buffer
	require.NoError(t, cc.Bytecode().Encode(&buf, nil))
	decoded := &vm.Bytecode{}
	require.NoError(t, decoded.Decode(bytes.NewReader(buf.Bytes()), nil))
	machine = newVM()
	machine.Reset(decoded, nil)
	requireKind(machine.Run(), "module_not_allowed")
}

// A compiled script round-trips through its bytecode envelope with its binding names: Set and Get work by name on
// the decoded copy, which runs like the original; the signer is checked as in vm.Bytecode.Decode.
func TestCompiledEncode(t *testing.T) {
	s := kavun.NewScript([]byte(`helper := func(x) { return x * k }; out = helper(a) + len(name)`), "a", "k", "name", "out")
	c, err := s.Compile()
	require.NoError(t, err)

	signer := vm.HMACSigner(bytes.Repeat([]byte{1}, vm.MinHMACKeyLen))
	var buf bytes.Buffer
	require.NoError(t, c.Encode(&buf, signer))
	data := buf.Bytes()

	d, err := kavun.DecodeCompiled(bytes.NewReader(data), signer)
	require.NoError(t, err)
	require.Equal(t, core.Undefined, d.MustGet("out"))
	d.MustSet("a", core.IntValue(4))
	d.MustSet("k", core.IntValue(10))
	d.MustSet("name", core.NewStringValue("abc"))
	require.NoError(t, d.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
	require.Equal(t, core.IntValue(43), d.MustGet("out"))
	require.Equal(t, 4, len(d.GetAll()))
	require.Error(t, d.Set("helper", core.IntValue(1))) // a script's own global is not a binding

	clone, err := d.Clone()
	require.NoError(t, err)
	clone.MustSet("a", core.IntValue(5))
	require.NoError(t, clone.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
	require.Equal(t, core.IntValue(53), clone.MustGet("out"))
	require.Equal(t, core.IntValue(43), d.MustGet("out"))

	_, err = kavun.DecodeCompiled(bytes.NewReader(data), vm.HMACSigner(bytes.Repeat([]byte{2}, vm.MinHMACKeyLen)))
	require.True(t, errors.Is(err, vm.ErrUntrusted), "%v", err)
	_, err = kavun.DecodeCompiled(bytes.NewReader([]byte("nope")), nil)
	require.True(t, errors.Is(err, vm.ErrNotBytecode), "%v", err)

	// bytecode without bindings (the kavun CLI's) decodes too: it runs, and has nothing to Set or Get
	file := parse(t, `x := 1 + 2`)
	cc := compiler.NewCompiler(compiler.O0(), nil, file.InputFile, nil, nil, nil, nil)
	require.NoError(t, cc.CompileNode(file))
	buf.Reset()
	require.NoError(t, cc.Bytecode().Encode(&buf, nil))
	d, err = kavun.DecodeCompiled(&buf, nil)
	require.NoError(t, err)
	require.Equal(t, 0, len(d.GetAll()))
	require.NoError(t, d.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
}

// A function's result declaration survives an Encode/DecodeCompiled round trip: the count of named results, the
// spread return's and the end-of-body check's operands, the descriptor's result text.
func TestCompiledEncodeResults(t *testing.T) {
	src := `
named := func(a) any q, any r = a { q = a * 2 }
unnamed := func(xs) any, any { return xs... }
ends := func(x) any, any { defer func() { recover() }(); if x { raise("x") }; return 1, 2 }
out = [named(3), unnamed([4, 5])]
fn = named
if strict { ends(true) }
`
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(src), "out", "strict", "fn")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		data := buf.Bytes()

		for _, strict := range []bool{false, true} {
			d, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
			require.NoError(t, err)
			require.NoError(t, d.Set("strict", core.BoolValue(strict)))
			err = d.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
			if strict {
				require.True(t, err != nil && strings.Contains(err.Error(), "unpack_count: (ends) expected 2 results, got undefined"), "%v", err)
				continue
			}
			require.NoError(t, err)
			require.Equal(t, "[[6, 3], [4, 5]]", d.MustGet("out").String())
			info, ok := d.MustGet("fn").FuncInfo()
			require.True(t, ok)
			require.Equal(t, "any q, any r = a", info.Result)
		}
	}
}

// Typed variables survive an Encode/DecodeCompiled round trip: the CheckType instructions and the static type checks
// they name — the decoded copy converts and refuses as the original, a typed rest's elements and a declared list's
// count hint included.
func TestCompiledEncodeTypedVariables(t *testing.T) {
	src := `
int n = true
float f = n
int h, int ...rest = [1, true, byte(3)]
byte | string b = 'x'
out = [n, f, h, rest, b]
if mode == 1 { n += 1.5 }
if mode == 2 { v := 300; byte c = v }
if mode == 3 { xs := [1]; int p, int q = xs }
`
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(src), "out", "mode")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		data := buf.Bytes()

		for mode, want := range []string{
			"",
			"invalid_type: (n) expects type int, got float",
			"invalid_value: (c) byte value out of range [0, 255]: 300",
			"unpack_count: (unpack) expected 2 positions, got array of length 1",
		} {
			d, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
			require.NoError(t, err)
			require.NoError(t, d.Set("mode", core.IntValue(int64(mode))))
			err = d.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
			if want != "" {
				require.True(t, err != nil && strings.Contains(err.Error(), want), "%v", err)
				if mode == 3 {
					var re *kavun.RuntimeError
					require.True(t, errors.As(err, &re))
					require.Equal(t, "mark an optional position int ?y, or collect the rest with any ...rest", re.Hint())
				}
				continue
			}
			require.NoError(t, err)
			require.Equal(t, "[1, 1.0, 1, [1, 3], byte(120)]", d.MustGet("out").String())
		}
	}
}

// Typed functions survive an Encode/DecodeCompiled round trip: the parameter checks of a function (its proto's
// ParamChecks into the static type checks), the result checks, the end of a typed result, the descriptor — the
// decoded copy converts and refuses as the original, at the call, the return and the end.
func TestCompiledEncodeTypedFunctions(t *testing.T) {
	src := `
pad := func(string s, int width, string | rune fill = ' ') string { for len(s) < width { s = fill + s }; return s }
divmod := func(int a, int b) int q = 0, int r = 0 { q = a / b; r = a % b }
sum := func(int ...xs) int, float { t := 0; for x in xs { t += x }; return t, t }
ends := func(a) int { defer func() { recover() }(); if a { raise("x") }; return 1 }
out = [pad("ab", true + 3, "x"), divmod(17, 5), sum(1, true, byte(3)), [1, true].map(int x => x * 2), ends(false)]
fn = pad
if mode == 1 { pad("ab", "4") }
if mode == 2 { sum(1, "x") }
if mode == 3 { f := func(a) string { return a }; f(1) }
if mode == 4 { ends(true) }
if mode == 5 { [1, "a"].map(int x => x) }
`
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(src), "out", "mode", "fn")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		data := buf.Bytes()

		for mode, want := range []string{
			"",
			"invalid_argument_type: (pad) argument width expects type int, got string",
			"invalid_argument_type: (sum) argument xs expects type int, got string",
			"invalid_type: (f) result expects type string, got int",
			"invalid_type: (ends) result expects type int, got undefined",
			"invalid_argument_type: (anonymous@(main):12:29) argument x expects type int, got string",
		} {
			d, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
			require.NoError(t, err)
			require.NoError(t, d.Set("mode", core.IntValue(int64(mode))))
			err = d.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
			if want != "" {
				require.True(t, err != nil && strings.Contains(err.Error(), want), "%v", err)
				continue
			}
			require.NoError(t, err)
			require.Equal(t, `["xxab", [3, 2], [5, 5.0], [2, 2], 1]`, d.MustGet("out").String())
			info, ok := d.MustGet("fn").FuncInfo()
			require.True(t, ok)
			require.Equal(t, "string", info.Result)
			require.Equal(t, "(string s, int width, string | rune fill = ' ')", info.Sig.Template())
		}
	}
}

// The operand flags of the reads survive an Encode/DecodeCompiled round trip: the soft index and selector (ReadSoft),
// the conditional assignment's keeping read, JumpDefined and value-on-top write, and the soft slice bounds — the
// decoded copy runs as the original, strict reads raising where they raise.
func TestCompiledEncodeReadFlags(t *testing.T) {
	src := `
r := {a: 1}
d := dict({k: 2})
xs := [1, 2, 3]
d["n"] ?= 5
d["k"] ?= 9
r.b ?= 6
any v
v ?= 7
out = [r.?zz, d[?"zz"], xs[?9], d["n"], d["k"], r.b, v, xs[1:?99], xs[?-9:1], xs[2:?1], xs[?9::-1], undefined[?0:1]]
if strict { out = xs[1:99] }
`
	for li, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(src), "out", "strict")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)

		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		data := buf.Bytes()

		// the decoded instructions carry the flags
		var b vm.Bytecode
		require.NoError(t, b.Decode(bytes.NewReader(data), nil))
		var jumpDefined, softSlices int
		for _, ins := range b.MainFunction.Instructions {
			switch ins.Op {
			case opcodes.JumpDefined:
				jumpDefined++
			case opcodes.Slice, opcodes.SliceStep:
				if ins.Op1&(bc.SliceSoftLow|bc.SliceSoftHigh) != 0 {
					softSlices++
				}
			}
		}
		require.Equal(t, 4, jumpDefined)                                                              // one per ?=
		require.True(t, softSlices == 5 || (li > 0 && softSlices == 4), "%d soft slices", softSlices) // O3 folds undefined[?0:1]

		d, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
		require.NoError(t, err)
		d.MustSet("strict", core.False)
		require.NoError(t, d.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
		got, ok := d.MustGet("out").AsArray()
		require.True(t, ok)
		want := []string{"undefined", "undefined", "undefined", "5", "2", "6", "7", "[2, 3]", "[1]", "[]", "[3, 2, 1]", "undefined"}
		require.Equal(t, len(want), len(got))
		for i, w := range want {
			require.Equal(t, w, got[i].String(), "element %d", i)
		}

		d.MustSet("strict", core.True)
		err = d.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), "index_out_of_bounds: (slice) end 99 out of range"), err.Error())
	}
}

// The uuid static pool survives an Encode/DecodeCompiled round trip, the folded constant as the literal.
func TestCompiledEncodeUUID(t *testing.T) {
	const canon = "f81d4fae-7dec-11d0-a765-00a0c91e6bf6"
	src := `a := uuid"` + canon + `"; b := uuid("FFFFFFFF-FFFF-FFFF-FFFF-FFFFFFFFFFFF"); out = [a.string(), b.string(), a < b]`
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(src), "out")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		d, err := kavun.DecodeCompiled(&buf, nil)
		require.NoError(t, err)
		require.NoError(t, d.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
		got, ok := d.MustGet("out").AsArray()
		require.True(t, ok)
		require.Equal(t, 3, len(got))
		require.Equal(t, core.NewStringValue(canon), got[0])
		require.Equal(t, core.NewStringValue("ffffffff-ffff-ffff-ffff-ffffffffffff"), got[1])
		require.Equal(t, core.True, got[2])
	}
}

// The bytecode carries each function's descriptor: after an Encode/DecodeCompiled round trip, the script and
// closure values the decoded copy builds answer the FuncInfo the original's did — template, location, name, result.
func TestCompiledEncodeFuncInfo(t *testing.T) {
	src := `
mk := func(k) { return func(a, ...rest) { return a * k + len(rest) } }
f = mk(3)
h = func(_, b) { return b }
g = x => x + 1
out = f(2, 0, 0) + h(0, 1) + g(1)
`
	names := []string{"f", "h", "g"}
	c, err := kavun.NewScript([]byte(src), "f", "h", "g", "out").Compile()
	require.NoError(t, err)
	require.NoError(t, c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))

	var buf bytes.Buffer
	require.NoError(t, c.Encode(&buf, nil))
	d, err := kavun.DecodeCompiled(&buf, nil)
	require.NoError(t, err)
	require.NoError(t, d.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
	require.Equal(t, c.MustGet("out"), d.MustGet("out"))
	require.Equal(t, core.IntValue(11), d.MustGet("out"))

	for _, name := range names {
		want, ok := c.MustGet(name).FuncInfo()
		require.True(t, ok, name)
		got, ok := d.MustGet(name).FuncInfo()
		require.True(t, ok, name)
		require.True(t, want == got, "%s: %+v, decoded %+v", name, want, got)
		require.True(t, got.Loc.IsValid(), name)
	}
	info, _ := d.MustGet("f").FuncInfo()
	require.Equal(t, "(a, ...rest)", info.Sig.Template())
	require.Equal(t, "", info.Name) // the returned literal is anonymous
	require.True(t, info.Loc == core.Loc{File: "(main)", Line: 2, Column: 24}, "%+v", info.Loc)
	require.Equal(t, "<compiled-function:anonymous@(main):2:24/1+>", d.MustGet("f").TypeName())
	info, _ = d.MustGet("h").FuncInfo()
	require.Equal(t, "(_, b)", info.Sig.Template())
	require.Equal(t, "h", info.Name)
	require.Equal(t, "<compiled-function:h/2>", d.MustGet("h").TypeName())
}

func TestCompiled_Get(t *testing.T) {
	c := compile(t, `a = 5`, MAP{"a": core.Undefined})
	compiledRun(t, c)
	compiledGet(t, c, "a", int64(5))

	compileError(t, `a = b`, MAP{"a": core.Undefined}) // compile error because "b" is not defined

	// "b" is still unresolved even though the assignment is dead code that dead-assignment elimination would
	// otherwise discard; the optimizer validates the pre-optimization AST first so this still fails to compile.
	compileError(t, `a := b`, nil)

	c = compile(t, `a = b`, MAP{"b": "foo", "a": core.Undefined}) // now compile with b = "foo" defined
	compiledGet(t, c, "a", nil)                                   // a = undefined; because it's before Compiled.Run()
	compiledRun(t, c)                                             // Compiled.Run()
	compiledGet(t, c, "a", "foo")                                 // a = "foo"
}

func Test_IsDefined(t *testing.T) {
	c := compile(t, `a = 5`, MAP{"a": core.Undefined})
	compiledRun(t, c)
	v, err := c.Get("a")
	require.NoError(t, err)
	require.Equal(t, value.Int, v.Type)
	require.Equal(t, int(5), int(v.Data))
	v, err = c.Get("b")
	require.Error(t, err, "binding for variable 'b' not found")
	require.Equal(t, value.Undefined, v.Type)
}

// ctx has no field actiontimes: the read inside the imported module raises key_not_found, and the error reaches
// the host with the module's frame in its trace.
func TestScript_ImportError(t *testing.T) {
	m := `
	exp := import("expression")
	r = exp(ctx)
`

	src := `
export func(ctx) {
	closure := func() {
		if ctx.actiontimes < 0 {
			return true
		}
		return false
	}

	return closure()
}`

	s := kavun.NewScript([]byte(m), "ctx", "r")
	s.AddCustomModule("expression", []byte(src))

	c, err := s.Compile()
	require.NoError(t, err)

	require.NoError(t, c.Set("ctx", kavun.MustValueOf(MAP{})))

	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	err = c.Run(machine)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), `key_not_found: (field access) "actiontimes" not found in record`), err.Error())
	require.True(t, strings.Contains(err.Error(), "expression:4:"), err.Error())

	require.NoError(t, c.Set("ctx", kavun.MustValueOf(MAP{"actiontimes": 3})))
	require.NoError(t, c.Run(machine))
	r, err := c.Get("r")
	require.NoError(t, err)
	require.Equal(t, false, r.Interface())
}

// Verifies that reassigning a builtin in a script does not leak across independently compiled scripts that share the
// same VM, and that the builtin remains accessible by name in scripts that do not reassign it.
func TestScript_BuiltinReassign_VMReuse(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	// Script A shadows the builtin `len` with a constant.
	sA := kavun.NewScript([]byte(`len := 42; out = len`), "out")
	cA, err := sA.Compile()
	require.NoError(t, err)
	require.NoError(t, cA.Run(machine))
	v, err := cA.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(42), v.Interface())

	// Script B uses the builtin `len` on the same VM. It must see the original builtin, unaffected by Script A's
	// reassignment.
	sB := kavun.NewScript([]byte(`out = len("hello")`), "out")
	cB, err := sB.Compile()
	require.NoError(t, err)
	require.NoError(t, cB.Run(machine))
	v, err = cB.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(5), v.Interface())

	// Re-running Script A again on the same VM still reassigns to 42.
	require.NoError(t, cA.Run(machine))
	v, err = cA.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(42), v.Interface())

	// Re-running Script B again still uses the builtin.
	require.NoError(t, cB.Run(machine))
	v, err = cB.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(5), v.Interface())
}

// Verifies that re-running the same Compiled script multiple times restores the global slot that backs the reassigned
// builtin from compile-time globals on every run.
func TestScript_BuiltinReassign_RecurrentRun(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	s := kavun.NewScript([]byte(`
before := len("abc")
len := 100
after := len
out = before + after
`), "out")

	c, err := s.Compile()
	require.NoError(t, err)

	for range 3 {
		require.NoError(t, c.Run(machine))
		v, err := c.Get("out")
		require.NoError(t, err)
		require.Equal(t, int64(103), v.Interface())
	}
}

// Verifies that builtins shadowed in function-local scopes do not leak to outer scopes.
func TestScript_BuiltinShadow_Scopes(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	s := kavun.NewScript([]byte(`
inner := func() {
    len := 99
    return len
}
shadowed := inner()
builtin_after := len("ab")
out = shadowed + builtin_after
`), "out")

	c, err := s.Compile()
	require.NoError(t, err)
	require.NoError(t, c.Run(machine))
	v, err := c.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(101), v.Interface())
}

// Verifies that reassigning a builtin in the main script does not affect imported modules: the module compiles with its
// own fresh symbol table seeded from the original builtins.
func TestScript_BuiltinReassign_ModuleIsolation(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	scr := kavun.NewScript([]byte(`
len := 999
fn := import("mod")
out = fn("abcd")
`), "out")
	scr.AddCustomModule("mod", []byte(`export func(s) { return len(s) }`))

	c, err := scr.Compile()
	require.NoError(t, err)
	require.NoError(t, c.Run(machine))
	v, err := c.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(4), v.Interface())
}

func TestScriptConcurrency(t *testing.T) {
	solve := func(a, b, c int) (d, e int) {
		a += 2
		b += c
		a += b * 2
		d = a + b + c
		e = 0
		for i := 1; i <= d; i++ {
			e += i
		}
		e *= 2
		return
	}

	code := []byte(`
mod1 := import("mod1")

a += 2
b += c
a += b * 2

arr := [a, b, c]
arrstr := string(arr)
map1 := {a: a, b: b, c: c}

d = a + b + c
s := 0

for i:=1; i<=d; i++ {
	s += i
}

e = mod1.double(s)
`)

	// an embedder module declared pure: granted by default, so the scripts below need no grant
	require.NoError(t, core.NewModule(kavun.UserDefinedType, "mod1", true).
		PureFn(testMemberID("double"), 0, "(x)", func(v core.VM, args []core.Value) (ret core.Value, err error) {
			arg0, _ := args[0].AsInt()
			ret = core.IntValue(arg0 * 2)
			return
		}).
		Register())
	defer func() { require.NoError(t, core.UnregisterModule(kavun.UserDefinedType)) }()

	concurrency := 500

	// own vm
	var wg1 sync.WaitGroup
	wg1.Add(concurrency)
	for range concurrency {
		scr := kavun.NewScript(code, "a", "b", "c", "d", "e")
		c, err := scr.Compile()
		require.NoError(t, err)
		c.Set("a", core.IntValue(0))
		c.Set("b", core.IntValue(0))
		c.Set("c", core.IntValue(0))

		go func(compiled *kavun.Compiled) {
			machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

			time.Sleep(time.Duration(rand.Int63n(50)) * time.Millisecond)
			defer wg1.Done()

			a := rand.Intn(10)
			b := rand.Intn(10)
			c := rand.Intn(10)

			_ = compiled.Set("a", kavun.MustValueOf(a))
			_ = compiled.Set("b", kavun.MustValueOf(b))
			_ = compiled.Set("c", kavun.MustValueOf(c))
			err := compiled.Run(machine)
			require.NoError(t, err)
			v, err := compiled.Get("d")
			require.NoError(t, err)
			d, _ := v.AsInt()
			v, err = compiled.Get("e")
			require.NoError(t, err)
			e, _ := v.AsInt()

			expectedD, expectedE := solve(a, b, c)

			require.Equal(t, int64(expectedD), d, "input: %d, %d, %d", a, b, c)
			require.Equal(t, int64(expectedE), e, "input: %d, %d, %d", a, b, c)
		}(c)
	}
	wg1.Wait()

	// shared vm
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	var lock sync.RWMutex
	var wg2 sync.WaitGroup
	wg2.Add(concurrency)
	for range concurrency {
		scr := kavun.NewScript(code, "a", "b", "c", "d", "e")
		c, err := scr.Compile()
		require.NoError(t, err)
		c.Set("a", core.IntValue(0))
		c.Set("b", core.IntValue(0))
		c.Set("c", core.IntValue(0))
		require.NoError(t, err)
		go func(compiled *kavun.Compiled) {
			time.Sleep(time.Duration(rand.Int63n(50)) * time.Millisecond)
			defer wg2.Done()

			a := rand.Intn(10)
			b := rand.Intn(10)
			c := rand.Intn(10)
			expectedD, expectedE := solve(a, b, c)

			lock.Lock()
			_ = compiled.Set("a", kavun.MustValueOf(a))
			_ = compiled.Set("b", kavun.MustValueOf(b))
			_ = compiled.Set("c", kavun.MustValueOf(c))
			err := compiled.Run(machine)
			require.NoError(t, err)
			v, err := compiled.Get("d")
			require.NoError(t, err)
			d, _ := v.AsInt()
			v, err = compiled.Get("e")
			require.NoError(t, err)
			e, _ := v.AsInt()
			require.Equal(t, int64(expectedD), d, "input: %d, %d, %d", a, b, c)
			require.Equal(t, int64(expectedE), e, "input: %d, %d, %d", a, b, c)
			lock.Unlock()
		}(c)
	}
	wg2.Wait()
}

func TestScript_CustomObjects(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	s := kavun.NewScript([]byte(`a = c1(); s = string(c1); c2 = c1; c2++`), "c1", "s", "a", "c2")
	c, err := s.Compile()
	require.NoError(t, err)
	require.NoError(t, c.Set("c1", NewCounterValue(5)))
	require.NoError(t, c.Run(machine))
	v, err := c.Get("a")
	require.NoError(t, err)
	require.Equal(t, int64(5), v.Interface())
	v, err = c.Get("s")
	require.NoError(t, err)
	require.Equal(t, "Counter(5)", v.Interface())
	v, err = c.Get("c2")
	require.NoError(t, err)
	r := v.Interface().(*Counter)
	require.NotNil(t, r)
	require.Equal(t, int64(6), r.value)

	s = kavun.NewScript([]byte(`
arr := [1, 2, 3, 4]
for x in arr {
	c1 += x
}
out = c1()
`), "c1", "out")
	c, err = s.Compile()
	require.NoError(t, err)
	require.NoError(t, c.Set("c1", NewCounterValue(5)))
	require.NoError(t, c.Run(machine))
	v, err = c.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(15), v.Interface())
}

func TestScriptCustomModule(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	// script1 imports "mod1"
	scr := kavun.NewScript([]byte(`out = import("mod1")`), "out")
	scr.AddCustomModule("mod1", []byte(`export 5`))
	c, err := scr.Compile()
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)
	v, err := c.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(5), v.Interface())

	// executing module function
	scr = kavun.NewScript([]byte(`fn := import("mod1"); out = fn()`), "out")
	scr.AddCustomModule("mod1", []byte(`a := 3; export func() { return a + 5 }`))
	c, err = scr.Compile()
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)
	v, err = c.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(8), v.Interface())

	require.NoError(t, core.NewModule(kavun.UserDefinedType, "text1", true).
		PureFn(testMemberID("title"), 0, "(x)", func(v core.VM, args []core.Value) (core.Value, error) {
			s, _ := args[0].AsString()
			return core.NewStringValue(strings.Title(s)), nil
		}).
		Register())
	defer func() { require.NoError(t, core.UnregisterModule(kavun.UserDefinedType)) }()

	scr = kavun.NewScript([]byte(`out = import("mod1")`), "out")
	scr.AddCustomModule("mod1", []byte(`text := import("text1"); export text.title("foo")`))
	c, err = scr.Compile()
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)
	v, err = c.Get("out")
	require.NoError(t, err)
	require.Equal(t, "Foo", v.Interface())
}
