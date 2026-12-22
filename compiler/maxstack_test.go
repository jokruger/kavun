package compiler_test

import (
	"strings"
	"testing"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/vm"
)

// Compiles a Kavun source snippet and returns the resulting bytecode. The compiler runs with builtins (so `len`,
// `range`, etc. resolve) but no host symbols.
func compileSrc(t *testing.T, src string) *vm.Bytecode {
	t.Helper()
	fileSet := ast.NewFileSet()
	srcFile := fileSet.AddFile("test", -1, len(src))

	c := compiler.NewCompiler(compiler.O0(), nil, srcFile, nil, nil, nil)
	err := c.Compile(srcFile, []byte(src), nil)
	require.NoError(t, err, "compile error for src: %s", src)
	return c.Bytecode()
}

// Returns the main function followed by every nested compiled function reachable from the constants table, in encounter
// order. This lets tests assert MaxStack of individual lambdas without depending on the exact constant index assigned
// by the compiler.
func collectFuncs(bc *vm.Bytecode) []*core.CompiledFunction {
	out := []*core.CompiledFunction{bc.MainFunction}
	for i := range bc.Static.CompiledFunctions {
		out = append(out, &bc.Static.CompiledFunctions[i])
	}
	return out
}

// Compiles and runs a snippet via the standard VM. It panics-recovers and returns the run error (if any). Used to
// confirm that MaxStack is at least sufficient — if it were undersized, the CallFunction stack-bounds guard would reject
// calls and the script would fail.
func runOK(t *testing.T, src string) {
	t.Helper()
	bc := compileSrc(t, src)
	machine := defaultVM()
	globals := make([]core.Value, vm.GlobalsSize)
	machine.Reset(bc, globals)
	err := machine.Run()
	require.NoError(t, err, "run error for src: %s", src)
}

// Produces a short identifier from the first non-empty line of src.
func scriptName(src string, idx int) string {
	for _, line := range strings.Split(src, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if len(line) > 40 {
			line = line[:40]
		}
		return line
	}
	return "script-" + string(rune('0'+idx))
}

// Static cases — small hand-built bytecode snippets with known stack heights.
func TestComputeMaxStack_Static(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ins  bc.Instructions
		want int
	}{
		{
			"empty",
			bc.Instructions{},
			0,
		},
		{
			"single constant push",
			bc.Instructions{
				compiler.NewLoadStaticString(0),
			},
			1,
		},
		{
			"push and pop balances to zero peak of 1",
			bc.Instructions{
				compiler.NewLoadStaticString(0),
				compiler.NewPop(),
			},
			1,
		},
		{
			"two pushes reaches peak 2",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticString(1),
			},
			2,
		},
		{
			"two pushes then pop reaches peak 2",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticString(1),
				compiler.NewPop(),
				compiler.NewPop(),
			},
			2,
		},
		{
			"three pushes reaches peak 3",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticString(1),
				compiler.NewLoadStaticRunes(2),
			},
			3,
		},
		{
			"three pushes then pop reaches peak 3",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticString(1),
				compiler.NewLoadStaticRunes(2),
				compiler.NewPop(),
				compiler.NewPop(),
				compiler.NewPop(),
			},
			3,
		},
		{
			"binary op: a+b peaks at 2",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewBinaryOp(1),
			},
			2,
		},
		{
			"array of 4 elements peaks at 4",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewLoadStaticPrimitive(3),
				compiler.NewMakeArray(4),
			},
			4,
		},
		{
			"call with 3 args peaks at 4 (callee + 3 args)",
			bc.Instructions{
				compiler.NewLoadGlobal(0), // callee
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewLoadStaticPrimitive(2),
				compiler.NewCallFunction(3, false),
			},
			4,
		},
		{
			"short-circuit AND balances",
			// Push a, AndJump END, push b, END: result on stack -> peak 1
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0), // push a
				compiler.NewAndJump(7),             // jump to END if false
				compiler.NewLoadStaticPrimitive(1), // push b (fall-through)
				// END: result is one value
			},
			1,
		},
		{
			"if/else both arms balance",
			// 0: push cond           (2 bytes)
			// 2: JumpFalsy -> 9      (3 bytes)
			// 5: push then           (2 bytes)
			// 7: Jump -> 11          (2 bytes)
			// 9: push else           (2 bytes)
			// 11: <end>
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0), // cond
				compiler.NewJumpFalsy(9),           // -> ELSE
				compiler.NewLoadStaticPrimitive(1), // then
				compiler.NewJump(11),               // -> END
				compiler.NewLoadStaticPrimitive(2), // else
				// END
			},
			1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := compiler.ComputeMaxStack(tc.ins)
			require.Equal(t, tc.want, got)
		})
	}
}

