package benchmarks

// `_in_place` twins against their non-mutating forms (TODO T202, docs/design_principles.md P-15).
//
// A twin exists for performance only: `r = r.m(args)` does what `r.m_in_place(args)` does, so a twin has to be
// measurably cheaper — time or allocations — to earn its name. This file measures every twin at the script level,
// through the public API, at O0 (the language as written):
//
//	base:  r := T(src)                       (the fresh receiver per operation, nothing else)
//	twin:  r := T(src); r.m_in_place(args)
//	pure:  r := T(src); r = r.m(args)
//
// each repeated K times inside one script run, with the arguments prepared before the loop. The member's own cost
// per call is (case - base) / K, for ns/op, B/op and allocs/op alike. `src` is built by the host and bound once, so
// building it costs nothing per run.
//
// TestTwinBenchCoverage fails when a type has an `_in_place` member without a case here (or a case names a twin that
// no longer exists), and runs every case once to check that the twin and the pure form answer the same value.
//
// Run (the pairs, then the build-up loops; medians are computed by hand — benchstat is not a dependency):
//
//	go test -run '^$' -bench '^BenchmarkTwins$/array/' -benchmem -benchtime=100x -count=7 ./benchmarks   # ~2.5 min; also bytes, runes, dict
//	go test -run '^$' -bench '^BenchmarkTwinBuildUp$' -benchmem -benchtime=50x -count=7 ./benchmarks
//	go test -run '^TestTwinBenchCoverage$' ./benchmarks   # coverage + equivalence only

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/vm"
)

// srcKind is the shape of the receiver a case starts from (all of length n).
type srcKind int

const (
	srcMix    srcKind = iota // (i*7)%10: unsorted, ten distinct values, few runs
	srcHalf                  // the HIT value at every even position, mix values elsewhere (never HIT)
	srcRuns                  // (i/3)%10: runs of three
	srcPadded                // a quarter of PAD at each end, mix values (never PAD) in the middle
)

// twinCase is one twin: the member `name` (the twin is name + "_in_place") on type typ.
type twinCase struct {
	typ  string
	name string
	src  srcKind
	pre  string // statements run once before the loop (may read src and n)
	args string // the argument list, the same for both forms
}

// seqLits spells the per-type literals of the sequence cases.
type seqLits struct {
	typ     string
	hit     string // the value srcHalf holds at every even position
	elem    string // an element to add or replace with
	pad     string // srcPadded's end value
	chunk   string // a fresh 3-element sequence of the type
	pred    string // true for about half of srcMix
	padPred string // true exactly for pad
	fill    string // a pad fill
}

var twinSeqLits = []seqLits{
	{"array", "0", "99", "0", "[1, 2, 3]", "x => x > 4", "x => x == 0", "0"},
	{"bytes", "b'a'", "b'z'", "b' '", `bytes("xyz")`, "x => x > 101", "x => x == 32", "b'.'"},
	{"runes", "'a'", "'z'", "' '", `runes("xyz")`, "x => x > 'e'", "x => x == ' '", "'.'"},
}

func twinCases() []twinCase {
	var cs []twinCase
	for _, l := range twinSeqLits {
		add := func(name string, src srcKind, pre, args string) {
			cs = append(cs, twinCase{l.typ, name, src, pre, args})
		}
		add("push", srcMix, "", l.elem)
		add("push_first", srcMix, "", l.elem)
		add("concat", srcMix, "ch := "+l.chunk, "ch")
		add("concat_first", srcMix, "ch := "+l.chunk, "ch")
		add("insert", srcMix, "", "n / 2, "+l.elem)
		add("splice", srcMix, "", fmt.Sprintf("n / 4, n / 4, %s, %s, %s", l.elem, l.elem, l.elem))
		add("remove", srcHalf, "", l.hit)
		add("keep", srcHalf, "", l.hit)
		add("keep_if", srcMix, "", l.pred)
		add("remove_if", srcMix, "", l.pred)
		add("replace", srcHalf, "", l.hit+", "+l.elem)
		add("replace_if", srcMix, "", l.pred+", "+l.elem)
		add("reverse", srcMix, "", "")
		add("sort", srcMix, "", "")
		add("rsort", srcMix, "", "")
		add("unique", srcMix, "", "")
		add("dedup", srcRuns, "", "")
		add("trim", srcPadded, "", l.pad)
		add("trim_start", srcPadded, "", l.pad)
		add("trim_end", srcPadded, "", l.pad)
		add("trim_if", srcPadded, "", l.padPred)
		add("trim_start_if", srcPadded, "", l.padPred)
		add("trim_end_if", srcPadded, "", l.padPred)
		add("pad_start", srcMix, "", "n + n / 2, "+l.fill)
		add("pad_end", srcMix, "", "n + n / 2, "+l.fill)
		add("remove_prefix", srcMix, "p := src[0:3]", "p")
		add("remove_suffix", srcMix, "p := src[n - 3:]", "p")
		if l.typ == "array" {
			add("dedup_by", srcRuns, "", "x => x / 2")
			add("unique_by", srcMix, "", "x => x % 3")
			add("sort_by", srcMix, "", "x => -x")
			add("rsort_by", srcMix, "", "x => -x")
			add("sort_with", srcMix, "", "(a, b) => a < b")
			add("shuffle", srcMix, `g := import("rand").generator(42)`, "g")
		}
	}
	// dict: src {"k0": 0, …} with mix values; ks = every other key; other = n/2 entries, half of them new keys
	for _, c := range []twinCase{
		{"dict", "keep", srcMix, "", "ks..."},
		{"dict", "remove", srcMix, "", "ks..."},
		{"dict", "keep_if", srcMix, "", "(k, v) => v > 4"},
		{"dict", "remove_if", srcMix, "", "(k, v) => v > 4"},
		{"dict", "merge", srcMix, "", "other"},
	} {
		cs = append(cs, c)
	}
	return cs
}

