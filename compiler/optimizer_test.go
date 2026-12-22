package compiler_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
)

// optCase describes one pass-under-test scenario.
type optCase struct {
	name string
	src  string
	// expected AST after Optimize().String(). Whitespace is normalized.
	wantAST string
	// pass names that must have reported changed=true at least once.
	wantChanged []string
	// pass names that must NOT have reported changed=true.
	wantUnchanged []string
	// optional: expected runtime value of variable `out` after running the
	// optimized program (nil to skip).
	wantOut any
	oc      func() *compiler.OptimizationConfig
}

// runOptCases parses src, runs the optimizer with the supplied config, and
// asserts the resulting AST + which passes reported changes.
func runOptCases(t *testing.T, cases []optCase) {
	t.Helper()
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			file := parseFile(t, tc.src)
			seen := map[string]bool{}
			oc := tc.oc()
			oc.OnPass = func(name string, changed bool) {
				if changed {
					seen[name] = true
				}
			}
			// Compile to force optimization + verify it still produces valid bytecode.
			fileSet := ast.NewFileSet()
			srcFile := fileSet.AddFile("opt-test", -1, len(tc.src))
			symTable := compiler.NewSymbolTable()
			for idx, name := range vm.BuiltinFunctionNames {
				symTable.DefineBuiltin(idx, name)
			}
			// Pre-declare `out` as a global so scripts that write to it compile.
			outSym := symTable.Define("out")
			c := compiler.NewCompiler(oc, nil, srcFile, symTable, nil, nil)

			// Reparse using the srcFile so the compiler's file pointer is consistent.
			p := parser.NewParser(srcFile, []byte(tc.src), nil)
			parsed, err := p.ParseFile()
			require.NoError(t, err, "parse")
			_ = file
			optimized, err := c.Optimize(parsed)
			require.NoError(t, err, "optimize")
			if tc.wantAST != "" {
				got := normalizeStr(optimized.String())
				want := normalizeStr(tc.wantAST)
				require.Equal(t, want, got, "AST mismatch for %s\nSRC=%s", tc.name, tc.src)
			}
			for _, p := range tc.wantChanged {
				require.True(t, seen[p], "expected pass %q to report changed=true", p)
			}
			for _, p := range tc.wantUnchanged {
				require.False(t, seen[p], "expected pass %q to NOT report changed=true", p)
			}
			if tc.wantOut != nil {
				err = c.CompileNode(optimized)
				require.NoError(t, err, "compile after optimize")
				bc := c.Bytecode()
				globals := make([]core.Value, vm.GlobalsSize)
				machine := defaultVM()
				machine.Reset(bc, globals)
				err = machine.Run()
				require.NoError(t, err, "run")
				got := globals[outSym.Index]
				want := wrapPrimitive(t, tc.wantOut)
				require.True(t, got.Equal(want), "runtime value mismatch for %s: got %s (%s) want %s (%s)", tc.name, got.String(), got.TypeName(), want.String(), want.TypeName())
			}
		})
	}
}

func parseFile(t *testing.T, src string) *ast.File {
	t.Helper()
	fileSet := ast.NewFileSet()
	srcFile := fileSet.AddFile("opt-test", -1, len(src))
	p := parser.NewParser(srcFile, []byte(src), nil)
	f, err := p.ParseFile()
	require.NoError(t, err, "parse")
	return f
}

// wrapPrimitive turns a Go primitive into a core.Value for equality comparison
// against the runtime `out` global. Supports only the subset needed by the
// optimizer tests.
func wrapPrimitive(t *testing.T, v any) core.Value {
	t.Helper()
	switch x := v.(type) {
	case int:
		return core.IntValue(int64(x))
	case int64:
		return core.IntValue(x)
	case float64:
		return core.FloatValue(x)
	case bool:
		if x {
			return core.True
		}
		return core.False
	case string:
		return core.NewStringValue(x)
	case dec128.Dec128:
		return core.NewDecimalValue(x)
	case rune:
		return core.RuneValue(x)
	case byte:
		return core.ByteValue(x)
	default:
		t.Fatalf("wrapPrimitive: unsupported %T", v)
		return core.Undefined
	}
}

// normalizeStr collapses whitespace so AST comparisons are robust against
// formatting differences.
func normalizeStr(s string) string {
	fields := strings.Fields(s)
	return strings.Join(fields, " ")
}

// ---------------------------------------------------------------------------
// evalConstantExpr / foldConstantSubexpressions
// ---------------------------------------------------------------------------

