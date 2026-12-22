package core

import (
	"bytes"
	"encoding/gob"
	"fmt"
	"maps"
	"math"
	"math/big"
	"slices"
	"unsafe"

	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/format"
	"github.com/jokruger/kavun/internal/seq"
	"github.com/jokruger/kavun/internal/text"
)

const intRangeTypeName = value.IntRangeName

type IntRange struct {
	Start int64
	Stop  int64
	Step  int64
}

func (o *IntRange) Set(start, stop, step int64) {
	o.Start = start
	o.Stop = stop
	o.Step = step
}

func (o *IntRange) Empty() bool {
	return o.Start == o.Stop
}

// The arithmetic below works in uint64 wherever a distance between two int64s is taken: stop - start spans up to
// 2^64-1, which no int64 holds. An element offset i*step, on the other hand, may wrap in int64 freely — the true
// element lies between Start and Stop, so the two's-complement result is exact (Go defines signed wrap-around).

// intRangeSize answers how many elements start..stop by step holds, exactly; step must be positive.
func intRangeSize(start, stop, step int64) uint64 {
	var span uint64
	if start <= stop {
		span = uint64(stop) - uint64(start)
	} else {
		span = uint64(start) - uint64(stop)
	}
	n := span / uint64(step)
	if span%uint64(step) != 0 {
		n++
	}
	return n
}

// Len answers the element count. Exact for every range a script can hold: construction refuses a range whose
// count does not fit int64 (see NewIntRange).
func (o *IntRange) Len() int64 {
	return int64(intRangeSize(o.Start, o.Stop, o.Step))
}

// Get answers element i, 0 <= i < Len().
func (o *IntRange) Get(i int64) (int64, bool) {
	if i < 0 || i >= o.Len() {
		return 0, false
	}
	if o.Start <= o.Stop {
		return o.Start + i*o.Step, true
	}
	return o.Start - i*o.Step, true
}

func (o *IntRange) Contains(i int64) bool {
	if o.Start <= o.Stop {
		return i >= o.Start && i < o.Stop && (uint64(i)-uint64(o.Start))%uint64(o.Step) == 0
	}
	return i <= o.Start && i > o.Stop && (uint64(o.Start)-uint64(i))%uint64(o.Step) == 0
}

// NewIntRange is the checked constructor behind every script-side spelling (range(a, b[, step]), a..b, the
// components map, the binary decoder): the step must be positive, and the element count must fit int64 — a range
// is an int sequence, so its len() must be an int. NewIntRangeValue stays the unchecked Go-side builder.
// PURE by contract.
func NewIntRange(start, stop, step int64) (Value, error) {
	if step <= 0 {
		return Undefined, errs.NewInvalidValueError(fmt.Sprintf("range step must be greater than 0, got %d", step))
	}
	if intRangeSize(start, stop, step) > math.MaxInt64 {
		return Undefined, errs.NewInvalidValueError(fmt.Sprintf("(range) %s holds more elements than an int can count",
			intRangeSource(start, stop, step)))
	}
	return NewIntRangeValue(start, stop, step), nil
}

func NewIntRangeValue(start, stop, step int64) Value {
	o := &IntRange{}
	o.Set(start, stop, step)
	return Value{Type: value.IntRange, Immutable: true, Ptr: unsafe.Pointer(o)}
}

// NewStaticIntRangeValue wraps a range backed by the compiler's static pool (see compiler/static.go), sharing the
// pool's storage directly instead of allocating a fresh IntRange. Safe because IntRange is always immutable and has
// no reachable mutable substructure — mirrors NewStaticDecimalValue/NewStaticTimeValue.
func NewStaticIntRangeValue(o *IntRange) Value {
	return Value{Type: value.IntRange, Immutable: true, Ptr: unsafe.Pointer(o)}
}