var twinTypeIDs = map[string]uint8{"array": value.Array, "bytes": value.Bytes, "runes": value.Runes, "dict": value.Dict}

// twinElem answers element i of a receiver of the given kind, as the int the type's element is built from.
func twinElem(typ string, kind srcKind, i, n int) int64 {
	mix := int64((i * 7) % 10)
	base, hit, pad := int64(0), int64(0), int64(0)
	if typ != "array" {
		base, hit, pad = 97, 97, 32
	}
	switch kind {
	case srcHalf:
		if i%2 == 0 {
			return hit
		}
		return base + mix // odd i: mix is odd, never hit
	case srcRuns:
		return base + int64((i/3)%10)
	case srcPadded:
		if i < n/4 || i >= n-n/4 {
			return pad
		}
		return base + 1 + int64((i*7)%9)
	}
	return base + mix
}

// twinBindings answers the host-built src, ks and other of a case at size n.
func twinBindings(c twinCase, n int) (src, ks, other core.Value) {
	switch c.typ {
	case "array":
		xs := make([]core.Value, n)
		for i := range xs {
			xs[i] = core.IntValue(twinElem(c.typ, c.src, i, n))
		}
		return core.NewArrayValue(xs, false), core.Undefined, core.Undefined
	case "bytes":
		bs := make([]byte, n)
		for i := range bs {
			bs[i] = byte(twinElem(c.typ, c.src, i, n))
		}
		return core.NewBytesValue(bs, false), core.Undefined, core.Undefined
	case "runes":
		rs := make([]rune, n)
		for i := range rs {
			rs[i] = rune(twinElem(c.typ, c.src, i, n))
		}
		return core.NewRunesValue(rs, false), core.Undefined, core.Undefined
	}
	m := make(map[string]core.Value, n)
	var keys []core.Value
	for i := range n {
		k := fmt.Sprintf("k%d", i)
		m[k] = core.IntValue(int64((i * 7) % 10))
		if i%2 == 0 {
			keys = append(keys, core.NewStringValue(k))
		}
	}
	o := make(map[string]core.Value, n/2)
	for i := n / 2; i < n; i++ {
		o[fmt.Sprintf("k%d", i+n/4)] = core.IntValue(1)
	}
	return core.NewDictValue(m, false), core.NewArrayValue(keys, false), core.NewDictValue(o, false)
}

// twinOp spells the operation of a variant: "base", "twin" or "pure".
func twinOp(c twinCase, variant string) string {
	switch variant {
	case "twin":
		return fmt.Sprintf("r.%s_in_place(%s)", c.name, c.args)
	case "pure":
		return fmt.Sprintf("r = r.%s(%s)", c.name, c.args)
	}
	return ""
}

// twinScript is the benchmark script of a case: K operations on a fresh receiver each.
func twinScript(c twinCase, variant string, k int) string {
	return fmt.Sprintf(`run := func() {
	n := src.len()
	%s
	for i := 0; i < %d; i++ {
		r := %s(src)
		%s
	}
}
run()
`, c.pre, k, c.typ, twinOp(c, variant))
}

// twinCheckScript answers whether the twin and the pure form leave the same value.
func twinCheckScript(c twinCase) string {
	side := func(variant string) string {
		return fmt.Sprintf("func() {\n\tn := src.len()\n\t%s\n\tr := %s(src)\n\t%s\n\treturn r\n}()", c.pre, c.typ, twinOp(c, variant))
	}
	return fmt.Sprintf("a = %s\nb = %s\nsame = a == b\n", side("twin"), side("pure"))
}

func twinCompile(tb testing.TB, code string, c twinCase, n int, outs ...string) *kavun.Compiled {
	tb.Helper()
	s := kavun.NewScript([]byte(code), append([]string{"src", "ks", "other"}, outs...)...)
	s.SetOptimizationConfig(compiler.O0())
	compiled, err := s.Compile()
	if err != nil {
		tb.Fatalf("%s.%s: %v\n%s", c.typ, c.name, err, code)
	}
	src, ks, other := twinBindings(c, n)
	compiled.MustSet("src", src)
	compiled.MustSet("ks", ks)
	compiled.MustSet("other", other)
	return compiled
}

