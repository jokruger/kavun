package kavun_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/diag"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/internal/registry"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/parser"
	stdfin "github.com/jokruger/kavun/stdlib/fin"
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
	machine := defaultVM()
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
	t.Parallel()
	machine := defaultVM()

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
	t.Parallel()
	machine := defaultVM()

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
	t.Parallel()
	machine := defaultVM()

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
	t.Parallel()
	machine := defaultVM()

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
	t.Parallel()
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
	require.NoError(t, c.Run(defaultVM()))
	require.Equal(t, int64(3), c.MustGet("out").Interface())

	// the host declares a binding: the script assigns it
	s := kavun.NewScript([]byte(`a = 2; b ?= 5; a += b; a++`), "a")
	s.AddBindings("b")
	c, err = s.Compile()
	require.NoError(t, err)
	require.NoError(t, c.Set("b", core.IntValue(1)))
	require.NoError(t, c.Run(defaultVM()))
	require.Equal(t, int64(4), c.MustGet("a").Interface())

	// '=' on a binding is a write, never a declaration: a read before it sees the host's value at every level
	for _, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
		s := kavun.NewScript([]byte(`y := x + 1; x = 5; out = y`), "x", "out")
		s.SetOptimizationConfig(oc)
		c, err := s.Compile()
		require.NoError(t, err)
		require.NoError(t, c.Set("x", core.IntValue(1)))
		require.NoError(t, c.Run(defaultVM()))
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
			require.NoError(t, c.Run(defaultVM()), tc.src)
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

// A binding is a bare name (untyped) or a typed declaration as a script writes one, without a value: `int limit`,
// `string | rune sep`, `int ?limit` (may be unset). A typed binding is checked as a typed variable is — by Set, by
// every store the script makes into it, and by Run for the value it holds when the run starts.
func TestTypedBindings(t *testing.T) {
	t.Parallel()
	newVM := func() *vm.VM { return defaultVM() }
	compileWith := func(src string, oc *compiler.OptimizationConfig, bindings ...string) *kavun.Compiled {
		t.Helper()
		s := kavun.NewScript([]byte(src), bindings...)
		s.SetOptimizationConfig(oc)
		c, err := s.Compile()
		require.NoError(t, err, src)
		return c
	}
	invalidType := func(err error, msg string) {
		t.Helper()
		require.Error(t, err)
		var re *vm.RuntimeError
		if errors.As(err, &re) {
			require.Equal(t, errs.KindInvalidType, re.Kind, err.Error())
			require.Equal(t, msg, re.Message, err.Error())
			return
		}
		var ee *errs.Error
		require.True(t, errors.As(err, &ee), "%T %v", err, err)
		require.Equal(t, errs.KindInvalidType, ee.Kind, err.Error())
		require.Equal(t, msg, ee.Message, err.Error())
	}
	levels := []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()}

	for level, oc := range levels {
		at := " at O" + strconv.Itoa(level)

		// bare name and `any x`: untyped, as before — any value, undefined included
		c := compileWith(`out = [a, x]`, oc, "a", "any x", "out")
		require.NoError(t, c.Set("a", core.NewStringValue("s")), at)
		require.NoError(t, c.Run(newVM()), at)
		require.Equal(t, "any", c.BindingType("a"))
		require.Equal(t, "any", c.BindingType("x"))

		// typed: an exact value is stored as is, a widened one converted (int into float), the wrong type refused and
		// not stored
		c = compileWith(`out = rate * 2; s := sep`, oc, "float rate", "string | rune sep", "out")
		require.NoError(t, c.Set("rate", core.IntValue(3)), at)
		require.Equal(t, core.FloatValue(3), c.MustGet("rate"), at)
		require.NoError(t, c.Set("sep", core.RuneValue(',')), at)
		invalidType(c.Set("rate", core.NewStringValue("x")), "(rate) expects type float, got string")
		require.Equal(t, core.FloatValue(3), c.MustGet("rate"), at) // the refused value is not stored
		invalidType(c.Set("sep", core.FloatValue(1.5)), "(sep) expects type string | rune, got float")
		require.NoError(t, c.Run(newVM()), at)
		require.Equal(t, core.FloatValue(6), c.MustGet("out"), at)
		require.Equal(t, "float", c.BindingType("rate"))
		require.Equal(t, "string | rune", c.BindingType("sep"))
		require.Equal(t, "any", c.BindingType("out"))
		require.Equal(t, "", c.BindingType("s")) // a script's own global is no binding
		require.Equal(t, "", c.BindingType("nope"))
		require.True(t, c.Set("nope", core.IntValue(1)) != nil, at)
		func() {
			defer func() { require.True(t, recover() != nil, "MustSet panics on a refusal") }()
			c.MustSet("rate", core.NewStringValue("x"))
		}()

		// a required binding left unset: the run is refused before the first instruction
		c = compileWith(`out = limit + 1`, oc, "int limit", "out")
		invalidType(c.Set("limit", core.Undefined), "(limit) expects type int, got undefined")
		invalidType(c.Run(newVM()), "(limit) expects type int, got undefined")
		require.Equal(t, core.Undefined, c.MustGet("out"), at)
		c.MustSet("limit", core.IntValue(4))
		require.NoError(t, c.Run(newVM()), at)
		require.Equal(t, core.IntValue(5), c.MustGet("out"), at)
		require.Equal(t, "int", c.BindingType("limit"))

		// a soft binding may be unset, and `?=` assigns it
		c = compileWith(`limit ?= 10; out = limit`, oc, "int ?limit", "out")
		require.Equal(t, "int | undefined", c.BindingType("limit"))
		require.NoError(t, c.Run(newVM()), at)
		require.Equal(t, core.IntValue(10), c.MustGet("out"), at)
		require.NoError(t, c.Set("limit", core.IntValue(3)), at)
		require.NoError(t, c.Set("limit", core.Undefined), at)
		invalidType(c.Set("limit", core.NewStringValue("3")), "(limit) expects type int, got string")

		// the script's stores are checked: a value known only at run time raises there, converted where it widens
		c = compileWith(`limit = v`, oc, "int limit", "any v")
		c.MustSet("limit", core.IntValue(1))
		c.MustSet("v", core.NewStringValue("a"))
		invalidType(c.Run(newVM()), "(limit) expects type int, got string")
		c = compileWith(`rate = v`, oc, "float rate", "any v")
		c.MustSet("rate", core.FloatValue(1))
		c.MustSet("v", core.IntValue(2))
		require.NoError(t, c.Run(newVM()), at)
		require.Equal(t, core.FloatValue(2), c.MustGet("rate"), at)

		// a typed binding read inside a function and a closure
		c = compileWith(`f := func() { return limit * 2 }; g := func(k) { return func() { return limit + k } }; out = [f(), g(1)()]`, oc, "int limit", "out")
		c.MustSet("limit", core.IntValue(5))
		require.NoError(t, c.Run(newVM()), at)
		require.Equal(t, "[10, 6]", c.MustGet("out").String(), at)
	}

	// compile errors: a constant of the wrong type stored into a typed binding, a typed binding into a typed variable
	// of another type, `?=` on a binding that is never unset
	for _, tc := range []struct{ src, decl, want string }{
		{`limit = "a"`, "int limit", "(limit) expects type int, got string"},
		{`string s = limit`, "int limit", "(s) expects type string, got int"},
		{`limit ?= 1`, "int limit", "cannot use '?=' with 'limit': it is declared int, so it always holds a value"},
	} {
		_, err := kavun.NewScript([]byte(tc.src), tc.decl).Compile()
		require.Error(t, err, tc.src)
		var ce *compiler.CompilerError
		require.True(t, errors.As(err, &ce), "%s: %T %v", tc.src, err, err)
		require.True(t, strings.Contains(err.Error(), tc.want), "%s: %v", tc.src, err)
	}

	// refused declarations: host errors before anything compiles
	for _, tc := range []struct {
		bindings []string
		msg      string
		hint     string
	}{
		{[]string{"my-var"}, `binding "my-var": neither a name nor a typed declaration (int limit)`, ""},
		{[]string{"a.b"}, `binding "a.b": neither a name nor a typed declaration (int limit)`, ""},
		{[]string{""}, `binding "": neither a name nor a typed declaration (int limit)`, ""},
		{[]string{"int"}, `binding "int" is the name of a builtin function`, "choose another name"}, // a name, not a type
		{[]string{"intt limit"}, `binding "intt limit": unknown type 'intt'`, "did you mean int?"},
		{[]string{"?limit"}, `binding "?limit": '?' marks a typed binding that may be unset: it needs a type`, "write limit for a binding of any value"},
		{[]string{"int ...xs"}, `binding "int ...xs": a binding holds one value: it takes no '...'`, "write array xs"},
		{[]string{"int limit = 1"}, `binding "int limit = 1": a binding declares no value: the host sets it`, "write int limit"},
		{[]string{"int ?limit = 1"}, `binding "int ?limit = 1": a binding declares no value: the host sets it`, "write int ?limit"},
		{[]string{"any | int x"}, `binding "any | int x": 'any' takes no other type: it accepts every value`, "write any x"},
		{[]string{"undefined x"}, `binding "undefined x": 'undefined' is no type of a variable: it declares a function that returns no value, func(a) undefined { … }`, "write any x"},
		{[]string{"int limit", "limit"}, `binding "limit" is declared twice`, ""},
		{[]string{"limit", "string limit"}, `binding "limit" is declared twice`, ""},
		{[]string{"int min"}, `binding "min" is the name of a builtin function`, "choose another name"},
	} {
		_, err := kavun.NewScript([]byte(`x := 1`), tc.bindings...).Compile()
		var ee *errs.Error
		require.True(t, errors.As(err, &ee), "%v: %T %v", tc.bindings, err, err)
		require.Equal(t, errs.KindHost, ee.Kind)
		require.Equal(t, tc.msg, ee.Message)
		h := ""
		if ee.Hint != nil {
			h = ee.Hint()
		}
		require.Equal(t, tc.hint, h, tc.msg)
	}

	// following each refusal's hint compiles: the advised binding is accepted
	for _, advised := range []string{"array xs", "int limit", "int ?limit", "any x", "limit"} {
		_, err := kavun.NewScript([]byte(`x0 := 1`), advised).Compile()
		require.NoError(t, err, advised)
	}

	// Encode → DecodeCompiled keeps the types: Set and Run check as before the round trip
	c := compileWith(`out = limit + rate`, compiler.O3(), "int limit", "float rate", "string ?tag", "out")
	var buf bytes.Buffer
	require.NoError(t, c.Encode(&buf, nil))
	encoded := slices.Clone(buf.Bytes())
	d, err := kavun.DecodeCompiled(&buf, nil)
	require.NoError(t, err)
	require.Equal(t, "int", d.BindingType("limit"))
	require.Equal(t, "string | undefined", d.BindingType("tag"))
	require.Equal(t, "any", d.BindingType("out"))
	invalidType(d.Set("limit", core.NewStringValue("1")), "(limit) expects type int, got string")
	d.MustSet("rate", core.IntValue(2))
	require.Equal(t, core.FloatValue(2), d.MustGet("rate"))
	invalidType(d.Run(newVM()), "(limit) expects type int, got undefined")
	d.MustSet("limit", core.IntValue(1))
	require.NoError(t, d.Run(newVM()))
	require.Equal(t, core.FloatValue(3), d.MustGet("out"))

	// a host driving the VM directly, bypassing Set: Run checks the value each typed binding holds, and converts it
	b := &vm.Bytecode{}
	require.NoError(t, b.Decode(bytes.NewReader(encoded), nil))
	globals := make([]core.Value, vm.GlobalsSize)
	globals[0] = core.NewStringValue("1") // limit
	globals[1] = core.IntValue(2)         // rate
	machine := newVM()
	machine.Reset(b, globals)
	invalidType(machine.Run(), "(limit) expects type int, got string")
	globals[0] = core.IntValue(1)
	machine.Reset(b, globals)
	require.NoError(t, machine.Run())
	require.Equal(t, core.FloatValue(2), globals[1])
	require.Equal(t, core.FloatValue(3), globals[3])

	// a host VM.Call enters the code outside Run: it checks the typed bindings too — after a run whose global the
	// host changed, and after a Reset with no run
	c = compileWith(`out = func() { int n = limit; return n }`, compiler.O3(), "int limit", "out")
	buf.Reset()
	require.NoError(t, c.Encode(&buf, nil))
	b = &vm.Bytecode{}
	require.NoError(t, b.Decode(&buf, nil))
	globals = make([]core.Value, vm.GlobalsSize)
	globals[0] = core.IntValue(1)
	machine = newVM()
	machine.Reset(b, globals)
	require.NoError(t, machine.Run())
	fn := globals[1]
	res, err := machine.Call(fn, nil)
	require.NoError(t, err)
	require.Equal(t, core.IntValue(1), res)
	globals[0] = core.NewStringValue("x")
	_, err = machine.Call(fn, nil)
	invalidType(err, "(limit) expects type int, got string")
	machine.Reset(b, globals)
	_, err = machine.Call(fn, nil)
	invalidType(err, "(limit) expects type int, got string")
	globals[0] = core.IntValue(2)
	res, err = machine.Call(fn, nil)
	require.NoError(t, err)
	require.Equal(t, core.IntValue(2), res)
}