// Lazy integer sequence defined by `start`, `stop`, and `step`.
//
// ## Overview
//
// A `range` is an arithmetic progression of `int` values that is never stored: every element is computed from
// three components — `start` (inclusive), `stop` (exclusive), and `step` (always positive). Direction comes from
// the relation of `start` to `stop`, not from the sign of `step`:
//
// ```go
// range(2, 8)          // 2, 3, 4, 5, 6, 7        (ascending, step 1)
// range(1, 10, 2)      // 1, 3, 5, 7, 9           (ascending, step 2)
// range(10, 0, 3)      // 10, 7, 4, 1             (descending — start > stop)
// range(3, 3)          // empty
// ```
//
// `range` is always immutable, its elements are always `int`, and `len()`, membership, aggregation, and every
// transform are O(1) closed forms computed on the three components — nothing is ever materialized unless you ask
// for it with `.array()` (or another conversion).
//
// That laziness fixes the member roster: **no member of `range` answers a new materialized sequence of its own
// elements.** Every transform that exists (`slice`, `reverse`, `sort`, `dedup`, `unique`) is a closed form on
// `start`/`stop`/`step` and answers another `range`; `chunk(n)` answers an array *of* ranges. Anything that could
// produce arbitrary elements (`map`, `keep`, `concat`, …) is deliberately absent — spell it `.array().map(...)`.
//
// The element answers (`first`, `last`, `min`, `max`) and the aggregations (`sum`, `avg`): all six carry the uniform
// optional trailing `[default]`: an empty range has no answer to give, so without a
// default they raise `not_found`. The default is a value, never a function: a function given there raises
// `invalid_argument_type` at the argument, on a non-empty range too — a test is [`first_if`](#first_if) /
// [`last_if`](#last_if); a key or a projection goes through `array()` (`r.array().min_by(fn)`,
// `r.array().map(fn).sum()`).
//
// The closed-form transforms (`slice`, `reverse`, `sort`, `dedup`, `unique`): each answers a **`range`** — computed on
// the components, nothing materialized. The result's printed
// components may differ from what you would write by hand while generating exactly the intended elements.
//
// ## Construction
//
// ### Constructor forms
//
// ```go
// range()              // the empty range — range(0, 0)
// range(2, 8)          // start, stop; step defaults to 1
// range(1, 10, 2)      // start, stop, step
// ```
//
// - There is **no one-argument count form**: one argument is a range or a components record, so `range(5)`
// raises `conversion` (`cannot convert int to range: no conversion exists`), as every free conversion of a value
// with no counterpart does. Write `range(0, 5)`.
// - `range(r)` on a range answers `r`: a constructor on its own type answers a copy, and a range is immutable,
// so it is its own copy (`range(1..4)` is `range(1, 4)`).
// - `step` must be greater than zero; `range(1, 10, 0)` and `range(1, 10, -2)` raise `invalid_value`
// (`range step must be greater than 0`). Descending sequences come from `start > stop`, never from a
// negative step. A components record with such a step is the conversion's input, so `range({start: 1, stop: 10,
// step: 0})` raises `conversion`.
// - The element count must fit an `int`: a range is an int sequence, so its `len()` is an int.
// `range(-9223372036854775807, 9223372036854775807)` holds 2⁶⁴−2 elements and raises `invalid_value`
// (`… holds more elements than an int can count`) — in every spelling (`a..b` too; from a components record the
// conversion refuses it, `conversion`). With a step of
// 2 or more the same bounds are fine: `range(-9223372036854775807, 9223372036854775807, 2).len()` is
// `9223372036854775807`. Every closed form on a range that constructed is exact up to the int64 edges.
//
// ### Materializing members and the sequence limit
//
// A range is lazy, but some members need its elements one by one: `array()`, `join()`, `string()`/`runes()`/
// `bytes()`, `for_each`, `reduce`, `index`/`index_last`, the set reading of `contains`/`count`,
// `contains_only`, and the test forms (`contains_if`, `count_if`, `index_if`, `any`, `all`, …), as well as `chunk(n)`'s array of ranges. These hold to the same ceiling as
// `repeat` (`4294967296` elements, see [vm.md](kavun:doc/vm)) and raise `invalid_value` past it instead of
// allocating — `range(0, 1 << 62).array()` raises `(array) result would be 4611686018427387904 elements, past
// the 4294967296 limit`. The free constructors `array(r)`/`string(r)`/`runes(r)` decline such a range as a
// `conversion` error. `len()`, indexing, `in`, `contains(x)`, `first`/`last`/`min`/`max`/`sum`/`avg` and the
// transforms never materialize and have no such limit.
//
// ### The `..` literal
//
// `a..b` is the literal form of `range(a, b)` (step 1, either direction), and `a..b:s` of `range(a, b, s)`:
//
// ```go
// 1..4                 // => range(1, 4) — 1, 2, 3
// 5..1                 // => range(5, 1) — 5, 4, 3, 2
// 1..10:3              // => range(1, 10, 3) — 1, 4, 7
// (1..4).array()       // => [1, 2, 3] — parenthesize before calling a member
// ```
//
// A bound or the step is an operand, a unary expression or anything parenthesized (`a..b:s`, `-n..n`, `f(x)..len`,
// `1..(n+2)`); one that is an arithmetic or bitwise operation, or a `??`, is written in parentheses — `1..n+2` is a
// parse error, since it reads `1..(n+2)` or `(1..n)+2`. `..` binds tighter than the comparisons and `in`, so
// `x == 1..4` compares `x` with the range. The literal is the constructor call itself, so the step follows the same
// rule — greater than zero — and a descending sequence is still spelled with `start > stop`: `10..1:3` is
// `10, 7, 4`. See [language.md](kavun:doc/language) for the grammar.
//
// ### From a components record
//
// `range(rec)` rebuilds a range from a record with keys `start`, `stop`, and optionally `step`, each an `int`.
// The record is the conversion's input: an unknown key, a missing `start` or `stop` and a part that is no int raise
// `conversion`, naming the part (`r.start`). `components()` is the reverse direction. A `dict` with the same keys is
// accepted too (its parts named `d["start"]`).
//
// ```go
// range({start: 1, stop: 10, step: 2})        // => range(1, 10, 2)
// range({start: 1, stop: 5})                  // => range(1, 5) — step defaults to 1
// range({start: 1, stop: 5, bogus: 1})        // Error: conversion: cannot convert record to range: unknown component "bogus"
// range({start: 1})                           // Error: conversion: component stop is required
// range({start: 1.0, stop: 5})                // Error: conversion: r.start is float, not an int
//
// r := range(1, 10, 2)
// format(r.components())                      // => "{\"start\": 1, \"step\": 2, \"stop\": 10}"
// range(r.components()) == r                  // => true — the round trip
// ```
//
// `components()` answers a `record`, which has no member surface — render it with the free `format(x)` and read
// fields with `rec.start` etc.
//
// ## Iteration and indexing
//
// `for x in r` yields the elements lazily, in the range's direction:
//
// ```go
//
//	acc := []
//	for x in range(10, 0, 3) {
//	    acc = acc.push(x)
//	}
//	// acc == [10, 7, 4, 1]
//
// ```
//
// Single elements are O(1)-indexable, with negative indices counting from the end:
//
// ```go
// r := range(1, 10)
// r[2]                 // => 3
// r[-1]                // => 9
// r[99]                // Error: index_out_of_bounds
// r[?99]               // => undefined — the soft read answers a miss with undefined
// r[true]              // => 2 — an index is an int position: an int, a byte, a bool
// r["2"]               // Error: invalid_index_type — text is no position: write r[int(s)]
// r[1.0]               // Error: invalid_index_type — nor is a float, whole or not
// ```
//
// Slice *syntax* is not supported — `r[1:3]` raises `not_sliceable`. The member `slice(i, j)` is the spelling; its
// bounds follow the slice rule of the sequences (strict: a bound out of range raises `index_out_of_bounds`).
//
// A key list `r[i, j, …]` answers an **array** of the ints at the keys, each read as `r[i]`; an `array` or a `range`
// key is a list of positions, and `?` marks a key soft, or every key of a list (see
// [language § Key lists](kavun:doc/language#key-lists-xk1-k2)). Only the keys are read: the elements are computed,
// never materialized:
//
// ```go
// r := range(1, 10)
// r[0, -1]             // => [1, 9]
// r[2..4]              // => [3, 4]
// r[?[0, 99]]          // => [1, undefined]
// r[0, 99]             // Error: index_out_of_bounds
// ```
//
// The subset access `r@(i, j, …)` reads the same key list and answers a new **array** of the ints — a range holds no
// subset of its own; a soft miss is left out (see [language § Subset access](kavun:doc/language#subset-access-xk1-k2)):
//
// ```go
// r := range(1, 10)
// r@(0, -1)            // => [1, 9]
// r@(?[0, 99])         // => [1]
// r.pick([0, 99], 0)   // => [1, 0] — the member twin, with a default
// ```
//
// ## Operators
//
// ### Reading and writing parts
//
// | operator | meaning |
// | --- | --- |
// | `r[i]` | the `int` at position `i` (negative counting from the end); a position outside raises `index_out_of_bounds`; [`get`](#get) is its member twin |
// | `r[?i]` | the soft read: a position outside answers `undefined`. See [language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname) |
// | `r[i, j, …]`, `r[i,]` | the key list (one key and a comma: a key list of one): an **array** of the ints, each read as `r[i]`; an `array` or a `range` key is a list of positions; `r.get([i, j])` is its member twin. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2) |
// | `r@(i, j, …)` | the subset access: an **array** of the ints at the keys, in key order (a range holds no subset of its own), a soft miss left out; [`pick`](#pick) is its member twin. See [language § Subset access](kavun:doc/language#subset-access-xk1-k2) |
// | `r[i:j]` | **not defined** — raises `not_sliceable`; the sub-range is the member [`slice`](#slice) |
// | `r[i] = v`, `r[i, j, …] = v` | **not defined** — a range is read-only: both raise `not_assignable` (the multi-write with an empty key list too) |
//
// ### Equality
//
// Ranges compare by their **definition** — the `start`/`stop`/`step` components — not by the element sequence
// they generate:
//
// ```go
// range(1, 4) == range(1, 4)          // => true
// range(1, 4) == range(1, 4, 1)       // => true — step 1 is the default, same definition
// range(1, 4) != range(1, 5)          // => true
// range(1, 11, 3) == range(1, 12, 3)  // => false — both generate 1, 4, 7, 10, but the definitions differ
// r := range(1, 4)
// r == [1, 2, 3]                      // => false — never equal to another type
// ```
//
// Ordering (`<`, `<=`, …) is not defined between ranges and raises.
//
// ### The operators a range does not have
//
// `+`, `-` and `*` are **not defined** on a range and raise (`range + int`, `range - int`, `range * int`) — a
// range is a read-only formula, so there is nothing to add to, remove from, or repeat. Nor does a range join
// another sequence: it is **one element**, like any other non-`array` value (`[9].push(1..4)` →
// `[9, range(1, 4)]`; `[9] + (1..4)` raises). Materialize it first when you want the elements —
// `[9] + (1..4).array()` → `[9, 1, 2, 3]`. The members mirror this exactly: a range has `contains`, and no
// `concat`/`remove`/`repeat`.
//
// ### Membership: `x in r`
//
// An `int` operand is a closed-form membership test — arithmetic on the components, no materialization. A `byte`
// or a `bool` is read as the int it equals (`byte(3) == 3`, `true == 1`); text, a `float`, a `decimal` and a
// `rune` raise `invalid_argument_type`, whatever their value. `..` binds tighter than `in`, so a range literal is
// the operand as written:
//
// ```go
// 3 in range(1, 10, 2)     // => true
// 4 in range(1, 10, 2)     // => false
// 3 in 0..5                // => true
// byte(3) in 0..5          // => true
// true in 0..5             // => true
// "3" in 0..5              // Error: invalid_argument_type
// ```
//
// A `range` operand asks for the *piece* reading, which is deferred and raises saying so (`the piece reading on a
// range is deferred until the vectorized integer sequence type exists`). An `array`
// operand raises: one operand is one int, and several are spelled `r.contains(xs...)`. A callable operand raises
// too — an operator operand is always a value; a test is spelled `r.contains_if(f)` / `r.any(f)`:
//
// ```go
// [2, 3] in range(1, 10)                    // Error: invalid_argument_type — hint: to pass several, spread it: r.contains(xs...)
// (2..4) in range(1, 10)                    // Error: not_implemented — deferred
// func(x) { return x > 2 } in range(1, 10)  // Error: invalid_value — write r.any(fn)
// ```
//
// ### A range as the other side's operand
//
// On `array`'s side a `range` is **one element**, like every value that is not itself an `array` — a range is
// never spread implicitly, and it is not a sequence `+` or `concat` joins. Materializing is spelled at the call
// site, and then it is an ordinary array:
//
// ```go
// [9].push(range(1, 4))              // => [9, range(1, 4)] — one element
// [9] + range(1, 4)                  // Error: invalid_binary_operator: array + range — not an array
// [9] + range(1, 4).array()          // => [9, 1, 2, 3] — spelled
// [1, 2, 3].remove(range(2, 4))      // => [1, 2, 3] — no element equals the range
// [1, 2, 3].remove(range(2, 4).array()...)   // => [1] — spread: each int is one argument
// ```
//
// The reason is forward-looking: a range that quietly became an `array` would answer an `array` today and an
// `ints` tomorrow — silently, in a script that named neither. It is the same rule that keeps `map`/`keep` off
// this type.
//
// `range` itself has no add (or remove) operator — a range cannot be extended and stay a closed form:
//
// ```go
// range(1, 4) + 5             // Error: invalid_binary_operator: range + int
// range(1, 4) + range(4, 7)   // Error: invalid_binary_operator: range + range
// ```
//
// Nor with an array on the right: the range hands the operation over, and the array answers no `+` with a left
// operand that is not an array.
//
// ```go
// range(1, 4) + [1]           // Error: invalid_binary_operator: range + array
// [1].push_first(range(1, 4)) // => [range(1, 4), 1]
// ```
//
// On the text types (`string`/`runes`/`bytes`), a `range` argument or operand raises — they accept text content
// only. Convert first: `bytes("ab") + range(1, 4).bytes()`.
//
// ## Argument dispatch
//
// The value-form search members (`contains`, `count`, `index`, `index_last`) share one reading menu: an **`int`
// element** or a **variadic set** of ints (match = "∈ the set"); the argument is required. A `byte` or a `bool` is
// the int it equals (`r.contains(byte(3))`, `r.index(true)`); text, a `float`, a `decimal` and a `rune` raise. A `range` argument
// would be the piece reading, which is **deferred** and raises saying so — except
// on `contains_only`, where a range argument is refused **permanently**. An `array` argument raises: a member never
// unpacks a collection, the caller spreads it (`r.contains(xs...)`). A function is a test, not a value: it raises,
// and the test forms (`contains_if`, `contains_only_if`, `count_if`, `index_if`, `index_last_if`, and the
// quantifiers `any`, `all`, `none`) take exactly one.
//
// ## Callbacks
//
// A member that takes a function — the test forms, `for_each`, `reduce` — calls it in the **fewest form it
// accepts**, read from the callable's arity and whether it is variadic, never from what kind of callable it is:
//
// - a per-element callback gets the element when it accepts one argument, else `(index, element)`; anything else
// raises;
// - a `reduce` callback gets `(acc, element)` when it accepts two arguments, else `(acc, index, element)`; anything
// else raises.
//
// So `func(x, ...rest)` and `func(...args)` get the element, and a builtin or a bound member is a callback like any
// other (`min` and `"abc".contains` accept one argument). A lambda is the one way to call a callable in another form —
// choose the form, reorder, fix or drop arguments:
//
// ```go
// range(0, 6).count_if(func(i, x) { return i % 2 == 0 })     // => 3 — accepts two, not one
// range(0, 10).index_if(func(x, ...rest) { return x > 6 })   // => 7 — accepts one: the element
// range(1, 5).reduce(0, max)                              // => 4
// ```
//
// ## Destructuring
//
// A range destructures by position: a plain target binds an `int`; a range has no slice, so a rest target binds an
// array (see [language.md § Destructuring assignment](kavun:doc/language#destructuring-assignment)):
//
// ```go
// lo, hi := 0..2
// hi                              // => 1
// first, ...rest := 0..4
// rest                            // => [1, 2, 3]
// ```
//
//kavun:type range