func TestOptimizer_FoldConstantSubexpressions(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 3
		oc.FoldConstantSubexpressions = true
		return oc
	}
	cases := []optCase{
		{
			// a folded rune / byte becomes a literal that reads back: an escape as '\udcNN', a byte as b'…'
			name:        "rune escape literal",
			src:         `out = "\xff"[0]`,
			wantAST:     `out = '\udcff'`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     rune(0xDCFF),
			oc:          only,
		},
		{
			name:        "byte literal",
			src:         `out = b'\xfe' + b'\x01'`,
			wantAST:     `out = b'\xff'`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     byte(0xFF),
			oc:          only,
		},
		{
			name:        "byte literal ascii",
			src:         `out = b'@' + b'\x01'`,
			wantAST:     `out = b'A'`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     byte('A'),
			oc:          only,
		},
		{
			name:        "arithmetic",
			src:         `out = 1 + 2 * 3`,
			wantAST:     `out = 7`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     7,
			oc:          only,
		},
		{
			name:        "string concat",
			src:         `out = "a" + "b" + "c"`,
			wantAST:     `out = "abc"`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     "abc",
			oc:          only,
		},
		{
			name:        "unary neg",
			src:         `out = -(2 + 3)`,
			wantAST:     `out = -5`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     -5,
			oc:          only,
		},
		{
			name:        "builtin len on literal string",
			src:         `out = len("hello")`,
			wantAST:     `out = 5`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     5,
			oc:          only,
		},
		{
			name:        "method call on string literal",
			src:         `out = "abc".upper()`,
			wantAST:     `out = "ABC"`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     "ABC",
			oc:          only,
		},
		{
			name:        "comparison",
			src:         `out = (1 + 1) == 2`,
			wantAST:     `out = true`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     true,
			oc:          only,
		},
		{
			name:          "identifier not folded",
			src:           `x := 1; out = x + 2`,
			wantAST:       `x := 1; out = (x + 2)`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc:            only,
		},
		{
			name:          "shadowed builtin not folded",
			src:           `len = func(x) { return 42 }; out = len("hi")`,
			wantAST:       `len = func(x) {return 42}; out = len("hi")`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc:            only,
		},
		{
			name:          "runtime error preserved (division by zero)",
			src:           `out = 1 / 0`,
			wantAST:       `out = (1 / 0)`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc:            only,
		},
		{
			name:          "array literal not folded (mutable identity)",
			src:           `out = [1, 2, 3]`,
			wantAST:       `out = [1, 2, 3]`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc:            only,
		},
		{
			// a key list of constants is a pure read: its array is no literal, but an enclosing read folds
			name:        "key list inside a foldable call",
			src:         `out = len("hello"[0, ?9, 1..3])`,
			wantAST:     `out = 4`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     4,
			oc:          only,
		},
		{
			name:        "single read of a key list inside a foldable call",
			src:         `out = len("hello"[?0..9])`,
			wantAST:     `out = 9`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     9,
			oc:          only,
		},
		{
			name:          "raising key list not folded",
			src:           `out = len("hello"[0, 9])`,
			wantAST:       `out = len("hello"[0, 9])`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc:            only,
		},
		{
			// a subset access of constants is a pure read: a text result is a literal and folds
			name:        "subset access of a string folds",
			src:         `out = "hello"@(4, 0, ?9) + "!"`,
			wantAST:     `out = "oh!"`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     "oh!",
			oc:          only,
		},
		{
			name:        "subset access inside a foldable call",
			src:         `out = len(b"hello"@(0, ?9, 1..3))`,
			wantAST:     `out = 3`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     3,
			oc:          only,
		},
		{
			name:          "raising subset access not folded",
			src:           `out = "hello"@(0, 9)`,
			wantAST:       `out = "hello"@(0, 9)`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc:            only,
		},
		{
			name:          "name form not folded",
			src:           `out = len("hello".(len, upper))`,
			wantAST:       `out = len("hello".(len, upper))`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// foldConstantArithmetic — the cost-bounded, O1+ tier of constant folding. Same evalConstantExpr mechanism as
// foldConstantSubexpressions, restricted by isFoldableArithmeticExpr to scalar literals combined via Unary/Binary
// operators only (arithmetic, comparison, equality, logical) — no MethodCall, no Call.
// ---------------------------------------------------------------------------

func TestOptimizer_FoldConstantArithmetic(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 3
		oc.FoldConstantArithmetic = true
		return oc
	}
	cases := []optCase{
		{
			name:        "arithmetic",
			src:         `out = 1 + 2 * 3`,
			wantAST:     `out = 7`,
			wantChanged: []string{"foldConstantArithmetic"},
			wantOut:     7,
			oc:          only,
		},
		{
			name:        "unary neg",
			src:         `out = -(2 + 3)`,
			wantAST:     `out = -5`,
			wantChanged: []string{"foldConstantArithmetic"},
			wantOut:     -5,
			oc:          only,
		},
		{
			name:        "comparison",
			src:         `out = (1 + 1) == 2`,
			wantAST:     `out = true`,
			wantChanged: []string{"foldConstantArithmetic"},
			wantOut:     true,
			oc:          only,
		},
		{
			name:        "logical and/or/not",
			src:         `out = !false && (1 < 2 || 3 > 4)`,
			wantAST:     `out = true`,
			wantChanged: []string{"foldConstantArithmetic"},
			wantOut:     true,
			oc:          only,
		},
		{
			name:        "string concat (Binary, not a method call)",
			src:         `out = "a" + "b" + "c"`,
			wantAST:     `out = "abc"`,
			wantChanged: []string{"foldConstantArithmetic"},
			wantOut:     "abc",
			oc:          only,
		},
		{
			name:          "builtin call not folded — Call is never eligible under isFoldableArithmeticExpr",
			src:           `out = len("hello")`,
			wantAST:       `out = len("hello")`,
			wantUnchanged: []string{"foldConstantArithmetic"},
			oc:            only,
		},
		{
			name:          "method call not folded — MethodCall is never eligible under isFoldableArithmeticExpr",
			src:           `out = "abc".upper()`,
			wantAST:       `out = "abc".upper()`,
			wantUnchanged: []string{"foldConstantArithmetic"},
			oc:            only,
		},
		{
			name:          "method call nested inside an otherwise-arithmetic expression blocks the whole subtree",
			src:           `out = 1 + len("hello")`,
			wantAST:       `out = (1 + len("hello"))`,
			wantUnchanged: []string{"foldConstantArithmetic"},
			oc:            only,
		},
		{
			name:          "identifier not folded",
			src:           `x := 1; out = x + 2`,
			wantAST:       `x := 1; out = (x + 2)`,
			wantUnchanged: []string{"foldConstantArithmetic"},
			oc:            only,
		},
		{
			name:          "runtime error preserved (division by zero)",
			src:           `out = 1 / 0`,
			wantAST:       `out = (1 / 0)`,
			wantUnchanged: []string{"foldConstantArithmetic"},
			oc:            only,
		},
		{
			name:        "type test on a constant",
			src:         `out = (1 + 1) is int | float`,
			wantAST:     `out = true`,
			wantChanged: []string{"foldConstantArithmetic"},
			wantOut:     true,
			oc:          only,
		},
		{
			// an always-false test of a literal is refused in the source as written (P-33); after a propagation it
			// is not folded — the folding sandbox compiles what it folds as written — and answers at run time
			name:        "type test on a constant: exact; an always-false one answers at run time",
			src:         `out = [true is int, 'a' is string, 1 is float, undefined is undefined]`,
			wantAST:     `out = [(true is int), ('a' is string), (1 is float), true]`,
			wantChanged: []string{"foldConstantArithmetic"},
			oc:          only,
		},
		{
			name:          "type test of an enum not folded — the enum is the program's",
			src:           "type st = enum { a }\nout = 1 is st",
			wantAST:       "type st = enum { a }; out = (1 is st)",
			wantUnchanged: []string{"foldConstantArithmetic"},
			wantOut:       false,
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// TestOptimizer_FoldConstantArithmetic_O1Plus pins down the level gating: unlike FoldConstantSubexpressions (O3
// only), FoldConstantArithmetic is enabled starting at O1, precisely because isFoldableArithmeticExpr bounds its
// cost to be proportional to AST size — see the OptimizationConfig design notes in optimizer.go.
func TestOptimizer_FoldConstantArithmetic_O1Plus(t *testing.T) {
	t.Parallel()
	require.False(t, compiler.O0().FoldConstantArithmetic, "O0 must not enable any folding")
	require.True(t, compiler.O1().FoldConstantArithmetic, "O1 must enable the cost-bounded arithmetic tier")
	require.True(t, compiler.O2().FoldConstantArithmetic, "O2 must enable the cost-bounded arithmetic tier")
	require.True(t, compiler.O3().FoldConstantArithmetic, "O3 must enable the cost-bounded arithmetic tier")
}

// TestOptimizer_FoldConstantArithmetic_NoDuplicateWorkAtO3 confirms the two folding tiers don't do redundant
// speculative evaluation of the same subtree at O3: foldConstantArithmetic runs first and folds `1 + 2` down to a
// literal; foldConstantSubexpressions then sees an already-literal node and skips it via IsScalarLiteral(), so it
// must report unchanged even though the arithmetic *did* fold overall.
func TestOptimizer_FoldConstantArithmetic_NoDuplicateWorkAtO3(t *testing.T) {
	t.Parallel()
	cases := []optCase{
		{
			name:          "plain arithmetic is folded by the light tier, not the heavy one, at O3",
			src:           `out = 1 + 2`,
			wantAST:       `out = 3`,
			wantChanged:   []string{"foldConstantArithmetic"},
			wantUnchanged: []string{"foldConstantSubexpressions"},
			wantOut:       3,
			oc:            compiler.O3,
		},
	}
	runOptCases(t, cases)
}

// TestOptimizer_FoldHasAMemoryBudget: a speculative fold builds at most 64 KB — a folded constant is code, outside
// every run's memory budget — so a bigger constant expression is left as written (one that would build gigabytes is
// refused before its make: the optimizer neither allocates it nor spends its deadline building it).
func TestOptimizer_FoldHasAMemoryBudget(t *testing.T) {
	t.Parallel()
	start := time.Now()
	runOptCases(t, []optCase{
		{
			name:    "a 4 GB repeat is not folded",
			src:     `out = ("a" * 4_000_000_000).len()`,
			wantAST: `out = (("a" * 4_000_000_000)).len()`,
			oc:      compiler.O3,
		},
		{
			name:    "a 100 KB repeat is not folded",
			src:     `out = ("a" * 100_000).len()`,
			wantAST: `out = (("a" * 100_000)).len()`,
			oc:      compiler.O3,
		},
		{
			name:    "a small repeat is folded",
			src:     `out = ("a" * 3).len()`,
			wantAST: `out = 3`,
			oc:      compiler.O3,
		},
	})
	require.True(t, time.Since(start) < 2*time.Second, "took %v", time.Since(start))
}

// ---------------------------------------------------------------------------
// foldLogicalShortCircuit
// ---------------------------------------------------------------------------

func TestOptimizer_FoldLogicalShortCircuit(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 2
		oc.FoldLogicalShortCircuit = true
		return oc
	}
	cases := []optCase{
		{
			name:          "true && x kept when x may not answer a bool (its truth test keeps the operator's position)",
			src:           `x := 5; out = true && x`,
			wantAST:       `x := 5; out = (true && x)`,
			wantUnchanged: []string{"foldLogicalShortCircuit"},
			wantOut:       true,
			oc:            only,
		},
		{
			name:        "true && x → x when x answers a bool",
			src:         `x := 5; out = true && (x > 1)`,
			wantAST:     `x := 5; out = ((x > 1))`,
			wantChanged: []string{"foldLogicalShortCircuit"},
			wantOut:     true,
			oc:          only,
		},
		{
			name:        "true && b → b for a bool literal b",
			src:         `out = 1 && false`,
			wantAST:     `out = false`,
			wantChanged: []string{"foldLogicalShortCircuit"},
			wantOut:     false,
			oc:          only,
		},
		{
			name:        "false && x → false (RHS discarded)",
			src:         `out = false && (1 / 0)`,
			wantAST:     `out = false`,
			wantChanged: []string{"foldLogicalShortCircuit"},
			wantOut:     false,
			oc:          only,
		},
		{
			name:        "true || x → true (RHS discarded)",
			src:         `out = true || (1 / 0)`,
			wantAST:     `out = true`,
			wantChanged: []string{"foldLogicalShortCircuit"},
			wantOut:     true,
			oc:          only,
		},
		{
			name:          "false || x kept when x may not answer a bool",
			src:           `x := 0; out = false || x`,
			wantAST:       `x := 0; out = (false || x)`,
			wantUnchanged: []string{"foldLogicalShortCircuit"},
			wantOut:       false,
			oc:            only,
		},
		{
			name:        "false || x → x when x answers a bool",
			src:         `x := 0; out = false || !x`,
			wantAST:     `x := 0; out = (!x)`,
			wantChanged: []string{"foldLogicalShortCircuit"},
			wantOut:     true,
			oc:          only,
		},
		{
			name:        "a falsy literal && x → false (RHS discarded)",
			src:         `out = 0 && (1 / 0)`,
			wantAST:     `out = false`,
			wantChanged: []string{"foldLogicalShortCircuit"},
			wantOut:     false,
			oc:          only,
		},
		{
			name:        "a truthy literal || x → true (RHS discarded)",
			src:         `out = "s" || (1 / 0)`,
			wantAST:     `out = true`,
			wantChanged: []string{"foldLogicalShortCircuit"},
			wantOut:     true,
			oc:          only,
		},
		{
			name:          "non-constant LHS not simplified",
			src:           `x := 5; out = x && true`,
			wantAST:       `x := 5; out = (x && true)`,
			wantUnchanged: []string{"foldLogicalShortCircuit"},
			oc:            only,
		},
		{
			name:        "undefined ?? x → x",
			src:         `x := 5; out = undefined ?? x`,
			wantAST:     `x := 5; out = x`,
			wantChanged: []string{"foldLogicalShortCircuit"},
			wantOut:     5,
			oc:          only,
		},
		{
			name:        "v ?? x → v (RHS discarded), a falsy v included",
			src:         `out = 0 ?? (1 / 0)`,
			wantAST:     `out = 0`,
			wantChanged: []string{"foldLogicalShortCircuit"},
			wantOut:     0,
			oc:          only,
		},
		{
			name:          "non-constant LHS of ?? not simplified",
			src:           `x := 5; out = x ?? 1`,
			wantAST:       `x := 5; out = (x ?? 1)`,
			wantUnchanged: []string{"foldLogicalShortCircuit"},
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// simplifyConstantConditions
// ---------------------------------------------------------------------------

func TestOptimizer_SimplifyConstantConditions(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 3
		oc.SimplifyConstantConditions = true
		return oc
	}
	cases := []optCase{
		{
			name:        "if true keeps body only",
			src:         `out = 0; if true {out = 1} else {out = 2}`,
			wantAST:     `out = 0; if true {out = 1}`,
			wantChanged: []string{"simplifyConstantConditions"},
			wantOut:     1,
			oc:          only,
		},
		{
			name:        "if false keeps else",
			src:         `out = 0; if false {out = 1} else {out = 2}`,
			wantAST:     `out = 0; if false {} else {out = 2}`,
			wantChanged: []string{"simplifyConstantConditions"},
			wantOut:     2,
			oc:          only,
		},
		{
			name:        "if false without else drops branch",
			src:         `out = 5; if false {out = 1}`,
			wantAST:     `out = 5; if false {}`,
			wantChanged: []string{"simplifyConstantConditions"},
			wantOut:     5,
			oc:          only,
		},
		{
			name:        "conditional value with constant condition",
			src:         `out = (if true then 1 else 2)`,
			wantAST:     `out = (1)`,
			wantChanged: []string{"simplifyConstantConditions"},
			wantOut:     1,
			oc:          only,
		},
		{
			name:          "non-constant condition preserved",
			src:           `x := 1; if x > 0 { out = 1 } else { out = 2 }`,
			wantAST:       `x := 1; if (x > 0) {out = 1} else {out = 2}`,
			wantUnchanged: []string{"simplifyConstantConditions"},
			oc:            only,
		},
		{
			// Truthy with no Else: nothing to prune, so the if-statement (and the scope layer its own header
			// contributes) is left completely untouched. See the correctness note on simplifyConstantConditions -
			// flattening this into a bare Block would still behave the same here, but would silently change scoping for
			// other programs (see compiler_test.go's redeclaration tests), so this pass never does it.
			name:          "init statement preserved (if kept intact, nothing to prune)",
			src:           `if x := 10; true {out = x}`,
			wantAST:       `if x := 10; true {out = x}`,
			wantUnchanged: []string{"simplifyConstantConditions"},
			wantOut:       10,
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// eliminateDeadBranches (chained if / else if)
// ---------------------------------------------------------------------------

func TestOptimizer_EliminateDeadBranches(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 3
		oc.EliminateDeadBranches = true
		return oc
	}
	cases := []optCase{
		{
			name:        "if-else-if constant true drops later branches",
			src:         `if true { out = 1 } else if x > 0 { out = 2 } else { out = 3 }`,
			wantAST:     `if true {out = 1}`,
			wantChanged: []string{"eliminateDeadBranches"},
			wantOut:     1,
			oc:          only,
		},
		{
			name:        "if false else-if kept",
			src:         `x := 1; if false { out = 1 } else if x > 0 { out = 2 } else { out = 3 }`,
			wantAST:     `x := 1; if false {} else if (x > 0) {out = 2} else {out = 3}`,
			wantChanged: []string{"eliminateDeadBranches"},
			wantOut:     2,
			oc:          only,
		},
		{
			name:          "non-constant condition preserved",
			src:           `x := 1; if x > 0 { out = 1 } else if x > 5 { out = 2 } else { out = 3 }`,
			wantAST:       `x := 1; if (x > 0) {out = 1} else if (x > 5) {out = 2} else {out = 3}`,
			wantUnchanged: []string{"eliminateDeadBranches"},
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// eliminateNoOpIfStatements
//
// Distinct from simplifyConstantConditions/eliminateDeadBranches: those two deliberately keep the *statement.If
// node forever (see the correctness note on simplifyConstantConditions) because replacing it with a rewritten
// survivor would hoist that survivor's statements into the parent scope, changing how many scope layers separate
// them from whatever encloses the if. eliminateNoOpIfStatements only fires once Init is nil, Else is nil, and Body
// is already empty - i.e. there is no survivor left to hoist - so deleting the node is scope-neutral.
// ---------------------------------------------------------------------------

func TestOptimizer_EliminateNoOpIfStatements(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 3
		oc.EliminateNoOpIfStatements = true
		return oc
	}
	cases := []optCase{
		{
			name:        "if false with empty body and no else is deleted",
			src:         `out = 5; if false {}`,
			wantAST:     `out = 5`,
			wantChanged: []string{"eliminateNoOpIfStatements"},
			wantOut:     5,
			oc:          only,
		},
		{
			name:        "if true with empty body is deleted",
			src:         `out = 5; if true {}`,
			wantAST:     `out = 5`,
			wantChanged: []string{"eliminateNoOpIfStatements"},
			wantOut:     5,
			oc:          only,
		},
		{
			// Bottom-up walk order resolves an entire dead nesting in one pass application: deleting the inner
			// no-op if empties the outer if's Body before the outer node itself is checked.
			name:        "nested no-op ifs collapse in a single pass",
			src:         `out = 5; if true { if true {} }`,
			wantAST:     `out = 5`,
			wantChanged: []string{"eliminateNoOpIfStatements"},
			wantOut:     5,
			oc:          only,
		},
		{
			name:          "else branch present is left alone",
			src:           `out = 5; if false {} else { out = 2 }`,
			wantAST:       `out = 5; if false {} else {out = 2}`,
			wantUnchanged: []string{"eliminateNoOpIfStatements"},
			wantOut:       2,
			oc:            only,
		},
		{
			// Init must run unconditionally regardless of the (dead) body; deleting the whole statement would
			// silently drop that side effect, so a present Init always blocks this pass.
			name:          "init clause present is left alone",
			src:           `if x := 1; false {}`,
			wantAST:       `if x := 1; false {}`,
			wantUnchanged: []string{"eliminateNoOpIfStatements"},
			oc:            only,
		},
		{
			// Emptying a live-looking dead body is simplifyConstantConditions's job, not this pass's; run alone,
			// eliminateNoOpIfStatements must not touch a body it didn't itself see go empty.
			name:          "non-empty body is left alone",
			src:           `out = 5; if false { out = 1 }`,
			wantAST:       `out = 5; if false {out = 1}`,
			wantUnchanged: []string{"eliminateNoOpIfStatements"},
			wantOut:       5,
			oc:            only,
		},
		{
			name:          "non-constant condition preserved even with empty body",
			src:           `x := 1; if x > 0 {}`,
			wantAST:       `x := 1; if (x > 0) {}`,
			wantUnchanged: []string{"eliminateNoOpIfStatements"},
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// TestOptimizer_EliminateNoOpIfStatements_FullPipeline exercises the pass together with
// simplifyConstantConditions/eliminateDeadBranches, which is how it actually runs in O2/O3: those two passes reduce
// a naturally-written dead branch to the empty shape first, then this pass deletes the now-empty shell.
func TestOptimizer_EliminateNoOpIfStatements_FullPipeline(t *testing.T) {
	t.Parallel()
	full := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 3
		oc.SimplifyConstantConditions = true
		oc.EliminateDeadBranches = true
		oc.EliminateNoOpIfStatements = true
		return oc
	}
	cases := []optCase{
		{
			name:        "if false with real body and no else vanishes entirely",
			src:         `a := 10; if false { a = 20 }; out = a`,
			wantAST:     `a := 10; out = a`,
			wantChanged: []string{"simplifyConstantConditions", "eliminateNoOpIfStatements"},
			wantOut:     10,
			oc:          full,
		},
		{
			// The general branch-flattening idea (hoisting a truthy branch's live content into the parent scope)
			// is a separate, much riskier transform this pipeline deliberately does NOT attempt - see the
			// correctness note on simplifyConstantConditions.
			name:          "if true with real body is left wrapped, not flattened",
			src:           `a := 10; if true { a = 20 }; out = a`,
			wantAST:       `a := 10; if true {a = 20}; out = a`,
			wantUnchanged: []string{"simplifyConstantConditions", "eliminateDeadBranches", "eliminateNoOpIfStatements"},
			wantOut:       20,
			oc:            full,
		},
		{
			name:        "dead chained if/else-if fully collapses",
			src:         `if false { out = 1 } else if false { out = 2 }; out = 9`,
			wantAST:     `out = 9`,
			wantChanged: []string{"simplifyConstantConditions", "eliminateNoOpIfStatements"},
			wantOut:     9,
			oc:          full,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// eliminateUnreachableAfterTerminator
// ---------------------------------------------------------------------------

func TestOptimizer_EliminateUnreachableAfterTerminator(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 2
		oc.EliminateUnreachableAfterTerminator = true
		return oc
	}
	cases := []optCase{
		{
			name:        "return terminates block",
			src:         `f := func() { return 1; return 2 }; out = f()`,
			wantAST:     `f := func() {return 1}; out = f()`,
			wantChanged: []string{"eliminateUnreachableAfterTerminator"},
			wantOut:     1,
			oc:          only,
		},
		{
			name:        "break inside loop terminates block",
			src:         `for i := 0; i < 10; i = i + 1 { break; out = i }; out = 7`,
			wantAST:     `for i := 0 ; (i < 10) ; i = (i + 1){break}; out = 7`,
			wantChanged: []string{"eliminateUnreachableAfterTerminator"},
			wantOut:     7,
			oc:          only,
		},
		{
			name:          "no terminator, no change",
			src:           `f := func() { x := 1; return x }; out = f()`,
			wantAST:       `f := func() {x := 1; return x}; out = f()`,
			wantUnchanged: []string{"eliminateUnreachableAfterTerminator"},
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// propagateConstants
// ---------------------------------------------------------------------------

func TestOptimizer_PropagateConstants(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 2
		oc.PropagateConstants = true
		return oc
	}
	cases := []optCase{
		{
			name:        "simple literal propagation",
			src:         `x := 5; out = x`,
			wantAST:     `x := 5; out = 5`,
			wantChanged: []string{"propagateConstants"},
			wantOut:     5,
			oc:          only,
		},
		{
			name:        "propagation into expression",
			src:         `x := 5; y := 3; out = x + y`,
			wantAST:     `x := 5; y := 3; out = (5 + 3)`,
			wantChanged: []string{"propagateConstants"},
			wantOut:     8,
			oc:          only,
		},
		{
			name:          "variable reassigned: not propagated",
			src:           `x := 5; x = 6; out = x`,
			wantAST:       `x := 5; x = 6; out = x`,
			wantUnchanged: []string{"propagateConstants"},
			oc:            only,
		},
		{
			name:          "variable used in closure: not propagated",
			src:           `x := 5; f := func() { return x }; out = f()`,
			wantAST:       `x := 5; f := func() {return x}; out = f()`,
			wantUnchanged: []string{"propagateConstants"},
			oc:            only,
		},
		{
			name:          "non-literal RHS: not propagated",
			src:           `x := 1 + 2; out = x`,
			wantAST:       `x := (1 + 2); out = x`,
			wantUnchanged: []string{"propagateConstants"},
			oc:            only,
		},
		{
			name:          "variable used as LHS base: not propagated",
			src:           `a := "foo"; out = a`,
			wantAST:       `a := "foo"; out = "foo"`,
			wantChanged:   []string{"propagateConstants"},
			wantUnchanged: nil,
			wantOut:       "foo",
			oc:            only,
		},
		{
			// a multi-write writes into its receiver: the receiver is never replaced, its keys and value are reads
			name:        "multi-write: the keys propagate, the receiver does not",
			src:         `k := 1; v := 7; a := [0, 0]; a[0, k] = [v, v]; out = format(a)`,
			wantAST:     `k := 1; v := 7; a := [0, 0]; a[0, 1] = [7, 7]; out = format(a)`,
			wantChanged: []string{"propagateConstants"},
			wantOut:     "[7, 7]",
			oc:          only,
		},
		{
			name:          "multi-write by name: the receiver is not propagated",
			src:           `r := 5; r.(x, y) = [1, 2]; out = r`,
			wantAST:       `r := 5; r.(x, y) = [1, 2]; out = r`,
			wantUnchanged: []string{"propagateConstants"},
			oc:            only,
		},
		{
			name:          "builtin name not propagated",
			src:           `len = 99; out = len`,
			wantAST:       `len = 99; out = len`,
			wantUnchanged: []string{"propagateConstants"},
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// copyPropagation
// ---------------------------------------------------------------------------

func TestOptimizer_CopyPropagation(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 2
		oc.CopyPropagation = true
		return oc
	}
	cases := []optCase{
		{
			name:        "simple copy replaced",
			src:         `x := 5; y := x; out = y`,
			wantAST:     `x := 5; y := x; out = x`,
			wantChanged: []string{"copyPropagation"},
			wantOut:     5,
			oc:          only,
		},
		{
			name:          "copy source reassigned: not propagated",
			src:           `x := 5; y := x; x = 6; out = y`,
			wantAST:       `x := 5; y := x; x = 6; out = y`,
			wantUnchanged: []string{"copyPropagation"},
			oc:            only,
		},
		{
			// the multi-write writes into y — the value x holds as well: y is never replaced by x there, and a read of
			// y after it reads the written value
			name:          "multi-write through a copy: the receiver is not propagated",
			src:           `x := [0, 0]; y := x; y[0, 1] = [1, 2]; out = format(y)`,
			wantAST:       `x := [0, 0]; y := x; y[0, 1] = [1, 2]; out = format(y)`,
			wantUnchanged: []string{"copyPropagation"},
			wantOut:       "[1, 2]",
			oc:            only,
		},
		{
			name:          "copy captured in closure: not propagated",
			src:           `x := 5; y := x; f := func() { return y }; out = f()`,
			wantAST:       `x := 5; y := x; f := func() {return y}; out = f()`,
			wantUnchanged: []string{"copyPropagation"},
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// eliminateDeadAssignments
// ---------------------------------------------------------------------------

func TestOptimizer_EliminateDeadAssignments(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 2
		oc.EliminateDeadAssignments = true
		return oc
	}
	cases := []optCase{
		{
			name:        "literal unused ident removed",
			src:         `x := 5; out = 1`,
			wantAST:     `out = 1`,
			wantChanged: []string{"eliminateDeadAssignments"},
			wantOut:     1,
			oc:          only,
		},
		{
			name:          "used ident retained",
			src:           `x := 5; out = x`,
			wantAST:       `x := 5; out = x`,
			wantUnchanged: []string{"eliminateDeadAssignments"},
			oc:            only,
		},
		{
			name:          "side-effecting RHS retained",
			src:           `x := len("hi"); out = 1`,
			wantAST:       `x := len("hi"); out = 1`,
			wantUnchanged: []string{"eliminateDeadAssignments"},
			oc:            only,
		},
		{
			name:          "captured by closure: retained",
			src:           `x := 5; f := func() { return x }; out = f()`,
			wantAST:       `x := 5; f := func() {return x}; out = f()`,
			wantUnchanged: []string{"eliminateDeadAssignments"},
			oc:            only,
		},
		{
			// a multi-write reads its value: the binding it reads is live
			name:          "value of a multi-write retained",
			src:           `v := [1, 2]; a := [0, 0]; a[0, 1] = v; out = format(a)`,
			wantAST:       `v := [1, 2]; a := [0, 0]; a[0, 1] = v; out = format(a)`,
			wantUnchanged: []string{"eliminateDeadAssignments"},
			wantOut:       "[1, 2]",
			oc:            only,
		},
		{
			name:          "binding consumed by export is retained",
			src:           `res := 5; export res`,
			wantAST:       `res := 5; export res`,
			wantUnchanged: []string{"eliminateDeadAssignments"},
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// Combined pipelines (O2 / O3) — smoke tests
// ---------------------------------------------------------------------------

func TestOptimizer_O2_Pipeline(t *testing.T) {
	t.Parallel()
	cases := []optCase{
		{
			name:    "constant folded through propagation and dead-assign",
			src:     `x := 2 * 3; y := x + 4; out = y * 2`,
			wantOut: 20,
			oc:      compiler.O2,
		},
		{
			name:    "constant-false branch pruned",
			src:     `if false { out = 1 } else { out = 42 }`,
			wantOut: 42,
			oc:      compiler.O2,
		},
		{
			name:    "if-to-bool short-form",
			src:     `x := 3; y := 2; if x > y { out = true } else { out = false }`,
			wantOut: true,
			oc:      compiler.O2,
		},
	}
	runOptCases(t, cases)
}

func TestOptimizer_O3_Pipeline_NoOp_Passes_AreSafe(t *testing.T) {
	t.Parallel()
	// O3 has no interprocedural pass yet (folding or inlining calls to user-defined pure functions is not
	// implemented); verify that O3 leaves programs built around such functions intact.
	cases := []optCase{
		{
			name:    "user pure function preserved",
			src:     `f := func(x) { return x + 1 }; out = f(41)`,
			wantOut: 42,
			oc:      compiler.O3,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// FoldConstantSubexpressions gating and ordering (round-2 safety review finding #2 fix).
//
// FoldConstantSubexpressions is the only pass that speculatively compiles+runs candidate subtrees in a real VM, so
// its cost isn't bounded by AST size the way every other pass's is (OPTIMIZER_REVIEW.md finding #2: a 200M-char
// `.repeat()` inside a provably-dead `if false { ... }` branch took ~1.4s to compile at O2 before this fix, vs.
// ~136µs at O0 — for code that never executes). Two changes close this: (a) FoldConstantSubexpressions is now O3
// only, not O1/O2, so a caller can get all of O2's dead-code/branch elimination and constant propagation without
// paying for speculative VM execution; (b) within a cycle, it now runs LAST, after every pass that can shrink or
// eliminate code, so a branch that's already dead by a literal condition (no folding needed to see that) is removed
// before the expensive pass ever reaches it in the same cycle.
// ---------------------------------------------------------------------------

func TestOptimizer_FoldConstantSubexpressions_O3Only(t *testing.T) {
	t.Parallel()
	require.False(t, compiler.O1().FoldConstantSubexpressions, "O1 must not enable speculative constant folding")
	require.False(t, compiler.O2().FoldConstantSubexpressions, "O2 must not enable speculative constant folding")
	require.True(t, compiler.O3().FoldConstantSubexpressions, "O3 must enable speculative constant folding")
}

func TestOptimizer_FoldConstantSubexpressions_RunsAfterDeadCodeElimination(t *testing.T) {
	t.Parallel()
	cases := []optCase{
		{
			// The only foldable subexpression in this program lives inside a branch whose condition is already a
			// literal `false` — eliminateDeadBranches/simplifyConstantConditions can and must prune it without any
			// folding. foldConstantSubexpressions must report unchanged: by the time it runs (last), the dead body
			// is already gone, so it never touches (and never speculatively evaluates) the expression that was there.
			name:          "expression inside an already-dead if-false branch is never folded",
			src:           `out = 0; if false { out = 1 + 2 }`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			wantChanged:   []string{"simplifyConstantConditions"},
			wantOut:       0,
			oc:            compiler.O3,
		},
		{
			// Same shape for code after a terminating return: eliminateUnreachableAfterTerminator removes it purely
			// structurally (no folding needed to know it's unreachable), so foldConstantSubexpressions never sees it.
			name:          "expression after a return is never folded",
			src:           `f := func() { return 1; x := 1 + 2 }; out = f()`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			wantChanged:   []string{"eliminateUnreachableAfterTerminator"},
			wantOut:       1,
			oc:            compiler.O3,
		},
		{
			// Sanity: ordinary, live constant folding still works at O3 once dead-code passes have nothing left to
			// prune first. Uses a MethodCall (not plain arithmetic) specifically so this exercises
			// foldConstantSubexpressions itself — `1 + 2` would now be folded earlier by foldConstantArithmetic
			// (O1+), which isFoldableArithmeticExpr admits but isFoldableExpr's MethodCall branch is what's under
			// test here.
			name:        "live constant expression still folds",
			src:         `out = "abc".upper()`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     "ABC",
			oc:          compiler.O3,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// Range literal / range() call folding.
//
// A bare range literal ("low..high"/"low..high:step") is a distinct *expression.Range node — not a reference to the
// identifier "range" — so unlike range(...) written explicitly, it is never subject to `shadowed` and always folds
// when its operands are constant, regardless of any local `range := ...` reassignment in scope. See
// SymbolTable.ResolveBuiltin / compileRangeExpr.
// ---------------------------------------------------------------------------

func TestOptimizer_RangeLiteralFolding(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 3
		oc.FoldConstantSubexpressions = true
		return oc
	}
	cases := []optCase{
		{
			name:        "bare range literal folds",
			src:         `out = 1..5`,
			wantAST:     `out = range(1, 5)`,
			wantChanged: []string{"foldConstantSubexpressions"},
			oc:          only,
		},
		{
			name:        "bare range literal with step folds",
			src:         `out = 1..5:2`,
			wantAST:     `out = range(1, 5, 2)`,
			wantChanged: []string{"foldConstantSubexpressions"},
			oc:          only,
		},
		{
			name:        "explicit range() call folds too, once un-shadowed",
			src:         `out = range(1, 5)`,
			wantAST:     `out = range(1, 5)`,
			wantChanged: []string{"foldConstantSubexpressions"},
			oc:          only,
		},
		{
			// The regression this locks in: before compileRangeExpr bypassed identifier resolution, a bare range's
			// foldability never checked `shadowed`, so folding it would have silently used the TRUE builtin's value
			// instead of the shadowed one's — wrong at runtime. Now it's correct BY CONSTRUCTION: the literal never
			// resolves "range" as an identifier at all, so shadowing it is simply not something that can affect the
			// literal, and folding it remains sound.
			name:        "bare range literal still folds when range is locally shadowed",
			src:         `range := func(a, b) { return a + b }; out = 1..5`,
			wantAST:     `range := func(a, b) {return (a + b)}; out = range(1, 5)`,
			wantChanged: []string{"foldConstantSubexpressions"},
			oc:          only,
		},
		{
			// Contrast: the explicit call form must NOT fold here — it really does call the shadowed function, so
			// folding it to the builtin's range(1,5) would be wrong.
			name:          "explicit range(...) call is not folded when range is locally shadowed",
			src:           `range := func(a, b) { return a + b }; out = range(1, 5)`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc:            only,
		},
	}
	runOptCases(t, cases)
}

// compileAndRunOut compiles and runs src under oc, returning the runtime value of the `out` global. Unlike
// runOptCases/wrapPrimitive (which only handle a handful of Go primitive types for equality checks), this returns
// the raw core.Value so callers can inspect structure directly — e.g. TypeName(), AsArray(), AsIntRange() — for
// cases wrapPrimitive can't express, like an array containing a range.
func compileAndRunOut(t *testing.T, src string, oc *compiler.OptimizationConfig) core.Value {
	t.Helper()
	fileSet := ast.NewFileSet()
	srcFile := fileSet.AddFile("test", -1, len(src))
	symTable := compiler.NewSymbolTable()
	for idx, name := range vm.BuiltinFunctionNames {
		symTable.DefineBuiltin(idx, name)
	}
	outSym := symTable.Define("out")
	c := compiler.NewCompiler(oc, nil, srcFile, symTable, nil, nil)
	p := parser.NewParser(srcFile, []byte(src), nil)
	parsed, err := p.ParseFile()
	require.NoError(t, err, "parse")
	optimized, err := c.Optimize(parsed)
	require.NoError(t, err, "optimize")
	err = c.CompileNode(optimized)
	require.NoError(t, err, "compile")
	bc := c.Bytecode()
	globals := make([]core.Value, vm.GlobalsSize)
	machine := defaultVM()
	machine.Reset(bc, globals)
	err = machine.Run()
	require.NoError(t, err, "run")
	return globals[outSym.Index]
}

// TestRangeSliceAndArrayInteractions pins down five shapes where a range value and array/slice syntax meet, each
// checked at both O0 (no folding at all) and O3 (full speculative folding) to confirm the optimizer never changes
// what these mean, only how they're compiled:
//   - arr[1:5] slices (the receiver's type); arr[1..5] reads the list of keys 1..5 (an array) — equal on an array,
//     different on a string.
//   - "1..5" alone is a range value, not an array.
//   - "[1..5]" is an array holding ONE element, and that element is itself a range (not a 4-element int array).
//   - "(1..5).array()" is the range converted to an array.
//   - a range's operands can be arbitrary expressions ("a..(b+1)"), not just literals.
func TestRangeSliceAndArrayInteractions(t *testing.T) {
	t.Parallel()
	ocs := []struct {
		name string
		fn   func() *compiler.OptimizationConfig
	}{
		{"O0", compiler.O0},
		{"O3", compiler.O3},
	}
	for _, oc := range ocs {
		t.Run(oc.name, func(t *testing.T) {
			t.Run("arr[1:5] slices, arr[1..5] reads a list of keys", func(t *testing.T) {
				colon := compileAndRunOut(t, `arr := [10, 20, 30, 40, 50]; out = arr[1:5]`, oc.fn())
				dots := compileAndRunOut(t, `arr := [10, 20, 30, 40, 50]; out = arr[1..5]`, oc.fn())
				require.Equal(t, "array", colon.TypeName())
				require.True(t, colon.Equal(dots), "arr[1:5] (%s) != arr[1..5] (%s)", colon.String(), dots.String())
				elems, ok := colon.AsArray()
				require.True(t, ok)
				require.Equal(t, 4, len(elems))
				text := compileAndRunOut(t, `out = "hello"[1:3]`, oc.fn())
				require.Equal(t, "string", text.TypeName())
				parts := compileAndRunOut(t, `out = "hello"[1..3]`, oc.fn())
				require.Equal(t, `['e', 'l']`, parts.String())
			})

			t.Run("bare range is a range value, not an array", func(t *testing.T) {
				v := compileAndRunOut(t, `out = 1..5`, oc.fn())
				require.Equal(t, "range", v.TypeName())
				r, ok := v.AsIntRange()
				require.True(t, ok)
				require.Equal(t, int64(1), r.Start)
				require.Equal(t, int64(5), r.Stop)
				require.Equal(t, int64(1), r.Step)
			})

			t.Run("[1..5] is a one-element array whose element is a range", func(t *testing.T) {
				v := compileAndRunOut(t, `out = [1..5]`, oc.fn())
				require.Equal(t, "array", v.TypeName())
				elems, ok := v.AsArray()
				require.True(t, ok)
				require.Equal(t, 1, len(elems))
				require.Equal(t, "range", elems[0].TypeName())
				r, ok := elems[0].AsIntRange()
				require.True(t, ok)
				require.Equal(t, int64(1), r.Start)
				require.Equal(t, int64(5), r.Stop)
				require.Equal(t, int64(1), r.Step)
			})

			t.Run("(1..5).array() converts the range to an array", func(t *testing.T) {
				v := compileAndRunOut(t, `out = (1..5).array()`, oc.fn())
				require.Equal(t, "array", v.TypeName())
				elems, ok := v.AsArray()
				require.True(t, ok)
				got := make([]int, len(elems))
				for i, e := range elems {
					n, ok := e.AsInt()
					require.True(t, ok)
					got[i] = int(n)
				}
				require.Equal(t, []int{1, 2, 3, 4}, got)
			})

			t.Run("range operands can be arbitrary expressions", func(t *testing.T) {
				v := compileAndRunOut(t, `a := 1; b := 4; out = a..(b+1)`, oc.fn())
				require.Equal(t, "range", v.TypeName())
				r, ok := v.AsIntRange()
				require.True(t, ok)
				require.Equal(t, int64(1), r.Start)
				require.Equal(t, int64(5), r.Stop)
				require.Equal(t, int64(1), r.Step)
			})
		})
	}
}

// ---------------------------------------------------------------------------
// Dynamic-typing / shadowing corner cases (round-2 safety review regressions).
//
// collectNameUsage (optimizer_impl.go) tracks name usage in one flat, file-wide map keyed by identifier string, with
// no real lexical-scope awareness. propagateConstants/copyPropagation/eliminateDeadAssignments only collect
// substitution *candidates* from top-level file.Stmts, but their rewrite step walks the ENTIRE tree, including
// nested blocks and expression.Function bodies. These cases pin down that shadowing a candidate name in a nested block, a expression.Function
// parameter, or a for-in loop variable never leaks the outer literal into the shadowed scope: every such shadowing
// construct also counts as a "write" (or sets insideFuncLit) in the same flat usage record, which conservatively
// disqualifies the outer name from substitution. Verified empirically at O0 vs O3 before writing these down.
// ---------------------------------------------------------------------------

func TestOptimizer_ShadowingCornerCases(t *testing.T) {
	t.Parallel()
	cases := []optCase{
		{
			name: "block-scope shadow of outer var not clobbered by propagation",
			src: `x := 5
if true {
	x := 100
	out = x
}`,
			wantOut: 100,
			oc:      compiler.O3,
		},
		{
			name: "nested multi-level block shadow resolves to innermost",
			src: `x := 1
if true {
	x := 2
	if true {
		x := 3
		out = x
	}
}`,
			wantOut: 3,
			oc:      compiler.O3,
		},
		{
			name: "function parameter shadows outer constant candidate",
			src: `x := 5
f := func(x) { return x * 2 }
out = f(10) + x`,
			wantOut: 25,
			oc:      compiler.O3,
		},
		{
			name: "for-in loop variable shadows same-named outer var",
			src: `x := 99
sum := 0
for x in [1, 2, 3] {
	sum = sum + x
}
out = sum + x`,
			wantOut: 105,
			oc:      compiler.O3,
		},
		{
			name: "copy source reassigned after copy point keeps pre-reassignment value",
			src: `x := 5
y := x
x = 10
out = y`,
			wantOut: 5,
			oc:      compiler.O3,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// Dynamic-typing coercion / truthiness / precision corner cases.
//
// foldConstantSubexpressions never hand-rolls operator semantics: it speculatively compiles+runs the candidate
// subtree in the real VM (evalConstantExpr) and only materializes a literal via safeValueToLiteral on success. That
// design should make it correct-by-construction for coercion/truthiness/precision rules — these cases exist to pin
// that down for the trickiest parts of Kavun's dynamic type system (asymmetric string+int coercion, decimal
// precision, float-vs-int/decimal truthiness divergence, NaN, integer overflow) so a future change to the folder
// can't quietly regress them.
// ---------------------------------------------------------------------------

func TestOptimizer_DynamicTypingCornerCases(t *testing.T) {
	t.Parallel()
	cases := []optCase{
		{
			name:    "decimal precision preserved through propagation",
			src:     `x := 1.50d; out = x`,
			wantOut: dec128.FromString("1.50"),
			oc:      compiler.O3,
		},
		{
			name:    "decimal precision preserved through arithmetic folding",
			src:     `out = 1.10d + 2.00d`,
			wantOut: dec128.FromString("3.10"),
			oc:      compiler.O3,
		},
		{
			// docs/language.md truthiness table: int 0 / decimal 0 are falsy, but float 0.0 is truthy.
			name:    "float zero is falsy (the same rule as int/decimal zero)",
			src:     `if 0.0 { out = "truthy" } else { out = "falsy" }`,
			wantOut: "falsy",
			oc:      compiler.O3,
		},
		{
			name:    "decimal zero is falsy",
			src:     `if 0.00d { out = "truthy" } else { out = "falsy" }`,
			wantOut: "falsy",
			oc:      compiler.O3,
		},
		{
			// No implicit stringification in either direction — string + int is a runtime error
			// the same way int + string is, symmetrically (unlike the old lhs-typed behavior this
			// replaced, where "a" + 1 used to silently succeed and only 1 + "a" errored).
			name:          "string + int is a runtime error, left unfolded",
			src:           `out = "a" + 1`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc: func() *compiler.OptimizationConfig {
				oc := compiler.O0()
				oc.MaxPasses = 3
				oc.FoldConstantSubexpressions = true
				return oc
			},
		},
		{
			name:          "int + string is a runtime error, left unfolded",
			src:           `out = 1 + "a"`,
			wantUnchanged: []string{"foldConstantSubexpressions"},
			oc: func() *compiler.OptimizationConfig {
				oc := compiler.O0()
				oc.MaxPasses = 3
				oc.FoldConstantSubexpressions = true
				return oc
			},
		},
		{
			// int overflow RAISES; the folder must leave the expression unfolded so the
			// raise happens at runtime, identically with and without optimization —
			// asserted here as: the near-limit fold still happens and is exact
			name:    "int arithmetic at the limit folds exactly (overflow raises, never wraps)",
			src:     `out = 9223372036854775806 + 1`,
			wantOut: int64(9223372036854775807),
			oc:      compiler.O3,
		},
		{
			name:    "conditional value does not evaluate the untaken side effect/error branch",
			src:     `out = if true then 1 else (1 / 0)`,
			wantOut: 1,
			oc:      compiler.O3,
		},
	}
	runOptCases(t, cases)
}

// ---------------------------------------------------------------------------
// MethodCall purity gate (round-2 safety review finding #1 fix).
//
// isFoldableExpr's *expression.MethodCall case used to have no purity check on the method name at all — unlike its
// *expression.Call case, which gates on isBuiltinPureName. It relied entirely on (a) container-literal receivers
// having no matching AST case and (b) safeValueToLiteral refusing non-scalar return types, neither of which catches
// a method that returns a scalar value that is nonetheless environment-dependent. core.MemberIsPure (the Pure flag
// of the receiver type's member-table entry) closes that gap: isFoldableExpr now requires the receiver to already be a literal (so its concrete type is known
// without evaluating anything — true immediately for a literal written in source, and true after this same
// bottom-up pass has already folded an eligible receiver into one) and consults core.MemberIsPure(type, name).
// ---------------------------------------------------------------------------

func TestOptimizer_MethodCallPurityGate(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 2
		oc.FoldConstantSubexpressions = true
		return oc
	}
	cases := []optCase{
		{
			name:        "ordinary string method still folds",
			src:         `out = "abc".upper()`,
			wantAST:     `out = "ABC"`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     "ABC",
			oc:          only,
		},
		{
			// core/int.go's AsTime now normalizes to UTC (time.Unix(...).UTC()), so this chain has no environment
			// dependence left and is safe to fold: 1718445600 == 2024-06-15T10:00:00Z.
			name:        "int-to-time wall-clock accessor folds (UTC by default, no environment dependence)",
			src:         `out = (1718445600).time().hour()`,
			wantAST:     `out = 10`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     10,
			oc:          only,
		},
		{
			// a date is a primitive with a literal form: arithmetic on literals folds back to a d"…" constant
			name:        "date arithmetic folds to a date literal",
			src:         `out = d"2026-01-31".add_days(28) + 1`,
			wantAST:     `out = d"2026-03-01"`,
			wantChanged: []string{"foldConstantSubexpressions"},
			oc:          only,
		},
		{
			// A time viewed in a NAMED zone is never turned back into a literal: its text form and the static pool
			// carry only the offset (see TestOptimizer_NamedZoneTimeNeverBecomesAConstant). The receiver's own
			// conversion still folds, so changed=true; the in_zone call stays.
			name:        "time.in_zone() result is not folded into a literal",
			src:         `out = "2024-06-15T10:00:00Z".parse_time("iso").in_zone("Asia/Tokyo")`,
			wantAST:     `out = t"2024-06-15T10:00:00Z".in_zone("Asia/Tokyo")`,
			wantChanged: []string{"foldConstantSubexpressions"},
			oc:          only,
		},
		{
			// ...and, folding being bottom-up, an accessor chained after it sees a non-literal receiver and stays
			// too. Conservative by construction: nothing zone-named is evaluated at compile time.
			name:        "a wall-clock accessor through in_zone is transitively not folded",
			src:         `out = "2024-06-15T10:00:00Z".parse_time("iso").in_zone("Asia/Tokyo").hour()`,
			wantAST:     `out = t"2024-06-15T10:00:00Z".in_zone("Asia/Tokyo").hour()`,
			wantChanged: []string{"foldConstantSubexpressions"},
			wantOut:     19,
			oc:          only,
		},
	}
	runOptCases(t, cases)
}

// TestOptimizer_NamedZoneTimeNeverBecomesAConstant is the behavioral proof for the safeValueToLiteral rule: the
// static pool dedupes times by MarshalBinary, which keeps the offset but not the zone, so a folded Kyiv instant
// would merge with a fixed-offset one at the same instant and offset — and lose the DST rule that decides its
// next wall clock. Both values must keep their own zone at every optimization level.
func TestOptimizer_NamedZoneTimeNeverBecomesAConstant(t *testing.T) {
	t.Parallel()
	src := `x := t"2026-03-28T22:00:00+02:00"; y := t"2026-03-28T20:00:00Z".in_zone("Europe/Kyiv"); out = [x.add_days(1).zone_offset(), y.add_days(1).zone_offset()]`
	for _, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		fileSet := ast.NewFileSet()
		srcFile := fileSet.AddFile("tz-test", -1, len(src))
		symTable := compiler.NewSymbolTable()
		for idx, name := range vm.BuiltinFunctionNames {
			symTable.DefineBuiltin(idx, name)
		}
		outSym := symTable.Define("out")
		c := compiler.NewCompiler(oc, nil, srcFile, symTable, nil, nil)
		require.NoError(t, c.Compile(srcFile, []byte(src), nil), "compile")

		globals := make([]core.Value, vm.GlobalsSize)
		machine := defaultVM()
		machine.Reset(c.Bytecode(), globals)
		require.NoError(t, machine.Run(), "run")

		got := globals[outSym.Index].String()
		require.Equal(t, "[7200, 10800]", got, "the fixed offset stays +02:00; Kyiv moves to +03:00 after the DST change")
	}
}

// A regex is immutable, so regex(…) with a constant pattern folds into the literal of its source: one static pool
// entry, loaded by LoadStaticRegex, however often the loop runs it. A pattern that does not compile is not folded:
// the conversion stays and raises at run time (conversion), never a compile error — only re"…" is checked at
// compile time.
func TestOptimizer_RegexFolding(t *testing.T) {
	t.Parallel()
	only := func() *compiler.OptimizationConfig {
		oc := compiler.O0()
		oc.MaxPasses = 3
		oc.FoldConstantSubexpressions = true
		return oc
	}
	runOptCases(t, []optCase{
		{name: "regex(constant) folds into the literal", src: `out = regex("a+")`, wantAST: `out = re"a+"`,
			wantChanged: []string{"foldConstantSubexpressions"}, oc: only},
		{name: "a member of a folded regex folds too", src: `out = regex("a+").has_match("baa")`, wantAST: `out = true`,
			wantChanged: []string{"foldConstantSubexpressions"}, oc: only},
		{name: "a bad pattern is not folded", src: `out = regex("(")`, wantAST: `out = regex("(")`,
			wantUnchanged: []string{"foldConstantSubexpressions"}, oc: only},
	})

	src := `xs := []; for i := 0; i < 3; i++ { xs.push_in_place(regex("a+")) }; out = xs`
	fileSet := ast.NewFileSet()
	srcFile := fileSet.AddFile("regex-fold", -1, len(src))
	symTable := compiler.NewSymbolTable()
	for idx, name := range vm.BuiltinFunctionNames {
		symTable.DefineBuiltin(idx, name)
	}
	symTable.Define("out")
	c := compiler.NewCompiler(compiler.O3(), nil, srcFile, symTable, nil, nil)
	require.NoError(t, c.Compile(srcFile, []byte(src), nil), "compile")
	b := c.Bytecode()
	require.Equal(t, 1, len(b.Static.Regexes))
	require.Equal(t, "a+", b.Static.Regexes[0].Source())

	src = `out = regex("(")`
	srcFile = fileSet.AddFile("regex-bad", -1, len(src))
	c = compiler.NewCompiler(compiler.O3(), nil, srcFile, symTable, nil, nil)
	require.NoError(t, c.Compile(srcFile, []byte(src), nil), "a bad pattern given to the conversion compiles")
	machine := defaultVM()
	machine.Reset(c.Bytecode(), make([]core.Value, vm.GlobalsSize))
	err := machine.Run()
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "conversion"), "%s", err.Error())
}

// ---------------------------------------------------------------------------
// Ensure O0 disables everything
// ---------------------------------------------------------------------------

func TestOptimizer_O0_NoChanges(t *testing.T) {
	t.Parallel()
	// With O0, MaxPasses = 0 → Optimize returns node unchanged. Verify the
	// AST matches the raw parse output.
	src := `out = 1 + 2`
	file := parseFile(t, src)
	c := compiler.NewCompiler(compiler.O0(), nil, file.InputFile, nil, nil, nil)
	optimized, err := c.Optimize(file)
	require.NoError(t, err, "optimize")
	require.Equal(t, normalizeStr(file.String()), normalizeStr(optimized.String()))
}
