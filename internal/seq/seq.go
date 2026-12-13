package seq

import (
	"fmt"
	"slices"
	"unsafe"

	"github.com/jokruger/kavun/errs"
)

// NormalizeIndex normalizes index (-1 = last element, -2 = second to last, etc.) and checks if it's within bounds.
func NormalizeIndex(index int64, length int64) (int64, bool) {
	if index < 0 {
		index += length
	}
	if index < 0 || index >= length {
		return index, false
	}
	return index, true
}

// ResolveSlice resolves the bounds of a slice x[start:end:step] against the length: the one place the slice rule
// lives. step 0 stands for x[start:end], no step written (read as step 1). It answers the first position and the
// exclusive stop — for a negative step the stop may be -1, past position 0. name is the operation, for the error.
//
// A given bound counts from the end when negative. A STRICT bound must be a position of the sequence, -length …
// length; outside that it raises. A SOFT bound (x[?lo:?hi]) is clamped to the nearest valid position instead. An
// omitted bound is the natural edge for the step's direction and never conflicts with the other one. Two written
// bounds against the step's direction (start after end for a positive step, before it for a negative one, compared
// as written positions before any clamping) raise when both are strict; when either is soft the slice is empty.
// Equal bounds are the empty slice. Every error is built by NewSliceBoundError.
func ResolveSlice(name string, start int64, hasStart, softStart bool, end int64, hasEnd, softEnd bool, step, length int64) (int64, int64, error) {
	if hasStart && !softStart && !isSlicePosition(start, length) {
		return 0, 0, boundOutOfRange(name, "start", start, length)
	}
	if hasEnd && !softEnd && !isSlicePosition(end, length) {
		return 0, 0, boundOutOfRange(name, "end", end, length)
	}
	stepWritten := step != 0
	if !stepWritten {
		step = 1
	}
	if hasStart && hasEnd {
		ns, ne := writtenPosition(start, length), writtenPosition(end, length)
		if (step > 0 && ns > ne) || (step < 0 && ns < ne) {
			if softStart || softEnd {
				lo, _ := normalizeSliceBounds(start, true, end, true, step, length)
				return lo, lo, nil
			}
			order := "after"
			if step < 0 {
				order = "before"
			}
			detail := fmt.Sprintf("start %d is %s end %d", start, order, end)
			if stepWritten {
				detail += fmt.Sprintf(" for step %d", step)
			}
			return 0, 0, errs.NewSliceBoundError(name, detail)
		}
	}
	lo, hi := normalizeSliceBounds(start, hasStart, end, hasEnd, step, length)
	if (step > 0 && lo > hi) || (step < 0 && lo < hi) {
		return hi, hi, nil // clamping is monotone, so this never happens; kept so a stop never passes the start
	}
	return lo, hi, nil
}

// SliceBoundHint is the hint of a strict slice bound out of range: the soft bounds of the slice syntax. A caller
// whose spelling is not the slice syntax (a view, a range's slice member) removes it.
const SliceBoundHint = "mark a bound that may be out of range: a[?lo:?hi]"

// boundOutOfRange is the error of a strict bound outside -length … length, with SliceBoundHint.
func boundOutOfRange(name, which string, bound, length int64) error {
	e := errs.NewSliceBoundError(name, fmt.Sprintf("%s %d out of range [%d, %d] for length %d", which, bound, -length, length, length))
	e.Hint = sliceBoundHint
	return e
}

func sliceBoundHint() string { return SliceBoundHint }

// writtenPosition answers a written slice bound as a position: a negative bound counts from the end. It does not
// clamp, so bounds keep their written order (the direction check compares them before any clamping).
func writtenPosition(b, length int64) int64 {
	if b < 0 {
		return b + length
	}
	return b
}

// isSlicePosition reports whether a written slice bound is a position of a sequence of the given length: 0 … length,
// or -length … -1 counting from the end.
func isSlicePosition(bound, length int64) bool {
	return bound >= -length && bound <= length
}

// normalizeSliceBounds answers the effective start and exclusive stop of a slice, every bound clamped. Negative
// bounds count from the end. For step > 0 a missing start is 0 and a missing end the length, both clamped into
// [0, length]; for step < 0 a missing start is the last position and a missing end -1 (past position 0), both
// clamped into [-1, length-1].
func normalizeSliceBounds(si int64, hasStart bool, ei int64, hasEnd bool, step int64, length int64) (int64, int64) {
	lowest, highest := int64(0), length
	start, end := int64(0), length
	if step < 0 {
		lowest, highest = -1, length-1
		start, end = length-1, -1
	}
	if hasStart {
		start = clampSliceBound(si, length, lowest, highest)
	}
	if hasEnd {
		end = clampSliceBound(ei, length, lowest, highest)
	}
	return start, end
}

// clampSliceBound counts a negative bound from the end and clamps it into [lowest, highest].
func clampSliceBound(b, length, lowest, highest int64) int64 {
	if b < 0 {
		b += length
	}
	return min(max(b, lowest), highest)
}