func TestScript_BuiltinModules(t *testing.T) {
	t.Parallel()
	machine := defaultVM()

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
	t.Parallel()
	compileWith := func(src string, grant func(*kavun.Script)) (*kavun.Compiled, error) {
		s := kavun.NewScript([]byte(src), "out")
		if grant != nil {
			grant(s)
		}
		return s.Compile()
	}
	runIn := func(c *kavun.Compiled, machine *vm.VM) error { return c.Run(machine) }
	newVM := func() *vm.VM { return defaultVM() }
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
	_, err = compileWith(`out = import("os").args()`, nil)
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
	c, err = compileWith(`out = import("os").args()`, func(s *kavun.Script) { s.SetAllowedModules("os") })
	require.NoError(t, err)
	err = runIn(c, newVM())
	require.Error(t, err)
	requireKind(err, "module_not_allowed")
	require.True(t, strings.Contains(err.Error(), "module 'os' is not allowed"), err.Error())
	// ... so nothing runs: not the code before the import, not a recover() around it
	for _, src := range []string{
		`out = 1; f := func() any r { defer func() { r = recover().kind() }(); return import("os").args() }; out = f()`,
		`out = 1; f := func(x) { if x { return import("os").args() } }; f(false)`, // an import never reached
	} {
		c, err = compileWith(src, func(s *kavun.Script) { s.SetAllowedModules("os") })
		require.NoError(t, err)
		requireKind(runIn(c, newVM()), "module_not_allowed")
		out, err := c.Get("out")
		require.NoError(t, err)
		require.Equal(t, core.Undefined, out)
	}

	// granted at both gates: by name, or everything
	c, err = compileWith(`import("os"); out = 1`, func(s *kavun.Script) { s.SetAllowedModules("os") })
	require.NoError(t, err)
	machine := newVM()
	require.NoError(t, machine.SetAllowedModules("os"))
	require.NoError(t, runIn(c, machine))
	require.NoError(t, runIn(c, machine))                 // the grant survives Reset
	require.NoError(t, machine.SetAllowedModules("math")) // a changed grant is checked again, same bytecode
	requireKind(runIn(c, machine), "module_not_allowed")
	machine.AllowAllModules()
	require.NoError(t, runIn(c, machine))
	c, err = compileWith(`import("clock"); out = 1`, func(s *kavun.Script) { s.AllowAllModules() })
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
	file := parse(t, `x := import("os").args`)
	cc := compiler.NewCompiler(compiler.O0(), nil, file.InputFile, nil, nil, nil)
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

// A module is a namespace, not a value, on both sides of the host boundary: a script's module name is no binding, so
// Get never answers a module, and every host entry that hands a value to a script refuses a module — Compiled.Set,
// the bindings Run checks (a slot written without Set), the arguments of VM.Call, ValueOf — as a host error. A module
// a host hides inside a container is not looked for; it has no truth value.
func TestHostModuleRefused(t *testing.T) {
	t.Parallel()
	isHost := func(err error, context string) {
		t.Helper()
		require.Error(t, err)
		e := errs.AsError(err)
		var re *kavun.RuntimeError
		switch {
		case errors.As(err, &re):
			require.Equal(t, errs.KindHost, re.Kind, "%v", err)
			require.True(t, re.Fatal)
		case e != nil:
			require.Equal(t, errs.KindHost, e.Kind, "%v", err)
		default:
			require.Fail(t, "not a host error", "%v", err)
		}
		require.True(t, strings.Contains(err.Error(), "("+context+") module math is no value"), err.Error())
	}
	def, ok := core.LookupModule("math")
	require.True(t, ok)
	math := def.Value()

	// a script's module name is no binding
	c, err := kavun.NewScript([]byte(`m := import("math"); out = m.gamma(3)`), "out").Compile()
	require.NoError(t, err)
	require.NoError(t, c.Run(defaultVM()))
	require.Equal(t, 2.0, c.MustGet("out").Interface())
	_, err = c.Get("m")
	require.Error(t, err)

	// Compiled.Set
	c, err = kavun.NewScript([]byte(`out = 1`), "x", "out").Compile()
	require.NoError(t, err)
	isHost(c.Set("x", math), "Compiled.Set")

	// a binding slot written without Set: Run refuses before the first instruction
	file := parse(t, `out := x`)
	st := compiler.NewSymbolTable()
	sym, err := st.DefineBinding("x", nil)
	require.NoError(t, err)
	cc := compiler.NewCompiler(compiler.O0(), nil, file.InputFile, st, nil, nil)
	require.NoError(t, cc.CompileNode(file))
	globals := make([]core.Value, vm.GlobalsSize)
	globals[sym.Index] = math
	machine := defaultVM()
	machine.Reset(cc.Bytecode(), globals)
	isHost(machine.Run(), "Run")

	// VM.Call
	c, err = kavun.NewScript([]byte(`f = func(a) { return 1 }`), "f").Compile()
	require.NoError(t, err)
	machine = defaultVM()
	require.NoError(t, c.Run(machine))
	_, err = machine.Call(c.MustGet("f"), []core.Value{math})
	isHost(err, "VM.Call")

	// ValueOf, alone and as an element of the containers it takes as they are
	for _, v := range []any{math, []core.Value{core.IntValue(1), math}, map[string]core.Value{"m": math}} {
		_, err = kavun.ValueOf(v)
		isHost(err, "ValueOf")
	}

	// a module hidden in a container has no truth value
	c, err = kavun.NewScript([]byte(`out = if xs[0] then 1 else 2`), "xs", "out").Compile()
	require.NoError(t, err)
	require.NoError(t, c.Set("xs", core.NewArrayValue([]core.Value{math}, false)))
	err = c.Run(defaultVM())
	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re), "%v", err)
	require.Equal(t, errs.KindInvalidValue, re.Kind)
}

// A compiled script round-trips through its bytecode envelope with its binding names: Set and Get work by name on
// the decoded copy, which runs like the original; the signer is checked as in vm.Bytecode.Decode.
func TestCompiledEncode(t *testing.T) {
	t.Parallel()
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
	require.NoError(t, d.Run(defaultVM()))
	require.Equal(t, core.IntValue(43), d.MustGet("out"))
	require.Equal(t, 4, len(d.GetAll()))
	require.Error(t, d.Set("helper", core.IntValue(1))) // a script's own global is not a binding

	clone, err := d.Clone()
	require.NoError(t, err)
	clone.MustSet("a", core.IntValue(5))
	require.NoError(t, clone.Run(defaultVM()))
	require.Equal(t, core.IntValue(53), clone.MustGet("out"))
	require.Equal(t, core.IntValue(43), d.MustGet("out"))

	_, err = kavun.DecodeCompiled(bytes.NewReader(data), vm.HMACSigner(bytes.Repeat([]byte{2}, vm.MinHMACKeyLen)))
	require.True(t, errors.Is(err, vm.ErrUntrusted), "%v", err)
	_, err = kavun.DecodeCompiled(bytes.NewReader([]byte("nope")), nil)
	require.True(t, errors.Is(err, vm.ErrNotBytecode), "%v", err)

	// bytecode without bindings (the kavun CLI's) decodes too: it runs, and has nothing to Set or Get
	file := parse(t, `x := 1 + 2`)
	cc := compiler.NewCompiler(compiler.O0(), nil, file.InputFile, nil, nil, nil)
	require.NoError(t, cc.CompileNode(file))
	buf.Reset()
	require.NoError(t, cc.Bytecode().Encode(&buf, nil))
	d, err = kavun.DecodeCompiled(&buf, nil)
	require.NoError(t, err)
	require.Equal(t, 0, len(d.GetAll()))
	require.NoError(t, d.Run(defaultVM()))
}

// A function's result declaration survives an Encode/DecodeCompiled round trip: the count of named results, the
// spread return's and the end-of-body check's operands, the descriptor's result text.
func TestCompiledEncodeResults(t *testing.T) {
	t.Parallel()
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
			err = d.Run(defaultVM())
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
	t.Parallel()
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
			err = d.Run(defaultVM())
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
	t.Parallel()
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
			err = d.Run(defaultVM())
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
	t.Parallel()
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
		require.NoError(t, d.Run(defaultVM()))
		got, ok := d.MustGet("out").AsArray()
		require.True(t, ok)
		want := []string{"undefined", "undefined", "undefined", "5", "2", "6", "7", "[2, 3]", "[1]", "[]", "[3, 2, 1]", "undefined"}
		require.Equal(t, len(want), len(got))
		for i, w := range want {
			require.Equal(t, w, got[i].String(), "element %d", i)
		}

		d.MustSet("strict", core.True)
		err = d.Run(defaultVM())
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), "index_out_of_bounds: (slice) end 99 out of range"), err.Error())
	}
}

// The uuid static pool survives an Encode/DecodeCompiled round trip, the folded constant as the literal.
func TestCompiledEncodeUUID(t *testing.T) {
	t.Parallel()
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
		require.NoError(t, d.Run(defaultVM()))
		got, ok := d.MustGet("out").AsArray()
		require.True(t, ok)
		require.Equal(t, 3, len(got))
		require.Equal(t, core.NewStringValue(canon), got[0])
		require.Equal(t, core.NewStringValue("ffffffff-ffff-ffff-ffff-ffffffffffff"), got[1])
		require.Equal(t, core.True, got[2])
	}
}

