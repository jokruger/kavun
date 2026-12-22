package benchmarks

import (
	"fmt"
	"strings"
	"testing"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/vm"
)

func BenchmarkVM(b *testing.B) {
	src := []byte(`
out = 0
for i := 0; i < 1000; i++ {
    func(x) {
        out += x
    }(i)
}
`)

	machine := defaultVM()
	script := kavun.NewScript(src, "out")
	compiled, err := script.Compile()
	if err != nil {
		b.Fatal(err)
	}

	b.Run("vmRun", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			compiled.Reset()
			if err := compiled.Run(machine); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkSubstring measures the pieces of a string (core.Substring: a piece that is not the whole string is a
// copy) of a host-bound 1 KB and 1 MB ASCII receiver, 100 pieces per run: a slice of all but the ends, a trim of a
// padded string, and a short slice (8 symbols).
func BenchmarkSubstring(b *testing.B) {
	machine := defaultVM()
	for _, size := range []int{1 << 10, 1 << 20} {
		text := strings.Repeat("x", size)
		for _, sc := range []struct{ name, body string }{
			{"slice_most", `x = s[1:n - 1]`},
			{"trim", `x = p.trim()`},
			{"slice_short", `x = s[8:16]`},
		} {
			src := "x := \"\"\nfor i := 0; i < 100; i++ { " + sc.body + " }\nout = x.len()\n"
			compiled, err := kavun.NewScript([]byte(src), "out", "s", "p", "n").Compile()
			if err != nil {
				b.Fatalf("%s: %v", sc.name, err)
			}
			b.Run(fmt.Sprintf("%s/%dKB", sc.name, size>>10), func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					compiled.Reset()
					compiled.Set("s", core.NewStringValue(text))
					compiled.Set("p", core.NewStringValue(" "+text+" "))
					compiled.Set("n", core.IntValue(int64(size)))
					if err := compiled.Run(machine); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkAlloc measures what the memory budget costs a run that allocates: build+drop makes and discards arrays,
// strings and records (far past any limit in total), build+hold builds a structure of a few MB and keeps it,
// hold+churn builds it and then makes and discards as much again while holding it (the pacing's worst case). Each
// runs without a limit (off), with one it never reaches (on: measured at its first charge and at its end), and with
// one close enough that the run is measured as it goes (tight: 16 MB, paced checks).
func BenchmarkAlloc(b *testing.B) {
	scripts := []struct{ name, src string }{
		{"build+drop", `
out = 0
for i := 0; i < 2000; i++ {
    xs := [i, i, i, i, i, i, i, i]
    s := "item-" + string(i)
    r := {a: i, b: s, c: xs}
    out += xs.len() + s.len() + r.a
}
`},
		{"build+hold", `
rows := []
for i := 0; i < 20000; i++ {
    rows.push_in_place([i, i, i, i, i, i, i, i, i, i])
}
out = rows.len()
`},
		{"hold+churn", `
rows := []
for i := 0; i < 20000; i++ {
    rows.push_in_place([i, i, i, i, i, i, i, i, i, i])
}
out = 0
for i := 0; i < 20000; i++ {
    xs := [i, i, i, i, i, i, i, i, i, i]
    out += xs.len()
}
`},
	}
	limits := []struct {
		name string
		l    vm.Limits
	}{
		{"off", vm.Limits{}},
		{"on", vm.Limits{MaxMemory: 1 << 30}},
		{"tight", vm.Limits{MaxMemory: 16 << 20}},
	}
	for _, sc := range scripts {
		compiled, err := kavun.NewScript([]byte(sc.src), "out").Compile()
		if err != nil {
			b.Fatal(err)
		}
		for _, lim := range limits {
			machine, err := vm.NewVM(lim.l)
			if err != nil {
				b.Fatal(err)
			}
			b.Run(sc.name+"/"+lim.name, func(b *testing.B) {
				for i := 0; i < b.N; i++ {
					compiled.Reset()
					if err := compiled.Run(machine); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

// BenchmarkMemoryWalk measures the pause of one measurement of what a run holds (core.HeldWalker, the walk a run with
// a memory limit makes at a check) over a structure of about 1, 16 and 64 MB held: rows of records holding a string,
// an int, an array of three short strings and an array of ten ints. The pause is proportional to what is held.
func BenchmarkMemoryWalk(b *testing.B) {
	for _, rows := range []int{1_250, 20_000, 80_000} {
		c, err := kavun.NewScript([]byte(`
out = []
for i := 0; i < n; i++ {
    out.push_in_place({name: "row-" + string(i) + "-" + "x" * 40, n: i, tags: ["a" + string(i), "b", "c"], vals: [i] * 10})
}`), "out", "n").Compile()
		if err != nil {
			b.Fatal(err)
		}
		if err := c.Set("n", core.IntValue(int64(rows))); err != nil {
			b.Fatal(err)
		}
		if err := c.Run(defaultVM()); err != nil {
			b.Fatal(err)
		}
		v := c.MustGet("out")
		var w core.HeldWalker
		w.Begin(nil)
		w.Add(v)
		held := w.Held()
		b.Run(fmt.Sprintf("%dMB", (held+1<<19)>>20), func(b *testing.B) {
			b.ReportMetric(float64(held)/(1<<20), "MB-held")
			for i := 0; i < b.N; i++ {
				w.Begin(nil)
				w.Add(v)
				w.Held()
			}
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
