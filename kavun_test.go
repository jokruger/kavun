package kavun_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	goast "go/ast"
	goparser "go/parser"
	gotoken "go/token"
	iofs "io/fs"
	"maps"
	"math"
	"math/rand"
	"os"
	osexec "os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/member/members"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/reference"
	"github.com/jokruger/kavun/reference/examples"
	"github.com/jokruger/kavun/signature"
	"github.com/jokruger/kavun/stdlib/exec"
	"github.com/jokruger/kavun/stdlib/fs"
	"github.com/jokruger/kavun/vm"
)

const testOut = "out"

type MAP = map[string]any
type ARR = []any

type customError struct {
	err error
	str string
}

func (c *customError) Error() string {
	return c.str
}

func (c *customError) Unwrap() error {
	return c.err
}

func formatGlobals(globals []core.Value) (formatted []string) {
	for idx, global := range globals {
		if global.Type == value.Undefined {
			return
		}
		formatted = append(formatted, fmt.Sprintf("[% 3d] %s (%s|%v)", idx, global.String(), global.TypeName(), global))
	}
	return
}

type vmTracer struct {
	Out []string
}

func (o *vmTracer) Write(p []byte) (n int, err error) {
	o.Out = append(o.Out, string(p))
	return len(p), nil
}

func errorObject(v any) core.Value {
	if s, ok := v.(string); ok {
		return core.NewErrorValue(core.NewStringValue(s), core.KindUser, errs.CategoryUser, false)
	}
	return core.NewErrorValue(kavun.MustValueOf(v), core.KindUser, errs.CategoryUser, false)
}

func traceCompileRun(
	file *ast.File,
	symbols map[string]core.Value,
	customModules map[string][]byte,
	customBuiltinModules map[string]module,
	oc *compiler.OptimizationConfig,
) (res map[string]core.Value, trace []string, err error) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)

	defer func() {
		if e := recover(); e != nil {
			err = fmt.Errorf("panic: %v", e)

			// stack trace
			var stackTrace []string
			for i := 2; ; i += 1 {
				_, file, line, ok := runtime.Caller(i)
				if !ok {
					break
				}
				stackTrace = append(stackTrace, fmt.Sprintf("  %s:%d", file, line))
			}

			trace = append(trace, fmt.Sprintf("[Error Trace]\n\n  %s\n", strings.Join(stackTrace, "\n  ")))
		}
	}()

	globals := make([]core.Value, vm.GlobalsSize)

	symTable := compiler.NewSymbolTable()
	for name, value := range symbols {
		sym := symTable.Define(name)
		globals[sym.Index] = value
	}
	for idx, name := range vm.BuiltinFunctionNames {
		symTable.DefineBuiltin(idx, name)
	}

	// custom builtin modules are embedder modules (type ids from 240, clear of the embedder test types at 193+),
	// granted at both gates like the CLI does; the grant rules themselves are tested in script_test.go
	var registered []uint8
	defer func() {
		for _, t := range registered {
			_ = core.UnregisterModule(t)
		}
	}()
	for name, mod := range customBuiltinModules {
		t := uint8(240) + uint8(len(registered))
		b := core.NewModule(t, name, false)
		for k, v := range mod.cs {
			b.Const(testMemberID(k), v)
		}
		for slot, fn := range mod.fns {
			if fn.Pure {
				b.PureFn(testMemberID(fn.Name), slot, fn.Sig.Template(), fn.Func)
			} else {
				b.Fn(testMemberID(fn.Name), slot, fn.Sig.Template(), fn.Func)
			}
		}
		if err = b.Register(); err != nil {
			return
		}
		registered = append(registered, t)
	}
	machine.AllowAllModules()

	tr := &vmTracer{}
	c := compiler.NewCompiler(testOptimization(oc), nil, file.InputFile, symTable, nil, customModules, tr)
	c.AllowAllModules()
	var node ast.Node
	node, err = c.Optimize(file)
	if err != nil {
		return
	}
	err = c.CompileNode(node)
	trace = append(trace, fmt.Sprintf("\n[Compiler Trace]\n\n%s", strings.Join(tr.Out, "")))
	if err != nil {
		return
	}

	bytecode := c.Bytecode()
	trace = append(trace, fmt.Sprintf("\n[Compiled Constants]\n\n%s", strings.Join(bytecode.MustFormatStatics(), "\n")))
	trace = append(trace, fmt.Sprintf("\n[Compiled Instructions]\n\n%s\n", strings.Join(bytecode.MustFormatInstructions(), "\n")))

	machine.Reset(bytecode, globals)
	err = machine.Run()
	{
		res = make(map[string]core.Value)
		for name := range symbols {
			sym, depth, ok := symTable.Resolve(name, false)
			if !ok || depth != 0 {
				err = fmt.Errorf("symbol not found: %s", name)
				return
			}
			res[name] = globals[sym.Index]
		}
		trace = append(trace, fmt.Sprintf("\n[Globals]\n\n%s", strings.Join(formatGlobals(globals), "\n")))
	}
	// a run leaves the operand stack empty whether it succeeds or fails; the failure replaces the run's own error, so
	// no expectation on that error can pass over it
	if !machine.IsStackEmpty() {
		if err != nil {
			trace = append(trace, fmt.Sprintf("\n[Run Error]\n\n%s", err))
		}
		err = errors.New("non empty stack after execution")
	}

	return
}

func parse(t *testing.T, input string) *ast.File {
	testFileSet := ast.NewFileSet()
	testFile := testFileSet.AddFile("test", -1, len(input))

	p := parser.NewParser(testFile, []byte(input), nil)
	file, err := p.ParseFile()
	require.NoError(t, err)
	return file
}

// testMemberID answers name's member id, binding the next free embedder id for a name no builtin uses.
func testMemberID(name string) member.ID {
	if id := member.Lookup(name); id != member.Unknown {
		return id
	}
	id := member.FirstUserDefined
	for id.String() != "" {
		id++
	}
	member.Define(id, name)
	return id
}

type module struct {
	cs  map[string]core.Value
	fns map[uint64]*core.BuiltinFunction
}

type testOpts struct {
	customModules        map[string][]byte
	customBuiltinModules map[string]module
	symbols              map[string]core.Value
	skip2ndPass          bool
	optimization         *compiler.OptimizationConfig // nil: the suite default, see testOptimization
}

// testOptimization answers the optimization level a harness script compiles at: the test's own when it set one
// (Opts().Optimize), else the suite default — O0, so a test exercises the VM and the members as written rather than
// a folded constant (the static pool rebuilds a folded string and would hide, e.g., a wrong cached symbol count).
// KAVUN_TEST_OPT=O1|O2|O3 overrides the default for the whole suite: that run is the optimizer's
// result-preservation check over every harness script (`just test-opt`).
func testOptimization(oc *compiler.OptimizationConfig) *compiler.OptimizationConfig {
	if oc != nil {
		return oc
	}
	switch level := os.Getenv("KAVUN_TEST_OPT"); level {
	case "", "O0":
		return compiler.O0()
	case "O1":
		return compiler.O1()
	case "O2":
		return compiler.O2()
	case "O3":
		return compiler.O3()
	default:
		panic("KAVUN_TEST_OPT: unknown optimization level " + strconv.Quote(level))
	}
}

func Opts() *testOpts {
	return &testOpts{
		customModules:        make(map[string][]byte),
		customBuiltinModules: make(map[string]module),
		symbols:              make(map[string]core.Value),
		skip2ndPass:          false,
	}
}

func (o *testOpts) copy() *testOpts {
	c := &testOpts{
		customModules:        make(map[string][]byte),
		customBuiltinModules: make(map[string]module),
		symbols:              make(map[string]core.Value),
		skip2ndPass:          o.skip2ndPass,
		optimization:         o.optimization,
	}
	maps.Copy(c.customModules, o.customModules)
	maps.Copy(c.customBuiltinModules, o.customBuiltinModules)
	maps.Copy(c.symbols, o.symbols)
	return c
}

func (o *testOpts) Module(name string, mod string) *testOpts {
	c := o.copy()
	c.customModules[name] = []byte(mod)
	return c
}

func (o *testOpts) BuiltinModule(name string, mod module) *testOpts {
	c := o.copy()
	c.customBuiltinModules[name] = mod
	return c
}

func (o *testOpts) Symbol(name string, value core.Value) *testOpts {
	c := o.copy()
	c.symbols[name] = value
	return c
}

func (o *testOpts) Skip2ndPass() *testOpts {
	c := o.copy()
	c.skip2ndPass = true
	return c
}

// Optimize compiles the script at oc instead of the suite default (a preset, or a config with chosen passes).
func (o *testOpts) Optimize(oc *compiler.OptimizationConfig) *testOpts {
	c := o.copy()
	c.optimization = oc
	return c
}

func expectErrorAs(t *testing.T, input string, opts *testOpts, expected any) {
	if opts == nil {
		opts = Opts()
	}

	// parse
	program := parse(t, input)
	if program == nil {
		return
	}

	// compiler/VM
	_, trace, err := traceCompileRun(program, opts.symbols, opts.customModules, opts.customBuiltinModules, opts.optimization)
	require.Error(t, err, "\n"+strings.Join(trace, "\n"))
	require.True(t, errors.As(err, expected), "expected error as: %v, got: %v\n%s", expected, err, strings.Join(trace, "\n"))
}

func expectErrorIs(t *testing.T, input string, opts *testOpts, expected error) {
	if opts == nil {
		opts = Opts()
	}

	// parse
	program := parse(t, input)
	if program == nil {
		return
	}

	// compiler/VM
	_, trace, err := traceCompileRun(program, opts.symbols, opts.customModules, opts.customBuiltinModules, opts.optimization)
	require.Error(t, err, "\n"+strings.Join(trace, "\n"))
	require.True(t, errors.Is(err, expected), "expected error is: %s, got: %s\n%s", expected.Error(), err.Error(), strings.Join(trace, "\n"))
}

func expectError(t *testing.T, input string, opts *testOpts, expected string) {
	if opts == nil {
		opts = Opts()
	}

	expected = strings.TrimSpace(expected)
	if expected == "" {
		panic("expected must not be empty")
	}

	// parse
	program := parse(t, input)
	if program == nil {
		return
	}

	// compiler/VM
	_, trace, err := traceCompileRun(program, opts.symbols, opts.customModules, opts.customBuiltinModules, opts.optimization)
	require.Error(t, err, "\n"+strings.Join(trace, "\n"))
	require.True(t, strings.Contains(err.Error(), expected), "expected error string: %s, got: %s\n%s", expected, err.Error(), strings.Join(trace, "\n"))
	// a pin ending in a trace line must match the whole line: "at test:1:1 in f" is a substring of "at test:1:11 in f",
	// and of "at test:1:1 in f2"
	if trailingPos.MatchString(expected) {
		s := err.Error()
		require.True(t, strings.HasSuffix(s, expected) || strings.Contains(s, expected+"\n"), "expected error string: %s, got: %s\n%s", expected, s, strings.Join(trace, "\n"))
	}
}

var trailingPos = regexp.MustCompile(`:\d+:\d+( in \S+( \(deferred\))?)?$`)

func expectRun(t *testing.T, input string, opts *testOpts, expected any) {
	if opts == nil {
		opts = Opts()
	}

	symbols := opts.symbols
	if symbols == nil {
		symbols = make(map[string]core.Value)
	}
	symbols[testOut] = core.Undefined

	// first pass: run the code normally
	{
		// parse
		file := parse(t, input)
		if file == nil {
			return
		}

		// compiler/VM
		res, trace, err := traceCompileRun(file, symbols, opts.customModules, opts.customBuiltinModules, opts.optimization)
		require.NoError(t, err, "\n"+strings.Join(trace, "\n"))
		a := res[testOut]
		e := kavun.MustValueOf(expected)
		require.Equal(t, e, a, "\n"+strings.Join(trace, "\n"))
	}

	// second pass: run the code as import module
	if !opts.skip2ndPass {
		file := parse(t, `out = import("__code__")`)
		if file == nil {
			return
		}

		symbols[testOut] = core.Undefined
		modules := maps.Clone(opts.customModules)
		modules["__code__"] = []byte(fmt.Sprintf("out := undefined; %s; export out", input))
		res, trace, err := traceCompileRun(file, symbols, modules, opts.customBuiltinModules, opts.optimization)
		require.NoError(t, err, "\n"+strings.Join(trace, "\n"))
		a := res[testOut]
		e := kavun.MustValueOf(expected)
		require.Equal(t, e, a, "\n"+strings.Join(trace, "\n"))
	}
}

func TestUndefined(t *testing.T) {
	expectRun(t, `out = undefined`, nil, core.Undefined)
	// undefined has no parts: every index and every selector on it is a miss, and a read raises
	expectError(t, `undefined.a`, nil, `invalid_selector: type undefined has no property "a"`)
	expectError(t, `undefined[1]`, nil, `key_not_found: (index access) 1 not found in undefined`)
	expectError(t, `undefined["a"]`, nil, `key_not_found: (index access) "a" not found in undefined`)
	expectError(t, `undefined.a.b`, nil, `invalid_selector: type undefined has no property "a"`)
	expectError(t, `undefined[1][2]`, nil, `key_not_found: (index access) 1 not found in undefined`)
	expectError(t, `x := undefined; x.a`, nil, `invalid_selector: type undefined has no property "a"`)
	expectError(t, `r := {a: undefined}; r.a.b`, nil, `invalid_selector: type undefined has no property "b"`)
	expectRun(t, `out = format(undefined.int)`, nil, "<bound-member:undefined.int/0+>") // its members still answer
	expectRun(t, `out = undefined ? 1 : 2`, nil, 2)
	expectRun(t, `out = undefined == undefined`, nil, true)
	expectRun(t, `out = undefined == 1`, nil, false)
	expectRun(t, `out = 1 == undefined`, nil, false)
	expectError(t, `out = undefined == float([])`, nil, "conversion: cannot convert array to float") // no edge — raises even inside ==
	expectRun(t, `out = undefined.format("v")`, nil, "undefined")

	// undefined answers questions about itself (==, !=, truthiness); an operator that needs its value raises,
	// whichever side it is on — the full matrix is TestUndefinedOperand
	expectError(t, `out = undefined + 1`, nil, "invalid_binary_operator: undefined + int: undefined has no value")
	expectError(t, `out = 1 + undefined`, nil, "invalid_binary_operator: int + undefined: undefined has no value")
	expectError(t, `out = undefined + "foo"`, nil, "invalid_binary_operator: undefined + string")
	expectError(t, `out = undefined < 1`, nil, "invalid_binary_operator: undefined < int")
	expectError(t, `out = 1 < undefined`, nil, "invalid_binary_operator: int < undefined")
	expectError(t, `out = -undefined`, nil, "invalid_unary_operator: - undefined: undefined has no value")
	expectError(t, `out = ^undefined`, nil, "invalid_unary_operator: ^ undefined")
	expectRun(t, `out = !undefined`, nil, true)

	// the ACTION plane raises — iteration is an action
	expectError(t, `for x in undefined {}`, nil, "not_iterable")
	expectRun(t, `out = is_iterable(undefined)`, nil, false)
	expectRun(t, `out = is_immutable(undefined)`, nil, true) // true unless the value can be mutated — exceptionless

	// the maybe-missing rescue: undefined carries every conversion member, default-mandatory
	expectRun(t, `out = undefined.array([])`, nil, ARR{})
	expectRun(t, `out = undefined.dict(dict({a: 1})).keys()`, nil, ARR{"a"})
	expectRun(t, `out = undefined.record({a: 1}).a`, nil, 1)
	expectRun(t, `out = undefined.byte(b'\x07')`, nil, byte(7))
	expectRun(t, `out = undefined.runes(u"x").string()`, nil, "x")
	expectRun(t, `out = undefined.decimal(decimal("1.5")) == decimal("1.5")`, nil, true)
	expectRun(t, `out = undefined.time(time(5)) == time(5)`, nil, true)
	expectError(t, `undefined.int()`, nil, "value is missing")

	u := core.Undefined
	s, _ := u.AsString()
	require.Equal(t, "", s)
	require.Equal(t, "undefined", u.String())

	expectRun(t, fmt.Sprintf(`out = undefined == %s`, u.String()), nil, true)
}

// TestUndefinedOperand pins the undefined-operand rule: undefined answers questions about itself (==, !=,
// truthiness, ?=, and membership on an array, where it is an element like any other — text, a dict and a range
// refuse it as any argument of the wrong type); an operator that needs its value raises — every arithmetic,
// bitwise, concatenation and order operator with undefined on either side or both, unary - and ^, and the
// compound assignments and ++ / -- built on them, which leave their target as it was. Unary + answers its operand
// unchanged on every type. Everything built on an operator follows it; on a one-element receiver it runs no
// operator and answers the element. The behaviour is the same at every optimization level.
func TestUndefinedOperand(t *testing.T) {
	const hint = ": undefined has no value — test for it with == / !=, or supply a default"
	for _, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
		opts := Opts().Optimize(oc)
		// every binary operator family, undefined on the left, the right and both — constants (foldable) and
		// variables (not)
		for _, op := range []string{"+", "-", "*", "/", "%", "&", "|", "^", "&^", "<<", ">>", "<", ">", "<=", ">="} {
			expectError(t, `out = undefined `+op+` 1`, opts, "invalid_binary_operator: undefined "+op+" int"+hint)
			expectError(t, `out = 1 `+op+` undefined`, opts, "invalid_binary_operator: int "+op+" undefined"+hint)
			expectError(t, `out = undefined `+op+` undefined`, opts, "invalid_binary_operator: undefined "+op+" undefined"+hint)
			expectError(t, `u := undefined; x := 2; out = u `+op+` x`, opts, "invalid_binary_operator: undefined "+op+" int"+hint)
			expectError(t, `u := undefined; x := 2; out = x `+op+` u`, opts, "invalid_binary_operator: int "+op+" undefined"+hint)
		}
		// concatenation, merge, repeat, and the other operand types
		for _, c := range []struct{ src, msg string }{
			{`"a" + undefined`, "string + undefined"}, {`undefined + "a"`, "undefined + string"},
			{`[1] + undefined`, "array + undefined"}, {`undefined + [1]`, "undefined + array"},
			{`dict({a: 1}) + undefined`, "dict + undefined"}, {`u"a" + undefined`, "immutable-runes + undefined"},
			{`b"a" + undefined`, "immutable-bytes + undefined"}, {`"a" * undefined`, "string * undefined"},
			{`1.5 < undefined`, "float < undefined"}, {`2d * undefined`, "decimal * undefined"},
			{`true < undefined`, "bool < undefined"}, {`'a' + undefined`, "rune + undefined"},
			{`date("2024-01-01") + undefined`, "date + undefined"}, {`time(0) - undefined`, "time - undefined"},
			{`{a: 1} + undefined`, "record + undefined"}, {`(1..3) + undefined`, "range + undefined"},
		} {
			expectError(t, `out = `+c.src, opts, "invalid_binary_operator: "+c.msg+hint)
		}
		// the raise is at the operator, at every level — an unused result or a bare expression statement included
		expectError(t, `out = undefined + 1`, opts, "at test:1:17 in test")
		expectError(t, `x := undefined + 1; out = 5`, opts, "invalid_binary_operator: undefined + int"+hint)
		expectError(t, `undefined < 2; out = 5`, opts, "invalid_binary_operator: undefined < int"+hint)
		// unary operators
		expectError(t, `out = -undefined`, opts, "invalid_unary_operator: - undefined"+hint)
		expectError(t, `out = ^undefined`, opts, "invalid_unary_operator: ^ undefined"+hint)
		expectError(t, `u := undefined; out = -u`, opts, "invalid_unary_operator: - undefined"+hint)
		// compound assignments and ++ / -- follow their operator; the target keeps its value
		for _, c := range []string{`x := undefined; x += 1`, `x := undefined; x -= 1`, `x := undefined; x *= 2`, `x := undefined; x++`,
			`x := undefined; x--`, `x := undefined; x <<= 1`, `x := 1; x += undefined`, `a := [undefined]; a[0] += 1`,
			`a := [undefined]; a[0]++`, `r := {f: undefined}; r.f *= 2`, `r := {f: undefined}; r.f--`,
			`d := dict({k: undefined}); d["k"] += 1`, `s := "a"; s += undefined`} {
			expectError(t, c, opts, "invalid_binary_operator")
			expectError(t, c, opts, hint)
		}
		expectRun(t, `try := func(f) result { defer func(){ result = recover().kind() }(); f() }; a := [undefined]; k := try(func() { a[0] += 1 }); out = [k, a]`, opts,
			ARR{"invalid_binary_operator", ARR{core.Undefined}})
		expectRun(t, `try := func(f) result { defer func(){ result = recover().kind() }(); f() }; r := {f: undefined}; k := try(func() { r.f *= 2 }); out = [k, r.f]`, opts,
			ARR{"invalid_binary_operator", core.Undefined})
		// the target keeps its value: a global, a variable captured by a closure, a dict entry
		const tryKind = "try := func(f) result { defer func(){ result = recover().kind() }(); f() }; "
		expectRun(t, tryKind+`g := 1; k := try(func() { g += undefined }); out = [k, g]`, opts,
			ARR{"invalid_binary_operator", 1})
		expectRun(t, tryKind+`f := func() { y := 1; k := try(func() { y -= undefined }); return [k, y] }; out = f()`, opts,
			ARR{"invalid_binary_operator", 1})
		expectRun(t, tryKind+`f := func() { y := undefined; k := try(func() { y++ }); return [k, y] }; out = f()`, opts,
			ARR{"invalid_binary_operator", core.Undefined})
		expectRun(t, tryKind+`d := dict({k: 1}); k := try(func() { d["k"] *= undefined }); out = [k, d["k"]]`, opts,
			ARR{"invalid_binary_operator", 1})
		// an error operand outranks undefined's guidance: the pair is refused as an error operand is
		expectError(t, `out = undefined + error("e")`, opts, "invalid_binary_operator: undefined + error")
		expectError(t, `out = error("e") < undefined`, opts, "invalid_binary_operator: error < undefined")

		// the answering cells, unchanged
		for _, c := range []struct {
			src  string
			want any
		}{
			{`undefined == undefined`, true}, {`undefined != undefined`, false}, {`undefined == 0`, false}, {`0 != undefined`, true},
			{`undefined in [1, undefined]`, true}, {`undefined in [1, 2]`, false}, {`undefined in dict({a: undefined}).values()`, true},
			{`!undefined`, true}, {`!!undefined`, false}, {`undefined ? 1 : 2`, 2}, {`undefined && 1`, core.Undefined},
			{`1 && undefined`, core.Undefined}, {`undefined || 5`, 5}, {`0 || undefined`, core.Undefined}, {`is_true(undefined)`, false},
			{`undefined.is_true()`, false}, {`undefined.format()`, "undefined"},
		} {
			expectRun(t, `out = `+c.src, opts, c.want)
		}
		expectRun(t, `out = 0; if undefined { out = 1 }`, opts, 0)
		expectRun(t, `x := undefined; x ?= 3; out = x`, opts, 3)
		expectRun(t, `u := undefined; out = f"{u} x {u:>10}|"`, opts, "undefined x  undefined|") // formatting, not +
		expectError(t, `out = 1 in undefined`, opts, "invalid_binary_operator: int in undefined")
		// membership: undefined is an element of an array; text, a dict and a range refuse it as a wrong argument
		for _, c := range []string{`undefined in "abc"`, `undefined in u"abc"`, `undefined in bytes("abc")`,
			`undefined in dict({a: 1})`, `undefined in (1..3)`, `undefined not in "abc"`} {
			expectError(t, `out = `+c, opts, "invalid_argument_type: (in) argument")
		}
		// unary + answers its operand unchanged, on every type, undefined included
		expectRun(t, `out = +undefined`, opts, core.Undefined)
		expectRun(t, `u := undefined; out = +u`, opts, core.Undefined)
		expectRun(t, `out = +"a"`, opts, "a")
		expectRun(t, `out = +[1]`, opts, ARR{1})

		// everything built on an operator follows it
		for _, c := range []string{`[3, undefined].sum()`, `[undefined, 3].sum()`, `[3, undefined].avg()`, `[undefined].avg()`,
			`[3, undefined].min()`, `[undefined, 3].max()`, `[2, undefined, 1].sort()`, `[2, undefined, 1].rsort()`,
			`[2, 0, 1].sort_by(x => x == 0 ? undefined : x)`, `[2, 0, 1].rsort_by(x => x == 0 ? undefined : x)`,
			`[2, 0, 1].min_by(x => x == 0 ? undefined : x)`, `[0, 2, 1].max_by(x => x == 0 ? undefined : x)`,
			`min(1, undefined)`, `max(undefined, 1)`, `[1, 2].reduce(undefined, (a, x) => a + x)`} {
			expectError(t, `out = `+c, opts, "invalid_binary_operator")
			expectError(t, `out = `+c, opts, hint)
		}
		// a one-element receiver runs no operator and answers its element; avg divides, so it raises
		expectRun(t, `out = [undefined].sum()`, opts, core.Undefined)
		expectRun(t, `out = [undefined].min()`, opts, core.Undefined)
		expectRun(t, `out = [undefined].max()`, opts, core.Undefined)
		expectRun(t, `out = [undefined].sort()`, opts, ARR{core.Undefined})
		expectError(t, `out = [undefined].avg()`, opts, "invalid_binary_operator: undefined / int"+hint)
		expectError(t, `out = [undefined, 1].min()`, opts, "invalid_binary_operator: int < undefined"+hint)
		// unique / dedup / contains compare with ==, which answers
		expectRun(t, `out = [undefined, 1, undefined].unique()`, opts, ARR{core.Undefined, 1})
		expectRun(t, `out = [undefined, undefined, 1].dedup()`, opts, ARR{core.Undefined, 1})

		// the ways out
		expectRun(t, `x := undefined; out = x != undefined && x < 3`, opts, false)
		expectRun(t, `r := {a: 1}; out = r.?age != undefined && r.?age >= 18`, opts, false)
		expectRun(t, `out = dict({a: 1}).get("k", 0) + 1`, opts, 1)
		expectRun(t, `out = {a: 1}.?k.int(0) + 1`, opts, 1)
		expectRun(t, `x := undefined; x ?= 0; x += 1; out = x`, opts, 1)
		expectRun(t, `xs := [3, undefined, 4]; out = xs.remove(undefined).sum()`, opts, 7)
	}
}

// A single read x[k] / x.name answers the part, or misses: a position outside a sequence, a key or field not held,
// a name the receiver does not answer, any part of undefined. A miss raises — the kind follows the receiver — and
// is told apart from a read that is not a miss at all (a key of the wrong type, a receiver with no parts).
func TestSingleReadMiss(t *testing.T) {
	probe := `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e.kind() } }(); result = f() }
`
	cases := []struct {
		src  string
		want any // the part, or the kind of the raise
	}{
		// sequences: a position outside [-len, len) is a miss; a negative position counts from the end
		{`[1, 2][1]`, 2}, {`[1, 2][-2]`, 1}, {`[1, 2][2]`, "index_out_of_bounds"}, {`[1, 2][-3]`, "index_out_of_bounds"},
		{`[][0]`, "index_out_of_bounds"}, {`[1, 2]["x"]`, "invalid_index_type"}, {`[1, 2][1.5]`, "invalid_value"},
		{`"ab"[-1]`, 'b'}, {`"ab"[2]`, "index_out_of_bounds"}, {`"ab"[-3]`, "index_out_of_bounds"},
		{`b"ab"[0]`, byte('a')}, {`b"ab"[2]`, "index_out_of_bounds"},
		{`u"ab"[1]`, 'b'}, {`u"ab"[-3]`, "index_out_of_bounds"},
		{`range(0, 4, 2)[1]`, 2}, {`range(0, 4, 2)[2]`, "index_out_of_bounds"}, {`range(0, 0)[0]`, "index_out_of_bounds"},
		// dict: a missing key is a miss, a present key holding undefined is not
		{`dict({a: 1})["a"]`, 1}, {`dict({a: 1})["zz"]`, "key_not_found"}, {`dict({u: undefined})["u"]`, core.Undefined},
		{`dict({a: 1})[[1]]`, "key_not_found"}, {`dict({a: 1})[[[1]]]`, "invalid_index_type"},
		// dict selector: members only — a key is never read by name
		{`dict({a: 1}).zz`, "invalid_selector"}, {`dict({a: 1}).a`, "invalid_selector"},
		{`format(dict({a: 1}).keys)`, "<bound-member:dict.keys/0>"},
		// record: index and selector read the same fields
		{`{a: 1}["a"]`, 1}, {`{a: 1}.a`, 1}, {`{a: 1}["zz"]`, "key_not_found"}, {`{a: 1}.zz`, "key_not_found"},
		{`{u: undefined}.u`, core.Undefined}, {`{a: {b: 1}}.a.zz`, "key_not_found"}, {`{a: 1}.zz.b.c`, "key_not_found"},
		{`{a: 1}.zz[0]`, "key_not_found"},
		// a member-reading selector: a name the type does not answer is a miss
		{`[1].zz`, "invalid_selector"}, {`"a".zz`, "invalid_selector"}, {`(5).zz`, "invalid_selector"},
		{`format([1].len)`, "<bound-member:array.len/0>"},
		{`import("math").zz`, "invalid_selector"}, {`import("math").pi > 3`, true},
		// undefined has no parts
		{`undefined[0]`, "key_not_found"}, {`undefined["a"]`, "key_not_found"}, {`undefined.a`, "invalid_selector"},
		{`func(x) { return x[0] }(undefined)`, "key_not_found"},
		// not a miss: a receiver with no parts
		{`(5)[0]`, "not_accessible"}, {`error("e")[0]`, "not_accessible"},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			expectRun(t, probe+`out = try(func(){ return `+tc.src+` })`, Opts().Skip2ndPass(), tc.want)
		})
	}

	// a compound assignment reads first, strictly: a missing key or position raises; a plain write creates it
	expectError(t, `d := dict({a: 1}); d["zz"] += 1`, nil, "key_not_found")
	expectError(t, `r := {a: 1}; r.zz += 1`, nil, "key_not_found")
	expectError(t, `r := {a: 1}; r["zz"] += 1`, nil, "key_not_found")
	expectError(t, `a := [1]; a[1] += 1`, nil, "index_out_of_bounds")
	expectRun(t, `d := dict({a: 1}); d["a"] += 1; d["zz"] = 5; out = [d["a"], d["zz"]]`, nil, ARR{2, 5})
	expectRun(t, `r := {a: 1}; r.a += 1; r.zz = 5; out = r`, nil, MAP{"a": 2, "zz": 5})

	// the message of each family
	expectError(t, `[1, 2][9]`, nil, "index_out_of_bounds: (index access) 9 out of range [0, 2]")
	expectError(t, `[1, 2][-9]`, nil, "index_out_of_bounds: (index access) -9 out of range [0, 2]")
	expectError(t, `"héllo"[5]`, nil, "index_out_of_bounds: (index access) 5 out of range [0, 5]")
	expectError(t, `[1, 2]["9"]`, nil, "index_out_of_bounds: (index access) 9 out of range [0, 2]")
	expectError(t, `dict({a: 1})["zz"]`, nil, `key_not_found: (key access) "zz" not found in dict`)
	expectError(t, `{a: 1}.zz`, nil, `key_not_found: (field access) "zz" not found in record`)
	expectError(t, `import("math").zz`, nil, "invalid_selector: module 'math' has no member 'zz'")
	expectError(t, `(5).zz`, nil, `invalid_selector: type int has no property "zz"`)

	// the strict read holds at every optimization level
	expectError(t, `out = dict({a: 1})["zz"]`, Opts().Optimize(compiler.O3()), "key_not_found")
	expectError(t, `out = {a: 1}.zz`, Opts().Optimize(compiler.O3()), "key_not_found")
	expectError(t, `out = undefined.a`, Opts().Optimize(compiler.O3()), "invalid_selector")
	expectError(t, `out = [1, 2][5]`, Opts().Optimize(compiler.O3()), "index_out_of_bounds")
}

// The soft slot x[?k] / x.?name answers undefined on a miss — and only on a miss: an error that is not a miss still
// raises. Each step of a chain is soft only where it is marked; a call on a soft result is an ordinary call.
func TestSoftRead(t *testing.T) {
	probe := `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e.kind() } }(); result = f() }
`
	cases := []struct {
		src  string
		want any // the part, undefined, or the kind of the raise
	}{
		// a miss answers undefined; a hit answers the part
		{`[1, 2][?1]`, 2}, {`[1, 2][?-1]`, 2}, {`[1, 2][?2]`, core.Undefined}, {`[1, 2][?-3]`, core.Undefined},
		{`[][?0]`, core.Undefined}, {`"ab"[?5]`, core.Undefined}, {`"ab"[?0]`, 'a'}, {`b"ab"[?2]`, core.Undefined},
		{`u"ab"[?9]`, core.Undefined}, {`range(0, 4, 2)[?2]`, core.Undefined}, {`range(0, 4, 2)[?1]`, 2},
		{`dict({a: 1})[?"a"]`, 1}, {`dict({a: 1})[?"zz"]`, core.Undefined}, {`dict({a: 1})[?1]`, core.Undefined},
		{`dict({u: undefined})[?"u"]`, core.Undefined},
		{`{a: 1}[?"zz"]`, core.Undefined}, {`{a: 1}.?zz`, core.Undefined}, {`{a: 1}.?a`, 1},
		// a member-reading selector is soft too
		{`dict({a: 1}).?zz`, core.Undefined}, {`dict({a: 1}).?a`, core.Undefined},
		{`format(dict({a: 1}).?keys)`, "<bound-member:dict.keys/0>"},
		{`[1].?zz`, core.Undefined}, {`format([1].?len)`, "<bound-member:array.len/0>"}, {`(5).?zz`, core.Undefined},
		{`import("math").?zz`, core.Undefined}, {`import("math").?pi > 3`, true},
		// undefined has no parts: a soft read of any of them is undefined
		{`undefined[?0]`, core.Undefined}, {`undefined[?"a"]`, core.Undefined}, {`undefined.?a`, core.Undefined},
		// soft excuses a miss only
		{`[1, 2][?"x"]`, "invalid_index_type"}, {`[1, 2][?1.5]`, "invalid_value"}, {`(5)[?0]`, "not_accessible"},
		{`error("e")[?0]`, "not_accessible"}, {`dict({a: 1})[?[[1]]]`, "invalid_index_type"},
		// chains: each step is soft only where marked
		{`{a: {b: 1}}.?a.b`, 1}, {`{a: 1}.?zz.b`, "invalid_selector"}, {`{a: 1}.?zz.?b.?c`, core.Undefined},
		{`{a: 1}.?zz[?0]`, core.Undefined}, {`{a: 1}.?zz[0]`, "key_not_found"}, {`{a: {}}.a.?b`, core.Undefined},
		{`{a: 1}.zz.?b`, "key_not_found"}, {`[[1]][?0][?5]`, core.Undefined}, {`[[1]][?5][0]`, "key_not_found"},
		// a call on the soft result calls what was read: a member, a field's function, a module's function
		{`[1, 2].?len()`, 2}, {`{f: func(x) { return x + 1 }}.?f(1)`, 2}, {`import("math").?cbrt(8)`, 2.0},
		{`[1, 2].?map(func(x) { return x * 2 })`, ARR{2, 4}},
		// ... and a miss calls undefined, which raises as calling undefined raises
		{`{a: 1}.?zz()`, "not_callable"}, {`[1].?zz()`, "not_callable"}, {`(5).?zz()`, "not_callable"},
		{`import("math").?zz(1)`, "not_callable"}, {`{a: 1}.?a()`, "not_callable"},
		{`[1].zz()`, "invalid_method"}, // the unmarked member call keeps its own error
		// placeholders keep the slot soft
		{`[[1], []].map(_[?0])`, ARR{1, core.Undefined}}, {`[{a: 1}, {}].map(_.?a)`, ARR{1, core.Undefined}},
		{`func() { f := _[?_]; return f([1], 3) }()`, core.Undefined}, {`[[1, 2], []].map(_.?len())`, ARR{2, 0}},
		// inside other forms
		{`true ? [1][?5] : 0`, core.Undefined}, {`[1][?5] == undefined`, true}, {`f"{dict({a: 1})[?` + "`zz`" + `]}"`, "undefined"},
		{`[dict({a: 1})[?"a"], dict({a: 1})[?"b"]]`, ARR{1, core.Undefined}},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			expectRun(t, probe+`out = try(func(){ return `+tc.src+` })`, Opts().Skip2ndPass(), tc.want)
		})
	}

	// defer of a soft member call: the read happens at the defer statement, the call at exit
	expectRun(t, `r := {f: func() { out = 7 }}; func() { defer r.?f() }()`, nil, 7)
	expectError(t, `r := {}; func() { defer r.?zz() }()`, nil, "not_callable")

	// '?' marks a read only, and is never a value
	expectError(t, `d := dict(); d[?"k"] = 1`, nil, "cannot assign to the soft slot")
	expectError(t, `r := {}; r.?k = 1`, nil, "cannot assign to the soft slot")
	expectError(t, `a := [1]; a[?0] += 1`, nil, "cannot assign to the soft slot")
	expectError(t, `a := [1]; a[?0]++`, nil, "cannot assign to the soft slot")
	expectRun(t, `x := {a: {}}; x.?a.b = 1; out = x.a.b`, nil, 1) // only the written slot is refused
	expectError(t, `x := {}; x.?a.b = 1`, nil, "not_assignable")

	// the soft read holds at every optimization level, folded or not
	expectRun(t, `out = [1, 2][?5]`, Opts().Optimize(compiler.O3()), core.Undefined)
	expectRun(t, `out = dict({a: 1})[?"zz"]`, Opts().Optimize(compiler.O3()), core.Undefined)
	expectRun(t, `out = {a: 1}.?zz`, Opts().Optimize(compiler.O3()), core.Undefined)
	expectRun(t, `r := {a: 1}; out = r.?a`, Opts().Optimize(compiler.O3()), 1)
	expectError(t, `out = {a: 1}.?zz.b`, Opts().Optimize(compiler.O3()), "invalid_selector")
}

// A key list x[k1, ?k2, …] answers an array of the single reads, one per key (a list among the items contributes
// its keys); a trailing comma makes one key a key list (x[k,] is an array of one, x[k] the bare part); the name form
// x.(a, ?b) the selector reads, an array also for one name. Each row is run at O0 and at O3 (the optimizer must not
// change a result), rendered with format(), or "!kind" for a raise.
func TestKeyList(t *testing.T) {
	probe := `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = "!" + e.kind() } }(); result = format(f()) }
a := [10, 20, 30, 40]
s := "héllo"
b := b"abc"
u := u"abc"
g := 10..20
d := dict({x: 1, y: 2, "1": 7})
r := {x: 1, y: 2}
m := import("math")
`
	cases := []struct {
		src  string
		want string // the format() of the result, or "!kind" of the raise
	}{
		// array: key lists, a single list item (array, range, empty, one element), mixed keys and lists
		{`a[0, 2]`, `[10, 30]`}, {`a[-1, 0, -1]`, `[40, 10, 40]`}, {`a[[1, 3]]`, `[20, 40]`}, {`a[1..3]`, `[20, 30]`},
		{`a[3..1]`, `[40, 30]`}, {`a[[]]`, `[]`}, {`a[[2]]`, `[30]`}, {`a[0..0]`, `[]`}, {`a[0, 1..3, [3], []]`, `[10, 20, 30, 40]`},
		{`a[(0..4:2)]`, `[10, 30]`}, {`a[1.0, "2"]`, `[20, 30]`}, {`a[0, 0]`, `[10, 10]`}, {`a[[0, 0], 0..1]`, `[10, 10, 10]`},
		// softness: per key, per list
		{`a[0, ?9]`, `[10, undefined]`}, {`a[?9, ?-9]`, `[undefined, undefined]`}, {`a[?[0, 9]]`, `[10, undefined]`},
		{`a[?2..6]`, `[30, 40, undefined, undefined]`}, {`a[[0, 9], ?9]`, `!index_out_of_bounds`}, {`a[?[0], 9]`, `!index_out_of_bounds`},
		// strict misses and errors raise; non-miss errors raise whatever the marks say; in key order
		{`a[0, 9]`, `!index_out_of_bounds`}, {`a[9, "x"]`, `!index_out_of_bounds`}, {`a["x", 9]`, `!invalid_index_type`},
		{`a[?9, "x"]`, `!invalid_index_type`}, {`a[?"x", 0]`, `!invalid_index_type`}, {`a[0, 1.5]`, `!invalid_value`},
		{`a[0..9]`, `!index_out_of_bounds`}, {`a[[0, [1]]]`, `!invalid_index_type`}, {`a[?[[1]]]`, `!invalid_index_type`},
		{`a[[9, [1]]]`, `!index_out_of_bounds`}, {`a[?[9, [1]]]`, `!invalid_index_type`}, {`a[[true]]`, `!invalid_index_type`},
		// string, runes, bytes, range: runes, runes, bytes, ints
		{`s[0, 1, 4]`, `['h', 'é', 'o']`}, {`s[1..3]`, `['é', 'l']`}, {`s[?9, -1]`, `[undefined, 'o']`}, {`s[[]]`, `[]`},
		{`s[0, 9]`, `!index_out_of_bounds`}, {`"\xffa"[0, 1]`, `['\udcff', 'a']`}, {`s["ab"]`, `!invalid_index_type`},
		{`u[0, 2]`, `['a', 'c']`}, {`u[?[5, 1]]`, `[undefined, 'b']`}, {`u[0, 5]`, `!index_out_of_bounds`},
		{`b[0, 2]`, `[byte(97), byte(99)]`}, {`b[1..3]`, `[byte(98), byte(99)]`}, {`b[?3, 0]`, `[undefined, byte(97)]`}, {`b[3, 0]`, `!index_out_of_bounds`},
		{`g[0, -1]`, `[10, 19]`}, {`g[2..4]`, `[12, 13]`}, {`g[?[0, 10]]`, `[10, undefined]`}, {`g[0, 10]`, `!index_out_of_bounds`},
		// a list's elements are keys like written ones: text in the slot is one key
		{`a[["1", 2.0]]`, `[20, 30]`}, {`s[[0]]`, `['h']`}, {`s["0"]`, `h`},
		// dict, record: values; an int key reads as its text
		{`d["y", "x"]`, `[2, 1]`}, {`d[["x", "y"]]`, `[1, 2]`}, {`d[1, "x"]`, `[7, 1]`}, {`d["x", ?"zz"]`, `[1, undefined]`},
		{`d[?["zz", "y"]]`, `[undefined, 2]`}, {`d["x", "zz"]`, `!key_not_found`}, {`d[0..2]`, `!key_not_found`},
		{`d[?0..2]`, `[undefined, 7]`}, {`d["x", {}]`, `!invalid_index_type`}, {`d[[["x"]]]`, `!invalid_index_type`},
		{`r["y", "x"]`, `[2, 1]`}, {`r[["x"]]`, `[1]`}, {`r["x", ?"zz"]`, `[1, undefined]`}, {`r["zz", "x"]`, `!key_not_found`},
		// module: a string key reads the member, as the selector does
		{`m["pi"] == m.pi`, `true`}, {`m["cbrt", "pi"][0](27)`, `3`}, {`m[?"zz"]`, `undefined`}, {`m["zz"]`, `!invalid_selector`},
		{`m[1]`, `!invalid_index_type`}, {`m["pi", ?"zz"][1]`, `undefined`}, {`m[["pi"]].len()`, `1`}, {`m[?1]`, `!invalid_index_type`},
		// undefined: every key is a miss
		{`undefined[1, 2]`, `!key_not_found`}, {`undefined[?1, ?2]`, `[undefined, undefined]`}, {`undefined[?[1, 2]]`, `[undefined, undefined]`},
		{`undefined[[]]`, `[]`}, {`undefined[?0..3]`, `[undefined, undefined, undefined]`},
		// no parts: not a miss
		{`(5)[0, 1]`, `!not_accessible`}, {`(5)[?0, ?1]`, `!not_accessible`}, {`(5)[[0]]`, `!not_accessible`},
		// a trailing comma after one key: a key list of one, an array of one on every receiver; a list item still
		// splices (x[l,] is x[l]); x[k] stays the bare part
		{`a[0]`, `10`}, {`a[0,]`, `[10]`}, {`a[-1,]`, `[40]`}, {`a[?9,]`, `[undefined]`}, {`a[9,]`, `!index_out_of_bounds`},
		{`a[[1, 2],]`, `[20, 30]`}, {`a[1..3,]`, `[20, 30]`}, {`a[?[0, 9],]`, `[10, undefined]`}, {`a[0, 1,]`, `[10, 20]`},
		{`a[1,][0]`, `20`}, {`a[1,].len()`, `1`}, {`a[[0],]`, `[10]`}, {`a[[[0]],]`, `!invalid_index_type`},
		{`s[1,]`, `['é']`}, {`s[?9,]`, `[undefined]`}, {`u[0,]`, `['a']`}, {`b[0,]`, `[byte(97)]`}, {`g[0,]`, `[10]`},
		{`d["x",]`, `[1]`}, {`d[1,]`, `[7]`}, {`d[?"zz",]`, `[undefined]`}, {`d["zz",]`, `!key_not_found`},
		{`r["x",]`, `[1]`}, {`r[?"zz",]`, `[undefined]`}, {`r["zz",]`, `!key_not_found`},
		{`m["pi",][0] == m.pi`, `true`}, {`m[?"zz",]`, `[undefined]`}, {`m["zz",]`, `!invalid_selector`},
		{`undefined[?0,]`, `[undefined]`}, {`undefined[0,]`, `!key_not_found`}, {`(5)[0,]`, `!not_accessible`},
		{`func() { f := _[_,]; return f(a, 1) }()`, `[20]`}, {`[0, 3].map(a[_,])`, `[[10], [40]]`}, {`f"{a[1,]}"`, `[20]`},
		// the name form: the selector, pointwise
		{`r.(y, x)`, `[2, 1]`}, {`r.(x, ?zz)`, `[1, undefined]`}, {`r.(x)`, `[1]`}, {`r.(x,)`, `[1]`}, {`r.(x, zz)`, `!key_not_found`},
		{`r.(x, y,)`, `[1, 2]`}, {`m.(cbrt, pi)[0](8)`, `2`}, {`m.(?zz)`, `[undefined]`}, {`m.(zz)`, `!invalid_selector`},
		{`a.(len, first)`, `[<bound-member:array.len/0>, <bound-member:array.first/0+>]`}, {`a.(len, ?zz)[0]()`, `4`},
		{`d.(keys)`, `[<bound-member:dict.keys/0>]`}, {`d.(x)`, `!invalid_selector`}, {`s.(upper)[0]()`, `HÉLLO`},
		{`undefined.(?x, ?y)`, `[undefined, undefined]`}, {`undefined.(x)`, `!invalid_selector`},
		{`r.(x)[0]`, `1`}, {`m.(cbrt)[0](8)`, `2`}, {`a.(len)[0]()`, `4`}, {`r.(x).(len)[0]()`, `1`},
		// chains continue after either form
		{`a[0, 1].len()`, `2`}, {`a[0, 1][1]`, `20`}, {`r.(x, y).len()`, `2`}, {`r.(x, y)[1]`, `2`}, {`a[[0, 1]][?5]`, `undefined`},
		// placeholders: each '_' of a key list is a parameter, in slot order
		{`func() { f := _[_, _]; return f(a, 0, 3) }()`, `[10, 40]`}, {`[0, 3].map(a[_, 0])`, `[[10, 10], [40, 10]]`},
		{`[r, {x: 5, y: 6}].map(_.(y, x))`, `[[2, 1], [6, 5]]`}, {`func() { f := _[?_]; return f(a, [0, 9]) }()`, `[10, undefined]`},
		{`func() { f := _[0, ?_]; return f(a, 9) }()`, `[10, undefined]`},
		// f-strings, the ternary inside an item
		{`f"{a[1, 2]}"`, `[20, 30]`}, {`f"{d[` + "`x`" + `, ?` + "`q`" + `]:>16}"`, `  [1, undefined]`},
		{`f"{r.(x, ?b)}"`, `[1, undefined]`}, {`a[(true ? 1 : 2), 3]`, `[20, 40]`}, {`(true ? a : b)[0, 1]`, `[10, 20]`},
		// the result length is guarded before anything is allocated
		{`a[?0..1000000000000]`, `!invalid_value`}, {`a[0..1000000000000]`, `!invalid_value`},
		{`a[0..1000000000]`, `!index_out_of_bounds`}, {`undefined[(0..1 << 62), (0..1 << 62)]`, `!invalid_value`},
	}
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		for _, tc := range cases {
			t.Run(tc.src, func(t *testing.T) {
				expectRun(t, probe+`out = try(func(){ return `+tc.src+` })`, Opts().Skip2ndPass().Optimize(level), tc.want)
			})
		}
	}

	// the sequence types agree: the same keys read the same symbols (each in its own element type)
	for _, x := range []string{`"abc"`, `u"abc"`, `b"abc"`, `['a', 'b', 'c']`, `(97..100)`} {
		expectRun(t, `n := func(v) { return v.map(func(e) { return e == undefined ? -1 : int(e) }) }; x := `+x+
			`; out = [n(x[0, 2]), n(x[?[1, 9]]), n(x[2..0]), n(x[[]]), n(x[-1, [0]])]`, nil,
			ARR{ARR{97, 99}, ARR{98, -1}, ARR{99, 98}, ARR{}, ARR{99, 97}})
		expectError(t, `x := `+x+`; x[0, 3]`, nil, "index_out_of_bounds: (index access) 3 out of range [0, 3]")
		expectError(t, `x := `+x+`; x[0, [[1]]]`, nil, "invalid_index_type")
	}

	// read and rename: a key list unpacks like any array
	expectRun(t, `c, p := import("math")["cbrt", "pi"]; out = [c(27), p > 3]`, nil, ARR{3.0, true})
	expectRun(t, `c, p := import("math").(cbrt, pi); out = [c(27), p > 3]`, nil, ARR{3.0, true})
	expectRun(t, `d := dict({x: 1}); a, ?b := d["x", ?"y"]; out = [a, b]`, nil, ARR{1, core.Undefined})
	expectRun(t, `a, ...rest := [1, 2, 3][2, 1, 0]; out = [a, rest]`, nil, ARR{3, ARR{2, 1}})
	expectError(t, `k := 2; a, b := [1, 2, 3][0, 1, k]`, nil, "unpack_count")

	// the result is a new, mutable array; the receiver is untouched
	expectRun(t, `a := freeze([1, 2]); x := a[0, 1]; x[0] = 9; out = [x, a, is_immutable(x)]`, nil, ARR{ARR{9, 2}, ARR{1, 2}, false})
	// a list read in place is never changed: the same list again reads the same keys
	expectRun(t, `a := [10, 20]; k := [1, 0]; x := a[k]; y := a[k, k]; out = [x, y, k]`, nil, ARR{ARR{20, 10}, ARR{20, 10, 20, 10}, ARR{1, 0}})

	// mixed softness beyond 32 items: the mask lives in the static pool
	var keys40 []string
	for i := range 40 {
		if i == 33 || i == 39 {
			keys40 = append(keys40, "?9")
		} else {
			keys40 = append(keys40, "0")
		}
	}
	expectRun(t, `a := [1]; x := a[`+strings.Join(keys40, ", ")+`]; out = [x.len(), x[32], x[33], x[39]]`, nil, ARR{40, 1, core.Undefined, core.Undefined})
	keys40[34] = "9"
	expectError(t, `a := [1]; x := a[`+strings.Join(keys40, ", ")+`]`, nil, "index_out_of_bounds: (index access) 9 out of range [0, 1]")
	// more than one hook run: lists longer than one run of keys, a strict miss deep in a long list
	expectRun(t, `a := (0..5000).array(); x := a[0..5000]; out = [x.len(), x[4999], a[?4990..5010].count(undefined)]`, nil, ARR{5000, 4999, 10})
	expectError(t, `a := (0..5000).array(); a[0..5001]`, nil, "index_out_of_bounds: (index access) 5000 out of range [0, 5000]")
	expectError(t, `a := (0..3000).array(); k := a.copy(); k[2500] = [1]; a[k]`, nil, "invalid_index_type: (index access) expected int, got array: a list of keys cannot hold a list")

	// a key list and a name form are also write targets (the multi-write, TestMultiWrite); a list key in a plain
	// write is the multi-write of its keys, while a conditional or a compound write takes one key and raises the
	// write's own key error — after the value is evaluated, as the write does
	expectRun(t, `a := [1, 2]; a[0, 1] = [3, 4]; out = a`, nil, ARR{3, 4})
	expectRun(t, `r := {}; r.(x, y) = [1, 2]; out = r`, nil, MAP{"x": 1, "y": 2})
	expectError(t, `a := [1, 2]; a[[0]] = 3`, nil, "invalid_unpack_type: (multi-write) cannot unpack int")
	expectError(t, `d := dict(); d[[1]] ?= 3`, nil, "invalid_index_type: (key assign) expected string, got array")
	expectError(t, `a := [1]; a[[0]] ?= 3`, nil, "invalid_index_type: (index assign) expected int, got array")
	expectError(t, `a := [1]; a[0..1] ?= 3`, nil, "invalid_index_type: (index assign) expected int, got range")
	expectError(t, `a := [1]; a[[0]] += [3]`, nil, "invalid_index_type: (index assign) expected int, got array")
	expectError(t, `a := [1]; a[0..1] += [3]`, nil, "invalid_index_type: (index assign) expected int, got range")
	expectRun(t, `n := 0; f := func() { n += 1; return 5 }; a := [1]; try := func(g) { defer func() { recover() }(); g() }; try(func() { a[[0]] ?= f() }); out = n`, nil, 1)
	expectError(t, `m := import("math"); m["pi"] = 3`, nil, "not_assignable")

	// a statement starting with '...' is its own, never the tail of the line before
	expectRun(t, "v := [1, 2, 3]\n...rest := v\nout = rest", nil, ARR{1, 2, 3})
	expectRun(t, "x := 1\nv := [1, 2]\n...r := v\nout = [x, r]", nil, ARR{1, ARR{1, 2}})
	expectRun(t, "f := func() { return 2 }\nf()\n...r := [1, 2, 3]\nout = r", nil, ARR{1, 2, 3})
	expectRun(t, "r := {x: 1, y: 2}\nout = r\n  .(y, x)\n  .len()", nil, 2)
	expectRun(t, "r := {x: 1, y: 2}\nout = r\n  .(y)", nil, ARR{2})

	// the name form takes names only; the bracket spelling is no syntax
	for src, msg := range map[string]string{
		`r := {}; r.()`:       "the name form x.(a, b) names one name or more",
		`r := {}; r.(1)`:      "the name form x.(a, ?b) takes selector names only",
		`r := {}; r.("x")`:    "the name form x.(a, ?b) takes selector names only",
		`r := {}; r.?(x)`:     "'?' marks one name of the name form: write x.(?a), not x.?(a)",
		`r := {}; r.[x]`:      "'.' takes a selector name or the name form in parentheses x.(a, b); a key list is written without '.': x[k1, k2]",
		`r := {}; r.[x, y]`:   "'.' takes a selector name or the name form in parentheses x.(a, b)",
		"r := {}; r.(x\n, y)": "expected ')', found ','",
	} {
		_, err := kavun.NewScript([]byte(src)).Compile()
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), "Parse Error: "+msg), "%q: %s", src, err.Error())
	}
}

// x@(k1, ?k2, list) answers the receiver narrowed to those parts, in its own type (a range: an array; a module: a
// record): the items of the key list of x[…], parts in key order, duplicates kept, a soft miss left out — also for
// one key. A record's fields and a module's members are named by string keys, r@("a", ?"b").
func TestSubsetAccess(t *testing.T) {
	probe := `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = "!" + e.kind() } }(); r := f(); result = type_name(r) + " " + format(r) }
a := [10, 20, 30, 40]
s := "héllo"
b := b"abc"
u := u"abc"
g := 10..20
d := dict({x: 1, y: 2, "1": 7})
r := {x: 1, y: 2}
m := import("math")
`
	cases := []struct {
		src  string
		want string // type_name and format() of the result, or "!kind" of the raise
	}{
		// array: one key is a container of one; order, duplicates, lists (array, range, empty, single), mixed
		{`a@(0, 2)`, `array [10, 30]`}, {`a@(2)`, `array [30]`}, {`a@(-1, 0, -1)`, `array [40, 10, 40]`},
		{`a@([1, 3])`, `array [20, 40]`}, {`a@(1..3)`, `array [20, 30]`}, {`a@(3..1)`, `array [40, 30]`}, {`a@([])`, `array []`},
		{`a@([2])`, `array [30]`}, {`a@(0, 1..3, [3], [])`, `array [10, 20, 30, 40]`}, {`a@(1.0, "2")`, `array [20, 30]`},
		{`a@(0,)`, `array [10]`}, {`a@(0, 1,)`, `array [10, 20]`}, {`a@((1), (2))`, `array [20, 30]`}, {`a @ (1)`, `array [20]`},
		// softness: a soft miss is absent; a strict miss raises the single read's miss, the first in key order
		{`a@(0, ?9)`, `array [10]`}, {`a@(?9, ?-9)`, `array []`}, {`a@(?[0, 9])`, `array [10]`}, {`a@(?2..6)`, `array [30, 40]`},
		{`a@(0, 9)`, `!index_out_of_bounds`}, {`a@(9, "x")`, `!index_out_of_bounds`}, {`a@("x", 9)`, `!invalid_index_type`},
		{`a@(?"x")`, `!invalid_index_type`}, {`a@(0, 1.5)`, `!invalid_value`}, {`a@([0, [1]])`, `!invalid_index_type`},
		{`a@(?[[1]])`, `!invalid_index_type`}, {`a@(0..9)`, `!index_out_of_bounds`}, {`a@([true])`, `!invalid_index_type`},
		// string, runes, bytes: the same type; range: an array of its ints
		{`s@(0, 4)`, `string ho`}, {`s@(4, 0, 0)`, `string ohh`}, {`s@(1)`, `string é`}, {`s@(1..3)`, `string él`},
		{`s@(0..2) == s[0:2]`, `bool true`}, {`s@([])`, `string `}, {`s@(?9, 0)`, `string h`}, {`s@(0, 9)`, `!index_out_of_bounds`},
		{`s@("0")`, `string h`}, {`s@("ab")`, `!invalid_index_type`}, {`"a\xffb"@(1, 0).bytes().array()`, `array [byte(255), byte(97)]`},
		{`"\xe2\x82"@(0) == "\xe2"`, `bool true`}, {`("\xe2\x82"@(0, 1) + "\xa9").len()`, `int 1`},
		{`u@(2, 0)`, `runes ca`}, {`u@(?5, 1)`, `runes b`}, {`u@(0, 5)`, `!index_out_of_bounds`}, {`u@([])`, `runes `},
		{`b@(2, 0)`, `bytes ca`}, {`b@(1..3)`, `bytes bc`}, {`b@(?3).len()`, `int 0`},
		{`b@(3, 0)`, `!index_out_of_bounds`}, {`s@(1,)`, `string é`},
		{`g@(0, -1)`, `array [10, 19]`}, {`g@(2..4)`, `array [12, 13]`}, {`g@(?[0, 10])`, `array [10]`}, {`g@(0, 10)`, `!index_out_of_bounds`},
		// dict, record: the same type, a repeated key held once; an int key reads as its text
		{`d@("y", "x")`, `dict dict({"x": 1, "y": 2})`}, {`d@("x")`, `dict dict({"x": 1})`}, {`d@("x", "x")`, `dict dict({"x": 1})`},
		{`d@(1, "x")`, `dict dict({"1": 7, "x": 1})`}, {`d@(["x", "y"])`, `dict dict({"x": 1, "y": 2})`}, {`d@([])`, `dict dict({})`},
		{`d@(?"zz", "y")`, `dict dict({"y": 2})`}, {`d@(?["zz"])`, `dict dict({})`}, {`d@("x", "zz")`, `!key_not_found`},
		{`d@("x", {})`, `!invalid_index_type`}, {`d@(?0..2)`, `dict dict({"1": 7})`}, {`d@("x",)`, `dict dict({"x": 1})`},
		{`r@("y", "x")`, `record {"x": 1, "y": 2}`}, {`r@("x")`, `record {"x": 1}`}, {`r@("x", ?"zz")`, `record {"x": 1}`},
		{`r@("zz")`, `!key_not_found`}, {`r@(1)`, `!key_not_found`}, {`r@({})`, `!invalid_index_type`},
		// module: a record of the named members
		{`m@("pi").pi == m.pi`, `bool true`}, {`m@("cbrt", "pi").cbrt(27)`, `float 3`}, {`m@(?"zz")`, `record {}`},
		{`m@("zz")`, `!invalid_selector`}, {`m@(1)`, `!invalid_index_type`},
		// undefined: a strict key raises; every key soft answers undefined
		{`undefined@(0)`, `!key_not_found`}, {`undefined@(?0, 1)`, `!key_not_found`}, {`undefined@(?0, ?1)`, `undefined undefined`},
		{`undefined@(?[1, 2])`, `undefined undefined`}, {`undefined@([])`, `undefined undefined`},
		// no parts: raises as x[k] does; with no key to read, the subset itself is refused
		{`(5)@(0)`, `!not_accessible`}, {`(5)@(?0)`, `!not_accessible`}, {`(5)@([])`, `!not_accessible`}, {`true@(0)`, `!not_accessible`},
		// names are string keys: a record's fields, a module's members; a member name is no part of any other value
		{`r@("x", "y",)`, `record {"x": 1, "y": 2}`}, {`m@("cbrt", "pi").cbrt(8)`, `float 2`}, {`m@(?"zz", "pi").pi == m.pi`, `bool true`},
		{`undefined@(?"x")`, `undefined undefined`}, {`undefined@("x")`, `!key_not_found`},
		{`a@("len")`, `!invalid_index_type`}, {`d@("keys")`, `!key_not_found`}, {`s@("upper")`, `!invalid_index_type`},
		{`g@("len")`, `!invalid_index_type`}, {`b@("len")`, `!invalid_index_type`}, {`(5)@("x")`, `!not_accessible`},
		// chains continue after either form; the receiver may be any expression
		{`s@(0, 4).len()`, `int 2`}, {`a@(0, 1)[1]`, `int 20`}, {`r@("x", "y").y`, `int 2`}, {`[1, 2, 3]@(2)`, `array [3]`},
		{`[a@(1)].len()`, `int 1`}, {`[m@("cbrt")][0].cbrt(8)`, `float 2`}, {`a.(len)@(0)[0]()`, `int 4`},
		{`func() { return a }()@(0)`, `array [10]`}, {`r.x@(?0)`, `!not_accessible`}, {`{p: a}.p@(0, 1)`, `array [10, 20]`},
		{`a@(0, 1)@(1)`, `array [20]`}, {`a[1, 2]@(0)`, `array [20]`},
		// placeholders: each '_' of the key list is a parameter, in slot order
		{`func() { f := _@(_); return f(a, 2) }()`, `array [30]`}, {`[0, 3].map(a@(_, 0))`, `array [[10, 10], [40, 10]]`},
		{`func() { f := _@(_, 0); return f(s, 4) }()`, `string oh`}, {`[r].map(_@("y"))`, `array [{"y": 2}]`},
		{`func() { f := _@(?_); return f(a, [0, 9]) }()`, `array [10]`},
		// f-strings, with and without a format spec
		{`f"{s@(0, 1)}"`, `string hé`}, {`f"{a@(1, 2):>10}|"`, `string   [20, 30]|`},
		{`f"{d@(` + "`x`" + `, ?` + "`q`" + `)}"`, `string dict({"x": 1})`}, {`f"{r@(` + "`x`" + `, ?` + "`b`" + `)}"`, `string {"x": 1}`},
		{`f"{s@(0, 4):>5}|"`, `string    ho|`}, {`f"{a@(1,)}"`, `string [20]`},
		// constants fold like any pure read; a raising fold still raises at run time
		{`"hello"@(4, 0) + "!"`, `string oh!`}, {`len("hello"@(0, 1, 2))`, `int 3`}, {`"hello"@(9)`, `!index_out_of_bounds`},
		// the result length is guarded before anything is allocated
		{`a@(?0..1000000000000)`, `!invalid_value`}, {`s@(0..1000000000000)`, `!invalid_value`},
		{`undefined@((0..1 << 62), (0..1 << 62))`, `!invalid_value`},
	}
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		for _, tc := range cases {
			t.Run(tc.src, func(t *testing.T) {
				expectRun(t, probe+`out = try(func(){ return `+tc.src+` })`, Opts().Skip2ndPass().Optimize(level), tc.want)
			})
		}
	}

	// the result is new, independent and mutable — also from a frozen receiver; its parts are shared shallowly
	expectRun(t, `a := [1, 2]; x := a@(0, 1); x[0] = 9; out = [x, a]`, nil, ARR{ARR{9, 2}, ARR{1, 2}})
	expectRun(t, `a := freeze([1, 2]); x := a@(1); x[0] = 9; out = [x, a, is_immutable(x)]`, nil, ARR{ARR{9}, ARR{1, 2}, false})
	expectRun(t, `b := freeze(bytes("ab")); x := b@(0); x[0] = 'z'; out = [x.string(), b.string(), is_immutable(x)]`, nil, ARR{"z", "ab", false})
	expectRun(t, `b := b"ab"@(1, 0); b[0] = 'z'; out = b.string()`, Opts().Optimize(compiler.O3()), "za")
	expectRun(t, `u := u"ab"@(1, 0); u[0] = 'z'; out = u.string()`, Opts().Optimize(compiler.O3()), "za")
	expectRun(t, `d := freeze(dict({k: 1})); x := d@("k"); x["n"] = 2; out = [x.len(), d.len(), is_immutable(x)]`, nil, ARR{2, 1, false})
	expectRun(t, `r := freeze({k: 1}); x := r@("k"); x.n = 2; out = [x.n, is_immutable(x)]`, nil, ARR{2, false})
	expectRun(t, `inner := [1]; a := [inner]; x := a@(0); x[0][0] = 9; out = inner`, nil, ARR{9})
	expectRun(t, `r := {a: 1}; x := r@("a"); x.a = 2; out = r.a`, nil, 1)
	// keys are all evaluated, left to right, before any read
	expectRun(t, `n := 0; f := func() { n += 1; return 0 }; a := [1]; try := func(g) { defer func() { recover() }(); g() }; try(func() { a@(9, f()) }); out = n`, nil, 1)

	// mixed softness beyond 32 items: the mask lives in the static pool
	var keys40 []string
	for i := range 40 {
		if i == 33 || i == 39 {
			keys40 = append(keys40, "?9")
		} else {
			keys40 = append(keys40, "0")
		}
	}
	expectRun(t, `a := [1]; x := a@(`+strings.Join(keys40, ", ")+`); out = x.len()`, nil, 38)
	keys40[34] = "9"
	expectError(t, `a := [1]; a@(`+strings.Join(keys40, ", ")+`)`, nil, "index_out_of_bounds: (index access) 9 out of range [0, 1]")
	var names40 []string
	for i := range 40 {
		if i == 35 {
			names40 = append(names40, `?"zz"`)
		} else {
			names40 = append(names40, `"x"`)
		}
	}
	expectRun(t, `r := {x: 1}; out = r@(`+strings.Join(names40, ", ")+`)`, nil, MAP{"x": 1})

	// a subset is read, never written: every assignment form is a compile error
	for _, src := range []string{`a@(0) = 1`, `a@(0, 1) += 1`, `a@(0) ?= 1`, `a@(0)++`, `a@(0)--`, `r@("x") = 1`, `r@("x") ?= 1`, `a@(0,) = [1]`} {
		expectError(t, `a := [1, 2]; r := {x: 1}; `+src, nil, "Compile Error: cannot assign to the subset access")
	}
	expectError(t, `a := [1, 2]; a@(0), b := [1, 2]`, nil, "Compile Error")
	// '@' is only the postfix subset access, and its keys are always in parentheses: no bare operand, no brackets,
	// no name form
	for src, msg := range map[string]string{
		`a := [1]; a@()`:          "the subset access x@(k1, k2) takes one key or more",
		`a := [1]; a@(0:1)`:       "a subset access takes keys and lists of keys, not a slice",
		`a := [1]; a@(1:2)`:       "a subset access takes keys and lists of keys, not a slice",
		`a := [1]; a@x`:           "the subset access takes its keys in parentheses: write x@(k), x@(k1, ?k2) or x@(list)",
		`a := [1]; l := [0]; a@l`: "the subset access takes its keys in parentheses",
		`a := [1]; a@10`:          "the subset access takes its keys in parentheses",
		`a := [1]; a@[1, 2]`:      "the subset access takes its keys in parentheses",
		`a := [1]; a@[0]`:         "the subset access takes its keys in parentheses",
		`r := {}; r@.(x, y)`:      "the subset access takes its keys in parentheses",
		`r := {}; r@.[x]`:         "the subset access takes its keys in parentheses",
		`r := {}; r@.[]`:          "the subset access takes its keys in parentheses",
		`a := [1]; @(0)`:          "'@' is the subset access, written after a value",
		"a := [1]\nb := a\n@(0)":  "'@' is the subset access, written after a value", // a line never continues with '@('
		`x := @a`:                 "'@' is the subset access, written after a value",
	} {
		_, err := kavun.NewScript([]byte(src)).Compile()
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), "Parse Error: "+msg), "%q: %s", src, err.Error())
	}
	// the receiver needs the Gather hook: x[k] reads the parts, x@(k) rebuilds them
	expectError(t, `x := 1.5; x@([])`, nil, "not_accessible: type float does not support the subset access x@(k1, k2)")
	expectError(t, `x := 1.5; x@(0)`, nil, "not_accessible: type float does not support indexing")
	// the length guard names the form: the syntax, or the member
	expectError(t, `x := "s"; x[0..1000000000000]`, nil, "invalid_value: (key list) result would be 1000000000000 elements")
	expectError(t, `x := "s"; x.get(0..1000000000000)`, nil, "invalid_value: (get) result would be 1000000000000 elements")
	expectError(t, `x := "s"; x.pick(0..1000000000000, 'x')`, nil, "invalid_value: (pick) result would be 1000000000000 elements")
	expectError(t, `x := "s"; x.pick(0..1000000000000)`, nil, "invalid_value: (pick) result would be 1000000000000 elements")
	// a default the receiver cannot hold names the parameter, on every text receiver
	expectError(t, `x := "s"; x.pick([0, 9], 1)`, nil, "invalid_argument_type: (pick) argument default expects type one symbol")
	expectError(t, `x := u"s"; x.pick([0, 9], 1.5)`, nil, "invalid_argument_type: (pick) argument default expects type one symbol")
	expectError(t, `x := b"s"; x.pick([0, 9], "?")`, nil, "invalid_argument_type: (pick) argument default expects type one element (a byte, an int in [0, 255], or a rune of one octet), got string")
	// a subset of soft keys keeps only what it found (a long all-soft list over a short receiver)
	expectRun(t, `out = [1, 2]@(?0..10000000)`, nil, ARR{1, 2})
	expectRun(t, `out = "ab"@(?-1000000..1000000, 0)`, nil, "ababa")
	expectRun(t, `out = dict({a: 1})@(?["zz", "a", "zz"])`, nil, MAP{"a": 1})
}

// The members get and pick are the twins of x[…] and x@(…): the same results and raises wherever both accept, plus a
// default (get answers it at a miss, pick fills a miss with it).
func TestGetPick(t *testing.T) {
	probe := `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = "!" + e.kind() } }(); r := f(); result = type_name(r) + " " + format(r) }
a := [10, 20, 30]
s := "héllo"
b := bytes("abc")
u := u"abc"
g := 10..20
d := dict({x: 1, y: 2})
`
	cases := []struct{ src, want string }{
		// get: one key, a list of keys; with and without a default; hit and miss
		{`a.get(1)`, `int 20`}, {`a.get(-1)`, `int 30`}, {`a.get(9)`, `!index_out_of_bounds`}, {`a.get(9, 0)`, `int 0`},
		{`a.get(9, [])`, `array []`}, {`a.get([0, 2])`, `array [10, 30]`}, {`a.get([0, 9])`, `!index_out_of_bounds`},
		{`a.get([0, 9], -1)`, `array [10, -1]`}, {`a.get(0..2)`, `array [10, 20]`}, {`a.get([])`, `array []`},
		{`a.get("x")`, `!invalid_index_type`}, {`a.get("x", 0)`, `!invalid_index_type`}, {`a.get([[0]], 0)`, `!invalid_index_type`},
		{`a.get(1.5, 0)`, `!invalid_value`}, {`a.get(undefined, 0)`, `!invalid_index_type`},
		{`s.get(1)`, `rune é`}, {`s.get(9, '?')`, `rune ?`}, {`s.get([0, 9], '?')`, `array ['h', '?']`}, {`s.get(9)`, `!index_out_of_bounds`},
		{`u.get(2)`, `rune c`}, {`u.get(3, 0)`, `int 0`}, {`u.get(3)`, `!index_out_of_bounds`},
		{`b.get(0)`, `byte 97`}, {`b.get([0, 5], 0)`, `array [byte(97), 0]`}, {`b.get(5)`, `!index_out_of_bounds`},
		{`g.get(1)`, `int 11`}, {`g.get(99, -1)`, `int -1`}, {`g.get(1..3)`, `array [11, 12]`}, {`g.get(99)`, `!index_out_of_bounds`},
		{`d.get("x")`, `int 1`}, {`d.get("zz", 0)`, `int 0`}, {`d.get(["y", "zz"], 0)`, `array [2, 0]`}, {`d.get("zz")`, `!key_not_found`},
		{`d.get({})`, `!invalid_index_type`}, {`d.get("zz", undefined)`, `undefined undefined`},
		// pick: the receiver's type (a range: an array); a non-list key is one key; the default fills a miss
		{`a.pick([2, 0, 0])`, `array [30, 10, 10]`}, {`a.pick(1)`, `array [20]`}, {`a.pick(0..2)`, `array [10, 20]`}, {`a.pick([])`, `array []`},
		{`a.pick([0, 9])`, `!index_out_of_bounds`}, {`a.pick([0, 9], 0)`, `array [10, 0]`}, {`a.pick(9, "x")`, `array ["x"]`},
		{`a.pick([[0]])`, `!invalid_index_type`}, {`a.pick("x", 0)`, `!invalid_index_type`},
		{`s.pick([4, 0])`, `string oh`}, {`s.pick(1)`, `string é`}, {`s.pick([0, 9], '?')`, `string h?`},
		{`s.pick([9, 0, 9], ".")`, `string .h.`}, {`s.pick([0, 9], u"!")`, `string h!`}, {`s.pick([0, 9])`, `!index_out_of_bounds`},
		{`s.pick([0, 9], "..")`, `!invalid_value`}, {`s.pick([0, 9], "")`, `!invalid_value`}, {`s.pick([0, 9], u"ab")`, `!invalid_value`},
		{`s.pick([0], "..")`, `!invalid_value`}, {`s.pick([0, 9], "é")`, `string hé`}, {`u.pick([0, 9], "é")`, `runes aé`},
		{`u.pick([0, 9], "ab")`, `!invalid_value`}, {`u.pick([0, 9], u"")`, `!invalid_value`},
		{`s.pick([0, 9], 1)`, `!invalid_argument_type`}, {`s.pick([0, 9], b'a')`, `!invalid_argument_type`}, {`s.pick([0], 1)`, `!invalid_argument_type`},
		{`u.pick([2, 0])`, `runes ca`}, {`u.pick([0, 9], '?')`, `runes a?`}, {`u.pick([0, 9], 1.5)`, `!invalid_argument_type`},
		{`b.pick([2, 0])`, `bytes ca`}, {`b.pick([0, 9], 0).array()`, `array [byte(97), byte(0)]`}, {`b.pick([0, 9], b'z')`, `bytes az`},
		{`b.pick([0, 9], 'z')`, `bytes az`}, {`b.pick([0, 9], 256)`, `!invalid_value`}, {`b.pick([0, 9], -1)`, `!invalid_value`},
		{`b.pick([0, 9], 'é')`, `!invalid_value`}, {`b.pick([0, 9], "z")`, `!invalid_argument_type`}, {`b.pick([0, 9])`, `!index_out_of_bounds`},
		{`b.pick([0, 9], 1.5)`, `!invalid_argument_type`},
		{`g.pick([2, 0])`, `array [12, 10]`}, {`g.pick([0, 99], 0)`, `array [10, 0]`}, {`g.pick(99)`, `!index_out_of_bounds`},
		{`d.pick(["y", "x"])`, `dict dict({"x": 1, "y": 2})`}, {`d.pick("x")`, `dict dict({"x": 1})`},
		{`d.pick(["x", "zz"], 0)`, `dict dict({"x": 1, "zz": 0})`}, {`d.pick(["x", "zz"])`, `!key_not_found`},
		// the result is new and mutable
		{`func() { x := freeze(a).pick([0]); x[0] = 5; return [x, a] }()`, `array [[5], [10, 20, 30]]`},
		// the counts
		{`a.get()`, `!wrong_num_arguments`}, {`a.get(0, 1, 2)`, `!wrong_num_arguments`}, {`s.pick([0], '?', 1)`, `!wrong_num_arguments`},
		{`b.pick()`, `!wrong_num_arguments`},
		// not on record, module or undefined
		{`{x: 1}.get("x")`, `!invalid_method`}, {`import("math").pick(["pi"])`, `!invalid_method`}, {`undefined.get(0)`, `!invalid_method`},
		// huge defaults are guarded before the allocation
		{`"a".pick(0..1000000000000, 'x')`, `!invalid_value`}, {`"a".pick(0..100000, "x" * 100000)`, `!invalid_value`},
	}
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		for _, tc := range cases {
			t.Run(tc.src, func(t *testing.T) {
				expectRun(t, probe+`out = try(func(){ return `+tc.src+` })`, Opts().Skip2ndPass().Optimize(level), tc.want)
			})
		}
	}
}

// The member twins agree with the syntax they mirror, message for message: x[k] ≡ x.get(k), x[ks] ≡ x.get(ks),
// x@(ks) ≡ x.pick(ks) on every receiver that has the members.
func TestIndexMemberParity(t *testing.T) {
	probe := `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = "!" + e.kind() + ": " + string(e.value()) } }(); r := f(); result = type_name(r) + " " + format(r) }
`
	receivers := []string{`[10, 20, 30]`, `"héllo"`, `u"abc"`, `bytes("abc")`, `(10..20)`, `dict({x: 1, y: 2, "1": 3})`}
	keys := []string{`0`, `-1`, `9`, `-9`, `"x"`, `"zz"`, `1.0`, `1.5`, `"1"`, `true`, `undefined`, `{}`,
		`[0, 2]`, `[2, 0, 0]`, `[0, 9]`, `["x", "y"]`, `["x", "zz"]`, `[]`, `[[0]]`, `0..2`, `(2..0)`, `0..99`}
	for _, x := range receivers {
		for _, k := range keys {
			pairs := [][2]string{{`v[k]`, `v.get(k)`}, {`v@(k)`, `v.pick(k)`}}
			for _, p := range pairs {
				var outs [2]core.Value
				for i, form := range p {
					src := probe + `v := ` + x + `; k := ` + k + `; out = try(func() { return ` + form + ` })`
					res, trace, err := traceCompileRun(parse(t, src), map[string]core.Value{testOut: core.Undefined}, nil, nil, nil)
					require.NoError(t, err, "\n"+strings.Join(trace, "\n"))
					outs[i] = res[testOut]
				}
				a, _ := outs[0].AsString()
				b, _ := outs[1].AsString()
				require.True(t, a == b, "%s with k := %s: %s ≠ %s\n\t%s\n\t%s", x, k, p[0], p[1], a, b)
			}
		}
	}
}

// x[k1, …, kn] = v and x.(a, b) = v unpack a positional v into the parts: the key list of the read (lists spliced),
// an exact count, every check before the first write, no broadcast. The oracle: the same writes made one by one,
// x[k] = v[i] — the multi-write answers what they answer, and when one of them raises, the multi-write raises its
// kind and leaves the receiver as it was.
// cut answers k+1 pieces (what remains last), cut_exact k pieces covering the receiver; widths are int parameters or
// lists of them, a negative width or one past what remains raises, nothing is clamped.
func TestCut(t *testing.T) {
	expectRun(t, `out = "20261201".cut(4, 2)`, nil, ARR{"2026", "12", "01"})
	expectRun(t, `y, m, d := "20261201".cut_exact(4, 2, 2); out = [y, m, d]`, nil, ARR{"2026", "12", "01"})
	expectRun(t, `layout := [4, 2]; out = "20261201".cut(layout)`, nil, ARR{"2026", "12", "01"})
	expectRun(t, `out = "20261201".cut(4, [2, 2])`, nil, ARR{"2026", "12", "01", ""})
	expectRun(t, `out = "20261201".cut_exact(4, 1..3, 1)`, nil, ARR{"2026", "1", "20", "1"})
	expectRun(t, `out = "abc".cut()`, nil, ARR{"abc"})
	expectRun(t, `out = "".cut_exact()`, nil, ARR{})
	expectRun(t, `out = "héllo".cut(2, 0)`, nil, ARR{"hé", "", "llo"})
	expectRun(t, `out = b"aÿbc".string().cut(1, 1).map(func(p) { return p.len() })`, nil, ARR{1, 1, 2})
	expectRun(t, `magic, ver, flags, payload := b"KVNdata".cut(3, 1, 1); out = [type_name(ver), ver.len(), ver[0].int(), payload.string()]`,
		nil, ARR{"bytes", 1, 2, "data"})
	expectRun(t, `out = u"abc".cut(1).map(type_name)`, nil, ARR{"runes", "runes"})
	expectRun(t, `out = [1, 2, 3].cut(1, 0)`, nil, ARR{ARR{1}, ARR{}, ARR{2, 3}})
	expectRun(t, `out = [1, 2].cut_exact(1, 1)`, nil, ARR{ARR{1}, ARR{2}})
	expectRun(t, `out = [1, 2].cut(1.0, "1")`, nil, ARR{ARR{1}, ARR{2}, ARR{}}) // int parameters
	// each piece is the strict slice: a new, mutable value, its elements shared shallowly
	expectRun(t, `a := freeze([[1], 2]); c := a.cut(1); c[0].push_in_place(3); out = [is_immutable(c[0]), a.len(), c[0].len()]`, nil, ARR{false, 2, 2})
	expectRun(t, `a := [[1], 2]; c := a.cut(1); c[0][0][0] = 9; out = a[0]`, nil, ARR{9})
	expectRun(t, `b := bytes("ab"); c := b.cut(1); c[0][0] = 'z'; out = b.string()`, nil, "ab")

	expectError(t, `"abc".cut(2, 2)`, nil, "index_out_of_bounds: (cut) width 2 at position 2 out of range: 1 remain of length 3")
	expectError(t, `"2026120".cut_exact(4, 2, 2)`, nil, "index_out_of_bounds: (cut_exact) width 2 at position 6 out of range: 1 remain of length 7")
	expectError(t, `"20261201".cut_exact(4, 2)`, nil, "invalid_value: (cut_exact) the widths cover 6 of 8 positions: 2 left over")
	expectError(t, `"ab".cut_exact()`, nil, "invalid_value: (cut_exact) the widths cover 0 of 2 positions: 2 left over")
	expectError(t, `[1].cut(-1)`, nil, "invalid_value: (cut) width -1 at position 0 is negative")
	expectError(t, `[1].cut([0, [1]])`, nil, "invalid_argument_type: (cut) argument first[1] expects type int, got array: a list of widths cannot hold a list")
	expectError(t, `[1].cut(0, 1.5)`, nil, "invalid_value: (cut) argument second must be a whole number, got 1.5")
	expectError(t, `bytes("ab").cut("x")`, nil, "invalid_argument_type")
	// a huge range of widths runs past the end long before anything proportional to it is read
	expectError(t, `"abc".cut(0..1000000000000)`, nil, "index_out_of_bounds: (cut) width 3 at position 3 out of range: 0 remain of length 3")
	expectError(t, `u"abc".cut_exact(1..1000000000000)`, nil, "index_out_of_bounds: (cut_exact) width 3 at position 3 out of range: 0 remain of length 3")
}

func TestMultiWrite(t *testing.T) {
	receivers := []string{`[1, 2, 3]`, `bytes("abc")`, `runes("abc")`, `dict({a: 1, b: 2})`, `{a: 1, b: 2}`, `"abc"`,
		`0..3`, `freeze([1, 2, 3])`, `freeze(dict({a: 1}))`, `freeze({a: 1})`, `freeze(bytes("abc"))`}
	// the items as written, and as the oracle's flat key list
	keys := [][2]string{
		{`0, 1`, `[0, 1]`}, {`k0, k1`, `[0, 1]`}, {`[0, 1]`, `[0, 1]`}, {`0..2`, `[0, 1]`}, {`(2..0)`, `[2, 1]`},
		{`0, [2]`, `[0, 2]`}, {`1, 1`, `[1, 1]`}, {`-1, 0`, `[-1, 0]`}, {`[]`, `[]`}, {`[0]`, `[0]`},
		{`9, 0`, `[9, 0]`}, {`0, 9, 1`, `[0, 9, 1]`}, {`0, 1, 9`, `[0, 1, 9]`}, {`0, "x"`, `[0, "x"]`}, {`1.5, 0`, `[1.5, 0]`},
		{`"a", "b"`, `["a", "b"]`}, {`"a", "zz"`, `["a", "zz"]`}, {`["zz", "a"]`, `["zz", "a"]`}, {`"a", 1`, `["a", 1]`},
		{`"a", "a"`, `["a", "a"]`}, {`"a", [1, 2]`, `["a", 1, 2]`}, {`"a", {}`, `["a", {}]`},
		// a trailing comma: one key is a key list of one; a list item still splices
		{`0,`, `[0]`}, {`k1,`, `[1]`}, {`9,`, `[9]`}, {`"a",`, `["a"]`}, {`[0, 1],`, `[0, 1]`}, {`0, 1,`, `[0, 1]`},
	}
	values := []string{`[9, 8]`, `[9, 8, 7]`, `[9]`, `[]`, `"xy"`, `"é!"`, `bytes("xy")`, `runes("xy")`, `7..9`,
		`[256, 1]`, `[1.5, 2]`, `5`, `undefined`, `{a: 7, b: 8}`, `dict({a: 7})`, `import("math")`}

	var sb strings.Builder
	sb.WriteString(`
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = "!" + e.kind() } }(); f(); result = "ok" }
seq := func(mk, ks, v) {
	x := mk()
	before := format(x)
	if !(type_name(v) in ["array", "string", "bytes", "runes", "range"]) { return "!invalid_unpack_type " + before }
	if v.len() != ks.len() { return "!unpack_count " + before }
	if ks.len() == 0 && is_immutable(x) { return "!not_assignable " + before } // no write, but the receiver is checked
	for i, k in ks {
		e := try(func() { x[k] = v[i] })
		if e != "ok" { return e + " " + before }
	}
	return "ok " + format(x)
}
k0 := 0; k1 := 1
bad := []
cells := 0
`)
	// the receivers and the values are data; each key list is written out as the literal items it is
	sb.WriteString("receivers := [")
	for _, x := range receivers {
		fmt.Fprintf(&sb, "func() { return %s }, ", x)
	}
	sb.WriteString("]\nvalues := [")
	for _, v := range values {
		fmt.Fprintf(&sb, "func() { return %s }, ", v)
	}
	sb.WriteString("]\n")
	for _, k := range keys {
		fmt.Fprintf(&sb, "for mk in receivers { for mv in values { x := mk(); v := mv(); r := try(func() { x[%s] = v }); want := seq(mk, %s, v); got := r + \" \" + format(x); cells += 1; if got != want { bad.push_in_place(format(mk()) + %q + format(v) + \": \" + got + \" ≠ \" + want) } } }\n",
			k[0], k[1], " ["+k[0]+"] = ")
	}
	sb.WriteString("out = [cells, bad]\n")
	want := ARR{int64(len(receivers) * len(keys) * len(values)), ARR{}}
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		expectRun(t, sb.String(), Opts().Skip2ndPass().Optimize(level), want)
	}

	// the cells pinned by kind
	probe := `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = "!" + e.kind() } }(); f(); result = "ok" }
`
	cases := []struct{ setup, stmt, want string }{
		// positions, by every positional value; a list in the slot; duplicates in order, the last value wins
		{`x := [1, 2, 3]`, `x[0, 2] = [10, 30]`, `ok [10, 2, 30]`},
		{`x := [1, 2, 3]`, `x[[2, 0]] = "ab"`, `ok ['b', 2, 'a']`},
		{`x := [1, 2, 3]`, `x[0..2] = 7..9`, `ok [7, 8, 3]`},
		{`x := [1, 2, 3]`, `x[0, 0] = [1, 2]`, `ok [2, 2, 3]`},
		{`x := [1, 2, 3]`, `x[1, 0] = x[0, 1]`, `ok [2, 1, 3]`},
		{`x := [1, 2]`, `x[1, 0] = x`, `ok [2, 1]`}, // the value is read before anything is written
		{`x := bytes("abc")`, `x[0, 1] = "zy"`, `ok zyc`},
		{`x := runes("abc")`, `x[2, 0] = bytes("xy")`, `ok ybx`},
		{`x := dict({a: 1})`, `x["a", "b"] = [5, 6]`, `ok dict({"a": 5, "b": 6})`},
		{`x := {a: 1}`, `x["b", "a"] = "xy"`, `ok {"a": 'y', "b": 'x'}`},
		{`x := {a: 1}`, `x.(b, a) = [2, 3]`, `ok {"a": 3, "b": 2}`},
		{`x := {}`, `x.(a, a) = [2, 3]`, `ok {"a": 3}`},
		// a trailing comma after one key: the multi-write with one key, on every receiver kind
		{`x := [1, 2]`, `x[0,] = [5]`, `ok [5, 2]`},
		{`x := [1, 2]`, `x[[1, 0],] = [7, 8]`, `ok [8, 7]`},
		{`x := bytes("ab")`, `x[1,] = "z"`, `ok az`},
		{`x := dict({})`, `x["a",] = [5]`, `ok dict({"a": 5})`},
		{`x := {}`, `x["a",] = "z"`, `ok {"a": 'z'}`},
		{`x := {}`, `x.(a,) = [1]`, `ok {"a": 1}`},
		{`x := [1, 2]`, `x[0,] = 5`, `!invalid_unpack_type [1, 2]`},
		{`x := [1, 2]`, `v := [5, 6]; x[0,] = v`, `!unpack_count [1, 2]`},
		{`x := [1, 2]`, `x[9,] = [5]`, `!index_out_of_bounds [1, 2]`},
		{`x := "abc"`, `x[0,] = "z"`, `!not_assignable abc`},
		{`x := import("math")`, `x["pi",] = [1]`, `!not_assignable import("math")`},
		{`x := undefined`, `x[0,] = [1]`, `!not_assignable undefined`},
		{`x := [1]`, `x[[]] = []`, `ok [1]`},
		// an empty key list writes nothing; a receiver that takes no write raises as a single write does
		{`x := "abc"`, `x[[]] = ""`, `!not_assignable abc`},
		{`x := dict({a: 1})`, `x[[]] = []`, `ok dict({"a": 1})`},
		{`x := {a: 1}`, `x[[]] = ""`, `ok {"a": 1}`},
		{`x := bytes("ab")`, `x[[]] = []`, `ok ab`},
		{`x := runes("ab")`, `k := []; x[k] = ""`, `ok ab`},
		{`x := freeze([1])`, `x[[]] = []`, `!not_assignable [1]`},
		{`x := freeze(bytes("ab"))`, `x[[]] = []`, `!not_assignable ab`},
		{`x := freeze(runes("ab"))`, `x[[]] = []`, `!not_assignable ab`},
		{`x := freeze(dict({a: 1}))`, `x[[]] = []`, `!not_assignable dict({"a": 1})`},
		{`x := freeze({a: 1})`, `x[[]] = []`, `!not_assignable {"a": 1}`},
		{`x := 0..3`, `x[[]] = []`, `!not_assignable range(0, 3)`},
		{`x := 0..3`, `k := 0..0; x[k] = []`, `!not_assignable range(0, 3)`},
		{`x := import("math")`, `x[[]] = []`, `!not_assignable import("math")`},
		{`x := undefined`, `x[[]] = []`, `!not_assignable undefined`},
		{`x := 5`, `x[[]] = []`, `!not_assignable 5`},
		{`x := [1]`, `x[[]] = [1]`, `!unpack_count [1]`}, // the count is checked before the receiver
		{`x := "abc"`, `x[[]] = 5`, `!invalid_unpack_type abc`},
		// the count is exact; no broadcast; a keyed value is not copied by name
		{`x := [1, 2, 3]`, `v := [1]; x[0, 1] = v`, `!unpack_count [1, 2, 3]`},
		{`x := [1, 2, 3]`, `v := [1, 2, 3]; x[0, 1] = v`, `!unpack_count [1, 2, 3]`},
		{`x := [1, 2, 3]`, `x[0, 1] = 5`, `!invalid_unpack_type [1, 2, 3]`},
		{`x := [1, 2, 3]`, `x[[0]] = 5`, `!invalid_unpack_type [1, 2, 3]`},
		{`x := dict({})`, `x["a", "b"] = {a: 1, b: 2}`, `!invalid_unpack_type dict({})`},
		{`x := dict({})`, `x["a", "b"] = dict({a: 1, b: 2})`, `!invalid_unpack_type dict({})`},
		{`x := {}`, `x.(a, b) = undefined`, `!invalid_unpack_type {}`},
		// all-or-nothing: a failing key or value first, in the middle or last leaves the receiver untouched
		{`x := [1, 2, 3]`, `x[9, 0, 1] = [7, 8, 9]`, `!index_out_of_bounds [1, 2, 3]`},
		{`x := [1, 2, 3]`, `x[0, 9, 1] = [7, 8, 9]`, `!index_out_of_bounds [1, 2, 3]`},
		{`x := [1, 2, 3]`, `x[0, 1, 9] = [7, 8, 9]`, `!index_out_of_bounds [1, 2, 3]`},
		{`x := [1, 2, 3]`, `x[0, "a", 1] = [7, 8, 9]`, `!invalid_index_type [1, 2, 3]`},
		{`x := [1, 2, 3]`, `x[0, 1.5] = [7, 8]`, `!invalid_value [1, 2, 3]`},
		{`x := [1, 2, 3]`, `x[0, [1, [2]]] = [7, 8, 9]`, `!invalid_index_type [1, 2, 3]`},
		{`x := bytes("abc")`, `x[0, 1] = [1, 256]`, `!invalid_index_type abc`},
		{`x := bytes("abc")`, `x[0, 1] = "aé"`, `!invalid_index_type abc`},
		{`x := runes("abc")`, `x[0, 1] = ['z', 1.5]`, `!invalid_index_type abc`},
		{`x := dict({a: 1})`, `x["b", 2, {}] = [7, 8, 9]`, `!invalid_index_type dict({"a": 1})`},
		{`x := {a: 1}`, `x["b", {}] = [7, 8]`, `!invalid_index_type {"a": 1}`},
		// the receiver: a frozen value, a string, a range, a module raise before anything is written
		{`x := freeze([1, 2])`, `x[0, 1] = [7, 8]`, `!not_assignable [1, 2]`},
		{`x := freeze(dict({a: 1}))`, `x["a", "b"] = [7, 8]`, `!not_assignable dict({"a": 1})`},
		{`x := freeze({a: 1})`, `x.(a, b) = [7, 8]`, `!not_assignable {"a": 1}`},
		{`x := "abc"`, `x[0, 1] = "xy"`, `!not_assignable abc`},
		{`x := 0..3`, `x[0, 1] = [7, 8]`, `!not_assignable range(0, 3)`},
		{`x := import("math")`, `x["pi", "e"] = [1, 2]`, `!not_assignable import("math")`},
		{`x := undefined`, `x[0, 1] = [7, 8]`, `!not_assignable undefined`},
		// the name form writes each name as x.a = v does: only a record takes it
		{`x := dict({})`, `x.(a, b) = [7, 8]`, `!invalid_selector dict({})`},
		{`x := [1, 2]`, `x.(a, b) = [7, 8]`, `!not_assignable [1, 2]`},
		{`x := import("math")`, `x.(pi, e) = [1, 2]`, `!not_assignable import("math")`},
		{`x := undefined`, `x.(a, b) = [7, 8]`, `!not_assignable undefined`},
		// a single slot whose key is a list at run time is a multi-write; a compound or conditional write takes one key
		{`x := [1, 2]`, `k := [1, 0]; x[k] = [7, 8]`, `ok [8, 7]`},
		{`x := [1, 2]`, `k := 0..2; x[k] = "ab"`, `ok ['a', 'b']`},
		{`x := [1, 2]`, `k := [1, 0]; x[k] += [7, 8]`, `!invalid_index_type [1, 2]`},
		{`x := [1, 2]`, `k := [1, 0]; x[k] ?= [7, 8]`, `!invalid_index_type [1, 2]`},
		{`x := dict({})`, `k := ["a"]; x[k] ?= [7]`, `!invalid_index_type dict({})`},
		// a huge range is refused by the count, before anything proportional to it is allocated
		{`x := [1]`, `x[0..1000000000000] = [1]`, `!unpack_count [1]`},
		{`x := [1]`, `x[0..1000000000000, 0..1000000000000] = "a"`, `!unpack_count [1]`},
		{`x := [1]`, `x[0..(1 << 62)] = 0..(1 << 62)`, `!invalid_value [1]`},
	}
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		for _, tc := range cases {
			t.Run(tc.stmt, func(t *testing.T) {
				expectRun(t, probe+tc.setup+"; r := try(func() { "+tc.stmt+" }); out = r + \" \" + format(x)", Opts().Skip2ndPass().Optimize(level), tc.want)
			})
		}
	}
	expectError(t, `x := [1]; v := [1, 2, 3]; x[0, 1] = v`, nil, "unpack_count: (multi-write) expected 2 values, got array of length 3")
	expectError(t, `x := [1]; v := [1, 2]; x[0] = v; x[[0]] = v`, nil, "unpack_count: (multi-write) expected 1 value, got array of length 2")
	expectError(t, `x := [1]; x[0, 1] = 5`, nil, "invalid_unpack_type: (multi-write) cannot unpack int into the parts: the value must have positions")
	expectError(t, `x := {}; x.(a, b) = {a: 1}`, nil, "invalid_unpack_type: (multi-write) cannot unpack record into the parts: the value is unpacked by position")
	expectError(t, `x := [1]; x[0, [[0]]] = [1, 2]`, nil, "invalid_index_type: (multi-write) expected a key, got array: a list of keys cannot hold a list")
	expectError(t, `x := [1]; x[0..(1 << 62)] = 0..(1 << 62)`, nil, "invalid_value: (multi-write) result would be 4611686018427387904 elements")
	expectError(t, `x := [1]; x[0,] = 5`, nil, "invalid_unpack_type: (multi-write) cannot unpack int into the parts: the value must have positions")
	expectRun(t, `x := [1]; x[0] = [5]; out = x`, nil, ARR{ARR{5}}) // without the comma: the single write
	// a one-key key list takes '=' only, as every key list
	for src, msg := range map[string]string{
		`x := [1]; x[0,] += [1]`: "cannot use '+=' with the key list x[0,]: a multi-write takes '=' only",
		`x := [1]; x[0,] ?= [1]`: "cannot use '?=' with the key list x[0,]",
		`x := [1]; x[0,]++`:      "cannot use '++' with the key list x[0,]",
		`x := [1]; x[?0,] = [1]`: "cannot assign to the soft slot x[?0,]",
	} {
		expectError(t, src, nil, "Compile Error: "+msg)
	}

	// evaluation order: as the single write x[k] = v — the value, then the receiver (once), then each item left to
	// right; then every check, then the writes
	order := `log := []; n := func(tag, x) { log.push_in_place(tag); return x }; h := {a: [0, 0], b: {}}; `
	expectRun(t, order+`h[n("r", "a")][n("k", 0)] = n("v", 1); out = log`, nil, ARR{"v", "r", "k"})
	expectRun(t, order+`h[n("r", "a")][n("k1", 0), n("k2", 1)] = n("v", [1, 2]); out = [log, h.a]`, nil, ARR{ARR{"v", "r", "k1", "k2"}, ARR{1, 2}})
	expectRun(t, order+`h[n("r", "b")].(x, y) = n("v", [1, 2]); out = [log, h.b]`, nil, ARR{ARR{"v", "r"}, MAP{"x": 1, "y": 2}})
	expectRun(t, probe+order+`e := try(func() { h[n("r", "a")][n("k1", 9), n("k2", 1)] = n("v", [1, 2]) }); out = [log, e, h.a]`, nil, ARR{ARR{"v", "r", "k1", "k2"}, "!index_out_of_bounds", ARR{0, 0}})
	// every level of the optimizer gives the same result
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
		opts := Opts().Optimize(level)
		expectRun(t, `k := 1; a := [0, 0]; b := a; b[0, k] = [1, 2]; out = a`, opts, ARR{1, 2})
		expectRun(t, `v := [1, 2]; a := [0, 0]; a[0, 1] = v; out = a`, opts, ARR{1, 2})
		expectRun(t, `r := {}; n := 2; r.(x, y) = [1, n]; out = r.y`, opts, 2)
		expectRun(t, `f := func() { a := [0, 0]; a[[1, 0]] = "xy"; return a }; out = f()`, opts, ARR{'y', 'x'})
		expectError(t, `x := [1]; k := 9; x[0, k] = [1, 2]`, opts, "index_out_of_bounds")
	}
}

// The compiler reports what literals prove — a count mismatch between literal shapes, an unknown name of a builtin
// module — in the wording of the run-time error it anticipates; everything else is a run-time raise. A program that
// would run is never refused, and every optimization level answers the same (the check reads the source as written).
func TestLiteralChecks(t *testing.T) {
	// the public compile path: an optimizing compile checks the source as written before it optimizes
	run := func(src string, oc *compiler.OptimizationConfig) (string, error) {
		s := kavun.NewScript([]byte(src))
		s.SetOptimizationConfig(oc)
		s.SetBindings("out")
		s.AddCustomModule("script_mod", []byte(`export {a: 1}`)) // a module that is not builtin
		c, err := s.Compile()
		if err != nil {
			return "", err
		}
		if err := c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)); err != nil {
			return "", err
		}
		out, _ := c.MustGet("out").AsString()
		return out, nil
	}
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O3()} {
		for src, msg := range map[string]string{
			// a destructuring against an array literal
			`a, b := [1, 2, 3]`:                "(unpack) expected 2 positions, got array of length 3",
			`a, b, c := [1, 2]`:                "(unpack) expected 3 positions, got array of length 2",
			`a, b := []`:                       "(unpack) expected 2 positions, got array of length 0",
			`a, ?b := [1, 2, 3]`:               "(unpack) expected 1 to 2 positions, got array of length 3",
			`a, ?b, c := [1]`:                  "(unpack) expected 3 positions, got array of length 1",
			`a, b, ...r := [1]`:                "(unpack) expected at least 2 positions, got array of length 1",
			`a, ?b, ?c := [1, 2, 3, 4]`:        "(unpack) expected 1 to 3 positions, got array of length 4",
			`a := 0; b := 0; a, b = [1, 2, 3]`: "(unpack) expected 2 positions, got array of length 3",
			`f := func() { a, b := [1] }`:      "(unpack) expected 2 positions, got array of length 1",
			`if false { a, b := [1] }`:         "(unpack) expected 2 positions, got array of length 1", // dead code too
			// against a key list or a name form whose keys literals prove (each answers an array, one per key)
			`d := {}; a, b := d["x", "y", "z"]`:   "(unpack) expected 2 positions, got array of length 3",
			`d := {}; a, b := d["x", ?"y", "z"]`:  "(unpack) expected 2 positions, got array of length 3",
			`d := {}; a, b, c := d.(x, y)`:        "(unpack) expected 3 positions, got array of length 2",
			`d := {}; a, b := d["x",]`:            "(unpack) expected 2 positions, got array of length 1",
			`d := {}; a, b := d.(x)`:              "(unpack) expected 2 positions, got array of length 1",
			`a, b := import("math").(pi, e, phi)`: "(unpack) expected 2 positions, got array of length 3",
			// a multi-write against an array literal
			`x := [1]; x[0, 1] = [1]`:               "(multi-write) expected 2 values, got array of length 1",
			`x := [1]; x[0, 1] = []`:                "(multi-write) expected 2 values, got array of length 0",
			`x := {}; x.(a) = [1, 2]`:               "(multi-write) expected 1 value, got array of length 2",
			`x := [1]; x[0,] = [1, 2]`:              "(multi-write) expected 1 value, got array of length 2",
			`x := dict({}); x["a", "b", "c"] = [1]`: "(multi-write) expected 3 values, got array of length 1",
			// a name a builtin module does not have
			`import("math")["pi", "zz"]`:           "module 'math' has no member 'zz'",
			`import("math")["zz"]`:                 "module 'math' has no member 'zz'",
			`x := import("math")["zz"](1)`:         "module 'math' has no member 'zz'",
			`if false { import("math")["zz"] }`:    "module 'math' has no member 'zz'", // dead code too
			`import("math").(pi, zz)`:              "module 'math' has no member 'zz'",
			`import("math")@("zz")`:                "module 'math' has no member 'zz'",
			`import("math")@(?"cbrt", "zz", "pi")`: "module 'math' has no member 'zz'",
			`import("math")["zz",]`:                "module 'math' has no member 'zz'",
			`c, p := import("math")["cbrt", "zz"]`: "module 'math' has no member 'zz'",
		} {
			_, err := run(src, level)
			require.Error(t, err, src)
			require.True(t, strings.Contains(err.Error(), "Compile Error: "+msg), "%s: %s", src, err.Error())
		}
		// nothing literals do not prove: a non-literal key or size, a key that may be a list, a soft name, a value that
		// is not an array literal, a subset (its count is the run time's), a module that is not builtin — all run, or
		// raise at run time
		for src, want := range map[string]string{
			`v := [1, 2, 3]; a, b := v; out = 1`:                             "!unpack_count",
			`a, b := array([1, 2, 3]); out = 1`:                              "!unpack_count",
			`a, b := [1, 2, 3] + []; out = 1`:                                "!unpack_count",
			`k := [0, 1]; a, b, c := [1, 2, 3][0, k]; out = [a, b, c]`:       "[1, 1, 2]",
			`k := [0, 1]; a, b := [1, 2, 3][k,]; out = [a, b]`:               "[1, 2]",
			`k := [0, 1]; x := [0, 0]; x[k,] = [1, 2]; out = x`:              "[1, 2]",
			`a, ...b := [1, 2, 3]; out = b`:                                  "[2, 3]",
			`a, ?b := [1]; out = b`:                                          "undefined",
			`d := dict({x: 1, y: 2}); a := d@("x", "y", "x"); out = a.len()`: "2",
			`x := [0, 0]; k := [0, 1]; x[k] = [1, 2]; out = x`:               "[1, 2]",
			`x := [0, 0, 0]; k := [0, 1]; x[k, 2] = [1, 2, 3]; out = x`:      "[1, 2, 3]",
			`x := [0, 0]; x[0..2] = [1, 2]; out = x`:                         "[1, 2]",
			`x := [0, 0]; x[0, 1] = "ab"; out = x`:                           "['a', 'b']",
			`x := [0, 0]; x[0, 1] = [1, 2] + [3]; out = x`:                   "!unpack_count",
			`out = import("math")[?"zz", "pi"][0]`:                           "undefined",
			`out = import("math").(?zz)[0]`:                                  "undefined",
			`n := "zz"; out = import("math")[?n, "pi"].len()`:                "2",
			`out = import("math")@(?"zz")`:                                   "{}",
			`m := import("math"); out = m["pi", "zz"]`:                       "!invalid_selector",
			`out = import("math")[?"zz"]`:                                    "undefined",
			`n := "zz"; out = import("math")[n]`:                             "!invalid_selector",
			`m := import("math"); out = m["zz"]`:                             "!invalid_selector",
			`out = import("math").zz`:                                        "!invalid_selector",
			`out = import("script_mod")["zz"]`:                               "!key_not_found",
			`out = import("script_mod")["a", "zz"]`:                          "!key_not_found",
			`out = format(import("math")["pi"] > 3)`:                         "true",
		} {
			full := "try := func(f) result { defer func(){ e := recover(); if e != undefined { result = \"!\" + e.kind() } }(); result = f() }\n" +
				"out = format(try(func() { " + src + "; return out }))"
			got, err := run(full, level)
			require.NoError(t, err, src)
			require.Equal(t, want, got, src)
		}
	}
}

// x ?= y assigns y when a soft read of x answers undefined (or x is a name not declared yet), evaluating y only then;
// the target's receiver and key are evaluated once.
func TestCondAssign(t *testing.T) {
	for _, level := range []*compiler.OptimizationConfig{nil, compiler.O3()} {
		opts := func() *testOpts {
			if level == nil {
				return Opts()
			}
			return Opts().Optimize(level)
		}
		// names: declared undefined, not declared, defined (falsy values are values)
		expectRun(t, `x := undefined; x ?= 5; out = x`, opts(), 5)
		expectRun(t, `x ?= 5; out = x`, opts(), 5)
		expectRun(t, `x ?= 5; x ?= 6; out = x`, opts(), 5)
		expectRun(t, `x := 0; x ?= 5; out = x`, opts(), 0)
		expectRun(t, `x := ""; x ?= "a"; out = x`, opts(), "")
		expectRun(t, `x := false; x ?= true; out = x`, opts(), false)
		expectRun(t, `x := []; x ?= [1]; out = x`, opts(), ARR{})
		// in a function: a new local; a captured (free) variable; a local declared undefined
		expectRun(t, `f := func() { y ?= 3; return y }; out = f()`, opts(), 3)
		expectRun(t, `x := undefined; f := func() { x ?= 4 }; f(); out = x`, opts(), 4)
		expectRun(t, `x := 1; f := func() { x ?= 4 }; f(); out = x`, opts(), 1)
		expectRun(t, `f := func() { y := undefined; y ?= 3; y ?= 9; return y }; out = f()`, opts(), 3)
		expectRun(t, `f := func() { return func() { z ?= 2; return z }() }; out = f()`, opts(), 2)
		// laziness: the right side runs only when the assignment happens
		expectRun(t, `x := 1; x ?= raise("boom"); out = x`, opts(), 1)
		expectRun(t, `x := 1; x ?= 1 / 0; out = x`, opts(), 1)
		expectRun(t, `n := 0; g := func() { n += 1; return 9 }; x := 1; x ?= g(); out = [x, n]`, opts(), ARR{1, 0})
		expectRun(t, `n := 0; g := func() { n += 1; return 9 }; x := undefined; x ?= g(); x ?= g(); out = [x, n]`, opts(), ARR{9, 1})
		expectRun(t, `d := dict({k: 1}); d["k"] ?= raise("boom"); out = d["k"]`, opts(), 1)
		// dict keys: present, absent (created), present holding undefined
		expectRun(t, `d := dict({k: 1}); d["k"] ?= 2; out = d["k"]`, opts(), 1)
		expectRun(t, `d := dict(); d["k"] ?= 2; out = d["k"]`, opts(), 2)
		expectRun(t, `d := dict({k: undefined}); d["k"] ?= 2; out = d["k"]`, opts(), 2)
		// record fields, by selector and by index
		expectRun(t, `r := {a: 1}; r.a ?= 2; r.b ?= 3; r["c"] ?= 4; out = r`, opts(), MAP{"a": 1, "b": 3, "c": 4})
		expectRun(t, `r := {a: {}}; r.a.b ?= 1; out = r.a.b`, opts(), 1)
		// array elements: in range holding undefined, in range holding a value, out of range (the write raises)
		expectRun(t, `a := [undefined, 1]; a[0] ?= 5; a[1] ?= 6; a[-1] ?= 7; out = a`, opts(), ARR{5, 1})
		expectError(t, `a := [1, 2]; a[9] ?= 0`, opts(), "index_out_of_bounds: (index assign) 9 out of range [0, 2]")
		expectError(t, `a := [1, 2]; a["x"] ?= 0`, opts(), "invalid_index_type")
		// an immutable receiver raises as `=` does — when the write happens
		expectError(t, `d := freeze(dict()); d["k"] ?= 1`, opts(), "not_assignable")
		expectError(t, `r := freeze({}); r.k ?= 1`, opts(), "not_assignable")
		expectRun(t, `d := freeze(dict({k: 1})); d["k"] ?= 2; out = d["k"]`, opts(), 1)
		expectError(t, `d := dict(); d.k ?= 1`, opts(), `invalid_selector: type dict has no property k`) // as d.k = 1
		// the receiver and the key are evaluated once
		expectRun(t, `n := 0; ds := [dict()]; i := func() { n += 1; return 0 }; ds[i()]["k"] ?= 1; ds[i()]["k"] ?= 2; out = [n, ds[0]["k"]]`, opts(), ARR{2, 1})
		expectRun(t, `n := 0; key := func() { n += 1; return "k" }; d := dict(); d[key()] ?= 1; d[key()] ?= 2; out = [n, d["k"]]`, opts(), ARR{2, 1})
		expectRun(t, `n := 0; rs := [{}]; i := func() { n += 1; return 0 }; rs[i()].k ?= 1; rs[i()].k ?= 2; out = [n, rs[0].k]`, opts(), ARR{2, 1})
		// in a loop: the first round assigns
		expectRun(t, `d := dict(); for i in range(0, 3) { d["k"] ?= i }; out = d["k"]`, opts(), 0)
	}

	// one target, no slot mark in the target (the unpack form and the expression position are parse errors —
	// parser tests)
	expectError(t, `d := dict(); d[?"k"] ?= 1`, nil, "cannot assign to the soft slot")
	expectError(t, `r := {}; r.?k ?= 1`, nil, "cannot assign to the soft slot")
	expectError(t, `_ ?= 1`, nil, "cannot use '_' as the target of '?='")
	expectRun(t, `len ?= 5; out = len([1, 2])`, nil, 2) // a builtin is never undefined: nothing is assigned
	// ... whatever the right side: a function literal does not shadow the builtin either, at top level or inside a
	// function, and the right side is never evaluated
	expectRun(t, `format ?= func(x) { return "s" }; out = format(1)`, nil, "1")
	expectRun(t, `f := func() { format ?= func(x) { return "s" }; return format(1) }; out = f()`, nil, "1")
	expectRun(t, `n := 0; g := func() { n += 1; return 5 }; len ?= g(); out = n`, nil, 0)
	expectRun(t, `f := func() { len ?= x => 0; return len([1, 2]) }; out = f()`, nil, 2)
	// the soft-slot refusal points at the marked slot
	expectError(t, "d := dict()\nd[ ?\"k\"] = 1", nil, "at test:2:5")
	expectError(t, "r := {}\nr. ?k = 1", nil, "at test:2:5")
}

func TestBoolean(t *testing.T) {
	expectRun(t, `out = bool()`, nil, false)
	expectRun(t, `out = bool(true)`, nil, true)
	expectRun(t, `out = bool(false)`, nil, false)

	expectRun(t, `out = true`, nil, true)
	expectRun(t, `out = false`, nil, false)

	expectRun(t, `out = 1 < 2`, nil, true)
	expectRun(t, `out = 1 > 2`, nil, false)
	expectRun(t, `out = 1 < 1`, nil, false)
	expectRun(t, `out = 1 > 2`, nil, false)
	expectRun(t, `out = 1 == 1`, nil, true)
	expectRun(t, `out = 1 != 1`, nil, false)
	expectRun(t, `out = 1 == 2`, nil, false)
	expectRun(t, `out = 1 != 2`, nil, true)
	expectRun(t, `out = 1 <= 2`, nil, true)
	expectRun(t, `out = 1 >= 2`, nil, false)
	expectRun(t, `out = 1 <= 1`, nil, true)
	expectRun(t, `out = 1 >= 2`, nil, false)

	expectRun(t, `out = true == true`, nil, true)
	expectRun(t, `out = false == false`, nil, true)
	expectRun(t, `out = true == false`, nil, false)
	expectRun(t, `out = true != false`, nil, true)
	expectRun(t, `out = false != true`, nil, true)
	expectRun(t, `out = (1 < 2) == true`, nil, true)
	expectRun(t, `out = (1 < 2) == false`, nil, false)
	expectRun(t, `out = (1 > 2) == true`, nil, false)
	expectRun(t, `out = (1 > 2) == false`, nil, true)
	// bool arithmetic is deferred entirely, same-type included — only ordering is defined.
	expectError(t, `out = 5 + true`, nil, "invalid_binary_operator: int + bool")
	expectError(t, `out = 5 + true; 5`, nil, "invalid_binary_operator: int + bool")

	expectError(t, `-true`, nil, "invalid_unary_operator: - bool")
	expectError(t, `true + false`, nil, "invalid_binary_operator: bool + bool")
	expectError(t, `5; true + false; 5`, nil, "invalid_binary_operator: bool + bool")
	expectError(t, `if (10 > 1) { true + false; }`, nil, "invalid_binary_operator: bool + bool")

	// bool ordering: false < true, the natural 0/1 convention — motivates sortable []bool.
	expectRun(t, `out = false < true`, nil, true)
	expectRun(t, `out = true < false`, nil, false)
	expectRun(t, `out = false <= false`, nil, true)
	expectRun(t, `out = true > false`, nil, true)
	expectRun(t, `out = true >= true`, nil, true)

	expectError(t, `
func() {
	if (10 > 1) {
		if (10 > 1) {
			return true + false;
		}

		return 1;
	}
}()
`, nil, "invalid_binary_operator: bool + bool")

	expectError(t, `if (true + false) { 10 }`, nil, "invalid_binary_operator: bool + bool")
	expectError(t, `10 + (true + false)`, nil, "invalid_binary_operator: bool + bool")
	expectError(t, `(true + false) + 20`, nil, "invalid_binary_operator: bool + bool")
	expectError(t, `!(true + false)`, nil, "invalid_binary_operator: bool + bool")

	var v core.Value

	v = core.True
	s, _ := v.AsString()
	require.Equal(t, "true", s)
	v = core.True
	require.Equal(t, "true", v.String())

	v = core.True
	expectRun(t, fmt.Sprintf(`out = true == %s`, v.String()), nil, true)
	v = core.False
	expectRun(t, fmt.Sprintf(`out = false == %s`, v.String()), nil, true)

	expectRun(t, `out = true.bool()`, nil, true)
	expectRun(t, `out = false.bool()`, nil, false)
	expectError(t, `out = true.byte()`, nil, "invalid_method: type bool has no method byte") // int is the gateway
	expectRun(t, `out = true.int().byte()`, nil, byte(1))
	expectRun(t, `out = false.int().byte()`, nil, byte(0))
	expectRun(t, `out = true.int()`, nil, 1)
	expectRun(t, `out = false.int()`, nil, 0)
	expectRun(t, `out = true.string()`, nil, "true")
	expectRun(t, `out = false.string()`, nil, "false")
	expectRun(t, `out = false.format()`, nil, "false")
	expectRun(t, `out = false.format("v")`, nil, "false")
}

func TestByte(t *testing.T) {
	var v core.Value

	expectRun(t, `out = byte(5)`, nil, byte(5))
	expectError(t, `out = byte(true)`, nil, "conversion: cannot convert bool to byte: no conversion exists")
	expectRun(t, `out = byte(true.int())`, nil, byte(1)) // int is the gateway
	expectRun(t, `out = byte('A')`, nil, byte(65))
	expectError(t, `out = byte("12")`, nil, "conversion: cannot convert string to byte") // text parses into numerics only
	expectRun(t, `out = "12".int().byte()`, nil, byte(12))
	expectError(t, `out = byte(u"12")`, nil, "to byte: no conversion exists") // text parses into numerics only
	expectRun(t, `out = byte(u"12".int())`, nil, byte(12))
	expectError(t, `out = byte(300, byte(7))`, nil, "wrong_num_arguments: (byte) expected ([x]), got 2 arguments") // no free default form
	expectRun(t, `out = (300).byte(byte(7))`, nil, byte(7))                                                        // the member default is the fallible-conversion spelling

	// a byte literal spells exactly one octet, read as b"…" reads it: b'x' is b"x"[0]
	expectRun(t, `out = b'\u0041' == b"\u0041"[0]`, nil, true)
	expectRun(t, `out = b'\xff' == b"\xff"[0]`, nil, true)
	expectRun(t, `out = b"ÿ".len()`, nil, int64(2)) // so b'ÿ' has no one octet to be
	for _, src := range []string{`out = b'ÿ'`, `out = b'é'`, `out = b'\u00ff'`, `out = b'\U000000e9'`} {
		_, err := kavun.NewScript([]byte(src)).Compile()
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), `a byte literal is one octet; write \xNN`), "%s: %s", src, err.Error())
	}

	// byte verbs: c is the octet itself, q a byte literal that reads back
	expectRun(t, `out = f"{b'A':c}"`, nil, "A")
	expectRun(t, `out = f"{b'\xff':c}".bytes()`, nil, []byte{0xFF})
	expectRun(t, `out = f"{b'\xff':c}" == b'\xff'.string()`, nil, true)
	expectRun(t, `out = f"{b'A':>3c}|"`, nil, "  A|")
	expectRun(t, `out = f"{b'A':q}"`, nil, "b'A'")
	expectRun(t, `out = f"{b'\n':q}"`, nil, `b'\n'`)
	expectRun(t, `out = f"{b'\'':q}"`, nil, `b'\''`)
	expectRun(t, `out = f"{b'\\':q}"`, nil, `b'\\'`)
	expectRun(t, `out = f"{b'\x00':q}"`, nil, `b'\x00'`)
	expectRun(t, `out = f"{b'\x7f':q}"`, nil, `b'\x7f'`)
	expectRun(t, `out = f"{b'\xff':q}"`, nil, `b'\xff'`)
	expectRun(t, `out = f"{b'\xff':<9q}|"`, nil, `b'\xff'  |`)
	expectError(t, `out = f"{b'A':+c}"`, nil, "unsupported_format_spec")
	expectError(t, `out = f"{b'A':+q}"`, nil, "unsupported_format_spec")
	// every byte's q render reads back as the same byte
	for o := 0; o < 256; o++ {
		got := core.ByteValue(byte(o))
		render, err := got.Format(fspec.FormatSpec{Verb: 'q'})
		require.NoError(t, err)
		expectRun(t, fmt.Sprintf(`out = %s`, render), nil, byte(o))
	}

	// a byte's canonical TEXT is the one-octet text holding it, matching .string(): every
	// convert-to-string surface agrees, and it is TOTAL — a high octet has a text form too
	expectRun(t, `out = ["x", b'A'].join("-")`, nil, "x-A")
	expectRun(t, `out = ["x", b'\xFF'].join("-").bytes()`, nil, []byte{'x', '-', 0xFF})
	expectRun(t, `out = "A" == b'A'`, nil, true) // equality reads the canonical text, like rune
	expectRun(t, `out = b'A' == "A"`, nil, true)
	expectRun(t, `out = "65" == b'A'`, nil, false)
	// a high octet's text is the OCTET, which reads as an escape — never the U+00FF symbol
	expectRun(t, `out = b'\xFF' == "\xFF"`, nil, true)
	expectRun(t, `out = "ÿ" == b'\xFF'`, nil, false)
	expectRun(t, `out = b'\xFF' == "ÿ"`, nil, false)
	expectRun(t, `out = b"\xFF" == "ÿ"`, nil, false)
	expectRun(t, `out = b'A' in {A: 1}`, nil, true)
	// display renders stay numeric — they are renders, not conversions
	expectRun(t, `out = f"{b'A'}"`, nil, "65")
	expectRun(t, `out = format(b'A')`, nil, "65")
	expectRun(t, `out = byte(255) + 1`, nil, byte(0))
	expectRun(t, `out = byte(255) + 2`, nil, byte(1))
	expectRun(t, `out = byte(0) - 1`, nil, byte(255))
	// byte owns this pairing symmetrically now (the old "byte never widens" asymmetry is fixed):
	// int declines and byte's ring arithmetic wins regardless of which side byte is on.
	expectRun(t, `out = 1 + byte(255)`, nil, byte(0))
	// byte is a genuine ring — int - byte is symmetric with byte - int (both wrap), unlike the
	// directional rune/time case. Computed via runtime int vars (not constants) so Go's own
	// byte(...) conversion performs the same truncating wraparound being tested, without tripping
	// a compile-time constant-overflow error.
	five, threeHundred, three := 5, 300, 3
	expectRun(t, `out = byte(5) - 300`, nil, byte(five-threeHundred)) // wraps for any magnitude
	expectRun(t, `out = 300 - byte(5)`, nil, byte(threeHundred-five))
	expectRun(t, `out = 3 - byte(5)`, nil, byte(three-five)) // 3-5 = -2, wraps to 254

	// ordering: same-type, plus against int (widens, doesn't truncate)
	expectRun(t, `out = byte(1) < byte(2)`, nil, true)
	expectRun(t, `out = byte(200) < 300`, nil, true) // widens the int side; never truncates byte
	expectRun(t, `out = 300 > byte(200)`, nil, true)

	// byte vs. rune: rune accepts byte (rule 2) READ AS TEXT — rune(b): ASCII as itself, a high octet as its
	// escape U+DC80-U+DCFF, never its Latin-1 code point; + inherits rune+rune's rejection, - is a code-point
	// distance, ordering/equality compare the converted byte.
	expectError(t, `out = byte(65) + 'A'`, nil, "invalid_binary_operator: byte + rune")
	expectError(t, `out = 'A' + byte(65)`, nil, "invalid_binary_operator: rune + byte")
	expectError(t, `out = b'\xe9' + '\udce9'`, nil, "invalid_binary_operator: byte + rune")
	expectError(t, `out = '\udce9' | b'\xe9'`, nil, "invalid_binary_operator")
	expectRun(t, `out = byte(65) - 'B'`, nil, -1)
	expectRun(t, `out = 'B' - byte(65)`, nil, 1)
	expectRun(t, `out = byte(65) < 'B'`, nil, true)
	expectRun(t, `out = byte(65) == 'A'`, nil, true)
	expectRun(t, `out = 'A' == byte(65)`, nil, true)
	expectRun(t, `out = b'\xe9' == 'é'`, nil, false)
	expectRun(t, `out = 'é' == b'\xe9'`, nil, false)
	expectRun(t, `out = b'\xe9' != 'é'`, nil, true)
	expectRun(t, `out = b'\xe9' == '\udce9'`, nil, true)
	expectRun(t, `out = '\udce9' == b'\xe9'`, nil, true)
	expectRun(t, `out = '\udce9' != b'\xe9'`, nil, false)
	expectRun(t, `out = b'\xe9' == 233 && 'é' == 233`, nil, true) // the numeric readings are unmoved
	expectRun(t, `out = b'\x80' < 'Ā'`, nil, false)               // U+DC80 > U+0100
	expectRun(t, `out = 'Ā' < b'\x80'`, nil, true)
	expectRun(t, `out = b'\xff' > 'ÿ'`, nil, true)
	expectRun(t, `out = b'\xff' <= '\udcff' && b'\xff' >= '\udcff'`, nil, true)
	expectRun(t, `out = 'é' - b'\xe9'`, nil, 0xE9-0xDCE9)
	expectRun(t, `out = b'\xe9' - 'é'`, nil, 0xDCE9-0xE9)
	expectRun(t, `out = [b'\xe9'].contains('é')`, nil, false)
	expectRun(t, `out = [b'\xe9'].contains('\udce9')`, nil, true)
	expectRun(t, `out = [b'\xe9'].index('\udce9')`, nil, 0)
	expectRun(t, `out = [b'\xe9', '\udce9', 'é'].unique().len()`, nil, 2)
	expectRun(t, `out = ['\udcff', b'\x80', 'é'].sort()`, nil, ARR{rune(0xE9), byte(0x80), rune(0xDCFF)})

	// rune(b) / b.rune() are total and the inverse of r.byte(), for every byte
	for o := 0; o < 256; o++ {
		expectRun(t, fmt.Sprintf(`b := byte(%d); out = rune(b).byte() == b && b.rune() == rune(b) && rune(b) == b.string().runes()[0] && rune(b) == b`, o), nil, true)
	}
	expectRun(t, `out = rune(b'\xe9')`, nil, rune(0xDCE9))
	expectRun(t, `out = b'\xe9'.rune('?')`, nil, rune(0xDCE9))  // total: the default is never used
	expectRun(t, `out = b'\xe9'.int().rune()`, nil, rune(0xE9)) // the Latin-1 reading, asked for explicitly
	expectError(t, `out = 'é'.byte()`, nil, "conversion")       // unchanged: U+00E9 is two octets
	// every path through the byte's rune conversion follows it: index assignment, the array conversions, a map
	// callback answering a byte, min/equality across containers, and indexing text against a byte
	expectRun(t, `u := runes(u"ab"); u[0] = b'\xe9'; out = u`, nil, []rune{0xDCE9, 'b'})
	expectRun(t, `out = [b'\xe9'].runes()`, nil, []rune{0xDCE9})
	expectRun(t, `out = runes([b'\xe9'])`, nil, []rune{0xDCE9})
	expectRun(t, `out = [b'\xe9'].string()`, nil, "\xe9")
	expectRun(t, `out = string([b'\xe9'])`, nil, "\xe9")
	expectRun(t, `out = "ab".map(func(c) { return b'\xe9' })`, nil, "\xe9\xe9")
	expectRun(t, `out = u"ab".map(func(c) { return b'\xe9' })`, nil, []rune{0xDCE9, 0xDCE9})
	expectRun(t, `out = [b'\xe9', 'é'].min()`, nil, rune(0xE9))
	expectRun(t, `out = dict({a: b'\xe9'}) == dict({a: '\udce9'})`, nil, true)
	expectRun(t, `out = {a: b'\xe9'} == {a: '\udce9'}`, nil, true)
	expectRun(t, `out = [b'\xe9'] == ['\udce9']`, nil, true)
	expectRun(t, `out = "\xe9"[0] == b'\xe9'`, nil, true)
	expectRun(t, `out = u"\udce9"[0] == b'\xe9'`, nil, true)
	expectRun(t, `out = b"\xe9"[0] == '\udce9'`, nil, true)

	// the free text conversions answer exactly what the members answer: bytes -> string is total
	expectRun(t, `out = string(bytes([0x80]))`, nil, "\x80")
	expectRun(t, `out = string(bytes([0x61, 0xff, 0xc3])) == bytes([0x61, 0xff, 0xc3]).string()`, nil, true)
	expectRun(t, `out = string(bytes([0x61, 0xff, 0xc3])).bytes()`, nil, []byte{0x61, 0xFF, 0xC3})
	expectRun(t, `out = runes(bytes([0x80])) == bytes([0x80]).runes()`, nil, true)

	// a high byte meeting text is exactly the one-element bytes([b]), on every member and operator
	for _, o := range []int{0x80, 0xC3, 0xE9, 0xFF} {
		for _, x := range []string{fmt.Sprintf(`"a\x%02xb\x%02x"`, o, o), fmt.Sprintf(`u"a\udc%02xb\udc%02x"`, o, o)} {
			for _, op := range []string{"x.contains(%s)", "x.index(%s)", "x.index_last(%s)", "x.count(%s)", "x.remove(%s)",
				"x.split(%s)", "x.has_prefix(%s)", "x.has_suffix(%s)", "x.remove_suffix(%s)", "x.concat(%s)",
				"x.concat_first(%s)", "x.replace(%s, \"-\")", "x.split_once(%s)", "x.separate(%s)", "x + %s", "%s in x"} {
				src := fmt.Sprintf("x := %s; out = (%s) == (%s)", x, fmt.Sprintf(op, fmt.Sprintf("byte(%d)", o)), fmt.Sprintf(op, fmt.Sprintf("bytes([%d])", o)))
				expectRun(t, src, nil, true)
			}
			// the element-set members take the byte as one symbol, as its rune
			expectRun(t, fmt.Sprintf("x := %s; out = x.trim(byte(%d)) == x.trim(rune(byte(%d)))", x, o, o), nil, true)
			expectRun(t, fmt.Sprintf("x := %s; out = x.push(byte(%d)) == x.push(rune(byte(%d)))", x, o, o), nil, true)
		}
	}

	v = core.ByteValue(0)
	expectRun(t, fmt.Sprintf(`out = byte(0) == %s`, v.String()), nil, true)
	v = core.ByteValue(1)
	expectRun(t, fmt.Sprintf(`out = byte(1) == %s`, v.String()), nil, true)
	v = core.ByteValue(123)
	expectRun(t, fmt.Sprintf(`out = byte(123) == %s`, v.String()), nil, true)

	expectRun(t, `out = byte(123).int()`, nil, 123)
	expectError(t, `out = byte(0).bool()`, nil, "invalid_method: type byte has no method bool") // int is the gateway
	expectRun(t, `out = byte(10).int().bool()`, nil, true)
	expectRun(t, `out = byte(48).rune()`, nil, '0')
	expectError(t, `out = byte(48).float()`, nil, "invalid_method: type byte has no method float") // int is the gateway
	expectRun(t, `out = byte(48).int().float()`, nil, 48.0)
	// .string() is the byte's TEXT CONTENT (its ASCII symbol); the render keeps
	// the digits — the one scalar where the two deliberately disagree
	expectRun(t, `out = byte(48).string()`, nil, "0")
	expectRun(t, `out = byte(65).string()`, nil, "A")
	expectRun(t, `out = byte(65).runes().string()`, nil, "A")
	// TOTAL above 0x7F too: the text holds the octet itself, which reads back as its escape and
	// converts back to this byte — the octet is never lost and never silently becomes U+00FF
	expectRun(t, `out = byte(200).string().bytes()`, nil, []byte{200})
	expectRun(t, `out = byte(200).string().is_utf8()`, nil, false)
	expectRun(t, `out = byte(200).string()[0].byte()`, nil, core.ByteValue(200))
	expectRun(t, `out = byte(200).is_ascii()`, nil, false)
	expectRun(t, `out = byte(65).is_ascii()`, nil, true)
	expectRun(t, `out = byte(48).format()`, nil, "48")
	expectRun(t, `out = byte(48).format("v")`, nil, "byte(48)")
}

func TestInteger(t *testing.T) {
	var v core.Value

	expectRun(t, `out = 5`, nil, 5)
	expectRun(t, `out = 10`, nil, 10)
	expectRun(t, `out = -5`, nil, -5)
	expectRun(t, `out = -10`, nil, -10)
	expectRun(t, `out = 5 + 5 + 5 + 5 - 10`, nil, 10)
	expectRun(t, `out = 2 * 2 * 2 * 2 * 2`, nil, 32)
	expectRun(t, `out = -50 + 100 + -50`, nil, 0)
	expectRun(t, `out = 5 * 2 + 10`, nil, 20)
	expectRun(t, `out = 5 + 2 * 10`, nil, 25)
	expectRun(t, `out = 20 + 2 * -10`, nil, 0)
	expectRun(t, `out = 50 / 2 * 2 + 10`, nil, 60)
	expectRun(t, `out = 2 * (5 + 10)`, nil, 30)
	expectRun(t, `out = 3 * 3 * 3 + 10`, nil, 37)
	expectRun(t, `out = 3 * (3 * 3) + 10`, nil, 37)
	expectRun(t, `out = (5 + 10 * 2 + 15 /3) * 2 + -10`, nil, 50)
	expectRun(t, `out = 5 % 3`, nil, 2)
	expectRun(t, `out = 5 % 3 + 4`, nil, 6)
	expectRun(t, `out = +5`, nil, 5)
	expectRun(t, `out = +5 + -5`, nil, 0)

	// rune owns int+rune arithmetic (offset, stays rune) — int declines and reflects to rune's hook.
	expectRun(t, `out = 9 + '0'`, nil, rune(57)) // '0' is 48 in ASCII; 9 + 48 = 57 = '9'
	expectRun(t, `out = '9' - 5`, nil, rune(52)) // '9' is 57 in ASCII; 57 - 5 = 52 = '4'

	v = core.IntValue(0)
	expectRun(t, fmt.Sprintf(`out = 0 == %s`, v.String()), nil, true)
	v = core.IntValue(1)
	expectRun(t, fmt.Sprintf(`out = 1 == %s`, v.String()), nil, true)
	v = core.IntValue(1234567890)
	expectRun(t, fmt.Sprintf(`out = 1234567890 == %s`, v.String()), nil, true)

	// int has no relationship with string at all — no implicit numeric-string parsing via '+'.
	expectError(t, `out = 5 + "-5"`, nil, "invalid_binary_operator: int + string")
	expectError(t, `out = 5 + "5"`, nil, "invalid_binary_operator: int + string")

	expectRun(t, `out = (12).int()`, nil, 12)
	expectRun(t, `out = (0).bool()`, nil, false)
	expectRun(t, `out = (10).bool()`, nil, true)
	expectRun(t, `out = (48).rune()`, nil, '0')
	expectRun(t, `out = (48).float()`, nil, 48.0)
	expectRun(t, `out = (48).string()`, nil, "48")
	expectRun(t, `out = (1234567890).time().utc().string()`, nil, "2009-02-13T23:31:30Z")
	expectRun(t, `out = (48).byte()`, nil, byte(48))
	expectRun(t, `out = (48).format()`, nil, "48")
	expectRun(t, `out = (48).format("v")`, nil, "48")
}

func TestFloat(t *testing.T) {
	expectRun(t, `out = 0.0`, nil, 0.0)
	expectRun(t, `out = -10.3`, nil, -10.3)
	expectRun(t, `out = 3.2 + 2.0 * -4.0`, nil, -4.8)
	expectRun(t, `out = 4 + 2.3`, nil, 6.3)
	expectRun(t, `out = 2.3 + 4`, nil, 6.3)
	expectRun(t, `out = +5.0`, nil, 5.0)
	expectRun(t, `out = -5.0 + +5.0`, nil, 0.0)

	v := core.FloatValue(0.0)
	expectRun(t, fmt.Sprintf(`out = 0.0 == %s`, v.String()), nil, true)
	v = core.FloatValue(1.0)
	expectRun(t, fmt.Sprintf(`out = 1.0 == %s`, v.String()), nil, true)
	v = core.FloatValue(12345.6789)
	expectRun(t, fmt.Sprintf(`out = 12345.6789 == %s`, v.String()), nil, true)

	// The DISPLAY form of a whole float keeps its point, so it never reads back as an int; the text
	// CONVERSION stays bare, because 3 == 3.0 and equal values must key and join alike.
	expectRun(t, `out = format("{0}", [[3.0, 3]])`, nil, "[3.0, 3]")
	expectRun(t, `out = format("{0}", [[0.0, -0.0, 2.5]])`, nil, "[0.0, -0.0, 2.5]")
	expectRun(t, `out = (3.0).string()`, nil, "3")
	expectRun(t, `out = string(3.0)`, nil, "3")
	expectRun(t, `out = f"{3.0}"`, nil, "3")
	expectRun(t, `d := dict(); d[3] = "i"; d[3.0] = "f"; out = d.len()`, nil, 1) // one key: 3 == 3.0

	// float has no relationship with string at all — no implicit numeric-string parsing via '+'.
	expectError(t, `out = 5.0 + "-5.0"`, nil, "invalid_binary_operator: float + string")
	expectError(t, `out = 5.0 + "5.0"`, nil, "invalid_binary_operator: float + string")

	expectRun(t, `out = (1.5).float()`, nil, 1.5)
	expectRun(t, `out = (1.5).int()`, nil, 1)
	expectRun(t, `out = (1.5).string()`, nil, "1.5")

	// f-suffix float literals
	expectRun(t, `out = 1f`, nil, 1.0)
	expectRun(t, `out = 1.5f`, nil, 1.5)
	expectRun(t, `out = type_name(1f)`, nil, "float")
	expectRun(t, `out = type_name(1.5f)`, nil, "float")
	expectRun(t, `out = 2f + 3f`, nil, 5.0)

	// truthiness is inequality with the type's zero, so 0.0 is falsy like 0 and
	// decimal(0); previously 0.0 was truthy, the one type disagreeing with the rule
	expectRun(t, `out = !!0.0`, nil, false)
	expectRun(t, `out = !!(-0.0)`, nil, false)
	expectRun(t, `out = !!0.5`, nil, true)
	expectRun(t, `if 0.0 { out = "t" } else { out = "f" }`, nil, "f")
	// NaN is an error state: a boolean context raises instead of answering
	expectError(t, `x := float("nan"); if x { out = 1 }`, nil, "invalid_value")
	expectError(t, `out = !!float("nan")`, nil, "invalid_value")
}

func TestDecimal(t *testing.T) {
	expectRun(t, `out = decimal(123)`, nil, dec128.FromInt64(123))
	expectRun(t, `out = decimal(1.23)`, nil, dec128.FromFloat64(1.23))
	expectRun(t, `out = decimal("1.23")`, nil, dec128.FromString("1.23"))

	expectRun(t, `out = (123).decimal()`, nil, dec128.FromInt64(123))
	expectRun(t, `out = (1.23).decimal()`, nil, dec128.FromFloat64(1.23))
	expectRun(t, `out = "1.23".decimal()`, nil, dec128.FromString("1.23"))

	expectRun(t, `out = decimal(1) + decimal(2)`, nil, dec128.FromString("3"))
	expectRun(t, `out = decimal(1) + 2`, nil, dec128.FromString("3"))
	expectRun(t, `out = 1 + decimal(2)`, nil, dec128.FromString("3"))

	// float and decimal are declared incompatible — no automatic winner between the two
	// representations, a vm error in both directions. This is the original bug that motivated the
	// whole type/operator redesign: 0.1 + 2.5d used to silently produce float 2.6, dropping
	// decimal's exactness.
	expectError(t, `out = 1.0 + decimal(2)`, nil, "invalid_binary_operator: float + decimal")
	expectError(t, `out = decimal(1) + 2.0`, nil, "invalid_binary_operator: decimal + float")

	// regression: error_details() on a VALID decimal dereferenced a nil
	// ErrorDetails() and panicked the Go host; the honest answer is undefined
	expectRun(t, `out = decimal("1.23").error_details()`, nil, core.Undefined)
	expectRun(t, `out = decimal(123).error_details()`, nil, core.Undefined)

	expectRun(t, `out = 1d`, nil, dec128.FromInt64(1))
	expectRun(t, `out = 1.23d`, nil, dec128.FromString("1.23"))
	expectRun(t, `out = type_name(1d)`, nil, "decimal")
	expectRun(t, `out = type_name(1.23d)`, nil, "decimal")
	expectRun(t, `out = 1d + 2d`, nil, dec128.FromString("3"))
	expectRun(t, `out = 1d + 2`, nil, dec128.FromString("3"))
	expectRun(t, `out = 1 + 2d`, nil, dec128.FromString("3"))
	expectRun(t, `out = 1.5d + 0.5d`, nil, dec128.FromString("2"))
	expectRun(t, `out = -1d`, nil, dec128.FromInt64(-1))

	expectRun(t, `out = (1.23d).decimal()`, nil, dec128.FromString("1.23"))
	expectRun(t, `out = (123d).float().decimal()`, nil, dec128.FromString("123"))
	expectRun(t, `out = (123d).int().decimal()`, nil, dec128.FromString("123"))
	expectRun(t, `out = (1.23d).string()`, nil, "1.23")
	expectRun(t, `out = (1.23d).is_zero()`, nil, false)
	expectRun(t, `out = (0d).is_zero()`, nil, true)
	expectRun(t, `out = (0d).is_negative()`, nil, false)
	expectRun(t, `out = (1d).is_negative()`, nil, false)
	expectRun(t, `out = (-1d).is_negative()`, nil, true)
	expectRun(t, `out = (0d).is_positive()`, nil, false)
	expectRun(t, `out = (1d).is_positive()`, nil, true)
	expectRun(t, `out = (-1d).is_positive()`, nil, false)
	expectRun(t, `out = (0d).sign()`, nil, 0)
	expectRun(t, `out = (1d).sign()`, nil, 1)
	expectRun(t, `out = (-1d).sign()`, nil, -1)
	expectRun(t, `out = (123d).rescale(2).scale()`, nil, 2)
	expectRun(t, `out = (123d).rescale(2).canonical().scale()`, nil, 0)
	expectRun(t, `out = (1.23d).format()`, nil, "1.23")
	expectRun(t, `out = (1.23d).format("v")`, nil, "1.23d")

	// regression: the static pool keyed decimal constants on String(), which trims trailing zeros, so 1.5d and
	// 1.50d collapsed into ONE constant and whichever literal appeared first in the file decided the scale for
	// both. Both orderings are pinned, because the bug was order-dependent and only one order looks right.
	expectRun(t, `out = [(1.5d).scale(), (1.50d).scale()]`, nil, ARR{1, 2})
	expectRun(t, `out = [(1.50d).scale(), (1.5d).scale()]`, nil, ARR{2, 1})
	expectRun(t, `out = [(1.5d).format("s"), (1.50d).format("s")]`, nil, ARR{"1.5", "1.50"})
	// …while numeric equality stays scale-blind, which is what makes them two constants and not two values
	expectRun(t, `out = 1.5d == 1.50d`, nil, true)

	// scientific notation parses (it raised before dec128 v1.1.2). Both the mantissa's digits and the exponent
	// feed the resulting scale, so the notation carries precision rather than discarding it.
	expectRun(t, `out = decimal("1e3")`, nil, dec128.FromString("1000"))
	expectRun(t, `out = decimal("1E3")`, nil, dec128.FromString("1000"))
	expectRun(t, `out = decimal("1.0e-3").format("s")`, nil, "0.0010")
	expectRun(t, `out = decimal("2.5E2").scale()`, nil, 0)
	expectError(t, `out = decimal("1e-25")`, nil, "cannot convert string to decimal")
	// …and the LITERAL path agrees with the string path: the same three spellings, the same values and scales
	expectRun(t, `out = [1e10d, 1.5e3d, 1e-5d]`, nil, ARR{dec128.FromString("10000000000"), dec128.FromString("1500"), dec128.FromString("0.00001")})
	expectRun(t, `out = [(1e10d).format("v"), (1.5e3d).format("v"), (1e-5d).format("v"), (1.0e-3d).format("v")]`, nil,
		ARR{"10000000000d", "1500d", "0.00001d", "0.0010d"})
	expectRun(t, `out = [1e10d == decimal("1e10"), (1.0e-3d).scale() == decimal("1.0e-3").scale()]`, nil, ARR{true, true})
	// round-trip through the rendering
	expectRun(t, `out = decimal((1e-5d).string()) == 1e-5d`, nil, true)

	// --- rounding: round(n, mode), its round_<mode>(n) twins, rescale(n) ------------------------------------
	//
	// The mode is a STRING (in a real application it is configuration) naming one of Python's seven decimal
	// modes. Scale-sensitive results are asserted through format("v"), because decimal equality is scale-BLIND
	// (1.5 == 1.50) and would not see the scale.

	// the whole mode table on one tie, positive and negative, so a mislabelled mode cannot hide; the order is
	// ceiling, floor, down, up, half_down, half_up, half_even — the same readings Python's decimal gives
	decimalModes := `["ceiling", "floor", "down", "up", "half_down", "half_up", "half_even"]`
	expectRun(t, `out = []; for m in `+decimalModes+` { out = out + [(2.345d).round(2, m).format("v")] }`, nil,
		ARR{"2.35d", "2.34d", "2.34d", "2.35d", "2.34d", "2.35d", "2.34d"})
	expectRun(t, `out = []; for m in `+decimalModes+` { out = out + [(-2.345d).round(2, m).format("v")] }`, nil,
		ARR{"-2.34d", "-2.35d", "-2.34d", "-2.35d", "-2.34d", "-2.35d", "-2.34d"})
	expectRun(t, `out = []; for m in `+decimalModes+` { out = out + [(2.5d).round(0, m).format("v")] }`, nil,
		ARR{"3d", "2d", "2d", "3d", "2d", "3d", "2d"})
	expectRun(t, `out = []; for m in `+decimalModes+` { out = out + [(-2.5d).round(0, m).format("v")] }`, nil,
		ARR{"-2d", "-3d", "-2d", "-3d", "-2d", "-3d", "-2d"})
	// …and each twin answers exactly what round(n, "<its mode>") answers
	expectRun(t, `out = [(-2.345d).round_ceiling(2), (-2.345d).round_floor(2), (-2.345d).round_down(2), (-2.345d).round_up(2),
		(-2.345d).round_half_down(2), (-2.345d).round_half_up(2), (-2.345d).round_half_even(2)].map(func(x) { return x.format("v") })`, nil,
		ARR{"-2.34d", "-2.35d", "-2.34d", "-2.35d", "-2.34d", "-2.35d", "-2.34d"})

	// round answers EXACTLY n places (as Python's round(Decimal, n) does), so a money result carries its cents
	expectRun(t, `out = (1.5d).round(2, "half_even").format("v")`, nil, "1.50d")
	expectRun(t, `out = (1.5d).round_half_even(2).format("v")`, nil, "1.50d")
	// a negative place count rounds to tens/hundreds/thousands and answers a whole number
	expectRun(t, `out = (1234.5d).round(-2, "half_even").format("v")`, nil, "1200d")
	expectRun(t, `out = (1234.5d).round_ceiling(-3).format("v")`, nil, "2000d")

	// rescale(n) is LOSSLESS: it pads, and narrows only when the dropped digits are zeros
	expectRun(t, `out = (1.5d).rescale(3).format("v")`, nil, "1.500d")
	expectRun(t, `out = (1.500d).rescale(1).format("v")`, nil, "1.5d")
	expectRun(t, `out = (1.23000d).rescale(2.0).format("v")`, nil, "1.23d") // lossless float spelling of the scale
	expectError(t, `out = (1.55d).rescale(1)`, nil, "(rescale) 1.55 has non-zero digits past scale 1")
	expectError(t, `out = (-1.55d).rescale(0)`, nil, "has non-zero digits past scale 0")

	// raising cells
	expectError(t, `out = (1d).round(2, "bank")`, nil, `unknown rounding mode "bank", expected one of: ceiling, floor, down, up, half_down, half_up, half_even`)
	expectError(t, `out = (1d).round(2, "HALF_EVEN")`, nil, "unknown rounding mode")       // lowercase only
	expectError(t, `out = (1d).round(2, "ROUND_HALF_EVEN")`, nil, "unknown rounding mode") // not Python's constant values
	expectError(t, `out = (1d).round(2, 3)`, nil, "argument mode expects type string, got int")
	expectError(t, `out = (1d).round(2)`, nil, "(round) expected (n, mode), got 1 argument")
	expectError(t, `out = (1d).round_half_even()`, nil, "(round_half_even) expected (n), got 0 arguments")
	expectError(t, `out = (1d).round(20, "up")`, nil, "places must be between -38 and 19")
	expectError(t, `out = (1d).round(-39, "up")`, nil, "places must be between -38 and 19")
	expectError(t, `out = (1d).rescale(20)`, nil, "scale must be between 0 and 19")
	expectError(t, `out = (1d).rescale(-1)`, nil, "scale must be between 0 and 19")
	// a fractional scale or place count raises rather than silently truncating, as every count-shaped argument does
	expectError(t, `out = (1.23456d).rescale(2.5)`, nil, "must be a whole number")
	expectError(t, `out = (1.23456d).round(2.5, "up")`, nil, "must be a whole number")
	expectError(t, `out = (1.23456d).round_half_even(2.5)`, nil, "must be a whole number")
	// the mode-suffixed families and trunc are gone, not deprecated
	expectError(t, `out = (1.5d).trunc(0)`, nil, "type decimal has no method trunc")
	expectError(t, `out = (1.5d).round_bank(0)`, nil, "type decimal has no method round_bank")
	expectError(t, `out = (1.5d).round_half_away_from_zero(0)`, nil, "type decimal has no method round_half_away_from_zero")
	expectError(t, `out = (1.5d).rescale_bank(0)`, nil, "type decimal has no method rescale_bank")
	expectError(t, `out = (1.5d).div_round_bank(1d, 0)`, nil, "type decimal has no method div_round_bank")

	// other grids: a multiple (cash rounding) and a count of significant digits
	expectRun(t, `out = (2.37d).round_to_multiple(0.05d, "half_up").format("v")`, nil, "2.35d")
	expectRun(t, `out = (183.47d).round_to_multiple(10, "ceiling").format("v")`, nil, "190d")
	expectRun(t, `out = (1.09875d).round_significant(5, "half_even").format("v")`, nil, "1.0988d")
	expectRun(t, `out = (9.99d).round_significant(2, "half_up").format("v")`, nil, "10.0d") // the carry adds a digit no scale can drop
	expectRun(t, `out = (1.5d).round_significant(5, "half_up").format("v")`, nil, "1.5d")   // already shorter: unchanged
	expectError(t, `out = (2.37d).round_to_multiple(0, "half_up")`, nil, "the multiple must be positive, got 0")
	expectError(t, `out = (2.37d).round_to_multiple(-0.05d, "half_up")`, nil, "the multiple must be positive")
	expectError(t, `out = (1d).round_significant(0, "half_up")`, nil, "argument digits must be positive, got 0")

	// --- arithmetic straight to a scale: <op>_round(..., scale, mode) ---------------------------------------
	//
	// One rounding decision against the exact result, landing on EXACTLY the given scale. The other operands are
	// decimal or int — the domain the `/` and `*` operators accept — and float is refused as it is there.
	expectRun(t, `out = []; for m in `+decimalModes+` { out = out + [(7d).div_round(3d, 2, m).format("v")] }`, nil,
		ARR{"2.34d", "2.33d", "2.33d", "2.34d", "2.33d", "2.33d", "2.33d"})
	expectRun(t, `out = []; for m in `+decimalModes+` { out = out + [(1.005d).mul_round(1d, 2, m).format("v")] }`, nil,
		ARR{"1.01d", "1.00d", "1.00d", "1.01d", "1.00d", "1.01d", "1.00d"})
	expectRun(t, `out = []; for m in `+decimalModes+` { out = out + [(2d).sqrt_round(4, m).format("v")] }`, nil,
		ARR{"1.4143d", "1.4142d", "1.4142d", "1.4143d", "1.4142d", "1.4142d", "1.4142d"})
	// the scale is the difference that always shows against composing `/` with round: `/` keeps an exact
	// quotient at its ideal scale (10/4 is 2.5), div_round lands on the asked-for one
	expectRun(t, `out = (10d).div_round(4d, 2, "half_even").format("v")`, nil, "2.50d")
	expectRun(t, `out = (10d / 4d).format("v")`, nil, "2.5d")
	expectRun(t, `out = (10d).div_round(4, 2, "half_even").format("v")`, nil, "2.50d")
	expectRun(t, `out = (10d).mul_round(4, 2, "half_even").format("v")`, nil, "40.00d")
	// percentages: the division by a hundred is a move of the point, and there is one rounding
	expectRun(t, `out = (100.00d).mul_percent_round(7.5d, 2, "half_even").format("v")`, nil, "7.50d")
	expectRun(t, `out = (0.335d).mul_percent_round(10, 3, "half_up").format("v")`, nil, "0.034d")
	// fused x*b + c and x*b / c: the intermediate is held exactly, so 10637.345 is a genuine tie
	expectRun(t, `out = (250000.00d).mul_add_round(0.0425d, 12.345d, 2, "half_even").format("v")`, nil, "10637.34d")
	expectRun(t, `out = (250000.00d).mul_add_round(0.0425d, 12.345d, 2, "half_up").format("v")`, nil, "10637.35d")
	expectRun(t, `out = (1119.32d).mul_div_round(25.12d, 204.20d, 2, "half_up").format("v")`, nil, "137.69d")
	expectRun(t, `out = (1000d).mul_div_round(31, 365, 2, "half_up").format("v")`, nil, "84.93d") // a day count
	// powers and roots
	expectRun(t, `out = (1.000164383561643836d).pow_round(3650, 19, "half_up")`, nil, dec128.FromString("1.8220289545384488980"))
	expectRun(t, `out = (2d).pow_round(-2, 4, "half_up").format("v")`, nil, "0.2500d")
	expectRun(t, `out = (1.126825d).nth_root_round(12, 10, "half_up")`, nil, dec128.FromString("1.0099999977"))
	expectRun(t, `out = (1.06d).pow_rational_round(5, 12, 19, "half_up")`, nil, dec128.FromString("1.0245758393924285985"))
	expectRun(t, `out = (-8d).pow_rational_round(2, 6, 0, "half_up")`, nil, dec128.FromString("-2")) // 2/6 reduces to 1/3 first
	// the transcendentals: faithfully rounded, and log10/log2 of an exact power of the base are exact
	expectRun(t, `out = (1d).exp_round(10, "half_even")`, nil, dec128.FromString("2.7182818285"))
	expectRun(t, `out = (0.06d).ln_round(10, "half_even")`, nil, dec128.FromString("-2.8134107168"))
	expectRun(t, `out = (1000d).log10_round(4, "half_even").format("v")`, nil, "3.0000d")
	expectRun(t, `out = (8d).log2_round(2, "down").format("v")`, nil, "3.00d")

	// raising cells
	expectError(t, `out = (1d).div_round(0d, 2, "up")`, nil, "division_by_zero")
	expectError(t, `out = (1d).mul_div_round(1, 0, 2, "up")`, nil, "division_by_zero")
	expectError(t, `out = (0d).pow_round(-1, 4, "half_up")`, nil, "division_by_zero")
	expectError(t, `out = (-2d).sqrt_round(2, "half_even")`, nil, "(sqrt_round) square root of negative number")
	expectError(t, `out = (0d).ln_round(4, "half_even")`, nil, "(ln_round) argument outside the domain of the function")
	expectError(t, `out = (-4d).nth_root_round(2, 2, "half_up")`, nil, "(nth_root_round) argument outside the domain of the function")
	expectError(t, `out = (4d).nth_root_round(0, 2, "half_up")`, nil, "argument degree must be positive, got 0")
	expectError(t, `out = (4d).nth_root_round(16385, 2, "half_up")`, nil, "degree must be at most 16384, got 16385")
	expectError(t, `out = (4d).pow_rational_round(1, 0, 2, "half_up")`, nil, "argument denominator must be positive, got 0")
	expectError(t, `out = (1d).div_round(3.0, 2, "up")`, nil, "argument first expects type decimal or int, got float")
	expectError(t, `out = (1d).div_round(3d, 2)`, nil, "(div_round) expected (y, n, mode), got 2 arguments")
	expectError(t, `out = (1d).mul_div_round(3d, 2, 2)`, nil, "(mul_div_round) expected (b, c, n, mode), got 3 arguments")
	expectError(t, `out = (1d).sqrt_round(2)`, nil, "(sqrt_round) expected (n, mode), got 1 argument")
	expectError(t, `out = (1d).div_round(3d, 20, "up")`, nil, "(div_round) scale must be between 0 and 19")
	expectError(t, `out = (1d).div_round(3d, 2, "bank")`, nil, `(div_round) unknown rounding mode "bank"`)
	expectError(t, `out = decimal("99999999999999999999999999999999999999").round(19, "half_even")`, nil, "overflow")

	// --- exact helpers: quo_rem, scale_by_pow10, copy_sign, clamp -------------------------------------------
	//
	// quo_rem truncates the quotient toward zero, as Python's divmod on Decimal does; q*y + r == x exactly
	expectRun(t, `out = (-7.5d).quo_rem(2)`, nil, ARR{dec128.FromString("-3"), dec128.FromString("-1.5")})
	expectRun(t, `out = (7.25d).quo_rem(0.5d)`, nil, ARR{dec128.FromString("14"), dec128.FromString("0.25")})
	expectRun(t, `q, r := (17d).quo_rem(5); out = [q, r]`, nil, ARR{dec128.FromString("3"), dec128.FromString("2")})
	expectError(t, `out = (1d).quo_rem(0)`, nil, "division_by_zero")
	expectRun(t, `out = (5.25d).scale_by_pow10(-2).format("v")`, nil, "0.0525d")
	expectRun(t, `out = (1.5d).scale_by_pow10(3).format("v")`, nil, "1500d")
	expectError(t, `out = (1d).scale_by_pow10(60)`, nil, "(scale_by_pow10) overflow")
	expectError(t, `out = (1d).scale_by_pow10(-60)`, nil, "(scale_by_pow10) underflow")
	expectRun(t, `out = [(1.5d).copy_sign(-2), (-1.5d).copy_sign(0d), (0d).copy_sign(-1d)]`, nil,
		ARR{dec128.FromString("-1.5"), dec128.FromString("1.5"), dec128.FromString("0")})
	expectRun(t, `out = [(1.5d).clamp(0, 2.00d).format("v"), (3d).clamp(0, 2.00d).format("v"), (-1d).clamp(0, 2).format("v")]`, nil,
		ARR{"1.5d", "2.00d", "0d"})
	expectError(t, `out = (1d).clamp(2, 0)`, nil, "(clamp) lower bound 2 is above upper bound 0")

	// --- shape: is_integer, significant_digits, integer_digits, can_fit -------------------------------------
	expectRun(t, `out = [(5d).is_integer(), (1.000d).is_integer(), (1.5d).is_integer(), (0d).is_integer()]`, nil,
		ARR{true, true, false, true})
	expectRun(t, `out = [(1.50d).significant_digits(), (0.05d).significant_digits(), (0d).significant_digits()]`, nil, ARR{3, 1, 0})
	expectRun(t, `out = [(-123.45d).integer_digits(), (0.99d).integer_digits()]`, nil, ARR{3, 0})
	// NUMERIC(p, s): trailing zeros are not places the column has to hold
	expectRun(t, `out = [(1.50d).can_fit(3, 1), (123.45d).can_fit(5, 2), (123.456d).can_fit(5, 2), (1234.5d).can_fit(5, 2)]`, nil,
		ARR{true, true, false, false})
	expectError(t, `out = (1d).can_fit(2, 3)`, nil, "scale must be between 0 and the precision 2")
	expectError(t, `out = (1d).can_fit(0, 0)`, nil, "precision must be between 1 and 255")

	// --- allocating: the shares always sum to EXACTLY the amount ------------------------------------------
	d := func(s string) dec128.Dec128 { return dec128.FromString(s) }
	expectRun(t, `out = (1000.00d).allocate_equal(7, 2)`, nil,
		ARR{d("142.86"), d("142.86"), d("142.86"), d("142.86"), d("142.86"), d("142.85"), d("142.85")})
	expectRun(t, `out = (0.05d).allocate_equal(3, 2)`, nil, ARR{d("0.02"), d("0.02"), d("0.01")})
	expectRun(t, `out = (1000.00d).allocate_equal_residual(7, 2, -1, "half_up")`, nil,
		ARR{d("142.86"), d("142.86"), d("142.86"), d("142.86"), d("142.86"), d("142.86"), d("142.84")})
	expectRun(t, `out = (1000.00d).allocate_equal_residual(7, 2, 0, "half_up")`, nil,
		ARR{d("142.84"), d("142.86"), d("142.86"), d("142.86"), d("142.86"), d("142.86"), d("142.86")})
	expectRun(t, `out = (100.00d).allocate([1, 1, 1], 2)`, nil, ARR{d("33.34"), d("33.33"), d("33.33")})
	expectRun(t, `out = (100.00d).allocate([50, 30.5d, 19.5d], 2).map(func(x) { return x.format("v") })`, nil,
		ARR{"50.00d", "30.50d", "19.50d"})
	expectRun(t, `out = (100.00d).allocate_residual([1, 1, 1], 2, -1, "half_up")`, nil, ARR{d("33.33"), d("33.33"), d("33.34")})
	expectRun(t, `out = (1000.00d).allocate_equal(7, 2).sum() == 1000.00d`, nil, true)
	// the shares are a fresh, mutable array
	expectRun(t, `a := (1d).allocate_equal(2, 1); a[0] = 0d; out = a`, nil, ARR{d("0"), d("0.5")})

	expectError(t, `out = (1.005d).allocate_equal(3, 2)`, nil, "(allocate_equal) scale 2 is below the amount's own scale 3; round the amount first")
	expectError(t, `out = (1d).allocate_equal(0, 2)`, nil, "argument count must be positive, got 0")
	expectError(t, `out = (1d).allocate_equal(5000000000, 2)`, nil, "past the 4294967296 limit")
	expectError(t, `out = (1000.00d).allocate_equal_residual(7, 2, 7, "half_up")`, nil, "(allocate_equal_residual) 7 out of range [0, 6]")
	expectError(t, `out = (1000.00d).allocate_equal_residual(7, 2, -8, "half_up")`, nil, "(allocate_equal_residual) -8 out of range [0, 6]")
	expectError(t, `out = (1000.00d).allocate_equal_residual(7, 2, 0, "bank")`, nil, "unknown rounding mode")
	// the old spellings are gone: decimal has no split and no split_residual
	expectError(t, `out = (1d).split(2, 2)`, nil, "invalid_method")
	expectError(t, `out = (1d).split_residual(2, 2, -1, "half_up")`, nil, "invalid_method")
	expectError(t, `out = (100d).allocate([1, -1], 2)`, nil, "(allocate) ratio at index 1 is negative")
	expectError(t, `out = (100d).allocate([0, 0], 2)`, nil, "(allocate) ratios must not all be zero")
	expectError(t, `out = (100d).allocate([], 2)`, nil, "(allocate) ratios must not be empty")
	expectError(t, `out = (100d).allocate([1.5], 2)`, nil, "argument ratios expects type decimal or int, got float")
	expectError(t, `out = (100d).allocate(3, 2)`, nil, "argument ratios expects type array, got int")
	expectError(t, `out = (100d).allocate_residual([1, 1], 2, 2, "up")`, nil, "(allocate_residual) 2 out of range [0, 1]")

	// --- rendering: the scale is part of the value, on EVERY path ------------------------------------------
	//
	// string(), the string() member, f-strings, the default format verb, the 'v' repr and json.encode all agree.
	// '!' is the trimmed reading; canonical() is its value-level counterpart.
	expectRun(t, `out = (1.500d).string()`, nil, "1.500")
	expectRun(t, `out = string(1.500d)`, nil, "1.500")
	expectRun(t, `out = f"{1.500d}"`, nil, "1.500")
	expectRun(t, `out = (1.500d).format()`, nil, "1.500")
	expectRun(t, `out = (1.500d).format("s")`, nil, "1.500")
	expectRun(t, `out = (1.500d).format("v")`, nil, "1.500d")
	expectRun(t, `out = f"{[1.50d, 2d]}"`, nil, "[1.50d, 2d]")

	expectRun(t, `out = f"{1.500d:!}"`, nil, "1.5")
	expectRun(t, `out = (1.500d).format("!")`, nil, "1.5")
	expectRun(t, `out = (1.500d).format("!s")`, nil, "1.5")
	expectRun(t, `out = (1.500d).canonical().string()`, nil, "1.5")

	// '!' is refused where a precision already governs the digits
	expectError(t, `out = (1.500d).format(".2!f")`, nil, "does not support format spec")
	expectError(t, `out = (1.500d).format("!%")`, nil, "does not support format spec")
	expectError(t, `out = (1.500d).format("!e")`, nil, "does not support format spec")

	// the precision-driven verbs are untouched by the change
	expectRun(t, `out = (1.500d).format(".2f")`, nil, "1.50")
	expectRun(t, `out = (0.125d).format(".1%")`, nil, "12.5%")
	expectRun(t, `out = (1234.5d).format(",.2f")`, nil, "1,234.50")
	// a precision past the 19-place ceiling pads with zeros (exact) instead of silently stopping at 19
	expectRun(t, `out = (1d).format(".25f")`, nil, "1.0000000000000000000000000")
	expectRun(t, `out = (1.5d).format(".21%")`, nil, "150.000000000000000000000%")
	expectRun(t, `out = (2d/3d).format(".21f")`, nil, "0.666666666666666666600")

	// --- pow ------------------------------------------------------------------------------------------------
	//
	// An integer exponent; a negative one is the reciprocal. Before dec128 v1.1.2 this was unusable — a power
	// whose exact result exceeded 19 places answered NaN, which made compound interest impossible.
	expectRun(t, `out = (2d).pow(10)`, nil, dec128.FromString("1024"))
	expectRun(t, `out = (1.50d).pow(2).format("s")`, nil, "2.2500") // scale multiplies: scale(base) x n
	expectRun(t, `out = (2d).pow(-1)`, nil, dec128.FromString("0.5"))
	expectRun(t, `out = (2d).pow(-3)`, nil, dec128.FromString("0.125"))
	expectRun(t, `out = (-2d).pow(3)`, nil, dec128.FromString("-8"))
	expectRun(t, `out = (-2d).pow(2)`, nil, dec128.FromString("4"))
	expectRun(t, `out = (2d).pow(0)`, nil, dec128.FromString("1"))
	expectRun(t, `out = (0d).pow(0)`, nil, dec128.FromString("1"))
	expectRun(t, `out = (3d).pow(-2)`, nil, dec128.FromString("0.1111111111111111111"))
	expectRun(t, `out = (2d).pow(2.0)`, nil, dec128.FromString("4")) // lossless spelling of the exponent
	expectRun(t, `out = (1.00416667d).pow(360)`, nil, dec128.FromString("4.4677496530564605163"))
	// the whole point: a monthly-compounded loan payment, which v1.0.20 could not compute at all
	expectRun(t, `out = ((250000.00d) * (0.00416667d) * (1.00416667d).pow(360)).format("s")`, nil, "4653.9096117251905848629")

	expectError(t, `out = (0d).pow(-1)`, nil, "division_by_zero")
	expectError(t, `out = (10d).pow(39)`, nil, "overflow")
	expectError(t, `out = (2d).pow(1000)`, nil, "overflow")
	expectError(t, `out = (2d).pow(2.5)`, nil, "must be a whole number")
	expectError(t, `out = (2d).pow()`, nil, "(pow) expected (exponent), got 0 arguments")
	expectError(t, `out = (2d).pow("x")`, nil, "expects type int, got string")
}

func TestRune(t *testing.T) {
	expectRun(t, `out = 'a'`, nil, 'a')
	expectRun(t, `out = 'あ'`, nil, rune(12354))
	expectRun(t, `out = 'Æ'`, nil, rune(198))

	// an octet escape rune is spelled \udcNN (or \U0000DCNN), and renders back to that spelling
	expectRun(t, `out = '\udcff'`, nil, rune(0xDCFF))
	expectRun(t, `out = '\U0000DC80'`, nil, rune(0xDC80))
	expectRun(t, `out = '\udcff' == "\xff"[0]`, nil, true) // the escape a string reads for the octet
	expectRun(t, `out = '\udcff'.byte()`, nil, byte(0xFF))
	expectRun(t, `out = '\udcff'.is_utf8()`, nil, false)
	expectRun(t, `out = '\udcab'.format("v")`, nil, `'\udcab'`)
	expectRun(t, `out = '\udcab'.format("q")`, nil, `'\udcab'`)
	expectRun(t, `out = ['\udc80'].format("v")`, nil, `['\udc80']`)
	expectRun(t, `out = '\xff'.format("q")`, nil, `'ÿ'`) // U+00FF is a symbol: rendered as one
	// the escape-rune spelling is for rune and runes literals only; every other surrogate is refused everywhere
	for src, want := range map[string]string{
		`out = "\udcff"`:  `\udcff is an octet escape: write \xff in a string literal`,
		`out = b"\udcff"`: "escape sequence is invalid Unicode code point",
		`out = '\ud800'`:  "escape sequence is invalid Unicode code point",
		`out = '\ude00'`:  "escape sequence is invalid Unicode code point",
		`out = '\udc7f'`:  "escape sequence is invalid Unicode code point",
	} {
		_, err := kavun.NewScript([]byte(src)).Compile()
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), want), "%s: %s", src, err.Error())
	}
	// every escape's render reads back as the same escape
	for r := rune(0xDC80); r <= 0xDCFF; r++ {
		render := fmt.Sprintf(`'\u%04x'`, r)
		expectRun(t, fmt.Sprintf(`out = rune(%d).format("v")`, r), nil, render)
		expectRun(t, fmt.Sprintf(`out = rune(%d).format("q")`, r), nil, render)
		expectRun(t, fmt.Sprintf(`out = %s.int()`, render), nil, int64(r))
	}

	// rune + rune is deliberately undefined — "the sum of two code points" corresponds to nothing
	// real (unlike byte + byte's wraparound-counter reading, since rune isn't a ring).
	expectError(t, `out = '0' + '9'`, nil, "invalid_binary_operator: rune + rune")
	// rune owns rune + int / rune - int (offset, stays rune) — int declines and reflects here.
	expectRun(t, `out = '0' + 9`, nil, rune(57)) // '0' is 48 in ASCII; 48 + 9 = 57 = '9'
	expectRun(t, `out = '9' - 4`, nil, rune(53)) // '9' is 57 in ASCII; 57 - 4 = 53 = '5'
	expectRun(t, `out = '0' == '0'`, nil, true)
	expectRun(t, `out = '0' != '0'`, nil, false)
	expectRun(t, `out = '2' < '4'`, nil, true)
	expectRun(t, `out = '2' > '4'`, nil, false)
	expectRun(t, `out = '2' <= '4'`, nil, true)
	expectRun(t, `out = '2' >= '4'`, nil, false)
	expectRun(t, `out = '4' < '4'`, nil, false)
	expectRun(t, `out = '4' > '4'`, nil, false)
	expectRun(t, `out = '4' <= '4'`, nil, true)
	expectRun(t, `out = '4' >= '4'`, nil, true)

	v := core.RuneValue('A')
	s, _ := v.AsString()
	require.Equal(t, "A", s)
	v = core.RuneValue('A')
	require.Equal(t, "'A'", v.String())

	v = core.RuneValue('0')
	expectRun(t, fmt.Sprintf(`out = '0' == %s`, v.String()), nil, true)
	v = core.RuneValue('A')
	expectRun(t, fmt.Sprintf(`out = 'A' == %s`, v.String()), nil, true)
	v = core.RuneValue('₴')
	expectRun(t, fmt.Sprintf(`out = '₴' == %s`, v.String()), nil, true)
	v = core.RuneValue('\'')
	expectRun(t, fmt.Sprintf(`out = '\'' == %s`, v.String()), nil, true)

	expectRun(t, `out = '4' + 4`, nil, rune(56)) // '4' is 52 in ASCII; 52 + 4 = 56 = '8'
	expectRun(t, `out = '4' + "4"`, nil, "44")
	expectError(t, `'4' - "4"`, nil, "invalid_binary_operator: rune - string")

	expectRun(t, `out = '4'.rune()`, nil, '4')
	expectError(t, `out = '4'.bool()`, nil, "invalid_method: type rune has no method bool") // int is the gateway
	expectRun(t, `out = '4'.int().bool()`, nil, true)
	expectRun(t, `out = '4'.int()`, nil, 52)
	expectRun(t, `out = '4'.string()`, nil, "4")
	expectRun(t, `out = '4'.format()`, nil, "4")
	expectRun(t, `out = '4'.format("v")`, nil, "'4'")
}

func TestString(t *testing.T) {
	expectRun(t, `out = "Hello World!"`, nil, "Hello World!")
	expectRun(t, `out = "Hello" + " " + "World!"`, nil, "Hello World!")

	expectRun(t, `out = "Hello" == "Hello"`, nil, true)
	expectRun(t, `out = "Hello" == "World"`, nil, false)
	expectRun(t, `out = "Hello" != "Hello"`, nil, false)
	expectRun(t, `out = "Hello" != "World"`, nil, true)

	expectRun(t, `out = "Hello" > "World"`, nil, false)
	expectRun(t, `out = "World" < "Hello"`, nil, false)
	expectRun(t, `out = "Hello" < "World"`, nil, true)
	expectRun(t, `out = "World" > "Hello"`, nil, true)
	expectRun(t, `out = "Hello" >= "World"`, nil, false)
	expectRun(t, `out = "Hello" <= "World"`, nil, true)
	expectRun(t, `out = "Hello" >= "Hello"`, nil, true)
	expectRun(t, `out = "World" <= "World"`, nil, true)
	expectRun(t, `out = "el" in "Hello"`, nil, true)
	expectRun(t, `out = "Hello".contains("el")`, nil, true)
	expectRun(t, `out = 'e' in "Hello"`, nil, true)
	expectRun(t, `out = "Hello".contains('e')`, nil, true)
	expectRun(t, `out = "z" in "Hello"`, nil, false)
	expectRun(t, `out = "Hello".contains("z")`, nil, false)
	expectRun(t, `out = "z" not in "Hello"`, nil, true)
	// `in` is contains's operator spelling: the same reading of an undecodable octet on both sides. It used to
	// answer false for an escape operand because the operand was re-encoded with U+FFFD in place of the escape.
	expectRun(t, `s := b"a\xffb".string(); out = s.contains(b"\xff".string())`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); out = b"\xff".string() in s`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); out = s[1] in s`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); out = s.contains(s[1])`, nil, true)
	expectRun(t, `out = b"\xe2\x82".string() in "€"`, nil, false)
	expectRun(t, `out = "€".contains(b"\xe2\x82".string())`, nil, false)
	expectRun(t, `out = bytes([0xa9]) in "é"`, nil, false)
	expectRun(t, `out = "" in "é"`, nil, true)
	// + is concat's operator spelling on every operand class, an escape included: an escape rune or a runes operand
	// contributes its octet (never U+FFFD); remove removes whole symbols — never the octets of an escape inside a
	// multi-octet symbol — and - is not defined on text
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = "x" + e`, nil, "x\xff")
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = "x" + runes([e])`, nil, "x\xff")
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = ("x" + runes([e])) == "x".concat(runes([e]))`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = s.remove(e)`, nil, "ab")
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = s.remove(runes([e]))`, nil, "ab")
	expectError(t, `s := b"a\xffb".string(); e := s[1]; s - runes([e])`, nil, "invalid_binary_operator: string - runes: - is not defined on a collection — use remove")
	expectRun(t, `out = "x€".remove(b"\xe2\x82".string())`, nil, "x€")
	expectRun(t, `out = "x€".remove(bytes([0xe2, 0x82]))`, nil, "x€")
	expectRun(t, `out = "x€".remove(runes(b"\xe2\x82".string()))`, nil, "x€")
	expectRun(t, `out = "abcab".remove("ab")`, nil, "c")
	expectRun(t, `out = "aaa".remove("aa")`, nil, "a") // leftmost, non-overlapping
	expectRun(t, `out = "ab".remove("")`, nil, "ab")

	// an undecodable octet is one symbol, its escape, on both sides of a match: it matches itself only, never a
	// continuation octet inside a valid symbol, and a truncated sequence is its octets, not a prefix of the symbol
	expectRun(t, `s := b"a\xffb".string(); out = s.has_prefix(b"a\xff".string())`, nil, true)
	expectRun(t, `s := b"ab\xff".string(); out = s.has_suffix(s[2])`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); out = s.has_suffix(s[1])`, nil, false)
	expectRun(t, `s := b"a\xffb".string(); out = s.remove_prefix(b"a\xff".string())`, nil, "b")
	expectRun(t, `s := b"a\xffb".string(); out = s.remove_suffix(s[1], 'b')`, nil, "a\xff")
	expectRun(t, `s := b"a\xffb".string(); out = s.remove_suffix(s[1], 'b').len()`, nil, 2)
	expectRun(t, `out = "é".has_prefix(b"\xc3".string())`, nil, false)
	expectRun(t, `out = "é".has_suffix(b"\xa9".string())`, nil, false)
	expectRun(t, `out = "é".has_suffix(bytes([0xa9]))`, nil, false)
	expectRun(t, `out = "€".has_prefix(b"\xe2\x82".string())`, nil, false)
	expectRun(t, `out = "€x".remove_prefix("€").len()`, nil, 1)
	expectRun(t, `out = b"\xe2\x82".string().last().int()`, nil, 0xDC82)
	expectRun(t, `out = b"a\xe2\x82".string().first()`, nil, 'a')
	expectRun(t, `out = "�".first().int()`, nil, 0xFFFD)
	expectRun(t, `out = "abc".remove_prefix("")`, nil, "abc")
	expectRun(t, `out = "abc".has_prefix("")`, nil, true)
	expectRun(t, `out = "abc".has_prefix("x", "ab", "abc", "abcd")`, nil, true)
	expectRun(t, `out = "abcd".remove_prefix("a", "abc", "ab")`, nil, "d")
	expectRun(t, `out = "é".count("é", "x")`, nil, 1)
	expectRun(t, `out = "ééé".count("éé")`, nil, 1)
	expectRun(t, `out = b"a\xff\xffb".string().count(b"\xff".string())`, nil, 2)
	expectRun(t, `out = "abab".count("ab", "aba")`, nil, 1)
	expectRun(t, `out = "abab".count("")`, nil, 0)
	expectRun(t, `out = b"a\xffb".string().contains(b"\xffb".string(), "zz")`, nil, true)
	expectRun(t, `out = "€".count(b"\xe2\x82".string())`, nil, 0)
	expectRun(t, `out = "x€x€".count(bytes([0xe2, 0x82]), "x")`, nil, 2)
	expectRun(t, `r := runes([b"\xe2"[0], b"\x82"[0], b"\xa9"[0]].map(o => o.int() + 0xDC00)); out = ["₩".contains(r), r in "₩", "₩₩".count(r)]`, nil, ARR{false, false, 0})
	// index/index_last answer SYMBOL offsets; an escape needle is one symbol, a partial symbol never matches
	expectRun(t, `s := "€a" + bytes([0xff]) + "a€"; out = [s.index("a"), s.index_last("a"), s.index(s[2]), s.index_last("€"), s.index("x", -1)]`, nil, ARR{1, 3, 2, 4, -1})
	expectRun(t, `out = ["x€x".index(b"\xe2\x82".string(), -1), "x€x".index(bytes([0xe2, 0x82]), -1), "ab€ab".index_last("ab"), "é€".index(b"\xa9".string(), -1)]`, nil, ARR{-1, -1, 3, -1})
	expectRun(t, `s := "aé" + bytes([0xff]) + "é"; out = [s.index(bytes([0xff])), s.index(b"\xff".string() + "é"), s.index(97), s.index(b'a'), s.index_last('é')]`, nil, ARR{2, 2, 0, 0, 3})
	expectRun(t, `r := runes([b"\xe2"[0], b"\x82"[0], b"\xa9"[0]].map(o => o.int() + 0xDC00)); out = ["₩₩".index(r, -1), "₩₩".index_last(r, -1)]`, nil, ARR{-1, -1})
	// replace matches whole symbols — an escape old matches only itself, never octets inside a symbol — and builds
	// text, so the replacement joins octets with its neighbors (a string is its octets)
	expectRun(t, `s := "a" + bytes([0xff]) + "b" + bytes([0xff]); out = [s.replace(s[1], "-"), s.replace(b"\xffb".string(), "-")]`, nil, ARR{"a-b-", "a-\xff"})
	expectRun(t, `out = ["x€x".replace(b"\xe2\x82".string(), "-"), "é".replace(bytes([0xa9]), "x"), "ééé".replace("éé", "x"), "abc".replace("", "x")]`, nil, ARR{"x€x", "é", "xé", "abc"})
	expectRun(t, `r := runes([b"\xe2"[0], b"\x82"[0], b"\xa9"[0]].map(o => o.int() + 0xDC00)); out = "₩x₩".replace(r, "-")`, nil, "₩x₩")
	expectRun(t, `f := func(s, o, n) { r := s.replace(o, n); return [r, r.len()] }; out = f(b"\xe2X\xa9".string(), "X", b"\x82".string())`, nil, ARR{"₩", 1})
	expectRun(t, `f := func(s, o, n) { return s.replace(o, n).len() }; out = f("aaa", 'a', "€")`, nil, 3)
	// a pad builds text, so an escape fill joins octets with the receiver's edge (a string is its octets): the
	// length is the text's own count, not the requested width. The calls go through a function so the optimizer
	// cannot fold them into a constant, which would recount the text and hide a wrong count
	expectRun(t, `out = b"\xe2\x82".string().pad_end(3, b"\xa9".string()[0])`, nil, "₩")
	expectRun(t, `f := func(s, n, e) { return s.pad_end(n, e).len() }; out = f(b"\xe2\x82".string(), 3, b"\xa9".string()[0])`, nil, 1)
	expectRun(t, `f := func(s, n, e) { return s.pad_start(n, e).len() }; out = f(b"\x82\xa9".string(), 3, b"\xe2".string()[0])`, nil, 1)
	expectRun(t, `f := func(s, n, e) { return s.pad_end(n, e).len() }; out = f(b"\xe2".string(), 3, b"\xe2".string()[0])`, nil, 3)
	expectRun(t, `f := func(s, n, e) { return s.pad_end(n, e).len() }; out = f("ab", 4, '€')`, nil, 4)
	// a runes run whose escapes spell a symbol as text ("₩") can never occur in a string: it never matches
	expectRun(t, `r := runes([b"\xe2"[0], b"\x82"[0], b"\xa9"[0]].map(o => o.int() + 0xDC00)); out = "₩x".has_prefix(r)`, nil, false)

	// index operator — s[i] yields the i-th SYMBOL as a rune; the result type
	// is rune even on ASCII, never a byte
	str := "abcdef"
	strStr := `"abcdef"`
	strLen := 6
	for idx := range strLen {
		expectRun(t, fmt.Sprintf("out = %s[%d]", strStr, idx), nil, rune(str[idx]))
		expectRun(t, fmt.Sprintf("out = %s[0 + %d]", strStr, idx), nil, rune(str[idx]))
		expectRun(t, fmt.Sprintf("out = %s[1 + %d - 1]", strStr, idx), nil, rune(str[idx]))
		expectRun(t, fmt.Sprintf("idx = %d; out = %s[idx]", idx, strStr), nil, rune(str[idx]))
		expectRun(t, fmt.Sprintf("out = %s[%d]", strStr, -idx-1), nil, rune(str[strLen-idx-1]))
	}

	expectError(t, fmt.Sprintf("%s[%d]", strStr, -strLen-1), nil, "index_out_of_bounds")
	expectError(t, fmt.Sprintf("%s[%d]", strStr, strLen), nil, "index_out_of_bounds")
	expectRun(t, fmt.Sprintf("out = %s[%d]", strStr, -2), nil, rune(str[strLen-2]))

	// multibyte: indexing counts symbols, not bytes
	expectRun(t, `out = "héllo"[1]`, nil, 'é')
	expectRun(t, `out = "héllo"[2]`, nil, 'l')
	expectRun(t, `out = "héllo"[-1]`, nil, 'o')
	expectRun(t, `out = "héllo".len()`, nil, 5)
	expectRun(t, `out = len("héllo")`, nil, 5)
	expectError(t, `out = "héllo"[5]`, nil, "index_out_of_bounds")

	// slice operator
	for low := 0; low <= strLen; low++ {
		expectRun(t, fmt.Sprintf("out = %s[%d:%d]", strStr, low, low), nil, "")
		for high := low; high <= strLen; high++ {
			expectRun(t, fmt.Sprintf("out = %s[%d:%d]", strStr, low, high), nil, str[low:high])
			expectRun(t, fmt.Sprintf("out = %s[0 + %d : 0 + %d]", strStr, low, high), nil, str[low:high])
			expectRun(t, fmt.Sprintf("out = %s[1 + %d - 1 : 1 + %d - 1]", strStr, low, high), nil, str[low:high])
			expectRun(t, fmt.Sprintf("out = %s[:%d]", strStr, high), nil, str[:high])
			expectRun(t, fmt.Sprintf("out = %s[%d:]", strStr, low), nil, str[low:])
		}
	}

	expectRun(t, fmt.Sprintf("out = %s[:]", strStr), nil, str[:])
	expectRun(t, fmt.Sprintf("out = %s[:]", strStr), nil, str)
	expectRun(t, fmt.Sprintf("out = %s[%d:]", strStr, -1), nil, str[strLen-1:])
	expectError(t, fmt.Sprintf("out = %s[:%d]", strStr, strLen+1), nil, "index_out_of_bounds: (slice) end 7 out of range [-6, 6] for length 6")
	expectRun(t, fmt.Sprintf("out = %s[:?%d]", strStr, strLen+1), nil, str)
	expectRun(t, fmt.Sprintf("out = %s[%d:%d]", strStr, 2, 2), nil, "")
	expectRun(t, fmt.Sprintf("out = %s[:%d]", strStr, -1), nil, str[:strLen-1])
	expectRun(t, fmt.Sprintf("out = %s[%d:%d]", strStr, 0, -1), nil, str[:strLen-1])
	expectRun(t, fmt.Sprintf("out = %s[%d:%d]", strStr, -3, -1), nil, str[strLen-3:strLen-1])
	expectRun(t, fmt.Sprintf("out = %s[%d:%d]", strStr, 1, -1), nil, str[1:strLen-1])
	expectError(t, fmt.Sprintf("out = %s[%d:%d]", strStr, 2, 1), nil, "index_out_of_bounds: (slice) start 2 is after end 1")
	expectRun(t, fmt.Sprintf("out = %s[%d:?%d]", strStr, 2, 1), nil, "")
	expectError(t, fmt.Sprintf("out = %s[%d:%d]", strStr, 10, 20), nil, "index_out_of_bounds: (slice) start 10 out of range")
	expectRun(t, fmt.Sprintf("out = %s[?%d:?%d]", strStr, 10, 20), nil, "")
	expectError(t, fmt.Sprintf("out = %s[%d:%d]", strStr, -100, 100), nil, "index_out_of_bounds: (slice) start -100 out of range")
	expectRun(t, fmt.Sprintf("out = %s[?%d:?%d]", strStr, -100, 100), nil, str)
	expectRun(t, fmt.Sprintf("out = %s[1:5:2]", strStr), nil, "bd")
	expectError(t, fmt.Sprintf("out = %s[1:5:-1]", strStr), nil, "index_out_of_bounds: (slice) start 1 is before end 5 for step -1")
	expectRun(t, fmt.Sprintf("out = %s[1:?5:-1]", strStr), nil, "")
	expectRun(t, fmt.Sprintf("out = %s[5:1:-1]", strStr), nil, "fedc")
	expectRun(t, fmt.Sprintf("out = %s[0:%d:2]", strStr, strLen), nil, "ace")
	expectRun(t, fmt.Sprintf("out = %s[::-1]", strStr), nil, "fedcba")
	expectError(t, fmt.Sprintf("out = %s[::0]", strStr), nil, "step cannot be zero")

	// No implicit stringification: '+' never silently converts an unrelated type to string, even
	// when string is lhs — this is the exact typo'd-'+' footgun the type/operator redesign rejects.
	// 'rune' is the one legitimate scalar exception (a rune is genuinely a piece of text, not an
	// unrelated type being coerced) — see docs/types.md's "Sequence/text" section.
	expectError(t, `out = "foo" + 1`, nil, "invalid_binary_operator: string + int")
	expectError(t, `out = "foo" + 1.0`, nil, "invalid_binary_operator: string + float")
	expectError(t, `out = "foo" + 1.5`, nil, "invalid_binary_operator: string + float")
	expectError(t, `out = "foo" + true`, nil, "invalid_binary_operator: string + bool")
	expectRun(t, `out = "foo" + 'X'`, nil, "fooX")
	expectError(t, `out = "foo" + error(5)`, nil, "invalid_binary_operator: string + error")
	// string has no reading for an array, and an array answers no + with a left operand that is not an array:
	// it raises (concat refuses the array too, with the hint to spread it)
	expectError(t, `out = "foo" + [100, 101]`, nil, "invalid_binary_operator: string + array")
	expectError(t, `out = "foo"; out += ["x"]`, nil, "invalid_binary_operator: string + array")
	expectRun(t, `out = "foo"; out += "x"; out += 'y'`, nil, "fooxy")
	// also works with "+=" operator
	expectError(t, `out = "foo"; out += 1.5`, nil, "invalid_binary_operator: string + float")

	// int + string is a vm error in both directions — no implicit stringification either way
	expectError(t, `1 + "foo"`, nil, "invalid_binary_operator: int + string")

	// '-' is not defined on a string: removal is the member remove, every occurrence of the run
	for _, operand := range []string{`"bar"`, `"foo"`, `""`, `'o'`, `runes("an")`, `b'o'`, `bytes("f")`, `byte(200)`,
		`1`, `1.5`, `true`, `[1]`, `["o"]`, `range(0, 2)`, `dict({a: 1})`, `{a: 1}`, `func(x) { return x }`} {
		expectError(t, `out = "foobar" - `+operand, nil, "invalid_binary_operator: string - ")
		expectError(t, `out = "foobar" - `+operand, nil, ": - is not defined on a collection — use remove")
		expectError(t, `s := "foobar"; s -= `+operand, nil, ": - is not defined on a collection — use remove")
	}
	expectError(t, `out = "foobar" - undefined`, nil, "invalid_binary_operator: string - undefined: undefined has no value") // an undefined operand raises before any reading
	expectError(t, `out = "foobar" - error("x")`, nil, "invalid_binary_operator")
	expectRun(t, `out = "foo".remove("bar")`, nil, "foo") // "bar" isn't a substring of "foo"
	expectRun(t, `out = "foobar".remove("bar")`, nil, "foo")
	expectRun(t, `out = "foofoofoo".remove("foo")`, nil, "")
	expectRun(t, `out = "foo".remove('o')`, nil, "f")
	expectRun(t, `out = "foobar".remove(runes("oa"))`, nil, "foobar") // "oa" isn't a contiguous substring
	expectRun(t, `out = "banana".remove(runes("an"))`, nil, "ba")
	expectRun(t, `out = "foo".remove(b'o')`, nil, "f")
	expectRun(t, `out = "foo".remove(bytes("f"))`, nil, "oo")
	expectRun(t, `out = "a\xc8b".remove(byte(200))`, nil, "ab") // a high octet is its escape, as bytes([200]) reads
	expectRun(t, `out = "a\xc8b".remove(byte(200)) == "a\xc8b".remove(bytes([200]))`, nil, true)
	// no reflected direction either
	expectError(t, `out = 'f' - "foo"`, nil, "invalid_binary_operator: rune - string")

	// an undefined operand raises through every operator except ==/!=, string concatenation included
	expectError(t, `out = "foo" + undefined`, nil, "invalid_binary_operator: string + undefined: undefined has no value")
	expectRun(t, `u := undefined; out = f"foo{u}"`, nil, "fooundefined") // an f-string formats its parts: no operator meets undefined

	v := core.NewStringValue("abc")
	s, _ := v.AsString()
	require.Equal(t, "abc", s)
	v = core.NewStringValue("abc")
	require.Equal(t, `"abc"`, v.String())

	v = core.NewStringValue("")
	expectRun(t, fmt.Sprintf(`out = "" == %s`, v.String()), nil, true)
	v = core.NewStringValue("hello")
	expectRun(t, fmt.Sprintf(`out = "hello" == %s`, v.String()), nil, true)
	v = core.NewStringValue("hello \"world\"")
	expectRun(t, fmt.Sprintf(`out = "hello \"world\"" == %s`, v.String()), nil, true)
	v = core.NewStringValue("123₴")
	expectRun(t, fmt.Sprintf(`out = "123₴" == %s`, v.String()), nil, true)

	expectRun(t, `out = "".is_empty()`, nil, true)
	expectRun(t, `out = "abcd".is_empty()`, nil, false)
	expectRun(t, `out = "abcd".len()`, nil, 4)
	expectRun(t, `out = "Abcd".lower()`, nil, "abcd")
	expectRun(t, `out = "Abcd".upper()`, nil, "ABCD")
	expectRun(t, `out = "abcd ".trim()`, nil, "abcd")
	expectRun(t, `out = "abcd".trim('a', 'd')`, nil, "bc")            // the set form is variadic ELEMENTS
	expectError(t, `"abcd".trim("ad")`, nil, "invalid_argument_type") // a run points at remove_prefix/remove_suffix
	expectRun(t, `out = "".reverse()`, nil, "")
	expectRun(t, `out = "a".reverse()`, nil, "a")
	expectRun(t, `out = "hello".reverse()`, nil, "olleh")
	expectRun(t, `out = "їЇґҐ".reverse()`, nil, "ҐґЇї")
	expectRun(t, `out = "こんにちは".reverse()`, nil, "はちにんこ")

	expectRun(t, `out = "abc".string()`, nil, "abc")
	expectRun(t, `out = "abc".array()`, nil, ARR{int64('a'), int64('b'), int64('c')})
	expectRun(t, `out = "abc".array().string()`, nil, "abc")

	// regression: a multibyte string with TRAILING content used to panic the
	// Go host — the byte offset was used as a rune index, so the test input
	// must be multibyte-then-more ("hé" alone cannot reproduce it)
	expectRun(t, `out = "héllo".array()`, nil, ARR{int64('h'), int64('é'), int64('l'), int64('l'), int64('o')})
	expectRun(t, `out = "héllo".array().string()`, nil, "héllo")
	expectRun(t, `out = "héllo".runes().string()`, nil, "héllo")
	expectRun(t, `out = "héllo".runes().len()`, nil, 5)
	// same defect class in the map conversions: keys must be rune ordinals,
	// not byte offsets ("héllo" byte offsets are 0,1,3,4,5 — key "4" was 'l')
	expectError(t, `out = "héllo".dict()`, nil, "invalid_method: type string has no method dict") // elements are never entries
	expectError(t, `out = "héllo".record()`, nil, "invalid_method: type string has no method record")
	expectRun(t, `out = "true".bool()`, nil, true)
	expectRun(t, `out = "false".bool()`, nil, false)
	expectError(t, `out = "abc".bool()`, nil, "conversion: cannot convert string to bool")
	expectRun(t, `out = "abc".bool(false)`, nil, false)
	expectRun(t, `out = "true".bool().string()`, nil, "true")
	expectRun(t, `out = "abc".bytes()`, nil, core.NewBytesValue([]byte{'a', 'b', 'c'}, false))
	expectRun(t, `out = "abc".bytes().string()`, nil, "abc")
	expectRun(t, `out = "1.2".float()`, nil, 1.2)
	expectRun(t, `out = "1.2".float().string()`, nil, "1.2")
	expectError(t, `out = "12".byte()`, nil, "invalid_method: type string has no method byte") // text parses into numerics only
	expectRun(t, `out = "12".int().byte()`, nil, byte(12))
	expectRun(t, `out = "12".int()`, nil, 12)
	expectRun(t, `out = "12".float().string()`, nil, "12")
	expectError(t, `out = "abc".int()`, nil, "conversion: cannot convert string to int")
	expectRun(t, `out = "abc".int(0)`, nil, 0)
	expectError(t, `out = "abc".record()`, nil, "invalid_method") // elements are never entries
	expectError(t, `out = "abc".dict()`, nil, "invalid_method")
	expectRun(t, `out = "abc".format()`, nil, "abc")
	expectRun(t, `out = "abc".format("v")`, nil, `"abc"`)

	expectRun(t, `out = " їЇґҐ ".trim()`, nil, "їЇґҐ")
	expectRun(t, `out = "їЇґҐ".upper()`, nil, "ЇЇҐҐ")
	expectRun(t, `out = "їЇґҐ".lower()`, nil, "їїґґ")
	expectRun(t, `out = "こんにちはさ"[1]`, nil, 'ん')     // symbol index, never a byte
	expectRun(t, `out = "こんにちはさ"[1:2]`, nil, "ん")   // symbol slice — can never split a rune
	expectRun(t, `out = "こんにちはさ"[0:3]`, nil, "こんに") // symbol slice, not byte slice

	expectRun(t, `out = len("")`, nil, 0)
	expectRun(t, `out = len("hello")`, nil, 5)
	expectRun(t, `out = len("їЇґҐ")`, nil, 4)   // symbol length, never bytes
	expectRun(t, `out = len("こんにちはさ")`, nil, 6) // symbol length; octet count is .bytes().len()

	expectRun(t, `out = "hello".keep_if(x => x > 'e')`, nil, "hllo")
	expectRun(t, `out = "hello".keep_if((i, x) => i > 2)`, nil, "lo")
	expectRun(t, `out = "hello".count_if(x => x > 'e')`, nil, 4)
	expectRun(t, `out = "hello".count_if((i, x) => i > 2)`, nil, 2)
	expectRun(t, `out = "hello".all(x => x > 'a')`, nil, true)
	expectRun(t, `out = "hello".all(x => x > 'e')`, nil, false)
	expectRun(t, `out = "hello".all((i, x) => i < 5)`, nil, true)
	expectRun(t, `out = "hello".all((i, x) => i < 3)`, nil, false)
	expectRun(t, `out = "hello".any(x => x == 'e')`, nil, true)
	expectRun(t, `out = "hello".any(x => x == 'z')`, nil, false)
	expectRun(t, `out = "hello".any((i, x) => i == 1 && x == 'e')`, nil, true)
	expectRun(t, `out = "hello".any((i, x) => i == 1 && x == 'z')`, nil, false)
	expectRun(t, `out = "hello".index_if(x => x == 'l')`, nil, 2)
	expectRun(t, `out = "hello".index_if(x => x == 'z')`, nil, core.Undefined)
	expectRun(t, `out = "hello".index_if((i, x) => i == 3)`, nil, 3)
	expectRun(t, `out = "hello".index_if((i, x) => i > 100)`, nil, core.Undefined)
	expectRun(t, `out = "".index_if(x => true)`, nil, core.Undefined)
	expectError(t, `"x".index()`, nil, "wrong_num_arguments: (index) expected (x[, default]), got 0 arguments")
	expectRun(t, `out = "  x".index_if(c => !c.is_space())`, nil, 2) // the explicit test
	expectRun(t, `out = " ".index_if(c => !c.is_space())`, nil, core.Undefined)
	expectRun(t, `out = "x".index('x')`, nil, 0)      // element reading
	expectRun(t, `out = "hello".index("ll")`, nil, 2) // run reading, symbol offsets
	expectRun(t, `out = "hello".index_last('l')`, nil, 3)
	expectError(t, `out = "x".index_if(func() { return true })`, nil, "invalid_argument_type: (index_if) argument first expects type f/1 or f/2")
	expectRun(t, `
out = ""
ignored := "hello".for_each(func(r) {
	out += r.string()
	return r != 'l'
})
`, nil, "hello") // full pass — the falsy return no longer stops the loop
	expectRun(t, `
out = 0
ignored := "abc".for_each(func(i, r) {
	out += i + r.int()
	return true
})
`, nil, 297)
	// an undecodable octet reaches the callback as its escape, as `for c in s` and s[i] give it — never U+FFFD
	expectRun(t, `out = []; b"a\xffb".string().for_each(func(r) { out.push_in_place(r.int()) })`, nil, ARR{97, 0xDCFF, 98})
	expectRun(t, `out = []; b"a\xffb".string().for_each(func(i, r) { out.push_in_place(i) })`, nil, ARR{0, 1, 2})
}

func TestRunes(t *testing.T) {
	expectRun(t, `out = u"Hello World!"`, nil, []rune("Hello World!"))

	// u"…": every escape but \udcNN writes octets, and each run of octets decodes as one text; \udcNN inserts
	// that escape rune between the runs, never fused with its neighbors
	expectRun(t, `out = u"\xc3\xa9".len()`, nil, int64(1))
	expectRun(t, `out = u"\udcc3\udca9".len()`, nil, int64(2))
	expectRun(t, `out = u"\xc3\udca9".len()`, nil, int64(2))
	expectRun(t, `out = u"\xff" == u"\udcff"`, nil, true)
	expectRun(t, `out = u"a\udcffb".bytes()`, nil, []byte{'a', 0xFF, 'b'})
	expectRun(t, `out = u"\udcc3\udca9".format("v")`, nil, `u"\udcc3\udca9"`)
	expectRun(t, `out = u"\xc3\xa9".format("v")`, nil, `u"é"`)
	expectRun(t, `out = bytes([0xE2, 0x82]).runes().format("v")`, nil, `u"\udce2\udc82"`)
	// the static pool keeps distinct literals distinct: escapes are not U+FFFD, and adjacent escapes are not the
	// symbol their octets spell
	expectRun(t, `a := u"\udcc3"; b := u"\udcff"; c := u"�"; out = [a == b, a == c, int(b[0]), int(c[0])]`,
		nil, ARR{false, false, int64(0xDCFF), int64(0xFFFD)})
	expectRun(t, `a := u"\udcc3\udca9"; b := u"é"; out = [a == b, a.len(), b.len()]`, nil, ARR{false, int64(2), int64(1)})
	expectRun(t, `out = u"é\n\udcff".format("q")`, nil, `"é\n\xff"`) // q is the string-literal render of the text
	// a value holding adjacent escapes whose octets would spell a symbol re-reads, from its render, as itself
	expectRun(t, `out = u"\udcc3\udca9" == bytes([0xC3]).runes() + bytes([0xA9]).runes()`, nil, true)
	expectRun(t, `out = u"\udcc3\udca9" == u"é"`, nil, false)
	for _, src := range []string{`out = u"\udc7f"`, `out = u"\ud800"`, `out = u"a\ude00"`} { // not an escape rune
		_, err := kavun.NewScript([]byte(src)).Compile()
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), "escape sequence is invalid Unicode code point"), "%s: %s", src, err.Error())
	}
	expectRun(t, `out = u"Hello" + u" " + "World!"`, nil, []rune("Hello World!"))

	// the RECEIVER — the left operand — decides the result type; content order still
	// respects which side was written first
	expectRun(t, `out = "World!" + u"Hello "`, nil, "World!Hello ")
	expectRun(t, `out = u"Hello " + "World!"`, nil, []rune("Hello World!"))
	// escapes stay symbols through the operators: + is concat (no fusing across the seam, no U+FFFD), in is
	// contains; remove removes whole symbols
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = u"x" + runes([e])`, nil, []rune{'x', 0xDCFF})
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = u"x" + e`, nil, []rune{'x', 0xDCFF})
	expectRun(t, `out = b"\xe2\x82".string().runes() + b"\xa9".string()`, nil, []rune{0xDCE2, 0xDC82, 0xDCA9})
	expectRun(t, `out = b"\xe2\x82".string().runes() + bytes([0xa9])`, nil, []rune{0xDCE2, 0xDC82, 0xDCA9})
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; r := s.runes(); out = (r + runes([e])) == r.concat(runes([e]))`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = s.runes().remove(runes([e]))`, nil, []rune("ab"))
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = s.runes().remove(e)`, nil, []rune("ab"))
	expectError(t, `s := b"a\xffb".string(); e := s[1]; s.runes() - e`, nil, "invalid_binary_operator: runes - rune: - is not defined on a collection — use remove")
	expectRun(t, `out = u"x€".remove(b"\xe2\x82".string())`, nil, []rune("x€"))
	expectRun(t, `out = u"x€".remove(bytes([0xe2, 0x82]))`, nil, []rune("x€"))
	expectRun(t, `out = u"aaa".remove("aa")`, nil, []rune("a"))
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = runes([e]) in s.runes()`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = e in s.runes()`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = b"\xff".string() in s.runes()`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = bytes([0xff]) in s.runes()`, nil, true)
	expectRun(t, `out = b"\xe2\x82".string() in "€".runes()`, nil, false)
	expectRun(t, `out = "" in u"é"`, nil, true)
	// runes(x) is total on text: an undecodable octet becomes its escape, as .runes() answers
	expectRun(t, `out = runes(b"a\xffb")`, nil, []rune{'a', 0xDCFF, 'b'})
	expectRun(t, `out = runes(b"a\xffb") == b"a\xffb".runes()`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = runes(e)`, nil, []rune{0xDCFF})
	expectRun(t, `out = runes("cd") + bytes("ab")`, nil, []rune("cdab")) // valid UTF-8 decodes
	expectRun(t, `out = "cd" > u"ab"`, nil, true)
	expectRun(t, `out = u"ab" > "cd"`, nil, false)

	// a scalar on the left takes the sequence's type
	expectRun(t, `out = 'A' + runes("bc")`, nil, []rune("Abc"))
	expectRun(t, `out = runes("bc") + 'A'`, nil, []rune("bcA"))
	// an octet is a symbol in ASCII; beyond it, no symbol exists to add
	expectRun(t, `out = b'A' + runes("bc")`, nil, []rune("Abc"))
	expectRun(t, `out = runes("bc") + b'A'`, nil, []rune("bcA"))
	expectRun(t, `out = runes("bc") + byte(200)`, nil, []rune{'b', 'c', 0xDCC8}) // a high octet: its escape
	expectRun(t, `out = (runes("bc") + byte(200)) == (runes("bc") + bytes([200]))`, nil, true)
	expectRun(t, `out = byte(200) + runes("bc")`, nil, []rune{0xDCC8, 'b', 'c'})
	// '-' is not defined on runes: removal is the member remove
	for _, operand := range []string{`"an"`, `'a'`, `b'o'`, `bytes("f")`, `runes("an")`, `1`, `[1]`, `range(0, 2)`, `dict({a: 1})`} {
		expectError(t, `out = runes("banana") - `+operand, nil, "invalid_binary_operator: runes - ")
		expectError(t, `out = u"banana" - `+operand, nil, "invalid_binary_operator: immutable-runes - ")
		expectError(t, `r := runes("banana"); r -= `+operand, nil, ": - is not defined on a collection — use remove")
	}
	expectError(t, `out = runes("banana") - undefined`, nil, "invalid_binary_operator: runes - undefined: undefined has no value")
	expectRun(t, `out = u"banana".remove("an")`, nil, []rune("ba"))
	expectRun(t, `out = u"foo".remove(b'o')`, nil, []rune("f"))
	expectRun(t, `out = u"foo".remove(bytes("f"))`, nil, []rune("oo"))

	// removal: an element argument removes every equal symbol, a run every occurrence
	expectRun(t, `out = runes("banana").remove('a')`, nil, []rune("bnn"))
	expectRun(t, `out = runes("banana").remove(runes("an"))`, nil, []rune("ba"))
	expectRun(t, `out = runes("abc").remove("b")`, nil, []rune("ac"))

	expectRun(t, `out = u"Hello" == "Hello"`, nil, true)
	expectRun(t, `out = u"Hello" == u"Hello"`, nil, true)
	expectRun(t, `out = u"Hello" == u"World"`, nil, false)
	expectRun(t, `out = u"Hello" != u"Hello"`, nil, false)
	expectRun(t, `out = u"Hello" != u"World"`, nil, true)

	expectRun(t, `out = u"Hello" > u"World"`, nil, false)
	expectRun(t, `out = u"World" < u"Hello"`, nil, false)
	expectRun(t, `out = u"Hello" < u"World"`, nil, true)
	expectRun(t, `out = u"World" > u"Hello"`, nil, true)
	expectRun(t, `out = u"Hello" >= u"World"`, nil, false)
	expectRun(t, `out = u"Hello" <= u"World"`, nil, true)
	expectRun(t, `out = u"Hello" >= u"Hello"`, nil, true)
	expectRun(t, `out = u"World" <= u"World"`, nil, true)
	expectRun(t, `out = u"el" in u"Hello"`, nil, true)
	expectRun(t, `out = runes("Hello").contains(u"el")`, nil, true)
	expectRun(t, `out = 'e' in u"Hello"`, nil, true)
	expectRun(t, `out = runes("Hello").contains('e')`, nil, true)
	expectRun(t, `out = runes("z") in u"Hello"`, nil, false)
	expectRun(t, `out = runes("Hello").contains(u"z")`, nil, false)
	expectRun(t, `out = runes("z") not in u"Hello"`, nil, true)

	expectRun(t, `out = runes("").is_empty()`, nil, true)
	expectRun(t, `out = runes("abcd").is_empty()`, nil, false)
	expectRun(t, `out = runes("abcd").len()`, nil, 4)
	expectRun(t, `out = runes("abcd").first()`, nil, 'a')
	expectRun(t, `out = runes("abcd").last()`, nil, 'd')
	expectRun(t, `out = runes("Abcd").lower()`, nil, []rune("abcd"))
	expectRun(t, `out = runes("Abcd").upper()`, nil, []rune("ABCD"))
	expectRun(t, `out = runes("abcd ").trim()`, nil, []rune("abcd"))
	expectRun(t, `out = runes("abcd").trim('a', 'd')`, nil, []rune("bc")) // the set form is variadic ELEMENTS
	expectError(t, `runes("abcd").trim("ad")`, nil, "invalid_argument_type")
	expectRun(t, `out = runes("").reverse()`, nil, []rune(""))
	expectRun(t, `out = runes("hello").reverse()`, nil, []rune("olleh"))
	expectRun(t, `out = u"hello".reverse()`, nil, []rune("olleh"))
	expectRun(t, `out = u"їЇґҐ".reverse()`, nil, []rune("ҐґЇї"))
	expectRun(t, `out = u"こんにちは".reverse()`, nil, []rune("はちにんこ"))

	expectRun(t, `out = runes("abc").string()`, nil, "abc")
	expectRun(t, `out = runes("abc").array()`, nil, ARR{'a', 'b', 'c'})
	expectRun(t, `out = runes("abc").array().string()`, nil, "abc")
	expectRun(t, `out = runes("true").bool()`, nil, true)
	expectRun(t, `out = runes("false").bool()`, nil, false)
	expectError(t, `out = runes("abc").bool()`, nil, "conversion: cannot convert runes to bool")
	expectRun(t, `out = runes("abc").bool(false)`, nil, false)
	expectRun(t, `out = runes("true").bool().string()`, nil, "true")
	expectRun(t, `out = runes("abc").bytes()`, nil, core.NewBytesValue([]byte{'a', 'b', 'c'}, false))
	expectRun(t, `out = runes("abc").bytes().string()`, nil, "abc")
	expectRun(t, `out = runes("1.2").float()`, nil, 1.2)
	expectRun(t, `out = runes("1.2").float().string()`, nil, "1.2")
	expectRun(t, `out = runes("12").int()`, nil, 12)
	expectRun(t, `out = runes("12").float().string()`, nil, "12")
	expectError(t, `out = runes("abc").int()`, nil, "conversion: cannot convert runes to int")
	expectRun(t, `out = runes("abc").int(0)`, nil, 0)
	expectError(t, `out = runes("abc").record()`, nil, "invalid_method") // elements are never entries
	expectError(t, `out = runes("abc").dict()`, nil, "invalid_method")

	expectRun(t, `out = runes(" їЇґҐ ").trim()`, nil, []rune("їЇґҐ"))
	expectRun(t, `out = u" їЇґҐ ".trim()`, nil, []rune("їЇґҐ"))

	expectRun(t, `out = u"їЇґҐ".upper()`, nil, []rune("ЇЇҐҐ"))
	expectRun(t, `out = u"їЇґҐ".lower()`, nil, []rune("їїґґ"))
	expectRun(t, `out = u"їЇґҐ"[1]`, nil, 'Ї')
	expectRun(t, `out = u"їЇґҐ"[-1]`, nil, 'Ґ')
	expectRun(t, `out = u"їЇґҐ"[-2]`, nil, 'ґ')
	expectRun(t, `out = u"їЇґҐ"[1:2]`, nil, []rune("Ї"))
	expectRun(t, `out = u"їЇґҐ"[1:3]`, nil, []rune("Їґ"))
	expectRun(t, `out = u"їЇґҐ"[:-1]`, nil, []rune("їЇґ"))
	expectRun(t, `out = u"їЇґҐ"[1:-1]`, nil, []rune("Їґ"))
	expectRun(t, `out = u"їЇґҐ"[-3:-1]`, nil, []rune("Їґ"))
	expectError(t, `out = u"їЇґҐ"[10:20]`, nil, "index_out_of_bounds: (slice) start 10 out of range [-4, 4] for length 4")
	expectRun(t, `out = u"їЇґҐ"[?10:?20]`, nil, []rune(""))
	expectRun(t, `out = u"їЇґҐ"[1:4:2]`, nil, []rune("ЇҐ"))
	expectError(t, `out = u"їЇґҐ"[1:4:-1]`, nil, "index_out_of_bounds: (slice) start 1 is before end 4 for step -1")
	expectRun(t, `out = u"їЇґҐ"[?1:4:-1]`, nil, []rune(""))
	expectRun(t, `out = u"їЇґҐ"[3:0:-1]`, nil, []rune("ҐґЇ"))
	expectRun(t, `out = u"їЇґҐ"[0:4:2]`, nil, []rune("їґ"))
	expectRun(t, `out = u"їЇґҐ"[::-1]`, nil, []rune("ҐґЇї"))
	expectError(t, `out = u"їЇґҐ"[::0]`, nil, "step cannot be zero")
	expectRun(t, `out = u"こんにちはさ"[1]`, nil, 'ん')
	expectRun(t, `out = u"こんにちはさ"[1:2]`, nil, []rune("ん"))
	expectRun(t, `out = u"こんにちはさ"[1:3]`, nil, []rune("んに"))
	expectRun(t, `out = u"こんにちはさ"[-2:]`, nil, []rune("はさ"))
	expectError(t, `out = u"こんにちはさ"[-7]`, nil, "index_out_of_bounds")

	expectRun(t, `out = len(u"")`, nil, 0)
	expectRun(t, `out = len(u"hello")`, nil, 5)
	expectRun(t, `out = len(u"їЇґҐ")`, nil, 4)
	expectRun(t, `out = len(u"こんにちはさ")`, nil, 6)

	expectRun(t, `out = runes("abc").format()`, nil, "abc")
	expectRun(t, `out = runes("abc").format("v")`, nil, `u"abc"`)

	expectRun(t, `out = u"hello".sort()`, nil, []rune("ehllo"))
	expectRun(t, `out = u"".dedup()`, nil, []rune(""))
	expectRun(t, `out = u"aabbccd".dedup()`, nil, []rune("abcd"))
	expectRun(t, `out = u"abc".dedup()`, nil, []rune("abc"))
	expectRun(t, `out = u"aaaa".dedup()`, nil, []rune("a"))
	expectRun(t, `out = u"abab".dedup()`, nil, []rune("abab"))
	expectRun(t, `out = u"hello".sort().dedup()`, nil, []rune("ehlo"))
	expectRun(t, `out = u"їЇїЇ".dedup()`, nil, []rune("їЇїЇ"))
	expectRun(t, `out = u"їїЇЇ".dedup()`, nil, []rune("їЇ"))
	expectRun(t, `out = u"".unique()`, nil, []rune(""))
	expectRun(t, `out = u"abc".unique()`, nil, []rune("abc"))
	expectRun(t, `out = u"hello".unique()`, nil, []rune("helo"))
	expectRun(t, `out = u"abab".unique()`, nil, []rune("ab"))
	expectRun(t, `out = u"їЇїЇ".unique()`, nil, []rune("їЇ"))
	expectRun(t, `out = u"".chunk(2)`, nil, ARR{})
	expectRun(t, `out = u"hello".chunk(2)`, nil, ARR{[]rune("he"), []rune("ll"), []rune("o")})
	expectRun(t, `out = u"hello".chunk(10)`, nil, ARR{[]rune("hello")})
	expectRun(t, `out = u"hello".keep_if(x => x > 'e')`, nil, []rune("hllo"))
	expectRun(t, `out = u"hello".keep_if((i, x) => i > 2)`, nil, []rune("lo"))
	expectRun(t, `out = u"hello".count_if(x => x > 'e')`, nil, 4)
	expectRun(t, `out = u"hello".count_if((i, x) => i > 2)`, nil, 2)
	expectRun(t, `out = u"hello".all(x => x > 'a')`, nil, true)
	expectRun(t, `out = u"hello".all(x => x > 'e')`, nil, false)
	expectRun(t, `out = u"hello".all((i, x) => i < 5)`, nil, true)
	expectRun(t, `out = u"hello".all((i, x) => i < 3)`, nil, false)
	expectRun(t, `out = u"hello".any(x => x == 'e')`, nil, true)
	expectRun(t, `out = u"hello".any(x => x == 'z')`, nil, false)
	expectRun(t, `out = u"hello".any((i, x) => i == 1 && x == 'e')`, nil, true)
	expectRun(t, `out = u"hello".any((i, x) => i == 1 && x == 'z')`, nil, false)
	expectRun(t, `out = u"hello".index_if(x => x == 'l')`, nil, 2)
	expectRun(t, `out = u"hello".index_if(x => x == 'z')`, nil, core.Undefined)
	expectRun(t, `out = u"hello".index_if((i, x) => i == 3)`, nil, 3)
	expectRun(t, `out = u"hello".index_if((i, x) => i > 100)`, nil, core.Undefined)
	expectRun(t, `out = u"".index_if(x => true)`, nil, core.Undefined)
	expectError(t, `u"x".index()`, nil, "wrong_num_arguments")
	expectRun(t, `out = u"héllo".index(u"ll")`, nil, 2) // run reading, rune offsets
	expectRun(t, `out = u"héllo".index('é')`, nil, 1)   // element reading
	expectError(t, `out = u"x".index_if(func() { return true })`, nil, "invalid_argument_type: (index_if) argument first expects type f/1 or f/2")
	expectRun(t, `out = u"hello".min()`, nil, 'e')
	expectRun(t, `out = u"hello".max()`, nil, 'o')
	expectRun(t, `
out = ""
ignored := u"hello".for_each(func(r) {
	out += r.string()
	return r != 'l'
})
`, nil, "hello") // full pass — the falsy return no longer stops the loop
	expectRun(t, `
out = 0
ignored := u"abc".for_each(func(i, r) {
	out += i + r.int()
	return true
})
`, nil, 297)
}

func TestRunesMutability(t *testing.T) {
	// index assignment
	expectRun(t, `r := runes("hello"); r[0] = 'H'; out = r`, nil, []rune("Hello"))
	expectRun(t, `r := runes("hello"); r[-2] = '!'; out = r`, nil, []rune("hel!o"))
	expectRun(t, `r := runes("hello"); r[0] = 0x41; out = r`, nil, []rune("Aello"))

	// concat
	expectRun(t, `r := runes("ab"); r2 := r.concat('c'); out = r2`, nil, []rune("abc"))
	expectRun(t, `r := runes("ab"); r2 := r.concat('c', 'd'); out = r2`, nil, []rune("abcd"))
	expectRun(t, `r := runes("ab"); r2 := r.concat(runes("cd")); out = r2`, nil, []rune("abcd"))
	expectRun(t, `r := runes("ab"); r2 := r.concat('c'); out = r`, nil, []rune("ab"))

	// sum/avg are gone: they widened rune to int against the type's own
	// arithmetic; reduce or .array() covers the checksum case
	expectError(t, `out = runes("abc").sum()`, nil, "invalid_method")
	expectError(t, `out = runes("abc").avg()`, nil, "invalid_method")
	expectRun(t, `out = runes("abc").reduce(0, func(acc, r) { return acc + r.int() })`, nil, 97+98+99)
	expectError(t, `out = runes("").avg()`, nil, "invalid_method")
	// map is strictly 1:1 and answers the RECEIVER'S type — a runes receiver
	// answers runes, and a sequence or undefined callback result raises
	expectRun(t, `out = runes("abc").map(func(r) { return (r.int() + 1).rune() })`, nil, []rune("bcd"))
	expectRun(t, `out = runes("abc").map(func(i, r) { return (r.int() + i).rune() })`, nil, []rune("ace"))
	expectError(t, `runes("abc").map(func(i, r) { return [i, r] })`, nil, "invalid_argument_type") // an array is not text content
	expectError(t, `runes("abc").map(func(r) { return u"xx" })`, nil, "invalid_value")             // a text run is flat_map's
	expectRun(t, `out = runes("abc").reduce(0, func(acc, r) { return acc + r.int() })`, nil, int64('a'+'b'+'c'))
	expectRun(t, `out = runes("abc").reduce("", func(acc, i, r) { return acc + i.string() + r.string() })`, nil, "0a1b2c")

	// type names
	expectRun(t, `out = type_name(runes("abc"))`, nil, "runes")
	expectRun(t, `out = type_name(freeze(runes("abc")))`, nil, "immutable-runes")

	// immutable rejects writes
	expectError(t, `r := freeze(runes("abc")); r[0] = 'X'`, nil, "not_assignable: type immutable-runes does not support assignment via indexing or field access")

	// slice always produces a fresh independent buffer, so it is mutable regardless of the source's
	// mutability — same convention as copy() (see below)
	expectRun(t, `out = type_name(freeze(runes("abcd"))[1:3])`, nil, "runes")
	// a stepped slice is a fresh independent buffer too, so it is mutable
	expectRun(t, `out = type_name(freeze(runes("abcd"))[::-1])`, nil, "runes")
	// slice_view() is the explicit opt-in for sharing, so it propagates immutability
	expectRun(t, `out = type_name(freeze(runes("abcd")).slice_view(1, 3))`, nil, "immutable-runes")
	// slice of mutable stays mutable
	expectRun(t, `out = type_name(runes("abcd")[1:3])`, nil, "runes")

	// copy of immutable yields mutable
	expectRun(t, `r := freeze(runes("abc")); c := copy(r); c[0] = 'X'; out = c`, nil, []rune("Xbc"))

	// concat on immutable returns a fresh mutable value (does not mutate source)
	expectRun(t, `r := freeze(runes("ab")); r2 := r.concat('c'); r2[0] = 'X'; out = r2`, nil, []rune("Xbc"))
	expectRun(t, `r := freeze(runes("ab")); r2 := r.concat('c'); out = type_name(r2)`, nil, "runes")

	// invalid assignment values
	expectError(t, `r := runes("abc"); r[0] = "xy"`, nil, "invalid_index_type: (index assign value) expected rune, got string")
	expectError(t, `r := runes("abc"); r[10] = 'X'`, nil, "index_out_of_bounds: (index assign) 10 out of range [0, 3]")
}

func TestError(t *testing.T) {
	expectError(t, `out = error()`, nil, "wrong_num_arguments: (error) expected (payload[, fatal]), got 0 arguments")
	expectRun(t, `out = error(1)`, nil, errorObject(1))
	expectRun(t, `out = error(1).value()`, nil, 1)
	expectRun(t, `out = error("some error")`, nil, errorObject("some error"))
	expectRun(t, `out = error("some" + " error")`, nil, errorObject("some error"))
	expectRun(t, `out = func() { return error(5) }()`, nil, errorObject(5))
	// an argument that is already an error is NEVER re-wrapped: error(err) answers err itself, so a bare
	// error(err) can no longer add an unlabelled layer or relabel a caught runtime error's kind to "user".
	// An annotated chain is spelled with a payload that names the cause: error({msg: ..., cause: err}).
	expectRun(t, `out = error(error("foo"))`, nil, errorObject("foo"))
	expectRun(t, `e := error("foo"); out = error(e) == e`, nil, true)
	expectRun(t, `out = type_name(error(error("foo")).value())`, nil, "string")
	expectRun(t, `out = error(error("foo")).kind()`, nil, "user")
	// ...including the severity form, which keeps the payload and kind and changes only the flag —
	// exactly the operation raise(err, fatal) already performed. The flag has no script-side reader: a caught
	// error is recoverable by construction, so the only way to observe it is that raising bypasses recover().
	expectError(t, `
f := func() { defer func(){ _ = recover() }(); raise(error(error("foo"), true)) }
f()
`, Opts().Skip2ndPass(), "foo")
	expectRun(t, `out = error(error("foo"), true).kind()`, nil, "user")
	expectRun(t, `out = type_name(error(error("foo"), true).value())`, nil, "string")
	expectRun(t, `e := error("foo"); out = error(e, false) == e`, nil, true)
	// a caught RUNTIME error keeps its own kind()/is_runtime() through the constructor
	expectRun(t, `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
c := try(func(){ return (1).len() })
out = [error(c).kind(), error(c).is_runtime(), error(c, true).kind(), error(c, true).is_runtime()]`,
		nil, ARR{"invalid_method", true, "invalid_method", true})
	// the annotated-chain spelling still nests deliberately, through the payload
	expectRun(t, `out = error({msg: "outer", cause: error("inner")}).value().cause.value()`, nil, "inner")
	expectRun(t, `out = error("some error")`, nil, errorObject("some error"))
	expectRun(t, `out = error("some error").value()`, nil, "some error")
	expectRun(t, `out = error("some error").string()`, nil, "some error")
	// runes() is a text conversion, so it is total: an undecodable octet rides as its escape, never U+FFFD
	expectRun(t, `s := b"a\xffb".string(); out = error(s).runes().array().map(func(r) { return r.int() })`, nil, ARR{97, 0xDCFF, 98})
	expectRun(t, `s := b"a\xffb".string(); out = error(s).runes() == error(s).string().runes()`, nil, true)
	expectRun(t, `out = error("some error").format()`, nil, "some error")
	expectRun(t, `out = error("some error").format("v")`, nil, `error("some error")`)

	// Category predicates. There is no is_system(): a system error is always fatal, so it never reaches a script.
	// There is no is_fatal() either — a caught error is recoverable by construction, so the flag only ever reads
	// back what the script itself set; the host reads it from RuntimeError.Fatal.
	expectRun(t, `out = [error("x").is_user(), error("x").is_runtime(), error("x").is_requirement()]`,
		nil, ARR{true, false, false})
	expectError(t, `out = error("x").is_fatal()`, nil, "invalid_method: type error has no method is_fatal")
	expectError(t, `out = error("x").is_system()`, nil, "invalid_method: type error has no method is_system")
	expectError(t, `out = error("x").is_user(1)`, nil, "wrong_num_arguments: (is_user) expected (), got 1 argument")

	// error is unconditionally truthy (regardless of kind/payload/fatal), and .bool() mirrors that
	// exactly, no divergence between implicit truthiness and the explicit conversion — supports the
	// "undefined on success, error on failure" idiom reading naturally as `if x`/`if !x`.
	expectRun(t, `out = !error(1)`, nil, false)
	expectRun(t, `out = !error(undefined)`, nil, false)
	expectRun(t, `out = error(1).bool()`, nil, true)
	expectRun(t, `out = error(1) ? "has error" : "no error"`, nil, "has error")

	// error with undefined: both raise; the refusal reports the error operand, without undefined's guidance
	expectError(t, `out = error(1) + undefined`, nil, "invalid_binary_operator: error + undefined")
	expectError(t, `out = undefined + error(1)`, nil, "invalid_binary_operator: undefined + error")
	expectRun(t, `try := func(f) result { defer func(){ result = recover().format() }(); f() }; out = try(func() { return undefined < error(1) })`, nil, "undefined < error")

	// error otherwise has no arithmetic/bitwise/ordering pairing with anything, unary included.
	expectError(t, `out = error(1) + 1`, nil, "invalid_binary_operator: error + int")
	expectError(t, `out = -error(1)`, nil, "invalid_unary_operator: - error")
	expectError(t, `out = ^error(1)`, nil, "invalid_unary_operator: ^ error")

	expectError(t, `error("error").err`, nil, `invalid_selector: type error has no property "err"`)
	expectError(t, `error("error").value_`, nil, `invalid_selector: type error has no property "value_"`)
	expectError(t, `error([1,2,3])[1]`, nil, "not_accessible: type error does not support indexing")

	s, _ := core.NewErrorValue(core.NewStringValue("abc"), core.KindUser, errs.CategoryUser, false).AsString()
	require.Equal(t, "abc", s)
	require.Equal(t, `error("abc")`, core.NewErrorValue(core.NewStringValue("abc"), core.KindUser, errs.CategoryUser, false).String())

	v := core.NewErrorValue(core.Undefined, core.KindUser, errs.CategoryUser, false)
	require.Equal(t, "error()", v.String())
	expectRun(t, `out = error(undefined) == error(undefined)`, nil, true)
	v = core.NewErrorValue(core.NewStringValue("some error"), core.KindUser, errs.CategoryUser, false)
	expectRun(t, fmt.Sprintf(`out = error("some error") == %s`, v.String()), nil, true)
}

func TestArray(t *testing.T) {
	// an escape element or separator keeps its octet through the text conversions and join
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = ['x', e].string()`, nil, "x\xff")
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = string(['x', e])`, nil, "x\xff")
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = ['x', e].runes()`, nil, []rune{'x', 0xDCFF})
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = ["x", "y"].join(e)`, nil, []rune{'x', 0xDCFF, 'y'}) // the separator's type decides
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = ["x", "y"].join(string(e))`, nil, "x\xffy")
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = [u"x", u"y"].join(runes([e]))`, nil, []rune{'x', 0xDCFF, 'y'})
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = [u"x", u"y"].join(e)`, nil, []rune{'x', 0xDCFF, 'y'})
	// a runes join keeps symbols apart across the seams, as runes + does; a string join joins octets
	expectRun(t, `p := b"\xe2\x82".string().runes(); q := b"\xa9".string().runes(); out = [p, q].join(u"")`, nil, []rune{0xDCE2, 0xDC82, 0xDCA9})
	expectRun(t, `p := b"\xe2\x82".string(); q := b"\xa9".string(); out = [p, q].join("")`, nil, "₩")
	expectRun(t, `out = [1, 2 * 2, 3 + 3]`, nil, ARR{1, 4, 6})

	// array's ONLY operator pairing is same-type '+' (concatenate, ≡ concat) — no scalar push, no '-' at all,
	// deliberately: an array element can be any type (including another array), so "add one element" vs.
	// "concatenate" would silently mean different things depending on incidental operand type
	expectRun(t, `out = [1, 2] + [3, 4]`, nil, ARR{1, 2, 3, 4})
	expectRun(t, `out = [1, 2] + []`, nil, ARR{1, 2})
	expectRun(t, `out = [1, 2] + [[3]]`, nil, ARR{1, 2, ARR{3}})
	expectRun(t, `out = [9] + range(1, 4).array()`, nil, ARR{9, 1, 2, 3})             // a range joins once the array is spelled
	expectRun(t, `a := [1]; b := a + [2]; out = [a, b]`, nil, ARR{ARR{1}, ARR{1, 2}}) // a new array
	// a non-array right operand raises, naming push — the element verb
	for _, operand := range []string{`3`, `"ab"`, `u"ab"`, `bytes("ab")`, `range(1, 4)`, `1..4`, `'x'`, `b'x'`, `1.5`,
		`true`, `dict({a: 1})`, `{a: 1}`, `func(x) { return x }`, `date("2024-01-01")`} {
		expectError(t, `out = [1, 2] + `+operand, nil, "invalid_binary_operator: array + ")
		expectError(t, `out = [1, 2] + `+operand, nil, ": + joins two arrays — to add one element, use push")
		expectError(t, `a := [1, 2]; a += `+operand, nil, ": + joins two arrays — to add one element, use push")
		// - is not defined on an array, whatever the operand
		expectError(t, `out = [1, 2] - `+operand, nil, "invalid_binary_operator: array - ")
		expectError(t, `out = [1, 2] - `+operand, nil, ": - is not defined on a collection — use remove")
		expectError(t, `a := [1, 2]; a -= `+operand, nil, ": - is not defined on a collection — use remove")
	}
	for _, operand := range []string{`[1]`, `[]`, `[[1, 2]]`, `freeze([1])`} {
		expectError(t, `out = [1, 2] - `+operand, nil, "invalid_binary_operator: array - ")
		expectError(t, `a := [1, 2]; a -= `+operand, nil, ": - is not defined on a collection — use remove")
	}
	expectError(t, `out = freeze([1, 2]) - 1`, nil, "invalid_binary_operator: immutable-array - int: - is not defined on a collection — use remove")
	// += joins: a new array bound to the name, aliases untouched
	expectRun(t, `a := [1]; b := a; a += [2, 3]; out = [a, b]`, nil, ARR{ARR{1, 2, 3}, ARR{1}})
	expectRun(t, `a := [1]; a += [[2]]; out = a`, nil, ARR{1, ARR{2}})
	// the universal contracts outrank the operator: an undefined or an error operand raises
	expectError(t, `out = [1, 2] + undefined`, nil, "invalid_binary_operator: array + undefined: undefined has no value")
	expectError(t, `out = [1, 2] - undefined`, nil, "invalid_binary_operator: array - undefined: undefined has no value")
	expectError(t, `out = [1, 2] + error("x")`, nil, "invalid_binary_operator: array + error")
	expectError(t, `out = [1, 2] - error("x")`, nil, "invalid_binary_operator")
	// a left operand that is not an array has no + (nor any other operator) with one: nothing is reflected
	expectError(t, `out = 3 + [1, 2]`, nil, "invalid_binary_operator: int + array")
	expectError(t, `out = range(1, 4) + [9]`, nil, "invalid_binary_operator: range + array")
	expectError(t, `out = true + [1]`, nil, "invalid_binary_operator: bool + array")
	expectError(t, `out = {a: 1} + [1]`, nil, "invalid_binary_operator")
	expectError(t, `out = "ab" + [1]`, nil, "invalid_binary_operator: string + array")
	expectError(t, `out = u"ab" + [1]`, nil, "invalid_binary_operator: immutable-runes + array")
	expectError(t, `out = bytes("ab") + [1]`, nil, "invalid_binary_operator: bytes + array")
	expectError(t, `out = 3 - [1, 2]`, nil, "invalid_binary_operator: int - array")
	expectError(t, `out = 3 * [1, 2]`, nil, "invalid_binary_operator: int * array")
	expectError(t, `out = 3 < [1, 2]`, nil, "invalid_binary_operator: int < array")
	expectError(t, `out = undefined + [1]`, nil, "invalid_binary_operator: undefined + array: undefined has no value")
	expectError(t, `out = error("x") + [1]`, nil, "invalid_binary_operator: error + array")
	// the element spellings
	expectRun(t, `out = [1, 2].push(3)`, nil, ARR{1, 2, 3})
	expectRun(t, `out = [1, 2].push_first(3)`, nil, ARR{3, 1, 2})
	expectRun(t, `out = [1, 2, 1].remove(1)`, nil, ARR{2})
	expectRun(t, `out = [[1], [2]] + [3]`, nil, ARR{ARR{1}, ARR{2}, 3})

	// array copy-by-reference
	expectRun(t, `a1 := [1, 2, 3]; a2 := a1; a1[0] = 5; out = a2`, nil, ARR{5, 2, 3})
	expectRun(t, `func () { a1 := [1, 2, 3]; a2 := a1; a1[0] = 5; out = a2 }()`, nil, ARR{5, 2, 3})

	// array index set
	expectError(t, `a1 := [1, 2, 3]; a1[3] = 5`, nil, "index_out_of_bounds")

	// index operator
	arr := ARR{1, 2, 3, 4, 5, 6}
	arrStr := `[1, 2, 3, 4, 5, 6]`
	arrLen := 6
	for idx := 0; idx < arrLen; idx++ {
		expectRun(t, fmt.Sprintf("out = %s[%d]", arrStr, idx), nil, arr[idx])
		expectRun(t, fmt.Sprintf("out = %s[0 + %d]", arrStr, idx), nil, arr[idx])
		expectRun(t, fmt.Sprintf("out = %s[1 + %d - 1]", arrStr, idx), nil, arr[idx])
		expectRun(t, fmt.Sprintf("idx := %d; out = %s[idx]", idx, arrStr), nil, arr[idx])
		expectRun(t, fmt.Sprintf("out = %s[%d]", arrStr, -idx-1), nil, arr[arrLen-idx-1])
	}

	expectError(t, fmt.Sprintf("%s[%d]", arrStr, -arrLen-1), nil, "index_out_of_bounds")
	expectError(t, fmt.Sprintf("%s[%d]", arrStr, arrLen), nil, "index_out_of_bounds")
	expectRun(t, fmt.Sprintf("out = %s[%d]", arrStr, -2), nil, arr[arrLen-2])
	expectRun(t, `a1 := [1, 2, 3]; a1[-1] = 5; out = a1[2]`, nil, 5)
	expectError(t, `a1 := [1, 2, 3]; a1[-4] = 5`, nil, "index_out_of_bounds")

	// slice operator
	for low := 0; low < arrLen; low++ {
		expectRun(t, fmt.Sprintf("out = %s[%d:%d]", arrStr, low, low), nil, ARR{})
		for high := low; high <= arrLen; high++ {
			expectRun(t, fmt.Sprintf("out = %s[%d:%d]", arrStr, low, high), nil, arr[low:high])
			expectRun(t, fmt.Sprintf("out = %s[0 + %d : 0 + %d]", arrStr, low, high), nil, arr[low:high])
			expectRun(t, fmt.Sprintf("out = %s[1 + %d - 1 : 1 + %d - 1]", arrStr, low, high), nil, arr[low:high])
			expectRun(t, fmt.Sprintf("out = %s[:%d]", arrStr, high), nil, arr[:high])
			expectRun(t, fmt.Sprintf("out = %s[%d:]", arrStr, low), nil, arr[low:])
		}
	}

	expectRun(t, fmt.Sprintf("out = %s[:]", arrStr), nil, arr)
	expectRun(t, fmt.Sprintf("out = %s[%d:]", arrStr, -1), nil, ARR{6})
	expectError(t, fmt.Sprintf("out = %s[:%d]", arrStr, arrLen+1), nil, "index_out_of_bounds: (slice) end 7 out of range [-6, 6] for length 6")
	expectRun(t, fmt.Sprintf("out = %s[:?%d]", arrStr, arrLen+1), nil, arr)
	expectRun(t, fmt.Sprintf("out = %s[%d:%d]", arrStr, 2, 2), nil, ARR{})
	expectRun(t, fmt.Sprintf("out = %s[:%d]", arrStr, -1), nil, ARR{1, 2, 3, 4, 5})
	expectRun(t, fmt.Sprintf("out = %s[%d:%d]", arrStr, 0, -1), nil, ARR{1, 2, 3, 4, 5})
	expectRun(t, fmt.Sprintf("out = %s[%d:%d]", arrStr, 1, -1), nil, ARR{2, 3, 4, 5})
	expectRun(t, fmt.Sprintf("out = %s[%d:%d]", arrStr, -3, -1), nil, ARR{4, 5})
	expectError(t, fmt.Sprintf("out = %s[%d:%d]", arrStr, 2, 1), nil, "index_out_of_bounds: (slice) start 2 is after end 1")
	expectRun(t, fmt.Sprintf("out = %s[?%d:%d]", arrStr, 2, 1), nil, ARR{})
	expectError(t, fmt.Sprintf("out = %s[%d:%d]", arrStr, 10, 20), nil, "index_out_of_bounds: (slice) start 10 out of range")
	expectRun(t, fmt.Sprintf("out = %s[?%d:?%d]", arrStr, 10, 20), nil, ARR{})
	expectError(t, fmt.Sprintf("out = %s[%d:%d]", arrStr, -100, 100), nil, "index_out_of_bounds: (slice) start -100 out of range")
	expectRun(t, fmt.Sprintf("out = %s[?%d:?%d]", arrStr, -100, 100), nil, arr)
	expectRun(t, fmt.Sprintf("out = %s[1:5:2]", arrStr), nil, ARR{2, 4})
	expectError(t, fmt.Sprintf("out = %s[1:5:-1]", arrStr), nil, "index_out_of_bounds: (slice) start 1 is before end 5 for step -1")
	expectRun(t, fmt.Sprintf("out = %s[1:?5:-1]", arrStr), nil, ARR{})
	expectRun(t, fmt.Sprintf("out = %s[5:1:-1]", arrStr), nil, ARR{6, 5, 4, 3})
	expectRun(t, fmt.Sprintf("out = %s[%d:%d:%d]", arrStr, 0, arrLen, 2), nil, ARR{1, 3, 5})
	expectRun(t, fmt.Sprintf("out = %s[::-1]", arrStr), nil, ARR{6, 5, 4, 3, 2, 1})
	expectError(t, fmt.Sprintf("out = %s[::0]", arrStr), nil, "step cannot be zero")

	v := core.NewArrayValue(nil, false)
	expectRun(t, fmt.Sprintf(`out = [] == %s`, v.String()), nil, true)
	v = core.NewArrayValue(nil, true)
	expectRun(t, fmt.Sprintf(`out = [] == %s`, v.String()), nil, true)

	v = core.NewArrayValue([]core.Value{
		core.IntValue(1),
		core.Undefined,
		core.NewStringValue("3"),
	}, false)
	expectRun(t, fmt.Sprintf(`out = [1, undefined, "3"] == %s`, v.String()), nil, true)

	expectError(t, `[1, 2, 3].q`, nil, "Runtime Error: invalid_selector: type array has no property \"q\"\n\tat test:1:11 in test")

	expectRun(t, `out = []`, nil, ARR{})
	expectRun(t, `out = array()`, nil, ARR{})
	// array(x) represents x as a sequence: a non-sequence value is one element (the sizing form is gone)
	expectRun(t, `out = array(3)`, nil, ARR{3})
	expectRun(t, `out = array(-1)`, nil, ARR{-1})
	expectError(t, `out = array(undefined)`, nil, "value is missing")
	// array(x, n) is n copies of x AS ONE ELEMENT (never spreads) — exactly [x].repeat(n)
	expectRun(t, `out = array(0, 2)`, nil, ARR{0, 0})
	expectRun(t, `out = array("ab", 2)`, nil, ARR{"ab", "ab"})
	expectRun(t, `out = array([1, 2], 2)`, nil, ARR{ARR{1, 2}, ARR{1, 2}})
	expectRun(t, `out = array(undefined, 3)`, nil, ARR{nil, nil, nil}) // the explicit preallocation
	expectRun(t, `out = array("ab", 0)`, nil, ARR{})
	expectError(t, `out = array("ab", -1)`, nil, "repeat count must be non-negative")
	expectError(t, `out = array("ab", 1.5)`, nil, "must be a whole number")
	// the decomposing repetition is spelled convert-then-repeat
	expectRun(t, `out = array("ab").repeat(2)`, nil, ARR{'a', 'b', 'a', 'b'})
	// the two arities are two operations: arity 1 decomposes a convertible, arity 2 keeps it whole
	expectRun(t, `out = array("ab")`, nil, ARR{'a', 'b'})
	expectRun(t, `out = array("ab", 1)`, nil, ARR{"ab"})

	expectRun(t, `t := []; out = t.sort()`, nil, ARR{})
	expectRun(t, `t := [1, 2, 3]; out = t.sort()`, nil, ARR{1, 2, 3})
	expectRun(t, `t := [3, 2, 1]; out = t.sort()`, nil, ARR{1, 2, 3})

	expectRun(t, `out = [].dedup()`, nil, ARR{})
	expectRun(t, `out = [1].dedup()`, nil, ARR{1})
	expectRun(t, `out = [1, 1, 2, 2, 3, 3, 3, 1].dedup()`, nil, ARR{1, 2, 3, 1})
	expectRun(t, `out = [1, 2, 3].dedup()`, nil, ARR{1, 2, 3})
	expectRun(t, `out = [1, 2, 1, 2].dedup()`, nil, ARR{1, 2, 1, 2})
	expectRun(t, `out = [3, 1, 2, 1, 3, 2].sort().dedup()`, nil, ARR{1, 2, 3})
	expectRun(t, `out = ["a", "a", "b", "a"].dedup()`, nil, ARR{"a", "b", "a"})
	expectRun(t, `out = [1, 1.0, "1"].dedup()`, nil, ARR{1})
	expectRun(t, `out = [[1, 2], [1, 2], [3]].dedup()`, nil, ARR{ARR{1, 2}, ARR{3}})

	expectRun(t, `out = [].unique()`, nil, ARR{})
	expectRun(t, `out = [1].unique()`, nil, ARR{1})
	expectRun(t, `out = [1, 2, 3].unique()`, nil, ARR{1, 2, 3})
	expectRun(t, `out = [1, 1, 2, 2, 3, 3, 3, 1].unique()`, nil, ARR{1, 2, 3})
	expectRun(t, `out = [3, 1, 2, 1, 3, 2].unique()`, nil, ARR{3, 1, 2})
	expectRun(t, `out = ["a", "b", "a", "c", "b"].unique()`, nil, ARR{"a", "b", "c"})
	expectRun(t, `out = [1, 1.0, "1"].unique()`, nil, ARR{1})
	expectRun(t, `out = [[1, 2], [3], [1, 2]].unique()`, nil, ARR{ARR{1, 2}, ARR{3}})

	expectRun(t, `out = [].reverse()`, nil, ARR{})
	expectRun(t, `out = [1].reverse()`, nil, ARR{1})
	expectRun(t, `out = [1, 2, 3].reverse()`, nil, ARR{3, 2, 1})
	expectRun(t, `out = ["a", "b", "c"].reverse()`, nil, ARR{"c", "b", "a"})
	expectRun(t, `out = [1, 2, 3].reverse().reverse()`, nil, ARR{1, 2, 3})

	expectRun(t, `t := []; out = t.is_empty()`, nil, true)
	expectRun(t, `t := array(); out = t.is_empty()`, nil, true)
	expectRun(t, `t := [1, 2, 3]; out = t.is_empty()`, nil, false)
	expectRun(t, `t := array(3); out = t.is_empty()`, nil, false)

	expectRun(t, `t := []; out = t.len()`, nil, 0)
	expectRun(t, `t := array(); out = t.len()`, nil, 0)
	expectRun(t, `t := [1, 2, 3]; out = t.len()`, nil, 3)
	expectRun(t, `t := array(undefined, 3); out = t.len()`, nil, 3)

	// an empty sequence has no first/last/min/max/sum/avg to give: it raises, with the member form's
	// trailing default as the one opt-out — the same shape the conversions use
	expectError(t, `out = [].first()`, nil, "invalid_value: (first) empty sequence")
	expectRun(t, `out = [].first(0)`, nil, 0)
	expectRun(t, `out = [1, 2, 3].first()`, nil, 1)

	expectError(t, `out = [].last()`, nil, "invalid_value: (last) empty sequence")
	expectRun(t, `out = [].last("none")`, nil, "none")
	expectRun(t, `out = [1, 2, 3].last()`, nil, 3)

	expectError(t, `out = [].min()`, nil, "invalid_value: (min) empty sequence")
	expectRun(t, `out = [].min(0)`, nil, 0)
	expectRun(t, `out = [1, 2, 3].min()`, nil, 1)

	expectError(t, `out = [].max()`, nil, "invalid_value: (max) empty sequence")
	expectRun(t, `out = [].max(0)`, nil, 0)
	expectRun(t, `out = [1, 2, 3].max()`, nil, 3)

	expectError(t, `out = [].sum()`, nil, "invalid_value: (sum) empty sequence")
	expectRun(t, `out = [].sum(0)`, nil, 0)
	expectRun(t, `out = [1, 2, 3].sum()`, nil, 6)

	expectError(t, `out = [].avg()`, nil, "invalid_value: (avg) empty sequence")
	expectRun(t, `out = [].avg(0)`, nil, 0)
	expectRun(t, `out = [1, 2, 3].avg()`, nil, 2)

	expectRun(t, `out = [].count_if(x => x > 0)`, nil, 0)
	expectRun(t, `out = [1, 2, 3, -10].count_if(x => x > 0)`, nil, 3)
	expectRun(t, `out = [1, 2, 3, -10].count_if((i, x) => x == i+1)`, nil, 3)

	expectRun(t, `out = [1, 2, 3].keep_if(x => x == 2)`, nil, ARR{2})
	expectRun(t, `out = [1, 2, 3].keep_if(x => x != 2)`, nil, ARR{1, 3})
	expectRun(t, `out = [1, undefined, 2, undefined, 3].keep_if(is_true)`, nil, ARR{1, 2, 3})
	expectError(t, `[].keep()`, nil, "wrong_num_arguments: (keep) expected (x, ...more), got 0 arguments")
	expectRun(t, `out = [undefined, undefined].keep(undefined)`, nil, ARR{core.Undefined, core.Undefined})

	expectRun(t, `out = [].all(x => x > 0)`, nil, true)
	expectRun(t, `out = [1, 2, 3, -10].all(x => x > 0)`, nil, false)
	expectRun(t, `out = [1, 2, 3, -10].all(x => x > -100)`, nil, true)
	expectRun(t, `out = [1, 2, 3, -10].all((i, x) => x == i+1)`, nil, false)
	expectRun(t, `out = [1, 2, 3, 4].all((i, x) => x == i+1)`, nil, true)

	expectRun(t, `out = [].any(x => x > 0)`, nil, false)
	expectRun(t, `out = [1, 2, 3, -10].any(x => x < 0)`, nil, true)
	expectRun(t, `out = [1, 2, 3, -10].any(x => x < -100)`, nil, false)
	expectRun(t, `out = [1, 2, 3, -10].any((i, x) => x != i+1)`, nil, true)
	expectRun(t, `out = [1, 2, 3, 4].any((i, x) => x != i+1)`, nil, false)

	expectRun(t, `out = [].map(x => x * x)`, nil, ARR{})
	expectRun(t, `out = [1, 2, 3].map(x => x * x)`, nil, ARR{1, 4, 9})

	expectRun(t, `out = [].chunk(2)`, nil, ARR{})
	expectRun(t, `out = [1, 2, 3, 4].chunk(2)`, nil, ARR{ARR{1, 2}, ARR{3, 4}})
	expectRun(t, `out = [1, 2, 3, 4, 5].chunk(2)`, nil, ARR{ARR{1, 2}, ARR{3, 4}, ARR{5}})
	expectRun(t, `out = [1, 2, 3].chunk(10)`, nil, ARR{ARR{1, 2, 3}})
	// chunk() always copies and takes no `copy` flag; chunk_view() is the explicit opt-in for sharing (see
	// TestMemberFunctionSliceViewChunkView).
	expectRun(t, `a := [1, 2, 3]; c := a.chunk(2); c[0][0] = 9; out = a`, nil, ARR{1, 2, 3})
	expectError(t, `a := [1, 2, 3]; c := a.chunk(2, false); c[0][0] = 9; out = a`, nil, "wrong_num_arguments")
	expectError(t, `a := [1, 2, 3]; c := a.chunk(2, true); c[0][0] = 9; out = a`, nil, "wrong_num_arguments")
	expectError(t, `out = [1, 2, 3].chunk()`, nil, "wrong_num_arguments: (chunk) expected (n), got 0 arguments")
	expectError(t, `out = [1, 2, 3].chunk("x")`, nil, "invalid_argument_type: (chunk) argument first expects type int, got string")
	expectError(t, `out = [1, 2, 3].chunk(2, 1)`, nil, "wrong_num_arguments: (chunk) expected (n), got 2 arguments")
	expectError(t, `out = [1, 2, 3].chunk(0)`, nil, "invalid_value: chunk size must be positive")
	expectError(t, `out = [1, 2, 3].chunk(-1)`, nil, "invalid_value: chunk size must be positive")

	// for_each makes a FULL pass and ignores the callback's return — the falsy
	// return no longer stops the loop (a forgotten return used to silently visit
	// exactly one element); early exit is for/break or a search member
	expectRun(t, `
out = 0
ignored := [1, 2, 3, 4].for_each(func(v) {
	out += v
	return v < 3
})
`, nil, 10)
	expectRun(t, `out = [1, 2].for_each(func(v) {}) == [1, 2]`, nil, true) // returns the receiver, so it chains

	expectRun(t, `
out = 0
ignored := [10, 20, 30].for_each(func(i, v) {
	out += i * v
	return true
})
`, nil, 80)

	expectRun(t, `out = [1].for_each(func(v) { return true }) == [1]`, nil, true) // returns the receiver
	expectError(t, `out = [1].for_each()`, nil, "wrong_num_arguments: (for_each) expected (fn), got 0 arguments")
	expectError(t, `out = [1].for_each(1)`, nil, "invalid_argument_type: (for_each) argument first expects type function, got int")
	expectError(t, `out = [1].for_each(func() { return true })`, nil, "invalid_argument_type: (for_each) argument first expects type f/1 or f/2")

	expectRun(t, `out = [10, 20, 30].index_if(x => x == 20)`, nil, 1)
	expectRun(t, `out = [10, 20, 30].index_if(x => x == 99)`, nil, core.Undefined)
	expectRun(t, `out = [10, 20, 30].index_if((i, v) => i == 2)`, nil, 2)
	expectRun(t, `out = [10, 20, 30].index_if((i, v) => v == 99)`, nil, core.Undefined)
	expectRun(t, `out = [].index_if(x => true)`, nil, core.Undefined)
	expectError(t, `[0, 0, 5].index()`, nil, "wrong_num_arguments")
	expectRun(t, `out = [0, 0, 5].index_if(is_true)`, nil, 2)                // the explicit spelling of "first non-zero"
	expectRun(t, `out = [10, 20].index(20)`, nil, 1)                         // element reading
	expectRun(t, `out = [1, 2, 3, 2, 3].index([2, 3])`, nil, core.Undefined) // one element, absent — no run reading
	expectRun(t, `out = [1, 2, 3, 2, 3].index_last([2, 3])`, nil, core.Undefined)
	expectRun(t, `out = [[1, 2], [3, 4], [1, 2]].index([1, 2])`, nil, 0) // an array is one element
	expectRun(t, `out = [[1, 2], [3, 4], [1, 2]].index_last([1, 2])`, nil, 2)
	expectRun(t, `out = [1, 2].index(9, "-")`, nil, "-") // miss -> the optional default
	expectError(t, `out = [1].index_if(func() { return true })`, nil, "invalid_argument_type: (index_if) argument first expects type f/1 or f/2")

	expectRun(t, `out = [].reduce(0, (a, v) => a + v)`, nil, 0)
	expectRun(t, `out = [1, 2, 3].reduce(0, (a, v) => a + v)`, nil, 6)
	expectRun(t, `out = [1, 2, 3].reduce(0, (a, i, v) => a + i)`, nil, 3)
	expectRun(t, `out = [1, 2].reduce(0, (a, v) => a + [10, 20].reduce(0, (b, w) => b + w) + v)`, nil, 63)

	expectRun(t, `out = [1, 2, 3].array()`, nil, ARR{1, 2, 3})
	// element-wise, all-or-nothing: -1 is not an octet, so the mod-256 wrap is gone
	expectError(t, `out = [48, 49, -1].bytes()`, nil, "conversion: cannot convert array to bytes")
	expectRun(t, `out = [48, 49].bytes()`, nil, core.NewBytesValue([]byte{48, 49}, false))
	// the ENTRIES reading: an entry is exactly a 2-element array
	expectRun(t, `out = [["a", 1], ["b", 2]].dict()`, nil, MAP{"a": 1, "b": 2})
	expectRun(t, `out = [["a", 1], ["b", 2]].record()`, nil, MAP{"a": 1, "b": 2})
	expectRun(t, `out = [["a", 1], ["a", 9]].dict()`, nil, MAP{"a": 9})                      // duplicates: last wins
	expectError(t, `out = [48, 49].dict()`, nil, "conversion: cannot convert array to dict") // decomposition is gone
	expectError(t, `out = ["ab", "cd"].dict()`, nil, "conversion")                           // a 2-element TEXT sequence is not an entry
	expectRun(t, `out = [["a", 1]].dict().array()`, nil, ARR{ARR{"a", 1}})                   // round-trip, key-sorted
	expectRun(t, `out = [48, 49, 50].string()`, nil, "012")
	expectRun(t, `out = [48, 49, 50].format("v")`, nil, "[48, 49, 50]")
	expectRun(t, `out = [48, 49, 50].format()`, nil, "[48, 49, 50]")

	expectRun(t, `out = 2 in [1, 2, 3]`, nil, true)
	expectRun(t, `out = [1, 2, 3].contains(2)`, nil, true)
	expectRun(t, `out = "2" in [1, 2, 3]`, nil, true)
	expectRun(t, `out = [1, 2, 3].contains("2")`, nil, true)
	expectRun(t, `out = "z" in [1, 2, 3]`, nil, false)
	expectRun(t, `out = [1, 2, 3].contains("z")`, nil, false)
	// an array operand / argument is ONE element: no run reading
	expectRun(t, `out = [2, 3] in [1, 2, 3]`, nil, false)
	expectRun(t, `out = [1, 2, 3].contains([2, 3])`, nil, false)
	expectRun(t, `out = [] in [1, 2, 3]`, nil, false)
	expectRun(t, `out = [1, 2, 3].contains([])`, nil, false)
	expectRun(t, `out = [] in [1, [], 3]`, nil, true)
	expectRun(t, `out = [1, 3] not in [1, 2, 3]`, nil, true)
	expectRun(t, `rows := [[1, 2], [3, 4]]; out = [1, 2] in rows`, nil, true)
	expectRun(t, `rows := [[1, 2], [3, 4]]; out = rows.contains([1, 2])`, nil, true)
	expectRun(t, `rows := [[1, 2], [3, 4]]; out = [1, 3] in rows`, nil, false)
}

func TestRecord(t *testing.T) {
	// A map RENDERS and ENCODES key-sorted, so a display, a JSON payload and a binary blob are the same
	// on every run. (Iteration order over a map stays deliberately undefined — see the type page.)
	expectRun(t, `out = format("{0}", [{b: 2, a: 1, c: 3}])`, nil, `{"a": 1, "b": 2, "c": 3}`)
	expectRun(t, `out = format("{0}", [dict({b: 2, a: 1})])`, nil, `dict({"a": 1, "b": 2})`)
	expectRun(t, `json := import("json"); out = json.encode({b: 2, a: 1}).string()`, nil, `{"a":1,"b":2}`)

	// record has no member surface, is_true included: r.is_true() is a field call; truthiness is the free is_true(r)
	expectRun(t, `r := {is_true: func() { return "field" }}; out = r.is_true()`, nil, "field")
	expectError(t, `out = {a: 1}.is_true()`, nil, "type record has no method is_true")
	expectError(t, `out = {is_true: 5}.is_true()`, nil, "record.is_true is not callable, got int")
	expectRun(t, `out = [is_true({a: 1}), is_true(record())]`, nil, ARR{true, false})

	expectRun(t, `
out = {
	one: 10 - 9,
	two: 1 + 1,
	three: 6 / 2
}`, nil, MAP{"one": 1, "two": 2, "three": 3})

	expectRun(t, `
out = {
	"one": 10 - 9,
	"two": 1 + 1,
	"three": 6 / 2
}`, nil, MAP{"one": 1, "two": 2, "three": 3})

	expectRun(t, `out = {foo: 5}["foo"]`, nil, 5)
	expectError(t, `{foo: 5}["bar"]`, nil, `key_not_found: (key access) "bar" not found in record`)
	expectRun(t, `key := "foo"; out = {foo: 5}[key]`, nil, 5)
	expectError(t, `{}["foo"]`, nil, `key_not_found: (key access) "foo" not found in record`)
	expectError(t, `{foo: 5}.bar`, nil, `key_not_found: (field access) "bar" not found in record`)
	expectError(t, `{foo: 5}.bar.baz`, nil, `key_not_found: (field access) "bar" not found in record`)
	expectError(t, `{foo: 5}.len`, nil, `key_not_found: (field access) "len" not found in record`) // a record has no members
	expectError(t, `{foo: 5}[[1]]`, nil, `key_not_found: (key access) "1" not found in record`)    // a list of keys: the key 1, read as its text
	expectError(t, `{foo: 5}[[[1]]]`, nil, "invalid_index_type")                                   // not a miss: a list cannot hold a list
	expectError(t, `r := {foo: 5}; r["bar"] += 1`, nil, `key_not_found: (key access) "bar" not found in record`)
	expectError(t, `r := {foo: 5}; r.bar += 1`, nil, `key_not_found: (field access) "bar" not found in record`)
	expectRun(t, `r := {foo: 5}; r["bar"] = 1; r.baz = 2; out = r`, nil, MAP{"foo": 5, "bar": 1, "baz": 2}) // a write creates the field

	expectRun(t, `
m := {
	foo: func(x) {
		return x * 2
	}
}
out = m["foo"](2) + m["foo"](3)
`, nil, 10)

	expectRun(t, `m1 := {k1: 1, k2: "foo"}; m2 := m1; m1.k1 = 5; out = m2.k1`, nil, 5)
	expectRun(t, `m1 := {k1: 1, k2: "foo"}; m2 := m1; m2.k1 = 3; out = m1.k1`, nil, 3)
	expectRun(t, `func() { m1 := {k1: 1, k2: "foo"}; m2 := m1; m1.k1 = 5; out = m2.k1 }()`, nil, 5)
	expectRun(t, `func() { m1 := {k1: 1, k2: "foo"}; m2 := m1; m2.k1 = 3; out = m1.k1 }()`, nil, 3)

	v := core.NewRecordValue(nil, false)
	expectRun(t, fmt.Sprintf(`out = {} == %s`, v.String()), nil, true)
	v = core.NewRecordValue(nil, true)
	expectRun(t, fmt.Sprintf(`out = {} == %s`, v.String()), nil, true)

	v = core.NewRecordValue(map[string]core.Value{
		"a": core.IntValue(1),
		"b": core.Undefined,
		"c": core.NewStringValue("3"),
	}, false)
	expectRun(t, fmt.Sprintf(`out = {a: 1, b: undefined, c: "3"} == %s`, v.String()), nil, true)

	expectRun(t, `out = {a: 1, b: 2}["b"]`, nil, 2)
	expectError(t, `{a: 1, b: 2}["q"]`, nil, `key_not_found: (key access) "q" not found in record`)
	expectRun(t, `out = {a: 1, b: 2}.b`, nil, 2)
	expectError(t, `{a: 1, b: 2}.q`, nil, `key_not_found: (field access) "q" not found in record`)
	expectRun(t, `out = "a" in {a: 1, b: 2}`, nil, true)
	expectRun(t, `out = "q" in {a: 1, b: 2}`, nil, false)
	expectRun(t, `out = "q" not in {a: 1, b: 2}`, nil, true)
	expectRun(t, `t := {a: 1, b: 2}; t["a"] = 3; out = t.a`, nil, 3)
	expectRun(t, `t := {a: 1, b: 2}; t.a = 3; out = t["a"]`, nil, 3)
}

func TestDict(t *testing.T) {
	// selector access is the record's feature: a dict refuses the dot in BOTH directions
	expectError(t, `d := dict({a: 1}); out = d.a`, nil, "has no property a")
	expectError(t, `d := dict({a: 1}); d.a = 5`, nil, "has no property a")
	expectError(t, `d := dict({a: 1}); d.keys = 1`, nil, "has no property keys")
	expectRun(t, `d := dict({a: 1}); d["a"] = 5; out = d["a"]`, nil, 5)
	expectError(t, `d := dict({x: dict()}); d.x.y = 1`, nil, "has no property x") // the walk sees the spelling too
	expectRun(t, `d := dict({x: dict()}); d["x"]["y"] = 1; out = d["x"]["y"]`, nil, 1)

	// a non-string key stores under its canonical text (the .string() reading); a byte's is its symbol
	expectRun(t, `d := dict(); d[b'A'] = 1; out = d.keys()`, nil, ARR{"A"})
	expectRun(t, `d := dict(); d[b'A'] = 1; out = d["A"]`, nil, 1)
	expectRun(t, `d := dict(); d[65] = 1; out = d.keys()`, nil, ARR{"65"})
	// a high octet keys under the one-octet text that holds it — the key round-trips to the byte
	expectRun(t, `d := dict(); d[b'\xFF'] = 1; out = d.keys()[0].bytes()`, nil, []byte{0xFF})
	expectRun(t, `d := dict(); d[b'\xFF'] = 1; out = d["\xFF"]`, nil, 1)

	// an array or a range is never a key: a write through one is the multi-write of its keys, a read takes it as a
	// list of keys; a compound write takes one key and raises
	expectError(t, `d := dict(); d[[1, 2]] = 1`, nil, "invalid_unpack_type: (multi-write) cannot unpack int into the parts")
	expectRun(t, `d := dict(); d[[1, 2]] = [5, 6]; d[range(3, 5)] = "ab"; out = d`, nil, MAP{"1": 5, "2": 6, "3": 'a', "4": 'b'})
	expectError(t, `d := dict({"1": 1}); d[[1]] += [1]`, nil, "invalid_index_type: (key assign) expected string, got array")
	expectRun(t, `d := dict({"1": "a", "2": "b"}); out = [d[[1, 2]], d[range(1, 3)]]`, nil, ARR{ARR{"a", "b"}, ARR{"a", "b"}})
	expectError(t, `d := dict({a: 1}); out = [1, 2] in d`, nil, "in")

	expectRun(t, fmt.Sprintf(`out = dict() == %s`, core.NewDictValue(nil, false).String()), nil, true)
	expectRun(t, fmt.Sprintf(`out = dict() == %s`, core.NewDictValue(nil, true).String()), nil, true)

	expectRun(t, fmt.Sprintf(`out = dict({a: 1, b: undefined, c: "3"}) == %s`, core.NewDictValue(map[string]core.Value{
		"a": core.IntValue(1),
		"b": core.Undefined,
		"c": core.NewStringValue("3"),
	}, false).String()), nil, true)

	expectRun(t, `out = dict({a: 1, b: 2})["b"]`, nil, 2)
	expectRun(t, `out = dict({a: 1, b: 2}).record().b`, nil, 2)
	expectError(t, `dict({a: 1, b: 2})["q"]`, nil, "Runtime Error: key_not_found: (key access) \"q\" not found in dict\n\tat test:1:19 in test")
	expectError(t, `dict()[1]`, nil, `key_not_found: (key access) "1" not found in dict`)         // an int key reads as its text
	expectError(t, `dict({a: 1})[[1]]`, nil, `key_not_found: (key access) "1" not found in dict`) // a list of keys
	expectError(t, `dict({a: 1})[[[1]]]`, nil, "invalid_index_type")                              // not a miss: a list cannot hold a list
	expectError(t, `d := dict({a: 1}); d["b"] += 1`, nil, `key_not_found: (key access) "b" not found in dict`)
	expectRun(t, `d := dict({a: 1}); d["a"] += 1; d["b"] = 7; out = [d["a"], d["b"]]`, nil, ARR{2, 7}) // a write creates the key
	expectError(t, `dict({a: 1}).zz`, nil, "invalid_selector: type dict has no property zz")
	expectError(t, `d := dict({a: 1}); d.zz.b`, nil, "invalid_selector: type dict has no property zz")
	expectRun(t, `out = "a" in dict({a: 1, b: 2})`, nil, true)
	expectRun(t, `out = "q" in dict({a: 1, b: 2})`, nil, false)
	expectRun(t, `out = "q" not in dict({a: 1, b: 2})`, nil, true)
	expectRun(t, `t := dict({a: 1, b: 2}); t["a"] = 3; out = t["a"]`, nil, 3)
	expectError(t, `dict({a: 1, b: 2}).q`, nil, "Runtime Error: invalid_selector: type dict has no property q\n\tat test:1:20 in test")

	expectRun(t, `t := dict({a: 1, b: 2}); out = t.is_empty()`, nil, false)
	expectRun(t, `t := dict(); out = t.is_empty()`, nil, true)

	expectRun(t, `t := dict({a: 1, b: 2}); out = t.len()`, nil, 2)
	expectRun(t, `t := dict(); out = t.len()`, nil, 0)

	expectRun(t, `t := dict({a: 1, b: 2}); out = t.keys().sort()`, nil, ARR{"a", "b"})
	expectRun(t, `t := dict({a: 1, b: 2}); out = t.values().sort()`, nil, ARR{1, 2})

	// keys()/values() must return keys in a deterministic (lexically sorted) order without needing .sort() to mask
	// Go's randomized map iteration order — regression test for the dict.go sortedKeys() fix.
	expectRun(t, `t := dict({z: 1, a: 2, m: 3}); out = t.keys()`, nil, ARR{"a", "m", "z"})
	expectRun(t, `t := dict({z: 1, a: 2, m: 3}); out = t.values()`, nil, ARR{2, 3, 1})
	expectRun(t, `t := dict({z: 1, a: 2, m: 3}); out = t.keys() == t.keys()`, nil, true)
	expectRun(t, `t := dict({z: 1, a: 2, m: 3}); out = t.values() == t.values()`, nil, true)
	expectRun(t, `t := dict({z: 1, a: 2, m: 3}); out = f"{t}"`, nil, `dict({"a": 2, "m": 3, "z": 1})`)

	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.keep_if(k => k != "b").keys().sort()`, nil, ARR{"a", "c"})
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.keep_if((k, v) => v > 1).keys().sort()`, nil, ARR{"b", "c"})
	expectError(t, `t := dict({a: 1, b: undefined}); t.keep()`, nil, "wrong_num_arguments") // the argument is required
	expectRun(t, `t := dict({a: 1, b: undefined, c: 3}); out = t.remove_if(func(k, v) { return v == undefined }).keys().sort()`, nil, ARR{"a", "c"})
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.keep("a", "c").keys().sort()`, nil, ARR{"a", "c"}) // variadic key set
	expectRun(t, `t := dict({a: 1, b: 2}); out = t.contains("x", "b")`, nil, true)                          // set = any-of
	expectRun(t, `t := dict({a: 1, b: 2}); out = t.contains_only("a", "b")`, nil, true)
	expectRun(t, `t := dict({a: 1, b: 2}); out = t.contains_only("a", "x")`, nil, false)

	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.count_if(k => k != "b")`, nil, 2)
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.count_if((k, v) => v > 1)`, nil, 2)

	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.all(k => k != "b")`, nil, false)
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.all(k => k != "q")`, nil, true)
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.all((k, v) => v > 1)`, nil, false)
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.all((k, v) => v > 0)`, nil, true)

	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.any(k => k == "b")`, nil, true)
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.any(k => k == "q")`, nil, false)
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.any((k, v) => v > 1)`, nil, true)
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.any((k, v) => v > 10)`, nil, false)

	expectRun(t, `
out = 0
d = dict({a: 1, b: 2, c: 3})
ignored = d.for_each(func(k) {
	out += d[k]
	return true
})
`, nil, 6)

	expectRun(t, `
items = []
ignored = dict({a: 1, b: 2}).for_each(func(k, v) {
	items = items.push(k + v.string())
	return true
})
out = items.sort()
`, nil, ARR{"a1", "b2"})

	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.index_if(k => k == "b")`, nil, "b")
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.index_if(k => k == "q")`, nil, core.Undefined)
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.index_if((k, v) => v == 2)`, nil, "b")
	expectRun(t, `t := dict({a: 1, b: 2, c: 3}); out = t.index_if((k, v) => v == 99)`, nil, core.Undefined)
	expectRun(t, `t := dict(); out = t.index_if(k => true)`, nil, core.Undefined)
	expectError(t, `dict({a: 1}).index_if()`, nil, "wrong_num_arguments")
	expectError(t, `out = dict({a: 1}).index("a")`, nil, "invalid_method") // no value form: contains asks the question
	expectRun(t, `out = dict({a: 1}).index_if(k => k == "z", "-")`, nil, "-")
	expectError(t, `dict({a: 1}).index_if(func() { return true })`, nil, "invalid_argument_type: (index_if) argument first expects type f/1 or f/2")

	expectRun(t, `out = "a" in dict({a: 1, b: 2, c: 3})`, nil, true)
	expectRun(t, `out = dict({a: 1, b: 2, c: 3}).contains("a")`, nil, true)
	expectRun(t, `out = "q" in dict({a: 1, b: 2, c: 3})`, nil, false)
	expectRun(t, `out = dict({a: 1, b: 2, c: 3}).contains("q")`, nil, false)
	expectRun(t, `out = "q" not in dict({a: 1, b: 2, c: 3})`, nil, true)

	//there is a problem with keys order (it is random) so we cannot test it now
	//expectRun(t, `out = dict({a: 1, b: 2}).format("v")`, nil, `dict({"a": 1, "b": 2})`)
	//expectRun(t, `out = dict({a: 1, b: 2}).format()`, nil, `dict({"a": 1, "b": 2})`)
}

func TestTime(t *testing.T) {
	o := core.NewTimeValue(time.Date(2020, 6, 20, 1, 2, 3, 4, time.UTC))
	s, _ := o.AsString()
	// one text form: RFC3339 with the fraction the instant carries — Go's
	// default text form (with its own layout) is gone
	require.Equal(t, "2020-06-20T01:02:03.000000004Z", s)
	require.Equal(t, `time("2020-06-20T01:02:03.000000004Z")`, o.String())

	expectRun(t, `out = t"2020-06-20T01:02:03.000000004Z"`, nil, time.Date(2020, 6, 20, 1, 2, 3, 4, time.UTC))
	expectRun(t, `out = t"2020-06-20T01:02:03.000000004Z" == time("2020-06-20 01:02:03.000000004Z")`, nil, true)
	expectRun(t, `out = t"2020-06-20T01:02:03.000000004Z".year()`, nil, 2020)

	expectRun(t, fmt.Sprintf(`out = time("2020-06-20 01:02:03.000000004Z") == %s`, o.String()), nil, true)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").year()`, nil, 2020)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").month()`, nil, 6)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").day()`, nil, 20)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").hour()`, nil, 1)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").minute()`, nil, 2)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").second()`, nil, 3)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").nanosecond()`, nil, 4)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").unix()`, nil, 1592614923)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").unix_ms()`, nil, 1592614923000)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").unix_micro()`, nil, 1592614923000000)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").unix_nano()`, nil, 1592614923000000004)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").week_day()`, nil, 6)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").week_day_name()`, nil, "Saturday")
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").month_name()`, nil, "June")
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").year_day()`, nil, 172) // June 20 is the 172nd day of the year (173rd in leap years)
	// one type, one render surface: the format_* trio is gone; the specs name the layouts
	expectError(t, `time(0).format_date()`, nil, "invalid_method")
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004+0200").format("#date")`, nil, "2020-06-20")
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004+0200").format("#datetime")`, nil, "2020-06-20 01:02:03")
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004+0200").utc().string()`, nil, "2020-06-19T23:02:03.000000004Z")
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004+0200").zone_offset()`, nil, 7200)

	expectRun(t, `out = time("2020-06-20 01:02:03.000000004+0200").string()`, nil, "2020-06-20T01:02:03.000000004+02:00") // one text form: RFC3339Nano
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004+0200").int().time().utc().string()`, nil, "2020-06-19T23:02:03Z")

	expectRun(t, `out = time("2020-06-20 01:02:03.000000004+0200").format()`, nil, "2020-06-20T01:02:03.000000004+02:00") // precision-preserving; #iso truncates
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004+0200").format("#iso")`, nil, "2020-06-20T01:02:03+02:00")
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004+0200").format("v")`, nil, `time("2020-06-20T01:02:03.000000004+02:00")`)

	// int -> time: in conversion context an int is a unix timestamp, in the encoding the method
	// names. Each is the exact inverse of the time accessor with the matching suffix, and each
	// produces UTC so the result never depends on the host's timezone. See docs/reference/types/time.md.
	expectRun(t, `out = (1592614923).time().string()`, nil, "2020-06-20T01:02:03Z")
	expectRun(t, `out = (1592614923123).time_ms().string()`, nil, "2020-06-20T01:02:03.123Z")
	expectRun(t, `out = (1592614923123456).time_micro().string()`, nil, "2020-06-20T01:02:03.123456Z")
	expectRun(t, `out = (1592614923000000004).time_nano().string()`, nil, "2020-06-20T01:02:03.000000004Z")

	// the round trip that was impossible before the *_nano/_ms/_micro pairs existed: the only int
	// constructor read seconds, so anything sub-second could not survive a conversion out and back.
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").unix_nano().time_nano() == time("2020-06-20 01:02:03.000000004Z")`, nil, true)
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").int().time() == time("2020-06-20 01:02:03.000000004Z")`, nil, false) // seconds encoding truncates

	// operator context is the other role: int is a duration in NANOSECONDS, never a timestamp.
	expectRun(t, `out = (t"2020-06-20T01:02:03Z" + 1000000000).unix() - t"2020-06-20T01:02:03Z".unix()`, nil, 1)
	expectRun(t, `out = t"2020-06-20T01:02:03Z" + 1 == t"2020-06-20T01:02:03Z"`, nil, false)
	expectRun(t, `out = (t"2020-06-20T01:02:03Z" + 1).unix_nano() - t"2020-06-20T01:02:03Z".unix_nano()`, nil, 1)

	// the two roles are deliberately NOT bridged: comparing an instant against a bare int would have
	// to pick one of them, so it stays an error. Convert explicitly instead.
	expectError(t, `t"2020-06-20T01:02:03Z" < 1592614923`, nil, "invalid_binary_operator")
	expectError(t, `1592614923 < t"2020-06-20T01:02:03Z"`, nil, "invalid_binary_operator")
	expectRun(t, `out = t"2020-06-20T01:02:03Z" == 1592614923`, nil, false)
	expectRun(t, `out = t"2020-06-20T01:02:03Z" < (1592614924).time()`, nil, true)
	expectRun(t, `out = t"2020-06-20T01:02:03Z".unix() < 1592614924`, nil, true)

	// float/decimal in conversion position: a unix timestamp read as sec.frac -- integer part is
	// seconds, fraction is the sub-second part (the encoding Python's time.time() produces).
	expectRun(t, `out = time(1704067200.5).string()`, nil, "2024-01-01T00:00:00.5Z")
	expectRun(t, `out = (1704067200.5).time().string()`, nil, "2024-01-01T00:00:00.5Z")
	expectRun(t, `out = time(1704067200.123456789d).string()`, nil, "2024-01-01T00:00:00.123456789Z")
	expectRun(t, `out = (1704067200.123456789d).time().string()`, nil, "2024-01-01T00:00:00.123456789Z")
	expectRun(t, `out = time(1704067200.123456789d).unix_nano()`, nil, 1704067200123456789)
	expectRun(t, `out = time(0.0).string()`, nil, "1970-01-01T00:00:00Z")
	expectRun(t, `out = time(-0.5).string()`, nil, "1969-12-31T23:59:59.5Z") // negative: pre-epoch
	expectRun(t, `out = time(-1.5d).string()`, nil, "1969-12-31T23:59:58.5Z")
	expectRun(t, `out = time(1704067200d) == time(1704067200)`, nil, true)

	// decimal is the exact path (base 10); float64 cannot spell most sub-second values, and the
	// documented consequence is visible here rather than hidden.
	expectRun(t, `out = time(1704067200.123).string()`, nil, "2024-01-01T00:00:00.122999907Z")
	expectRun(t, `out = time(1704067200.123d).string()`, nil, "2024-01-01T00:00:00.123Z")

	// declines: NaN/Inf and out-of-range raise, or answer the time(x, fallback) default
	expectError(t, `out = time(1e300)`, nil, "conversion: cannot convert float to time")
	expectError(t, `out = time(float("nan"))`, nil, "conversion: cannot convert float to time")
	expectError(t, `out = decimal("NaN")`, nil, "conversion: cannot convert string to decimal") // a parse never produces NaN
	// no free default form: two arguments are the layout reading
	expectError(t, `out = time(1e300, "fallback")`, nil, "invalid_argument_type: (time) argument first (text) expects type string or runes, got float")
	expectRun(t, `out = (1e300).time("fallback")`, nil, "fallback") // the member default is the fallible-conversion spelling

	// every int-shaped construction path is UTC, so wall-clock accessors never depend on the host's
	// timezone; an explicit zone in the input is data and is still preserved. A numeric STRING is no
	// longer a timestamp by itself — the layout names the unit.
	expectError(t, `out = time("1704067200")`, nil, "conversion: cannot convert string to time")
	expectRun(t, `out = time("1704067200", "unix").hour()`, nil, 0)
	expectRun(t, `out = time(1704067200).hour()`, nil, 0)
	expectRun(t, `out = time(1704067200.0).hour()`, nil, 0)
	expectRun(t, `out = time("2024-01-01T12:00:00+05:30").hour()`, nil, 12)

	// f-string / format() int-encoding specs, one per accessor
	expectRun(t, `ts = t"2020-06-20T01:02:03.000000004Z"; out = f"{ts:#unix}"`, nil, "1592614923")
	expectRun(t, `ts = t"2020-06-20T01:02:03.000000004Z"; out = f"{ts:#unixms}"`, nil, "1592614923000")
	expectRun(t, `ts = t"2020-06-20T01:02:03.000000004Z"; out = f"{ts:#unixmicro}"`, nil, "1592614923000000")
	expectRun(t, `ts = t"2020-06-20T01:02:03.000000004Z"; out = f"{ts:#unixnano}"`, nil, "1592614923000000004")
	expectRun(t, `out = time("2020-06-20 01:02:03.000000004Z").format("#unixnano")`, nil, "1592614923000000004")

	t.Run("canonical grammar", func(t *testing.T) {
		// one strict grammar for t"…", time(s) and the canonical layouts: fixed-width fields, 'T' or a space,
		// optional seconds and a 1-9 digit fraction, optional Z / ±HH:MM / ±HHMM; zoneless is UTC
		expectRun(t, `out = time("2026-08-29").string()`, nil, "2026-08-29T00:00:00Z")
		expectRun(t, `out = time("2026-08-29T15:04").string()`, nil, "2026-08-29T15:04:00Z")
		expectRun(t, `out = time("2026-08-29 15:04:05").string()`, nil, "2026-08-29T15:04:05Z") // the form #datetime writes
		expectRun(t, `out = time("2026-08-29T15:04:05.9999999+03:00").string()`, nil, "2026-08-29T15:04:05.9999999+03:00")
		expectRun(t, `out = time("2026-08-29T15:04:05+0300").zone_offset()`, nil, 10800)
		expectRun(t, `out = time("2026-08-29T15:04:05+00:00").zone_name()`, nil, "UTC")
		expectRun(t, `out = time("9999-12-31T23:59:59.9999999").year()`, nil, 9999) // .NET's DateTime.MaxValue
		expectRun(t, `out = time("0001-01-01T00:00:00").year()`, nil, 1)
		// everything else raises: no guessing, no normalization
		for _, bad := range []string{"2026-8-9", "12/01/2026", "Jan 2, 2026 3pm", "20260829", "1700000000",
			"2026-08-29t15:04:05z", "2026-02-30", "2026-08-29T24:00", "0000-01-01", "2026-08-29T15:04:05.1234567890",
			"2026-08-29\t15:04", "2026-08-29T15:04+24:00", ""} {
			expectError(t, fmt.Sprintf(`time("%s")`, bad), nil, "conversion: cannot convert string to time")
		}
		expectError(t, `time("2026-02-30")`, nil, "day 30 out of range 1..28")
		expectRun(t, `out = "2026-02-30".parse_time("iso", "fallback")`, nil, "fallback")
		// the member conversion reads the same grammar: s.time([default]) is time(s) with the member's default
		expectRun(t, `out = "2026-08-29".time().string()`, nil, "2026-08-29T00:00:00Z")
		expectRun(t, `out = u"2026-08-29T15:04".time().string()`, nil, "2026-08-29T15:04:00Z")
		expectRun(t, `out = "2026-02-30".time("fallback")`, nil, "fallback")
		expectError(t, `"2026-02-30".time()`, nil, "conversion: cannot convert string to time: day 30 out of range 1..28")
		expectError(t, `"29/08/2026".time()`, nil, "conversion: cannot convert string to time")
		expectError(t, `"2026-08-29".time(1, 2)`, nil, "wrong_num_arguments: (time) expected ([default]), got 2 arguments")
	})

	t.Run("layouts", func(t *testing.T) {
		// text -> time under a layout is parse_time: the layout is REQUIRED and the default comes after it
		expectRun(t, `out = "29/08/2026".parse_time("%d/%m/%Y").string()`, nil, "2026-08-29T00:00:00Z")
		expectRun(t, `out = u"29/08/2026".parse_time("%d/%m/%Y").string()`, nil, "2026-08-29T00:00:00Z")
		expectRun(t, `out = time("29/08/2026 03:04 PM", "%d/%m/%Y %I:%M %p").string()`, nil, "2026-08-29T15:04:00Z")
		expectRun(t, `out = time("2026-241", "%Y-%j").string()`, nil, "2026-08-29T00:00:00Z")
		expectRun(t, `out = time("Saturday, 29 August 2026", "%A, %d %B %Y").day()`, nil, 29)
		expectRun(t, `out = time("29 Aug 2026 10:00 +0530", "%d %b %Y %H:%M %z").zone_offset()`, nil, 19800)
		expectRun(t, `out = time("1700000000", "unix").string()`, nil, "2023-11-14T22:13:20Z")
		expectRun(t, `out = time("1700000000123", "unixms").string()`, nil, "2023-11-14T22:13:20.123Z")
		expectRun(t, `out = time("2026-08-29 15:04:05", "datetime").string()`, nil, "2026-08-29T15:04:05Z")
		expectRun(t, `out = "bad".parse_time("%d/%m/%Y", "fallback")`, nil, "fallback")
		expectRun(t, `out = "bad".parse_time("iso", undefined)`, nil, core.Undefined)
		expectError(t, `"2026-08-29".parse_time()`, nil, "wrong_num_arguments: (parse_time) expected (layout[, default]), got 0 arguments")
		expectError(t, `"2026-08-29".parse_time("iso", 1, 2)`, nil, "wrong_num_arguments: (parse_time) expected (layout[, default]), got 3 arguments")
		expectError(t, `"2026-08-29".parse_time(t"2026-01-01T00:00:00Z")`, nil, "invalid_argument_type")
		// a wrong LAYOUT is a script error, never a data miss: a default does not swallow it
		expectError(t, `"x".parse_time("%y", "fallback")`, nil, "invalid_value: (parse_time) directive %y cannot be parsed")
		expectError(t, `"x".parse_time("%Z", "fallback")`, nil, "invalid_value")
		expectError(t, `"x".parse_time("%V", "fallback")`, nil, "invalid_value")
		expectError(t, `"x".parse_time("%Q", "fallback")`, nil, "invalid_value: (parse_time) unknown directive %Q")
		expectError(t, `"x".parse_time("nope", "fallback")`, nil, "invalid_value: (parse_time) unknown layout")
		expectError(t, `"x".parse_time("time", "fallback")`, nil, "invalid_value")
		expectError(t, `"x".parse_time("rfc822", "fallback")`, nil, "invalid_value")
		expectError(t, `time("03:04", "%I:%M")`, nil, "%I needs %p")
		expectError(t, `time("1700000000 2026", "%s %Y")`, nil, "%s cannot be combined")
		// the data must exist and agree with itself
		expectError(t, `time("Monday 29 August 2026", "%A %d %B %Y")`, nil, "weekday Monday contradicts 2026-08-29")
		expectError(t, `time("31/02/2026", "%d/%m/%Y")`, nil, "day 31 out of range")
		expectError(t, `time("2026-08-29", "%d/%m/%Y")`, nil, "conversion: cannot convert string to time")
		expectError(t, `time(5, "%Y")`, nil, "invalid_argument_type: (time) argument first (text) expects type string or runes, got int")
	})

	t.Run("zero value", func(t *testing.T) {
		// time() is unix 0 — the same instant as date()'s midnight; truthiness compares against it
		expectRun(t, `out = time().string()`, nil, "1970-01-01T00:00:00Z")
		expectRun(t, `out = time().int()`, nil, 0)
		expectRun(t, `out = time().is_true()`, nil, false)
		expectRun(t, `out = t"1970-01-01T03:00:00+03:00".is_true()`, nil, false) // the same instant
		expectRun(t, `out = t"0001-01-01T00:00:00Z".is_true()`, nil, true)       // .NET's default(DateTime) is a real instant
		expectRun(t, `out = time({}) == time()`, nil, true)
	})

	t.Run("components and zones", func(t *testing.T) {
		expectRun(t, `out = time({year: 2026, month: 3, day: 29, hour: 15, zone: "Europe/Kyiv"}).string()`, nil, "2026-03-29T15:00:00+03:00")
		expectRun(t, `k := time({year: 2026, month: 3, day: 29, hour: 15, zone: "Europe/Kyiv"}); out = time(k.components()) == k && k.components().zone == "Europe/Kyiv"`, nil, true)
		expectRun(t, `out = "zone" in t"2026-03-29T15:00:00+03:00".components()`, nil, false) // a fixed offset has no zone name
		expectError(t, `t"2026-03-29T15:00:00+03:00".components().zone`, nil, `key_not_found: (field access) "zone" not found in record`)
		expectRun(t, `out = time({year: 2026, month: 10, day: 25, hour: 3, minute: 30, zone: "Europe/Kyiv", zone_offset: 7200}).string()`, nil, "2026-10-25T03:30:00+02:00")
		expectRun(t, `out = time({year: 2026, month: 10, day: 25, hour: 3, minute: 30, zone: "Europe/Kyiv", zone_offset: 10800}).string()`, nil, "2026-10-25T03:30:00+03:00")
		expectRun(t, `out = time({year: 2026, hour: 1, zone_offset: 3600}).string()`, nil, "2026-01-01T01:00:00+01:00")
		// a wall clock that does not name exactly one instant raises
		expectError(t, `time({year: 2026, month: 3, day: 29, hour: 3, minute: 30, zone: "Europe/Kyiv"})`, nil, "does not exist in zone Europe/Kyiv")
		expectError(t, `time({year: 2026, month: 10, day: 25, hour: 3, minute: 30, zone: "Europe/Kyiv"})`, nil, "occurs twice in zone Europe/Kyiv")
		expectError(t, `time({year: 2026, month: 7, day: 1, zone: "Europe/Kyiv", zone_offset: 7200})`, nil, "zone_offset 7200 does not match")
		// no normalization
		expectError(t, `time({year: 2026, month: 1, day: 32})`, nil, "day 32 out of range")
		expectError(t, `time({year: 2026, month: 13})`, nil, "month 13 out of range")
		expectError(t, `time({hour: 24})`, nil, "hour 24 out of range")
		expectError(t, `time({zone: "Local"})`, nil, `"Local" is not a zone name`)
		expectError(t, `time({zone: ""})`, nil, "a zone name is required")
		expectError(t, `time({zone: "No/Where"})`, nil, "unknown time zone No/Where")
		expectError(t, `time({zone: 3})`, nil, "invalid_argument_type")
		// in_zone: the same instant, viewed in a named zone
		expectRun(t, `out = t"2026-08-29T12:00:00Z".in_zone("Asia/Tokyo").string()`, nil, "2026-08-29T21:00:00+09:00")
		expectRun(t, `out = t"2026-08-29T12:00:00Z".in_zone("Asia/Tokyo") == t"2026-08-29T12:00:00Z"`, nil, true)
		expectRun(t, `out = t"2026-08-29T12:00:00+05:00".in_zone("UTC").string()`, nil, "2026-08-29T07:00:00Z")
		expectError(t, `t"2026-08-29T12:00:00Z".in_zone("Local")`, nil, "invalid_value")
		expectError(t, `t"2026-08-29T12:00:00Z".in_zone("")`, nil, "invalid_value")
		expectError(t, `t"2026-08-29T12:00:00Z".local()`, nil, "invalid_method")
	})

	t.Run("calendar arithmetic", func(t *testing.T) {
		// the end-of-month rule is required and only matters when the start is a month end
		expectRun(t, `out = t"2026-01-31T10:00:00Z".add_months(1, "clamp").string()`, nil, "2026-02-28T10:00:00Z")
		expectRun(t, `out = t"2026-04-30T10:00:00Z".add_months(1, "clamp").string()`, nil, "2026-05-30T10:00:00Z")
		expectRun(t, `out = t"2026-04-30T10:00:00Z".add_months(1, "last_day").string()`, nil, "2026-05-31T10:00:00Z")
		expectRun(t, `out = t"2024-02-29T00:00:00Z".add_years(1, "clamp").string()`, nil, "2025-02-28T00:00:00Z")
		expectRun(t, `out = t"2023-02-28T00:00:00Z".add_years(1, "last_day").string()`, nil, "2024-02-29T00:00:00Z")
		expectRun(t, `out = t"2026-03-15T10:00:00Z".add_months(-14, "clamp").string()`, nil, "2025-01-15T10:00:00Z")
		expectRun(t, `out = t"2026-12-31T23:59:59Z".add_days(1).string()`, nil, "2027-01-01T23:59:59Z")
		expectError(t, `t"2026-01-31T10:00:00Z".add_months(1)`, nil, "wrong_num_arguments")
		expectError(t, `t"2026-01-31T10:00:00Z".add_months(1, "lastday")`, nil, "unknown end-of-month rule \"lastday\", expected one of: clamp, last_day")
		expectError(t, `t"2026-01-31T10:00:00Z".add_months(1, "Clamp")`, nil, "unknown end-of-month rule")
		expectError(t, `t"9999-12-31T00:00:00Z".add_days(1)`, nil, "out of range")
		expectError(t, `t"2026-01-31T10:00:00Z".add_days(1.5)`, nil, "add_days")
		// the wall clock is kept in the time's own zone, under the same one-instant rule as construction
		expectRun(t, `a := time({year: 2026, month: 3, day: 27, hour: 12, zone: "Europe/Kyiv"}); out = a.add_days(3).string()`, nil, "2026-03-30T12:00:00+03:00")
		expectError(t, `time({year: 2026, month: 3, day: 28, hour: 3, minute: 30, zone: "Europe/Kyiv"}).add_days(1)`, nil, "does not exist in zone Europe/Kyiv")
		expectError(t, `time({year: 2026, month: 10, day: 24, hour: 3, minute: 30, zone: "Europe/Kyiv"}).add_days(1)`, nil, "occurs twice in zone Europe/Kyiv")
		expectRun(t, `out = time({year: 2026, month: 3, day: 28, hour: 3, minute: 30, zone: "Europe/Kyiv"}).utc().add_days(1).string()`, nil, "2026-03-29T01:30:00Z")
		// calendar facts, from the wall clock in the time's zone
		expectRun(t, `out = [t"2028-02-10T00:00:00Z".is_leap_year(), t"2028-02-10T00:00:00Z".days_in_month(), t"2027-06-01T00:00:00Z".days_in_year()]`, nil, ARR{true, 29, 365})
		expectRun(t, `out = t"2026-12-31T23:00:00Z".in_zone("Asia/Tokyo").days_in_year()`, nil, 365) // 2027-01-01 in Tokyo
	})
}

func TestDate(t *testing.T) {
	t.Run("literal and construction", func(t *testing.T) {
		expectRun(t, `out = d"2026-01-31".string()`, nil, "2026-01-31")
		expectRun(t, `out = type_name(d"2026-01-31")`, nil, "date")
		expectRun(t, `out = [is_date(d"2026-01-31"), is_date(t"2026-01-31T00:00:00Z"), is_date("2026-01-31")]`, nil, ARR{true, false, false})
		expectRun(t, `out = date("2026-01-31") == d"2026-01-31"`, nil, true)
		expectRun(t, `out = date("31/01/2026", "%d/%m/%Y") == d"2026-01-31"`, nil, true)
		expectRun(t, `out = "31/01/2026".parse_date("%d/%m/%Y") == d"2026-01-31"`, nil, true)
		expectRun(t, `out = u"2026-01-31".parse_date("date") == d"2026-01-31"`, nil, true)
		expectRun(t, `out = "2026-01-31".date() == d"2026-01-31"`, nil, true)
		expectRun(t, `out = u"2026-01-31".date() == d"2026-01-31"`, nil, true)
		expectRun(t, `out = date("Saturday 31 January 2026", "%A %d %B %Y").day()`, nil, 31)
		expectRun(t, `out = date("2026-031", "%Y-%j") == d"2026-01-31"`, nil, true)
		expectRun(t, `out = date({year: 2026, month: 1, day: 31}) == d"2026-01-31"`, nil, true)
		expectRun(t, `out = dict({year: 2026}).date() == d"2026-01-01"`, nil, true)
		expectRun(t, `out = date({}) == date()`, nil, true)
		expectRun(t, `out = (20484).date() == d"2026-01-31"`, nil, true) // epoch days
		expectRun(t, `out = date(20484) == d"2026-01-31"`, nil, true)
		expectRun(t, `out = date().string()`, nil, "1970-01-01")
		expectRun(t, `out = undefined.date(d"2026-01-31") == d"2026-01-31"`, nil, true)
		// strict: no clock, no zone, no normalization, nothing guessed
		for _, bad := range []string{"2026-1-31", "31/01/2026", "2026-02-30", "2026-01-31T00:00:00Z", "2026-01-31 ", "20260131", "0000-01-01", ""} {
			expectError(t, fmt.Sprintf(`date("%s")`, bad), nil, "conversion: cannot convert string to date")
		}
		expectError(t, `date("2026-02-30")`, nil, "day 30 out of range 1..28")
		expectError(t, `date({year: 2026, month: 2, day: 29})`, nil, "(date) day 29 out of range 1..28")
		expectError(t, `date({year: 2026, hour: 1})`, nil, `(date) unknown component "hour"`)
		expectError(t, `date(3652059)`, nil, "conversion: cannot convert int to date") // one past 9999-12-31
		expectError(t, `date(1.5)`, nil, "conversion")
		expectError(t, `date(undefined)`, nil, "value is missing")
		expectError(t, `undefined.date()`, nil, "value is missing")
		// the member conversion reads the strict form; a default is answered as-is on a miss
		expectRun(t, `out = "31/01/2026".date(undefined)`, nil, core.Undefined)
		expectError(t, `"31/01/2026".date()`, nil, "conversion: cannot convert string to date")
		expectError(t, `"2026-01-31".date(1, 2)`, nil, "wrong_num_arguments: (date) expected ([default]), got 2 arguments")
		// layouts: parse_date requires one, and a wrong layout raises even with a default
		expectError(t, `"2026-01-31".parse_date()`, nil, "wrong_num_arguments: (parse_date) expected (layout[, default]), got 0 arguments")
		expectError(t, `"2026-01-31".parse_date(d"2026-01-01")`, nil, "invalid_argument_type")
		expectRun(t, `out = "bad".parse_date("date", undefined)`, nil, core.Undefined)
		expectError(t, `"x".parse_date("%H", undefined)`, nil, "directive %H is not available on a date")
		expectError(t, `"x".parse_date("iso", undefined)`, nil, `unknown date layout "iso"`)
		expectError(t, `"x".parse_date("%y", undefined)`, nil, "directive %y cannot be parsed")
		expectError(t, `date(5, "%Y")`, nil, "invalid_argument_type: (date) argument first (text) expects type string or runes, got int")
	})

	t.Run("operators", func(t *testing.T) {
		expectRun(t, `out = d"2026-01-31" + 1 == d"2026-02-01"`, nil, true)
		expectRun(t, `out = 1 + d"2026-01-31" == d"2026-02-01"`, nil, true)
		expectRun(t, `out = d"2026-01-31" - 31 == d"2025-12-31"`, nil, true)
		expectRun(t, `out = d"2026-03-01" - d"2026-02-01"`, nil, 28)
		expectRun(t, `out = [d"2026-01-31" < d"2026-02-01", d"2026-01-31" >= d"2026-02-01"]`, nil, ARR{true, false})
		expectRun(t, `out = [d"2026-01-31" == d"2026-01-31", d"2026-01-31" == 20484, d"2026-01-31" == t"2026-01-31T00:00:00Z"]`, nil, ARR{true, false, false})
		expectRun(t, `out = [d"2026-03-01", d"2026-01-01", d"2026-02-01"].sort()[0] == d"2026-01-01"`, nil, true)
		expectRun(t, `out = min(d"2026-02-01", d"2026-01-31") == d"2026-01-31"`, nil, true)
		expectError(t, `d"2026-01-31" + d"2026-01-31"`, nil, "invalid_binary_operator")
		expectError(t, `d"2026-01-31" * 2`, nil, "invalid_binary_operator")
		expectError(t, `d"2026-01-31" + 1.5`, nil, "invalid_binary_operator")
		expectError(t, `d"2026-01-31" < 5`, nil, "invalid_binary_operator")
		expectError(t, `d"2026-01-31" < t"2026-01-31T00:00:00Z"`, nil, "invalid_binary_operator")
		expectError(t, `5 - d"2026-01-31"`, nil, "invalid_binary_operator")
		expectError(t, `d"9999-12-31" + 1`, nil, "date out of range")
		expectError(t, `d"0001-01-01" - 1`, nil, "date out of range")
	})

	t.Run("members", func(t *testing.T) {
		expectRun(t, `d := d"2026-01-31"; out = [d.year(), d.month(), d.day(), d.week_day(), d.week_day_name(), d.month_name(), d.year_day()]`, nil, ARR{2026, 1, 31, 6, "Saturday", "January", 31})
		expectRun(t, `d := d"2028-02-10"; out = [d.start_of_month().string(), d.end_of_month().string(), d.is_end_of_month(), d.is_leap_year(), d.days_in_year(), d.days_in_month()]`, nil, ARR{"2028-02-01", "2028-02-29", false, true, 366, 29})
		expectRun(t, `out = d"2026-01-31".add_days(30).string()`, nil, "2026-03-02")
		expectRun(t, `out = d"2026-01-31".add_months(1, "clamp").string()`, nil, "2026-02-28")
		expectRun(t, `out = d"2026-04-30".add_months(1, "clamp").string()`, nil, "2026-05-30")
		expectRun(t, `out = d"2026-04-30".add_months(1, "last_day").string()`, nil, "2026-05-31")
		expectRun(t, `out = d"2024-02-29".add_years(1, "clamp").string()`, nil, "2025-02-28")
		expectRun(t, `out = d"2023-02-28".add_years(1, "last_day").string()`, nil, "2024-02-29")
		expectRun(t, `out = d"2026-05-31".months_since(d"2026-01-31", "clamp")`, nil, ARR{4, 0})
		expectRun(t, `out = d"2026-05-30".months_since(d"2026-04-30", "last_day")`, nil, ARR{0, 30})
		expectRun(t, `out = d"2026-01-01".months_since(d"2026-03-15", "clamp")`, nil, ARR{-2, -14})
		expectRun(t, `m, days := d"2026-07-20".months_since(d"2026-01-31", "clamp"); out = d"2026-01-31".add_months(m, "clamp") + days == d"2026-07-20"`, nil, true)
		expectError(t, `d"2026-01-31".add_months(1)`, nil, "wrong_num_arguments")
		expectError(t, `d"2026-01-31".add_months(1, "Clamp")`, nil, "unknown end-of-month rule")
		expectError(t, `d"2026-01-31".months_since(t"2026-01-01T00:00:00Z", "clamp")`, nil, "invalid_argument_type")
		expectError(t, `d"9999-12-31".add_months(1, "clamp")`, nil, "out of range")
		expectError(t, `d"2026-01-31".min(d"2026-02-01")`, nil, "invalid_method") // the global min() is the spelling
		expectError(t, `d"2026-01-31".hour()`, nil, "invalid_method")
	})

	t.Run("time bridge", func(t *testing.T) {
		// time -> date: the civil day in the time's own zone, or in a named zone
		expectRun(t, `out = t"2026-03-31T23:30:00Z".date().string()`, nil, "2026-03-31")
		expectRun(t, `out = date(t"2026-03-31T23:30:00Z").string()`, nil, "2026-03-31")
		expectRun(t, `out = t"2026-03-31T23:30:00Z".date_in("Europe/Kyiv").string()`, nil, "2026-04-01") // the UTC-vs-local-day hazard
		expectRun(t, `out = t"2026-03-31T23:30:00Z".in_zone("Europe/Kyiv").date().string()`, nil, "2026-04-01")
		expectError(t, `t"2026-03-31T23:30:00Z".date_in("Local")`, nil, "invalid_value")
		// date -> time: midnight UTC, or the first instant of the day in a zone
		expectRun(t, `out = d"2026-01-31".time().string()`, nil, "2026-01-31T00:00:00Z")
		expectRun(t, `out = time(d"2026-01-31").string()`, nil, "2026-01-31T00:00:00Z")
		expectRun(t, `out = d"2026-01-31".time_in("Europe/Kyiv").string()`, nil, "2026-01-31T00:00:00+02:00")
		expectRun(t, `out = d"2026-09-06".time_in("America/Santiago").string()`, nil, "2026-09-06T01:00:00-03:00") // midnight is skipped
		expectRun(t, `d := d"2026-09-06"; out = d.time_in("America/Santiago").date_in("America/Santiago") == d`, nil, true)
		expectRun(t, `out = date().time() == time()`, nil, true) // the zero values agree
	})

	t.Run("conversions, render, codecs", func(t *testing.T) {
		expectRun(t, `out = [d"2026-01-31".int(), date().int(), d"1969-12-31".int()]`, nil, ARR{20484, 0, -1})
		expectRun(t, `out = d"2026-01-31".components()`, nil, MAP{"year": 2026, "month": 1, "day": 31})
		expectRun(t, `d := d"2026-01-31"; out = date(d.components()) == d && d.int().date() == d && date(d.string()) == d`, nil, true)
		expectRun(t, `out = d"2026-01-31".runes()`, nil, []rune("2026-01-31"))
		expectRun(t, `out = [date().is_true(), d"2026-01-31".is_true(), d"0001-01-01".is_true()]`, nil, ARR{false, true, true})
		expectRun(t, `d := d"2026-01-31"; out = [f"{d}", f"{d:#%d/%m/%Y}", f"{d:#%A %e %B %Y}", d.format("#iso"), f"{d:v}", f"{d:>12}"]`, nil, ARR{"2026-01-31", "31/01/2026", "Saturday 31 January 2026", "2026-01-31", `date("2026-01-31")`, "  2026-01-31"})
		expectError(t, `d"2026-01-31".format("#%H")`, nil, "directive %H is not available on a date")
		expectError(t, `d"2026-01-31".format("#datetime")`, nil, "not available on a date")
		expectRun(t, `out = import("json").encode(d"2026-01-31").string()`, nil, `"2026-01-31"`)
		expectRun(t, `out = [d"2026-01-31".copy() == d"2026-01-31", d"2026-01-31".freeze() == d"2026-01-31"]`, nil, ARR{true, true})
	})
}

func TestUUID(t *testing.T) {
	const canon = "f81d4fae-7dec-11d0-a765-00a0c91e6bf6"
	t.Run("construction and text", func(t *testing.T) {
		expectRun(t, `out = type_name(uuid())`, nil, "uuid")
		expectRun(t, `out = [is_uuid(uuid()), is_uuid("`+canon+`"), is_uuid(b"\x00" * 16)]`, nil, ARR{true, false, false})
		expectRun(t, `out = uuid().string()`, nil, "00000000-0000-0000-0000-000000000000")
		// the four spellings, in any case, read the same value; rendering is always canonical lowercase
		for _, s := range []string{canon, "F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6", "{f81d4fae-7dec-11d0-a765-00a0c91e6bf6}",
			"{F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6}", "urn:uuid:f81d4fae-7dec-11d0-a765-00a0c91e6bf6",
			"urn:uuid:F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6", "f81d4fae7dec11d0a76500a0c91e6bf6", "F81D4FAE7DEC11D0A76500A0C91E6BF6"} {
			expectRun(t, fmt.Sprintf(`out = uuid("%s").string()`, s), nil, canon)
			expectRun(t, fmt.Sprintf(`out = "%s".uuid().string()`, s), nil, canon)
			expectRun(t, fmt.Sprintf(`out = u"%s".uuid().string()`, s), nil, canon)
			expectRun(t, fmt.Sprintf(`out = uuid(u"%s").string()`, s), nil, canon)
		}
		// refused text: whitespace, a misplaced dash, 31 / 33 hex digits, a non-hex digit, empty
		for _, bad := range []string{" " + canon, canon + " ", canon + "\\n", "f81d4fae7-dec-11d0-a765-00a0c91e6bf6",
			"f81d4fae-7dec11d0-a765-00a0c91e6bf6", "f81d4fae7dec11d0a76500a0c91e6bf", "f81d4fae7dec11d0a76500a0c91e6bf6a",
			"g81d4fae-7dec-11d0-a765-00a0c91e6bf6", "{" + canon, "urn:" + canon, "URN:UUID:" + canon, ""} {
			expectError(t, fmt.Sprintf(`uuid("%s")`, bad), nil, "conversion: cannot convert string to uuid: expected 8-4-4-4-12 hex digits")
			expectError(t, fmt.Sprintf(`"%s".uuid()`, bad), nil, "conversion: cannot convert string to uuid: expected 8-4-4-4-12 hex digits")
			expectError(t, fmt.Sprintf(`u"%s".uuid()`, bad), nil, "conversion: cannot convert runes to uuid: expected 8-4-4-4-12 hex digits")
			expectError(t, fmt.Sprintf(`uuid(u"%s")`, bad), nil, "conversion: cannot convert runes to uuid")
			expectRun(t, fmt.Sprintf(`out = "%s".uuid(undefined)`, bad), nil, core.Undefined)
			expectRun(t, fmt.Sprintf(`out = u"%s".uuid(7)`, bad), nil, 7)
		}
		// an octet escape in runes is text no uuid spells
		expectError(t, `(u"\udcf8" + u"81d4fae-7dec-11d0-a765-00a0c91e6bf6").uuid()`, nil, "conversion: cannot convert runes to uuid")
		// the trailing default is the member's alone
		expectError(t, `uuid("bad", undefined)`, nil, "wrong_num_arguments: (uuid) expected ([x]), got 2 arguments")
		expectError(t, `"x".uuid(1, 2)`, nil, "wrong_num_arguments: (uuid) expected ([default]), got 2 arguments")
		// no conversion from anything else
		for _, src := range []string{`1`, `1.5`, `true`, `1d`, `d"2026-01-31"`, `time()`, `[1]`, `{}`, `byte(1)`, `'a'`, `error("x")`} {
			expectError(t, `uuid(`+src+`)`, nil, "conversion")
		}
		expectError(t, `uuid(undefined)`, nil, "conversion: cannot convert undefined to uuid: value is missing")
		expectError(t, `undefined.uuid()`, nil, "value is missing")
		expectRun(t, `out = undefined.uuid(uuid()) == uuid()`, nil, true)
		// a uuid converts to itself
		expectRun(t, `u := uuid("`+canon+`"); out = uuid(u) == u && u.uuid() == u && u.uuid(1) == u`, nil, true)
	})

	t.Run("bytes", func(t *testing.T) {
		expectRun(t, `out = (b"\x00" * 16).uuid() == uuid()`, nil, true)
		expectRun(t, `out = uuid(b"\xff" * 16).string()`, nil, "ffffffff-ffff-ffff-ffff-ffffffffffff")
		expectRun(t, `out = uuid(b"\xf8\x1d\x4f\xae\x7d\xec\x11\xd0\xa7\x65\x00\xa0\xc9\x1e\x6b\xf6").string()`, nil, canon)
		for _, n := range []int{0, 15, 17, 32, 36} {
			expectError(t, fmt.Sprintf(`uuid(b"\x00" * %d)`, n), nil, fmt.Sprintf("conversion: cannot convert bytes to uuid: expected 16 octets, got %d", n))
			expectError(t, fmt.Sprintf(`(b"\x00" * %d).uuid()`, n), nil, "conversion: cannot convert bytes to uuid")
			expectRun(t, fmt.Sprintf(`out = (b"\x00" * %d).uuid(undefined)`, n), nil, core.Undefined)
		}
		// bytes are never text
		expectError(t, `uuid(bytes("`+canon+`"))`, nil, "conversion: cannot convert bytes to uuid: expected 16 octets, got 36")
		expectRun(t, `out = uuid(string(bytes("`+canon+`"))).string()`, nil, canon)
		// the octets out, and back
		expectRun(t, `u := uuid("`+canon+`"); out = u.bytes()`, nil, []byte{0xf8, 0x1d, 0x4f, 0xae, 0x7d, 0xec, 0x11, 0xd0, 0xa7, 0x65, 0x00, 0xa0, 0xc9, 0x1e, 0x6b, 0xf6})
		expectRun(t, `u := uuid("`+canon+`"); out = [u.bytes() != u.string().bytes(), uuid(u.bytes()) == u, uuid(u.string()) == u, uuid(u.runes()) == u]`, nil, ARR{true, true, true, true})
		expectRun(t, `u := uuid("`+canon+`"); b := u.bytes(); b[0] = b'\x00'; out = u.string()`, nil, canon) // a new, mutable body
		expectRun(t, `out = is_immutable(uuid().bytes())`, nil, false)
	})

	t.Run("conversions out", func(t *testing.T) {
		expectRun(t, `out = uuid("`+canon+`").string()`, nil, canon)
		expectRun(t, `out = uuid("`+canon+`").runes()`, nil, []rune(canon))
		expectRun(t, `out = string(uuid("`+canon+`"))`, nil, canon)
		expectRun(t, `out = uuid("`+canon+`").array() == [uuid("`+canon+`")]`, nil, true)
		expectRun(t, `out = uuid().string(1)`, nil, "00000000-0000-0000-0000-000000000000") // total: the default is never used
		for _, conv := range []string{"int", "float", "decimal", "bool", "date", "byte", "rune", "dict", "record"} {
			expectError(t, conv+`(uuid())`, nil, "conversion: cannot convert uuid to "+conv+": no conversion exists")
		}
		expectError(t, `uuid().int()`, nil, "invalid_method")
	})

	t.Run("time", func(t *testing.T) {
		// RFC 9562 Appendix A: the same instant as v1, v6 and v7
		for _, s := range []string{"C232AB00-9414-11EC-B3C8-9F6BDECED846", "1EC9414C-232A-6B00-B3C8-9F6BDECED846", "017F22E2-79B0-7CC3-98C4-DC0C0C07398F"} {
			expectRun(t, `out = uuid("`+s+`").time().string()`, nil, "2022-02-22T19:22:22Z")
			expectRun(t, `out = time(uuid("`+s+`")).string()`, nil, "2022-02-22T19:22:22Z")
		}
		// sub-second precision: v1/v6 count 100 ns, v7 milliseconds (rand_a is not read)
		expectRun(t, `out = uuid("c232ab01-9414-11ec-b3c8-9f6bdeced846").time().string()`, nil, "2022-02-22T19:22:22.0000001Z")
		expectRun(t, `out = uuid("017f22e2-79b1-7fff-98c4-dc0c0c07398f").time().string()`, nil, "2022-02-22T19:22:22.001Z")
		// the v1/v6 epoch, 1582-10-15, and the v7 epoch, 1970-01-01
		expectRun(t, `out = uuid("00000000-0000-1000-8000-000000000000").time().string()`, nil, "1582-10-15T00:00:00Z")
		expectRun(t, `out = uuid("00000000-0000-6000-8000-000000000000").time().string()`, nil, "1582-10-15T00:00:00Z")
		expectRun(t, `out = uuid("00000000-0000-7000-8000-000000000000").time().string()`, nil, "1970-01-01T00:00:00Z")
		// no timestamp: another version, or another variant whatever its version digit
		for _, s := range []string{"919108f7-52d1-4320-9bac-f847db4148a8", "00000000-0000-0000-0000-000000000000", "ffffffff-ffff-ffff-ffff-ffffffffffff",
			"5c146b14-3c52-8afd-938a-375d0df1fbf6", "a6c4c1f4-6b9f-3d8e-8c0f-111111111111", "886313e1-3b8a-5372-9b90-0c9aee199e5d", "017f22e2-79b0-2cc3-98c4-dc0c0c07398f"} {
			expectError(t, `uuid("`+s+`").time()`, nil, "conversion: cannot convert uuid to time: ")
			expectRun(t, `out = uuid("`+s+`").time(undefined)`, nil, core.Undefined)
		}
		expectError(t, `time(uuid("919108f7-52d1-4320-9bac-f847db4148a8"))`, nil, "conversion: cannot convert uuid to time: version 4 has no timestamp")
		// a Microsoft (110x), NCS (0xxx) or reserved (111x) variant with version digit 7, 1 or 6
		for _, s := range []string{"017f22e2-79b0-7cc3-c8c4-dc0c0c07398f", "017f22e2-79b0-7cc3-18c4-dc0c0c07398f",
			"c232ab00-9414-11ec-e3c8-9f6bdeced846", "1ec9414c-232a-6b00-03c8-9f6bdeced846"} {
			expectError(t, `uuid("`+s+`").time()`, nil, "conversion: cannot convert uuid to time: not an RFC 9562 uuid")
			expectError(t, `time(uuid("`+s+`"))`, nil, "conversion: cannot convert uuid to time: not an RFC 9562 uuid")
			expectRun(t, `out = uuid("`+s+`").time(0)`, nil, 0)
		}
		expectError(t, `uuid().time(1, 2)`, nil, "wrong_num_arguments")
	})

	t.Run("version", func(t *testing.T) {
		for s, v := range map[string]int{"00000000-0000-0000-0000-000000000000": 0, "ffffffff-ffff-ffff-ffff-ffffffffffff": 15,
			canon: 1, "919108f7-52d1-4320-9bac-f847db4148a8": 4, "1ec9414c-232a-6b00-b3c8-9f6bdeced846": 6,
			"017f22e2-79b0-7cc3-98c4-dc0c0c07398f": 7, "5c146b14-3c52-8afd-938a-375d0df1fbf6": 8,
			"017f22e2-79b0-7cc3-c8c4-dc0c0c07398f": 7} { // the raw digit, whatever the variant
			expectRun(t, `out = uuid("`+s+`").version()`, nil, v)
		}
		expectError(t, `uuid().version(1)`, nil, "wrong_num_arguments: (version) expected (), got 1 argument")
	})

	t.Run("format", func(t *testing.T) {
		u := `u := uuid("` + canon + `"); `
		for spec, want := range map[string]string{
			"":         canon,
			"X":        "F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6",
			"#urn":     "urn:uuid:" + canon,
			"X#urn":    "urn:uuid:F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6",
			"#braces":  "{" + canon + "}",
			"X#braces": "{F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6}",
			"#hex":     "f81d4fae7dec11d0a76500a0c91e6bf6",
			"X#hex":    "F81D4FAE7DEC11D0A76500A0C91E6BF6",
			"v":        `uuid("` + canon + `")`,
			"T":        "uuid",
			">40":      "    " + canon,
			"*^40X":    "**F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6**",
			"<38#hex":  "f81d4fae7dec11d0a76500a0c91e6bf6      ",
		} {
			expectRun(t, u+`out = u.format("`+spec+`")`, nil, want)
			expectRun(t, u+`out = f"{u:`+spec+`}"`, nil, want)
		}
		expectRun(t, u+`out = format(u)`, nil, canon)
		expectRun(t, u+`out = f"{u}"`, nil, canon)
		for _, spec := range []string{"#base64", "#", "#HEX", "#urn#hex"} {
			expectError(t, u+`u.format("`+spec+`")`, nil, "formatting: uuid: unknown render")
		}
		expectError(t, u+`u.format(1)`, nil, "invalid_argument_type")
		expectError(t, u+`u.format("#base64")`, nil, `formatting: uuid: unknown render "#base64"`)
		for _, spec := range []string{"x", "s", "d", "x#hex", "+", ",", ".3", "08", "~", "!X"} {
			expectError(t, u+`u.format("`+spec+`")`, nil, "unsupported_format_spec")
		}
	})

	t.Run("operators", func(t *testing.T) {
		a, b := `uuid("017f22e2-79b0-7cc3-98c4-dc0c0c07398f")`, `uuid("017f22e2-79b1-7cc3-98c4-dc0c0c07398f")`
		expectRun(t, `out = [`+a+` == `+a+`, `+a+` != `+b+`, `+a+` == "017f22e2-79b0-7cc3-98c4-dc0c0c07398f", "017f22e2-79b0-7cc3-98c4-dc0c0c07398f" == `+a+`, uuid() == 0, uuid() == undefined]`,
			nil, ARR{true, true, false, false, false, false})
		expectRun(t, `out = [`+a+` < `+b+`, `+a+` <= `+b+`, `+a+` > `+b+`, `+a+` >= `+b+`, `+a+` >= `+a+`]`, nil, ARR{true, true, false, false, true})
		expectRun(t, `out = [uuid() < uuid("ffffffff-ffff-ffff-ffff-ffffffffffff")]`, nil, ARR{true})
		// sort / min / max / unique work through the operators
		expectRun(t, `x := [`+b+`, uuid("ffffffff-ffff-ffff-ffff-ffffffffffff"), `+a+`, uuid(), `+b+`]; out = x.sort().map(func(u) { return u.string()[:8] })`,
			nil, ARR{"00000000", "017f22e2", "017f22e2", "017f22e2", "ffffffff"})
		expectRun(t, `out = [`+b+`, `+a+`].sort() == [`+a+`, `+b+`]`, nil, true)
		expectRun(t, `out = min(`+b+`, `+a+`) == `+a+` && max(`+b+`, `+a+`) == `+b, nil, true)
		expectRun(t, `out = [`+a+`, `+b+`, `+a+`].unique().len()`, nil, 2)
		expectRun(t, `out = [`+a+`, `+b+`].contains(`+a+`)`, nil, true)
		// a dict keyed by the canonical text
		expectRun(t, `out = {}; out[string(`+a+`)] = 1`, nil, MAP{"017f22e2-79b0-7cc3-98c4-dc0c0c07398f": 1})
		for _, expr := range []string{a + ` + ` + b, a + ` - ` + b, a + ` * 2`, a + ` / 2`, a + ` % 2`, a + ` + 1`, `1 + ` + a, a + ` + "x"`, `"x" + ` + a,
			a + ` < 1`, `1 < ` + a, a + ` < "x"`, `"x" < ` + a, a + ` < time()`, a + ` & ` + b, a + ` | ` + b, a + ` ^ ` + b, a + ` << 1`} {
			expectError(t, `out = `+expr, nil, "invalid_binary_operator")
		}
		expectError(t, `out = -`+a, nil, "invalid_unary_operator")
		expectError(t, `out = ^`+a, nil, "invalid_unary_operator")
		expectError(t, `out = 1 in `+a, nil, "invalid_binary_operator")
		expectError(t, `out = "0" in `+a, nil, "invalid_binary_operator")
		expectRun(t, `out = `+a+` in [`+b+`, `+a+`]`, nil, true) // the container's in, by ==
	})

	t.Run("truthiness and universal members", func(t *testing.T) {
		expectRun(t, `out = [!!uuid(), !!uuid("00000000-0000-0000-0000-000000000001"), uuid().is_true(), is_true(uuid("`+canon+`"))]`, nil, ARR{false, true, false, true})
		expectRun(t, `out = uuid() ? "set" : "nil"`, nil, "nil")
		expectRun(t, `u := uuid("`+canon+`"); out = [u.copy() == u, u.freeze() == u, copy(u) == u, is_immutable(u)]`, nil, ARR{true, true, true, true})
		expectError(t, `len(uuid())`, nil, "invalid_argument_type")
		expectError(t, `uuid().len()`, nil, "invalid_method")
		// the canonical text where text is joined
		expectRun(t, `out = ["id", uuid("`+canon+`")].join("=")`, nil, "id="+canon)
	})

	t.Run("codecs", func(t *testing.T) {
		expectRun(t, `json := import("json"); out = json.encode(uuid("`+canon+`")).string()`, nil, `"`+canon+`"`)
		expectRun(t, `json := import("json"); out = json.encode({id: uuid("`+canon+`")}).string()`, nil, `{"id":"`+canon+`"}`)
		expectRun(t, `json := import("json"); out = type_name(json.decode(json.encode(uuid("`+canon+`"))))`, nil, "string")
		expectRun(t, `json := import("json"); out = uuid(json.decode(json.encode(uuid("`+canon+`")))) == uuid("`+canon+`")`, nil, true)
	})

	t.Run("literal", func(t *testing.T) {
		o3 := Opts().Optimize(compiler.O3())
		// the four spellings, in any case, are one constant, rendered canonically
		for _, s := range []string{canon, "F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6", "{f81d4fae-7dec-11d0-a765-00a0c91e6bf6}",
			"{F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6}", "urn:uuid:f81d4fae-7dec-11d0-a765-00a0c91e6bf6",
			"urn:uuid:F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6", "f81d4fae7dec11d0a76500a0c91e6bf6", "F81D4FAE7DEC11D0A76500A0C91E6BF6"} {
			for _, opts := range []*testOpts{nil, o3} {
				expectRun(t, fmt.Sprintf(`out = uuid"%s".string()`, s), opts, canon)
				expectRun(t, fmt.Sprintf(`out = uuid"%s" == uuid("%s")`, s, canon), opts, true)
			}
		}
		for _, opts := range []*testOpts{nil, o3} {
			expectRun(t, `out = type_name(uuid"`+canon+`")`, opts, "uuid")
			expectRun(t, `u := uuid"`+canon+`"; out = f"{u:v}"`, opts, `uuid("`+canon+`")`)
			expectRun(t, `out = [is_immutable(uuid"`+canon+`"), uuid"00000000-0000-0000-0000-000000000000".is_true()]`, opts, ARR{true, false})
			expectRun(t, `out = uuid"`+canon+`" < uuid"ffffffff-ffff-ffff-ffff-ffffffffffff"`, opts, true)
			// the prefix is read by the scanner: the literal works where the name uuid is shadowed
			expectRun(t, `uuid := 5; out = [uuid, uuid"`+canon+`".string()]`, opts, ARR{5, canon})
			expectRun(t, `f := func(uuid) { return uuid"`+canon+`".version() + uuid }; out = f(1)`, opts, 2)
			// a constant in a loop: every evaluation answers the same value
			expectRun(t, `a := []; for i := 0; i < 3; i++ { a.push_in_place(uuid"`+canon+`") }; out = a[0] == a[2]`, opts, true)
		}
		// a bare uuid is still the name
		expectRun(t, `out = uuid().string()`, nil, "00000000-0000-0000-0000-000000000000")
		// bad text is a compile error at the literal
		for _, bad := range []string{" " + canon, canon + " ", "f81d4fae7-dec-11d0-a765-00a0c91e6bf6",
			"f81d4fae7dec11d0a76500a0c91e6bf", "g81d4fae-7dec-11d0-a765-00a0c91e6bf6", "urn:" + canon, ""} {
			_, err := kavun.NewScript([]byte("x := 1\ny := uuid\"" + bad + "\"")).Compile()
			require.Error(t, err, bad)
			require.True(t, strings.Contains(err.Error(), "Parse Error: illegal uuid literal\n\tat (main):2:6"), "%q: %s", bad, err.Error())
		}
	})
}

// TestUUIDModule pins the uuid module: the RFC 9562 layouts of v1/v4/v6/v7/v8, the per-generator ordering state, and
// that every random part comes from the generator argument (so a seed reproduces the sequence).
func TestUUIDModule(t *testing.T) {
	const pre = `v1, v4, v6, v7, v8, namespace_dns := import("uuid"); rand := import("rand"); `
	// bits reads the version digit, the variant bits, and the multicast bit of the node (octet 10).
	const bits = `bits := func(u) { b := u.bytes(); return [int(b[6]) >> 4, int(b[8]) >> 6, int(b[10]) & 1] }; `

	t.Run("module", func(t *testing.T) {
		expectRun(t, `out = type_name(import("uuid"))`, nil, "module")
		expectRun(t, `u := import("uuid"); out = [u.namespace_dns.string(), u.namespace_url.string(), u.namespace_oid.string(), u.namespace_x500.string(), u.max_uuid.string()]`, nil,
			ARR{"6ba7b810-9dad-11d1-80b4-00c04fd430c8", "6ba7b811-9dad-11d1-80b4-00c04fd430c8", "6ba7b812-9dad-11d1-80b4-00c04fd430c8",
				"6ba7b814-9dad-11d1-80b4-00c04fd430c8", "ffffffff-ffff-ffff-ffff-ffffffffffff"})
		expectRun(t, `namespace_url, max_uuid := import("uuid"); out = [type_name(namespace_url), max_uuid == uuid(b"\xff" * 16)]`, nil, ARR{"uuid", true})
		expectError(t, `v7, v9 := import("uuid")`, nil, "module 'uuid' has no member 'v9'")
		// pure: importable without a grant, at both gates
		require.True(t, slices.Contains(core.PureModuleNames(), "uuid"))
		c, err := kavun.NewScript([]byte(`v8, namespace_dns := import("uuid"); out = v8(namespace_dns, "x").version()`), "out").Compile()
		require.NoError(t, err)
		require.NoError(t, c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
		v, err := c.Get("out")
		require.NoError(t, err)
		require.Equal(t, int64(8), v.Interface())
	})

	t.Run("v8", func(t *testing.T) {
		// RFC 9562 Appendix B.2
		expectRun(t, pre+`out = v8(namespace_dns, "www.example.com").string()`, nil, "5c146b14-3c52-8afd-938a-375d0df1fbf6")
		expectRun(t, pre+`u := v8(namespace_dns, "www.example.com"); out = [u == v8(namespace_dns, u"www.example.com"), u == v8(namespace_dns, b"www.example.com"), u.version()]`, nil, ARR{true, true, 8})
		// a runes name hashes as its text's octets, octet escapes included
		expectRun(t, pre+`out = v8(namespace_dns, u"caf\xe9") == v8(namespace_dns, "caf\xe9") && v8(namespace_dns, "caf\xe9") == v8(namespace_dns, b"caf\xe9")`, nil, true)
		expectRun(t, pre+`out = [v8(namespace_dns, "a") != v8(namespace_dns, "b"), v8(namespace_dns, "a") != v8(import("uuid").namespace_url, "a"), v8(uuid(), "").version()]`, nil, ARR{true, true, 8})
		expectRun(t, pre+bits+`out = bits(v8(namespace_dns, "x")).slice(0, 2)`, nil, ARR{8, 2})
		expectError(t, pre+`v8("x", "y")`, nil, "invalid_argument_type: (uuid.v8) argument first expects type uuid, got string")
		expectError(t, pre+`v8(namespace_dns, 1)`, nil, "invalid_argument_type: (uuid.v8) argument second expects type string, runes or bytes, got int")
		expectError(t, pre+`v8(namespace_dns)`, nil, "wrong_num_arguments: (uuid.v8) expected (ns, name), got 1 argument")
	})

	t.Run("v4", func(t *testing.T) {
		// the octets of draw_bytes(16), version and variant set over them; the generator advances the same way
		expectRun(t, pre+`g1 := rand.generator(5); g2 := rand.generator(5)
u := v4(g1); b := g2.draw_bytes(16)
b[6] = byte((int(b[6]) & 0x0f) | 0x40); b[8] = byte((int(b[8]) & 0x3f) | 0x80)
out = [u == uuid(b), u.version(), g1.draw_int() == g2.draw_int()]`, nil, ARR{true, 4, true})
		expectRun(t, pre+bits+`g := rand.generator(1); out = [bits(v4(g)).slice(0, 2), v4(g) != v4(g)]`, nil, ARR{ARR{4, 2}, true})
		expectError(t, pre+`v4(1)`, nil, "invalid_argument_type: (uuid.v4) argument first expects type rand.generator, got int")
		expectError(t, pre+`v4()`, nil, "wrong_num_arguments: (uuid.v4) expected (g), got 0 arguments")
	})

	t.Run("seeded determinism", func(t *testing.T) {
		expectRun(t, pre+`seq := func(g) {
	ts := [t"2026-01-02T03:04:05Z", t"2026-01-02T03:04:05Z", t"2026-01-02T03:04:04.5Z", t"2026-06-01T00:00:00.123456789Z"]
	out := []
	for x in ts { out = out + [v1(g, x), v4(g), v6(g, x), v7(g, x)] }
	return out
}
a := seq(rand.generator(7)); b := seq(rand.generator(7)); c := seq(rand.generator(8))
out = [a == b, a != c, a.len()]`, nil, ARR{true, true, 16})
	})

	t.Run("v7", func(t *testing.T) {
		expectRun(t, pre+bits+`g := rand.generator(1); out = bits(v7(g, t"2026-01-02T03:04:05Z")).slice(0, 2)`, nil, ARR{7, 2})
		// time(u) is t truncated to the millisecond
		expectRun(t, pre+`out = time(v7(rand.generator(1), t"2026-01-02T03:04:05.678912345Z")) == t"2026-01-02T03:04:05.678Z"`, nil, true)
		// three calls at one t: strictly increasing, same millisecond
		expectRun(t, pre+`g := rand.generator(1); x := t"2026-01-02T03:04:05Z"
a := v7(g, x); b := v7(g, x); c := v7(g, x)
out = [a < b, b < c, time(c) == x, a.bytes().slice(6, 8) == b"\x70\x00", b.bytes().slice(6, 8) == b"\x70\x01", c.bytes().slice(6, 8) == b"\x70\x02"]`, nil, ARR{true, true, true, true, true, true})
		// an earlier t after a later one starts fresh at the earlier time
		expectRun(t, pre+`g := rand.generator(1)
a := v7(g, t"2026-01-02T03:04:05Z"); b := v7(g, t"2026-01-02T03:04:04Z")
out = [time(b) == t"2026-01-02T03:04:04Z", b < a, b.bytes().slice(6, 8) == b"\x70\x00"]`, nil, ARR{true, true, true})
		// a rewind of less than one millisecond starts fresh too: the id sorts below the previous one
		expectRun(t, pre+`g := rand.generator(1); x := t"2026-01-02T03:04:05Z"
a := v7(g, x + 500000); b := v7(g, x)
out = [b < a, time(a) == time(b), a.bytes().slice(6, 8) == b"\x78\x00", b.bytes().slice(6, 8) == b"\x70\x00"]`, nil, ARR{true, true, true, true})
		// rand_a is the sub-millisecond fraction in 1/4096 ms (§6.2 method 3): 0.5 ms → 2048
		expectRun(t, pre+`out = v7(rand.generator(1), t"2026-01-02T03:04:05.0005Z").bytes().slice(6, 8) == b"\x78\x00"`, nil, true)
		expectRun(t, pre+`out = v7(rand.generator(1), t"2026-01-02T03:04:05.0001Z") < v7(rand.generator(2), t"2026-01-02T03:04:05.0009Z")`, nil, true)
		// a later t within the last emitted tick still moves past it; a later millisecond takes its own time
		expectRun(t, pre+`g := rand.generator(1); x := t"2026-01-02T03:04:05Z"
a := v7(g, x); b := v7(g, x); c := v7(g, x + 1000000)
out = [b < c, time(c) == x + 1000000, c.bytes().slice(6, 8) == b"\x70\x00"]`, nil, ARR{true, true, true})
		// rand_b is one raw draw: the 8 octets of the next draw_bytes(8), variant set
		expectRun(t, pre+`g1 := rand.generator(3); g2 := rand.generator(3)
b := g2.draw_bytes(8); b[0] = byte((int(b[0]) & 0x3f) | 0x80)
out = v7(g1, t"2026-01-02T03:04:05Z").bytes().slice(8, 16) == b`, nil, true)
		expectRun(t, pre+`out = time(v7(rand.generator(1), t"1970-01-01T00:00:00.001Z")) == t"1970-01-01T00:00:00.001Z"`, nil, true)
		// the first call emits ts(t) exactly, even at the epoch; a second call at the same t is still bumped
		expectRun(t, pre+`g := rand.generator(1); x := t"1970-01-01T00:00:00Z"; a := v7(g, x); b := v7(g, x)
out = [a.string().slice(0, 18), time(a) == x, b.string().slice(0, 18)]`, nil, ARR{"00000000-0000-7000", true, "00000000-0000-7001"})
		expectError(t, pre+`v7(rand.generator(1), t"1969-12-31T23:59:59.999Z")`, nil, "invalid_value: (uuid.v7) time 1969-12-31T23:59:59.999Z is before 1970-01-01T00:00:00Z")
		expectError(t, pre+`v7(rand.generator(1), 300000000000)`, nil, "invalid_value: (uuid.v7) time 11476-08-15T05:20:00Z is past the 48-bit millisecond field")
		expectError(t, pre+`v7(1, t"2026-01-02T03:04:05Z")`, nil, "invalid_argument_type: (uuid.v7) argument first expects type rand.generator, got int")
		expectError(t, pre+`v7(rand.generator(1), "bad")`, nil, "invalid_argument_type: (uuid.v7) argument second expects type time")
		expectError(t, pre+`v7(rand.generator(1))`, nil, "wrong_num_arguments: (uuid.v7) expected (g, t), got 1 argument")
	})

	t.Run("v1", func(t *testing.T) {
		expectRun(t, pre+bits+`out = bits(v1(rand.generator(1), t"2026-01-02T03:04:05Z"))`, nil, ARR{1, 2, 1})
		// time(u) is t truncated to 100 ns
		expectRun(t, pre+`out = time(v1(rand.generator(1), t"2026-01-02T03:04:05.123456789Z")) == t"2026-01-02T03:04:05.1234567Z"`, nil, true)
		// node and clock sequence are drawn once per generator and kept
		expectRun(t, pre+`g := rand.generator(1)
a := v1(g, t"2026-01-02T03:04:05Z"); b := v1(g, t"2026-03-01T00:00:00Z"); c := v1(g, t"2027-01-01T00:00:00Z")
out = [a.bytes().slice(8, 16) == b.bytes().slice(8, 16), b.bytes().slice(8, 16) == c.bytes().slice(8, 16), time(b) == t"2026-03-01T00:00:00Z"]`, nil, ARR{true, true, true})
		// the same t twice: two ids, the second one tick later
		expectRun(t, pre+`g := rand.generator(1); x := t"2026-01-02T03:04:05Z"
a := v1(g, x); b := v1(g, x)
out = [a != b, time(a) == x, time(b) == x + 100, a.bytes().slice(8, 16) == b.bytes().slice(8, 16)]`, nil, ARR{true, true, true, true})
		// a rewind starts fresh at t and increments the clock sequence; the node stays
		expectRun(t, pre+`g := rand.generator(1)
a := v1(g, t"2026-01-02T03:04:05Z"); b := v1(g, t"2026-01-02T03:04:04Z")
seq := func(u) { o := u.bytes(); return ((int(o[8]) & 0x3f) << 8) | int(o[9]) }
out = [time(b) == t"2026-01-02T03:04:04Z", seq(b) == (seq(a) + 1) & 0x3fff, a.bytes().slice(10, 16) == b.bytes().slice(10, 16)]`, nil, ARR{true, true, true})
		// the clock sequence is 14 bits: rewinds walk it to 0x3fff, the next one wraps to 0
		expectRun(t, pre+`g := rand.generator(1); x := t"2026-01-02T03:04:05Z"
seq := func(u) { o := u.bytes(); return ((int(o[8]) & 0x3f) << 8) | int(o[9]) }
u := v1(g, x); n := 0x3fff - seq(u)
for i := 1; i <= n; i++ { u = v1(g, x - i * 1000) }
top := seq(u); u = v1(g, x - (n + 1) * 1000)
out = [n > 0, top, seq(u)]`, nil, ARR{true, 0x3fff, 0})
		// the epoch and the end of the 60-bit field
		// the first call emits ts(t) exactly; a second call at the same t is still bumped
		expectRun(t, pre+`g := rand.generator(1); x := t"1582-10-15T00:00:00Z"; a := v1(g, x); b := v1(g, x)
out = [a.string().slice(0, 18), time(a) == x, b.string().slice(0, 18), time(b) == x + 100]`, nil, ARR{"00000000-0000-1000", true, "00000001-0000-1000", true})
		expectRun(t, pre+`out = v1(rand.generator(1), time(103072857660) + 684697500).string().slice(0, 18)`, nil, "ffffffff-ffff-1fff")
		expectError(t, pre+`g := rand.generator(1); x := time(103072857660) + 684697500; v1(g, x); v1(g, x)`, nil,
			"invalid_value: (uuid.v1) time 5236-03-31T21:21:00.6846975Z leaves no later timestamp in the 60-bit field")
		expectError(t, pre+`v1(rand.generator(1), time(103072857660) + 684697600)`, nil, "invalid_value: (uuid.v1) time 5236-03-31T21:21:00.6846976Z is past the 60-bit timestamp field")
		expectError(t, pre+`v1(rand.generator(1), t"1582-10-14T23:59:59Z")`, nil, "invalid_value: (uuid.v1) time 1582-10-14T23:59:59Z is before 1582-10-15T00:00:00Z")
		expectError(t, pre+`v1("g", t"2026-01-02T03:04:05Z")`, nil, "invalid_argument_type: (uuid.v1) argument first expects type rand.generator, got string")
		expectError(t, pre+`v1(rand.generator(1), [])`, nil, "invalid_argument_type: (uuid.v1) argument second expects type time")
	})

	t.Run("v6", func(t *testing.T) {
		expectRun(t, pre+bits+`out = bits(v6(rand.generator(1), t"2026-01-02T03:04:05Z"))`, nil, ARR{6, 2, 1})
		expectRun(t, pre+`out = time(v6(rand.generator(1), t"2026-01-02T03:04:05.123456789Z")) == t"2026-01-02T03:04:05.1234567Z"`, nil, true)
		// v1's timestamp, most significant bits first: the ids sort by time across calls
		expectRun(t, pre+`g := rand.generator(1)
a := v6(g, t"2026-01-02T03:04:05Z"); b := v6(g, t"2026-01-02T03:04:05.0000001Z"); c := v6(g, t"2030-01-01T00:00:00Z")
out = [a < b, b < c, [c, a, b].sort() == [a, b, c]]`, nil, ARR{true, true, true})
		// node and clock sequence are drawn on every call
		expectRun(t, pre+`g := rand.generator(1); x := t"2026-01-02T03:04:05Z"
a := v6(g, x); b := v6(g, x)
out = [a != b, a.bytes().slice(0, 8) == b.bytes().slice(0, 8), a.bytes().slice(8, 10) != b.bytes().slice(8, 10), a.bytes().slice(10, 16) != b.bytes().slice(10, 16), int(b.bytes()[10]) & 1]`, nil, ARR{true, true, true, true, 1})
		// v6 and v1 of one t carry the same timestamp
		expectRun(t, pre+`x := t"2026-01-02T03:04:05.1234567Z"; out = time(v6(rand.generator(1), x)) == time(v1(rand.generator(1), x))`, nil, true)
		expectError(t, pre+`v6(rand.generator(1), t"1582-10-14T23:59:59Z")`, nil, "invalid_value: (uuid.v6) time 1582-10-14T23:59:59Z is before 1582-10-15T00:00:00Z")
		expectError(t, pre+`v6(rand.generator(1), 110000000000)`, nil, "invalid_value: (uuid.v6) time 5455-10-06T03:33:20Z is past the 60-bit timestamp field")
		expectError(t, pre+`v6(undefined, t"2026-01-02T03:04:05Z")`, nil, "invalid_argument_type: (uuid.v6) argument first expects type rand.generator, got undefined")
	})

	t.Run("t is a time parameter", func(t *testing.T) {
		// every form core.TimeArg reads answers the uuid of the equivalent time, on an identically seeded generator
		expectRun(t, pre+`x := t"2026-01-02T03:04:05Z"
same := func(f, a, b) { return f(rand.generator(9), a) == f(rand.generator(9), b) }
out = []
for f in [v1, v6, v7] {
	out = out + [[same(f, x.int(), x), same(f, 1767323045.5, x + 500000000), same(f, decimal("1767323045.123456789"), x + 123456789),
		same(f, d"2026-01-02", t"2026-01-02T00:00:00Z"), same(f, "2026-01-02T03:04:05.25Z", x + 250000000),
		same(f, u"2026-01-02T03:04:05Z", x), same(f, x.int(), x + 1000000000)]]
}`, nil, ARR{ARR{true, true, true, true, true, true, false}, ARR{true, true, true, true, true, true, false}, ARR{true, true, true, true, true, true, false}})
		for _, f := range []string{"v1", "v6", "v7"} {
			expectError(t, pre+f+`(rand.generator(1), true)`, nil, "invalid_argument_type: (uuid."+f+") argument second expects type time")
			expectError(t, pre+f+`(rand.generator(1), b"2026-01-02T03:04:05Z")`, nil, "invalid_argument_type: (uuid."+f+") argument second expects type time")
		}
	})

	t.Run("copy continues the sequence", func(t *testing.T) {
		expectRun(t, pre+`g := rand.generator(3); x := t"2026-01-02T03:04:05Z"
v7(g, x); v1(g, x); v1(g, x - 1000)
c := g.copy()
out = [v7(g, x) == v7(c, x), v1(g, x) == v1(c, x), v4(g) == v4(c), v6(g, x) == v6(c, x), v7(g, x) == v7(c, x)]`, nil, ARR{true, true, true, true, true})
		// the copy's state is its own afterwards
		expectRun(t, pre+`g := rand.generator(3); x := t"2026-01-02T03:04:05Z"
v7(g, x); c := g.copy(); v7(g, x); v7(g, x)
out = c.draw_int() != g.draw_int() && v7(c, x).bytes().slice(6, 8) == b"\x70\x01"`, nil, true)
	})
}

// TestUUIDOsDefaults pins os.uuid_v4 and os.uuid_v7: the CSPRNG defaults, impure, behind the os grant.
func TestUUIDOsDefaults(t *testing.T) {
	// bits reads the version digit and the variant bits.
	const pre = `uuid_v4, uuid_v7 := import("os"); bits := func(u) { b := u.bytes(); return [int(b[6]) >> 4, int(b[8]) >> 6] }; `

	t.Run("v4", func(t *testing.T) {
		expectRun(t, pre+`out = [type_name(uuid_v4()), uuid_v4().version(), bits(uuid_v4())]`, nil, ARR{"uuid", 4, ARR{4, 2}})
		expectRun(t, pre+`seen := dict(); for i := 0; i < 1000; i++ { seen[uuid_v4().string()] = true }; out = seen.len()`, nil, 1000)
		expectError(t, pre+`uuid_v4(1)`, nil, "wrong_num_arguments: (os.uuid_v4) expected (), got 1 argument")
	})

	t.Run("v7", func(t *testing.T) {
		expectRun(t, pre+`out = [type_name(uuid_v7()), uuid_v7().version(), bits(uuid_v7())]`, nil, ARR{"uuid", 7, ARR{7, 2}})
		// strictly increasing across a burst, process-wide
		expectRun(t, pre+`prev := uuid_v7(); ok := true
for i := 0; i < 1000; i++ { u := uuid_v7(); if !(prev < u) { ok = false }; prev = u }
out = ok`, nil, true)
		// the timestamp is now, to the millisecond
		expectRun(t, pre+`now := import("clock").now(); d := time(uuid_v7()) - now; out = d > -1000000000 && d < 1000000000`, nil, true)
		expectError(t, pre+`uuid_v7(1)`, nil, "wrong_num_arguments: (os.uuid_v7) expected (), got 1 argument")
	})

	t.Run("impure", func(t *testing.T) {
		require.False(t, slices.Contains(core.PureModuleNames(), "os"))
		// a world module: refused without the grant, at the compiler and at the VM
		_, err := kavun.NewScript([]byte(`uuid_v4 := import("os").uuid_v4; out = uuid_v4()`), "out").Compile()
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), "module 'os' is not allowed to import"), err.Error())
		s := kavun.NewScript([]byte(`uuid_v7 := import("os").uuid_v7; out = uuid_v7()`), "out")
		s.SetAllowedModules("os")
		c, err := s.Compile()
		require.NoError(t, err)
		err = c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "got %T: %v", err, err)
		require.Equal(t, "module_not_allowed", re.Kind)
		// never folded: two evaluations of the same call differ at every optimization level
		expectRun(t, `out = import("os").uuid_v4() != import("os").uuid_v4()`, Opts().Optimize(compiler.O3()), true)
	})
}

// TestFin pins the fin module (the fin128 binding). The expected values are fin128's own answers for the same
// calls (fin128 checks them against exact rational oracles); the binding must reproduce them digit for digit.
func TestFin(t *testing.T) {
	fin := func(expr string) string {
		return `fin := import("fin"); h := "half_even"; out = (` + expr + `).format()`
	}
	for _, c := range []struct{ expr, want string }{
		// annuity / TVM: a payment is negative when pv is positive (money leaves to repay it)
		{`fin.payment(0.0041666666666667d, 300, 200000, 0, "arrears", 2, h)`, "-1169.18"},
		{`fin.payment(0.005d, 60, 25000, 0, "arrears", 2, h)`, "-483.32"},
		{`fin.payment("0.005", "60", "25000", 0, "arrears", 2, h)`, "-483.32"}, // money as decimal text, a count as int text
		{`fin.payment(u"0.005", 60.0, 25000d, 0, "arrears", 2, h)`, "-483.32"}, // a whole float count
		{`fin.payment(0.005d, 12.0, 1000, 0, "arrears", 2, h)`, "-86.07"},
		{`fin.payment(0.004d, 36, 18000, 0, "advance", 2, h)`, "-535.72"},
		{`fin.payment(0.006d, 60, 30000, -10000, "arrears", 2, h)`, "-457.91"},
		{`fin.payment(0, 24, 12000, 0, "arrears", 2, h)`, "-500.00"},
		{`fin.present_value(0.005d, 60, -483.32d, 0, "arrears", 2, h)`, "25000.00"},
		{`fin.future_value(0.005d, 60, -500, 25000, "arrears", 6, h)`, "1163.761441"},
		{`fin.periods(0.005d, -500, 25000, 0, "arrears", 6, h)`, "[57, 0.679593d]"},
		{`fin.rate(60, -483.32d, 25000, 0, "arrears", 10, h)`, "0.0049999973"},
		{`fin.rate(60, -483.32d, 25000, 0, "arrears", {hi: 1}, 10, h)`, "0.0049999973"}, // a partial solver spec
		{`fin.annuity_factor_pv(0.05d, 10, "arrears", 10, h)`, "7.7217349292"},
		{`fin.annuity_factor_fv(0.05d, 10, "advance", 10, h)`, "13.2067871623"},
		// schedule
		{`fin.balance(0.005d, 12, 60, 25000, 0, "arrears", 2, h)`, "20579.92"},
		{`fin.charge_part(0.005d, 1, 60, 25000, 0, "arrears", 2, h)`, "-125.00"},
		{`fin.principal_part(0.005d, 1, 60, 25000, 0, "arrears", 2, h)`, "-358.32"},
		// cashflows: npv's first flow is at t = 0 and is not discounted
		{`fin.npv(0.1d, [-1000, 300, 400, 500], 8, h)`, "-21.03681443"},
		{`fin.irr([-1000, 300, 400, 500], 10, h)`, "0.0889633947"},
		{`fin.mirr([-1000, 300, 400, 500, 200], 0.10d, 0.12d, 10, h)`, "0.1390332647"},
		// depreciation
		{`fin.straight_line(10000, 1000, 9, 2, h)`, "1000.00"},
		{`fin.sum_of_digits(10000, 1000, 5, 1, 2, h)`, "3000.00"},
		{`fin.declining_balance(10000, 1000, 0.4d, 2, h)`, "4000.00"},
		{`fin.declining_rate_from_factor(2, 5, 6, h)`, "0.400000"},
		{`fin.declining_rate_from_salvage(10000, 1000, 5, 6, h)`, "0.369043"},
		// rates and factors
		{`fin.nominal_to_effective(0.12d, 12, 10, h)`, "0.1268250301"},
		{`fin.effective_to_nominal(0.12682503d, 12, 10, h)`, "0.1199999999"},
		{`fin.compound_factor(0.05d, 10, 10, h)`, "1.6288946268"},
		{`fin.discount_factor(0.05d, 10, 10, h)`, "0.6139132535"},
		{`fin.per_year("monthly")`, "12"},
		// rounding / exact / units
		{`fin.apply_rate(1234.56d, 0.0425d, 2, h)`, "52.47"},
		{`fin.exact_product(1.25d, 0.375d)`, "0.46875"},
		{`fin.mul_div_round(1000, 0.05d, 31, 365, 2, h)`, "4.25"},
		{`fin.to_percent(0.04125d)`, "4.125"},
		{`fin.from_percent(4.125d)`, "0.04125"},
		{`fin.to_basis_points(0.0125d)`, "125"},
		{`fin.from_basis_points(125)`, "0.0125"},
	} {
		expectRun(t, fin(c.expr), nil, c.want)
	}
	expectRun(t, `fin := import("fin"); s := fin.default_solver(); out = [s.lo.string(), s.hi.string(), s.tolerance, s.max_iter]`, nil, ARR{"-0.9999", "9", 1, 100})
	expectRun(t, `fin := import("fin"); n, rest := fin.periods(0.005d, -500, 25000, 0, "arrears", 6, "half_even"); out = n`, nil, 57)

	// the data is wrong: invalid_value, naming the function
	for _, c := range []struct{ src, want string }{
		{`fin.payment(0.05d, 0, 1000, 0, "arrears", 2, h)`, "invalid_value: (fin.payment) the number of periods must be positive"},
		{`fin.payment(-1, 12, 1000, 0, "arrears", 2, h)`, "invalid_value: (fin.payment) the rate is outside the domain of the formula"},
		{`fin.straight_line(1000, 2000, 5, 2, h)`, "invalid_value: (fin.straight_line) the salvage value is above the cost"},
		{`fin.npv(0.1d, [], 2, h)`, "invalid_value: (fin.npv) the cashflow stream is empty"},
		{`fin.irr([-100, -50, -25], 10, h)`, "invalid_value: (fin.irr) the bracket does not contain a root"},
		// the module's argument contract
		{`fin.payment(0.05, 12, 1000, 0, "arrears", 2, h)`, "invalid_argument_type: (fin.payment) argument rate expects type decimal or int, got float"},
		{`fin.payment(0.05d, 12.5, 1000, 0, "arrears", 2, h)`, "invalid_value: (fin.payment) argument n must be a whole number, got 12.5"},
		{`fin.payment("0.05x", 12, 1000, 0, "arrears", 2, h)`, "(fin.payment) argument rate expects type decimal or int, got string: the text does not read as a decimal"},
		{`fin.payment(0.05d, "12.0", 1000, 0, "arrears", 2, h)`, "(fin.payment) argument n expects type int, got string: the text does not read as an int"},
		{`fin.rate(60, -483.32d, 25000, 0, "arrears", {max_iter: 10.5}, 10, h)`, "argument solver.max_iter must be a whole number, got 10.5"},
		{`fin.payment(0.05d, true, 1000, 0, "arrears", 2, h)`, "argument n expects type int, got bool"},
		{`fin.npv(0.1d, [1, 2.5], 2, h)`, "argument cf[1] expects type decimal or int, got float"},
		{`fin.payment(0.05d, 12, 1000, 0, "end", 2, h)`, `unknown timing "end", expected one of: arrears, advance`},
		{`fin.payment(0.05d, 12, 1000, 0, "Arrears", 2, h)`, `unknown timing "Arrears"`},
		{`fin.payment(0.05d, 12, 1000, 0, "arrears", 2, "bank")`, `unknown rounding mode "bank"`},
		{`fin.payment(0.05d, 12, 1000, 0, "arrears", 20, h)`, "scale must be between 0 and 19"},
		{`fin.payment(0.05d, 12, 1000, 0, "arrears")`, "wrong_num_arguments: (fin.payment) expected (rate, n, pv, fv, timing, scale, mode), got 5 arguments"},
		{`fin.per_year("Monthly")`, `unknown frequency "Monthly"`},
		{`fin.rate(60, -483.32d, 25000, 0, "arrears", {guess: 0.1d}, 10, h)`, `unknown solver key "guess"`},
		{`fin.rate(60, -483.32d, 25000, 0, "arrears", {hi: -2}, 10, h)`, "solver hi must be greater than lo"},
		{`fin.rate(60, -483.32d, 25000, 0, "arrears", {max_iter: 0}, 10, h)`, "solver max_iter must be positive"},
		{`fin.rate(60, -483.32d, 25000, 0, "arrears", {lo: 0.0}, 10, h)`, "argument solver.lo expects type decimal or int, got float"},
		{`fin.irr([-1000, 300], "x", 10, h)`, "argument solver expects type record or dict, got string"},
	} {
		expectError(t, `fin := import("fin"); h := "half_even"; `+c.src, nil, c.want)
	}
}

// TestParameterRoles pins the parameter readers (core.IntArg, FloatArg, DecimalArg, DateArg, TimeArg) through
// representative members and module functions: a parameter reads its argument through its type's exact conversion
// only (docs/stdlib.md § The parameter decides the role). The reader-level table is core/arg_readers_test.go.
func TestParameterRoles(t *testing.T) {
	// int: a count, a width, a position, an exponent
	expectRun(t, `out = ["ab".repeat("2"), "ab".repeat(2.0), "ab".repeat(2d), "ab".repeat(b'\x02'), [1].repeat(u"2")]`, nil, ARR{"abab", "abab", "abab", "abab", ARR{1, 1}})
	expectRun(t, `out = ["ab".pad_start(4.0), "ab".pad_start("4", '*'), bytes("ab").pad_end(3d).string(), [1].pad_start(2.0, 0)]`, nil, ARR{"  ab", "**ab", "ab ", ARR{0, 1}})
	expectRun(t, `out = [d"2026-01-01".add_days("1").string(), d"2026-01-01".add_days(1.0).string(), time("2026-01-01T00:00:00Z").add_days(1d).day()]`, nil, ARR{"2026-01-02", "2026-01-02", 2})
	expectRun(t, `out = [(2d).pow("2").string(), (2d).pow(2.0).string(), (1.25d).round("1", "half_even").string()]`, nil, ARR{"4", "4", "1.2"})
	expectRun(t, `out = [[1, 2, 3].slice("1"), [1, 2, 3].slice(0.0, 2d), [1, 2, 3].splice(1.0, "1"), [[1, [2]]].flatten(2.0), range(0, 4).chunk(2.0)]`, nil,
		ARR{ARR{2, 3}, ARR{1, 2}, ARR{1, 3}, ARR{1, 2}, ARR{core.NewIntRangeValue(0, 2, 1), core.NewIntRangeValue(2, 4, 1)}})
	expectRun(t, `out = ["abc".insert("1", 'x'), "abc".slice(u"1")]`, nil, ARR{"axbc", "bc"})
	for _, c := range []struct{ src, want string }{
		{`"ab".repeat(true)`, "invalid_argument_type: (repeat) argument first expects type int, got bool"},
		{`"ab".repeat('2')`, "(repeat) argument first expects type int, got rune"},
		{`"ab".repeat("2.0")`, "invalid_argument_type: (repeat) argument first expects type int, got string: the text does not read as an int"},
		{`"ab".repeat(b"2")`, "expects type int, got immutable-bytes"},
		{`"ab".repeat(2.5)`, "invalid_value: (repeat) argument first must be a whole number, got 2.5"},
		{`"ab".repeat(1e19)`, "invalid_value: (repeat) argument first does not fit an int"},
		{`"ab".pad_start(4.5)`, "invalid_value: (pad_start) argument first must be a whole number"},
		{`d"2026-01-01".add_days(true)`, "invalid_argument_type: (add_days) argument first expects type int, got bool"},
		{`d"2026-01-01".add_days(d"2026-01-01")`, "(add_days) argument first expects type int, got date"},
		{`(2d).pow(time(0))`, "(pow) argument exponent expects type int, got time"},
		{`[1, 2, 3].slice(1.5)`, "invalid_value: (slice) argument first must be a whole number, got 1.5"},
		{`[1, 2, 3].slice(true)`, "invalid_argument_type: (slice) argument first expects type int, got bool"},
		{`[1, 2, 3].slice(0, "x")`, "(slice) argument second expects type int, got string"},
		{`[1, 2, 3].splice(true)`, "(splice) argument first expects type int, got bool"},
		{`[[1]].flatten(true)`, "(flatten) argument first expects type int, got bool"},
		{`range(0, 4).chunk(true)`, "(chunk) argument first expects type int, got bool"},
	} {
		expectError(t, c.src, nil, c.want)
	}

	// float: a float member's operand
	expectRun(t, `out = [(2.0).pow("3"), (2.0).pow(b'\x02'), (5.0).clamp("0", 2), (2.0).copy_sign("-1"), (1.0).pow(1 << 53) == 1.0]`, nil, ARR{8.0, 4.0, 2.0, -2.0, true})
	for _, c := range []struct{ src, want string }{
		{`(2.0).pow(1d)`, "invalid_argument_type: (pow) argument exponent expects type float or int, got decimal"},
		{`(2.0).pow((1 << 53) + 1)`, "invalid_value: (pow) argument exponent is not exactly representable as a float"},
		{`(2.0).clamp(0, "inf")`, `invalid_value: (clamp) argument second must be a finite number, got "inf"`},
		{`(2.0).clamp(0, "nan")`, `(clamp) argument second must be a finite number, got "nan"`},
		{`(2.0).quo_rem(true)`, "(quo_rem) argument first expects type float or int, got bool"},
	} {
		expectError(t, c.src, nil, c.want)
	}

	// decimal: an operand, money, a rate — text keeps its scale
	expectRun(t, `out = [(10d).clamp(1, "5").string(), (0d).clamp(b'\x01', 5).string(), (1d).mul_round("2.50", 2, "half_even").string(), (1d).copy_sign(u"-0.5").string()]`, nil, ARR{"5", "1", "2.50", "-1"})
	for _, c := range []struct{ src, want string }{
		{`(10d).clamp(1, 5.0)`, "invalid_argument_type: (clamp) argument second expects type decimal or int, got float"},
		{`(10d).clamp(1, "5x")`, "(clamp) argument second expects type decimal or int, got string: the text does not read as a decimal"},
		{`(10d).clamp(true, 5)`, "(clamp) argument first expects type decimal or int, got bool"},
		{`(10d).div_round(b"2", 2, "up")`, "(div_round) argument first expects type decimal or int, got immutable-bytes"},
	} {
		expectError(t, c.src, nil, c.want)
	}

	// date: months_since reads its other date as a date parameter
	expectRun(t, `out = [d"2026-05-31".months_since("2026-01-31", "clamp"), d"2026-05-31".months_since(u"2026-01-31", "clamp"), d"2026-05-31".months_since(d"2026-01-31".int(), "clamp")]`, nil,
		ARR{ARR{4, 0}, ARR{4, 0}, ARR{4, 0}})
	for _, c := range []struct{ src, want string }{
		{`d"2026-05-31".months_since(time("2026-01-31T00:00:00Z"), "clamp")`, "invalid_argument_type: (months_since) argument first expects type date (or date text, or epoch days), got time; convert a time with t.date() or t.date_in(zone)"},
		{`d"2026-05-31".months_since("2026-1-31", "clamp")`, "(months_since) argument first expects type date (or date text, or epoch days), got string: "},
		{`d"2026-05-31".months_since(1e9.int() * 1000, "clamp")`, "invalid_value: (months_since) argument first: 1000000000000 epoch days is outside 0001-01-01…9999-12-31"},
		{`d"2026-05-31".months_since(1.0, "clamp")`, "(months_since) argument first expects type date (or date text, or epoch days), got float"},
	} {
		expectError(t, c.src, nil, c.want)
	}

	// positions: an index, a slice bound and a step read an int position with the int parameter's acceptance; a
	// refused type raises the operators' invalid_index_type, a fractional number invalid_value — never a truncation
	t.Run("positions", func(t *testing.T) {
		for _, recv := range []string{`[10, 20, 30, 40]`, `"abcd"`, `u"abcd"`, `bytes("abcd")`, `range(10, 50, 10)`} {
			for _, i := range []string{`"1"`, `u"1"`, `1.0`, `1d`, `b'\x01'`} {
				expectRun(t, `x := `+recv+`; out = x[`+i+`] == x[1]`, nil, true)
				// slice(start, end) is a[start:end], bound for bound
				expectRun(t, `x := `+recv+`; out = x.slice(`+i+`) == x.slice(1) && x.slice(0, `+i+`) == x.slice(0, 1)`, nil, true)
				if recv != `range(10, 50, 10)` { // range has no slice syntax
					expectRun(t, `x := `+recv+`; out = x[`+i+`:] == x.slice(`+i+`) && x[:`+i+`] == x.slice(undefined, `+i+`) && x[::`+i+`] == x[::1]`, nil, true)
				}
			}
			for _, c := range []struct{ i, kind string }{
				{`1.5`, "invalid_value: (index access) index must be a whole number, got 1.5"},
				{`1.5d`, "invalid_value: (index access) index must be a whole number"},
				{`1e19`, "invalid_value: (index access) index does not fit an int"},
				{`true`, "invalid_index_type: (index access) expected int, got bool"},
				{`'\x01'`, "invalid_index_type: (index access) expected int, got rune"},
				{`"1.0"`, "invalid_index_type: (index access) expected int, got string: the text does not read as an int"},
				{`b"1"`, "invalid_index_type: (index access) expected int, got immutable-bytes"},
				{`d"2026-01-01"`, "invalid_index_type: (index access) expected int, got date"},
				{`"x"`, "invalid_index_type: (index access) expected int, got string: the text does not read as an int"},
			} {
				expectError(t, `x := `+recv+`; x[`+c.i+`]`, nil, c.kind)
			}
			// an index out of range is reported as written, never as the counted-from-the-end position; a negative
			// index in range still counts from the end
			expectError(t, `x := `+recv+`; x[-5]`, nil, "index_out_of_bounds: (index access) -5 out of range [0, 4]")
			expectError(t, `x := `+recv+`; x[4]`, nil, "index_out_of_bounds: (index access) 4 out of range [0, 4]")
			expectRun(t, `x := `+recv+`; out = x[-1] == x[3] && x[-4] == x[0]`, nil, true)
			expectError(t, `x := `+recv+`; x.slice(1.5)`, nil, "invalid_value: (slice) argument first must be a whole number, got 1.5")
			if recv != `range(10, 50, 10)` {
				expectError(t, `x := `+recv+`; x[1.5:]`, nil, "invalid_value: (slice) start must be a whole number, got 1.5")
				expectError(t, `x := `+recv+`; x[:2.5]`, nil, "invalid_value: (slice) end must be a whole number, got 2.5")
				expectError(t, `x := `+recv+`; x[true:]`, nil, "invalid_index_type: (slice) expected int, got bool")
				expectError(t, `x := `+recv+`; x[::1.5]`, nil, "invalid_value: (slice step) step must be a whole number, got 1.5")
				expectError(t, `x := `+recv+`; x[::true]`, nil, "invalid_index_type: (slice step) expected int, got bool")
				expectError(t, `x := `+recv+`; x[1.5::1]`, nil, "invalid_value: (slice) start must be a whole number, got 1.5")
				// an explicit undefined bound is an omitted one, and so is an explicit undefined step
				expectRun(t, `x := `+recv+`; out = x[undefined:2] == x[:2] && x[1:undefined] == x[1:] && x[undefined:undefined:-1] == x[::-1]`, nil, true)
				expectRun(t, `x := `+recv+`; out = x[::undefined] == x[:] && x[1:3:undefined] == x[1:3] && x[1:3:] == x[1:3] && x[undefined:undefined:undefined] == x`, nil, true)
				expectRun(t, `x := `+recv+`; s := undefined; out = x[-3::s] == x[-3:]`, nil, true)
			}
		}
		// the views: slice_view(start, end) reads its bounds as the slice does
		for _, recv := range []string{`[10, 20, 30, 40]`, `bytes("abcd")`, `runes("abcd")`} {
			expectRun(t, `x := `+recv+`; out = x.slice_view("1", 3.0) == x[1:3]`, nil, true)
			expectError(t, `x := `+recv+`; x.slice_view(1.5)`, nil, "invalid_value: (slice_view) argument first must be a whole number, got 1.5")
		}
		// assignment reads its index the same way
		for _, recv := range []string{`[1, 2, 3]`, `bytes("abc")`, `runes("abc")`} {
			expectRun(t, `x := `+recv+`; y := `+recv+`; x["1"] = x[0]; y[1] = y[0]; out = x == y`, nil, true)
			expectRun(t, `x := `+recv+`; y := `+recv+`; x[1.0] = x[0]; y[1] = y[0]; out = x == y`, nil, true)
			expectError(t, `x := `+recv+`; x[1.5] = x[0]`, nil, "invalid_value: (index assign) index must be a whole number, got 1.5")
			expectError(t, `x := `+recv+`; x[true] = x[0]`, nil, "invalid_index_type: (index assign) expected int, got bool")
			expectError(t, `x := `+recv+`; x[-5] = x[0]`, nil, "index_out_of_bounds: (index assign) -5 out of range [0, 3]")
			expectRun(t, `x := `+recv+`; y := `+recv+`; x[-1] = x[0]; y[2] = y[0]; out = x == y`, nil, true)
		}
		// dict and record keys are keys, not positions: untouched
		expectRun(t, `d := dict({"1": "a"}); out = d["1"]`, nil, "a")
	})

	// the arithmetic operators keep their numeric typing: the parameter readers do not reach them
	t.Run("arithmetic stays numeric", func(t *testing.T) {
		expectError(t, `d"2026-01-01" + 1.0`, nil, "invalid_binary_operator: date + float")
		expectError(t, `d"2026-01-01" + "1"`, nil, "invalid_binary_operator: date + string")
		expectError(t, `1d / "2"`, nil, "invalid_binary_operator: decimal / string")
		expectRun(t, `out = d"2026-01-01".add_days(1.0) == d"2026-01-01" + 1`, nil, true)
	})

	// the int fields of a components map and the range builtin's arguments are int parameters
	t.Run("components and range", func(t *testing.T) {
		expectRun(t, `out = [time({year: 2026, month: 2.0}).month(), time({year: "2026", month: b'\x03'}).month(), date({year: 2026, month: "2", day: 3d}).day()]`, nil, ARR{2, 3, 3})
		expectError(t, `time({year: 2026, month: true})`, nil, "invalid_argument_type: (time) argument month expects type int, got bool")
		expectError(t, `time({year: 2026, month: 1.5})`, nil, "invalid_value: (time) argument month must be a whole number, got 1.5")
		expectError(t, `time({year: 2026, zone_offset: 3600.5})`, nil, "invalid_value: (time) argument zone_offset must be a whole number")
		expectError(t, `date({year: 2026, month: true})`, nil, "invalid_argument_type: (date) argument month expects type int, got bool")
		expectError(t, `date({year: 2026, day: 1.5})`, nil, "invalid_value: (date) argument day must be a whole number, got 1.5")
		expectError(t, `date({year: 1e19})`, nil, "invalid_value: (date) argument year does not fit an int")
		expectError(t, `date({year: 1 << 40})`, nil, "invalid_value: (date) year 1099511627776 out of range")
		expectRun(t, `out = [range({start: 1.0, stop: "4"}), range({start: 1, stop: 9, step: 2d})]`, nil,
			ARR{core.NewIntRangeValue(1, 4, 1), core.NewIntRangeValue(1, 9, 2)})
		expectError(t, `range({start: 1.5, stop: 4})`, nil, "invalid_value: (range) argument start must be a whole number, got 1.5")
		expectError(t, `range({start: true, stop: 4})`, nil, "invalid_argument_type: (range) argument start expects type int, got bool")
		expectRun(t, `out = [range(1.0, 3), range("1", 3), range(b'\x01', 3d), range(0, 6, "2")]`, nil,
			ARR{core.NewIntRangeValue(1, 3, 1), core.NewIntRangeValue(1, 3, 1), core.NewIntRangeValue(1, 3, 1), core.NewIntRangeValue(0, 6, 2)})
		expectError(t, `range(1.5, 3)`, nil, "invalid_value: (range) argument start must be a whole number, got 1.5")
		expectError(t, `range(0, 3.5)`, nil, "invalid_value: (range) argument stop must be a whole number, got 3.5")
		expectError(t, `range(0, 3, 0.5)`, nil, "invalid_value: (range) argument step must be a whole number, got 0.5")
		expectError(t, `range(0, true)`, nil, "invalid_argument_type: (range) argument stop expects type int, got bool")
		expectError(t, `range(0, 3, 0.0)`, nil, "invalid_value: range step must be greater than 0, got 0") // the range's own check, after the read
	})
}

// TestFinDayCount pins fin.year_fraction (the exact day-count ratio), the conventions, the functions that take a
// fraction, and xnpv/xirr. Expected values are fin128's own outputs for the same calls.
func TestFinDayCount(t *testing.T) {
	pre := `fin := import("fin"); h := "half_even"; aa := fin.year_fraction_between(d"2027-07-01", d"2028-07-01", "ACT/ACT"); `
	run := func(src string, want any) { t.Helper(); expectRun(t, pre+src, nil, want) }
	fails := func(src, want string) { t.Helper(); expectError(t, pre+src, nil, want) }

	t.Run("the type", func(t *testing.T) {
		run(`out = [aa.string(), type_name(aa), fin.is_year_fraction(aa), fin.is_year_fraction(1)]`, ARR{"184/365+182/366", "fin.year_fraction", true, false})
		run(`out = aa.terms()`, ARR{184, 365, 182, 366})
		run(`out = fin.year_fraction(aa.terms()...) == aa`, true) // the round trip holds for every value
		run(`out = aa.round(10, h).string()`, "1.0013773486")
		fails(`aa.value(10, h)`, "invalid_method") // leaving the exact type is rounding: round(n, mode)
		run(`out = [f"{aa}", f"{aa:v}", aa.format()]`, ARR{"184/365+182/366", "fin.year_fraction(184, 365, 182, 366)", "184/365+182/366"})
		run(`out = import("json").encode(aa).string()`, "[184,365,182,366]")
		run(`out = fin.year_fraction(31, 365).string()`, "31/365")
		run(`out = fin.year_fraction(-31, 365).is_negative()`, true) // a period running backwards
		run(`out = fin.year_fraction().string()`, "0/1")             // the default
		run(`out = [fin.year_fraction().is_true(), fin.year_fraction(0, 365).is_true(), fin.year_fraction(1, 365).is_true()]`, ARR{false, false, true})
		run(`out = [fin.year_fraction(0, 365).is_zero(), fin.year_fraction(1, 365).is_positive()]`, ARR{true, true})
		fails(`fin.year_fraction(1, 0)`, "invalid_value: (fin.year_fraction) denominator must be between 1 and 65535")
		fails(`fin.year_fraction(1, 65536)`, "denominator must be between 1 and 65535")
		fails(`fin.year_fraction(1, 365, 0, 0)`, "denominator must be between 1 and 65535")
		fails(`fin.year_fraction(1, 365, 2)`, "wrong_num_arguments")
		fails(`fin.year_fraction(1)`, "wrong_num_arguments")
		fails(`fin.year_fraction(1.5, 365)`, "invalid_value: (fin.year_fraction) argument n1 must be a whole number, got 1.5")
		fails(`fin.year_fraction(1, true)`, "argument d1 expects type int, got bool")
		run(`out = fin.year_fraction(31.0, 365d).string()`, "31/365") // a count is an int parameter: a whole float/decimal reads
		fails(`fin.year_fraction(3000000000, 365)`, "out of range")
		fails(`aa.rational()`, "invalid_method")
	})

	t.Run("operators", func(t *testing.T) {
		run(`out = (aa + fin.year_fraction(31, 365)).string()`, "215/365+182/366")
		run(`out = [(fin.year_fraction(31, 365) * 12).string(), (12 * fin.year_fraction(31, 365)).string()]`, ARR{"372/365", "372/365"})
		run(`out = fin.year_fraction(31, 365) == fin.year_fraction(62, 730)`, true) // numeric equality
		run(`out = [fin.year_fraction(31, 365) < aa, aa > fin.year_fraction(1, 1), aa >= aa]`, ARR{true, true, true})
		run(`out = [fin.year_fraction(1, 1) == 1, aa == aa.round(10, h)]`, ARR{false, false}) // cross-type == is false
		run(`out = [fin.year_fraction(31, 365), fin.year_fraction(3, 360)].sort()[0].string()`, "3/360")
		fails(`aa + fin.year_fraction(1, 360)`, "result out of range") // three denominators reduce past the bound
		fails(`fin.year_fraction(31, 365) * 3000000000`, "result out of range")
		fails(`aa - aa`, "invalid_binary_operator")
		fails(`aa / 2`, "invalid_binary_operator")
		fails(`aa * aa`, "invalid_binary_operator")
		fails(`aa * 2d`, "invalid_binary_operator")
		fails(`aa + 1d`, "invalid_binary_operator")
		fails(`aa < 1`, "invalid_binary_operator")
	})

	t.Run("conventions", func(t *testing.T) {
		run(`out = fin.year_fraction_between(d"2026-02-01", d"2026-03-01", "30E/360").string()`, "30/360")
		run(`out = fin.year_fraction_between(d"2026-01-01", d"2026-02-01", "ACT/365F").string()`, "31/365") // a market alias
		run(`out = fin.year_fraction_between(d"2026-01-31", d"2026-02-28", "30E-ISDA/360").string()`, "30/360")
		run(`out = fin.year_fraction_between_final(d"2026-01-31", d"2026-02-28", "30E-ISDA/360").string()`, "28/360")
		run(`out = fin.days_between(d"2026-02-01", d"2026-03-01", "30E/360")`, 30) // the calendar says 28
		run(`out = [fin.days_in_year(d"2028-03-01", "ACT/360"), fin.days_in_year(d"2028-03-01", "ACT/ACT")]`, ARR{360, 366})
		run(`out = fin.conventions()`, ARR{"30B/360", "30E-ISDA/360", "30E/360", "30E3/360", "30U/360", "ACT/360", "ACT/365", "ACT/366", "ACT/ACT", "NL/365"})
		fails(`fin.year_fraction_between(d"2026-01-01", d"2026-02-01", "ACT/999")`, `unknown day-count convention "ACT/999"`)
		fails(`fin.year_fraction_between(t"2026-01-01T00:00:00Z", d"2026-02-01", "ACT/360")`, "invalid_argument_type: (fin.year_fraction_between) argument start expects type date (or date text, or epoch days), got time; convert a time with t.date() or t.date_in(zone)")
		// a date parameter reads its argument through the lossless date conversion: date text (string or runes) and
		// epoch days read as the date; a time is lossy (time of day, zone), so the caller converts it
		run(`out = [fin.days_between(d"2026-01-01", d"2026-03-01", "ACT/360"), fin.days_between("2026-01-01", d"2026-03-01", "ACT/360"), fin.days_between(u"2026-01-01", d"2026-03-01", "ACT/360"), fin.days_between(20454, d"2026-03-01", "ACT/360"), fin.days_between(d"2026-01-01", "2026-03-01", "ACT/360")]`, ARR{59, 59, 59, 59, 59})
		run(`out = fin.days_in_year("2028-03-01", "ACT/ACT")`, 366)
		run(`out = fin.days_between(t"2026-01-01T23:00:00Z".date(), d"2026-03-01", "ACT/360")`, 59)
		fails(`fin.days_between(t"2026-01-01T00:00:00Z", d"2026-03-01", "ACT/360")`, "convert a time with t.date() or t.date_in(zone)")
		fails(`fin.days_between("2026-13-01", d"2026-03-01", "ACT/360")`, "invalid_argument_type: (fin.days_between) argument start expects type date (or date text, or epoch days), got string: ")
		fails(`fin.days_between("2026-1-1", d"2026-03-01", "ACT/360")`, "got string: ")
		fails(`fin.days_between(u"Jan 1", d"2026-03-01", "ACT/360")`, "got immutable-runes: ")
		fails(`fin.days_between(3000000, d"2026-03-01", "ACT/360")`, "invalid_value: (fin.days_between) argument start: 3000000 epoch days is outside 0001-01-01…9999-12-31")
		fails(`fin.days_between(1 << 40, d"2026-03-01", "ACT/360")`, "epoch days is outside")
		fails(`fin.days_between(b"2026-01-01", d"2026-03-01", "ACT/360")`, "invalid_argument_type: (fin.days_between) argument start expects type date (or date text, or epoch days), got immutable-bytes")
		fails(`fin.days_between(20454.0, d"2026-03-01", "ACT/360")`, "got float")
		fails(`fin.days_between(20454d, d"2026-03-01", "ACT/360")`, "got decimal")
	})

	t.Run("functions of a fraction", func(t *testing.T) {
		run(`out = fin.accrue_simple(10000, 0.05d, fin.year_fraction_between(d"2026-01-01", d"2026-04-01", "ACT/365F"), 2, h).string()`, "123.29")
		run(`out = fin.accrue_simple(1000000, 0.05d, aa, 2, h).string()`, "50068.87")
		run(`out = fin.accrue_compound(10000, 0.06d, fin.year_fraction(1, 2), 12, 2, h).string()`, "303.78")
		run(`out = fin.compound_factor_for(0.05d, fin.year_fraction(1, 2), 10, h).string()`, "1.0246950766")
		run(`out = fin.discount_factor_for(0.05d, aa, 10, h).string()`, "0.9523169535")
		run(`tb := fin.year_fraction_between(d"2026-01-01", d"2026-04-01", "ACT/360"); out = [fin.discount_price(100, 0.04d, tb, 6, h).string(), fin.discount_rate(99, 100, tb, 6, h).string(), fin.discount_yield(99, 100, tb, 6, h).string()]`, ARR{"99.000000", "0.040000", "0.040404"})
		fails(`fin.accrue_simple(1, 0.05d, 0.5d, 2, h)`, "argument f expects type fin.year_fraction, got decimal")
	})

	t.Run("dated cashflows", func(t *testing.T) {
		cf := `cf := [{date: d"2026-01-01", amount: -10000}, {date: d"2026-06-30", amount: 2750}, {date: d"2027-01-01", amount: 4250}, {date: d"2027-06-30", amount: 3250}, {date: d"2028-01-01", amount: 2750}]; `
		run(cf+`out = fin.xnpv(0.09d, cf, "ACT/365F", 2, h).string()`, "1706.87")
		run(cf+`out = fin.xirr(cf, "ACT/365F", 10, h).string()`, "0.2449124168")
		run(cf+`out = fin.xirr(cf, "ACT/365F", {hi: 1}, 10, h).string()`, "0.2449124168")
		run(cf+`out = fin.xnpv(0.09d, cf.map(c => dict(c)), "ACT/365F", 2, h).string()`, "1706.87") // dicts read alike
		fails(cf+`fin.xnpv(0.09d, [cf[1], cf[0]], "ACT/365F", 2, h)`, "invalid_value: (fin.xnpv) entries must be in ascending order")
		fails(`fin.xnpv(0.09d, [], "ACT/365F", 2, h)`, "the cashflow stream is empty")
		fails(`fin.xnpv(0.09d, [{date: d"2026-01-01"}], "ACT/365F", 2, h)`, "a cashflow needs both date and amount")
		fails(`fin.xnpv(0.09d, [{date: d"2026-01-01", amount: 1, memo: "x"}], "ACT/365F", 2, h)`, `unknown key "memo"`)
		fails(`fin.xnpv(0.09d, [{date: t"2026-01-01T00:00:00Z", amount: 1}], "ACT/365F", 2, h)`, "invalid_argument_type: (fin.xnpv) argument flows[0].date expects type date (or date text, or epoch days), got time; convert a time with t.date() or t.date_in(zone)")
		// a flow's date is a date parameter: text, runes and epoch days read as the date
		run(cf+`out = fin.xnpv(0.09d, cf.map(func(c) { return {date: c.date.string(), amount: c.amount} }), "ACT/365F", 2, h).string()`, "1706.87")
		run(cf+`out = fin.xnpv(0.09d, cf.map(func(c) { return {date: c.date.runes(), amount: c.amount} }), "ACT/365F", 2, h).string()`, "1706.87")
		run(cf+`out = fin.xnpv(0.09d, cf.map(func(c) { return {date: c.date.int(), amount: c.amount} }), "ACT/365F", 2, h).string()`, "1706.87")
		fails(`fin.xnpv(0.09d, [{date: "2026-02-30", amount: 1}], "ACT/365F", 2, h)`, "argument flows[0].date expects type date (or date text, or epoch days), got string: ")
		fails(`fin.xnpv(0.09d, [{date: -1000000, amount: 1}], "ACT/365F", 2, h)`, "invalid_value: (fin.xnpv) argument flows[0].date: -1000000 epoch days is outside")
		fails(`fin.xnpv(0.09d, [{date: b"2026-01-01", amount: 1}], "ACT/365F", 2, h)`, "argument flows[0].date expects type date (or date text, or epoch days), got immutable-bytes")
		fails(`fin.xnpv(0.09d, [{date: d"2026-01-01", amount: 1.5}], "ACT/365F", 2, h)`, "argument flows[0].amount expects type decimal or int, got float")
		fails(`fin.xirr([{date: d"2026-01-01", amount: -1}, {date: d"2027-01-01", amount: -1}], "ACT/365F", 10, h)`, "the bracket does not contain a root")
	})
}

// TestFinTables pins the four rate/charge tables. Expected computed values are fin128's own outputs for the same calls.
func TestFinTables(t *testing.T) {
	pre := `fin := import("fin"); h := "half_even"; ` +
		`tr := fin.tiered_rates("0:0.005, 1000:0.007, 10000:0.009"); ` +
		`tc := fin.tiered_charges("0:0.015+2.00, 1000:0.01; min=25, max=500"); ` +
		`dr := fin.dated_rates("2026-01-01:0.04, 2026-07-01:0.02"); ` +
		`dc := fin.dated_charges("2024-01-01:25.00, 2025-01-01:30.00"); `
	run := func(src string, want any) { t.Helper(); expectRun(t, pre+src, nil, want) }
	fails := func(src, want string) { t.Helper(); expectError(t, pre+src, nil, want) }

	t.Run("tiered_rates", func(t *testing.T) {
		run(`out = [type_name(tr), fin.is_tiered_rates(tr), fin.is_tiered_rates(tc), tr.string(), f"{tr:v}"]`, ARR{"fin.tiered_rates", true, false, "0:0.005, 1000:0.007, 10000:0.009", `fin.tiered_rates("0:0.005, 1000:0.007, 10000:0.009")`})
		run(`out = format(tr.band(5000))`, `{"from": 1000d, "rate": 0.007d}`)
		fails(`tr.at(5000)`, "invalid_method") // a tiered table is keyed by an amount: band(amount)
		run(`out = [tr.charge(15000, "whole", 2, h).string(), tr.charge(15000, "marginal", 2, h).string(), tr.rate(15000, "marginal", 6, h).string()]`, ARR{"135.00", "113.00", "0.007533"})
		run(`out = tr.charge_parts(15000, "marginal", 2, h).map(p => p.amount.string())`, ARR{"5.00", "63.00", "45.00"})
		run(`out = format(tr.charge_parts(15000, "marginal", 2, h)[1])`, `{"amount": 63.00d, "fixed": 0d, "from": 1000d, "rate": 0.007d, "to": 10000d}`)
		run(`out = tr.accrue(15000, fin.year_fraction(31, 365), "marginal", 2, h).string()`, "9.60")
		run(`out = fin.tiered_rates(tr.bands()) == tr`, true)
		run(`out = fin.tiered_rates([{from: 0, rate: 0.005d}, {from: 1000, rate: 0.007d}]).string()`, "0:0.005, 1000:0.007")
		fails(`tr.charge(1, "Whole", 2, h)`, `unknown rule "Whole", expected one of: whole, marginal`)
		fails(`tr.charge(1.5, "whole", 2, h)`, "argument amount expects type decimal or int, got float")
		fails(`tr.accrue(1, 0.5d, "whole", 2, h)`, "argument f expects type fin.year_fraction")
		fails(`tr.charge(1, "whole")`, "wrong_num_arguments")
	})

	t.Run("tiered_charges", func(t *testing.T) {
		run(`out = [tc.charge(500, "whole", 2, h).string(), tc.charge(100000, "whole", 2, h).string(), tc.charge(3000, "marginal", 2, h).string()]`, ARR{"25.00", "500.00", "37.00"}) // min and max clamp
		run(`out = format(tc.bounds())`, `{"max": 500d, "min": 25d}`)
		run(`out = format(tc.band(2000))`, `{"fixed": 0d, "from": 1000d, "rate": 0.01d}`)
		fails(`tc.at(2000)`, "invalid_method")
		run(`out = fin.tiered_charges(tc.bands(), 25, 500) == tc`, true)
		run(`out = fin.tiered_charges([{from: 0, rate: 0.01d, fixed: 2}], 0, 0).bounds().max.string()`, "0") // 0 = no cap
		fails(`tc.rate(1, "whole", 2, h)`, "invalid_method")                                                 // a fixed component is money, not a rate
		fails(`tc.accrue(1, fin.year_fraction(1, 2), "whole", 2, h)`, "invalid_method")
		fails(`fin.tiered_charges([{from: 0, rate: 1, fixed: 0}])`, "invalid_argument_type: (fin.tiered_charges) argument first (text) expects type string or runes, got array") // one argument is the text reading
		fails(`fin.tiered_charges([{from: 0, rate: 1, fixed: 0}], 0)`, "wrong_num_arguments: (fin.tiered_charges) expected () | (text) | (bands, min, max), got 2 arguments")
		fails(`fin.tiered_charges([{from: 0, rate: 1}], 0, 0)`, `missing key "fixed"`)
	})

	t.Run("dated_rates", func(t *testing.T) {
		run(`out = dr.at(d"2026-08-01").string()`, "0.02")
		run(`out = dr.at(d"2025-12-31", 0.05d).string()`, "0.05") // the fallback answers only a date before the first band
		run(`out = dr.at(d"2026-08-01", 0.05d).string()`, "0.02")
		run(`out = [dr.apply(1000, d"2026-02-01", 2, h).string(), dr.apply(1000, d"2025-02-01", 0.05d, 2, h).string()]`, ARR{"40.00", "50.00"})
		run(`out = dr.accrue_between(10000, d"2026-01-01", d"2027-01-01", "ACT/365F", 2, h).string()`, "299.18")
		run(`out = dr.accrue_parts_between(10000, d"2026-01-01", d"2027-01-01", "ACT/365F", 2, h).map(p => [p.start.string(), p.end.string(), p.amount.string()])`, ARR{ARR{"2026-01-01", "2026-07-01", "198.36"}, ARR{"2026-07-01", "2027-01-01", "100.82"}})
		run(`out = fin.dated_rates(dr.bands()) == dr`, true)
		fails(`dr.at(d"2025-12-31")`, "invalid_value: (at) no band covers the argument")
		fails(`dr.accrue_between(10000, d"2025-01-01", d"2027-01-01", "ACT/365F", 2, h)`, "table does not cover the whole period")
		fails(`dr.accrue_between(10000, d"2026-01-01", d"2027-01-01", "ACT/999", 2, h)`, "unknown day-count convention")
		fails(`dr.at(d"2025-12-31", "x")`, "invalid_argument_type: (at) argument fallback expects type decimal or int, got string")
		fails(`dr.accrue(10000, d"2026-01-01", d"2027-01-01", "ACT/365F", 2, h)`, "invalid_method") // the period as dates: accrue_between
		fails(`dr.accrue_parts(10000, d"2026-01-01", d"2027-01-01", "ACT/365F", 2, h)`, "invalid_method")
		fails(`dr.at(t"2026-08-01T00:00:00Z")`, "invalid_argument_type: (at) argument on expects type date (or date text, or epoch days), got time; convert a time with t.date() or t.date_in(zone)")
		// on and a band's from are date parameters: text, runes and epoch days read as the date
		run(`out = [dr.at(d"2026-08-01"), dr.at("2026-08-01"), dr.at(u"2026-08-01"), dr.at(d"2026-08-01".int())].map(x => x.string())`, ARR{"0.02", "0.02", "0.02", "0.02"})
		run(`out = dr.apply(1000, "2026-02-01", 2, h).string()`, "40.00")
		run(`out = dr.accrue_between(10000, "2026-01-01", d"2027-01-01".int(), "ACT/365F", 2, h).string()`, "299.18")
		run(`out = fin.dated_rates([{from: "2026-01-01", rate: 0.04d}, {from: u"2026-07-01", rate: 0.02d}]) == dr`, true)
		run(`out = fin.dated_rates([{from: d"2026-01-01".int(), rate: 0.04d}, {from: d"2026-07-01", rate: 0.02d}]) == dr`, true)
		fails(`dr.at("2026-08-32")`, "invalid_argument_type: (at) argument on expects type date (or date text, or epoch days), got string: ")
		fails(`dr.at(3000000)`, "invalid_value: (at) argument on: 3000000 epoch days is outside")
		fails(`dr.at(b"2026-08-01")`, "invalid_argument_type: (at) argument on expects type date (or date text, or epoch days), got immutable-bytes")
		fails(`fin.dated_rates([{from: t"2026-01-01T00:00:00Z", rate: 1}])`, "argument bands[0].from expects type date (or date text, or epoch days), got time; convert a time with t.date() or t.date_in(zone)")
		fails(`fin.dated_rates([{from: "2026", rate: 1}])`, "argument bands[0].from expects type date (or date text, or epoch days), got string: ")
		fails(`dc.at(t"2025-06-01T00:00:00Z")`, "convert a time with t.date() or t.date_in(zone)")
		run(`out = dc.at("2025-06-01").string()`, "30.00")
	})

	t.Run("dated_charges", func(t *testing.T) {
		run(`out = dc.at(d"2025-06-01").string()`, "30.00")
		run(`out = fin.dated_charges(dc.bands()) == dc`, true)
		run(`out = format(dc.bands()[0])`, `{"amount": 25.00d, "from": date("2024-01-01")}`)
		fails(`dc.apply(1, d"2025-01-01", 2, h)`, "invalid_method") // an amount times an amount means nothing
		// the fallback answers only a date before the first band, as dated_rates' does
		run(`out = dc.at(d"2023-12-31", 20).format("v")`, "20d")
		run(`out = dc.at(d"2025-06-01", 20).string()`, "30.00")
		run(`out = dc.at(d"2024-01-01", 20).string()`, "25.00") // a band's own date is covered
		fails(`dc.at(d"2023-12-31")`, "invalid_value: (at) no band covers the argument")
		fails(`dc.at(d"2023-12-31", "x")`, "invalid_argument_type: (at) argument fallback expects type decimal or int, got string")
		fails(`dc.at(d"2025-06-01", "x")`, "invalid_argument_type") // checked whether or not it would have been used
		fails(`dc.at(d"2025-06-01", 1, 2)`, "wrong_num_arguments")
	})

	t.Run("contract", func(t *testing.T) {
		// equality is band by band and numeric; a redundant band is not the same table (marginal charges differ)
		run(`out = [fin.tiered_rates("0:0.50") == fin.tiered_rates("0:0.5"), fin.tiered_rates("0:0, 1000:0") == fin.tiered_rates("0:0")]`, ARR{true, false})
		run(`out = fin.tiered_rates("0:0.50").string()`, "0:0.50") // the digits as written
		run(`out = tr == "0:0.005, 1000:0.007, 10000:0.009"`, false)
		// the default is the zero-rate table, and it is the one falsy value
		run(`out = [fin.tiered_rates() == fin.tiered_rates("0:0"), fin.dated_rates().string(), fin.tiered_charges().string()]`, ARR{true, "0001-01-01:0", "0:0"})
		run(`out = [fin.tiered_rates().is_true(), fin.tiered_charges().is_true(), fin.dated_rates().is_true(), fin.dated_charges().is_true(), tr.is_true()]`, ARR{false, false, false, false, true})
		run(`out = [import("json").encode(tr).string(), import("json").encode(tc).string()]`, ARR{`"0:0.005, 1000:0.007, 10000:0.009"`, `"0:0.015+2.00, 1000:0.01; min=25, max=500"`})
		run(`cfg := import("json").decode(import("json").encode({rates: tr})); out = fin.tiered_rates(cfg.rates) == tr`, true) // a config stores the text form
		fails(`fin.tiered_rates("")`, "invalid_value: (fin.tiered_rates) a table needs at least one band")
		fails(`fin.tiered_rates("  ")`, "a table needs at least one band")
		fails(`fin.tiered_rates([])`, "a table needs at least one band")
		fails(`fin.tiered_rates("100:0.01")`, "the first band must start at zero")
		fails(`fin.tiered_rates("0:0.01, x")`, "conversion: cannot convert string to fin.tiered_rates: malformed table text at byte 8")
		fails(`fin.tiered_rates("0:0.01, 0:0.02")`, "entries must be in ascending order")
		fails(`fin.tiered_charges("0:0.01; min=10, max=5")`, "the maximum must not be below the minimum")
		fails(`fin.tiered_rates([{from: 0, rate: 0.5}])`, "argument bands[0].rate expects type decimal or int, got float")
		fails(`fin.tiered_rates([{from: 0, rate: 1, x: 1}])`, `unknown key "x"`)
		fails(`fin.tiered_rates(5)`, "invalid_argument_type")
		// a table is a value, not a container
		fails(`for b in tr { }`, "not_iterable")
		fails(`tr[0]`, "not_accessible")
		fails(`tr.len()`, "invalid_method")
		fails(`tr < tr`, "invalid_binary_operator")
		fails(`tr + tr`, "invalid_binary_operator")
	})
}

// TestFinRoot pins fin.root / fin.brackets: bisection over a script callback, with the callback's own error
// surfacing (never fin128's), and a fatal error staying fatal.
func TestFinRoot(t *testing.T) {
	pre := `fin := import("fin"); h := "half_even"; `
	run := func(src string, want any) { t.Helper(); expectRun(t, pre+src, nil, want) }
	fails := func(src, want string) { t.Helper(); expectError(t, pre+src, nil, want) }

	run(`out = fin.root(x => x * x - 2, 10, h).string()`, "1.4142135624")
	run(`out = fin.root(x => x * x - 2, {lo: 0, hi: 2}, 10, h).string()`, "1.4142135624")
	run(`out = fin.root(r => fin.npv(r, [-1000, 300, 400, 500], 12, h), 10, h) == fin.irr([-1000, 300, 400, 500], 10, h)`, true)
	run(`out = fin.root(r => fin.root(x => x - r, 10, h) - 0.25d, 10, h).string()`, "0.2500000000") // re-entrant
	run(`out = [fin.brackets(x => x * x - 2), fin.brackets(x => x * x + 1), fin.brackets(x => x - 20), fin.brackets(x => x - 20, {hi: 50})]`, ARR{true, false, false, true})
	// the cost is bounded by the solver spec: at most max_iter + 2 evaluations
	run(`n := 0; fin.root(func(x) { n += 1; return x - 1 }, 10, h); out = n <= 102`, true)

	// fin128's own failures
	fails(`fin.root(x => x * x + 1, 10, h)`, "invalid_value: (fin.root) the bracket does not contain a root")
	fails(`fin.root(x => x * x - 2, {max_iter: 3}, 10, h)`, "(fin.root) the solver did not converge")
	// a raise inside the callback surfaces as itself, and the script is not called again after it
	fails(`fin.root(func(x) { raise("boom") }, 10, h)`, "boom")
	fails(`fin.brackets(func(x) { raise("boom") })`, "boom")
	fails(`fin.root(x => 1 / 0, 10, h)`, "division_by_zero")
	run(`try := func(f) r { defer func(){ e := recover(); if e != undefined { r = e } }(); r = f() }; m := 0; `+
		`e := try(func() { return fin.root(func(x) { m += 1; if x > 0 { raise("late") }; return x }, 10, h) }); out = [e.value(), m]`, ARR{"late", 2})
	// a fatal error stays fatal: recover() cannot catch it, and fin.root does not swallow it
	fails(`g := func(x) { return 1 + g(x) }; fin.root(g, 10, h)`, "stack_overflow") // non-tail: a tail call would loop
	fails(`try := func(f) r { defer func(){ e := recover(); if e != undefined { r = e } }(); r = f() }; `+
		`g := func(x) { return 1 + g(x) }; try(func() { return fin.root(g, 10, h) })`, "stack_overflow") // recover() cannot catch it
	// the callback's contract
	fails(`fin.root(x => 0.5, 10, h)`, "argument f's result expects type decimal or int, got float")
	fails(`fin.root(x => (x - 2).string(), 10, h)`, "argument f's result expects type decimal or int, got string") // a result, not a parameter
	fails(`fin.root(x => "a", 10, h)`, "argument f's result expects type decimal or int, got string")
	fails(`fin.root((x, y) => x, 10, h)`, "expects type function of one argument, got function of 2 arguments")
	fails(`fin.root(() => 0, 10, h)`, "expects type function of one argument, got function of 0 arguments")
	fails(`fin.root(func(x, y, ...z) { return 0 }, 10, h)`, "expects type function of one argument, got function of 2 or more arguments")
	// any callable that accepts one argument is called with it (core.CallbackForm): a variadic function, a builtin,
	// a bound member
	run(`out = fin.root(func(...x) { return x[0] * x[0] - 2 }, 10, h).string()`, "1.4142135624")
	run(`out = fin.root(func(x, ...r) { return x * x - 2 }, 10, h).string()`, "1.4142135624")
	run(`out = fin.root(decimal, {lo: -1, hi: 1}, 10, h).string()`, "0.0000000000")
	run(`out = [fin.root(1d.copy_sign, {lo: -1, hi: 2}, 10, h).string(), fin.brackets(1d.copy_sign, {lo: -1, hi: 1})]`, ARR{"0.0000000000", true})
	fails(`fin.root(5, 10, h)`, "argument f expects type function, got int")
	fails(`fin.root(x => x, 10)`, "wrong_num_arguments")
	fails(`fin.root(x => x, {guess: 1}, 10, h)`, `unknown solver key "guess"`)
}

func TestDictRecord(t *testing.T) {
	// merge via '+' — new capability, dict/record had no BinaryOp hook at all before this redesign.
	// rhs always wins key collisions (last-writer-wins); record + record stays record, but dict
	// wins the moment either side is dict (dict is the more general of the pair).
	expectRun(t, `out = (dict({a: 1}) + dict({b: 2})).keys().sort()`, nil, ARR{"a", "b"})
	expectRun(t, `out = (dict({a: 1, b: 1}) + dict({b: 2}))["b"]`, nil, 2)
	expectRun(t, `r := {a: 1} + {b: 2}; out = [r.a, r.b]`, nil, ARR{1, 2})
	expectRun(t, `out = ({a: 1, b: 1} + {b: 2}).b`, nil, 2)
	expectRun(t, `out = type_name({a: 1} + {b: 2})`, nil, "record")
	expectRun(t, `out = ({a: 1} + dict({b: 2})).keys().sort()`, nil, ARR{"a", "b"})
	expectRun(t, `out = (dict({a: 1}) + {b: 2}).keys().sort()`, nil, ARR{"a", "b"})
	expectRun(t, `out = type_name({a: 1} + dict({b: 2}))`, nil, "dict")
	expectRun(t, `out = type_name(dict({a: 1}) + {b: 2})`, nil, "dict")
	// rhs still wins collisions regardless of which side is dict vs. record.
	expectRun(t, `out = ({a: 1, b: 1} + dict({b: 2}))["b"]`, nil, 2)
	expectRun(t, `out = (dict({a: 1, b: 1}) + {b: 2})["b"]`, nil, 2)

	// '-' is not defined on a dict: removal of a key is dict's own remove() member
	expectError(t, `out = dict({a: 1, b: 2}) - "a"`, nil, "invalid_binary_operator: dict - string: - is not defined on a collection — use remove")
	expectRun(t, `out = dict({a: 1, b: 2}).remove("a").keys()`, nil, ARR{"b"})
	expectRun(t, `out = dict({a: 1}).remove("z").keys()`, nil, ARR{"a"}) // missing key: no-op
	// record has no '-' at all — its removal goes through remove()/remove_in_place() instead.
	expectError(t, `out = {a: 1} - "a"`, nil, "invalid_binary_operator: record - string")

	expectRun(t, `out = len({})`, nil, 0)
	expectRun(t, `out = len(dict())`, nil, 0)
	expectRun(t, `out = len(dict({}))`, nil, 0)

	expectRun(t, `out = len({a: 1})`, nil, 1)
	expectRun(t, `out = len(dict({a: 1}))`, nil, 1)

	expectRun(t, `out = len({a: 1, b: 2})`, nil, 2)
	expectRun(t, `out = len(dict({a: 1, b: 2}))`, nil, 2)

	expectRun(t, `out = dict() == ""`, nil, false)
	expectRun(t, `out = dict() == {}`, nil, true)
	expectRun(t, `out = dict({a: 1}) == {a: 1}`, nil, true)
	expectRun(t, `out = dict({a: 1}) == {a: 1, b: 1}`, nil, false)

	expectRun(t, `out = {a: 1}["a"]`, nil, 1)
	expectRun(t, `out = {a: 1}.a`, nil, 1)

	expectRun(t, `out = dict({a: 1})["a"]`, nil, 1)
}

func TestBytes(t *testing.T) {
	// a rune contributes its encoding, and an escape's encoding is its octet — on every add, remove and match path
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = b"x" + e`, nil, []byte{'x', 0xff})
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = e + b"x"`, nil, []byte{0xff, 'x'})
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = b"x".concat(e)`, nil, []byte{'x', 0xff})
	expectError(t, `s := b"a\xffb".string(); e := s[1]; out = b"a\xffb" - e`, nil, "invalid_binary_operator: immutable-bytes - rune: - is not defined on a collection — use remove")
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = b"a\xffb".remove(e)`, nil, []byte("ab"))
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = e in b"a\xffb"`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = b"a\xffb".contains(e)`, nil, true)
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = b"x" + runes([e])`, nil, []byte{'x', 0xff})
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = [b"x", b"y"].join(bytes(e))`, nil, []byte{'x', 0xff, 'y'})
	expectRun(t, `out = b'A'`, nil, byte(65))
	expectRun(t, `out = b'\x00'`, nil, byte(0))
	expectRun(t, `out = b'\n'`, nil, byte('\n'))

	expectRun(t, `out = b"Hello World!"`, nil, []byte("Hello World!"))
	expectRun(t, `out = b"Hello" + b" " + b"World!"`, nil, []byte("Hello World!"))
	expectRun(t, `out = b"abc" == bytes("abc")`, nil, true)
	expectRun(t, `out = b"abc"[1]`, nil, byte(98))

	expectRun(t, `out = bytes("Hello World!")`, nil, []byte("Hello World!"))
	expectRun(t, `out = bytes("Hello") + bytes(" ") + bytes("World!")`, nil, []byte("Hello World!"))

	// bytes ordering — same-type, a new capability that was missing entirely before this redesign.
	expectRun(t, `out = bytes("abc") < bytes("abd")`, nil, true)
	expectRun(t, `out = bytes("abd") > bytes("abc")`, nil, true)
	expectRun(t, `out = bytes("abc") <= bytes("abc")`, nil, true)
	expectRun(t, `out = bytes("abc") >= bytes("abc")`, nil, true)

	// fixed rank bytes > runes > string, order-independent for the TYPE, but content order still
	// respects which side was written first (concatenation is never commutative in content).
	expectRun(t, `out = bytes("ab") + runes("cd")`, nil, []byte("abcd"))
	expectRun(t, `out = runes("cd") + bytes("ab")`, nil, []rune("cdab")) // receiver decides: runes
	expectRun(t, `out = bytes("ab") + "cd"`, nil, []byte("abcd"))
	expectRun(t, `out = "cd" + bytes("ab")`, nil, "cdab") // receiver decides: string
	expectRun(t, `out = bytes("ab") > runes("cd")`, nil, false)
	expectRun(t, `out = runes("cd") > bytes("ab")`, nil, true)
	expectRun(t, `out = bytes("ab") > "cd"`, nil, false)

	// byte/rune scalars joining bytes — bytes owns both, never the scalar.
	expectRun(t, `out = b'A' + bytes("bc")`, nil, []byte("Abc"))
	expectRun(t, `out = bytes("bc") + b'A'`, nil, []byte("bcA"))
	expectRun(t, `out = 'A' + bytes("bc")`, nil, []byte("Abc"))
	expectRun(t, `out = bytes("bc") + 'A'`, nil, []byte("bcA"))

	// '-' is not defined on bytes: removal is the member remove — byte/rune/string/bytes/runes all
	// accepted there, non-mutating. No reflected form (scalar/sequence - bytes is never defined).
	for _, operand := range []string{`b'a'`, `bytes("an")`, `"b"`, `'b'`, `runes("an")`, `98`, `[98]`, `range(0, 2)`, `dict({a: 1})`, `1.5`} {
		expectError(t, `out = bytes("banana") - `+operand, nil, "invalid_binary_operator: bytes - ")
		expectError(t, `b := bytes("banana"); b -= `+operand, nil, ": - is not defined on a collection — use remove")
	}
	expectError(t, `out = bytes("banana") - undefined`, nil, "invalid_binary_operator: bytes - undefined: undefined has no value")
	expectRun(t, `out = bytes("banana").remove(b'a')`, nil, []byte("bnn"))
	expectRun(t, `out = bytes("banana").remove(bytes("an"))`, nil, []byte("ba"))
	expectRun(t, `out = bytes("abc").remove("b")`, nil, []byte("ac"))
	expectRun(t, `out = bytes("abc").remove('b')`, nil, []byte("ac"))
	expectRun(t, `out = bytes("banana").remove(runes("an"))`, nil, []byte("ba"))
	expectError(t, `out = b'a' - bytes("banana")`, nil, "invalid_binary_operator: byte - bytes")

	// bytes[] -> byte
	expectRun(t, `out = bytes("abcde")[0]`, nil, byte(97))
	expectRun(t, `out = bytes("abcde")[1]`, nil, byte(98))
	expectRun(t, `out = bytes("abcde")[4]`, nil, byte(101))
	expectRun(t, `out = bytes("abcde")[-1]`, nil, byte(101))
	expectRun(t, `out = bytes("abcde")[-2]`, nil, byte(100))
	expectError(t, `out = bytes("abcde")[-6]`, nil, "index_out_of_bounds")
	expectError(t, `out = bytes("abcde")[10]`, nil, "index_out_of_bounds")

	// bytes[a:b] -> bytes
	expectRun(t, `out = bytes("abcde")[1:4]`, nil, []byte("bcd"))
	expectRun(t, `out = bytes("abcde")[:-1]`, nil, []byte("abcd"))
	expectRun(t, `out = bytes("abcde")[1:-1]`, nil, []byte("bcd"))
	expectRun(t, `out = bytes("abcde")[-2:]`, nil, []byte("de"))
	expectRun(t, `out = bytes("abcde")[-3:-1]`, nil, []byte("cd"))
	expectError(t, `out = bytes("abcde")[3:1]`, nil, "index_out_of_bounds: (slice) start 3 is after end 1")
	expectRun(t, `out = bytes("abcde")[3:?1]`, nil, []byte{})
	expectError(t, `out = bytes("abcde")[10:20]`, nil, "index_out_of_bounds: (slice) start 10 out of range [-5, 5] for length 5")
	expectRun(t, `out = bytes("abcde")[?10:?20]`, nil, []byte{})
	expectRun(t, `out = bytes("abcde")[1:5:2]`, nil, []byte("bd"))
	expectError(t, `out = bytes("abcde")[1:5:-1]`, nil, "index_out_of_bounds: (slice) start 1 is before end 5 for step -1")
	expectRun(t, `out = bytes("abcde")[1:?5:-1]`, nil, []byte(""))
	expectRun(t, `out = bytes("abcde")[4:0:-1]`, nil, []byte("edcb"))
	expectRun(t, `out = bytes("abcde")[0:5:2]`, nil, []byte("ace"))
	expectRun(t, `out = bytes("abcde")[::-1]`, nil, []byte("edcba"))
	expectError(t, `out = bytes("abcde")[::0]`, nil, "step cannot be zero")

	o := core.NewBytesValue([]byte("Hello World!"), false)
	s, _ := o.AsString()
	require.Equal(t, "Hello World!", s)
	require.Equal(t, "bytes([72, 101, 108, 108, 111, 32, 87, 111, 114, 108, 100, 33])", o.String())

	expectRun(t, fmt.Sprintf(`out = bytes([72, 101, 108, 108, 111, 32, 87, 111, 114, 108, 100, 33]) == %s`, o.String()), nil, true)

	v := core.NewBytesValue([]byte("hello"), false)
	expectRun(t, fmt.Sprintf(`out = bytes("hello") == %s`, v.String()), nil, true)

	expectRun(t, `out = bytes("abcde").len()`, nil, 5)
	expectRun(t, `out = bytes("abcde").is_empty()`, nil, false)
	expectRun(t, `out = bytes().is_empty()`, nil, true)
	expectRun(t, `out = bytes("abcde").first()`, nil, byte(97))
	expectRun(t, `out = bytes("abcde").last()`, nil, byte(101))

	expectRun(t, `out = bytes("abc").array()`, nil, ARR{97, 98, 99})
	expectError(t, `out = bytes("abc").record()`, nil, "invalid_method") // elements are never entries
	expectError(t, `out = bytes("abc").dict()`, nil, "invalid_method")
	expectRun(t, `out = bytes("abc").string()`, nil, "abc")
	expectRun(t, `out = "abc".bytes().array().string()`, nil, "abc")
	expectRun(t, `out = bytes("abc").format()`, nil, "abc")
	expectRun(t, `out = bytes("abc").format("v")`, nil, "bytes([97, 98, 99])")

	expectRun(t, `out = 98 in bytes("abc")`, nil, true)
	expectRun(t, `out = bytes("abc").contains(98)`, nil, true)
	expectRun(t, `out = 255 in bytes("abc")`, nil, false)
	expectRun(t, `out = bytes("abc").contains(255)`, nil, false)
	expectRun(t, `out = bytes("bc") in bytes("abc")`, nil, true)
	expectRun(t, `out = bytes("abc").contains(bytes("bc"))`, nil, true)
	expectRun(t, `out = bytes("bd") in bytes("abc")`, nil, false)
	expectRun(t, `out = bytes("abc").contains(bytes("bd"))`, nil, false)
	expectRun(t, `out = bytes("bd") not in bytes("abc")`, nil, true)
	expectRun(t, `out = bytes("hello").sort()`, nil, []byte("ehllo"))
	expectRun(t, `out = bytes("").dedup()`, nil, []byte(""))
	expectRun(t, `out = bytes("a").dedup()`, nil, []byte("a"))
	expectRun(t, `out = bytes("aabbccd").dedup()`, nil, []byte("abcd"))
	expectRun(t, `out = bytes("abc").dedup()`, nil, []byte("abc"))
	expectRun(t, `out = bytes("abab").dedup()`, nil, []byte("abab"))
	expectRun(t, `out = bytes("hello").sort().dedup()`, nil, []byte("ehlo"))
	expectRun(t, `out = bytes([1, 1, 2, 2, 3]).dedup()`, nil, []byte{1, 2, 3})
	expectRun(t, `out = bytes("").unique()`, nil, []byte(""))
	expectRun(t, `out = bytes("abc").unique()`, nil, []byte("abc"))
	expectRun(t, `out = bytes("hello").unique()`, nil, []byte("helo"))
	expectRun(t, `out = bytes("abab").unique()`, nil, []byte("ab"))
	expectRun(t, `out = bytes([3, 1, 2, 1, 3, 2]).unique()`, nil, []byte{3, 1, 2})
	expectRun(t, `out = bytes("").reverse()`, nil, []byte(""))
	expectRun(t, `out = bytes("hello").reverse()`, nil, []byte("olleh"))
	expectRun(t, `out = bytes([1, 2, 3]).reverse()`, nil, []byte{3, 2, 1})
	expectRun(t, `out = bytes("").chunk(2)`, nil, ARR{})
	expectRun(t, `out = bytes("hello").chunk(2)`, nil, ARR{[]byte("he"), []byte("ll"), []byte("o")})
	expectRun(t, `out = bytes("hello").chunk(10)`, nil, ARR{[]byte("hello")})
	expectRun(t, `out = bytes("hello").keep_if(x => x > 'e')`, nil, []byte("hllo"))
	expectRun(t, `out = bytes("hello").keep_if((i, x) => i > 2)`, nil, []byte("lo"))
	expectRun(t, `out = bytes("hello").count_if(x => x > 'e')`, nil, 4)
	expectRun(t, `out = bytes("hello").count_if((i, x) => i > 2)`, nil, 2)
	expectRun(t, `out = bytes("hello").all(x => x > 'a')`, nil, true)
	expectRun(t, `out = bytes("hello").all(x => x > 'e')`, nil, false)
	expectRun(t, `out = bytes("hello").all((i, x) => i < 5)`, nil, true)
	expectRun(t, `out = bytes("hello").all((i, x) => i < 3)`, nil, false)
	expectRun(t, `out = bytes("hello").any(x => x == 'e')`, nil, true)
	expectRun(t, `out = bytes("hello").any(x => x == 'z')`, nil, false)
	expectRun(t, `out = bytes("hello").any((i, x) => i == 1 && x == 'e')`, nil, true)
	expectRun(t, `out = bytes("hello").any((i, x) => i == 1 && x == 'z')`, nil, false)
	expectRun(t, `out = bytes("hello").index_if(x => x == 'l')`, nil, 2)
	expectRun(t, `out = bytes("hello").index_if(x => x == 'z')`, nil, core.Undefined)
	expectRun(t, `out = bytes("hello").index_if((i, x) => i == 3)`, nil, 3)
	expectRun(t, `out = bytes("hello").index_if((i, x) => i > 100)`, nil, core.Undefined)
	expectRun(t, `out = bytes("").index_if(x => true)`, nil, core.Undefined)
	expectError(t, `bytes("x").index()`, nil, "wrong_num_arguments")
	expectRun(t, `out = bytes("hello").index(bytes("ll"))`, nil, 2) // run reading, octet offsets
	expectRun(t, `out = bytes("hello").index("ll")`, nil, 2)        // text encodes into the receiver's representation
	expectRun(t, `out = bytes("hello").index_last(b'l')`, nil, 3)   // element reading
	expectError(t, `out = bytes("x").index_if(func() { return true })`, nil, "invalid_argument_type: (index_if) argument first expects type f/1 or f/2")
	expectRun(t, `out = bytes("hello").min()`, nil, byte('e'))
	expectRun(t, `out = bytes("hello").max()`, nil, byte('o'))
	// int + byte now owns the pairing (byte's ring arithmetic wins, int declines) — out becomes
	// byte after the first accumulation, not int as it used to.
	expectRun(t, `
out = 0
ignored := bytes("abc").for_each(func(b) {
	out += b // byte ring arithmetic: 97+98+99 wraps mod 256
	return b < 'b' // ignored — full pass
})
`, nil, byte(38))
	expectRun(t, `
items := []
ignored := bytes("ABC").for_each(func(i, b) {
	items = items.push(i, b)
	return true
})
out = items
`, nil, ARR{0, byte('A'), 1, byte('B'), 2, byte('C')})
	expectRun(t, `
items := []
for i, b in bytes("ABC") {
	items = items.push(i, b)
}
out = items
`, nil, ARR{0, byte('A'), 1, byte('B'), 2, byte('C')})
}

func TestBytesMutability(t *testing.T) {
	// index assignment
	expectRun(t, `b := bytes("hello"); b[0] = 'H'; out = b`, nil, []byte("Hello"))
	expectRun(t, `b := bytes("hello"); b[-2] = '!'; out = b`, nil, []byte("hel!o"))
	expectRun(t, `b := bytes("abc"); b[0] = 65; out = b`, nil, []byte("Abc"))

	// concat
	expectRun(t, `b := bytes("ab"); b2 := b.concat('c'); out = b2`, nil, []byte("abc"))
	expectRun(t, `b := bytes("ab"); b2 := b.concat('c', 'd'); out = b2`, nil, []byte("abcd"))
	expectRun(t, `b := bytes("ab"); b2 := b.concat(bytes("cd")); out = b2`, nil, []byte("abcd"))
	expectError(t, `b := bytes("ab"); b2 := b.concat(99)`, nil, "invalid_argument_type") // bytes + 99 raises, so concat(99) does
	expectRun(t, `b := bytes("ab"); b2 := b.push(99); out = b2`, nil, []byte("abc"))     // one octet by value is push
	expectRun(t, `b := bytes("ab"); b2 := b.concat('c'); out = b`, nil, []byte("ab"))

	// sum/avg are gone: they widened byte to int against the type's own arithmetic
	expectError(t, `out = bytes("abc").sum()`, nil, "invalid_method")
	expectError(t, `out = bytes("abc").avg()`, nil, "invalid_method")
	expectRun(t, `out = bytes("abc").reduce(0, func(acc, b) { return acc + b.int() })`, nil, 97+98+99)
	expectError(t, `out = bytes().avg()`, nil, "invalid_method")
	// map is strictly 1:1 and answers the RECEIVER'S type — a bytes receiver
	// answers bytes; a result outside the octet domain, a sequence, or undefined raises
	expectRun(t, `out = bytes("abc").map(func(b) { return b + 1 })`, nil, []byte("bcd"))
	expectError(t, `bytes("abc").map(func(i, b) { return [i, b] })`, nil, "invalid_argument_type") // an array is not text content
	expectError(t, `bytes("abc").map(func(b) { return bytes("xx") })`, nil, "invalid_value")       // a text run is flat_map's
	expectError(t, `bytes([200, 100]).map(func(b) { return b.int() * 2 })`, nil, "invalid_value")  // 400 leaves the octet domain
	// byte + int now owns the pairing (wraps mod 256) — converted explicitly to keep this an
	// unwrapped int sum, matching the original intent rather than relying on byte accumulation.
	expectRun(t, `out = bytes("abc").reduce(0, func(acc, b) { return acc + b.int() })`, nil, 97+98+99)
	expectRun(t, `out = bytes("abc").reduce("", func(acc, i, b) { return acc + i.string() + b.string() })`, nil, "0a1b2c") // b.string() is the symbol now

	// type names
	expectRun(t, `out = type_name(bytes("abc"))`, nil, "bytes")
	expectRun(t, `out = type_name(freeze(bytes("abc")))`, nil, "immutable-bytes")

	// immutable rejects writes
	expectError(t, `b := freeze(bytes("abc")); b[0] = 'X'`, nil, "not_assignable: type immutable-bytes does not support assignment via indexing or field access")

	// slice always produces a fresh independent buffer, so it is mutable regardless of the source's
	// mutability — same convention as copy() (see below)
	expectRun(t, `out = type_name(freeze(bytes("abcd"))[1:3])`, nil, "bytes")
	// a stepped slice is a fresh independent buffer too, so it is mutable
	expectRun(t, `out = type_name(freeze(bytes("abcd"))[::-1])`, nil, "bytes")
	// slice_view() is the explicit opt-in for sharing, so it propagates immutability
	expectRun(t, `out = type_name(freeze(bytes("abcd")).slice_view(1, 3))`, nil, "immutable-bytes")
	// slice of mutable stays mutable
	expectRun(t, `out = type_name(bytes("abcd")[1:3])`, nil, "bytes")

	// copy of immutable yields mutable
	expectRun(t, `b := freeze(bytes("abc")); c := copy(b); c[0] = 'X'; out = c`, nil, []byte("Xbc"))

	// concat on immutable returns fresh mutable (does not mutate source)
	expectRun(t, `b := freeze(bytes("ab")); b2 := b.concat('c'); b2[0] = 'X'; out = b2`, nil, []byte("Xbc"))
	expectRun(t, `b := freeze(bytes("ab")); b2 := b.concat('c'); out = type_name(b2)`, nil, "bytes")

	// invalid assignment values
	expectError(t, `b := bytes("abc"); b[0] = "xy"`, nil,
		"invalid_index_type: (index assign value) expected byte, got string")
	expectError(t, `b := bytes("abc"); b[0] = 256`, nil,
		"invalid_index_type: (index assign value) expected byte, got int")
	expectError(t, `b := bytes("abc"); b[10] = 'X'`, nil,
		"index_out_of_bounds: (index assign) 10 out of range [0, 3]")
}

func TestArrayIterator(t *testing.T) {
	expectRun(t, `
x := [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]
y := x[2:5]
sum1 := 0
for v in x {
	sum1 += v
}
sum2 := 0
for v in y {
	sum2 += v
}
out = [sum1, sum2]
`, nil, ARR{55, 12})

	expectRun(t, `
x := [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]
y := x[2:5]
isum1 := 0
sum1 := 0
for i, v in x {
	isum1 += i
	sum1 += v
}
isum2 := 0
sum2 := 0
for i, v in y {
	isum2 += i
	sum2 += v
}
out = [isum1, sum1, isum2, sum2]
`, nil, ARR{45, 55, 3, 12})
}

func TestStringIterator(t *testing.T) {
	expectRun(t, `
x := "abcdefg"
y := x[2:5]
res1 := ""
for v in x {
	res1 += v
}
res2 := ""
for v in y {
	res2 += v
}
out = [res1, res2]
`, nil, ARR{"abcdefg", "cde"})

	expectRun(t, `
x := "abcdefg"
y := x[2:5]
isum1 := 0
res1 := ""
for i, v in x {
	isum1 += i
	res1 += v
}
isum2 := 0
res2 := ""
for i, v in y {
	isum2 += i
	res2 += v
}
out = [isum1, res1, isum2, res2]
`, nil, ARR{21, "abcdefg", 3, "cde"})
}

func TestBytesIterator(t *testing.T) {
	expectRun(t, `
x := bytes("abcdefg")
y := x[2:5]
res1 := ""
for v in x {
	res1 += v.rune()
}
res2 := ""
for v in y {
	res2 += v.rune()
}
out = [res1, res2]
`, nil, ARR{"abcdefg", "cde"})

	expectRun(t, `
x := bytes("abcdefg")
y := x[2:5]
isum1 := 0
res1 := ""
for i, v in x {
	isum1 += i
	res1 += v.rune()
}
isum2 := 0
res2 := ""
for i, v in y {
	isum2 += i
	res2 += v.rune()
}
out = [isum1, res1, isum2, res2]
`, nil, ARR{21, "abcdefg", 3, "cde"})
}

func TestRecordIterator(t *testing.T) {
	// the single-variable form yields KEYS — a map's element is its key; the
	// values are `for _, v in m` or the two-variable form
	expectRun(t, `
m := {a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8, i: 9, j: 10}
sum1 := 0
for k in m {
	sum1 += k[0] - 'a'
}
out = sum1
`, nil, 45)

	expectRun(t, `
m := {a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8, i: 9, j: 10}
sum1 := 0
for _, v in m {
	sum1 += v
}
out = sum1
`, nil, 55)

	expectRun(t, `
m := {a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8, i: 9, j: 10}
sum1 := 0
sum2 := 0
for k, v in m {
	sum1 += k[0] - 'a'
	sum2 += v
}
out = [sum1, sum2]
`, nil, ARR{45, 55})
}

func TestDictIterator(t *testing.T) {
	// the single-variable form yields KEYS — a map's element is its key
	expectRun(t, `
m := dict({a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8, i: 9, j: 10})
sum1 := 0
for k in m {
	sum1 += k[0] - 'a'
}
out = sum1
`, nil, 45)

	expectRun(t, `
m := dict({a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8, i: 9, j: 10})
sum1 := 0
for _, v in m {
	sum1 += v
}
out = sum1
`, nil, 55)

	expectRun(t, `
m := dict({a: 1, b: 2, c: 3, d: 4, e: 5, f: 6, g: 7, h: 8, i: 9, j: 10})
sum1 := 0
sum2 := 0
for k, v in m {
	sum1 += k[0] - 'a'
	sum2 += v
}
out = [sum1, sum2]
`, nil, ARR{45, 55})
}

// TestMapKeyOrder pins that key order on a map is LEXICAL everywhere, on `record` as much as on `dict`. It
// used to be lexical for members, rendering and encoding but raw Go map order for `for k in d` and
// `for_each` — so a script that printed, folded or accumulated over a map gave a different answer every run.
// Every enumeration path is now the same single order, which is what makes a map-driven program
// reproducible. The dict and record cases are asserted side by side because both share one iterator.
func TestMapKeyOrder(t *testing.T) {
	// keys chosen so insertion order, lexical order and Go's own bucket order all disagree
	const dictSrc = `d := dict({zebra: 1, apple: 2, mango: 3, banana: 4, cherry: 5, kiwi: 6, plum: 7, fig: 8}); `
	const recSrc = `d := {zebra: 1, apple: 2, mango: 3, banana: 4, cherry: 5, kiwi: 6, plum: 7, fig: 8}; `
	const want = "apple,banana,cherry,fig,kiwi,mango,plum,zebra"
	const wantVals = "2,4,5,8,6,3,7,1" // the same order, read off the value axis

	for _, src := range []string{dictSrc, recSrc} {
		// iteration — the single- and two-variable forms, and the value axis
		expectRun(t, src+`o := []; for k in d { o.push_in_place(k) }; out = o.join(",")`, nil, want)
		expectRun(t, src+`o := []; for k, v in d { o.push_in_place(k) }; out = o.join(",")`, nil, want)
		expectRun(t, src+`o := []; for _, v in d { o.push_in_place(v) }; out = o.join(",")`, nil, wantVals)
		// the entries conversion agrees with iteration
		expectRun(t, src+`out = array(d).map(func(e) { return e[0] }).join(",")`, nil, want)
		// ...and so does the render, on both types
		expectRun(t, src+`out = format(d).contains("apple") && format(d).index("apple") < format(d).index("zebra")`, nil, true)
	}

	// dict-only members (record has no member surface): every one of them sorts
	expectRun(t, dictSrc+`out = d.keys().join(",")`, nil, want)
	expectRun(t, dictSrc+`out = d.values().join(",")`, nil, wantVals)
	expectRun(t, dictSrc+`out = d.array().map(func(e) { return e[0] }).join(",")`, nil, want)
	expectRun(t, dictSrc+`o := []; d.for_each(func(k) { o.push_in_place(k) }); out = o.join(",")`, nil, want)
	expectRun(t, dictSrc+`o := []; d.for_each(func(k, v) { o.push_in_place(k) }); out = o.join(",")`, nil, want)
	expectRun(t, dictSrc+`out = d.reduce("", func(a, k) { return a == "" ? k : a + "," + k })`, nil, want)
	expectRun(t, dictSrc+`out = d.reduce("", func(a, k, v) { return a == "" ? k : a + "," + k })`, nil, want)
	expectRun(t, dictSrc+`out = d.map(func(k, v) { return v }).keys().join(",")`, nil, want)
	expectRun(t, dictSrc+`out = d.keep_if(func(k) { return true }).keys().join(",")`, nil, want)
	// the locator answers the FIRST key in that order, and the predicate visits in it
	expectRun(t, dictSrc+`out = d.index_if(func(k) { return true })`, nil, "apple")
	expectRun(t, dictSrc+`o := []; d.count_if(func(k) { o.push_in_place(k); return false }); out = o.join(",")`, nil, want)
	expectRun(t, dictSrc+`o := []; d.all(func(k) { o.push_in_place(k); return true }); out = o.join(",")`, nil, want)

	// the order is the SAME one across every path, not merely stable per path
	expectRun(t, dictSrc+`
o := []
for k in d { o.push_in_place(k) }
e := []
d.for_each(func(k) { e.push_in_place(k) })
out = [o == d.keys(), e == d.keys(), array(d).map(func(x) { return x[0] }) == d.keys()]`,
		nil, ARR{true, true, true})

	// non-identifier and non-ASCII keys sort by the same rule (byte-wise lexical, as strings compare)
	expectRun(t, `d := dict({"b": 1, "A": 2, "_z": 3, "10": 4, "2": 5}); out = d.keys().join(",")`,
		nil, "10,2,A,_z,b")

	// a components map with several unknown keys always names the same one — the error text is observable
	expectError(t, `time({zzz: 1, aaa: 2, mmm: 3})`, nil, `unknown component "aaa"`)
	expectError(t, `range({zzz: 1, aaa: 2, mmm: 3})`, nil, `unknown component "aaa"`)

	// the empty and single-key cases are not special
	expectRun(t, `o := []; for k in dict() { o.push_in_place(k) }; out = o`, nil, ARR{})
	expectRun(t, `o := []; for k in dict({a: 1}) { o.push_in_place(k) }; out = o`, nil, ARR{"a"})
}

func TestIsTrue(t *testing.T) {
	// is_true is the boolean-context test — the same answer as !!x and `if x` —
	// in both spellings: the free builtin and the universal member. It is NOT
	// equality with `true`: is_true([1]) is true while [1] == true is false.
	expectRun(t, `out = is_true(0)`, nil, false)
	expectRun(t, `out = is_true(1)`, nil, true)
	expectRun(t, `out = is_true(0.0)`, nil, false)
	expectRun(t, `out = is_true("")`, nil, false)
	expectRun(t, `out = is_true("x")`, nil, true)
	expectRun(t, `out = is_true([])`, nil, false)
	expectRun(t, `out = is_true([1])`, nil, true)
	expectRun(t, `out = is_true([1]) != ([1] == true)`, nil, true)
	expectRun(t, `out = is_true(dict({}))`, nil, false)
	expectRun(t, `out = is_true(undefined)`, nil, false)
	expectRun(t, `out = is_true(error("boom"))`, nil, true) // every error is truthy
	expectRun(t, `out = is_true(func(){})`, nil, true)      // callables have no zero value

	expectRun(t, `out = (0).is_true()`, nil, false)
	expectRun(t, `out = (1).is_true()`, nil, true)
	expectRun(t, `out = "".is_true()`, nil, false)
	expectRun(t, `out = [1].is_true()`, nil, true)
	expectRun(t, `out = dict({}).is_true()`, nil, false)
	expectRun(t, `out = undefined.is_true()`, nil, false)
	expectRun(t, `out = time().is_true()`, nil, false) // the zero instant
	expectRun(t, `f := func(){}; out = f.is_true()`, nil, true)

	// the callable form is the point: truthiness as a first-class function
	expectRun(t, `out = [0, 1, "", "x", []].keep_if(is_true)`, nil, ARR{1, "x"})

	// error states raise instead of answering
	expectError(t, `out = is_true(float("nan"))`, nil, "invalid_value")
	expectError(t, `out = float("nan").is_true()`, nil, "invalid_value")
}

func TestRange(t *testing.T) {
	// range() is the type's zero form — the empty range
	expectRun(t, `out = range().len()`, nil, 0)
	expectRun(t, `out = range().is_empty()`, nil, true)
	expectRun(t, `out = is_true(range())`, nil, false)
	expectRun(t, `out = range(97, 103, 1).bytes().string()`, nil, "abcdef")
	expectRun(t, `out = range(103, 97, 1).bytes().string()`, nil, "gfedcb")
	expectRun(t, `out = range(97, 103, 1).string()`, nil, "abcdef")
	expectRun(t, `out = range(103, 97, 1).string()`, nil, "gfedcb")
	expectRun(t, `out = range(97, 100).runes().string()`, nil, "abc")
	// string()/runes() are all-or-nothing over code points; each names itself and honours its trailing default
	expectError(t, `out = range(-2, 0).string()`, nil, "cannot convert range to string")
	expectError(t, `out = range(-2, 0).runes()`, nil, "cannot convert range to runes")
	expectError(t, `out = range(0xD800, 0xD802).runes()`, nil, "cannot convert range to runes")
	// the domain is the rune domain, shared with array: an octet escape (U+DC80–U+DCFF) is an element, the rest of the
	// surrogate block is not
	expectRun(t, `out = range(0xDCFE, 0xDD00).string().bytes()`, nil, []byte{0xFE, 0xFF})
	expectRun(t, `out = range(0xDCFE, 0xDD00).runes()`, nil, []rune{0xDCFE, 0xDCFF})
	expectRun(t, `out = range(0xDCC3, 0xDCA8, 0x1A).string()`, nil, "é") // escapes join as octets: C3 A9
	expectError(t, `out = range(0xDC7F, 0xDC81).string()`, nil, "cannot convert range to string")
	expectError(t, `out = range(0xDCFF, 0xDD01).runes()`, nil, "cannot convert range to runes")
	for _, src := range []string{`range(0xDCFE, 0xDD00)`, `range(0xDC7F, 0xDC81)`, `range(0xDCFF, 0xDD01)`, `range(0xD7FE, 0xD800)`} {
		expectRun(t, `try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e.kind() } }(); result = f() }
			f := func(x, m) { return try(func() { return m == "string" ? x.string().bytes() : x.runes() }) }
			r := `+src+`; out = [f(r, "string") == f(r.array(), "string"), f(r, "runes") == f(r.array(), "runes")]`, nil, ARR{true, true})
	}
	expectRun(t, `out = range(-2, 0).string("none")`, nil, "none")
	expectRun(t, `out = range(-2, 0).runes(undefined)`, nil, nil)
	expectRun(t, `out = range(-2, 0).runes(u"none").string()`, nil, "none")
	expectError(t, `out = range(1, 3, 1).record()`, nil, "invalid_method") // elements are never entries
	expectError(t, `out = range(1, 3, 1).dict()`, nil, "invalid_method")
	// the components map is the way back instead
	expectRun(t, `out = range(2, 10, 3).components()["step"]`, nil, 3)
	expectRun(t, `
out = 0
ignored := range(1, 5, 1).for_each(func(v) {
	out += v
	return v < 3 // ignored — full pass
})
`, nil, 10)
	expectRun(t, `
out = 0
ignored := range(10, 13, 1).for_each(func(i, v) {
	out += i + v
	return true
})
`, nil, 36)

	expectRun(t, `out = range(10, 20, 1).index_if(v => v == 15)`, nil, 5)
	expectRun(t, `out = range(10, 20, 1).index_if(v => v == 99)`, nil, core.Undefined)
	expectRun(t, `out = range(10, 20, 1).index_if((i, v) => i == 3)`, nil, 3)
	expectRun(t, `out = range(20, 10, 1).index_if(v => v == 15)`, nil, 5)
	expectRun(t, `out = range(0, 0, 1).index_if(v => true)`, nil, core.Undefined)
	expectError(t, `range(0, 5, 1).index()`, nil, "wrong_num_arguments")
	expectRun(t, `out = range(0, 5, 1).index_if(is_true)`, nil, 1) // first non-zero, spelled
	expectRun(t, `out = range(0, 5, 1).index(3)`, nil, 3)          // element reading
	expectRun(t, `out = range(0, 5, 1).index_last(3)`, nil, 3)
	// the piece reading (a range argument) is deferred until the vectorized int sequence type exists; an array
	// is never a piece — one argument is one int
	expectError(t, `range(0, 5, 1).index(1..3)`, nil, "not_implemented")
	expectError(t, `range(0, 5, 1).index([1, 2])`, nil, "invalid_argument_type: (index) argument expects type int (the element type), got array — a member never unpacks an array: pass one value")
	expectError(t, `out = range(0, 5, 1).index_if(func() { return true })`, nil, "invalid_argument_type: (index_if) argument first expects type f/1 or f/2")

	expectRun(t, `r := range(0, 10, 1); out = r.len()`, nil, 10)
	expectRun(t, `r := range(0, 10, 2); out = r.len()`, nil, 5)
	expectRun(t, `r := range(0, 10, 3); out = r.len()`, nil, 4)
	expectRun(t, `r := range(0, 10, 4); out = r.len()`, nil, 3)
	expectRun(t, `r := range(0, 10, 5); out = r.len()`, nil, 2)
	expectRun(t, `r := range(0, 10, 6); out = r.len()`, nil, 2)
	expectRun(t, `r := range(0, 10, 7); out = r.len()`, nil, 2)
	expectRun(t, `r := range(0, 10, 8); out = r.len()`, nil, 2)
	expectRun(t, `r := range(0, 10, 9); out = r.len()`, nil, 2)
	expectRun(t, `r := range(0, 10, 10); out = r.len()`, nil, 1)
	expectRun(t, `r := range(0, 10, 11); out = r.len()`, nil, 1)
	expectRun(t, `r := range(0, 10, 100); out = r.len()`, nil, 1)

	expectRun(t, `r := range(0, 100, 1); out = len(r)`, nil, 100)
	expectRun(t, `r := range(0, 100, 2); out = len(r)`, nil, 50)
	expectRun(t, `r := range(0, 100, 3); out = len(r)`, nil, 34)
	expectRun(t, `r := range(0, 100, 5); out = len(r)`, nil, 20)
	expectRun(t, `r := range(0, 100, 10); out = len(r)`, nil, 10)

	expectRun(t, `r := range(0, 100, 1); out = r.len()`, nil, 100)
	expectRun(t, `r := range(0, 100, 2); out = r.len()`, nil, 50)
	expectRun(t, `r := range(0, 100, 3); out = r.len()`, nil, 34)
	expectRun(t, `r := range(0, 100, 5); out = r.len()`, nil, 20)
	expectRun(t, `r := range(0, 100, 10); out = r.len()`, nil, 10)

	expectRun(t, `r := range(100, 0, 1); out = len(r)`, nil, 100)
	expectRun(t, `r := range(100, 0, 2); out = len(r)`, nil, 50)
	expectRun(t, `r := range(100, 0, 3); out = len(r)`, nil, 34)
	expectRun(t, `r := range(100, 0, 5); out = len(r)`, nil, 20)
	expectRun(t, `r := range(100, 0, 10); out = len(r)`, nil, 10)

	expectRun(t, `r := range(100, 0, 1); out = r.len()`, nil, 100)
	expectRun(t, `r := range(100, 0, 2); out = r.len()`, nil, 50)
	expectRun(t, `r := range(100, 0, 3); out = r.len()`, nil, 34)
	expectRun(t, `r := range(100, 0, 5); out = r.len()`, nil, 20)
	expectRun(t, `r := range(100, 0, 10); out = r.len()`, nil, 10)

	expectRun(t, `r := range(0, 5, 1); out = r.array()`, nil, ARR{0, 1, 2, 3, 4})
	expectRun(t, `r := range(5, 0, 1); out = r.array()`, nil, ARR{5, 4, 3, 2, 1})
	expectRun(t, `r := range(-5, 5, 1); out = r.array()`, nil, ARR{-5, -4, -3, -2, -1, 0, 1, 2, 3, 4})

	expectRun(t, `r := range(0, 10, 1); out = r.array()`, nil, ARR{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	expectRun(t, `r := range(0, 10, 2); out = r.array()`, nil, ARR{0, 2, 4, 6, 8})
	expectRun(t, `r := range(0, 10, 3); out = r.array()`, nil, ARR{0, 3, 6, 9})
	expectRun(t, `r := range(0, 10, 4); out = r.array()`, nil, ARR{0, 4, 8})
	expectRun(t, `r := range(0, 10, 5); out = r.array()`, nil, ARR{0, 5})

	expectRun(t, `r := range(10, 0, 1); out = r.array()`, nil, ARR{10, 9, 8, 7, 6, 5, 4, 3, 2, 1})
	expectRun(t, `r := range(10, 0, 2); out = r.array()`, nil, ARR{10, 8, 6, 4, 2})
	expectRun(t, `r := range(10, 0, 3); out = r.array()`, nil, ARR{10, 7, 4, 1})
	expectRun(t, `r := range(10, 0, 4); out = r.array()`, nil, ARR{10, 6, 2})
	expectRun(t, `r := range(10, 0, 5); out = r.array()`, nil, ARR{10, 5})

	expectRun(t, `r := range(0, 100, 1); out = r[0]`, nil, 0)
	expectRun(t, `r := range(0, 100, 1); out = r[1]`, nil, 1)
	expectRun(t, `r := range(0, 100, 1); out = r[2]`, nil, 2)
	expectRun(t, `r := range(0, 100, 1); out = r[3]`, nil, 3)
	expectRun(t, `r := range(0, 100, 1); out = r[10]`, nil, 10)

	expectRun(t, `r := range(0, 100, 2); out = r[0]`, nil, 0)
	expectRun(t, `r := range(0, 100, 2); out = r[1]`, nil, 2)
	expectRun(t, `r := range(0, 100, 2); out = r[2]`, nil, 4)
	expectRun(t, `r := range(0, 100, 2); out = r[3]`, nil, 6)
	expectRun(t, `r := range(0, 100, 2); out = r[10]`, nil, 20)

	expectRun(t, `r := range(0, 100, 3); out = r[0]`, nil, 0)
	expectRun(t, `r := range(0, 100, 3); out = r[1]`, nil, 3)
	expectRun(t, `r := range(0, 100, 3); out = r[2]`, nil, 6)
	expectRun(t, `r := range(0, 100, 3); out = r[3]`, nil, 9)
	expectRun(t, `r := range(0, 100, 3); out = r[10]`, nil, 30)
	expectRun(t, `r := range(0, 100, 3); out = r[-1]`, nil, 99)
	expectRun(t, `r := range(10, 0, 2); out = r[-1]`, nil, 2)
	expectError(t, `r := range(0, 100, 3); out = r[-35]`, nil, "index_out_of_bounds")
	expectError(t, `r := range(0, 100, 3); out = r[34]`, nil, "index_out_of_bounds")

	expectRun(t, `r := range(0, 10, 1); out = r.contains(0)`, nil, true)
	expectRun(t, `r := range(0, 10, 1); out = r.contains(5)`, nil, true)
	expectRun(t, `r := range(0, 10, 1); out = r.contains(10)`, nil, false)
	expectRun(t, `r := range(0, 10, 2); out = r.contains(0)`, nil, true)
	expectRun(t, `r := range(0, 10, 2); out = r.contains(1)`, nil, false)
	expectRun(t, `r := range(0, 10, 2); out = r.contains(2)`, nil, true)

	expectRun(t, `r := range(10, 0, 1); out = r.contains(0)`, nil, false)
	expectRun(t, `r := range(10, 0, 1); out = r.contains(5)`, nil, true)
	expectRun(t, `r := range(10, 0, 1); out = r.contains(10)`, nil, true)
	expectRun(t, `r := range(10, 0, 2); out = r.contains(10)`, nil, true)
	expectRun(t, `r := range(10, 0, 2); out = r.contains(9)`, nil, false)
	expectRun(t, `r := range(10, 0, 2); out = r.contains(8)`, nil, true)
	expectRun(t, `out = 11 not in range(0, 10, 1)`, nil, true)

	expectRun(t, `
out = 0
for e in range(1, 10, 1) {
	out += e
}
`, nil, 45)

	expectRun(t, `
out = 0
for i, e in range(1, 10, 1) {
	out += i
}
`, nil, 36)

	expectRun(t, `
out = 0
for e in range(1, 10, 2) {
	out += e
}
`, nil, 25)

	expectRun(t, `
out = 0
for i, e in range(1, 10, 2) {
	out += i
}
`, nil, 10)

	expectRun(t, `
r := range(-10, 10, 1)
a := r.array()
s1 := 0
s2 := 0
for i, e in r {
	s1 += (r[i] == e).int()
	s2 += (a[i] == e).int()
}
out = [s1, s2]
`, nil, ARR{20, 20})

	expectRun(t, `
r := range(10, -10, 1)
a := r.array()
s1 := 0
s2 := 0
for i, e in r {
	s1 += (r[i] == e).int()
	s2 += (a[i] == e).int()
}
out = [s1, s2]
`, nil, ARR{20, 20})
}

// TestRangeSyntax covers "low..high" / "low..high:step" as sugar for range(low, high[, step]) — see TestRange for
// the underlying builtin's semantics, which this syntax inherits unchanged (exclusive stop, direction auto-detected,
// step defaults to 1 via the builtin itself).
func TestRangeSyntax(t *testing.T) {
	// bare range literal, as a value and in a for-in header
	expectRun(t, `out = (1..5).array()`, nil, ARR{1, 2, 3, 4})
	expectRun(t, `out = (5..1).array()`, nil, ARR{5, 4, 3, 2})
	expectRun(t, `out = (1..5:2).array()`, nil, ARR{1, 3})
	expectRun(t, `out = (1..1).array()`, nil, ARR{})

	expectRun(t, `
out = 0
for x in 1..5 { out += x }
`, nil, 10)
	expectRun(t, `
out = 0
for x in 5..1 { out += x }
`, nil, 14)
	expectRun(t, `
out = 0
for x in 1..5:2 { out += x }
`, nil, 4)

	// equivalent to calling the builtin directly
	expectRun(t, `out = (1..5) == range(1, 5)`, nil, true)
	expectRun(t, `out = (1..5:2) == range(1, 5, 2)`, nil, true)

	// expression operands, not just literals
	expectRun(t, `n := 3; out = (1..n+2).array()`, nil, ARR{1, 2, 3, 4})
	expectRun(t, `a := 1; b := 5; s := 2; out = (a..b:s).array()`, nil, ARR{1, 3})
	expectRun(t, `f := func(x) { return x }; out = (f(1)..f(4)).array()`, nil, ARR{1, 2, 3})

	// precedence: comparison/equality wrap the whole range rather than being swallowed into the high bound. '<'
	// isn't defined for a range value, so "(1..n) < 5" is a runtime type error — which itself proves the range was
	// built as a whole (1..10) first rather than swallowing "n < 5" into the high bound.
	expectError(t, `n := 10; out = (1..n < 5)`, nil, "invalid_binary_operator: range < int")
	expectRun(t, `out = 1..2+3 == range(1, 5)`, nil, true) // additive binds tighter than range: 1..(2+3)

	// "1..5" is a language construct, not a reference to the identifier "range" — like a b"..." bytes literal never
	// referencing "byte", it is immune to a local `range := ...` reassignment and always calls the true builtin.
	// range(...) written explicitly, by contrast, is a normal (shadowable) call and honors the reassignment.
	expectRun(t, `range := func(a, b) { return a + b }; out = (1..5).array()`, nil, ARR{1, 2, 3, 4})
	expectRun(t, `range := func(a, b) { return a + b }; out = range(1, 5)`, nil, 6)
	expectRun(t, `range := func(a, b) { return a + b }; out = (1..5) != range(1, 5)`, nil, true)

	// inside brackets lo..hi is the range — a list of keys, answering an array of the elements; the slice is
	// spelled with ':' only
	arr := `arr := [10, 20, 30, 40, 50]; `
	expectRun(t, arr+`out = arr[1..3]`, nil, ARR{20, 30})
	expectRun(t, arr+`out = arr[1:3]`, nil, ARR{20, 30})
	expectRun(t, arr+`out = arr[3..1]`, nil, ARR{40, 30})
	expectRun(t, arr+`out = arr[1:4:2]`, nil, ARR{20, 40})
	expectRun(t, arr+`out = arr[(1..4:2)]`, nil, ARR{20, 40})
	expectRun(t, `out = "hello"[0..2]`, nil, ARR{'h', 'e'})
	expectRun(t, `out = "hello"[0:2]`, nil, "he")
	for _, src := range []string{`arr[1..4:2]`, `arr[..3]`, `arr[1..]`, `arr[?1..?3]`} {
		_, err := kavun.NewScript([]byte(arr + src)).Compile()
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), "Parse Error: inside brackets 'lo..hi' is a range — a list of keys (x[0..2] is x[0, 1]); a slice is spelled with ':'"), "%s: %s", src, err.Error())
	}

	// a bare range literal has no receiver to default a missing bound against, unlike a bracketed slice — this is a
	// parse error, covered in parser.TestParseRange.
}

func TestAssignment(t *testing.T) {
	expectRun(t, `a := 1; a = 2; out = a`, nil, 2)
	expectRun(t, `a := 1; a = 2; out = a`, nil, 2)
	expectRun(t, `a := 1; a = a + 4; out = a`, nil, 5)
	expectRun(t, `a := 1; f1 := func() { a = 2; return a }; out = f1()`, nil, 2)
	expectRun(t, `a := 1; f1 := func() { a := 3; a = 2; return a }; out = f1()`, nil, 2)

	expectRun(t, `a := 1; out = a`, nil, 1)
	expectRun(t, `a := 1; a = 2; out = a`, nil, 2)
	expectRun(t, `a := 1; func() { a = 2 }(); out = a`, nil, 2)
	expectRun(t, `a := 1; func() { a := 2 }(); out = a`, nil, 1) // "a := 2" defines a new local variable 'a'
	expectRun(t, `a := 1; func() { b := 2; out = b }()`, nil, 2)

	expectRun(t, `
out = func() {
	a := 2
	func() {
		a = 3 // captured from outer scope
	}()
	return a
}()
`, nil, 3)

	expectRun(t, `
func() {
	a := 5
	out = func() {
		a := 4
		return a
	}()
}()`, nil, 4)

	expectError(t, `a := 1; a := 2`, nil, "redeclared")              // redeclared in the same scope
	expectError(t, `func() { a := 1; a := 2 }()`, nil, "redeclared") // redeclared in the same scope

	expectRun(t, `a := 1; a += 2; out = a`, nil, 3)
	expectRun(t, `a := 1; a += 4 - 2;; out = a`, nil, 3)
	expectRun(t, `a := 3; a -= 1;; out = a`, nil, 2)
	expectRun(t, `a := 3; a -= 5 - 4;; out = a`, nil, 2)
	expectRun(t, `a := 2; a *= 4;; out = a`, nil, 8)
	expectRun(t, `a := 2; a *= 1 + 3;; out = a`, nil, 8)
	expectRun(t, `a := 10; a /= 2;; out = a`, nil, 5)
	expectRun(t, `a := 10; a /= 5 - 3;; out = a`, nil, 5)

	// compound assignment operator does not define new variable
	expectError(t, `a += 4`, nil, "unresolved reference")
	expectError(t, `a -= 4`, nil, "unresolved reference")
	expectError(t, `a *= 4`, nil, "unresolved reference")
	expectError(t, `a /= 4`, nil, "unresolved reference")

	expectRun(t, `
f1 := func() {
	f2 := func() {
		a := 1
		a += 2    // it's a statement, not an expression
		return a
	};

	return f2();
};

out = f1();`, nil, 3)

	expectRun(t, `f1 := func() { f2 := func() { a := 1; a += 4 - 2; return a }; return f2(); }; out = f1()`, nil, 3)
	expectRun(t, `f1 := func() { f2 := func() { a := 3; a -= 1; return a }; return f2(); }; out = f1()`, nil, 2)
	expectRun(t, `f1 := func() { f2 := func() { a := 3; a -= 5 - 4; return a }; return f2(); }; out = f1()`, nil, 2)
	expectRun(t, `f1 := func() { f2 := func() { a := 2; a *= 4; return a }; return f2(); }; out = f1()`, nil, 8)
	expectRun(t, `f1 := func() { f2 := func() { a := 2; a *= 1 + 3; return a }; return f2(); }; out = f1()`, nil, 8)
	expectRun(t, `f1 := func() { f2 := func() { a := 10; a /= 2; return a }; return f2(); }; out = f1()`, nil, 5)
	expectRun(t, `f1 := func() { f2 := func() { a := 10; a /= 5 - 3; return a }; return f2(); }; out = f1()`, nil, 5)

	expectRun(t, `a := 1; f1 := func() { f2 := func() { a += 2; return a }; return f2(); }; out = f1()`, nil, 3)

	expectRun(t, `
	f1 := func(a) {
		return func(b) {
			c := a
			c += b * 2
			return c
		}
	}

	out = f1(3)(4)
	`, nil, 11)

	expectRun(t, `
	out = func() {
		a := 1
		func() {
			a = 2
			func() {
				a = 3
				func() {
					a := 4 // declared new
				}()
			}()
		}()
		return a
	}()
	`, nil, 3)

	// write on free variables
	expectRun(t, `
	f1 := func() {
		a := 5

		return func() {
			a += 3
			return a
		}()
	}
	out = f1()
	`, nil, 8)

	expectRun(t, `
    out = func() {
        f1 := func() {
            a := 5
            add1 := func() { a += 1 }
            add2 := func() { a += 2 }
            a += 3
            return func() { a += 4; add1(); add2(); a += 5; return a }
        }
        return f1()
    }()()
    `, nil, 20)

	expectRun(t, `
		it := func(seq, fn) {
			fn(seq[0])
			fn(seq[1])
			fn(seq[2])
		}

		foo := func(a) {
			b := 0
			it([1, 2, 3], func(x) {
				b = x + a
			})
			return b
		}

		out = foo(2)
		`, nil, 5)

	expectRun(t, `
		it := func(seq, fn) {
			fn(seq[0])
			fn(seq[1])
			fn(seq[2])
		}

		foo := func(a) {
			b := 0
			it([1, 2, 3], func(x) {
				b += x + a
			})
			return b
		}

		out = foo(2)
		`, nil, 12)

	expectRun(t, `
out = func() {
	a := 1
	func() {
		a = 2
	}()
	return a
}()
`, nil, 2)

	expectRun(t, `
f := func() {
	a := 1
	return {
		b: func() { a += 3 },
		c: func() { a += 2 },
		d: func() { return a }
	}
}
m := f()
m.b()
m.c()
out = m.d()
`, nil, 6)

	expectRun(t, `
each := func(s, x) { for i:=0; i<len(s); i++ { x(s[i]) } }

out = func() {
	a := 100
	each([1, 2, 3], func(x) {
		a += x
	})
	a += 10
	return func(b) {
		return a + b
	}
}()(20)
`, nil, 136)

	// assigning different type value
	expectRun(t, `a := 1; a = "foo"; out = a`, nil, "foo")              // global
	expectRun(t, `func() { a := 1; a = "foo"; out = a }()`, nil, "foo") // local

	expectRun(t, `
out = func() {
	a := 5
	return func() {
		a = "foo"
		return a
	}()
}()`, nil, "foo") // free

	// variables declared in if/for blocks
	expectRun(t, `for a:=0; a<5; a++ {}; a := "foo"; out = a`, nil, "foo")
	expectRun(t, `func() { for a:=0; a<5; a++ {}; a := "foo"; out = a }()`, nil, "foo")

	// selectors
	expectRun(t, `a:=[1,2,3]; a[1] = 5; out = a[1]`, nil, 5)
	expectRun(t, `a:=[1,2,3]; a[1] += 5; out = a[1]`, nil, 7)
	expectRun(t, `a:={b:1,c:2}; a.b = 5; out = a.b`, nil, 5)
	expectRun(t, `a:={b:1,c:2}; a.b += 5; out = a.b`, nil, 6)
	expectRun(t, `a:={b:1,c:2}; a.b += a.c; out = a.b`, nil, 3)
	expectRun(t, `a:={b:1,c:2}; a.b += a.c; out = a.c`, nil, 2)

	expectRun(t, `
a := {
	b: [1, 2, 3],
	c: {
		d: 8,
		e: "foo",
		f: [9, 8]
	}
}
a.c.f[1] += 2
out = a["c"]["f"][1]
`, nil, 10)

	expectRun(t, `
a := {
	b: [1, 2, 3],
	c: {
		d: 8,
		e: "foo",
		f: [9, 8]
	}
}
a.c.h = "bar"
out = a.c.h
`, nil, "bar")

	expectError(t, `
a := {
	b: [1, 2, 3],
	c: {
		d: 8,
		e: "foo",
		f: [9, 8]
	}
}
a.x.e = "bar"`, nil, `key_not_found: (field access) "x" not found in record`) // the walk reads a.x, strictly
}

func TestUnpack(t *testing.T) {
	// by position: the count is exact; := and =
	expectRun(t, `a, b, c := [10, 20, 30]; out = [a, b, c]`, nil, ARR{10, 20, 30})
	expectRun(t, `a := 0; b := 0; c := 0; a, b, c = [10, 20, 30]; out = [a, b, c]`, nil, ARR{10, 20, 30})
	expectError(t, `a, b := array([1, 2, 3])`, nil, "Runtime Error: unpack_count: (unpack) expected 2 positions, got array of length 3")
	expectError(t, `a, b, c := array([1, 2])`, nil, "unpack_count: (unpack) expected 3 positions, got array of length 2")
	expectError(t, `a, b := array([])`, nil, "unpack_count: (unpack) expected 2 positions, got array of length 0")
	expectRun(t, `out = func() r { defer func() { r = recover().kind() }(); a, b := array([1, 2, 3]) }()`, nil, "unpack_count")

	// '_' is exactly one position: taken and checked, never bound
	expectRun(t, `a, _, c := [1, 2, 3]; out = [a, c]`, nil, ARR{1, 3})
	expectRun(t, `a, _, _, c := [1, 2, 3, 4]; out = [a, c]`, nil, ARR{1, 4})
	expectError(t, `a, _, c := array([1, 2])`, nil, "unpack_count: (unpack) expected 3 positions, got array of length 2")
	expectError(t, `a, _ := array([1, 2, 3])`, nil, "unpack_count") // a trailing '_' takes one position, not the rest

	// ?name: a soft position, undefined when the value ends before it; it never excuses extra elements, and a
	// strict target after a missing position still raises
	expectRun(t, `a, ?b := [1]; out = [a, b]`, nil, ARR{1, core.Undefined})
	expectRun(t, `a, ?b := [1, 2]; out = [a, b]`, nil, ARR{1, 2})
	expectRun(t, `?a, ?b := []; out = [a, b]`, nil, ARR{core.Undefined, core.Undefined})
	expectRun(t, `a, ?b, ?c := [1, 2]; out = [a, b, c]`, nil, ARR{1, 2, core.Undefined})
	expectRun(t, `a, ?_, ?c := [1]; out = [a, c]`, nil, ARR{1, core.Undefined})
	expectError(t, `a, ?b := array([1, 2, 3])`, nil, "unpack_count: (unpack) expected 1 to 2 positions, got array of length 3")
	expectError(t, `a, ?b, c := array([1])`, nil, "unpack_count: (unpack) expected 3 positions, got array of length 1")
	expectError(t, `a, ?b, c := array([1, 2])`, nil, "unpack_count")
	expectRun(t, `a, ?b, c := [1, 2, 3]; out = [a, b, c]`, nil, ARR{1, 2, 3})

	// ...name: all that is left, possibly empty, in the value's type; ..._ discards it
	expectRun(t, `a, ...rest := [1, 2, 3]; out = [a, rest]`, nil, ARR{1, ARR{2, 3}})
	expectRun(t, `a, ...rest := [1]; out = [a, rest]`, nil, ARR{1, ARR{}})
	expectRun(t, `...rest := [1, 2]; out = rest`, nil, ARR{1, 2}) // a list of one rest target
	expectRun(t, `a, ..._ := [1, 2, 3]; out = a`, nil, 1)
	expectRun(t, `a, ..._ := [1]; out = a`, nil, 1)
	expectError(t, `a, b, ...rest := array([1])`, nil, "unpack_count: (unpack) expected at least 2 positions, got array of length 1")
	expectError(t, `a, ..._ := array([])`, nil, "unpack_count: (unpack) expected at least 1 position, got array of length 0")
	expectRun(t, `a, ?b, ...rest := [1]; out = [a, b, rest]`, nil, ARR{1, core.Undefined, ARR{}})
	expectRun(t, `x := [1, 2, 3]; a, ...rest := x; rest.push_in_place(9); out = [x, rest]`, nil, ARR{ARR{1, 2, 3}, ARR{2, 3, 9}}) // a new array

	// a target takes no size: an expression followed by '...' is no target form, wherever the list stands; a
	// fixed-width part is a slice
	for _, src := range []string{`2...a, b := [1, 2, 3]`, `a, 2..._, b := [1, 2, 3, 4]`, `3...a := [1, 2, 3]`,
		`n := 2; n...a, ...b := [1, 2, 3]`, `a, 5...?b := [1]`, `2...a, b := dict({a: 1})`, `2...a, pi := import("math")`,
		`a := 0; b := 0; 1...a, b = [1, 2]`} {
		_, err := kavun.NewScript([]byte(src)).Compile()
		require.Error(t, err, src)
		require.True(t, strings.Contains(err.Error(), "Parse Error: a destructuring target is name, _, ?name or ...name ('...' comes before the rest target's name)"), "%q: %s", src, err.Error())
	}
	expectRun(t, `s := "20261201"; y, m, d := s[0:4], s[4:6], s[6:8]; out = [y, m, d]`, nil, ARR{"2026", "12", "01"})

	// every type with positions: a single read is v[i], a rest part v[i:] in the value's type
	expectRun(t, `a, b := "hi"; out = [type_name(a), string(a), string(b)]`, nil, ARR{"rune", "h", "i"})
	expectRun(t, `f, ...r := "hello"; out = [string(f), r]`, nil, ARR{"h", "ello"})
	expectRun(t, `a, ?b, ...r := "é"; out = [string(a), b, r]`, nil, ARR{"é", core.Undefined, ""}) // symbols, not octets
	expectError(t, `a, b := "abc"`, nil, "unpack_count: (unpack) expected 2 positions, got string of length 3")
	expectRun(t, `a, ...r := bytes("abc"); out = [type_name(a), a, r]`, nil, ARR{"byte", byte('a'), []byte("bc")})
	expectRun(t, `data := b"KVNx\x02..data"; magic, ver, payload := data[0:4], data[4], data[7:]; out = [magic, ver, payload]`, nil, ARR{[]byte("KVNx"), byte(2), []byte("data")})
	expectRun(t, `a, ...r := runes("abc"); out = [type_name(a), type_name(r), string(r)]`, nil, ARR{"rune", "runes", "bc"})
	expectRun(t, `a, ?b, ?c, ?d := u"abc"; out = [type_name(a), string(c), d]`, nil, ARR{"rune", "c", core.Undefined})
	// a range's parts are ints, and a rest part is an array (a range has no slice)
	expectRun(t, `lo, hi := 0..2; out = [lo, hi]`, nil, ARR{0, 1})
	expectRun(t, `a, ...r := 0..5; out = [a, r]`, nil, ARR{0, ARR{1, 2, 3, 4}})
	expectRun(t, `p, ...q := range(0, 10, 3); out = [p, q]`, nil, ARR{0, ARR{3, 6, 9}})
	expectRun(t, `a, ?b, ...p := 5..1; out = [a, b, p]`, nil, ARR{5, 4, ARR{3, 2}})
	expectError(t, `a, b := 0..3`, nil, "unpack_count: (unpack) expected 2 positions, got range of length 3")
	expectError(t, `a, ...r := 0..10000000000000`, nil, "invalid_value: (unpack) result would be 9999999999999 elements, past the")

	// by name (dict, record): each target reads the key named like it; a miss raises as the single read does,
	// ?name answers undefined, '_' reads nothing
	expectRun(t, `a, b := {a: 1, b: 2, c: 3}; out = [a, b]`, nil, ARR{1, 2})
	expectError(t, `a, b := {a: 1, c: 2}`, nil, `key_not_found: (key access) "b" not found in record`)
	expectRun(t, `a, b := dict({a: 1, b: 2, c: 3}); out = [a, b]`, nil, ARR{1, 2})
	expectError(t, `a, b := dict({a: 1})`, nil, `key_not_found: (key access) "b" not found in dict`)
	expectRun(t, `name, ?email := {name: "n"}; out = [name, email]`, nil, ARR{"n", core.Undefined})
	expectRun(t, `name, ?email := dict({name: "n", email: "e"}); out = [name, email]`, nil, ARR{"n", "e"})
	expectRun(t, `a, _ := {a: 1}; out = a`, nil, 1)
	expectRun(t, `a, _ := {a: 1, z: 99}; out = a`, nil, 1)
	expectRun(t, `a, ?_ := {a: 1}; out = a`, nil, 1)
	// ...name: the value without the named keys, same type (soft names included); ..._ does nothing
	expectRun(t, `name, ...others := {name: 1, x: 2, y: 3}; out = [name, format(others)]`, nil, ARR{1, `{"x": 2, "y": 3}`})
	expectRun(t, `a, ?zz, ?b, ...r := dict({a: 1, b: 2, c: 3}); out = [a, zz, b, format(r)]`, nil, ARR{1, core.Undefined, 2, `dict({"c": 3})`})
	expectRun(t, `_, ...r := {a: 1}; out = format(r)`, nil, `{"a": 1}`)
	expectRun(t, `a, ...r := {a: 1}; out = [a, format(r)]`, nil, ARR{1, `{}`})
	expectRun(t, `x := freeze({a: 1, b: 2}); a, ...r := x; r.c = 3; out = [is_immutable(r), format(r)]`, nil, ARR{false, `{"b": 2, "c": 3}`})
	expectRun(t, `a, ..._ := dict({a: 1, b: 2}); out = a`, nil, 1)

	// module: keyed by name, each read as m.name - functions and constants; '_' performs no lookup
	expectRun(t, `cbrt, pi, e := import("math"); out = [cbrt(8.0), pi, e]`, nil, ARR{2.0, math.Pi, math.E})
	expectRun(t, `m := import("math"); hypot, _, pi := m; out = [hypot(3, 4), pi]`, nil, ARR{5.0, math.Pi})
	expectRun(t, `_, pi := import("math"); out = pi`, nil, math.Pi)
	expectRun(t, `pi := 0; cbrt := 0; cbrt, pi = import("math"); out = [cbrt(27.0), pi]`, nil, ARR{3.0, math.Pi})
	expectRun(t, `out = func() { cbrt, pi := import("math"); return [cbrt(8.0), pi] }()`, nil, ARR{2.0, math.Pi})
	expectRun(t, `format, pi := import("math"); out = [format(), pi]`, nil, ARR{`import("math")`, math.Pi}) // a universal member, as m.format
	expectRun(t, `f := import("math").cbrt; out = f(8.0)`, nil, 2.0)                                        // the one-name form
	expectRun(t, `cbrt, pi := import("math"); out = [cbrt(8.0), pi]`, Opts().Optimize(compiler.O3()), ARR{2.0, math.Pi})
	expectError(t, `cbrt, nope := import("math")`, Opts().Optimize(compiler.O3()), "module 'math' has no member 'nope'")
	expectRun(t, `cbrt, ?nope := import("math"); out = [cbrt(8.0), nope]`, nil, ARR{2.0, core.Undefined}) // a soft name may be missing
	expectRun(t, `m := import("math"); cbrt, ?nope := m; out = nope`, nil, core.Undefined)
	expectRun(t, `pi, ..._ := import("math"); out = pi`, nil, math.Pi)
	// a miss raises - on import("<builtin module>") a compile error, the names being known then
	expectError(t, `cbrt, nope := import("math")`, nil, "Compile Error: module 'math' has no member 'nope'\n\tat test:1:7")
	expectError(t, `_, len := import("math")`, nil, "Compile Error: module 'math' has no member 'len'")
	expectError(t, `pi, ...r := import("math")`, nil, "Compile Error: cannot destructure module 'math' with a rest target: a module cannot be narrowed\n\tat test:1:5")
	// ... on any other module value a raise of m.name's kind, catchable
	expectError(t, `m := import("math"); cbrt, nope := m`, nil, "invalid_selector: module 'math' has no member 'nope'")
	expectError(t, `m := import("math"); pi, ...r := m`, nil, "invalid_unpack_type: cannot destructure module 'math' with a rest target: a module cannot be narrowed")
	expectRun(t, `m := import("math"); out = func() r { defer func() { r = recover().kind() }(); a, nope := m }()`, nil, "invalid_selector")
	expectRun(t, `m := import("math"); out = func() r { defer func() { r = recover().kind() }(); r = m.nope }()`, nil, "invalid_selector")
	// a script module answers what it exports - a record unpacks as a record (a missing key raises)
	expectRun(t, `a, b := import("mod"); out = [a, b]`, Opts().Module("mod", `export {a: 1, b: 2}`), ARR{1, 2})
	expectError(t, `a, b := import("mod")`, Opts().Module("mod", `export {a: 1}`), `key_not_found: (key access) "b" not found in immutable-record`)
	expectRun(t, `a, ...r := import("mod"); out = [a, format(r)]`, Opts().Module("mod", `export {a: 1, b: 2}`), ARR{1, `{"b": 2}`})
	expectRun(t, `a, ...r := import("mod"); out = r`, Opts().Module("mod", `export [1, 2]`), ARR{2})
	expectError(t, `a, b := import("mod")`, Opts().Module("mod", `export 5`), "cannot destructure value of type int")

	// a value with neither positions nor names raises
	expectError(t, `a, b := 5`, nil, "invalid_unpack_type: cannot destructure value of type int, expected a value with positions (array, string, bytes, runes, range) or names (dict, record, module)")
	expectError(t, `a, b := undefined`, nil, "invalid_unpack_type: cannot destructure value of type undefined")
	expectError(t, `?a, ?b := undefined`, nil, "invalid_unpack_type") // a soft target is a soft part, not a soft value
	expectError(t, `a, b := func() {}`, nil, "invalid_unpack_type: cannot destructure value of type <compiled-function:")
	expectError(t, `a, b := error("e")`, nil, "cannot destructure value of type error")

	// all-or-nothing: every check runs before any part is read, and nothing is bound unless every part is
	try := "try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }\n"
	expectRun(t, try+`a := 1; b := 2; e := try(func() { a, b = array([9, 8, 7]) }); out = [a, b, e.kind()]`, nil, ARR{1, 2, "unpack_count"})
	expectRun(t, try+`a := 1; b := 2; e := try(func() { a, b = {a: 9} }); out = [a, b, e.kind()]`, nil, ARR{1, 2, "key_not_found"})
	expectRun(t, try+`a := 1; b := 2; e := try(func() { a, ?b, c = array([9]) }); out = [a, b, e.kind()]`, nil, ARR{1, 2, "unpack_count"})
	expectRun(t, try+`pi := 1; r := 2; m := import("math"); e := try(func() { pi, ...r = m }); out = [pi, r, e.kind()]`, nil, ARR{1, 2, "invalid_unpack_type"})

	// evaluation order: the value, then the checks, then the bindings
	order := `log := []; v := func() { log.push_in_place("v"); return [1, 2, 3] }`
	expectRun(t, order+`; a, b, c := v(); out = [log, a, b, c]`, nil, ARR{ARR{"v"}, 1, 2, 3})
	expectRun(t, try+order+`; e := try(func() { a, b := v() }); out = [log, e.kind()]`, nil, ARR{ARR{"v"}, "unpack_count"})
	expectRun(t, try+order+`; e := try(func() { a, b := undefined.x }); out = [log, e.kind()]`, nil, ARR{ARR{}, "invalid_selector"})
	// the value sees the names as they were before the statement: a target of := is declared after it
	expectRun(t, `n := [1, 2, 3]; out = func() { n, ...r := n; return [n, r] }()`, nil, ARR{1, ARR{2, 3}})
	expectRun(t, `a := [1, 2]; b := 0; a, ...b = a; out = [a, b]`, nil, ARR{1, ARR{2}}) // the value is read before any store

	// '_' is never a real variable: repeats freely, never readable, and a plain '_ = x' is a no-op
	expectRun(t, `_ = 1; _ := 2; out = 3`, nil, 3)
	expectError(t, `_ = 1; out = _`, nil, "unresolved reference '_'")
	expectRun(t, `_, _, ..._ := [1, 2, 3]; out = 1`, nil, 1)
	expectError(t, `_, ...?_ := [1]; out = _`, nil, "a rest target is never soft")

	// the target list is checked by the compiler
	expectError(t, `a, c, c, b := [1, 2, 3, 4]`, nil, "'c' used more than once in destructuring assignment")
	expectError(t, `a, _, a := [1, 2, 3]`, nil, "'a' used more than once in destructuring assignment")
	expectError(t, `a, ...a := [1, 2, 3]`, nil, "'a' used more than once in destructuring assignment")
	expectError(t, `a, ?a := [1]`, nil, "'a' used more than once in destructuring assignment")
	expectError(t, `...r, a := [1, 2]`, nil, "Compile Error: '...r' must be the last target: a rest takes all that is left")
	expectError(t, `a, ...r, ..._ := [1, 2]`, nil, "'...r' must be the last target")
	expectError(t, `a, ...?r := [1, 2]`, nil, "Compile Error: a rest target is never soft: '...r' binds what is left, possibly nothing; drop the '?'")
	expectError(t, `?a := [1]`, nil, "Compile Error: cannot assign to ?a: '?' marks a soft target of a destructuring list (a, ?b := v); a single target is never soft")
	expectError(t, `a := 1; ?a = 2`, nil, "a single target is never soft")
	expectError(t, `x := {a: 1}; a, x.a := [1, 2]`, nil, "destructuring target must be a plain identifier")
	expectError(t, `x := [1]; x[0], ...b := [1, 2]`, nil, "destructuring target must be a plain identifier")
	expectError(t, `a, ?b := 1, 2`, nil, "assignment target must be a plain identifier")
	expectError(t, `...r := 1, 2`, nil, "assignment mismatch: 1 name(s) on the left, 2 value(s) on the right")
	expectError(t, `func(x) { ...x := [1] }`, nil, "'x' redeclared in this block")

	// arity mismatch between LHS and RHS (neither destructuring - RHS isn't a single expression - nor a valid
	// parallel assignment, since the counts differ) is a compile error
	expectError(t, `a, b = 1, 2, 3`, nil, "assignment mismatch: 2 name(s) on the left, 3 value(s) on the right")
	expectError(t, `a = 1, 2`, nil, "assignment mismatch: 1 name(s) on the left, 2 value(s) on the right")

	// works for locals/closures too, not just globals
	expectRun(t, `out = func() { a, b := [1, 2]; return a + b }()`, nil, 3)
	expectRun(t, `f1 := func() { a, b := [10, 20]; return func() { return a + b } }; out = f1()()`, nil, 30)
	expectRun(t, `out = func() { a, ?b, c, ...d := [1, 2, 3, 4, 5]; return [a, b, c, d] }()`, nil, ARR{1, 2, 3, ARR{4, 5}})
	expectRun(t, `r := []; f := func() { x, ...r = "abc" }; f(); out = r`, nil, "bc") // a free variable
	expectRun(t, `out = func(s) { a, ?b, ?c := s; return func() { return [a, b, c] } }([1, 2])()`, nil, ARR{1, 2, core.Undefined})

	// every level of the optimizer gives the same result: a binding made by a soft or rest target is a definition
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
		opts := func() *testOpts { return Opts().Optimize(level) }
		expectRun(t, `n := [1, 2, 3]; a, ...b := n; out = [a, b]`, opts(), ARR{1, ARR{2, 3}})
		expectRun(t, `n := "x" + "y"; m := n; a, ?b, ?c := m; out = [a, b, c]`, opts(), ARR{'x', 'y', core.Undefined})
		expectRun(t, `x := 5; a, ?x = [1]; out = x`, opts(), core.Undefined)
		expectRun(t, `x := 5; ...x = [1]; out = x`, opts(), ARR{1})
		expectRun(t, `x := 5; ...x = "a"; out = x`, opts(), "a")
		expectRun(t, `r := 7; a, ...r = [1]; out = r`, opts(), ARR{})
		expectRun(t, `a, ...b := [1, 2]; c := b; out = c`, opts(), ARR{2})
		expectRun(t, `a, ?unused := [1]; out = a`, opts(), 1)
		expectError(t, `a, b := array([1, 2, 3])`, opts(), "unpack_count")
		expectError(t, `n := [1]; a, b := n`, opts(), "unpack_count")
	}

	// regression: the pre-existing "_ = expr()" discard idiom must keep evaluating its RHS for side effects
	expectRun(t, `out = 0; f := func() { out = 1; return 2 }; _ = f(); `, nil, 1)
}

func TestParallelAssignment(t *testing.T) {
	// basic positional pairing, := and =
	expectRun(t, `a, b := 1, 2; out = [a, b]`, nil, ARR{1, 2})
	expectRun(t, `a := 0; b := 0; a, b = 1, 2; out = [a, b]`, nil, ARR{1, 2})
	expectRun(t, `a, b, c := 1, 2, 3; out = [a, b, c]`, nil, ARR{1, 2, 3})

	// all right-hand expressions are evaluated before any left-hand target is stored - swap works
	expectRun(t, `a := 1; b := 2; a, b = b, a; out = [a, b]`, nil, ARR{2, 1})
	expectRun(t, `a := 1; b := 2; c := 3; a, b, c = c, a, b; out = [a, b, c]`, nil, ARR{3, 1, 2})

	// right-hand expressions can be arbitrary, not just identifiers
	expectRun(t, `a, b := 1 + 1, 2 * 3; out = [a, b]`, nil, ARR{2, 6})

	// arity mismatch is a compile error, checked statically (not a runtime unpack failure)
	expectError(t, `a, b := 1, 2, 3`, nil, "assignment mismatch: 2 name(s) on the left, 3 value(s) on the right")
	expectError(t, `a, b, c := 1, 2`, nil, "assignment mismatch: 3 name(s) on the left, 2 value(s) on the right")

	// '_' discards a position, same convention as destructuring
	expectRun(t, `a, _, c := 1, 2, 3; out = [a, c]`, nil, ARR{1, 3})
	expectRun(t, `a := 1; b := 2; _, a = a, b; out = a`, nil, 2) // discard the old 'a', keep the swap semantics

	// duplicate real names in one statement are a compile error
	expectError(t, `a, a := 1, 2`, nil, "'a' used more than once in assignment")

	// targets must be plain identifiers - no selectors/nested targets
	expectError(t, `x := {a: 1}; a, x.a := 1, 2`, nil, "assignment target must be a plain identifier")

	// works for locals/closures too, not just globals
	expectRun(t, `out = func() { a, b := 1, 2; return a + b }()`, nil, 3)
	expectRun(t, `f1 := func() { a, b := 10, 20; return func() { return a + b } }; out = f1()()`, nil, 30)
}

func TestBitwise(t *testing.T) {
	expectRun(t, `out = 1 & 1`, nil, 1)
	expectRun(t, `out = 1 & 0`, nil, 0)
	expectRun(t, `out = 0 & 1`, nil, 0)
	expectRun(t, `out = 0 & 0`, nil, 0)
	expectRun(t, `out = 1 | 1`, nil, 1)
	expectRun(t, `out = 1 | 0`, nil, 1)
	expectRun(t, `out = 0 | 1`, nil, 1)
	expectRun(t, `out = 0 | 0`, nil, 0)
	expectRun(t, `out = 1 ^ 1`, nil, 0)
	expectRun(t, `out = 1 ^ 0`, nil, 1)
	expectRun(t, `out = 0 ^ 1`, nil, 1)
	expectRun(t, `out = 0 ^ 0`, nil, 0)
	expectRun(t, `out = 1 &^ 1`, nil, 0)
	expectRun(t, `out = 1 &^ 0`, nil, 1)
	expectRun(t, `out = 0 &^ 1`, nil, 0)
	expectRun(t, `out = 0 &^ 0`, nil, 0)
	expectRun(t, `out = 1 << 2`, nil, 4)
	expectRun(t, `out = 16 >> 2`, nil, 4)

	expectRun(t, `out = 1; out &= 1`, nil, 1)
	expectRun(t, `out = 1; out |= 0`, nil, 1)
	expectRun(t, `out = 1; out ^= 0`, nil, 1)
	expectRun(t, `out = 1; out &^= 0`, nil, 1)
	expectRun(t, `out = 1; out <<= 2`, nil, 4)
	expectRun(t, `out = 16; out >>= 2`, nil, 4)

	expectRun(t, `out = ^0`, nil, ^0)
	expectRun(t, `out = ^1`, nil, ^1)
	expectRun(t, `out = ^55`, nil, ^55)
	expectRun(t, `out = ^-55`, nil, ^-55)

	// byte bitwise — same-type only, no cross-type mixing with int (would reopen "which width
	// wins"), and rune is excluded entirely (checked directly, no real meaning for a code point).
	expectRun(t, `out = byte(0xF0) & byte(0x0F)`, nil, byte(0))
	expectRun(t, `out = byte(0xF0) | byte(0x0F)`, nil, byte(0xFF))
	expectRun(t, `out = byte(0xFF) ^ byte(0x0F)`, nil, byte(0xF0))
	expectRun(t, `out = byte(0xFF) &^ byte(0x0F)`, nil, byte(0xF0))
	expectRun(t, `out = byte(1) << 4`, nil, byte(16))
	expectRun(t, `out = byte(16) >> 4`, nil, byte(1))
	expectRun(t, `out = ^byte(0)`, nil, byte(0xFF))
	expectError(t, `out = byte(1) & 1`, nil, "invalid_binary_operator: byte & int")
	expectError(t, `out = 1 & byte(1)`, nil, "invalid_binary_operator: int & byte")
	expectError(t, `out = 'a' & 'a'`, nil, "invalid_binary_operator: rune & rune")
	expectError(t, `out = byte(1) & 'a'`, nil, "invalid_binary_operator: byte & rune")
}

func TestFormatting(t *testing.T) {
	// f-string shapes (docs/f_strings.md)
	expectRun(t, `x = 1; y = 2; z = "hello"; out = f"{z}, {x}, {y}"`, nil, "hello, 1, 2")
	expectRun(t, `name = "world"; n = 42; out = f"hello, {name}! n={n:5d}"`, nil, "hello, world! n=   42")
	expectRun(t, `out = f""`, nil, "")
	expectRun(t, `out = f"hello"`, nil, "hello")
	expectRun(t, `x = 10; out = f"{x}"`, nil, "10")
	expectRun(t, `x = 10; out = f"prefix {x}"`, nil, "prefix 10")
	expectRun(t, `x = 10; out = f"{x} suffix"`, nil, "10 suffix")
	expectRun(t, `x = 10; y = 20; out = f"{x}{y}"`, nil, "1020")
	expectRun(t, `x = 1; y = 2; z = 3; out = f"a={x} b={y} c={z}"`, nil, "a=1 b=2 c=3")
	expectRun(t, `a = 1; b = 2; c = 3; out = f"<{a}{b}>{c}"`, nil, "<12>3")

	// escapes inside f-string body (docs/f_strings.md)
	expectRun(t, `p = "/tmp"; out = f"path = \"{p}\""`, nil, `path = "/tmp"`)
	expectRun(t, `out = f"set = {{1, 2, 3}}"`, nil, "set = {1, 2, 3}")
	expectRun(t, `x = 1; out = f"newline -> {x}\n"`, nil, "newline -> 1\n")

	// format specs in f-strings (docs/f_strings.md)
	expectRun(t, `pi = 3.14159; out = f"{pi:.2f}"`, nil, "3.14")
	expectRun(t, `n = 42; out = f"{n:05d}"`, nil, "00042")
	expectRun(t, `x = -42; out = f"{x:05d}"`, nil, "-0042")
	expectRun(t, `n = 1234; out = f"{n:>10,}"`, nil, "     1,234")
	expectRun(t, `x = 255; out = f"{x:06x}"`, nil, "0x00ff")
	expectRun(t, `t = time("2020-06-20 01:02:03+0200"); out = f"{t:#date}"`, nil, "2020-06-20")

	// expressions inside `{...}` (docs/f_strings.md)
	expectRun(t, `x = 1; y = 2; out = f"{x + y}"`, nil, "3")
	expectRun(t, `users = [{name: "alice"}, {name: "bob"}]; i = 1; out = f"{users[i].name}"`, nil, "bob")
	expectRun(t, `out = f"{ dict({a: 1}).values() :v}"`, nil, "[1]")
	expectRun(t, `out = f"{ {a: 1} }"`, nil, `{"a": 1}`)
	expectRun(t, `out = f"{ {a: 1} :v}"`, nil, `{"a": 1}`)
	expectRun(t, `out = f"{[1,2,3]:v}"`, nil, "[1, 2, 3]")
	expectRun(t, `out = f"{[1,2,3]}"`, nil, "[1, 2, 3]")

	// Format Mini-Language: time #-tail templates (docs/format_mini_language.md)
	expectRun(t, `t = time("2020-06-20 01:02:03+0200"); out = f"{t:#%Y-%m-%d %H:%M:%S}"`, nil, "2020-06-20 01:02:03")
	expectRun(t, `t = time("2020-06-20 01:02:03+0200"); out = f"{t:#%Y-%j}"`, nil, "2020-172")
	expectRun(t, `t = time("2020-06-20 13:02:03+0200"); out = f"{t:#%I:%M %p}"`, nil, "01:02 PM")

	// int / byte verbs
	expectRun(t, `out = (255).format("x")`, nil, "0xff")
	expectRun(t, `out = (255).format("X")`, nil, "0xFF")
	expectRun(t, `out = (42).format("b")`, nil, "0b101010")
	expectRun(t, `out = (42).format("o")`, nil, "0o52")
	expectRun(t, `out = (65).format("c")`, nil, "A")
	expectRun(t, `out = (42).format("d")`, nil, "42")

	// float verbs
	expectRun(t, `out = (1.5).format("e")`, nil, "1.500000e+00")
	expectRun(t, `out = (0.5).format("%")`, nil, "50.000000%")
	expectRun(t, `out = (1.234d).format("s")`, nil, "1.234")

	// bool verbs
	expectRun(t, `out = true.format("t")`, nil, "true")
	expectRun(t, `out = true.format("T")`, nil, "bool")
	expectRun(t, `out = true.format("d")`, nil, "1")
	expectRun(t, `out = false.format("d")`, nil, "0")

	// universal T verb prints the type name
	expectRun(t, `out = (42).format("T")`, nil, "int")
	expectRun(t, `out = (1.5).format("T")`, nil, "float")
	expectRun(t, `out = "abc".format("T")`, nil, "string")
	expectRun(t, `out = 'A'.format("T")`, nil, "rune")

	// rune verbs
	expectRun(t, `out = 'A'.format("d")`, nil, "65")
	expectRun(t, `out = 'A'.format("U")`, nil, "U+0041")
	expectRun(t, `out = 'A'.format("q")`, nil, "'A'")
	expectRun(t, `out = '\udcff'.format("q")`, nil, `'\udcff'`) // an escape: its own spelling, never U+FFFD
	expectRun(t, `out = f"{'\udcff':>10q}|"`, nil, `  '\udcff'|`)

	// f-string expressions are written as outside, except that " is written \"
	expectRun(t, `out = f"{'\n':q}"`, nil, `'\n'`)
	expectRun(t, `out = f"{'\'':q}"`, nil, `'\''`)
	expectRun(t, `out = f"{\"a\" + \"b\"}"`, nil, "ab")
	expectRun(t, `out = f"{\"a\\nb\"}"`, nil, `a\nb`) // as "a\\nb" reads outside: backslash, n
	expectRun(t, `out = f"{\"a\nb\"}"`, nil, "a\nb")
	expectRun(t, `out = f"{\"\\\"}|"`, nil, `\|`) // a \\ before the closing \" stays one backslash
	expectRun(t, `out = f"{u\"\udcc3\udca9\".len()}"`, nil, "2")
	expectRun(t, `out = f"{1:>{\"\\t\".len()}}"`, nil, " 1") // dynamic spec: the same rule

	// string verbs
	expectRun(t, `out = "abc".format("v")`, nil, `"abc"`)
	expectRun(t, `out = "hello".format("q")`, nil, `"hello"`)
	expectRun(t, `out = "hello".format("b")`, nil, "aGVsbG8=")
	expectRun(t, `out = "hello".format("B")`, nil, "aGVsbG8")
	expectRun(t, `out = "hi".format("x")`, nil, "6869")
	expectRun(t, `out = "a b/c".format("u")`, nil, "a%20b%2Fc")

	// time verbs / aliases
	expectRun(t, `t = time("2020-06-20 01:02:03+0200"); out = t.format("#date")`, nil, "2020-06-20")
	expectRun(t, `t = time("2020-06-20 01:02:03+0200"); out = t.format("#time")`, nil, "01:02:03")
	expectRun(t, `t = time("2020-06-20 01:02:03+0200"); out = t.format("#unix")`, nil, "1592607723")

	// container Kavun-source form via 'v' (docs/format_mini_language.md default-vs-v table)
	expectRun(t, `out = [1, 2, 3].format("v")`, nil, "[1, 2, 3]")

	// --- Edge cases: expressions with conflicting symbols (`:`, `{`, `}`, `?`) with and without fspec ---

	// Slicing uses `:` inside `[]`
	expectRun(t, `a = [1,2,3,4,5]; out = f"{a[1:3]}"`, nil, "[2, 3]")
	expectRun(t, `a = [1,2,3,4,5]; out = f"{a[1:3]:v}"`, nil, "[2, 3]")
	expectRun(t, `a = [1,2,3,4,5]; out = f"{a[::-1]:v}"`, nil, "[5, 4, 3, 2, 1]")
	expectRun(t, `s = "hello"; out = f"{s[1:4]}"`, nil, "ell")
	expectRun(t, `s = "hello"; out = f"{s[1:4]:>6}"`, nil, "   ell")

	// Record literal `{...}` (with internal `:`) directly in expression
	expectRun(t, `out = f"{ {a: 1} }"`, nil, `{"a": 1}`)
	expectRun(t, `out = f"{ {a: 1} :v}"`, nil, `{"a": 1}`)
	expectRun(t, `out = f"{ {a: 1}.a }"`, nil, "1")
	expectRun(t, `out = f"{ {a: 1}.a :>3}"`, nil, "  1")
	expectRun(t, `out = f"{ {a: {b: 1}}.a.b }"`, nil, "1")
	expectRun(t, `out = f"{ {a: {b: 1}}.a.b :05d}"`, nil, "00001")

	// Dict literal expression
	expectRun(t, `out = f"{ dict({a: 1}) :v}"`, nil, `dict({"a": 1})`)
	expectRun(t, `out = f"{ dict({a: 1}).values() }"`, nil, "[1]")

	// Ternary (uses `?` and `:`) — without spec, with spec, nested, chained
	expectRun(t, `cond = true; out = f"{cond ? \"yes\" : \"no\"}"`, nil, "yes")
	expectRun(t, `cond = false; out = f"{cond ? \"yes\" : \"no\"}"`, nil, "no")
	expectRun(t, `cond = true; out = f"{cond ? \"yes\" : \"no\":>5}"`, nil, "  yes")
	expectRun(t, `cond = true; out = f"{cond ? 42 : 7 :>5d}"`, nil, "   42")
	expectRun(t, `cond = false; out = f"{cond ? 42 : 7 :>5d}"`, nil, "    7")
	expectRun(t, `cond = true; out = f"{(cond ? 1 : 2) + 10}"`, nil, "11")
	expectRun(t, `cond = false; out = f"{(cond ? 1 : 2) + 10:>5}"`, nil, "   12")
	expectRun(t, `a = true; b = false; out = f"{a ? (b ? 1 : 2) : 3}"`, nil, "2")
	expectRun(t, `a = true; b = false; out = f"{a ? (b ? 1 : 2) : 3:>5d}"`, nil, "    2")
	expectRun(t, `a = false; b = true; out = f"{a ? 1 : b ? 2 : 3 :>5d}"`, nil, "    2")

	// a soft selector's '?' is not a ternary: the spec after it still splits off; soft slice bounds likewise
	expectRun(t, `r := {a: 7}; out = f"{r.?a:>4}"`, nil, "   7")
	expectRun(t, `r := {a: 7}; out = f"{r.?zz:>10}"`, nil, " undefined")
	expectRun(t, `r := {a: 7}; out = f"{r . ? a:>4}"`, nil, "   7")
	expectRun(t, `r1 := {a: 7}; out = f"{r1.?a:>4}"`, nil, "   7")
	expectRun(t, `r := {a: {b: 2}}; out = f"{r.?a.?b:>3}"`, nil, "  2")
	expectRun(t, `r := {a: 7}; c := true; out = f"{c ? r.?a : 0:>4}"`, nil, "   7")
	expectRun(t, `r := {a: 7}; out = f"{r.?a > 1. ? 1 : 2}"`, nil, "1")
	expectRun(t, `a := [7]; out = f"{a[?0]:>4}"`, nil, "   7")
	expectRun(t, `r := {a: 7}; out = f"{(r.?a):>4}"`, nil, "   7")
	expectRun(t, `c := true; out = f"{c ? 1 : 2}"`, nil, "1")
	expectRun(t, `c := false; out = f"{c ? 1 : 2:>4}"`, nil, "   2")
	expectRun(t, `x := 5; out = f"{x:?=4}"`, nil, "???5")
	expectRun(t, `a := [1, 2, 3]; out = f"{a[?1:?9]}"`, nil, "[2, 3]")
	expectRun(t, `a := [1, 2, 3]; out = f"{a[1:?9]:>8}"`, nil, "  [2, 3]")

	// Strings inside expressions containing `{`, `}`, `:`
	expectRun(t, `s = "{not}"; out = f"prefix {s} suffix"`, nil, "prefix {not} suffix")
	expectRun(t, `s = "a:b"; out = f"{s}"`, nil, "a:b")
	expectRun(t, `s = "a:b"; out = f"{s:>10}"`, nil, "       a:b")
	expectRun(t, `out = f"{\"hi\"}"`, nil, "hi")
	expectRun(t, `out = f"{\"hi\":>5}"`, nil, "   hi")
	expectRun(t, `out = f"{\"a:b\"}"`, nil, "a:b")
	expectRun(t, `out = f"{\"a:b\":>5}"`, nil, "  a:b")

	// Rune literals containing `:`, `{`, `}`
	expectRun(t, `out = f"{':'}"`, nil, ":")
	expectRun(t, `out = f"{'{'}"`, nil, "{")
	expectRun(t, `out = f"{'}'}"`, nil, "}")
	expectRun(t, `out = f"{':':>3}"`, nil, "  :")

	// Multiple interpolations mixing fspec and non-fspec
	expectRun(t, `a = 1; b = 2; out = f"{a} {b:03d} {a + b:>4d}"`, nil, "1 002    3")

	// Function call with embedded string-literal args
	expectRun(t, `out = f"{int(\"42\") + 1}"`, nil, "43")
	expectRun(t, `out = f"{int(\"42\") + 1:>5d}"`, nil, "   43")

	// Literal `{{`/`}}` adjacent to interpolations
	expectRun(t, `x = 5; out = f"{{{x}}}"`, nil, "{5}")
	expectRun(t, `x = 5; out = f"{{{x:03d}}}"`, nil, "{005}")

	// --- Real-world usage patterns ---

	// Log-style messages
	expectRun(t, `id = 42; name = "alice"; out = f"user {name} (id={id}) logged in"`, nil, "user alice (id=42) logged in")
	expectRun(t, `path = "/etc/foo"; err = "permission denied"; out = f"failed to open {path}: {err}"`, nil, "failed to open /etc/foo: permission denied")

	// Tabular alignment
	expectRun(t, `name = "alice"; age = 30; email = "a@x"; out = f"{name:<10} {age:>3} {email}"`, nil, "alice       30 a@x")
	expectRun(t, `out = f"{\"name\":<10}{\"age\":>5}"`, nil, "name        age")
	expectRun(t, `out = f"{\"title\":-^15}"`, nil, "-----title-----")

	// Currency / thousands grouping
	expectRun(t, `amount = 1234567.89; out = f"${amount:,.2f}"`, nil, "$1,234,567.89")
	expectRun(t, `n = 1000000; out = f"{n:,}"`, nil, "1,000,000")
	expectRun(t, `n = 1234567; out = f"{n:_}"`, nil, "1_234_567")

	// Percentage
	expectRun(t, `r = 0.875; out = f"{r:.1%}"`, nil, "87.5%")
	expectRun(t, `r = 0.5; out = f"{r:6.2%}"`, nil, "50.00%")

	// Sign control
	expectRun(t, `x = 42; out = f"{x:+d}"`, nil, "+42")
	expectRun(t, `x = -42; out = f"{x:+d}"`, nil, "-42")
	expectRun(t, `x = 42; out = f"{x: d}"`, nil, " 42")

	// Hex dump style
	expectRun(t, `addr = 255; out = f"{addr:08x}"`, nil, "0x0000ff")
	expectRun(t, `b = 0xab; out = f"{b:02X}"`, nil, "0xAB")

	// Padding identifiers / progress
	expectRun(t, `n = 7; out = f"ID {n:06d}"`, nil, "ID 000007")
	expectRun(t, `i = 3; total = 100; out = f"[{i:>3}/{total}] processing..."`, nil, "[  3/100] processing...")

	// Building paths and URLs
	expectRun(t, `dir = "/tmp"; name = "foo"; ext = "txt"; out = f"{dir}/{name}.{ext}"`, nil, "/tmp/foo.txt")
	expectRun(t, `host = "example.com"; port = 8080; path = "/api"; out = f"http://{host}:{port}{path}"`, nil, "http://example.com:8080/api")

	// Floating-point precision
	expectRun(t, `pi = 3.14159265358979; out = f"pi = {pi:.4f}"`, nil, "pi = 3.1416")
	expectRun(t, `x = 1234567.89; out = f"{x:.3e}"`, nil, "1.235e+06")
	expectRun(t, `x = 0.00012345; out = f"{x:.2g}"`, nil, "0.00012")

	// Date/time formatting (real-world templates)
	expectRun(t, `ts = time("2026-05-05 18:42:07+0200"); out = f"[{ts:#%Y-%m-%d %H:%M:%S}] log message"`, nil, "[2026-05-05 18:42:07] log message")
	expectRun(t, `ts = time("2026-05-05 18:42:07+0200"); out = f"{ts:#%a, %d %b %Y}"`, nil, "Tue, 05 May 2026")
	expectRun(t, `ts = time("2026-05-05 09:42:00+0200"); out = f"{ts:#%I:%M %p}"`, nil, "09:42 AM")

	// Multi-line via \n inside f-string body
	expectRun(t, `name = "bob"; n = 3; out = f"name: {name}\ncount: {n}"`, nil, "name: bob\ncount: 3")

	// Booleans / mixed types
	expectRun(t, `ok = true; n = 0; out = f"ok={ok} n={n}"`, nil, "ok=true n=0")

	// Method chain (simple)
	expectRun(t, `name = "ALICE"; out = f"hello, {name.lower()}"`, nil, "hello, alice")
	expectRun(t, `s = "  hello  "; out = f"[{s.trim()}]"`, nil, "[hello]")

	// len / common builtins
	expectRun(t, `xs = [1,2,3,4,5]; out = f"got {len(xs)} items"`, nil, "got 5 items")

	// Array rendering inside a sentence
	expectRun(t, `xs = [1, 2, 3]; out = f"items: {xs}"`, nil, "items: [1, 2, 3]")
	expectRun(t, `xs = [1, 2, 3]; out = f"items: {xs:v}"`, nil, "items: [1, 2, 3]")

	// Negative-zero suppression with `~`
	expectRun(t, `x = -0.0001; out = f"{x:.2f}"`, nil, "-0.00")
	expectRun(t, `x = -0.0001; out = f"{x:.2~f}"`, nil, "0.00")

	// Centered text with default fill
	expectRun(t, `s = "ok"; out = f"|{s:^6}|"`, nil, "|  ok  |")

	// Concatenation of multiple f-strings
	expectRun(t, `a = 1; b = 2; out = f"a={a}" + " " + f"b={b}"`, nil, "a=1 b=2")

	// --- Dynamic format specs (Python-style nested `{...}` inside the spec) ---

	// width / precision from variables
	expectRun(t, `v = 3.14159; w = 10; p = 3; out = f"[{v:{w}.{p}f}]"`, nil, "[     3.142]")
	expectRun(t, `v = 3.14159; w = 10; p = 3; out = f"[{v:>{w}.{p}f}]"`, nil, "[     3.142]")

	// fill, align, width all dynamic
	expectRun(t, `n = 42; w = 10; fill = "*"; align = ">"; out = f"[{n:{fill}{align}{w}}]"`, nil, "[********42]")

	// arithmetic in nested spec expression
	expectRun(t, `n = 1; w = 3; out = f"[{n:{w*2}d}]"`, nil, "[     1]")

	// zero-pad via "0" + width
	expectRun(t, `n = 7; w = 4; out = f"[{n:0{w}d}]"`, nil, "[0007]")

	// runtime spec built from a single variable holding the entire spec text
	expectRun(t, `n = 42; spec = "05d"; out = f"[{n:{spec}}]"`, nil, "[00042]")

	// dynamic spec mixed with static specs in the same f-string
	expectRun(t, `x = 1; y = 2; w = 4; out = f"a={x:03d} b={y:{w}d}"`, nil, "a=001 b=   2")

	// dynamic spec where the inner expression returns the empty string -> default formatting
	expectRun(t, `n = 7; s = ""; out = f"[{n:{s}}]"`, nil, "[7]")

	// dynamic-spec fast path is consistent across iterations (cache hit semantics)
	expectRun(t, `w = 5; out = ""; for i in [1, 2, 3] { out += f"[{i:{w}d}]" }`, nil, "[    1][    2][    3]")

	// runtime error when the dynamic spec resolves to invalid fspec text
	expectError(t, `bad = "zzz"; out = f"{1:{bad}}"`, nil, `unsupported_format_spec: (f-string "zzz") trailing characters "zz" in "zzz"`)

	// the format member's spec is text — string, runes or bytes — never a value that merely renders as text
	expectRun(t, `out = (42).format(">5")`, nil, "   42")
	expectRun(t, `out = (42).format(u">5")`, nil, "   42")
	expectRun(t, `out = (42).format(b">5")`, nil, "   42")
	expectRun(t, `out = true.format(runes("^7"))`, nil, " true  ")
	expectError(t, `out = (42).format(5)`, nil, "invalid_argument_type: (format) argument first expects type string, runes or bytes, got int")
	expectError(t, `out = true.format(5)`, nil, "invalid_argument_type: (format) argument first expects type string, runes or bytes, got int")
	expectError(t, `out = "ab".format(5)`, nil, "invalid_argument_type: (format) argument first expects type string, runes or bytes, got int")
	expectError(t, `out = (42).format('>')`, nil, "invalid_argument_type: (format) argument first expects type string, runes or bytes, got rune")
	expectError(t, `out = (42).format([">5"])`, nil, "invalid_argument_type: (format) argument first expects type string, runes or bytes, got array")

	// a rejected spec is reported as the text it was written as
	expectError(t, `out = (1.5d).format(".2!f")`, nil, `unsupported_format_spec: type decimal does not support format spec ".2!f"`)
	expectError(t, `out = (1.5d).format(b".2!f")`, nil, `unsupported_format_spec: type decimal does not support format spec ".2!f"`)
	expectError(t, `out = f"{1.5d:.2!f}"`, nil, `unsupported_format_spec: type decimal does not support format spec ".2!f"`)
	expectError(t, `s = ".2!f"; out = f"{1.5d:{s}}"`, nil, `unsupported_format_spec: type decimal does not support format spec ".2!f"`)
}

func TestFStringDynamicSpecParseErrors(t *testing.T) {
	// Parse-time errors are reported by the parser itself (not by expectError, which uses require.NoError on parse).
	parseErr := func(input, want string) {
		t.Helper()
		fs := ast.NewFileSet()
		f := fs.AddFile("test", -1, len(input))
		p := parser.NewParser(f, []byte(input), nil)
		_, err := p.ParseFile()
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), want), "expected error to contain %q, got: %s", want, err.Error())
	}

	// nested `{` inside a dynamic-spec placeholder is forbidden (only one level of nesting)
	parseErr(`x = f"{1:{{w}}}"`, "fspec")

	// empty placeholder inside a format spec
	parseErr(`x = f"{1:{}}"`, "empty expression in format spec")

	// missing closing `}` inside a format spec
	parseErr(`x = f"{1:{w}"`, "missing")

	// invalid expression inside a dynamic spec
	parseErr(`x = f"{1:{1+}}"`, "f-string")
}

func TestBuiltinFunctionLen(t *testing.T) {
	expectRun(t, `out = len("")`, nil, 0)
	expectRun(t, `out = len("four")`, nil, 4)
	expectRun(t, `out = len("hello world")`, nil, 11)
	expectRun(t, `out = len([])`, nil, 0)
	expectRun(t, `out = len([1, 2, 3])`, nil, 3)
	expectRun(t, `out = len({})`, nil, 0)
	expectRun(t, `out = len({a:1, b:2})`, nil, 2)
	expectRun(t, `out = len(freeze_shallow([]))`, nil, 0)
	expectRun(t, `out = len(freeze_shallow([1, 2, 3]))`, nil, 3)
	expectRun(t, `out = len(freeze_shallow({}))`, nil, 0)
	expectRun(t, `out = len(freeze_shallow({a:1, b:2}))`, nil, 2)
	// the free len shares the member's domain: types that have a length.
	// len(5) answering 1 was total and nonsensical
	expectError(t, `out = len(undefined)`, nil, "invalid_argument_type")
	expectError(t, `out = len(0)`, nil, "invalid_argument_type")
	expectError(t, `out = len(func(){})`, nil, "invalid_argument_type")
	expectRun(t, `out = len(range(0, 3))`, nil, 3)
	expectError(t, `len("one", "two")`, nil, "wrong_num_arguments")

	// builtins can be reassigned at the top level (smart assignment mode)
	expectRun(t, `len = 10; out = len`, nil, 10)
	expectRun(t, `len := 10; out = len`, nil, 10)
	expectRun(t, `len = func(x) { return 42 }; out = len("hi")`, nil, 42)

	// builtins can be shadowed in function-local scopes; outer scope still sees builtin
	expectRun(t, `f := func() { len := 10; return len }; out = f()`, nil, 10)
	expectRun(t, `f := func() { len := 10; return len }; out = f() + len("hi")`, nil, 12)

	// shadowing in an if-block: outer reference still resolves to builtin
	expectRun(t, `out = 0; if true { len := 10; out = len }`, nil, 10)
	expectRun(t, `if true { len := 10 }; out = len("hi")`, nil, 2)

	// reassignment changes resolution from this point onward; earlier
	// references compiled to LoadBuiltinFunction keep the builtin semantics
	expectRun(t, `a := len("ab"); len = 99; b := len; out = a + b`, nil, 101)

	// compound assignment to a builtin remains disallowed (no storage)
	expectError(t, `len += 1`, nil, "cannot assign to builtin 'len'")
	expectError(t, `len -= 1`, nil, "cannot assign to builtin 'len'")
}

func TestBuiltinFunctionCopy(t *testing.T) {
	expectRun(t, `out = copy(1)`, nil, 1)
	expectError(t, `copy(1, 2)`, nil, "wrong_num_arguments")
}

// TestMemberFunctionCopyShallow checks copy_shallow(): the top-level container is independent (same assertion as
// copy()'s), but nested containers still alias the source (the opposite assertion) — on the types where elements
// can be containers (array, dict) — and that copy() stays fully deep. Types whose elements cannot be containers
// (error, bytes, runes, string, scalars) have no copy_shallow member at all.
func TestMemberFunctionCopyShallow(t *testing.T) {
	// array: top-level independent, nested shared
	expectRun(t, `a := [1, 2, 3]; b := a.copy_shallow(); b[0] = 99; out = a`, nil, ARR{1, 2, 3})
	expectRun(t, `a := [[1, 2], [3, 4]]; b := a.copy_shallow(); b[0][0] = 99; out = a[0][0]`, nil, 99)
	// array: copy() is fully deep
	expectRun(t, `a := [[1, 2], [3, 4]]; b := a.copy(); b[0][0] = 99; out = a[0][0]`, nil, 1)

	// dict: top-level independent, nested shared
	expectRun(t, `d := dict({a: 1}); d2 := d.copy_shallow(); d2["a"] = 99; out = d["a"]`, nil, 1)
	expectRun(t, `d := dict({a: [1, 2]}); d2 := d.copy_shallow(); d2["a"][0] = 99; out = d["a"][0]`, nil, 99)
	expectRun(t, `d := dict({a: [1, 2]}); d2 := d.copy(); d2["a"][0] = 99; out = d["a"][0]`, nil, 1)

	// error has no _shallow twin: the twins live only where elements can be
	// containers (array/dict/record); copy() stays the real deep operation
	expectError(t, `error([1]).copy_shallow()`, nil, "invalid_method")
	expectRun(t, `e := error([1, 2, 3]); e2 := e.copy(); p := e2.value(); p[0] = 99; out = e.value()[0]`, nil, 1)

	// bytes/runes have no _shallow twins: their elements are scalars, so the
	// distinction the suffix names is unobservable
	expectError(t, `bytes("abc").copy_shallow()`, nil, "invalid_method")
	expectError(t, `runes("abc").copy_shallow()`, nil, "invalid_method")

	// scalars and string have no _shallow twin: nothing to observe
	expectError(t, `(5).copy_shallow()`, nil, "invalid_method")
	expectError(t, `"x".copy_shallow()`, nil, "invalid_method")

	// arity errors, mirroring copy()'s
	expectError(t, `[1, 2, 3].copy_shallow(1)`, nil, "wrong_num_arguments")
	expectError(t, `dict({}).copy_shallow(1)`, nil, "wrong_num_arguments")
	expectError(t, `bytes("x").copy_shallow(1)`, nil, "invalid_method") // no twin on this type
	expectError(t, `runes("x").copy_shallow(1)`, nil, "invalid_method")
	expectError(t, `error("x").copy_shallow(1)`, nil, "invalid_method")
	expectError(t, `(5).copy_shallow(1)`, nil, "invalid_method")

	// record has no member surface (docs/reference/types/record.md) — copy_shallow is deliberately not reachable on it,
	// same as copy().
	expectError(t, `{}.copy_shallow()`, nil, "type record has no method copy_shallow")
}

// TestMemberFunctionSliceViewChunkView checks slice_view()/chunk_view() and the is_view() builtin: both _view
// twins share backing storage with the receiver (where a[i:j], slice() and chunk() copy), and is_view() reports
// true only for values actually produced by a _view constructor — not for plain values, not for copy()'d
// values, and not for chunk()'s copied chunks.
func TestMemberFunctionSliceViewChunkView(t *testing.T) {
	// slice_view: shares backing storage
	expectRun(t, `a := [1, 2, 3, 4, 5]; b := a.slice_view(1, 3); b[0] = 99; out = a[1]`, nil, 99)
	expectRun(t, `a := [1, 2, 3]; b := a.slice_view(); b[0] = 99; out = a[0]`, nil, 99)
	expectRun(t, `a := [1, 2, 3, 4, 5]; out = a.slice_view(1, 3) == a[1:3]`, nil, true)
	expectRun(t, `b := bytes("hello").slice_view(1, 3); b[0] = 'X'; out = b`, nil, []byte("Xl"))
	expectRun(t, `b := bytes("hello"); s := b.slice_view(1, 3); s[0] = 'X'; out = b`, nil, []byte("hXllo"))
	expectRun(t, `r := runes("hello"); s := r.slice_view(1, 3); s[0] = 'X'; out = r`, nil, []rune("hXllo"))
	expectError(t, `[1, 2, 3].slice_view(0, 1, 2)`, nil, "wrong_num_arguments")
	expectError(t, `[1, 2, 3].slice_view("x")`, nil, "invalid_argument_type")

	// is_view is a FREE builtin with universal domain: storage-state predicates
	// read the header and must answer on every value (record views included,
	// which no member could reach)
	expectRun(t, `out = is_view([1, 2, 3])`, nil, false)
	expectRun(t, `out = is_view([1, 2, 3].slice_view(1, 2))`, nil, true)
	expectRun(t, `out = is_view([1, 2, 3].slice_view(1, 2).copy())`, nil, false)
	expectRun(t, `out = is_view(5)`, nil, false)
	expectRun(t, `out = is_view(dict({a: 1}).record_view())`, nil, true)
	expectError(t, `[1].is_view()`, nil, "invalid_method")
	expectRun(t, `out = is_view([1, 2, 3].slice_view(1, 2).copy_shallow())`, nil, false)
	expectRun(t, `out = is_view(bytes("abc").slice_view(0, 1))`, nil, true)
	expectRun(t, `out = is_view(runes("abc").slice_view(0, 1))`, nil, true)
	expectError(t, `is_view()`, nil, "wrong_num_arguments")

	// chunk_view: shares backing storage per chunk (and, like chunk(), takes no bool arg)
	expectRun(t, `a := [1, 2, 3, 4]; c := a.chunk_view(2); c[0][0] = 9; out = a`, nil, ARR{9, 2, 3, 4})
	expectRun(t, `out = [1, 2, 3, 4].chunk_view(2)`, nil, ARR{ARR{1, 2}, ARR{3, 4}})
	expectRun(t, `out = is_view([1, 2, 3, 4].chunk_view(2)[0])`, nil, true)
	expectError(t, `[1, 2, 3].chunk_view()`, nil, "wrong_num_arguments: (chunk_view) expected (n), got 0 arguments")
	expectError(t, `[1, 2, 3].chunk_view(2, true)`, nil, "wrong_num_arguments: (chunk_view) expected (n), got 2 arguments")
	expectError(t, `[1, 2, 3].chunk_view(0)`, nil, "invalid_value: chunk size must be positive")
	expectRun(t, `out = bytes("hello").chunk_view(2)`, nil, ARR{[]byte("he"), []byte("ll"), []byte("o")})
	expectRun(t, `out = u"hello".chunk_view(2)`, nil, ARR{[]rune("he"), []rune("ll"), []rune("o")})

	// chunk() copies, so its chunks are not views
	expectRun(t, `out = is_view([1, 2, 3, 4].chunk(2)[0])`, nil, false)

	// dict/record are map-shaped, not Seq-shaped — no slice/chunk concept, so none of these exist there.
	expectError(t, `dict({}).is_view()`, nil, "type dict has no method is_view")
	expectError(t, `dict({}).slice_view()`, nil, "type dict has no method slice_view")
	expectError(t, `{}.is_view()`, nil, "type record has no method is_view")
}

// TestViewImmutabilityPropagation pins that every `_view` constructor inherits the source's header flag, so a
// view of an immutable value is itself immutable and there is NO way to launder a writable window out of a
// frozen value — the sharing opt-in must not double as a mutability opt-in. Covers all four constructors on
// every type that has them, both freeze() (deep) and freeze_shallow() (header-only) sources, and the constant
// literal bodies. The second half pins the converse, which is `freeze_shallow`'s documented sibling rule seen
// through a view: the flag is copied at CONSTRUCTION and freezing either side afterwards does not reach the
// other, so a still-mutable holder can write into a frozen one. `freeze()` detaches and has no such hole —
// see docs/container_semantics.md#views.
func TestViewImmutabilityPropagation(t *testing.T) {
	// --- slice_view / chunk_view: array, bytes, runes; freeze() and freeze_shallow() sources alike
	for _, src := range []string{
		`freeze([1, 2, 3, 4])`, `freeze_shallow([1, 2, 3, 4])`,
	} {
		expectRun(t, `out = type_name(`+src+`.slice_view(1, 3))`, nil, "immutable-array")
		expectRun(t, `out = type_name(`+src+`.chunk_view(2)[0])`, nil, "immutable-array")
		expectError(t, `v := `+src+`.slice_view(1, 3); v[0] = 9`, nil, "not_assignable")
		expectError(t, `c := `+src+`.chunk_view(2); c[0][0] = 9`, nil, "not_assignable")
		expectError(t, src+`.slice_view(1, 3).push_in_place(9)`, nil, "not_mutable")
	}
	expectRun(t, `out = type_name(freeze(bytes("abcd")).slice_view(1, 3))`, nil, "immutable-bytes")
	expectRun(t, `out = type_name(freeze(bytes("abcd")).chunk_view(2)[0])`, nil, "immutable-bytes")
	expectRun(t, `out = type_name(freeze(runes("abcd")).slice_view(1, 3))`, nil, "immutable-runes")
	expectRun(t, `out = type_name(freeze(runes("abcd")).chunk_view(2)[0])`, nil, "immutable-runes")
	expectError(t, `v := freeze(bytes("abcd")).slice_view(1, 3); v[0] = b'Z'`, nil, "not_assignable")
	expectError(t, `v := freeze(runes("abcd")).slice_view(1, 3); v[0] = 'Z'`, nil, "not_assignable")

	// a b""/u"" literal's body is a shared compile-time constant, so its views are frozen too
	expectRun(t, `out = type_name(b"abcd".slice_view(1, 3))`, nil, "immutable-bytes")
	expectRun(t, `out = type_name(b"abcd".chunk_view(2)[0])`, nil, "immutable-bytes")
	expectRun(t, `out = type_name(u"abcd".slice_view(1, 3))`, nil, "immutable-runes")
	expectError(t, `v := b"abcd".slice_view(1, 3); v[0] = b'Z'`, nil, "not_assignable")

	// --- dict_view / record_view, member and free spelling, both directions
	expectRun(t, `out = type_name(freeze(dict({a: 1})).record_view())`, nil, "immutable-record")
	expectRun(t, `out = type_name(freeze_shallow(dict({a: 1})).record_view())`, nil, "immutable-record")
	expectRun(t, `out = type_name(record_view(freeze(dict({a: 1}))))`, nil, "immutable-record")
	expectRun(t, `out = type_name(dict_view(freeze({a: 1})))`, nil, "immutable-dict")
	expectRun(t, `out = type_name(dict_view(freeze_shallow({a: 1})))`, nil, "immutable-dict")
	expectError(t, `r := freeze(dict({a: 1})).record_view(); r.b = 2`, nil, "not_assignable")
	expectError(t, `d := dict_view(freeze({a: 1})); d["b"] = 2`, nil, "not_assignable")
	// the copying twins are mutable again, in contrast — that is the whole difference
	expectRun(t, `out = type_name(freeze(dict({a: 1})).record())`, nil, "record")
	expectRun(t, `out = type_name(dict(freeze({a: 1})))`, nil, "dict")

	// a view of a view inherits along the chain; the view flag survives freezing
	expectRun(t, `out = type_name(freeze([1, 2, 3, 4]).slice_view(1, 4).slice_view(0, 2))`, nil, "immutable-array")
	expectRun(t, `out = is_view(freeze([1, 2, 3, 4]).slice_view(1, 3))`, nil, true)
	expectRun(t, `out = is_view(freeze(dict({a: 1})).record_view())`, nil, true)

	// chunk_view's OUTER array is a fresh container the caller owns: mutable, and not itself a view
	expectRun(t, `out = is_immutable(freeze([1, 2, 3, 4]).chunk_view(2))`, nil, false)
	expectRun(t, `out = is_view([1, 2, 3, 4].chunk_view(2))`, nil, false)

	// deep vs shallow freezing carries through a view exactly as it does anywhere else
	expectError(t, `r := freeze(dict({a: [1, 2]})).record_view(); r.a[0] = 9`, nil, "not_assignable")
	expectRun(t, `r := freeze_shallow(dict({a: [1, 2]})).record_view(); r.a[0] = 9; out = r.a`, nil, ARR{9, 2})

	// --- the converse: the flag is copied at CONSTRUCTION, so freezing later reaches only one header.
	// This is freeze_shallow's documented sibling rule, not a mutability bypass: the write goes through a
	// reference that was never frozen.
	expectRun(t, `
s := [1, 2, 3, 4]
v := s.slice_view(1, 3)
s = freeze_shallow(s)
v[0] = 99
out = [is_immutable(s), is_immutable(v), s]`, nil, ARR{true, false, ARR{1, 99, 3, 4}})
	expectRun(t, `
s := [1, 2, 3, 4]
w := freeze_shallow(s.slice_view(1, 3))
s[1] = 77
out = [is_immutable(w), w]`, nil, ARR{true, ARR{77, 3}})
	expectRun(t, `
d := dict({a: 1})
r := d.record_view()
d = freeze_shallow(d)
r.b = 2
out = [is_immutable(d), is_immutable(r), d]`, nil, ARR{true, false, MAP{"a": 1, "b": 2}})

	// freeze() is the form with no hole: deep AND detaching, so nothing can reach the result
	expectRun(t, `
s := [1, 2, 3, 4]
f := s.slice_view(1, 3).freeze()
s[1] = 77
out = [is_view(f), is_immutable(f), f]`, nil, ARR{false, true, ARR{2, 3}})
}

// TestMemberFunctionFreeze checks freeze()/freeze_shallow(): freeze() always detaches first (deep copy + deep
// immutable-marking of the fresh, not-yet-observable clone) so it never affects the source or any existing alias
// into it; freeze_shallow() skips the detach (Value.ToImmutable()) and so does NOT protect the frozen
// reference's shared body from another still-mutable alias into the same data — that's the documented danger
// motivating freeze() as the safe default.
func TestMemberFunctionFreeze(t *testing.T) {
	// freeze(): detaches, so the source and any pre-existing alias are unaffected
	expectRun(t, `a := [1, 2, 3]; f := a.freeze(); out = is_immutable(f)`, nil, true)
	expectRun(t, `a := [1, 2, 3]; f := a.freeze(); out = is_immutable(a)`, nil, false)
	expectRun(t, `a := [1, 2, 3]; f := a.freeze(); a[0] = 99; out = f`, nil, ARR{1, 2, 3})
	expectError(t, `a := [1, 2, 3]; f := a.freeze(); f[0] = 99`, nil, "not_assignable")

	// freeze() marks nested containers immutable too (deep), and the source's own nested containers stay
	// mutable and independent (deep copy already fully detached them)
	expectError(t, `a := [[1, 2], [3, 4]]; f := a.freeze(); f[0][0] = 99`, nil, "not_assignable")
	expectRun(t, `a := [[1, 2], [3, 4]]; f := a.freeze(); a[0][0] = 99; out = f[0][0]`, nil, 1)

	// freeze_shallow(): answers a new immutable header (Value.ToImmutable()); requires reassignment to affect
	// the caller's own variable, same as every other non-mutating member in this language
	expectRun(t, `a := [1, 2, 3]; a = a.freeze_shallow(); out = is_immutable(a)`, nil, true)
	expectError(t, `a := [1, 2, 3]; a = a.freeze_shallow(); a[0] = 99`, nil, "not_assignable")

	// The documented danger: freezing `a` does not protect the shared body from a pre-existing sibling alias
	// `b` — b's own header was copied before the freeze and stays independently mutable, and mutating through
	// b is still visible through the now-"frozen" a, since both still point at the same underlying storage.
	expectRun(t, `a := [1, 2, 3]; b := a; a = a.freeze_shallow(); out = is_immutable(b)`, nil, false)
	expectRun(t, `a := [1, 2, 3]; b := a; a = a.freeze_shallow(); b[0] = 99; out = a[0]`, nil, 99)

	// copy_shallow().freeze_shallow() composes to a "shallow freeze", which therefore needs no third name:
	// top level detached and frozen, nested structure still shared with (and mutable through) the source.
	expectRun(t, `a := [[1, 2], [3, 4]]; f := a.copy_shallow().freeze_shallow(); out = is_immutable(f)`, nil, true)
	expectError(t, `a := [[1, 2], [3, 4]]; f := a.copy_shallow().freeze_shallow(); f[0] = [9, 9]`, nil,
		"not_assignable")
	expectRun(t, `a := [[1, 2], [3, 4]]; f := a.copy_shallow().freeze_shallow(); f[0][0] = 99; out = a[0][0]`,
		nil, 99)

	// bytes/runes/dict: same shape
	expectRun(t, `b := bytes("abc"); f := b.freeze(); b[0] = 'X'; out = f`, nil, []byte("abc"))
	expectError(t, `f := bytes("abc").freeze(); f[0] = 'X'`, nil, "not_assignable")
	expectRun(t, `r := runes("abc"); f := r.freeze(); r[0] = 'X'; out = f`, nil, []rune("abc"))
	expectRun(t, `d := dict({a: [1, 2]}); f := d.freeze(); d["a"][0] = 99; out = f["a"][0]`, nil, 1)
	expectError(t, `f := dict({}).freeze(); f["a"] = 1`, nil, "not_assignable")

	// error: freeze() deep-copies and freezes the payload too, without affecting the source's own payload
	expectRun(t, `e := error([1, 2, 3]); f := e.freeze(); p := f.value(); out = is_immutable(p)`, nil, true)
	expectRun(t, `e := error([1, 2, 3]); f := e.freeze(); p := e.value(); p[0] = 77; out = f.value()[0]`, nil, 1)

	// arity errors, mirroring copy()'s
	expectError(t, `[1, 2, 3].freeze(1)`, nil, "wrong_num_arguments")
	expectError(t, `[1, 2, 3].freeze_shallow(1)`, nil, "wrong_num_arguments")
	expectError(t, `dict({}).freeze(1)`, nil, "wrong_num_arguments")
	expectError(t, `bytes("x").freeze_shallow(1)`, nil, "invalid_method") // no twin on this type
	expectError(t, `runes("x").freeze(1)`, nil, "wrong_num_arguments")
	expectError(t, `error("x").freeze_shallow(1)`, nil, "invalid_method")
	expectError(t, `(5).freeze(1)`, nil, "wrong_num_arguments")

	// record has no member surface (docs/reference/types/record.md) — freeze/freeze_shallow have no member-call form
	// on it, same as copy()/copy_shallow(); see TestBuiltinFunctionFreeze/TestBuiltinFunctionFreezeShallow for
	// record's free-function path.
	expectError(t, `{}.freeze()`, nil, "type record has no method freeze")
	expectError(t, `{}.freeze_shallow()`, nil, "type record has no method freeze_shallow")
}

// TestSliceCopyByDefault checks that the `a[i:j]` operator and its member spelling `.slice(start, end)` both
// produce an independently-owned copy — mutating through either side does not affect the other, matching
// copy()'s convention exactly (including that the result is always mutable, regardless of the source's
// mutability). slice_view() is the explicit opt-in for sharing.
func TestSliceCopyByDefault(t *testing.T) {
	// a[i:j] operator: does not share storage
	expectRun(t, `a := [1, 2, 3, 4, 5]; b := a[1:3]; b[0] = 99; out = a[1]`, nil, 2)
	expectRun(t, `a := [1, 2, 3, 4, 5]; b := a[1:3]; a[1] = 99; out = b[0]`, nil, 2)
	expectRun(t, `b := bytes("hello")[1:3]; b[0] = 'X'; out = bytes("hello")[1:3]`, nil, []byte("el"))
	expectRun(t, `s := bytes("hello"); b := s[1:3]; s[1] = 'X'; out = b`, nil, []byte("el"))
	expectRun(t, `s := runes("hello"); r := s[1:3]; s[1] = 'X'; out = r`, nil, []rune("el"))

	// .slice(start, end): same operation, member spelling, same copying behavior
	expectRun(t, `a := [1, 2, 3, 4, 5]; b := a.slice(1, 3); b[0] = 99; out = a[1]`, nil, 2)
	expectRun(t, `out = [1, 2, 3, 4, 5].slice(1, 3) == [1, 2, 3, 4, 5][1:3]`, nil, true)
	expectRun(t, `out = [1, 2, 3].slice()`, nil, ARR{1, 2, 3})
	expectRun(t, `out = [1, 2, 3, 4].slice(2)`, nil, ARR{3, 4})
	expectRun(t, `out = [1, 2, 3, 4].slice(0, 2)`, nil, ARR{1, 2})
	expectRun(t, `out = bytes("hello").slice(1, 3)`, nil, []byte("el"))
	expectRun(t, `out = runes("hello").slice(1, 3)`, nil, []rune("el"))
	expectError(t, `[1, 2, 3].slice(0, 1, 2)`, nil, "wrong_num_arguments")
	expectError(t, `[1, 2, 3].slice("x")`, nil, "invalid_argument_type")

	// result is always mutable, regardless of source mutability — same convention as copy()
	expectRun(t, `out = type_name(freeze_shallow([1, 2, 3])[1:3])`, nil, "array")
	expectRun(t, `out = type_name(freeze_shallow([1, 2, 3]).slice(1, 3))`, nil, "array")

	// slice results are real copies, never views
	expectRun(t, `out = is_view([1, 2, 3][1:2])`, nil, false)
	expectRun(t, `out = is_view([1, 2, 3].slice(1, 2))`, nil, false)

	// slice_view() is the explicit opt-in for sharing
	expectRun(t, `a := [1, 2, 3, 4, 5]; b := a.slice_view(1, 3); b[0] = 99; out = a[1]`, nil, 99)
}

func TestBuiltinFunctionMin(t *testing.T) {
	expectError(t, `min()`, nil, "wrong_num_arguments") // a zero-argument selection has no answer
	expectRun(t, `out = min(5)`, nil, 5)
	expectRun(t, `out = min(undefined)`, nil, core.Undefined)
	expectRun(t, `out = min(3, 1, 2)`, nil, 1)
	expectRun(t, `out = min(3.5, 1, 2)`, nil, 1)
	expectRun(t, `out = min("banana", "apple", "cherry")`, nil, "apple")
	expectError(t, `min([]...)`, nil, "wrong_num_arguments") // an empty spread leaves nothing to select among
	expectRun(t, `out = min([7]...)`, nil, 7)
	expectRun(t, `out = min([3, 1, 2]...)`, nil, 1)
	expectRun(t, `out = min([3, 1, 2]...) == [3, 1, 2].min()`, nil, true)
	expectError(t, `min([1], [2])`, nil, "invalid_binary_operator")
}

func TestBuiltinFunctionMax(t *testing.T) {
	expectError(t, `max()`, nil, "wrong_num_arguments")
	expectRun(t, `out = max(5)`, nil, 5)
	expectRun(t, `out = max(undefined)`, nil, core.Undefined)
	expectRun(t, `out = max(3, 1, 2)`, nil, 3)
	expectRun(t, `out = max(3.5, 1, 2)`, nil, 3.5)
	expectRun(t, `out = max("banana", "apple", "cherry")`, nil, "cherry")
	expectError(t, `max([]...)`, nil, "wrong_num_arguments")
	expectRun(t, `out = max([7]...)`, nil, 7)
	expectRun(t, `out = max([3, 1, 2]...)`, nil, 3)
	expectRun(t, `out = max([3, 1, 2]...) == [3, 1, 2].max()`, nil, true)
	expectError(t, `max([1], [2])`, nil, "invalid_binary_operator")
}

// TestBuiltinFunctionMinMaxSpreadEquality checks that min(x...) == x.min() and max(x...) == x.max() hold across
// every container type that has a .min()/.max() member function (array, bytes, runes), for the corner cases where
// the two call paths could plausibly diverge: empty (0 args after spread), singleton (1 arg, no comparison
// performed), and multiple elements with duplicates/unsorted/negative values. Only array spreads directly
// ("..." only accepts array at the VM level); bytes/runes go through .array() first.
func TestBuiltinFunctionMinMaxSpreadEquality(t *testing.T) {
	cases := []string{
		`[7]`,
		`[3, 1, 4, 1, 5, -9, 2, 6]`,
	}
	// both forms raise on the empty case, for their own reasons: spreading an empty array leaves min()
	// nothing to select among, and an empty receiver has no minimum. The member's trailing default is the
	// only rescue, and only the member has one.
	expectError(t, `a := []; out = min(a...)`, nil, "wrong_num_arguments")
	expectError(t, `a := []; out = a.min()`, nil, "invalid_value: (min) empty sequence")
	expectRun(t, `a := []; out = a.min(0)`, nil, 0)
	for _, c := range cases {
		expectRun(t, fmt.Sprintf(`a := %s; out = min(a...) == a.min()`, c), nil, true)
		expectRun(t, fmt.Sprintf(`a := %s; out = max(a...) == a.max()`, c), nil, true)
	}

	byteCases := []string{
		`bytes("x")`,
		`bytes("banana")`,
	}
	expectError(t, `b := bytes(); out = min(b.array()...)`, nil, "wrong_num_arguments")
	for _, c := range byteCases {
		expectRun(t, fmt.Sprintf(`b := %s; out = min(b.array()...) == b.min()`, c), nil, true)
		expectRun(t, fmt.Sprintf(`b := %s; out = max(b.array()...) == b.max()`, c), nil, true)
	}

	runeCases := []string{
		`u"x"`,
		`u"héllo wörld"`,
	}
	expectError(t, `r := runes(); out = min(r.array()...)`, nil, "wrong_num_arguments")
	for _, c := range runeCases {
		expectRun(t, fmt.Sprintf(`r := %s; out = min(r.array()...) == r.min()`, c), nil, true)
		expectRun(t, fmt.Sprintf(`r := %s; out = max(r.array()...) == r.max()`, c), nil, true)
	}
}

func TestBuiltinFunctionInt(t *testing.T) {
	expectRun(t, `out = int(1)`, nil, 1)
	expectRun(t, `out = int(1.8)`, nil, 1)
	expectRun(t, `out = int("-522")`, nil, -522)
	expectRun(t, `out = int(true)`, nil, 1)
	expectRun(t, `out = int(false)`, nil, 0)
	expectRun(t, `out = int('8')`, nil, 56)
	expectError(t, `out = int([1])`, nil, "conversion: cannot convert array to int: no conversion exists")
	expectError(t, `out = int({a: 1})`, nil, "conversion: cannot convert record to int: no conversion exists")
	expectError(t, `out = int([1], 0)`, nil, "wrong_num_arguments: (int) expected ([x]), got 2 arguments") // no free default form
	expectRun(t, `out = int(time(1))`, nil, 1)
	expectError(t, `out = int(undefined)`, nil, "conversion: cannot convert undefined to int: value is missing")
	expectError(t, `out = int("-522", 1)`, nil, "wrong_num_arguments") // no free default form
	expectRun(t, `out = "-522".int(1)`, nil, -522)                     // the member default is the fallible-conversion spelling
	expectRun(t, `out = "nope".int(1)`, nil, 1)
	expectRun(t, `out = undefined.int(1)`, nil, 1)     // the undefined rescue member
	expectRun(t, `out = undefined.int(1.8)`, nil, 1.8) // the default is an explicit opt-out, not type-checked
	expectRun(t, `out = undefined.int(undefined)`, nil, core.Undefined)
}

func TestBuiltinFunctionString(t *testing.T) {
	expectRun(t, `out = string(1)`, nil, "1")
	expectRun(t, `out = string(1.8)`, nil, "1.8")
	expectRun(t, `out = string("-522")`, nil, "-522")
	expectRun(t, `out = string(true)`, nil, "true")
	expectRun(t, `out = string(false)`, nil, "false")
	expectRun(t, `out = string('8')`, nil, "8")
	expectRun(t, `out = string([100, 101, 102])`, nil, "def")
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = string(e)`, nil, "\xff")
	// .string() is a conversion, not the render: no text content -> raise; format() renders
	expectError(t, `out = string({b: "foo"})`, nil, "conversion: cannot convert record to string: no conversion exists")
	expectRun(t, `out = format({b: "foo"})`, nil, `{"b": "foo"}`)
	expectError(t, `out = string(undefined)`, nil, "value is missing")
	// string(x, n) is the count form (there is no free default): convert, then repeat the content
	expectRun(t, `out = string("ab", 2)`, nil, "abab")
	expectRun(t, `out = string('x', 3)`, nil, "xxx")
	expectRun(t, `out = string(65, 2)`, nil, "6565")
	expectRun(t, `out = string("ab", 0)`, nil, "")
	expectError(t, `out = string(1, "x")`, nil, "expects type int") // the second slot is a count now
	expectError(t, `out = string(1, -1)`, nil, "repeat count must be non-negative")
	expectError(t, `out = string(undefined, "-522")`, nil, "value is missing")
	// the maybe-missing rescue is the member's: undefined carries the conversion members, default-mandatory
	expectRun(t, `out = undefined.string("-522")`, nil, "-522")
	expectError(t, `out = undefined.string()`, nil, "value is missing")
}

func TestBuiltinFunctionFloat(t *testing.T) {
	expectRun(t, `out = float(1)`, nil, 1.0)
	expectRun(t, `out = float(1.8)`, nil, 1.8)
	expectRun(t, `out = float("-52.2")`, nil, -52.2)
	expectError(t, `out = float(true)`, nil, "conversion: cannot convert bool to float: no conversion exists")
	expectError(t, `out = float('8')`, nil, "conversion: cannot convert rune to float: no conversion exists")
	expectRun(t, `out = float(true.int())`, nil, 1.0) // int is the gateway
	expectError(t, `out = float([1,8.1,true,3])`, nil, "no conversion exists")
	expectError(t, `out = float({a: 1, b: "foo"})`, nil, "no conversion exists")
	expectError(t, `out = float(undefined)`, nil, "value is missing")
	expectError(t, `out = float("-52.2", 1.8)`, nil, "wrong_num_arguments") // no free default form
	expectRun(t, `out = "-52.2".float(1.8)`, nil, -52.2)
	expectRun(t, `out = undefined.float(1.8)`, nil, 1.8)         // the undefined rescue member
	expectRun(t, `out = undefined.float("-52.2")`, nil, "-52.2") // the default is an explicit opt-out, not type-checked
	expectRun(t, `out = undefined.float(undefined)`, nil, core.Undefined)
}

func TestBuiltinFunctionRune(t *testing.T) {
	expectRun(t, `out = rune(56)`, nil, '8')
	expectError(t, `out = rune(1.8)`, nil, "conversion: cannot convert float to rune: no conversion exists")
	expectError(t, `out = rune("-52.2")`, nil, "conversion: cannot convert string to rune: no conversion exists")
	expectError(t, `out = rune(true)`, nil, "no conversion exists")
	expectRun(t, `out = rune('8')`, nil, '8')
	expectError(t, `out = rune([1,8.1,true,3])`, nil, "no conversion exists")
	expectError(t, `out = rune({a: 1, b: "foo"})`, nil, "no conversion exists")
	expectError(t, `out = rune(undefined)`, nil, "value is missing")
	expectError(t, `out = rune(56, 'a')`, nil, "wrong_num_arguments") // no free default form
	expectRun(t, `out = (56).rune('a')`, nil, '8')
	expectRun(t, `out = undefined.rune('8')`, nil, '8') // the undefined rescue member
	expectRun(t, `out = undefined.rune(56)`, nil, 56)
	expectRun(t, `out = undefined.rune(undefined)`, nil, core.Undefined)
}

func TestBuiltinFunctionBool(t *testing.T) {
	// bool(x) is the CONVERSION — a numeric zero check or a text parse — not
	// truthiness; truthiness is is_true(x) / !!x, which covers every type
	expectRun(t, `out = bool(1)`, nil, true)                                           // non-zero integer
	expectRun(t, `out = bool(0)`, nil, false)                                          // zero
	expectRun(t, `out = bool(1.8)`, nil, true)                                         // zero check on floats too
	expectRun(t, `out = bool(0.0)`, nil, false)                                        // 0.0 is zero
	expectRun(t, `out = bool("false")`, nil, false)                                    // parsed boolean literal
	expectRun(t, `out = bool("true")`, nil, true)                                      // parsed boolean literal
	expectError(t, `out = bool("")`, nil, "conversion: cannot convert string to bool") // not a boolean literal
	expectRun(t, `out = bool(true)`, nil, true)
	expectRun(t, `out = bool(false)`, nil, false)
	expectError(t, `out = bool('8')`, nil, "no conversion exists")     // int is the gateway
	expectError(t, `out = bool(rune(0))`, nil, "no conversion exists") // int is the gateway
	expectError(t, `out = bool([1])`, nil, "no conversion exists")     // truthiness is is_true([1])
	expectError(t, `out = bool({})`, nil, "no conversion exists")
	expectError(t, `out = bool(undefined)`, nil, "value is missing")
	expectError(t, `out = bool(undefined, false)`, nil, "wrong_num_arguments") // no free default form
	expectRun(t, `out = undefined.bool(false)`, nil, false)                    // the undefined rescue member
}

func TestBuiltinFunctionBytes(t *testing.T) {
	// bytes(int) raises: bytes plays a double role (ASCII text vs memory chunk), so an int is ambiguous --
	// spell the octet (bytes(b'\x01')) or the text (bytes("1")); the sizing form is gone
	expectError(t, `out = bytes(1)`, nil, "conversion: cannot convert int to bytes: no conversion exists")
	expectError(t, `out = bytes(1.8)`, nil, "conversion: cannot convert float to bytes: no conversion exists")
	expectRun(t, `out = bytes("-522")`, nil, []byte{'-', '5', '2', '2'})
	expectError(t, `out = bytes(true)`, nil, "no conversion exists")
	expectError(t, `out = bytes(false)`, nil, "no conversion exists")
	expectRun(t, `out = bytes(b'\x07')`, nil, []byte{7}) // a byte is one octet
	expectRun(t, `out = bytes('8')`, nil, []byte{'8'})   // a rune converts as its UTF-8 encoding: the free form calls '8'.bytes()
	expectRun(t, `out = bytes('\u00e9')`, nil, []byte{0xC3, 0xA9})
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = bytes(e)`, nil, []byte{0xff}) // an escape's encoding is its octet
	expectRun(t, `out = bytes([1])`, nil, []byte{1})
	expectError(t, `out = bytes({a: 1})`, nil, "no conversion exists")
	expectError(t, `out = bytes(undefined)`, nil, "value is missing")
	// bytes(x, n) is the count form (there is no free default): convert, then repeat the content
	expectRun(t, `out = bytes(b'\x00', 3)`, nil, []byte{0, 0, 0}) // the old sizing spelling, with the fill explicit
	expectRun(t, `out = bytes("ab", 2)`, nil, []byte{'a', 'b', 'a', 'b'})
	expectError(t, `out = bytes("-522", ['8'])`, nil, "expects type int")
	expectError(t, `out = bytes(undefined, "-522")`, nil, "value is missing")
	expectRun(t, `out = undefined.bytes(b"x")`, nil, []byte{'x'}) // the undefined rescue member
}

func TestBuiltinFunctionIs(t *testing.T) {
	expectRun(t, `out = is_error(error(1))`, nil, true)
	expectRun(t, `out = is_error(1)`, nil, false)

	expectRun(t, `out = is_undefined(undefined)`, nil, true)
	expectRun(t, `out = is_undefined(error(1))`, nil, false)

	// is_function
	expectRun(t, `out = is_function(1)`, nil, false)
	expectRun(t, `out = is_function(func() {})`, nil, true)
	expectRun(t, `out = is_function(func(x) { return x })`, nil, true)
	expectRun(t, `out = is_function(len)`, nil, true)                                               // builtin function
	expectRun(t, `a := func(x) { return func() { return x } }; out = is_function(a)`, nil, true)    // function
	expectRun(t, `a := func(x) { return func() { return x } }; out = is_function(a(5))`, nil, true) // closure
	expectRun(t, `out = is_function("ab".upper)`, nil, true)                                        // bound member
	expectRun(t, `out = is_function(import("math").cbrt)`, nil, true)                               // module function
	expectRun(t, `out = is_function(f)`,
		Opts().Symbol("f", core.NewBuiltinClosureValue("f", core.SignatureOf(0, false),
			func(core.VM, []core.Value) (core.Value, error) { return core.Undefined, nil })).Skip2ndPass(),
		true) // builtin closure

	expectRun(t, `out = is_function(x)`,
		Opts().Symbol("x", kavun.MustValueOf([]string{"foo", "bar"})).Skip2ndPass(),
		false) // user object

	// is_callable
	expectRun(t, `out = is_callable(1)`, nil, false)
	expectRun(t, `out = is_callable(func() {})`, nil, true)
	expectRun(t, `out = is_callable(func(x) { return x })`, nil, true)
	expectRun(t, `out = is_callable(len)`, nil, true)                                               // builtin function
	expectRun(t, `a := func(x) { return func() { return x } }; out = is_callable(a)`, nil, true)    // function
	expectRun(t, `a := func(x) { return func() { return x } }; out = is_callable(a(5))`, nil, true) // closure

	expectRun(t, `out = is_callable(x)`,
		Opts().Symbol("x", kavun.MustValueOf([]string{"foo", "bar"})).Skip2ndPass(), false) // user object
}

func TestBuiltinFunctionTypeName(t *testing.T) {
	expectRun(t, `out = type_name(1)`, nil, "int")
	expectRun(t, `out = type_name(1.1)`, nil, "float")
	expectRun(t, `out = type_name("a")`, nil, "string")
	expectRun(t, `out = type_name([1,2,3])`, nil, "array")
	expectRun(t, `out = type_name({k:1})`, nil, "record")
	expectRun(t, `out = type_name('a')`, nil, "rune")
	expectRun(t, `out = type_name(true)`, nil, "bool")
	expectRun(t, `out = type_name(false)`, nil, "bool")
	expectRun(t, `out = type_name(bytes(b'\x01'))`, nil, "bytes")
	expectRun(t, `out = type_name(undefined)`, nil, "undefined")
	expectRun(t, `out = type_name(error("err"))`, nil, "error")
	// classification names types: all three function kinds answer "function";
	// the kind/arity detail lives in the render (format(), f-strings)
	expectRun(t, `out = type_name(func() {})`, nil, "function")
	expectRun(t, `a := func(x) { return func() { return x } }; out = type_name(a(5))`, nil, "function") // closure
	expectRun(t, `out = type_name(len)`, nil, "function")                                               // builtin
	// an anonymous function is shown by its location, which the 2nd pass (the script as a module) moves
	expectRun(t, `out = format(func() {})`, Opts().Skip2ndPass(), "<compiled-function:anonymous@test:1:14/0>")
	expectRun(t, `out = format(len)`, nil, "<builtin-function:len/1>")
	// the declared arity is the fewest arguments the body accepts: min/max select among one or more, range has an
	// empty form and a components form, error needs a payload
	expectRun(t, `out = format(min)`, nil, "<builtin-function:min/1+>")
	expectRun(t, `out = format(max)`, nil, "<builtin-function:max/1+>")
	expectRun(t, `out = format(range)`, nil, "<builtin-function:range/0+>")
	expectRun(t, `out = format(error)`, nil, "<builtin-function:error/1+>")
	expectError(t, `out = min()`, nil, "(min) expected (first, ...rest), got 0 arguments")
	expectError(t, `out = max()`, nil, "(max) expected (first, ...rest), got 0 arguments")
	expectRun(t, `out = format(range())`, nil, "range(0, 0)")
	expectError(t, `out = error()`, nil, "(error) expected (payload[, fatal]), got 0 arguments")
	expectRun(t, `g := func(a, b) { return a }; out = f"{g}"`, nil, "<compiled-function:g/2>")
	expectRun(t, `g := func(a, b) { return a }; out = g.format()`, nil, "<compiled-function:g/2>")
	// a variadic script function renders its fixed parameters and "+" ("N or more"): the rest slot is not counted
	expectRun(t, `g := func(a, ...b) { return a }; out = format(g)`, nil, "<compiled-function:g/1+>")
	expectRun(t, `g := func(...a) { return a }; out = format(g)`, nil, "<compiled-function:g/0+>")
	expectRun(t, `g := func(a, b, ...c) { return a }; out = f"{g}"`, nil, "<compiled-function:g/2+>")
}

// TestScriptFunctionArity pins the Go API's view of a script function: Arity() is the count of fixed parameters
// and IsVariadic() says it accepts more — the pair every callable answers, so `func(a, b, ...c)` is (2, true).
func TestScriptFunctionArity(t *testing.T) {
	for _, c := range []struct {
		src      string
		arity    int
		variadic bool
	}{
		{`func() {}`, 0, false},
		{`func(a, b) {}`, 2, false},
		{`func(a, ...b) {}`, 1, true},
		{`func(a, b, ...c) {}`, 2, true},
		{`func(...a) {}`, 0, true},
	} {
		s := kavun.NewScript([]byte("f = "+c.src), "f")
		compiled, err := s.Compile()
		require.NoError(t, err)
		require.NoError(t, compiled.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
		f, err := compiled.Get("f")
		require.NoError(t, err)
		require.Equal(t, c.arity, f.Arity(), c.src)
		require.Equal(t, c.variadic, f.IsVariadic(), c.src)
	}
}

func TestBuiltinFunctionFormat(t *testing.T) {
	// --- argument validation ---
	expectError(t, `format()`, nil, "wrong_num_arguments: (format) expected (x) | (template, args), got 0 arguments")
	expectRun(t, `out = format("x")`, nil, "x") // format(x) renders any value — a template with nothing to fill is its own rendering
	expectRun(t, `out = format(5)`, nil, "5")
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = f"{e:c}"`, nil, "\xff") // the c rendering of an escape is its octet
	expectRun(t, `out = f"{0xDCFF:c}"`, nil, "\xff")
	expectError(t, `out = f"{0xD800:c}"`, nil, "unsupported_format_spec") // a surrogate has no character: raise, never U+FFFD
	expectError(t, `out = f"{0xD800:q}"`, nil, "unsupported_format_spec") // q refuses what c refuses
	// an escape's q render is its literal spelling, never U+FFFD
	expectRun(t, `out = f"{0xDCFF:q}"`, nil, `'\udcff'`)
	expectRun(t, `s := b"a\xffb".string(); e := s[1]; out = f"{e:q}"`, nil, `'\udcff'`)
	expectRun(t, `out = f"{0xFF:q}"`, nil, `'ÿ'`)
	expectError(t, `out = f"{-1:q}"`, nil, "unsupported_format_spec")
	expectError(t, `out = f"{0x110000:q}"`, nil, "unsupported_format_spec")
	expectRun(t, `out = format({a: 1})`, nil, `{"a": 1}`)
	expectRun(t, `out = format(undefined)`, nil, "undefined")
	expectRun(t, `out = [1, 2].map(format)`, nil, ARR{"1", "2"}) // the render's callable form
	expectError(t, `format("x", [], [])`, nil, "wrong_num_arguments: (format) expected (x) | (template, args), got 3 arguments")
	expectError(t, `format(1, [])`, nil, "invalid_argument_type: (format) argument template expects type string, got int")
	expectError(t, `format(1.0, [])`, nil, "invalid_argument_type: (format) argument template expects type string, got float")
	expectError(t, `format(undefined, [])`, nil, "invalid_argument_type: (format) argument template expects type string, got undefined")
	expectError(t, `format("x", 1)`, nil, "invalid_argument_type: (format) argument args expects type array, dict, or record, got int")
	expectError(t, `format("x", "y")`, nil, "invalid_argument_type: (format) argument args expects type array, dict, or record, got string")
	expectError(t, `format("x", undefined)`, nil, "invalid_argument_type: (format) argument args expects type array, dict, or record, got undefined")

	// --- pure literal templates (no placeholders) accept any args container ---
	expectRun(t, `out = format("", [])`, nil, "")
	expectRun(t, `out = format("", {})`, nil, "")
	expectRun(t, `out = format("hello", [])`, nil, "hello")
	expectRun(t, `out = format("hello", {})`, nil, "hello")

	// --- {{ and }} brace escapes ---
	expectRun(t, `out = format("a {{ b }} c", [])`, nil, "a { b } c")
	expectRun(t, `out = format("{{}}", [])`, nil, "{}")
	expectRun(t, `out = format("set = {{ {x} }}", {x: 1})`, nil, "set = { 1 }")

	// --- examples from docs/format_function.md ---
	expectRun(t, `out = format("hello {x} from {y}!", {x: "kavun", y: "Kherson"})`, nil, "hello kavun from Kherson!")
	expectRun(t, `out = format("hello {0} from {1}!", ["kavun", "Kherson"])`, nil, "hello kavun from Kherson!")
	expectRun(t, `out = format("pi = {x:.3f}", {x: 3.14159})`, nil, "pi = 3.142")
	expectRun(t, `out = format("n = {x:{fmt}}", {x: 42, fmt: "05d"})`, nil, "n = 00042")
	expectRun(t, `out = format("{x:{fmt}}", {x: 42, fmt: "05d"})`, nil, "00042")
	expectRun(t, `out = format("{0:{1}}", [42, "05d"])`, nil, "00042")

	// --- examples from docs/reference/builtins.md ---
	expectRun(t, `out = format("hello {x} from {y}!", {x: "kavun", y: "Kherson"})`, nil, "hello kavun from Kherson!")
	expectRun(t, `out = format("hello {0} from {1}!", ["kavun", "Kherson"])`, nil, "hello kavun from Kherson!")
	expectRun(t, `out = format("pi = {x:.3f}", {x: 3.14159})`, nil, "pi = 3.142")
	expectRun(t, `out = format("n = {x:{fmt}}", {x: 42, fmt: "05d"})`, nil, "n = 00042")

	// --- dict and record behave identically for named lookup ---
	expectRun(t, `out = format("hi {x}", dict({x: "world"}))`, nil, "hi world")
	expectRun(t, `out = format("hi {x}", {x: "world"})`, nil, "hi world")

	// --- repeated placeholders, multi-segment templates ---
	expectRun(t, `out = format("{0}-{1}-{0}", ["a", "b"])`, nil, "a-b-a")
	expectRun(t, `out = format("{a}+{b}={a}+{b}", {a: 1, b: 2})`, nil, "1+2=1+2")

	// --- literal fspec variants ---
	expectRun(t, `out = format("{x:>5}", {x: "hi"})`, nil, "   hi")
	expectRun(t, `out = format("{x:*^7}", {x: "hi"})`, nil, "**hi***")

	// --- "Mode is determined by args type" mismatch errors ---
	expectError(t, `format("{x}", [1, 2])`, nil, "invalid_argument_type: (format) argument args expects type dict or record, got array")
	expectError(t, `format("{0}", {a: 1})`, nil, "invalid_argument_type: (format) argument args expects type array, got record")
	expectError(t, `format("{0}", dict({a: 1}))`, nil, "invalid_argument_type: (format) argument args expects type array, got dict")

	// --- "Mixing named and indexed placeholders is an error" ---
	expectError(t, `format("{0} and {x}", [])`, nil, "unsupported_format_spec: (format) cannot mix named and indexed placeholders at offset 8")
	expectError(t, `format("{x} and {0}", {})`, nil, "unsupported_format_spec: (format) cannot mix named and indexed placeholders at offset 8")

	// --- template syntax errors ---
	expectError(t, `format("a }", [])`, nil, "unsupported_format_spec: (format) unmatched '}' at offset 2 (use '}}' for a literal '}')")
	expectError(t, `format("{}", [])`, nil, "unsupported_format_spec: (format) empty placeholder '{}' at offset 0 (auto-numbering is not supported)")
	expectError(t, `format("{x", {})`, nil, "unsupported_format_spec: (format) unterminated placeholder starting at offset 0")
	expectError(t, `format("{1bad}", {})`, nil, `unsupported_format_spec: (format) invalid placeholder "1bad" at offset 0`)
	expectError(t, `format("{x+1}", {})`, nil, `unsupported_format_spec: (format) invalid placeholder "x+1" at offset 0`)
	expectError(t, `format("{ x }", {})`, nil, `unsupported_format_spec: (format) invalid placeholder " x " at offset 0`)

	// --- spec parse error in literal spec ---
	expectError(t, `format("{x:zzz}", {x: 1})`, nil, `unsupported_format_spec: (format) trailing characters "zz" in "zzz"`)

	// --- nested-{ref} restrictions ---
	expectError(t, `format("{x:>{w}}", {x: 1, w: 5})`, nil, "unsupported_format_spec: (format) '{ref}' inside a format spec must stand alone (offset 4)")
	expectError(t, `format("{x:{a}{b}}", {x: 1, a: "0", b: "5d"})`, nil, "unsupported_format_spec: (format) '{ref}' inside a format spec must stand alone (offset 6)")
	expectError(t, `format("{x:{}}", {x: 1})`, nil, "unsupported_format_spec: (format) empty '{}' inside format spec at offset 3")

	// --- runtime lookup errors ---
	expectError(t, `format("{x}", {})`, nil, `invalid_value: format: missing key "x"`)
	expectError(t, `format("{0}", [])`, nil, "index_out_of_bounds: (format) 0 out of range [0, 0]")
	expectError(t, `format("{2}", ["a", "b"])`, nil, "index_out_of_bounds: (format) 2 out of range [0, 2]")

	// --- spec-by-reference runtime errors ---
	expectError(t, `format("{x:{fmt}}", {x: 1})`, nil, `invalid_value: format: missing spec ref key "fmt"`)
	expectError(t, `format("{0:{1}}", [1])`, nil, "index_out_of_bounds: (format spec ref) 1 out of range [0, 1]")
	expectError(t, `format("{x:{fmt}}", {x: 1, fmt: 2})`, nil, "invalid_argument_type: (format) argument spec ref expects type string, runes or bytes, got int")
	expectError(t, `format("{x:{fmt}}", {x: 1, fmt: '>'})`, nil, "invalid_argument_type: (format) argument spec ref expects type string, runes or bytes, got rune")
	expectRun(t, `out = format("{x:{fmt}}", {x: 1, fmt: u">3"})`, nil, "  1")
	expectRun(t, `out = format("{x:{fmt}}", {x: 1, fmt: b">3"})`, nil, "  1")
	expectError(t, `format("{x:{fmt}}", {x: 1, fmt: "zzz"})`, nil, `unsupported_format_spec: (format) trailing characters "zz" in "zzz"`)

	// --- type's Format method rejects an unsupported spec ---
	expectError(t, `format("{x:.2f}", {x: "hi"})`, nil, `unsupported_format_spec: type string does not support format spec ".2f"`)
}

// TestBuiltinFunctionDelete checks the free remove() builtin — record has no member surface
// (docs/reference/types/record.md), so remove() is the only way to remove a key from a record. remove() is pure: it
// never mutates the receiver, works regardless of the receiver's mutability, and requires reassignment to see its
// effect on the caller's own variable, same as every other member/builtin in this language. See
// TestBuiltinFunctionDeleteInPlace for the mutating twin.
func TestBuiltinFunctionDelete(t *testing.T) {
	expectError(t, `remove()`, nil, "wrong_num_arguments: (remove) expected (obj, key), got 0 arguments")
	expectError(t, `remove(1)`, nil, "wrong_num_arguments: (remove) expected (obj, key), got 1 argument")
	expectError(t, `remove(1, 2, 3)`, nil, "wrong_num_arguments: (remove) expected (obj, key), got 3 arguments")
	expectError(t, `remove({}, "", 3)`, nil, "wrong_num_arguments: (remove) expected (obj, key), got 3 arguments")
	expectError(t, `remove(1, 1)`, nil, `not_deletable: type int does not support delete`)
	expectError(t, `remove(1.0, 1)`, nil, `not_deletable: type float does not support delete`)
	expectError(t, `remove("str", 1)`, nil, `not_deletable: type string does not support delete`)
	expectError(t, `remove(bytes("str"), 1)`, nil, `not_deletable: type bytes does not support delete`)
	expectError(t, `remove(error("err"), 1)`, nil, `not_deletable: type error does not support delete`)
	expectError(t, `remove(true, 1)`, nil, `not_deletable: type bool does not support delete`)
	expectError(t, `remove(rune('c'), 1)`, nil, `not_deletable: type rune does not support delete`)
	expectError(t, `remove(undefined, 1)`, nil, `not_deletable: type undefined does not support delete`)
	expectError(t, `remove(time(1257894000), 1)`, nil, `not_deletable: type time does not support delete`)
	expectError(t, `remove(freeze_shallow([]), "")`, nil, `not_deletable: type immutable-array does not support delete`)
	expectError(t, `remove([], "")`, nil, `not_deletable: type array does not support delete`)
	expectError(t, `remove({}, undefined)`, nil, `invalid_index_type: (delete key) expected string, got undefined`)

	// pure: works on an immutable record/dict too, since nothing is mutated
	expectRun(t, `out = remove(freeze_shallow({a: 1}), "a")`, nil, MAP{})

	expectRun(t, `out = remove({}, "")`, nil, MAP{})
	expectRun(t, `out = {key1: 1}; out = remove(out, "key1")`, nil, MAP{})
	expectRun(t, `out = {key1: 1, key2: "2"}; out = remove(out, "key1")`, nil, MAP{"key2": "2"})
	expectRun(t, `out = dict({key1: 1}); out = remove(out, "key1")`, nil, MAP{})
	expectRun(t, `out = dict({key1: 1, key2: "2"}); out = remove(out, "key1")`, nil, MAP{"key2": "2"})
	expectRun(t, `out = [1, "2", {a: "b", c: 10}]; out[2] = remove(out[2], "c")`, nil, ARR{1, "2", MAP{"a": "b"}})

	// pure: the receiver itself is left untouched unless reassigned
	expectRun(t, `r := {key1: 1}; remove(r, "key1"); out = r`, nil, MAP{"key1": 1})
	expectRun(t, `d := dict({key1: 1}); remove(d, "key1"); out = d`, nil, MAP{"key1": 1})
}

// TestBuiltinFunctionDeleteInPlace checks the free remove_in_place() builtin — the mutating twin of pure
// remove(). Same arity/type-error surface as remove(), but mutates the
// receiver directly and rejects an immutable receiver (unlike the pure form).
func TestBuiltinFunctionDeleteInPlace(t *testing.T) {
	expectError(t, `remove_in_place()`, nil, "wrong_num_arguments: (remove_in_place) expected (obj, key), got 0 arguments")
	expectError(t, `remove_in_place(1, 1)`, nil, `not_deletable: type int does not support delete`)
	expectError(t, `remove_in_place([], "")`, nil, `not_deletable: type array does not support delete`)
	expectError(t, `remove_in_place({}, undefined)`, nil, `invalid_index_type: (delete key) expected string, got undefined`)
	expectError(t, `remove_in_place(freeze_shallow({}), "key")`, nil, `not_mutable: (remove_in_place) type immutable-record is immutable`)
	expectError(t, `remove_in_place(freeze_shallow(dict({})), "key")`, nil, `not_mutable: (remove_in_place) type immutable-dict is immutable`)

	expectRun(t, `out = remove_in_place({}, "")`, nil, MAP{})
	expectRun(t, `out = {key1: 1}; remove_in_place(out, "key1")`, nil, MAP{})
	expectRun(t, `out = {key1: 1, key2: "2"}; remove_in_place(out, "key1")`, nil, MAP{"key2": "2"})
	expectRun(t, `out = dict({key1: 1}); remove_in_place(out, "key1")`, nil, MAP{})
	expectRun(t, `out = [1, "2", {a: "b", c: 10}]; remove_in_place(out[2], "c")`, nil, ARR{1, "2", MAP{"a": "b"}})

	// mutates in place: no reassignment needed to see the effect
	expectRun(t, `r := {key1: 1}; remove_in_place(r, "key1"); out = r`, nil, MAP{})
	expectRun(t, `d := dict({key1: 1}); remove_in_place(d, "key1"); out = d`, nil, MAP{})
}

// TestBuiltinFunctionFreeze checks the free freeze() builtin — record's only way to be frozen, since record has no
// member surface (docs/reference/types/record.md). freeze() is pure: detaches first (deep copy), then marks the fresh
// clone immutable throughout, so the source and any pre-existing alias are unaffected. See
// TestBuiltinFunctionFreezeShallow for its shallow, no-detach twin.
func TestBuiltinFunctionFreeze(t *testing.T) {
	expectError(t, `freeze()`, nil, "wrong_num_arguments: (freeze) expected (x), got 0 arguments")
	expectError(t, `freeze(1, 2)`, nil, "wrong_num_arguments: (freeze) expected (x), got 2 arguments")

	// the new capability: record can now be frozen, deeply, via the free function
	expectRun(t, `out = is_immutable(freeze({a: 1}))`, nil, true)
	expectRun(t, `r := {a: 1}; freeze(r); out = is_immutable(r)`, nil, false)            // pure: source untouched
	expectRun(t, `r := {a: [1, 2]}; f := freeze(r); out = is_immutable(f.a)`, nil, true) // deep
	expectError(t, `f := freeze({a: 1}); f.a = 2`, nil, "not_assignable")

	// same shape as the member forms for types that already had them
	expectRun(t, `a := [1, 2, 3]; f := freeze(a); a[0] = 99; out = f`, nil, ARR{1, 2, 3})
	expectRun(t, `out = is_immutable(freeze(dict({a: 1})))`, nil, true)
	expectRun(t, `out = is_immutable(freeze(5))`, nil, true) // scalars already report immutable regardless; freeze is a no-op
	expectRun(t, `out = freeze(5)`, nil, 5)
	expectRun(t, `out = freeze("x")`, nil, "x")
}

// TestBuiltinFunctionFreezeShallow checks the free freeze_shallow() builtin — freeze()'s shallow, no-detach
// twin (renamed from freeze_in_place 2026-08-17: that name wrongly implied it mutates without reassignment,
// like concat_in_place/splice_in_place/remove_in_place do; it structurally can't, since `Immutable` lives on
// the `Value` header, not the shared body). It's genuinely pure — same as copy_shallow() — so, exactly like
// `x.freeze_shallow()`, the caller must reassign the result to see the effect on their own variable; a
// pre-existing sibling alias that never gets reassigned stays independently mutable, and mutating through it
// stays visible through the "frozen" variable too, since both still share the same body.
func TestBuiltinFunctionFreezeShallow(t *testing.T) {
	expectError(t, `freeze_shallow()`, nil, "wrong_num_arguments: (freeze_shallow) expected (x), got 0 arguments")
	expectError(t, `freeze_shallow(1, 2)`, nil, "wrong_num_arguments: (freeze_shallow) expected (x), got 2 arguments")

	// the new capability: record can now be frozen in place via the free function (requires reassignment,
	// same as the member-call form on every other type)
	expectRun(t, `r := {a: 1}; r = freeze_shallow(r); out = is_immutable(r)`, nil, true)
	expectError(t, `r := {a: 1}; r = freeze_shallow(r); r.a = 2`, nil, "not_assignable")

	// the documented danger, same as the member-call form: a pre-existing sibling alias is unaffected and its
	// mutations remain visible through the "frozen" variable too, since both still share the same body
	expectRun(t, `r := {a: 1}; s := r; r = freeze_shallow(r); out = is_immutable(s)`, nil, false)
	expectRun(t, `r := {a: 1}; s := r; r = freeze_shallow(r); s.a = 99; out = r.a`, nil, 99)

	expectRun(t, `a := [1, 2, 3]; a = freeze_shallow(a); out = is_immutable(a)`, nil, true)
	expectRun(t, `d := dict({a: 1}); d = freeze_shallow(d); out = is_immutable(d)`, nil, true)
	expectError(t, `freeze_shallow(5)`, nil, "invalid_argument_type: (freeze_shallow) argument first expects type array, dict, or record") // twins only where observable
}

// TestRetiredFreeBuiltins confirms append() and splice() are no free functions (splice is a member; append is no
// name at all — push and concat are the members): calling either as a free function is a compile-time error. copy()/copy_shallow()/remove()/remove_in_place() are free functions — record has no
// member surface, so they are its only spellings.
func TestRetiredFreeBuiltins(t *testing.T) {
	expectError(t, `out = append([1, 2, 3], 4)`, nil, "unresolved reference 'append'")
	expectError(t, `out = splice([1, 2, 3], 0)`, nil, "unresolved reference 'splice'")

	expectRun(t, `out = copy([1, 2, 3])`, nil, ARR{1, 2, 3})
	expectRun(t, `out = copy_shallow([1, 2, 3])`, nil, ARR{1, 2, 3})
	expectRun(t, `out = remove({a: 1}, "a")`, nil, MAP{})
	expectRun(t, `r := {a: 1}; remove_in_place(r, "a"); out = r`, nil, MAP{})
}

// TestDictRecordConversionViews checks the dict<->record conversions: dict.record()/dict(record_val) build an
// independent shallow copy (matching every other type's own .record()/.dict() conversion), and
// dict.record_view()/dict_view(record_val)/record(dict_val)/record_view(dict_val) cover the copy vs _view
// (share) split symmetrically in both directions. record has no member surface, so record()/record_view() are
// its only spellings.
func TestDictRecordConversionViews(t *testing.T) {
	// dict.record(): an independent SHALLOW copy — same convention as array/bytes/runes/string's own
	// .record() conversions. Top-level key set is independent; nested containers are still shared (shallow,
	// not deep) — same shape as copy_shallow().
	expectRun(t, `d := dict({a: 1}); r := d.record(); r.b = 2; out = d`, nil, MAP{"a": 1}) // top level independent
	expectRun(t, `d := dict({a: 1}); r := d.record(); d["c"] = 3; out = r`, nil, MAP{"a": 1})
	expectRun(t, `d := dict({a: [1, 2]}); r := d.record(); r.a[0] = 99; out = d["a"][0]`, nil, 99) // nested shared
	expectRun(t, `out = dict({a: 1, b: 2}).record()`, nil, MAP{"a": 1, "b": 2})

	// dict.record_view(): the explicit full-sharing opt-in. Top level and nested are both the same
	// underlying map, so both directions of mutation are visible.
	expectRun(t, `d := dict({a: 1}); r := d.record_view(); r.b = 2; out = d`, nil, MAP{"a": 1, "b": 2})
	expectRun(t, `d := dict({a: 1}); r := d.record_view(); d["c"] = 3; out = r`, nil, MAP{"a": 1, "c": 3})
	expectRun(t, `d := dict({a: [1, 2]}); r := d.record_view(); r.a[0] = 99; out = d["a"][0]`, nil, 99)
	expectRun(t, `out = type_name(freeze_shallow(dict({a: 1})).record_view())`, nil, "immutable-record")
	expectRun(t, `out = type_name(freeze_shallow(dict({a: 1})).record())`, nil, "record") // copy: always mutable

	// free dict(record_val): an independent shallow copy too (same shape as .record() above, opposite
	// direction)
	expectRun(t, `r := {a: 1}; d := dict(r); d["b"] = 2; out = r`, nil, MAP{"a": 1})
	expectRun(t, `r := {a: [1, 2]}; d := dict(r); d["a"][0] = 99; out = r.a[0]`, nil, 99) // nested still shared

	// free dict_view(record_val): the sharing opt-in for the free constructor
	expectRun(t, `r := {a: 1}; d := dict_view(r); d["b"] = 2; out = r`, nil, MAP{"a": 1, "b": 2})

	// free record(dict_val) / record_view(dict_val): same copy-vs-share split, other direction — same
	// operation as dict_val.record()/dict_val.record_view(), just the free-constructor spelling
	expectRun(t, `d := dict({a: 1}); r := record(d); r.b = 2; out = d`, nil, MAP{"a": 1})
	expectRun(t, `d := dict({a: 1}); r := record_view(d); r.b = 2; out = d`, nil, MAP{"a": 1, "b": 2})
	expectRun(t, `out = record(dict({a: 1})) == dict({a: 1}).record()`, nil, true)

	// same-type cases: EQUAL, never the same storage — `==` compares entries and never asks a header
	// question, so equality holds whether the result was copied (dict/record) or handed back (the _view
	// constructors, where the argument already owns its map and there is nothing to borrow).
	expectRun(t, `d := dict({a: 1}); out = dict(d) == d`, nil, true)
	expectRun(t, `d := dict({a: 1}); out = dict_view(d) == d`, nil, true)
	expectRun(t, `r := {a: 1}; out = record(r) == r`, nil, true)
	expectRun(t, `r := {a: 1}; out = record_view(r) == r`, nil, true)

	// zero-arg construction
	expectRun(t, `out = record()`, nil, MAP{})
	expectRun(t, `out = record_view()`, nil, MAP{})
	expectRun(t, `out = dict_view()`, nil, MAP{})

	// arity/type errors, mirroring dict()'s existing shape
	expectError(t, `record(1)`, nil, "conversion: cannot convert int to record: no conversion exists")
	expectError(t, `record_view(1)`, nil, "invalid_argument_type: (record_view) argument first expects type dict or record, got int")
	expectError(t, `dict_view(1)`, nil, "invalid_argument_type: (dict_view) argument first expects type dict or record, got int")
	expectError(t, `record(1, 2)`, nil, "wrong_num_arguments: (record) expected ([x]), got 2 arguments") // no free default form
	expectError(t, `record_view(1, 2)`, nil, "wrong_num_arguments: (record_view) expected ([x]), got 2 arguments")
	expectError(t, `dict_view(1, 2)`, nil, "wrong_num_arguments: (dict_view) expected ([x]), got 2 arguments")
	expectError(t, `dict({}).record_view(1)`, nil, "wrong_num_arguments")
}

// TestSameTypeConversionConstructs pins the same-type conversion cell on the mutable-body types. Both
// spellings CONSTRUCT: `a.array()` and `array(a)` alike answer a new, independent, mutable shallow copy.
// The member form used to answer the receiver itself, which handed out an alias under a conversion
// spelling — a write through the result reached the caller's container, and nothing could detect it
// (`is_view` reports a borrowing header, and that was not one). Sharing is the `_view` family's job and
// only theirs. `string` has no observable form of this (immutable, identity-less), so it answers the
// receiver. Every same-type cell also accepts the trailing default uniformly: the slot is unreachable
// here (a same-type conversion cannot fail), but generic `x.T(fallback)` code must not break on the one
// receiver that already has type T.
func TestSameTypeConversionConstructs(t *testing.T) {
	// the member form no longer aliases: a write through the result leaves the receiver alone
	expectRun(t, `a := [1, 2]; b := a.array(); b.push_in_place(9); out = a`, nil, ARR{1, 2})
	expectRun(t, `d := dict({a: 1}); e := d.dict(); e["b"] = 2; out = d`, nil, MAP{"a": 1})
	expectRun(t, `b := bytes("ab"); c := b.bytes(); c[0] = b'Z'; out = b`, nil, []byte("ab"))
	expectRun(t, `r := runes("ab"); s := r.runes(); s[0] = 'Z'; out = r`, nil, []rune("ab"))

	// ...and the reverse direction: a write through the receiver leaves the result alone
	expectRun(t, `a := [1, 2]; b := a.array(); a.push_in_place(9); out = b`, nil, ARR{1, 2})
	expectRun(t, `d := dict({a: 1}); e := d.dict(); d["b"] = 2; out = e`, nil, MAP{"a": 1})

	// member and free spelling agree exactly, which is what docs/types.md claims of every conversion
	expectRun(t, `a := [1, 2]; out = a.array() == array(a)`, nil, true)
	expectRun(t, `d := dict({a: 1}); out = d.dict() == dict(d)`, nil, true)
	expectRun(t, `b := bytes("ab"); out = b.bytes() == bytes(b)`, nil, true)
	expectRun(t, `r := runes("ab"); out = r.runes() == runes(r)`, nil, true)

	// the copy is SHALLOW — exactly copy_shallow(), so a nested container stays shared
	expectRun(t, `n := [[1]]; m := n.array(); m[0].push_in_place(9); out = n[0]`, nil, ARR{1, 9})
	expectRun(t, `d := dict({a: [1]}); e := d.dict(); e["a"].push_in_place(9); out = d["a"]`, nil, ARR{1, 9})
	// ...and a frozen element stays frozen through it
	expectError(t, `m := [freeze([1])].array(); m[0].push_in_place(9)`, nil, "type immutable-array is immutable")

	// a frozen receiver answers a MUTABLE copy, the same as the free form already did
	expectRun(t, `out = type_name(freeze([1]).array())`, nil, "array")
	expectRun(t, `out = type_name(freeze(dict({a: 1})).dict())`, nil, "dict")
	expectRun(t, `out = type_name(freeze(bytes("ab")).bytes())`, nil, "bytes")
	expectRun(t, `out = type_name(freeze(runes("ab")).runes())`, nil, "runes")

	// a literal's shared constant body becomes writable through the member form too
	expectRun(t, `b := b"ab".bytes(); b[0] = b'Z'; out = b`, nil, []byte("Zb"))
	expectRun(t, `r := u"ab".runes(); r[0] = 'Z'; out = r`, nil, []rune("Zb"))

	// equality is unaffected: `==` compares content, never headers
	expectRun(t, `out = [1, 2].array() == [1, 2]`, nil, true)
	expectRun(t, `out = dict({a: 1}).dict() == dict({a: 1})`, nil, true)

	// the result is never a view, and the _view family is untouched by this
	expectRun(t, `out = is_view([1, 2].array())`, nil, false)
	expectRun(t, `out = is_view(dict({a: 1}).dict())`, nil, false)
	expectRun(t, `d := dict({a: 1}); r := d.record_view(); d["b"] = 2; out = r`, nil, MAP{"a": 1, "b": 2})

	// string: immutable and identity-less, so the receiver IS the independent value
	expectRun(t, `out = "ab".string() == "ab"`, nil, true)

	// the trailing default is accepted uniformly across every same-type cell, and ignored (unreachable)
	expectRun(t, `out = [1].array(999)`, nil, ARR{1})
	expectRun(t, `out = dict({a: 1}).dict(999)`, nil, MAP{"a": 1})
	expectRun(t, `out = bytes("ab").bytes(999)`, nil, []byte("ab"))
	expectRun(t, `out = runes("ab").runes(999)`, nil, []rune("ab"))
	expectRun(t, `out = "ab".string(999)`, nil, "ab")
	expectRun(t, `out = (5).int(999)`, nil, 5)
	expectRun(t, `out = (1.5).float(999)`, nil, 1.5)
	expectRun(t, `out = true.bool(999)`, nil, true)
	expectRun(t, `out = b'A'.byte(999)`, nil, byte('A'))
	expectRun(t, `out = 'A'.rune(999)`, nil, 'A')
	expectRun(t, `out = (0..5).range(999).array()`, nil, ARR{0, 1, 2, 3, 4})
	expectRun(t, `out = time().time(999) == time()`, nil, true)

	// a second argument is still too many
	expectError(t, `[1].array(1, 2)`, nil, "wrong_num_arguments: (array) expected ([default]), got 2 arguments")
	expectError(t, `dict({a: 1}).dict(1, 2)`, nil, "wrong_num_arguments: (dict) expected ([default]), got 2 arguments")
	expectError(t, `"ab".string(1, 2)`, nil, "wrong_num_arguments: (string) expected ([default]), got 2 arguments")

	// the free form takes no default slot at all, on its own type like any other argument
	expectError(t, `array([1], 2, 3)`, nil, "wrong_num_arguments")
	expectError(t, `dict(dict({a: 1}), 2)`, nil, "wrong_num_arguments: (dict) expected ([x]), got 2 arguments")
}

// TestMemberFunctionSpliceInPlace checks array.splice_in_place() — the mutating twin of pure splice() (see
// TestMemberFunctionAppendDeleteSplice for that side). splice is member-only, so the receiver is guaranteed to
// be an array by dispatch and no "argument first expects type array" failure is reachable.
func TestMemberFunctionSpliceInPlace(t *testing.T) {
	expectError(t, `[].splice_in_place("str")`, nil, `invalid_argument_type: (splice_in_place) argument first expects type int, got string`)
	expectError(t, `[].splice_in_place(bytes("str"))`, nil, `invalid_argument_type: (splice_in_place) argument first expects type int, got bytes`)
	expectError(t, `[].splice_in_place(error("error"))`, nil, `invalid_argument_type: (splice_in_place) argument first expects type int, got error`)
	expectError(t, `[].splice_in_place(undefined)`, nil, `invalid_argument_type: (splice_in_place) argument first expects type int, got undefined`)
	expectError(t, `[].splice_in_place([])`, nil, `invalid_argument_type: (splice_in_place) argument first expects type int, got array`)
	expectError(t, `[].splice_in_place({})`, nil, `invalid_argument_type: (splice_in_place) argument first expects type int, got record`)
	expectError(t, `[].splice_in_place(freeze_shallow([]))`, nil, `invalid_argument_type: (splice_in_place) argument first expects type int, got immutable-array`)
	expectError(t, `[].splice_in_place(freeze_shallow({}))`, nil, `invalid_argument_type: (splice_in_place) argument first expects type int, got immutable-record`)
	expectError(t, `[].splice_in_place(0, "string")`, nil, `invalid_argument_type: (splice_in_place) argument second expects type int, got string`)
	expectError(t, `[].splice_in_place(0, bytes("string"))`, nil, `invalid_argument_type: (splice_in_place) argument second expects type int, got bytes`)
	expectError(t, `[].splice_in_place(0, error("string"))`, nil, `invalid_argument_type: (splice_in_place) argument second expects type int, got error`)
	expectError(t, `[].splice_in_place(0, undefined)`, nil, `invalid_argument_type: (splice_in_place) argument second expects type int, got undefined`)
	expectError(t, `[].splice_in_place(0, [])`, nil, `invalid_argument_type: (splice_in_place) argument second expects type int, got array`)
	expectError(t, `[].splice_in_place(0, {})`, nil, `invalid_argument_type: (splice_in_place) argument second expects type int, got record`)
	expectError(t, `[].splice_in_place(0, freeze_shallow([]))`, nil, `invalid_argument_type: (splice_in_place) argument second expects type int, got immutable-array`)
	expectError(t, `[].splice_in_place(0, freeze_shallow({}))`, nil, `invalid_argument_type: (splice_in_place) argument second expects type int, got immutable-record`)
	expectError(t, `[].splice_in_place(1)`, nil, "index_out_of_bounds")
	expectError(t, `[1, 2, 3].splice_in_place(0, -1)`, nil, "invalid_value: (splice_in_place) delete count must be non-negative")
	expectError(t, `[1, 2, 3].splice_in_place(99, 0, "a", "b")`, nil, "index_out_of_bounds")
	expectError(t, `freeze_shallow([1, 2, 3]).splice_in_place(0)`, nil,
		`not_mutable: (splice_in_place) type immutable-array is immutable`)

	// splice_in_place returns the RECEIVER (side-effecting members chain and the
	// twins correspond); the removed run is x.slice(i, j) taken beforehand
	expectRun(t, `out = []; out.splice_in_place()`, nil, ARR{})
	expectRun(t, `out = ["a"]; out.splice_in_place(1)`, nil, ARR{"a"})
	expectRun(t, `out = ["a"]; res := out.splice_in_place(1); out = res`, nil, ARR{"a"})
	expectRun(t, `out = [1, 2, 3]; out.splice_in_place(0, 1)`, nil, ARR{2, 3})
	expectRun(t, `out = [1, 2, 3]; res := out.splice_in_place(0, 1); out = res == [2, 3]`, nil, true)
	expectRun(t, `a := [1, 2, 3]; removed := a.slice(0, 1); a.splice_in_place(0, 1); out = removed`, nil, ARR{1})
	expectRun(t, `out = [1, 2, 3]; out.splice_in_place(0, 0, "a", "b")`, nil, ARR{"a", "b", 1, 2, 3})
	expectRun(t, `out = [1, 2, 3]; out.splice_in_place(1, 0, "a", "b")`, nil, ARR{1, "a", "b", 2, 3})
	expectRun(t, `out = [1, 2, 3]; out.splice_in_place(2, 0, "a", "b")`, nil, ARR{1, 2, "a", "b", 3})
	expectRun(t, `out = [1, 2, 3]; out.splice_in_place(3, 0, "a", "b")`, nil, ARR{1, 2, 3, "a", "b"})

	expectRun(t, `array := [1, 2, 3]; res := array.splice_in_place(1, 1, "a", "b");
				out = [res, array]`, nil, ARR{ARR{1, "a", "b", 3}, ARR{1, "a", "b", 3}})

	expectRun(t, `array := [1, 2, 3]; res := array.splice_in_place(1);
		out = [res, array]`, nil, ARR{ARR{1}, ARR{1}})

	// splice_in_place doc examples: it returns the receiver
	expectRun(t, `v := [1, 2, 3]; res := v.splice_in_place(0);
		out = [res, v]`, nil, ARR{ARR{}, ARR{}})

	expectRun(t, `v := [1, 2, 3]; res := v.splice_in_place(1);
		out = [res, v]`, nil, ARR{ARR{1}, ARR{1}})

	expectRun(t, `v := [1, 2, 3]; res := v.splice_in_place(0, 1);
		out = [res, v]`, nil, ARR{ARR{2, 3}, ARR{2, 3}})

	expectRun(t, `v := ["a", "b", "c"]; res := v.splice_in_place(1, 2);
		out = [res, v]`, nil, ARR{ARR{"a"}, ARR{"a"}})

	expectRun(t, `v := ["a", "b", "c"]; res := v.splice_in_place(2, 1, "d");
		out = [res, v]`, nil, ARR{ARR{"a", "b", "d"}, ARR{"a", "b", "d"}})

	expectRun(t, `v := ["a", "b", "c"]; res := v.splice_in_place(0, 0, "d", "e");
		out = [res, v]`, nil, ARR{ARR{"d", "e", "a", "b", "c"}, ARR{"d", "e", "a", "b", "c"}})

	expectRun(t, `v := ["a", "b", "c"]; res := v.splice_in_place(1, 1, "d", "e");
		out = [res, v]`, nil, ARR{ARR{"a", "d", "e", "c"}, ARR{"a", "d", "e", "c"}})
}

// TestMemberFunctionAppendDeleteSplice checks the pure concat/remove/splice members. concat() copies on
// array/bytes/runes alike: 0 items is a legal no-op that still returns an independent copy, and it works
// regardless of the receiver's mutability — see TestMemberFunctionAppendInPlace for the mutating twin.
func TestMemberFunctionAppendDeleteSplice(t *testing.T) {
	// concat: array/bytes/runes
	expectRun(t, `a := [1, 2, 3]; out = a.concat([4]) == a.concat([4])`, nil, true)
	expectRun(t, `a := [1, 2, 3]; out = a.concat([4, 5, 6]) == a.concat([4], [5, 6])`, nil, true)
	expectRun(t, `out = bytes("ab").concat('c') == bytes("ab").concat('c')`, nil, true)
	expectRun(t, `out = runes("ab").concat('c') == runes("ab").concat('c')`, nil, true)
	expectRun(t, `a := [1, 2, 3]; a.concat([4]); out = a`, nil, ARR{1, 2, 3}) // pure: never mutates the receiver

	expectRun(t, `out = [1, 2, 3].concat()`, nil, ARR{1, 2, 3}) // 0 items: legal no-op, still returns a copy
	expectRun(t, `out = bytes("ab").concat()`, nil, []byte("ab"))
	expectRun(t, `out = runes("ab").concat()`, nil, []rune("ab"))
	expectRun(t, `out = "ab".concat()`, nil, "ab")
	expectRun(t, `out = [1].concat_first()`, nil, ARR{1})
	expectRun(t, `a := [1, 2, 3]; b := a.concat(); b[0] = 99; out = a`, nil, ARR{1, 2, 3}) // 0 items still detaches
	expectRun(t, `out = freeze_shallow([1, 2, 3]).concat([4])`, nil, ARR{1, 2, 3, 4})      // pure: works on immutable too
	expectRun(t, `out = freeze(bytes("ab")).concat('c')`, nil, []byte("abc"))
	expectError(t, `bytes("ab").concat({})`, nil, "invalid_argument_type")
	expectError(t, `runes("ab").concat({})`, nil, "invalid_argument_type")

	// append / prepend are not members (hint rows: push for elements, concat for sequences)
	for _, recv := range []string{`[1]`, `"ab"`, `u"ab"`, `bytes("ab")`} {
		for _, name := range []string{"append", "prepend", "append_in_place", "prepend_in_place"} {
			expectError(t, recv+`.`+name+`(1)`, nil, "invalid_method")
			expectError(t, recv+`.`+name+`(1)`, nil, "has no method "+name)
		}
	}

	// concat on an array joins SEQUENCES: every argument must be an array, whose elements are added in argument
	// order; anything else raises, naming push — the element verb, which never spreads
	expectRun(t, `out = [1, 2].concat([3, 4])`, nil, ARR{1, 2, 3, 4})
	expectRun(t, `out = [1, 2].concat([[3, 4]])`, nil, ARR{1, 2, ARR{3, 4}}) // the array whose one element is [3, 4]
	expectRun(t, `out = [1, 2].concat([3], [], [5, 6])`, nil, ARR{1, 2, 3, 5, 6})
	expectRun(t, `out = [9].concat(range(1, 4).array())`, nil, ARR{9, 1, 2, 3}) // materializing is spelled at the call site
	expectRun(t, `xs := [[1], [2, 3]]; out = [0].concat(xs...)`, nil, ARR{0, 1, 2, 3})
	expectRun(t, `a := [1, 2]; a.concat_in_place([3, 4]); out = a`, nil, ARR{1, 2, 3, 4}) // the twin agrees
	for _, arg := range []string{`3`, `"ab"`, `u"ab"`, `bytes("ab")`, `range(1, 4)`, `1..4`, `undefined`, `func(x) { return x }`,
		`dict({a: 1})`, `{a: 1}`, `'x'`, `b'x'`, `1.5`, `true`, `error("e")`} {
		for _, m := range []string{"concat", "concat_in_place"} {
			expectError(t, `[1].`+m+`(`+arg+`)`, nil, "invalid_argument_type: ("+m+") argument expects type array (a sequence to join), got ")
			expectError(t, `[1].`+m+`(`+arg+`)`, nil, "concat joins sequences; to add one element, use push")
		}
		for _, m := range []string{"concat_first", "concat_first_in_place"} {
			expectError(t, `[1].`+m+`(`+arg+`)`, nil, "invalid_argument_type: ("+m+") argument expects type array (a sequence to join), got ")
			expectError(t, `[1].`+m+`(`+arg+`)`, nil, "concat joins sequences; to add one element, use push_first")
		}
		// a non-array after an array still raises: all or nothing, the receiver untouched
		expectError(t, `[1].concat([2], `+arg+`)`, nil, "invalid_argument_type")
		expectRun(t, `try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
			a := [1]; try(func() { return a.concat_in_place([2], `+arg+`) }); out = a`, nil, ARR{1})
	}

	// on the text triple concat takes exactly what + takes — text or a symbol, encoded into the receiver's
	// representation; element and run operands mix freely (x.concat("ab", 'c') ≡ x + "ab" + 'c')
	expectRun(t, `out = bytes("ab").concat("cd", 'x')`, nil, []byte("abcdx"))
	expectRun(t, `out = runes("ab").concat("cd", 'x')`, nil, []rune("abcdx"))
	expectError(t, `bytes("ab").concat(1.5)`, nil, "invalid_argument_type") // no fractional reading of text content

	// string carries the whole add side too, unsuffixed only (immutable by construction)
	expectRun(t, `out = "ab".concat("cd", 'x')`, nil, "abcdx")
	expectRun(t, `out = "ab".concat(bytes("cd"))`, nil, "abcd") // valid-UTF-8 bytes are text content
	expectError(t, `"ab".concat_in_place("c")`, nil, "type string has no method concat_in_place")
	expectError(t, `"ab".concat_first_in_place("c")`, nil, "type string has no method concat_first_in_place")

	// the cells where concat follows + rather than the element reading: an int is a number to +, never text, so
	// concat refuses it on every text type (one symbol by code point is push); an array raises with the spread
	// hint; undefined is no text (the operator raises with undefined's own guidance — the universal operator rule)
	for _, recv := range []string{`"ab"`, `u"ab"`, `bytes("ab")`} {
		for _, m := range []string{"concat", "concat_first"} {
			push := map[string]string{"concat": "push", "concat_first": "push_first"}[m]
			expectError(t, recv+`.`+m+`(98)`, nil, "invalid_argument_type: ("+m+") argument expects type text or a symbol (a string, runes, bytes, a rune, or a byte), got int — an int is a number, not text: a symbol is a rune ('b'), or "+push+"(98)")
			expectError(t, recv+`.`+m+`(300)`, nil, "invalid_argument_type")
			expectError(t, recv+`.`+m+`(-1)`, nil, "invalid_argument_type")
			expectError(t, recv+`.`+m+`("c", 98)`, nil, "invalid_argument_type")
			expectError(t, recv+`.`+m+`(["c"])`, nil, "invalid_argument_type: ("+m+") argument expects type text or a symbol (a string, runes, bytes, a rune, or a byte), got array — to pass several, spread it: s."+m+"(xs...)")
			expectError(t, recv+`.`+m+`(undefined)`, nil, "invalid_argument_type")
			expectError(t, recv+`.`+m+`(range(0, 2))`, nil, "invalid_argument_type")
			expectError(t, recv+`.`+m+`(true)`, nil, "invalid_argument_type")
			expectError(t, recv+`.`+m+`(func(x) { return x })`, nil, "invalid_argument_type")
			expectError(t, recv+` + 98`, nil, "invalid_binary_operator")
			expectError(t, recv+` + ["c"]`, nil, "invalid_binary_operator")
			expectError(t, `out = `+recv+` + undefined`, nil, "undefined has no value")
			expectRun(t, `out = `+recv+`.`+m+`(["c", 'd']...) == `+recv+`.`+m+`("c", 'd')`, nil, true) // spread at the call
		}
		// push is the element form that takes the int
		expectRun(t, `out = `+recv+`.push(99) == `+recv+` + 'c'`, nil, true)
	}
	for _, recv := range []string{`u"ab"`, `bytes("ab")`} {
		for _, m := range []string{"concat_in_place", "concat_first_in_place"} {
			expectError(t, recv+`.copy().`+m+`(98)`, nil, "invalid_argument_type: ("+m+") argument expects type text or a symbol")
			expectError(t, recv+`.copy().`+m+`(["c"])`, nil, "to pass several, spread it: s."+m+"(xs...)")
		}
	}

	// range has no add member at all: a lazy sequence never answers a new sequence of its own elements
	expectError(t, `range(0, 3).concat([1])`, nil, "type range has no method concat")

	// delete: dict (record intentionally out of scope — record has no CallNamedMethod switch at all, so it has no
	// member-call form of delete). remove() is pure: never mutates the receiver, works regardless of the
	// receiver's mutability. remove_in_place() is the mutating twin.
	expectRun(t, `d := dict({key1: 1, key2: "2"}); out = d.remove("key1")`, nil, MAP{"key2": "2"})
	expectRun(t, `d := dict({key1: 1}); d.remove("key1"); out = d`, nil, MAP{"key1": 1}) // pure: receiver untouched
	expectRun(t, `d := dict({key1: 1}); d.remove_in_place("key1"); out = d`, nil, MAP{}) // _in_place: mutates
	expectRun(t, `out = freeze_shallow(dict({a: 1})).remove("a")`, nil, MAP{})           // pure: works on immutable too
	expectError(t, `dict({}).remove()`, nil, "wrong_num_arguments")
	expectRun(t, `out = dict({a: 1, b: 2, c: 3}).remove("a", "b")`, nil, MAP{"c": 3})   // variadic key set
	expectRun(t, `out = dict({a: 1, b: 2}).remove_if(k => k == "a")`, nil, MAP{"b": 2}) // predicate
	expectError(t, `dict({a: 1}).remove(undefined)`, nil, "invalid_argument_type")
	expectError(t, `freeze_shallow(dict({a: 1})).remove_in_place("a")`, nil, "not_mutable")
	expectError(t, `{}.remove("x")`, nil, "type record has no method remove")
	expectError(t, `{}.remove_in_place("x")`, nil, "type record has no method remove_in_place")

	// splice: array (bytes/runes — see TestMemberFunctionSpliceBytesRunes). splice() is pure: returns the
	// modified array, doesn't mutate the receiver, doesn't return the deleted items, and works regardless of the
	// receiver's mutability. splice_in_place() is the mutating twin, returning the mutated receiver — see
	// TestMemberFunctionSpliceInPlace.
	expectRun(t, `v := [1, 2, 3]; result := v.splice(0, 1); out = [result, v]`, nil, ARR{ARR{2, 3}, ARR{1, 2, 3}})
	expectRun(t, `v := [1, 2, 3]; result := v.splice(1, 0, "a", "b");
		out = [result, v]`, nil, ARR{ARR{1, "a", "b", 2, 3}, ARR{1, 2, 3}})
	expectRun(t, `out = [1, 2, 3].splice(0, 1) == [1, 2, 3].splice_in_place(0, 1)`, nil, true) // the twins correspond
	expectRun(t, `out = freeze_shallow([1, 2, 3]).splice(0, 1)`, nil, ARR{2, 3})               // pure: works on immutable too
	expectError(t, `[1, 2, 3].splice(0, -1)`, nil, "invalid_value: (splice) delete count must be non-negative")
	expectError(t, `[1, 2, 3].splice(99)`, nil, "index_out_of_bounds")
}

// TestMemberFunctionAppendInPlace checks concat_in_place() / concat_first_in_place() — the mutating twins of pure
// concat() / concat_first() on array/bytes/runes. They mutate the receiver's own shared struct directly (via the
// type's Set), so the mutation is visible through every existing alias without needing reassignment — unlike
// freeze_shallow(), whose Immutable flag lives on the Value header rather than behind Ptr (see
// TestMemberFunctionFreeze). Whether the backing storage is reused or reallocated is Go-internal and not asserted
// here (it's not part of the language contract) — only the guaranteed, deterministic behavior (shared-struct
// mutation, immutable-receiver rejection before the arguments are read, 0-arg no-op) is.
func TestMemberFunctionAppendInPlace(t *testing.T) {
	// array
	expectRun(t, `a := [1, 2, 3]; a.concat_in_place([4]); out = a`, nil, ARR{1, 2, 3, 4})
	expectRun(t, `a := [1, 2, 3]; b := a; a.concat_in_place([4]); out = b`, nil, ARR{1, 2, 3, 4})          // shared struct: b sees it too
	expectRun(t, `a := [1, 2, 3]; out = a.concat_in_place([4, 5], [6])`, nil, ARR{1, 2, 3, 4, 5, 6})       // returns the (now-mutated) receiver
	expectRun(t, `a := [1, 2, 3]; a.concat_in_place(); out = a`, nil, ARR{1, 2, 3})                        // 0 items: true no-op
	expectRun(t, `a := [1, 2]; a.concat_in_place(a); out = a`, nil, ARR{1, 2, 1, 2})                       // the receiver as its own argument
	expectRun(t, `a := [3]; b := a; a.concat_first_in_place([1], [2]); out = b`, nil, ARR{1, 2, 3})        // front twin: arguments in order
	expectRun(t, `a := [3]; out = a.concat_first_in_place([1, 2]) == [3].concat_first([1, 2])`, nil, true) // the twins correspond
	expectRun(t, `a := [1, 2]; a.concat_first_in_place(a); out = a`, nil, ARR{1, 2, 1, 2})
	expectError(t, `freeze_shallow([1, 2, 3]).concat_in_place([4])`, nil,
		"not_mutable: (concat_in_place) type immutable-array is immutable")
	expectError(t, `freeze_shallow([1, 2, 3]).concat_in_place(4)`, nil, "not_mutable") // a frozen receiver first
	expectError(t, `freeze_shallow([1]).concat_first_in_place([2])`, nil,
		"not_mutable: (concat_first_in_place) type immutable-array is immutable")
	expectError(t, `freeze_shallow([1]).concat_first_in_place(2)`, nil, "not_mutable")

	// bytes
	expectRun(t, `a := bytes("ab"); a.concat_in_place('c'); out = a`, nil, []byte("abc"))
	expectRun(t, `a := bytes("ab"); b := a; a.concat_in_place("cd"); out = b`, nil, []byte("abcd"))
	expectRun(t, `a := bytes("ab"); a.concat_in_place(); out = a`, nil, []byte("ab"))
	expectRun(t, `a := bytes("ab"); b := a; a.concat_first_in_place("x", b'y'); out = b`, nil, []byte("xyab"))
	expectRun(t, `a := bytes("ab"); a.concat_in_place(a); out = a`, nil, []byte("abab"))
	expectError(t, `freeze(bytes("ab")).concat_in_place('c')`, nil,
		"not_mutable: (concat_in_place) type immutable-bytes is immutable")
	expectError(t, `freeze(bytes("ab")).concat_first_in_place(98)`, nil, "not_mutable") // a frozen receiver first
	expectError(t, `bytes("ab").concat_in_place({})`, nil, "invalid_argument_type")

	// runes
	expectRun(t, `a := runes("ab"); a.concat_in_place('c'); out = a`, nil, []rune("abc"))
	expectRun(t, `a := runes("ab"); b := a; a.concat_in_place("cd"); out = b`, nil, []rune("abcd"))
	expectRun(t, `a := runes("ab"); a.concat_in_place(); out = a`, nil, []rune("ab"))
	expectRun(t, `a := runes("ab"); b := a; a.concat_first_in_place("x", 'y'); out = b`, nil, []rune("xyab"))
	expectError(t, `freeze(runes("ab")).concat_in_place('c')`, nil,
		"not_mutable: (concat_in_place) type immutable-runes is immutable")
	expectError(t, `u"ab".concat_first_in_place('c')`, nil, "not_mutable") // a literal is a constant
	expectError(t, `runes("ab").concat_in_place({})`, nil, "invalid_argument_type")
}

// TestMemberFunctionPushPrepend checks the rest of the add side: concat_first (sequences joined at the front,
// arguments staying in order — x.concat_first(a, b) ≡ a + b + x) and push/push_first (each argument is ONE
// element whatever its type — the spelling that never spreads; on the text triple they VALIDATE: a sequence
// argument raises even at length 1). push/push_first are not a twin pair — two operations at two ends; the
// twins are push/push_in_place and push_first/push_first_in_place.
func TestMemberFunctionPushPrepend(t *testing.T) {
	// concat_first: array — every argument an array, joined at the front in argument order
	expectRun(t, `out = [1].concat_first([2, 3])`, nil, ARR{2, 3, 1})
	expectRun(t, `out = [1].concat_first([2], [3])`, nil, ARR{2, 3, 1}) // arguments in order at the front
	expectRun(t, `out = [1].concat_first([[2]])`, nil, ARR{ARR{2}, 1})
	expectRun(t, `out = [1].concat_first()`, nil, ARR{1})               // 0 items: legal no-op
	expectRun(t, `a := [1]; a.concat_first([2]); out = a`, nil, ARR{1}) // pure: receiver untouched
	expectError(t, `[1].concat_first(2)`, nil, "use push_first")
	expectError(t, `[9].concat_first(range(1, 3))`, nil, "invalid_argument_type")

	// concat_first: the text triple + string (unsuffixed only on string)
	expectRun(t, `out = bytes("ab").concat_first("cd", 'x')`, nil, []byte("cdxab"))
	expectRun(t, `out = runes("ab").concat_first('x')`, nil, []rune("xab"))
	expectRun(t, `out = "ab".concat_first("cd", 'x')`, nil, "cdxab")
	expectRun(t, `out = "ab".concat_first("c", "d") == "c" + "d" + "ab"`, nil, true)

	// push: each argument is one element whatever its type — the postconditions are the contract
	expectRun(t, `out = [1, 2].push([3, 4])`, nil, ARR{1, 2, ARR{3, 4}}) // never spreads
	expectRun(t, `out = [1].push([9]).last() == [9]`, nil, true)         // a.push(x) ⟹ a.last() == x
	expectRun(t, `a := [1].push(range(1, 3)); out = a.len()`, nil, 2)    // a range is one element here too
	expectRun(t, `out = [1].push(dict({a: 1})).len()`, nil, 2)
	expectRun(t, `out = [1, 2].push()`, nil, ARR{1, 2}) // 0 items: legal no-op
	expectRun(t, `out = [1].push(2, 3)`, nil, ARR{1, 2, 3})
	expectRun(t, `out = [1].push_first([9]).first() == [9]`, nil, true)                  // a.push_first(x) ⟹ a.first() == x
	expectRun(t, `out = [1].push_first(2, 3)`, nil, ARR{2, 3, 1})                        // arguments in order at the front
	expectRun(t, `a := [1]; a.push(2); out = a`, nil, ARR{1})                            // pure: receiver untouched
	expectRun(t, `a := [1]; b := a; a.push_in_place([2]); out = b`, nil, ARR{1, ARR{2}}) // twin: shared struct
	expectRun(t, `a := [1]; out = a.push_first_in_place(2, 3)`, nil, ARR{2, 3, 1})       // twin returns the receiver
	expectError(t, `freeze_shallow([1]).push_in_place(2)`, nil, "not_mutable")
	expectError(t, `freeze_shallow([1]).push_first_in_place(2)`, nil, "not_mutable")

	// push on the text triple VALIDATES: element type only — a sequence argument raises even at
	// length 1 (the refusal is the member's purpose), and so does an element that widens
	expectRun(t, `out = bytes("ab").push(b'c', 99)`, nil, []byte("abc"+string(byte(99))))
	expectRun(t, `out = bytes("ab").push('c')`, nil, []byte("abc"))              // an ASCII rune is one octet
	expectError(t, `bytes("ab").push(bytes("c"))`, nil, "invalid_argument_type") // sequence, even length 1
	expectError(t, `bytes("ab").push("c")`, nil, "invalid_argument_type")
	expectError(t, `bytes("ab").push('é')`, nil, "invalid_value") // two octets do not fit one element
	expectRun(t, `out = runes("ab").push('c')`, nil, []rune("abc"))
	expectError(t, `runes("ab").push(runes("c"))`, nil, "invalid_argument_type")
	expectRun(t, `out = runes("ab").push_first('c')`, nil, []rune("cab"))
	expectRun(t, `a := bytes("ab"); a.push_in_place(b'c'); out = a`, nil, []byte("abc"))
	expectRun(t, `a := runes("ab"); a.push_first_in_place('c'); out = a`, nil, []rune("cab"))
	expectError(t, `freeze(bytes("ab")).push_in_place(b'c')`, nil, "not_mutable")

	// string: unsuffixed only
	expectRun(t, `out = "ab".push('c')`, nil, "abc")
	expectRun(t, `out = "ab".push_first('c')`, nil, "cab")
	expectError(t, `"ab".push("c")`, nil, "invalid_argument_type")
	expectError(t, `"ab".push_in_place('c')`, nil, "type string has no method push_in_place")
}

// TestMemberFunctionMergeRemoveInPlace checks dict's whole add side — merge/merge_in_place, variadic over maps
// (dict and record), entries applied in argument order with last-wins on key collision, exactly the + operator's
// rule — and the remove_in_place twins on the sequence types and dict, which run remove's own dispatch (blank
// set / element / run / key set / predicate) and apply it to the receiver, returning the receiver.
func TestMemberFunctionMergeRemoveInPlace(t *testing.T) {
	// merge: pure form
	expectRun(t, `out = dict({a: 1}).merge(dict({b: 2}))`, nil, MAP{"a": 1, "b": 2})
	expectRun(t, `out = dict({a: 1}).merge({b: 2})`, nil, MAP{"a": 1, "b": 2})             // a record is the map family too
	expectRun(t, `out = dict({a: 1}).merge(dict({a: 2}), dict({a: 3}))`, nil, MAP{"a": 3}) // last wins, in argument order
	expectRun(t, `out = dict({a: 1}).merge()`, nil, MAP{"a": 1})                           // 0 maps: legal no-op
	expectRun(t, `d := dict({a: 1}); d.merge(dict({b: 2})); out = d`, nil, MAP{"a": 1})    // pure: receiver untouched
	expectRun(t, `out = freeze_shallow(dict({a: 1})).merge(dict({b: 2}))`, nil, MAP{"a": 1, "b": 2})
	expectRun(t, `out = dict({a: 1}).merge(dict([["x", 9]]))`, nil, MAP{"a": 1, "x": 9}) // the non-mutating one-entry spelling
	expectError(t, `dict({}).merge(1)`, nil, "invalid_argument_type")
	expectError(t, `dict({}).merge([["a", 1]])`, nil, "invalid_argument_type") // entries need the constructor, not a bare array

	// merge_in_place: mutates the receiver's own map, returns the receiver
	expectRun(t, `d := dict({a: 1}); out = d.merge_in_place(dict({b: 2}))`, nil, MAP{"a": 1, "b": 2})
	expectRun(t, `d := dict({a: 1}); e := d; d.merge_in_place(dict({b: 2})); out = e`, nil, MAP{"a": 1, "b": 2})
	expectError(t, `freeze_shallow(dict({a: 1})).merge_in_place(dict({b: 2}))`, nil, "not_mutable")
	expectError(t, `{}.merge({a: 1})`, nil, "type record has no method merge") // record has no member surface

	// remove_in_place on the sequence types: remove's dispatch, applied to the receiver
	expectRun(t, `a := [1, 2, 1]; out = a.remove_in_place(1)`, nil, ARR{2})                // returns the receiver
	expectRun(t, `a := [1, 2, 1]; b := a; a.remove_in_place(1); out = b`, nil, ARR{2})     // shared struct
	expectRun(t, `a := [1, 2, 3]; a.remove_if_in_place(x => x > 1); out = a`, nil, ARR{1}) // predicate
	expectError(t, `a := [0, 1, 0]; a.remove_in_place()`, nil, "wrong_num_arguments")
	expectRun(t, `a := [0, 1, 0]; a.remove_in_place(0); out = a`, nil, ARR{1})
	expectRun(t, `a := [1, 2, 3, 2, 3]; a.remove_in_place([2, 3]); out = a`, nil, ARR{1, 2, 3, 2, 3}) // one element, absent
	expectRun(t, `a := [1, 2, 3, 2, 3]; a.remove_in_place(2, 3); out = a`, nil, ARR{1})               // a set is several arguments
	expectRun(t, `a := [[2, 3], 1, [2, 3]]; a.remove_in_place([2, 3]); out = a`, nil, ARR{1})         // an array is one element
	expectError(t, `freeze_shallow([1]).remove_in_place(1)`, nil, "not_mutable")
	expectRun(t, `a := bytes("aab"); a.remove_in_place(b'a'); out = a`, nil, []byte("b"))
	expectRun(t, `a := runes("aab"); a.remove_in_place('a'); out = a`, nil, []rune("b"))
	expectRun(t, `a := runes("xaby"); a.remove_in_place("ab"); out = a`, nil, []rune("xy")) // run reading
	expectError(t, `freeze(bytes("a")).remove_in_place(b'a')`, nil, "not_mutable")
	expectError(t, `freeze(runes("a")).remove_in_place('a')`, nil, "not_mutable")

	// remove_in_place on dict mirrors remove: key set or predicate, returning the receiver
	expectRun(t, `d := dict({a: 1, b: 2, c: 3}); out = d.remove_in_place("a", "b")`, nil, MAP{"c": 3})
	expectRun(t, `d := dict({a: 1, b: 2}); e := d; d.remove_if_in_place(k => k == "a"); out = e`, nil, MAP{"b": 2})
	expectError(t, `dict({a: 1}).remove_in_place()`, nil, "wrong_num_arguments")
}

// TestMemberFunctionTextStructural checks the text-structural family — the trim family, the anchored pair
// (has_/remove_ prefix/suffix), replace, and the pads — as SEQUENCE members: array carries every one of them
// alongside the text triple, with the same readings, sets, and match semantics, plus _in_place twins on the
// mutable receivers (array/bytes/runes; string is immutable by construction and carries the unsuffixed forms
// only). split/split_once stay the triple's own: a lazy or general sequence has other spellings.
func TestMemberFunctionTextStructural(t *testing.T) {
	// trim: element set, repeat-while, both ends; no-arg = the default set (text: the blank set; array: undefined)
	expectRun(t, `out = "xxabcx".trim('x')`, nil, "abc")
	expectRun(t, `out = "xyaby".trim('x', 'y')`, nil, "ab")
	expectRun(t, `out = "  ab  ".trim_start()`, nil, "ab  ")
	expectRun(t, `out = "  ab  ".trim_end()`, nil, "  ab")
	expectRun(t, `out = bytes("  ab ").trim()`, nil, []byte("ab"))
	expectRun(t, `out = u"xab".trim('x')`, nil, []rune("ab"))
	expectRun(t, `out = [0, undefined, 5, 0].trim()`, nil, ARR{0, core.Undefined, 5, 0}) // array's default: undefined alone
	expectRun(t, `out = [undefined, 0, 5, 0, undefined].trim()`, nil, ARR{0, 5, 0})      // zeros are data
	expectRun(t, `out = [0, 5, 0].trim(0)`, nil, ARR{5})                                 // named, they trim
	expectRun(t, `out = [9, 1, 9, 9].trim(9)`, nil, ARR{1})
	expectRun(t, `out = [1, 2].trim([1])`, nil, ARR{1, 2})  // [1] is one element, absent
	expectRun(t, `out = [[], 1, []].trim([])`, nil, ARR{1}) // an array is one element of the set
	expectRun(t, `out = [[1], 0, 1, [1]].trim([1], 0)`, nil, ARR{1})
	expectError(t, `[1, 2].trim(x => true)`, nil, "invalid_argument_type: (trim) argument expects type a value to match (a function is a test: use trim_if)")
	expectError(t, `"ab".trim(x => true)`, nil, "invalid_argument_type: (trim) argument expects type a value to match (a function is a test: use trim_if)")
	expectRun(t, `a := bytes("  ab"); out = a.trim_in_place()`, nil, []byte("ab")) // twin returns the receiver
	expectRun(t, `a := [9, 1]; b := a; a.trim_start_in_place(9); out = b`, nil, ARR{1})
	expectError(t, `freeze_shallow([9, 1]).trim_in_place(9)`, nil, "not_mutable")
	expectError(t, `"ab".trim_in_place('a')`, nil, "type string has no method trim_in_place")

	// has_prefix / has_suffix: element | run | variadic run set (any-of) on text; on array a SEQUENCE verb — every
	// argument an array (a run); no predicate, no absent
	expectRun(t, `out = "http://x".has_prefix("http://", "https://")`, nil, true)
	expectRun(t, `out = "abc".has_prefix('a')`, nil, true)
	expectRun(t, `out = "abc".has_suffix("bc")`, nil, true)
	expectRun(t, `out = bytes("abc").has_suffix(b'c')`, nil, true)
	expectRun(t, `out = u"abc".has_prefix(u"ab")`, nil, true)
	expectRun(t, `out = [1, 2, 3].has_prefix([1, 2])`, nil, true)              // a run on array is its own family
	expectRun(t, `out = [1, 2, 3].has_prefix([1])`, nil, true)                 // one element is a run of one
	expectRun(t, `out = [[1, 2], [3]].has_prefix([[1, 2]])`, nil, true)        // the run whose one element is [1, 2]
	expectRun(t, `out = [[1, 2], [3]].has_prefix([1, 2])`, nil, false)         // the run 1, 2: absent
	expectRun(t, `out = [1, 2, 3].has_suffix(range(2, 4).array())`, nil, true) // the run reading is spelled by materializing
	expectRun(t, `out = [1, 2, 3].has_suffix([9], [3])`, nil, true)            // a set of runs, any of them
	expectRun(t, `out = [1, 2].has_prefix([])`, nil, true)                     // the empty run is anchored everywhere
	for _, m := range []string{"has_prefix", "has_suffix", "remove_prefix", "remove_suffix", "remove_prefix_in_place", "remove_suffix_in_place"} {
		for _, arg := range []string{"1", "range(1, 3)", `"a"`, "undefined", "[1], 1"} {
			expectError(t, `a := [1, 2]; a.`+m+`(`+arg+`)`, nil, "invalid_argument_type: ("+m+") argument expects type array (a run of elements), got ")
		}
		expectError(t, `a := [1, 2]; a.`+m+`(1)`, nil, "got int — to match one element, wrap it: [x]")
		expectError(t, `a := [1, 2]; a.`+m+`(x => true)`, nil, "invalid_argument_type: ("+m+") argument expects type an array, a run of elements (no predicate reading")
	}
	expectRun(t, `out = "abc".has_prefix("")`, nil, true) // the empty run is anchored everywhere
	expectError(t, `"abc".has_prefix()`, nil, "wrong_num_arguments")
	expectError(t, `"abc".has_prefix(x => true)`, nil, "invalid_argument_type: (has_prefix) argument expects type an element or a run (no predicate reading — \"the first element satisfies f\" is index_if(f) == 0)") // index_if(f) == 0 is the spelling

	// remove_prefix / remove_suffix: one exact anchored run, ONCE; absent → unchanged; longest in a set wins
	expectRun(t, `out = "xxab".remove_prefix("xx")`, nil, "ab")
	expectRun(t, `out = "xxxxab".remove_prefix("xx")`, nil, "xxab") // once, not repeat-while
	expectRun(t, `out = "ab.txt".remove_suffix(".txt")`, nil, "ab")
	expectRun(t, `out = "ab".remove_prefix("zz")`, nil, "ab")         // absent → unchanged
	expectRun(t, `out = "abcd".remove_prefix("ab", "abc")`, nil, "d") // the longest matching run wins
	expectRun(t, `out = [1, 2, 3].remove_prefix([1, 2])`, nil, ARR{3})
	expectRun(t, `out = [1, 2, 3].remove_prefix([1], [1, 2])`, nil, ARR{3}) // the longest of the set
	expectRun(t, `out = [[1], 2].remove_prefix([[1]])`, nil, ARR{2})
	expectRun(t, `a := [1, 2, 3]; a.remove_suffix_in_place([2, 3]); out = a`, nil, ARR{1})
	expectRun(t, `out = bytes("xab").remove_prefix(b'x')`, nil, []byte("ab"))
	expectRun(t, `a := runes("xab"); a.remove_prefix_in_place(u"x"); out = a`, nil, []rune("ab"))
	expectError(t, `freeze(bytes("xa")).remove_suffix_in_place(b'a')`, nil, "not_mutable")

	// replace: on text an element or a run in both positions, every occurrence, leftmost non-overlapping; on
	// array both are ONE element each
	expectRun(t, `out = "a-b-c".replace('-', '+')`, nil, "a+b+c")
	expectRun(t, `out = "ab ab".replace("ab", "xyz")`, nil, "xyz xyz") // cross-length
	expectRun(t, `out = "aaa".replace("aa", "b")`, nil, "ba")          // non-overlapping
	expectRun(t, `out = "abc".replace("b", "")`, nil, "ac")            // removal spelling
	expectRun(t, `out = "abc".replace("", "x")`, nil, "abc")           // an empty old run matches nothing
	expectRun(t, `out = bytes("a-b").replace(b'-', b'+')`, nil, []byte("a+b"))
	expectRun(t, `out = u"a-b".replace('-', "--")`, nil, []rune("a--b"))
	expectRun(t, `out = [1, 0, 2].replace(0, 9)`, nil, ARR{1, 9, 2})
	expectRun(t, `out = [1, 2, 3].replace([2, 3], [9])`, nil, ARR{1, 2, 3}) // no element equals [2, 3]
	expectRun(t, `out = [1, 2, 3].replace([1, 2], [9])`, nil, ARR{1, 2, 3})
	expectRun(t, `out = [1, 2, 1].replace(1, [8, 9])`, nil, ARR{ARR{8, 9}, 2, ARR{8, 9}}) // new is one element
	expectRun(t, `out = [[1, 2], 3].replace([1, 2], 0)`, nil, ARR{0, 3})                  // old is one element
	expectRun(t, `out = [1, 2, 3].replace(range(2, 4), 0)`, nil, ARR{1, 2, 3})            // a range is one element: no match
	expectRun(t, `f := x => x; out = [1, 2].replace(1, f)[0] == f`, nil, true)            // new may be a function
	expectRun(t, `a := [1, 0]; b := a; a.replace_in_place(0, 9); out = b`, nil, ARR{1, 9})
	expectRun(t, `a := [1, 0]; a.replace_in_place(0, [9]); out = a`, nil, ARR{1, ARR{9}})
	expectError(t, `[1, 2].replace(x => true, 0)`, nil, "invalid_argument_type: (replace) argument expects type a value to match (a function is a test: use replace_if), got")
	expectError(t, `a := [1]; a.replace_in_place(x => true, 0)`, nil, "invalid_argument_type: (replace_in_place) argument expects type a value to match (a function is a test: use replace_if_in_place)")
	expectError(t, `"ab".replace("a")`, nil, "wrong_num_arguments") // never variadic: position 2 is the replacement
	expectError(t, `"ab".replace(x => true, "y")`, nil, "invalid_argument_type: (replace) argument expects type a value to match (a function is a test: use replace_if)")
	expectError(t, `"ab".replace("a", x => true)`, nil, "invalid_argument_type: (replace) argument expects type text content") // new is text
	expectError(t, `freeze_shallow([1]).replace_in_place(1, 2)`, nil, "not_mutable")

	// pads: element width, one-element fill, default = the blank set's canonical member; short width = no-op
	expectRun(t, `out = "ab".pad_start(4)`, nil, "  ab")
	expectRun(t, `out = "ab".pad_end(4, '.')`, nil, "ab..")
	expectRun(t, `out = "їЇ".pad_start(4, 'x')`, nil, "xxїЇ") // width counts SYMBOLS, never octets
	expectRun(t, `out = "abc".pad_start(2)`, nil, "abc")      // width below length is a no-op
	expectRun(t, `out = bytes("7").pad_start(3, b'0')`, nil, []byte("007"))
	expectRun(t, `out = u"ab".pad_end(3)`, nil, []rune("ab "))
	expectRun(t, `out = [1].pad_end(3)`, nil, ARR{1, core.Undefined, core.Undefined}) // array's canonical blank
	expectRun(t, `out = [1].pad_start(3, 0)`, nil, ARR{0, 0, 1})
	expectRun(t, `a := bytes("7"); a.pad_start_in_place(2, b'0'); out = a`, nil, []byte("07"))
	expectError(t, `"ab".pad_end(4, "..")`, nil, "invalid_argument_type") // a run fill hides a truncation rule
	expectError(t, `bytes("a").pad_end(3, 'é')`, nil, "invalid_value")    // two octets do not fit one element
	expectError(t, `"ab".pad_start()`, nil, "wrong_num_arguments")
	expectError(t, `freeze_shallow([1]).pad_end_in_place(3, 0)`, nil, "not_mutable")

	// a width past the ceiling answers a catchable error; it used to panic the host (makeslice). Same
	// MaxSequenceLen ceiling as repeat's, checked as the width itself rather than as a product
	expectError(t, `"ab".pad_start(9223372036854775807)`, nil, "past the 4294967296 limit")
	expectError(t, `u"ab".pad_end(9223372036854775807)`, nil, "past the 4294967296 limit")
	expectError(t, `bytes("ab").pad_start(9223372036854775807)`, nil, "past the 4294967296 limit")
	expectError(t, `[1].pad_end(9223372036854775807)`, nil, "past the 4294967296 limit")
	expectError(t, `a := [1]; a.pad_end_in_place(9223372036854775807)`, nil, "past the 4294967296 limit")
	expectRun(t, `out = "ab".pad_start(-5)`, nil, "ab") // a width below the length stays a no-op, never a raise

	// split/split_once stay the triple's: array has other spellings (chunk, keep, the locators, separate)
	expectError(t, `[1, 2].split(0)`, nil, "type array has no method split")
	expectError(t, `[1, 2].split_once(0)`, nil, "type array has no method split_once")
	expectError(t, `[1, 2].split_if(x => true)`, nil, "type array has no method split_if")
	expectError(t, `range(0, 5).trim(0)`, nil, "type range has no method trim") // a formula has no incidental ends
}

// TestMemberFunctionMapFlatMap checks map's 1:1 contract (the result is the RECEIVER'S type; on a text receiver
// a sequence or undefined callback result raises) and flat_map, the map-then-concatenate member: each callback
// result is read like an add-side operand — a run concatenates, undefined contributes nothing, anything else is
// one element. flat_map(f) ≠ map(f).flatten(): flatten is single-level but flattens ANY nested element.
func TestMemberFunctionMapFlatMap(t *testing.T) {
	// map on array: unchanged — a nested result nests, undefined stays (1:1)
	expectRun(t, `out = [1, 2].map(x => [x, x])`, nil, ARR{ARR{1, 1}, ARR{2, 2}})
	expectRun(t, `out = [1, 2, 3].map(func(x) { if x > 1 { return x } })`, nil, ARR{core.Undefined, 2, 3})
	// map on the triple: the receiver's type
	expectRun(t, `out = "abc".map(func(c) { return c == 'b' ? 'x' : c })`, nil, "axc")
	expectRun(t, `out = u"abc".map(func(c) { return (c.int() + 1).rune() })`, nil, []rune("bcd"))
	expectError(t, `"abc".map(func(c) { return "xx" })`, nil, "invalid_value")              // 1:1 — a run is flat_map's
	expectError(t, `"abc".map(func(c) { if c != 'b' { return c } })`, nil, "invalid_value") // dropping is flat_map's

	// flat_map: run splices, undefined drops, element stays
	expectRun(t, `out = "abc".flat_map(func(c) { return c == 'b' ? "xxx" : c })`, nil, "axxxc")
	expectRun(t, `out = "abc".flat_map(func(c) { if c != 'b' { return c } })`, nil, "ac")
	expectRun(t, `out = bytes("ab").flat_map(func(b) { return bytes([b, b]) })`, nil, []byte("aabb"))
	expectRun(t, `out = [1, 2].flat_map(x => [x, x])`, nil, ARR{1, 1, 2, 2})              // own kind spreads
	expectRun(t, `out = [1, 2].flat_map(x => x * 10)`, nil, ARR{10, 20})                  // anything else is one element
	expectRun(t, `out = [1, 2].flat_map(func(x) { if x > 1 { return x } })`, nil, ARR{2}) // undefined contributes nothing
	expectRun(t, `out = [1, 2].flat_map(x => range(0, x))`, nil,                          // a range is one element
		ARR{core.NewIntRangeValue(0, 1, 1), core.NewIntRangeValue(0, 2, 1)})
	expectRun(t, `out = [[1, [2]]].flat_map(x => x)`, nil, ARR{1, ARR{2}})         // one level, unlike flatten(-1)
	expectError(t, `range(0, 3).map(x => x)`, nil, "type range has no method map") // spell it .array().map(...)
	expectError(t, `range(0, 3).flat_map(x => x)`, nil, "type range has no method flat_map")
}

// TestMemberFunctionCasingFamily checks the casing family — ONE word segmenter, five renderings — plus
// case_fold and fields, all symbol-class members: string and runes carry them, bytes never does.
func TestMemberFunctionCasingFamily(t *testing.T) {
	// the segmenter: closed boundary set (whitespace/_/-), lower→upper, upper-run+lower
	expectRun(t, `out = "hello_world".snake_case()`, nil, "hello_world")
	expectRun(t, `out = "helloWorld".snake_case()`, nil, "hello_world")
	expectRun(t, `out = "hello-world now".kebab_case()`, nil, "hello-world-now")
	expectRun(t, `out = "HTTPServer".snake_case()`, nil, "http_server")
	expectRun(t, `out = "parseXMLFile".snake_case()`, nil, "parse_xml_file")
	expectRun(t, `out = "hello_world".camel_case()`, nil, "helloWorld")
	expectRun(t, `out = "hello_world".pascal_case()`, nil, "HelloWorld")
	expectRun(t, `out = "__a__b".snake_case()`, nil, "a_b") // empty words dropped
	// rule 4: the boundary set is CLOSED — digits, apostrophes, periods stay inside the word
	expectRun(t, `out = "don't stop".title_case()`, nil, "Don't Stop")
	expectRun(t, `out = "v1.2 item2".title_case()`, nil, "V1.2 Item2")
	// the two policies: identifiers normalise the interior, the label preserves it
	expectRun(t, `out = "ATM fee".title_case()`, nil, "ATM Fee")
	expectRun(t, `out = "ATM fee".snake_case()`, nil, "atm_fee")
	// the label rendering keeps the WRITTEN boundaries: case transitions stay inside words —
	// a label preserves the author's emphasis, word boundaries included
	expectRun(t, `out = "hELLO world".title_case()`, nil, "HELLO World")
	expectRun(t, `out = "iPhone".title_case()`, nil, "IPhone")
	// title_case re-segments: an identifier turns into a label
	expectRun(t, `out = "atm_fee-total".title_case()`, nil, "Atm Fee Total")
	expectRun(t, `out = u"helloWorld".kebab_case()`, nil, []rune("hello-world"))
	expectError(t, `bytes("ab").snake_case()`, nil, "invalid_method") // symbol class — never on bytes
	expectError(t, `"ab".title_case("x")`, nil, "wrong_num_arguments")

	// case_fold: a transform (composes as a key/sort basis), the fold ≠ lower in both directions
	expectRun(t, `out = "Straße".case_fold() == "STRASSE".lower().case_fold()`, nil, false) // ß folds to ß, not ss (simple fold)
	expectRun(t, `out = "ſtop".case_fold() == "Stop".case_fold()`, nil, true)               // ſ and S fold together
	expectRun(t, `out = "ſtop".lower() == "Stop".lower()`, nil, false)                      // lower cannot see it
	expectRun(t, `out = "HeLLo".case_fold() == "hello".case_fold()`, nil, true)
	// the canonical representative is the smallest LOWERCASE member of the fold orbit (the
	// minimum when none exists), so the render reads like every mainstream casefold while
	// equality stays exactly EqualFold — İ keeps its own orbit, distinct from i
	expectRun(t, `out = u"Hi".case_fold()`, nil, []rune("hi"))
	expectRun(t, `out = "İ".case_fold() == "i".case_fold()`, nil, false)
	expectError(t, `bytes("ab").case_fold()`, nil, "invalid_method")

	// fields() is GONE: the blank set is one notion — NUL ∪ whitespace — projected into each
	// element domain, so string/runes split() already splits on Unicode whitespace and fields()
	// would be a near-duplicate; bytes keeps the ASCII projection (all the whitespace an octet
	// can express)
	expectError(t, `"a b".fields()`, nil, "invalid_method")
	expectRun(t, `out = "  a  b ".split()`, nil, ARR{"a", "b"})
	expectRun(t, "out = \"a\u00A0b\".split()", nil, ARR{"a", "b"})         // NBSP splits on string
	expectRun(t, "out = \"\u00A0x\u00A0\".trim()", nil, "x")               // ... and trims
	expectRun(t, `out = bytes("a b").split().len()`, nil, int64(2))        // octets: ASCII whitespace
	expectRun(t, "out = bytes(\"a\u00A0b\").split().len()", nil, int64(1)) // NBSP octets are content
}

// TestKeepReplacesFilter pins the rename: the keep-matching member is `keep`, and `filter` is gone outright
// rather than kept as an alias. `keep`/`remove` is a self-documenting antonym pair — the old `filter`/`remove`
// named one half for a mechanism and the other for an effect, so the direction had to be documented instead of
// read off the name. Kavun's business logic is written by non-developers, for whom "filter out" is the more
// common English idiom, i.e. the wrong one; the near-universal `filter`-means-keep convention in other
// languages is a programmer's convention, and the loud `invalid_method` is the intended migration path (the
// same treatment `delete`/`splice`/`trim_prefix` got).
func TestKeepReplacesFilter(t *testing.T) {
	// `keep` keeps what matches; `remove` drops it — same readings, opposite polarity
	expectRun(t, `out = [1, 2, 3, 4].keep_if(func(x) { return x % 2 == 0 })`, nil, ARR{2, 4})
	expectRun(t, `out = [1, 2, 3, 4].remove_if(func(x) { return x % 2 == 0 })`, nil, ARR{1, 3})
	expectRun(t, `out = [1, 2, 3, 4].keep(1, 3)`, nil, ARR{1, 3})
	expectRun(t, `out = [1, 2, 3, 4].remove(1, 3)`, nil, ARR{2, 4})
	expectRun(t, `out = "hello".keep('l')`, nil, "ll")
	expectRun(t, `out = "hello".remove('l')`, nil, "heo")
	expectRun(t, `out = u"hello".keep('l')`, nil, []rune("ll"))
	expectRun(t, `out = bytes("hello").keep(b'l')`, nil, []byte("ll"))
	expectRun(t, `out = dict({a: 1, b: 2, c: 3}).keep_if(func(k, v) { return v > 1 }).keys()`, nil, ARR{"b", "c"})
	expectRun(t, `out = dict({a: 1, b: 2, c: 3}).remove_if(func(k, v) { return v > 1 }).keys()`, nil, ARR{"a"})

	// Neither has a default: the argument is required on every type; the test forms spell what a
	// no-argument call could only guess at.
	expectRun(t, `out = [1, 0, undefined, "", 2].keep_if(is_true)`, nil, ARR{1, 2})
	expectRun(t, `out = " a b ".remove_if(c => c.is_space())`, nil, "ab")
	expectRun(t, `out = u"  x y ".remove_if(c => c.is_space())`, nil, []rune("xy"))
	expectRun(t, `out = bytes(" a b ").remove_if(c => c.is_space())`, nil, []byte("ab"))
	expectError(t, `dict({a: 1}).keep()`, nil, "wrong_num_arguments")
	expectError(t, `dict({a: 1}).remove()`, nil, "wrong_num_arguments")

	// the _in_place twin renamed with it
	expectRun(t, `a := [1, 2, 3]; b := a; a.keep_if_in_place(func(x) { return x > 1 }); out = b`, nil, ARR{2, 3})
	expectRun(t, `d := dict({a: 1, b: 2}); d.keep_in_place("a"); out = d`, nil, MAP{"a": 1})
	expectError(t, `freeze_shallow([1]).keep_if_in_place(func(x) { return true })`, nil, "not_mutable")

	// `filter` is retired outright on every type that had it — a loud invalid_method, never an alias
	for _, recv := range []string{`[1, 2]`, `"ab"`, `u"ab"`, `bytes("ab")`, `dict({a: 1})`} {
		expectError(t, recv+`.filter(func(x) { return true })`, nil, "no method filter")
	}
	expectError(t, `[1, 2].filter_in_place(func(x) { return true })`, nil, "no method filter_in_place")
	expectError(t, `dict({a: 1}).filter_in_place("a")`, nil, "no method filter_in_place")
	// and it was never a free function, before or after
	expectError(t, `filter([1, 2], func(x) { return true })`, nil, "unresolved reference 'filter'")
	expectError(t, `keep([1, 2], func(x) { return true })`, nil, "unresolved reference 'keep'")

	// range still has neither: a materialising member would have to invent a result type
	expectError(t, `(1..6).keep(func(x) { return x % 2 == 0 })`, nil, "invalid_method")
	expectError(t, `(1..6).filter(func(x) { return x % 2 == 0 })`, nil, "invalid_method")
}

// TestMemberFunctionRosterCompletions checks the per-type roster completions: string's gains (its roster is
// runes' minus the twins, the views, sum/avg, the _shallow pair and the byte/rune conversions), range's
// closed-form roster (computed on start/stop/step, nothing materialized), dict's transform block, and the
// remaining derived _in_place twins (keep/dedup/unique).
func TestMemberFunctionRosterCompletions(t *testing.T) {
	// string's gains — unsuffixed only
	expectRun(t, `out = "bca".sort()`, nil, "abc")
	expectRun(t, `out = "aabca".dedup()`, nil, "abca")
	expectRun(t, `out = "aabca".unique()`, nil, "abc")
	expectRun(t, `out = "abc".first()`, nil, 'a')
	expectRun(t, `out = "".first("-")`, nil, "-")
	expectRun(t, `out = "abc".last()`, nil, 'c')
	expectRun(t, `out = "bca".min()`, nil, 'a')
	expectRun(t, `out = "bca".max()`, nil, 'c')
	expectRun(t, `out = "abcd".slice(1, 3)`, nil, "bc")
	expectError(t, `out = "abcd".slice(1, 99)`, nil, "index_out_of_bounds: (slice) end 99 out of range") // slice is strict, as "abcd"[1:99] is
	expectRun(t, `out = "abcde".chunk(2)`, nil, ARR{"ab", "cd", "e"})
	expectRun(t, `out = "abcd".splice(1, 2, "xy")`, nil, "axyd")
	expectRun(t, `out = "abc".reduce("", func(acc, c) { return c.string() + acc })`, nil, "cba")
	expectError(t, `"abc".sum()`, nil, "invalid_method") // no Numeric elements, no aggregation
	expectError(t, `"abc".sort_in_place()`, nil, "type string has no method sort_in_place")
	expectError(t, `"abc".slice_view(0, 1)`, nil, "invalid_method") // sharing is unobservable: slice IS slice_view

	// range's closed forms — every transform answers a range, chunk an array of ranges
	expectRun(t, `out = range(0, 10, 3).reverse() == range(9, -1, 3)`, nil, true)
	expectRun(t, `out = range(10, 0, 3).sort() == range(1, 11, 3)`, nil, true)
	expectRun(t, `out = range(0, 5).sort() == range(0, 5)`, nil, true)
	expectRun(t, `out = range(0, 5).dedup() == range(0, 5)`, nil, true) // the identity: a progression never repeats
	expectRun(t, `out = range(0, 5).unique() == range(0, 5)`, nil, true)
	expectRun(t, `out = range(0, 10).slice(2, 5) == range(2, 5)`, nil, true)
	expectRun(t, `out = range(0, 10, 3).slice(1, 3) == range(3, 9, 3)`, nil, true)
	expectError(t, `range(0, 10).slice(8, 99)`, nil, "index_out_of_bounds: (slice) end 99 out of range [-10, 10] for length 10") // strict, as every slice
	expectError(t, `range(0, 10).slice(5, 2)`, nil, "index_out_of_bounds: (slice) start 5 is after end 2")
	expectRun(t, `out = range(0, 10).slice(-2) == range(8, 10)`, nil, true)
	expectRun(t, `out = range(10, 0, 3).slice(1, 3) == range(7, 1, 3)`, nil, true) // direction kept
	expectRun(t, `c := range(0, 5).chunk(2); out = [c.len(), c[0] == range(0, 2), c[2] == range(4, 5)]`, nil,
		ARR{3, true, true})
	expectRun(t, `out = range(0, 10, 3).first()`, nil, 0)
	expectRun(t, `out = range(0, 10, 3).last()`, nil, 9)
	expectRun(t, `out = range(10, 0, 3).min()`, nil, 1)
	expectRun(t, `out = range(10, 0, 3).max()`, nil, 10)
	expectRun(t, `out = range(0, 0).min("-")`, nil, "-")
	expectRun(t, `out = range(1, 5).sum()`, nil, 10)
	expectRun(t, `out = range(1, 5).avg()`, nil, 2) // the same int division array's avg performs
	expectRun(t, `out = range(1, 4).reduce(0, func(acc, x) { return acc + x })`, nil, 6)
	expectError(t, `range(0, 5).keep(x => true)`, nil, "invalid_method") // result type would depend on the data
	expectError(t, `range(0, 5).slice_view(0, 1)`, nil, "invalid_method")

	// dict's transform block: map transforms the ATTACHMENT, keys fixed (f/1 = key, f/2 = key and value);
	// reduce folds over sorted keys
	expectRun(t, `out = dict({a: 1, b: 2}).map(func(k, v) { return v * 10 })`, nil, MAP{"a": 10, "b": 20})
	expectRun(t, `out = dict({a: 1}).map(func(k) { return k.upper() })`, nil, MAP{"a": "A"})
	expectRun(t, `out = dict({b: 2, a: 1}).reduce("", func(acc, k) { return acc + k })`, nil, "ab") // sorted keys
	expectRun(t, `out = dict({a: 1, b: 2}).reduce(0, func(acc, k, v) { return acc + v })`, nil, 3)
	expectError(t, `dict({a: 1}).flat_map(func(k) { return k })`, nil, "invalid_method") // a map has no run to concatenate

	// the remaining derived twins: keep/dedup/unique in place, returning the receiver
	expectRun(t, `a := [1, 2, 3]; b := a; a.keep_if_in_place(x => x > 1); out = b`, nil, ARR{2, 3})
	expectRun(t, `a := [1, 1, 2]; out = a.dedup_in_place()`, nil, ARR{1, 2})
	expectRun(t, `a := [2, 1, 2]; a.unique_in_place(); out = a`, nil, ARR{2, 1})
	expectRun(t, `a := bytes("aab"); a.dedup_in_place(); out = a`, nil, []byte("ab"))
	expectRun(t, `a := runes("aba"); a.unique_in_place(); out = a`, nil, []rune("ab"))
	expectRun(t, `a := bytes("a b"); a.keep_in_place(b' '); out = a`, nil, []byte(" "))
	expectRun(t, `d := dict({a: 1, b: 2}); d.keep_in_place("a"); out = d`, nil, MAP{"a": 1})
	expectError(t, `freeze_shallow([1]).keep_if_in_place(x => true)`, nil, "not_mutable")
	expectError(t, `freeze_shallow([1]).dedup_in_place()`, nil, "not_mutable")
	expectError(t, `freeze(bytes("a")).unique_in_place()`, nil, "not_mutable")
	expectError(t, `freeze_shallow(dict({a: 1})).keep_in_place("a")`, nil, "not_mutable")
}

// TestMemberFunctionSpliceBytesRunes checks splice()/splice_in_place() on bytes/runes — same argument shape and
// pure/mutating split as array's (see TestMemberFunctionAppendDeleteSplice's array splice() cases and
// TestMemberFunctionSpliceInPlace). Insert items are read the same way concat()'s are (bytesAddItems/
// runesAddItems), so passing a bytes/runes value as one of splice's insert items spreads it, rather than erroring
// or nesting it as one opaque element.
func TestMemberFunctionSpliceBytesRunes(t *testing.T) {
	// bytes: splice() is pure
	expectRun(t, `v := bytes("abc"); result := v.splice(0, 1); out = [result, v]`, nil,
		ARR{[]byte("bc"), []byte("abc")})
	expectRun(t, `v := bytes("abc"); out = v.splice(1, 0, 'x')`, nil, []byte("axbc"))
	expectRun(t, `v := bytes("abc"); out = v.splice(1, 0, bytes("xy"))`, nil, []byte("axybc"))
	expectRun(t, `out = freeze(bytes("abc")).splice(0, 1)`, nil, []byte("bc")) // pure: works on immutable too
	expectError(t, `bytes("abc").splice(0, -1)`, nil, "invalid_value: (splice) delete count must be non-negative")

	// bytes: splice_in_place() mutates and returns the receiver
	expectRun(t, `v := bytes("abc"); res := v.splice_in_place(0, 1); out = [res, v]`, nil,
		ARR{[]byte("bc"), []byte("bc")})
	expectError(t, `freeze(bytes("abc")).splice_in_place(0)`, nil,
		"not_mutable: (splice_in_place) type immutable-bytes is immutable")

	// runes: splice() is pure
	expectRun(t, `v := runes("abc"); result := v.splice(0, 1); out = [result, v]`, nil,
		ARR{[]rune("bc"), []rune("abc")})
	expectRun(t, `v := runes("abc"); out = v.splice(1, 0, 'x')`, nil, []rune("axbc"))
	expectRun(t, `v := runes("abc"); out = v.splice(1, 0, runes("xy"))`, nil, []rune("axybc"))
	expectRun(t, `out = freeze(runes("abc")).splice(0, 1)`, nil, []rune("bc")) // pure: works on immutable too

	// runes: splice_in_place() mutates and returns the receiver
	expectRun(t, `v := runes("abc"); res := v.splice_in_place(0, 1); out = [res, v]`, nil,
		ARR{[]rune("bc"), []rune("bc")})
	expectError(t, `freeze(runes("abc")).splice_in_place(0)`, nil,
		"not_mutable: (splice_in_place) type immutable-runes is immutable")
}

// TestMemberFunctionSortInPlaceReverseInPlace checks the sort_in_place()/reverse_in_place() mutating twins,
// added 2026-08-17 alongside the freeze_in_place->freeze_shallow rename (found missing during that audit: sort
// and reverse were the only two Seq-shaped operations with no `_in_place` twin despite `docs/conventions.md`
// citing them by name as the canonical example of the convention — a stale example describing behavior that
// didn't actually exist until now). Both mutate the receiver's own backing storage directly, visible through
// every existing alias without reassignment (same shape as concat_in_place/splice_in_place), and reject an
// immutable receiver.
func TestMemberFunctionSortInPlaceReverseInPlace(t *testing.T) {
	// array
	expectRun(t, `a := [3, 1, 2]; a.sort_in_place(); out = a`, nil, ARR{1, 2, 3})
	expectRun(t, `a := [3, 1, 2]; b := a; a.sort_in_place(); out = b`, nil, ARR{1, 2, 3}) // visible via alias, no reassignment
	expectError(t, `freeze_shallow([3, 1, 2]).sort_in_place()`, nil, "not_mutable")
	expectError(t, `[1].sort_in_place(1)`, nil, "wrong_num_arguments")

	expectRun(t, `a := [1, 2, 3]; a.reverse_in_place(); out = a`, nil, ARR{3, 2, 1})
	expectRun(t, `a := [1, 2, 3]; b := a; a.reverse_in_place(); out = b`, nil, ARR{3, 2, 1})
	expectError(t, `freeze_shallow([1, 2, 3]).reverse_in_place()`, nil, "not_mutable")
	expectError(t, `[1].reverse_in_place(1)`, nil, "wrong_num_arguments")

	// bytes
	expectRun(t, `b := bytes("cba"); b.sort_in_place(); out = b`, nil, []byte("abc"))
	expectError(t, `freeze(bytes("cba")).sort_in_place()`, nil, "not_mutable")
	expectRun(t, `b := bytes("abc"); b.reverse_in_place(); out = b`, nil, []byte("cba"))
	expectError(t, `freeze(bytes("abc")).reverse_in_place()`, nil, "not_mutable")

	// runes
	expectRun(t, `r := runes("cba"); r.sort_in_place(); out = r`, nil, []rune("abc"))
	expectError(t, `freeze(runes("cba")).sort_in_place()`, nil, "not_mutable")
	expectRun(t, `r := runes("abc"); r.reverse_in_place(); out = r`, nil, []rune("cba"))
	expectError(t, `freeze(runes("abc")).reverse_in_place()`, nil, "not_mutable")

	// pure sort()/reverse() are unaffected: still return a fresh copy, source untouched
	expectRun(t, `a := [3, 1, 2]; b := a.sort(); out = a`, nil, ARR{3, 1, 2})
	expectRun(t, `a := [1, 2, 3]; b := a.reverse(); out = a`, nil, ARR{1, 2, 3})
}

func TestImmutable(t *testing.T) {
	// scalars are already immutable values: the predicate says so, and the shallow-freeze twin
	// refuses them rather than pretending to act (see TestBuiltinFunctionFreezeShallow)
	expectRun(t, `out = is_immutable(1)`, nil, true)
	expectRun(t, `a := 5; out = is_immutable(a)`, nil, true)
	expectError(t, `freeze_shallow(1)`, nil, "invalid_argument_type: (freeze_shallow) argument first expects type array, dict, or record")

	// `immutable(x)` is retired: it did exactly what freeze_shallow does, so the name is gone
	expectError(t, `immutable([1, 2])`, nil, "unresolved reference 'immutable'")
	expectError(t, `out = immutable([1, 2])`, nil, "unresolved reference 'immutable'")

	// array
	expectError(t, `a := freeze_shallow([1, 2, 3]); a[1] = 5`, nil, "not_assignable: type immutable-array does not support assignment via indexing or field access")
	expectError(t, `a := freeze_shallow(["foo", [1,2,3]]); a[1] = "bar"`, nil, "not_assignable: type immutable-array does not support assignment via indexing or field access")
	expectRun(t, `a := freeze_shallow(["foo", [1,2,3]]); a[1][1] = "bar"; out = a`, nil, ARR{"foo", ARR{1, "bar", 3}})
	expectError(t, `a := freeze_shallow(["foo", freeze_shallow([1,2,3])]); a[1][1] = "bar"`, nil, "not_assignable: type immutable-array does not support assignment via indexing or field access")
	expectError(t, `a := ["foo", freeze_shallow([1,2,3])]; a[1][1] = "bar"`, nil, "not_assignable: type immutable-array does not support assignment via indexing or field access")
	expectRun(t, `a := freeze_shallow([1,2,3]); b := copy(a); b[1] = 5; out = b`, nil, ARR{1, 5, 3})
	expectRun(t, `a := freeze_shallow([1,2,3]); b := copy(a); b[1] = 5; out = a`, nil, ARR{1, 2, 3})
	expectRun(t, `out = freeze_shallow([1,2,3]) == [1,2,3]`, nil, true)
	expectRun(t, `out = freeze_shallow([1,2,3]) == freeze_shallow([1,2,3])`, nil, true)
	expectRun(t, `out = [1,2,3] == freeze_shallow([1,2,3])`, nil, true)
	expectRun(t, `out = freeze_shallow([1,2,3]) == [1,2]`, nil, false)
	expectRun(t, `out = freeze_shallow([1,2,3]) == freeze_shallow([1,2])`, nil, false)
	expectRun(t, `out = [1,2,3] == freeze_shallow([1,2])`, nil, false)
	expectRun(t, `out = freeze_shallow([1, 2, 3, 4])[1]`, nil, 2)
	expectRun(t, `out = freeze_shallow([1, 2, 3, 4])[1:3]`, nil, ARR{2, 3})
	expectRun(t, `a := freeze_shallow([1,2,3]); a = 5; out = a`, nil, 5)

	// map
	expectError(t, `a := freeze_shallow({b: 1, c: 2}); a.b = 5`, nil, "not_assignable: type immutable-record does not support assignment via indexing or field access")
	expectError(t, `a := freeze_shallow({b: 1, c: 2}); a["b"] = "bar"`, nil, "not_assignable: type immutable-record does not support assignment via indexing or field access")
	expectRun(t, `a := freeze_shallow({b: 1, c: [1,2,3]}); a.c[1] = "bar"; out = a`, nil, MAP{"b": 1, "c": ARR{1, "bar", 3}})
	expectError(t, `a := freeze_shallow({b: 1, c: freeze_shallow([1,2,3])}); a.c[1] = "bar"`, nil, "not_assignable: type immutable-array does not support assignment via indexing or field access")
	expectError(t, `a := {b: 1, c: freeze_shallow([1,2,3])}; a.c[1] = "bar"`, nil, "not_assignable: type immutable-array does not support assignment via indexing or field access")
	expectRun(t, `out = freeze_shallow({a:1,b:2}) == {a:1,b:2}`, nil, true)
	expectRun(t, `out = freeze_shallow({a:1,b:2}) == freeze_shallow({a:1,b:2})`, nil, true)
	expectRun(t, `out = {a:1,b:2} == freeze_shallow({a:1,b:2})`, nil, true)
	expectRun(t, `out = freeze_shallow({a:1,b:2}) == {a:1,b:3}`, nil, false)
	expectRun(t, `out = freeze_shallow({a:1,b:2}) == freeze_shallow({a:1,b:3})`, nil, false)
	expectRun(t, `out = {a:1,b:2} == freeze_shallow({a:1,b:3})`, nil, false)
	expectRun(t, `out = freeze_shallow({a:1,b:2}).b`, nil, 2)
	expectRun(t, `out = freeze_shallow({a:1,b:2})["b"]`, nil, 2)
	expectRun(t, `a := freeze_shallow({a:1,b:2}); a = 5; out = 5`, nil, 5)
	expectError(t, `a := freeze_shallow({a:1,b:2}); out = a.c`, nil, `key_not_found: (field access) "c" not found in immutable-record`)

	expectRun(t, `a := freeze_shallow({b: 5, c: "foo"}); out = a.b`, nil, 5)
	expectError(t, `a := freeze_shallow({b: 5, c: "foo"}); a.b = 10`, nil, "not_assignable: type immutable-record does not support assignment via indexing or field access")
}

func TestBytesN(t *testing.T) {
	// the sizing form is gone; preallocation spells the fill explicitly
	expectRun(t, `out = bytes(b'\x00', 0)`, nil, make([]byte, 0))
	expectRun(t, `out = bytes(b'\x00', 10)`, nil, make([]byte, 10))
	expectRun(t, `out = bytes(b'\x00', 1000)`, nil, make([]byte, 1000))
	expectError(t, `out = bytes(b'\x00', -1)`, nil, "repeat count must be non-negative")
	expectError(t, `out = bytes(-1)`, nil, "conversion: cannot convert int to bytes")
}

func TestRunesN(t *testing.T) {
	// runes(n) is the CONVERSION — runes("10") — never sizing: the conversion
	// claims the spelling. Pre-filled runes are u"\0".repeat(n)
	expectRun(t, `out = runes(0)`, nil, []rune("0"))
	expectRun(t, `out = runes(10)`, nil, []rune("10"))
	expectRun(t, `out = runes(1000).len()`, nil, 4)
	expectRun(t, `out = u"\u0000".repeat(10)`, nil, make([]rune, 10))
	expectRun(t, `out = runes(-1)`, nil, []rune("-1")) // the conversion — runes(n) never sizes; the conversion claims the spelling
}

func TestCall(t *testing.T) {
	expectRun(t, `a := { b: func(x) { return x + 2 } }; out = a.b(5)`, nil, 7)
	expectRun(t, `a := { b: { c: func(x) { return x + 2 } } }; out = a.b.c(5)`, nil, 7)
	expectRun(t, `a := { b: { c: func(x) { return x + 2 } } }; out = a["b"].c(5)`, nil, 7)
	expectError(t, `a := 1
b := func(a, c) {
   c(a)
}

c := func(a) {
   a()
}
b(a, c)
`, nil, "Runtime Error: not_callable: type int is not callable\n\tat test:7:5 in c\n\tat test:3:5 in b\n\tat test:9:2 in test")
}

func TestCondExpr(t *testing.T) {
	expectRun(t, `out = true ? 5 : 10`, nil, 5)
	expectRun(t, `out = false ? 5 : 10`, nil, 10)
	expectRun(t, `out = (1 == 1) ? 2 + 3 : 12 - 2`, nil, 5)
	expectRun(t, `out = (1 != 1) ? 2 + 3 : 12 - 2`, nil, 10)
	expectRun(t, `out = (1 == 1) ? true ? 10 - 8 : 1 + 3 : 12 - 2`, nil, 2)
	expectRun(t, `out = (1 == 1) ? false ? 10 - 8 : 1 + 3 : 12 - 2`, nil, 4)

	expectRun(t, `
out = 0
f1 := func() { out += 10 }
f2 := func() { out = -out }
true ? f1() : f2()
`, nil, 10)
	expectRun(t, `
out = 5
f1 := func() { out += 10 }
f2 := func() { out = -out }
false ? f1() : f2()
`, nil, -5)
	expectRun(t, `
f1 := func(a) { return a + 2 }
f2 := func(a) { return a - 2 }
f3 := func(a) { return a + 10 }
f4 := func(a) { return -a }

f := func(c) {
	return c == 0 ? f1(c) : f2(c) ? f3(c) : f4(c)
}

out = [f(0), f(1), f(2)]
`, nil, ARR{2, 11, -2})

	expectRun(t, `f := func(a) { return -a }; out = f(true ? 5 : 3)`, nil, -5)
	expectRun(t, `out = [false?5:10, true?1:2]`, nil, ARR{10, 1})

	expectRun(t, `
out = 1 > 2 ?
	1 + 2 + 3 :
	10 - 5`, nil, 5)
}

func TestEquality(t *testing.T) {
	testEquality(t, `1`, `1`, true)
	testEquality(t, `1`, `2`, false)

	testEquality(t, `1.0`, `1.0`, true)
	testEquality(t, `1.0`, `1.1`, false)

	testEquality(t, `true`, `true`, true)
	testEquality(t, `true`, `false`, false)

	testEquality(t, `"foo"`, `"foo"`, true)
	testEquality(t, `"foo"`, `"bar"`, false)

	testEquality(t, `'f'`, `'f'`, true)
	testEquality(t, `'f'`, `'b'`, false)

	testEquality(t, `[]`, `[]`, true)
	testEquality(t, `[1]`, `[1]`, true)
	testEquality(t, `[1]`, `[1, 2]`, false)
	testEquality(t, `["foo", "bar"]`, `["foo", "bar"]`, true)
	testEquality(t, `["foo", "bar"]`, `["bar", "foo"]`, false)

	testEquality(t, `{}`, `{}`, true)
	testEquality(t, `{a: 1, b: 2}`, `{b: 2, a: 1}`, true)
	testEquality(t, `{a: 1, b: 2}`, `{b: 2}`, false)
	testEquality(t, `{a: 1, b: {}}`, `{b: {}, a: 1}`, true)

	testEquality(t, `1`, `"foo"`, false)

	// Exact-chain cross-type equality: bool < byte < rune < int < decimal, each recognizes every
	// type below it directly (flattened, not chained), commutative both directions.
	testEquality(t, `true`, `byte(1)`, true)
	testEquality(t, `false`, `byte(0)`, true)
	testEquality(t, `byte(1)`, `rune(1)`, true)
	testEquality(t, `rune(65)`, `65`, true)
	testEquality(t, `true`, `1`, true)
	testEquality(t, `true`, `2`, false)
	testEquality(t, `5`, `decimal("5")`, true)
	testEquality(t, `true`, `decimal("1")`, true)
	testEquality(t, `byte(5)`, `decimal("5")`, true)
	testEquality(t, `rune(65)`, `decimal("65")`, true)

	// float: always exact against bool/byte/rune (whole range fits the float64 mantissa); exact via
	// math/big.Rat (not a lossy float64 round-trip) against int/decimal -- this is the whole reason
	// the round-trip-check design was dropped in favor of big.Rat (see docs/types.md).
	testEquality(t, `true`, `1.0`, true)
	testEquality(t, `byte(1)`, `1.0`, true)
	testEquality(t, `rune(65)`, `65.0`, true)
	testEquality(t, `9007199254740992`, `float(9007199254740992)`, true)
	testEquality(t, `9007199254740993`, `float(9007199254740992)`, false) // no silent 2^53 collapse
	testEquality(t, `decimal("0.5")`, `0.5`, true)                        // 0.5 has an exact binary form
	testEquality(t, `decimal("0.1")`, `0.1`, false)                       // float 0.1 isn't exactly a tenth

	// NaN: float's own same-type NaN is a total order (NaN == NaN is true). There is no decimal counterpart
	// any more — no decimal operation produces NaN, so a script can never hold one; the float parse is the only
	// remaining way to get a NaN at all.
	testEquality(t, `float("nan")`, `float("nan")`, true)
	testEquality(t, `float("nan")`, `5.0`, false)

	// Text tier: string/runes/bytes all recognize the exact chain + float via canonical text form.
	testEquality(t, `5`, `"5"`, true)
	testEquality(t, `true`, `"true"`, true)
	testEquality(t, `true`, `"false"`, false) // the actual old bug: AsBool()-truthiness used to leak this true
	testEquality(t, `decimal("2.5")`, `"2.5"`, true)
	testEquality(t, `bytes("hello")`, `"hello"`, true)
	testEquality(t, `bytes("hello")`, `runes("hello")`, true)
	testEquality(t, `bytes("5")`, `5`, true)
	testEquality(t, `bytes("hello")`, `[104, 101, 108, 108, 111]`, false) // bytes no longer leaks into array equality

	expectRun(t, "out = true == true", nil, true)
	expectRun(t, "out = true != false", nil, true)
	expectRun(t, "out = false != true", nil, true)

	expectRun(t, "out = true == 1", nil, true)
	expectRun(t, "out = 1 == true", nil, true)

	expectRun(t, "out = true == 2", nil, false)
	expectRun(t, "out = 2 != true", nil, true)
	expectRun(t, "out = true != 2", nil, true)
	expectRun(t, "out = 2 == true", nil, false)

	expectRun(t, "out = 0 == false", nil, true)
	expectRun(t, "out = 0 != true", nil, true)
	expectRun(t, "out = false == 0", nil, true)
	expectRun(t, "out = true != 0", nil, true)

	expectRun(t, `out = [1] == ["1"]`, nil, true)
	expectRun(t, `out = [1] != ["2"]`, nil, true)

	expectRun(t, `out = [1, [2]] == [1, ["2"]]`, nil, true)
	expectRun(t, `out = [1, [2]] != [1, ["3"]]`, nil, true)

	expectRun(t, `out = {a: 1} == {a: "1"}`, nil, true)
	expectRun(t, `out = {a: 1} != {a: "2"}`, nil, true)

	expectRun(t, `out = {a: 1, b: {c: 2}} == {a: 1, b: {c: "2"}}`, nil, true)
	expectRun(t, `out = {a: 1, b: {c: 2}} != {a: 1, b: {c: "3"}}`, nil, true)
}

func testEquality(t *testing.T, lhs, rhs string, expected bool) {
	// 1. equality is commutative
	// 2. equality and inequality must be always opposite
	expectRun(t, fmt.Sprintf("out = %s == %s", lhs, rhs), nil, expected)
	expectRun(t, fmt.Sprintf("out = %s == %s", rhs, lhs), nil, expected)
	expectRun(t, fmt.Sprintf("out = %s != %s", lhs, rhs), nil, !expected)
	expectRun(t, fmt.Sprintf("out = %s != %s", rhs, lhs), nil, !expected)
}

func TestForIn(t *testing.T) {
	// array
	expectRun(t, `out = 0; for x in [1, 2, 3] { out += x }`, nil, 6)                     // value
	expectRun(t, `out = 0; for i, x in [1, 2, 3] { out += i + x }`, nil, 9)              // index, value
	expectRun(t, `out = 0; func() { for i, x in [1, 2, 3] { out += i + x } }()`, nil, 9) // index, value
	expectRun(t, `out = 0; for i, _ in [1, 2, 3] { out += i }`, nil, 3)                  // index, _
	expectRun(t, `out = 0; func() { for i, _ in [1, 2, 3] { out += i  } }()`, nil, 3)    // index, _

	// record: the single-variable form yields KEYS (a map's element is its key)
	expectRun(t, `out = 0; for k in {a:2,b:3,c:4} { out += k[0] - 'a' }`, nil, 3)                             // key (order-free)
	expectRun(t, `out = ""; for k, v in {a:2,b:3,c:4} { out = k; if v==3 { break } }`, nil, "b")              // key, value
	expectRun(t, `out = ""; for k, _ in {a:2} { out += k }`, nil, "a")                                        // key, _
	expectRun(t, `out = 0; for _, v in {a:2,b:3,c:4} { out += v }`, nil, 9)                                   // _, value
	expectRun(t, `out = ""; func() { for k, v in {a:2,b:3,c:4} { out = k; if v==3 { break } } }()`, nil, "b") // key, value

	// string
	expectRun(t, `out = ""; for c in "abcde" { out += c }`, nil, "abcde")
	expectRun(t, `out = ""; for i, c in "abcde" { if i == 2 { continue }; out += c }`, nil, "abde")

	// a name appears once per binding list; '_' may repeat
	expectError(t, `for k, k in [5] {}`, nil, "Compile Error: 'k' used more than once in for-in\n\tat test:1:8")
	expectError(t, `func() { for k, k in [5] {} }()`, nil, "'k' used more than once in for-in")
	expectRun(t, `out = 0; for _, _ in [5, 6] { out += 1 }`, nil, 2)
}

func TestFor(t *testing.T) {
	expectRun(t, `
	out = 0
	for {
		out++
		if out == 5 {
			break
		}
	}`, nil, 5)

	expectRun(t, `
	out = 0
	for {
		out++
		if out == 5 {
			break
		}
	}`, nil, 5)

	expectRun(t, `
	out = 0
	a := 0
	for {
		a++
		if a == 3 { continue }
		if a == 5 { break }
		out += a
	}`, nil, 7) // 1 + 2 + 4

	expectRun(t, `
	out = 0
	a := 0
	for {
		a++
		if a == 3 { continue }
		out += a
		if a == 5 { break }
	}`, nil, 12) // 1 + 2 + 4 + 5

	expectRun(t, `
	out = 0
	for true {
		out++
		if out == 5 {
			break
		}
	}`, nil, 5)

	expectRun(t, `
	a := 0
	for true {
		a++
		if a == 5 {
			break
		}
	}
	out = a`, nil, 5)

	expectRun(t, `
	out = 0
	a := 0
	for true {
		a++
		if a == 3 { continue }
		if a == 5 { break }
		out += a
	}`, nil, 7) // 1 + 2 + 4

	expectRun(t, `
	out = 0
	a := 0
	for true {
		a++
		if a == 3 { continue }
		out += a
		if a == 5 { break }
	}`, nil, 12) // 1 + 2 + 4 + 5

	expectRun(t, `
	out = 0
	func() {
		for true {
			out++
			if out == 5 {
				return
			}
		}
	}()`, nil, 5)

	expectRun(t, `
	out = 0
	for a:=1; a<=10; a++ {
		out += a
	}`, nil, 55)

	expectRun(t, `
	out = 0
	for a:=1; a<=3; a++ {
		for b:=3; b<=6; b++ {
			out += b
		}
	}`, nil, 54)

	expectRun(t, `
	out = 0
	func() {
		for {
			out++
			if out == 5 {
				break
			}
		}
	}()`, nil, 5)

	expectRun(t, `
	out = 0
	func() {
		for true {
			out++
			if out == 5 {
				break
			}
		}
	}()`, nil, 5)

	expectRun(t, `
	out = func() {
		a := 0
		for {
			a++
			if a == 5 {
				break
			}
		}
		return a
	}()`, nil, 5)

	expectRun(t, `
	out = func() {
		a := 0
		for true {
			a++
			if a== 5 {
				break
			}
		}
		return a
	}()`, nil, 5)

	expectRun(t, `
	out = func() {
		a := 0
		func() {
			for {
				a++
				if a == 5 {
					break
				}
			}
		}()
		return a
	}()`, nil, 5)

	expectRun(t, `
	out = func() {
		a := 0
		func() {
			for true {
				a++
				if a == 5 {
					break
				}
			}
		}()
		return a
	}()`, nil, 5)

	expectRun(t, `
	out = func() {
		sum := 0
		for a:=1; a<=10; a++ {
			sum += a
		}
		return sum
	}()`, nil, 55)

	expectRun(t, `
	out = func() {
		sum := 0
		for a:=1; a<=4; a++ {
			for b:=3; b<=5; b++ {
				sum += b
			}
		}
		return sum
	}()`, nil, 48) // (3+4+5) * 4

	expectRun(t, `
	a := 1
	for ; a<=10; a++ {
		if a == 5 {
			break
		}
	}
	out = a`, nil, 5)

	expectRun(t, `
	out = 0
	for a:=1; a<=10; a++ {
		if a == 3 {
			continue
		}
		out += a
		if a == 5 {
			break
		}
	}`, nil, 12) // 1 + 2 + 4 + 5

	expectRun(t, `
	out = 0
	for a:=1; a<=10; {
		if a == 3 {
			a++
			continue
		}
		out += a
		if a == 5 {
			break
		}
		a++
	}`, nil, 12) // 1 + 2 + 4 + 5
}

func TestFunction(t *testing.T) {
	// function with no "return" statement returns "invalid" value.
	expectRun(t, `f1 := func() {}; out = f1();`, nil, core.Undefined)
	expectRun(t, `f1 := func() {}; f2 := func() { return f1(); }; f1(); out = f2();`, nil, core.Undefined)
	expectRun(t, `f := func(x) { x; }; out = f(5);`, nil, core.Undefined)

	expectRun(t, `f := func(...x) { return x; }; out = f(1,2,3);`, nil, ARR{1, 2, 3})
	expectRun(t, `f := func(a, b, ...x) { return [a, b, x]; }; out = f(8,9,1,2,3);`, nil, ARR{8, 9, ARR{1, 2, 3}})
	expectRun(t, `f := func(v) { x := 2; return func(a, ...b){ return [a, b, v+x]}; }; out = f(5)("a", "b");`, nil, ARR{"a", ARR{"b"}, 7})
	expectRun(t, `f := func(...x) { return x; }; out = f();`, nil, core.NewArrayValue([]core.Value{}, true))
	expectRun(t, `f := func(a, b, ...x) { return [a, b, x]; }; out = f(8, 9);`, nil, ARR{8, 9, ARR{}})
	expectRun(t, `f := func(v) { x := 2; return func(a, ...b){ return [a, b, v+x]}; }; out = f(5)("a");`, nil, ARR{"a", ARR{}, 7})

	// a name appears once per parameter list (a variadic rest counts); '_' may repeat
	expectError(t, `f := func(a, a) { return a }`, nil, "Compile Error: 'a' used more than once in parameters\n\tat test:1:14")
	expectError(t, `f := func(a, b, ...a) { return a }`, nil, "Compile Error: 'a' used more than once in parameters\n\tat test:1:20")
	expectError(t, `f := func() { return func(x, y, x) { return x } }`, nil, "'x' used more than once in parameters")
	expectRun(t, `f := func(_, _) { return 1 }; out = f(8, 9)`, nil, 1)
	expectRun(t, `f := func(a, _, _, ...x) { return [a, x] }; out = f(1, 2, 3, 4)`, nil, ARR{1, ARR{4}})

	expectError(t, `f := func(a, b, ...x) { return [a, b, x]; }; f();`, nil, "Runtime Error: wrong_num_arguments: (f) expected (a, b, ...x), got 0 arguments\n\tat test:1:47 in test")
	expectError(t, `f := func(a, b, ...x) { return [a, b, x]; }; f(1);`, nil, "Runtime Error: wrong_num_arguments: (f) expected (a, b, ...x), got 1 argument\n\tat test:1:47 in test")
	expectError(t, `f := func(a) { return a }; f()`, nil, "wrong_num_arguments: (f) expected (a), got 0 arguments")
	expectError(t, `f := func(a, b) { return a }; f(1)`, nil, "wrong_num_arguments: (f) expected (a, b), got 1 argument")
	// a deferred script function reports the same pair: its floor never counts the rest slot
	expectError(t, `f := func() { defer func(a, b, ...c) {}(1) }; f()`, nil, "wrong_num_arguments: (anonymous@test:1:21) expected (a, b, ...c), got 1 argument")
	expectError(t, `f := func() { defer func(a) {}() }; f()`, nil, "wrong_num_arguments: (anonymous@test:1:21) expected (a), got 0 arguments")

	expectRun(t, `f := func(x) { return x; }; out = f(5);`, nil, 5)
	expectRun(t, `f := func(x) { return x * 2; }; out = f(5);`, nil, 10)
	expectRun(t, `f := func(x, y) { return x + y; }; out = f(5, 5);`, nil, 10)
	expectRun(t, `f := func(x, y) { return x + y; }; out = f(5 + 5, f(5, 5));`, nil, 20)
	expectRun(t, `out = func(x) { return x; }(5)`, nil, 5)
	expectRun(t, `x := 10; f := func(x) { return x; }; f(5); out = x;`, nil, 10)

	expectRun(t, `
	f2 := func(a) {
		f1 := func(a) {
			return a * 2;
		};

		return f1(a) * 3;
	};

	out = f2(10);
	`, nil, 60)

	expectRun(t, `
		f1 := func(f) {
			a := [undefined]
			a[0] = func() { return f(a) }
			return a[0]()
		}

		out = f1(func(a) { return 2 })
	`, nil, 2)

	// closures
	expectRun(t, `
		newAdder := func(x) {
			return func(y) { return x + y };
		};

		add2 := newAdder(2);
		out = add2(5);
		`, nil, 7)
	expectRun(t, `
		m := {a: 1}
		for k,v in m {
			func(){
				out = k
			}()
		}
		`, nil, "a")

	expectRun(t, `
		m := {a: 1}
		for k,v in m {
			func(){
				out = v
			}()
		}
		`, nil, 1)
	// function as a argument
	expectRun(t, `
	add := func(a, b) { return a + b };
	sub := func(a, b) { return a - b };
	applyFunc := func(a, b, f) { return f(a, b) };

	out = applyFunc(applyFunc(2, 2, add), 3, sub);
	`, nil, 1)

	expectRun(t, `f1 := func() { return 5 + 10; }; out = f1();`, nil, 15)
	expectRun(t, `f1 := func() { return 1 }; f2 := func() { return 2 }; out = f1() + f2()`, nil, 3)
	expectRun(t, `f1 := func() { return 1 }; f2 := func() { return f1() + 2 }; f3 := func() { return f2() + 3 }; out = f3()`, nil, 6)
	expectRun(t, `f1 := func() { return 99; 100 }; out = f1();`, nil, 99)
	expectRun(t, `f1 := func() { return 99; return 100 }; out = f1();`, nil, 99)
	expectRun(t, `f1 := func() { return 33; }; f2 := func() { return f1 }; out = f2()();`, nil, 33)
	expectRun(t, `one := func() { one = 1; return one }; out = one()`, nil, 1)
	expectRun(t, `three := func() { one := 1; two := 2; return one + two }; out = three()`, nil, 3)
	expectRun(t, `three := func() { one := 1; two := 2; return one + two }; seven := func() { three := 3; four := 4; return three + four }; out = three() + seven()`, nil, 10)

	expectRun(t, `
	foo1 := func() {
		foo := 50
		return foo
	}
	foo2 := func() {
		foo := 100
		return foo
	}
	out = foo1() + foo2()`, nil, 150)
	expectRun(t, `
	g := 50;
	minusOne := func() {
		n := 1;
		return g - n;
	};
	minusTwo := func() {
		n := 2;
		return g - n;
	};
	out = minusOne() + minusTwo()
	`, nil, 97)
	expectRun(t, `
	f1 := func() {
		f2 := func() { return 1; }
		return f2
	};
	out = f1()()
	`, nil, 1)

	expectRun(t, `
	f1 := func(a) { return a; };
	out = f1(4)`, nil, 4)
	expectRun(t, `
	f1 := func(a, b) { return a + b; };
	out = f1(1, 2)`, nil, 3)

	expectRun(t, `
	sum := func(a, b) {
		c := a + b;
		return c;
	};
	out = sum(1, 2);`, nil, 3)

	expectRun(t, `
	sum := func(a, b) {
		c := a + b;
		return c;
	};
	out = sum(1, 2) + sum(3, 4);`, nil, 10)

	expectRun(t, `
	sum := func(a, b) {
		c := a + b
		return c
	};
	outer := func() {
		return sum(1, 2) + sum(3, 4)
	};
	out = outer();`, nil, 10)

	expectRun(t, `
	g := 10;

	sum := func(a, b) {
		c := a + b;
		return c + g;
	}

	outer := func() {
		return sum(1, 2) + sum(3, 4) + g;
	}

	out = outer() + g
	`, nil, 50)

	expectError(t, `func() { return 1; }(1)`, nil, "wrong_num_arguments")
	expectError(t, `func(a) { return a; }()`, nil, "wrong_num_arguments")
	expectError(t, `func(a, b) { return a + b; }(1)`, nil, "wrong_num_arguments")

	expectRun(t, `
		f1 := func(a) {
			return func() { return a; };
		};
		f2 := f1(99);
		out = f2()
		`, nil, 99)

	expectRun(t, `
		f1 := func(a, b) {
			return func(c) { return a + b + c };
		};

		f2 := f1(1, 2);
		out = f2(8);
		`, nil, 11)
	expectRun(t, `
		f1 := func(a, b) {
			c := a + b;
			return func(d) { return c + d };
		};
		f2 := f1(1, 2);
		out = f2(8);
		`, nil, 11)
	expectRun(t, `
		f1 := func(a, b) {
			c := a + b;
			return func(d) {
				e := d + c;
				return func(f) { return e + f };
			}
		};
		f2 := f1(1, 2);
		f3 := f2(3);
		out = f3(8);
		`, nil, 14)
	expectRun(t, `
		a := 1;
		f1 := func(b) {
			return func(c) {
				return func(d) { return a + b + c + d }
			};
		};
		f2 := f1(2);
		f3 := f2(3);
		out = f3(8);
		`, nil, 14)
	expectRun(t, `
		f1 := func(a, b) {
			one := func() { return a; };
			two := func() { return b; };
			return func() { return one() + two(); }
		};
		f2 := f1(9, 90);
		out = f2();
		`, nil, 99)

	// global function recursion
	expectRun(t, `
		fib := func(x) {
			if x == 0 {
				return 0
			} else if x == 1 {
				return 1
			} else {
				return fib(x-1) + fib(x-2)
			}
		}
		out = fib(15)`, nil, 610)

	// local function recursion
	expectRun(t, `
out = func() {
	sum := func(x) {
		return x == 0 ? 0 : x + sum(x-1)
	}
	return sum(5)
}()`, nil, 15)

	expectError(t, `return 5`, nil, "return not allowed outside function")

	// closure and block scopes
	expectRun(t, `
func() {
	a := 10
	func() {
		b := 5
		if true {
			out = a + 5
		}
	}()
}()`, nil, 15)
	expectRun(t, `
func() {
	a := 10
	b := func() { return 5 }
	func() {
		if b() {
			out = a + b()
		}
	}()
}()`, nil, 15)
	expectRun(t, `
func() {
	a := 10
	func() {
		b := func() { return 5 }
		func() {
			if true {
				out = a + b()
			}
		}()
	}()
}()`, nil, 15)

	// function skipping return
	expectRun(t, `out = func() {}()`, nil, core.Undefined)
	expectRun(t, `out = func(v) { if v { return true } }(1)`, nil, true)
	expectRun(t, `out = func(v) { if v { return true } }(0)`, nil, core.Undefined)
	expectRun(t, `out = func(v) { if v { } else { return true } }(1)`, nil, core.Undefined)
	expectRun(t, `out = func(v) { if v { return } }(1)`, nil, core.Undefined)
	expectRun(t, `out = func(v) { if v { return } }(0)`, nil, core.Undefined)
	expectRun(t, `out = func(v) { if v { } else { return } }(1)`, nil, core.Undefined)
	expectRun(t, `out = func(v) { for ;;v++ { if v == 3 { return true } } }(1)`, nil, true)
	expectRun(t, `out = func(v) { for ;;v++ { if v == 3 { break } } }(1)`, nil, core.Undefined)

	// 'f' in RHS at line 4 must reference global variable 'f'
	expectRun(t, `
f := func() { return 2 }
out = (func() {
	f := f()
	return f
})()
	`, nil, 2)
}

func TestBlocksInGlobalScope(t *testing.T) {
	expectRun(t, `
f := undefined
if true {
	a := 1
	f = func() {
		a = 2
	}
}
b := 3
f()
out = b`,
		nil, 3)

	expectRun(t, `
func() {
	f := undefined
	if true {
		a := 10
		f = func() {
			a = 20
		}
	}
	b := 5
	f()
	out = b
}()
	`,
		nil, 5)

	expectRun(t, `
f := undefined
if true {
	a := 1
	b := 2
	f = func() {
		a = 3
		b = 4
	}
}
c := 5
d := 6
f()
out = c + d`,
		nil, 11)

	expectRun(t, `
fn := undefined
if true {
	a := 1
	b := 2
	if true {
		c := 3
		d := 4
		fn = func() {
			a = 5
			b = 6
			c = 7
			d = 8
		}
	}
}
e := 9
f := 10
fn()
out = e + f`,
		nil, 19)

	expectRun(t, `
out = 0
func() {
	for x in [1, 2, 3] {
		out += x
	}
}()`,
		nil, 6)

	expectRun(t, `
out = 0
for x in [1, 2, 3] {
	out += x
}`,
		nil, 6)
}

func TestIf(t *testing.T) {
	expectRun(t, `if (true) { out = 10 }`, nil, 10)
	expectRun(t, `if (false) { out = 10 }`, nil, core.Undefined)
	expectRun(t, `if (false) { out = 10 } else { out = 20 }`, nil, 20)
	expectRun(t, `if (1) { out = 10 }`, nil, 10)
	expectRun(t, `if (0) { out = 10 } else { out = 20 }`, nil, 20)
	expectRun(t, `if (1 < 2) { out = 10 }`, nil, 10)
	expectRun(t, `if (1 > 2) { out = 10 }`, nil, core.Undefined)
	expectRun(t, `if (1 < 2) { out = 10 } else { out = 20 }`, nil, 10)
	expectRun(t, `if (1 > 2) { out = 10 } else { out = 20 }`, nil, 20)

	expectRun(t, `if (1 < 2) { out = 10 } else if (1 > 2) { out = 20 } else { out = 30 }`, nil, 10)
	expectRun(t, `if (1 > 2) { out = 10 } else if (1 < 2) { out = 20 } else { out = 30 }`, nil, 20)
	expectRun(t, `if (1 > 2) { out = 10 } else if (1 == 2) { out = 20 } else { out = 30 }`, nil, 30)
	expectRun(t, `if (1 > 2) { out = 10 } else if (1 == 2) { out = 20 } else if (1 < 2) { out = 30 } else { out = 40 }`, nil, 30)
	expectRun(t, `if (1 > 2) { out = 10 } else if (1 < 2) { out = 20; out = 21; out = 22 } else { out = 30 }`, nil, 22)
	expectRun(t, `if (1 > 2) { out = 10 } else if (1 == 2) { out = 20 } else { out = 30; out = 31; out = 32}`, nil, 32)
	expectRun(t, `if (1 > 2) { out = 10 } else if (1 < 2) { if (1 == 2) { out = 21 } else { out = 22 } } else { out = 30 }`, nil, 22)
	expectRun(t, `if (1 > 2) { out = 10 } else if (1 < 2) { if (1 == 2) { out = 21 } else if (2 == 3) { out = 22 } else { out = 23 } } else { out = 30 }`, nil, 23)
	expectRun(t, `if (1 > 2) { out = 10 } else if (1 == 2) { if (1 == 2) { out = 21 } else if (2 == 3) { out = 22 } else { out = 23 } } else { out = 30 }`, nil, 30)
	expectRun(t, `if (1 > 2) { out = 10 } else if (1 == 2) { out = 20 } else { if (1 == 2) { out = 31 } else if (2 == 3) { out = 32 } else { out = 33 } }`, nil, 33)

	expectRun(t, `if a:=0; a<1 { out = 10 }`, nil, 10)
	expectRun(t, `a:=0; if a++; a==1 { out = 10 }`, nil, 10)

	expectRun(t, `
func() {
	a := 1
	if a++; a > 1 {
		out = a
	}
}()
`, nil, 2)
	expectRun(t, `
func() {
	a := 1
	if a++; a == 1 {
		out = 10
	} else {
		out = 20
	}
}()
`, nil, 20)
	expectRun(t, `
func() {
	a := 1

	func() {
		if a++; a > 1 {
			a++
		}
	}()

	out = a
}()
`, nil, 3)

	// expression statement in init (should not leave objects on stack)
	expectRun(t, `a := 1; if a; a { out = a }`, nil, 1)
	expectRun(t, `a := 1; if a + 4; a { out = a }`, nil, 1)

	// dead code elimination
	expectRun(t, `
out = func() {
	if false { return 1 }

	a := undefined

	a = 2
	if !a {
		b := func() {
			return is_callable(a) ? a(8) : a
		}()
		if is_error(b) {
			return b
		} else if !is_undefined(b) {
			return b
		}
	}

	a = 3
	if a {
		b := func() {
			return is_callable(a) ? a(9) : a
		}()
		if is_error(b) {
			return b
		} else if !is_undefined(b) {
			return b
		}
	}

	return a
}()
`, nil, 3)
}

func TestIncDec(t *testing.T) {
	expectRun(t, `out = 0; out++`, nil, 1)
	expectRun(t, `out = 0; out--`, nil, -1)
	expectRun(t, `a := 0; a++; out = a`, nil, 1)
	expectRun(t, `a := 0; a++; a--; out = a`, nil, 0)

	// 'a += b' desugars to 'a = a + b' — no implicit stringification means neither direction works.
	expectError(t, `a := "foo"; a++`, nil, "invalid_binary_operator: string + int")
	expectError(t, `a := "foo"; a--`, nil, "invalid_binary_operator: string - int")

	expectError(t, `a++`, nil, "unresolved reference") // not declared
	expectError(t, `a--`, nil, "unresolved reference") // not declared
	expectError(t, `4++`, nil, "cannot assign to 4: the target must be a variable, or an index or a selector rooted at one")
}

func TestLogical(t *testing.T) {
	expectRun(t, `out = true && true`, nil, true)
	expectRun(t, `out = true && false`, nil, false)
	expectRun(t, `out = false && true`, nil, false)
	expectRun(t, `out = false && false`, nil, false)
	expectRun(t, `out = !true && true`, nil, false)
	expectRun(t, `out = !true && false`, nil, false)
	expectRun(t, `out = !false && true`, nil, true)
	expectRun(t, `out = !false && false`, nil, false)

	expectRun(t, `out = true || true`, nil, true)
	expectRun(t, `out = true || false`, nil, true)
	expectRun(t, `out = false || true`, nil, true)
	expectRun(t, `out = false || false`, nil, false)
	expectRun(t, `out = !true || true`, nil, true)
	expectRun(t, `out = !true || false`, nil, false)
	expectRun(t, `out = !false || true`, nil, true)
	expectRun(t, `out = !false || false`, nil, true)

	expectRun(t, `out = 1 && 2`, nil, 2)
	expectRun(t, `out = 1 || 2`, nil, 1)
	expectRun(t, `out = 1 && 0`, nil, 0)
	expectRun(t, `out = 1 || 0`, nil, 1)
	expectRun(t, `out = 1 && (0 || 2)`, nil, 2)
	expectRun(t, `out = 0 || (0 || 2)`, nil, 2)
	expectRun(t, `out = 0 || (0 && 2)`, nil, 0)
	expectRun(t, `out = 0 || (2 && 0)`, nil, 0)

	expectRun(t, `t:=func() {out = 3; return true}; f:=func() {out = 7; return false}; t() && f()`, nil, 7)
	expectRun(t, `t:=func() {out = 3; return true}; f:=func() {out = 7; return false}; f() && t()`, nil, 7)
	expectRun(t, `t:=func() {out = 3; return true}; f:=func() {out = 7; return false}; f() || t()`, nil, 3)
	expectRun(t, `t:=func() {out = 3; return true}; f:=func() {out = 7; return false}; t() || f()`, nil, 3)
	expectRun(t, `t:=func() {out = 3; return true}; f:=func() {out = 7; return false}; !t() && f()`, nil, 3)
	expectRun(t, `t:=func() {out = 3; return true}; f:=func() {out = 7; return false}; !f() && t()`, nil, 3)
	expectRun(t, `t:=func() {out = 3; return true}; f:=func() {out = 7; return false}; !f() || t()`, nil, 7)
	expectRun(t, `t:=func() {out = 3; return true}; f:=func() {out = 7; return false}; !t() || f()`, nil, 7)
}

func TestBangOperator(t *testing.T) {
	expectRun(t, `out = !true`, nil, false)
	expectRun(t, `out = !false`, nil, true)
	expectRun(t, `out = !0`, nil, true)
	expectRun(t, `out = !5`, nil, false)
	expectRun(t, `out = !!true`, nil, true)
	expectRun(t, `out = !!false`, nil, false)
	expectRun(t, `out = !!5`, nil, true)
}

func TestReturn(t *testing.T) {
	expectRun(t, `out = func() { return 10; }()`, nil, 10)
	expectRun(t, `out = func() { return 10; return 9; }()`, nil, 10)
	expectRun(t, `out = func() { return 2 * 5; return 9 }()`, nil, 10)
	expectRun(t, `out = func() { 9; return 2 * 5; return 9 }()`, nil, 10)

	expectRun(t, `
	out = func() {
		if (10 > 1) {
			if (10 > 1) {
				return 10;
	  		}

	  		return 1;
		}
	}()`, nil, 10)

	expectRun(t, `f1 := func() { return 2 * 5; }; out = f1()`, nil, 10)
}

func TestVMScopes(t *testing.T) {
	// shadowed global variable
	expectRun(t, `
c := 5
if a := 3; a {
	c := 6
} else {
	c := 7
}
out = c
`, nil, 5)

	// shadowed local variable
	expectRun(t, `
func() {
	c := 5
	if a := 3; a {
		c := 6
	} else {
		c := 7
	}
	out = c
}()
`, nil, 5)

	// 'b' is declared in 2 separate blocks
	expectRun(t, `
c := 5
if a := 3; a {
	b := 8
	c = b
} else {
	b := 9
	c = b
}
out = c
`, nil, 8)

	// shadowing inside for statement
	expectRun(t, `
a := 4
b := 5
for i:=0;i<3;i++ {
	b := 6
	for j:=0;j<2;j++ {
		b := 7
		a = i*j
	}
}
out = a`, nil, 2)

	// shadowing inside for statement with var init
	expectRun(t, `
a := 0
for var i = 0; i < 3; i++ {
	a += i
}
out = a`, nil, 3)

	// variables declared in if-init cannot be redeclared with := inside body/else
	expectError(t, `
if a := 5; a {
	a := 6
	out = a
}`, nil, "'a' redeclared in this block")
	expectError(t, `
a := 4
if a := 5; a {
	a := 6
	out = a
}`, nil, "'a' redeclared in this block")
	expectError(t, `
a := 4
if a := 0; a {
	a := 6
	out = a
} else {
	a := 7
	out = a
	}`, nil, "'a' redeclared in this block")
	expectRun(t, `
a := 4
if a := 0; a {
	out = a
} else {
	out = a
}`, nil, 0)

	// same rule applies when init uses var syntax
	expectError(t, `
a := 4
if var a = 5; a {
	a := 6
	out = a
	}`, nil, "'a' redeclared in this block")
	expectRun(t, `
a := 4
if var a = 0; a {
	out = 1
} else {
	out = a
}`, nil, 0)

	// shadowing function level
	expectRun(t, `
a := 5
func() {
	a := 6
	a = 7
}()
out = a
`, nil, 5)
	expectRun(t, `
a := 5
func() {
	if a := 7; true {
		a = 8
	}
}()
out = a
`, nil, 5)

	// A header (function/lambda parameters and named result; if-init; for-init; for-in key/value)
	// shares one scope with its own corresponding block(s): reusing the header's name with := or
	// var directly in that block is a redeclaration error; = always reassigns it instead.
	expectError(t, `
foo := func(x) { x := 10; return x }
out = foo(1)
`, nil, "'x' redeclared in this block")
	expectRun(t, `
foo := func(x) { x = 10; return x }
out = foo(1)
`, nil, 10)
	expectError(t, `
foo := func(x) result { result := 5 }
out = foo(1)
`, nil, "'result' redeclared in this block")
	expectRun(t, `
foo := func(x) result { result = 5 }
out = foo(1)
`, nil, 5)
	expectError(t, `
for k, v in [1, 2, 3] {
	k := 99
	out = k
}
`, nil, "'k' redeclared in this block")
	expectRun(t, `
result := 0
for k, v in [1, 2, 3] {
	k = 99
	result = k
}
out = result
`, nil, 99)

	// A block nested one level deeper than a header's own corresponding block is always a fresh
	// scope: it can freely reuse the header's name, whether via an ordinary := or via its own
	// nested header (if/for-init, else-if, or a nested func's own parameter list).
	expectRun(t, `
result := 0
if x := 10; true {
	if x := 20; true {
		result = x
	}
}
out = result
`, nil, 20)
	expectRun(t, `
foo := func(x) {
	if true {
		x := 99
		return x
	}
	return x
}
out = foo(1)
`, nil, 99)
	expectRun(t, `
result := 0
if x := 10; false {
	result = x
} else if x := 20; true {
	result = x
}
out = result
`, nil, 20)

	// An if-init variable is always free to shadow an outer variable of the same name (its own
	// header is just a fresh nested scope like any other); reassigning it in the body only
	// affects the shadowed copy, never the outer one.
	expectRun(t, `
x := 1
if x := 2; true {
	x = 10
}
out = x
`, nil, 1)
	// A bare if (no init clause of its own) is not a header at all: its body reusing an outer
	// name with := is ordinary shadowing, same as any other nested block.
	expectRun(t, `
x := 1
if true {
	x := 20
}
out = x
`, nil, 1)
}

func TestSelector(t *testing.T) {
	expectRun(t, `a := {k1: 5, k2: "foo"}; out = a.k1`, nil, 5)
	expectRun(t, `a := {k1: 5, k2: "foo"}; out = a.k2`, nil, "foo")
	expectError(t, `a := {k1: 5, k2: "foo"}; out = a.k3`, nil, `key_not_found: (field access) "k3" not found in record`)

	expectRun(t, `
a := {
	b: {
		c: 4,
		a: false
	},
	c: "foo bar"
}
out = a.b.c`, nil, 4)

	expectError(t, `
a := {
	b: {
		c: 4,
		a: false
	},
	c: "foo bar"
}
b := a.x.c`, nil, `key_not_found: (field access) "x" not found in record`)

	expectError(t, `
a := {
	b: {
		c: 4,
		a: false
	},
	c: "foo bar"
}
b := a.b.y`, nil, `key_not_found: (field access) "y" not found in record`)

	expectRun(t, `a := {b: 1, c: "foo"}; a.b = 2; out = a.b`, nil, 2)
	expectRun(t, `a := {b: 1, c: "foo"}; a.c = 2; out = a.c`, nil, 2) // type not checked on sub-field
	expectRun(t, `a := {b: {c: 1}}; a.b.c = 2; out = a.b.c`, nil, 2)
	expectRun(t, `a := {b: 1}; a.c = 2; out = a`, nil, MAP{"b": 1, "c": 2})
	expectRun(t, `a := {b: {c: 1}}; a.b.d = 2; out = a`, nil, MAP{"b": MAP{"c": 1, "d": 2}})

	expectRun(t, `func() { a := {b: 1, c: "foo"}; a.b = 2; out = a.b }()`, nil, 2)
	expectRun(t, `func() { a := {b: 1, c: "foo"}; a.c = 2; out = a.c }()`, nil, 2) // type not checked on sub-field
	expectRun(t, `func() { a := {b: {c: 1}}; a.b.c = 2; out = a.b.c }()`, nil, 2)
	expectRun(t, `func() { a := {b: 1}; a.c = 2; out = a }()`, nil, MAP{"b": 1, "c": 2})
	expectRun(t, `func() { a := {b: {c: 1}}; a.b.d = 2; out = a }()`, nil, MAP{"b": MAP{"c": 1, "d": 2}})

	expectRun(t, `func() { a := {b: 1, c: "foo"}; func() { a.b = 2 }(); out = a.b }()`, nil, 2)
	expectRun(t, `func() { a := {b: 1, c: "foo"}; func() { a.c = 2 }(); out = a.c }()`, nil, 2) // type not checked on sub-field
	expectRun(t, `func() { a := {b: {c: 1}}; func() { a.b.c = 2 }(); out = a.b.c }()`, nil, 2)
	expectRun(t, `func() { a := {b: 1}; func() { a.c = 2 }(); out = a }()`, nil, MAP{"b": 1, "c": 2})
	expectRun(t, `func() { a := {b: {c: 1}}; func() { a.b.d = 2 }(); out = a }()`, nil, MAP{"b": MAP{"c": 1, "d": 2}})

	expectRun(t, `
a := {
	b: [1, 2, 3],
	c: {
		d: 8,
		e: "foo",
		f: [9, 8]
	}
}
out = [a.b[2], a.c.d, a.c.e, a.c.f[1]]
`, nil, ARR{3, 8, "foo", 8})

	expectRun(t, `
func() {
	a := [1, 2, 3]
	b := 9
	a[1] = b
	b = 7     // make sure a[1] has a COPY of value of 'b'
	out = a[1]
}()
`, nil, 9)

	expectError(t, `a := {b: {c: 1}}; a.d.c = 2`, nil, `key_not_found: (field access) "d" not found in record`)
	expectError(t, `a := [1, 2, 3]; a.b = 2`, nil, "not_assignable: type array does not support assignment via indexing or field access")
	expectError(t, `a := "foo"; a.b = 2`, nil, "not_assignable: type string does not support assignment via indexing or field access")
	expectError(t, `func() { a := {b: {c: 1}}; a.d.c = 2 }()`, nil, `key_not_found: (field access) "d" not found in record`)
	expectError(t, `func() { a := [1, 2, 3]; a.b = 2 }()`, nil, "not_assignable: type array does not support assignment via indexing or field access")
	expectError(t, `func() { a := "foo"; a.b = 2 }()`, nil, "not_assignable: type string does not support assignment via indexing or field access")
}

func TestVMNewStackOverflowError(t *testing.T) {
	expectError(t, `f := func() { return f() + 1 }; f()`, nil, "stack_overflow")
}

func TestTailCall(t *testing.T) {
	expectRun(t, `
	fac := func(n, a) {
		if n == 1 {
			return a
		}
		return fac(n-1, n*a)
	}
	out = fac(5, 1)`, nil, 120)

	expectRun(t, `
	fac := func(n, a) {
		if n == 1 {
			return a
		}
		x := {foo: fac} // indirection for test
		return x.foo(n-1, n*a)
	}
	out = fac(5, 1)`, nil, 120)

	expectRun(t, `
	fib := func(x, s) {
		if x == 0 {
			return 0 + s
		} else if x == 1 {
			return 1 + s
		}
		return fib(x-1, fib(x-2, s))
	}
	out = fib(15, 0)`, nil, 610)

	expectRun(t, `
	fib := func(n, a, b) {
		if n == 0 {
			return a
		} else if n == 1 {
			return b
		}
		return fib(n-1, b, a + b)
	}
	out = fib(15, 0, 1)`, nil, 610)

	// global variable and no return value
	expectRun(t, `
			out = 0
			foo := func(a) {
			   if a == 0 {
			       return
			   }
			   out += a
			   foo(a-1)
			}
			foo(10)`, nil, 55)

	expectRun(t, `
	f1 := func() {
		f2 := 0    // TODO: this might be fixed in the future
		f2 = func(n, s) {
			if n == 0 { return s }
			return f2(n-1, n + s)
		}
		return f2(5, 0)
	}
	out = f1()`, nil, 15)

	// tail-call replacing loop
	// without tail-call optimization, this code will cause stack_overflow
	expectRun(t, `
iter := func(n, max) {
	if n == max {
		return n
	}

	return iter(n+1, max)
}
out = iter(0, 9999)
`, nil, 9999)
	expectRun(t, `
c := 0
iter := func(n, max) {
	if n == max {
		return
	}

	c++
	iter(n+1, max)
}
iter(0, 9999)
out = c
`, nil, 9999)
}

// tail call with free vars
func TestTailCallFreeVars(t *testing.T) {
	expectRun(t, `
func() {
	a := 10
	f2 := 0
	f2 = func(n, s) {
		if n == 0 {
			return s + a
		}
		return f2(n-1, n+s)
	}
	out = f2(5, 0)
}()`, nil, 25)
}

func TestSpread(t *testing.T) {
	expectRun(t, `
	f := func(...a) {
		return a.push(3)
	}
	out = f([1, 2]...)
	`, nil, ARR{1, 2, 3})

	expectRun(t, `
	f := func(a, ...b) {
		return [a].push(b.push(3)...)
	}
	out = f([1, 2]...)
	`, nil, ARR{1, 2, 3})

	expectRun(t, `
	f := func(a, ...b) {
		return [a].concat(b).push(3)
	}
	out = f(1, [2]...)
	`, nil, ARR{1, 2, 3})

	// the element spelling: push never spreads, so the collected variadic pack stays one row
	expectRun(t, `
	f := func(a, ...b) {
		return [a].push(b).push(3)
	}
	out = f(1, [2]...)
	`, nil, ARR{1, ARR{2}, 3})

	expectRun(t, `
	f1 := func(...a){
		return [3].push(a...)
	}
	f2 := func(a, ...b) {
		return f1([a].push(b...)...)
	}
	out = f2([1, 2]...)
	`, nil, ARR{3, 1, 2})

	expectRun(t, `
	f := func(a, ...b) {
		return func(...a) {
			return [3].push(a.push(4)...)
		}(a, b...)
	}
	out = f([1, 2]...)
	`, nil, ARR{3, 1, 2, 4})

	expectRun(t, `
	f := func(a, ...b) {
		c := b.push(4)
		return func(){
			return [a].push(b...).push(c...)
		}()
	}
	out = f(1, freeze_shallow([2, 3])...)
	`, nil, ARR{1, 2, 3, 2, 3, 4})

	expectError(t, `func(a) {}([1, 2]...)`, nil, "Runtime Error: wrong_num_arguments: (anonymous@test:1:1) expected (a), got 2 arguments")
	expectError(t, `func(a, b, c) {}([1, 2]...)`, nil, "Runtime Error: wrong_num_arguments: (anonymous@test:1:1) expected (a, b, c), got 2 arguments")
	expectError(t, `func(a, b, ...c) {}(1, []...)`, nil, "Runtime Error: wrong_num_arguments: (anonymous@test:1:1) expected (a, b, ...c), got 1 argument")

	// the spread elements fill the fixed parameters left over by the literal arguments, the rest is the variadic tail
	expectRun(t, `out = func(a, b, ...c) { return [a, b, c] }([1, 2, 3, 4]...)`, nil, ARR{1, 2, ARR{3, 4}})
	expectRun(t, `out = func(a, b, ...c) { return [a, b, c] }(1, [2, 3, 4]...)`, nil, ARR{1, 2, ARR{3, 4}})
	expectRun(t, `out = func(a, b, ...c) { return [a, b, c] }(1, 2, 3, [4]...)`, nil, ARR{1, 2, ARR{3, 4}})
	expectRun(t, `out = func(a, b, ...c) { return [a, b, c] }(1, 2, []...)`, nil, ARR{1, 2, ARR{}})
	expectRun(t, `out = func(a, b) { return [a, b] }(1, [2]...)`, nil, ARR{1, 2})

	// the variadic tail is a fresh array: the spread source is never shared with the callee
	expectRun(t, `xs := [1, 2]; f := func(...a) { return a }; ys := f(xs...); xs.push_in_place(3); out = [ys, xs]`, nil,
		ARR{ARR{1, 2}, ARR{1, 2, 3}})

	// a spread is bounded by memory, not by the operand stack: its elements are never expanded onto it, for any
	// callee and at any call depth
	big := "xs := range(0, 5000).array()\n"
	expectRun(t, big+`f := func(...a) { return a.len() }; out = f(xs...)`, nil, 5000)
	expectRun(t, big+`f := func(a, b, ...c) { return a + b + c.len() }; out = f(xs...)`, nil, 4999)
	expectRun(t, big+`out = [].push(xs...).len()`, nil, 5000)
	expectRun(t, big+`out = min(xs...) == xs.min()`, nil, true)
	expectRun(t, big+`p := [].push; out = p(xs...).len()`, nil, 5000)
	expectRun(t, big+`f := func(n, ...r) { if n == 0 { return r.len() }; return f(n-1, r...) }; out = f(100, xs...)`, nil, 5000)
	expectRun(t, big+`d := func(n) { if n == 0 { return [].push(xs...).len() }; return d(n-1) }; out = d(200)`, nil, 5000)

	// a spread that does not match the callee is the callee's recoverable argument error, never a stack overflow
	expectError(t, big+`func(a) {}(xs...)`, nil, "Runtime Error: wrong_num_arguments: (anonymous@test:2:1) expected (a), got 5000 arguments")
	expectError(t, big+`format(xs...)`, nil, "Runtime Error: wrong_num_arguments: (format) expected (x) | (template, args), got 5000 arguments")
	expectRun(t, big+`out = func() r { defer func() { r = recover().kind() }(); func(a) {}(xs...) }()`, nil, "wrong_num_arguments")
	expectRun(t, big+`defer func() { out = recover().kind() }(); func(a) {}(xs...)`, Opts().Skip2ndPass(), "wrong_num_arguments")
	expectError(t, `func(a) {}(1...)`, nil, "Runtime Error: invalid_argument_type: (...) argument spread expects type array, got int")
	expectError(t, `[].push(1...)`, nil, "Runtime Error: invalid_argument_type: (...) argument spread expects type array, got int")
}

// A slice is strict on every slicing type: a bound out of range, or bounds against the step's direction, raise
// index_out_of_bounds; a '?' on a bound makes it soft (clamped, and reversed bounds answer the empty slice); equal
// bounds are the empty slice; the step takes no '?' and zero raises; the slice member is the strict slice.
func TestSliceBounds(t *testing.T) {
	for _, x := range []string{`"abcd"`, `u"abcd"`, `bytes("abcd")`, `['a', 'b', 'c', 'd']`, `runes("abcd")`, `b"abcd"`} {
		ok := func(slice, want string) {
			t.Helper()
			expectRun(t, `x := `+x+`; out = string(x`+slice+`)`, nil, want)
		}
		raises := func(slice, msg string) {
			t.Helper()
			expectError(t, `x := `+x+`; out = x`+slice, nil, msg)
		}
		// strict, in range: today's meaning of every in-range slice
		ok(`[1:3]`, "bc")
		ok(`[:]`, "abcd")
		ok(`[0:4]`, "abcd")
		ok(`[4:]`, "")
		ok(`[-4:]`, "abcd")
		ok(`[-1:]`, "d")
		ok(`[:-1]`, "abc")
		ok(`[-3:-1]`, "bc")
		ok(`[1..3]`, "bc")
		ok(`[1:1]`, "")
		ok(`[4:4]`, "")
		ok(`[3:-1]`, "") // equal after counting from the end
		ok(`[::2]`, "ac")
		ok(`[::-1]`, "dcba")
		ok(`[2:0:-1]`, "cb")
		ok(`[2::-1]`, "cba")
		ok(`[:1:-1]`, "dc")
		ok(`[4::-1]`, "dcba") // 4 is a position; a negative step starts at the last element
		ok(`[-4:4:2]`, "ac")
		ok(`[1:3:undefined]`, "bc")
		// strict, out of range: raises, naming the bound and the length
		raises(`[1:5]`, "Runtime Error: index_out_of_bounds: (slice) end 5 out of range [-4, 4] for length 4")
		raises(`[5:]`, "index_out_of_bounds: (slice) start 5 out of range [-4, 4] for length 4")
		raises(`[-5:2]`, "index_out_of_bounds: (slice) start -5 out of range")
		raises(`[:-5]`, "index_out_of_bounds: (slice) end -5 out of range")
		raises(`[0:9:2]`, "index_out_of_bounds: (slice) end 9 out of range")
		raises(`[9::-1]`, "index_out_of_bounds: (slice) start 9 out of range")
		// strict, against the direction: raises
		raises(`[3:1]`, "index_out_of_bounds: (slice) start 3 is after end 1\n") // no step written: no step named
		raises(`[-1:1]`, "index_out_of_bounds: (slice) start -1 is after end 1\n")
		raises(`[3:1:2]`, "index_out_of_bounds: (slice) start 3 is after end 1 for step 2")
		raises(`[3:1:1]`, "index_out_of_bounds: (slice) start 3 is after end 1 for step 1")
		raises(`[0:2:-1]`, "index_out_of_bounds: (slice) start 0 is before end 2 for step -1")
		// the direction compares the two written positions before any clamping: end == len is past the last
		// element, which a negative step starting inside never reaches
		raises(`[2:4:-1]`, "index_out_of_bounds: (slice) start 2 is before end 4 for step -1")
		raises(`[-1:4:-1]`, "index_out_of_bounds: (slice) start -1 is before end 4 for step -1")
		raises(`[3:4:-1]`, "index_out_of_bounds: (slice) start 3 is before end 4 for step -1")
		ok(`[2:?4:-1]`, "")
		// an omitted bound never conflicts with the written one
		ok(`[:4:-1]`, "")
		ok(`[:0:-1]`, "dcb")
		ok(`[4:]`, "")
		ok(`[:0]`, "")
		ok(`[0::-1]`, "a")
		// a step of any size: past the length it selects the start alone
		ok(`[2::9223372036854775807]`, "c")
		ok(`[::9223372036854775807]`, "a")
		ok(`[1:3:9223372036854775807]`, "b")
		ok(`[2::-9223372036854775807]`, "c")
		ok(`[::-9223372036854775807]`, "d")
		ok(`[3:0:-9223372036854775807]`, "d")
		ok(`[?-9:?99:9223372036854775807]`, "a")
		ok(`[4::9223372036854775807]`, "")
		ok(`[::-9223372036854775807-1]`, "d")
		ok(`[-1:?-9223372036854775807-1:-9223372036854775807-1]`, "d")
		// soft: clamps at both ends, per bound
		ok(`[1:?99]`, "bcd")
		ok(`[:?2]`, "ab")
		ok(`[:?9]`, "abcd")
		ok(`[?-9:2]`, "ab")
		ok(`[?-9:?9]`, "abcd")
		ok(`[?9:]`, "")
		ok(`[?1:3]`, "bc") // a soft bound in range is the strict one
		raises(`[?-9:9]`, "index_out_of_bounds: (slice) end 9 out of range")
		ok(`[?9::-1]`, "dcba")
		ok(`[2:?-9:-1]`, "cba") // clamped past position 0: reaches it
		ok(`[?0:?99:2]`, "ac")
		// soft, against the direction: the empty slice
		ok(`[3:?1]`, "")
		ok(`[?3:1]`, "")
		ok(`[?9:?-9]`, "")
		ok(`[0:?2:-1]`, "")
		ok(`[?3:1:2]`, "")
		// step
		raises(`[::0]`, "not_sliceable: step cannot be zero")
		raises(`[?0:?1:0]`, "step cannot be zero")
		// the member is the strict slice
		ok(`.slice(1, 3)`, "bc")
		ok(`.slice(-2)`, "cd")
		raises(`.slice(1, 5)`, "index_out_of_bounds: (slice) end 5 out of range [-4, 4] for length 4")
		raises(`.slice(3, 1)`, "index_out_of_bounds: (slice) start 3 is after end 1\n")
		raises(`.slice(-5)`, "index_out_of_bounds: (slice) start -5 out of range")
		// computed bounds
		expectRun(t, `x := `+x+`; i := 2; n := 9; out = string(x[i:?i + n])`, nil, "cd")
		expectRun(t, `x := `+x+`; f := func(i, j) { return x[i + 1:?j] }; out = [string(f(0, 3)), string(f(3, 1))]`, nil, ARR{"bc", ""})
		// placeholders keep the soft bounds
		expectRun(t, `x := `+x+`; f := _[?_:_]; out = string(f(x, -9, 2))`, nil, "ab")
		expectRun(t, `x := `+x+`; f := x[1:?_]; out = string(f(99))`, nil, "bcd")
		expectError(t, `x := `+x+`; f := x[1:_]; f(99)`, nil, "index_out_of_bounds")
	}
	// the optimizer folds a constant slice only when it succeeds: a strict slice that raises still raises at run
	// time, at every level
	for _, level := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O3()} {
		expectError(t, `out = [1, 2, 3][1:9]`, Opts().Optimize(level), "Runtime Error: index_out_of_bounds: (slice) end 9 out of range")
		expectError(t, `out = "abc"[2:1]`, Opts().Optimize(level), "Runtime Error: index_out_of_bounds: (slice) start 2 is after end 1")
		expectRun(t, `out = [1, 2, 3][1:?9]`, Opts().Optimize(level), ARR{2, 3})
		expectRun(t, `out = "abc"[2:?1]`, Opts().Optimize(level), "")
		expectRun(t, `out = undefined[?0:9]`, Opts().Optimize(level), core.Undefined)
	}
	// a slice is a read only: there is no slice write, with or without '?'
	expectError(t, `a := [1, 2, 3]; a[0:1] = [9]`, nil, "Compile Error: cannot assign to a[0:1]: the target must be a variable, or an index or a selector rooted at one")
	expectError(t, `a := [1, 2, 3]; a[?0:1] = [9]`, nil, "cannot assign to a[?0:1]")
	expectError(t, `a := [1, 2, 3]; a[0:1] += [9]`, nil, "cannot assign to a[0:1]")
	expectError(t, `a := [1, 2, 3]; a[0:?1] ?= [9]`, nil, "cannot assign to a[0:?1]: the target must be a variable")
	expectError(t, `a := [[1]]; a[0:1][0] = 2`, nil, "cannot assign to a[0:1][0]")
}

func TestSliceIndex(t *testing.T) {
	// undefined has no parts: a strict slice of it raises, as undefined[0] does; a soft bound answers undefined
	expectError(t, `out = undefined[:1]`, nil, "Runtime Error: key_not_found: (slice) [:1] not found in undefined")
	expectError(t, `out = undefined[1:2]`, nil, "key_not_found: (slice) [1:2] not found in undefined")
	expectError(t, `out = undefined[:]`, nil, "key_not_found: (slice) [:] not found in undefined")
	expectError(t, `out = undefined[::2]`, nil, "key_not_found: (slice) [::2] not found in undefined")
	expectRun(t, `out = undefined[?1:2]`, nil, core.Undefined)
	expectRun(t, `out = undefined[:?1]`, nil, core.Undefined)
	expectRun(t, `out = undefined[?0:?9:2]`, nil, core.Undefined)
	expectRun(t, `r := {}; out = r.?a[?1:]`, nil, core.Undefined)
	expectError(t, `r := {}; out = r.?a[1:]`, nil, "key_not_found: (slice) [1:] not found in undefined")
	expectError(t, `123[-1:2]`, nil, "Runtime Error: not_sliceable: type int does not support slicing")
	expectError(t, `{}[:]`, nil, "Runtime Error: not_sliceable: type record does not support slicing")
	expectError(t, `a := 123[-1:2] ; a += 1`, nil, "Runtime Error: not_sliceable: type int does not support slicing")
}

func TestLambdas(t *testing.T) {
	// a name appears once per parameter list; '_' may repeat
	expectError(t, `x := (a, a) => a`, nil, "Compile Error: 'a' used more than once in parameters\n\tat test:1:10")
	expectError(t, `x := (a, b, a) => { return a }`, nil, "'a' used more than once in parameters")
	expectRun(t, `x := (_, _) => 1; out = x(8, 9)`, nil, 1)

	expectRun(t, `
	foo := (a, b) => { return a + b }
	out = foo(1, 2)`, nil, 3)

	expectRun(t, `
	foo := (a) => { return a + 2 }
	out = foo(1)`, nil, 3)

	expectRun(t, `
	foo := a => { return a + 2 }
	out = foo(1)`, nil, 3)

	expectRun(t, `
	foo := () => { return 3 }
	out = foo()`, nil, 3)

	expectRun(t, `
	foo := (a, b) => a + b
	out = foo(1, 2)`, nil, 3)

	expectRun(t, `
	foo := (a) => a + 2
	out = foo(1)`, nil, 3)

	expectRun(t, `
	foo := a => a + 2
	out = foo(1)`, nil, 3)

	expectRun(t, `
	foo := () => 3
	out = foo()`, nil, 3)

	expectRun(t, `
	foo := (a, f) => f(a)
	out = foo(3, x => x*2)`, nil, 6)

	expectRun(t, `
	foo := (f, a) => f(a)
	out = foo(x => x*2, 3)`, nil, 6)
}

func TestPlaceholder(t *testing.T) {
	t.Run("call_argument", func(t *testing.T) {
		expectRun(t, `
		add := func(a, b, c) { return a + b + c }
		w := add(1, _, 3)
		out = w(10)`, nil, 14)
	})

	t.Run("callee_position", func(t *testing.T) {
		expectRun(t, `
		mul := func(a, b) { return a * b }
		w := _(2, 5)
		out = w(mul)`, nil, 10)
	})

	t.Run("callee_and_argument_both_placeholders", func(t *testing.T) {
		// general 2-arg "apply": (f, x) => f(x)
		expectRun(t, `
		mul10 := func(a) { return a * 10 }
		w := _(_)
		out = w(mul10, 5)`, nil, 50)
	})

	t.Run("method_receiver_and_argument", func(t *testing.T) {
		expectRun(t, `
		w := _.keep_if(_ > 1)
		out = w([1, 2, 3])`, nil, ARR{2, 3})
	})

	t.Run("selector", func(t *testing.T) {
		expectRun(t, `
		getname := _.name
		out = getname({name: "kavun"})`, nil, "kavun")
	})

	t.Run("binary_both_sides", func(t *testing.T) {
		expectRun(t, `
		w := _ + _
		out = w(2, 5)`, nil, 7)
	})

	t.Run("unary", func(t *testing.T) {
		expectRun(t, `
		w := !_
		out = w(false)`, nil, true)
	})

	t.Run("index", func(t *testing.T) {
		expectRun(t, `
		a := [10, 20, 30]
		w := a[_]
		out = w(1)`, nil, 20)
	})

	t.Run("index_receiver_only", func(t *testing.T) {
		expectRun(t, `
		a := [10, 20, 30]
		w := _[1]
		out = w(a)`, nil, 20)
	})

	t.Run("index_both_operands_are_placeholders", func(t *testing.T) {
		expectRun(t, `
		a := [10, 20, 30]
		w := _[_]
		out = w(a, 1)`, nil, 20)
	})

	t.Run("slice", func(t *testing.T) {
		expectRun(t, `
		a := [10, 20, 30]
		w := a[_:2]
		out = w(1)`, nil, ARR{20})
	})

	t.Run("ternary", func(t *testing.T) {
		expectRun(t, `
		w := _ ? "yes" : "no"
		out = [w(true), w(false)]`, nil, ARR{"yes", "no"})
	})

	t.Run("multiple_placeholders_left_to_right", func(t *testing.T) {
		expectRun(t, `
		f := func(a, b, c) { return [a, b, c] }
		w := f(_, "mid", _)
		out = w(1, 2)`, nil, ARR{1, "mid", 2})
	})

	t.Run("nested_call_binds_to_innermost", func(t *testing.T) {
		// '_' binds to bar(_, 2), NOT to foo -- foo receives an already-built lambda as its 2nd argument.
		expectRun(t, `
		bar := func(x, y) { return x + y }
		foo := func(a, b) { return [a, b] }
		r := foo(1, bar(_, 2))
		out = [r[0], is_callable(r[1]), r[1](5)]`, nil, ARR{1, true, 7})
	})

	t.Run("iife_degenerate_but_well_defined", func(t *testing.T) {
		w := `
		iife := func(x) { return x }(_)
		out = iife(42)`
		expectRun(t, w, nil, 42)
	})

	t.Run("bare_underscore_outside_placeholder_position_still_errors", func(t *testing.T) {
		expectError(t, `out = _`, nil, "unresolved reference '_'")
	})

	t.Run("discard_in_destructuring_unaffected", func(t *testing.T) {
		expectRun(t, `
		a, _, c := [1, 2, 3]
		out = [a, c]`, nil, ARR{1, 3})
	})

	// --- Exception: method/field NAMES are never placeholder targets (see docs/language.md). ---

	t.Run("underscore_is_a_legal_field_name_untouched_by_placeholder", func(t *testing.T) {
		// 'x' isn't a placeholder, so nothing is rewritten here -- '_' is just a literal field name.
		expectRun(t, `
		r := {_: 99}
		out = r._`, nil, 99)
	})

	t.Run("selector_receiver_placeholder_field_name_literal", func(t *testing.T) {
		// receiver becomes the param; the field name '_' after the dot is untouched.
		expectRun(t, `
		r := {_: 99}
		w := _._
		out = w(r)`, nil, 99)
	})

	t.Run("method_name_is_never_a_placeholder_target", func(t *testing.T) {
		// desugars fine (3 placeholders: receiver + 2 args) -- the method NAME stays literal '_'.
		// Records have no real method dispatch table (fields only), so 'a._(b, c)' means "look up field '_',
		// then call it" -- since the field holds an int, this fails at CALL time, not desugar time.
		expectRun(t, `
		r := {_: 99}
		w := _._(_, _)
		out = is_callable(w)`, nil, true)
		expectError(t, `
		r := {_: 99}
		w := _._(_, _)
		out = w(r, 1, 2)`, nil, "not callable")
	})

	// --- Corner cases for what IS and ISN'T a placeholder position. ---

	t.Run("whole_spread_source_can_be_a_placeholder", func(t *testing.T) {
		// '_...' binds the param to the WHOLE iterable being spread, not to one of its elements.
		expectRun(t, `
		f := func(a, ...rest) { return [a, rest] }
		w := f(_, _...)
		out = w(1, [2, 3])`, nil, ARR{1, ARR{2, 3}})
	})

	t.Run("placeholder_inside_composite_literal_not_covered", func(t *testing.T) {
		// Array/Record literals aren't in the rewrite's node list at all -- a bare '_' inside one is just an
		// ordinary unresolved reference, same as '_' anywhere outside a qualifying node.
		expectError(t, `out = [1, _, 3]`, nil, "unresolved reference '_'")
	})

	t.Run("parenthesized_placeholder_not_detected", func(t *testing.T) {
		// The placeholder must be bare -- wrapping it in parens hides it from the rewrite.
		expectError(t, `out = (_) + 1`, nil, "unresolved reference '_'")
	})
}

func TestIntegrity(t *testing.T) {
	expectRun(t, `
		x := [9, 8, 7, 6, 5, 4, 3, 2, 1]
		r1 := x.sort().keep_if(e => e % 2 == 0).last()
		y := dict({a: 1, b: 2, c: 3})
		r2 := y.values().sort().keep_if(e => e == 2).first()

		out = string([r1, r2])
	`, nil, string([]byte{8, 2}))

	expectRun(t, `
		x = [9, 8, 7, 6, 5, 4, 3, 2, 1]
		r1 = x.sort().keep_if(e => e % 2 == 0).last()
		y = dict({a: 1, b: 2, c: 3})
		r2 = y.values().sort().keep_if(e => e == 2).first()

		out = string([r1, r2])
	`, nil, string([]byte{8, 2}))

	expectRun(t, `
		out = [1, 2, 3]
			.sort()
			.keep_if(e => e > 1)
			.sum()
	`, nil, 5)
}

func TestInSyntax(t *testing.T) {
	// element iterator
	expectRun(t, `
		y := [1, 2, 3]
		out = 0
		for x in y {
			out += x
		}
	`, nil, 6)

	// index and element iterator
	expectRun(t, `
		y := [1, 2, 3]
		s1 := 0
		s2 := 0
		for i, x in y {
			s1 += i
			s2 += x
		}
		out = [s1, s2]
	`, nil, ARR{3, 6})

	// loop with condition
	expectRun(t, `
		y := {a: 1, b: 2, c: 3}
		c := 0
		s := 0
		ks := ["a", "b", "c"]
		for i, x in ks {
			if !(x in y) { break }
			c += 1
			s += y[x]
			remove(y, x)
		}
		out = [c, s]
	`, nil, ARR{3, 6})

	// condition
	expectRun(t, `
		y := {a: 1, b: 2, c: 3}
		x := "a"
		if x in y {
			out = 1
		} else {
			out = 0
		}
	`, nil, 1)

	expectRun(t, `
		y := {a: 1, b: 2, c: 3}
		x := "a"
		if (x in y) {
			out = 1
		} else {
			out = 0
		}
	`, nil, 1)

	expectRun(t, `
		y := {a: 1, b: 2, c: 3}
		x := "a"
		if !(x in y) {
			out = 1
		} else {
			out = 0
		}
	`, nil, 0)

	expectRun(t, `
		y := {a: 1, b: 2, c: 3}
		x := "z"
		if (x in y) {
			out = 1
		} else {
			out = 0
		}
	`, nil, 0)
}

func TestVarSyntax(t *testing.T) {
	expectRun(t, `
		var x = 1
		var y = 2
		out = x + y
	`, nil, 3)

	expectRun(t, `
		var x = 1
		x = 2
		out = x
	`, nil, 2)

	expectRun(t, `
		var x
		x = 2
		out = x
	`, nil, 2)

	expectRun(t, `
		var x = 1
		func() {
			x = 2
		}()
		out = x
	`, nil, 2)

	expectRun(t, `
		var x = 1
		func() {
			var x = 2
			out = x
		}()
	`, nil, 2)

	expectRun(t, `
		var x = 1
		func() {
			var x = 2
			func() {
				x = 3
			}()
			out = x
		}()
	`, nil, 3)
}

func TestDivBy0(t *testing.T) {
	// division by zero raises on every numeric type — float no longer answers Inf
	expectError(t, `out = 1.0 / 0.0`, nil, "float overflow or division by zero")
	expectError(t, `out = 1.0 / 0`, nil, "float overflow or division by zero")
	expectError(t, `out = 1 / 0.0`, nil, "float overflow or division by zero")
	expectError(t, `1 / 0`, nil, "division_by_zero")
	// overflow raises too; NaN/Inf stay reachable from parses only
	expectError(t, `out = 1e300 * 1e300`, nil, "float overflow or division by zero")
	expectError(t, `out = float("inf") + 1.0`, nil, "float overflow or division by zero")
	expectError(t, `out = float("inf") - float("inf")`, nil, "invalid float arithmetic (NaN result)")
	expectError(t, `out = -float("inf")`, nil, "float overflow or division by zero")
	expectError(t, `out = decimal("340282366920938463463374607431768211455") * 100d`, nil, "invalid_value: (*) overflow") // 2^128-1 — the coefficient ceiling
	// decimal division by zero raises the same kind int does; no decimal operation answers NaN any more
	expectError(t, `out = 1d / 0d`, nil, "division_by_zero")
	expectError(t, `out = 0d / 0d`, nil, "division_by_zero")
	expectError(t, `out = 1d % 0d`, nil, "division_by_zero")
	expectError(t, `out = decimal("-1").sqrt()`, nil, "invalid_value: (sqrt) square root of negative number")
	expectError(t, `out = (1e39).decimal()`, nil, "conversion")
}

func TestExamples(t *testing.T) {
	expectRun(t, `
out = {a: 1, b: 2}
`, nil, MAP{"a": 1, "b": 2})

	expectRun(t, `
out = {a: 1,
	b: 2}
`, nil, MAP{"a": 1, "b": 2})

	expectRun(t, `
out = {
	a: 1,
	b: 2
}
`, nil, MAP{"a": 1, "b": 2})

	expectRun(t, `
out = {
	a: 1,
	b: 2,
}
`, nil, MAP{"a": 1, "b": 2})

	expectRun(t, `
out = [1, 2, 3].sum()
`, nil, 6)

	expectRun(t, `
out = [1, 2, 3]
	.sum()
`, nil, 6)

	expectRun(t, `
out = [1, 2, 3].map(x => x*x).sum()
`, nil, 14)

	expectRun(t, `
out = [1, 2, 3]
	.map(x => x*x)
	.sum()
`, nil, 14)

	expectRun(t, `
out = [1, 2, 3]
`, nil, ARR{1, 2, 3})

	expectRun(t, `
out = [1,
	2,
	3]
`, nil, ARR{1, 2, 3})

	expectRun(t, `
out = [1,
	2,
	3]
`, nil, ARR{1, 2, 3})

	expectRun(t, `
out = [
	1,
	2,
	3
]
`, nil, ARR{1, 2, 3})

	expectRun(t, `
out = [
	1,
	2,
	3,
]
`, nil, ARR{1, 2, 3})

	expectRun(t, `
out =
	[
		1,
		2,
		3,
	]
`, nil, ARR{1, 2, 3})

	expectRun(t, `
result := [1, 2, 3, 4, 5, 6]
  .keep_if(x => x % 2 == 0)
  .map(x => x * x)
  .reduce(0, (sum, x) => sum + x)
out = result
`, nil, 56)

	expectRun(t, `
orders := [
  {customer: "Ada", total: 120, paid: true},
  {customer: "Linus", total: 75, paid: false},
  {customer: "Grace", total: 210, paid: true},
  {customer: "Ken", total: 95, paid: true},
]

paid_total := orders
  .keep_if(order => order.paid)
  .map(order => order.total)
  .sum()

vip_customers := orders
  .keep_if(order => order.total >= 100)
  .map(order => order.customer)

out = [paid_total, vip_customers]
`, nil, ARR{425, ARR{"Ada", "Grace"}})
}

func TestVariableDeclarationAndShadowing(t *testing.T) {
	expectRun(t, `
x := 1
out = x
`, nil, 1)

	expectRun(t, `
x = 1
out = x
`, nil, 1)

	expectRun(t, `
x := 1
for i in [0, 1, 2] {
	x = i // assignment to outer variable
}
out = x
`, nil, 2)

	expectRun(t, `
x = 1
for i in [0, 1, 2] {
	x = i // assignment to outer variable
}
out = x
`, nil, 2)

	expectRun(t, `
x := 1
for i in [0, 1, 2] {
	x := i // declaration of new variable that shadows outer variable, so outer variable is not modified
}
out = x
`, nil, 1)

	expectRun(t, `
x = 1
for i in [0, 1, 2] {
	x := i // declaration of new variable that shadows outer variable, so outer variable is not modified
}
out = x
`, nil, 1)

	expectRun(t, `
x := 1
foo := func() {
	x = 2 // assignment to outer variable
}
foo()
out = x
`, nil, 2)

	expectRun(t, `
x = 1
foo = func() {
	x = 2 // assignment to outer variable
}
foo()
out = x
`, nil, 2)

	expectRun(t, `
x := 1
foo := func() {
	x := 2 // declaration of new variable that shadows outer variable, so outer variable is not modified
}
foo()
out = x
`, nil, 1)

	expectRun(t, `
x = 1
foo = func() {
	x := 2 // declaration of new variable that shadows outer variable, so outer variable is not modified
}
foo()
out = x
`, nil, 1)

	expectRun(t, `
x = 0
y = 0
if x = 10; x > 0 {
    y = 1
} else {
    y = 2
}
out = [x, y]
`, nil, ARR{10, 1}) // x == 10, y == 1 (= modifies outer x)

	expectRun(t, `
x = 0
y = 0
if x := 10; x > 0 {
    y = 1
} else {
    y = 2
}
out = [x, y]
`, nil, ARR{0, 1}) // x == 0, y == 1 (:= declares new local x in if block)
}

func TestRepeat(t *testing.T) {
	// repeat is sequence self-concatenation ONLY: the scalar form is gone, and
	// its spellings are the wrap or the count constructor
	expectError(t, `(1).repeat(3)`, nil, "invalid_method: type int has no method repeat")
	expectRun(t, `out = [1].repeat(3)`, nil, ARR{1, 1, 1})
	expectRun(t, `out = array(7, 3)`, nil, ARR{7, 7, 7}) // n copies of x-as-element
	expectError(t, `true.repeat(2)`, nil, "invalid_method")
	expectError(t, `(1.5).repeat(2)`, nil, "invalid_method")
	expectError(t, `undefined.repeat(3)`, nil, "invalid_method")
	expectRun(t, `out = array(true, 2)`, nil, ARR{true, true}) // the count constructor is the spelling

	// decimal & time lost repeat too; the count constructor is the spelling
	expectError(t, `decimal("1.5").repeat(2)`, nil, "invalid_method")
	expectError(t, `time(0).repeat(3)`, nil, "invalid_method")
	expectRun(t, `d := decimal("1.5"); out = array(d, 2).len()`, nil, 2)
	expectRun(t, `d := decimal("1.5"); out = array(d, 2)[0] == d`, nil, true)

	// the element-scalar promoting forms are gone: promotion happens through the
	// sequence constructors, and repeat is sequence self-concatenation only
	expectError(t, `byte(65).repeat(3)`, nil, "invalid_method")
	expectError(t, `'a'.repeat(3)`, nil, "invalid_method")
	expectRun(t, `out = bytes(byte(65), 3)`, nil, []byte{65, 65, 65})

	// string -> string concat
	expectRun(t, `out = "ab".repeat(3)`, nil, "ababab")
	expectRun(t, `out = "".repeat(5)`, nil, "")
	expectRun(t, `out = "x".repeat(0)`, nil, "")
	expectRun(t, `out = "-".repeat(5)`, nil, "-----")
	expectRun(t, `out = "їЇ".repeat(2)`, nil, "їЇїЇ")

	// bytes -> bytes concat
	expectRun(t, `out = "AB".bytes().repeat(3)`, nil, []byte{65, 66, 65, 66, 65, 66})
	expectRun(t, `out = "".bytes().repeat(5)`, nil, []byte{})
	expectRun(t, `out = "x".bytes().repeat(0)`, nil, []byte{})

	// runes -> runes concat
	expectRun(t, `out = u"ab".repeat(3)`, nil, []rune("ababab"))
	expectRun(t, `out = u"".repeat(5)`, nil, []rune(""))
	expectRun(t, `out = u"x".repeat(0)`, nil, []rune(""))

	// array -> array concat
	expectRun(t, `out = [1, 2].repeat(3)`, nil, ARR{1, 2, 1, 2, 1, 2})
	expectRun(t, `out = [].repeat(5)`, nil, ARR{})
	expectRun(t, `out = [1, 2, 3].repeat(0)`, nil, ARR{})
	expectRun(t, `out = [1].repeat(1)`, nil, ARR{1})

	// chains and idioms
	expectRun(t, `out = "ab".repeat(3).len()`, nil, 6)
	expectRun(t, `out = [1, 2].repeat(3).sum()`, nil, 9)

	// negative count -> error
	expectError(t, `"ab".repeat(-1)`, nil, "repeat count must be non-negative")
	expectError(t, `[1].repeat(-2)`, nil, "repeat count must be non-negative")
	expectError(t, `byte(1).repeat(-1)`, nil, "invalid_method") // repeat left the scalars
	expectError(t, `(1).repeat(-1)`, nil, "invalid_method")

	// wrong arity / arg type
	expectError(t, `"ab".repeat()`, nil, "wrong_num_arguments")
	expectError(t, `"ab".repeat(1, 2)`, nil, "wrong_num_arguments")
	expectError(t, `"ab".repeat([])`, nil, "invalid_argument_type")

	// a count past the ceiling answers a catchable error; it used to panic the host (makeslice), and an
	// empty receiver used to spin the count instead of answering the empty result
	expectError(t, `[1, 2].repeat(9223372036854775807)`, nil, "past the 4294967296 limit")
	expectError(t, `"ab".repeat(9223372036854775807)`, nil, "past the 4294967296 limit")
	expectError(t, `u"ab".repeat(9223372036854775807)`, nil, "past the 4294967296 limit")
	expectError(t, `bytes("ab").repeat(9223372036854775807)`, nil, "past the 4294967296 limit")
	expectRun(t, `out = [].repeat(9223372036854775807)`, nil, ARR{})
	expectRun(t, `out = "".repeat(9223372036854775807)`, nil, "")
}

// TestUndecodableText pins the octet-escape model: text that is not valid UTF-8 is data too, so every
// conversion among byte/bytes/string/runes is TOTAL and LOSSLESS — an octet no decoder can read as a symbol
// becomes its own reserved rune (U+DC80–U+DCFF, one per octet 0x80–0xFF) and encodes back to exactly that
// octet. Nothing raises on the way, is_utf8() is how a script asks, and the octet can be repaired in place.
func TestUndecodableText(t *testing.T) {
	// the round trip, which is the whole point: read octets, hold them as text, write them back
	expectRun(t, `out = bytes([97, 255, 98]).string().bytes()`, nil, []byte{97, 255, 98})
	expectRun(t, `out = bytes([97, 255, 98]).runes().bytes()`, nil, []byte{97, 255, 98})
	expectRun(t, `out = bytes([97, 255, 98]).string().runes().bytes()`, nil, []byte{97, 255, 98})
	expectRun(t, `out = bytes([97, 255, 98]).string() == bytes([97, 255, 98])`, nil, true)
	expectRun(t, `b := bytes([0xC3, 0x28, 0xFF]); out = b.string().bytes() == b`, nil, true)
	expectRun(t, `b := bytes([0xED, 0xA0, 0x80]); out = b.runes().bytes() == b`, nil, true) // a surrogate encoding
	expectRun(t, `b := bytes([0xF5, 0x80, 0x80, 0x80]); out = b.string().bytes() == b`, nil, true)

	// every symbol-based reading of the same position agrees — this is what len/index/iterate/array
	// used to disagree about (byte 0xFF read as U+00FF from an index and U+FFFD from iteration)
	expectRun(t, `out = bytes([97, 255, 98]).string().len()`, nil, 3)
	expectRun(t, `out = bytes([97, 255, 98]).string()[1].int()`, nil, 0xDCFF)
	expectRun(t, `s := bytes([97, 255, 98]).string(); out = s.array().map(r => r.int())`, nil, ARR{97, 0xDCFF, 98})
	expectRun(t, `s := bytes([97, 255, 98]).string(); r := []; for c in s { r = r.push(c.int()) }; out = r`, nil, ARR{97, 0xDCFF, 98})
	expectRun(t, `out = bytes([97, 255, 98]).runes()[1].int()`, nil, 0xDCFF)

	// asking: is_utf8 on the sequence and on the symbol, is_ascii everywhere
	expectRun(t, `out = "abc".is_utf8()`, nil, true)
	expectRun(t, `out = bytes([97, 255, 98]).string().is_utf8()`, nil, false)
	expectRun(t, `out = bytes([97, 255, 98]).runes().is_utf8()`, nil, false)
	expectRun(t, `out = 'a'.is_utf8()`, nil, true)
	expectRun(t, `out = rune(0xDCFF).is_utf8()`, nil, false)
	expectRun(t, `out = "abc".is_ascii()`, nil, true)
	expectRun(t, `out = "abé".is_ascii()`, nil, false)
	expectRun(t, `out = bytes([97, 255]).is_ascii()`, nil, false)
	expectRun(t, `out = u"ab".is_ascii()`, nil, true)
	expectRun(t, `out = b'A'.is_ascii()`, nil, true)
	expectRun(t, `out = b'\xFF'.is_ascii()`, nil, false)
	// bytes → runes decodes UTF-8, never 4-octet code points: is_utf8 is the validity question for both targets
	expectRun(t, `out = bytes([0x41, 0, 0, 0]).runes().len()`, nil, 4)
	expectRun(t, `out = [u"A", u"é", u"😀"].map(r => r.bytes().len())`, nil, ARR{1, 2, 4})
	// bytes: every octet is a valid octet, so the question is whether they are well-formed UTF-8 — and the answer is
	// the one the string and the runes they decode to give
	expectRun(t, `out = bytes([0xC3, 0xA9]).is_utf8()`, nil, true)
	expectRun(t, `out = bytes().is_utf8()`, nil, true)
	expectRun(t, `out = bytes([97, 255, 98]).is_utf8()`, nil, false)
	expectRun(t, `out = bytes([0xC3]).is_utf8()`, nil, false)             // truncated
	expectRun(t, `out = bytes([0xED, 0xA0, 0x80]).is_utf8()`, nil, false) // an encoded surrogate
	expectRun(t, `out = [bytes([0xC3, 0xA9]), bytes([97, 255]), bytes([0xF0, 0x9F, 0x98])].map(b => [b.is_utf8(), b.string().is_utf8(), b.runes().is_utf8()])`,
		nil, ARR{ARR{true, true, true}, ARR{false, false, false}, ARR{false, false, false}})
	expectError(t, `out = "abc".is_valid()`, nil, "type string has no method is_valid")

	// repairing: an escape converts back to its octet, and can be replaced like any symbol
	expectRun(t, `out = rune(0xDCFF).byte()`, nil, core.ByteValue(255))
	expectRun(t, `s := bytes([97, 255, 98]).string(); out = s.replace(s[1], '?')`, nil, "a?b")
	expectRun(t, `s := bytes([97, 255, 98]).string(); out = s.remove(s[1])`, nil, "ab")
	expectRun(t, `s := bytes([97, 255, 98]).string(); out = s.keep_if(c => c.is_utf8())`, nil, "ab")

	// the rune DOMAIN is exactly what can be encoded: scalar values plus the 128 escapes
	expectRun(t, `out = rune(0xDCFF).int()`, nil, 0xDCFF)
	expectRun(t, `out = rune(0x10FFFF).int()`, nil, 0x10FFFF)
	expectError(t, `out = rune(0xD800)`, nil, "cannot convert int to rune") // a high surrogate encodes to nothing
	expectError(t, `out = rune(0xDC7F)`, nil, "cannot convert int to rune") // below the escape range
	expectError(t, `out = rune(0x110000)`, nil, "cannot convert int to rune")
	expectError(t, `out = rune(4294967361)`, nil, "cannot convert int to rune") // no truncation into the domain
	expectError(t, `out = rune(-1)`, nil, "cannot convert int to rune")

	// literals: "..." and u"..." hold the same text and round-trip to the same octets
	expectRun(t, `out = "\xff".bytes()`, nil, []byte{255})
	expectRun(t, `out = u"\xff".bytes()`, nil, []byte{255})
	expectRun(t, `out = "\xff" == u"\xff"`, nil, true)
	expectRun(t, `out = "a\xffb"[1].int()`, nil, 0xDCFF)
	expectRun(t, `out = "\xff".is_utf8()`, nil, false)
	expectRun(t, `out = '\xff'.int()`, nil, 0xFF) // a RUNE literal escape is a code point, not an octet
	expectRun(t, `out = '\xff'.is_utf8()`, nil, true)

	// a byte's text is total, and it is the octet — never the U+00FF symbol
	expectRun(t, `out = b'\xFF'.string().bytes()`, nil, []byte{255})
	expectRun(t, `out = b'\xFF' == "\xff"`, nil, true)
	expectRun(t, `out = b'\xFF' == "ÿ"`, nil, false)

	// members carry the octets through instead of laundering them into U+FFFD
	expectRun(t, `out = bytes([97, 255, 98]).string().upper().bytes()`, nil, []byte{65, 255, 66})
	expectRun(t, `out = bytes([97, 255, 98]).string().trim().bytes()`, nil, []byte{97, 255, 98})
	expectRun(t, `out = bytes([97, 255, 98]).string().reverse().bytes()`, nil, []byte{98, 255, 97})
	expectRun(t, `out = (bytes([255]).string() + "x").bytes()`, nil, []byte{255, 'x'})
	expectRun(t, `out = ("x" + bytes([255])).bytes()`, nil, []byte{'x', 255})
	expectRun(t, `out = bytes([97, 255, 98]).string().slice(1, 2).bytes()`, nil, []byte{255})

	// the boundary OUT of the language is not total: JSON text is UTF-8 by definition. json.encode RAISES,
	// like everything else that cannot answer a valid value
	expectRun(t, `
json := import("json")
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = [e.kind(), e.value().contains("not symbols")] } }(); result = f() }
out = try(func(){ return json.encode(bytes([97, 255]).string()) })
`, Opts().Skip2ndPass(), ARR{"json_encoding", true})
	expectRun(t, `
json := import("json")
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = [e.kind(), e.value().contains("not symbols")] } }(); result = f() }
out = try(func(){ return json.encode(bytes([97, 255]).runes()) })
`, Opts().Skip2ndPass(), ARR{"json_encoding", true})
	expectRun(t, `json := import("json"); out = json.encode(bytes([97, 255])).string()`, nil, `"Yf8="`) // bytes go as base64
	expectRun(t, `json := import("json"); out = json.encode("ok").string()`, nil, `"ok"`)

	// the byte's display/conversion split is unmoved, and now total on both sides: the TEXT is the
	// octet (so print writes it), the RENDER is the number
	expectRun(t, `out = b'\xFF'.format()`, nil, "255")
	expectRun(t, `out = b'\xFF'.format("v")`, nil, "byte(255)")
	expectRun(t, `out = [b'\xFF'].format("v")`, nil, "[byte(255)]")
	expectRun(t, `out = bytes([97, 255]).string().format("v")`, nil, `"a\xff"`)
	expectRun(t, `out = bytes([97, 255]).runes().format("v")`, nil, `u"a\udcff"`) // an escape rune renders as its own spelling

	// the octets survive a slice/concat round trip through every text type
	expectRun(t, `s := bytes([97, 255, 98]).string(); out = (s.slice(0, 2) + s.slice(2, 3)).bytes()`, nil, []byte{97, 255, 98})
}

// TestRepeatOperator pins `*` as repeat's operator form on the four buildable sequences: the right operand is
// a COUNT, not an element, and there is NO reflected direction — `seq * n` reads as "apply n to the
// sequence", while `n * seq` has no such reading.
func TestRepeatOperator(t *testing.T) {
	// member ≡ operator on every type that has repeat
	expectRun(t, `out = [1, 2] * 3`, nil, ARR{1, 2, 1, 2, 1, 2})
	expectRun(t, `out = "ab" * 3`, nil, "ababab")
	expectRun(t, `out = u"ab" * 3`, nil, []rune("ababab"))
	expectRun(t, `out = bytes("ab") * 3`, nil, []byte("ababab"))
	expectRun(t, `out = ([1, 2] * 3) == [1, 2].repeat(3)`, nil, true)
	expectRun(t, `out = ("ab" * 3) == "ab".repeat(3)`, nil, true)
	expectRun(t, `out = (u"ab" * 3) == u"ab".repeat(3)`, nil, true)
	expectRun(t, `out = (bytes("ab") * 3) == bytes("ab").repeat(3)`, nil, true)
	expectRun(t, `out = "-" * 40`, nil, strings.Repeat("-", 40))

	// the count slot is repeat's, verbatim
	expectRun(t, `out = [1, 2] * 0`, nil, ARR{})
	expectRun(t, `out = [1, 2] * 1`, nil, ARR{1, 2})
	expectRun(t, `out = [1, 2] * 2.0`, nil, ARR{1, 2, 1, 2}) // a lossless numeric is a count
	expectError(t, `out = [1, 2] * 2.5`, nil, "must be a whole number")
	expectError(t, `out = [1, 2] * -1`, nil, "repeat count must be non-negative")
	expectError(t, `out = bytes("ab") * 9223372036854775807`, nil, "past the 4294967296 limit")

	// NO reflected direction: a count on the left has no reading
	expectError(t, `out = 3 * [1, 2]`, nil, "invalid_binary_operator: int * array")
	expectError(t, `out = 3 * "ab"`, nil, "invalid_binary_operator: int * string")
	expectError(t, `out = 3 * u"ab"`, nil, "invalid_binary_operator: int * immutable-runes")
	expectError(t, `out = 3 * bytes("ab")`, nil, "invalid_binary_operator: int * bytes")

	// the count is read exactly as repeat reads it (core.IntArg): a byte and int text are counts, with repeat's
	// results; a bad value of an accepted type raises repeat's invalid_value, and text that does not read as an int
	// the operator's own invalid_binary_operator (repeat, a parameter, raises invalid_argument_type)
	for _, recv := range []string{`[1, 2]`, `"ab"`, `u"ab"`, `bytes("ab")`} {
		for _, n := range []string{`2`, `b'\x02'`, `"2"`, `u"2"`, `2.0`, `2d`} {
			expectRun(t, `out = (`+recv+` * `+n+`) == `+recv+`.repeat(`+n+`)`, nil, true)
		}
		expectRun(t, `x := `+recv+`; x *= "2"; out = x == `+recv+`.repeat(2)`, nil, true)
		for _, n := range []string{`"cd"`, `"2.0"`, `2.5`, `2.5d`, `"-1"`} {
			for _, form := range []string{recv + ` * ` + n, recv + `.repeat(` + n + `)`} {
				kind := "invalid_value"
				if n == `"cd"` || n == `"2.0"` {
					kind = "invalid_argument_type"
					if form == recv+` * `+n {
						kind = "invalid_binary_operator"
					}
				}
				expectError(t, `out = `+form, nil, kind)
			}
		}
	}
	expectRun(t, `out = "ab" * "2"`, nil, "abab")
	expectRun(t, `out = bytes("ab") * b'c'`, nil, []byte(strings.Repeat("ab", 99))) // a byte is its value as a count
	expectError(t, `out = [1, 2] * "ab"`, nil, "invalid_binary_operator: array * string: the text does not read as an int")
	expectError(t, `out = "ab" * "cd"`, nil, "invalid_binary_operator: string * string: the text does not read as an int")
	expectError(t, `out = "ab".repeat("cd")`, nil, "invalid_argument_type: (repeat) argument first expects type int, got string: the text does not read as an int")
	// an operator's message names the count, never an "argument"; the member's names its parameter
	expectError(t, `out = "ab" * 2.5`, nil, "invalid_value: (*) the count must be a whole number, got 2.5")
	expectError(t, `out = [1] * 1e19`, nil, "invalid_value: (*) the count does not fit an int")
	expectError(t, `out = "ab".repeat(2.5)`, nil, "invalid_value: (repeat) argument first must be a whole number, got 2.5")

	// a type the count does not accept is not a `*` of the sequence at all: the operator declines (an embedder
	// type may answer it reflected) and raises invalid_binary_operator — where repeat raises invalid_argument_type
	expectError(t, `out = [1, 2] * [3]`, nil, "invalid_binary_operator: array * array")
	expectError(t, `out = "ab" * 'c'`, nil, "invalid_binary_operator: string * rune")
	expectError(t, `out = "ab" * true`, nil, "invalid_binary_operator: string * bool")
	expectError(t, `out = "ab".repeat(true)`, nil, "invalid_argument_type")
	expectError(t, `out = u"ab" * bytes("2")`, nil, "invalid_binary_operator: immutable-runes * bytes")

	// the types without repeat have no `*` either
	expectError(t, `out = range(1, 3) * 3`, nil, "invalid_binary_operator: range * int")
	expectError(t, `out = dict({a: 1}) * 3`, nil, "invalid_binary_operator: dict * int")

	// the universal contracts still come first
	expectError(t, `out = [1, 2] * undefined`, nil, "invalid_binary_operator: array * undefined: undefined has no value")
	expectError(t, `out = [1, 2] * error("x")`, nil, "invalid_binary_operator: array * error")

	// `*=` is the usual sugar
	expectRun(t, `a := [1, 2]; a *= 3; out = a`, nil, ARR{1, 2, 1, 2, 1, 2})
	expectRun(t, `s := "ab"; s *= 3; out = s`, nil, "ababab")
}

func TestJoin(t *testing.T) {
	// join is collection-as-receiver ONLY: array and range carry it, the separator never does
	expectRun(t, `out = [1, 2, 3].join(", ")`, nil, "1, 2, 3")
	// default sep
	expectRun(t, `out = [1, 2, 3].join()`, nil, "123")
	// empty seq
	expectRun(t, `out = [].join(", ")`, nil, "")
	// single element
	expectRun(t, `out = [42].join(", ")`, nil, "42")
	// mixed types stringified via AsString (same as `+` operator)
	expectRun(t, `out = [1, "a", true].join(" | ")`, nil, "1 | a | true")
	// undefined is not string-coercible (consistent with `+`)
	expectError(t, `[1, undefined].join(",")`, nil, "cannot convert undefined to string")
	// a nested collection has no canonical text — it raises, never joins silently
	expectError(t, `[[1], [2]].join("-")`, nil, "not renderable in join")

	// the separator-as-receiver forms are GONE — the collection is the receiver
	expectError(t, `", ".join([1, 2, 3])`, nil, "type string has no method join")
	expectError(t, `','.join([1, 2, 3])`, nil, "type rune has no method join")
	expectError(t, `byte(0x2C).join([1, 2, 3])`, nil, "type byte has no method join")
	expectError(t, `u",".join([1, 2, 3])`, nil, "has no method join")

	// runes sep -> runes result; encode to bytes("aXbXc")
	expectRun(t, `out = bytes([1, 2, 3].join(u","))`, nil, []byte{'1', ',', '2', ',', '3'})

	// rune sep -> runes result
	expectRun(t, `out = bytes([1, 2, 3].join(','))`, nil, []byte{'1', ',', '2', ',', '3'})

	// byte sep -> bytes result; a bytes sep too (the result follows the separator's type)
	expectRun(t, `out = [1, 2, 3].join(byte(0x2C))`, nil, []byte{'1', ',', '2', ',', '3'})
	expectRun(t, `out = [1, 2].join(bytes(", "))`, nil, []byte("1, 2"))

	// range as seq
	expectRun(t, `out = range(1, 4).join(",")`, nil, "1,2,3")
	expectRun(t, `out = range(0, 0).join(",")`, nil, "")

	// errors: wrong sep type for array.join
	expectError(t, `[1, 2].join(123)`, nil, "invalid_argument_type")
	// errors: arity
	expectError(t, `[1, 2].join(",", "x")`, nil, "wrong_num_arguments")
}

func TestSplit(t *testing.T) {
	// string.split — basic literal
	expectRun(t, `out = "a,b,c".split(",")`, nil, ARR{"a", "b", "c"})
	// the limit argument is GONE: a second scalar is another separator now, so the
	// old (sep, limit) spelling raises one way or another rather than silently shifting
	expectError(t, `"a,b,c".split(",", 1)`, nil, "HOMOGENEOUS")    // run + element: mixed set
	expectError(t, `"a,b,c".split(",", -1)`, nil, "invalid_value") // -1 is no code point
	// string.split — whitespace default (the blank set: maximal runs of significant content)
	expectRun(t, `out = "  hello  world  ".split()`, nil, ARR{"hello", "world"})
	// string.split — leading/trailing/consecutive explicit seps keep their empty pieces
	expectRun(t, `out = ",a,".split(",")`, nil, ARR{"", "a", ""})
	expectRun(t, `out = "a,,b".split(",")`, nil, ARR{"a", "", "b"})
	// string.split — sep not found
	expectRun(t, `out = "abc".split("x")`, nil, ARR{"abc"})
	// string.split — empty receiver: n matches answer n+1 pieces, so one empty piece
	expectRun(t, `out = "".split(",")`, nil, ARR{""})
	expectRun(t, `out = "".split()`, nil, ARR{}) // the blank form has no significant content to answer
	// string.split — cross-type sep
	expectRun(t, `out = "a,b".split(',')`, nil, ARR{"a", "b"})
	expectRun(t, `out = "a,b".split(byte(0x2C))`, nil, ARR{"a", "b"})
	expectRun(t, `out = "a,b".split(u",")`, nil, ARR{"a", "b"})

	// the variadic set: every argument one reading — all elements, or all runs
	expectRun(t, `out = "a,b;c".split(',', ';')`, nil, ARR{"a", "b", "c"})
	expectRun(t, `out = "a--b::c".split("--", "::")`, nil, ARR{"a", "b", "c"})
	// runs match leftmost-longest: the longer separator wins at the same position
	expectRun(t, `out = "axxxb".split("xx", "xxx")`, nil, ARR{"a", "b"})
	// a function is never a separator: the test form is split_if (TestSplitIf)
	expectError(t, `out = "a1b2c".split(func(c) { return c == '1' })`, nil, "invalid_argument_type: (split) argument expects type a value to match (a function is a test: use split_if)")

	// runes.split
	expectRun(t, `out = bytes(u"a,b,c".split(",")[1])`, nil, []byte{'b'})
	expectRun(t, `out = u"a b c".split().len()`, nil, int64(3))
	expectRun(t, `out = u"".split(",").len()`, nil, int64(1))

	// bytes.split
	expectRun(t, `out = bytes("a,b,c").split(",").len()`, nil, int64(3))
	expectRun(t, `out = bytes("a,b,c").split(byte(0x2C)).len()`, nil, int64(3))
	expectRun(t, `out = bytes("a b c").split().len()`, nil, int64(3))
	expectRun(t, `out = bytes("").split(",").len()`, nil, int64(1))

	// errors and edges
	expectRun(t, `out = "a,b".split("")`, nil, ARR{"a,b"}) // an empty run matches nothing
	expectError(t, `"a,b".split([])`, nil, "invalid_argument_type")
	expectError(t, `"a,b".split(",", func(c) { return true })`, nil, "(a function is a test: use split_if)") // anywhere in the set
	expectError(t, `bytes("a,b").split([])`, nil, "invalid_argument_type")
}

func TestSplitLines(t *testing.T) {
	expectRun(t, `out = "a\nb\nc".split_lines()`, nil, ARR{"a", "b", "c"})
	expectRun(t, `out = "a\r\nb\rc\nd".split_lines()`, nil, ARR{"a", "b", "c", "d"})
	expectRun(t, `out = "trail\n".split_lines()`, nil, ARR{"trail"})
	expectRun(t, `out = "no_newline".split_lines()`, nil, ARR{"no_newline"})
	expectRun(t, `out = "".split_lines()`, nil, ARR{})
	expectRun(t, `out = "\n\n".split_lines()`, nil, ARR{"", ""})

	// runes / bytes
	expectRun(t, `out = u"a\nb".split_lines().len()`, nil, int64(2))
	expectRun(t, `out = bytes("a\nb").split_lines().len()`, nil, int64(2))

	expectError(t, `"x".split_lines("y")`, nil, "wrong_num_arguments")
}

func TestSplitOnce(t *testing.T) {
	// the readings of split: an element or a run, several a homogeneous set; the first position where one matches
	// is the cut, the longest separator there wins; always three parts
	expectRun(t, `out = "a=1=b".split_once("=")`, nil, ARR{"a", "=", "1=b"})
	expectRun(t, `out = "a,b".split_once(',')`, nil, ARR{"a", ",", "b"})
	expectRun(t, `out = "a,b".split_once(byte(0x2C))`, nil, ARR{"a", ",", "b"})
	expectRun(t, `out = "a,b".split_once(44)`, nil, ARR{"a", ",", "b"}) // an int code point is one symbol
	expectRun(t, `out = "a=b:c".split_once(":", "=")`, nil, ARR{"a", "=", "b:c"})
	expectRun(t, `out = "axxxb".split_once("xx", "xxx")`, nil, ARR{"a", "xxx", "b"})
	expectRun(t, `out = "héllo wörld".split_once("ö")`, nil, ARR{"héllo w", "ö", "rld"})
	expectError(t, `"a,b".split_once(',', "::")`, nil, "HOMOGENEOUS")
	// the parts at the edges are empty, never undefined; only a miss answers undefined
	expectRun(t, `out = "k=v".split_once("=")`, nil, ARR{"k", "=", "v"})
	expectRun(t, `out = "k=".split_once("=")`, nil, ARR{"k", "=", ""})
	expectRun(t, `out = "=v".split_once("=")`, nil, ARR{"", "=", "v"})
	expectRun(t, `out = "=".split_once("=")`, nil, ARR{"", "=", ""})
	expectRun(t, `out = "kv".split_once("=")`, nil, ARR{"kv", core.Undefined, core.Undefined})
	expectRun(t, `out = "".split_once(",")`, nil, ARR{"", core.Undefined, core.Undefined})
	expectRun(t, `out = "a".split_once("")`, nil, ARR{"a", core.Undefined, core.Undefined}) // an empty run matches nothing
	expectRun(t, `k, _, v := "k=v".split_once("="); out = [k, v]`, nil, ARR{"k", "v"})
	expectRun(t, `k, _, v := "port".split_once("="); v ?= "80"; out = [k, v]`, nil, ARR{"port", "80"})
	expectRun(t, `k, _, v := "port=".split_once("="); v ?= "80"; out = [k, v]`, nil, ARR{"port", ""}) // the empty tail is a value
	expectError(t, `_, _, v := "kv".split_once("="); v.len()`, nil, "invalid_method")                 // a member call on the missing part raises

	// runes and bytes: each part in the receiver's type
	expectRun(t, `out = u"a=b".split_once("=")`, nil, ARR{[]rune("a"), []rune("="), []rune("b")})
	expectRun(t, `out = u"a=".split_once('=')`, nil, ARR{[]rune("a"), []rune("="), []rune("")})
	expectRun(t, `out = u"ab".split_once("=")`, nil, ARR{[]rune("ab"), core.Undefined, core.Undefined})
	expectRun(t, `out = bytes("k=v").split_once("=")`, nil, ARR{[]byte("k"), []byte("="), []byte("v")})
	expectRun(t, `out = bytes("=v").split_once(b'=')`, nil, ARR{[]byte(""), []byte("="), []byte("v")})
	expectRun(t, `out = bytes("abc").split_once("x")`, nil, ARR{[]byte("abc"), core.Undefined, core.Undefined})
	expectRun(t, `out = bytes("héllo").split_once('é')`, nil, ARR{[]byte("h"), []byte("é"), []byte("llo")}) // a rune is its octets
	// the parts are new values: mutating one leaves the receiver alone
	expectRun(t, `r := runes("k=v"); p := r.split_once("="); p[0].push_in_place('x'); out = [r, p[0]]`, nil, ARR{[]rune("k=v"), []rune("kx")})
	expectRun(t, `r := runes("kv"); p := r.split_once("="); p[0].push_in_place('x'); out = r`, nil, []rune("kv"))
	expectRun(t, `out = u"kv".split_once("=")[0] == u"kv"`, nil, true) // a frozen literal answers a mutable copy
	expectRun(t, `p := u"kv".split_once("="); p[0].push_in_place('x'); out = p[0]`, nil, []rune("kvx"))

	// the separator is required: no whitespace default (split() keeps its own)
	for _, x := range []string{`"a b"`, `u"a b"`, `bytes("a b")`} {
		expectError(t, `out = `+x+`.split_once()`, nil, "wrong_num_arguments: (split_once) expected (sep, ...more), got 0 arguments")
		expectError(t, `out = `+x+`.split_once([" "])`, nil, "to pass several, spread it: s.split_once(xs...)")
		expectError(t, `out = `+x+`.split_once(func(c) { return true })`, nil, "invalid_argument_type: (split_once) argument expects type a value to match (a function is a test: use split_once_if)")
		expectError(t, `out = `+x+`.split_once(" ", func(c) { return true })`, nil, "(a function is a test: use split_once_if)")
		expectError(t, `out = `+x+`[0:0].split_once(func(c) { return true })`, nil, "use split_once_if") // an empty receiver too
		// partition is not a member: split_once (head, separator, tail) or separate_if (two piles)
		expectError(t, `out = `+x+`.partition(" ")`, nil, "has no method partition")
		expectError(t, `out = `+x+`.partition()`, nil, "invalid_method")
	}
	expectError(t, `out = [1].partition(1)`, nil, "has no method partition")
	expectError(t, `"a".split_once([])`, nil, "invalid_argument_type")
	expectError(t, `bytes("a").split_once([])`, nil, "invalid_argument_type")
	expectError(t, `"a".split_once(1.5)`, nil, "invalid_argument_type")
}

// TestSplitIf pins split_if: a cut at every symbol (octet on bytes) that passes, the symbol dropped — exactly
// the pieces split(f) answered: n passing symbols make n+1 pieces, neighbours and ends leaving empty ones — and
// split_once_if, the first such cut, with split_once's three parts and its miss.
func TestSplitIf(t *testing.T) {
	digit := `func(c) { return c >= '0' && c <= '9' }`
	for _, c := range []struct {
		src  string
		want ARR
	}{
		{`"a1b2c"`, ARR{"a", "b", "c"}},
		{`"1a2"`, ARR{"", "a", ""}},
		{`"a12b"`, ARR{"a", "", "b"}},
		{`"12"`, ARR{"", "", ""}},
		{`"abc"`, ARR{"abc"}},
		{`""`, ARR{""}},
		{`"é1€2😀"`, ARR{"é", "€", "😀"}},
	} {
		expectRun(t, `out = `+c.src+`.split_if(`+digit+`)`, nil, c.want)
		runes, bytes := ARR{}, ARR{}
		for _, p := range c.want {
			runes = append(runes, []rune(p.(string)))
			bytes = append(bytes, []byte(p.(string)))
		}
		expectRun(t, `out = `+c.src+`.runes().split_if(`+digit+`)`, nil, runes)
		if !strings.ContainsAny(c.src, "é€😀") {
			expectRun(t, `out = `+c.src+`.bytes().split_if(`+digit+`)`, nil, bytes)
		}
	}
	expectRun(t, `out = "xaxb".split_if(func(i, c) { return i % 2 == 0 })`, nil, ARR{"", "a", "b"})
	expectRun(t, `out = u"xaxb".split_if((i, c) => i % 2 == 0)`, nil, ARR{[]rune(""), []rune("a"), []rune("b")})
	expectRun(t, `out = bytes("xaxb").split_if((i, c) => i % 2 == 0)`, nil, ARR{[]byte(""), []byte("a"), []byte("b")})
	expectRun(t, `out = bytes("héllo").split_if(b => b > 127)`, nil, ARR{[]byte("h"), []byte(""), []byte("llo")}) // octets
	// an undecodable octet is one symbol, its escape
	expectRun(t, `out = "a\xffb".split_if(c => c == '\udcff')`, nil, ARR{"a", "b"})
	expectRun(t, `out = "a\xffb".split_if(c => c.is_utf8())`, nil, ARR{"", "\xff", ""})
	expectRun(t, `out = "a b".split_if(c => c.is_space())`, nil, ARR{"a", "b"})
	// the pieces of a runes / bytes receiver are new values
	expectRun(t, `r := runes("a,b"); p := r.split_if(c => c == ','); p[0].push_in_place('x'); out = [r, p[0]]`, nil, ARR{[]rune("a,b"), []rune("ax")})

	// split_once_if: the first passing symbol is the cut
	expectRun(t, `out = "ab1cd2".split_once_if(`+digit+`)`, nil, ARR{"ab", "1", "cd2"})
	expectRun(t, `out = "1ab".split_once_if(`+digit+`)`, nil, ARR{"", "1", "ab"})
	expectRun(t, `out = "ab1".split_once_if(`+digit+`)`, nil, ARR{"ab", "1", ""})
	expectRun(t, `out = "ab".split_once_if(`+digit+`)`, nil, ARR{"ab", core.Undefined, core.Undefined})
	expectRun(t, `out = "".split_once_if(`+digit+`)`, nil, ARR{"", core.Undefined, core.Undefined})
	expectRun(t, `out = "é€1😀".split_once_if(`+digit+`)`, nil, ARR{"é€", "1", "😀"})
	expectRun(t, `out = "a\xffb".split_once_if(c => !c.is_utf8())`, nil, ARR{"a", "\xff", "b"})
	expectRun(t, `out = "abc".split_once_if((i, c) => i == 1)`, nil, ARR{"a", "b", "c"})
	expectRun(t, `out = u"ab1cd".split_once_if(`+digit+`)`, nil, ARR{[]rune("ab"), []rune("1"), []rune("cd")})
	expectRun(t, `out = u"ab".split_once_if(`+digit+`)`, nil, ARR{[]rune("ab"), core.Undefined, core.Undefined})
	expectRun(t, `out = bytes("ab1cd").split_once_if(`+digit+`)`, nil, ARR{[]byte("ab"), []byte("1"), []byte("cd")})
	expectRun(t, `out = bytes("").split_once_if(`+digit+`)`, nil, ARR{[]byte(""), core.Undefined, core.Undefined})
	expectRun(t, `n := 0; "a1b2".split_once_if(c => { n++; return c == '1' }); out = n`, nil, 2) // stops at the first

	// the raising cells: a non-function, the wrong form, the wrong count — on an empty receiver too
	for _, x := range []string{`"ab"`, `""`, `u"ab"`, `u""`, `bytes("ab")`, `bytes("")`} {
		for _, m := range []string{"split_if", "split_once_if"} {
			expectError(t, `out = `+x+`.`+m+`(',')`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got rune")
			expectError(t, `out = `+x+`.`+m+`(",")`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got string")
			expectError(t, `out = `+x+`.`+m+`(func() { return true })`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
			expectError(t, `out = `+x+`.`+m+`(func(a, b, c) { return true })`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
			expectError(t, `out = `+x+`.`+m+`()`, nil, "wrong_num_arguments: ("+m+") expected (pred), got 0 arguments")
			expectError(t, `out = `+x+`.`+m+`(c => true, c => true)`, nil, "wrong_num_arguments: ("+m+") expected (pred), got 2 arguments")
		}
		expectError(t, `out = `+x+`.split(c => true)`, nil, "(a function is a test: use split_if)")
	}
	// a raising test stops the call
	expectError(t, `out = "ab".split_if(c => c.int() / 0)`, nil, "division_by_zero")
	expectError(t, `out = [1].split_if(c => true)`, nil, "has no method split_if")
}

func TestFlatten(t *testing.T) {
	// no nested arrays — no-op (but still produces a fresh array)
	expectRun(t, `out = [1, 2, 3].flatten()`, nil, ARR{int64(1), int64(2), int64(3)})
	// one level nesting
	expectRun(t, `out = [[1, 2], [3, 4]].flatten()`, nil, ARR{int64(1), int64(2), int64(3), int64(4)})
	// default depth = 1: deeper nesting preserved
	expectRun(t, `out = [1, [2, 3], [4, [5, 6]]].flatten()`, nil, ARR{int64(1), int64(2), int64(3), int64(4), ARR{int64(5), int64(6)}})
	// explicit depth
	expectRun(t, `out = [1, [2, 3], [4, [5, 6]]].flatten(2)`, nil, ARR{int64(1), int64(2), int64(3), int64(4), int64(5), int64(6)})
	// unbounded (negative)
	expectRun(t, `out = [1, [[2, [[3]]]]].flatten(-1)`, nil, ARR{int64(1), int64(2), int64(3)})
	expectRun(t, `out = [1, [[2, [[3]]]]].flatten(-100)`, nil, ARR{int64(1), int64(2), int64(3)})
	// depth 0 = shallow copy (no unwrap)
	expectRun(t, `out = [1, [2, [3]]].flatten(0)`, nil, ARR{int64(1), ARR{int64(2), ARR{int64(3)}}})
	// empty
	expectRun(t, `out = [].flatten()`, nil, ARR{})
	expectRun(t, `out = [].flatten(5)`, nil, ARR{})
	// non-array elements stay intact
	expectRun(t, `out = ["ab", [1, 2]].flatten()`, nil, ARR{"ab", int64(1), int64(2)})
	expectRun(t, `out = [[1], "abc", [[2, 3]]].flatten(1)`, nil, ARR{int64(1), "abc", ARR{int64(2), int64(3)}})
	// fresh top-level array (mutating result doesn't affect original)
	expectRun(t, `
		x = [[1, 2], [3, 4]]
		y = x.flatten()
		y[0] = 99
		out = x[0][0]
	`, nil, int64(1))

	// errors
	expectError(t, `[1, 2].flatten("x")`, nil, "invalid_argument_type")
	expectError(t, `[1, 2].flatten(1, 2)`, nil, "wrong_num_arguments")
}

func TestVMErrorInfo(t *testing.T) {
	expectError(t, `a := 5
a + "boo"`,
		nil, "Runtime Error: invalid_binary_operator: int + string\n\tat test:2:3 in test")

	expectError(t, `a := 5
b := a(5)`,
		nil, "Runtime Error: not_callable: type int is not callable\n\tat test:2:7 in test")

	expectError(t, `a := 5
b := {}
b.x.y = 10`,
		nil, "Runtime Error: key_not_found: (field access) \"x\" not found in record\n\tat test:3:3 in test")

	expectError(t, `
a := func() {
	b := 5
	b += "foo"
}
a()`,
		nil, "Runtime Error: invalid_binary_operator: int + string\n\tat test:4:4 in a\n\tat test:6:2 in test")

	expectError(t, `a := 5
a + import("mod1")`, Opts().Module(
		"mod1", `export "foo"`,
	), ": invalid_binary_operator: int + string\n\tat test:2:3 in test")

	expectError(t, `a := import("mod1")()`,
		Opts().Module(
			"mod1", `
export func() {
	b := 5
	return b + "foo"
}`), "Runtime Error: invalid_binary_operator: int + string\n\tat mod1:4:11 in mod1\n\tat test:1:20 in test")

	expectError(t, `a := import("mod1")()`,
		Opts().Module(
			"mod1", `export import("mod2")()`).
			Module(
				"mod2", `
export func() {
	b := 5
	return b + "foo"
}`), "Runtime Error: invalid_binary_operator: int + string\n\tat mod2:4:11 in mod2\n\tat mod1:1:22 in mod1\n\tat test:1:6 in test")

	expectError(t, `a := [1, 2, 3]; b := a[:"invalid"];`, nil, "Runtime Error: invalid_index_type: (slice) expected int, got string")

	// a slice bound is an int position read as an int parameter is (core.IntArg's acceptance): a refused type
	// raises the operator's invalid_index_type, a fractional number invalid_value — never a truncation
	expectError(t, `a := freeze_shallow([4, 5, 6]); b := a[:false];`, nil, "Runtime Error: invalid_index_type: (slice) expected int, got bool")
	expectError(t, `a := "hello"; b := a[:1.23];`, nil, "Runtime Error: invalid_value: (slice) end must be a whole number, got 1.23")
	expectError(t, `a := bytes("world"); b := a[:time(1)];`, nil, "Runtime Error: invalid_index_type: (slice) expected int, got time")
	expectRun(t, `a := bytes("world"); out = string(a[:"1"]);`, nil, "w")
}

func TestVMErrorUnwrap(t *testing.T) {
	userErr := errors.New("user runtime error")

	userFunc := func(err error) core.Value {
		return core.NewBuiltinClosureValue(
			"user_func",
			core.SignatureOf(0, false),
			func(v core.VM, args []core.Value) (core.Value, error) {
				return core.Undefined, err
			},
		)
	}

	expectError(t, `user_func()`, Opts().Symbol("user_func", userFunc(userErr)), "Runtime Error: "+userErr.Error())
	expectErrorIs(t, `user_func()`, Opts().Symbol("user_func", userFunc(userErr)), userErr)

	wrapUserErr := &customError{err: userErr, str: "custom error"}
	expectErrorIs(t, `user_func()`, Opts().Symbol("user_func", userFunc(wrapUserErr)), wrapUserErr)
	expectErrorIs(t, `user_func()`, Opts().Symbol("user_func", userFunc(wrapUserErr)), userErr)

	var asErr1 *customError
	expectErrorAs(t, `user_func()`, Opts().Symbol("user_func", userFunc(wrapUserErr)), &asErr1)
	require.True(t, asErr1.Error() == wrapUserErr.Error(), "expected error as:%v, got:%v", wrapUserErr, asErr1)

	userModule := func(err error) module {
		return module{
			fns: map[uint64]*core.BuiltinFunction{
				0: core.NewBuiltinFunction(
					"afunction", "()",
					func(v core.VM, a []core.Value) (core.Value, error) {
						return core.Undefined, err
					},
					false),
			},
		}
	}

	expectError(t, `import("mod1").afunction()`, Opts().BuiltinModule("mod1", userModule(userErr)), "Runtime Error: "+userErr.Error())
	expectErrorIs(t, `import("mod1").afunction()`, Opts().BuiltinModule("mod1", userModule(userErr)), userErr)
	expectError(t, `import("mod1").afunction()`, Opts().BuiltinModule("mod1", userModule(wrapUserErr)), "Runtime Error: "+wrapUserErr.Error())
	expectErrorIs(t, `import("mod1").afunction()`, Opts().BuiltinModule("mod1", userModule(wrapUserErr)), wrapUserErr)
	expectErrorIs(t, `import("mod1").afunction()`, Opts().BuiltinModule("mod1", userModule(wrapUserErr)), userErr)

	var asErr2 *customError
	expectErrorAs(t, `import("mod1").afunction()`, Opts().BuiltinModule("mod1", userModule(wrapUserErr)), &asErr2)
	require.True(t, asErr2.Error() == wrapUserErr.Error(), "expected error as:%v, got:%v", wrapUserErr, asErr2)
}

func TestO3_ModuleExportBindingsAreNotEliminated(t *testing.T) {
	expectRun(t,
		`out = import("iface_mod")`,
		Opts().Module("iface_mod", `
res := 6 * 7
export res
`).Optimize(compiler.O3()),
		int64(42),
	)
}

func TestCustomBuiltin(t *testing.T) {
	m := Opts().BuiltinModule("math1",
		module{
			fns: map[uint64]*core.BuiltinFunction{
				0: core.NewBuiltinFunction(
					"abs", "(x)",
					func(v core.VM, a []core.Value) (core.Value, error) {
						r, _ := a[0].AsFloat()
						return core.FloatValue(math.Abs(r)), nil
					},
					false),
			},
		})

	// builtin
	expectRun(t, `math := import("math1"); out = math.abs(1)`, m, 1.0)
	expectRun(t, `math := import("math1"); out = math.abs(-1)`, m, 1.0)
	expectRun(t, `math := import("math1"); out = math.abs(1.0)`, m, 1.0)
	expectRun(t, `math := import("math1"); out = math.abs(-1.0)`, m, 1.0)
}

func TestUserModules(t *testing.T) {
	// export none
	expectRun(t, `out = import("mod1")`,
		Opts().Module("mod1", `fn := func() { return 5.0 }; a := 2`),
		core.Undefined)

	// export values
	expectRun(t, `out = import("mod1")`,
		Opts().Module("mod1", `export 5`), 5)
	expectRun(t, `out = import("mod1")`,
		Opts().Module("mod1", `export "foo"`), "foo")

	// export compound types
	expectRun(t, `out = import("mod1")`, Opts().Module("mod1", `export [1, 2, 3]`), ARR{1, 2, 3})
	expectRun(t, `out = import("mod1")`, Opts().Module("mod1", `export {a: 1, b: 2}`), MAP{"a": 1, "b": 2})

	// export value is immutable
	expectError(t, `m1 := import("mod1"); m1.a = 5`, Opts().Module("mod1", `export {a: 1, b: 2}`), "not_assignable: type immutable-record does not support assignment via indexing or field access")
	expectError(t, `m1 := import("mod1"); m1[1] = 5`, Opts().Module("mod1", `export [1, 2, 3]`), "not_assignable: type immutable-array does not support assignment via indexing or field access")

	// code after export statement will not be executed
	expectRun(t, `out = import("mod1")`,
		Opts().Module("mod1", `a := 10; export a; a = 20`), 10)
	expectRun(t, `out = import("mod1")`,
		Opts().Module("mod1", `a := 10; export a; a = 20; export a`), 10)

	// export function
	expectRun(t, `out = import("mod1")()`,
		Opts().Module("mod1", `export func() { return 5.0 }`), 5.0)
	// export function that reads module-global variable
	expectRun(t, `out = import("mod1")()`,
		Opts().Module("mod1", `a := 1.5; export func() { return a + 5.0 }`), 6.5)
	// export function that read local variable
	expectRun(t, `out = import("mod1")()`,
		Opts().Module("mod1", `export func() { a := 1.5; return a + 5.0 }`), 6.5)
	// export function that read free variables
	expectRun(t, `out = import("mod1")()`,
		Opts().Module("mod1", `export func() { a := 1.5; return func() { return a + 5.0 }() }`), 6.5)

	// recursive function in module
	expectRun(t, `out = import("mod1")`,
		Opts().Module(
			"mod1", `
a := func(x) {
	return x == 0 ? 0 : x + a(x-1)
}

export a(5)
`), 15)
	expectRun(t, `out = import("mod1")`,
		Opts().Module(
			"mod1", `
export func() {
	a := func(x) {
		return x == 0 ? 0 : x + a(x-1)
	}

	return a(5)
}()
`), 15)

	// (main) -> mod1 -> mod2
	expectRun(t, `out = import("mod1")()`,
		Opts().Module("mod1", `export import("mod2")`).
			Module("mod2", `export func() { return 5.0 }`),
		5.0)
	// (main) -> mod1 -> mod2
	//        -> mod2
	expectRun(t, `import("mod1"); out = import("mod2")()`,
		Opts().Module("mod1", `export import("mod2")`).
			Module("mod2", `export func() { return 5.0 }`),
		5.0)
	// (main) -> mod1 -> mod2 -> mod3
	//        -> mod2 -> mod3
	expectRun(t, `import("mod1"); out = import("mod2")()`,
		Opts().Module("mod1", `export import("mod2")`).
			Module("mod2", `export import("mod3")`).
			Module("mod3", `export func() { return 5.0 }`),
		5.0)

	// cyclic imports
	// (main) -> mod1 -> mod2 -> mod1
	expectError(t, `import("mod1")`,
		Opts().Module("mod1", `import("mod2")`).
			Module("mod2", `import("mod1")`),
		"Compile Error: cyclic module import: mod1\n\tat mod2:1:1")
	// (main) -> mod1 -> mod2 -> mod3 -> mod1
	expectError(t, `import("mod1")`,
		Opts().Module("mod1", `import("mod2")`).
			Module("mod2", `import("mod3")`).
			Module("mod3", `import("mod1")`),
		"Compile Error: cyclic module import: mod1\n\tat mod3:1:1")
	// (main) -> mod1 -> mod2 -> mod3 -> mod2
	expectError(t, `import("mod1")`,
		Opts().Module("mod1", `import("mod2")`).
			Module("mod2", `import("mod3")`).
			Module("mod3", `import("mod2")`),
		"Compile Error: cyclic module import: mod2\n\tat mod3:1:1")

	// unknown modules
	expectError(t, `import("mod0")`,
		Opts().Module("mod1", `a := 5`), "module 'mod0' not found")
	expectError(t, `import("mod1")`,
		Opts().Module("mod1", `import("mod2")`), "module 'mod2' not found")

	// module export is deeply immutable: a nested container reachable through it is protected too, not just
	// the top-level exported value.
	expectError(t, `m1 := import("mod1"); m1.a.b = 5`,
		Opts().Module("mod1", `export {a: {b: 3}}`),
		"not_assignable: type immutable-record does not support assignment via indexing or field access")
	// protection reaches arbitrarily deep (array nested two levels down inside a record), not just one level.
	expectError(t, `m1 := import("mod1"); m1.a.b[0] = 99`,
		Opts().Module("mod1", `export {a: {b: [1, 2, 3]}}`),
		"not_assignable: type immutable-array does not support assignment via indexing or field access")
	expectRun(t, `m1 := import("mod1"); out = is_immutable(m1.a.b)`,
		Opts().Module("mod1", `export {a: {b: [1, 2, 3]}}`), true)

	// make sure module has same builtin functions
	expectRun(t, `out = import("mod1")`,
		Opts().Module("mod1", `export func() { return type_name(0) }()`),
		"int")

	// 'export' statement is ignored outside module
	expectRun(t, `a := 5; export func() { a = 10 }(); out = a`,
		Opts().Skip2ndPass(), 5)

	// 'export' must be in the top-level
	expectError(t, `import("mod1")`,
		Opts().Module("mod1", `func() { export 5 }()`),
		"Compile Error: export not allowed inside function\n\tat mod1:1:10")
	expectError(t, `import("mod1")`,
		Opts().Module("mod1", `func() { func() { export 5 }() }()`),
		"Compile Error: export not allowed inside function\n\tat mod1:1:19")

	// module cannot access outer scope
	expectError(t, `a := 5; import("mod1")`,
		Opts().Module("mod1", `export a`),
		"Compile Error: unresolved reference 'a'\n\tat mod1:1:8")

	// runtime error within modules
	expectError(t, `
a := 1;
b := import("mod1");
b(a)`,
		Opts().Module("mod1", `
export func(a) {
   a()
}
`), "Runtime Error: not_callable: type int is not callable\n\tat mod1:3:5 in mod1\n\tat test:4:2 in test")

	// module skipping export
	expectRun(t, `out = import("mod0")`,
		Opts().Module("mod0", ``), core.Undefined)
	expectRun(t, `out = import("mod0")`,
		Opts().Module("mod0", `if 1 { export true }`), true)
	expectRun(t, `out = import("mod0")`,
		Opts().Module("mod0", `if 0 { export true }`),
		core.Undefined)
	expectRun(t, `out = import("mod0")`,
		Opts().Module("mod0", `if 1 { } else { export true }`),
		core.Undefined)
	expectRun(t, `out = import("mod0")`,
		Opts().Module("mod0", `for v:=0;;v++ { if v == 3 { export true } }`),
		true)
	expectRun(t, `out = import("mod0")`,
		Opts().Module("mod0", `for v:=0;;v++ { if v == 3 { break } }`),
		core.Undefined)

	// duplicate compiled functions
	// NOTE: module "mod" has a function with some local variable, and it's
	//  imported twice by the main script. That causes the same CompiledFunction
	//  put in constants twice and the Bytecode optimization (removing duplicate
	//  constants) should still work correctly.
	expectRun(t, `
m1 := import("mod")
m2 := import("mod")
out = m1.x
	`,
		Opts().Module("mod", `
f1 := func(a, b) {
	c := a + b + 1
	return a + b + 1
}
export { x: 1 }
`),
		1)
}

func TestCustomModuleBlockScopes(t *testing.T) {
	m := Opts().BuiltinModule("rand1",
		module{
			fns: map[uint64]*core.BuiltinFunction{
				0: core.NewBuiltinFunction(
					"intn", "(x)",
					func(v core.VM, a []core.Value) (core.Value, error) {
						r, _ := a[0].AsInt()
						return core.IntValue(rand.Int63n(r)), nil
					},
					false),
			},
		})

	// block scopes in module
	expectRun(t, `out = import("mod1")()`, m.Module(
		"mod1", `
	rand := import("rand1")
	foo := func() { return 1 }
	export func() {
		rand.intn(3)
		return foo()
	}`), 1)

	expectRun(t, `out = import("mod1")()`, m.Module(
		"mod1", `
rand := import("rand1")
foo := func() { return 1 }
export func() {
	rand.intn(3)
	if foo() {}
	return 10
}
`), 10)

	expectRun(t, `out = import("mod1")()`, m.Module(
		"mod1", `
	rand := import("rand1")
	foo := func() { return 1 }
	export func() {
		rand.intn(3)
		if true { foo() }
		return 10
	}
	`), 10)
}

func TestNamedReturn_DefaultUndefined(t *testing.T) {
	expectRun(t, `
		f := func() res {
			// no assignment to res — bare return yields undefined
			return
		}
		out = is_undefined(f())
	`, nil, true)
}

func TestNamedReturn_AssignThenBareReturn(t *testing.T) {
	expectRun(t, `
		f := func() res {
			res = 42
			return
		}
		out = f()
	`, nil, 42)
}

func TestNamedReturn_AssignNoReturnStmt(t *testing.T) {
	expectRun(t, `
		f := func() res {
			res = "hello"
		}
		out = f()
	`, nil, "hello")
}

func TestNamedReturn_ExplicitReturnOverridesNamed(t *testing.T) {
	expectRun(t, `
		f := func() res {
			res = "named"
			return "explicit"
		}
		out = f()
	`, nil, "explicit")
}

func TestNamedReturn_ParameterCollision_Errors(t *testing.T) {
	expectError(t, `
		f := func(x) x { return }
		out = f(1)
	`, nil, "named result")
}

func TestNamedReturn_UnderscoreNotAllowed(t *testing.T) {
	expectError(t, `
		f := func() _ { return }
		out = f()
	`, nil, "named result cannot be '_'")
}

// Regression: each call must reset the named-result slot to undefined.
// Previously the slot reused whatever stack value the previous call left behind, so a function that didn't assign its
// named result could observe a stale value from an unrelated earlier call.
func TestNamedReturn_SlotResetBetweenCalls(t *testing.T) {
	expectRun(t, `
		sign := func(x) s {
			if x > 0 { s = 1 }
			if x < 0 { s = -1 }
			if x == 0 { s = 0 }
		}
		maybe := func(x) r {
			if x { return }
			r = "set"
		}
		_ = sign(0)         // leaves 0 in the slot region
		out = is_undefined(maybe(true))
	`, nil, true)
}

func TestNamedReturn_ReadBeforeAssignIsUndefined(t *testing.T) {
	expectRun(t, `
		f := func() r {
			before := r
			r = 5
			return before
		}
		out = is_undefined(f())
	`, nil, true)
}

func TestNamedReturn_RecursionUsesOwnSlot(t *testing.T) {
	expectRun(t, `
		fact := func(n) r {
			if n <= 1 { r = 1; return }
			r = n * fact(n - 1)
		}
		out = fact(6)
	`, nil, 720)
}

func TestNamedReturn_ConditionalAssignment(t *testing.T) {
	expectRun(t, `
		sign := func(x) s {
			if x > 0 { s = 1 }
			if x < 0 { s = -1 }
			if x == 0 { s = 0 }
		}
		out = [sign(-7), sign(0), sign(3)]
	`, nil, ARR{-1, 0, 1})
}

func TestNamedReturn_ShadowedInInnerBlock(t *testing.T) {
	// A `:=` inside a nested block introduces a new local that shadows the named-result symbol; the outer slot is
	// untouched.
	expectRun(t, `
		f := func() r {
			r = "outer"
			if true {
				r := "inner"
				_ = r
			}
		}
		out = f()
	`, nil, "outer")
}

func TestNamedReturn_MutateThroughReference(t *testing.T) {
	expectRun(t, `
		build := func() obj {
			obj = {a: 1}
			obj.b = 2
		}
		r := build()
		out = [r.a, r.b]
	`, nil, ARR{1, 2})
}

func TestNamedReturn_CapturedByClosure(t *testing.T) {
	// The named result holds a closure that captures a sibling local.
	// Each invocation of the returned closure must observe the same captured environment (closure-over-local, not over
	// slot value).
	expectRun(t, `
		counter := func() c {
			n := 0
			c = func() { n = n + 1; return n }
		}
		inc := counter()
		out = [inc(), inc(), inc()]
	`, nil, ARR{1, 2, 3})
}

func TestNamedReturn_ImmediatelyInvoked(t *testing.T) {
	expectRun(t, `
		out = (func() r { r = 99 })()
	`, nil, 99)
}

func TestNamedReturn_ForLoopAccumulation(t *testing.T) {
	expectRun(t, `
		sumto := func(n) total {
			total = 0
			for i := 1; i <= n; i = i + 1 { total = total + i }
		}
		out = sumto(10)
	`, nil, 55)
}

func TestNamedReturn_VariadicWithNamedResult(t *testing.T) {
	expectRun(t, `
		joinall := func(sep, ...xs) joined {
			joined = ""
			for x in xs {
				if joined == "" { joined = string(x) } else { joined = joined + sep + string(x) }
			}
		}
		out = joinall(",", 1, 2, 3)
	`, nil, "1,2,3")
}

func TestNamedReturn_NameMayShadowBuiltin(t *testing.T) {
	// The named-result identifier is just a local symbol; it can use the same spelling as a builtin (here `len`)
	// without ambiguity.
	expectRun(t, `
		f := func() len {
			len = 7
		}
		out = f()
	`, nil, 7)
}

func TestNamedReturn_BareReturnInLoopUsesNamedSlot(t *testing.T) {
	// A bare `return` inside a loop must yield the current named-result value, not what the call stack happens to hold.
	expectRun(t, `
		find := func(arr, target) idx {
			idx = -1
			for i := 0; i < len(arr); i = i + 1 {
				if arr[i] == target { idx = i; return }
			}
		}
		out = [find([10, 20, 30, 40], 30), find([10, 20, 30, 40], 99)]
	`, nil, ARR{2, -1})
}

func TestNamedReturn_ExplicitReturnExprIgnoresNamedSlot(t *testing.T) {
	expectRun(t, `
		f := func() r {
			r = 1
			return r + 100  // expression value wins
		}
		out = f()
	`, nil, 101)
}

func TestNamedReturn_ReassignMultipleTimes(t *testing.T) {
	expectRun(t, `
		f := func() r {
			r = 1
			r = r + 10
			r = r * 2
		}
		out = f()
	`, nil, 22)
}

func TestDefer_RunsOnExit(t *testing.T) {
	expectRun(t, `
		log := []
		f := func() {
			defer func() { log = log.push("a") }()
			log = log.push("b")
		}
		f()
		out = log
	`, nil, ARR{"b", "a"})
}

func TestDefer_LIFOOrder(t *testing.T) {
	expectRun(t, `
		log := []
		f := func() {
			defer func() { log = log.push(1) }()
			defer func() { log = log.push(2) }()
			defer func() { log = log.push(3) }()
		}
		f()
		out = log
	`, nil, ARR{3, 2, 1})
}

func TestDefer_ArgsCapturedAtDeferTime(t *testing.T) {
	// Plain-call defer evaluates its argument expressions at defer statement time, not at call time.
	expectRun(t, `
		seen := undefined
		record := func(v) { seen = v }
		f := func() {
			x := 10
			defer record(x)
			x = 20
		}
		f()
		out = seen
	`, nil, 10)
}

func TestDefer_RunsOnExplicitReturn(t *testing.T) {
	expectRun(t, `
		log := []
		f := func() {
			defer func() { log = log.push("deferred") }()
			return
		}
		f()
		out = log
	`, nil, ARR{"deferred"})
}

func TestDefer_RootScope_RunsOnExit(t *testing.T) {
	// A root-scope defer runs when the script body ends; several of them run LIFO.
	// Skip2ndPass: as an imported module the body is a function whose defers run at `export`, after the
	// exported value has been read, so the second pass cannot observe them.
	expectRun(t, `
		out = []
		defer func() { out = out.push(1) }()
		defer func() { out = out.push(2) }()
		out = out.push(3)
	`, Opts().Skip2ndPass(), ARR{3, 2, 1})
}

func TestDefer_RootScope_ArgsCapturedAtDeferTime(t *testing.T) {
	expectRun(t, `
		record := func(v) { out = v }
		x := 10
		defer record(x)
		x = 20
	`, Opts().Skip2ndPass(), 10)
}

func TestDefer_RootScope_RecoverEndsScriptNormally(t *testing.T) {
	// recover() in a root defer catches an error raised by the body; the host sees a clean run.
	expectRun(t, `
		defer func() {
			e := recover()
			if e != undefined { out = e.kind() }
		}()
		x := 1/0
		out = "unreachable"
	`, Opts().Skip2ndPass(), "division_by_zero")

	// raised mid-expression, with operands still pushed: the run still ends with an empty operand stack (the
	// harness checks it)
	expectRun(t, `defer func() { out = recover().kind() }(); func(a) {}(1, 2)`, Opts().Skip2ndPass(), "wrong_num_arguments")
	expectRun(t, `defer func() { out = recover().kind() }(); x := 1 + (2 * (1/0))`, Opts().Skip2ndPass(), "division_by_zero")
}

func TestDefer_RootScope_RunsWhenErrorEscapes(t *testing.T) {
	// A recoverable error nothing recovers still runs the root defers, then reaches the host unchanged.
	res, trace, err := traceCompileRun(
		parse(t, "defer func() { ran = true }()\nx := 1/0\n"),
		map[string]core.Value{"ran": core.Undefined},
		nil, nil, nil,
	)
	require.Error(t, err, "\n"+strings.Join(trace, "\n"))
	require.True(t, errors.Is(err, errs.ErrDivisionByZero), "expected division_by_zero, got: %v\n%s", err, strings.Join(trace, "\n"))
	require.Equal(t, core.True, res["ran"], "\n"+strings.Join(trace, "\n"))
}

func TestDefer_RootScope_FatalSkipsDefers(t *testing.T) {
	// A fatal error bypasses recover() and skips the root defers, exactly as it skips a function frame's.
	res, trace, err := traceCompileRun(
		parse(t, "defer func() { ran = true }()\nraise(\"boom\", true)\n"),
		map[string]core.Value{"ran": core.Undefined},
		nil, nil, nil,
	)
	require.Error(t, err, "\n"+strings.Join(trace, "\n"))
	require.Equal(t, core.Undefined, res["ran"], "\n"+strings.Join(trace, "\n"))
}

func TestDefer_RootScope_DeferRaiseReachesHost(t *testing.T) {
	expectError(t, `defer func() { raise("from defer") }()`, nil, "from defer")
}

func TestDefer_RootScope_EarlierDeferRecoversLaterDeferRaise(t *testing.T) {
	expectRun(t, `
		defer func() { e := recover(); if e != undefined { out = e.value() } }()
		defer func() { raise("second") }()
	`, Opts().Skip2ndPass(), "second")
}

func TestDefer_NonCall_Errors(t *testing.T) {
	testFileSet := ast.NewFileSet()
	src := `f := func() { defer 1+1 }`
	testFile := testFileSet.AddFile("test", -1, len(src))
	p := parser.NewParser(testFile, []byte(src), nil)
	_, err := p.ParseFile()
	if err == nil {
		t.Fatal("expected parse error for non-call defer, got none")
	}
}

func TestRecover_OutsideDeferred_ReturnsUndefined(t *testing.T) {
	expectRun(t, `
		f := func() { return is_undefined(recover()) }
		out = f()
	`, nil, true)
}

func TestRecover_NoErrorInDeferred_ReturnsUndefined(t *testing.T) {
	expectRun(t, `
		got := undefined
		f := func() {
			defer func() {
				got = recover()
			}()
		}
		f()
		out = is_undefined(got)
	`, nil, true)
}

func TestRecover_CatchesVMError(t *testing.T) {
	expectRun(t, `
		f := func() res {
			defer func() {
				e := recover()
				if e != undefined {
					res = "caught"
				}
			}()
			x := 1 / 0
			res = "no_error"
		}
		out = f()
	`, nil, "caught")
}

// regression: errors raised from core/ as bare fmt.Errorf were FATAL —
// they bypassed recover() and stopped the VM. Each case below is one converted
// class: argument validation, conversion failure, and render/format failure.
func TestRecover_CatchesCoreErrors(t *testing.T) {
	catch := func(expr string) string {
		return `
			f := func() res {
				defer func() {
					e := recover()
					if e != undefined {
						res = "caught: " + e.string()
					}
				}()
				x := ` + expr + `
				res = "no_error"
			}
			out = f()
		`
	}
	// argument validation (the step-16 probe pair: chunk(0) was catchable, repeat(-1) was not)
	expectRun(t, catch(`[1, 2, 3].repeat(-1)`), nil, "caught: (repeat) repeat count must be non-negative, got -1")
	expectRun(t, catch(`"a,b".trim("ab")`), nil,
		"caught: (trim) argument expects type one symbol (a rune, a byte, or an int code point), got string — one argument is one symbol: write 'x'")
	expectRun(t, catch(`bytes("ab").push('é')`), nil, "caught: (push) the value does not fit a single element of the receiver")
	expectRun(t, catch(`decimal("1.5").rescale(99)`), nil, "caught: (rescale) scale must be between 0 and 19")
	// conversion failure
	expectRun(t, catch(`decimal("99999999999999999999999999999999999.9").int()`), nil,
		"caught: cannot convert decimal to int")
}

func TestRecover_VMError_IsRuntime(t *testing.T) {
	expectRun(t, `
		f := func() res {
			defer func() {
				e := recover()
				if e != undefined {
					res = e.is_runtime()
				}
			}()
			x := 1 / 0
		}
		out = f()
	`, nil, true)
}

func TestRecover_VMError_HasKind(t *testing.T) {
	expectRun(t, `
		f := func() res {
			defer func() {
				e := recover()
				if e != undefined {
					res = e.kind()
				}
			}()
			x := 1 / 0
		}
		out = f()
	`, nil, "division_by_zero")
}

func TestRecover_VMError_HasMessage(t *testing.T) {
	// A runtime error's value() is its message, never the bare kind repeated.
	expectRun(t, `
		f := func() res {
			defer func() {
				e := recover()
				if e != undefined {
					res = e.value()
				}
			}()
			x := 1 / 0
		}
		out = f()
	`, nil, "division by zero")
}

func TestRecover_WrappedSentinel_KeepsDetail(t *testing.T) {
	// The detail a wrapper adds around a message-less sentinel must survive into value().
	expectRun(t, `
		f := func() res {
			defer func() {
				e := recover()
				if e != undefined {
					res = [e.kind(), e.value()]
				}
			}()
			x := format("{0:,x}", [255])
		}
		out = f()
	`, nil, ARR{"unsupported_format_spec", "',' grouping is only supported with decimal verb 'd'; use '_' for base-2/8/16"})
}

func TestRuntimeError_HostTextHasMessage(t *testing.T) {
	// The host text is "kind: message"; an error that once rendered as "kind: kind" now carries real detail.
	expectError(t, `1 / 0`, nil, "Runtime Error: division_by_zero: division by zero")
	expectError(t, `format("{0:,x}", [255])`, nil,
		"Runtime Error: unsupported_format_spec: ',' grouping is only supported with decimal verb 'd'")
	expectError(t, `f := func() { return f() + 1 }; f()`, nil, "Runtime Error: stack_overflow: call frames")
}

func TestRuntimeError_TypedForHost(t *testing.T) {
	// The host branches on the struct, never on the text.
	run := func(t *testing.T, src string) *kavun.RuntimeError {
		t.Helper()
		c := compile(t, src, nil)
		err := c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
		require.Error(t, err)
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "expected a *kavun.RuntimeError, got %T: %v", err, err)
		return re
	}

	t.Run("RuntimeFailure", func(t *testing.T) {
		re := run(t, `x := 1 / 0`)
		require.Equal(t, errs.KindDivisionByZero, re.Kind)
		require.False(t, re.Fatal)
		require.Equal(t, "division by zero", re.Message)
		require.Equal(t, core.NewStringValue("division by zero"), re.Payload)
		require.Equal(t, 1, len(re.Trace))
		require.Equal(t, 1, re.Trace[0].Pos.Line)
		require.Equal(t, "(main)", re.Trace[0].Function)
		require.False(t, re.Trace[0].Deferred)
	})

	t.Run("StructuredPayloadSurvives", func(t *testing.T) {
		re := run(t, `raise({code: 42})`)
		require.Equal(t, core.KindUser, re.Kind)
		require.False(t, re.Fatal)
		v, found, err := re.Payload.AccessIndex(core.NewStringValue("code"))
		require.NoError(t, err)
		require.True(t, found)
		require.Equal(t, core.IntValue(42), v)
	})

	t.Run("FatalFlag", func(t *testing.T) {
		require.True(t, run(t, `raise("x", true)`).Fatal)
	})

	t.Run("TraceIsInnermostFirst", func(t *testing.T) {
		re := run(t, "f := func() { return 1 / 0 }\nf()\n")
		require.Equal(t, 2, len(re.Trace))
		require.Equal(t, 1, re.Trace[0].Pos.Line)
		require.Equal(t, "f", re.Trace[0].Function)
		require.Equal(t, 2, re.Trace[1].Pos.Line)
		require.Equal(t, "(main)", re.Trace[1].Function)
	})

	t.Run("UnwrapChainStillWorks", func(t *testing.T) {
		c := compile(t, `x := 1 / 0`, nil)
		err := c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
		require.True(t, errors.Is(err, errs.ErrDivisionByZero))
		require.NotNil(t, errs.AsError(err))
		require.False(t, errs.IsCritical(err))
		require.True(t, strings.HasPrefix(err.Error(), "Runtime Error: division_by_zero: division by zero\n\tat "))
	})
}

// A callback runs in frames VM.Call drops before the error reaches the host; the trace still lists them, innermost
// first, exactly as a direct call would.
func TestRuntimeError_TraceThroughCallbacks(t *testing.T) {
	const defs = "inner := func(x) {\n\treturn x / 0\n}\nf := func(x) {\n\treturn inner(x)\n}\n"

	// direct call, for reference, then the same raise two levels deep inside a callback
	expectError(t, defs+"f(1)", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:2:11 in inner\n\tat test:5:14 in f\n\tat test:7:2 in test")
	expectError(t, defs+"[1].map(f)", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:2:11 in inner\n\tat test:5:14 in f\n\tat test:7:5 in test")

	// nested callbacks: every level keeps its frames
	expectError(t, defs+"g := func(x) {\n\treturn [x].map(f)\n}\n[1].map(g)", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:2:11 in inner\n\tat test:5:14 in f\n\tat test:8:13 in g\n\tat test:10:5 in test")

	// defers on the way out that do not recover keep it the same error, and so keep its callback frames
	expectError(t, defs+"g := func(x) {\n\tdefer func() { y := 1 }()\n\treturn [x].map(f)\n}\n[1].map(g)", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:2:11 in inner\n\tat test:5:14 in f\n\tat test:9:13 in g\n\tat test:11:5 in test")
	expectError(t, "defer func() { y := 1 }()\n"+defs+"[1].map(f)", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:3:11 in inner\n\tat test:6:14 in f\n\tat test:8:5 in test")

	// a fatal error bypasses the unwinder and keeps them too
	expectError(t, "f := func(x) {\n\traise(\"boom\", true)\n}\n[1].map(f)", nil,
		"Runtime Error: boom\n\tat test:2:7 in f\n\tat test:4:5 in test")

	// a recovered error is a value: raised again, it starts where it is raised
	expectError(t, defs+"e := func() r {\n\tdefer func() { r = recover() }()\n\t[1].map(f)\n}()\nraise(e)", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:11:6 in test")
	// an error a defer raises in place of the callback's has the deferred call's trace, not the callback's frames
	expectError(t, defs+"h := func() {\n\tdefer func() { recover(); raise(\"other\") }()\n\t[1].map(f)\n}\nh()", nil,
		"Runtime Error: other\n\tat test:8:33 in anonymous@test:8:8\n\tat test:8:2 in h (deferred)\n\tat test:11:2 in test")
}

// A deferred call runs in frames dropped before the error reaches the host; the trace still lists them, and the
// owner's line is the defer statement, marked (deferred) — for every error and every callable kind.
func TestRuntimeError_TraceThroughDefers(t *testing.T) {
	const inner = "inner := func() {\n\treturn 1 / 0\n}\n"

	// frames two calls deep inside a deferred closure
	expectError(t, inner+"h := func() {\n\tdefer func() { inner() }()\n}\nh()", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:2:11 in inner\n\tat test:5:22 in anonymous@test:5:8\n\tat test:5:2 in h (deferred)\n\tat test:7:2 in test")

	// raised before the deferred call has a frame: a script function's wrong count, a native's, a member's
	expectError(t, "f := func(a, b) { return a }\nh := func() { defer f(1) }\nh()", nil,
		"Runtime Error: wrong_num_arguments: (f) expected (a, b), got 1 argument\n\tat test:2:15 in h (deferred)\n\tat test:3:2 in test")
	expectError(t, "defer len()\nx := 1", nil,
		"Runtime Error: wrong_num_arguments: (len) expected (x), got 0 arguments\n\tat test:1:1 in test (deferred)")
	expectError(t, "h := func() {\n\tdefer \"a\".pad_start()\n}\nh()", nil,
		"Runtime Error: wrong_num_arguments: (pad_start) expected (n[, fill]), got 0 arguments\n\tat test:2:2 in h (deferred)\n\tat test:4:2 in test")

	// a callback raised inside a deferred closure, and inside a deferred member call
	expectError(t, inner+"cb := func(x) { return inner() }\nh := func() {\n\tdefer func() { [1].map(cb) }()\n}\nh()", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:2:11 in inner\n\tat test:4:29 in cb\n\tat test:6:21 in anonymous@test:6:8\n\tat test:6:2 in h (deferred)\n\tat test:8:2 in test")
	expectError(t, inner+"cb := func(x) { return inner() }\nh := func() {\n\tdefer [1].map(cb)\n}\nh()", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:2:11 in inner\n\tat test:4:29 in cb\n\tat test:6:2 in h (deferred)\n\tat test:8:2 in test")

	// nested defers: every deferred level is its owner's defer statement
	expectError(t, "f := func() {\n\tdefer func() {\n\t\tdefer func() { x := 1 / 0 }()\n\t}()\n}\nf()", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:3:25 in anonymous@test:3:9\n\tat test:3:3 in anonymous@test:2:8 (deferred)\n\tat test:2:2 in f (deferred)\n\tat test:6:2 in test")

	// a defer at the script's top level, on a normal exit and in place of the body's error
	expectError(t, inner+"defer func() { inner() }()\nx := 1", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:2:11 in inner\n\tat test:4:21 in anonymous@test:4:7\n\tat test:4:1 in test (deferred)")
	expectError(t, inner+"defer func() { raise(\"newer\") }()\ninner()", nil,
		"Runtime Error: newer\n\tat test:4:21 in anonymous@test:4:7\n\tat test:4:1 in test (deferred)")

	// a deferred closure raising after the function's own error, two calls deep: the newest error's trace, without
	// the frames the first one was unwinding
	expectError(t, inner+"g := func() { return inner() }\nf := func() {\n\tdefer func() { raise(\"newer\") }()\n\tg()\n}\nf()", nil,
		"Runtime Error: newer\n\tat test:6:22 in anonymous@test:6:8\n\tat test:6:2 in f (deferred)\n\tat test:9:2 in test")

	// a defer that does not raise leaves the function's own error and its trace alone
	expectError(t, inner+"f := func() {\n\tdefer func() { x := 1 }()\n\tinner()\n}\nf()", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:2:11 in inner\n\tat test:6:7 in f\n\tat test:8:2 in test")

	// an error inside a deferred call, recovered by an outer recover(): a value; nothing of it stays behind
	expectError(t, inner+"f := func() r {\n\tdefer func() { r = recover() }()\n\tdefer func() { inner() }()\n}\ne := f()\nfail := func() { return 1 / 0 }\nfail()", nil,
		"Runtime Error: division_by_zero: division by zero\n\tat test:9:27 in fail\n\tat test:10:5 in test")
	expectRun(t, inner+"f := func() r {\n\tdefer func() { r = recover() }()\n\tdefer func() { inner() }()\n}\nout = f().kind()", nil, "division_by_zero")
}

// RuntimeError.Trace carries the function and the deferred mark beside each position.
func TestRuntimeError_TraceFrames(t *testing.T) {
	c := compile(t, "f := func(a, b) { return a }\nh := func() {\n\tdefer f(1)\n}\nh()\n", nil)
	err := c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re), "expected a *kavun.RuntimeError, got %T: %v", err, err)
	require.Equal(t, 2, len(re.Trace))
	require.Equal(t, 3, re.Trace[0].Pos.Line)
	require.Equal(t, 2, re.Trace[0].Pos.Column)
	require.Equal(t, "h", re.Trace[0].Function)
	require.True(t, re.Trace[0].Deferred)
	require.Equal(t, 5, re.Trace[1].Pos.Line)
	require.Equal(t, "(main)", re.Trace[1].Function)
	require.False(t, re.Trace[1].Deferred)
	require.Equal(t, "at (main):3:2 in h (deferred)", re.Trace[0].String())
}

// Every hook family has exactly one translation point, so a raw Go error can never reach the unwinder (where a
// non-*errs.Error is read as fatal and stops the VM). These were the reachable holes.
// One kind, one severity, one category — the invariant the whole error model rests on. Every constructor in
// errs is listed here; a new one must be added, which is the point.
// An empty sequence has no first/last/min/max/sum/avg to give, on any sequence type. It raises, and the member
// form's trailing default is the one opt-out — the same shape the conversions use.
func TestEmptySequenceAggregatesRaise(t *testing.T) {
	receivers := map[string]string{
		"array":  `[]`,
		"string": `""`,
		"runes":  `u""`,
		"bytes":  `bytes([])`,
		"range":  `range()`,
	}
	members := map[string][]string{
		"array":  {"first", "last", "min", "max", "sum", "avg"},
		"string": {"first", "last", "min", "max"},
		"runes":  {"first", "last", "min", "max"},
		"bytes":  {"first", "last", "min", "max"},
		"range":  {"first", "last", "min", "max", "sum", "avg"},
	}
	for recv, expr := range receivers {
		for _, m := range members[recv] {
			t.Run(recv+"/"+m, func(t *testing.T) {
				expectError(t, "out = "+expr+"."+m+"()", nil, "invalid_value: ("+m+") empty sequence")
				expectRun(t, "out = "+expr+"."+m+"(7)", nil, 7)
			})
		}
	}

	// A non-empty receiver is unaffected, and an undefined ELEMENT is still answered as itself — which is
	// exactly why the empty case could not keep answering undefined.
	expectRun(t, `out = [undefined, 7].first()`, nil, core.Undefined)
	expectRun(t, `out = [1, 2, 3].first()`, nil, 1)
}

// No decimal operation produces a NaN: every path that would raises instead, matching float.
func TestDecimalNaNRaises(t *testing.T) {
	cases := []struct{ src, kind string }{
		{`1d / 0d`, "division_by_zero"},
		{`0d / 0d`, "division_by_zero"},
		{`1d % 0d`, "division_by_zero"},
		{`1 / 0d`, "division_by_zero"},
		{`decimal("-1").sqrt()`, "invalid_value"},
		{`decimal("99999999999999999999999999999999999999") * 100d`, "invalid_value"},
		{`(1e39).decimal()`, "conversion"},
		{`decimal("abc")`, "conversion"},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			expectRun(t, `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e.kind() } }(); f(); result = "NO RAISE" }
out = try(func(){ return `+tc.src+` })
`, Opts().Skip2ndPass(), tc.kind)
		})
	}

	// Nothing a script can hold is NaN, so is_nan() is constantly false for a produced decimal.
	expectRun(t, `out = [(1d).is_nan(), (0d).is_nan(), (1d/3d).is_nan()]`, nil, ARR{false, false, false})
	expectRun(t, `out = is_undefined((1d).error_details())`, nil, true)
}

func TestErrorKindSeverityAndCategory(t *testing.T) {
	recoverable := []*errs.Error{
		errs.NewDivisionByZeroError(),
		errs.NewInvalidArgumentTypeError("f", "first", "int", "string"),
		errs.NewIndexOutOfBoundsError("f", 5, 2),
		errs.NewKeyNotFoundError("key access", `"k"`, "dict"),
		errs.NewInvalidUnpackTypeError("int"),
		errs.NewInvalidUnpackTargetError("detail"),
		errs.NewUnpackCountError("2 positions", "array of length 3"),
		errs.NewWrongNumArgumentsError("f", "1 argument", "2 arguments"),
		errs.NewNotAccessibleError("int"),
		errs.NewNotAssignableError("int"),
		errs.NewNotCallableError("int"),
		errs.NewNotIterableError("int"),
		errs.NewNotAppendableError("int"),
		errs.NewNotMutableError("f", "array"),
		errs.NewNotDeletableError("int"),
		errs.NewNotSliceableError("int"),
		errs.NewSliceStepZeroError(),
		errs.NewInvalidIndexTypeError("f", "array", "string"),
		errs.NewInvalidSelectorError("record", "x"),
		errs.NewNotImplementedError("detail"),
		errs.NewInvalidUnaryOperatorError("-", "array"),
		errs.NewInvalidBinaryOperatorError("+", "array", "int"),
		errs.NewInvalidMethodError("f", "int"),
		errs.NewUnsupportedFormatSpecMsg("detail"),
		errs.NewConversionError("string", "int", ""),
		errs.NewIOError("os.remove", errors.New("boom")),
		errs.NewRequirementError("detail"),
		errs.NewInvalidValueError("detail"),
		errs.NewModuleNotFoundError("import", "m"),
		errs.NewModuleNotAllowedError("os"),
		errs.NewUndefinedVariableError("x"),
		errs.NewJSONEncodingError("detail"),
		errs.NewJSONDecodingError("detail"),
		errs.NewNoJSONEncodingError("function"),
		errs.NewBinaryEncodingError("detail"),
		errs.NewNoBinaryEncodingError("function"),
		errs.NewFormattingError("detail"),
		errs.NewNoFormattingError("function"),
		errs.FromFormatSpecError("format", errors.New("boom")),
		errs.NewRecoverableError("custom", "detail"),
	}
	for _, e := range recoverable {
		require.True(t, e.Recoverable, "kind %q must be recoverable", e.Kind)
		require.False(t, errs.IsCritical(e), "kind %q must not be critical", e.Kind)
		require.True(t, e.Message != "", "kind %q must carry a message", e.Kind)
	}

	// Requirement is the one recoverable constructor with its own category; everything else above is runtime,
	// and the user category is set on the value side (error(...)/raise(...)), not through errs.
	require.Equal(t, errs.CategoryRequirement.String(), errs.NewRequirementError("d").Category.String())
	require.Equal(t, errs.CategoryRuntime.String(), errs.NewDivisionByZeroError().Category.String())

	// Fatal is "the VM cannot continue" only. A limit the script's own arguments drove is NOT here — it is a
	// recoverable invalid_value, because the script could have asked for less.
	fatal := []*errs.Error{
		errs.NewStackOverflowError("call frames"),
		errs.NewInternalError("detail"),
		errs.NewHostError("detail"),
	}
	for _, e := range fatal {
		require.False(t, e.Recoverable, "kind %q must be fatal", e.Kind)
		require.True(t, errs.IsCritical(e), "kind %q must be critical", e.Kind)
		require.Equal(t, errs.CategorySystem.String(), e.Category.String(), "kind %q must be system", e.Kind)
	}
}

// The regexp expansion ceiling is argument-driven, so it is recoverable like every other declared limit.
func TestDeclaredLimitsAreRecoverable(t *testing.T) {
	expectRun(t, `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e.kind() } }(); result = f() }
out = [
	try(func(){ return "ab".repeat(1000000000000) }),
	try(func(){ return "ab".pad_start(1000000000000) }),
	try(func(){ return [1].repeat(1000000000000) }),
]
`, Opts().Skip2ndPass(), ARR{"invalid_value", "invalid_value", "invalid_value"})
}

func TestHookErrorsAreKinded(t *testing.T) {
	probe := `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = ["RAISED", e.kind()] } }(); result = ["OK", f()] }
`
	cases := []struct{ name, expr, kind string }{
		// A member's format() used to hand the raw fspec error straight through: kind-less, therefore FATAL.
		{"error.format", `error("x").format("{:,}")`, "unsupported_format_spec"},
		{"int.format", `(5).format("{:,}")`, "unsupported_format_spec"},
		{"string.format", `"ab".format("}}}{")`, "unsupported_format_spec"},
		{"free format", `format("{0:", [1])`, "unsupported_format_spec"},
		// json encode/decode.
		{"json.encode", `import("json").encode(func(){})`, "json_encoding"},
		{"json.decode", `import("json").decode("{")`, "json_decoding"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			expectRun(t, probe+"out = try(func(){ return "+tc.expr+" })",
				Opts().Skip2ndPass(), ARR{"RAISED", tc.kind})
		})
	}
}

func TestHostSetupMistakesAreFatalHostErrors(t *testing.T) {
	// Registering over a builtin type slot is a host mistake, not a script fault.
	err := core.SetValueType(1, core.ValueTypeDescr{})
	require.Error(t, err)
	e := errs.AsError(err)
	require.NotNil(t, e)
	require.Equal(t, errs.KindHost, e.Kind)
	require.True(t, errs.IsCritical(err))
}

func TestRequire(t *testing.T) {
	// The happy path: a satisfied requirement answers undefined and the script carries on.
	expectRun(t, `require(1 > 0, "positive"); out = "ran"`, nil, "ran")
	expectRun(t, `out = require(true, "x")`, nil, core.Undefined)

	// A failed requirement raises a recoverable error of its own category.
	expectRun(t, `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = [e.kind(), e.value(), e.is_requirement(), e.is_user(), e.is_runtime()] } }(); result = ["OK", f()] }
out = try(func(){ require(false, "amount must be positive") })
`, nil, ARR{"requirement", "amount must be positive", true, false, false})

	// The payload passes through untouched, so a structured reason survives to the host.
	expectRun(t, `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e.value() }}(); result = f() }
out = try(func(){ require(false, {field: "amount", reason: "negative"}) }).field
`, nil, "amount")

	// Truthiness is the same is_true() uses.
	expectRun(t, `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e.kind() }}(); result = "no raise" }
out = [try(func(){ require([], "empty") }), try(func(){ require([1], "nonempty") })]
`, nil, ARR{"no raise", "no raise"})

	expectError(t, `require(false, "a", "b")`, nil, "wrong_num_arguments")
	expectError(t, `require(true)`, nil, "wrong_num_arguments")

	// Uncaught, it reaches the host with its kind.
	expectError(t, `require(false, "bad input")`, nil, "Runtime Error: requirement: bad input")
}

func TestRequire_PayloadReachesHostTyped(t *testing.T) {
	c := compile(t, `require(false, {field: "amount", reason: "must be positive"})`, nil)
	err := c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
	require.Error(t, err)

	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re))
	require.Equal(t, errs.KindRequirement, re.Kind)
	require.Equal(t, errs.CategoryRequirement.String(), re.Category.String())
	require.False(t, re.Fatal)

	field, found, err := re.Payload.AccessIndex(core.NewStringValue("field"))
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, core.NewStringValue("amount"), field)
}

func TestErrorCategory_HostSide(t *testing.T) {
	cases := []struct {
		src      string
		category errs.Category
	}{
		{`x := 1 / 0`, errs.CategoryRuntime},
		{`x := "abc".int()`, errs.CategoryRuntime},
		{`raise("boom")`, errs.CategoryUser},
		{`raise({code: 1})`, errs.CategoryUser},
		{`require(false, "nope")`, errs.CategoryRequirement},
		{`f := func() { return f() + 1 }; f()`, errs.CategorySystem},
	}
	for _, tc := range cases {
		t.Run(tc.src, func(t *testing.T) {
			c := compile(t, tc.src, nil)
			err := c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
			require.Error(t, err)
			var re *kavun.RuntimeError
			require.True(t, errors.As(err, &re))
			require.Equal(t, tc.category.String(), re.Category.String(), "kind was %q", re.Kind)
			require.Equal(t, tc.category == errs.CategorySystem, re.Fatal)
		})
	}
}

func TestRecover_RaiseUserError(t *testing.T) {
	expectRun(t, `
		f := func() res {
			defer func() {
				e := recover()
				if e != undefined {
					res = e.value()
				}
			}()
			raise(error({code: "boom"}))
		}
		v := f()
		out = v.code
	`, nil, "boom")
}

func TestRecover_RaisedUserError_IsNotRuntime(t *testing.T) {
	expectRun(t, `
		f := func() res {
			defer func() {
				e := recover()
				if e != undefined {
					res = e.is_runtime()
				}
			}()
			raise(error("nope"))
		}
		out = f()
	`, nil, false)
}

func TestRecover_OnlyDirectlyInDeferred(t *testing.T) {
	// recover() must be called directly from the deferred function; indirection through another call returns undefined,
	// so the raised error is not cleared and propagates out.
	expectError(t, `
		inner := func() { return recover() }
		f := func() {
			defer func() {
				inner()
			}()
			raise(error("escapes_through_inner"))
		}
		f()
	`, nil, "escapes_through_inner")
}

func TestRecover_ErrorEscapesIfNotRecovered(t *testing.T) {
	expectError(t, `
		f := func() {
			defer func() {
				// don't call recover()
			}()
			raise(error("escapes"))
		}
		f()
	`, nil, "escapes")
}

func TestDefer_RunsBeforeUnrecoveredErrorEscapes(t *testing.T) {
	expectError(t, `
		log := []
		f := func() {
			defer func() { log = log.push("did defer") }()
			raise(error("oops"))
		}
		f()
	`, nil, "oops")
}

func TestRecover_NamedResultUpdatedByDefer(t *testing.T) {
	expectRun(t, `
		f := func() res {
			defer func() {
				if recover() != undefined {
					res = "rescued"
				}
			}()
			res = "ok"
			raise(error("bang"))
		}
		out = f()
	`, nil, "rescued")
}

func TestDefer_AccessAndModifyNamedResult(t *testing.T) {
	expectRun(t, `
		f := func(x) res {
			defer func() {
				res = res + 100
			}()
			res = x
		}
		out = f(5)
	`, nil, 105)
}

func TestDefer_LaterDeferStillRunsAfterRecover(t *testing.T) {
	expectRun(t, `
		log := []
		f := func() res {
			defer func() { log = log.push("outer") }()
			defer func() {
				if recover() != undefined {
					log = log.push("recovered")
				}
			}()
			raise(error("boom"))
		}
		f()
		out = log
	`, nil, ARR{"recovered", "outer"})
}

func TestDefer_RaisedInsideDefer_CanBeRecoveredByEarlierDefer(t *testing.T) {
	// defers run LIFO; an earlier-registered defer (= later to run) can recover an error raised by a later-registered
	// defer (= run earlier).
	expectRun(t, `
		f := func() res {
			defer func() {
				if recover() != undefined {
					res = "outer_caught"
				}
			}()
			defer func() {
				raise(error("from_inner_defer"))
			}()
			res = "ok"
		}
		out = f()
	`, nil, "outer_caught")
}

// is_runtime() returns false for user errors and true for runtime ones.
func TestRecover_IsRuntime_ForRuntimeError(t *testing.T) {
	expectRun(t, `
f := func() res {
  defer func() {
    e := recover()
    if e != undefined {
      res = e.is_runtime()
    }
  }()
  x := 1 / 0
}
out = f()
`, nil, true)
}

func TestRecover_IsRuntime_ForUserError(t *testing.T) {
	expectRun(t, `
f := func() res {
  defer func() {
    e := recover()
    if e != undefined {
      res = e.is_runtime()
    }
  }()
  raise(error("oops"))
}
out = f()
`, nil, false)
}

// kind() reports specific runtime error kinds; new "not_iterable" tag should surface when iterating a non-iterable value.
func TestRecover_NotIterable_Kind(t *testing.T) {
	expectRun(t, `
f := func() res {
  defer func() {
    e := recover()
    if e != undefined {
      res = e.kind()
    }
  }()
  for i in true {  // bool is not_iterable
    _ = i
  }
}
out = f()
`, nil, "not_iterable")
}

// not_callable kind is exposed via recover().
func TestRecover_NotCallable_Kind(t *testing.T) {
	expectRun(t, `
f := func() res {
  defer func() {
    e := recover()
    if e != undefined {
      res = e.kind()
    }
  }()
  x := 42
  x()
}
out = f()
`, nil, "not_callable")
}

// wrong_num_arguments is exposed via recover().
func TestRecover_WrongNumArguments_Kind(t *testing.T) {
	expectRun(t, `
f := func() res {
  defer func() {
    e := recover()
    if e != undefined {
      res = e.kind()
    }
  }()
  g := func(a, b) { return a + b }
  g(1)
}
out = f()
`, nil, "wrong_num_arguments")
}

// User-raised errors carry an empty kind (kind() returns "").
func TestRecover_UserError_KindIsUser(t *testing.T) {
	expectRun(t, `
f := func() res {
  defer func() {
    e := recover()
    if e != undefined {
      res = e.kind()
    }
  }()
  raise(error("boom"))
}
out = f()
`, nil, "user")
}

// Critical (Fatal) Go errors raised by host-supplied builtins must bypass deferred recover() and escape directly to the host.
func TestRecover_FatalErrorBypassesRecover(t *testing.T) {
	fatalBuiltin := core.NewBuiltinClosureValue(
		"do_fatal",
		core.SignatureOf(0, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			return core.Undefined, errs.NewFatalError("custom_fatal", "host requested abort")
		})

	expectError(t, `
f := func() {
  defer func() { _ = recover() }()  // tries to swallow but cannot
  do_fatal()
}
f()
`,
		Opts().Symbol("do_fatal", fatalBuiltin).Skip2ndPass(),
		"custom_fatal: host requested abort",
	)
}

// Recoverable Go errors raised by host-supplied builtins are caught by deferred recover().
func TestRecover_RecoverableErrorIsCaught(t *testing.T) {
	recBuiltin := core.NewBuiltinClosureValue(
		"do_logical",
		core.SignatureOf(0, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			return core.Undefined, errs.NewRecoverableError("custom_kind", "user level mistake")
		})

	expectRun(t, `
f := func() res {
  defer func() {
    e := recover()
    if e != undefined { res = e.kind() }
  }()
  do_logical()
}
out = f()
`,
		Opts().Symbol("do_logical", recBuiltin).Skip2ndPass(),
		"custom_kind",
	)
}

// Script-level fatal errors raised via `error(payload, true)` must bypass deferred recover() and escape directly to the host.
func TestRecover_ScriptFatalErrorBypassesRecover(t *testing.T) {
	expectError(t, `
f := func() {
  defer func() { _ = recover() }()  // tries to swallow but cannot
  raise(error("boom", true))
}
f()
`,
		Opts().Skip2ndPass(),
		"boom",
	)
}

// raise(err, true) promotes an otherwise-recoverable error to fatal so recover() cannot catch it.
func TestRecover_RaiseFatalFlagPromotesToFatal(t *testing.T) {
	expectError(t, `
f := func() {
  defer func() { _ = recover() }()
  raise(error("boom"), true)
}
f()
`,
		Opts().Skip2ndPass(),
		"boom",
	)
}

// raise(non_error, true) wraps the payload in a fatal error.
func TestRecover_RaiseFatalFlagOnRawPayload(t *testing.T) {
	expectError(t, `
f := func() {
  defer func() { _ = recover() }()
  raise("plain", true)
}
f()
`,
		Opts().Skip2ndPass(),
		"plain",
	)
}

// raise(err, false) demotes a fatal error back to recoverable so recover() catches it at all — which is the only
// way the demotion is observable, since a caught error is recoverable by construction.
func TestRecover_RaiseFalseFlagDemotesToRecoverable(t *testing.T) {
	expectRun(t, `
e := error("boom", true)
f := func() res {
  defer func() {
    r := recover()
    if r != undefined { res = r.value() }
  }()
  raise(e, false)
}
out = f()
`, nil, "boom")
}

// ...and the original error value is left untouched: raising it again, without the flag, still bypasses recover().
func TestRecover_RaiseFalseFlagLeavesOriginalFatal(t *testing.T) {
	expectError(t, `
e := error("boom", true)
f := func() { defer func(){ _ = recover() }(); raise(e) }
f()
`, Opts().Skip2ndPass(), "boom")
}

// Script-level error with explicit fatal=false is still recoverable (matches default).
func TestRecover_ScriptExplicitNonFatalIsRecovered(t *testing.T) {
	expectRun(t, `
f := func() res {
  defer func() {
    e := recover()
    if e != undefined { res = e.kind() }
  }()
  raise(error("boom", false))
}
out = f()
`, nil, "user")
}

// `return EXPR` in a function with a named result is sugar for `name = EXPR; return`. Defers can observe and mutate
// the returned value through the named result. Matches Go semantics.
func TestReturnExpr_NamedResult_DeferMutates(t *testing.T) {
	expectRun(t, `
		f := func() r {
			defer func() { r = r + 1 }()
			return 41
		}
		out = f()
	`, nil, 42)
}

func TestReturnExpr_NamedResult_DeferOverrides(t *testing.T) {
	expectRun(t, `
		f := func() r {
			defer func() { r = "deferred" }()
			return "explicit"
		}
		out = f()
	`, nil, "deferred")
}

func TestReturnExpr_NamedResult_NoDefer_UnaffectedByNamedSlot(t *testing.T) {
	// Without defers, `return EXPR` should still produce EXPR — writing to the named-result slot is a no-op for
	// the visible return value when there are no defers to observe it.
	expectRun(t, `
		f := func() r {
			r = "init"
			return "explicit"
		}
		out = f()
	`, nil, "explicit")
}

func TestReturnExpr_NoNamedResult_DeferIrrelevant(t *testing.T) {
	expectRun(t, `
		f := func() {
			defer func() {}()
			return 7
		}
		out = f()
	`, nil, 7)
}

// `defer obj.method()` calls the method when the surrounding function exits. recover() inside such a method does
// NOT catch a raised error (the method dispatch path doesn't push a Kavun-level deferred-for frame). This codifies
// the current limitation; if/when method-call defers gain recover support, this test should be updated.
func TestDeferMethodCall_DoesNotEnableRecover(t *testing.T) {
	expectError(t, `
		// `+"`recover_helper`"+` is reachable as a method of nothing — we just verify recover() inside a deferred
		// method call (acting on a value) cannot swallow a raised error.
		f := func() {
			arr := [1,2,3]
			defer arr.sort()  // a valid deferred method call; sort() can't recover()
			raise(error("escapes_through_method_defer"))
		}
		f()
	`, nil, "escapes_through_method_defer")
}

// recover() invoked from inside a host builtin running as a defer returns Undefined (the builtin is not a Kavun
// deferred-for frame). Therefore the raised error escapes.
func TestRecover_FromHostBuiltinAsDefer_IsIneffective(t *testing.T) {
	probe := core.NewBuiltinClosureValue(
		"probe_recover",
		core.SignatureOf(0, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			// Try to recover from inside a deferred builtin — must return Undefined.
			return v.Recover(), nil
		})

	expectError(t, `
f := func() {
  defer probe_recover()
  raise(error("escapes_past_builtin_defer"))
}
f()
`,
		Opts().Symbol("probe_recover", probe).Skip2ndPass(),
		"escapes_past_builtin_defer",
	)
}

// A host builtin that returns a raw (non-*errs.Error) Go error is classified Fatal and bypasses recover(). This
// matches the documented severity policy: any non-*errs.Error defaults to Fatal.
func TestRecover_RawGoErrorFromBuiltin_IsFatal(t *testing.T) {
	rawBuiltin := core.NewBuiltinClosureValue(
		"do_raw",
		core.SignatureOf(0, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			return core.Undefined, fmt.Errorf("plain go error")
		})

	expectError(t, `
f := func() {
  defer func() { _ = recover() }()  // cannot catch — error is Fatal
  do_raw()
}
f()
`,
		Opts().Symbol("do_raw", rawBuiltin).Skip2ndPass(),
		"plain go error",
	)
}

// Stress: many defers (1000) all run in LIFO order; the first-registered defer (running last) sees the accumulated
// counter. Exercises allocated args slice and per-defer state cleanup at scale.
func TestDefer_ManyDefers_AllRun(t *testing.T) {
	expectRun(t, `
		f := func() res {
			counter := 0
			defer func() { res = counter }()  // registered FIRST → runs LAST → sees final counter
			for i := 0; i < 1000; i = i + 1 {
				defer func() { counter = counter + 1 }()
			}
		}
		out = f()
	`, nil, 1000)
}

// Common real-world idiom: a defer recovers, decides based on the error kind whether to swallow it, and re-raises
// otherwise. The protection is targeted (e.g. division_by_zero) and unrelated errors must propagate unchanged.

// Selective recover: the error kind matches the protected one and is swallowed.
func TestRecover_SelectiveReraise_MatchingKindSwallowed(t *testing.T) {
	expectRun(t, `
		safe_div := func(a, b) res {
			defer func() {
				e := recover()
				if e != undefined {
					if e.kind() == "division_by_zero" {
						res = -1
					} else {
						raise(e)
					}
				}
			}()
			res = a / b
		}
		out = [safe_div(10, 2), safe_div(10, 0)]
	`, nil, ARR{5, -1})
}

// Selective recover: the recovered error is of a different kind, so it is re-raised and escapes the function. The
// caller observes the original error (kind preserved, message preserved).
func TestRecover_SelectiveReraise_NonMatchingReraised(t *testing.T) {
	expectError(t, `
		safe_div := func(a, b) res {
			defer func() {
				e := recover()
				if e != undefined {
					if e.kind() == "division_by_zero" {
						res = -1
					} else {
						raise(e)  // not the kind we protect against — propagate
					}
				}
			}()
			arr := [1, 2, 3]
			_ = arr[a + b]  // index_out_of_bounds, NOT division_by_zero
		}
		safe_div(99, 0)
	`, nil, "index_out_of_bounds")
}

// The re-raised error preserves its original kind so an outer defer can still classify it correctly.
func TestRecover_SelectiveReraise_KindPreservedForOuterRecover(t *testing.T) {
	expectRun(t, `
		outer_kind := ""
		safe_div := func(a, b) res {
			defer func() {
				e := recover()
				if e != undefined {
					if e.kind() == "division_by_zero" {
						res = -1
					} else {
						raise(e)
					}
				}
			}()
			arr := [1, 2, 3]
			_ = arr[10]  // index_out_of_bounds
		}
		g := func() {
			defer func() {
				e := recover()
				if e != undefined { outer_kind = e.kind() }
			}()
			safe_div(1, 1)
		}
		g()
		out = outer_kind
	`, nil, "index_out_of_bounds")
}

// User-raised errors aren't filtered by kind here ("user"): they too can be selectively re-raised based on payload.
func TestRecover_SelectiveReraise_UserErrorByPayload(t *testing.T) {
	// Code "expected" is swallowed; code "fatal" is re-raised with its original payload intact.
	expectError(t, `
		guarded := func(payload) res {
			defer func() {
				e := recover()
				if e != undefined {
					v := e.value()
					if v.code == "expected" {
						res = "handled"
					} else {
						raise(e)
					}
				}
			}()
			raise(error(payload))
		}
		_ = guarded({code: "expected"})           // swallowed
		_ = guarded({code: "unexpected_boom"})    // re-raised
	`, nil, "unexpected_boom")
}

// Re-raising the recovered error from inside a defer is itself catchable by an *earlier-registered* defer
// (which runs later). This mirrors the LIFO interaction already tested for fresh raises.
func TestRecover_SelectiveReraise_CaughtByEarlierDefer(t *testing.T) {
	expectRun(t, `
		f := func() res {
			defer func() {
				// outermost — runs last; catches the re-raised error.
				e := recover()
				if e != undefined && e.kind() == "division_by_zero" {
					res = "outer_caught"
				}
			}()
			defer func() {
				// inner — runs first; recovers, inspects, re-raises because it only handles "not_iterable".
				e := recover()
				if e != undefined {
					if e.kind() == "not_iterable" {
						res = "inner_swallowed"
					} else {
						raise(e)
					}
				}
			}()
			x := 1 / 0
		}
		out = f()
	`, nil, "outer_caught")
}

// recover() called from a nested *non-deferred* helper function returns undefined and the error propagates.
// This is the contrapositive of TestRecover_OnlyDirectlyInDeferred phrased in terms of the new Recover() guard.
func TestRecover_NestedHelper_ReturnsUndefined(t *testing.T) {
	expectError(t, `
		helper := func() { _ = recover() }
		f := func() {
			defer func() { helper() }()
			raise(error("nested_helper_cannot_recover"))
		}
		f()
	`, nil, "nested_helper_cannot_recover")
}

func TestBuiltinIsPredicates(t *testing.T) {
	cases := []struct {
		name string
		expr string
		want bool
	}{
		// is_string
		{"is_string/string", `is_string("a")`, true},
		{"is_string/runes", `is_string(runes("a"))`, false},
		{"is_string/int", `is_string(1)`, false},

		// is_runes
		{"is_runes/runes", `is_runes(runes("a"))`, true},
		{"is_runes/string", `is_runes("a")`, false},

		// is_int
		{"is_int/int", `is_int(1)`, true},
		{"is_int/float", `is_int(1.0)`, false},

		// is_float
		{"is_float/float", `is_float(1.0)`, true},
		{"is_float/int", `is_float(1)`, false},

		// is_decimal
		{"is_decimal/decimal", `is_decimal(decimal("1.5"))`, true},
		{"is_decimal/float", `is_decimal(1.5)`, false},

		// is_bool
		{"is_bool/true", `is_bool(true)`, true},
		{"is_bool/int", `is_bool(0)`, false},

		// is_byte
		{"is_byte/byte", `is_byte(byte(0))`, true},
		{"is_byte/int", `is_byte(0)`, false},

		// is_rune
		{"is_rune/rune", `is_rune('a')`, true},
		{"is_rune/int", `is_rune(97)`, false},

		// is_bytes
		{"is_bytes/bytes", `is_bytes(bytes("a"))`, true},
		{"is_bytes/string", `is_bytes("a")`, false},

		// is_array
		{"is_array/array", `is_array([])`, true},
		{"is_array/dict", `is_array({})`, false},

		// is_record
		{"is_record/record", `is_record({})`, true},
		{"is_record/dict", `is_record(dict({}))`, false},

		// is_dict
		{"is_dict/dict", `is_dict(dict({}))`, true},
		{"is_dict/record", `is_dict({})`, false},

		// is_range
		{"is_range/range", `is_range(range(0, 5, 1))`, true},
		{"is_range/array", `is_range([])`, false},

		// is_immutable
		{"is_immutable/immutable", `is_immutable(freeze_shallow([1, 2]))`, true},
		{"is_immutable/mutable", `is_immutable([1, 2])`, false},
		{"is_immutable/string", `is_immutable("x")`, true},
		{"is_immutable/int", `is_immutable(1)`, true},

		// is_time
		{"is_time/time", `is_time(time())`, true},
		{"is_time/int", `is_time(1)`, false},

		// is_error
		{"is_error/error", `is_error(error("oops"))`, true},
		{"is_error/string", `is_error("x")`, false},

		// is_undefined
		{"is_undefined/undef", `is_undefined(undefined)`, true},
		{"is_undefined/zero", `is_undefined(0)`, false},

		// is_function
		{"is_function/lambda", `is_function(func(){})`, true},
		{"is_function/builtin", `is_function(len)`, true},
		{"is_function/int", `is_function(1)`, false},

		// is_callable
		{"is_callable/lambda", `is_callable(func(){})`, true},
		{"is_callable/builtin", `is_callable(len)`, true},
		{"is_callable/int", `is_callable(1)`, false},

		// is_iterable
		{"is_iterable/array", `is_iterable([])`, true},
		{"is_iterable/string", `is_iterable("a")`, true},
		{"is_iterable/range", `is_iterable(range(0, 1, 1))`, true},
		{"is_iterable/int", `is_iterable(1)`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			expectRun(t, "out = "+c.expr, nil, c.want)
		})
	}
}

func TestBuiltinIsPredicates_WrongArity(t *testing.T) {
	for _, name := range []string{
		"is_string", "is_runes", "is_int", "is_float", "is_decimal",
		"is_bool", "is_byte", "is_rune", "is_bytes", "is_array",
		"is_record", "is_dict", "is_range", "is_immutable", "is_time",
		"is_error", "is_undefined", "is_function", "is_callable", "is_iterable",
	} {
		t.Run(name, func(t *testing.T) {
			expectError(t, name+"()", nil, fmt.Sprintf("wrong_num_arguments: (%s) expected (x), got 0 arguments", name))
		})
	}
}

func TestBuiltinTypeName(t *testing.T) {
	expectRun(t, `out = type_name(1)`, nil, "int")
	expectRun(t, `out = type_name(1.0)`, nil, "float")
	expectRun(t, `out = type_name("x")`, nil, "string")
	expectRun(t, `out = type_name([])`, nil, "array")
	expectRun(t, `out = type_name({})`, nil, "record")
	expectRun(t, `out = type_name(dict({}))`, nil, "dict")
	expectRun(t, `out = type_name(undefined)`, nil, "undefined")
	expectRun(t, `out = type_name(error("x"))`, nil, "error")
	expectRun(t, `out = type_name(func(){})`, nil, "function")
	expectRun(t, `out = type_name(len)`, nil, "function")
	expectError(t, `type_name()`, nil, "wrong_num_arguments: (type_name) expected (x), got 0 arguments")
}

func TestSpread_EmptyArray_OnVariadic(t *testing.T) {
	expectRun(t, `f := func(...a) { return a }; out = f([]...)`, nil, ARR{})
	expectRun(t, `f := func(a, ...b) { return [a, b] }; out = f(1, []...)`, nil, ARR{1, ARR{}})
}

func TestSpread_EmptyArray_OnFixedArity(t *testing.T) {
	expectRun(t, `f := func() { return 42 }; out = f([]...)`, nil, 42)
	expectError(t, `f := func(a) { return a }; f([]...)`, nil, "wrong_num_arguments")
}

func TestSpread_NonArray(t *testing.T) {
	expectError(t, `f := func(a) { return a }; r := {a:1}; f(r...)`, nil, "invalid_argument_type: (...) argument spread expects type array, got record")
	expectError(t, `f := func(a) { return a }; s := "abc"; f(s...)`, nil, "invalid_argument_type: (...) argument spread expects type array, got string")
	expectError(t, `f := func(a) { return a }; n := 1; f(n...)`, nil, "invalid_argument_type: (...) argument spread expects type array, got int")
}

func TestSpread_MethodCall_EmptyArray_WrongArgsRaised(t *testing.T) {
	// for_each requires exactly 1 fn argument. An empty spread degrades to zero args.
	expectError(t, `[1,2].for_each([]...)`, nil, "wrong_num_arguments: (for_each)")
}

func TestSpread_MethodCall_NonArray(t *testing.T) {
	expectError(t, `[1,2].for_each({a:1}...)`, nil, "invalid_argument_type: (...) argument spread expects type array, got record")
}

// A spread is never expanded on the operand stack, so a large array neither panics nor overflows the stack: it
// reaches the callee, which accepts it or raises its own recoverable argument error. (DefaultStackSize == 2048.)
func TestSpread_LargeArray_OpCall(t *testing.T) {
	src := `
		f := func(...args) { return len(args) }
		big := []
		for i := 0; i < 5000; i = i + 1 { big = big.push(i) }
		out = f(big...)
	`
	expectRun(t, src, nil, 5000)
}

func TestSpread_LargeArray_OpMethodCall(t *testing.T) {
	// `d.keys` takes no argument: the callee refuses the 5000 spread elements, recoverably
	src := `
		big := []
		for i := 0; i < 5000; i = i + 1 { big = big.push(i) }
		d := dict({})
		out = len(d.keys(big...))
	`
	expectError(t, src, nil, "wrong_num_arguments")
}

func TestSplice_HugeDeleteCountClamps(t *testing.T) {
	// Regression: a large positive count must be clamped, not overflow start + count.
	expectRun(t, `
		a := [1, 2, 3, 4, 5]
		d := a.splice_in_place(2, 9223372036854775807)
		out = [a, d]
	`, nil, ARR{ARR{1, 2}, ARR{1, 2}})
}

func TestSplice_HugeDeleteCountWithInsertClamps(t *testing.T) {
	expectRun(t, `
		a := [1, 2, 3, 4, 5]
		d := a.splice_in_place(1, 9223372036854775807, "x", "y")
		out = [a, d]
	`, nil, ARR{ARR{1, "x", "y"}, ARR{1, "x", "y"}})
}

func TestSplice_NegativeStart(t *testing.T) {
	// negative indices count from the end, like every positional slot
	expectRun(t, `out = [1,2,3].splice(-1)`, nil, ARR{1, 2})
	expectError(t, `[1,2,3].splice(-4)`, nil, "index_out_of_bounds: (splice, start index)")
}

func TestSplice_StartBeyondLen(t *testing.T) {
	expectError(t, `[1,2,3].splice(4)`, nil, "index_out_of_bounds: (splice, start index)")
}

func TestSplice_NegativeCount_Recoverable(t *testing.T) {
	// Bug fix: negative-count error is now Recoverable so deferred recover() can catch it.
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			[1,2,3].splice(0, -1)
			return "not_rescued"
		}
		out = f()
	`, nil, "rescued")
}

func TestSplice_OnConstArray_Errors(t *testing.T) {
	// splice() is pure and works regardless of receiver mutability; splice_in_place() is
	// the twin that requires a mutable receiver.
	expectError(t, `freeze_shallow([1,2,3]).splice_in_place(0)`, nil,
		"not_mutable: (splice_in_place) type immutable-array is immutable")
	expectRun(t, `out = freeze_shallow([1,2,3]).splice(0)`, nil, ARR{})
}

func TestRange_StepZero_Recoverable(t *testing.T) {
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			range(0, 5, 0)
			return "not_rescued"
		}
		out = f()
	`, nil, "rescued")
}

func TestRange_NegativeStep_Recoverable(t *testing.T) {
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			range(0, 5, -1)
			return "not_rescued"
		}
		out = f()
	`, nil, "rescued")
}

func TestRange_WrongArity(t *testing.T) {
	// range() is valid — the type's zero form (the empty range)
	expectRun(t, `out = range() == range(0, 0)`, nil, true)
	expectError(t, `range(1)`, nil, "invalid_argument_type: (range) argument x expects type range, dict or record, got int")
	// a range answers itself: a constructor on its own type copies, and an immutable range is its own copy
	expectRun(t, `r := range(1, 10, 3); out = [range(r) == r, range(r).components() == r.components(), range(5..1)]`, nil,
		ARR{true, true, core.NewIntRangeValue(5, 1, 1)})
	expectRun(t, `out = range(range()) == range()`, nil, true)
	expectError(t, `range([1, 2])`, nil, "invalid_argument_type: (range) argument x expects type range, dict or record, got array")
	expectError(t, `range(1,2,3,4)`, nil, "wrong_num_arguments: (range) expected () | (x) | (start, stop[, step]), got 4 arguments")
}

func TestRange_NonIntArgs(t *testing.T) {
	expectError(t, `range("a", 1, 1)`, nil, "invalid_argument_type: (range) argument start expects type int")
	expectError(t, `range(0, "b", 1)`, nil, "invalid_argument_type: (range) argument stop expects type int")
	expectError(t, `range(0, 1, "c")`, nil, "invalid_argument_type: (range) argument step expects type int")
}

// A range is an int sequence, so its element count must itself be an int: a range holding more elements than
// int64 can count is refused at construction, and every closed form on a valid range is exact at the int64
// edges — nothing wraps, loops forever, or panics on allocation.
func TestRange_Int64Bounds(t *testing.T) {
	const big = `big := 9223372036854775807; `
	type tc struct {
		name, src string
		want      any    // expected `out`, when err is empty
		err       string // expected error substring
	}
	cases := []tc{
		// construction: a count past int64 raises, in every spelling
		{name: "ctor", src: `range(-big, big)`, err: "invalid_value: (range) range(-9223372036854775807, 9223372036854775807) holds more elements than an int can count"},
		{name: "ctor_syntax", src: `-big..big`, err: "holds more elements than an int can count"},
		{name: "ctor_components", src: `range({start: -big - 1, stop: 0})`, err: "holds more elements than an int can count"},
		{name: "len_max", src: `out = range(-big, big, 2).len()`, want: int64(9223372036854775807)},
		{name: "len_round_up", src: `out = range(0, big, big).len()`, want: int64(1)},
		{name: "array_descending", src: `out = range(big, -big, big).array()`, want: ARR{int64(9223372036854775807), int64(0)}},

		// index access and closed forms at the edges
		{name: "index_last", src: `out = range(-big, big, 2)[-1]`, want: int64(9223372036854775805)},
		{name: "last", src: `out = range(-big, big, 3).last()`, want: int64(9223372036854775805)},

		// iteration stops after the last element instead of wrapping past the stop
		{name: "iter_big_step", src: `out = []; for x in range(0, big, big - 1) { out.push_in_place(x); if out.len() > 3 { break } }`,
			want: ARR{int64(0), int64(9223372036854775806)}},
		{name: "iter_near_max", src: `out = []; for x in range(big - 1, big, 5) { out.push_in_place(x); if out.len() > 3 { break } }`,
			want: ARR{int64(9223372036854775806)}},
		{name: "iter_near_min", src: `out = []; for x in range(-big, -big - 1 + 10, 4) { out.push_in_place(x) }`,
			want: ARR{int64(-9223372036854775807), int64(-9223372036854775803), int64(-9223372036854775799)}},

		// membership: the operator and the member agree, and neither scans the range
		{name: "in", src: `out = [(big - 2) in range(-big, big, 3), (big - 3) in range(-big, big, 3)]`, want: ARR{true, false}},
		{name: "contains", src: `r := range(-big, big, 3); out = [r.contains(big - 2), r.contains(big - 3)]`, want: ARR{true, false}},

		// derived ranges keep their stop inside int64
		{name: "slice", src: `out = range(0, big, big - 1).slice(1).array()`, want: ARR{int64(9223372036854775806)}},
		{name: "chunk", src: `out = range(0, big, big - 1).chunk(1).map(func(c) { return c.array() })`,
			want: ARR{ARR{int64(0)}, ARR{int64(9223372036854775806)}}},
		{name: "chunk_huge_size", src: `out = range(0, 10).chunk(big).len()`, want: int64(1)},
		{name: "reverse", src: `out = range(-big, -big + 3).reverse().array()`,
			want: ARR{int64(-9223372036854775805), int64(-9223372036854775806), int64(-9223372036854775807)}},
		// a result whose exclusive stop would sit past int64 cannot be encoded: it raises
		{name: "reverse_min", src: `range(-big - 1, -big + 5).reverse()`, err: "invalid_value: (reverse)"},
		{name: "reverse_max", src: `range(big, big - 3).reverse()`, err: "invalid_value: (reverse)"},
		{name: "sort_max", src: `range(big, big - 3).sort()`, err: "invalid_value: (sort)"},

		// aggregation is checked int arithmetic, like the array members
		{name: "sum_edge", src: `out = range(big - 1, big).sum()`, want: int64(9223372036854775806)},
		{name: "sum_wide", src: `out = range(-big, big, big).sum()`, want: int64(-9223372036854775807)},
		{name: "sum_overflow", src: `range(0, big).sum()`, err: "invalid_value: int overflow"},
		{name: "avg_overflow", src: `range(0, big).avg()`, err: "invalid_value: int overflow"},

		// materialising members hold to MaxSequenceLen and raise instead of panicking in makeslice
		{name: "limit_array", src: `range(0, 1 << 62).array()`, err: "invalid_value: (array) result would be 4611686018427387904 elements, past the 4294967296 limit"},
		{name: "limit_join", src: `range(0, 1 << 62).join(",")`, err: "invalid_value: (join) result would be"},
		{name: "limit_chunk", src: `range(0, 1 << 62).chunk(1)`, err: "invalid_value: (chunk) result would be"},
		{name: "limit_for_each", src: `range(0, 1 << 62).for_each(func(x) {})`, err: "invalid_value: (for_each) result would be"},
		{name: "limit_bytes", src: `range(0, 1 << 62).bytes()`, err: "invalid_value: (bytes) result would be"},
		{name: "limit_array_ctor", src: `array(range(0, 1 << 62))`, err: "invalid_value: (array) result would be"},
		{name: "limit_string_ctor", src: `string(range(0, 1 << 62))`, err: "invalid_value: (string) result would be"},
		{name: "limit_runes_ctor", src: `runes(range(0, 1 << 62))`, err: "invalid_value: (runes) result would be"},
		{name: "limit_bytes_ctor", src: `bytes(range(0, 1 << 62))`, err: "invalid_value: (bytes) result would be"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.err != "" {
				expectError(t, big+c.src, nil, c.err)
			} else {
				expectRun(t, big+c.src, nil, c.want)
			}
		})
	}
}

func TestRange_DecodeBinaryValidates(t *testing.T) {
	// a range is built unchecked on the Go side; its binary form is untrusted input and is validated on decode
	for _, r := range []core.Value{
		core.NewIntRangeValue(-math.MaxInt64, math.MaxInt64, 1), // count past int64
		core.NewIntRangeValue(0, 10, 0),                         // step must be positive
	} {
		bs, err := r.EncodeBinary()
		require.NoError(t, err)
		var x core.Value
		require.Error(t, x.DecodeBinary(bs))
	}
}

func TestConstructorFallback_Defaults(t *testing.T) {
	// there is no free default form — the fallible-conversion idiom is the MEMBER's, where the
	// receiver opts into recovery
	expectError(t, `out = int("nope", 42)`, nil, "wrong_num_arguments: (int) expected ([x]), got 2 arguments")
	expectError(t, `out = float("nope", 1.5)`, nil, "wrong_num_arguments: (float) expected ([x]), got 2 arguments")
	expectRun(t, `out = "nope".int(42)`, nil, 42)
	expectRun(t, `out = "nope".float(1.5)`, nil, 1.5)
}

func TestConstructorFallback_NoFallback_Raises(t *testing.T) {
	// a failed conversion raises — the silent undefined is gone
	expectError(t, `int("nope")`, nil, "conversion: cannot convert string to int")
	expectError(t, `float("nope")`, nil, "conversion: cannot convert string to float")
}

func TestConstructorWrongArity(t *testing.T) {
	// scalar constructors are T() | T(x); the four buildable sequences add T(x, count)
	expectError(t, `int(1, 2)`, nil, "wrong_num_arguments: (int) expected ([x]), got 2 arguments")
	expectError(t, `float(1, 2)`, nil, "wrong_num_arguments: (float) expected ([x]), got 2 arguments")
	expectError(t, `bool(1, 2)`, nil, "wrong_num_arguments: (bool) expected ([x]), got 2 arguments")
	expectError(t, `byte(1, 2)`, nil, "wrong_num_arguments: (byte) expected ([x]), got 2 arguments")
	expectError(t, `rune(1, 2)`, nil, "wrong_num_arguments: (rune) expected ([x]), got 2 arguments")
	expectError(t, `decimal(1, 2)`, nil, "wrong_num_arguments: (decimal) expected ([x]), got 2 arguments")
	expectError(t, `time(1, 2)`, nil, "invalid_argument_type: (time) argument first (text) expects type string or runes, got int")
	expectError(t, `time("a", "b", "c")`, nil, "wrong_num_arguments: (time) expected ([x]) | (text, layout), got 3 arguments")
	expectError(t, `dict(1, 2)`, nil, "wrong_num_arguments: (dict) expected ([x]), got 2 arguments")
	expectError(t, `string(1, 2, 3)`, nil, "wrong_num_arguments: (string) expected ([x[, count]]), got 3 arguments")
	expectError(t, `runes(1, 2, 3)`, nil, "wrong_num_arguments: (runes) expected ([x[, count]]), got 3 arguments")
	expectError(t, `bytes(1, 2, 3)`, nil, "wrong_num_arguments: (bytes) expected ([x[, count]]), got 3 arguments")
	expectError(t, `array(1, 2, 3)`, nil, "wrong_num_arguments")
}

// TestConstructorSameTypeConstructs pins that a constructor CONSTRUCTS: T(x) on an x that is already a T
// answers a new, independent, MUTABLE value rather than the argument itself. The copy is shallow — exactly
// x.copy_shallow(), with x.copy() the deep spelling — so the elements are the values handed in and a frozen
// element stays frozen. Immutable types (string, the scalars) have no observable form of this.
func TestConstructorSameTypeConstructs(t *testing.T) {
	// the argument is never written through
	expectRun(t, `a := [1, 2]; b := array(a); b[0] = 9; out = a`, nil, ARR{1, 2})
	expectRun(t, `a := [1, 2]; b := array(a); b[0] = 9; out = b`, nil, ARR{9, 2})
	expectRun(t, `d := dict({a: 1}); c := dict(d); c["a"] = 9; out = d["a"]`, nil, 1)
	expectRun(t, `r := {a: 1}; c := record(r); c.a = 9; out = r.a`, nil, 1)
	expectRun(t, `m := bytes("ab"); n := bytes(m); n[0] = b'X'; out = m`, nil, []byte("ab"))
	expectRun(t, `u := u"ab".copy(); w := runes(u); w[0] = 'X'; out = u`, nil, []rune("ab"))

	// a frozen argument comes back mutable — including a literal's shared constant body
	expectRun(t, `out = type_name(array(freeze([1, 2])))`, nil, "array")
	expectRun(t, `out = type_name(dict(freeze(dict({a: 1}))))`, nil, "dict")
	expectRun(t, `out = type_name(record(freeze({a: 1})))`, nil, "record")
	expectRun(t, `out = type_name(bytes(b"ab"))`, nil, "bytes")
	expectRun(t, `out = type_name(runes(u"ab"))`, nil, "runes")
	expectRun(t, `x := bytes(b"ab"); x[0] = b'X'; out = x`, nil, []byte("Xb"))
	expectRun(t, `x := runes(u"ab"); x[0] = 'X'; out = x`, nil, []rune("Xb"))
	// ... while the literal itself stays the immutable constant it was
	expectRun(t, `out = type_name(b"ab")`, nil, "immutable-bytes")
	expectError(t, `l := b"ab"; l[0] = b'X'`, nil, "immutable-bytes does not support assignment")

	// SHALLOW, exactly copy_shallow: an element is the value handed in, frozen or not
	expectRun(t, `n := [[1], [2]]; c := array(n); c[0][0] = 9; out = n[0][0]`, nil, 9)
	expectRun(t, `out = type_name(array(freeze([[1], [2]]))[0])`, nil, "immutable-array")
	expectRun(t, `out = type_name(freeze([[1], [2]]).copy()[0])`, nil, "array") // copy() is the deep spelling

	// independence holds in BOTH directions — writing the ARGUMENT afterwards leaves the result alone
	expectRun(t, `a := [1, 2]; b := array(a); a[0] = 7; out = b`, nil, ARR{1, 2})
	expectRun(t, `m := bytes("ab"); n := bytes(m); m[0] = b'Z'; out = n`, nil, []byte("ab"))

	// the COUNT form keeps sharing, and must: T(x, n) holds x whole as one element, so the element IS x
	expectRun(t, `a := [1, 2]; c := array(a, 2); c[0][0] = 9; out = a`, nil, ARR{9, 2})

	// the VIEW constructors are the deliberate exception — sharing storage is their whole job
	expectRun(t, `r := {x: 1}; v := dict_view(r); v["x"] = 9; out = r.x`, nil, 9)
	expectRun(t, `d := dict({y: 1}); v := record_view(d); v.y = 9; out = d["y"]`, nil, 9)
	expectRun(t, `d := dict({y: 1}); out = is_view(record_view(d))`, nil, true)

	// the member's DEFAULT slot is the other deliberate exception: a default is answered as-is, never
	// copied — nothing was converted, so nothing was built (it is a value you supplied, not a conversion)
	expectRun(t, `def := [1, 2]; got := undefined.array(def); got[0] = 9; out = def`, nil, ARR{9, 2})
	expectRun(t, `def := bytes("ab"); got := undefined.bytes(def); got[0] = b'X'; out = def`, nil, []byte("Xb"))
	expectRun(t, `def := [1, 2]; got := undefined.array(def.copy()); got[0] = 9; out = def`, nil, ARR{1, 2})

	// immutable types: nothing to observe, the value comes back as it was
	expectRun(t, `out = string("ab")`, nil, "ab")
	expectRun(t, `out = int(5)`, nil, 5)
}

func TestBuiltinDict_FromInvalidType(t *testing.T) {
	expectError(t, `dict(123)`, nil, "conversion: cannot convert int to dict: no conversion exists")
}

func TestError_FatalFlag(t *testing.T) {
	// error(payload, true) creates a fatal error which bypasses recover.
	expectError(t, `
		f := func() {
			defer func() { recover() }()
			raise(error("boom", true))
		}
		f()
	`, nil, "boom")
}

func TestError_RecoverableFlag(t *testing.T) {
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			raise(error("boom", false))
		}
		out = f()
	`, nil, "rescued")
}

func TestError_WrongFlagType(t *testing.T) {
	// A builtin function value has no AsBool conversion -> triggers the type check.
	expectError(t, `error("x", len)`, nil,
		"invalid_argument_type: (error) argument second expects type bool")
}

// An error's payload can be any value. Every text rendering of the error carries it: a string payload as itself,
// anything else in its string form — never silently as the empty string.
func TestError_NonStringPayload(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"string", `out = error([1, 2]).string()`, `[1, 2]`},
		{"fstring", `e := error([1, 2]); out = f"{e}"`, `[1, 2]`},
		{"fstring_spec", `e := error({a: 1}); out = f"<{e:>10}>"`, `<  {"a": 1}>`},
		{"format", `out = format("{0}", [error([1, 2])])`, `[1, 2]`},
		{"json", `out = import("json").encode(error([1, 2])).string()`, `{"error":"[1, 2]"}`},
		{"json_string_payload", `out = import("json").encode(error("boom")).string()`, `{"error":"boom"}`},
		// the payload is JSON-escaped exactly like a string, so the output is valid JSON that round-trips
		{"json_escaping", `out = import("json").encode(error("a\x01b\x7f\"q\\")).string()`, "{\"error\":\"a\\u0001b\x7f\\\"q\\\\\"}"},
		{"json_round_trip", `json := import("json"); out = json.decode(json.encode(error("a\x01\tb\"q"))).error`, "a\x01\tb\"q"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			expectRun(t, c.src, nil, c.want)
		})
	}
	// and, like a string, a payload holding octets that are not symbols has no JSON form: it raises
	t.Run("json_octets", func(t *testing.T) {
		expectError(t, `import("json").encode(error("a\xffb"))`, nil,
			"json_encoding: (error) conversion: cannot convert string to json: the text holds octets that are not symbols")
	})
}

func TestError_WrongArity(t *testing.T) {
	expectError(t, `error()`, nil, "wrong_num_arguments: (error) expected (payload[, fatal]), got 0 arguments")
	expectError(t, `error("a", true, "extra")`, nil, "wrong_num_arguments: (error) expected (payload[, fatal]), got 3 arguments")
}

func TestRaise_PayloadGetsWrapped(t *testing.T) {
	// raise of non-error wraps it.
	expectRun(t, `
		f := func() r {
			defer func() {
				e := recover()
				if is_error(e) { r = "wrapped" }
			}()
			raise("plain")
		}
		out = f()
	`, nil, "wrapped")
}

func TestRaise_FatalFlag_BypassesRecover(t *testing.T) {
	expectError(t, `
		f := func() {
			defer func() { recover() }()
			raise("boom", true)
		}
		f()
	`, nil, "boom")
}

func TestRaise_DemoteFatalFlagToRecoverable(t *testing.T) {
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			raise(error("boom", true), false) // demote
		}
		out = f()
	`, nil, "rescued")
}

func TestRaise_WrongArity(t *testing.T) {
	expectError(t, `raise()`, nil, "wrong_num_arguments: (raise) expected (err[, fatal]), got 0 arguments")
	expectError(t, `raise("x", true, "extra")`, nil, "wrong_num_arguments: (raise) expected (err[, fatal]), got 3 arguments")
}

func TestRaise_WrongFlagType(t *testing.T) {
	expectError(t, `raise("x", len)`, nil, "invalid_argument_type: (raise) argument second expects type bool")
}

func TestRecover_WrongArity(t *testing.T) {
	expectError(t, `func() { defer func() { recover(1) }(); raise("x") }()`, nil, "wrong_num_arguments: (recover) expected (), got 1 argument")
}

func TestDefer_DeepRecursionWithDefers(t *testing.T) {
	// Each call registers a defer; verifies that the deferred-call slice is correctly
	// reset on each frame across many levels and that recover-eligible frames don't
	// leak in-flight errors between calls.
	expectRun(t, `
		log := []
		f := func() {}
		walker := 0
		walker = func(n) {
			defer f()
			if n > 0 {
				walker(n-1)
			}
			log = log.push(n)
		}
		walker(20)
		out = len(log)
	`, nil, 21)
}

func TestDefer_LaterDeferRunsAfterEarlierRaisedAndRecovered(t *testing.T) {
	// First defer (LIFO last) raises. Earlier defer recovers it; the function returns normally.
	expectRun(t, `
		log := []
		f := func() r {
			defer func() {
				log = log.push("defer1")
				e := recover()
				if e != undefined { log = log.push("rescued") }
			}()
			defer func() {
				log = log.push("defer2")
				raise("from-defer2")
			}()
			r = "ok"
		}
		_ = f()
		out = log
	`, nil, ARR{"defer2", "defer1", "rescued"})
}

func TestDefer_NestedFunctionCallRecoverFails(t *testing.T) {
	// recover() called from a helper INSIDE a defer must return undefined (Go parity).
	expectRun(t, `
		out = "untouched"
		f := func() {
			defer func() {
				helper := func() { return recover() }
				e := helper()
				if e == undefined { out = "no_recover_through_helper" }
			}()
			raise("err")
		}
		// f re-raises since helper.recover() returned undefined.
		// Wrap to swallow.
		g := func() {
			defer func() { recover() }()
			f()
		}
		g()
	`, nil, "no_recover_through_helper")
}

func TestDefer_VariadicDeferredFunction(t *testing.T) {
	expectRun(t, `
		log := []
		f := func(...args) { log = log.push(args) }
		g := func() {
			defer f(1, 2, 3)
		}
		g()
		out = log[0]
	`, nil, ARR{1, 2, 3})
}

func TestTailCall_DeepRecursionDoesNotOverflow(t *testing.T) {
	// 100k iterations: only TCO keeps this within DefaultMaxFrames.
	expectRun(t, `
		f := func(n) {
			if n == 0 { return "done" }
			return f(n-1)
		}
		out = f(100000)
	`, nil, "done")
}

func TestTailCall_DisabledWhenDefersPresent(t *testing.T) {
	// With a defer registered, TCO must be skipped — otherwise the defer slice
	// would leak across the recursive call, doubling-firing or losing entries.
	expectRun(t, `
		log := []
		f := 0
		f = func(n) {
			defer func() { log = log.push(n) }()
			if n == 0 { return }
			f(n-1)
		}
		f(3)
		out = log
	`, nil, ARR{0, 1, 2, 3})
}

func TestClosure_DeferMutatesCapturedVariable(t *testing.T) {
	expectRun(t, `
		x := 1
		f := func() {
			defer func() { x = 99 }()
		}
		f()
		out = x
	`, nil, 99)
}

func TestClosure_NamedResultViaClosure(t *testing.T) {
	// Defer mutates named result through closure capture.
	expectRun(t, `
		f := func() r {
			r = 10
			defer func() { r = r * 2 }()
			return
		}
		out = f()
	`, nil, 20)
}

func TestHostCallback_CallScriptFunction(t *testing.T) {
	// A host-registered builtin that invokes a script function via VM.Call.
	caller := core.NewBuiltinClosureValue("invoke", core.SignatureOf(2, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			if len(args) != 2 {
				return core.Undefined, fmt.Errorf("invoke expects (fn, arg)")
			}
			fnVal := args[0]
			if fnVal.Type != value.CompiledFunction {
				return core.Undefined, fmt.Errorf("invoke: arg 1 not a function")
			}
			return v.Call(fnVal, []core.Value{args[1]})
		})

	expectRun(t, `f := func(x) { return x * 3 }; out = invoke(f, 7)`, Opts().Symbol("invoke", caller).Skip2ndPass(), 21)
}

func TestHostCallback_PropagatesRaisedError(t *testing.T) {
	// Errors raised by the script callback must bubble back through VM.Call to the host.
	caller := core.NewBuiltinClosureValue("invoke", core.SignatureOf(1, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			fnVal := args[0]
			return v.Call(fnVal, nil)
		})

	expectError(t, `f := func() { raise("script-side") }; invoke(f)`, Opts().Symbol("invoke", caller).Skip2ndPass(), "script-side")
}

func TestHostCallback_RecoveredByOuterScript(t *testing.T) {
	// If the host-invoked script function defers a recover, the error must be
	// caught at the trampoline boundary and returned cleanly to the host.
	caller := core.NewBuiltinClosureValue("invoke", core.SignatureOf(1, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			fnVal := args[0]
			return v.Call(fnVal, nil)
		})

	expectRun(t, `
		f := func() r {
			defer func() {
				e := recover()
				if e != undefined { r = "rescued" }
			}()
			raise("oops")
		}
		out = invoke(f)
	`, Opts().Symbol("invoke", caller).Skip2ndPass(), "rescued")
}

func TestHostCallback_ErrorIgnoredByHost(t *testing.T) {
	// A host builtin may drop the error of a script function it called. The raise left the callee's frame unpopped
	// (the trace reads it); a later script call reusing that frame must return to its caller, not out of the run.
	swallow := core.NewBuiltinClosureValue("swallow", core.SignatureOf(1, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			_, _ = v.Call(args[0], nil)
			return core.Undefined, nil
		})

	expectRun(t, `
		c := func() { return 7 }
		b := func() { return c() }
		a := func() { return b() }
		g := func() { return swallow(func() { raise("dropped") }) }
		g()
		out = [a(), "after"]
	`, Opts().Symbol("swallow", swallow).Skip2ndPass(), core.NewArrayValue([]core.Value{core.IntValue(7), core.NewStringValue("after")}, false))
}

func TestHostCallback_VarargsAndArity(t *testing.T) {
	caller := core.NewBuiltinClosureValue("invoke3", core.SignatureOf(1, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			fnVal := args[0]
			return v.Call(fnVal, []core.Value{core.IntValue(1), core.IntValue(2), core.IntValue(3)})
		})

	// Variadic script function via host VM.Call.
	expectRun(t, `
		f := func(...xs) {
			s := 0
			for _, x in xs { s += x }
			return s
		}
		out = invoke3(f)
	`, Opts().Symbol("invoke3", caller).Skip2ndPass(), 6)

	// Wrong arity from host-side.
	wrong := core.NewBuiltinClosureValue("invoke", core.SignatureOf(1, false),
		func(v core.VM, args []core.Value) (core.Value, error) {
			fnVal := args[0]
			return v.Call(fnVal, nil)
		})

	expectError(t, `f := func(a) { return a }; invoke(f)`, Opts().Symbol("invoke", wrong).Skip2ndPass(), "wrong_num_arguments: (f) expected (a), got 0 arguments")
}

// TestCallbackMember_Boundaries pins how errors, defer and recover() cross the boundary between a callback member
// and the script function it calls back: each callback is its own call, so its defers and recover() see only its
// own body, and an error it does not recover leaves the member as the member's error.
func TestCallbackMember_Boundaries(t *testing.T) {
	const try = "try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }\n"

	// fatalRun runs src and answers the error that left it, which must be fatal.
	fatalRun := func(t *testing.T, src string) *kavun.RuntimeError {
		t.Helper()
		c := compile(t, src, nil)
		err := c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize))
		require.Error(t, err)
		var re *kavun.RuntimeError
		require.True(t, errors.As(err, &re), "expected a *kavun.RuntimeError, got %T: %v", err, err)
		require.True(t, re.Fatal, "expected a fatal error, got %v", err)
		return re
	}

	t.Run("callback recovers its own raise", func(t *testing.T) {
		expectRun(t, try+`out = [1,2,3].map(func(e) result { defer func(){ r := recover(); if r != undefined { result = -1 } }(); if e == 2 { raise("x") }; return e })`,
			nil, core.NewArrayValue([]core.Value{core.IntValue(1), core.IntValue(-1), core.IntValue(3)}, false))
	})

	t.Run("unrecovered raise leaves the member", func(t *testing.T) {
		expectRun(t, try+`r := try(func() { return [1].map(func(e) { raise("boom") }) }); out = [is_error(r), r.value()]`,
			nil, core.NewArrayValue([]core.Value{core.True, core.NewStringValue("boom")}, false))
	})

	t.Run("nested members: inner raise reaches the outer try", func(t *testing.T) {
		expectRun(t, try+`r := try(func() { return [1].map(func(e) { return [2].map(func(x) { raise("in") }) }) }); out = r.value()`,
			nil, "in")
	})

	t.Run("nested members: outer callback recovers the inner raise", func(t *testing.T) {
		expectRun(t, try+`out = [1].map(func(e) result { defer func(){ r := recover(); if r != undefined { result = "caught" } }(); return [2].map(func(x) { raise("in") }) })`,
			nil, core.NewArrayValue([]core.Value{core.NewStringValue("caught")}, false))
	})

	t.Run("defer inside a callback runs per callback", func(t *testing.T) {
		expectRun(t, try+`n := 0; [1,2].for_each(func(e) { defer func(){ n = n + 1 }() }); out = n`, nil, 2)
	})

	t.Run("unbounded member nesting overflows fatally", func(t *testing.T) {
		re := fatalRun(t, try+`f := func(a) { return [a].map(f) }; out = try(func(){ return f(1) })`)
		require.Equal(t, errs.KindStackOverflow, re.Kind)
		require.True(t, strings.Contains(re.Message, "native callback frames"), "got %q", re.Message)
	})

	t.Run("tail call inside a callback", func(t *testing.T) {
		expectRun(t, try+`g := func(n) { if n == 0 { return 0 }; return g(n - 1) }; out = [100000].map(g)`,
			nil, core.NewArrayValue([]core.Value{core.IntValue(0)}, false))
	})

	t.Run("recover() in a callback run by a defer sees nothing", func(t *testing.T) {
		expectRun(t, try+`seen := 0
r := try(func() result { defer func(){ [1].for_each(func(e){ seen = recover() }) }(); raise("z") })
out = [seen, is_error(r), r.value()]`,
			nil, core.NewArrayValue([]core.Value{core.Undefined, core.True, core.NewStringValue("z")}, false))
	})

	t.Run("variadic callback", func(t *testing.T) {
		expectRun(t, try+`out = [1,2].map(func(...a) { return a })`, nil, core.NewArrayValue([]core.Value{
			core.NewArrayValue([]core.Value{core.IntValue(1)}, false),
			core.NewArrayValue([]core.Value{core.IntValue(2)}, false),
		}, false))
	})

	t.Run("bound member as callback", func(t *testing.T) {
		expectRun(t, try+`out = ["ab","x"].map("ab".has_prefix)`,
			nil, core.NewArrayValue([]core.Value{core.True, core.False}, false))
	})

	t.Run("callback in a defer writes the named result", func(t *testing.T) {
		expectRun(t, try+`out = try(func() result { defer func(){ [1,2].for_each(func(e){ result = e }) }(); return 0 })`, nil, 2)
	})

	t.Run("raise from a callback in a defer", func(t *testing.T) {
		expectRun(t, try+`r := try(func() { defer func(){ [1].for_each(func(e){ raise("from-defer-cb") }) }(); return 1 }); out = [is_error(r), r.value()]`,
			nil, core.NewArrayValue([]core.Value{core.True, core.NewStringValue("from-defer-cb")}, false))
	})

	t.Run("named-result callback", func(t *testing.T) {
		expectRun(t, try+`out = [1,2].map(func(e) r { r = e * 10 })`,
			nil, core.NewArrayValue([]core.Value{core.IntValue(10), core.IntValue(20)}, false))
	})

	t.Run("callback re-raises a different error from its defer", func(t *testing.T) {
		expectRun(t, try+`r := try(func() { return [1].map(func(e) result { defer func(){ x := recover(); if x != undefined { raise("second") } }(); raise("first") }) }); out = r.value()`,
			nil, "second")
	})

	t.Run("fatal raise in a callback bypasses recover", func(t *testing.T) {
		re := fatalRun(t, try+`reached := false
r := try(func() { return [1].map(func(e) { raise("fatal!", true) }) })
reached = true`)
		require.Equal(t, core.NewStringValue("fatal!"), re.Payload)
	})
}

func TestStackOverflow_MutualRecursion(t *testing.T) {
	expectError(t, `
		f := 0
		g := 0
		f = func(n) { return g(n+1) }
		g = func(n) { return f(n+1) }
		f(0)
	`, nil, "stack_overflow")
}

func TestStackOverflow_HostCallback_RespectsFrameLimit(t *testing.T) {
	// Build a small VM with very few frames, then invoke a host-callback that
	// wants to call back into the VM. Eventually exhaust frames.
	machine := vm.NewVM(8, 1024) // tiny frame stack

	var caller core.Value
	callerFn := func(v core.VM, args []core.Value) (core.Value, error) {
		if len(args) != 1 {
			return core.Undefined, fmt.Errorf("invoke needs 1 arg")
		}
		return v.Call(args[0], []core.Value{args[0]})
	}
	caller = core.NewBuiltinClosureValue("invoke", core.SignatureOf(1, false), callerFn)

	s := kavun.NewScript([]byte(`f := func(self) { return invoke(self) }; out = invoke(f)`), "out", "invoke")
	c, err := s.Compile()
	require.NoError(t, err)
	c.Set("out", core.Undefined)
	c.Set("invoke", caller)
	err = c.Run(machine)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "stack_overflow"), "expected stack_overflow, got %v", err)
}

func TestIterator_OnNonIterable(t *testing.T) {
	expectError(t, `for x in 1 { _ = x }`, nil, "not_iterable")
	expectError(t, `for k, v in true { _ = k; _ = v }`, nil, "not_iterable")
}

func TestFormatDyn_BadSpec_Recoverable(t *testing.T) {
	// f"{x:{spec}}" with an invalid dynamic spec must produce a recoverable error.
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			x := 42; spec := "@"
			_ = f"{x:{spec}}"
		}
		out = f()
	`, nil, "rescued")
}

func TestFormatDyn_NonStringSpec(t *testing.T) {
	// The dynamic-spec inner expression is always coerced to a string by the compiler
	// (via FormatStaticSpec with empty spec), so this guard is mostly defensive — verify that
	// even purely non-string-looking values produce a valid (or recoverable) result
	// rather than panicking. Numeric specs parse as width.
	expectRun(t, `x := 1; spec := 5; out = f"{x:{spec}}"`, nil, "    1")
}

func TestBuiltinFormat_TemplateModeMismatch(t *testing.T) {
	expectError(t, `format("{a}", [1])`, nil, "invalid_argument_type: (format) argument args expects type dict or record, got array")
	expectError(t, `format("{0}", {a:1})`, nil, "invalid_argument_type: (format) argument args expects type array, got record")
}

func TestBuiltinFormat_MissingKey(t *testing.T) {
	expectError(t, `format("{missing}", {a:1})`, nil, "missing key")
}

func TestBuiltinFormat_IndexOutOfRange(t *testing.T) {
	expectError(t, `format("{5}", [1])`, nil, "out of range")
}

func TestBuiltinFormat_BytesAsTemplate(t *testing.T) {
	expectRun(t, `out = format(bytes("hi {0}!"), ["world"])`, nil, "hi world!")
}

// Regression: format() errors used to be NewInternalError (fatal). They are now
// recoverable so deferred recover() can catch them.
func TestBuiltinFormat_ErrorsAreRecoverable(t *testing.T) {
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			_ = format("{missing}", {a:1})
		}
		out = f()
	`, nil, "rescued")
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			_ = format("{0}", [])
		}
		out = f()
	`, nil, "rescued")
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			_ = format("{unterminated", {})
		}
		out = f()
	`, nil, "rescued")
}

func TestArrayChunk_NonPositiveSize_Recoverable(t *testing.T) {
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			_ = [1,2,3].chunk(0)
		}
		out = f()
	`, nil, "rescued")
	expectRun(t, `
		f := func() r {
			defer func() { e := recover(); if e != undefined { r = "rescued" } }()
			_ = [1,2,3].chunk(-5)
		}
		out = f()
	`, nil, "rescued")
}

func TestBuiltinFormat_RunesAsTemplate(t *testing.T) {
	expectRun(t, `out = format(runes("hi {0}!"), ["world"])`, nil, "hi world!")
}

func TestBuiltinFormat_NonStringTemplate(t *testing.T) {
	expectError(t, `format(123, [])`, nil,
		"invalid_argument_type: (format) argument template expects type string")
}

func TestBuiltinFormat_OneArg_Renders(t *testing.T) {
	expectRun(t, `out = format("x")`, nil, "x")
	expectError(t, `format()`, nil, "wrong_num_arguments: (format) expected (x) | (template, args), got 0 arguments")
}

func TestRecordLiteral_StringKey_OK(t *testing.T) {
	expectRun(t, `out = {"a": 1, "b": 2}`, nil, MAP{"a": 1, "b": 2})
}

func TestArith_DivisionByZero_Int(t *testing.T) {
	expectError(t, `1 / 0`, nil, "division_by_zero")
	expectError(t, `1 % 0`, nil, "division_by_zero")
}

func TestArith_DivisionByZero_Recoverable(t *testing.T) {
	expectRun(t, `
		f := func() r {
			defer func() { if recover() != undefined { r = "rescued" } }()
			_ = 1 / 0
			return "no"
		}
		out = f()
	`, nil, "rescued")
}

func TestArith_IntOverflowRaises(t *testing.T) {
	// int is a CHECKED numeric — overflow raises, catchable; wide modular
	// arithmetic left the language (byte is the only modular type)
	expectError(t, `min := -9223372036854775807 - 1; out = -min`, nil, "int overflow")
	expectError(t, `out = 9223372036854775807 + 1`, nil, "int overflow")
	expectError(t, `out = -9223372036854775807 - 2`, nil, "int overflow")
	expectError(t, `out = 9223372036854775807 * 2`, nil, "int overflow")
	expectError(t, `min := -9223372036854775807 - 1; out = min / -1`, nil, "int overflow")
	expectError(t, `out = 1 << 64`, nil, "int overflow")
	expectError(t, `out = 1 << 63`, nil, "int overflow") // the sign bit is not a value bit
	expectRun(t, `out = 1 << 62`, nil, int64(1)<<62)
	expectRun(t, `out = 9223372036854775806 + 1`, nil, int64(9223372036854775807))
	expectRun(t, `min := -9223372036854775807 - 1; out = min % -1`, nil, 0)
	// the raise is catchable, like every argument/value failure
	expectRun(t, `
		f := func() res {
			defer func() { if recover() != undefined { res = "caught" } }()
			return 9223372036854775807 + 1
		}
		out = f()
	`, nil, "caught")
}

func TestArith_BitwiseComplement_Int(t *testing.T) {
	expectRun(t, `out = ^0`, nil, -1)
	expectRun(t, `out = ^(-1)`, nil, 0)
}

func TestNotCallable(t *testing.T) {
	expectError(t, `1()`, nil, "not_callable: type int is not callable")
	expectError(t, `({})()`, nil, "not_callable")
	expectError(t, `"x"()`, nil, "not_callable")
}

func TestSelectorAssign_GlobalRecord(t *testing.T) {
	expectRun(t, `
		g := {a: {b: 1}}
		g.a.b = 99
		out = g.a.b
	`, nil, 99)
}

func TestSelectorAssign_LocalRecord(t *testing.T) {
	expectRun(t, `
		f := func() {
			x := {a: {b: 1}}
			x.a.b = 99
			return x.a.b
		}
		out = f()
	`, nil, 99)
}

func TestSelectorAssign_FreeVar(t *testing.T) {
	expectRun(t, `
		f := func() {
			x := {a: {b: 1}}
			g := func() { x.a.b = 99 }
			g()
			return x.a.b
		}
		out = f()
	`, nil, 99)
}

func TestSpread_MethodCall_EmptyArray(t *testing.T) {
	// `arr.method(args...)` where args is an empty array — combined with a method
	// that accepts variable arity. dict has a `keys()` method that takes 0 args.
	expectRun(t, `
		d := dict({a:1, b:2})
		out = len(d.keys([]...))
	`, nil, 2)
}

func TestHostErrorBoundary_ErrorsIsWorks(t *testing.T) {
	s := kavun.NewScript([]byte("1 / 0"))
	c, err := s.Compile()
	require.NoError(t, err)

	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	err = c.Run(machine)
	require.Error(t, err)
	require.True(t, errors.Is(err, errs.ErrDivisionByZero), "expected errors.Is(err, ErrDivisionByZero), got: %v", err)
}

func TestVM_Abort_StopsExecution(t *testing.T) {
	s := kavun.NewScript([]byte("for true { _ = 1 }"))
	c, err := s.Compile()
	require.NoError(t, err)

	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	// VM stopped cleanly via Abort: no error propagated.
	require.NoError(t, runAborted(t, c, machine, 20*time.Millisecond))
}

// An abort stops the script wherever it lands — before a callback, inside a callback's or a deferred body's loop,
// inside a root defer: Run answers no error and nothing after the abort point reaches the script.
func TestVM_Abort_InsideCallbacks(t *testing.T) {
	// stop() aborts the VM it runs on, as Abort from another goroutine would at that instant
	stop := core.NewBuiltinClosureValue("stop", core.SignatureOf(0, false), func(v core.VM, _ []core.Value) (core.Value, error) {
		v.Abort()
		return core.Undefined, nil
	})

	run := func(t *testing.T, src string) (out, after core.Value) {
		t.Helper()
		c, err := kavun.NewScript([]byte(src), "stop", "out", "after").Compile()
		require.NoError(t, err)
		require.NoError(t, c.Set("stop", stop))
		require.NoError(t, c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))
		out, err = c.Get("out")
		require.NoError(t, err)
		after, err = c.Get("after")
		require.NoError(t, err)
		return out, after
	}

	t.Run("before a callback member", func(t *testing.T) {
		out, after := run(t, `stop(); out = [1, 2].map(func(e) { return e }); after = true`)
		require.Equal(t, core.Undefined, out)
		require.Equal(t, core.Undefined, after)
	})

	t.Run("inside a callback body", func(t *testing.T) {
		out, after := run(t, `out = [1].map(func(e) { stop(); for i := 0; i < 3; i++ {}; return e }); after = true`)
		require.Equal(t, core.Undefined, out)
		require.Equal(t, core.Undefined, after)
	})

	t.Run("inside the order members' callbacks", func(t *testing.T) {
		for _, c := range []string{
			`[2, 1].sort_by(func(e) { stop(); for i := 0; i < 3; i++ {}; return e })`,
			`[2, 1].rsort_by(e => e, func(e) { stop(); for i := 0; i < 3; i++ {}; return e })`,
			`[2, 1].sort_with(func(a, b) { stop(); for i := 0; i < 3; i++ {}; return a < b })`,
			`[2, 1].min_by(func(e) { stop(); for i := 0; i < 3; i++ {}; return e })`,
			`[2, 1].unique_by(func(e) { stop(); for i := 0; i < 3; i++ {}; return e })`,
			`[2, 1].group_by(func(e) { stop(); for i := 0; i < 3; i++ {}; return e })`,
			`[2, 1].count_by(func(e) { stop(); for i := 0; i < 3; i++ {}; return e })`,
		} {
			out, after := run(t, `x := [3]; out = `+c+`; after = true`)
			require.Equal(t, core.Undefined, out, c)
			require.Equal(t, core.Undefined, after, c)
		}
	})

	t.Run("inside a deferred body", func(t *testing.T) {
		out, after := run(t, `f := func() { defer func() { stop(); for i := 0; i < 3; i++ {} }(); return 1 }; out = f(); after = true`)
		require.Equal(t, core.Undefined, out)
		require.Equal(t, core.Undefined, after)
	})

	t.Run("inside a root defer", func(t *testing.T) {
		out, after := run(t, `defer func() { stop(); for i := 0; i < 3; i++ {}; after = true }(); out = 1`)
		require.Equal(t, core.IntValue(1), out)
		require.Equal(t, core.Undefined, after)
	})
}

func TestVM_Clear_ZerosOutSlots(t *testing.T) {
	s := kavun.NewScript([]byte(`out = "ok"`), "out")
	c, err := s.Compile()
	require.NoError(t, err)

	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	require.NoError(t, c.Run(machine))
	// Should not panic, should not leak references.
	machine.Clear()
	require.True(t, machine.IsStackEmpty())
}

func TestVM_ReuseAfterAbort(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	// 1: abort an infinite loop
	s1 := kavun.NewScript([]byte(`for true { _ = 1 }`))
	c1, err := s1.Compile()
	require.NoError(t, err)
	require.NoError(t, runAborted(t, c1, machine, 10*time.Millisecond))

	// 2: reuse same VM for a fresh program — must not be poisoned.
	s2 := kavun.NewScript([]byte(`out = 7`), "out")
	c2, err := s2.Compile()
	require.NoError(t, err)
	require.NoError(t, c2.Run(machine))
	v, err := c2.Get("out")
	require.NoError(t, err)
	require.Equal(t, core.IntValue(7), v)
}

func TestRunContext_CancelMidExecution(t *testing.T) {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	s := kavun.NewScript([]byte(`for true {}`))
	c, err := s.Compile()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	err = c.RunContext(ctx, machine)
	require.Equal(t, context.Canceled, err)
}

// worldScript compiles src with every module granted and names declared, for the cancellation tests below.
func worldScript(t *testing.T, src string, names ...string) *kavun.Compiled {
	t.Helper()
	s := kavun.NewScript([]byte(src), names...)
	s.AllowAllModules()
	c, err := s.Compile()
	require.NoError(t, err)
	return c
}

// worldVM is a fresh VM with every module granted.
func worldVM() *vm.VM {
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	machine.AllowAllModules()
	return machine
}

// runAborted runs c on machine and aborts it from another goroutine after delay — and again every 10ms until Run
// returns, so an Abort that lands before Run's own Reset (which clears it) cannot leave the test hanging. It fails
// unless Run returns within 2s of the first Abort, and answers what Run answered.
func runAborted(t *testing.T, c *kavun.Compiled, machine *vm.VM, delay time.Duration) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- c.Run(machine) }()
	time.Sleep(delay)
	limit := time.After(2 * time.Second)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		machine.Abort()
		select {
		case err := <-done:
			return err
		case <-tick.C:
		case <-limit:
			t.Fatal("Run did not return after Abort")
		}
	}
}

// runContextWithin runs c under a context ending after d and fails unless RunContext returns within limit.
func runContextWithin(t *testing.T, c *kavun.Compiled, machine *vm.VM, d, limit time.Duration) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	start := time.Now()
	err := c.RunContext(ctx, machine)
	require.True(t, time.Since(start) < limit, "RunContext took %v, past its %v deadline", time.Since(start), d)
	return err
}

// A blocking native is cancelled: a RunContext deadline ends clock.sleep at once, the run with it.
func TestRunContext_CancelsSleep(t *testing.T) {
	c := worldScript(t, `import("clock").sleep(1 << 62); after = true`, "after")
	err := runContextWithin(t, c, worldVM(), 50*time.Millisecond, 2*time.Second)
	require.True(t, errors.Is(err, context.DeadlineExceeded), "got %v", err)
	require.Equal(t, core.Undefined, c.MustGet("after"))
}

// Abort from another goroutine during a sleep: Run returns promptly and answers no error; the script observes
// nothing — its deferred recover() does not run, nor does any statement after the sleep. The VM then runs a normal
// script (sleep included) with a live context.
func TestVM_Abort_CancelsSleep(t *testing.T) {
	c := worldScript(t, `
defer func() { deferred = true; if recover() != undefined { caught = true } }()
import("clock").sleep(1 << 62)
after = true`, "deferred", "caught", "after")
	machine := worldVM()
	require.NoError(t, runAborted(t, c, machine, 20*time.Millisecond))
	require.Equal(t, core.Undefined, c.MustGet("deferred"))
	require.Equal(t, core.Undefined, c.MustGet("caught"))
	require.Equal(t, core.Undefined, c.MustGet("after"))
	require.True(t, machine.Context().Err() != nil, "the aborted run's context is not done")

	// reuse: the next run is not poisoned
	c2 := worldScript(t, `c := import("clock"); c.sleep(1); out = 7`, "out")
	require.NoError(t, c2.Run(machine))
	require.Equal(t, core.IntValue(7), c2.MustGet("out"))
	require.NoError(t, machine.Context().Err())
}

// requireExecSleep skips where the exec cancellation tests cannot run: they start /bin/sleep and probe its pid.
func requireExecSleep(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("no /bin/sleep on windows")
	}
	if _, err := os.Stat("/bin/sleep"); err != nil {
		t.Skip("no /bin/sleep")
	}
}

// requireProcessGone asserts that the process with that pid no longer exists (it was killed and reaped).
func requireProcessGone(t *testing.T, pidValue core.Value) {
	t.Helper()
	pid, ok := pidValue.AsInt()
	require.True(t, ok && pid > 0, "pid binding not set: %v", pidValue)
	p, err := os.FindProcess(int(pid))
	if err != nil {
		return
	}
	require.True(t, p.Signal(syscall.Signal(0)) != nil, "process %d is still running", pid)
}

// The blocking exec calls kill their child when the run is aborted, and answer the abort (RunContext:
// ctx.Err()), never the "signal: killed" io error.
func TestRunContext_CancelsExec(t *testing.T) {
	requireExecSleep(t)

	for _, call := range []string{"run()", "output()", "combined_output()"} {
		t.Run(call, func(t *testing.T) {
			c := worldScript(t, `import("exec").exec("/bin/sleep", "100").`+call+`; after = true`, "after")
			err := runContextWithin(t, c, worldVM(), 100*time.Millisecond, 2*time.Second)
			require.True(t, errors.Is(err, context.DeadlineExceeded), "got %v", err)
			require.Equal(t, core.Undefined, c.MustGet("after"))
		})
	}

	t.Run("command.wait kills the child", func(t *testing.T) {
		c := worldScript(t, `c := import("exec").exec("/bin/sleep", "100"); c.start(); pid = c.process().pid(); c.wait(); after = true`, "pid", "after")
		err := runContextWithin(t, c, worldVM(), 200*time.Millisecond, 2*time.Second)
		require.True(t, errors.Is(err, context.DeadlineExceeded), "got %v", err)
		require.Equal(t, core.Undefined, c.MustGet("after"))
		requireProcessGone(t, c.MustGet("pid"))
	})

	t.Run("process.wait kills the process", func(t *testing.T) {
		c := worldScript(t, `p := import("exec").start_process("/bin/sleep", ["sleep", "100"], "", []); pid = p.pid(); p.wait(); after = true`, "pid", "after")
		err := runContextWithin(t, c, worldVM(), 200*time.Millisecond, 2*time.Second)
		require.True(t, errors.Is(err, context.DeadlineExceeded), "got %v", err)
		require.Equal(t, core.Undefined, c.MustGet("after"))
		requireProcessGone(t, c.MustGet("pid"))
	})
}

// Abort (not RunContext, which answers ctx.Err() whatever Run answered) while a blocking exec call waits: Run
// answers no error — the call answered core.ErrAborted, not the "signal: killed" io error, which would surface as a
// RuntimeError — and nothing after the call runs.
func TestVM_Abort_ExecAnswersAbort(t *testing.T) {
	requireExecSleep(t)
	for name, src := range map[string]string{
		"run":             `import("exec").exec("/bin/sleep", "100").run()`,
		"output":          `import("exec").exec("/bin/sleep", "100").output()`,
		"combined_output": `import("exec").exec("/bin/sleep", "100").combined_output()`,
		"command.wait":    `c := import("exec").exec("/bin/sleep", "100"); c.start(); c.wait()`,
		"process.wait":    `import("exec").start_process("/bin/sleep", ["sleep", "100"], "", []).wait()`,
	} {
		t.Run(name, func(t *testing.T) {
			c := worldScript(t, src+`; after = true`, "after")
			require.NoError(t, runAborted(t, c, worldVM(), 100*time.Millisecond))
			require.Equal(t, core.Undefined, c.MustGet("after"))
		})
	}
}

// output/combined_output read their own pipe, so a grandchild holding it does not hold the call: an abort returns at
// once whether the child is still running (it waits for the grandchild) or has exited (the grandchild runs on in the
// background).
func TestRunContext_ExecGrandchildHoldsPipe(t *testing.T) {
	requireExecSleep(t)
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	for _, sh := range []string{"sleep 3; true", "sleep 3 & echo started"} {
		for _, call := range []string{"output()", "combined_output()"} {
			t.Run(sh+" "+call, func(t *testing.T) {
				c := worldScript(t, `import("exec").exec("/bin/sh", "-c", "`+sh+`").`+call+`; after = true`, "after")
				err := runContextWithin(t, c, worldVM(), 200*time.Millisecond, time.Second)
				require.True(t, errors.Is(err, context.DeadlineExceeded), "got %v", err)
				require.Equal(t, core.Undefined, c.MustGet("after"))
			})
		}
	}
}

// core.ErrAborted answered while the run is NOT aborted is a host defect, never a silent stop: Run reports a fatal
// internal error, which no recover() catches.
func TestVM_StrayErrAbortedIsInternal(t *testing.T) {
	stray := core.NewBuiltinClosureValue("stray", core.SignatureOf(0, false), func(core.VM, []core.Value) (core.Value, error) {
		return core.Undefined, core.ErrAborted
	})
	c := worldScript(t, `defer func() { if recover() != undefined { caught = true } }(); stray(); after = true`, "stray", "caught", "after")
	require.NoError(t, c.Set("stray", stray))
	err := c.Run(worldVM())
	var re *kavun.RuntimeError
	require.True(t, errors.As(err, &re), "expected a *kavun.RuntimeError, got %T: %v", err, err)
	require.Equal(t, errs.KindInternal, re.Kind)
	require.True(t, re.Fatal)
	require.True(t, strings.Contains(re.Message, "core.ErrAborted"), "got %q", re.Message)
	require.Equal(t, core.Undefined, c.MustGet("caught"))
	require.Equal(t, core.Undefined, c.MustGet("after"))
}

// Once the run is aborted, run/output/combined_output start nothing: stop() aborts the VM it runs on, and the next
// exec call — no loop or function call in between to notice the flag — finds the context done. The command is left
// unstarted (no process), and nothing after the call runs.
func TestVM_Abort_ExecStartsNothing(t *testing.T) {
	requireExecSleep(t)
	stop := core.NewBuiltinClosureValue("stop", core.SignatureOf(0, false), func(v core.VM, _ []core.Value) (core.Value, error) {
		v.Abort()
		return core.Undefined, nil
	})
	for _, call := range []string{"run()", "output()", "combined_output()"} {
		t.Run(call, func(t *testing.T) {
			c := worldScript(t, `cmd = import("exec").exec("/bin/sleep", "100"); stop(); cmd.`+call+`; after = true`, "stop", "cmd", "after")
			require.NoError(t, c.Set("stop", stop))
			require.NoError(t, c.Run(worldVM()))
			require.Equal(t, core.Undefined, c.MustGet("after"))
			cmd := c.MustGet("cmd")
			require.Equal(t, value.ExecCommand, cmd.Type)
			require.True(t, exec.CommandOf(cmd).Process == nil, "the child was started")
		})
	}
}

// TestArith_RuneOverflowRaises pins rune's overflow policy on the operator side: arithmetic whose
// result leaves the code-point space (or lands in the surrogate range) raises — it never silently
// becomes U+FFFD. Surrogates are rejected by the same rule, not as a special case.
func TestArith_RuneOverflowRaises(t *testing.T) {
	expectRun(t, `out = 'a' + 1`, nil, 'b')
	expectRun(t, `out = 'b' - 1`, nil, 'a')
	expectError(t, `out = '\U0010FFFF' + 1`, nil, "rune overflow")
	expectError(t, `out = '\x00' - 1`, nil, "rune overflow")
	expectError(t, `out = '퟿' + 1`, nil, "rune overflow") // the first surrogate
}

// TestDictKeyRule pins the index operator's key rule: a key is accepted iff its own string
// conversion exists — so map-, record- and callable-shaped keys raise instead of being silently
// keyed by their render.
func TestDictKeyRule(t *testing.T) {
	expectRun(t, `d := dict(); d[1] = "x"; out = d["1"]`, nil, "x") // an int converts
	expectError(t, `d := dict(); d[dict({})] = 1`, nil, "invalid_index_type")
	expectError(t, `d := dict(); d[{a: 1}] = 1`, nil, "invalid_index_type")
	expectError(t, `d := dict(); d[func(){}] = 1`, nil, "invalid_index_type")
	expectError(t, `d := dict({a: 1}); x := d[dict({})]`, nil, "invalid_index_type")
	expectError(t, `d := dict(); d[undefined] = 1`, nil, "invalid_index_type")
}

// TestForInSoloYieldsElement pins the single-variable for-in binding: the container's ELEMENT —
// the value everywhere except maps, whose element is the KEY. The
// two-variable form is unchanged: (key, value) / (index, element).
func TestForInSoloYieldsElement(t *testing.T) {
	expectRun(t, `out = []; for k in dict({a: 1, b: 2}) { out = out.push(k) }; out = out.sort()`, nil, ARR{"a", "b"})
	expectRun(t, `out = 0; for k in dict({a: 1, b: 2}) { out += k.len() }`, nil, 2)
	expectRun(t, `out = []; for k, v in dict({a: 1}) { out = [k, v] }`, nil, ARR{"a", 1}) // two-var unchanged
	expectRun(t, `out = 0; for _, v in dict({a: 1, b: 2}) { out += v }`, nil, 3)          // values: the _, v form
	expectRun(t, `out = 0; for x in [10, 20] { out += x }`, nil, 30)                      // sequences: the element
	expectRun(t, `out = ""; for c in "ab" { out += c }`, nil, "ab")
	expectRun(t, `out = 0; for x in range(1, 4) { out += x }`, nil, 6)
}

// TestMatchTestForms pins the split of the match family by name: a value form (`keep`, `remove`, `count`,
// `contains`, `contains_only`, `index`, `index_last`, + `_in_place`) never reads a function — it raises at the
// argument, before the receiver is looked at (an empty receiver raises too), naming its test form — and a test
// form (`keep_if`, `remove_if`, `count_if`, `contains_if`, `contains_only_if`, `index_if`, `index_last_if`, +
// `_in_place`, and the quantifiers `any`, `all`, `none`) takes exactly one test and refuses anything else the way
// `map(3)` does. The synonyms `contains_if` ≡ `any` and `contains_only_if` ≡ `all` hold on every receiver.
func TestMatchTestForms(t *testing.T) {
	// the quantifiers on every receiver, the empty receiver included: any → false, all → true, none → true
	for _, x := range []string{`[1, 2, 3]`, `range(1, 4)`} {
		expectRun(t, `out = `+x+`.any(v => v == 2)`, nil, true)
		expectRun(t, `out = `+x+`.any(v => v == 9)`, nil, false)
		expectRun(t, `out = `+x+`.all(v => v > 0)`, nil, true)
		expectRun(t, `out = `+x+`.all(v => v > 1)`, nil, false)
		expectRun(t, `out = `+x+`.none(v => v == 9)`, nil, true)
		expectRun(t, `out = `+x+`.none(v => v == 2)`, nil, false)
		expectRun(t, `out = `+x+`.any((i, v) => i == 2 && v == 3)`, nil, true)
	}
	for _, x := range []string{`"abc"`, `u"abc"`, `bytes("abc")`} {
		expectRun(t, `out = `+x+`.any(c => c == 'b')`, nil, true)
		expectRun(t, `out = `+x+`.all(c => c >= 'a')`, nil, true)
		expectRun(t, `out = `+x+`.all(c => c > 'a')`, nil, false)
		expectRun(t, `out = `+x+`.none(c => c == 'z')`, nil, true)
		expectRun(t, `out = `+x+`.none(c => c == 'a')`, nil, false)
		expectRun(t, `out = `+x+`.none((i, c) => i == 1)`, nil, false)
	}
	expectRun(t, `out = dict({a: 1, b: 2}).any(k => k == "b")`, nil, true)
	expectRun(t, `out = dict({a: 1, b: 2}).all((k, v) => v > 0)`, nil, true)
	expectRun(t, `out = dict({a: 1, b: 2}).none((k, v) => v > 1)`, nil, false)
	for _, x := range []string{`[]`, `""`, `u""`, `bytes("")`, `range(0, 0)`, `dict()`} {
		expectRun(t, `out = [`+x+`.any(v => true), `+x+`.all(v => false), `+x+`.none(v => true)]`, nil, ARR{false, true, true})
		expectRun(t, `out = [`+x+`.contains_if(v => true), `+x+`.contains_only_if(v => false)]`, nil, ARR{false, true})
		// the quantifiers take exactly one test
		for _, m := range []string{"any", "all", "none"} {
			expectError(t, `out = `+x+`.`+m+`()`, nil, "wrong_num_arguments: ("+m+") expected (pred), got 0 arguments")
			expectError(t, `out = `+x+`.`+m+`(2)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
			expectError(t, `out = `+x+`.`+m+`(v => true, v => true)`, nil, "wrong_num_arguments: ("+m+") expected (pred), got 2 arguments")
		}
	}

	// the synonyms: contains_if ≡ any, contains_only_if ≡ all
	for _, x := range []string{`[1, 2]`, `"ab"`, `u"ab"`, `bytes("ab")`, `range(1, 3)`, `dict({a: 1, b: 2})`} {
		for _, f := range []string{`v => true`, `v => false`, `(i, v) => i == 0 || i == "a"`} {
			expectRun(t, `out = `+x+`.contains_if(`+f+`) == `+x+`.any(`+f+`)`, nil, true)
			expectRun(t, `out = `+x+`.contains_only_if(`+f+`) == `+x+`.all(`+f+`)`, nil, true)
		}
	}

	// contains_only: every element is one of the arguments; empty → true; no run reading, no function; on an
	// array an array argument is one element
	expectRun(t, `out = [1, 2, 1].contains_only(1, 2)`, nil, true)
	expectRun(t, `out = [1, 2, 3].contains_only(1, 2)`, nil, false)
	expectRun(t, `out = [].contains_only(1)`, nil, true)
	expectRun(t, `out = [1, 2].contains_only([1, 2])`, nil, false)
	expectRun(t, `out = [1, 2].contains_only([1, 2]...)`, nil, true)
	expectRun(t, `out = [[1, 2], [1, 2]].contains_only([1, 2])`, nil, true)
	expectRun(t, `out = [[1, 2], 3].contains_only([1, 2], 3)`, nil, true)
	expectRun(t, `out = "abba".contains_only('a', "b")`, nil, true)
	expectRun(t, `out = "abc".contains_only('a', 'b')`, nil, false)
	expectRun(t, `out = "".contains_only('a')`, nil, true)
	expectRun(t, `out = u"abba".contains_only('a', 98)`, nil, true)
	expectRun(t, `out = bytes("abba").contains_only(b'a', 'b')`, nil, true)
	expectRun(t, `out = bytes("abc").contains_only(b'a', b'b')`, nil, false)
	for _, x := range []string{`"2024"`, `u"2024"`, `bytes("2024")`, `""`} {
		expectError(t, `out = `+x+`.contains_only("0123456789")`, nil, "invalid_argument_type: (contains_only) argument expects type one ")
	}
	expectError(t, `out = "2024".contains_only('0', "12")`, nil, "invalid_argument_type: (contains_only) argument expects type one symbol (this member declares no run reading), got string of 2 symbols")
	expectError(t, `out = u"2024".contains_only("")`, nil, "invalid_argument_type: (contains_only) argument expects type one symbol (this member declares no run reading), got string of 0 symbols")
	expectError(t, `out = bytes("é").contains_only('é')`, nil, "invalid_argument_type: (contains_only) argument expects type one octet (this member declares no run reading), got rune of 2 octets")
	expectRun(t, `out = range(1, 3).contains_only(1, 2)`, nil, true)
	expectRun(t, `out = range(1, 4).contains_only(1, 2)`, nil, false)
	expectRun(t, `out = range(0, 0).contains_only(5)`, nil, true)
	expectError(t, `out = range(1, 3).contains_only(1..3)`, nil, "invalid_argument_type: (contains_only) argument expects type an element (this member declares no run reading), got range")
	expectRun(t, `out = dict({a: 1, b: 2}).contains_only("a", "b", "c")`, nil, true)
	expectRun(t, `out = dict({a: 1, b: 2}).contains_only("a")`, nil, false)
	expectRun(t, `out = dict().contains_only("a")`, nil, true)
	for _, x := range []string{`[1]`, `"a"`, `u"a"`, `bytes("a")`, `range(1, 2)`, `dict({a: 1})`} {
		expectError(t, `out = `+x+`.contains_only()`, nil, "wrong_num_arguments: (contains_only) expected (x, ...more), got 0 arguments")
	}

	// a function to a value form raises at the argument — before the receiver is read, so an empty receiver
	// raises too — and the message names the test form
	valueForms := map[string][]string{
		`[]`:           {"keep", "remove", "count", "contains", "contains_only", "index", "index_last", "keep_in_place", "remove_in_place"},
		`[1, 2]`:       {"keep", "remove", "count", "contains", "contains_only", "index", "index_last", "keep_in_place", "remove_in_place"},
		`""`:           {"keep", "remove", "count", "contains", "contains_only", "index", "index_last"},
		`"ab"`:         {"keep", "remove", "count", "contains", "contains_only", "index", "index_last"},
		`u"".copy()`:   {"keep", "remove", "count", "contains", "contains_only", "index", "index_last", "keep_in_place", "remove_in_place"},
		`u"ab".copy()`: {"keep", "remove", "count", "contains", "contains_only", "index", "index_last", "keep_in_place", "remove_in_place"},
		`bytes("")`:    {"keep", "remove", "count", "contains", "contains_only", "index", "index_last", "keep_in_place", "remove_in_place"},
		`bytes("ab")`:  {"keep", "remove", "count", "contains", "contains_only", "index", "index_last", "keep_in_place", "remove_in_place"},
		`range(0, 0)`:  {"count", "contains", "contains_only", "index", "index_last"},
		`range(1, 3)`:  {"count", "contains", "contains_only", "index", "index_last"},
		`dict()`:       {"keep", "remove", "count", "contains", "contains_only", "keep_in_place", "remove_in_place"},
		`dict({a: 1})`: {"keep", "remove", "count", "contains", "contains_only", "keep_in_place", "remove_in_place"},
	}
	testForm := func(m string) string {
		switch m {
		case "contains":
			return "contains_if or any"
		case "contains_only":
			return "contains_only_if or all"
		case "keep_in_place":
			return "keep_if_in_place"
		case "remove_in_place":
			return "remove_if_in_place"
		}
		return m + "_if"
	}
	for x, ms := range valueForms {
		for _, m := range ms {
			want := "invalid_argument_type: (" + m + ") argument expects type a value to match (a function is a test: use " + testForm(m) + "), got <compiled-function:"
			expectError(t, `f := v => true; out = `+x+`.`+m+`(f)`, nil, want)
			if m != "index" && m != "index_last" {
				// anywhere in a set
				expectError(t, `f := v => true; out = `+x+`.`+m+`("a", f)`, nil, want)
			}
		}
	}
	expectError(t, `out = [].index(min)`, nil, "(a function is a test: use index_if), got <builtin-function:min/1+>")
	expectError(t, `out = "".count("ab".contains)`, nil, "(a function is a test: use count_if), got <bound-member:string.contains/1+>")
	// a dict has no value form of index: its locator is index_if
	expectError(t, `out = dict({a: 1}).index("a")`, nil, "invalid_method")

	// the in operator names the test forms
	expectError(t, `f := v => true; out = f in [1]`, nil, "invalid_value: (in) an operator operand is always a value — a test is contains_if(f) / any(f)")
	expectError(t, `f := v => true; out = f in "a"`, nil, "a test is contains_if(f) / any(f)")
	expectError(t, `f := v => true; out = f in dict({a: 1})`, nil, "a test is contains_if(f) / any(f)")

	// a non-function to a test form raises as map(3) does; the count is the template's
	testForms := map[string][]string{
		`[1]`:          {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "index_last_if", "keep_if_in_place", "remove_if_in_place"},
		`"a"`:          {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "index_last_if"},
		`u"a".copy()`:  {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "index_last_if", "keep_if_in_place", "remove_if_in_place"},
		`bytes("a")`:   {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "index_last_if", "keep_if_in_place", "remove_if_in_place"},
		`range(1, 2)`:  {"count_if", "contains_if", "contains_only_if", "index_if", "index_last_if"},
		`dict({a: 1})`: {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "keep_if_in_place", "remove_if_in_place"},
	}
	for x, ms := range testForms {
		for _, m := range ms {
			expectError(t, `out = `+x+`.`+m+`(3)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
			expectError(t, `out = `+x+`.`+m+`("a")`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got string")
			expectError(t, `out = `+x+`.`+m+`()`, nil, "wrong_num_arguments: ("+m+")")
			expectError(t, `out = `+x+`.`+m+`(func() { return true })`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
		}
	}
	expectError(t, `out = [1].map(3)`, nil, "invalid_argument_type: (map) argument first expects type function, got int")
	expectError(t, `out = [1].keep_if(v => true, v => true)`, nil, "wrong_num_arguments: (keep_if) expected (pred), got 2 arguments")
	expectError(t, `out = [1].index_if(v => true, 0, 1)`, nil, "wrong_num_arguments: (index_if) expected (pred[, default]), got 3 arguments")

	// keep_if / remove_if (+ _in_place), count_if, index_if / index_last_if on every type that has them
	expectRun(t, `out = [1, 2, 3, 4].keep_if(v => v % 2 == 0)`, nil, ARR{2, 4})
	expectRun(t, `out = [1, 2, 3, 4].remove_if(v => v % 2 == 0)`, nil, ARR{1, 3})
	expectRun(t, `out = [5, 6, 7].keep_if((i, v) => i > 0)`, nil, ARR{6, 7})
	expectRun(t, `out = [0, 1, "", "a"].keep_if(is_true)`, nil, ARR{1, "a"})
	expectRun(t, `a := [1, 2, 3]; b := a; a.keep_if_in_place(v => v > 1); out = b`, nil, ARR{2, 3})
	expectRun(t, `a := [1, 2, 3]; b := a; a.remove_if_in_place(v => v > 1); out = b`, nil, ARR{1})
	expectRun(t, `out = "a1b2".keep_if(c => c >= '0' && c <= '9')`, nil, "12")
	expectRun(t, `out = "a1b2".remove_if(c => c >= '0' && c <= '9')`, nil, "ab")
	expectRun(t, `out = u"abcd".keep_if((i, c) => i % 2 == 0)`, nil, []rune("ac"))
	expectRun(t, `out = u"abcd".remove_if(c => c == 'b')`, nil, []rune("acd"))
	expectRun(t, `a := u"abc".copy(); b := a; a.keep_if_in_place(c => c != 'b'); out = b`, nil, []rune("ac"))
	expectRun(t, `a := u"abc".copy(); b := a; a.remove_if_in_place(c => c != 'b'); out = b`, nil, []rune("b"))
	expectRun(t, `out = bytes("a1b2").keep_if(c => c >= '0' && c <= '9')`, nil, []byte("12"))
	expectRun(t, `out = bytes("a1b2").remove_if(c => c >= '0' && c <= '9')`, nil, []byte("ab"))
	expectRun(t, `a := bytes("abc"); b := a; a.keep_if_in_place(c => c != 'b'); out = b`, nil, []byte("ac"))
	expectRun(t, `a := bytes("abc"); b := a; a.remove_if_in_place(c => c != 'b'); out = b`, nil, []byte("b"))
	expectRun(t, `out = dict({a: 1, b: 2}).keep_if((k, v) => v > 1)`, nil, MAP{"b": 2})
	expectRun(t, `out = dict({a: 1, b: 2}).remove_if(k => k == "a")`, nil, MAP{"b": 2})
	expectRun(t, `d := dict({a: 1, b: 2}); e := d; d.keep_if_in_place(k => k == "a"); out = e`, nil, MAP{"a": 1})
	expectRun(t, `d := dict({a: 1, b: 2}); e := d; d.remove_if_in_place(k => k == "a"); out = e`, nil, MAP{"b": 2})
	for _, x := range []string{`freeze_shallow([1])`, `u"a"`, `bytes("a").freeze()`, `dict({a: 1}).freeze()`} {
		expectError(t, `out = `+x+`.keep_if_in_place(v => true)`, nil, "not_mutable")
		expectError(t, `out = `+x+`.remove_if_in_place(v => true)`, nil, "not_mutable")
	}
	expectRun(t, `out = [1, 2, 3, 4].count_if(v => v > 1)`, nil, 3)
	expectRun(t, `out = "banana".count_if(c => c != 'a')`, nil, 3)
	expectRun(t, `out = u"banana".count_if((i, c) => i < 2)`, nil, 2)
	expectRun(t, `out = bytes("banana").count_if(c => c == 'a')`, nil, 3)
	expectRun(t, `out = range(1, 10).count_if(v => v > 6)`, nil, 3)
	expectRun(t, `out = dict({a: 1, b: 2}).count_if((k, v) => v > 1)`, nil, 1)
	expectRun(t, `out = [[5, 6, 5].index_if(v => v == 5), [5, 6, 5].index_last_if(v => v == 5)]`, nil, ARR{0, 2})
	expectRun(t, `out = ["héllo".index_if(c => c == 'l'), "héllo".index_last_if(c => c == 'l')]`, nil, ARR{2, 3})
	expectRun(t, `out = [u"héllo".index_if(c => c == 'l'), u"héllo".index_last_if(c => c == 'l')]`, nil, ARR{2, 3})
	expectRun(t, `out = [bytes("héllo").index_if(c => c == 'l'), bytes("héllo").index_last_if(c => c == 'l')]`, nil, ARR{3, 4})
	expectRun(t, `out = [range(1, 5).index_if(v => v > 1), range(1, 5).index_last_if(v => v > 1)]`, nil, ARR{1, 3})
	expectRun(t, `out = dict({z: 1, b: 2, a: 2}).index_if((k, v) => v == 2)`, nil, "a")
	for _, x := range []string{`[1]`, `"a"`, `u"a"`, `bytes("a")`, `range(1, 2)`, `dict({a: 1})`, `[]`, `""`, `dict()`} {
		expectRun(t, `out = `+x+`.index_if(v => false)`, nil, core.Undefined)
		expectRun(t, `out = `+x+`.index_if(v => false, -1)`, nil, -1)
	}
	for _, x := range []string{`[1]`, `"a"`, `u"a"`, `bytes("a")`, `range(1, 2)`} {
		expectRun(t, `out = `+x+`.index_last_if(v => false)`, nil, core.Undefined)
		expectRun(t, `out = `+x+`.index_last_if(v => false, "none")`, nil, "none")
	}
	expectError(t, `out = dict({a: 1}).index_last_if(v => true)`, nil, "invalid_method")
	expectError(t, `out = range(1, 3).keep_if(v => true)`, nil, "invalid_method")
	expectError(t, `out = "a".keep_if_in_place(v => true)`, nil, "invalid_method")

	// the value forms have no default: the argument is required
	expectRun(t, `out = [[0, 1].any(is_true), [0, 0, 1].count_if(is_true), [0, 7].index_if(is_true), [0, 1].keep_if(is_true), [0, 1].remove(0)]`, nil, ARR{true, 1, 1, ARR{1}, ARR{1}})
}

// TestTestFormEdges pins the edges of the test forms and the value forms beside them: a non-function test on an
// EMPTY receiver raises (the callback is read before the receiver), a frozen receiver of an _in_place twin raises
// not_mutable before its argument is looked at, the trailing default of index is never a match argument,
// and a range too large to walk raises at the sequence ceiling instead of panicking.
func TestTestFormEdges(t *testing.T) {
	testForms := map[string][]string{
		`[]`:          {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "index_last_if", "keep_if_in_place", "remove_if_in_place", "any", "all", "none"},
		`""`:          {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "index_last_if", "any", "all", "none"},
		`u"".copy()`:  {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "index_last_if", "keep_if_in_place", "remove_if_in_place", "any", "all", "none"},
		`bytes("")`:   {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "index_last_if", "keep_if_in_place", "remove_if_in_place", "any", "all", "none"},
		`range(0, 0)`: {"count_if", "contains_if", "contains_only_if", "index_if", "index_last_if", "any", "all", "none"},
		`dict()`:      {"keep_if", "remove_if", "count_if", "contains_if", "contains_only_if", "index_if", "keep_if_in_place", "remove_if_in_place", "any", "all", "none"},
	}
	for x, ms := range testForms {
		for _, m := range ms {
			expectError(t, `out = `+x+`.`+m+`(3)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
			expectError(t, `out = `+x+`.`+m+`("a")`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got string")
		}
	}

	// on a frozen receiver the _in_place twin raises not_mutable, whatever its argument
	for _, x := range []string{`[1].freeze()`, `u"a"`, `bytes("a").freeze()`, `freeze_shallow(dict({a: 1}))`} {
		for _, c := range []string{"keep_in_place(v => true)", "remove_in_place(v => true)", "keep_if_in_place(3)", "remove_if_in_place(3)"} {
			expectError(t, `x := `+x+`; x.`+c, nil, "not_mutable")
		}
	}

	// the second slot of index / index_last is the miss default, answered as-is — a function included
	for _, x := range []string{`[1]`, `"a"`, `u"a"`, `bytes("a")`, `range(1, 2)`} {
		for _, m := range []string{"index", "index_last"} {
			expectRun(t, `f := v => true; out = format(`+x+`.`+m+`(2, f))`, nil, "<compiled-function:f/1>")
		}
	}
	expectRun(t, `f := v => true; out = format([1].index('z', f))`, nil, "<compiled-function:f/1>")

	// a range past the sequence ceiling raises under every test form; the argument is checked first
	for _, m := range []string{"any", "all", "none", "count_if", "contains_if", "contains_only_if", "index_if", "index_last_if"} {
		expectError(t, `out = (0..1e12).`+m+`(v => true)`, nil, "invalid_value: ("+m+") result would be 1000000000000 elements, past the 4294967296 limit")
		expectError(t, `out = (0..1e12).`+m+`(3)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
	}
	for _, m := range []string{"count", "contains_only", "index", "index_last"} {
		expectError(t, `out = (0..1e12).`+m+`("a")`, nil, "invalid_argument_type: ("+m+") argument expects type int (the element type), got string")
	}
	expectRun(t, `out = (0..1e12).contains(5)`, nil, true) // one int: closed form, never walked
	for _, m := range []string{"first_if", "last_if"} {
		expectError(t, `out = (0..1e12).`+m+`(v => true)`, nil, "invalid_value: ("+m+") result would be 1000000000000 elements, past the 4294967296 limit")
	}
	// a range just under the ceiling is walked in place, never materialized (that would be 32 GiB): the locators and
	// quantifiers stop at the first decisive element, last_if / index_last_if walking from the end
	const big = `(0..4000000000)`
	expectRun(t, `out = (0..100000000).first_if(x => x > 3)`, nil, 4)
	expectRun(t, `out = `+big+`.first_if(x => x > 3)`, nil, 4)
	expectRun(t, `out = `+big+`.last_if(x => x < 3999999999)`, nil, 3999999998)
	expectRun(t, `out = `+big+`.index_if((i, x) => x == 7)`, nil, 7)
	expectRun(t, `out = `+big+`.index_last_if(x => x % 2 == 0)`, nil, 3999999998)
	expectRun(t, `out = [`+big+`.any(x => x == 2), `+big+`.all(x => x < 2), `+big+`.none(x => x == 1)]`, nil, ARR{true, false, false})
	expectRun(t, `out = [`+big+`.contains_if(x => x > 0), `+big+`.contains_only_if(x => x < 0)]`, nil, ARR{true, false})
	expectRun(t, `n := 0; `+big+`.last_if(x => { n++; return x < 3999999998 }); out = n`, nil, 3)
	// the index passed to an (index, element) callback is the element's position in the range, from either end
	expectRun(t, `out = [range(10, 0, 3).index_last_if((i, x) => i == 1), range(10, 0, 3).last_if((i, x) => i == 1), range(10, 0, 3).count_if((i, x) => i + x > 6)]`, nil, ARR{1, 7, 2})
	expectRun(t, `o := []; range(10, 0, 3).last_if((i, x) => { o.push_in_place([i, x]); return false }, 0); out = o`, nil,
		ARR{ARR{3, 1}, ARR{2, 4}, ARR{1, 7}, ARR{0, 10}})
	expectRun(t, `o := []; r := range(10, 0, 3).index_last_if((i, x) => { o.push_in_place([i, x]); return x == 10 }); out = [o, r]`, nil,
		ARR{ARR{ARR{3, 1}, ARR{2, 4}, ARR{1, 7}, ARR{0, 10}}, 0})
	expectRun(t, `o := []; r := range(10, 0, 3).index_last_if(x => { o.push_in_place(x); return x == 7 }); out = [o, r]`, nil, ARR{ARR{1, 4, 7}, 1})
}

// TestStringWalkerIndexes pins the exact index sequence the string walkers that read from the end pass to an
// (index, element) callback over text with undecodable octets: one index per symbol — an escape is one symbol —
// counted from the front, visited from the back.
func TestStringWalkerIndexes(t *testing.T) {
	const x = `"a\xffb\xe2\x82"` // a, \xff, b, \xe2, \x82: an escape per undecodable octet, an incomplete sequence included
	all := ARR{ARR{4, 0xDC82}, ARR{3, 0xDCE2}, ARR{2, 'b'}, ARR{1, 0xDCFF}, ARR{0, 'a'}}
	expectRun(t, `o := []; `+x+`.last_if((i, c) => { o.push_in_place([i, c.int()]); return false }, 0); out = o`, nil, all)
	expectRun(t, `o := []; `+x+`.trim_end_if((i, c) => { o.push_in_place([i, c.int()]); return true }); out = o`, nil, all)
	expectRun(t, `o := []; r := `+x+`.trim_end_if((i, c) => { o.push_in_place([i, c.int()]); return i > 2 }); out = [o, r.len()]`, nil,
		ARR{ARR{ARR{4, 0xDC82}, ARR{3, 0xDCE2}, ARR{2, 'b'}}, 3})
	expectRun(t, `o := []; out = [`+x+`.last_if((i, c) => { o.push_in_place(i); return c == 'b' }).int(), o]`, nil, ARR{'b', ARR{4, 3, 2}})
	expectRun(t, `out = `+x+`.index_last_if((i, c) => c.int() == 0xDCFF)`, nil, 1)
}

// TestOrderFamily pins the order family (design § 3): sort / rsort stable on every type that has them, the array
// function forms sort_by / rsort_by / sort_with (+ _in_place), min_by / max_by, unique_by / dedup_by (+ _in_place),
// group_by / count_by — their working cells and their raising ones.
func TestOrderFamily(t *testing.T) {
	const try = "try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e.kind() } }(); result = f() }; "

	// sort is stable: equal-but-distinct elements keep their order; rsort is stable descending, not sort().reverse()
	expectRun(t, `out = [1.0, 1, 1.0].sort()`, nil, ARR{1.0, 1, 1.0})
	expectRun(t, `out = [1, 1.0, 0, 1].sort()`, nil, ARR{0, 1, 1.0, 1})
	expectRun(t, `out = [1.0, 1, 2].rsort()`, nil, ARR{2, 1.0, 1})
	expectRun(t, `out = [1.0, 1, 2].sort().reverse()`, nil, ARR{2, 1, 1.0})
	expectRun(t, `out = [3, 1, 2].rsort()`, nil, ARR{3, 2, 1})
	expectRun(t, `out = [[], [1].rsort(), ["b", "a", "c"].rsort()]`, nil, ARR{ARR{}, ARR{1}, ARR{"c", "b", "a"}})
	expectRun(t, `x := [1.0, 2, 1, 3]; x.sort_in_place(); y := [1.0, 2, 1, 3]; y.rsort_in_place(); out = [x, y]`, nil, ARR{ARR{1.0, 1, 2, 3}, ARR{3, 2, 1.0, 1}})
	expectRun(t, `x := [2, 1]; y := x; x.rsort_in_place(); x.sort_in_place(); out = y`, nil, ARR{1, 2}) // the shared body
	// a stable sort of many ties keeps them in order (more than one merge pass)
	expectRun(t, `xs := range(0, 100).array().map(i => [i % 3, i]); out = xs.sort_by(p => p[0]).map(p => p[1]) == xs.keep_if(p => p[0] == 0).concat(xs.keep_if(p => p[0] == 1), xs.keep_if(p => p[0] == 2)).map(p => p[1])`, nil, true)
	expectRun(t, `xs := range(0, 100).array().map(i => [i % 3, i]); out = xs.rsort_by(p => p[0]).map(p => p[1]) == xs.keep_if(p => p[0] == 2).concat(xs.keep_if(p => p[0] == 1), xs.keep_if(p => p[0] == 0)).map(p => p[1])`, nil, true)
	expectError(t, `out = [1, "a"].rsort()`, nil, "invalid_binary_operator")
	expectError(t, `x := [1, "a", 0]; x.rsort_in_place()`, nil, "invalid_binary_operator")
	expectRun(t, try+`x := [2, "a", 1]; r := try(() => x.sort_in_place()); out = [r, x]`, nil, ARR{"invalid_binary_operator", ARR{2, "a", 1}}) // all-or-nothing
	// rsort on the text types and the range: the same symbols, descending; a range answers a range
	expectRun(t, `out = format(["banana".rsort(), u"acb".rsort(), bytes("acb").rsort()])`, nil, `["nnbaaa", u"cba", bytes([99, 98, 97])]`)
	expectRun(t, `out = "a\xffb".rsort().array().map(c => c.int())`, nil, ARR{0xDCFF, 'b', 'a'})
	expectRun(t, `x := u"acb".copy(); x.rsort_in_place(); y := bytes("acb"); y.rsort_in_place(); out = format([x, y])`, nil, `[u"cba", bytes([99, 98, 97])]`)
	expectRun(t, `out = [range(1, 4).rsort(), range(10, 0, 3).rsort(), range(1, 1).rsort(), range(1, 4).rsort().rsort()]`, nil,
		ARR{core.NewIntRangeValue(3, 0, 1), core.NewIntRangeValue(10, 0, 3), core.NewIntRangeValue(1, 1, 1), core.NewIntRangeValue(3, 0, 1)})
	expectRun(t, `out = [range(0, 10, 3).rsort().array(), range(0, 10, 3).rsort() == range(0, 10, 3).sort().reverse()]`, nil, ARR{ARR{9, 6, 3, 0}, true})
	expectError(t, `m := -9223372036854775807 - 1; out = range(m, m + 3).rsort()`, nil, "invalid_value: (rsort)")
	for _, x := range []string{`u"ba"`, `bytes("ba")`, `[2, 1]`} {
		expectError(t, `x := `+x+`.freeze(); x.rsort_in_place()`, nil, "not_mutable: (rsort_in_place)")
		expectError(t, `x := `+x+`; x.rsort(1)`, nil, "wrong_num_arguments: (rsort) expected (), got 1 argument")
	}
	for _, x := range []string{`"ba"`, `range(0, 2)`} {
		expectError(t, `x := `+x+`; x.rsort_in_place()`, nil, "invalid_method")
	}

	// sort_by / rsort_by: keys, ties broken by later functions, stable, both callback forms
	const people = `people := [{name: "Ann", age: 41}, {name: "Bob", age: 29}, {name: "Cy", age: 41}, {name: "Al", age: 29}]; `
	expectRun(t, people+`out = people.sort_by(p => p.age).map(p => p.name)`, nil, ARR{"Bob", "Al", "Ann", "Cy"})
	expectRun(t, people+`out = people.sort_by(p => p.age, p => p.name).map(p => p.name)`, nil, ARR{"Al", "Bob", "Ann", "Cy"})
	expectRun(t, people+`out = people.rsort_by(p => p.age).map(p => p.name)`, nil, ARR{"Ann", "Cy", "Bob", "Al"})
	expectRun(t, people+`out = people.rsort_by(p => p.age, p => p.name).map(p => p.name)`, nil, ARR{"Cy", "Ann", "Bob", "Al"})
	expectRun(t, people+`out = people.sort_by((i, p) => -i).map(p => p.name)`, nil, ARR{"Al", "Cy", "Bob", "Ann"})
	expectRun(t, `out = [[2, "b"], [1, "z"], [2, "a"]].sort_by(e => e[0])`, nil, ARR{ARR{1, "z"}, ARR{2, "b"}, ARR{2, "a"}})
	expectRun(t, `out = [3, 1.5, 2d, 1].sort_by(x => x)`, nil, ARR{1, 1.5, dec128.FromInt64(2), 3}) // mixed numeric results
	expectRun(t, `out = [1.0, 1, 2.0].sort_by(x => 0)`, nil, ARR{1.0, 1, 2.0})
	expectRun(t, `out = [[], [5].sort_by(x => x), [].rsort_by(x => x)]`, nil, ARR{ARR{}, ARR{5}, ARR{}})
	expectError(t, `out = ["b", "a"].sort_by(x => x, int)`, nil, "conversion") // every function runs for every element, even where the first decides
	// the keys are computed once, before anything is compared: each element in order, each function in order
	expectRun(t, `o := []; [3, 1, 2].sort_by(x => { o.push_in_place(["f", x]); return x }, (i, x) => { o.push_in_place(["g", i]); return 0 }); out = o`, nil,
		ARR{ARR{"f", 3}, ARR{"g", 0}, ARR{"f", 1}, ARR{"g", 1}, ARR{"f", 2}, ARR{"g", 2}})
	expectRun(t, `n := 0; range(0, 50).array().rsort_by(x => { n++; return x % 7 }); out = n`, nil, 50)
	// raising cells: arguments are checked before the receiver is read
	for _, m := range []string{"sort_by", "rsort_by", "sort_by_in_place", "rsort_by_in_place"} {
		expectError(t, `x := [1]; x.`+m+`()`, nil, "wrong_num_arguments: ("+m+") expected (fn, ...more), got 0 arguments")
		expectError(t, `x := [1]; x.`+m+`(3)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
		expectError(t, `x := []; x.`+m+`(3)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
		expectError(t, `x := [1]; x.`+m+`(x => x, "a")`, nil, "invalid_argument_type: ("+m+") argument second expects type function, got string")
		expectError(t, `x := [1]; x.`+m+`(() => 1)`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
		expectError(t, `x := [1]; x.`+m+`(x => x, (a, b, c) => 1)`, nil, "invalid_argument_type: ("+m+") argument second expects type f/1 or f/2")
		expectError(t, `x := [1, "a"]; x.`+m+`(x => x)`, nil, "invalid_binary_operator")
		expectError(t, `x := [1, 2]; x.`+m+`(x => 0, x => x == 1 ? [] : 0)`, nil, "invalid_binary_operator")
		expectError(t, `x := [1, 2]; x.`+m+`(x => int("boom"))`, nil, "conversion")
	}
	expectRun(t, `x := [{a: 2}, {a: 1}]; y := x; x.sort_by_in_place(r => r.a); out = y`, nil, ARR{MAP{"a": 1}, MAP{"a": 2}})
	expectRun(t, `x := [1, 3, 2]; x.rsort_by_in_place(v => v); out = x`, nil, ARR{3, 2, 1})
	expectRun(t, try+`x := [2, 1, 3]; r := try(() => x.sort_by_in_place(v => v == 3 ? int("late") : v)); out = [r, x]`, nil, ARR{"conversion", ARR{2, 1, 3}})
	expectRun(t, try+`x := [2, 1, "a"]; r := try(() => x.rsort_by_in_place(v => v)); out = [r, x]`, nil, ARR{"invalid_binary_operator", ARR{2, 1, "a"}})

	// sort_with: the comparator orders; stable; non-bool and wrong arity raise; inconsistent terminates
	expectRun(t, `out = [3, 1, 2].sort_with((a, b) => a > b)`, nil, ARR{3, 2, 1})
	expectRun(t, `out = [["b", 1], ["a", 1], ["a", 2]].sort_with((x, y) => x[0] < y[0] || (x[0] == y[0] && x[1] > y[1]))`, nil, ARR{ARR{"a", 2}, ARR{"a", 1}, ARR{"b", 1}})
	expectRun(t, `out = [1.0, 1, 2, 1.0].sort_with((a, b) => a < b)`, nil, ARR{1.0, 1, 1.0, 2})
	expectRun(t, `out = [5, 4, 3].sort_with((a, b) => false)`, nil, ARR{5, 4, 3}) // neither goes first: original order
	expectRun(t, `out = [[], [1].sort_with((a, b) => error("never called"))]`, nil, ARR{ARR{}, ARR{1}})
	// an inconsistent comparator terminates, and its answer is still a permutation of the elements
	expectRun(t, `out = range(0, 40).array().sort_with((a, b) => true).len()`, nil, 40)
	expectRun(t, `n := 0; out = range(0, 40).array().sort_with((a, b) => { n++; return n % 3 == 0 }).sort() == range(0, 40).array()`, nil, true)
	// a variadic accepts two
	expectRun(t, `out = [2, 1].sort_with(func(...a) { return a[0] < a[1] })`, nil, ARR{1, 2})
	// the comparator is called O(n log n) times: for n = 1000 at most n·⌈log2 n⌉ = 10000 (a merge sort), shuffled,
	// sorted or reversed
	for _, x := range []string{`range(0, 1000).array().map(i => (i * 7919) % 1000)`, `range(0, 1000).array()`, `range(0, 1000).array().reverse()`} {
		expectRun(t, `n := 0; s := `+x+`.sort_with((a, b) => { n++; return a < b }); out = [n <= 10000, n > 0, s == range(0, 1000).array()]`, nil, ARR{true, true, true})
	}
	expectError(t, `out = [1, 2].sort_with((a, b) => 1)`, nil, "invalid_argument_type: (sort_with) argument before's result expects type bool, got int")
	expectError(t, `out = [1, 2].sort_with((a, b) => undefined)`, nil, "invalid_argument_type: (sort_with) argument before's result expects type bool, got undefined")
	expectError(t, `out = [1, 2].sort_with((a, b) => int("cmp"))`, nil, "conversion")
	for _, m := range []string{"sort_with", "sort_with_in_place"} {
		expectError(t, `x := [1]; x.`+m+`()`, nil, "wrong_num_arguments: ("+m+") expected (before), got 0 arguments")
		expectError(t, `x := [1]; x.`+m+`(1, 2)`, nil, "wrong_num_arguments: ("+m+") expected (before), got 2 arguments")
		expectError(t, `x := [1]; x.`+m+`(3)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
		expectError(t, `x := []; x.`+m+`(a => true)`, nil, "invalid_argument_type: ("+m+") argument first expects type f/2")
		expectError(t, `x := [1]; x.`+m+`((a, b, c) => true)`, nil, "invalid_argument_type: ("+m+") argument first expects type f/2")
		expectError(t, `x := [1, 2]; x.`+m+`(min)`, nil, "invalid_argument_type: ("+m+") argument before's result expects type bool, got int") // min accepts two
	}
	expectRun(t, `x := [1, 3, 2]; x.sort_with_in_place((a, b) => a > b); out = x`, nil, ARR{3, 2, 1})
	expectRun(t, try+`x := [2, 1, 3]; r := try(() => x.sort_with_in_place((a, b) => a == 3 || b == 3 ? 0 : a < b)); out = [r, x]`, nil, ARR{"invalid_argument_type", ARR{2, 1, 3}})

	// min_by / max_by: the element; the first on a tie; empty raises unless the default
	expectRun(t, people+`out = [people.min_by(p => p.age).name, people.max_by(p => p.age).name]`, nil, ARR{"Bob", "Ann"})
	expectRun(t, people+`out = [people.min_by((i, p) => -i).name, people.max_by((i, p) => i).name]`, nil, ARR{"Al", "Al"})
	expectRun(t, `out = [[1.0, 1, 0.0, 0].min_by(x => x), [1.0, 1, 0.0].max_by(x => x)]`, nil, ARR{0.0, 1.0})
	expectRun(t, `out = [[[2, "a"], [1, "b"]].min_by(e => e[0]), [5].max_by(x => x), [].min_by(x => x, "none"), [].max_by(x => x, undefined)]`, nil,
		ARR{ARR{1, "b"}, 5, "none", core.Undefined})
	expectRun(t, `out = [2, 1.5, 3d].max_by(x => x)`, nil, dec128.FromInt64(3))
	// one element: fn is still called, exactly once; a function as the default is answered as-is, never called
	expectRun(t, `n := 0; a := [7].min_by(x => { n++; return x }); b := [7].max_by(x => { n++; return x }); out = [a, b, n]`, nil, ARR{7, 7, 2})
	expectRun(t, `out = [[].min_by(x => x, len) == len, format([].max_by(x => x, len))]`, nil, ARR{true, "<builtin-function:len/1>"})
	// fn is called as the comparison goes: an error stops the call before the later elements are visited
	expectRun(t, try+`o := []; r := try(() => [1, 2, 3].min_by(x => { o.push_in_place(x); return x == 2 ? int("stop") : x })); out = [r, o]`, nil, ARR{"conversion", ARR{1, 2}})
	for _, m := range []string{"min_by", "max_by"} {
		expectError(t, `out = [].`+m+`(x => x)`, nil, "invalid_value: ("+m+") empty sequence")
		expectError(t, `out = [].`+m+`(3)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
		expectError(t, `out = [1].`+m+`()`, nil, "wrong_num_arguments: ("+m+") expected (fn[, default]), got 0 arguments")
		expectError(t, `out = [1].`+m+`(x => x, 1, 2)`, nil, "wrong_num_arguments: ("+m+") expected (fn[, default]), got 3 arguments")
		expectError(t, `out = [1].`+m+`((a, b, c) => 1)`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
		expectError(t, `out = [1, "a"].`+m+`(x => x)`, nil, "invalid_binary_operator")
	}

	// unique_by / dedup_by: the first element per key / per run of equal keys; keys compared with ==
	expectRun(t, `out = ["apple", "avocado", "banana", "blueberry", "cherry"].unique_by(s => s[0])`, nil, ARR{"apple", "banana", "cherry"})
	expectRun(t, `out = [1, -1, 2, -2, 1.0].unique_by(x => x.abs())`, nil, ARR{1, 2})
	expectRun(t, `out = [1, 3, 2, 4, 5].dedup_by(x => x % 2)`, nil, ARR{1, 2, 5})
	expectRun(t, `out = [[1, "a"], [1, "b"], [2, "c"], [1, "d"]].dedup_by((i, p) => p[0])`, nil, ARR{ARR{1, "a"}, ARR{2, "c"}, ARR{1, "d"}})
	expectRun(t, `out = [[1, "a"], [1, "b"], [2, "c"], [1, "d"]].unique_by(p => [p[0]])`, nil, ARR{ARR{1, "a"}, ARR{2, "c"}})
	expectRun(t, `out = [[].unique_by(x => x), [].dedup_by(x => x), [7].unique_by(x => x), [7].dedup_by(x => x)]`, nil, ARR{ARR{}, ARR{}, ARR{7}, ARR{7}})
	expectRun(t, `x := [1, 1, 2, 1]; x.dedup_by_in_place(v => v); y := [1, 1, 2, 1]; y.unique_by_in_place(v => v); out = [x, y]`, nil, ARR{ARR{1, 2, 1}, ARR{1, 2}})
	for _, m := range []string{"unique_by", "dedup_by", "unique_by_in_place", "dedup_by_in_place", "group_by", "count_by"} {
		expectError(t, `x := [1]; x.`+m+`()`, nil, "wrong_num_arguments: ("+m+") expected (fn), got 0 arguments")
		expectError(t, `x := [1]; x.`+m+`(3)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
		expectError(t, `x := []; x.`+m+`(() => 1)`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
		expectError(t, `x := [1]; x.`+m+`((a, b, c) => 1)`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
		expectError(t, `x := [1, 2]; x.`+m+`(x => x == 2 ? int("late") : x)`, nil, "conversion")
	}
	for _, m := range []string{"unique_by_in_place", "dedup_by_in_place"} {
		expectRun(t, try+`x := [1, 1, 2]; r := try(() => x.`+m+`(v => v == 2 ? int("late") : v)); out = [r, x]`, nil, ARR{"conversion", ARR{1, 1, 2}})
	}

	// group_by / count_by: a dict with text keys, converted as dict(...) converts a key
	expectRun(t, `out = format(["apple", "bob", "avocado", "cat"].group_by(w => w[0]))`, nil, `dict({"a": ["apple", "avocado"], "b": ["bob"], "c": ["cat"]})`)
	expectRun(t, `out = format(["apple", "bob", "avocado", "cat"].group_by(w => w.len()))`, nil, `dict({"3": ["bob", "cat"], "5": ["apple"], "7": ["avocado"]})`)
	expectRun(t, `out = format([1, "1", 1.5, true].group_by(x => x))`, nil, `dict({"1": [1, "1"], "1.5": [1.5], "true": [true]})`)
	expectRun(t, `out = format([1, 2, 3].group_by((i, x) => i < 1))`, nil, `dict({"false": [2, 3], "true": [1]})`)
	expectRun(t, `out = format([{k: "a", v: 1}, {k: "b", v: 2}, {k: "a", v: 3}].group_by(r => r.k))`, nil, `dict({"a": [{"k": "a", "v": 1}, {"k": "a", "v": 3}], "b": [{"k": "b", "v": 2}]})`)
	expectRun(t, `out = format([[1], [2], [1]].group_by(e => e[0]))`, nil, `dict({"1": [[1], [1]], "2": [[2]]})`)
	expectRun(t, `out = format([1, 2, 3, 4, 5].count_by(x => x % 2))`, nil, `dict({"0": 2, "1": 3})`)
	expectRun(t, `out = format(["x", "y", "x"].count_by(x => x))`, nil, `dict({"x": 2, "y": 1})`)
	expectRun(t, `out = format([[].group_by(x => x), [].count_by(x => x)])`, nil, `[dict({}), dict({})]`)
	// the group arrays are new: mutating one leaves the receiver as it was
	expectRun(t, `x := [1, 2, 3]; g := x.group_by(v => v % 2); g["1"].push_in_place(9); g["0"][0] = 7; out = [x, g["1"], g["0"]]`, nil, ARR{ARR{1, 2, 3}, ARR{1, 3, 9}, ARR{7}})
	// count_by answers the lengths of group_by's groups, key for key
	expectRun(t, `xs := ["apple", "bob", "avocado", "cat", "ax", 1, 1.0, "1"]; f := x => format(x)[0]; g := xs.group_by(f); c := xs.count_by(f); `+
		`out = [g.keys().sort() == c.keys().sort(), g.keys().all(k => g[k].len() == c[k])]`, nil, ARR{true, true})
	// an error value as a key: the same key text dict(...) gives it
	expectRun(t, `g := [1, 2].group_by(x => error("q")); d := dict([[error("q"), 0]]); out = [g.keys() == d.keys(), g.keys()[0]]`, nil, ARR{true, "q"})
	// the keys are exactly dict(...)'s: the same text for the same result
	expectRun(t, `xs := [1, 2.5, true, 'c', 3d]; out = xs.group_by(x => x).keys().sort() == xs.map(x => [x, 0]).dict().keys().sort()`, nil, true)
	for _, m := range []string{"group_by", "count_by"} {
		for _, f := range []string{"x => [x]", "func(x) { return {a: x} }", "x => undefined", "x => dict({})", "x => y => y"} {
			expectError(t, `out = [1].`+m+`(`+f+`)`, nil, "conversion: cannot convert array to dict")
		}
		expectRun(t, try+`out = [try(() => [[[1], 2]].dict()), try(() => [1].`+m+`(x => [x]))]`, nil, ARR{"conversion", "conversion"}) // the kind dict(...) raises
	}

	// the twins: a frozen receiver raises not_mutable first, whatever the argument
	for _, m := range []string{"sort_by_in_place(3)", "rsort_by_in_place(x => x)", "sort_with_in_place(3)", "unique_by_in_place(x => x)",
		"dedup_by_in_place(3)", "rsort_in_place()", "sort_in_place()"} {
		expectError(t, `x := [1].freeze(); x.`+m, nil, "not_mutable")
	}

	// none of the function forms exist on the other types (only rsort is shared)
	for _, x := range []string{`"ab"`, `u"ab".copy()`, `bytes("ab")`, `range(0, 2)`, `dict({a: 1})`} {
		for _, m := range []string{"sort_by", "rsort_by", "sort_with", "min_by", "max_by", "unique_by", "dedup_by", "group_by", "count_by",
			"sort_by_in_place", "rsort_by_in_place", "sort_with_in_place", "unique_by_in_place", "dedup_by_in_place"} {
			expectError(t, `x := `+x+`; x.`+m+`(v => v)`, nil, "invalid_method")
		}
	}
	expectError(t, `x := dict({a: 1}); x.rsort()`, nil, "invalid_method")

	// the optimizer folds pure members on constant receivers by running them: the answers are the same at every level,
	// and a callback with an effect still runs once per element at run time
	for _, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
		o := Opts().Optimize(oc)
		expectRun(t, `out = [3, 1, 2].rsort()`, o, ARR{3, 2, 1})
		expectRun(t, `out = [1.0, 1, 2].rsort()`, o, ARR{2, 1.0, 1})
		expectRun(t, `out = [[2, "b"], [1, "z"], [2, "a"]].sort_by(e => e[0], e => e[1])`, o, ARR{ARR{1, "z"}, ARR{2, "a"}, ARR{2, "b"}})
		expectRun(t, `out = [3, 1, 2].sort_with((a, b) => a > b)`, o, ARR{3, 2, 1})
		expectRun(t, `out = [[3, 1, 2].min_by(x => -x), [3, 1, 2].max_by(x => -x)]`, o, ARR{3, 1})
		expectRun(t, `out = format([1, 2, 3].group_by(x => x % 2))`, o, `dict({"0": [2], "1": [1, 3]})`)
		expectRun(t, `out = format([1, 2, 3].count_by(x => x % 2))`, o, `dict({"0": 1, "1": 2})`)
		expectRun(t, `n := 0; [3, 1, 2].sort_by(x => { n++; return x }); out = n`, o, 3)
		expectRun(t, `out = [range(1, 4).rsort(), "cab".rsort()]`, o, ARR{core.NewIntRangeValue(3, 0, 1), "cba"})
	}

	// the result of a pure form is a new array: mutating it leaves the receiver as it was, and the other way round
	for _, f := range []string{"sort_by(v => v)", "rsort()", "unique_by(v => v)", "sort()", "rsort_by(v => v)", "sort_with((a, b) => a < b)", "dedup_by(v => v)"} {
		expectRun(t, `x := [3, 1, 2]; y := x.`+f+`; y[0] = 9; y.push_in_place(8); x[1] = 7; out = [x, y.len(), y.contains(7), y[0]]`, nil, ARR{ARR{3, 7, 2}, 4, false, 9})
	}

	// undefined in the order: < and > with an undefined operand raise, so an undefined element or key raises
	// wherever it stands — and an _in_place twin leaves its receiver untouched
	const noValue = "invalid_binary_operator: "
	for _, xs := range []string{`[2, undefined, 1]`, `[undefined, 2, 1]`, `[2, 1, undefined]`} {
		for _, m := range []string{"sort()", "rsort()", "min()", "max()", "sort_by(x => x)", "rsort_by(x => x)", "min_by(x => x)", "max_by(x => x)"} {
			expectError(t, `out = `+xs+`.`+m, nil, noValue)
			expectError(t, `out = `+xs+`.`+m, nil, "undefined has no value")
		}
		for _, m := range []string{"sort_in_place()", "rsort_in_place()", "sort_by_in_place(x => x)", "rsort_by_in_place(x => x)"} {
			expectRun(t, `try := func(f) result { defer func(){ result = recover().kind() }(); f() }; x := `+xs+`; k := try(func() { x.`+m+` }); out = [k, x == `+xs+`]`, nil, ARR{"invalid_binary_operator", true})
		}
	}
	f := `f := x => x == 0 ? undefined : x; `
	for _, m := range []string{"sort_by(f)", "rsort_by(f)", "min_by(f)", "max_by(f)", "sort_by(x => 1, f)"} {
		expectError(t, f+`out = [2, 0, 1].`+m, nil, "undefined has no value")
		expectError(t, f+`out = [0, 2, 1].`+m, nil, "undefined has no value")
	}
	// nothing is compared in a one-element array: its element is the answer, whatever it is
	expectRun(t, `out = [[undefined].sort(), [undefined].min(), [undefined].max_by(x => x)]`, nil, ARR{ARR{core.Undefined}, core.Undefined, core.Undefined})
	// sort_with is the comparator's: it decides what an undefined element means
	expectRun(t, `out = [2, undefined, 1].sort_with((a, b) => b == undefined && a != undefined || a != undefined && b != undefined && a < b)`, nil, ARR{1, 2, core.Undefined})
	// the ways out: remove the absent elements, or replace them
	expectRun(t, `out = [2, undefined, 1].remove(undefined).sort()`, nil, ARR{1, 2})
	expectRun(t, `out = [2, undefined, 1].map(x => x.int(0)).sort()`, nil, ARR{0, 1, 2})
}

// TestReplaceCeiling pins the output-size guard of replace / replace_if (+ _in_place) on text: a result past the
// sequence ceiling raises invalid_value before it is built (65536 × 65537 > 4294967296), and an _in_place twin
// leaves its receiver untouched.
func TestReplaceCeiling(t *testing.T) {
	const limit = "past the 4294967296 limit"
	for _, c := range []struct{ x, new string }{
		{`"a".repeat(65536)`, `"b".repeat(65537)`},
		{`runes("a").repeat(65536)`, `runes("b").repeat(65537)`},
		{`bytes("a").repeat(65536)`, `bytes("b").repeat(65537)`},
	} {
		expectError(t, `x := `+c.x+`; out = x.replace('a', `+c.new+`)`, nil, "invalid_value: (replace) result would be 65537 × 65536 elements, "+limit)
		expectError(t, `x := `+c.x+`; out = x.replace_if(e => true, `+c.new+`)`, nil, "invalid_value: (replace_if) result would be 65537 × 65536 elements, "+limit)
		// under the ceiling it builds: the guard counts the hits, not the receiver (the exact boundary is
		// seq.ReplaceTotal's unit test — nothing gigabyte-sized is built here)
		expectRun(t, `x := `+c.x+`; out = x.replace_if((i, e) => i < 2, `+c.new+`).len()`, nil, 65534+2*65537)
		expectRun(t, `x := `+c.x+`[:5]; out = x.replace(x[:2], `+c.new+`).len()`, nil, 1+2*65537)
	}
	const try = "try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }; "
	for _, x := range []string{`runes("a").repeat(65536)`, `bytes("a").repeat(65536)`} {
		expectRun(t, try+`x := `+x+`; r := try(() => x.replace_in_place('a', "b".repeat(65537))); out = [r.kind(), x.len(), x[0] == 'a']`, nil, ARR{"invalid_value", 65536, true})
		expectRun(t, try+`x := `+x+`; r := try(() => x.replace_if_in_place(e => true, "b".repeat(65537))); out = [r.kind(), x.len(), x[0] == 'a']`, nil, ARR{"invalid_value", 65536, true})
	}
	// an old run holding octet escapes takes the symbol-by-symbol path, guarded the same way
	expectError(t, `x := "\xff".repeat(65536); out = x.replace("\xff", "b".repeat(65537))`, nil, "invalid_value: (replace) result would be 65537 × 65536 elements, "+limit)
	expectRun(t, `out = "a\xffb\xff".replace("\xff", "--")`, nil, "a--b--")
}

// TestFirstLastIf pins first_if / last_if on every type that has first / last: the first / last element that
// passes, whatever the callback form; a miss — nothing passes, or an empty receiver — raises invalid_value as first()
// raises on an empty receiver, unless the trailing default is given, which is answered as-is.
func TestFirstLastIf(t *testing.T) {
	for _, c := range []struct {
		x           string
		first, last any
	}{
		{`[1, 2, 3, 4]`, 2, 4},
		{`"a2b3"`, '2', '3'},
		{`u"a2b3"`, '2', '3'},
		{`bytes("a2b3")`, byte('2'), byte('3')},
	} {
		for _, f := range []string{`e => e >= 2 && e <= '9'`, `(i, e) => i % 2 == 1`} {
			if strings.HasPrefix(c.x, "[") && strings.Contains(f, "'9'") {
				f = `e => e >= 2`
			}
			expectRun(t, `out = `+c.x+`.first_if(`+f+`)`, nil, c.first)
			expectRun(t, `out = `+c.x+`.last_if(`+f+`)`, nil, c.last)
		}
	}
	expectRun(t, `out = [range(1, 10).first_if(x => x % 4 == 0), range(1, 10).last_if(x => x % 4 == 0)]`, nil, ARR{4, 8})
	expectRun(t, `out = [range(10, 0, 3).first_if((i, x) => i == 1), range(10, 0, 3).last_if((i, x) => i < 3)]`, nil, ARR{7, 4})
	// the element of an array is any value
	expectRun(t, `out = [[1], [2, 3], [4]].first_if(e => e.len() > 1)`, nil, ARR{2, 3})
	expectRun(t, `out = [undefined, 0, 5].first_if(e => e == undefined, "none")`, nil, core.Undefined) // a passing undefined is the answer
	// multi-byte symbols and an undecodable octet are one symbol each on string
	expectRun(t, `out = ["héllo".first_if(c => !c.is_ascii()), "h€é".last_if(c => !c.is_ascii())]`, nil, ARR{'é', 'é'})
	expectRun(t, `out = ["a\xffb\xfe".first_if(c => !c.is_utf8()).int(), "a\xffb\xfe".last_if(c => !c.is_utf8()).int()]`, nil, ARR{0xDCFF, 0xDCFE})
	expectRun(t, `out = "a😀b€".last_if((i, c) => i == 1)`, nil, '😀')
	expectRun(t, `out = "é€😀".last_if((i, c) => i == 0)`, nil, 'é')
	expectRun(t, `out = bytes("é").first_if(b => b > 127)`, nil, byte(0xC3))
	// last_if walks from the end and stops at the first hit; first_if from the front
	expectRun(t, `n := 0; [1, 2, 3, 4].last_if(x => { n++; return x < 3 }); out = n`, nil, 3)
	expectRun(t, `n := 0; [1, 2, 3, 4].first_if(x => { n++; return x > 1 }); out = n`, nil, 2)
	// frozen and literal receivers read fine
	expectRun(t, `out = [[1, 2].freeze().first_if(x => x > 1), u"ab".last_if(c => true), b"ab".first_if(c => true)]`, nil, ARR{2, 'b', byte('a')})

	// a miss raises unless the default is given; an empty receiver is a miss
	for _, x := range []string{`[1, 2]`, `[]`, `"ab"`, `""`, `u"ab"`, `u""`, `bytes("ab")`, `bytes("")`, `range(1, 3)`, `range(0, 0)`} {
		for _, m := range []string{"first_if", "last_if"} {
			expectError(t, `out = `+x+`.`+m+`(e => false)`, nil, "invalid_value: ("+m+") no element passes the test")
			expectRun(t, `out = `+x+`.`+m+`(e => false, "none")`, nil, "none")
			expectRun(t, `out = `+x+`.`+m+`(e => false, undefined)`, nil, core.Undefined)
			expectRun(t, `out = `+x+`.`+m+`(e => false, [9])`, nil, ARR{9}) // as-is, whatever its type
			// the raising cells: a non-function, the wrong form, the wrong count — before the receiver is read
			expectError(t, `out = `+x+`.`+m+`(2)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
			expectError(t, `out = `+x+`.`+m+`(2, 0)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
			expectError(t, `out = `+x+`.`+m+`(func() { return true })`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
			expectError(t, `out = `+x+`.`+m+`(func(a, b, c) { return true })`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
			expectError(t, `out = `+x+`.`+m+`()`, nil, "wrong_num_arguments: ("+m+") expected (pred[, default]), got 0 arguments")
			expectError(t, `out = `+x+`.`+m+`(e => true, 0, 1)`, nil, "wrong_num_arguments: ("+m+") expected (pred[, default]), got 3 arguments")
		}
	}
	// the miss is first()'s kind on an empty receiver
	expectError(t, `out = [].first()`, nil, "invalid_value")
	// a test that raises stops the call
	expectError(t, `out = [1, 0].first_if(x => 1 / x > 5)`, nil, "division_by_zero")
	// the two counts reach their own branch (TestMultiFormCoverage covers multi-reading templates only)
	expectRun(t, `out = [[3].first_if(x => x > 1), [3].first_if(x => x > 1, 0), [3].first_if(x => x > 5, 0)]`, nil, ARR{3, 3, 0})
	expectRun(t, `out = ["ab".last_if(c => true), "ab".last_if(c => true, 'z'), "ab".last_if(c => false, 'z')]`, nil, ARR{'b', 'b', 'z'})
	// not on dict; the hint names
	expectError(t, `dict({a: 1}).first_if(k => true)`, nil, "invalid_method")
	expectError(t, `[1].find(x => true)`, nil, "invalid_method")
}

// TestTrimIfFamily pins trim_if / trim_start_if / trim_end_if (+ _in_place) and take_while / drop_while on
// array, string, runes and bytes: the leading and / or trailing run of elements that pass; the index the test gets
// is the element's position in the receiver, the trailing run's too; drop_while ≡ trim_start_if;
// x.take_while(f).concat(x.drop_while(f)) == x for every x.
func TestTrimIfFamily(t *testing.T) {
	for _, r := range []struct {
		x, f                         string
		trim, start, end, take, drop any
	}{
		{`[0, 0, 1, 0, 2, 0]`, `e => e == 0`, ARR{1, 0, 2}, ARR{1, 0, 2, 0}, ARR{0, 0, 1, 0, 2}, ARR{0, 0}, ARR{1, 0, 2, 0}},
		{`[5, 6, 7, 8]`, `(i, e) => i == 0 || i == 3`, ARR{6, 7}, ARR{6, 7, 8}, ARR{5, 6, 7}, ARR{5}, ARR{6, 7, 8}},
		{`[1, 2]`, `e => false`, ARR{1, 2}, ARR{1, 2}, ARR{1, 2}, ARR{}, ARR{1, 2}},
		{`[1, 2]`, `e => true`, ARR{}, ARR{}, ARR{}, ARR{1, 2}, ARR{}},
		{`[]`, `e => true`, ARR{}, ARR{}, ARR{}, ARR{}, ARR{}},
		{`"12ab3"`, `c => c >= '0' && c <= '9'`, "ab", "ab3", "12ab", "12", "ab3"},
		{`"éabé"`, `(i, c) => i == 0 || i == 3`, "ab", "abé", "éab", "é", "abé"},
		{`"€€x😀"`, `c => !c.is_ascii()`, "x", "x😀", "€€x", "€€", "x😀"},
		{`"ab"`, `c => false`, "ab", "ab", "ab", "", "ab"},
		{`"ab"`, `c => true`, "", "", "", "ab", ""},
		{`""`, `c => true`, "", "", "", "", ""},
		{`u"12ab3"`, `c => c >= '0' && c <= '9'`, []rune("ab"), []rune("ab3"), []rune("12ab"), []rune("12"), []rune("ab3")},
		{`u"éabé"`, `(i, c) => i == 0 || i == 3`, []rune("ab"), []rune("abé"), []rune("éab"), []rune("é"), []rune("abé")},
		{`u""`, `c => true`, []rune(""), []rune(""), []rune(""), []rune(""), []rune("")},
		{`bytes("12ab3")`, `b => b >= b'0' && b <= b'9'`, []byte("ab"), []byte("ab3"), []byte("12ab"), []byte("12"), []byte("ab3")},
		{`bytes("abcd")`, `(i, b) => i == 0 || i == 3`, []byte("bc"), []byte("bcd"), []byte("abc"), []byte("a"), []byte("bcd")},
		{`bytes("éa")`, `b => b > 127`, []byte("a"), []byte("a"), []byte("éa"), []byte("é"), []byte("a")},
		{`bytes("")`, `b => true`, []byte(""), []byte(""), []byte(""), []byte(""), []byte("")},
	} {
		expectRun(t, `out = `+r.x+`.trim_if(`+r.f+`)`, nil, r.trim)
		expectRun(t, `out = `+r.x+`.trim_start_if(`+r.f+`)`, nil, r.start)
		expectRun(t, `out = `+r.x+`.trim_end_if(`+r.f+`)`, nil, r.end)
		expectRun(t, `out = `+r.x+`.take_while(`+r.f+`)`, nil, r.take)
		expectRun(t, `out = `+r.x+`.drop_while(`+r.f+`)`, nil, r.drop)
		expectRun(t, `x := `+r.x+`; f := `+r.f+`; out = x.take_while(f).concat(x.drop_while(f)) == x`, nil, true)
		expectRun(t, `x := `+r.x+`; f := `+r.f+`; out = x.drop_while(f) == x.trim_start_if(f)`, nil, true)
		if !strings.HasPrefix(r.x, `"`) && !strings.HasPrefix(r.x, `u""`) && r.x != `u"12ab3"` && r.x != `u"éabé"` {
			// the _in_place twins mutate the shared body and answer the receiver
			for _, m := range []struct {
				name string
				want any
			}{{"trim_if_in_place", r.trim}, {"trim_start_if_in_place", r.start}, {"trim_end_if_in_place", r.end}} {
				expectRun(t, `a := `+r.x+`; b := a; c := a.`+m.name+`(`+r.f+`); out = [b, c]`, nil, ARR{m.want, m.want})
			}
		}
	}
	for _, x := range []string{`runes("12ab3")`} {
		expectRun(t, `a := `+x+`; b := a; a.trim_if_in_place(c => c >= '0' && c <= '9'); out = b`, nil, []rune("ab"))
		expectRun(t, `a := `+x+`; a.trim_start_if_in_place(c => c >= '0' && c <= '9'); out = a`, nil, []rune("ab3"))
		expectRun(t, `a := `+x+`; a.trim_end_if_in_place(c => c >= '0' && c <= '9'); out = a`, nil, []rune("12ab"))
	}
	// the index of the trailing run is the position in the receiver, and the trailing run stops at the leading one
	expectRun(t, `seen := []; [7, 8, 9].trim_end_if((i, e) => { seen.push_in_place(i); return e > 7 }); out = seen`, nil, ARR{2, 1, 0})
	expectRun(t, `seen := []; "abc".trim_end_if((i, e) => { seen.push_in_place(i); return true }); out = seen`, nil, ARR{2, 1, 0})
	expectRun(t, `seen := []; "a€😀".trim_end_if((i, e) => { seen.push_in_place(i); return e != 'a' }); out = seen`, nil, ARR{2, 1, 0})
	expectRun(t, `seen := []; [1, 1].trim_if((i, e) => { seen.push_in_place(i); return true }); out = seen`, nil, ARR{0, 1})
	expectRun(t, `seen := []; bytes("ab").trim_if((i, e) => { seen.push_in_place(i); return i == 0 }); out = seen`, nil, ARR{0, 1, 1})
	// an undecodable octet is one symbol, its escape
	expectRun(t, `out = "\xff\xfeab\xff".trim_if(c => !c.is_utf8())`, nil, "ab")
	expectRun(t, `out = "\xffab".take_while(c => !c.is_utf8())`, nil, "\xff")
	expectRun(t, `out = "a b".trim_if(c => c.is_space())`, nil, "a b")
	expectRun(t, `out = " \t a b \n".trim_if(c => c.is_space())`, nil, "a b")
	// frozen and literal receivers: the copying forms work, the twins raise not_mutable — whatever the argument
	expectRun(t, `out = [[0, 1].freeze().trim_if(e => e == 0), u"01".trim_if(c => c == '0'), b"01".take_while(c => c == '0')]`, nil, ARR{ARR{1}, []rune("1"), []byte("0")})
	for _, x := range []string{`[1].freeze()`, `u"a"`, `bytes("a").freeze()`, `b"a"`} {
		for _, m := range []string{"trim_if_in_place", "trim_start_if_in_place", "trim_end_if_in_place"} {
			expectError(t, `x := `+x+`; x.`+m+`(e => true)`, nil, "not_mutable: ("+m+")")
			expectError(t, `x := `+x+`; x.`+m+`(3)`, nil, "not_mutable") // the frozen receiver first
		}
		for _, m := range []string{"trim_in_place", "trim_start_in_place", "trim_end_in_place", "replace_in_place"} {
			expectError(t, `x := `+x+`; x.`+m+`(e => true, 'a')`, nil, "not_mutable: ("+m+")") // a function too
		}
	}
	// a test that raises midway leaves an _in_place receiver untouched, as keep_if_in_place does
	const try = `try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
`
	for _, c := range []struct {
		x, f string
		want any
	}{
		{`[0, 0, 1, 0]`, `e => 1 / e > 0`, ARR{0, 0, 1, 0}},
		{`runes("aab")`, `c => c == 'a' || 1 / 0`, []rune("aab")},
		{`bytes("aab")`, `c => c == b'a' || 1 / 0`, []byte("aab")},
	} {
		for _, m := range []string{"trim_if_in_place", "trim_start_if_in_place", "trim_end_if_in_place", "keep_if_in_place"} {
			expectRun(t, try+`x := `+c.x+`; e := try(func() { return x.`+m+`(`+c.f+`) }); out = [is_error(e), x]`, nil, ARR{true, c.want})
		}
	}

	// the raising cells: a non-function, the wrong form, the wrong count — on an empty receiver too
	forms := []string{"trim_if", "trim_start_if", "trim_end_if", "take_while", "drop_while"}
	twins := []string{"trim_if_in_place", "trim_start_if_in_place", "trim_end_if_in_place"}
	for _, x := range []string{`[1]`, `[]`, `"a"`, `""`, `runes("a")`, `runes("")`, `bytes("a")`, `bytes("")`} {
		ms := forms
		if x[0] != '"' {
			ms = append(slices.Clone(forms), twins...)
		}
		for _, m := range ms {
			expectError(t, `out = `+x+`.`+m+`(3)`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
			expectError(t, `out = `+x+`.`+m+`('a')`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got rune")
			expectError(t, `out = `+x+`.`+m+`(func() { return true })`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
			expectError(t, `out = `+x+`.`+m+`(func(a, b, c) { return true })`, nil, "invalid_argument_type: ("+m+") argument first expects type f/1 or f/2")
			expectError(t, `out = `+x+`.`+m+`()`, nil, "wrong_num_arguments: ("+m+") expected (pred), got 0 arguments")
			expectError(t, `out = `+x+`.`+m+`(e => true, e => true)`, nil, "wrong_num_arguments: ("+m+") expected (pred), got 2 arguments")
		}
		// the value forms refuse a function at the argument, naming the test form — an empty receiver too
		valueForms := map[string]string{"trim": "trim_if", "trim_start": "trim_start_if", "trim_end": "trim_end_if"}
		if x[0] != '"' {
			valueForms["trim_in_place"] = "trim_if_in_place"
			valueForms["trim_start_in_place"] = "trim_start_if_in_place"
			valueForms["trim_end_in_place"] = "trim_end_if_in_place"
		}
		for m, test := range valueForms {
			want := "invalid_argument_type: (" + m + ") argument expects type a value to match (a function is a test: use " + test + "), got <compiled-function:"
			expectError(t, `f := e => true; out = `+x+`.`+m+`(f)`, nil, want)
			expectError(t, `f := e => true; out = `+x+`.`+m+`('a', f)`, nil, want)
		}
	}
	// no _in_place twin for take_while / drop_while (trim_start_if_in_place is the mutating drop), none on string
	for _, m := range []string{"take_while_in_place", "drop_while_in_place"} {
		expectError(t, `x := [1]; x.`+m+`(e => true)`, nil, "invalid_method")
	}
	expectError(t, `"a".trim_if_in_place(e => true)`, nil, "invalid_method")
	for _, m := range append(slices.Clone(forms), twins...) {
		expectError(t, `range(0, 3).`+m+`(e => true)`, nil, "invalid_method")
		expectError(t, `dict({a: 1}).`+m+`(e => true)`, nil, "invalid_method")
	}
}

// TestReplaceIf pins replace_if (+ _in_place on array, runes, bytes): every element that passes is replaced
// by new, which is read as replace reads it on that type — one element on an array, a symbol or a piece of text on
// text — and the value form replace refuses a function as old, naming replace_if.
func TestReplaceIf(t *testing.T) {
	expectRun(t, `out = [1, 2, 3, 4].replace_if(x => x % 2 == 0, 0)`, nil, ARR{1, 0, 3, 0})
	expectRun(t, `out = [1, 2, 3].replace_if((i, x) => i > 0, [9])`, nil, ARR{1, ARR{9}, ARR{9}}) // new is one element
	expectRun(t, `f := x => x; out = [1, 2].replace_if(x => x == 2, f)[1] == f`, nil, true)       // a function as new
	expectRun(t, `out = [].replace_if(x => true, 0)`, nil, ARR{})
	expectRun(t, `out = [1, 2].replace_if(x => false, 0)`, nil, ARR{1, 2})
	expectRun(t, `out = [1, 2].replace_if(x => true, undefined)`, nil, ARR{core.Undefined, core.Undefined})
	expectRun(t, `out = "a1b22".replace_if(c => c >= '0' && c <= '9', '#')`, nil, "a#b##")
	expectRun(t, `out = "a1b".replace_if(c => c == '1', "--")`, nil, "a--b")
	expectRun(t, `out = "a1b".replace_if(c => c == '1', "")`, nil, "ab")
	expectRun(t, `out = "a1b".replace_if(c => c == '1', 98)`, nil, "abb")   // an int code point is one symbol
	expectRun(t, `out = "a1b".replace_if(c => c == '1', b'x')`, nil, "axb") // a byte is its octet
	expectRun(t, `out = "héllo".replace_if(c => !c.is_ascii(), "e")`, nil, "hello")
	expectRun(t, `out = "é€😀".replace_if((i, c) => i == 1, 'x')`, nil, "éx😀")
	expectRun(t, `out = "a\xffb".replace_if(c => !c.is_utf8(), '?')`, nil, "a?b")
	expectRun(t, `out = "".replace_if(c => true, "x")`, nil, "")
	expectRun(t, `out = "ab".replace_if(c => true, bytes("\xe2\x82\xa9"))`, nil, "₩₩")
	// a string is its octets: escapes whose octets meet read as the symbol they spell, as with replace
	expectRun(t, `s := bytes([0xE2, 0x82, 0x41]).string(); out = s.replace_if(c => c == 'A', bytes([0xA9])).len()`, nil, 1)
	expectRun(t, `out = u"a1b".replace_if(c => c == '1', "xy")`, nil, []rune("axyb"))
	expectRun(t, `out = u"ab".replace_if((i, c) => i == 0, 'z')`, nil, []rune("zb"))
	expectRun(t, `out = bytes("a1b2").replace_if(b => b >= b'0' && b <= b'9', b'#')`, nil, []byte("a#b#"))
	expectRun(t, `out = bytes("ab").replace_if(b => b == b'a', 'é')`, nil, []byte("éb")) // a rune is its octets
	expectRun(t, `out = bytes("ab").replace_if((i, b) => i == 1, "xy")`, nil, []byte("axy"))
	// the twins mutate the shared body and answer the receiver
	expectRun(t, `a := [1, 2]; b := a; c := a.replace_if_in_place(x => x == 2, 0); out = [b, c]`, nil, ARR{ARR{1, 0}, ARR{1, 0}})
	expectRun(t, `a := runes("a1"); b := a; a.replace_if_in_place(c => c == '1', "xy"); out = b`, nil, []rune("axy"))
	expectRun(t, `a := bytes("a1"); b := a; a.replace_if_in_place(c => c == b'1', b'#'); out = b`, nil, []byte("a#"))
	// the twins agree with the copying forms
	expectRun(t, `a := [1, 2, 3]; out = a.replace_if(x => x > 1, 0) == a.copy().replace_if_in_place(x => x > 1, 0)`, nil, true)
	// frozen and literal receivers: copying works, the twin raises not_mutable whatever the arguments
	expectRun(t, `out = [u"a1".replace_if(c => c == '1', '2'), b"a1".replace_if(c => c == b'1', b'2')]`, nil, ARR{[]rune("a2"), []byte("a2")})
	for _, x := range []string{`[1].freeze()`, `u"a"`, `bytes("a").freeze()`} {
		expectError(t, `x := `+x+`; x.replace_if_in_place(e => true, 'b')`, nil, "not_mutable: (replace_if_in_place)")
		expectError(t, `x := `+x+`; x.replace_if_in_place(3, ['b'])`, nil, "not_mutable")
	}
	expectError(t, `"a".replace_if_in_place(e => true, 'b')`, nil, "invalid_method")
	// a test that raises midway leaves the receiver untouched
	const try = `try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
`
	expectRun(t, try+`x := [1, 0]; e := try(func() { return x.replace_if_in_place(v => 1 / v > 0, 9) }); out = [is_error(e), x]`, nil, ARR{true, ARR{1, 0}})
	expectRun(t, try+`x := runes("ab"); e := try(func() { return x.replace_if_in_place(c => c == 'a' || 1 / 0, 'z') }); out = [is_error(e), x]`, nil, ARR{true, []rune("ab")})
	expectRun(t, try+`x := bytes("ab"); e := try(func() { return x.replace_if_in_place(c => c == b'a' || 1 / 0, 'z') }); out = [is_error(e), x]`, nil, ARR{true, []byte("ab")})

	// the raising cells — on an empty receiver too
	for _, x := range []string{`[1]`, `[]`, `"a"`, `""`, `runes("a")`, `runes("")`, `bytes("a")`, `bytes("")`} {
		ms := []string{"replace_if"}
		if x[0] != '"' {
			ms = append(ms, "replace_if_in_place")
		}
		for _, m := range ms {
			expectError(t, `out = `+x+`.`+m+`(3, 'a')`, nil, "invalid_argument_type: ("+m+") argument first expects type function, got int")
			expectError(t, `out = `+x+`.`+m+`(func() { return true }, 'a')`, nil, "f/1 or f/2")
			expectError(t, `out = `+x+`.`+m+`(func(a, b, c) { return true }, 'a')`, nil, "f/1 or f/2")
			expectError(t, `out = `+x+`.`+m+`(e => true)`, nil, "wrong_num_arguments: ("+m+") expected (pred, new), got 1 argument")
			expectError(t, `out = `+x+`.`+m+`()`, nil, "wrong_num_arguments")
			expectError(t, `out = `+x+`.`+m+`(e => true, 'a', 'b')`, nil, "wrong_num_arguments: ("+m+") expected (pred, new), got 3 arguments")
			if x[0] != '[' {
				// new on text is text content: an array is one value too many, a function no text
				expectError(t, `out = `+x+`.`+m+`(e => true, ['a'])`, nil, "got array — a member never unpacks an array: pass one value")
				expectError(t, `out = `+x+`.`+m+`(e => true, e => e)`, nil, "invalid_argument_type: ("+m+") argument expects type text content")
				expectError(t, `out = `+x+`.`+m+`(e => true, 1.5)`, nil, "invalid_argument_type")
			}
		}
		// the value form: a function as old raises at the argument, naming the test form
		vs := map[string]string{"replace": "replace_if"}
		if x[0] != '"' {
			vs["replace_in_place"] = "replace_if_in_place"
		}
		for m, test := range vs {
			expectError(t, `f := e => true; out = `+x+`.`+m+`(f, 'a')`, nil, "invalid_argument_type: ("+m+") argument expects type a value to match (a function is a test: use "+test+"), got <compiled-function:")
		}
	}
	expectError(t, `range(0, 2).replace_if(e => true, 0)`, nil, "invalid_method")
	expectError(t, `dict({a: 1}).replace_if(e => true, 0)`, nil, "invalid_method")
}

// TestSeparate pins separate / separate_if: two piles in one pass, [passing, rest], each in the receiver's
// type and in the original order. separate reads its arguments exactly as keep does, so x.separate(a, b) is
// [x.keep(a, b), x.remove(a, b)] on every type, and x.separate_if(f) is [x.keep_if(f), x.remove_if(f)].
func TestSeparate(t *testing.T) {
	expectRun(t, `out = [1, 2, 1, 3].separate(1)`, nil, ARR{ARR{1, 1}, ARR{2, 3}})
	expectRun(t, `out = [1, 2, 3, 4].separate(2, 4)`, nil, ARR{ARR{2, 4}, ARR{1, 3}})
	expectRun(t, `out = [[1], 2, [1]].separate([1])`, nil, ARR{ARR{ARR{1}, ARR{1}}, ARR{2}})
	expectRun(t, `out = [1, 2].separate(9)`, nil, ARR{ARR{}, ARR{1, 2}})
	expectRun(t, `out = [].separate(1)`, nil, ARR{ARR{}, ARR{}})
	expectRun(t, `out = [1, 2, 3, 4].separate_if(x => x % 2 == 0)`, nil, ARR{ARR{2, 4}, ARR{1, 3}})
	expectRun(t, `out = [5, 6, 7].separate_if((i, x) => i != 1)`, nil, ARR{ARR{5, 7}, ARR{6}})
	expectRun(t, `out = [].separate_if(x => true)`, nil, ARR{ARR{}, ARR{}})
	expectRun(t, `out = "banana".separate('a')`, nil, ARR{"aaa", "bnn"})
	expectRun(t, `out = "banana".separate("an")`, nil, ARR{"anan", "ba"})
	expectRun(t, `out = "a-b_c".separate('-', '_')`, nil, ARR{"-_", "abc"})
	expectRun(t, `out = "héllo".separate_if(c => c.is_ascii())`, nil, ARR{"hllo", "é"})
	expectRun(t, `out = "a\xffb".separate_if(c => c.is_utf8())`, nil, ARR{"ab", "\xff"})
	expectRun(t, `out = "".separate_if(c => true)`, nil, ARR{"", ""})
	expectRun(t, `out = u"banana".separate("an")`, nil, ARR{[]rune("anan"), []rune("ba")})
	expectRun(t, `out = u"a1b2".separate_if((i, c) => i % 2 == 1)`, nil, ARR{[]rune("12"), []rune("ab")})
	expectRun(t, `out = bytes("abcab").separate("ab")`, nil, ARR{[]byte("abab"), []byte("c")})
	expectRun(t, `out = bytes("héé").separate('é')`, nil, ARR{[]byte("éé"), []byte("h")}) // a rune is its octets
	expectRun(t, `out = bytes("a1b2").separate_if(b => b >= b'0' && b <= b'9')`, nil, ARR{[]byte("12"), []byte("ab")})
	expectRun(t, `out = bytes("").separate(b'a')`, nil, ARR{[]byte(""), []byte("")})
	// destructuring the two piles
	expectRun(t, `evens, odds := [1, 2, 3, 4].separate_if(x => x % 2 == 0); out = [evens, odds]`, nil, ARR{ARR{2, 4}, ARR{1, 3}})
	// frozen and literal receivers; the piles are new, mutable values
	expectRun(t, `p := [1, 2].freeze().separate(1); p[0].push_in_place(9); out = p`, nil, ARR{ARR{1, 9}, ARR{2}})
	expectRun(t, `p := u"ab".separate('a'); p[1].push_in_place('c'); out = p`, nil, ARR{[]rune("a"), []rune("bc")})
	expectRun(t, `x := [1, 2]; p := x.separate_if(e => e == 1); p[0][0] = 9; out = x`, nil, ARR{1, 2})
	// one call per element
	expectRun(t, `n := 0; [1, 2, 3].separate_if(x => { n++; return x > 1 }); out = n`, nil, 3)

	// the identities, on every type
	for _, c := range []struct{ x, args string }{
		{`[1, 2, 1, [1], 3]`, `1`}, {`[1, 2, 1, [1], 3]`, `1, [1]`}, {`[1, 2]`, `9`}, {`[]`, `1`}, {`["a", "ab"]`, `"ab"`},
		{`"banana"`, `'a'`}, {`"banana"`, `"an"`}, {`"banana"`, `"na", "b"`}, {`"héllo"`, `'é'`}, {`""`, `'a'`}, {`"a\xffb"`, `b'\xff'`},
		{`u"banana"`, `"an"`}, {`u"banana"`, `'a', 'b'`}, {`u"héllo"`, `"él"`},
		{`bytes("banana")`, `"an"`}, {`bytes("banana")`, `b'a', 98`}, {`bytes("héllo")`, `'é'`},
	} {
		expectRun(t, `x := `+c.x+`; out = x.separate(`+c.args+`) == [x.keep(`+c.args+`), x.remove(`+c.args+`)]`, nil, true)
	}
	for _, x := range []string{`[1, 2, 3, 4]`, `"héllo1"`, `u"héllo1"`, `bytes("héllo1")`, `[]`, `""`} {
		for _, f := range []string{`e => e == 'l' || e == 2`, `(i, e) => i % 3 == 0`} {
			expectRun(t, `x := `+x+`; f := `+f+`; out = x.separate_if(f) == [x.keep_if(f), x.remove_if(f)]`, nil, true)
		}
	}

	// the raising cells — on an empty receiver too
	for _, x := range []string{`[1]`, `[]`, `"a"`, `""`, `u"a"`, `u""`, `bytes("a")`, `bytes("")`} {
		expectError(t, `out = `+x+`.separate()`, nil, "wrong_num_arguments: (separate) expected (x, ...more), got 0 arguments")
		expectError(t, `f := e => true; out = `+x+`.separate(f)`, nil, "invalid_argument_type: (separate) argument expects type a value to match (a function is a test: use separate_if), got <compiled-function:f/1>")
		expectError(t, `f := e => true; out = `+x+`.separate('a', f)`, nil, "(a function is a test: use separate_if)")
		expectError(t, `out = `+x+`.separate_if(3)`, nil, "invalid_argument_type: (separate_if) argument first expects type function, got int")
		expectError(t, `out = `+x+`.separate_if(func() { return true })`, nil, "f/1 or f/2")
		expectError(t, `out = `+x+`.separate_if(func(a, b, c) { return true })`, nil, "f/1 or f/2")
		expectError(t, `out = `+x+`.separate_if()`, nil, "wrong_num_arguments: (separate_if) expected (pred), got 0 arguments")
		expectError(t, `out = `+x+`.separate_if(e => true, e => true)`, nil, "wrong_num_arguments")
		if x[0] != '[' {
			// on text an array is spread at the call, as for keep; a mixed set raises
			expectError(t, `out = `+x+`.separate(['a'])`, nil, "got array — to pass several, spread it: s.separate(xs...)")
			expectError(t, `out = `+x+`.separate('a', "bc")`, nil, "HOMOGENEOUS")
		}
	}
	expectRun(t, `out = "ab".separate(['a', 'b']...)`, nil, ARR{"ab", ""})
	expectError(t, `out = [1].separate_if(x => 1 / 0)`, nil, "division_by_zero")
	// no _in_place twins; not on range or dict
	for _, x := range []string{`[1]`, `runes("a")`, `bytes("a")`} {
		expectError(t, `x := `+x+`; x.separate_in_place(1)`, nil, "invalid_method")
		expectError(t, `x := `+x+`; x.separate_if_in_place(e => true)`, nil, "invalid_method")
	}
	expectError(t, `range(0, 3).separate(1)`, nil, "invalid_method")
	expectError(t, `dict({a: 1}).separate_if(k => true)`, nil, "invalid_method")
	expectError(t, `dict({a: 1}).separate("a")`, nil, "invalid_method")
}

// TestContextualDefaults pins the contextual defaults: only trim (and its twins), split and the pad fill have a default
// argument; every value form of the match family requires its argument on every type that has it, refused by the
// dispatcher's count check. The array default of trim is undefined alone; the text default stays the blank set.
func TestContextualDefaults(t *testing.T) {
	required := map[string][]string{
		`[1, 2]`:       {"keep", "remove", "count", "contains", "contains_only", "index", "index_last", "keep_in_place", "remove_in_place"},
		`"ab"`:         {"keep", "remove", "count", "contains", "contains_only", "index", "index_last"},
		`u"ab".copy()`: {"keep", "remove", "count", "contains", "contains_only", "index", "index_last", "keep_in_place", "remove_in_place"},
		`bytes("ab")`:  {"keep", "remove", "count", "contains", "contains_only", "index", "index_last", "keep_in_place", "remove_in_place"},
		`range(0, 3)`:  {"count", "contains", "contains_only", "index", "index_last"},
		`dict({a: 1})`: {"keep", "remove", "count", "contains", "contains_only", "keep_in_place", "remove_in_place"},
	}
	for x, ms := range required {
		for _, m := range ms {
			tpl := "(x, ...more)"
			if m == "index" || m == "index_last" {
				tpl = "(x[, default])"
			}
			expectError(t, `out = `+x+`.`+m+`()`, nil, "wrong_num_arguments: ("+m+") expected "+tpl+", got 0 arguments")
			// on an empty receiver too, and through a bound member
			expectError(t, `f := `+x+`.`+m+`; out = f()`, nil, "wrong_num_arguments")
		}
	}
	for _, x := range []string{`[]`, `""`, `u"".copy()`, `bytes("")`, `range(0, 0)`, `dict()`} {
		expectError(t, `out = `+x+`.count()`, nil, "wrong_num_arguments")
		expectError(t, `out = `+x+`.contains()`, nil, "wrong_num_arguments")
	}
	for _, m := range []string{"index", "index_last"} {
		expectError(t, `out = [1].`+m+`(1, 2, 3)`, nil, "wrong_num_arguments: ("+m+") expected (x[, default]), got 3 arguments")
	}
	// a test is spelled explicitly, with the _if form
	expectRun(t, `out = [1, 0, undefined, "", [], false, 2].keep_if(is_true)`, nil, ARR{1, 2})
	expectRun(t, `out = [1, 0, undefined, "", 2].count_if(is_true)`, nil, 2)
	expectRun(t, `out = [0, undefined, "", 7, 0].index_if(is_true)`, nil, 3)
	expectRun(t, `out = " a\tb\n".remove_if(c => c.is_space())`, nil, "ab")
	expectRun(t, `out = u" a b ".remove_if(c => c.is_space())`, nil, []rune("ab"))
	expectRun(t, `out = bytes(" a b ").remove_if(c => c.is_space())`, nil, []byte("ab"))

	// array trim: the default set is undefined alone — 0, false, "", [] are data
	const blanks = `[undefined, 0, false, "", [], 5, [], "", false, 0, undefined]`
	inner := ARR{0, false, "", ARR{}, 5, ARR{}, "", false, 0}
	expectRun(t, `out = `+blanks+`.trim()`, nil, inner)
	expectRun(t, `out = `+blanks+`.trim_start()`, nil, append(inner[:len(inner):len(inner)], core.Undefined))
	expectRun(t, `out = `+blanks+`.trim_end()`, nil, append(ARR{core.Undefined}, inner...))
	expectRun(t, `a := `+blanks+`; b := a; a.trim_in_place(); out = b`, nil, inner)
	expectRun(t, `a := `+blanks+`; a.trim_start_in_place(); out = a`, nil, append(inner[:len(inner):len(inner)], core.Undefined))
	expectRun(t, `a := `+blanks+`; a.trim_end_in_place(); out = a`, nil, append(ARR{core.Undefined}, inner...))
	expectRun(t, `out = [0, 5, 0].trim()`, nil, ARR{0, 5, 0})
	expectRun(t, `out = [undefined, 5, undefined].trim()`, nil, ARR{5})
	expectRun(t, `out = [undefined, undefined].trim()`, nil, ARR{})
	expectRun(t, `out = [0, 5, 0].trim(0)`, nil, ARR{5})
	expectRun(t, `out = [0, false, 5].trim_start(0, false)`, nil, ARR{5})
	expectRun(t, `out = [1].pad_end(3)`, nil, ARR{1, core.Undefined, core.Undefined}) // the inverse: the pad fill
	expectError(t, `[undefined].freeze().trim_in_place()`, nil, "not_mutable")

	// text trim / split keep the blank set: whitespace ∪ NUL
	expectRun(t, `out = "\x00 a \t\x00".trim()`, nil, "a")
	expectRun(t, `out = u"\u00a0a\u00a0".trim()`, nil, []rune("a"))
	expectRun(t, `out = bytes("\x00 a\n").trim()`, nil, []byte("a"))
	expectRun(t, `out = " a  b ".split()`, nil, ARR{"a", "b"})
	expectRun(t, `out = "ab".pad_start(4)`, nil, "  ab")
}

// TestIsSpace pins is_space: rune — the Unicode White_Space property; byte — ASCII whitespace; NUL is
// a space on neither; the sequences have no such member. Apart from NUL it agrees with the text default of trim().
func TestIsSpace(t *testing.T) {
	for _, c := range []string{`' '`, `'\t'`, `'\n'`, `'\v'`, `'\f'`, `'\r'`, `'\u0085'`, `'\u00a0'`, `'\u2003'`, `'\u2028'`, `'\u3000'`} {
		expectRun(t, `out = `+c+`.is_space()`, nil, true)
	}
	for _, c := range []string{`'\x00'`, `'a'`, `'_'`, `'\u200b'`, `'\udca0'`} {
		expectRun(t, `out = `+c+`.is_space()`, nil, false)
	}
	// the absolute values of the Unicode White_Space property (not the tautological agreement with trim below)
	for _, r := range []rune{0x1680, 0x2000, 0x2001, 0x2002, 0x2003, 0x2004, 0x2005, 0x2006, 0x2007, 0x2008, 0x2009, 0x200A, 0x2029, 0x202F, 0x205F} {
		expectRun(t, fmt.Sprintf(`out = '\u%04x'.is_space()`, r), nil, true)
	}
	for _, r := range []rune{0xFEFF, 0x1C, 0x1D, 0x1E, 0x1F} {
		expectRun(t, fmt.Sprintf(`out = '\u%04x'.is_space()`, r), nil, false)
	}
	for _, c := range []string{`b' '`, `b'\t'`, `b'\n'`, `b'\v'`, `b'\f'`, `b'\r'`} {
		expectRun(t, `out = `+c+`.is_space()`, nil, true)
	}
	for _, c := range []string{`byte(0)`, `b'a'`, `byte(0x85)`, `byte(0xa0)`, `byte(0xff)`} {
		expectRun(t, `out = `+c+`.is_space()`, nil, false)
	}
	expectError(t, `' '.is_space(1)`, nil, "wrong_num_arguments: (is_space) expected (), got 1 argument")
	expectError(t, `b' '.is_space(1)`, nil, "wrong_num_arguments")
	for _, x := range []string{`" "`, `u" "`, `bytes(" ")`, `[' ']`} {
		expectError(t, `out = `+x+`.is_space()`, nil, "invalid_method")
	}
	// is_space and the text blank set agree on every symbol but NUL
	expectRun(t, `
out = []
for c in "\x00 \t\n\v\f\r\u0085\u00a0\u1680\u2000\u200a\u2028\u2029\u202f\u205f\u3000\u200b\ufeffa".runes() {
	if ((c.string() + "x").trim_start() == "x") != (c.is_space() || c == '\x00') { out = out.push(c) }
}`, nil, ARR{})
	expectRun(t, `
out = []
for i in 0..256 {
	b := byte(i)
	if ((bytes([b]) + "x").trim_start() == bytes("x")) != (b.is_space() || i == 0) { out = out.push(i) }
}`, nil, ARR{})
}

// TestInOperatorReadings pins the `in` operator to contains' VALUE readings (on an array the operand is one
// element, an array included; on text an element or a run), with the member's full acceptance — an unacceptable operand RAISES, never answers a silent false —
// and a callable operand raises, because an operator operand is always a value (a test is the member's:
// contains_if(f) ≡ any(f)).
func TestInOperatorReadings(t *testing.T) {
	// same answers as the member
	expectRun(t, `out = 2 in [1, 2, 3]`, nil, true)
	expectRun(t, `out = [2, 3] in [1, 2, 3]`, nil, false)              // one element, absent: no run reading
	expectRun(t, `out = [2, 3] in [1, [2, 3]]`, nil, true)             // an array is one element
	expectRun(t, `out = range(2, 4) in [1, 2, 3]`, nil, false)         // a range is one element on an array
	expectRun(t, `out = range(2, 4).array() in [1, 2, 3]`, nil, false) // and so is the array it materializes
	expectRun(t, `out = [] in [1, 2]`, nil, false)                     // the empty array is one element
	expectRun(t, `out = undefined in [1, undefined]`, nil, true)       // an array can hold undefined
	expectRun(t, `out = "bc" in "abc"`, nil, true)
	expectRun(t, `out = b'a' in "abc"`, nil, true)     // an ASCII octet is a symbol
	expectRun(t, `out = 98 in bytes("ab")`, nil, true) // an in-range int is one octet
	expectRun(t, `out = u"bc" in bytes("abc")`, nil, true)
	expectRun(t, `out = 2 in range(1, 4)`, nil, true) // closed form, nothing materialized
	expectRun(t, `out = "a" in dict({a: 1})`, nil, true)
	expectRun(t, `out = "a" in {a: 1}`, nil, true)

	// unacceptable operands raise — the silent false is gone
	expectError(t, `1.5 in "abc"`, nil, "invalid_argument_type") // no fractional symbol
	expectError(t, `300 in bytes("ab")`, nil, "invalid_value")   // out of the octet range
	expectRun(t, `out = byte(200) in "abc"`, nil, false)         // a high octet is its escape: absent here
	expectRun(t, `out = byte(200) in "ab\xc8"`, nil, true)       // and present here, as bytes([200]) is
	expectError(t, `[1, 2] in range(0, 9)`, nil, "invalid_argument_type: (in) argument expects type int (the element type), got array — to pass several, spread it: r.contains(xs...)")
	expectError(t, `(1..2) in range(0, 9)`, nil, "not_implemented: (in) the piece reading on a range is deferred") // the docs' word
	expectError(t, `range(0, 9).contains(1..2)`, nil, "not_implemented: (contains) the piece reading on a range is deferred")
	expectError(t, `range(0, 9).index(1..2)`, nil, "not_implemented: (index) the piece reading on a range is deferred")
	expectError(t, `["a"] in "abc"`, nil, "invalid_argument_type: (in) argument expects type text content (symbols, octets, or text), got array — to pass several, spread it: s.contains(xs...)")
	expectError(t, `["a"] in u"abc"`, nil, "invalid_argument_type: (in) argument expects type text content (symbols, octets, or text), got array — to pass several, spread it: s.contains(xs...)")
	expectError(t, `[97] in bytes("abc")`, nil, "invalid_argument_type: (in) argument expects type text content (octets, symbols, or text), got array — to pass several, spread it: s.contains(xs...)")
	expectError(t, `["a"] in dict({a: 1})`, nil, "invalid_argument_type: (in) argument expects type a key (string), got array — to pass several, spread it: d.contains(xs...)")
	expectError(t, `dict({}) in dict({a: 1})`, nil, "not_implemented")   // the submap reading is deferred
	expectRun(t, `d := dict(); d[1.5] = "x"; out = 1.5 in d`, nil, true) // a float converts to its key
	expectError(t, `1 in 5`, nil, "invalid_binary_operator")             // no membership on a scalar
	expectError(t, `1 in undefined`, nil, "invalid_binary_operator")     // an absent container is an error, not false
	expectError(t, `"x" in time(0)`, nil, "invalid_binary_operator")

	// a callable operand raises: an operator operand is always a value
	expectError(t, `func(x){ return true } in [1, 2]`, nil, "an operator operand is always a value — a test is contains_if(f) / any(f)")
	expectError(t, `func(x){ return true } in "ab"`, nil, "an operator operand is always a value — a test is contains_if(f) / any(f)")
	expectError(t, `func(x){ return true } in u"ab"`, nil, "an operator operand is always a value — a test is contains_if(f) / any(f)")
	expectError(t, `func(x){ return true } in bytes("ab")`, nil, "an operator operand is always a value — a test is contains_if(f) / any(f)")
	expectError(t, `func(x){ return true } in range(0, 2)`, nil, "an operator operand is always a value — a test is contains_if(f) / any(f)")
	expectError(t, `func(x){ return true } in dict({a: 1})`, nil, "an operator operand is always a value — a test is contains_if(f) / any(f)")

	// operator ≡ member on the shared readings
	expectRun(t, `out = ([2, 3] in [1, 2, 3]) == [1, 2, 3].contains([2, 3])`, nil, true)
	expectRun(t, `out = ([2, 3] in [[2, 3]]) == [[2, 3]].contains([2, 3])`, nil, true)
	expectRun(t, `out = ("bc" in "abc") == "abc".contains("bc")`, nil, true)
	expectRun(t, `out = ("x" in dict({a: 1})) == dict({a: 1}).contains("x")`, nil, true)
}

// TestArgumentRoles pins the argument roles: one argument is one thing, several things are several arguments, and a
// member never unpacks a collection — the caller spreads it. On an array the VERB fixes the role: the element
// verbs read every argument as one element (an array included), the anchored sequence verbs read every argument
// as a run and refuse anything that is not an array. On text, a range and a dict an array argument raises, the
// message carrying the hint to spread.
func TestArgumentRoles(t *testing.T) {
	// array, element verbs: an array argument is one element; a set mixes arrays and scalars freely
	const rows = `rows := [[1, 2], [3, 4], [1, 2]]; `
	for _, c := range []struct {
		src  string
		want any
	}{
		{`out = rows.contains([1, 2])`, true},
		{`out = rows.contains([1, 3])`, false},
		{`out = rows.contains(9, [3, 4])`, true},
		{`out = rows.contains_only([1, 2], [3, 4])`, true},
		{`out = rows.contains_only([1, 2])`, false},
		{`out = rows.count([1, 2])`, 2},
		{`out = rows.count([1, 2], [3, 4])`, 3},
		{`out = rows.index([3, 4])`, 1},
		{`out = rows.index_last([1, 2])`, 2},
		{`out = rows.index([9], -1)`, -1},
		{`out = rows.keep([1, 2])`, ARR{ARR{1, 2}, ARR{1, 2}}},
		{`out = rows.remove([1, 2])`, ARR{ARR{3, 4}}},
		{`out = rows.remove([1, 2], [3, 4])`, ARR{}},
		{`a := rows.copy(); a.keep_in_place([3, 4]); out = a`, ARR{ARR{3, 4}}},
		{`a := rows.copy(); a.remove_in_place([3, 4]); out = a`, ARR{ARR{1, 2}, ARR{1, 2}}},
		{`out = rows.trim([1, 2])`, ARR{ARR{3, 4}}},
		{`out = rows.trim_start([1, 2])`, ARR{ARR{3, 4}, ARR{1, 2}}},
		{`out = rows.trim_end([1, 2])`, ARR{ARR{1, 2}, ARR{3, 4}}},
		{`a := rows.copy(); a.trim_in_place([1, 2]); out = a`, ARR{ARR{3, 4}}},
		{`a := rows.copy(); a.trim_start_in_place([1, 2]); out = a`, ARR{ARR{3, 4}, ARR{1, 2}}},
		{`a := rows.copy(); a.trim_end_in_place([1, 2]); out = a`, ARR{ARR{1, 2}, ARR{3, 4}}},
		{`out = rows.replace([1, 2], [0])`, ARR{ARR{0}, ARR{3, 4}, ARR{0}}},
		{`a := rows.copy(); a.replace_in_place([3, 4], 0); out = a`, ARR{ARR{1, 2}, 0, ARR{1, 2}}},
		{`out = rows.splice(1, 1, [5, 6], 7)`, ARR{ARR{1, 2}, ARR{5, 6}, 7, ARR{1, 2}}},
		{`a := rows.copy(); a.splice_in_place(0, 2, [0]); out = a`, ARR{ARR{0}, ARR{1, 2}}},
		// several things are several arguments; an array of them is spread at the call
		{`out = [1, 2, 3, 2, 3].remove([2, 3])`, ARR{1, 2, 3, 2, 3}},
		{`out = [1, 2, 3, 2, 3].remove(2, 3)`, ARR{1}},
		{`out = [1, 2, 3, 2, 3].remove([2, 3]...)`, ARR{1}},
		{`out = [1, 2].contains(1, [2])`, true},
		{`out = [1, 2].contains([1], [2])`, false},
		{`out = [1, 2].contains([1, 2]...)`, true},
		{`out = [1, 2, 1].count([1, 2]...)`, 3},
		{`out = [[], 1, []].trim([])`, ARR{1}},
		{`out = [1, 2].contains_only([1, 2])`, false},
		// the anchored members take runs; one element is the run [x]
		{`out = rows.has_prefix([[1, 2]])`, true},
		{`out = rows.has_prefix([1, 2])`, false},
		{`out = rows.has_suffix([[3, 4], [1, 2]])`, true},
		{`out = rows.remove_prefix([[1, 2], [3, 4]])`, ARR{ARR{1, 2}}},
		{`a := rows.copy(); a.remove_suffix_in_place([[1, 2]]); out = a`, ARR{ARR{1, 2}, ARR{3, 4}}},
		{`a := [1, 2, 3]; a.remove_prefix_in_place([1]); out = a`, ARR{2, 3}},
	} {
		expectRun(t, rows+c.src, nil, c.want)
	}
	// a function is never a value to match — on an empty receiver too — while a function can be an element that is
	// added (replace's new)
	expectError(t, `[].replace(func(x) { return x }, 0)`, nil, "invalid_argument_type: (replace) argument expects type a value to match (a function is a test: use replace_if)")
	expectError(t, `a := []; a.replace_in_place(func(x) { return x }, 0)`, nil, "invalid_argument_type: (replace_in_place)")
	expectRun(t, `f := func(x) { return x }; a := [1, 2, 1]; a.replace_in_place(1, f); out = [a.map(type_name), a[0] == f]`, nil, ARR{ARR{"function", "int", "function"}, true})
	expectRun(t, `f := func(x) { return x }; out = [1, 2].replace(2, f)[1] == f`, nil, true)
	// element equality is deep, through records, dicts, undefined and nested functions, in every match member
	for _, c := range []struct {
		src  string
		want any
	}{
		{`out = [[{a: [1, [2]]}]].contains([{a: [1, [2]]}])`, true},
		{`out = [[{a: [1, [2]]}]].contains([{a: [1, [3]]}])`, false},
		{`out = [[dict({a: [1, [2]]})]].contains([dict({a: [1, [2]]})])`, true},
		{`out = [{a: 1}].contains(dict({a: 1}))`, true}, // a record and a dict with the same entries are equal
		{`out = [[undefined]].contains([undefined])`, true},
		{`out = [[undefined], [1]].keep([undefined])`, ARR{ARR{core.Undefined}}},
		{`f := func(x) { return x }; out = [[f]].contains([f])`, true},
		{`f := func(x) { return x }; g := func(x) { return x }; out = [[f]].contains([g])`, false},
		{`f := func(x) { return x }; out = [[f], [1]].index([f])`, 0},
		{`f := func(x) { return x }; out = [[1], [f]].index_last([f])`, 1},
		{`f := func(x) { return x }; out = [[f], [1], [f]].count([f])`, 2},
		{`f := func(x) { return x }; out = [[f], [1], [f]].remove([f])`, ARR{ARR{1}}},
		{`f := func(x) { return x }; out = [{a: [f]}].contains({a: [f]})`, true},
		{`f := func(x) { return x }; out = [[f], [1]].contains_only([f], [1])`, true},
		// the empty array is one element like any other
		{`out = [[], 1, []].count([])`, 2},
		{`out = [[], 1, []].keep([])`, ARR{ARR{}, ARR{}}},
		{`out = [[], 1, []].remove([])`, ARR{1}},
		{`out = [1, 2].count([])`, 0},
		{`out = [1, 2].keep([])`, ARR{}},
		{`out = [1, 2].remove([])`, ARR{1, 2}},
		{`a := [[], 1]; a.remove_in_place([]); out = a`, ARR{1}},
		{`a := [[], 1]; a.keep_in_place([]); out = a`, ARR{ARR{}}},
	} {
		expectRun(t, c.src, nil, c.want)
	}

	// a function is never a value to match on an array, wherever an element verb matches
	for _, m := range []string{"contains", "contains_only", "count", "keep", "remove", "index", "index_last", "keep_in_place", "remove_in_place"} {
		expectError(t, `a := [1]; a.`+m+`(x => true)`, nil, "invalid_argument_type: ("+m+") argument expects type a value to match (a function is a test")
	}
	for _, m := range []string{"trim", "trim_start", "trim_end", "trim_in_place", "trim_start_in_place", "trim_end_in_place", "separate"} {
		expectError(t, `a := [1]; a.`+m+`(x => true)`, nil, "invalid_argument_type: ("+m+") argument expects type a value to match (a function is a test")
	}

	// text, range, dict: an array argument raises, the message naming the member and the spread
	type refusal struct{ kind, call string }
	text := refusal{"text content (symbols, octets, or text)", "s"}
	octets := refusal{"text content (octets, symbols, or text)", "s"}
	variadic := map[string][]string{
		`"abc"`:        {"contains", "contains_only", "count", "keep", "remove", "separate", "split", "split_once", "has_prefix", "has_suffix", "remove_prefix", "remove_suffix"},
		`runes("abc")`: {"contains", "contains_only", "count", "keep", "remove", "separate", "split", "split_once", "has_prefix", "has_suffix", "remove_prefix", "remove_suffix", "keep_in_place", "remove_in_place", "remove_prefix_in_place", "remove_suffix_in_place"},
		`bytes("abc")`: {"contains", "contains_only", "count", "keep", "remove", "separate", "split", "split_once", "has_prefix", "has_suffix", "remove_prefix", "remove_suffix", "keep_in_place", "remove_in_place", "remove_prefix_in_place", "remove_suffix_in_place"},
		`range(0, 3)`:  {"contains", "contains_only", "count"},
		`dict({a: 1})`: {"contains", "contains_only", "count", "keep", "remove", "keep_in_place", "remove_in_place"},
	}
	kinds := map[string]refusal{
		`"abc"`: text, `runes("abc")`: text, `bytes("abc")`: octets,
		`range(0, 3)`:  {"int (the element type)", "r"},
		`dict({a: 1})`: {"a key (string)", "d"},
	}
	for recv, ms := range variadic {
		k := kinds[recv]
		for _, m := range ms {
			for _, args := range []string{`["a"]`, `[]`, `["a"], "b"`} {
				if recv == `range(0, 3)` {
					args = strings.ReplaceAll(args, `"a"`, "1")
				}
				if recv == `range(0, 3)` || recv == `dict({a: 1})` {
					args = strings.ReplaceAll(args, `"b"`, `"a"`)
				}
				expectError(t, `x := `+recv+`; x.`+m+`(`+args+`)`, nil,
					"invalid_argument_type: ("+m+") argument expects type "+k.kind+", got array — to pass several, spread it: "+k.call+"."+m+"(xs...)")
			}
		}
	}
	// the slots that take exactly one value: nothing to spread into
	for recv, ms := range map[string][]string{
		`"abc"`: {"index", "index_last"}, `runes("abc")`: {"index", "index_last"}, `bytes("abc")`: {"index", "index_last"}, `range(0, 3)`: {"index", "index_last"},
	} {
		for _, m := range ms {
			expectError(t, `x := `+recv+`; x.`+m+`([1])`, nil,
				"invalid_argument_type: ("+m+") argument expects type "+kinds[recv].kind+", got array — a member never unpacks an array: pass one value")
		}
	}
	for _, recv := range []string{`"abc"`, `runes("abc")`, `bytes("abc")`} {
		for _, m := range []string{"replace", "replace_in_place"} {
			if m == "replace_in_place" && recv == `"abc"` {
				continue
			}
			for _, args := range []string{`["a"], "x"`, `"a", ["x"]`} {
				expectError(t, `x := `+recv+`; x.`+m+`(`+args+`)`, nil,
					"invalid_argument_type: ("+m+") argument expects type "+kinds[recv].kind+", got array — a member never unpacks an array: pass one value")
			}
		}
	}
	// the one-symbol verbs on text (the trim set, push, push_first, insert's items, the pad fill): an array raises
	// naming what one argument is — one symbol (one octet on bytes) — so the spread they advise works with
	// symbols; splice's items are text content and its spread keeps the position and the count
	symbol := map[string]string{
		`"abc"`:        "one symbol (a rune, a byte, or an int code point)",
		`runes("abc")`: "one symbol (a rune, a byte, or an int code point)",
		`bytes("abc")`: "one octet (a byte, an int in [0, 255], or a rune of one octet)",
	}
	for recv, kind := range symbol {
		ms := []string{"trim", "trim_start", "trim_end", "push", "push_first"}
		if recv != `"abc"` {
			ms = append(ms, "trim_in_place", "trim_start_in_place", "trim_end_in_place", "push_in_place", "push_first_in_place")
		}
		x := recv
		if recv != `"abc"` {
			x = recv + ".copy()"
		}
		for _, m := range ms {
			for _, args := range []string{`['a']`, `[]`, `['a'], 'b'`, `'b', ['a']`} {
				expectError(t, `x := `+x+`; x.`+m+`(`+args+`)`, nil,
					"invalid_argument_type: ("+m+") argument expects type "+kind+", got array — to pass several, spread it: s."+m+"(xs...)")
			}
		}
		ins := []string{"insert"}
		if recv != `"abc"` {
			ins = append(ins, "insert_in_place")
		}
		for _, m := range ins {
			for _, args := range []string{`0, ['a']`, `1, 'b', []`} {
				expectError(t, `x := `+x+`; x.`+m+`(`+args+`)`, nil,
					"invalid_argument_type: ("+m+") argument expects type "+kind+", got array — to pass several, spread it: s."+m+"(i, xs...)")
			}
		}
		spl := []string{"splice"}
		if recv != `"abc"` {
			spl = append(spl, "splice_in_place")
		}
		for _, m := range spl {
			for _, args := range []string{`0, 1, ['a']`, `1, 0, 'b', []`} {
				expectError(t, `x := `+x+`; x.`+m+`(`+args+`)`, nil,
					"invalid_argument_type: ("+m+") argument expects type "+kinds[recv].kind+", got array — to pass several, spread it: s."+m+"(start, n, xs...)")
			}
		}
		pads := []string{"pad_start", "pad_end"}
		if recv != `"abc"` {
			pads = append(pads, "pad_start_in_place", "pad_end_in_place")
		}
		for _, m := range pads {
			for _, args := range []string{`5, ['a']`, `5, []`} {
				expectError(t, `x := `+x+`; x.`+m+`(`+args+`)`, nil,
					"invalid_argument_type: ("+m+") argument expects type "+kind+", got array — a member never unpacks an array: pass one value")
			}
		}
	}
	// the advice is true: the spread works for symbols, and the symbol set still refuses a multi-symbol text
	expectRun(t, `out = "xyabyx".trim(['x', 'y']...)`, nil, "ab")
	expectError(t, `"xyabyx".trim(["xy"]...)`, nil, "invalid_argument_type: (trim) argument expects type one symbol (a rune, a byte, or an int code point), got string — one argument is one symbol: write 'x'")
	expectError(t, `"xyabyx".trim(["x", "y"]...)`, nil, "got string — one argument is one symbol: write 'x'") // a text of one symbol too
	expectError(t, `u"xyabyx".trim_start("x")`, nil, "invalid_argument_type: (trim_start) argument expects type one symbol (a rune, a byte, or an int code point), got string — one argument is one symbol: write 'x'")
	expectError(t, `bytes("xyabyx").trim_end_in_place(bytes("x"))`, nil, "invalid_argument_type: (trim_end_in_place) argument expects type one octet (a byte, an int in [0, 255], or a rune of one octet), got bytes — one argument is one octet: write b'x'")
	expectRun(t, `out = "ab".push(['c', 'd']...)`, nil, "abcd")
	expectRun(t, `out = "ad".insert(1, ['b', 'c']...)`, nil, "abcd")
	expectRun(t, `out = "ad".splice(1, 0, ["b", "c"]...)`, nil, "abcd")
	expectRun(t, `out = bytes("ab").push_first([b'x', b'y']...)`, nil, []byte("xyab"))

	// the spread spelling works on each of them
	expectRun(t, `out = "abc".contains(["x", "b"]...)`, nil, true)
	expectRun(t, `out = "abcab".remove(["a", "b"]...)`, nil, "c")
	expectRun(t, `out = "a,b;c".split([",", ";"]...)`, nil, ARR{"a", "b", "c"})
	expectRun(t, `out = "xyabyx".trim(['x', 'y']...)`, nil, "ab")
	expectRun(t, `out = "ab.txt".has_suffix([".md", ".txt"]...)`, nil, true)
	expectRun(t, `out = runes("aab").count(['a', 'b']...)`, nil, 3)
	expectRun(t, `out = bytes("aab").keep([b'b']...)`, nil, []byte("b"))
	expectRun(t, `out = range(0, 5).contains([7, 3]...)`, nil, true)
	expectRun(t, `out = dict({a: 1, b: 2}).remove(["a"]...)`, nil, MAP{"b": 2})
	// the readings that stay: contains_only reads one symbol per argument and no range piece
	expectError(t, `"2024".contains_only("0123456789")`, nil, "invalid_argument_type: (contains_only) argument expects type one symbol")
	expectRun(t, `out = "2024".contains_only("0123456789".array()...)`, nil, true)
	expectError(t, `range(1, 3).contains_only(1..3)`, nil, "invalid_argument_type: (contains_only) argument expects type an element (this member declares no run reading), got range")
	expectError(t, `range(1, 9).contains(2..4)`, nil, "not_implemented") // the piece reading stays deferred
}

// TestMemberFunctionInsertSplice pins the positional add pair on array: splice's items and insert's
// items are each ONE element, never spread — several items are several arguments, an array of them is
// spread at the call; on the text triple it VALIDATES (a sequence item raises even at length 1).
// Both are positional EDITS: the position raises out of range.
func TestMemberFunctionInsertSplice(t *testing.T) {
	// splice items: each one element, an array included; the caller spreads
	expectRun(t, `out = [1, 2].splice(1, 0, [8, 9])`, nil, ARR{1, ARR{8, 9}, 2})
	expectRun(t, `out = [1, 2, 3].splice(0, 1, [7, 8])`, nil, ARR{ARR{7, 8}, 2, 3})
	expectRun(t, `out = [1, 2].splice(1, 0, 8, 9)`, nil, ARR{1, 8, 9, 2})
	expectRun(t, `xs := [8, 9]; out = [1, 2].splice(1, 0, xs...)`, nil, ARR{1, 8, 9, 2})
	expectRun(t, `out = [1, 2].splice(1, 0, range(8, 10))`, nil, ARR{1, core.NewIntRangeValue(8, 10, 1), 2}) // one element
	expectRun(t, `out = [1, 2].splice(1, 0, range(8, 10).array()...)`, nil, ARR{1, 8, 9, 2})
	expectRun(t, `out = [1, 2].splice(1, 0, "ab")`, nil, ARR{1, "ab", 2})
	expectRun(t, `out = [1, 2].splice(1, 0, [[8, 9]])`, nil, ARR{1, ARR{ARR{8, 9}}, 2})
	expectRun(t, `f := x => x; out = [1].splice(0, 1, f)[0] == f`, nil, true) // an item may be a function
	expectRun(t, `a := [1, 2]; a.splice_in_place(1, 0, [8, 9]); out = a`, nil, ARR{1, ARR{8, 9}, 2})
	expectRun(t, `a := [1, 2, 3, 4]; b := a; a.splice_in_place(1, 2, 7, [8]); out = b`, nil, ARR{1, 7, ARR{8}, 4})
	expectRun(t, `a := [1, 2, 3]; xs := [7, 8]; a.splice_in_place(0, 1, xs...); out = [a, xs]`, nil, ARR{ARR{7, 8, 2, 3}, ARR{7, 8}})

	// insert: one element each, at a position; arguments stay in order
	expectRun(t, `out = [1, 2].insert(1, [8, 9])`, nil, ARR{1, ARR{8, 9}, 2}) // never spreads
	expectRun(t, `out = [1, 2].insert(1, 8, 9)`, nil, ARR{1, 8, 9, 2})
	expectRun(t, `out = [1, 2].insert(2, 9)`, nil, ARR{1, 2, 9})                             // i == len appends
	expectRun(t, `out = [1, 2].insert(-1, 9)`, nil, ARR{1, 9, 2})                            // negative counts from the end
	expectRun(t, `out = [1, 2].insert(0)`, nil, ARR{1, 2})                                   // no items: a legal no-op
	expectRun(t, `a := [1, 2]; a.insert(1, 9); out = a`, nil, ARR{1, 2})                     // pure: receiver untouched
	expectRun(t, `a := [1, 2]; b := a; a.insert_in_place(1, 9); out = b`, nil, ARR{1, 9, 2}) // twin: shared struct
	expectRun(t, `a := [1]; out = a.insert_in_place(0, 9)`, nil, ARR{9, 1})                  // twin returns the receiver
	expectError(t, `[1, 2].insert(3, 9)`, nil, "index_out_of_bounds")                        // an edit past the end raises
	expectError(t, `[1, 2].insert()`, nil, "wrong_num_arguments")
	expectError(t, `freeze_shallow([1]).insert_in_place(0, 9)`, nil, "not_mutable")

	// insert on the triple validates: element only, a sequence raises even at length 1
	expectRun(t, `out = bytes("ab").insert(1, b'x')`, nil, []byte("axb"))
	expectRun(t, `out = runes("ab").insert(1, 'x')`, nil, []rune("axb"))
	expectRun(t, `out = "ab".insert(1, 'x')`, nil, "axb")
	expectError(t, `bytes("ab").insert(1, "xy")`, nil, "invalid_argument_type") // splice takes runs
	expectError(t, `bytes("ab").insert(1, 'é')`, nil, "invalid_value")          // two octets, one slot
	expectRun(t, `a := runes("ab"); a.insert_in_place(1, 'x'); out = a`, nil, []rune("axb"))
	expectError(t, `"ab".insert_in_place(1, 'x')`, nil, "type string has no method insert_in_place")
}

// TestNotMutableKind pins the unified refusal: every mutating member on an immutable receiver
// raises ONE kind — not_mutable — whatever the verb, so a script catches "I mutated a frozen
// value" with a single kind test. The assignment statement keeps not_assignable.
func TestNotMutableKind(t *testing.T) {
	expectRun(t, `
		kinds := []
		probes := [
			func() { freeze_shallow([1]).concat_in_place([2]) },
			func() { freeze_shallow([1]).concat_first_in_place([2]) },
			func() { freeze_shallow([1]).sort_in_place() },
			func() { freeze_shallow([1]).reverse_in_place() },
			func() { freeze_shallow([1]).remove_in_place(1) },
			func() { freeze_shallow([1]).splice_in_place(0, 1) },
			func() { freeze_shallow([1, 0]).trim_in_place() },
			func() { freeze(bytes("ab")).push_in_place(b'c') },
			func() { freeze_shallow(dict({a: 1})).merge_in_place(dict({b: 2})) },
			func() { freeze_shallow(dict({a: 1})).remove_in_place("a") },
		]
		probes.for_each(func(p) {
			func() {
				defer func() { kinds = kinds.push(recover().kind()) }()
				p()
			}()
		})
		out = kinds.unique()
	`, nil, ARR{"not_mutable"})
	// the assignment STATEMENT keeps not_assignable — it also covers types with no index assignment
	expectError(t, `f := freeze([1]); f[0] = 9`, nil, "not_assignable")
}

// TestLossyCountRaises pins the count/width/position slots: any numeric is accepted iff the
// conversion is lossless — 2.0 is 2, 1.5 raises instead of silently truncating.
func TestLossyCountRaises(t *testing.T) {
	expectRun(t, `out = "ab".repeat(2.0)`, nil, "abab")
	expectError(t, `"ab".repeat(1.5)`, nil, "must be a whole number")
	expectError(t, `[1, 2, 3, 4].chunk(1.5)`, nil, "must be a whole number")
	expectError(t, `"ab".pad_start(3.5)`, nil, "must be a whole number")
	expectError(t, `[1, 2].insert(0.5, 9)`, nil, "must be a whole number")
	expectRun(t, `out = [1, 2, 3, 4].chunk(2.0).len()`, nil, 2)
}

// TestLocatorNeedleAcceptance pins the locators to the receiver's acceptance: a needle the receiver
// cannot read as an element RAISES — exactly as it does on contains/count — instead of scanning to a
// silent miss.
func TestLocatorNeedleAcceptance(t *testing.T) {
	expectError(t, `"abc".index(55296)`, nil, "must be a valid code point") // a surrogate is no symbol
	expectError(t, `"abc".index(1.5)`, nil, "invalid_argument_type")        // no fractional symbol
	expectError(t, `bytes("ab").index(300)`, nil, "must be in [0, 255]")    // out of the octet range
	expectRun(t, `out = u"ab\udcc8".index_last(byte(200))`, nil, 2)         // a high octet is its escape
	expectError(t, `range(0, 5).index("x")`, nil, "invalid_argument_type")
	expectRun(t, `out = "abc".index(98)`, nil, 1)       // a valid code point is the element
	expectRun(t, `out = "abc".index('z', -1)`, nil, -1) // a genuine miss still answers the default
	expectRun(t, `out = [1, "x"].index("x")`, nil, 1)   // an array reads anything as an element
}

// TestDictSubParity pins that `-` is not defined on a dict, whatever the operand — removal is remove,
// whose key reading takes any operand whose string conversion exists (d.remove(1) removes "1").
func TestDictSubParity(t *testing.T) {
	for _, operand := range []string{`1`, `"a"`, `"z"`, `dict({})`, `{a: 1}`, `["a"]`, `'a'`, `true`, `func(x) { return x }`} {
		expectError(t, `d := dict({a: 1}); out = d - `+operand, nil, "invalid_binary_operator: dict - ")
		expectError(t, `d := dict({a: 1}); out = d - `+operand, nil, ": - is not defined on a collection — use remove")
		expectError(t, `d := dict({a: 1}); d -= `+operand, nil, ": - is not defined on a collection — use remove")
	}
	expectError(t, `out = freeze(dict({a: 1})) - "a"`, nil, "invalid_binary_operator: immutable-dict - string")
	expectError(t, `d := dict({a: 1}); d -= undefined; out = d`, nil, "invalid_binary_operator: dict - undefined: undefined has no value")
	expectError(t, `out = dict({a: 1}) - undefined`, nil, "invalid_binary_operator: dict - undefined: undefined has no value")
	expectError(t, `dict({a: 1}) - error("x")`, nil, "invalid_binary_operator")
	expectRun(t, `d := dict(); d[1] = "x"; out = d.remove(1).len()`, nil, 0)
	expectRun(t, `d := dict({a: 1}); out = d.remove("a").len()`, nil, 0)
	// dict + stays merge
	expectRun(t, `out = dict({a: 1}) + dict({b: 2})`, nil, MAP{"a": 1, "b": 2})
}

// TestCollectionOperatorsFolded pins the collection operator cells of `-` and `+` at every optimization level: the
// optimizer folds a constant expression by running it, so a folded `"ab" - "a"` must raise exactly what the VM
// raises, and a folded `[1] + [2]` must answer what it answers.
func TestCollectionOperatorsFolded(t *testing.T) {
	for _, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
		opts := Opts().Optimize(oc)
		for _, src := range []string{`"ab" - "a"`, `u"ab" - "a"`, `b"ab" - "a"`, `bytes("ab") - 'a'`, `[1, 2] - 1`, `[1, 2] - [1]`,
			`dict({a: 1}) - "a"`, `runes("ab") - u"a"`} {
			expectError(t, `out = `+src, opts, ": - is not defined on a collection — use remove")
			expectError(t, `x := `+src[:strings.Index(src, " - ")]+`; x -= `+src[strings.Index(src, " - ")+3:], opts, ": - is not defined on a collection — use remove")
		}
		for _, src := range []string{`[1] + 2`, `[1] + "ab"`, `[1] + (0..2)`, `[1] + 'a'`} {
			expectError(t, `out = `+src, opts, ": + joins two arrays — to add one element, use push")
		}
		expectError(t, `out = "ab" + [1]`, opts, "invalid_binary_operator: string + array")
		expectError(t, `out = 1 + [1]`, opts, "invalid_binary_operator: int + array")
		expectError(t, `out = "ab".concat(98)`, opts, "invalid_argument_type: (concat)")
		expectError(t, `out = b"ab".concat(98)`, opts, "invalid_argument_type: (concat)")
		expectError(t, `out = [1].concat(2)`, opts, "invalid_argument_type: (concat)")
		expectRun(t, `out = [1] + [2]`, opts, ARR{1, 2})
		expectRun(t, `out = "ab" + 'c' + b"d"`, opts, "abcd")
		expectRun(t, `out = "ab".concat("c", 'd')`, opts, "abcd")
		expectRun(t, `out = [1].concat([2], [3])`, opts, ARR{1, 2, 3})
		expectError(t, `out = "ab" - undefined`, opts, "invalid_binary_operator: string - undefined: undefined has no value")
	}
}

// TestCollectionCompoundAssign pins `-` and `+` through every assignment target — a variable, an
// index, a record field, a dict entry — and through ++ / --: a compound assignment is the operator, so it raises
// exactly what the operator raises, and the target keeps its value.
func TestCollectionCompoundAssign(t *testing.T) {
	const sub = ": - is not defined on a collection — use remove"
	for _, c := range []string{
		`a := [[1, 2]]; a[0] -= [1]`, `a := ["ab"]; a[0] -= "a"`, `a := [dict({a: 1})]; a[0] -= "a"`,
		`r := {xs: [1]}; r.xs -= [1]`, `r := {s: "ab"}; r.s -= "a"`, `r := {d: dict({a: 1})}; r.d -= "a"`,
		`d := dict({k: [1]}); d["k"] -= [1]`, `d := dict({k: u"ab"}); d["k"] -= 'a'`, `d := dict({k: dict({a: 1})}); d["k"] -= "a"`,
		`a := [1]; a--`, `a := [[1]]; a[0]--`, `r := {xs: [1]}; r.xs--`,
	} {
		expectError(t, c, nil, "invalid_binary_operator")
		expectError(t, c, nil, sub)
	}
	for _, c := range []string{`a := [1]; a++`, `a := [[1]]; a[0]++`, `r := {xs: [1]}; r.xs++`, `a := [1]; a += 2`} {
		expectError(t, c, nil, "invalid_binary_operator: array + int: + joins two arrays — to add one element, use push")
	}
	// the target keeps its value after the raise
	const try = `try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
`
	expectRun(t, try+`a := [[1, 2]]; try(func() { a[0] -= [1] }); out = a`, nil, ARR{ARR{1, 2}})
	expectRun(t, try+`r := {s: "ab"}; try(func() { r.s -= "a" }); out = r.s`, nil, "ab")
	expectRun(t, try+`d := dict({k: [1]}); try(func() { d["k"] -= [1] }); out = d["k"]`, nil, ARR{1})
	expectRun(t, try+`a := [1]; try(func() { a++ }); out = a`, nil, ARR{1})
	// += joins: the compound form of concat
	expectRun(t, `a := [[1]]; a[0] += [2]; out = a`, nil, ARR{ARR{1, 2}})
	expectRun(t, `d := dict({k: "a"}); d["k"] += 'b'; out = d["k"]`, nil, "ab")
}

// TestConcatAllOrNothing pins the add side's failure model: every argument is checked before anything is
// joined, so a refused argument anywhere leaves an _in_place receiver untouched; a frozen receiver raises
// not_mutable before any argument is looked at; and the result of a pure join never shares a body with an
// argument.
func TestConcatAllOrNothing(t *testing.T) {
	const try = `try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
`
	for _, c := range []struct {
		recv, good, bad string
		want            any
	}{
		{`[1]`, `[2]`, `3`, ARR{1}},
		{`runes("a")`, `"b"`, `98`, []rune("a")},
		{`runes("a")`, `'b'`, `["c"]`, []rune("a")},
		{`bytes("a")`, `b'b'`, `98`, []byte("a")},
		{`bytes("a")`, `"b"`, `{}`, []byte("a")},
	} {
		for _, m := range []string{"concat_in_place", "concat_first_in_place"} {
			src := try + `x := ` + c.recv + `; e := try(func() { return x.` + m + `(` + c.good + `, ` + c.bad + `) }); out = [is_error(e), x]`
			expectRun(t, src, nil, ARR{true, c.want})
			// a frozen receiver with a bad argument: not_mutable, the receiver checked first
			expectError(t, `x := `+c.recv+`.freeze(); x.`+m+`(`+c.bad+`)`, nil, "not_mutable: ("+m+")")
			expectError(t, `x := `+c.recv+`.freeze(); x.`+m+`(`+c.good+`, `+c.bad+`)`, nil, "not_mutable")
		}
	}
	expectError(t, `u"a".concat_in_place(98)`, nil, "not_mutable") // a literal is a constant

	// the result of a pure join is independent of its arguments and of the receiver
	expectRun(t, `b := [2, 3]; c := [1].concat(b); b.push_in_place(4); b[0] = 9; out = c`, nil, ARR{1, 2, 3})
	expectRun(t, `b := [2, 3]; c := [1] + b; b.push_in_place(4); b[0] = 9; out = c`, nil, ARR{1, 2, 3})
	expectRun(t, `b := [2]; c := [1].concat_first(b); b[0] = 9; out = c`, nil, ARR{2, 1})
	expectRun(t, `a := [1]; c := a + [2]; a[0] = 9; out = c`, nil, ARR{1, 2})
	expectRun(t, `a := [[1]]; c := a + []; a[0].push_in_place(2); out = c`, nil, ARR{ARR{1, 2}}) // shallow: the elements are shared
	expectRun(t, `b := runes("bc"); c := runes("a").concat(b); b.push_in_place('d'); b[0] = 'x'; out = c`, nil, []rune("abc"))
	expectRun(t, `b := runes("bc"); c := runes("a") + b; b[0] = 'x'; out = c`, nil, []rune("abc"))
	expectRun(t, `b := bytes("bc"); c := bytes("a").concat(b); b.push_in_place(b'd'); b[0] = b'x'; out = c`, nil, []byte("abc"))
	expectRun(t, `b := bytes("bc"); c := "a" + b; b[0] = b'x'; out = c`, nil, "abc")
}

// TestSpliceNegativeStart pins splice's start to the uniform rule: negative indices count from the end.
func TestSpliceNegativeStart(t *testing.T) {
	expectRun(t, `out = [1, 2, 3].splice(-1, 1)`, nil, ARR{1, 2})
	expectRun(t, `out = [1, 2, 3].splice(-2, 1, 9)`, nil, ARR{1, 9, 3})
	expectError(t, `[1, 2, 3].splice(-4, 1)`, nil, "index_out_of_bounds")
	expectRun(t, `out = "abc".splice(-1, 1)`, nil, "ab")
}

// TestRuneRosterParity pins the element-scalar twins' shared cells: rune carries runes() (the text
// targets compose through string), int's abs() raises on the one value whose magnitude does not fit,
// and every total conversion carries the never-firing default slot.
func TestRuneRosterParity(t *testing.T) {
	expectRun(t, `out = 'є'.runes()`, nil, []rune("є"))
	expectRun(t, `out = 'A'.runes() == b'A'.runes()`, nil, true)
	expectRun(t, `out = 'є'.string("?")`, nil, "є") // the default is carried, never fires
	expectError(t, `min := -9223372036854775807 - 1; out = min.abs()`, nil, "int overflow")
	expectRun(t, `out = (-5).abs()`, nil, 5)
}

// float and decimal answer the same numeric members (a numeric operation is a float member iff decimal has it):
// every shared member exists on both and gives the same value on the same receiver, and a bad argument raises the
// same kind on both. The four logs are
// float-only — decimal's result is inexact, so it spells them with a scale (exp_round, …) — and decimal's scale
// and representation members have no float twin.
func TestNumericMemberParity(t *testing.T) {
	shared := map[string]string{ // member → a good argument list
		"sqrt": "()", "pow": "(2)", "round": `(0, "half_up")`, "round_half_even": "(0)", "round_half_up": "(0)",
		"round_half_down": "(0)", "round_up": "(0)", "round_down": "(0)", "round_ceiling": "(0)", "round_floor": "(0)",
		"round_to_multiple": `(1, "half_up")`, "round_significant": `(1, "half_up")`, "copy_sign": "(-1)",
		"clamp": "(0, 1)", "negate": "()", "is_integer": "()", "quo_rem": "(1)", "abs": "()", "sign": "()",
		"is_zero": "()", "is_positive": "()", "is_negative": "()", "is_nan": "()", "is_inf": "()",
	}
	bad := map[string][2]string{ // member → a bad argument list, the kind both raise
		"pow": {`("x")`, "invalid_argument_type"}, "round": {`(0, "bankers")`, "invalid_value"},
		"round_half_even": {`("x")`, "invalid_argument_type"}, "round_to_multiple": {`(-1, "half_up")`, "invalid_value"},
		"round_significant": {`(0, "half_up")`, "invalid_value"}, "copy_sign": {`("x")`, "invalid_argument_type"},
		"clamp": {"(3, 2)", "invalid_value"}, "quo_rem": {"(0)", "division_by_zero"}, "sqrt": {"(1)", "wrong_num_arguments"},
	}
	for name := range shared {
		require.True(t, core.HasMember(value.Float, name), "float.%s", name)
		require.True(t, core.HasMember(value.Decimal, name), "decimal.%s", name)
	}
	for _, name := range []string{"next_up", "next_down"} { // the step is the type's own (an ulp, a scale unit)
		require.True(t, core.HasMember(value.Float, name) && core.HasMember(value.Decimal, name), name)
		expectRun(t, `out = [1.5.`+name+`() != 1.5, 1.5d.`+name+`() != 1.5d]`, nil, ARR{true, true})
	}
	for _, name := range []string{"exp", "ln", "log2", "log10"} {
		require.True(t, core.HasMember(value.Float, name), "float.%s", name)
		require.False(t, core.HasMember(value.Decimal, name), "decimal.%s", name)
	}
	for _, name := range []string{"rescale", "scale", "scale_by_pow10", "canonical", "can_fit", "integer_digits",
		"significant_digits", "allocate", "allocate_residual", "allocate_equal", "allocate_equal_residual", "error_details",
		"div_round", "mul_round", "pow_round", "sqrt_round", "exp_round", "ln_round"} {
		require.True(t, core.HasMember(value.Decimal, name), "decimal.%s", name)
		require.False(t, core.HasMember(value.Float, name), "float.%s", name)
	}

	const norm = `norm := func(v) {
	if type_name(v) == "decimal" { return v.float() }
	if type_name(v) == "array" { return v.map(func(e) { if type_name(e) == "decimal" { return e.float() }; return e }) }
	return v
}
`
	for name, args := range shared {
		expectRun(t, norm+`out = norm(1.5.`+name+args+`) == norm(1.5d.`+name+args+`)`, nil, true)
	}
	for name, b := range bad {
		expectError(t, `out = 1.5.`+name+b[0], nil, b[1])
		expectError(t, `out = 1.5d.`+name+b[0], nil, b[1])
	}

	// float rounds the digits it prints (its shortest decimal text), so it agrees with decimal on the written value
	expectRun(t, `out = [2.675.round(2, "half_up"), (0.1 + 0.2).round(1, "half_even"), 1234.5.round(-2, "half_up")]`, nil, ARR{2.68, 0.3, 1200.0})
	expectRun(t, `out = 2.675.round(2, "half_up") == 2.675d.round(2, "half_up").float()`, nil, true)
	// the engine rounds the text, so no magnitude is out of range; only a result past float's range raises
	expectRun(t, `out = [1e-30.round(2, "half_up"), 1e300.round(2, "half_up") == 1e300, 1e-30.round_to_multiple(0.05, "up")]`, nil, ARR{0.0, true, 0.05})
	expectError(t, `out = 1.7976931348623157e308.round(-308, "up")`, nil, "invalid_value: (round) the result is infinite")
	expectError(t, `out = float("nan").round(2, "half_up")`, nil, "invalid_value: (round) cannot round NaN")
	expectError(t, `out = (-1.0).sqrt()`, nil, "invalid_value: (sqrt) the result is not a number")
	expectError(t, `out = float("-inf").abs()`, nil, "invalid_value: (abs) the result is infinite")
	expectError(t, `out = float("nan").abs()`, nil, "invalid_value: (abs) the result is not a number")
	expectError(t, `out = 0.0.ln()`, nil, "invalid_value: (ln) the result is infinite")
	expectError(t, `out = 0.0.pow(-1)`, nil, "division_by_zero")
	expectRun(t, `out = [16.0.sqrt(), 2.0.pow(0.5) > 1.41, 1.0.exp() > 2.71, 8.0.log2(), 1000.0.log10(), 5.5.quo_rem(2), (-5.5).quo_rem(2)]`, nil,
		ARR{4.0, true, true, 3.0, 3.0, ARR{2.0, 1.5}, ARR{-2.0, -1.5}})
}

// float rounds its shortest decimal text with its own engine; inside decimal's range it must agree with decimal
// exactly, for every mode — x.round(n, mode) == x.decimal().round(n, mode).float(), and so for round_significant
// and round_to_multiple. Ties are generated on purpose (k/10^d values), not left to chance.
func TestFloatRoundingMatchesDecimal(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	modes := []string{"ceiling", "floor", "down", "up", "half_down", "half_up", "half_even"}
	call := func(v core.Value, id member.ID, args ...core.Value) core.Value {
		r, err := v.CallMember(nil, id, id.String(), args)
		require.NoError(t, err, "%s.%s%v", v.String(), id.String(), args)
		return r
	}
	viaDecimal := func(f float64, id member.ID, args ...core.Value) core.Value {
		d := call(core.FloatValue(f), members.Decimal)
		return call(call(d, id, args...), members.Float)
	}
	str := core.NewStringValue
	compared := 0
	for range 3000 {
		var f float64
		switch rng.Intn(3) {
		case 0: // a tie or near-tie at some place: k / 10^d
			f = float64(rng.Int63n(2000000)-1000000) / math.Pow10(rng.Intn(7))
		case 1: // any magnitude dec128 can hold
			f = (rng.Float64()*2 - 1) * math.Pow10(rng.Intn(24)-6)
		default:
			f = float64(rng.Intn(2001)-1000) + 0.5
		}
		if _, err := core.FloatValue(f).CallMember(nil, members.Decimal, "decimal", nil); err != nil {
			continue // past decimal's 19 places or 38 digits: only float can round it, nothing to compare with
		}
		compared++
		for _, mode := range modes {
			n := core.IntValue(int64(rng.Intn(10) - 3))
			want := viaDecimal(f, members.Round, n, str(mode))
			got := call(core.FloatValue(f), members.Round, n, str(mode))
			require.True(t, got.Equal(want), "%v.round(%v, %q): float %s, decimal %s", f, n, mode, got.String(), want.String())

			k := core.IntValue(int64(rng.Intn(6) + 1))
			want = viaDecimal(f, members.RoundSignificant, k, str(mode))
			got = call(core.FloatValue(f), members.RoundSignificant, k, str(mode))
			require.True(t, got.Equal(want), "%v.round_significant(%v, %q): float %s, decimal %s", f, k, mode, got.String(), want.String())

			for _, m := range []string{"0.05", "0.25", "3", "10"} {
				mf, _ := strconv.ParseFloat(m, 64)
				md, err := kavun.ValueOf(dec128.FromString(m))
				require.NoError(t, err)
				want = viaDecimal(f, members.RoundToMultiple, md, str(mode))
				got = call(core.FloatValue(f), members.RoundToMultiple, core.FloatValue(mf), str(mode))
				require.True(t, got.Equal(want), "%v.round_to_multiple(%s, %q): float %s, decimal %s", f, m, mode, got.String(), want.String())
			}
		}
	}
	t.Logf("compared %d values × 7 modes × 6 calls", compared)
	require.True(t, compared > 2000, "only %d values were in decimal's range", compared)
}

// TestSequenceMemberParity pins the members array, runes, bytes and string share to ONE behaviour. Each type
// implements them on its own (core/<type>_members.go), so this table is what keeps them from drifting apart: every call
// runs on the same ASCII content as a string, runes, bytes and an array of runes, and the normalised answers —
// text as its string, an element as its code, an error as its kind — must agree. X is the receiver, R the same
// receiver's own kind of run ("ab", or ['a', 'b'] on the array).
func TestSequenceMemberParity(t *testing.T) {
	type receiver struct{ x, run string }
	all := []receiver{
		{`"abca b"`, `"ab"`},
		{`runes("abca b")`, `runes("ab")`},
		{`bytes("abca b")`, `bytes("ab")`},
		{`['a', 'b', 'c', 'a', ' ', 'b']`, `['a', 'b']`},
	}
	const prelude = `
try := func(f) result { defer func(){ e := recover(); if e != undefined { result = e } }(); result = f() }
norm := undefined
norm = func(v) {
	if is_error(v) { return "error:" + v.kind() }
	t := type_name(v)
	if t == "rune" || t == "byte" { return v.int() }
	if t == "string" || t == "runes" || t == "immutable-runes" || t == "bytes" || t == "immutable-bytes" { return "text:" + v.string() }
	if t == "array" || t == "immutable-array" {
		if v.all(func(e) { return type_name(e) == "rune" }) { return "text:" + v.string() }
		return v.map(norm)
	}
	return v
}
`
	run := func(code string) core.Value {
		file := parse(t, prelude+code)
		if file == nil {
			t.FailNow()
		}
		res, trace, err := traceCompileRun(file, map[string]core.Value{testOut: core.Undefined}, nil, nil, nil)
		require.NoError(t, err, "\n"+strings.Join(trace, "\n"))
		return res[testOut]
	}
	check := func(receivers []receiver, code string) {
		t.Helper()
		var want core.Value
		for i, r := range receivers {
			src := strings.NewReplacer("X", r.x, "R", r.run).Replace(code)
			got := run(src)
			if i == 0 {
				want = got
				continue
			}
			require.Equal(t, want, got, "%s\n(first receiver: %s)", src, receivers[0].x)
		}
	}

	calls := []string{
		`X.contains('a')`, `X.contains(R.array()...)`, `X.contains_if(func(e) { return e == 'c' })`, `X.contains(func(e) { return true })`,
		`X.contains_only('a', 'b', 'c', ' ')`, `X.contains_only('a', 'b')`, `X.contains_only(R.array()...)`, `X.contains_only()`,
		`X.contains_only('a', func(e) { return true })`, `X.contains_only_if(func(e) { return e != 'z' })`,
		`X.contains_only_if(func(i, e) { return i < 3 })`, `X.contains_only_if('a')`,
		`X.none(func(e) { return e == 'z' })`, `X.none(func(e) { return e == 'a' })`, `X.none()`, `X.any()`, `X.all('a')`,
		`X.count(func(e) { return true })`, `X.keep(func(e) { return true })`, `X.remove('a', func(e) { return true })`,
		`X.index(func(e) { return true })`, `X.index_last(func(e) { return true })`, `X.keep_if('a')`, `X.count_if()`,
		`X.index_last_if(func(e) { return e == 'a' })`, `X.index_last_if(func(e) { return e == 'z' }, -1)`,
		`X.index_if(func(e) { return e == 'z' })`, `X.index_if(func(e) { return true }, 0, 1)`,
		`X.count('a')`, `X.count(R.array()...)`, `X.count('a', 'b')`, `X.count_if(func(e) { return e == 'a' })`,
		`X.keep('a')`, `X.keep(R.array()...)`, `X.keep('a', 'c')`, `X.remove('a')`, `X.remove(R.array()...)`,
		`X.keep_if(func(i, e) { return i % 2 == 0 })`, `X.remove_if(func(e) { return e == 'b' })`,
		`X.any(func(e) { return e == 'b' })`, `X.all(func(i, e) { return i < 6 })`, `X.any(R)`, `X.any(func(a, b, c) { return 1 })`,
		`X.index('b')`, `X.index_last('b')`, `X.index('z', -1)`,
		`X.index_if(func(i, e) { return i > 2 })`, `X.index('a', 1, 2)`,
		`X.keep()`, `X.remove()`, `X.count()`, `X.contains()`, `X.index()`, `X.index_last()`, `X.index('z', X)`,
		`X.trim('a', 'b')`, `X.trim_start('a')`, `X.trim_end('b')`, `X.trim(R.array()...)`,
		`X.has_prefix(R)`, `X.has_prefix()`, `X.has_suffix(R, R)`,
		`X.remove_prefix(R)`, `X.remove_suffix(R)`,
		`X.replace('a', 'z')`, `X.replace(func(e) { return true }, 'z')`,
		`X.pad_start(8, 'z')`, `X.pad_end(8, 'z')`, `X.pad_start(2, 'z')`,
		`X.dedup()`, `X.unique()`, `X.reverse()`, `X.sort()`, `X.rsort()`, `X.rsort(1)`, `X.rsort() == X.sort().reverse()`,
		`X.first()`, `X.last()`, `X.min()`, `X.max()`, `X.len()`, `X.is_empty()`,
		`X.chunk(4)`, `X.chunk(0)`, `X.slice(1, 3)`, `X.slice(-2)`, `X[1:4]`, `X[::2]`, `X[1]`, `X[9]`,
		`X.slice(1, 99)`, `X.slice(4, 2)`, `X.slice(-9)`, `X[1:99]`, `X[1:?99]`, `X[?-99:2]`, `X[4:2]`, `X[4:?2]`,
		`X[::-1]`, `X[4:1:-1]`, `X[1:4:-1]`, `X[1:?4:-1]`, `X[?99::-2]`, `X[:?-99:-1]`, `X[3:3]`,
		`X.splice(1, 2, 'q')`, `X.splice(1, 2)`, `X.splice(9)`,
		`X.insert(1, 'q')`, `X.insert(9, 'q')`, `X.push('q')`, `X.push_first('q', 'r')`, `X.concat_first(R)`, `X.concat(R)`,
		`X.concat(R, R)`, `X.concat_first(R, R)`, `X.concat()`, `X + R`,
		`X.repeat(2)`, `X.map(func(e) { return e })`, `X.reduce(0, func(acc, e) { return acc + 1 })`,
		`X.for_each(func(e) { return e }) == X`,
		`X.get(1)`, `X.get(9)`, `X.get(9, 'q')`, `X.get([0, 9], 0)`, `X.get(0..2).map(int)`, `X.get("x")`,
		`X.pick([4, 0])`, `X.pick(1)`, `X.pick([0, 9], 'q')`, `X.pick([0, 9])`, `X.pick(0..3)`,
		`X@(4, 0, 0)`, `X@(0, ?9)`, `X@(1..3)`, `X@(0, 9)`,
		`X.cut(2, 1)`, `X.cut()`, `X.cut(6)`, `X.cut(0, [1, 1], 0..2)`, `X.cut(1.0, "2")`, `X.cut([])`,
		`X.cut(7)`, `X.cut(4, 3)`, `X.cut(-1)`, `X.cut([1, [1]])`, `X.cut(1.5)`, `X.cut(0..1000000000000)`,
		`X.cut_exact(2, 4)`, `X.cut_exact([2, 2], 2)`, `X.cut_exact(2, 2)`, `X.cut_exact(2, 5)`, `X.cut_exact()`,
		`X.cut_exact(-1)`, `X.cut_exact(0..1000000000000)`,
		// the test forms of the match family: the same elements, the same indexes, the same misses and refusals
		`X.first_if(func(e) { return e == 'b' })`, `X.last_if(func(e) { return e == 'a' })`, `X.first_if(func(i, e) { return i > 3 })`,
		`X.last_if(func(e) { return e == 'z' })`, `X.last_if(func(e) { return e == 'z' }, 'q')`, `X.first_if('a')`, `X.first_if()`,
		`X.first_if(func(e) { return true }, 0, 1)`,
		`X.trim_if(func(e) { return e == 'a' || e == 'b' })`, `X.trim_start_if(func(e) { return e != ' ' })`,
		`X.trim_end_if(func(i, e) { return i > 3 })`, `X.trim_if(func(e) { return true })`, `X.trim_if('a')`, `X.trim_end_if()`,
		`X.take_while(func(e) { return e != 'c' })`, `X.drop_while(func(e) { return e != 'c' })`, `X.take_while(func(i, e) { return i < 2 })`,
		`X.drop_while(func(e) { return true })`, `X.take_while(func(a, b, c) { return true })`,
		`X.take_while(func(e) { return e != 'c' }).concat(X.drop_while(func(e) { return e != 'c' })) == X`,
		`X.replace_if(func(e) { return e == 'a' }, 'z')`, `X.replace_if(func(i, e) { return i % 2 == 0 }, 'z')`, `X.replace_if('a', 'z')`,
		`X.replace_if(func(e) { return true })`,
		`X.separate('a')`, `X.separate('a', 'b')`, `X.separate(R.array()...)`, `X.separate()`, `X.separate(func(e) { return true })`,
		`X.separate_if(func(e) { return e == 'a' })`, `X.separate_if(func(i, e) { return i < 3 })`, `X.separate_if('a')`,
		`X.trim(func(e) { return true })`, `X.trim_start('a', func(e) { return true })`, `X.replace(func(e) { return true }, 'z')`,
	}
	for _, c := range calls {
		check(all, `out = norm(try(func() { return `+c+` }))`)
	}

	// where the verb gives the argument a different role on an array, the text types still agree
	// with each other: an element verb reads a text argument as a run on text and as one element on an array; a
	// sequence verb reads a symbol as a run of one on text and refuses a non-array on an array. The array side of
	// each row is pinned in TestArgumentRoles.
	textCalls := []string{
		`X.contains(R)`, `X.contains_only(R)`, `X.count(R)`, `X.count('a', R)`, `X.keep(R)`, `X.remove(R)`,
		`X.index(R)`, `X.index_last(R)`, `X.trim(R)`, `X.replace(R, 'z')`,
		`X.has_prefix('a')`, `X.has_suffix('b')`, `X.remove_suffix('b')`, `X.remove_prefix('z')`,
		`X.concat('q')`, `X.concat_first('q', R)`, `X + 'q'`,
		`X.separate(R)`, `X.separate('a', R)`, `X.replace_if(func(e) { return e == 'a' }, R)`, `X.replace_if(func(e) { return e == 'a' }, ['z'])`,
		`X.split(' ')`, `X.split(R)`, `X.split()`, `X.split(func(e) { return true })`,
		`X.split_if(func(e) { return e == 'a' })`, `X.split_if(func(i, e) { return i == 0 })`, `X.split_if('a')`,
		`X.split_once(' ')`, `X.split_once(R)`, `X.split_once('z')`, `X.split_once()`, `X.split_once(func(e) { return true })`,
		`X.split_once_if(func(e) { return e == 'c' })`, `X.split_once_if(func(e) { return e == 'z' })`, `X.split_once_if()`,
	}
	for _, c := range textCalls {
		check(all[:3], `out = norm(try(func() { return `+c+` }))`)
	}

	// an undecodable octet is one symbol, its escape, on every text type that holds symbols — the callbacks see
	// the same value the elements of the array do (bytes is left out: its elements are the octets themselves)
	escaped := []receiver{
		{`b"a\xffb".string()`, `"b"`},
		{`b"a\xffb".string().runes()`, `runes("b")`},
		{`b"a\xffb".string().array()`, `['b']`},
	}
	escapedCalls := []string{
		`X.reduce([], func(acc, e) { return acc + [e.int()] })`,
		`X.index_if(func(e) { return e.int() == 0xDCFF })`,
		`X.rsort().reduce([], func(acc, e) { return acc + [e.int()] })`,
		`X.any(func(e) { return e.int() == 0xFFFD })`,
		`X.count_if(func(e) { return e.int() == 0xDCFF })`,
		`X.cut(1, 1).map(func(p) { return p.reduce([], func(acc, e) { return acc + [e.int()] }) })`,
		`X.cut_exact(2, 1).map(func(p) { return p.len() })`,
	}
	for _, c := range escapedCalls {
		check(escaped, `out = norm(try(func() { return `+c+` }))`)
	}
	check(escaped, `o := []; X.for_each(func(e) { o.push_in_place(e.int()) }); out = o`)
	check(escaped, `o := []; for e in X { o.push_in_place(e.int()) }; out = o`)

	// the _in_place twins exist on the mutable types only; the receiver after the call must match too
	mutable := all[1:]
	twins := []string{
		`keep_in_place('a')`, `remove_in_place(R.array()...)`, `keep_if_in_place(func(e) { return e != 'a' })`,
		`remove_if_in_place(func(i, e) { return i % 2 == 0 })`, `keep_in_place(func(e) { return true })`, `trim_in_place('a', 'b')`, `trim_start_in_place('a')`,
		`trim_end_in_place('b')`, `remove_prefix_in_place(R)`, `remove_suffix_in_place(R)`, `replace_in_place('a', 'z')`,
		`pad_start_in_place(8, 'z')`, `pad_end_in_place(8, 'z')`, `dedup_in_place()`, `unique_in_place()`,
		`keep_in_place()`, `remove_in_place()`, `reverse_in_place()`, `sort_in_place()`, `rsort_in_place()`, `splice_in_place(1, 2, 'q')`, `insert_in_place(1, 'q')`,
		`push_in_place('q')`, `push_first_in_place('q')`, `concat_first_in_place(R)`, `concat_in_place(R)`,
		`concat_in_place(R, R)`, `concat_in_place()`,
		`trim_if_in_place(func(e) { return e == 'a' || e == 'b' })`, `trim_start_if_in_place(func(i, e) { return i < 2 })`,
		`trim_end_if_in_place(func(e) { return e == 'b' })`, `trim_if_in_place(func(e) { return true })`, `trim_if_in_place('a')`,
		`replace_if_in_place(func(e) { return e == 'a' }, 'z')`,
		`trim_in_place(func(e) { return true })`, `replace_in_place(func(e) { return true }, 'z')`,
	}
	for _, c := range twins {
		check(mutable, `x := X; r := try(func() { return x.`+c+` }); out = [norm(r), norm(x)]`)
		check(mutable, `x := X.freeze(); out = norm(try(func() { return x.`+c+` }))`)
	}
	for _, c := range []string{`remove_in_place(R)`, `keep_in_place(R)`, `trim_in_place(R)`, `remove_suffix_in_place('b')`, `replace_in_place(R, 'z')`,
		`replace_if_in_place(func(e) { return true }, ['z'])`, `replace_if_in_place(func(e) { return e == 'a' }, R)`} {
		check(mutable[:2], `x := X; r := try(func() { return x.`+c+` }); out = [norm(r), norm(x)]`)
	}
}

// An _in_place twin reports its OWN name in every error, never its non-mutating sibling's, and checks the
// receiver's mutability before anything about its arguments: a frozen receiver raises not_mutable however the
// member was called.
func TestInPlaceTwinErrors(t *testing.T) {
	for _, r := range []struct{ x, typ string }{
		{`[3, 1]`, "array"}, {`bytes([3, 1])`, "bytes"}, {`runes("ba")`, "runes"},
	} {
		for _, m := range []string{"sort_in_place", "rsort_in_place", "dedup_in_place", "unique_in_place", "reverse_in_place"} {
			expectError(t, `x := `+r.x+`; x.`+m+`(1)`, nil, "wrong_num_arguments: ("+m+") expected (), got 1 argument")
			expectError(t, `x := `+r.x+`.freeze(); x.`+m+`()`, nil, "not_mutable: ("+m+") type immutable-"+r.typ+" is immutable")
			// the dispatcher checks the count before the body runs, so a wrong count outranks the frozen receiver
			expectError(t, `x := `+r.x+`.freeze(); x.`+m+`(1)`, nil, "wrong_num_arguments: ("+m+") expected (), got 1 argument")
		}
		expectError(t, `x := `+r.x+`; x.splice_in_place("s")`, nil,
			"invalid_argument_type: (splice_in_place) argument first expects type int, got string")
		expectError(t, `x := `+r.x+`; x.splice_in_place(9)`, nil, "index_out_of_bounds: (splice_in_place, start index)")
		expectError(t, `x := `+r.x+`.freeze(); x.splice_in_place("s")`, nil,
			"not_mutable: (splice_in_place) type immutable-"+r.typ+" is immutable")
		for _, m := range []string{"concat_in_place", "concat_first_in_place"} {
			expectError(t, `x := `+r.x+`.freeze(); x.`+m+`({})`, nil,
				"not_mutable: ("+m+") type immutable-"+r.typ+" is immutable")
			expectError(t, `x := `+r.x+`; x.`+m+`({})`, nil, "invalid_argument_type: ("+m+") argument expects type")
		}
	}
	expectError(t, `bytes([1]).splice_in_place(0, 0, {})`, nil, "invalid_argument_type: (splice_in_place)")
	expectError(t, `runes("a").splice_in_place(0, 0, {})`, nil, "invalid_argument_type: (splice_in_place)")
	expectError(t, `[1].freeze().shuffle_in_place(import("rand").generator(1))`, nil, "not_mutable: (shuffle_in_place) type immutable-array is immutable")

	// merge names a bad operand by its ordinal word, like every other argument error
	expectError(t, `d := dict({a: 1}); d.merge_in_place(d, 1)`, nil,
		"invalid_argument_type: (merge_in_place) argument second expects type dict or record, got int")
	expectError(t, `d := dict({a: 1}).freeze(); d.merge_in_place(1)`, nil,
		"not_mutable: (merge_in_place) type immutable-dict is immutable")
	expectError(t, `out = dict({}).merge(1)`, nil, "invalid_argument_type: (merge) argument first expects type dict or record, got int")
	expectError(t, `d := dict({}); out = d.merge(`+strings.Repeat("d, ", 10)+`1)`, nil,
		"invalid_argument_type: (merge) argument 11th expects type dict or record, got int")
	expectError(t, `d := dict({}); out = d.merge(`+strings.Repeat("d, ", 21)+`1)`, nil,
		"invalid_argument_type: (merge) argument 22nd expects type dict or record, got int")
}

// The language has one count limit, 255: the parameters a function declares, the literal arguments of any call
// (plain or member, deferred or not) and the names of a destructuring assignment. Past it is a compile error. A
// spread argument counts as one; its elements are not counted (see TestSpread).
func TestCountLimits(t *testing.T) {
	args := func(n int) string { return strings.TrimSuffix(strings.Repeat("1,", n), ",") }
	names := func(n int) string {
		s := make([]string, n)
		for i := range s {
			s[i] = fmt.Sprintf("v%d", i)
		}
		return strings.Join(s, ", ")
	}

	expectRun(t, `f := func(`+names(255)+`) { return v254 }; out = f(`+args(255)+`)`, nil, 1)
	expectRun(t, `f := func(`+names(255)+`) r { r = v254 }; out = f(`+args(255)+`)`, nil, 1)
	expectRun(t, `f := func(`+names(254)+`, ...r) { return r.len() }; out = f(`+args(255)+`)`, nil, 1)
	expectError(t, `f := func(`+names(256)+`) {}`, nil, "too many function parameters: 256 (max: 255)")
	expectError(t, `f := func(`+names(255)+`, ...r) {}`, nil, "too many function parameters: 256 (max: 255)")

	expectRun(t, `f := func(...xs) { return xs.len() }; out = f(`+args(255)+`)`, nil, 255)
	expectError(t, `f := func(...xs) {}; f(`+args(256)+`)`, nil, "too many arguments in function call: 256 (max: 255)")
	expectError(t, `f := func(...xs) {}; func() { defer f(`+args(256)+`) }()`, nil,
		"too many arguments in function call: 256 (max: 255)")

	expectRun(t, `out = [].push(`+args(255)+`).len()`, nil, 255)
	expectError(t, `out = [].push(`+args(256)+`)`, nil, "too many arguments in member call: 256 (max: 255)")
	expectError(t, `func() { defer [].push(`+args(256)+`) }()`, nil, "too many arguments in member call: 256 (max: 255)")

	expectRun(t, names(255)+` := [`+args(255)+`]; out = v254`, nil, 1)
	expectError(t, names(256)+` := [`+args(256)+`]`, nil, "too many names in destructuring assignment: 256 (max: 255)")
}

// A count the compiler encodes into an operand that is not a language count is checked against the operand's
// width: a closure carries its captured-variable count in two bytes. Past it is a compile error, never a truncated
// count.
func TestOperandWidthLimits(t *testing.T) {
	names := func(n int) string {
		s := make([]string, n)
		for i := range s {
			s[i] = fmt.Sprintf("v%d", i)
		}
		return strings.Join(s, ", ")
	}
	var src strings.Builder
	src.WriteString("f := func() {\n")
	for i := range 65536 {
		fmt.Fprintf(&src, "v%d := 0\n", i)
	}
	src.WriteString("return func() { return [" + names(65536) + "] }\n}")
	// compiled through the public API: the tracing harness is too slow at this size
	_, err := kavun.NewScript([]byte(src.String())).Compile()
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "too many captured variables: 65536 (max: 65535)"), "got: %s", err)
}

// The main function's stack budget is checked before it runs, as a call checks its callee's on entry: past the
// VM's operand stack, the script fails with the same fatal stack_overflow at the top level as inside a function —
// never a contained Go panic.
func TestMainFunctionStackBudget(t *testing.T) {
	args := func(n int) string { return strings.TrimSuffix(strings.Repeat("1,", n), ",") }
	expectRun(t, `out = [`+args(2000)+`].len()`, nil, 2000)
	expectError(t, `out = [`+args(3000)+`]`, nil, "stack_overflow: operand stack")
	expectError(t, `g := func() { return [`+args(3000)+`] }; out = g()`, nil, "stack_overflow: operand stack")

	// fatal: a root recover() does not catch it
	expectError(t, `defer func() { recover() }(); out = [`+args(3000)+`]`, nil, "stack_overflow: operand stack")
}

// An assignment evaluates its right-hand side first, then its target chain left to right, then writes once.
func TestAssignmentTargetEvaluationOrder(t *testing.T) {
	expectRun(t, `
order := []
a := {a: {b: 0}}
f := func() { order.push_in_place("a"); return "a" }
g := func() { order.push_in_place("b"); return "b" }
r := func() { order.push_in_place("r"); return 1 }
a[f()][g()] = r()
out = [order, a.a.b]`, nil, ARR{ARR{"r", "a", "b"}, 1})

	// compound assignment reads the target, then evaluates the right-hand side, then the target chain again
	expectRun(t, `
order := []
a := {a: [10]}
f := func() { order.push_in_place("t"); return "a" }
r := func() { order.push_in_place("r"); return 5 }
a[f()][0] += r()
out = [order, a.a[0]]`, nil, ARR{ARR{"t", "r", "t"}, 15})

	// no depth limit on the target chain
	path := "b.c.d.e.f.g.h.i.j"
	lit := "{}"
	for _, k := range slices.Backward(strings.Split(path, ".")) {
		lit = "{" + k + ": " + lit + "}"
	}
	expectRun(t, `a := `+lit+`; a.`+path+`.k = 1; out = a.`+path+`.k`, nil, 1)
}

// x.name = r on a type that answers x[k] only refuses as not assignable, the same as every other untabled
// property write — never as a malformed index.
func TestPropertyAssignOnIndexOnlyTypes(t *testing.T) {
	for _, src := range []string{`[1, 2]`, `bytes([1, 2])`, `runes("ab")`} {
		tn := map[string]string{`[1, 2]`: "array", `bytes([1, 2])`: "bytes", `runes("ab")`: "runes"}[src]
		expectError(t, `a := `+src+`; a.x = 1`, nil, "not_assignable: type "+tn+" does not support assignment via indexing or field access")
		expectError(t, `a := `+src+`; out = a.x`, nil, `invalid_selector: type `+tn+` has no property "x"`)
	}
}

// The member opcodes survive a bytecode encode/decode round trip: compile once, serialize, decode, run.
func TestMemberOpcodesBytecodeRoundTrip(t *testing.T) {
	src := `
out := []
r := {a: [0, 0]}
r.a[1] = 5
r.b = 2
f := func() { defer out.push_in_place("d") }
f()
xs := [7]
out.push_in_place(r.a[1], r.b)
out.push_in_place(xs...)
`
	file := parse(t, src)
	symTable := compiler.NewSymbolTable()
	for idx, name := range vm.BuiltinFunctionNames {
		symTable.DefineBuiltin(idx, name)
	}
	c := compiler.NewCompiler(compiler.O0(), nil, file.InputFile, symTable, nil, nil, nil)
	require.NoError(t, c.CompileNode(file))
	b := c.Bytecode()

	seen := map[bc.Opcode]bool{}
	for _, ins := range b.MainFunction.Instructions {
		seen[ins.Op] = true
	}
	for _, fn := range b.Static.CompiledFunctions {
		for _, ins := range fn.Instructions {
			seen[ins.Op] = true
		}
	}
	for _, op := range []bc.Opcode{opcodes.CallMember, opcodes.CallMemberSpread, opcodes.DeferMember, opcodes.AccessProperty, opcodes.AssignProperty, opcodes.AssignIndex} {
		require.True(t, seen[op], "script does not exercise %s", op)
	}

	var buf bytes.Buffer
	require.NoError(t, b.Encode(&buf, nil))
	decoded := &vm.Bytecode{}
	require.NoError(t, decoded.Decode(bytes.NewReader(buf.Bytes()), nil))

	globals := make([]core.Value, vm.GlobalsSize)
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	machine.Reset(decoded, globals)
	require.NoError(t, machine.Run())
	sym, _, ok := symTable.Resolve("out", false)
	require.True(t, ok)
	require.Equal(t, kavun.MustValueOf(ARR{"d", 5, 2, 7}), globals[sym.Index])
}

// Every module-owned type is registered by its module (core.ModuleBuilder.Type), so importing kavun — which imports
// every builtin module — registers them all under their Kavun names.
func TestModuleOwnedTypesRegistered(t *testing.T) {
	for id, name := range map[uint8]string{
		value.ExecProcess: "exec.process", value.ExecCommand: "exec.command", value.FsFile: "fs.file",
		value.FinYearFraction: "fin.year_fraction", value.FinTieredRates: "fin.tiered_rates",
		value.FinTieredCharges: "fin.tiered_charges", value.FinDatedRates: "fin.dated_rates",
		value.FinDatedCharges: "fin.dated_charges",
	} {
		require.Equal(t, name, core.Value{Type: id}.TypeName())
	}
}

// A module-owned type answers the free builtins through its own hooks, as an embedder type does
// (core.IsExtensionType): string(x) is its AsString, so the free form and the member agree.
func TestModuleOwnedTypesAnswerFreeBuiltins(t *testing.T) {
	expectRun(t, `p := import("re").pattern("a+"); y := import("fin").year_fraction(31, 365)
out = [string(p) == p.string(), string(y) == y.string(), string(y)]`, nil, ARR{true, true, "31/365"})
	expectError(t, `out = int(import("re").pattern("a"))`, nil, "conversion: cannot convert re.pattern to int")
}

// Values carried by type id or builtin slot survive an encode/decode round trip: a builtin module,
// a module-owned type, a container, a static primitive, a global builtin.
func TestTypeIDsBytecodeRoundTrip(t *testing.T) {
	src := `
math := import("math")
fin := import("fin")
yf := fin.year_fraction(31, 365)
out := [math.hypot(3, 4), yf.string(), type_name(yf), [1, 2].len(), 'x', 1.5]
`
	file := parse(t, src)
	symTable := compiler.NewSymbolTable()
	for idx, name := range vm.BuiltinFunctionNames {
		symTable.DefineBuiltin(idx, name)
	}
	c := compiler.NewCompiler(compiler.O0(), nil, file.InputFile, symTable, nil, nil, nil)
	require.NoError(t, c.CompileNode(file))

	var buf bytes.Buffer
	require.NoError(t, c.Bytecode().Encode(&buf, nil))
	decoded := &vm.Bytecode{}
	require.NoError(t, decoded.Decode(bytes.NewReader(buf.Bytes()), nil))

	globals := make([]core.Value, vm.GlobalsSize)
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	machine.Reset(decoded, globals)
	require.NoError(t, machine.Run())
	sym, _, ok := symTable.Resolve("out", false)
	require.True(t, ok)
	require.Equal(t, kavun.MustValueOf(ARR{5.0, "31/365", "fin.year_fraction", 2, 'x', 1.5}), globals[sym.Index])
}

// A member function read without a call is a bound member: a callable of type_name "function" that dispatches
// exactly as x.name(args) does, with the receiver captured by value at bind time.
func TestBoundMember(t *testing.T) {
	expectRun(t, `f := "ab".upper; out = f()`, nil, "AB")
	expectRun(t, `g := func(h) { return h() }; out = g([3, 1].sort)`, nil, ARR{1, 3})
	expectRun(t, `out = [type_name("ab".upper), is_callable("ab".upper), is_true("ab".upper)]`, nil, ARR{"function", true, true})
	expectRun(t, `out = [format("ab".upper), format("ab".split), format([1].push), "ab".upper.format()]`, nil,
		ARR{"<bound-member:string.upper/0>", "<bound-member:string.split/0+>", "<bound-member:array.push/0+>", "<bound-member:string.upper/0>"})
	expectRun(t, `f := "ab".upper; out = f"{f}"`, nil, "<bound-member:string.upper/0>")
	expectError(t, `out = string("ab".upper)`, nil, "conversion")
	expectError(t, `out = "ab".upper.string()`, nil, "has no method string")

	// equality: the same member of equal receivers
	expectRun(t, `a := [1]; out = [a.len == a.len, [1].len == [1].len, [1].len == [2].len, "a".upper == "a".lower]`, nil, ARR{true, true, false, false})
	expectRun(t, `f := "a".upper; out = [f.copy() == f, f.freeze() == f]`, nil, ARR{true, true})

	// the receiver is captured by value: a heap body is shared, the header (Immutable included) is the bind-time one
	expectRun(t, `a := [1]; f := a.len; a.push_in_place(2); out = f()`, nil, 2)
	expectRun(t, `n := 1; f := n.string; n = 5; out = f()`, nil, "1")
	expectError(t, `a := [1].freeze(); f := a.push_in_place; f(2)`, nil, "(push_in_place) type immutable-array is immutable")

	// callbacks take the fewest form the member's pair accepts (core.CallbackForm)
	expectRun(t, `out = ["a", "x"].map("abc".has_prefix)`, nil, ARR{true, false})
	expectRun(t, `out = [1, 2].map("ab".repeat)`, nil, ARR{"ab", "abab"})
	expectRun(t, `d := dict({a: 1}); out = ["a", "z"].keep_if(d.contains)`, nil, ARR{"a"})
	expectRun(t, `out = ["a", "z"].keep_if("abc".contains)`, nil, ARR{"a"})
	expectError(t, `out = ["a"].keep_if("abc".upper)`, nil, "(keep_if) argument first expects type f/1 or f/2, got <bound-member:string.upper/0>")

	// only dot access binds; assignment, index access, record fields and unknown names are unchanged
	expectError(t, `a := [1]; a.len = 1`, nil, "not_assignable: type array does not support assignment via indexing or field access")
	expectError(t, `d := dict({a: 1}); d.len = 1`, nil, "invalid_selector: type dict has no property len")
	expectError(t, `out = [1]["len"]`, nil, "(index access) expected int, got string")
	expectRun(t, `r := {len: 7}; out = r.len`, nil, 7)
	expectError(t, `out = [1].nope`, nil, `invalid_selector: type array has no property "nope"`)
}

// TestCallbackForm pins how a callback member calls a callable: with the FEWEST form its pair (arity, variadic)
// accepts — an element callback f/1 when it accepts one argument, else f/2, else refused; reduce f/2, else f/3. The
// pair alone decides, so a script function, a builtin and a bound member with the same pair are called alike, and a
// lambda is the one way to call a callable in another form.
func TestCallbackForm(t *testing.T) {
	// element callbacks, one row per pair
	expectRun(t, `out = [5, 6].map(func(x) { return x })`, nil, ARR{5, 6})                                                // (1, no): f/1
	expectRun(t, `out = [5, 6].map(func(i, x) { return [i, x] })`, nil, ARR{ARR{0, 5}, ARR{1, 6}})                        // (2, no): f/2
	expectRun(t, `out = [5, 6].map(func(x, ...a) { return [x, a] })`, nil, ARR{ARR{5, ARR{}}, ARR{6, ARR{}}})             // (1, yes): f/1
	expectRun(t, `out = [5, 6].map(func(...a) { return a })`, nil, ARR{ARR{5}, ARR{6}})                                   // (0, yes): f/1
	expectRun(t, `out = [5, 6].map(func(i, x, ...a) { return [i, x, a] })`, nil, ARR{ARR{0, 5, ARR{}}, ARR{1, 6, ARR{}}}) // (2, yes): f/2
	expectError(t, `out = [5].map(func() { return 0 })`, nil, "invalid_argument_type: (map) argument first expects type f/1 or f/2, got <compiled-function:anonymous@test:1:15/0>")
	expectError(t, `out = [5].map(func(a, b, c) { return 0 })`, nil, "invalid_argument_type: (map) argument first expects type f/1 or f/2, got <compiled-function:anonymous@test:1:15/3>")
	// natives are read by the same rule: min (1, yes), int (0, yes), contains (1, yes), has_prefix (1, yes), push (0, yes)
	expectRun(t, `out = [3, 1].map(min)`, nil, ARR{3, 1})
	expectRun(t, `out = ["1", "2"].map(int)`, nil, ARR{1, 2})
	expectRun(t, `s := "abc"; out = ["a", "z"].keep_if(s.contains)`, nil, ARR{"a"})
	expectRun(t, `out = ["a", "x"].map("ab".has_prefix)`, nil, ARR{true, false})
	expectRun(t, `out = [5, 6].map([].push)`, nil, ARR{ARR{5}, ARR{6}})
	expectError(t, `out = ["a"].map("ab".upper)`, nil, "invalid_argument_type: (map) argument first expects type f/1 or f/2, got <bound-member:string.upper/0>")
	// the other element-callback members and a dict (its element is the key; f/2 receives (key, value))
	expectRun(t, `out = [[5, 6].any(func(x, ...a) { return x == 6 }), [5, 6].all(func(...a) { return a[0] > 4 })]`, nil, ARR{true, true})
	expectRun(t, `out = [[5, 6].index_if(func(x, ...a) { return x == 6 }), [5, 6, 7].count_if(func(...a) { return a[0] > 5 })]`, nil, ARR{1, 2})
	expectRun(t, `n := 0; [5, 6].for_each(func(x, ...a) { n += x }); out = n`, nil, 11)
	expectRun(t, `out = dict({a: 1, b: 2}).count_if(func(k, ...r) { return k == "a" && r == [] })`, nil, 1)
	expectRun(t, `out = dict({a: 1, b: 2}).count_if(func(k, v) { return v > 1 })`, nil, 1)

	// reduce: f/2 receives (acc, element), f/3 (acc, index, element) — on a dict (acc, key) / (acc, key, value)
	expectRun(t, `out = [1, 2, 3].reduce(0, func(acc, x) { return acc + x })`, nil, 6)
	expectRun(t, `out = [1, 2, 3].reduce(0, func(acc, i, x) { return acc + i })`, nil, 3)
	expectRun(t, `out = dict({a: 1, b: 2}).reduce(0, func(acc, k, v) { return acc + v })`, nil, 3)
	expectRun(t, `out = [1, 2].reduce(0, func(acc, ...r) { return acc + r[0] })`, nil, 3)    // (1, yes): f/2
	expectRun(t, `out = [1, 2].reduce(0, func(...r) { return r[0] + r[1] })`, nil, 3)        // (0, yes): f/2
	expectRun(t, `out = [5, 6].reduce(0, func(acc, x, ...r) { return acc + x })`, nil, 11)   // (2, yes): f/2
	expectRun(t, `out = [5, 6].reduce(0, func(acc, i, x, ...r) { return acc + i })`, nil, 1) // (3, yes): f/3
	expectRun(t, `out = [1, 5, 2].reduce(0, max)`, nil, 5)                                   // (1, yes): f/2
	expectError(t, `out = [1].reduce(0, func(acc) { return acc })`, nil, "invalid_argument_type: (reduce) argument second expects type f/2 or f/3, got <compiled-function:anonymous@test:1:21/1>")
	expectError(t, `out = [1].reduce(0, "ab".upper)`, nil, "invalid_argument_type: (reduce) argument second expects type f/2 or f/3, got <bound-member:string.upper/0>")
}

// A builtin module is a value of type module: read-only, dot access only, a miss raises naming the module.
func TestModuleValue(t *testing.T) {
	expectRun(t, `math := import("math"); out = [type_name(math), format(math), f"{math}", f"{math:T}", math.format()]`, nil,
		ARR{"module", `import("math")`, `import("math")`, "module", `import("math")`})
	expectRun(t, `math := import("math"); out = [math == math, math == import("math"), math != import("json"), is_true(math), math.is_true()]`, nil,
		ARR{true, true, true, true, true})
	expectRun(t, `math := import("math"); out = [math.copy() == math, math.freeze() == math]`, nil, ARR{true, true})
	expectError(t, `math := import("math"); out = string(math)`, nil, "conversion")
	expectError(t, `math := import("math"); out = math.string()`, nil, "invalid_method: module 'math' has no member 'string'")

	// members: functions answer the same builtin-function value every time, constants their value
	expectRun(t, `math := import("math"); out = [math.cbrt(27), math.pi > 3, math.cbrt == math.cbrt, format(math.cbrt)]`, nil,
		ARR{3.0, true, true, "<builtin-function:math.cbrt/1>"})
	expectRun(t, `math := import("math"); out = [8, 27].map(math.cbrt)`, nil, ARR{2.0, 3.0})

	// a pure function with constant arguments whose result would be NaN/±Inf raises at run time at every level: the
	// optimizer's speculative fold neither folds it into a value nor fails the compile
	for _, o := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O1(), compiler.O2(), compiler.O3()} {
		expectError(t, `math := import("math"); out = math.acos(2.0)`, Opts().Optimize(o), "invalid_value: (math.acos) the result is not a number")
		expectError(t, `out = import("math").exp2(2000.0) + 1`, Opts().Optimize(o), "invalid_value: (math.exp2) the result is infinite")
		expectRun(t, `math := import("math"); out = math.acos(1.0) + math.hypot(3, 4)`, Opts().Optimize(o), 5.0)
	}

	// a miss raises, as a selector and as a call; nothing is assignable
	expectError(t, `math := import("math"); out = math.pii`, nil, "invalid_selector: module 'math' has no member 'pii'")
	expectError(t, `math := import("math"); out = math.pii()`, nil, "invalid_method: module 'math' has no member 'pii'")
	expectError(t, `math := import("math"); math.pi = 1`, nil, "not_assignable: module 'math' is read-only: cannot assign member 'pi'")
	expectError(t, `math := import("math"); math["pi"] = 1`, nil, "not_assignable: module 'math' is read-only: cannot assign member 'pi'")
	// a string index reads the member, as the selector does
	expectRun(t, `math := import("math"); out = math["pi"] == math.pi`, nil, true)
	expectRun(t, `math := import("math"); out = math["cbrt"](8)`, nil, 2.0)
	expectRun(t, `math := import("math"); out = math[?"pii"]`, nil, core.Undefined)
	expectError(t, `math := import("math"); out = math["pii"]`, nil, "invalid_selector: module 'math' has no member 'pii'")
	expectError(t, `math := import("math"); out = math[1]`, nil, "invalid_index_type: (key access) expected string, got int")
	expectError(t, `math := import("math"); out = math[?1]`, nil, "invalid_index_type")

	// len, in and for-in see the members, sorted by name
	expectRun(t, `math := import("math"); out = [len(math), "pi" in math, "nope" in math]`, nil, ARR{61, true, false})
	expectRun(t, `h := import("hex"); out = []; for k, v in h { out.push_in_place(k) }`, nil, ARR{"decode", "encode"})

	// a module is code, not data: the value codec refuses it on encode, inside a container, and on decode
	def, ok := core.LookupModule("math")
	require.True(t, ok)
	const reason = "value type module does not support binary encoding"
	_, err := def.New().EncodeBinary()
	require.Equal(t, "binary_encoding: "+reason, err.Error())
	_, err = core.NewArrayValue([]core.Value{def.New()}, false).EncodeBinary()
	require.Equal(t, "binary_encoding: array element at index 0: "+reason, err.Error())
	decoded := core.IntValue(7)
	err = decoded.DecodeBinary([]byte{value.ModuleMath, 1})
	require.Equal(t, "binary_encoding: "+reason, err.Error())
	require.Equal(t, core.IntValue(7), decoded)
}

// An int counts nanoseconds when its member says so: int and float build a duration in a unit, an int reads one in a
// unit, a string parses one, an int renders one. Builds are exact on int, round to the nearest ns on float; overflow
// and NaN raise.
func TestDurationMembers(t *testing.T) {
	expectRun(t, `out = [1.nanoseconds(), 1.microseconds(), 1.milliseconds(), 1.seconds(), 1.minutes(), 1.hours(), 1.days(), 1.weeks()]`, nil,
		ARR{1, 1000, 1000000, 1000000000, 60000000000, 3600000000000, 86400000000000, 604800000000000})
	expectRun(t, `out = [1.5.hours(), 0.5.nanoseconds(), (-1.5).milliseconds(), 2.weeks() == 14.days()]`, nil, ARR{5400000000000, 1, -1500000, true})
	expectRun(t, `d := 90.minutes(); out = [d.in_hours(), d.in_minutes(), d.in_seconds(), 1800000000000.in_hours(), 1000000.in_seconds(), 1.days().in_weeks() < 0.15]`, nil,
		ARR{1.5, 90.0, 5400.0, 0.5, 0.001, true})
	expectRun(t, `out = [1.microseconds().in_microseconds(), 1.milliseconds().in_milliseconds(), 1.days().in_days()]`, nil, ARR{1.0, 1.0, 1.0})
	expectRun(t, `out = [1800000000000.duration_string(), 90.minutes().duration_string(), 0.duration_string()]`, nil, ARR{"30m0s", "1h30m0s", "0s"})
	expectRun(t, `out = ["1ns".nanoseconds(), "1ms".nanoseconds(), "1h30m".nanoseconds() == 90.minutes(), "-1.5h".nanoseconds(), "bad".nanoseconds(7)]`, nil,
		ARR{1, 1000000, true, -5400000000000, 7})
	expectRun(t, `t := time("2026-01-02T03:04:05Z"); out = [(t + 30.seconds()).string(), (t + 1.days()) - t == 1.days()]`, nil, ARR{"2026-01-02T03:04:35Z", true})

	expectError(t, `out = "bad".nanoseconds()`, nil, "conversion: cannot convert string to nanoseconds")
	expectError(t, `out = 9223372037.seconds()`, nil, "invalid_value: (seconds) the duration overflows int")
	expectError(t, `out = 1e300.hours()`, nil, "invalid_value: (hours) the duration overflows int")
	expectError(t, `out = float("nan").seconds()`, nil, "invalid_value: (seconds) the duration is not a number")
	expectError(t, `out = 1.seconds(1)`, nil, "wrong_num_arguments")
}

// A builtin member name is bound only once something answers it: every name in core/member/members is a Methods or
// Properties entry of some registered type or module. A placeholder name is not reserved ahead of its member — the
// id stays a free reserve until then (embedders bind their own from member.FirstUserDefined).
func TestEveryBuiltinMemberNameIsAnswered(t *testing.T) {
	answered := map[member.ID]bool{}
	for i := range core.ValueTypes {
		d := &core.ValueTypes[i]
		for id, m := range d.Methods {
			if m.Fn != nil {
				answered[member.ID(id)] = true
			}
		}
		for id, p := range d.Properties {
			if p.Get != nil || p.Set != nil {
				answered[member.ID(id)] = true
			}
		}
	}
	for id := member.ID(1); id < member.FirstUserDefined; id++ {
		if name := id.String(); name != "" {
			require.True(t, answered[id], "builtin member name %q (id %d) is bound but nothing answers it", name, id)
		}
	}
}

// TestArgCountErrorNames pins the name a native count error reports: the bare member name on a core type, the
// "<type>.<member>" of a module-owned type (its type name carries the module prefix), the module-qualified name of a
// module function — on the call path and on the function value alike.
func TestArgCountErrorNames(t *testing.T) {
	expectError(t, `"ab".upper(1)`, nil, "wrong_num_arguments: (upper) expected (), got 1 argument")
	expectError(t, `import("re").pattern("a").find()`, nil, "wrong_num_arguments: (re.pattern.find) expected (s[, count]), got 0 arguments")
	expectError(t, `import("rand").generator(1).draw_int(1, 2, 3)`, nil, "wrong_num_arguments: (rand.generator.draw_int) expected () | (hi) | (lo, hi), got 3 arguments")
	expectError(t, `import("math").cbrt()`, nil, "wrong_num_arguments: (math.cbrt) expected (x), got 0 arguments")
	expectError(t, `f := import("math").cbrt; f(1, 2)`, nil, "wrong_num_arguments: (math.cbrt) expected (x), got 2 arguments")
	expectError(t, `f := "ab".upper; f(1)`, nil, "wrong_num_arguments: (upper) expected (), got 1 argument")
}

// TestArgCountSingleSource pins that a wrong_num_arguments error has one source only — core.ArgCountError (the
// dispatcher's checker: every native callable, a host hook reporting through it, and the VM's script-function paths
// through CompiledFunction.ArgCountError). Outside package errs, errs.NewWrongNumArgumentsError may only be CALLED, and
// only from that site — never taken as a function value (an alias would be a third source) — and
// errs.KindWrongNumArguments is never named, so no error of that kind is built by hand (&errs.Error{Kind: …},
// errs.NewRecoverableError(…)). A table entry refuses its count with core.ErrArgCount instead. Test files are not
// scanned: they build errors of every kind on purpose.
func TestArgCountSingleSource(t *testing.T) {
	allowed := map[string]bool{
		"core/arg_count.go:ArgCountError": true, // the checker; the VM's script paths reach it via CompiledFunction.ArgCountError
	}
	kindAllowed := map[string]bool{"core/arg_count.go": true}
	found := map[string]bool{}
	fset := gotoken.NewFileSet()
	err := filepath.WalkDir(".", func(path string, d iofs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "tmp" || path == "errs") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := goparser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		file := filepath.ToSlash(path)
		// site answers "<file>:<enclosing function>" for a node, or "<file>:" at package level
		site := func(n goast.Node) string {
			for _, decl := range f.Decls {
				if fn, ok := decl.(*goast.FuncDecl); ok && fn.Pos() <= n.Pos() && n.End() <= fn.End() {
					return file + ":" + fn.Name.Name
				}
			}
			return file + ":"
		}
		called := map[*goast.SelectorExpr]bool{}
		goast.Inspect(f, func(n goast.Node) bool {
			if call, ok := n.(*goast.CallExpr); ok {
				if sel, ok := call.Fun.(*goast.SelectorExpr); ok {
					called[sel] = true
				}
			}
			return true
		})
		goast.Inspect(f, func(n goast.Node) bool {
			sel, ok := n.(*goast.SelectorExpr)
			if !ok {
				return true
			}
			at := fset.Position(sel.Pos())
			switch sel.Sel.Name {
			case "NewWrongNumArgumentsError":
				s := site(sel)
				require.True(t, called[sel], "errs.NewWrongNumArgumentsError taken as a value at %s (%s): an alias is a third source", s, at)
				require.True(t, allowed[s], "errs.NewWrongNumArgumentsError called from %s (%s): a table entry returns core.ErrArgCount, a host hook reports through core.ArgCountError", s, at)
				found[s] = true
			case "KindWrongNumArguments":
				require.True(t, kindAllowed[file], "errs.KindWrongNumArguments named at %s: a wrong_num_arguments error is built by core.ArgCountError or the VM's script paths only", at)
			}
			return true
		})
		return nil
	})
	require.NoError(t, err)
	for s := range allowed {
		require.True(t, found[s], "allowed site %s no longer calls errs.NewWrongNumArgumentsError: drop it from the list", s)
	}
}

// TestMemberTemplateParity pins the naming rule of docs/conventions.md: a member name shared by two or more types
// means the same thing on each, so it has the SAME signature template everywhere — code holding a value of unknown
// type can call it without a type check. Every Methods table of core.ValueTypes is walked (builtin and module-owned
// types; a module's own table holds its functions, not members, and is skipped). The exception table is the record
// of every deliberate divergence: the listed types may differ from the rest, and an exception that no longer
// diverges fails, so the table cannot go stale.
func TestMemberTemplateParity(t *testing.T) {
	const operation = "a pattern is an operation, not a sequence: its members take the subject text as their argument"
	exceptions := map[string]struct {
		types  []uint8
		reason string
	}{
		"split":   {[]uint8{value.RePattern}, operation},
		"replace": {[]uint8{value.RePattern}, operation},
	}

	// templates[name][type] = the template that type declares for name
	templates := map[string]map[uint8]string{}
	for i := range core.ValueTypes {
		typ := uint8(i)
		if core.ModuleByType(typ) != nil {
			continue
		}
		for id, m := range core.ValueTypes[i].Methods {
			if m.Fn == nil {
				continue
			}
			name := member.ID(id).String()
			if templates[name] == nil {
				templates[name] = map[uint8]string{}
			}
			templates[name][typ] = m.Sig.Template()
		}
	}

	for name, byType := range templates {
		if len(byType) < 2 {
			continue
		}
		exc, isException := exceptions[name]
		rest, excepted := map[string][]uint8{}, map[string]bool{}
		for typ, tpl := range byType {
			if slices.Contains(exc.types, typ) {
				excepted[tpl] = true
				continue
			}
			rest[tpl] = append(rest[tpl], typ)
		}
		if len(rest) > 1 {
			t.Errorf("member %q has different templates on different types: %v (type ids)", name, rest)
		}
		if isException {
			diverges := len(excepted) > 1
			for tpl := range rest {
				diverges = diverges || len(excepted) > 0 && !(len(excepted) == 1 && excepted[tpl])
			}
			require.True(t, diverges, "exception %q (%s) no longer diverges: remove it from the table", name, exc.reason)
		}
	}
	for name := range exceptions {
		require.True(t, len(templates[name]) >= 2, "exception %q names a member fewer than two types declare", name)
	}
}

// TestFreeConversionParity pins the conversion rule of docs/types.md: the free spelling T(x) is the conversion
// x.T(). Every conversion builtin is called on a sample of every type that has a Methods table (builtin,
// callable kinds, every module, module-owned) plus record and edge values, and compared with the member called
// through the dispatcher. Where the type has the conversion member — the pure T entry with the conversion template
// ([default]) — both must answer equal values (== and the same type_name) or raise the same kind. Where it has none
// (rand.generator has no int: its draws are draw_int and friends), the free form must refuse with a
// conversion error ("no conversion exists"), module-owned types as much as builtin ones. The exception table holds the free-only cells, each with its reason; an exception that no
// longer diverges fails, so the table cannot go stale.
func TestFreeConversionParity(t *testing.T) {
	src := `
fin := import("fin")
rand := import("rand")
out = [undefined, true, false, byte(0), b'A', b'\xff', '\x00', '8', 'є', '\udce9', 0, 5, -1, 300, 1.5, 0.0,
	float("nan"), float("inf"), 0d, 1.5d, t"2024-01-02T03:04:05Z", time(), d"2024-01-02", date(), error(1), error("x"),
	"", "12", "abc", "true", "1.5", "2024-01-02", "2024-01-02T03:04:05Z", u"", u"12", u"2024-01-02",
	"f81d4fae-7dec-11d0-a765-00a0c91e6bf6", u"{F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6}", uuid(), uuid("c232ab00-9414-11ec-b3c8-9f6bdeced846"),
	uuid("919108f7-52d1-4320-9bac-f847db4148a8"), b"0123456789abcdef",
	bytes(), bytes("ab"), b"\xff", [], [1, 2], [["a", 1]], [b'A'], freeze([1, [2]]), dict(), dict({a: 1}),
	dict({year: 2024, month: 1, day: 2}), {}, {a: 1}, {year: 2024, month: 1, day: 2}, range(0, 3), range(0, 0),
	range(0, 300), len, func(x) { return x }, "a".upper,
	fin.year_fraction(1, 2), fin.tiered_rates(), fin.tiered_charges(), fin.dated_rates(), fin.dated_charges(),
	import("re").pattern("a"), rand.generator(1)]
`
	c, err := kavun.NewScript([]byte(src), "out").Compile()
	require.NoError(t, err)
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	require.NoError(t, c.Run(machine))
	out, _ := c.Get("out")
	samples, _ := out.AsArray()
	samples = append(samples, core.NewBuiltinClosureValue("f", core.SignatureOf(0, false), func(core.VM, []core.Value) (core.Value, error) { return core.Undefined, nil }))
	file, err := os.CreateTemp(t.TempDir(), "parity")
	require.NoError(t, err)
	defer file.Close()
	proc, err := os.FindProcess(1 << 30)
	require.NoError(t, err)
	require.NoError(t, proc.Release())
	samples = append(samples, fs.NewFileValue(file), exec.NewCommandValue(osexec.Command("kavun-no-such-program")),
		exec.NewProcessValue(proc))
	for _, name := range core.ModuleNames() {
		def, _ := core.LookupModule(name)
		samples = append(samples, def.New())
	}

	// the free-only cells: the type reaches the conversion only through the free form
	const recordFree = "record has no members by design: it reaches the conversions through the free forms"
	exceptTypes := map[uint8]string{value.Record: recordFree}
	type cell struct {
		typ  uint8
		name string
	}
	// none today; an entry is a (type, conversion) cell with its reason
	exceptCells := map[cell]string{}

	conversions := []string{"bool", "int", "float", "decimal", "byte", "rune", "string", "runes", "bytes", "array",
		"dict", "record", "time", "date", "uuid"}
	free := map[string]*core.BuiltinFunction{}
	for _, f := range core.BuiltinFunctions {
		if f != nil && f.Module == "" && slices.Contains(conversions, f.Name) {
			free[f.Name] = f
		}
	}
	require.Equal(t, len(conversions), len(free))
	// the list is exactly member.IsConversion's set: every member id it holds, and no other
	for id := member.ID(1); id < member.FirstUserDefined; id++ {
		require.Equal(t, slices.Contains(conversions, id.String()), member.IsConversion(id), id.String())
	}

	kindOf := func(err error) string {
		if e := errs.AsError(err); e != nil {
			return e.Kind
		}
		return err.Error()
	}
	render := func(v core.Value, err error) string {
		if err != nil {
			return "raise " + kindOf(err)
		}
		return v.TypeName() + " " + v.String()
	}
	same := func(a core.Value, aerr error, b core.Value, berr error) bool {
		if aerr != nil || berr != nil {
			return aerr != nil && berr != nil && kindOf(aerr) == kindOf(berr)
		}
		if a.TypeName() != b.TypeName() {
			return false
		}
		// NaN is the one value unequal to itself: an identical render of the same type is the same value there
		return a.Equal(b) || strings.Contains(a.String(), "NaN") && a.String() == b.String()
	}

	covered, seen := map[uint8]bool{}, map[cell]bool{}
	agreed, refused := 0, 0
	for _, x := range samples {
		covered[x.Type] = true
		if _, ok := exceptTypes[x.Type]; ok {
			continue
		}
		for _, name := range conversions {
			id := member.Lookup(name)
			label := fmt.Sprintf("%s(%s)", name, x.String())
			fr, ferr := free[name].Call(machine, []core.Value{x})
			mr, merr := x.CallMember(machine, id, name, nil)
			if reason, ok := exceptCells[cell{x.Type, name}]; ok {
				seen[cell{x.Type, name}] = true
				require.False(t, same(fr, ferr, mr, merr), "exception %s (%s) no longer diverges: remove it from the table", label, reason)
				continue
			}
			ms := core.ValueTypes[x.Type].Methods
			if int(id) < len(ms) && ms[id].Fn != nil { // registration holds a conversion entry pure with ([default])
				require.True(t, same(fr, ferr, mr, merr), "%s: free %s, member %s", label, render(fr, ferr), render(mr, merr))
				agreed++
			} else {
				require.True(t, ferr != nil && kindOf(ferr) == errs.KindConversion && strings.Contains(ferr.Error(), "no conversion exists"),
					"%s has no conversion member: free must refuse, got %v", label, ferr)
				refused++
			}
		}
	}
	for c, reason := range exceptCells {
		require.True(t, seen[c], "exception %s on type %d (%s) has no sample", c.name, c.typ, reason)
	}
	for id := range int(value.FirstUserDefinedType) {
		if core.ValueTypes[id].Methods != nil || uint8(id) == value.Record {
			require.True(t, covered[uint8(id)], "type %d has no sample", id)
		}
	}
	t.Logf("%d cells agree with the member, %d refused without one", agreed, refused)
}

// TestFreeConversionFollowsMember pins the cells the free conversions answer by calling the member — the ones they
// answered differently before they did — and the scalar bytes()/array() members.
func TestFreeConversionFollowsMember(t *testing.T) {
	// bytes on the scalars: a rune its encoding, an escape its one octet, a byte itself
	expectRun(t, `out = '8'.bytes()`, nil, []byte{'8'})
	expectRun(t, `out = 'є'.bytes()`, nil, []byte{0xD1, 0x94})
	expectRun(t, `out = '\udce9'.bytes()`, nil, []byte{0xE9})
	expectRun(t, `out = bytes('\udce9')`, nil, []byte{0xE9})
	expectRun(t, `out = b'\xff'.bytes()`, nil, []byte{0xFF})
	expectRun(t, `out = b'A'.bytes('x')`, nil, []byte{'A'}) // total: the default is never used
	expectError(t, `b'A'.bytes(1, 2)`, nil, "wrong_num_arguments")

	// array is universal: a value without elements is one element
	expectRun(t, `out = 5.array()`, nil, ARR{int64(5)})
	expectRun(t, `out = array(5)`, nil, ARR{int64(5)})
	expectRun(t, `out = true.array()`, nil, ARR{true})
	expectRun(t, `out = 'a'.array()`, nil, ARR{'a'})
	expectRun(t, `out = d"2024-01-02".array().len()`, nil, int64(1))
	expectRun(t, `out = error(1).array()[0].value()`, nil, int64(1))
	expectRun(t, `out = len.array().len()`, nil, int64(1))
	expectRun(t, `out = func(){}.array().len()`, nil, int64(1))
	expectRun(t, `out = "a".upper.array().len()`, nil, int64(1))
	expectRun(t, `out = import("math").array().len()`, nil, int64(1))
	expectRun(t, `out = import("re").pattern("a").array().len()`, nil, int64(1))
	expectRun(t, `a := 5.array(); a.push_in_place(6); out = a`, nil, ARR{int64(5), int64(6)}) // a new, mutable array
	expectError(t, `5.array(1, 2)`, nil, "wrong_num_arguments")
	expectError(t, `undefined.array()`, nil, "conversion")
	expectError(t, `array(undefined)`, nil, "conversion")

	// the cells the free form refused before it called the member
	expectRun(t, `out = string(d"2024-01-02")`, nil, "2024-01-02")
	expectRun(t, `out = runes(d"2024-01-02")`, nil, []rune("2024-01-02"))
	expectRun(t, `out = int(d"2024-01-02")`, nil, int64(19724))
	expectRun(t, `out = bytes(range(0, 3))`, nil, []byte{0, 1, 2})
	expectRun(t, `out = bool(error(1))`, nil, true)

	// a generator has no conversion to a draw's type: the free form refuses (it never reached a draw), and the draws
	// are draw_*, never a conversion's name
	expectError(t, `int(import("rand").generator(1))`, nil, "conversion")
	expectError(t, `float(import("rand").generator(1))`, nil, "conversion")
	expectError(t, `bytes(import("rand").generator(1))`, nil, "conversion")
	expectError(t, `import("rand").generator(1).int()`, nil, "invalid_method")
	expectError(t, `import("rand").generator(1).float()`, nil, "invalid_method")
	expectError(t, `import("rand").generator(1).bytes(4)`, nil, "invalid_method")

	// a module-owned type converts like a builtin one: through its members, never its hooks
	expectRun(t, `out = runes(import("re").pattern("a+"))`, nil, []rune("a+"))
	expectRun(t, `out = import("fin").year_fraction(1, 2).runes()`, nil, []rune("1/2"))
	expectError(t, `int(import("re").pattern("a"))`, nil, "cannot convert re.pattern to int: no conversion exists")

	// record reaches the conversions through the free forms only
	expectRun(t, `out = array({a: 1})`, nil, ARR{ARR{"a", int64(1)}})
	expectRun(t, `out = dict({a: 1}).keys()`, nil, ARR{"a"})
	expectRun(t, `out = date({year: 2024, month: 1, day: 2}).string()`, nil, "2024-01-02")
	expectError(t, `int({a: 1})`, nil, "conversion")
}

// callableEntry is one callable of the runtime tables, as walkCallables finds it.
type callableEntry struct {
	label string              // the name TestMemberArity reports: type.member, module.member, a builtin's qualified name
	key   string              // owner.name — the row key of TestMultiFormCoverage without its "/count"
	owner string              // the type name, the module name, or "builtin" for a free builtin
	kind  reference.OwnerKind // what owner is: a type, a module, or the builtins block
	typ   uint8               // a type's member: the receiver's type id
	sig   core.Signature      // what the dispatcher checks
	pure  bool                // the entry's purity claim
	world bool                // a world module's function (fs, exec, os, io, clock): its accepted counts must not run
	call  func(args []core.Value) error
}

// shapeOf answers the count set a callable's Signature declares: its template parsed by package signature, or — for an
// entry built by core.SignatureOf, which has no template — the bare pair (exactly the arity, or any count from it
// when variadic).
func shapeOf(t *testing.T, sig core.Signature) signature.Shape {
	t.Helper()
	if sig.Template() == "" {
		return signature.Shape{Arity: sig.Arity(), Variadic: sig.IsVariadic(), HasRest: sig.IsVariadic(), RestFrom: sig.Arity()}
	}
	sh, err := signature.Parse(sig.Template())
	require.NoError(t, err, sig.Template())
	return sh
}

// walkCallables answers every callable the runtime tables hold, each with a call through the dispatcher: every entry
// of every Methods table — each builtin type's (on a sample receiver, a fresh mutable deep copy per call), each
// module-owned type's, each module's — and every slot of core.BuiltinFunctions (free builtins and module functions).
// TestMemberArity and TestMultiFormCoverage share it, so the two cannot disagree on what callables exist. The sample
// receivers include the world-handle types, built so that calling any member with probe arguments is harmless; a type
// with a Methods table and no sample fails the walk.
func walkCallables(t *testing.T) []callableEntry {
	src := `
fin := import("fin")
out = [undefined, true, byte(1), 'a', 1, 1.5, decimal("1.5"), time("2026-01-02T03:04:05Z"), d"2026-01-02", error("x"),
	"ab", runes("ab"), bytes("ab"), [1, 2], range(0, 3), dict({a: 1}), uuid("c232ab00-9414-11ec-b3c8-9f6bdeced846"),
	fin.year_fraction(31, 365), fin.tiered_rates("0:0.005, 1000:0.007"),
	fin.tiered_charges([{from: 0, rate: 0.01d, fixed: 2}], 0, 0), fin.dated_rates("2026-01-01:0.04, 2026-07-01:0.02"),
	fin.dated_charges("2024-01-01:25.00, 2025-01-01:30.00"), len, func(x) { return x }, "a".upper,
	import("re").pattern("a"), import("rand").generator(1)]
`
	c, err := kavun.NewScript([]byte(src), "out").Compile()
	require.NoError(t, err)
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	require.NoError(t, c.Run(machine))
	out, _ := c.Get("out")
	samples, _ := out.AsArray()
	samples = append(samples, core.NewBuiltinClosureValue("f", core.SignatureOf(0, false), func(core.VM, []core.Value) (core.Value, error) { return core.Undefined, nil }))
	// the world-handle types: a regular temp file (chdir into it fails), a command for a program that does not exist
	// (run fails), a RELEASED process (kill and signal answer "already released" instead of reaching a real pid)
	file, err := os.CreateTemp(t.TempDir(), "arity")
	require.NoError(t, err)
	t.Cleanup(func() { file.Close() })
	proc, err := os.FindProcess(1 << 30)
	require.NoError(t, err)
	require.NoError(t, proc.Release())
	samples = append(samples, fs.NewFileValue(file), exec.NewCommandValue(osexec.Command("kavun-no-such-program")),
		exec.NewProcessValue(proc))
	worldModules := map[string]bool{"fs": true, "exec": true, "os": true, "io": true, "clock": true}

	var entries []callableEntry

	// the Methods tables of the builtin and module-owned types, through Value.CallMember
	covered := map[uint8]bool{}
	for _, recv := range samples {
		covered[recv.Type] = true
		for id, e := range core.ValueTypes[recv.Type].Methods {
			if e.Fn == nil {
				continue
			}
			mid := member.ID(id)
			label := recv.TypeName() + "." + mid.String()
			entries = append(entries, callableEntry{label: label, key: label, owner: recv.TypeName(), kind: reference.OwnerType, typ: recv.Type, sig: e.Sig, pure: e.Pure,
				call: func(args []core.Value) error {
					r, err := recv.Copy(true)
					require.NoError(t, err)
					r.Immutable = false
					_, err = r.CallMember(machine, mid, mid.String(), args)
					return err
				}})
		}
	}
	for id := range int(value.FirstUserDefinedType) {
		if core.ValueTypes[id].Methods != nil && core.ModuleByType(uint8(id)) == nil {
			require.True(t, covered[uint8(id)], "type %d has a Methods table and no sample", id)
		}
	}

	// every module's own table (its functions and the universal members), through Value.CallMember on the module
	for _, name := range core.ModuleNames() {
		def, _ := core.LookupModule(name)
		mod := def.New()
		for id, e := range core.ValueTypes[def.Type].Methods {
			if e.Fn == nil {
				continue
			}
			mid := member.ID(id)
			label := name + "." + mid.String()
			entries = append(entries, callableEntry{label: label, key: label, owner: name, kind: reference.OwnerModule, sig: e.Sig, pure: e.Pure, world: worldModules[name],
				call: func(args []core.Value) error {
					_, err := mod.CallMember(machine, mid, mid.String(), args)
					return err
				}})
		}
	}

	// every builtin-function slot (free builtins and module functions), through the builtin value's Call
	for slot, f := range core.BuiltinFunctions {
		if f == nil {
			continue
		}
		fn := core.BuiltinFunctionValue(uint64(slot))
		owner, kind := f.Module, reference.OwnerModule
		if owner == "" {
			owner, kind = "builtin", reference.OwnerBuiltins
		}
		entries = append(entries, callableEntry{label: f.QualifiedName(), key: owner + "." + f.Name, owner: owner, kind: kind,
			sig: f.Sig, pure: f.Pure, world: worldModules[f.Module],
			call: func(args []core.Value) error {
				_, err := fn.Call(machine, args)
				return err
			}})
	}
	return entries
}

// TestMemberArity is the count probe — the dispatcher checks the floor, bodies keep bounds and gaps: every callable
// walkCallables finds (every entry of every Methods table — each builtin type's, each module-owned type's, each
// module's — and every slot of core.BuiltinFunctions) is called THROUGH THE DISPATCHER with every argument count
// 0 … max+1 (max from the template's signature.Shape.Max; for an open set, one past the start of its open run). The
// call must answer wrong_num_arguments exactly where Shape.Accepts refuses the count: a refusal for an accepted count is a gap bug
// in the body, an acceptance of a refused count a forgotten bound. Arguments are undefined, so an accepted count fails,
// if at all, on its argument types. Accepted counts run only where that is harmless: the sample receivers (world
// handles built to fail safely), and every function except those of the world modules (fs, exec, os, io, clock), which
// see their refused counts only.
func TestMemberArity(t *testing.T) {
	entries := walkCallables(t)
	perOwner := map[string]int{}
	for _, c := range entries {
		perOwner[c.owner]++
		sh := shapeOf(t, c.sig)
		limit, _ := sh.Max()
		for k := 0; k <= limit+1; k++ {
			accepts := sh.Accepts(k)
			if accepts && c.world {
				continue
			}
			err := c.call(make([]core.Value, k))
			ee := errs.AsError(err)
			refused := ee != nil && ee.Kind == errs.KindWrongNumArguments
			switch {
			case errors.Is(err, core.ErrArgCount):
				t.Errorf("%s with %d arguments: ErrArgCount escaped the dispatcher", c.label, k)
			case accepts && refused:
				t.Errorf("%s %s: %d arguments refused although the template accepts them: %v", c.label, c.sig.Template(), k, err)
			case !accepts && !refused:
				t.Errorf("%s %s: %d arguments not refused: %v", c.label, c.sig.Template(), k, err)
			}
		}
	}
	for _, owner := range slices.Sorted(maps.Keys(perOwner)) {
		t.Logf("%s: %d entries", owner, perOwner[owner])
	}
	t.Logf("%d callables", len(entries))
}

// multiFormRows are TestMultiFormCoverage's rows: key "owner.name/count" → a script (after `fin` and `rand` are
// imported) that assigns `out` by calling that callable with that many VALID arguments, and the expected render of
// `out` (format([out]) without its brackets, as TestDocExamples spells a `// =>` render). The owner is the receiver's
// type name for a member (`array`, `fin.dated_rates`, `rand.generator`), the module name for a module function
// (`fin`), and `builtin` for a free builtin. Where a form can only be told from another by its result, the row picks
// arguments the other form cannot answer the same way (a solver bracket past the default one, a narrow draw range),
// so the row proves the count reached its own branch.
var multiFormRows = []struct{ key, src, want string }{
	// builtins: range() | (x) | (start, stop[, step])
	{"builtin.range/0", `out = range()`, `range(0, 0)`},
	{"builtin.range/1", `out = range({start: 1, stop: 4})`, `range(1, 4)`},
	{"builtin.range/2", `out = range(1, 4)`, `range(1, 4)`},
	{"builtin.range/3", `out = range(1, 10, 3)`, `range(1, 10, 3)`},
	// format(x) | (template, args)
	{"builtin.format/1", `out = format(42)`, `"42"`},
	{"builtin.format/2", `out = format("{0} and {1}", [1, 2])`, `"1 and 2"`},
	// time([x]) | (text, layout); date likewise
	{"builtin.time/0", `out = time()`, `time("1970-01-01T00:00:00Z")`},
	{"builtin.time/1", `out = time("2026-01-02T03:04:05Z")`, `time("2026-01-02T03:04:05Z")`},
	{"builtin.time/2", `out = time("02.01.2026 03:04", "%d.%m.%Y %H:%M")`, `time("2026-01-02T03:04:00Z")`},
	{"builtin.date/0", `out = date()`, `date("1970-01-01")`},
	{"builtin.date/1", `out = date("2026-01-02")`, `date("2026-01-02")`},
	{"builtin.date/2", `out = date("02.01.2026", "%d.%m.%Y")`, `date("2026-01-02")`},

	// splice([start[, delete_count]]) | (start, delete_count, ...items), on every sequence
	{"array.splice/0", `out = [1, 2, 3, 4].splice()`, `[]`},
	{"array.splice/1", `out = [1, 2, 3, 4].splice(1)`, `[1]`},
	{"array.splice/2", `out = [1, 2, 3, 4].splice(1, 2)`, `[1, 4]`},
	{"array.splice/3", `out = [1, 2, 3, 4].splice(1, 2, 9)`, `[1, 9, 4]`},
	{"array.splice/4", `out = [1, 2, 3, 4].splice(1, 2, 9, 8)`, `[1, 9, 8, 4]`},
	{"string.splice/0", `out = "abcd".splice()`, `""`},
	{"string.splice/1", `out = "abcd".splice(1)`, `"a"`},
	{"string.splice/2", `out = "abcd".splice(1, 2)`, `"ad"`},
	{"string.splice/3", `out = "abcd".splice(1, 2, "X")`, `"aXd"`},
	{"string.splice/4", `out = "abcd".splice(1, 2, "X", "Y")`, `"aXYd"`},
	{"runes.splice/0", `out = runes("abcd").splice()`, `u""`},
	{"runes.splice/1", `out = runes("abcd").splice(1)`, `u"a"`},
	{"runes.splice/2", `out = runes("abcd").splice(1, 2)`, `u"ad"`},
	{"runes.splice/3", `out = runes("abcd").splice(1, 2, runes("X"))`, `u"aXd"`},
	{"runes.splice/4", `out = runes("abcd").splice(1, 2, runes("X"), runes("Y"))`, `u"aXYd"`},
	{"bytes.splice/0", `out = bytes("abcd").splice()`, `bytes([])`},
	{"bytes.splice/1", `out = bytes("abcd").splice(1)`, `bytes([97])`},
	{"bytes.splice/2", `out = bytes("abcd").splice(1, 2)`, `bytes([97, 100])`},
	{"bytes.splice/3", `out = bytes("abcd").splice(1, 2, bytes("X"))`, `bytes([97, 88, 100])`},
	{"bytes.splice/4", `out = bytes("abcd").splice(1, 2, bytes("X"), bytes("Y"))`, `bytes([97, 88, 89, 100])`},
	// splice_in_place: the receiver itself is the result
	{"array.splice_in_place/0", `a := [1, 2, 3, 4]; a.splice_in_place(); out = a`, `[]`},
	{"array.splice_in_place/1", `a := [1, 2, 3, 4]; a.splice_in_place(1); out = a`, `[1]`},
	{"array.splice_in_place/2", `a := [1, 2, 3, 4]; a.splice_in_place(1, 2); out = a`, `[1, 4]`},
	{"array.splice_in_place/3", `a := [1, 2, 3, 4]; a.splice_in_place(1, 2, 9); out = a`, `[1, 9, 4]`},
	{"array.splice_in_place/4", `a := [1, 2, 3, 4]; a.splice_in_place(1, 2, 9, 8); out = a`, `[1, 9, 8, 4]`},
	{"runes.splice_in_place/0", `a := runes("abcd"); a.splice_in_place(); out = a`, `u""`},
	{"runes.splice_in_place/1", `a := runes("abcd"); a.splice_in_place(1); out = a`, `u"a"`},
	{"runes.splice_in_place/2", `a := runes("abcd"); a.splice_in_place(1, 2); out = a`, `u"ad"`},
	{"runes.splice_in_place/3", `a := runes("abcd"); a.splice_in_place(1, 2, runes("X")); out = a`, `u"aXd"`},
	{"runes.splice_in_place/4", `a := runes("abcd"); a.splice_in_place(1, 2, runes("X"), runes("Y")); out = a`, `u"aXYd"`},
	{"bytes.splice_in_place/0", `a := bytes("abcd"); a.splice_in_place(); out = a`, `bytes([])`},
	{"bytes.splice_in_place/1", `a := bytes("abcd"); a.splice_in_place(1); out = a`, `bytes([97])`},
	{"bytes.splice_in_place/2", `a := bytes("abcd"); a.splice_in_place(1, 2); out = a`, `bytes([97, 100])`},
	{"bytes.splice_in_place/3", `a := bytes("abcd"); a.splice_in_place(1, 2, bytes("X")); out = a`, `bytes([97, 88, 100])`},
	{"bytes.splice_in_place/4", `a := bytes("abcd"); a.splice_in_place(1, 2, bytes("X"), bytes("Y")); out = a`, `bytes([97, 88, 89, 100])`},

	// fin: the solver forms take a bracket past the default hi (9), which the plain form cannot reach
	{"fin.rate/7", `out = fin.rate(60, -483.32d, 25000, 0, "arrears", 10, "half_even")`, `0.0049999973d`},
	{"fin.rate/8", `out = fin.rate(1, 0, 1, -20, "arrears", {hi: 50}, 10, "half_even")`, `19.0000000000d`},
	{"fin.irr/3", `out = fin.irr([-1000, 300, 400, 500], 10, "half_even")`, `0.0889633947d`},
	{"fin.irr/4", `out = fin.irr([-1, 20], {hi: 50}, 10, "half_even")`, `19.0000000000d`},
	{"fin.xirr/4", `out = fin.xirr([{date: d"2026-01-01", amount: -1000}, {date: d"2026-07-01", amount: 300},
		{date: d"2027-01-01", amount: 800}], "ACT/365", 10, "half_even")`, `0.1172437628d`},
	{"fin.xirr/5", `out = fin.xirr([{date: d"2026-01-01", amount: -1}, {date: d"2027-01-01", amount: 20}], "ACT/365",
		{hi: 50}, 10, "half_even")`, `19.0000000000d`},
	{"fin.root/3", `out = fin.root(x => x * x - 2, 10, "half_even")`, `1.4142135624d`},
	{"fin.root/4", `out = fin.root(x => x - 20, {hi: 50}, 10, "half_even")`, `20.0000000000d`},
	// year_fraction() | (n1, d1[, n2, d2])
	{"fin.year_fraction/0", `out = fin.year_fraction()`, `fin.year_fraction(0, 1)`},
	{"fin.year_fraction/2", `out = fin.year_fraction(31, 365)`, `fin.year_fraction(31, 365)`},
	{"fin.year_fraction/4", `out = fin.year_fraction(31, 365, 10, 366)`, `fin.year_fraction(31, 365, 10, 366)`},
	// tiered_charges() | (text) | (bands, min, max)
	{"fin.tiered_charges/0", `out = fin.tiered_charges()`, `fin.tiered_charges("0:0")`},
	{"fin.tiered_charges/1", `out = fin.tiered_charges("0:0.01+2")`, `fin.tiered_charges("0:0.01+2")`},
	{"fin.tiered_charges/3", `out = fin.tiered_charges([{from: 0, rate: 0.01d, fixed: 2}], 0, 0)`, `fin.tiered_charges("0:0.01+2")`},
	// dated_rates.apply(amount, on, scale, mode) | (amount, on, fallback, scale, mode): the fallback form answers
	// before the first band, where the plain form raises
	{"fin.dated_rates.apply/4", `out = fin.dated_rates("2026-01-01:0.04, 2026-07-01:0.02").apply(1000, d"2026-08-01", 2, "half_even")`, `20.00d`},
	{"fin.dated_rates.apply/5", `out = fin.dated_rates("2026-01-01:0.04, 2026-07-01:0.02").apply(1000, d"2025-08-01", 0.05d, 2, "half_even")`, `50.00d`},
	// rand.generator draws () | (hi) | (lo, hi): a seeded generator is deterministic: the floats are one draw
	// scaled to each form's range, and the one-wide int ranges force the bound each form reads
	{"rand.generator.draw_int/0", `out = rand.generator(1).draw_int()`, `5517983306122433665`},
	{"rand.generator.draw_int/1", `out = rand.generator(1).draw_int(1)`, `0`},
	{"rand.generator.draw_int/2", `out = rand.generator(1).draw_int(7, 8)`, `7`},
	{"rand.generator.draw_float/0", `out = rand.generator(1).draw_float()`, `0.5982609488236689`},
	{"rand.generator.draw_float/1", `out = rand.generator(1).draw_float(10.0)`, `5.9826094882366885`},
	{"rand.generator.draw_float/2", `out = rand.generator(1).draw_float(5.0, 10.0)`, `7.991304744118344`},
}

// TestMultiFormCoverage pins that every form of a multi-form callable reaches its own branch (a body that dispatches
// on the argument count can route a count to the wrong reading, and TestMemberArity, which only checks refusals,
// would not see it). Every callable walkCallables finds whose template has more than one reading
// (signature.Parse(template).Readings) needs a row in multiFormRows for every count the template accepts — for an
// open rest, its first count and one more; extra accepted counts may have rows. A missing row fails (naming its key),
// and so does a row whose key names no multi-form callable or a count it does not accept. Each row runs at O0 (the
// harness default), every module granted, and its `out` must render as the row says.
func TestMultiFormCoverage(t *testing.T) {
	multi := map[string]signature.Shape{} // owner.name → its parsed template; a module function is found twice (table and slot)
	for _, c := range walkCallables(t) {
		if sh := shapeOf(t, c.sig); len(sh.Readings) > 1 {
			multi[c.key] = sh
		}
	}

	rows := map[string]string{} // key → src
	wants := map[string]string{}
	for _, r := range multiFormRows {
		if _, dup := rows[r.key]; dup {
			t.Errorf("row %s: duplicate", r.key)
		}
		rows[r.key], wants[r.key] = r.src, r.want
		i := strings.LastIndexByte(r.key, '/')
		k, err := strconv.Atoi(r.key[i+1:])
		sh, ok := multi[r.key[:max(i, 0)]]
		if i < 0 || err != nil || !ok || !sh.Accepts(k) {
			t.Errorf("row %s: matches no multi-form callable and accepted count", r.key)
		}
	}

	required := 0
	for _, base := range slices.Sorted(maps.Keys(multi)) {
		sh := multi[base]
		counts := append([]int{sh.Arity}, sh.Counts...)
		if sh.HasRest {
			counts = append(counts, sh.RestFrom, sh.RestFrom+1)
		}
		slices.Sort(counts)
		for _, k := range slices.Compact(counts) {
			required++
			if key := fmt.Sprintf("%s/%d", base, k); rows[key] == "" {
				t.Errorf("no row %s (template %s)", key, sh.Template)
			}
		}
	}
	t.Logf("%d multi-form callables, %d required counts, %d rows", len(multi), required, len(multiFormRows))

	for _, r := range multiFormRows {
		script := kavun.NewScript([]byte("fin := import(\"fin\"); rand := import(\"rand\")\n"+r.src+"\nout = format([out])"), "out")
		script.SetOptimizationConfig(testOptimization(nil))
		script.AllowAllModules()
		compiled, err := script.Compile()
		if err != nil {
			t.Errorf("row %s: does not compile: %v", r.key, err)
			continue
		}
		machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
		machine.AllowAllModules()
		if err := compiled.Run(machine); err != nil {
			t.Errorf("row %s: %v", r.key, err)
			continue
		}
		out, _ := compiled.Get("out")
		render, _ := out.AsString()
		render = strings.TrimSuffix(strings.TrimPrefix(render, "["), "]")
		if render != r.want {
			t.Errorf("row %s: `%s`\n\texpected: %s\n\tactual:   %s", r.key, r.src, r.want, render)
		}
	}
}

// docs/reference/function_matrix.md needs no test of its own: kavun-docs renders it from kavun_reference.json,
// which kavun-gen generates from the same //kavun:member directives it generates every Methods table from, and
// TestGeneratedInSync (internal/kavungen) fails when the tables, the reference or the page drift from them.

// TestReferenceMatchesRuntime holds kavun_reference.json against the runtime registries, in both directions: every
// callable walkCallables finds (each Methods entry of every builtin and module-owned type, each module's functions
// — through its Methods table and its builtin-function slots —, every free builtin) and every module constant (a
// module Properties entry with no function behind it) must be in the reference with the same template and purity
// (a constant: the same type name); every member, builtin, module function and constant of the reference must exist
// at runtime the same way, and every module with the same grant. The reference is generated from the //kavun:
// directives, the tables mostly too; this catches what is registered by hand beside them (an m.Const or a Methods
// entry without a directive) and a reference that is stale against the binary. The owners are checked both ways
// too: the types (by name, with the module that owns a module-owned type) and the modules.
//
// Two reference types are several runtime tables: `function` is the four callable kinds (refMatchFunctionKinds),
// each kind's table checked against it, and `module` is the universal members every module answers beside its
// functions, checked for every module. Both ways: each kind and each module answers every member of its reference
// type.
func TestReferenceMatchesRuntime(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	require.True(t, ok, "locating kavun_test.go")
	ref, err := reference.ReadFile(filepath.Join(filepath.Dir(self), reference.FileName))
	require.NoError(t, err)
	set, err := reference.Merge(ref)
	require.NoError(t, err)

	// what the reference says of a runtime callable, by kind and owner.name
	lookup := func(kind reference.OwnerKind, owner, name string) (*reference.Callable, bool) {
		switch kind {
		case reference.OwnerType:
			return set.Member(owner, name)
		case reference.OwnerModule:
			return set.Function(owner, name)
		}
		return set.Builtin(name)
	}
	kavunModule := func(name string) bool {
		def, ok := core.LookupModule(name)
		return ok && def.Type < value.FirstUserDefinedType // an embedder module a test registered is not Kavun's
	}

	// a module's function, as opposed to a universal member: it answers a Properties entry (its function value)
	moduleFunction := func(module, name string) bool {
		def, _ := core.LookupModule(module)
		props, id := core.ValueTypes[def.Type].Properties, member.Lookup(name)
		return int(id) < len(props) && props[id].Get != nil
	}

	// runtime → reference: the callables
	walked := map[string]bool{}             // kind:key of every runtime callable checked
	seen := map[string]bool{}               // kind:owner.name of every reference entry a runtime callable matched
	answers := map[string]map[string]bool{} // a function kind or a module → the members of its reference type it answers
	checked := 0
	for _, c := range walkCallables(t) {
		name := strings.TrimPrefix(c.key, c.owner+".")
		kind, owner, table := c.kind, c.owner, ""
		switch {
		case c.kind == reference.OwnerType && refMatchFunctionKinds[c.typ]:
			owner, table = refMatchFunctionType, fmt.Sprintf("function kind %d", c.typ)
		case c.kind == reference.OwnerModule && !kavunModule(c.owner):
			continue
		case c.kind == reference.OwnerModule && !moduleFunction(c.owner, name):
			kind, owner, table = reference.OwnerType, refMatchModuleType, "module "+c.owner
		}
		if walked[string(c.kind)+":"+c.key] {
			continue // a module function: its Methods entry and its builtin-function slot, checked once
		}
		walked[string(c.kind)+":"+c.key] = true
		seen[string(kind)+":"+owner+"."+name] = true
		if table != "" {
			if answers[table] == nil {
				answers[table] = map[string]bool{}
			}
			answers[table][name] = true
		}
		checked++
		r, ok := lookup(kind, owner, name)
		switch {
		case !ok:
			t.Errorf("%s %s: registered at runtime, not in the reference (no //kavun: directive?)", c.kind, c.label)
		case r.Signature.Template != c.sig.Template():
			t.Errorf("%s %s: template %s at runtime, %s in the reference", c.kind, c.label, c.sig.Template(), r.Signature.Template)
		case r.Pure != c.pure:
			t.Errorf("%s %s: pure=%v at runtime, pure=%v in the reference", c.kind, c.label, c.pure, r.Pure)
		}
	}

	// runtime → reference: the constants (a Properties entry of a module with no function behind it)
	constants := map[string]core.Value{} // module.name → value
	for _, modName := range core.ModuleNames() {
		if !kavunModule(modName) {
			continue
		}
		def, _ := core.LookupModule(modName)
		descr := core.ValueTypes[def.Type]
		for id, p := range descr.Properties {
			if p.Get == nil || id < len(descr.Methods) && descr.Methods[id].Fn != nil {
				continue
			}
			mid := member.ID(id)
			v, err := p.Get(nil, def.New(), mid)
			require.NoError(t, err)
			key := modName + "." + mid.String()
			constants[key] = v
			checked++
			r, ok := set.Constant(modName, mid.String())
			switch {
			case !ok:
				t.Errorf("constant %s: registered at runtime, not in the reference (no //kavun:const directive?)", key)
			case r.Type != v.TypeName():
				t.Errorf("constant %s: a %s at runtime, declared %s in the reference", key, v.TypeName(), r.Type)
			}
		}
	}

	// reference → runtime
	for table, names := range answers {
		typ := refMatchModuleType
		if strings.HasPrefix(table, "function ") {
			typ = refMatchFunctionType
		}
		ref, ok := set.Type(typ)
		require.True(t, ok, "reference type %s", typ)
		for _, m := range ref.Members {
			if !names[m.Name] {
				t.Errorf("type %s.%s: in the reference, not answered by %s", typ, m.Name, table)
			}
		}
	}
	for tid := range refMatchFunctionKinds {
		if answers[fmt.Sprintf("function kind %d", tid)] == nil {
			t.Errorf("function kind %d: no sample walked", tid)
		}
	}
	for _, name := range core.ModuleNames() {
		if kavunModule(name) && answers["module "+name] == nil {
			t.Errorf("module %s: no universal member walked", name)
		}
	}
	refEntries := 0
	for e := range set.Callables() {
		refEntries++
		owner := e.Owner
		if e.Kind == reference.OwnerBuiltins {
			owner = "builtin"
		}
		if !seen[string(e.Kind)+":"+owner+"."+e.Callable.Name] {
			t.Errorf("%s %s.%s: in the reference, not registered at runtime", e.Kind, owner, e.Callable.Name)
		}
	}
	for _, mod := range ref.Modules {
		def, ok := core.LookupModule(mod.Name)
		if !ok {
			t.Errorf("module %s: in the reference, not registered at runtime", mod.Name)
			continue
		}
		if def.Pure != mod.Pure {
			t.Errorf("module %s: pure=%v at runtime, pure=%v in the reference", mod.Name, def.Pure, mod.Pure)
		}
		for _, c := range mod.Constants {
			refEntries++
			if _, ok := constants[mod.Name+"."+c.Name]; !ok {
				t.Errorf("constant %s.%s: in the reference, not registered at runtime", mod.Name, c.Name)
			}
		}
	}

	// the owners, both ways: every Kavun type with a page is a reference type with the owning module its name
	// prefix names (a module-owned type, 144–191, is registered by that module), and every Kavun module (112–143) is
	// a reference module
	runtimeTypes := map[string]uint8{}
	for id := range int(value.FirstUserDefinedType) {
		tid := uint8(id)
		if refMatchNoPage[tid] || core.ModuleByType(tid) != nil {
			continue // no page by design; a module is the reference type `module`
		}
		name := refMatchFunctionType // a function kind's Name renders a value; its type name is `function`
		if !refMatchFunctionKinds[tid] {
			name = core.ValueTypes[tid].Name(core.Value{Type: tid})
		}
		if name == fmt.Sprintf("<unknown:%d>", tid) {
			continue // not registered
		}
		runtimeTypes[name] = tid
		typ, ok := set.Type(name)
		if !ok {
			t.Errorf("type %s (id %d): registered at runtime, not in the reference", name, tid)
			continue
		}
		owner, _, owned := strings.Cut(name, ".")
		if !owned {
			owner = ""
		}
		if typ.Module != owner {
			t.Errorf("type %s: owned by module %q at runtime, by %q in the reference", name, owner, typ.Module)
		}
		if owned {
			if def, ok := core.LookupModule(owner); !ok || def.Type > value.Reserved143 || tid < value.ExecProcess || tid > value.Reserved191 {
				t.Errorf("type %s (id %d): not a module-owned type of a registered Kavun module %q", name, tid, owner)
			}
		}
	}
	for _, typ := range ref.Types {
		if typ.Name == refMatchModuleType {
			if len(core.ModuleNames()) == 0 {
				t.Errorf("type %s: in the reference, no module registered at runtime", typ.Name)
			}
			continue
		}
		if _, ok := runtimeTypes[typ.Name]; !ok {
			t.Errorf("type %s: in the reference, not registered at runtime", typ.Name)
		}
	}
	for id := value.ModuleBase64; id <= value.Reserved143; id++ {
		if def := core.ModuleByType(id); def != nil {
			if _, ok := set.Module(def.Name); !ok {
				t.Errorf("module %s (id %d): registered at runtime, not in the reference", def.Name, id)
			}
		}
	}

	t.Logf("%d runtime entries checked against %d reference entries", checked, refEntries)
	require.True(t, refEntries >= 1000, "only %d reference entries", refEntries)
}

// The runtime types TestReferenceMatchesRuntime reads differently from one table per reference type.
var (
	// refMatchFunctionKinds are the kinds of the reference type `function` — builtin functions, builtin closures,
	// compiled functions, bound members —, each its own runtime type sharing the one member table.
	refMatchFunctionKinds = map[uint8]bool{value.BuiltinFunction: true, value.BuiltinClosure: true, value.CompiledFunction: true, value.BoundMember: true}
	// refMatchNoPage are the runtime types with no page by design: the iterators, the parsed format spec and the
	// value pointer are internal values a script never names.
	refMatchNoPage = map[uint8]bool{value.ArrayIterator: true, value.BytesIterator: true, value.DictIterator: true,
		value.IntRangeIterator: true, value.RunesIterator: true, value.FormatSpec: true, value.ValuePtr: true}
)

// refMatchModuleType is the reference type of every module value: the runtime registers one type per module.
const refMatchModuleType = "module"

// refMatchFunctionType is the reference type of every callable kind (refMatchFunctionKinds).
const refMatchFunctionType = "function"

// TestDocExamples runs every example block of kavun_reference.json — the fenced ```go examples of the //kavun: doc
// blocks, read through package reference — with package reference/examples: each block is a standalone script,
// every module granted (as the CLI does), checked through its `// =>` and `// Error:` comments
// (docs/conventions.md § "Examples are tests"). A block fenced ```go norun is skipped. The working directory is a
// temporary one, so the fs and exec examples touch nothing else. Every problem names the example's file:line.
func TestDocExamples(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	require.True(t, ok, "locating kavun_test.go")
	ref, err := reference.ReadFile(filepath.Join(filepath.Dir(self), reference.FileName))
	require.NoError(t, err)

	t.Chdir(t.TempDir()) // a world-module example touches only a scratch directory

	var blocks, skipped, checks int
	for _, ex := range examples.All(ref) {
		if ex.Block.NoRun {
			skipped++
			continue
		}
		blocks++
		res := examples.Runner{}.Run(ex)
		checks += len(res.Checks)
		for _, p := range res.Problems {
			t.Error(p)
		}
		for _, c := range res.Checks {
			if !c.OK {
				t.Error(c)
			}
		}
	}
	t.Logf("doc examples: %d blocks run, %d checks, %d norun", blocks, checks, skipped)
	// a guard against the reference silently carrying nothing
	require.True(t, blocks >= 500, "only %d doc example blocks ran", blocks)
	require.True(t, checks >= 500, "only %d doc example checks ran", checks)
}

// TestFuncInfo pins the descriptor every callable kind answers through Value.FuncInfo: a builtin and a module
// function (named as a script calls them), a builtin closure, a bound member (named as its count errors are), a
// script function (its static-path name, its template from the parameter list, its literal's resolved location,
// shared by every closure of the literal), an embedder callable with no hook of its own (its pair, no name) — and
// false for a non-callable. A native callable has the zero location.
func TestFuncInfo(t *testing.T) {
	s := kavun.NewScript([]byte(`
math := import("math")
mk := func(k) { return func(a, ...rest) { return a * k } }
plain = func(_, b) { return b }
c1 = mk(1)
c2 = mk(2)
ilogb = math.ilogb
pad = "x".pad_start
find = import("re").pattern("a").find
`), "plain", "c1", "c2", "ilogb", "pad", "find")
	c, err := s.Compile()
	require.NoError(t, err)
	require.NoError(t, c.Run(vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)))

	closure := core.NewBuiltinClosureValue("host_fn", core.MustSignature("(x[, y])"), func(core.VM, []core.Value) (core.Value, error) {
		return core.Undefined, nil
	})
	for _, k := range []struct {
		what     string
		v        core.Value
		name     string
		template string
		arity    int
		variadic bool
		loc      core.Loc
	}{
		{"builtin", vm.BuiltinFunctions["len"], "len", "(x)", 1, false, core.Loc{}},
		{"module function", c.MustGet("ilogb"), "math.ilogb", "(x)", 1, false, core.Loc{}},
		{"builtin closure", closure, "host_fn", "(x[, y])", 1, true, core.Loc{}},
		{"bound member", c.MustGet("pad"), "pad_start", "(n[, fill])", 1, true, core.Loc{}},
		{"module-owned type's bound member", c.MustGet("find"), "re.pattern.find", "(s[, count])", 1, true, core.Loc{}},
		{"script function", c.MustGet("plain"), "plain", "(_, b)", 2, false, core.Loc{File: "(main)", Line: 4, Column: 9}},
		{"closure", c.MustGet("c1"), "", "(a, ...rest)", 1, true, core.Loc{File: "(main)", Line: 3, Column: 24}},
		{"embedder callable", NewCounterValue(3), "", "", 0, false, core.Loc{}},
	} {
		info, ok := k.v.FuncInfo()
		require.True(t, ok, k.what)
		require.Equal(t, k.name, info.Name, k.what)
		require.Equal(t, k.template, info.Sig.Template(), k.what)
		require.Equal(t, k.arity, info.Sig.Arity(), k.what)
		require.Equal(t, k.variadic, info.Sig.IsVariadic(), k.what)
		require.Equal(t, k.arity, k.v.Arity(), k.what) // the descriptor's pair is the one dispatch reads
		require.Equal(t, k.variadic, k.v.IsVariadic(), k.what)
		require.True(t, k.loc == info.Loc, "%s: %+v", k.what, info.Loc)
		require.Equal(t, "", info.Result, k.what)
	}

	// every closure of one literal shares its descriptor
	i1, _ := c.MustGet("c1").FuncInfo()
	i2, _ := c.MustGet("c2").FuncInfo()
	require.True(t, i1 == i2, "closures of one literal: %v vs %v", i1, i2)

	for _, v := range []core.Value{core.Undefined, core.IntValue(1), core.NewStringValue("f"), core.NewArrayValue(nil, false)} {
		_, ok := v.FuncInfo()
		require.False(t, ok, v.TypeName())
	}
}

// TestFunctionDisplayName pins how a script function is shown: by its static-path name, or anonymous@file:line:col
// for an anonymous one, in its render (format, f-strings, the type in a callback error) and in its wrong-count error
// — the same message for a direct, a deferred and a callback call, quoting the parameter list. The name is the
// definition's: a function assigned elsewhere keeps it. A source module's export is rooted at the module's name.
func TestFunctionDisplayName(t *testing.T) {
	expectRun(t, `f := func(a, b) { return a }; out = format(f)`, nil, "<compiled-function:f/2>")
	expectRun(t, `x := {a: {b: func(...r) {}}}; out = f"{x.a.b}"`, nil, "<compiled-function:x.a.b/0+>")
	expectRun(t, `obj := {}; obj["h"] = func(a) {}; out = format(obj.h)`, nil, "<compiled-function:obj.h/1>")
	expectRun(t, `f := func(a) {}; g := f; out = format(g)`, nil, "<compiled-function:f/1>")
	expectRun(t, `mk := func() { return {h: func(a) {}} }; out = format(mk().h)`, nil, "<compiled-function:h/1>")
	expectRun(t, `out = format([func(a) {}][0])`, Opts().Skip2ndPass(), "<compiled-function:anonymous@test:1:15/1>")
	expectRun(t, `out = format(x => x)`, Opts().Skip2ndPass(), "<compiled-function:anonymous@test:1:14/1>")

	expectError(t, `f := func(a, b) { return a }; f(1)`, nil, "Runtime Error: wrong_num_arguments: (f) expected (a, b), got 1 argument")
	expectError(t, `f := func(a, b) { return a }; g := f; g(1)`, nil, "wrong_num_arguments: (f) expected (a, b), got 1 argument")
	expectError(t, `x := {}; x.h = func(a, ...rest) {}; x.h()`, nil, "wrong_num_arguments: (x.h) expected (a, ...rest), got 0 arguments")
	expectError(t, `func(a) {}()`, nil, "wrong_num_arguments: (anonymous@test:1:1) expected (a), got 0 arguments")
	expectError(t, `f := func(a) {}; h := func() { defer f() }; h()`, nil, "wrong_num_arguments: (f) expected (a), got 0 arguments")
	expectError(t, `f := _ + 1; f(1, 2)`, nil, "wrong_num_arguments: (f) expected (_), got 2 arguments")
	expectError(t, `out = [1].map(func(a, b, c) {})`, nil, "invalid_argument_type: (map) argument first expects type f/1 or f/2, got <compiled-function:anonymous@test:1:15/3>")

	mods := Opts().
		Module("mu", `helper := func(x) { return x }; export {square: func(x) { return helper(x) * x }}`).
		Module("double", `export func(x) { return x * 2 }`)
	expectRun(t, `out = format(import("mu").square)`, mods, "<compiled-function:mu.square/1>")
	expectRun(t, `out = format(import("double"))`, mods, "<compiled-function:double/1>")
	expectError(t, `import("mu").square()`, mods, "wrong_num_arguments: (mu.square) expected (x), got 0 arguments")
	expectError(t, `import("double")(1, 2)`, mods, "wrong_num_arguments: (double) expected (x), got 2 arguments")
}