var TypeIntRange = ValueTypeDescr{
	Name:                ConstHook(intRangeTypeName), // PURE by contract
	EncodeBinary:        intRangeTypeEncodeBinary,    // PURE by contract
	DecodeBinary:        intRangeTypeDecodeBinary,    // IMPURE by contract (mutates target)
	String:              intRangeTypeString,          // PURE by contract
	Format:              intRangeTypeFormat,          // PURE by contract
	IsTrue:              intRangeTypeIsTrue,          // PURE by contract
	IsIterable:          ConstHook(true),             // PURE by contract
	Iterator:            intRangeTypeIterator,        // PURE by contract (constructs fresh iterator)
	Equal:               intRangeTypeEqual,           // PURE by contract
	Len:                 intRangeTypeLen,             // PURE by contract
	AccessIndex:         intRangeTypeAccessIndex,     // PURE by contract
	Gather:              intRangeTypeGather,          // PURE by contract
	Positional:          true,
	AccessNamedProperty: PropertyByLookup,       // PURE by contract
	Contains:            intRangeTypeContains,   // PURE by contract
	AsBool:              intRangeTypeAsBool,     // PURE by contract
	AsArray:             intRangeTypeAsArray,    // PURE by contract
	AsIntRange:          intRangeTypeAsIntRange, // PURE by contract

	Methods: intRangeMethods,
}