// Ensures that analyzeOp panics on an unknown opcode. This is a guard against forgetting to extend the analyzer
// when a new opcode is introduced.
func TestComputeMaxStack_UnknownOpcodePanics(t *testing.T) {
	t.Parallel()
	// 0xFF is well outside the range of currently defined opcodes.
	ins := bc.Instructions{bc.Instruction{Op: 0xFF}}
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic on unknown opcode, got nil")
		}
		msg, ok := r.(string)
		if !ok {
			t.Fatalf("expected string panic, got %T: %v", r, r)
		}
		if !strings.Contains(msg, "unknown opcode") {
			t.Fatalf("expected panic message to mention 'unknown opcode', got %q", msg)
		}
	}()
	_ = compiler.ComputeMaxStack(ins)
}

// A conditional jump whose taken branch pops more than the stack holds is a compiler defect: the analyzer panics
// instead of clamping the height to zero.
func TestComputeMaxStack_TakenBranchUnderflowPanics(t *testing.T) {
	t.Parallel()
	ins := bc.Instructions{
		compiler.NewPushUndefined(),   // height 1
		compiler.NewJumpDefined(2, 3), // pops the tested value; taken pops 2 more: -2
		compiler.NewPushUndefined(),
		compiler.NewSuspend(),
	}
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic on a negative taken-branch height, got nil")
		}
		msg, ok := r.(string)
		if !ok || !strings.Contains(msg, "stack underflow on the taken branch") {
			t.Fatalf("unexpected panic: %v", r)
		}
	}()
	_ = compiler.ComputeMaxStack(ins)
}