// Enums survive an Encode/DecodeCompiled round trip: the descriptors travel in the static pool, one per declaration,
// restored once per decode, so the decoded copy's elements are equal among themselves, convert from text, iterate,
// and are refused by typed slots of another enum as the original's are.
func TestCompiledEncodeEnums(t *testing.T) {
	t.Parallel()
	src := `
type status = enum { pending, shipped, delivered }
type color = enum { red, pending }
f := func(status s) status { return s }
g := func() { type local = enum { a, b }; return local.b }
names := []
for e in status { names.push_in_place([string(e), type_name(e)]) }
p := status.pending // untyped: the comparison with another enum's element is decided at run time
out = [status("shipped") == status.shipped, f(status.delivered) == status.delivered, status.pending < status.shipped,
	p == color.pending, g() == g(), type_name(g()), names, array(status).map(e => e.string()), array(status).len(),
	array(color).contains(color.red), format(array(color))]
el = status.shipped
if mode == 1 { f(color.red) }
if mode == 2 { status("Shipped") }
`
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(src), "out", "mode", "el")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		data := buf.Bytes()

		for mode, want := range []string{
			"",
			"invalid_argument_type: (f) argument s expects type status, got color",
			`conversion: cannot convert string to status: no element named "Shipped"`,
		} {
			d, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
			require.NoError(t, err)
			require.NoError(t, d.Set("mode", core.IntValue(int64(mode))))
			err = d.Run(defaultVM())
			if want != "" {
				require.True(t, err != nil && strings.Contains(err.Error(), want), "%v", err)
				continue
			}
			require.NoError(t, err)
			require.Equal(t, `[true, true, true, false, true, "local", [["pending", "status"], ["shipped", "status"], ["delivered", "status"]], `+
				`["pending", "shipped", "delivered"], 3, true, "[color.red, color.pending]"]`, d.MustGet("out").String())
			name, ok := core.EnumElementName(d.MustGet("el"))
			require.True(t, ok)
			require.Equal(t, "shipped", name)
			e, ok := core.EnumOf(d.MustGet("el"))
			require.True(t, ok)
			require.Equal(t, "status", e.Name())
		}
	}

	// names, the value type and the values travel in the pool entry; a decoded value is frozen as the declared one
	src = `
type level = enum { low as "Low" = 1, high as "High" = [2, {k: u"x"}] }
type st = enum { a }
type money = enum decimal | st { low = 5, high = -2.5d }
p := level.high.value()
out = [string(level.low), level("High") == level.high, level.low.value(), format(p), money.low.value(), format([level.low]),
	is_immutable(p), is_immutable(p[1]), copy(p)[1].k]
el = money.low
if mode == 1 { p[1].k = 1 }
if mode == 2 { level("high") }
`
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(src), "out", "mode", "el")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		data := buf.Bytes()
		for mode, want := range []string{"", "not_assignable: type immutable-record", `conversion: cannot convert string to level: no element named "high"`} {
			d, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
			require.NoError(t, err)
			require.NoError(t, d.Set("mode", core.IntValue(int64(mode))))
			err = d.Run(defaultVM())
			if want != "" {
				require.True(t, err != nil && strings.Contains(err.Error(), want), "%v", err)
				continue
			}
			require.NoError(t, err)
			require.Equal(t, `["Low", true, 1, "[2, {\"k\": u\"x\"}]", 5d, "[level.low]", true, true, u"x"]`, d.MustGet("out").String())
			e, ok := core.EnumOf(d.MustGet("el"))
			require.True(t, ok)
			vt, typed := e.ValueType()
			require.True(t, typed)
			require.Equal(t, "decimal | st", vt.String())
			require.Equal(t, "st", vt.Members[1].Enum().Name()) // linked to the decoded pool's own enum
			require.True(t, slices.Equal([]string{"low", "high"}, e.Identifiers()))
			require.True(t, slices.Equal([]string{"low", "high"}, e.Names()))
			require.Equal(t, "-2.5d", e.Value(1).String())
			require.True(t, e.Value(1).Immutable)
		}
	}
}

// An enum declared in Go (rounding, an embedder's) travels in bytecode by reference: a decoded program's elements
// are the registered descriptor's, the same across decodes and equal to the host's; bytecode naming an enum this
// process does not register — or registers with other elements — is refused as incompatible.
func TestCompiledEncodeRegisteredEnums(t *testing.T) {
	src := `
f := func(rounding m) rounding { return m }
out = [f(rounding.half_even), host_level.mid, rounding("up"), (2.345d).round(2, rounding.half_up).format("v"), array(host_level).map(e => e.string())]
`
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(src), "out")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		data := buf.Bytes()
		var firsts []core.Value
		for range 2 {
			d, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
			require.NoError(t, err)
			require.NoError(t, d.Run(defaultVM()))
			out := d.MustGet("out")
			require.Equal(t, `[rounding.half_even, host_level.mid, rounding.up, "2.35d", ["low", "mid", "high"]]`, out.String())
			first, _ := out.AsArray()
			e, ok := core.EnumOf(first[0])
			require.True(t, ok && e == core.Rounding, "%v", e)
			e, ok = core.EnumOf(first[1])
			require.True(t, ok && e == hostLevel, "%v", e)
			firsts = append(firsts, first[0])
		}
		require.True(t, firsts[0].Equal(firsts[1]))
	}

	// a module's enums (dotted names) travel by reference the same way: the decoded script's elements are core's,
	// a typed slot's check holds, and a compile-time conversion and namespace read keep their identity
	calSrc := `
cal := import("calendar")
f := func(calendar.month m) calendar.weekday { return d"2026-12-01".add_months(cal.month_number(m) - 12, cal.month_step.clamp).weekday() }
out = [f(cal.month.december), cal.month("may"), import("calendar").frequency.monthly, cal.month_step.keep_month_end, array(cal.weekday).len()]
`
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(calSrc), "out")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		d, err := kavun.DecodeCompiled(bytes.NewReader(buf.Bytes()), nil)
		require.NoError(t, err)
		require.NoError(t, d.Run(defaultVM()))
		out := d.MustGet("out")
		require.Equal(t, `[calendar.weekday.tuesday, calendar.month.may, calendar.frequency.monthly, calendar.month_step.keep_month_end, 7]`, out.String())
		xs, _ := out.AsArray()
		for i, want := range []*core.Enum{core.CalendarWeekday, core.CalendarMonth, core.CalendarFrequency, core.CalendarMonthStep} {
			e, ok := core.EnumOf(xs[i])
			require.True(t, ok && e == want, "%d: %v", i, e)
		}
		require.True(t, xs[1].Equal(core.MonthValue(5)))
	}

	// fin's enums alike: an element is core's after a decode, a typed parameter's check holds, and a parameter that
	// takes one answers as before the encode
	finSrc := `
f := import("fin")
g := func(fin.day_count c) string { return f.day_count_name(c) }
out = [f.timing("advance"), f.parse_day_count("ACT/365F"), g(f.day_count.thirty_360_isda), import("fin").banding.marginal,
	f.payment(0.005d, 60, 25000, 0, f.timing.arrears, 2, rounding.half_even), f.days_between(d"2026-02-01", d"2026-03-01", f.day_count.thirty_360_eurobond)]
`
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		s := kavun.NewScript([]byte(finSrc), "out")
		s.SetOptimizationConfig(level)
		c, err := s.Compile()
		require.NoError(t, err)
		var buf bytes.Buffer
		require.NoError(t, c.Encode(&buf, nil))
		d, err := kavun.DecodeCompiled(bytes.NewReader(buf.Bytes()), nil)
		require.NoError(t, err)
		require.NoError(t, d.Run(defaultVM()))
		out := d.MustGet("out")
		require.Equal(t, `[fin.timing.advance, fin.day_count.act_365, "30E-ISDA/360", fin.banding.marginal, -483.32d, 30]`, out.String())
		xs, _ := out.AsArray()
		for i, want := range map[int]*core.Enum{0: stdfin.Timing, 1: stdfin.DayCount, 3: stdfin.Banding} {
			e, ok := core.EnumOf(xs[i])
			require.True(t, ok && e == want, "%d: %v", i, e)
		}
		require.True(t, xs[1].Equal(stdfin.DayCount.Element(1)))
	}

	// an enum registered only while the script is compiled: its bytecode is refused once it is gone (a reset drops
	// it), and when a later registration of the name declares other elements. Each registration below follows a
	// reset (the compiles, decodes and runs seal the registries); not parallel for that (resetRegistry).
	resetRegistry(t)
	_, err := core.RegisterEnum("encode_probe", "a", "b")
	require.NoError(t, err)
	c, err := kavun.NewScript([]byte(`out = encode_probe.b`), "out").Compile()
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, c.Encode(&buf, nil))
	data := buf.Bytes()
	d, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
	require.NoError(t, err)
	require.NoError(t, d.Run(defaultVM()))
	require.Equal(t, "encode_probe.b", d.MustGet("out").String())

	registry.Reset()
	_, err = kavun.DecodeCompiled(bytes.NewReader(data), nil)
	require.True(t, errors.Is(err, vm.ErrIncompatible), "%v", err)
	require.True(t, errors.Is(err, core.ErrUnknownEnum), "%v", err)
	_, err = kavun.NewScript([]byte(`out = encode_probe.b`), "out").Compile()
	require.Error(t, err)

	registry.Reset()
	_, err = core.RegisterEnum("encode_probe", "a", "c")
	require.NoError(t, err)
	_, err = kavun.DecodeCompiled(bytes.NewReader(data), nil)
	require.True(t, errors.Is(err, vm.ErrIncompatible), "%v", err)

	// the same registration repeated is refused, and every registration after the seal (the decode above)
	_, err = core.RegisterEnum("encode_probe", "a", "c")
	require.Equal(t, "host: (RegisterEnum) "+registry.SealedMessage, err.Error())
	registry.Reset()
	_, err = core.RegisterEnum("encode_probe", "a", "b")
	require.NoError(t, err)
	_, err = core.RegisterEnum("encode_probe", "a", "b")
	require.True(t, errs.AsError(err) != nil && errs.AsError(err).Kind == errs.KindHost, "%v", err)
	require.Equal(t, `host: (RegisterEnum) enum "encode_probe": the name is a registered enum's already: an enum is registered once`, err.Error())
	registry.Reset()

	// a registration is refused whole: a taken or malformed name, no element, a malformed or repeated element
	for _, bad := range []struct {
		name  string
		elems []string
		want  string
	}{
		{"rounding", []string{"a"}, "the name is a registered enum's already"},
		{"int", []string{"a"}, "enum \"int\""},
		{"int.level", []string{"a"}, "\"int\" is a type's name, not a module's"},
		{"len.level", []string{"a"}, "\"len\" is a builtin function's name, not a module's"},
		{"fin.npv", []string{"a"}, "\"fin\" is a builtin module: an embedder's enum is named under its own module"},
		{"calendar.level", []string{"a"}, "\"calendar\" is a builtin module"},
		{"mymodx.int", []string{"a"}, "\"int\" is a builtin type's name or reserved"},
		{"mymodx.any", []string{"a"}, "\"any\" is a builtin type's name or reserved"},
		{"mymodx.type", []string{"a"}, "enum \"mymodx.type\""},
		{"mymodx.string", []string{"a"}, "\"string\" is a builtin type's name or reserved"},
		{"mymodx.a.b", []string{"a"}, "one dot"},
		{"calendar.month", []string{"a"}, "\"calendar\" is a builtin module"},
		{"Level", []string{"a"}, "enum \"Level\""},
		{"level_probe", nil, "0 elements"},
		{"level_probe", []string{"a", "a"}, "element \"a\" is declared twice"},
		{"level_probe", []string{"_"}, "element \"_\" is no element name"},
		{"level_probe", []string{"Low"}, "element \"Low\" is no element name"},
		// a name a script's builtin or module would hide: unreachable, so refused
		{"len", []string{"a"}, "the name is a builtin function's"},
		{"keys", []string{"a"}, "the name is a builtin function's"},
		{"recover", []string{"a"}, "the name is a builtin function's"},
		{"fin", []string{"a"}, "enum \"fin\": the name is a module's"}, // the module first, before its enums
		{"json", []string{"a"}, "the name is a module's"},
		{"type", []string{"a"}, "enum \"type\""},
		{"any", []string{"a"}, "reserved"},
	} {
		_, err := core.RegisterEnum(bad.name, bad.elems...)
		require.True(t, err != nil && strings.Contains(err.Error(), bad.want), "%s %v: %v", bad.name, bad.elems, err)
		require.True(t, errs.AsError(err) != nil && errs.AsError(err).Kind == errs.KindHost, "%s: %v", bad.name, err)
		_, ok := core.LookupEnum("level_probe")
		require.True(t, !ok)
	}

	// a builtin module's name names the module, whatever enums it has: the whole message
	_, err = core.RegisterEnum("fin", "a")
	require.True(t, err != nil && err.Error() == `host: (RegisterEnum) enum "fin": the name is a module's`, "%v", err)

	// a module part and an undotted name exclude each other, whichever registers first
	_, err = core.RegisterEnum("probe_mod.level", "a")
	require.NoError(t, err)
	_, err = core.RegisterEnum("probe_mod", "a")
	require.True(t, err != nil && strings.Contains(err.Error(), "the name is the module part of enum probe_mod.level"), "%v", err)
	registry.Reset()
	_, err = core.RegisterEnum("probe_mod", "a")
	require.NoError(t, err)
	_, err = core.RegisterEnum("probe_mod.level", "a")
	require.True(t, err != nil && strings.Contains(err.Error(), "\"probe_mod\" is a type's name, not a module's"), "%v", err)
	registry.Reset()

	// an embedder module and its enum: the module exports no function of the enum's name, whichever registers first
	_, err = core.RegisterEnum("probe_mod.level", "a")
	require.NoError(t, err)
	b := core.NewModule(250, "probe_mod", true)
	b.PureFn(member.Lookup("len"), 0, "()", func(core.VM, []core.Value) (core.Value, error) { return core.Undefined, nil })
	require.NoError(t, b.Register())
	_, err = core.RegisterEnum("probe_mod.len", "a")
	require.True(t, err != nil && strings.Contains(err.Error(), "module probe_mod exports \"len\" already"), "%v", err)
	registry.Reset()
	_, err = core.RegisterEnum("probe_mod.len", "a")
	require.NoError(t, err)
	b = core.NewModule(250, "probe_mod", true)
	b.PureFn(member.Lookup("len"), 0, "()", func(core.VM, []core.Value) (core.Value, error) { return core.Undefined, nil })
	err = b.Register()
	require.True(t, err != nil && strings.Contains(err.Error(), "is the name of its enum probe_mod.len"), "%v", err)
	registry.Reset()

	// two registrations of one name (across a reset only) are two types: a refusal names each by its registration
	_, err = core.RegisterEnum("serial_probe", "a")
	require.NoError(t, err)
	held, err := kavun.NewScript([]byte(`out = x`), "serial_probe ?x", "out").Compile()
	require.NoError(t, err)
	registry.Reset()
	_, err = core.RegisterEnum("serial_probe", "a")
	require.NoError(t, err)
	maker, err := kavun.NewScript([]byte(`out = serial_probe.a`), "out").Compile()
	require.NoError(t, err)
	require.NoError(t, maker.Run(defaultVM()))
	err = held.Set("x", maker.MustGet("out"))
	require.Error(t, err)
	m := regexp.MustCompile(`\(x\) expects type serial_probe \(registered by the host, #(\d+)\), got serial_probe \(registered by the host, #(\d+)\)$`).FindStringSubmatch(err.Error())
	require.True(t, m != nil && m[1] != m[2], "%v", err)

	// an embedder module's name, and the other way round: a module named like a registered enum
	registry.Reset()
	require.NoError(t, core.NewModule(251, "enum_probe_mod", true).Register())
	_, err = core.RegisterEnum("enum_probe_mod", "a")
	require.True(t, err != nil && strings.Contains(err.Error(), "the name is a module's"), "%v", err)
	_, err = core.RegisterEnum("mod_probe_enum", "a")
	require.NoError(t, err)
	err = core.NewModule(252, "mod_probe_enum", true).Register()
	require.True(t, err != nil && strings.Contains(err.Error(), "the name is a registered enum's"), "%v", err)

	// the element form: carried by name and identifiers; the names and values come from the registration of the
	// process that decodes, so a re-registration with other names and values is what a decoded program sees
	elems := func(low, high string, lv, hv core.Value) []core.EnumElementDecl {
		return []core.EnumElementDecl{{Identifier: "low", Name: low, Value: lv}, {Identifier: "high", Name: high, Value: hv}}
	}
	_, err = core.RegisterEnumOf("tier_probe", elems("Low", "High", core.IntValue(1), core.IntValue(9))...)
	require.NoError(t, err)
	c, err = kavun.NewScript([]byte(`out = format([tier_probe.high, tier_probe.high.string(), tier_probe.high.value(), tier_probe.low < tier_probe.high])`), "out").Compile()
	require.NoError(t, err)
	buf.Reset()
	require.NoError(t, c.Encode(&buf, nil))
	data = slices.Clone(buf.Bytes())
	d, err = kavun.DecodeCompiled(bytes.NewReader(data), nil)
	require.NoError(t, err)
	require.NoError(t, d.Run(defaultVM()))
	out, _ := d.MustGet("out").AsString()
	require.Equal(t, `[tier_probe.high, "High", 9, true]`, out)
	registry.Reset()
	_, err = core.RegisterEnumOf("tier_probe", elems("lo", "hi", core.IntValue(2), core.Undefined)...)
	require.NoError(t, err)
	d, err = kavun.DecodeCompiled(bytes.NewReader(data), nil)
	require.NoError(t, err)
	require.NoError(t, d.Run(defaultVM()))
	out, _ = d.MustGet("out").AsString()
	require.Equal(t, `[tier_probe.high, "hi", undefined, true]`, out)
}