func intRangeTypeEncodeBinary(v Value) ([]byte, error) {
	o := (*IntRange)(v.Ptr)
	var buf bytes.Buffer
	enc := gob.NewEncoder(&buf)
	if err := enc.Encode(o.Start); err != nil {
		return nil, fmt.Errorf("int-range (start): %w", err)
	}
	if err := enc.Encode(o.Stop); err != nil {
		return nil, fmt.Errorf("int-range (stop): %w", err)
	}
	if err := enc.Encode(o.Step); err != nil {
		return nil, fmt.Errorf("int-range (step): %w", err)
	}
	return buf.Bytes(), nil
}

func intRangeTypeDecodeBinary(v *Value, data []byte) error {
	buf := bytes.NewBuffer(data)
	dec := gob.NewDecoder(buf)
	var start int64
	if err := dec.Decode(&start); err != nil {
		return fmt.Errorf("int-range (start): %w", err)
	}
	var stop int64
	if err := dec.Decode(&stop); err != nil {
		return fmt.Errorf("int-range (stop): %w", err)
	}
	var step int64
	if err := dec.Decode(&step); err != nil {
		return fmt.Errorf("int-range (step): %w", err)
	}
	r, err := NewIntRange(start, stop, step)
	if err != nil {
		return fmt.Errorf("int-range: %w", err)
	}
	*v = r
	return nil
}