// Asserts exact MaxStack values for hand-traced sources. The expected `main` is MaxStack of the top-level function
// (which always ends with Suspend). The `inner` slice lists expected MaxStack values for nested compiled functions in the
// order they appear in the constants table.
func TestComputeMaxStack_Compile_Exact(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		src   string
		main  int
		inner []int
	}{
		// --- Trivial bodies ---
		{
			"empty top-level",
			``,
			0,
			nil,
		},
		{
			"single literal expression",
			`1`,
			1,
			nil,
		},
		{
			"simple add",
			`a := 1 + 2`,
			2,
			nil,
		},

		// --- Soft reads and the conditional assignment ---
		{
			"soft index",
			`a := [1]; a[?0]`,
			2,
			nil,
		},
		{
			"key list: the receiver and every item",
			`a := [1]; a[0, ?1, 2]`,
			4,
			nil,
		},
		{
			"name form: the receiver alone",
			`a := [1]; a.(len, ?first)`,
			1,
			nil,
		},
		{
			"multi-write: the value, the receiver and every item",
			`a := [1, 2]; a[0, 1, 0..1] = "abc"`,
			7, // the range literal is a call: the builtin and its two bounds above the value, receiver, 0 and 1
			nil,
		},
		{
			"multi-write by name: the value and the receiver",
			`r := {}; r.(x, y) = "ab"`,
			2,
			nil,
		},
		{
			"conditional assignment to a name",
			`x := 1; x ?= 2`,
			1,
			nil,
		},
		{
			"conditional assignment to an index: recv, key, read, then the value",
			`d := dict(); d["k"] ?= 0`,
			3,
			nil,
		},
		{
			"conditional assignment to a selector: recv, read, then the value",
			`r := {}; r.k ?= 0`,
			2,
			nil,
		},

		// --- Defaults: the prologue at the head of the callee ---
		{
			"default skipped when passed: JumpPassed moves nothing",
			`f := func(a, b = 1) { return a }`,
			1,
			[]int{1},
		},
		{
			"default on undefined: the tested parameter, then the value",
			`f := func(?a = 1) { }`,
			1,
			[]int{1},
		},
		{
			"default reading earlier parameters",
			`f := func(a, b, c = a + b * 2) { return c }`,
			1,
			[]int{3},
		},

		// --- Lambdas ---
		{
			"lambda no params, returns literal",
			`f := func() { return 1 }`,
			1, // LoadStaticCompiledFunction, StoreGlobal
			[]int{1},
		},
		{
			"lambda two params, returns sum",
			`f := func(a, b) { return a + b }`,
			1,
			// inner: LoadLocal a, LoadLocal b, BinaryOp, Return 1 -> peak 2
			[]int{2},
		},
		{
			"lambda with 4-arg nested call",
			// inner peak: callee + 4 args = 5
			`g := func(a,b,c,d) { return a }
			 f := func() { return g(1, 2, 3, 4) }`,
			1,
			[]int{1, 5}, // g first (peak 1: just LoadLocal+Return), then f
		},

		// --- Closures ---
		{
			"closure captures 1 local",
			`outer := func() {
				x := 1
				return func() { return x }
			}`,
			1,
			// inner-most: LoadFree 0, Return 1 -> peak 1
			// outer: push 1 / DefineLocal, LoadLocalPtr(x), MakeClosure(...,1), Return 1 -> peak 1
			[]int{1, 1},
		},
		{
			"closure captures 3 locals",
			`outer := func() {
				a := 1; b := 2; c := 3
				return func() { return a + b + c }
			}`,
			1,
			// inner-most: LoadFree 0, LoadFree 1, +, LoadFree 2, +, Return 1 -> peak 2
			// outer: pushing 3 free-var pointers before MakeClosure -> peak 3
			[]int{2, 3},
		},

		// --- Method calls ---
		{
			"method call with 3 args",
			`a := [1].slice(0, 1, 1)`,
			// receiver + 3 args = 4
			4,
			nil,
		},

		// --- Array & record literals ---
		{
			"array of 5",
			`a := [1, 2, 3, 4, 5]`,
			5,
			nil,
		},
		{
			"record of 3 keys",
			// for each key,value pair: push key (const), compile value (1)
			// pairs accumulate; for 3 pairs: 6 slots peak
			`r := {a: 1, b: 2, c: 3}`,
			6,
			nil,
		},

		// --- Nested call chains ---
		{
			"nested call: f(g(1,2), h(3,4))",
			// outer callee + (inner result) + (inner callee + 2 args = 3) — peak observed = 5
			`f := func(p,q) { return p }
			 g := func(p,q) { return p }
			 h := func(p,q) { return p }
			 x := f(g(1, 2), h(3, 4))`,
			5,
			[]int{1, 1, 1},
		},

		// --- Short-circuit boolean chains ---
		{
			"and chain a && b && c",
			// AndJump leaves value on stack on jump-taken arm; fall-through pops it
			// before RHS push. Net peak = 1 at any single point.
			`a := true; b := true; c := true
			 x := a && b && c`,
			1,
			nil,
		},
		{
			"or chain a || b || c",
			`a := false; b := false; c := true
			 x := a || b || c`,
			1,
			nil,
		},

		// --- Conditional value ---
		{
			"conditional if a then b else c",
			// both arms produce exactly 1 value on stack
			`a := true; b := 1; c := 2
			 x := if a then b else c`,
			1,
			nil,
		},

		// --- if/else statements ---
		{
			"if/else assigning result",
			// Both arms: 1 push + StoreGlobal/Pop. Peak 1.
			`a := true
			 if a { x := 1 } else { x := 2 }`,
			1,
			nil,
		},
		{
			"if without else",
			`a := true
			 if a { x := 1 }`,
			1,
			nil,
		},

		// --- Selectors / index chains ---
		{
			"selector chain a.b.c.d",
			// pushes accumulate as we walk the chain: peak 4
			`a := {b: {c: {d: 1}}}
			 x := a.b.c.d`,
			4,
			nil,
		},
		{
			"index chain a[1][2][3]",
			`a := [[[1,2,3,4]]]
			 x := a[0][0][0]`,
			4,
			nil,
		},

		// --- Defer ---
		{
			"defer call with 2 args",
			// inner f body: callee + 2 args = 3
			`g := func(p,q) { return p }
			 f := func() { defer g(1, 2) }`,
			1,
			[]int{1, 3},
		},
		{
			"defer method call with 2 args",
			// inner f body: receiver + 2 args = 3
			`a := [1,2,3]
			 f := func() { defer a.slice(1, 2) }`,
			3, // [1,2,3] literal peaks at 3 in the main function
			[]int{3},
		},

		// --- Slicing ---
		{
			"slice a[1:2:3]",
			// a, low, high, step on stack = 4
			`a := [1,2,3,4,5]
			 x := a[1:2:3]`,
			5,
			nil,
		},
		{
			"slice a[1:2]",
			// a, low, high = 3
			`a := [1,2,3,4,5]
			 x := a[1:2]`,
			5,
			nil,
		},

		// --- Loops ---
		{
			"plain for loop",
			// for i := 0; i < 3; i = i + 1 { x := i }
			// Peak inside body: at most 2 (i + literal for comparison or addition)
			`for i := 0; i < 3; i = i + 1 { x := i }`,
			2,
			nil,
		},
		{
			"for-in over array",
			`for k, v in [1, 2, 3] { x := k + v }`,
			3, // [1,2,3] literal pushes 3 slots before MakeArray
			nil,
		},

		// --- f-strings ---
		{
			"f-string empty",
			`x := f""`,
			1,
			nil,
		},
		{
			"f-string single literal",
			`x := f"hello"`,
			1,
			nil,
		},
		{
			"f-string with one interpolation",
			`a := 1
			 x := f"val={a}"`,
			// "val=" (1) ; push a, FormatStaticSpec (1) -> total 2 before Add
			2,
			nil,
		},
		{
			"f-string with three interpolations",
			// Each iteration after the first: push part, Add (peak 2). So peak stays 2.
			`a := 1; b := 2; c := 3
			 x := f"a={a} b={b} c={c}"`,
			2,
			nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bc := compileSrc(t, tc.src)
			funcs := collectFuncs(bc)
			require.Equal(t, tc.main, funcs[0].MaxStack, "main MaxStack mismatch; got %d want %d for src:\n%s", funcs[0].MaxStack, tc.main, tc.src)

			gotInner := funcs[1:]
			require.Equal(t, len(tc.inner), len(gotInner), "inner function count mismatch (got %d, want %d) for src:\n%s", len(gotInner), len(tc.inner), tc.src)
			for i, want := range tc.inner {
				require.Equal(t, want, gotInner[i].MaxStack, "inner[%d] MaxStack mismatch; got %d want %d for src:\n%s", i, gotInner[i].MaxStack, want, tc.src)
			}
		})
	}
}