// The registries are sealed at their first use: each entry point — a compile (Script.Compile, Eval,
// compiler.NewCompiler), a decode (kavun.DecodeCompiled, vm.Bytecode.Decode, vm.Inspect), a run (VM.Reset, which
// Run goes through) — seals them on its own, and a registration after it is a host error.
func TestRegistrySealedAtFirstUse(t *testing.T) {
	// not parallel: resets and seals the registries (resetRegistry)
	resetRegistry(t)
	c, err := kavun.NewScript([]byte(`out = 1`), "out").Compile()
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, c.Encode(&buf, nil))
	data := buf.Bytes()
	decoded := &vm.Bytecode{}
	require.NoError(t, decoded.Decode(bytes.NewReader(data), nil))
	for _, use := range []struct {
		name string
		f    func()
	}{
		{"Script.Compile", func() {
			_, err := kavun.NewScript([]byte(`out = 1`), "out").Compile()
			require.NoError(t, err)
		}},
		{"Eval", func() {
			_, err := kavun.Eval(context.Background(), "1 + 1", nil)
			require.NoError(t, err)
		}},
		{"compiler.NewCompiler", func() { compiler.NewCompiler(nil, nil, nil, nil, nil, nil) }},
		{"kavun.DecodeCompiled", func() {
			_, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
			require.NoError(t, err)
		}},
		{"vm.Bytecode.Decode", func() { require.NoError(t, (&vm.Bytecode{}).Decode(bytes.NewReader(data), nil)) }},
		{"vm.Inspect", func() {
			_, err := vm.Inspect(bytes.NewReader(data), nil)
			require.NoError(t, err)
		}},
		{"VM.Reset", func() { defaultVM().Reset(decoded, nil) }},
		{"Compiled.Run", func() { require.NoError(t, c.Run(defaultVM())) }},
	} {
		registry.Reset()
		require.False(t, registry.Sealed(), use.name)
		use.f()
		require.True(t, registry.Sealed(), use.name)
		err := core.SetValueType(250, "late_type", core.ValueTypeDescr{})
		e := errs.AsError(err)
		require.True(t, e != nil && e.Kind == errs.KindHost, "%s: %v", use.name, err)
		require.Equal(t, "host: (SetValueType) "+registry.SealedMessage, err.Error())
	}
	// a reset lifts the seal: the same registration is accepted, and the next reset drops it again
	registry.Reset()
	require.NoError(t, core.SetValueType(250, "late_type", core.ValueTypeDescr{}))
	_, ok := core.LookupTypeName("late_type")
	require.True(t, ok)
	registry.Reset()
	_, ok = core.LookupTypeName("late_type")
	require.False(t, ok)
}

// The bytecode carries each function's descriptor: after an Encode/DecodeCompiled round trip, the script and
// closure values the decoded copy builds answer the FuncInfo the original's did — template, location, name, result.
func TestCompiledEncodeFuncInfo(t *testing.T) {
	t.Parallel()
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
	require.NoError(t, c.Run(defaultVM()))

	var buf bytes.Buffer
	require.NoError(t, c.Encode(&buf, nil))
	d, err := kavun.DecodeCompiled(&buf, nil)
	require.NoError(t, err)
	require.NoError(t, d.Run(defaultVM()))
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	m := `
	exp := import("expression")
	r = exp.check(ctx)
`

	src := `
export check := func(ctx) {
	closure := func() {
		if ctx.actiontimes < 0 {
			return true
		}
		return false
	}

	return closure()
}`

	s := kavun.NewScript([]byte(m), "ctx", "r")
	require.NoError(t, s.MountModules("", fstest.MapFS{"expression.kvn": {Data: []byte(src)}}))

	c, err := s.Compile()
	require.NoError(t, err)

	require.NoError(t, c.Set("ctx", kavun.MustValueOf(MAP{})))

	machine := defaultVM()
	err = c.Run(machine)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), `key_not_found: (field access) "actiontimes" not found in record`), err.Error())
	require.True(t, strings.Contains(err.Error(), "expression.kvn:4:"), err.Error())

	require.NoError(t, c.Set("ctx", kavun.MustValueOf(MAP{"actiontimes": 3})))
	require.NoError(t, c.Run(machine))
	r, err := c.Get("r")
	require.NoError(t, err)
	require.Equal(t, false, r.Interface())
}