func intRangeTypeString(v Value) string {
	o := (*IntRange)(v.Ptr)
	return intRangeSource(o.Start, o.Stop, o.Step)
}

// intRangeSource is a range's source form, its constructor call.
func intRangeSource(start, stop, step int64) string {
	if step == 1 {
		return fmt.Sprintf("range(%d, %d)", start, stop)
	}
	return fmt.Sprintf("range(%d, %d, %d)", start, stop, step)
}

func intRangeTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'v' {
		return intRangeTypeString(v), nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(intRangeTypeName, sp, fspec.AlignLeft), nil
	}
	if err := format.ValidateContainerSpec(intRangeTypeName, sp); err != nil {
		return "", err
	}
	return fspec.ApplyGenerics(intRangeTypeString(v), sp, fspec.AlignLeft), nil
}

func intRangeTypeEqual(v Value, other Value, final bool) bool {
	switch other.Type {
	case value.IntRange:
		x := (*IntRange)(v.Ptr)
		y := (*IntRange)(other.Ptr)
		return *x == *y
	}

	// default to false if final
	if final {
		return false
	}

	// delegate
	return ValueTypes[other.Type].Equal(other, v, true)
}

// ---------------------------------------------------------------------------
// The match members, value form: contains / contains_only / count. A range has no keep/remove (a lazy sequence
// never answers a materialized sequence of its own elements). At least one argument (the dispatcher refuses
// none); the readings:
//   - an int           one element; several form a set
//   - a range          a piece: deferred until the vectorized integer sequence type exists, so it raises
//                      (contains_only has no piece reading at all)
//   - an array         raises: a member never unpacks a collection, the caller spreads it (xs...)
// A function is never a value to match: it raises at the argument, naming the test form.
// ---------------------------------------------------------------------------

// intRangeMatch is a match member's argument list after reading: a set of elements.
type intRangeMatch struct {
	elems []int64
}

// intRangeReadMatchArgs reads a value form's arguments; test names its test form, for the refusal of a function.
// allowRuns is false for contains_only, which never has a piece reading; for contains/count the piece reading exists
// but is not implemented yet.
func intRangeReadMatchArgs(name, test string, args []Value, allowRuns bool) (intRangeMatch, error) {
	for i, a := range args {
		if IsFunctionValue(a) {
			return intRangeMatch{}, functionAsValueError(name, seq.ArgName(i, "x", "more"), "int", test, a)
		}
	}
	if err := refuseArrayArgs(name, "int", "r", args, "x", "more"); err != nil {
		return intRangeMatch{}, err
	}

	var m intRangeMatch
	firstRun := -1
	for i, a := range args {
		switch {
		case a.Type == value.IntRange:
			if firstRun < 0 {
				firstRun = i
			}
		default:
			e, ok := intRangeElementArg(a)
			if !ok {
				return intRangeMatch{}, paramTypeError(name, seq.ArgName(i, "x", "more"), "int", a)
			}
			m.elems = append(m.elems, e)
		}
	}
	switch {
	case firstRun < 0:
		return m, nil
	case !allowRuns: // a range is no int, and the member declares no run reading
		return intRangeMatch{}, paramTypeError(name, seq.ArgName(firstRun, "x", "more"), "int", args[firstRun])
	}
	// a range anywhere in the set asks for the piece reading, reserved
	return intRangeMatch{}, errs.NewNotImplementedError("(" + name + ") the piece reading on a range is deferred until the vectorized integer sequence type exists")
}

// intRangeElementArg reads an element argument of a range's match members and `in`: an int, and the types that
// convert to int per type — a byte (its value), a bool (0 / 1) — as the int they equal (true == 1, byte(3) == 3);
// false for every other type.
//
// PURE by contract.
func intRangeElementArg(a Value) (int64, bool) {
	switch a.Type {
	case value.Int, value.Byte:
		return int64(a.Data), true
	case value.Bool:
		return boolTypeAsInt(a)
	}
	return 0, false
}

// matches reports whether element e matches the reading.
func (m *intRangeMatch) matches(e int64) bool {
	return slices.Contains(m.elems, e)
}