// Verifies that scripts using closures, nested calls, recursion, deferred calls, etc. compile *and* run cleanly.
// If MaxStack were undersized for any inner function, the VM's CallFunction stack-bound check would trip and Run() would
// return an error.
func TestComputeMaxStack_Compile_RunOK(t *testing.T) {
	t.Parallel()
	scripts := []string{
		// Key lists and name forms in a loop: AccessIndexN leaves one value for 1 + N
		`a := [1, 2, 3]; r := {x: 1}; s := 0
		for i in range(0, 5) { s += a[0, ?i, 0..2].len() + a[[i % 3]][0] + r.(x, ?y).len() }
		if s != 39 { raise("fail") }`,

		// Multi-writes in a loop: AssignIndexN and AssignPropertyN leave nothing for 2 + N and 2
		`a := [0, 0, 0]; r := {}; s := 0
		for i in range(0, 5) { a[0, i % 3, [1]] = [i, i, i]; a[0..2] = [i, i]; r.(x, y) = [i, i + 1]; s += a[0] + r.y }
		if s != 25 { raise("fail") }`,

		// The conditional assignment in a loop: both branches of JumpDefined leave the stack balanced
		`d := dict(); r := {}; a := [undefined]; x := undefined
		for i in range(0, 5) { d["k"] ?= i; r.k ?= i; a[0] ?= i; x ?= i }
		if d["k"] != 0 || r.k != 0 || a[0] != 0 || x != 0 { raise("fail") }`,

		// Defaults in a loop: JumpPassed and the JumpDefined of `?x = d` leave the stack balanced on both branches
		`f := func(a, ?b = a + 1, c = [a, b]) { return c[1] }; s := 0
		for i in range(0, 5) { s += f(i) + f(i, 1) + f(i, undefined, [0, 2]) }
		if s != 30 { raise("fail") }`,

		// The absence fallback in a loop: JumpDefined with JumpKeep leaves one value on both branches
		`d := {a: 1}; s := 0; u := undefined
		for i in range(0, 5) { s += d.?a ?? i; s += d.?b ?? u ?? i; s += [d.?c ?? 1, u ?? 2 ?? 3][1] }
		if s != 25 { raise("fail") }`,

		// Closures: capture, mutate, return through a free var
		`make := func() {
			x := 0
			return func() { x = x + 1; return x }
		}
		c := make()
		a := c(); b := c(); cc := c()
		if a != 1 || b != 2 || cc != 3 { raise("fail") }`,

		// Nested closures (3 levels)
		`f := func() {
			x := 10
			return func() {
				y := 20
				return func() { return x + y }
			}
		}
		v := f()()()
		if v != 30 { raise("fail") }`,

		// Closure with many captured locals
		`f := func() {
			a := 1; b := 2; c := 3; d := 4; e := 5; g := 6; h := 7
			return func() { return a + b + c + d + e + g + h }
		}
		if f()() != 28 { raise("fail") }`,

		// Recursive lambda via DEFL-before-CLOSURE trick (named result optional)
		`fact := func(n) {
			if n <= 1 { return 1 }
			return n * fact(n - 1)
		}
		if fact(6) != 720 { raise("fail") }`,

		// Mutual recursion via forward declarations.
		// (Mutually-recursive let-bindings need an explicit `undefined` seed
		// for the second name so the first can capture it as a free var.)
		`isOdd := undefined
		isEven := func(n) { if n == 0 { return true } else { return isOdd(n - 1) } }
		isOdd = func(n) { if n == 0 { return false } else { return isEven(n - 1) } }
		if !isEven(10) || isOdd(10) { raise("fail") }`,

		// Deeply nested call expressions
		`f := func(a, b, c) { return a + b + c }
		v := f(f(1, 2, 3), f(4, 5, 6), f(7, 8, 9))
		if v != 45 { raise("fail") }`,

		// Method calls + chained selectors
		`s := "hello world"
		if !s.contains("world") { raise("fail") }`,

		// Defer + recover with multi-arg deferred call
		`f := func() {
			defer func(a, b, c) { }(1, 2, 3)
			return 42
		}
		if f() != 42 { raise("fail") }`,

		// Long f-string concatenation
		`a := 1; b := 2; c := 3; d := 4; e := 5
		s := f"{a}-{b}-{c}-{d}-{e}"
		if s != "1-2-3-4-5" { raise("fail") }`,

		// Big array literal
		`arr := [1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20]
		if len(arr) != 20 { raise("fail") }`,

		// Big record literal
		`r := {a:1, b:2, c:3, d:4, e:5, f:6, g:7, h:8}
		if r.a + r.h != 9 { raise("fail") }`,

		// Short-circuit operator chains
		`f := func() {
			a := true; b := false
			x := a && a && a && a && a
			y := b || b || b || a
			return x && y
		}
		if !f() { raise("fail") }`,

		// Spread arguments
		`f := func(a, b, c) { return a + b + c }
		args := [10, 20, 30]
		if f(args...) != 60 { raise("fail") }`,

		// Variadic function
		`f := func(...args) { s := 0; for _, v in args { s = s + v }; return s }
		if f(1, 2, 3, 4, 5) != 15 { raise("fail") }`,

		// Named result and bare return
		`f := func() any x { x = 7; return }
		if f() != 7 { raise("fail") }`,

		// For-in with break/continue
		`total := 0
		for _, v in [1, 2, 3, 4, 5] {
			if v == 3 { continue }
			if v == 5 { break }
			total = total + v
		}
		if total != 1 + 2 + 4 { raise("fail") }`,

		// Nested for + break
		`hits := 0
		for i := 0; i < 5; i = i + 1 {
			for j := 0; j < 5; j = j + 1 {
				if j == 2 { break }
				hits = hits + 1
			}
		}
		if hits != 10 { raise("fail") }`,

		// Deep recursion (must not blow MaxStack — loops/recursion don't grow per-frame stack)
		`sum := func(n) {
			if n <= 0 { return 0 }
			return n + sum(n - 1)
		}
		if sum(50) != 1275 { raise("fail") }`,

		// Selector assignment with chain
		`r := {a: {b: {c: 0}}}
		r.a.b.c = 42
		if r.a.b.c != 42 { raise("fail") }`,

		// Compound assign to selector
		`r := {n: 10}
		r.n += 5
		if r.n != 15 { raise("fail") }`,

		// Closure inside a loop (creates fresh closure each iteration)
		`fns := []
		for i := 0; i < 3; i = i + 1 {
			fns = fns.push(func() { return i })
		}
		if len(fns) != 3 { raise("fail") }`,

		// Dynamic-spec f-string
		`w := 5
		s := f"{42:0{w}d}"
		if s != "00042" { raise("fail") }`,

		// Recover with non-trivial body
		`safe := func() any x {
			defer func() {
				if e := recover(); e != undefined {
					x = -1
				}
			}()
			a := 1
			b := 0
			x = a / b
			return
		}
		if safe() != -1 { raise("fail") }`,
	}

	for i, src := range scripts {
		t.Run(scriptName(src, i), func(t *testing.T) {
			runOK(t, src)
		})
	}
}

