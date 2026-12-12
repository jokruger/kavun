package seq

import (
	"slices"
	"strings"
	"testing"
)

// TestReplaceTotal pins the replace guard at the exact boundary: a result of MaxSequenceLen elements builds, one
// more raises — whether the excess comes from the kept elements or from hits × replacement length — and a
// product that would overflow int raises instead of wrapping.
func TestReplaceTotal(t *testing.T) {
	const max = MaxSequenceLen
	for _, c := range []struct {
		keep, hits, repl int
		want             int
	}{
		{0, 1 << 16, 1<<16 - 1, max - 1<<16}, // just under
		{max - 1, 1, 0, max - 1},             // just under, all kept
		{0, 1 << 16, 1 << 16, max},           // exactly at, all replaced
		{max, 0, 1 << 20, max},               // exactly at, all kept: zero hits ignore the replacement length
		{1, 1, max - 1, max},                 // exactly at, kept + replaced
		{max, 1 << 20, 0, max},               // a zero-length replacement adds nothing, however many hits
		{0, 0, 0, 0},
		{7, 0, 0, 7},
		{3, 2, 5, 13},
	} {
		got, err := ReplaceTotal("replace", c.keep, c.hits, c.repl)
		if err != nil || got != c.want {
			t.Errorf("ReplaceTotal(%d, %d, %d) = %d, %v; want %d", c.keep, c.hits, c.repl, got, err, c.want)
		}
	}
	for _, c := range []struct {
		keep, hits, repl int
		msg              string
	}{
		{1, 1 << 16, 1 << 16, "result would be 4294967297 elements, past the 4294967296 limit"}, // just over: kept
		{max + 1, 0, 0, "result would be 4294967297 elements, past the 4294967296 limit"},       // just over: all kept
		{0, 1<<16 + 1, 1 << 16, "result would be 65536 × 65537 elements"},                       // just over: product
		{0, 1, max + 1, "result would be 4294967297 × 1 elements"},                              // just over: one hit
		{0, 1 << 40, 1 << 40, "result would be 1099511627776 × 1099511627776 elements"},         // hits × len overflows int64
		{0, 1 << 62, 4, "result would be 4 × 4611686018427387904 elements"},                     // wraps to 0 if multiplied
	} {
		got, err := ReplaceTotal("replace", c.keep, c.hits, c.repl)
		if err == nil {
			t.Errorf("ReplaceTotal(%d, %d, %d) = %d; want an error", c.keep, c.hits, c.repl, got)
			continue
		}
		if !strings.HasPrefix(err.Error(), "invalid_value: (replace) ") || !strings.Contains(err.Error(), c.msg) {
			t.Errorf("ReplaceTotal(%d, %d, %d): error %q; want invalid_value containing %q", c.keep, c.hits, c.repl, err, c.msg)
		}
	}
}

// TestArgName pins how a refusal names an argument: by the declared parameter it binds — the parameters in order,
// every argument past them the last one, the rest — and "argument" when the caller names none.
func TestArgName(t *testing.T) {
	for _, c := range []struct {
		i     int
		names []string
		want  string
	}{
		{0, []string{"x", "more"}, "x"},
		{1, []string{"x", "more"}, "more"},
		{7, []string{"x", "more"}, "more"},
		{0, []string{"set"}, "set"},
		{3, []string{"set"}, "set"},
		{0, nil, "argument"},
	} {
		if got := ArgName(c.i, c.names...); got != c.want {
			t.Errorf("ArgName(%d, %v) = %q; want %q", c.i, c.names, got, c.want)
		}
	}
}

// TestBitsCompact pins the compaction step of the _in_place twins: the positions in the set move to the front in
// order, on either side of the stack buffer's capacity.
func TestBitsCompact(t *testing.T) {
	for _, n := range []int{0, 1, 63, 64, 65, 1023, 1024, 1025, 3000} {
		var buf BitsBuf
		keep := MakeBits(n, &buf)
		elems := make([]int, n)
		want := []int{}
		for i := range elems {
			elems[i] = i
			if i%3 != 1 {
				keep.Set(i)
				want = append(want, i)
			}
		}
		for i := range elems {
			if keep.Has(i) != (i%3 != 1) {
				t.Fatalf("n=%d: Has(%d) = %v", n, i, keep.Has(i))
			}
		}
		w := Compact(elems, keep)
		if w != len(want) || !slices.Equal(elems[:w], want) {
			t.Errorf("n=%d: Compact = %v; want %v", n, elems[:w], want)
		}
	}
	// a reused buffer starts empty
	var buf BitsBuf
	MakeBits(64, &buf).Set(5)
	if MakeBits(64, &buf).Has(5) {
		t.Error("MakeBits: a reused buffer keeps an earlier bit")
	}
}

// TestOverlaps pins the storage-sharing check of the compaction twins: views of one backing array overlap exactly
// when their capacities reach each other; separate arrays and empty ones never do.
func TestOverlaps(t *testing.T) {
	a := make([]byte, 10)
	for _, c := range []struct {
		x, y []byte
		want bool
	}{
		{a, a, true},
		{a[2:4], a, true},
		{a[2:4:4], a[4:], false},
		{a[2:5:5], a[4:6], true},
		{a[:0:0], a, false},
		{a, make([]byte, 10), false},
		{nil, a, false},
	} {
		if got := Overlaps(c.x, c.y); got != c.want || Overlaps(c.y, c.x) != c.want {
			t.Errorf("Overlaps(%p/%d, %p/%d) = %v; want %v", c.x, cap(c.x), c.y, cap(c.y), got, c.want)
		}
	}
}

// TestPermute pins the in-place gather of the sort twins against the gather it replaces, on identity, reversed,
// rotated and scattered orders, including fixed points among longer cycles.
func TestPermute(t *testing.T) {
	for _, n := range []int{0, 1, 2, 3, 7, 64, 1025} {
		orders := map[string][]int{"identity": {}, "reversed": {}, "rotated": {}, "scattered": {}}
		for i := range n {
			orders["identity"] = append(orders["identity"], i)
			orders["reversed"] = append(orders["reversed"], n-1-i)
			orders["rotated"] = append(orders["rotated"], (i+1)%n)
			orders["scattered"] = append(orders["scattered"], (i*7+3)%n)
		}
		if n%7 == 0 {
			delete(orders, "scattered") // (i*7+3) % n is no permutation then
		}
		for kind, order := range orders {
			elems := make([]string, n)
			for i := range elems {
				elems[i] = strings.Repeat("x", i)
			}
			want := make([]string, n)
			for k, i := range order {
				want[k] = elems[i]
			}
			Permute(elems, slices.Clone(order))
			if !slices.Equal(elems, want) {
				t.Errorf("n=%d %s: Permute = %v; want %v", n, kind, elems, want)
			}
		}
	}
}
