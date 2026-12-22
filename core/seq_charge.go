package core

import (
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/seq"
)

// The charges of the sequence types (array, string, bytes, runes) whose size is a SUM over elements rather than a
// product of held lengths: the memory walk counts a shared body once, so `[big] * n` holds little while flatten,
// join or concat(xs...) build n × len(big). Each computes the total first, holds it to seq.MaxSequenceLen (the
// recoverable invalid_value every count path raises), then charges it — all before the make.

// chargeSum guards a result of total elements against seq.MaxSequenceLen, then charges footprint(total) to the
// run, for the operation name; it answers the total as an int, ready for the make.
func chargeSum(vm VM, name string, total int64, footprint func(int) int64) (int, error) {
	n, err := seq.AllocLen(name, total)
	if err != nil {
		return 0, err
	}
	if err := Charge(vm, name, footprint(n)); err != nil {
		return 0, err
	}
	return n, nil
}

// chargeGrowth charges the growth of a receiver's body elems by k elements of per bytes each, before an in-place
// twin writes it (push_in_place, concat_in_place, insert_in_place, …): the k elements while they fit the body's
// capacity, and when they do not — append will reallocate — the whole new storage append makes (growCap), which the
// run holds from then on while the old storage is still alive until the GC takes it. Charging only the k elements
// there would let a body grow past the limit between two checks by its whole spare capacity (up to 2×).
func chargeGrowth[T any](vm VM, name string, elems []T, k int, per int64) error {
	if k <= 0 {
		return nil
	}
	if n := len(elems) + k; n > cap(elems) {
		return Charge(vm, name, allocSize(int64(growCap(cap(elems), n))*per))
	}
	return Charge(vm, name, int64(k)*per)
}

// growCap is the capacity append gives a slice of capacity oldCap grown to newLen elements: Go's growth rule
// (runtime.nextslicecap — double below 256 elements, then 1.25× plus 192, never less than newLen), before the
// allocator rounds the storage up to its size class (allocSize, applied by chargeGrowth; append then keeps that
// rounded size as the capacity, which the memory walk counts).
func growCap(oldCap, newLen int) int {
	doubled := oldCap + oldCap
	if newLen > doubled {
		return newLen
	}
	const threshold = 256
	if oldCap < threshold {
		return doubled
	}
	c := oldCap
	for c < newLen {
		c += (c + 3*threshold) >> 2
	}
	return c
}

// joinTextBound is an upper bound of the octets a join of elems with a separator of sepLen octets answers: a
// string, bytes, rune or byte element its own octets, a runes element four per symbol (UTF-8's widest), an enum
// element its name. Elements a join refuses count nothing (the join raises before it builds); a host type's text
// form is not known before it is rendered and counts nothing either.
func joinTextBound(elems []Value, sepLen int) int64 {
	total := int64(0)
	if len(elems) > 1 {
		total = int64(len(elems)-1) * int64(sepLen)
	}
	for _, e := range elems {
		switch e.Type {
		case value.String:
			total += int64(len(*(*string)(e.Ptr)))
		case value.Bytes:
			total += int64(len((*Bytes)(e.Ptr).Elements))
		case value.Runes:
			total += 4 * int64(len((*Runes)(e.Ptr).Elements))
		case value.Rune:
			total += 4
		case value.Byte:
			total++
		case value.Enum:
			if s, ok := EnumElementName(e); ok {
				total += int64(len(s))
			}
		}
	}
	return total
}

// flattenCount counts the elements flatten(depth) answers for src (flattenAppend's walk, without building),
// charging the count as it grows (g, the result's array footprint, cumulative) and stopping once it passes
// seq.MaxSequenceLen: a tree sharing its subtrees is counted at the cost of the result it describes, so the
// charge — refused at the budget — and the ceiling bound the walk. An unbounded depth (negative) over an array
// that contains itself has no answer: path holds the arrays being walked (nil until the first one), and entering
// one again raises invalid_value instead of recursing until the Go stack is exhausted. level is the nesting level of
// src (the receiver's elements: 0): descending past MaxNestingDepth — a large depth over a self-containing array, or
// a tree nested that deep — raises the fatal NestingError (flattenAppend then never descends deeper than this did).
func flattenCount(vm VM, name string, src []Value, depth int, g *Growth, total *int64, path map[*Array]bool, level int) error {
	if depth == 0 {
		*total += int64(len(src))
		return flattenCharged(vm, name, g, *total)
	}
	next := depth
	if next > 0 {
		next--
	}
	for _, e := range src {
		if e.Type != value.Array {
			*total++
			continue
		}
		inner := (*Array)(e.Ptr)
		if level+1 >= MaxNestingDepth {
			return NestingError(name)
		}
		if depth < 0 {
			if path[inner] {
				return errs.NewInvalidValueError("(" + name + ") the array contains itself, so it has no full flattening: give a depth")
			}
			if path == nil {
				path = map[*Array]bool{}
			}
			path[inner] = true
		}
		if err := flattenCount(vm, name, inner.Elements, next, g, total, path, level+1); err != nil {
			return err
		}
		if depth < 0 {
			delete(path, inner)
		}
	}
	return flattenCharged(vm, name, g, *total)
}