// TestModuleMounts pins where source modules come from (docs/embedding.md § Source modules): mounts only, a module
// named by its path from the mount root without the extension, read from the one covering mount that holds it.
func TestModuleMounts(t *testing.T) {
	t.Parallel()
	mod := func(src string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(src)} }
	type mount struct {
		prefix string
		fsys   fstest.MapFS
	}
	// compile compiles `r = <src>` under the mounts and answers r, or the compile error
	compile := func(src string, ext string, mounts ...mount) (any, error) {
		s := kavun.NewScript([]byte(`r = `+src), "r")
		for _, m := range mounts {
			require.NoError(t, s.MountModules(m.prefix, m.fsys))
		}
		if ext != "" {
			require.NoError(t, s.SetModuleFileExt(ext))
		}
		c, err := s.Compile()
		if err != nil {
			return nil, err
		}
		require.NoError(t, c.Run(defaultVM()))
		return c.MustGet("r").Interface(), nil
	}
	works := func(src string, want any, mounts ...mount) {
		t.Helper()
		got, err := compile(src, "", mounts...)
		require.NoError(t, err, src)
		require.True(t, reflect.DeepEqual(want, got), "%s: %#v", src, got)
	}
	refused := func(src, msg, h string, mounts ...mount) {
		t.Helper()
		_, err := compile(src, "", mounts...)
		var ce *compiler.CompilerError
		require.True(t, errors.As(err, &ce), "%s: %v", src, err)
		require.Equal(t, msg, ce.Err.Error(), src)
		require.Equal(t, h, ce.Hint, src)
	}

	root := mount{"", fstest.MapFS{
		"c.kvn":           mod(`export v := 2`),
		"rules/vat.kvn":   mod(`export rate := 20; export v := import("rules/rates").v + import("c").v`),
		"rules/rates.kvn": mod(`export v := 1`),
		"lib/a.kvn":       mod(`export v := import("c").v`), // the importer's location plays no part
		"math.kvn":        mod(`export v := 9`),
		"jsno.kvn":        mod(`export v := 3`),
	}}
	vendor := mount{"vendor/fin", fstest.MapFS{
		"vat.kvn":     mod(`export v := 10`),
		"sub/x.kvn":   mod(`export v := import("vendor/fin/vat").v + 1`), // names are full paths inside a mount too
		"inner/y.kvn": mod(`export v := 30`),
		"inner/w.kvn": mod(`export v := 32`),
	}}
	inner := mount{"vendor/fin/inner", fstest.MapFS{
		"z.kvn": mod(`export v := 40`),
		"y.kvn": mod(`export v := 31`),
	}}

	// names are paths from the mount root, the same from anywhere
	works(`import("c").v`, int64(2), root)
	works(`import("rules/vat").v`, int64(3), root)
	works(`import("lib/a").v`, int64(2), root)
	works(`[import("rules/vat").rate, import("rules/vat").v]`, []any{int64(20), int64(3)}, root)
	// a mount at a prefix; mounts nest; a prefix covers whole path elements only
	works(`import("vendor/fin/vat").v`, int64(10), root, vendor)
	works(`import("vendor/fin/sub/x").v`, int64(11), root, vendor)
	works(`import("vendor/fin/inner/z").v`, int64(40), root, vendor, inner)
	refused(`import("vendor/finvat").v`, "module 'vendor/finvat' not found", "", vendor)
	refused(`import("vendor/fin/vat").v`, "module 'vendor/fin/vat' not found", "", root) // no mount covers it
	// a name two covering mounts hold
	refused(`import("vendor/fin/inner/y").v`,
		`module 'vendor/fin/inner/y' is ambiguous: the mounts "vendor/fin/inner" and "vendor/fin" both hold vendor/fin/inner/y.kvn`,
		"keep the module in one mount only", root, vendor, inner)
	works(`import("vendor/fin/inner/y").v`, int64(30), root, vendor) // one mount: fine
	refused(`import("lib/a").v`, `module 'lib/a' is ambiguous: the mounts "lib" and "" (the root) both hold lib/a.kvn`,
		"keep the module in one mount only", root, mount{"lib", fstest.MapFS{"a.kvn": mod(`export v := 0`)}})
	works(`[import("lib/b").v, import("c").v]`, []any{int64(0), int64(2)}, root, mount{"lib", fstest.MapFS{"b.kvn": mod(`export v := 0`)}})
	// the longest covering mount owns its subtree: a name it does not hold is not found, whatever a shorter one holds
	refused(`import("lib/a").v`, "module 'lib/a' not found", "", root, mount{"lib", fstest.MapFS{"b.kvn": mod(`export v := 0`)}})
	works(`import("vendor/fin/inner/w").v`, int64(32), root, vendor)
	refused(`import("vendor/fin/inner/w").v`, "module 'vendor/fin/inner/w' not found", "", root, vendor, inner)
	works(`import("vendor/fin/inner/z").v`, int64(40), vendor, inner) // no root mount: fine

	// the names no source module has: refused at the import, a hint only where the meant name resolves
	refused(`import("./c").v`, "module name './c' is a relative path: a source module is named by its path from the mount root", `write import("c")`, root)
	refused(`import("lib/../c").v`, "module name 'lib/../c' is a relative path: a source module is named by its path from the mount root", `write import("c")`, root)
	refused(`import("../c").v`, "module name '../c' is a relative path: a source module is named by its path from the mount root", "", root)
	refused(`import("./zz").v`, "module name './zz' is a relative path: a source module is named by its path from the mount root", "", root)
	refused(`import("/c").v`, "module name '/c' is an absolute path: a source module is named by its path from the mount root", `write import("c")`, root)
	refused(`import("rules//vat").v`, "module name 'rules//vat' has an empty path element", `write import("rules/vat")`, root)
	refused(`import("rules/").v`, "module name 'rules/' has an empty path element", "", root)
	refused(`import(".").v`, "module name '.' is a relative path: a source module is named by its path from the mount root", "", root)
	refused(`import("c.kvn").v`, "module name 'c.kvn' carries the file extension: a source module is named without it", `write import("c")`, root)
	refused(`import("rules/vat.kvn").v`, "module name 'rules/vat.kvn' carries the file extension: a source module is named without it", `write import("rules/vat")`, root)
	refused(`import("zz.kvn").v`, "module name 'zz.kvn' carries the file extension: a source module is named without it", "", root)
	refused(`import("./json").encode(1)`, "module name './json' is a relative path: a source module is named by its path from the mount root", `write import("json")`)
	refused(`import("\xff").v`, "module name '\xff' is not a module path: a source module is named by its path from the mount root", "", root)
	const sepMsg = "has a '\\' or ':': a source module is named by its path from the mount root, its elements separated by '/'"
	refused(`import("lib\\a").v`, "module name 'lib\\a' "+sepMsg, "", root)
	refused(`import("c:x").v`, "module name 'c:x' "+sepMsg, "", root)
	refused(`import("C:/c").v`, "module name 'C:/c' "+sepMsg, "", root)
	// a name in no mount
	refused(`import("zz").v`, "module 'zz' not found", "", root)
	refused(`import("c").v`, "module 'c' not found", "") // no mounts: builtin modules only

	// a builtin module's name a covering mount holds too: ambiguous at the import, however it is used
	const mathMsg = "module name 'math' is ambiguous: a builtin module and the source module math.kvn"
	const mathHint = "rename math.kvn and the imports that name it"
	refused(`import("math").pi`, mathMsg, mathHint, root)
	refused(`import("math").v`, mathMsg, mathHint, root)
	refused(`func() { m := import("math"); return m.pi }()`, mathMsg, mathHint, root)
	refused(`len([import("math")])`, mathMsg, mathHint, root)
	refused(`import("rules/vat").v`, "module name 'json' is ambiguous: a builtin module and the source module json.kvn",
		"rename json.kvn and the imports that name it",
		mount{"", fstest.MapFS{"rules/vat.kvn": mod(`export v := import("json").encode(1)`), "json.kvn": mod(`export v := 1`)}})
	// a name only a builtin module has keeps working, mounts or not; a source module may be named close to one
	plain := mount{"", fstest.MapFS{"c.kvn": mod(`export v := 2`), "jsno.kvn": mod(`export v := 3`)}}
	works(`import("math").hypot(3, 4)`, 5.0, plain, vendor)
	works(`import("math").hypot(3, 4)`, 5.0)
	works(`import("jsno").v`, int64(3), plain)
	works(`import("json").encode(1)`, []byte("1"), plain)
	works(`import("rules/vat").v`, int64(3), root, mount{"math", fstest.MapFS{"x.kvn": mod(`export v := 1`)}}) // covers math/x only

	// one extension, replaced as a whole
	yb := mount{"", fstest.MapFS{"a.yb": mod(`export v := import("b").v + 1`), "b.yb": mod(`export v := 1`), "c.kvn": mod(`export v := 5`)}}
	got, err := compile(`import("a").v`, ".yb", yb)
	require.NoError(t, err)
	require.Equal(t, int64(2), got)
	_, err = compile(`import("c").v`, ".yb", yb)
	require.True(t, err != nil && strings.Contains(err.Error(), "module 'c' not found"), "%v", err)
	_, err = compile(`import("a.yb").v`, ".yb", yb)
	require.True(t, err != nil && strings.Contains(err.Error(), "module name 'a.yb' carries the file extension"), "%v", err)
	_, err = compile(`import("c").v`, "", yb)
	require.NoError(t, err) // .kvn by default
	_, err = compile(`import("a").v`, "", yb)
	require.True(t, err != nil && strings.Contains(err.Error(), "module 'a' not found"), "%v", err)

	// the setup errors
	s := kavun.NewScript([]byte(`1`))
	require.NoError(t, s.MountModules("", fstest.MapFS{}))
	require.NoError(t, s.MountModules("rules", fstest.MapFS{}))
	require.NoError(t, s.MountModules("rules/inner", fstest.MapFS{}))
	for _, c := range []struct {
		prefix string
		fsys   fstest.MapFS
		msg    string
	}{
		{"", fstest.MapFS{}, `mount "": the prefix is already mounted`},
		{"rules", fstest.MapFS{}, `mount "rules": the prefix is already mounted`},
		{"rules", nil, `mount "rules": no file system`},
		{".", fstest.MapFS{}, `invalid mount prefix "."`},
		{"/rules", fstest.MapFS{}, `invalid mount prefix "/rules"`},
		{"rules/", fstest.MapFS{}, `invalid mount prefix "rules/"`},
		{"../x", fstest.MapFS{}, `invalid mount prefix "../x"`},
		{"a//b", fstest.MapFS{}, `invalid mount prefix "a//b"`},
		{"./a", fstest.MapFS{}, `invalid mount prefix "./a"`},
		{`a\b`, fstest.MapFS{}, `invalid mount prefix "a\\b"`},
		{"a:b", fstest.MapFS{}, `invalid mount prefix "a:b"`},
		{"C:/x", fstest.MapFS{}, `invalid mount prefix "C:/x"`},
	} {
		var fsys fs.FS
		if c.fsys != nil {
			fsys = c.fsys
		}
		err := s.MountModules(c.prefix, fsys)
		require.True(t, err != nil && strings.HasPrefix(err.Error(), c.msg), "%q: %v", c.prefix, err)
	}
	for _, ext := range []string{"", ".", "kvn", "x.kvn", ".a.b", ".a/b", `.a\b`, "./", ". ", ".\x00", ".k v", ".k:v", ".é", ".a*"} {
		require.True(t, s.SetModuleFileExt(ext) != nil, ext)
	}
	for _, ext := range []string{".kvn", ".yb", ".rules", ".fin_v2", ".k-1", ".KVN"} {
		require.NoError(t, s.SetModuleFileExt(ext), ext)
	}
}

// TestModuleMountNames pins a source module's name as its identity everywhere: the cache (one module however it is
// reached), messages, the names of its functions and body in a trace, its enums, the hints that write it.
func TestModuleMountNames(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"rules/geo.kvn": {Data: []byte(`export type status = enum { pending, done }
export f := func() {
	return 1 + "a"
}
export area := r => r * r
export n := import("rules/count").next()`)},
		"rules/count.kvn": {Data: []byte(`export next := func() { return 1 }`)},
		"lib/x.kvn":       {Data: []byte(`export s := import("rules/geo").status.done`)},
	}
	compile := func(src string) (*kavun.Compiled, error) {
		s := kavun.NewScript([]byte(src), "r")
		require.NoError(t, s.MountModules("", fsys))
		return s.Compile()
	}
	run := func(src string) (*kavun.Compiled, error) {
		c, err := compile(src)
		if err != nil {
			return nil, err
		}
		return c, c.Run(defaultVM())
	}
	// one module from the main script and from another module: one enum type
	c, err := run(`g := import("rules/geo"); r = [import("lib/x").s == g.status.done, import("lib/x").s, g.n]`)
	require.NoError(t, err)
	require.Equal(t, "[true, rules/geo.status.done, 1]", c.MustGet("r").String())
	// a trace names the module's function and file by the module's path
	_, err = run(`r = import("rules/geo").f()`)
	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re), "%v", err)
	require.Equal(t, "Runtime Error: invalid_binary_operator: int + string\n\tat rules/geo.kvn:3:11 in rules/geo.f\n\tat (main):1:25 in (main)", err.Error())
	// messages name the module by its path; a hint that writes it imports it by its path
	for src, want := range map[string][2]string{
		`g := import("rules/geo"); r = g.aera`:    {"module 'rules/geo' has no member 'aera'", "did you mean area?"},
		`status, area := import("rules/geo")`:     {"'status' is an enum of module 'rules/geo': an enum is no value, and destructuring takes values", `write import("rules/geo").status`},
		`g := import("rules/geo"); g.shape x = 1`: {"module 'rules/geo' exports no type 'shape'", ""},
	} {
		_, err := compile(src)
		var ce *compiler.CompilerError
		require.True(t, errors.As(err, &ce), "%s: %v", src, err)
		require.Equal(t, want[0], ce.Err.Error(), src)
		require.Equal(t, want[1], ce.Hint, src)
	}
	_, err = run(`area := import("rules/geo").area; r = import("rules/geo").status.done`) // the hint, followed
	require.NoError(t, err)
}