// ArgName names the argument at zero-based position i by the declared parameter it binds: names are the
// parameters in order, the last one the rest, which every argument past them binds (ArgName(3, "x", "more") is
// "more"). A refusal names the parameter, never a position.
// PURE by contract.
func ArgName(i int, names ...string) string {
	switch {
	case len(names) == 0:
		return "argument"
	case i < len(names):
		return names[i]
	}
	return names[len(names)-1]
}

// RunLengthAt reports the length of the longest non-empty run in runs that matches elems at position i (0 when
// none does). Longest wins so that a set of runs is a true SET: the answer never depends on argument order.
func RunLengthAt[T comparable](elems []T, i int, runs [][]T) int {
	best := 0
	for _, r := range runs {
		if len(r) <= best || i+len(r) > len(elems) {
			continue
		}
		if slices.Equal(elems[i:i+len(r)], r) {
			best = len(r)
		}
	}
	return best
}

// IndexRun answers the position of the first (or, with last, the final) occurrence of run in elems, or -1. The
// empty run is never found: a locator needs a position, and "everywhere" is not one.
func IndexRun[T comparable](elems []T, run []T, last bool) int {
	n, m := len(elems), len(run)
	if m == 0 || m > n {
		return -1
	}
	idx := -1
	for i := 0; i+m <= n; i++ {
		if slices.Equal(elems[i:i+m], run) {
			idx = i
			if !last {
				break
			}
		}
	}
	return idx
}

// ErrArrayArgument: an array argument where the member's argument is one thing an array is not (a symbol or a
// piece of text, an int, a key). A member never unpacks a collection — the caller spreads it — so the hint shows
// the spread call: spread is the member's spelling on a receiver ("s.contains"), or "" for a slot that takes
// exactly one value (index's x, replace's old), where there is no set to spread into.
func ErrArrayArgument(name, expected, spread string) error {
	e := errs.NewInvalidArgumentTypeError(name, "argument", expected, "array")
	if spread != "" {
		e.Hint = func() string { return "to pass several, spread it: " + spread + "(xs...)" }
	} else {
		e.Hint = func() string { return "a member never unpacks an array: pass one value" }
	}
	return e
}

// ErrArrayArgumentCall is ErrArrayArgument for a member whose items follow other parameters (insert, splice): the
// hint spells the whole call, the receiver recv, the member name and params, the parameter list with its spread
// ("s", "insert", "(i, xs...)" → s.insert(i, xs...)).
func ErrArrayArgumentCall(name, expected, recv, params string) error {
	e := errs.NewInvalidArgumentTypeError(name, "argument", expected, "array")
	e.Hint = func() string { return "to pass several, spread it: " + recv + "." + name + params }
	return e
}

// ErrConcatInt: concat / concat_first on text was given an int — a number to +, never text. The hint spells a
// symbol as a rune ('b'), or one symbol by its code point with the element verb push, named by push.
func ErrConcatInt(name, expected, push string) error {
	e := errs.NewInvalidArgumentTypeError(name, "argument", expected, "int")
	e.Hint = func() string {
		return "an int is a number, not text: write a symbol as a rune ('b'), or use " + push + "(98)"
	}
	return e
}

// ErrNotOneElement: a value that had to be exactly one element of the receiver encodes to more (or fewer).
func ErrNotOneElement(name string) error {
	return errs.NewInvalidValueError("(" + name + ") the value does not fit a single element of the receiver")
}

// MaxSequenceLen bounds every count-driven sequence allocation (`repeat`, the `*` operator, `pad_start` and
// `pad_end`). Go's makeslice PANICS — not raises — for a length it cannot represent, and a Go panic escaping
// into the host is exactly what the error model forbids, so the count is checked against this ceiling first
// and answers a catchable error instead. The value is far past any real script and below makeslice's own
// limit for every element type Kavun has (byte, rune, Value), which makes that panic unreachable through
// these paths.
const MaxSequenceLen = 1 << 32

// RepeatTotal computes len(receiver) * count for a repeat, raising rather than overflowing or panicking.
// PURE by contract.
func RepeatTotal(name string, n, elems int) (int, error) {
	if n != 0 && elems > MaxSequenceLen/n {
		// argument validation must be catchable by recover()
		return 0, errs.NewInvalidValueError(fmt.Sprintf(
			"(%s) result would be %d × %d elements, past the %d limit", name, elems, n, MaxSequenceLen))
	}
	return n * elems, nil
}