// ---------------------------------------------------------------------------
// The match members, test form: count_if / contains_if / contains_only_if / index_if / index_last_if / first_if /
// last_if, and the
// quantifiers any / all / none. The one argument is a test, f/1(element) or f/2(index, element)
// (readElemCallback, read before the range is walked — in place, never materialized: intRangeWalk); anything else
// raises as map's argument does.
// ---------------------------------------------------------------------------

// intRangeSomeIf reports whether some element passes the test: the body of any, contains_if and (negated) none.
func intRangeSomeIf(vm VM, name string, v Value, args []Value) (bool, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return false, err
	}
	first, step, n, err := intRangeWalk(name, v)
	if err != nil {
		return false, err
	}
	for i := range n {
		hit, err := cb.Test(i, IntValue(first+int64(i)*step))
		if err != nil || hit {
			return hit, err
		}
	}
	return false, nil
}

// intRangeEveryIf reports whether every element passes the test (true on an empty range): the body of all and
// contains_only_if.
func intRangeEveryIf(vm VM, name string, v Value, args []Value) (bool, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return false, err
	}
	first, step, n, err := intRangeWalk(name, v)
	if err != nil {
		return false, err
	}
	for i := range n {
		hit, err := cb.Test(i, IntValue(first+int64(i)*step))
		if err != nil || !hit {
			return false, err
		}
	}
	return true, nil
}

// intRangeLocateIf is the body of index_if and index_last_if: the position of the first / last element passing
// the test (index_last_if walks from the end, stopping at the first pass it meets); a miss raises not_found unless
// the trailing default is given.
func intRangeLocateIf(vm VM, name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	first, step, n, err := intRangeWalk(name, v)
	if err != nil {
		return Undefined, err
	}
	for k := range n {
		i := k
		if last {
			i = n - 1 - k
		}
		hit, err := cb.Test(i, IntValue(first+int64(i)*step))
		if err != nil {
			return Undefined, err
		}
		if hit {
			return locatorAnswer(name, i, args[1:])
		}
	}
	return locatorAnswer(name, -1, args[1:])
}

// intRangeFindIf is the body of first_if and last_if: the first / last element passing the test (last_if walks
// from the end); a miss — nothing passes, or the range is empty — raises unless the trailing default is given.
func intRangeFindIf(vm VM, name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	first, step, n, err := intRangeWalk(name, v)
	if err != nil {
		return Undefined, err
	}
	for k := range n {
		i := k
		if last {
			i = n - 1 - k
		}
		e := IntValue(first + int64(i)*step)
		hit, err := cb.Test(i, e)
		if err != nil {
			return Undefined, err
		}
		if hit {
			return e, nil
		}
	}
	return noPassResult(name, args[1:])
}

// ---------------------------------------------------------------------------
// The locators: index(x[, default]) / index_last(x[, default]) — the position of the first / last match:
//   - an int           one element, compared with ==
//   - an array         raises: one argument is one int (the slot takes exactly one value)
//   - a range          a piece: deferred until the vectorized integer sequence type exists, so it raises (never
//                      approximated by an array)
// A function raises (the test form is index_if / index_last_if). A miss raises not_found unless the trailing
// default is given.
// ---------------------------------------------------------------------------

// intRangeNeedle checks the value index / index_last (name) locates on a range: an int element — a function is a test
// (test names its form), an array is spread by the caller, a range asks for the reserved piece reading.
func intRangeNeedle(name, test string, needle Value) error {
	if IsFunctionValue(needle) {
		return functionAsValueError(name, "x", "int", test, needle)
	}
	if err := refuseArrayArgs(name, "int", "", []Value{needle}, "x"); err != nil {
		return err
	}
	if needle.Type == value.IntRange {
		return errs.NewNotImplementedError("(" + name + ") the piece reading on a range is deferred until the vectorized integer sequence type exists")
	}
	if _, ok := intRangeElementArg(needle); !ok {
		return paramTypeError(name, "x", "int", needle)
	}
	return nil
}

// intRangeLocate is the body of index and index_last; name is the member called and test its test form, for the
// errors.
func intRangeLocate(vm VM, name, test string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	needle, dflt := args[0], args[1:]
	if err := intRangeNeedle(name, test, needle); err != nil {
		return Undefined, err
	}

	elems, err := intRangeMaterialize(vm, name, v)
	if err != nil {
		return Undefined, err
	}
	idx := -1
	for i, e := range elems {
		if IntValue(e).Equal(needle) {
			idx = i
			if !last {
				break
			}
		}
	}
	return locatorAnswer(name, idx, dflt)
}

// ---------------------------------------------------------------------------
// The element answers and aggregates (first, last, min, max, sum, avg) and the reorderings (reverse, sort) — all
// closed forms on Start/Stop/Step: the elements are an arithmetic progression, so nothing is materialized, and a
// reordering answers a RANGE again. An empty range answers the trailing default or raises (emptySeqResult).
// ---------------------------------------------------------------------------

// intRangeReversed answers the non-empty range running from its last element back to its first. The result's
// exclusive stop sits one past the first element — which no int64 holds when that element is itself an int64
// bound: such a result cannot be encoded and raises.
func intRangeReversed(name string, o *IntRange, n int64) (Value, error) {
	first, last := intRangeFirstLast(o, n)
	if o.Start > o.Stop { // descending → ascending encoding
		if first == math.MaxInt64 {
			return Undefined, intRangeUnencodable(name, first)
		}
		return NewIntRangeValue(last, first+1, o.Step), nil
	}
	// ascending → descending encoding
	if first == math.MinInt64 {
		return Undefined, intRangeUnencodable(name, first)
	}
	return NewIntRangeValue(last, first-1, o.Step), nil
}