// foldFS is a file system that finds a name whatever its case, as macOS's and Windows's usually do, and lists its
// directories under their true names.
type foldFS struct{ fstest.MapFS }

// canonical answers the true name of name: a file or directory whose path equals it ignoring case; name itself when
// none does.
func (f foldFS) canonical(name string) string {
	if name == "." {
		return name
	}
	for p := range f.MapFS {
		for q := p; q != "."; q = path.Dir(q) {
			if strings.EqualFold(q, name) {
				return q
			}
		}
	}
	return name
}

func (f foldFS) Open(name string) (fs.File, error)     { return f.MapFS.Open(f.canonical(name)) }
func (f foldFS) Stat(name string) (fs.FileInfo, error) { return f.MapFS.Stat(f.canonical(name)) }
func (f foldFS) ReadFile(name string) ([]byte, error)  { return f.MapFS.ReadFile(f.canonical(name)) }
func (f foldFS) ReadDir(name string) ([]fs.DirEntry, error) {
	return f.MapFS.ReadDir(f.canonical(name))
}

// TestModuleNameExactMatch pins that a module name matches the directory entries exactly, element by element, on a
// file system that finds a name whatever its case: one file is one module, reached by one name.
func TestModuleNameExactMatch(t *testing.T) {
	t.Parallel()
	fsys := foldFS{fstest.MapFS{
		"lib/e.kvn":     {Data: []byte(`export type status = enum { a, b }; export v := 1`)},
		"Rules/Vat.kvn": {Data: []byte(`export v := 2`)},
		"math.kvn":      {Data: []byte(`export v := 3`)},
	}}
	// the fake finds every spelling
	_, err := fs.Stat(fsys, "LIB/E.kvn")
	require.NoError(t, err)
	compile := func(src string, lib ...fs.FS) error {
		s := kavun.NewScript([]byte(src), "r")
		require.NoError(t, s.MountModules("", fsys))
		for _, l := range lib {
			require.NoError(t, s.MountModules("lib", l))
		}
		c, err := s.Compile()
		if err != nil {
			return err
		}
		return c.Run(defaultVM())
	}
	notFound := func(src, name string, lib ...fs.FS) {
		t.Helper()
		err := compile(src, lib...)
		var ce *compiler.CompilerError
		require.True(t, errors.As(err, &ce), "%s: %v", src, err)
		require.Equal(t, "module '"+name+"' not found", ce.Err.Error(), src)
	}
	require.NoError(t, compile(`r = import("lib/e").v`))
	require.NoError(t, compile(`r = import("Rules/Vat").v`))
	notFound(`r = import("Lib/E").v`, "Lib/E")
	notFound(`r = import("lib/E").v`, "lib/E")
	notFound(`r = import("rules/vat").v`, "rules/vat")
	notFound(`r = import("Math").v`, "Math")
	// a builtin module's name meets a source file only under its exact name
	require.True(t, compile(`m := import("math"); r = m.pi`) != nil) // math.kvn: ambiguous
	fsys2 := foldFS{fstest.MapFS{"Math.kvn": {Data: []byte(`export v := 3`)}}}
	s := kavun.NewScript([]byte(`r = import("math").pi`), "r")
	require.NoError(t, s.MountModules("", fsys2))
	_, err = s.Compile()
	require.NoError(t, err)
	// the owning mount and the ambiguity check match exactly too
	lib := foldFS{fstest.MapFS{"e.kvn": {Data: []byte(`export v := 5`)}, "F.kvn": {Data: []byte(`export v := 6`)}}}
	err = compile(`r = import("lib/e").v`, lib)
	require.True(t, err != nil && strings.Contains(err.Error(), "is ambiguous"), "%v", err)
	notFound(`r = import("lib/E").v`, "lib/E", lib)
	notFound(`r = import("lib/f").v`, "lib/f", lib)
	require.NoError(t, compile(`r = import("lib/F").v`, lib))
	upper := foldFS{fstest.MapFS{"Lib/E.kvn": {Data: []byte(`export v := 1`)}}} // the root's Lib/E is no lib/e
	s = kavun.NewScript([]byte(`r = import("lib/e").v`), "r")
	require.NoError(t, s.MountModules("", upper))
	require.NoError(t, s.MountModules("lib", lib))
	_, err = s.Compile()
	require.NoError(t, err)
}

// TestModuleNameExactMatchOnDisk pins the same on the real file system, when it finds a name whatever its case
// (macOS, Windows): skipped on a case-sensitive one.
func TestModuleNameExactMatchOnDisk(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "lib"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "lib", "e.kvn"), []byte(`export v := 1`), 0o600))
	if _, err := os.Stat(filepath.Join(dir, "LIB", "E.kvn")); err != nil {
		t.Skip("the file system is case-sensitive")
	}
	r, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer r.Close()
	compile := func(src string) error {
		s := kavun.NewScript([]byte(src), "r")
		require.NoError(t, s.MountModules("", r.FS()))
		_, err := s.Compile()
		return err
	}
	require.NoError(t, compile(`r = import("lib/e").v`))
	for _, name := range []string{"Lib/E", "lib/E", "LIB/e"} {
		err := compile(`r = import("` + name + `").v`)
		require.True(t, err != nil && strings.Contains(err.Error(), "module '"+name+"' not found"), "%s: %v", name, err)
	}
}

// TestModuleMountOnDisk pins a directory mounted through os.OpenRoot: its files are modules, a relative symbolic link
// that stays inside works, and one leading out of it is refused at the import (os.DirFS would follow it).
func TestModuleMountOnDisk(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dir := filepath.Join(base, "root")
	write := func(name, src string) {
		path := filepath.Join(base, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(src), 0o600))
	}
	write("secret.kvn", `export v := 99`)
	write("root/c.kvn", `export v := 2`)
	write("root/lib/a.kvn", `export v := import("lib/sub/b").v + import("c").v`)
	write("root/lib/sub/b.kvn", `export v := 1`)
	write("root/lib/via_link.kvn", `export v := import("link_out").v`)
	r, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer r.Close()
	run := func(src string) (any, error) {
		s := kavun.NewScript([]byte(`r = `+src+`.v`), "r")
		require.NoError(t, s.MountModules("", r.FS()))
		c, err := s.Compile()
		if err != nil {
			return nil, err
		}
		require.NoError(t, c.Run(defaultVM()))
		return c.MustGet("r").Interface(), nil
	}
	got, err := run(`import("c")`)
	require.NoError(t, err)
	require.Equal(t, int64(2), got)
	got, err = run(`import("lib/a")`)
	require.NoError(t, err)
	require.Equal(t, int64(3), got)

	if err := os.Symlink("../secret.kvn", filepath.Join(dir, "link_out.kvn")); err != nil {
		t.Skip("no symbolic links on this platform:", err)
	}
	require.NoError(t, os.Symlink("c.kvn", filepath.Join(dir, "link_in.kvn")))
	require.NoError(t, os.Symlink("..", filepath.Join(dir, "outdir")))
	require.NoError(t, os.Symlink(filepath.Join(base, "secret.kvn"), filepath.Join(dir, "link_abs_out.kvn")))
	require.NoError(t, os.Symlink(filepath.Join(dir, "c.kvn"), filepath.Join(dir, "link_abs_in.kvn")))
	require.NoError(t, os.Symlink("lib", filepath.Join(dir, "libdir")))
	got, err = run(`import("link_in")`)
	require.NoError(t, err)
	require.Equal(t, int64(2), got)
	got, err = run(`import("libdir/a")`) // a directory link that stays inside
	require.NoError(t, err)
	require.Equal(t, int64(3), got)
	// an absolute link is refused by os.Root wherever it points, inside the root included
	for _, src := range []string{`import("link_out")`, `import("outdir/secret")`, `import("lib/via_link")`,
		`import("link_abs_out")`, `import("link_abs_in")`} {
		_, err := run(src)
		var ce *compiler.CompilerError
		require.True(t, errors.As(err, &ce), "%s: %v", src, err)
		require.True(t, strings.Contains(ce.Err.Error(), "cannot be read") && strings.Contains(ce.Err.Error(), "escapes"), "%s: %v", src, ce.Err)
	}
	// os.DirFS follows the same link out: the reason to mount os.OpenRoot(dir).FS()
	s := kavun.NewScript([]byte(`r = import("link_out").v`), "r")
	require.NoError(t, s.MountModules("", os.DirFS(dir)))
	_, err = s.Compile()
	require.NoError(t, err)
}

// Verifies that reassigning a builtin in a script does not leak across independently compiled scripts that share the
// same VM, and that the builtin remains accessible by name in scripts that do not reassign it.
func TestScript_BuiltinReassign_VMReuse(t *testing.T) {
	t.Parallel()
	machine := defaultVM()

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
	t.Parallel()
	machine := defaultVM()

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
	t.Parallel()
	machine := defaultVM()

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
	t.Parallel()
	machine := defaultVM()

	scr := kavun.NewScript([]byte(`
len := 999
fn := import("mod")
out = fn.size("abcd")
`), "out")
	require.NoError(t, scr.MountModules("", fstest.MapFS{"mod.kvn": {Data: []byte(`export size := func(s) { return len(s) }`)}}))

	c, err := scr.Compile()
	require.NoError(t, err)
	require.NoError(t, c.Run(machine))
	v, err := c.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(4), v.Interface())
}

func TestScriptConcurrency(t *testing.T) {
	// not parallel: registers a module (resetRegistry)
	resetRegistry(t)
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
			machine := defaultVM()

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
	machine := defaultVM()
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
	t.Parallel()
	machine := defaultVM()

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

func TestScriptMountedModule(t *testing.T) {
	// not parallel: registers a module (resetRegistry), before the first compile (an embedder module a source module
	// imports, at the end)
	resetRegistry(t)
	require.NoError(t, core.NewModule(kavun.UserDefinedType, "text1", true).
		PureFn(testMemberID("title"), 0, "(x)", func(v core.VM, args []core.Value) (core.Value, error) {
			s, _ := args[0].AsString()
			return core.NewStringValue(strings.Title(s)), nil
		}).
		Register())
	machine := defaultVM()

	// script1 imports "mod1"
	scr := kavun.NewScript([]byte(`out = import("mod1").five`), "out")
	require.NoError(t, scr.MountModules("", fstest.MapFS{"mod1.kvn": {Data: []byte(`export five := 5`)}}))
	c, err := scr.Compile()
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)
	v, err := c.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(5), v.Interface())

	// executing module function
	scr = kavun.NewScript([]byte(`m := import("mod1"); out = m.fn()`), "out")
	require.NoError(t, scr.MountModules("", fstest.MapFS{"mod1.kvn": {Data: []byte(`a := 3; export fn := func() { return a + 5 }`)}}))
	c, err = scr.Compile()
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)
	v, err = c.Get("out")
	require.NoError(t, err)
	require.Equal(t, int64(8), v.Interface())

	scr = kavun.NewScript([]byte(`out = import("mod1").title`), "out")
	require.NoError(t, scr.MountModules("", fstest.MapFS{"mod1.kvn": {Data: []byte(`text := import("text1"); export title := text.title("foo")`)}}))
	c, err = scr.Compile()
	require.NoError(t, err)
	err = c.Run(machine)
	require.NoError(t, err)
	v, err = c.Get("out")
	require.NoError(t, err)
	require.Equal(t, "Foo", v.Interface())
}