// twinRuntimeNames answers "type.member" for every `_in_place` member of every registered type.
func twinRuntimeNames() []string {
	names := map[uint8]string{}
	for n, id := range twinTypeIDs {
		names[id] = n
	}
	var out []string
	for t := range core.ValueTypes {
		for id, m := range core.ValueTypes[t].Methods {
			name := member.ID(id).String()
			if m.Fn == nil || !strings.HasSuffix(name, "_in_place") {
				continue
			}
			tn, ok := names[uint8(t)]
			if !ok {
				tn = fmt.Sprintf("type%d", t)
			}
			out = append(out, tn+"."+name)
		}
	}
	slices.Sort(out)
	return out
}

func twinCoverage(tb testing.TB) {
	tb.Helper()
	have := map[string]bool{}
	for _, c := range twinCases() {
		have[c.typ+"."+c.name+"_in_place"] = true
	}
	runtime := twinRuntimeNames()
	for _, name := range runtime {
		if !have[name] {
			tb.Errorf("twin %s has no benchmark case in twins_benchmark_test.go", name)
		}
		delete(have, name)
	}
	for name := range have {
		tb.Errorf("benchmark case %s names no runtime twin", name)
	}
	if tb.Failed() {
		tb.FailNow()
	}
}

func TestTwinBenchCoverage(t *testing.T) {
	twinCoverage(t)
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	for _, c := range twinCases() {
		for _, n := range []int{10, 1000} {
			compiled := twinCompile(t, twinCheckScript(c), c, n, "a", "b", "same")
			if err := compiled.Run(machine); err != nil {
				t.Fatalf("%s.%s n=%d: %v", c.typ, c.name, n, err)
			}
			if same, err := compiled.MustGet("same").IsTrue(); err != nil || !same {
				t.Errorf("%s.%s n=%d: twin %s != pure %s", c.typ, c.name, n,
					compiled.MustGet("a").String(), compiled.MustGet("b").String())
			}
		}
	}
}

// twinK is the number of operations per script run at size n.
func twinK(n int) int {
	switch {
	case n <= 10:
		return 1000
	case n <= 1000:
		return 100
	}
	return 10
}

func BenchmarkTwins(b *testing.B) {
	twinCoverage(b)
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	for _, c := range twinCases() {
		sizes := []int{10, 1000}
		if c.typ == "bytes" || c.typ == "runes" {
			sizes = append(sizes, 10000)
		}
		for _, n := range sizes {
			k := twinK(n)
			for _, variant := range []string{"base", "twin", "pure"} {
				compiled := twinCompile(b, twinScript(c, variant, k), c, n)
				b.Run(fmt.Sprintf("%s/%s/n=%d/k=%d/%s", c.typ, c.name, n, k, variant), func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						if err := compiled.Run(machine); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}

// BenchmarkTwinBuildUp builds a sequence of 1000 elements from empty, 10 times per run: one element at a time
// (push) or ten at a time (concat), with the twin and with the pure form; base runs the loops without the call.
func BenchmarkTwinBuildUp(b *testing.B) {
	type seq struct{ typ, empty, elem, chunk string }
	seqs := []seq{
		{"array", "[]", "99", "[0, 1, 2, 3, 4, 5, 6, 7, 8, 9]"},
		{"bytes", `bytes("")`, "b'z'", `bytes("abcdefghij")`},
		{"runes", `runes("")`, "'z'", `runes("abcdefghij")`},
	}
	const n, reps = 1000, 10
	machine := vm.NewVM(vm.DefaultMaxFrames, vm.DefaultStackSize)
	for _, s := range seqs {
		type buildOp struct {
			name, arg string
			steps     int
		}
		for _, op := range []buildOp{{"push", "x", n}, {"concat", "ch", n / 10}} {
			for _, variant := range []string{"base", "twin", "pure"} {
				call, check := "", ""
				switch variant {
				case "twin":
					call = fmt.Sprintf("xs.%s_in_place(%s)", op.name, op.arg)
				case "pure":
					call = fmt.Sprintf("xs = xs.%s(%s)", op.name, op.arg)
				}
				if call != "" {
					check = fmt.Sprintf("require(xs.len() == %d, \"wrong length\")", n)
				}
				code := fmt.Sprintf(`run := func() {
	x := %s
	ch := %s
	for rep := 0; rep < %d; rep++ {
		xs := %s
		for i := 0; i < %d; i++ {
			%s
		}
		%s
	}
}
run()
`, s.elem, s.chunk, reps, s.empty, op.steps, call, check)
				sc := kavun.NewScript([]byte(code))
				sc.SetOptimizationConfig(compiler.O0())
				compiled, err := sc.Compile()
				if err != nil {
					b.Fatalf("%v\n%s", err, code)
				}
				b.Run(fmt.Sprintf("%s/%s/n=%d/reps=%d/%s", s.typ, op.name, n, reps, variant), func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						if err := compiled.Run(machine); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}