// intRangeFirstLast answers the first and last elements of a non-empty range — closed forms on Start/Stop/Step.
func intRangeFirstLast(o *IntRange, n int64) (int64, int64) {
	if o.Start <= o.Stop {
		return o.Start, o.Start + (n-1)*o.Step
	}
	return o.Start, o.Start - (n-1)*o.Step
}

// intRangeSub answers the sub-range of `count` elements starting at element offset `at` (both already validated
// against the length), keeping the source's direction and step — the closed form behind slice and chunk.
//
// Its exclusive stop is one step past its last element, saturated at the int64 bound when that step would leave
// int64: any stop after the last element and no further than one step past it encodes the same elements, and the
// last element of a sub-range lies strictly inside the source's bounds, so the bound itself always qualifies.
func intRangeSub(o *IntRange, at, count int64) Value {
	if count <= 0 {
		return NewIntRangeValue(o.Stop, o.Stop, o.Step)
	}
	start, _ := o.Get(at)
	last, _ := o.Get(at + count - 1)
	if o.Start <= o.Stop {
		stop := int64(math.MaxInt64)
		if last <= math.MaxInt64-o.Step {
			stop = last + o.Step
		}
		return NewIntRangeValue(start, stop, o.Step)
	}
	stop := int64(math.MinInt64)
	if last >= math.MinInt64+o.Step {
		stop = last - o.Step
	}
	return NewIntRangeValue(start, stop, o.Step)
}

// intRangeUnencodable is the error for a derived range whose exclusive stop would lie past int64: its end
// element `bound` is math.MinInt64 or math.MaxInt64 itself.
func intRangeUnencodable(name string, bound int64) error {
	return errs.NewInvalidValueError(fmt.Sprintf("(%s) the result ends at %d, so its exclusive stop lies past the int range", name, bound))
}

// intRangeProgressionSum is the closed-form sum of an arithmetic progression, n*(first+last)/2 — always a whole number —
// computed exactly and raising when it does not fit int64, like the checked int `+` the array member uses.
func intRangeProgressionSum(n, first, last int64) (int64, error) {
	s := new(big.Int).Add(big.NewInt(first), big.NewInt(last))
	s.Mul(s, big.NewInt(n))
	s.Quo(s, big.NewInt(2))
	if !s.IsInt64() {
		return 0, errs.NewInvalidValueError("int overflow")
	}
	return s.Int64(), nil
}

// intRangeCodePoints reads the elements as code points for string()/runes(): element-wise and all-or-nothing, each
// must be in the rune domain (a scalar value or an octet escape), converted as rune(n) converts an int — the
// array's element list shares the rule (ElementsToRunes). An element outside fails the whole conversion with bad,
// a conversion error naming the element and the range (never a silent U+FFFD); err is a range too long to
// materialize.
//
// PURE by contract.
func intRangeCodePoints(vm VM, name string, v Value) (rs []rune, bad error, err error) {
	elems, err := intRangeMaterialize(vm, name, v)
	if err != nil {
		return nil, nil, err
	}
	if err := Charge(vm, name, int64(len(elems))*4); err != nil {
		return nil, nil, err
	}
	rs = make([]rune, len(elems))
	for i, t := range elems {
		if !text.IntInRuneDomain(t) {
			return nil, elementRangeConvError(intRangeTypeName, name, i, runeRangeDetail(t)), nil
		}
		rs[i] = rune(t)
	}
	return rs, nil, nil
}

// PURE by contract — x@(k1, …, kn): a range holds no subset of its own, so its parts come back as a new array of
// the kept ints, in key order
func intRangeTypeGather(vm VM, _ Value, _ []Value, vals []Value, kept []bool) (Value, error) {
	if err := Charge(vm, "subset", ArrayFootprint(keptCount(kept))); err != nil {
		return Undefined, err
	}
	return NewArrayValue(keptValues(vals, kept), false), nil
}

// PURE by contract
func intRangeTypeAccessIndex(v Value, index Value) (Value, bool, error) {
	o := (*IntRange)(v.Ptr)
	i, ok, err := readIndex(index, o.Len())
	if !ok {
		return Undefined, false, err
	}
	t, ok := o.Get(i)
	if !ok {
		return Undefined, false, nil
	}
	return IntValue(t), true, nil
}

// PURE: constructs a fresh iterator. Iterator advancement is a separate hook. See docs/purity.md.
func intRangeTypeIterator(vm VM, v Value) (Value, error) {
	o := (*IntRange)(v.Ptr)
	return NewIntRangeIteratorValue(o.Start, o.Stop, o.Step), nil
}