// StableOrder answers the positions 0…n-1 in a stable order: a position goes ahead of an earlier one only when
// before(later, earlier) answers true, so two positions neither of which goes before the other keep their order.
// A bottom-up merge sort: O(n log n) calls of before, each made once per merge step, so an inconsistent before
// (one that is not a strict weak order) still terminates — the order is then unspecified, never a panic or a
// loop. The first error before answers stops the sort and is answered as-is. n is the length of a sequence that
// already exists, so the two position buffers — the halves of one allocation — need no ceiling check.
func StableOrder(n int, before func(a, b int) (bool, error)) ([]int, error) {
	if n < 2 {
		return make([]int, n), nil // the order of zero or one position: [] or [0]
	}
	buf := make([]int, 2*n)
	idx, tmp := buf[:n:n], buf[n:]
	for i := range idx {
		idx[i] = i
	}
	for width := 1; width < n; width *= 2 {
		for lo := 0; lo < n; lo += 2 * width {
			mid, hi := min(lo+width, n), min(lo+2*width, n)
			i, j, k := lo, mid, lo
			for i < mid && j < hi {
				later, err := before(idx[j], idx[i])
				if err != nil {
					return nil, err
				}
				if later {
					tmp[k] = idx[j]
					j++
				} else {
					tmp[k] = idx[i]
					i++
				}
				k++
			}
			k += copy(tmp[k:], idx[i:mid])
			copy(tmp[k:], idx[j:hi])
		}
		idx, tmp = tmp, idx
	}
	return idx, nil
}

// ReplaceTotal computes the length of a replace's result — keep elements kept as they are, hits occurrences each
// replaced by repl elements — raising rather than overflowing or panicking when it is past MaxSequenceLen. A
// replace checks it before building, once it knows its hits. PURE by contract.
func ReplaceTotal(name string, keep, hits, repl int) (int, error) {
	added, err := RepeatTotal(name, hits, repl)
	if err != nil {
		return 0, err
	}
	return AllocLen(name, int64(keep)+int64(added))
}

// PadWidth reads a pad's target WIDTH as an allocation size, raising rather than panicking. It is the same
// ceiling as `repeat`'s, checked directly instead of as a product: a pad's width IS the resulting element
// count. The caller must have handled the no-op case (a width at or below the length) first, so what reaches
// here is always a real allocation. PURE by contract.
func PadWidth(name string, n int64) (int, error) {
	return AllocLen(name, n)
}

// AllocLen reads an element count as an allocation size, raising rather than panicking in makeslice when it
// is past MaxSequenceLen. It is the guard for every path that materialises a lazily-described sequence (a range's
// elements) as well as for the pad width above. PURE by contract.
func AllocLen(name string, n int64) (int, error) {
	if n > MaxSequenceLen {
		// argument validation must be catchable by recover()
		return 0, errs.NewInvalidValueError(fmt.Sprintf(
			"(%s) result would be %d elements, past the %d limit", name, n, MaxSequenceLen))
	}
	return int(n), nil
}

// Bits is a set of positions 0 … n-1, one bit each: the verdicts a compaction twin (keep_in_place,
// unique_by_in_place, …) records for every element BEFORE it writes, so that a raise anywhere in the decision
// leaves the receiver untouched.
type Bits []uint64

// BitsBuf is the stack buffer a caller declares for MakeBits: room for 1024 positions without a heap allocation.
type BitsBuf [16]uint64

// MakeBits answers an empty set for n positions, held in buf when it has room (a caller's stack array) and
// allocated otherwise.
func MakeBits(n int, buf *BitsBuf) Bits {
	w := (n + 63) >> 6
	if w <= len(buf) {
		b := buf[:w]
		clear(b)
		return b
	}
	return make(Bits, w)
}

// Set adds position i.
func (b Bits) Set(i int) { b[i>>6] |= 1 << (uint(i) & 63) }

// Has reports whether position i is in the set.
func (b Bits) Has(i int) bool { return b[i>>6]&(1<<(uint(i)&63)) != 0 }

// Overlaps reports whether a and b share storage: whether their backing arrays, up to their capacities, have an
// element in common. A compaction that matches the receiver against an argument in the same pass checks it first
// (a view of the receiver, or the receiver itself, as the argument).
func Overlaps[T any](a, b []T) bool {
	var z T
	size := unsafe.Sizeof(z)
	if cap(a) == 0 || cap(b) == 0 || size == 0 {
		return false
	}
	a0 := uintptr(unsafe.Pointer(unsafe.SliceData(a)))
	b0 := uintptr(unsafe.Pointer(unsafe.SliceData(b)))
	return a0 < b0+uintptr(cap(b))*size && b0 < a0+uintptr(cap(a))*size
}

// Compact moves the elements whose position is in keep to the front of elems, in order, and answers their count:
// the compaction step of an _in_place twin, after its decision. keep must have room for len(elems) positions.
func Compact[T any](elems []T, keep Bits) int {
	w := 0
	for i := range elems {
		if keep.Has(i) {
			elems[w] = elems[i]
			w++
		}
	}
	return w
}

// Permute rearranges elems in place so that position k holds the element that was at order[k]: a gather (out[k] =
// elems[order[k]]) without the new slice — the write step of a sort's _in_place twin, after StableOrder decided.
// order must be a permutation of 0 … len(elems)-1; it is consumed (each entry is marked done by complementing it).
// Every cycle of the permutation is followed once, one element held aside per cycle.
func Permute[T any](elems []T, order []int) {
	for k := range order {
		if order[k] < 0 {
			continue
		}
		held := elems[k]
		j := k
		for {
			next := order[j]
			order[j] = ^next
			if next == k {
				elems[j] = held
				break
			}
			elems[j] = elems[next]
			j = next
		}
	}
}