// os.args() answers what the host set with VM.SetArgs — never the process's command line — and [] when it set
// nothing. SetArgs copies the slice and applies it at the next Reset, as SetLimits does; later runs keep it.
func TestScriptArgs(t *testing.T) {
	s := kavun.NewScript([]byte(`out = import("os").args()`), "out")
	s.SetAllowedModules("os")
	c, err := s.Compile()
	require.NoError(t, err)
	machine, err := vm.NewVM(vm.Limits{})
	require.NoError(t, err)
	require.NoError(t, machine.SetAllowedModules("os"))
	args := func() string {
		t.Helper()
		require.NoError(t, c.Run(machine))
		return c.MustGet("out").String()
	}

	require.Equal(t, `[]`, args())
	require.True(t, machine.Args() == nil)

	argv := []string{"rules/vat", "2026", "-v"}
	machine.SetArgs(argv)
	require.True(t, machine.Args() == nil) // applied at the next Reset, not before
	argv[1] = "changed"                    // copied
	require.Equal(t, `["rules/vat", "2026", "-v"]`, args())
	require.Equal(t, `["rules/vat", "2026", "-v"]`, args()) // kept for the runs after
	require.True(t, slices.Equal([]string{"rules/vat", "2026", "-v"}, machine.Args()))

	machine.SetArgs(nil)
	require.Equal(t, `[]`, args())

	// a new array every call: changing it changes nothing the next call sees
	machine.SetArgs([]string{"a"})
	s = kavun.NewScript([]byte(`xs := import("os"); a := xs.args(); a.push("b"); out = xs.args()`), "out")
	s.SetAllowedModules("os")
	c, err = s.Compile()
	require.NoError(t, err)
	require.Equal(t, `["a"]`, args())

	// the arguments are charged to the memory budget
	s = kavun.NewScript([]byte(`out = import("os").args().len()`), "out")
	s.SetAllowedModules("os")
	c, err = s.Compile()
	require.NoError(t, err)
	machine.SetArgs([]string{strings.Repeat("x", 1<<20)})
	require.NoError(t, machine.SetLimits(vm.Limits{MaxMemory: 512 << 10}))
	err = c.Run(machine)
	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re) && re.Kind == "memory_limit", "%v", err)
}

// A source the parser cannot read from its first octet — a UTF-16 file, NUL — compiles to a parse error, never a
// panic.
func TestScriptIllegalFirstOctet(t *testing.T) {
	t.Parallel()
	for _, src := range []string{"\xff\xfex\x00 \x00:\x00=\x00 \x001\x00", "\x00", "\xff"} {
		_, err := kavun.NewScript([]byte(src)).Compile()
		var pe *parser.Error
		require.True(t, errors.As(err, &pe), "%q: %v", src, err)
		require.Equal(t, "(main):1:1", pe.Pos.String())
	}
}

// The script keeps its own copy of the source: a host that reuses its buffer after Compile changes no reported
// column — of a compile error read afterwards, or of a run's trace.
func TestScriptSourceBufferReused(t *testing.T) {
	t.Parallel()
	buf := []byte(`s := "é"; x := s + nope`)
	_, err := kavun.NewScript(buf).Compile()
	var ce *compiler.CompilerError
	require.True(t, errors.As(err, &ce), "%v", err)
	copy(buf, `s := "ab"`) // 'é' (two octets) becomes two characters
	require.Equal(t, "(main):1:20", ce.Pos().String())
	require.Equal(t, "(main):1:24", ce.End().String())

	buf = []byte(`s := "é"; x := s.int()`)
	c, err := kavun.NewScript(buf).Compile()
	require.NoError(t, err)
	copy(buf, `s := "ab"`)
	var re *kavun.RuntimeError
	require.True(t, errors.As(c.Run(newTestVM(t)), &re))
	require.Equal(t, "(main):1:18", re.Trace[0].Pos.String())
}

// An f-string's interpolation is reported where it is written: a compile error's span and a run-time trace point
// into the script, by character column (not into a synthetic file).
func TestScriptFStringPositions(t *testing.T) {
	t.Parallel()
	_, err := kavun.NewScript([]byte(`s := "日本"; x := f"{s} {1 + nope}"`)).Compile()
	var ce *compiler.CompilerError
	require.True(t, errors.As(err, &ce), "%v", err)
	require.Equal(t, "(main):1:28", ce.Pos().String())
	require.Equal(t, "(main):1:32", ce.End().String())
	require.Equal(t, "Compile Error: unresolved reference 'nope'\n\tat (main):1:28", ce.Error())

	c, err := kavun.NewScript([]byte("s := \"日本\"\nx := f\"{\\\"a\\\"} {s.int()}\"")).Compile()
	require.NoError(t, err)
	var re *kavun.RuntimeError
	require.True(t, errors.As(c.Run(newTestVM(t)), &re))
	require.Equal(t, "(main):2:19", re.Trace[0].Pos.String())

	_, err = kavun.NewScript([]byte(`x := f"{1 + }"`)).Compile()
	require.Equal(t, "Parse Error: f-string expression \"1 + \": expected operand, found 'EOF'\n\tat (main):1:13", err.Error())
}

// newTestVM answers a VM with the default limits.
func newTestVM(t *testing.T) *vm.VM {
	t.Helper()
	machine, err := vm.NewVM(vm.Limits{})
	require.NoError(t, err)
	return machine
}

// diagJSON answers d as its JSON record, decoded into a map: the fields present and their values.
func diagJSON(t *testing.T, d diag.Diagnostic) map[string]any {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, diag.Write(&buf, d))
	require.True(t, strings.HasSuffix(buf.String(), "\n") && strings.Count(buf.String(), "\n") == 1, "%q", buf.String())
	m := map[string]any{}
	require.NoError(t, json.Unmarshal(buf.Bytes(), &m))
	return m
}

// requireKeys holds the record m to exactly the fields keys.
func requireKeys(t *testing.T, m map[string]any, keys ...string) {
	t.Helper()
	got := slices.Sorted(maps.Keys(m))
	slices.Sort(keys)
	require.True(t, slices.Equal(keys, got), "fields %q, want %q", got, keys)
}

// Script.Check parses and compiles as written at O0 and answers the first error as a diagnostic — the error Compile
// reports, at O0 and at every other level — or nil; it never runs the script.
func TestScriptCheck(t *testing.T) {
	t.Parallel()
	require.True(t, kavun.NewScript([]byte(`x := 1; raise("never run")`)).Check() == nil)

	// a parse error: kind syntax, the offending token's span, a list reports its first error
	ds := kavun.NewScript([]byte("x := 1 +\ny := )\nz := )")).Check()
	require.Equal(t, 1, len(ds))
	d := ds[0]
	require.Equal(t, diag.PhaseParse, d.Phase)
	require.Equal(t, "syntax", d.Kind)
	require.Equal(t, diag.SeverityError, d.Severity)
	require.Equal(t, "(main)", d.File)
	require.Equal(t, 2, d.Line)
	m := diagJSON(t, d)
	requireKeys(t, m, "severity", "phase", "kind", "message", "file", "line", "col", "end_line", "end_col")

	// a compile error: its kind, the node's span in characters, its hint
	s := kavun.NewScript([]byte(`s := "ééé"; x := s + zzz_name`))
	s.SetFileName("app.kvn")
	ds = s.Check()
	require.Equal(t, 1, len(ds))
	d = ds[0]
	require.Equal(t, diag.PhaseCompile, d.Phase)
	require.Equal(t, "undefined_variable", d.Kind)
	require.Equal(t, "unresolved reference 'zzz_name'", d.Message)
	require.Equal(t, "app.kvn", d.File)
	require.True(t, d.Line == 1 && d.Col == 22 && d.EndLine == 1 && d.EndCol == 30, "%+v", d)
	ds = kavun.NewScript([]byte("x := 1\nio.print(x)")).Check()
	require.Equal(t, 1, len(ds))
	require.Equal(t, `import it first: io := import("io")`, ds[0].Hint)
	m = diagJSON(t, ds[0])
	require.Equal(t, `import it first: io := import("io")`, m["hint"])
	requireKeys(t, m, "severity", "phase", "kind", "message", "hint", "file", "line", "col", "end_line", "end_col")

	// the same first error Compile reports, at every level: literal-proven refusals included
	for _, src := range []string{
		"x := ", `x = 1`, `byte b = 300`, `a, b := [1, 2, 3]`, `int x = 1; x == "a"`, `return 1`,
		"f := func() {\n\tx := 1\n\tx := 2\n}", `if false { y := nope }`, `import("os")`, `x := 1`,
	} {
		ds := kavun.NewScript([]byte(src)).Check()
		for _, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O3()} {
			sc := kavun.NewScript([]byte(src))
			sc.SetOptimizationConfig(oc)
			_, err := sc.Compile()
			require.True(t, reflect.DeepEqual(kavun.Diagnose(err), ds), "%s at %d: %v vs %+v", src, oc.MaxPasses, err, ds)
		}
	}
	// the grant: a world module is refused unless granted
	ds = kavun.NewScript([]byte(`os := import("os")`)).Check()
	require.True(t, len(ds) == 1 && ds[0].Kind == "module_not_allowed", "%+v", ds)
	s = kavun.NewScript([]byte(`os := import("os")`))
	s.AllowAllModules()
	require.True(t, s.Check() == nil)

	// the mounts: a module is compiled and checked, its error reported in its own file
	s = kavun.NewScript([]byte(`v := import("lib/rates").v`))
	require.NoError(t, s.MountModules("lib", fstest.MapFS{"rates.kvn": {Data: []byte("export v := 1\n")}}))
	require.True(t, s.Check() == nil)
	s = kavun.NewScript([]byte(`v := import("lib/rates").v`))
	require.NoError(t, s.MountModules("lib", fstest.MapFS{"rates.kvn": {Data: []byte("x := 1\nexport v := nope\n")}}))
	ds = s.Check()
	require.True(t, len(ds) == 1 && ds[0].Kind == "undefined_variable" && ds[0].Line == 2, "%+v", ds)
	require.True(t, ds[0].File != "(main)" && strings.Contains(ds[0].File, "rates"), "%+v", ds)
	ds = kavun.NewScript([]byte(`v := import("lib/rates").v`)).Check()
	require.True(t, len(ds) == 1 && ds[0].Kind == "module_not_found", "%+v", ds)

	// the bindings: a binding is declared; a refused declaration is a record of its own, with no position
	s = kavun.NewScript([]byte(`out := limit + 1`), "int limit")
	require.True(t, s.Check() == nil)
	ds = kavun.NewScript([]byte(`out := 1`), "len").Check()
	require.True(t, len(ds) == 1 && ds[0].Phase == diag.PhaseCompile && ds[0].Kind == "host" && ds[0].Line == 0, "%+v", ds)
	require.Equal(t, `binding "len" is the name of a builtin function`, ds[0].Message)
	require.Equal(t, "choose another name", ds[0].Hint)
}

