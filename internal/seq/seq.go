package seq

import (
	"fmt"
	"slices"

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
		return 0, 0, errs.NewSliceBoundError(name, fmt.Sprintf("start %d out of range [%d, %d] for length %d", start, -length, length, length))
	}
	if hasEnd && !softEnd && !isSlicePosition(end, length) {
		return 0, 0, errs.NewSliceBoundError(name, fmt.Sprintf("end %d out of range [%d, %d] for length %d", end, -length, length, length))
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

// ArgOrdinal names the argument at zero-based position i the way every argument error does ("first",
// "second", …); past the tenth, where a variadic member can still be, it falls back to "11th", "22nd", ….
// PURE by contract.
func ArgOrdinal(i int) string {
	words := [...]string{"first", "second", "third", "fourth", "fifth", "sixth", "seventh", "eighth", "ninth", "tenth"}
	if i >= 0 && i < len(words) {
		return words[i]
	}
	n := i + 1
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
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

// RemoveRun answers a new slice holding elems with every occurrence of run removed, leftmost and non-overlapping.
// The empty run removes nothing. elems is never modified.
func RemoveRun[T comparable](elems []T, run []T) []T {
	out := make([]T, 0, len(elems))
	m := len(run)
	for i := 0; i < len(elems); {
		if m > 0 && i+m <= len(elems) && slices.Equal(elems[i:i+m], run) {
			i += m
			continue
		}
		out = append(out, elems[i])
		i++
	}
	return out
}

// ErrPredicateAmongMany: a function was passed together with other arguments to a member that reads a single
// function as a predicate.
func ErrPredicateAmongMany(name string) error {
	return errs.NewInvalidArgumentTypeError(name, "arguments", "a single predicate (a function among several arguments has no reading)", "mixed")
}

// ErrFunctionInSet: a function appeared later in a variadic set of values.
func ErrFunctionInSet(name string) error {
	return errs.NewInvalidArgumentTypeError(name, "arguments", "one reading per call (a function among several arguments always raises)", "mixed")
}

// ErrMixedSet: a variadic set mixed elements and runs.
func ErrMixedSet(name string) error {
	return errs.NewInvalidArgumentTypeError(name, "arguments", "a HOMOGENEOUS set — every argument in one call must have the same reading (all elements, or all runs)", "mixed")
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