// Adds coverage for opcodes not exercised by the original static cases — defer, method calls, closures with frees,
// selector assignments, and big array literals.
func TestComputeMaxStack_StaticExtended(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		ins  bc.Instructions
		want int
	}{
		{
			// receiver + 2 args, then CallMember pops them all and pushes 1
			"member call receiver+2 args -> peak 3",
			bc.Instructions{
				compiler.NewLoadGlobal(0), // receiver
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewCallMember(2, member.Unknown, 0, false),
				compiler.NewPop(),
			},
			3,
		},
		{
			// receiver + spread array: the VM never expands the spread on the caller's stack
			"member call with spread -> peak 2",
			bc.Instructions{
				compiler.NewLoadGlobal(0), // receiver
				compiler.NewLoadGlobal(1), // array to spread
				compiler.NewCallMember(1, member.Unknown, 0, true),
			},
			2,
		},
		{
			// defer fn(a, b): push fn, a, b; Defer pops all 3
			"defer with 2 args -> peak 3",
			bc.Instructions{
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewDefer(2),
			},
			3,
		},
		{
			// defer obj.m(a, b): push receiver, a, b; DeferMember pops 3
			"defer member with 2 args -> peak 3",
			bc.Instructions{
				compiler.NewLoadGlobal(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(1),
				compiler.NewDeferMember(2, member.Unknown, 0),
			},
			3,
		},
		{
			// MakeClosure NF=3: 3 free-var pointers must be on stack before
			"closure with 3 free vars -> peak 3",
			bc.Instructions{
				compiler.NewLoadLocalPtr(0),
				compiler.NewLoadLocalPtr(1),
				compiler.NewLoadLocalPtr(2),
				compiler.NewMakeClosure(0, 3),
			},
			3,
		},
		{
			// a.b[k] = v: value, a, .b, k, then AssignIndex pops 3 -> peak 3
			"index assign through a property -> peak 3",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0), // value
				compiler.NewLoadGlobal(0),          // a
				compiler.NewAccessProperty(member.Unknown, 0),
				compiler.NewLoadStaticPrimitive(1), // k
				compiler.NewAssignIndex(),
			},
			3,
		},
		{
			// a.b = v: value, a, then AssignProperty pops 2 -> peak 2
			"property assign -> peak 2",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0), // value
				compiler.NewLoadGlobal(0),          // a
				compiler.NewAssignProperty(member.Unknown, 0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
			},
			2,
		},
		{
			// 8-element array
			"array of 8 -> peak 8",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewMakeArray(8),
			},
			8,
		},
		{
			// SliceStep pops 4 (target+lo+hi+step), pushes 1
			"slice with step -> peak 4",
			bc.Instructions{
				compiler.NewLoadGlobal(0),          // target
				compiler.NewLoadStaticPrimitive(0), // lo
				compiler.NewLoadStaticPrimitive(1), // hi
				compiler.NewLoadStaticPrimitive(2), // step
				compiler.NewSliceStep(),
			},
			4,
		},
		{
			// OrJump: same behaviour as AndJump for MaxStack
			"or chain a || b -> peak 1",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewOrJump(7),
				compiler.NewLoadStaticPrimitive(1),
			},
			1,
		},
		{
			// Dead-code after Return is skipped (analyzer treats Return as terminator)
			"unreachable code after return is ignored",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewReturn(true),
				// these instructions are dead — must not raise peak
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
			},
			1,
		},
		{
			// Unconditional jump over code that pushes a lot
			"unconditional jump skips high-push region",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewJump(5),
				compiler.NewLoadStaticPrimitive(0), // dead 2
				compiler.NewLoadStaticPrimitive(0), // dead 3
				compiler.NewLoadStaticPrimitive(0), // dead 4
				compiler.NewLoadStaticPrimitive(0), // 5 (target)
			},
			2, // first push (1), then jump preserves, then target push -> peak 2 at merge
		},
		{
			// Empty array / record arity zero
			"empty array literal -> peak 1",
			bc.Instructions{
				compiler.NewMakeArray(0),
			},
			1,
		},
		{
			// Pop-only ops shouldn't raise peak past entry height
			"pure pop sequence at height 0",
			bc.Instructions{
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewLoadStaticPrimitive(0),
				compiler.NewEqual(), // 2 -> 1
				compiler.NewPop(),   // 1 -> 0
			},
			2,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := compiler.ComputeMaxStack(tc.ins)
			require.Equal(t, tc.want, got)
		})
	}
}

// defaultVM answers a VM with the default limits, which NewVM never refuses.
func defaultVM() *vm.VM {
	m, err := vm.NewVM(vm.Limits{})
	if err != nil {
		panic(err)
	}
	return m
}