// Diagnose converts a run error into its record: the innermost position, the trace, the category and severity, and
// the payload of the script's own errors as JSON when it encodes; a load refusal into a load record; a bare engine
// error into a run record without a position; any other error into nothing.
func TestDiagnose(t *testing.T) {
	t.Parallel()
	require.True(t, kavun.Diagnose(nil) == nil)
	require.True(t, kavun.Diagnose(errors.New("boom")) == nil)
	for _, e := range []error{errs.NewHostError("x"), fmt.Errorf("run: %w", errs.NewInternalError("contained panic"))} {
		ds := kavun.Diagnose(e)
		require.Equal(t, 1, len(ds), "%v", e)
		ae := errs.AsError(e)
		require.True(t, reflect.DeepEqual(diag.Diagnostic{
			Severity: diag.SeverityError, Phase: diag.PhaseRun, Kind: ae.Kind, Message: ae.Message, Category: "system", Fatal: true,
		}, ds[0]), "%+v", ds[0])
		requireKeys(t, diagJSON(t, ds[0]), "severity", "phase", "kind", "message", "file", "category", "fatal")
	}
	hinted := errs.NewRecoverableError("invalid_value", "m")
	hinted.Hint = func() string { return "write it so" }
	require.Equal(t, "write it so", kavun.Diagnose(hinted)[0].Hint)
	hinted.Hint = func() string { panic("no") }
	require.Equal(t, "", kavun.Diagnose(hinted)[0].Hint)

	run := func(src string) error {
		t.Helper()
		c, err := kavun.NewScript([]byte(src)).Compile()
		require.NoError(t, err)
		err = c.Run(defaultVM())
		require.Error(t, err)
		return err
	}
	one := func(err error) diag.Diagnostic {
		t.Helper()
		ds := kavun.Diagnose(err)
		require.Equal(t, 1, len(ds), "%v", err)
		return ds[0]
	}

	// require with a record: category requirement, the payload as JSON, the trace innermost first
	d := one(run("f := func() {\n\trequire(false, {code: 42, at: 1.5d})\n}\nf()"))
	require.Equal(t, diag.PhaseRun, d.Phase)
	require.Equal(t, "requirement", d.Kind)
	require.Equal(t, "requirement", d.Category)
	require.False(t, d.Fatal)
	require.Equal(t, `{"at":"1.5","code":42}`, string(d.Payload))
	require.True(t, d.File == "(main)" && d.Line == 2 && d.Col > 0, "%+v", d)
	require.True(t, len(d.Trace) == 2 && d.Trace[0].Function == "f" && d.Trace[0].Line == 2 && d.Trace[1].Line == 4, "%+v", d.Trace)
	m := diagJSON(t, d)
	requireKeys(t, m, "severity", "phase", "kind", "message", "file", "line", "col", "category", "fatal", "trace", "payload")
	require.Equal(t, false, m["fatal"])
	require.Equal(t, map[string]any{"code": 42.0, "at": "1.5"}["code"], m["payload"].(map[string]any)["code"])
	frame := m["trace"].([]any)[0].(map[string]any)
	requireKeys(t, frame, "function", "file", "line", "col")

	// raise with a record: category user; a payload that does not encode is left out, the message renders it
	d = one(run(`raise({a: 1, b: "x"})`))
	require.True(t, d.Kind == "user" && d.Category == "user", "%+v", d)
	require.Equal(t, `{"a":1,"b":"x"}`, string(d.Payload))
	d = one(run(`raise({f: func() {}})`))
	require.True(t, d.Category == "user" && d.Payload == nil && d.Message != "", "%+v", d)
	_, has := diagJSON(t, d)["payload"]
	require.False(t, has)
	d = one(run(`raise("plain")`))
	require.Equal(t, `"plain"`, string(d.Payload))

	// a runtime kind: its message is its payload, so none
	d = one(run("x := [1]\ny := x[5]"))
	require.True(t, d.Kind == "index_out_of_bounds" && d.Category == "runtime" && d.Payload == nil && d.Line == 2, "%+v", d)
	require.True(t, d.EndLine == 0 && d.EndCol == 0, "%+v", d)
	// a fatal one: category system, fatal, present in JSON
	d = one(run("f := undefined; f = func() { return f() + 1 }; f()"))
	require.True(t, d.Kind == "stack_overflow" && d.Category == "system" && d.Fatal, "%+v", d)
	require.Equal(t, true, diagJSON(t, d)["fatal"])
	// a hint
	d = one(run(`x := "a".uper()`))
	require.Equal(t, "did you mean upper?", d.Hint)

	// a program decoded from bytecode keeps no source: no column, in the record and its frames
	c, err := kavun.NewScript([]byte("f := func() {\n\tx := [1]\n\treturn x[3]\n}\nf()")).Compile()
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, c.Encode(&buf, nil))
	data := slices.Clone(buf.Bytes())
	dc, err := kavun.DecodeCompiled(bytes.NewReader(data), nil)
	require.NoError(t, err)
	d = one(dc.Run(defaultVM()))
	require.True(t, d.Line == 3 && d.Col == 0 && len(d.Trace) == 2 && d.Trace[0].Col == 0, "%+v", d)
	m = diagJSON(t, d)
	requireKeys(t, m, "severity", "phase", "kind", "message", "hint", "file", "line", "category", "fatal", "trace")
	requireKeys(t, m["trace"].([]any)[0].(map[string]any), "function", "file", "line")

	// load refusals: phase load, the sentinel's kind, no position
	key := vm.HMACSigner(bytes.Repeat([]byte{1}, vm.MinHMACKeyLen))
	_, err = kavun.DecodeCompiled(bytes.NewReader(data), key)
	d = one(err)
	require.True(t, d.Phase == diag.PhaseLoad && d.Kind == "untrusted" && d.Line == 0 && d.File == "", "%+v", d)
	require.Equal(t, "untrusted bytecode: unsigned, and this application requires a signature", d.Message)
	requireKeys(t, diagJSON(t, d), "severity", "phase", "kind", "message", "file")
	_, err = kavun.DecodeCompiled(bytes.NewReader([]byte("nope")), nil)
	require.Equal(t, "not_bytecode", one(err).Kind)
	old := slices.Clone(data)
	old[5] = 0xff // the core version's major: another engine's
	_, err = kavun.DecodeCompiled(bytes.NewReader(old), nil)
	require.Equal(t, "incompatible", one(err).Kind)
	require.Equal(t, "recompile it from its source", one(err).Hint)
	require.NoError(t, hint.CheckStyle(one(err).Hint))
	// following the hint: compiled again from its source, the program loads and runs
	c, err = kavun.NewScript([]byte("f := func() {\n\tx := [1]\n\treturn x[3]\n}\nf()")).Compile()
	require.NoError(t, err)
	buf.Reset()
	require.NoError(t, c.Encode(&buf, nil))
	dc, err = kavun.DecodeCompiled(bytes.NewReader(buf.Bytes()), nil)
	require.NoError(t, err)
	require.Equal(t, "index_out_of_bounds", one(dc.Run(defaultVM())).Kind)
	require.Equal(t, "", one(fmt.Errorf("%w: x", vm.ErrUntrusted)).Hint) // the other load refusals: none
	require.Equal(t, "host_version_unset", one(fmt.Errorf("%w: x", vm.ErrHostVersionUnset)).Kind)

	// every kind a diagnostic names is in the registry, in the record's phase
	for _, k := range []string{"untrusted", "incompatible", "not_bytecode", "host_version_unset"} {
		info, ok := errs.LookupKind(k)
		require.True(t, ok && info.Phases == errs.PhaseLoad, k)
	}

	// a parse error list: the first error only; a compile error wrapped by the host is still found
	list := parser.ErrorList{{Msg: "first"}, {Msg: "second"}}
	ds := kavun.Diagnose(fmt.Errorf("load: %w", list))
	require.True(t, len(ds) == 1 && ds[0].Message == "first" && ds[0].Kind == "syntax", "%+v", ds)
}

// os.exit(n) ends the run, not the process (D-33): no further statement, no deferred call, no recover() sees it; Run,
// RunContext and Eval answer *ExitError{n} — no RuntimeError, no diagnostic — and the VM runs again after it. A host's
// VM.Call answers it too.
func TestOSExitEndsTheRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, src string
		code      int
	}{
		{"top level", `log.push_in_place("a"); import("os").exit(3); log.push_in_place("after")`, 3},
		{"inside a function", `f := func() { log.push_in_place("a"); import("os").exit(4); log.push_in_place("f after") }; f(); log.push_in_place("after")`, 4},
		{"a recover()ing region", `
f := func() any r { defer func() { log.push_in_place("deferred"); r = recover() }(); log.push_in_place("a"); import("os").exit(5) }
f(); log.push_in_place("after")`, 5},
		{"the main body's deferred calls", `defer func() { log.push_in_place("deferred") }(); defer func() { recover() }(); log.push_in_place("a"); import("os").exit(0)`, 0},
		{"inside a deferred call", `
f := func() { defer func() { log.push_in_place("d2") }(); defer func() { log.push_in_place("a"); import("os").exit(6); log.push_in_place("d1 after") }() }
f(); log.push_in_place("after")`, 6},
		{"inside a callback", `[1, 2].for_each(func(x) { log.push_in_place("a"); import("os").exit(7) }); log.push_in_place("after")`, 7},
		{"a deferred native call", `func() { defer import("os").exit(8); log.push_in_place("a") }(); log.push_in_place("after")`, 8},
		{"a negative code", `log.push_in_place("a"); import("os").exit(-1)`, -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := kavun.NewScript([]byte(tt.src), "log")
			s.SetAllowedModules("os")
			c, err := s.Compile()
			require.NoError(t, err)
			machine, err := vm.NewVM(vm.Limits{})
			require.NoError(t, err)
			require.NoError(t, machine.SetAllowedModules("os"))
			log := core.NewArrayValue(nil, false)
			require.NoError(t, c.Set("log", log))
			err = c.Run(machine)
			var ee *kavun.ExitError
			require.True(t, errors.As(err, &ee), "%T %v", err, err)
			require.Equal(t, tt.code, ee.Code)
			require.Equal(t, fmt.Sprintf("exit status %d", tt.code), err.Error())
			var re *kavun.RuntimeError
			require.False(t, errors.As(err, &re), "an exit is no runtime error")
			require.True(t, kavun.Diagnose(err) == nil, "an exit is no diagnostic")
			require.Equal(t, `["a"]`, c.MustGet("log").String()) // nothing ran after the exit: no statement, no deferred call

			// the VM runs again
			ok := kavun.NewScript([]byte(`log.push_in_place("b")`), "log")
			okc, err := ok.Compile()
			require.NoError(t, err)
			out := core.NewArrayValue(nil, false)
			require.NoError(t, okc.Set("log", out))
			require.NoError(t, okc.Run(machine))
			require.Equal(t, `["b"]`, okc.MustGet("log").String())
		})
	}

	t.Run("RunContext and Eval", func(t *testing.T) {
		t.Parallel()
		s := kavun.NewScript([]byte(`import("os").exit(9)`))
		s.SetAllowedModules("os")
		c, err := s.Compile()
		require.NoError(t, err)
		machine, err := vm.NewVM(vm.Limits{})
		require.NoError(t, err)
		require.NoError(t, machine.SetAllowedModules("os"))
		err = c.RunContext(context.Background(), machine)
		var ee *kavun.ExitError
		require.True(t, errors.As(err, &ee) && ee.Code == 9, "%v", err)

		// Eval grants the pure modules only: os is refused at compile time, so an exit cannot reach it
		_, err = kavun.Eval(context.Background(), `import("os").exit(2)`, nil)
		require.True(t, err != nil && !errors.As(err, &ee), "%v", err)
	})

	t.Run("a host's VM.Call", func(t *testing.T) {
		t.Parallel()
		s := kavun.NewScript([]byte(`f = func(n) { import("os").exit(n) }`), "f")
		s.SetAllowedModules("os")
		c, err := s.Compile()
		require.NoError(t, err)
		machine, err := vm.NewVM(vm.Limits{})
		require.NoError(t, err)
		require.NoError(t, machine.SetAllowedModules("os"))
		require.NoError(t, c.Run(machine))
		_, err = machine.Call(c.MustGet("f"), []core.Value{core.IntValue(11)})
		var ee *kavun.ExitError
		require.True(t, errors.As(err, &ee) && ee.Code == 11, "%T %v", err, err)
		// the VM is as before the call: the function can be called again
		_, err = machine.Call(c.MustGet("f"), []core.Value{core.IntValue(12)})
		require.True(t, errors.As(err, &ee) && ee.Code == 12, "%T %v", err, err)
	})
}