// flattenCharged is flattenCount's step: the count so far held to seq.MaxSequenceLen, then charged.
func flattenCharged(vm VM, name string, g *Growth, total int64) error {
	if _, err := seq.AllocLen(name, total); err != nil {
		return err
	}
	return g.Grow(vm, name, ArrayFootprint(int(total)))
}

// sliceStepCount is the number of positions a stepped slice visits from start towards end (exclusive) by step,
// as ResolveSliceStep resolved them: the length of its result, known before it is built.
func sliceStepCount(start, end, step int) int {
	switch {
	case step > 0 && end > start:
		return (end - start + step - 1) / step
	case step < 0 && start > end:
		return (start - end - step - 1) / -step
	}
	return 0
}

// arrayClonedValue answers a new array holding elems, charged to the run first (name: the member called).
func arrayClonedValue(vm VM, name string, elems []Value) (Value, error) {
	out, err := arrayCloned(vm, name, elems)
	if err != nil {
		return Undefined, err
	}
	return NewArrayValue(out, false), nil
}

// groupKeyOctets is the octets of the keys of a pass's map (group_by's groups, count_by's counts): what the
// result's keys hold.
func groupKeyOctets[T any](m map[string]T) int {
	n := 0
	for k := range m {
		n += len(k)
	}
	return n
}

// arrayGroupsSize is group_by's result for n groups whose keys hold keyOctets octets: the dict and a body per
// group (the groups' elements are charged before the pass).
func arrayGroupsSize(n, keyOctets int) int64 {
	return MapFootprint(n, keyOctets) + int64(n)*ArrayHeaderSize
}

// arrayChunkCount is the number of chunks of step elements n elements make (the last may be shorter).
func arrayChunkCount(n, step int) int {
	if n == 0 {
		return 0
	}
	return (n + step - 1) / step
}

// arrayChunksSize is what chunk (copies true) or chunk_view makes of n elements by step: the outer array and a
// body per chunk, plus — copies — the chunks' own elements.
func arrayChunksSize(n, step int, copies bool) int64 {
	c := arrayChunkCount(n, step)
	size := ArrayFootprint(c) + int64(c)*ArrayHeaderSize
	if copies {
		size += int64(n) * ValueSize
	}
	return size
}

// textRewriteSize is a text result rebuilt through its symbols: the symbols (a rune each), then the new text of
// about octets octets (the estimate: a case mapping, a filter or a reorder keeps a text's length within a few
// octets per symbol).
func textRewriteSize(octets, symbols int) int64 {
	return RunesFootprint(symbols) + StringFootprint(octets)
}

// stringAddCharge charges a string add (concat, concat_first, push, insert, splice …) before its items are read:
// the items as symbols (bound: their octets, joinTextBound — a spread of one shared text makes them far more than
// the run holds), then the new text around the receiver's octets n, held to seq.MaxSequenceLen.
func stringAddCharge(vm VM, name string, n int, items []Value) error {
	b := joinTextBound(items, 0)
	if _, err := seq.AllocLen(name, int64(n)+b); err != nil {
		return err
	}
	return Charge(vm, name, RunesFootprint(int(b))+StringFootprint(n+int(b)))
}

// piecesSize is an array of k strings whose octets are shared or charged apart: the array and a header per piece.
func piecesSize(k int) int64 {
	return piecesOf(k, StringHeaderSize)
}

// piecesOf is an array of k pieces of one kind whose elements are shared or charged apart: the array and a body
// of header bytes per piece.
func piecesOf(k int, header int64) int64 {
	return ArrayFootprint(k) + int64(k)*header
}

// bytesClonedValue answers new bytes holding elems, charged to the run first (name: the member called).
func bytesClonedValue(vm VM, name string, elems []byte) (Value, error) {
	out, err := bytesCloned(vm, name, elems)
	if err != nil {
		return Undefined, err
	}
	return NewBytesValue(out, false), nil
}