// RangeFromComponents rebuilds a range from {start, stop[, step]}, the map of a record or a dict (from, its type
// name) converted to a range: start and stop are required, step defaults to 1. The way back from r.components().
// The map is the conversion's input: an unknown key, a missing required one, a part that is no int, a step that is
// not positive or a range an int cannot count raises conversion (componentsError).
func RangeFromComponents(from string, m map[string]Value) (Value, error) {
	// sorted, so several unknown keys always name the same one (see TimeFromComponents)
	for _, k := range slices.Sorted(maps.Keys(m)) {
		switch k {
		case "start", "stop", "step":
		default:
			return Undefined, componentsError(from, "range", fmt.Sprintf("unknown component %q", k))
		}
	}
	get := func(key string) (int64, bool, error) {
		v, ok := m[key]
		if !ok {
			return 0, false, nil
		}
		i, err := componentInt(from, "range", key, v)
		if err != nil {
			return 0, false, err
		}
		return i, true, nil
	}
	start, ok, err := get("start")
	if err != nil {
		return Undefined, err
	}
	if !ok {
		return Undefined, componentsError(from, "range", "component start is required")
	}
	stop, ok, err := get("stop")
	if err != nil {
		return Undefined, err
	}
	if !ok {
		return Undefined, componentsError(from, "range", "component stop is required")
	}
	step, ok, err := get("step")
	if err != nil {
		return Undefined, err
	}
	if !ok {
		step = 1
	}
	// the conversion refuses a record with no range counterpart, so the kind is the conversion's (as range(0, 3, 0)
	// is the builtin's parameter check, invalid_value)
	if step <= 0 {
		return Undefined, componentsError(from, "range", fmt.Sprintf("%s must be greater than 0, got %d", componentPart(from, "step"), step))
	}
	if intRangeSize(start, stop, step) > math.MaxInt64 {
		return Undefined, componentsError(from, "range", fmt.Sprintf("%s holds more elements than an int can count",
			intRangeSource(start, stop, step)))
	}
	return NewIntRangeValue(start, stop, step), nil
}

// intRangeMaterialize expands the range's elements for members that need positional scans, holding the count to
// seq.MaxSequenceLen. The loop runs by count, not by comparing against Stop: the value after the last element may
// lie past int64 and wrap, which a `t < Stop` loop would read as more elements.
//
// The buffer is a count-driven request to vm's memory budget, charged before its make.
func intRangeMaterialize(vm VM, name string, v Value) ([]int64, error) {
	o := (*IntRange)(v.Ptr)
	n, err := seq.AllocLen(name, o.Len())
	if err != nil {
		return nil, err
	}
	if err := Charge(vm, name, int64(n)*8); err != nil {
		return nil, err
	}
	elems := make([]int64, n)
	t, step := o.Start, o.Step
	if o.Start > o.Stop {
		step = -step
	}
	for i := range elems {
		elems[i] = t
		t += step
	}
	return elems, nil
}

// intRangeWalk answers what a positional walk over the range needs, without materializing it: the first element,
// the signed step and the count — element i is first + i*step. The count is held to the sequence ceiling
// (seq.AllocLen) exactly as a materialization is, so a walk refuses the ranges intRangeMaterialize refuses, up
// front and without allocating.
func intRangeWalk(name string, v Value) (first, step int64, n int, err error) {
	o := (*IntRange)(v.Ptr)
	if n, err = seq.AllocLen(name, o.Len()); err != nil {
		return 0, 0, 0, err
	}
	step = o.Step
	if o.Start > o.Stop {
		step = -step
	}
	return o.Start, step, n, nil
}

// intRangeElements is intRangeMaterialize answering the elements as values — the range's array form — built
// directly rather than through an []int64. The array is a count-driven request to vm's memory budget (nil: none),
// charged before its make.
func intRangeElements(vm VM, name string, v Value) ([]Value, error) {
	o := (*IntRange)(v.Ptr)
	n, err := seq.AllocLen(name, o.Len())
	if err != nil {
		return nil, err
	}
	if err := Charge(vm, name, ArrayFootprint(n)); err != nil {
		return nil, err
	}
	arr := make([]Value, n)
	t, step := o.Start, o.Step
	if o.Start > o.Stop {
		step = -step
	}
	for i := range arr {
		arr[i] = IntValue(t)
		t += step
	}
	return arr, nil
}

func intRangeTypeIsTrue(v Value) (bool, error) {
	o := (*IntRange)(v.Ptr)
	return o.Start != o.Stop, nil
}

func intRangeTypeAsBool(v Value) (bool, bool) {
	t, err := intRangeTypeIsTrue(v)
	if err != nil {
		return false, false
	}
	return t, true
}

func intRangeTypeAsIntRange(v Value) (IntRange, bool) {
	return *(*IntRange)(v.Ptr), true
}

// intRangeTypeAsArray declines (false) a range past seq.MaxSequenceLen: the hook has no error channel, so a caller
// that converts a range must check ok rather than read an empty array. The hook has no VM: a caller charges (a range's
// own conversion is its array member, which does).
func intRangeTypeAsArray(v Value) ([]Value, bool) {
	arr, err := intRangeElements(nil, "array", v)
	return arr, err == nil
}

// intRangeTypeContains is the `in` operator: an int — or a byte, or a bool as 0 / 1 (intRangeElementArg) — is the
// element (a closed form on Start/Stop/Step); the piece reading is deferred with the member's own wording; a
// function raises.
func intRangeTypeContains(_ VM, v Value, e Value) (bool, error) {
	if IsFunctionValue(e) {
		return false, inTestRefusal(true)
	}
	if i, ok := intRangeElementArg(e); ok {
		return (*IntRange)(v.Ptr).Contains(i), nil
	}
	switch e.Type {
	case value.Array:
		return false, seq.ErrArrayArgument("in", rangeArgKind, "r.contains")
	case value.IntRange:
		return false, errs.NewNotImplementedError("(in) the piece reading on a range is deferred until the vectorized integer sequence type exists")
	}
	return false, errs.NewInvalidArgumentTypeError("in", "operand", "int (the element type)", e.TypeName())
}

func intRangeTypeLen(v Value) int64 {
	o := (*IntRange)(v.Ptr)
	return o.Len()
}
