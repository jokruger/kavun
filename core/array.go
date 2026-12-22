package core

import (
	"fmt"
	"slices"
	"unsafe"

	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/binary"
	"github.com/jokruger/kavun/internal/format"
	"github.com/jokruger/kavun/internal/seq"
)

const (
	arrayTypeName          = value.ArrayName
	immutableArrayTypeName = "immutable-array"
)

// Array is an array's body: its elements.
type Array struct {
	Elements []Value
	// backing is a view's source storage, whole — what the view keeps alive, which the memory walk counts
	// (core/held.go); nil for a body that is no view.
	backing *[]Value
	mark    heldMark // the memory walk's visit mark (core/held.go)
	// IsView reports whether Elements shares backing storage with another value. Only the _view members
	// (slice_view, chunk_view) set it; every other constructor answers an independently-owned body.
	IsView bool
	// viewed reports that a view of this body's storage was made (markViewed): the memory walk then counts the
	// storage once by address, whichever of the body and its views it reaches first (core/held.go).
	viewed bool
}

// Set replaces the elements — how every _in_place member writes its result back.
func (o *Array) Set(elements []Value) {
	o.Elements = elements
}

func NewArrayValue(arr []Value, immutable bool) Value {
	o := &Array{}
	o.Set(arr)
	return Value{Type: value.Array, Immutable: immutable, Ptr: unsafe.Pointer(o)}
}

// Mutable, heterogeneous sequences of values.
//
// ## Overview
//
// Arrays are ordered, mutable sequences whose elements can be values of any type, including other arrays.
//
// Arrays are reference-typed: `b = a` makes both names point at the same body; use `copy()` for an independent
// value. Every member without an `_in_place` suffix is non-mutating and returns a new array; the `_in_place` twins
// mutate the shared body (see [In-place twins](#in-place-twins)).
//
// The structural edits (`trim`, `pad_start`/`pad_end`, `replace`) take elements, not text: a fill *element*, a
// set of *elements*, an element-for-element substitution.
//
// `first`, `last`, `min`, `max`, `sum`, `avg` all take the uniform optional trailing default. An **empty receiver
// has no answer to give**, so without a default they raise `not_found` — the miss of a selection, with the same one
// opt-out as a failed conversion. `min`/`max` need mutually comparable elements; `sum`/`avg` need numeric ones. With
// all-`int` input `avg` is an `int` (integer division) — include a float for a fractional mean.
//
// ```go
// [1, 2, 3].first()        // => 1
// [].first()               // Error: not_found: (first) empty sequence
// [].first(0)              // => 0
// [].sum(0)                // => 0 — the empty sum is the caller's to name, not the language's
// [1, 2, 3].sum()          // => 6
// [1, 2].avg()             // => 1 — all-int mean is an int
// [1, 2.0].avg()           // => 1.5
// [undefined, 7].first()   // => undefined — first answers the plain first element, which may itself be undefined
// ```
//
// That last line is why the empty case raises rather than answering `undefined`: an element *can* be `undefined`,
// so a silent `undefined` made "the sequence was empty" and "the first element is undefined" indistinguishable.
//
// The default is a value, never a function: a function given there raises `invalid_argument_type` at the argument,
// on a non-empty array too. A test is [`first_if`](#first_if) / [`last_if`](#last_if), a key
// [`min_by`](#min_by) / [`max_by`](#max_by), a projection `map(fn)` before `sum` / `avg`.
//
// ```go
// [3, 1].max(x => -x)       // Error: invalid_argument_type
// [3, 1].max_by(x => -x)    // => 1
// ```
//
// Container conversions are the element conversion applied element-wise, **all-or-nothing** — one inconvertible
// element fails the whole call.
//
// ## Ordering and grouping
//
// The order members come in two forms: the value form orders, picks or groups by the elements themselves, the
// function form by what a function answers for each element — the **key** — and still answers the original
// elements, never the keys.
//
// | by the elements | by a key `fn` | answers |
// | --- | --- | --- |
// | [`sort()`](#sort), [`rsort()`](#rsort) | [`sort_by(fn, ...more)`](#sort_by), [`rsort_by(fn, ...more)`](#rsort_by) | the elements ascending / descending; later functions break ties |
// | — | [`sort_with(before)`](#sort_with) | the elements in the order of a comparator `before(a, b)` |
// | [`min()`](#min), [`max()`](#max) | [`min_by(fn)`](#min_by), [`max_by(fn)`](#max_by) | the smallest / largest element; the first of a tie |
// | [`unique()`](#unique) | [`unique_by(fn)`](#unique_by) | the first element per distinct value / key |
// | [`dedup()`](#dedup) | [`dedup_by(fn)`](#dedup_by) | one element per run of equal neighbors |
// | — | [`group_by(fn)`](#group_by), [`count_by(fn)`](#count_by) | a `dict` from each key, as text, to its elements / their count |
//
// Every sort is **stable**: elements the order cannot tell apart keep their original order — descending too, so
// `rsort()` is not `sort().reverse()`. A key function is called once per element, in order, in the
// [callback forms](#callbacks): `sort_by` and `rsort_by` compute every key before anything is compared; `min_by`,
// `max_by`, `unique_by` and `dedup_by` call it as they go, so an error it raises stops them before the later
// elements are visited. The sorts, `unique_by` and `dedup_by` have
// `_in_place` twins, which change the receiver only once the whole result is known.
//
// ```go
// [1.0, 1, 2].rsort()                                       // => [2, 1.0, 1]
// [{n: "b", v: 2}, {n: "a", v: 2}].sort_by(r => r.v).map(r => r.n)   // => ["b", "a"] — stable
// ["one", "two", "three"].max_by(s => s.len())              // => "three"
// [1, 2, 3, 4].group_by(x => if x % 2 == 0 then "even" else "odd")   // => dict({"even": [2, 4], "odd": [1, 3]})
// ```
//
// ## Literals and construction
//
// ```go
// uniform := [1, 2, 3]
// mixed := [1, "two", 3.0, true] // elements are any type
// ```
//
// An array literal is **constructed**, not constant: its elements are expressions evaluated when execution
// reaches them (`[f(x), i + 1]`), so each evaluation builds a fresh body — which is why an array literal is
// mutable while a `b"..."` / `u"..."` text literal is a shared, immutable constant. See [Constant literals and
// constructed literals](kavun:doc/language#constant-literals-and-constructed-literals).
//
// The free `array(...)` constructor has two forms with two different jobs:
// - **Arity 1**: it decomposes a convertible sequence into elements and wraps any other value as one element.
// An array argument is *not* passed through — a constructor constructs, so `array(a)` is a new, independent,
// mutable array (a shallow copy, exactly `a.copy_shallow()`; `a.copy()` is the deep spelling).
// - **Arity 2**: `array(x, n)` is `n` copies of `x` as one element each and never spreads, whatever `x` is.
//
// ```go
// array()                  // => []
// array(range(1, 4))       // => [1, 2, 3]
// array("abc")             // => ['a', 'b', 'c'] — a string materializes as its runes
// array(5)                 // => [5] — a non-sequence value is one element
// array(-1)                // => [-1]
// array(undefined)         // Error: conversion: cannot convert undefined to array: value is missing
//
// // an array argument is copied, never aliased — and a frozen one comes back writable
// a := [1, 2]
// b := array(a)            // => [1, 2] — a new array
// b[0] = 9                 // b is [9, 2]; a is still [1, 2]
// array(freeze([1, 2]))    // => [1, 2] — mutable again (shallow: frozen ELEMENTS stay frozen)
//
// // the count form: n copies of x, x stays whole
// array("ab", 2)           // => ["ab", "ab"]
// array([1, 2], 2)         // => [[1, 2], [1, 2]] — never spreads
// array(undefined, 3)      // => [undefined, undefined, undefined] — the preallocation spelling
// ```
//
// ### Indexing and slicing
//
// ```go
// a := [10, 20, 30, 40, 50]
// a[0]             // => 10
// a[-1]            // => 50 — negative indices count from the end
// a[1:3]           // => [20, 30]
// a[::-1]          // => [50, 40, 30, 20, 10] — three-part slice with negative step
// a[1:9]           // Error: index_out_of_bounds: (slice) end 9 out of range [-5, 5] for length 5
// a[1:?9]          // => [20, 30, 40, 50] — a soft bound clamps
// a[3:1]           // Error: index_out_of_bounds — bounds against the step's direction
// a[3:?1]          // => [] — the empty slice when a bound is soft
// a[7]             // Error: index_out_of_bounds: (index access) 7 out of range [0, 5]
// a[?7]            // => undefined — the soft read answers a miss with undefined
// a[?-1]           // => 50
// a[true]          // => 20 — a bool is the position 0 / 1
// a[byte(1)]       // => 20 — so is a byte
// a[1.0]           // Error: invalid_index_type — a float is no position, whole or not
// a["1":3]         // Error: invalid_index_type — nor is text: write a[int(s):3]
// a[int("1"):3]    // => [20, 30]
// a['1']           // Error: invalid_index_type
// a[undefined:2]   // => [10, 20] — an undefined bound is an omitted one
// ```
//
// An index, a slice bound and a step are int positions, converted per type only: an `int`, a `byte`, and a `bool` as
// the position 0 / 1. Text, a `float` and a `decimal` raise `invalid_index_type` whatever their value — not every
// text reads as an int, not every float is whole — and so does any other type; the conversion is written
// (`a[int(s)]`), and the hint names it where it keeps the value. A slice
// is strict, as single-element access is: a bound outside `-len … len`, or bounds against the step's direction,
// raise `index_out_of_bounds`; a `?` on a bound makes it soft — clamped, and reversed bounds answer `[]` (see
// [Slices](kavun:doc/language#slices)). Index assignment (`a[0] = 99`) reads its index the same way, mutates in place
// and raises on an immutable array; a slice is a read only.
//
// ### Reading many elements
//
// `a[i, j, …]` answers a new array of the elements at the keys, in key order, each read as `a[i]` reads it. An
// `array` or a `range` among the keys is a list of positions: it contributes its elements, so `a[[i, j]]` is
// `a[i, j]` and `a[1..3]` is `a[1, 2]` — a slice is spelled `a[1:3]`. A `?` makes a key soft, or every key of a
// list (`a[?ks]`): a soft miss answers `undefined` at its position, a strict one raises. See
// [language § Key lists](kavun:doc/language#key-lists-xk1-k2):
//
// ```go
// a := [10, 20, 30, 40, 50]
// a[0, -1]         // => [10, 50]
// a[[4, 0, 4]]     // => [50, 10, 50] — duplicates are read twice
// a[1..3]          // => [20, 30]
// a[0, 3..5]       // => [10, 40, 50]
// a[0, ?9]         // => [10, undefined]
// a[?3..7]         // => [40, 50, undefined, undefined]
// a[0, 9]          // Error: index_out_of_bounds
// a[[0, [1]]]      // Error: invalid_index_type — a list cannot hold a list
// a.(len, first)   // => [<bound-member:array.len/0>, <bound-member:array.first/0+>] — the name form reads members
// ```
//
// ### Writing many elements
//
// `a[i, j, …] = v` writes the positions of `v` into the elements at the keys — the same key list, a list among the
// keys contributing its positions, so `a[ks] = v` and `a[0..2] = v` write too. `v` must have positions (`array`,
// `string`, `bytes`, `runes`, `range`), exactly one per key (else `unpack_count`); each element is written as
// `a[i] = x` writes one, and every position is checked before the first write, so a failing multi-write leaves the
// array as it was. See [language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v):
//
// ```go
// a := [1, 2, 3]
// a[0, 2] = [10, 30]
// a                // => [10, 2, 30]
// a[0..2] = "xy"
// a                // => ['x', 'y', 30]
// a[2, 0] = a[0, 2]
// a                // => [30, 'y', 'x']
// a[0, 9] = [0, 0]  // Error: index_out_of_bounds
// a                // => [30, 'y', 'x'] — untouched
// a[0, 1] = 5      // Error: invalid_unpack_type — one value is never written to every element
// ```
//
// ## Operators
//
// | operator | reading |
// | --- | --- |
// | `a + b` | exactly `concat(b)`: `b` must be an `array`, whose elements are joined; **any other value** raises `invalid_binary_operator` — one element is `push(x)`; an `undefined` or an `error` operand raises too |
// | `x + a` | **not defined** — raises; a left operand that is not an array has no `+` with one |
// | `a * n` | `repeat(n)`: the right operand is a **count**, not an element — an `int`, a `byte`, or a `bool` (0 / 1); a negative count raises `invalid_value`; text, a `float`, a `decimal` (whatever their value) and any other type raise `invalid_binary_operator`. No reflected direction — `n * a` raises |
// | `a - x` | **not defined** — raises `invalid_binary_operator` whatever `x` is (an `undefined` operand raises with its own guidance); removal is [`remove`](#remove) |
// | `x in a` | exactly `contains(x)`: the operand is **one element**, whatever its type (an `array` included), found by `==` — so text never matches a number (`"1" in [1]` is `false`); a function operand raises — an operator operand is always a value |
// | `a[i]` | the element at position `i` (an `int`, a `byte` or a `bool`, negative counting from the end; text, a `float` or a `decimal` raises `invalid_index_type`); a position outside the array raises `index_out_of_bounds`; [`get`](#get) is its member twin |
// | `a[?i]` | the soft read: a position outside the array answers `undefined` (a key that is no position still raises). See [language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname) |
// | `a[i, j, …]`, `a[i,]` | the key list (one key and a comma: a key list of one): an **array** of the elements, each read as `a[i]`; an `array` or a `range` key is a list of positions; `a.get([i, j])` is its member twin. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2) |
// | `a@(i, j, …)` | the subset access: a new **array** of the elements at the keys, in key order — the key list of `a[…]`, a repeated key repeated, a soft miss (`?`) left out; [`pick`](#pick) is its member twin. See [language § Subset access](kavun:doc/language#subset-access-xk1-k2) |
// | `a[i:j]` | a new **array** of the elements from `i` up to `j`, as [`slice`](#slice) reads them; a bound outside `-len … len` raises `index_out_of_bounds`. See [language § Slices](kavun:doc/language#slices) |
// | `a[?i:?j]` | the slice with soft bounds: a `?` bound out of range is clamped, and reversed bounds answer `[]` |
// | `a[i] = v` | replaces the element at `i`, a position that must exist (`index_out_of_bounds`); a frozen array raises `not_assignable` |
// | `a[i, j, …] = v` | the multi-write: `v` must have positions, one per key, written in key order, all or nothing. See [language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v) |
// | `==` / `!=` | deep equality, element by element, through any nesting, each pair by `==` (`[1] == [1.0]` is `true`, `[1] == ["1"]` is `false`); a function element is a slot — it matches any function, uncompared, and nothing else |
// | `<` `>` `<=` `>=` | **not defined** — raises; an array has no total order. `sort()` orders the *elements*, which must be mutually comparable |
//
// A function has no equality ([function](kavun:type/function)), so equality compares an array's data: two
// function elements at one position match without being compared, a function against any other value does not.
//
// ```go
// f := func() { return 1 }
// g := func() { return 2 }
// [1, f] == [1, g]         // => true
// [f] == [1]               // => false
// [[f]] == [[g]]           // => true — at any depth
// ```
//
// `+` joins two arrays, as [`concat`](#concat) does; one element is added with [`push`](#push):
//
// ```go
// [1, 2] + [3, 4]          // => [1, 2, 3, 4]
// [1, 2] + [[3, 4]]        // => [1, 2, [3, 4]] — the array whose one element is [3, 4]
// [1, 2] + 3               // Error: invalid_binary_operator: array + int — hint: + joins two arrays; to add one element, use push
// [1, 2].push(3)           // => [1, 2, 3]
// [1, 2] + "ab"            // Error: invalid_binary_operator — a string is not an array
// [9] + (1..4)             // Error: invalid_binary_operator — nor is a range; see below
// [1, 2] + undefined       // Error: invalid_binary_operator: array + undefined — hint: undefined has no value: test for it with == / !=, or supply a fallback with ??
// [1, 2] + error("x")      // Error: invalid_binary_operator: array + error
// ```
//
// An array on the **right** of a left operand that is not an array has no `+`, and no other operator either:
//
// ```go
// 3 + [1, 2]               // Error: invalid_binary_operator: int + array
// "ab" + [1, 2]            // Error: invalid_binary_operator: string + array
// [1, 2].push_first(3)     // => [3, 1, 2]
// undefined + [1]          // Error: invalid_binary_operator: undefined + array — the universal contracts still come first
// 3 - [1, 2]               // Error: invalid_binary_operator: int - array
// 3 * [1, 2]               // Error: invalid_binary_operator: int * array
// ```
//
// `*` is `repeat`'s operator form — the right operand is a **count**, not an element:
//
// ```go
// [1, 2] * 3               // => [1, 2, 1, 2, 1, 2]
// [1, 2] * 0               // => []
// [1, 2] * true            // => [1, 2] — a bool is the count 0 / 1
// [1, 2] * 2.0             // Error: invalid_binary_operator: array * float — a float is no count, whole or not
// [1, 2] * "2"             // Error: invalid_binary_operator: array * string — nor is text: write a.repeat(int(n))
// [1, 2] * -1              // Error: invalid_value: (*) repeat count must be non-negative
// [1, 2] * [3]             // Error: invalid_binary_operator: array * array — not a count
// 3 * [1, 2]               // Error: invalid_binary_operator: int * array
// ```
//
// There is **no** reflected direction here, unlike `+`: `a * n` reads as "apply `n` to the sequence", while
// `n * a` would read as "apply the sequence to `n`", which has no meaning. Element-wise arithmetic — multiplying
// each element by `n` — is a separate, future operator family (`.+`, `.-`, `.*`, `./`), never plain `*`.
//
// `-` is not defined on an array: what `a - b` removes — one element, every element of `b`, a run — has no one
// reading, so removal is spelled with the member, which states it:
//
// ```go
// [1, 2, 1, 2, 3] - 1                  // Error: invalid_binary_operator: array - int — hint: - is not defined on a collection: use remove
// [1, 2, 1, 2, 3].remove(1)            // => [2, 2, 3] — every equal element
// [[1, 2], 3].remove([1, 2])           // => [3] — an array is one element
// [1, 2, 1, 2, 3].remove([1, 2]...)    // => [3] — several elements are several arguments
// ```
//
// `in` accepts values only, and the operand is one element:
//
// ```go
// 2 in [1, 2, 3]                     // => true
// [2, 3] in [1, 2, 3]                // => false — no element equals [2, 3]
// rows := [[1, 2], [3, 4]]
// [1, 2] in rows                     // => true
// undefined in [undefined, 1]        // => true
// [{a: [1]}] == [{a: [1]}]           // => true — deep equality, through any nesting
// f := func(x) { return true }
// f in [1, 2]    // Error: invalid_value: (in) an operator operand is always a value — hint: to test the elements, use contains_if(f) or any(f)
// ```
//
// `+=` and `*=` are the usual sugar: `a += [3]` joins, `a *= 3` repeats; `a -= x` raises as `a - x` does.
//
// ## Arguments: elements and sequences
//
// One argument is one thing; several things are several arguments; a member never unpacks a collection — the
// caller spreads it (`xs...`). The **verb** fixes whether an argument is an element or a sequence; the
// argument's type never chooses:
//
// | verb | an argument is | an `array` argument |
// | --- | --- | --- |
// | the match members (`contains` / `in`, `contains_only`, `count`, `index`, `index_last`, `keep`, `remove`, `separate`, + `_in_place`), the `trim` set, `replace`'s `old` and `new`, `replace_if`'s `new`, `splice`'s items, `push`, `push_first`, `insert`, the pad fill | **one element**, compared with `==` | one element, like any other value |
// | the sequence members (`concat`, `concat_first`, `+`, `has_prefix`, `has_suffix`, `remove_prefix`, `remove_suffix`, + `_in_place`) | a **sequence** of elements | the sequence; any other value raises (wrap it: `[x]`, or use the element verb `push`) |
//
// ```go
// rows := [[1, 2], [3, 4]]
// rows.contains([1, 2])              // => true — an array is one element
// rows.index([3, 4])                 // => 1
// rows.remove([1, 2])                // => [[3, 4]]
// [1, 2, 3].contains([2, 3])         // => false — no element equals [2, 3]
// [1, 2, 3, 2, 3].remove(2, 3)       // => [1] — several elements are several arguments
// xs := [2, 3]
// [1, 2, 3, 2, 3].remove(xs...)      // => [1] — an array of them is spread at the call
// [1, 2, 3].has_prefix([1, 2])       // => true — a sequence verb takes a run
// rows.has_prefix([[1, 2]])          // => true — the run whose one element is [1, 2]
// [1, 2, 3].has_prefix(1)            // Error: invalid_argument_type — wrap one element: [1]
// [1, 2, 3].contains_if(func(x) { return x > 2 })   // => true — a test
// [1, 2, 3].contains(func(x) { return x > 2 })      // Error: invalid_argument_type — the test form is contains_if
// ```
//
// A function is never a value to match: the value forms (`contains`, `count`, `index`, `keep`, `remove`,
// `separate`, the `trim` set, …, and `replace`'s `old`) raise on one, naming the test form that takes it
// (`contains_if`, `count_if`, `index_if`, `keep_if`, `remove_if`, `separate_if`, `trim_if`, `replace_if`, …). The
// test forms take exactly one test, which gets the element, or `(index, element)` when it does not accept one
// argument ([callbacks](#callbacks)); `first_if` / `last_if` answer the element that passes, `take_while` /
// `drop_while` split at the first that fails, and the quantifiers `any`, `all`, `none` take only a test. A function
// can still be an element that is added: `push(f)`, `replace(x, f)`, `replace_if(f, g)`, a pad fill, a `splice`
// item.
//
// Several arguments are a **set**: "equals the argument" becomes "is in the set", and an array argument sits in
// the set beside a scalar one like any other element:
//
// ```go
// [1, 2, 3].contains(4, 2)           // => true — any of the set
// [1, 2, 1, 3].count(1, 3)           // => 3
// [1, 2].contains(9, [2])            // => false — neither 9 nor [2] is an element
// ```
//
// The add side has one verb per role: `push` / `push_first` add **elements** (an array argument is one element),
// `concat` / `concat_first` and `+` join **sequences** (every argument an `array`). A `range`, a `string`, a
// `runes`, a `bytes` is not an array: it is one element to `push`, and its elements join only once the call site
// spells the array:
//
// ```go
// [9].push(1..4)                // => [9, range(1, 4)]
// [9] + (1..4).array()          // => [9, 1, 2, 3]
// [9].concat(1..4)              // Error: invalid_argument_type — a range is not an array
// [1].push("ab")                // => [1, "ab"]
// [1] + "ab".array()            // => [1, 'a', 'b']
// [1].push([2, 3])              // => [1, [2, 3]]
// [1].concat([2, 3])            // => [1, 2, 3]
// ```
//
// Two reasons the conversion is spelled, and they will still hold when the language grows typed vectors (`ints`,
// `floats`, …):
//
// - `string` and `runes` hold the *same* text and are interchangeable everywhere (see [runes](kavun:type/runes)),
// so neither can join as elements while the other stays one.
// - a `range` that quietly became an `array` would answer an `array` today and an `ints` tomorrow, silently, in a
// script that named neither. `.array()` puts the target where a reader — and a migration — can find it.
//
// The anchored members match the **longest** run of the set, and the empty run is anchored everywhere:
//
// ```go
// [1, 2, 3].remove_prefix([1], [1, 2])   // => [3] — the longest wins
// [1, 2].has_prefix([])                  // => true
// ```
//
// ## Contextual defaults
//
// Two arguments have a default, and both are `undefined`: the set of `trim`/`trim_start`/`trim_end` (and their
// `_in_place` twins) and the fill of `pad_start`/`pad_end`. `0`, `false`, `""` and empty containers are data — a
// script that means to trim them names them. Every other member of the match family requires its argument:
// `count()`, `keep()`, `index()` raise; a test is spelled with the `_if` form. (Optional arguments outside the
// match family — `join([sep])`, `first([default])`, … — are not defaults of this kind.)
//
// ```go
// [undefined, 0, 5, 0, undefined].trim()   // => [0, 5, 0] — zeros are data
// [0, 5, 0].trim(0)                        // => [5]
// [1].pad_end(3)                           // => [1, undefined, undefined]
// [1, 0, undefined, "", 2].keep_if(is_true)   // => [1, 2]
// ```
//
// ## Copies, freezing, rendering, truthiness
//
// ```go
// a := [[1]]
// b := a.copy()
// b[0][0] = 9            // a is still [[1]]
// c := a.copy_shallow()
// c[0][0] = 7            // a is now [[7]] — nested values shared
//
// d := [1]
// f := d.freeze()
// d[0] = 9               // d is [9]; f stays [1]
// is_immutable(f)        // => true
//
// [0].is_true()          // => true — non-empty, even if every element is false
// ```
//
// The free forms `len(x)`, `copy(x)`, `freeze(x)`, `format(x)`, `is_true(x)` are the same operations by another
// spelling.
//
// ## In-place twins
//
// Every mutating member is the `_in_place` twin of a non-mutating one with the same arguments and readings.
//
// A twin mutates the shared body — the change is visible through every alias, no reassignment needed — and
// returns the receiver, so twins chain and `y = x.m(args)` leaves the same content in `x` as `x.m_in_place(args)`.
// On a frozen receiver every twin raises kind `not_mutable`:
//
// ```go
// a := [1]
// b := a                       // b shares a's body
// a.concat_in_place([2, 3])
// b                            // => [1, 2, 3] — no reassignment needed
//
// [1].freeze().concat_in_place([2])   // Error: not_mutable: (concat_in_place) type immutable-array is immutable
// ```
//
// A view ([`slice_view`](#slice_view), a [`chunk_view`](#chunk_view) chunk) is a window of fixed position and length
// onto its source. A twin that **can** change the length raises kind `not_resizable` on a view — decided by member,
// even when this call would keep the length (`pad_end_in_place(0)`); a frozen view raises `not_mutable` first. The
// twins that keep the length — `sort_in_place`, `rsort_in_place`, `sort_by_in_place`, `rsort_by_in_place`,
// `sort_with_in_place`, `reverse_in_place`, `shuffle_in_place`, `replace_in_place`, `replace_if_in_place` — write
// through the view into its source. `array(v)` materializes a view, and the copy takes every twin:
//
// ```go
// a := [3, 1, 2, 0]
// v := a.slice_view(0, 3)
// v.sort_in_place()
// a                            // => [1, 2, 3, 0] — through the view
// v.push_in_place(4)           // Error: not_resizable: (push_in_place) a view has a fixed length
// v.pad_end_in_place(0)        // Error: not_resizable — by member, whatever this call would do
// w := array(v)
// w.push_in_place(4)           // => [1, 2, 3, 4] — a new array; a keeps its length
// ```
//
// While its views are in use the source keeps its length too: that is a documented contract, not checked — after
// a length change of the source its views are unspecified. See [container semantics](kavun:doc/container_semantics#views).
//
// ## Callbacks
//
// A member that takes a function — the test forms of the match members (`keep_if`, `any`, …), the key functions of
// the order members (`sort_by`, `group_by`, …), `map`, `flat_map`, `for_each`, `reduce` — calls it in the **fewest form it accepts**, read from the callable's arity and whether it
// is variadic, never from what kind of callable it is:
//
// - a per-element callback gets the element when it accepts one argument, else `(index, element)`; anything else
// raises;
// - a `reduce` callback gets `(acc, element)` when it accepts two arguments, else `(acc, index, element)`; anything
// else raises;
// - a [`sort_with`](#sort_with) comparator gets `(a, b)` and must accept two arguments; anything else raises.
//
// So `func(x, ...rest)` and `func(...args)` get the element, and a builtin or a bound member is a callback like any
// other (`min` and `"abc".contains` accept one argument). A lambda is the one way to call a callable in another form —
// choose the form, reorder, fix or drop arguments:
//
// ```go
// [5, 6].map(func(i, x) { return i })             // => [0, 1] — accepts two, not one
// [5, 6].map(func(x, ...rest) { return x * 2 })   // => [10, 12] — accepts one: the element
// [[3, 1], [2]].map(min)                          // => [1, 2] — min of one argument: its smallest element
// ["a", "z"].keep_if("abc".contains)              // => ["a"]
// [5, 6].map((i, x) => [x, i])                    // => [[5, 0], [6, 1]] — a lambda picks the form and the order
// [1, 2].reduce(0, max)                           // => 2
// ```
//
// A callback must not change the receiver of the member calling it — no element written, added, removed or
// reordered, by any path. One that does breaks the contract: the answer is unspecified, and after an `_in_place`
// twin so is the receiver's state; nothing checks it. Side effects anywhere else are the callback's own business
// ([P-31](kavun:doc/design_principles#p-31-a-callback-leaves-its-members-receiver-alone)). An `_in_place` twin
// checks its call before its first write, so a refused call changes nothing; a raise from inside the pass (a
// callback, key or comparator that raises, elements that cannot be compared) leaves the receiver in an unspecified
// state ([P-15](kavun:doc/design_principles#p-15-non-mutating-by-default-_in_place-mutates-the-body)).
//
// ## Destructuring
//
// An array destructures by position: the target count is exact, `?name` is a soft position and `...name` binds the
// rest (see [language.md § Destructuring assignment](kavun:doc/language#destructuring-assignment)):
//
// ```go
// a, b := [1, 2]
// a                               // => 1
// first, ?second := [1]
// second                          // => undefined
// head, _, ...tail := [1, 2, 3, 4, 5]
// head                            // => 1
// tail                            // => [3, 4, 5]
// v := [1, 2, 3]
// x, y := v                       // Error: unpack_count
// ```
//
//kavun:type array

var TypeArray = ValueTypeDescr{
	Name:         MutabilityNameHook(arrayTypeName, immutableArrayTypeName),                     // PURE by contract
	String:       arrayTypeString,                                                               // PURE by contract
	Format:       arrayTypeFormat,                                                               // PURE by contract
	Interface:    arrayTypeInterface,                                                            // PURE by contract
	EncodeJSON:   arrayTypeEncodeJSON,                                                           // PURE by contract
	EncodeBinary: arrayTypeEncodeBinary,                                                         // PURE by contract
	DecodeBinary: arrayTypeDecodeBinary,                                                         // IMPURE by contract (mutates target)
	IsTrue:       func(v Value) (bool, error) { return len((*Array)(v.Ptr).Elements) > 0, nil }, // PURE by contract
	IsIterable:   ConstHook(true),                                                               // PURE by contract
	Iterator:     arrayTypeIterator,                                                             // PURE by contract (constructs fresh iterator)
	Equal:        arrayTypeEqual,                                                                // PURE by contract
	BinaryOp:     arrayTypeBinaryOp,                                                             // PURE by contract
	Copy:         arrayTypeCopy,                                                                 // PURE by contract
	Len:          func(v Value) int64 { return int64(len((*Array)(v.Ptr).Elements)) },           // PURE by contract
	Contains:     arrayTypeContains,                                                             // PURE by contract
	Append:       arrayTypeAppend,                                                               // MUTATE-DEPENDENT by contract (see ValueTypeDescr.Append)
	Slice:        arrayTypeSlice,                                                                // PURE by contract
	SliceStep:    arrayTypeSliceStep,                                                            // PURE by contract

	AccessIndex:         arrayTypeAccessIndex,     // PURE by contract
	AccessIndexMany:     arrayTypeAccessIndexMany, // PURE by contract
	Gather:              arrayTypeGather,          // PURE by contract
	Positional:          true,
	AccessNamedProperty: PropertyByLookup,         // PURE by contract
	AssignIndex:         arrayTypeAssignIndex,     // IMPURE by contract
	AssignIndexMany:     arrayTypeAssignIndexMany, // IMPURE by contract

	AsBool: func(v Value) (bool, bool) { return len((*Array)(v.Ptr).Elements) > 0, true }, // PURE by contract
	// No AsString hook: an array has no canonical text (its element-wise conversion is a transcoding
	// constructor, not a render), so a dict key, a join element, or any implicit to-string consumer raises
	// instead of silently keying/rendering the transcode. The explicit conversions stay: .string(), string(a).
	AsRunes: arrayTypeAsRunes,                                                        // PURE by contract
	AsBytes: arrayTypeAsBytes,                                                        // PURE by contract
	AsArray: func(v Value) ([]Value, bool) { return (*Array)(v.Ptr).Elements, true }, // PURE by contract

	// _in_place are the mutating methods; every other method, including concat/splice, is pure. Higher-order methods
	// (keep/map/reduce/for_each/all/any/find/count) are pure in isolation — impurity can only enter via a
	// function-valued argument.

	Methods: arrayMethods,
}

func arrayTypeString(v Value) string {
	return renderText(v)
}

// arrayRender appends the array's render at nesting level depth (renderer.render): its elements one level deeper.
func arrayRender(r *renderer, v Value, depth int) error {
	elems := (*Array)(v.Ptr).Elements
	if err := r.walk.visit(len(elems)); err != nil {
		return err
	}
	if err := r.write("["); err != nil {
		return err
	}
	for i, e := range elems {
		if i > 0 {
			if err := r.write(", "); err != nil {
				return err
			}
		}
		if err := r.render(e, depth+1); err != nil {
			return err
		}
	}
	return r.write("]")
}

func arrayTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(v.TypeName(), sp, fspec.AlignLeft), nil
	}
	if sp.Verb != 'v' {
		if err := format.ValidateContainerSpec(arrayTypeName, sp); err != nil {
			return "", err
		}
	}
	s, err := Render(nil, v, "format")
	if err != nil || sp.Verb == 'v' {
		return s, err
	}
	return fspec.ApplyGenerics(s, sp, fspec.AlignLeft), nil
}

func arrayTypeInterface(v Value) any {
	return interfaceAt(v, 0)
}

func arrayTypeEncodeJSON(v Value) ([]byte, error) {
	return arrayEncodeJSON(jsonWalk(), v, 0)
}

// arrayEncodeJSON is the array's JSON at nesting level depth (encodeJSONAt): its elements one level deeper.
func arrayEncodeJSON(w *valueWalk, v Value, depth int) ([]byte, error) {
	o := (*Array)(v.Ptr)
	if err := w.visit(len(o.Elements)); err != nil {
		return nil, err
	}
	var b []byte
	b = append(b, '[')
	len1 := len(o.Elements) - 1
	for idx, elem := range o.Elements {
		eb, err := encodeJSONAt(w, elem, depth+1)
		if err != nil {
			return nil, jsonPathPrefix(fmt.Sprintf("[%d]", idx), err)
		}
		b = append(b, eb...)
		if idx < len1 {
			b = append(b, ',')
		}
	}
	b = append(b, ']')
	return b, nil
}

func arrayTypeEncodeBinary(v Value) ([]byte, error) {
	return arrayEncodeBinary(v, 0)
}

// arrayEncodeBinary is the array's binary body at nesting level depth (encodeBinaryAt): its elements one level
// deeper.
func arrayEncodeBinary(v Value, depth int) ([]byte, error) {
	o := (*Array)(v.Ptr)

	b := binary.AppendUint64(nil, uint64(len(o.Elements)))
	for i, elem := range o.Elements {
		eb, err := encodeBinaryAt(elem, depth+1)
		if err != nil {
			if isFatalError(err) {
				return nil, err
			}
			return nil, fmt.Errorf("array element at index %d: %w", i, err)
		}
		b = binary.AppendBytes(b, eb)
	}

	return b, nil
}

func arrayTypeDecodeBinary(v *Value, data []byte) error {
	offset := 0
	count, err := binary.ReadUint64(data, &offset, "array (elements count)")
	if err != nil {
		return err
	}

	arr := make([]Value, int(count))
	for i := range arr {
		eb, err := binary.ReadBytes(data, &offset, fmt.Sprintf("array element at index %d", i))
		if err != nil {
			return err
		}
		if err := arr[i].DecodeBinary(eb); err != nil {
			return fmt.Errorf("array element at index %d: %w", i, err)
		}
	}
	if offset != len(data) {
		return fmt.Errorf("array: trailing %d bytes", len(data)-offset)
	}

	*v = NewArrayValue(arr, v.Immutable)
	return nil
}

// PURE: constructs a fresh iterator. Iterator advancement is a separate hook. See docs/purity.md.
func arrayTypeIterator(vm VM, v Value) (Value, error) {
	it := NewArrayIteratorValue((*Array)(v.Ptr).Elements)
	(*ArrayIterator)(it.Ptr).src = (*Array)(v.Ptr)
	return it, nil
}

func arrayTypeEqual(v Value, other Value, final bool) bool {
	switch other.Type {
	case value.Array:
		return equalHook(v, other)
	}

	// default to false if final
	if final {
		return false
	}

	// delegate
	return ValueTypes[other.Type].Equal(other, v, true)
}

// PURE by contract.
func arrayTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		// the left operand had no reading for an array and handed the operation over. An array answers
		// none: `+` joins two arrays, and an array on the left answers that itself
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}

	// the universal contracts outrank every reading: an undefined or an error operand raises through every
	// operator, each through its own hook
	if other.Type == value.Undefined || other.Type == value.Error {
		return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
	}

	l := (*Array)(v.Ptr)
	switch op {
	case tokens.Add:
		// exactly concat's reading on one operand: a sequence — another array — whose elements are
		// joined; anything else raises, naming the element verb
		if other.Type != value.Array {
			return Undefined, operatorRefusal(op, v, other, "+ joins two arrays; to add one element, use push")
		}
		r := (*Array)(other.Ptr).Elements
		if err := Charge(vm, op.String(), ArrayFootprint(len(l.Elements)+len(r))); err != nil {
			return Undefined, err
		}
		t := make([]Value, 0, len(l.Elements)+len(r))
		t = append(t, l.Elements...)
		t = append(t, r...)
		return NewArrayValue(t, false), nil

	case tokens.Mul:
		// exactly repeat's reading: the right operand is a COUNT, not an element — a sequence
		// times a number is that sequence n times over. There is no reflected direction:
		// `seq * n` reads as "apply n to the sequence", `n * seq` has no such reading
		if n, isCount, err := SeqRepeatOperand(v, other); isCount {
			if err != nil {
				return Undefined, err
			}
			src := l.Elements
			sl := len(src)
			total, terr := seq.RepeatTotal(op.String(), n, sl)
			if terr != nil {
				return Undefined, terr
			}
			if err := Charge(vm, op.String(), ArrayFootprint(total)); err != nil {
				return Undefined, err
			}
			t := make([]Value, total)
			// step by the receiver's length, never by the count (see the member form)
			for i := 0; i < total; i += sl {
				copy(t[i:], src)
			}
			return NewArrayValue(t, false), nil
		}

	case tokens.Sub:
		// not defined on a collection: removal is the member remove
		return Undefined, collectionSubRefusal(v, other)
	}

	if other.Type != value.Array {
		return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
	}
	return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), other.TypeName())
}

// deep=true recursively copies every element (today's copy() semantics); deep=false only clones the top-level
// slice header, leaving nested containers sharing the source (copy_shallow()).
func arrayTypeCopy(vm VM, v Value, deep bool) (Value, error) {
	if deep {
		return copyDeep(vm, v)
	}
	o := (*Array)(v.Ptr)
	if err := Charge(vm, "copy", ArrayFootprint(len(o.Elements))); err != nil {
		return Undefined, err
	}
	c := make([]Value, len(o.Elements))
	copy(c, o.Elements)
	return NewArrayValue(c, false), nil
}

// arrayCopyDeep is the array's deep copy at nesting level depth (copier.copy): the top level charged to the copy's
// cumulative size, its elements copied one level deeper.
func arrayCopyDeep(cp *copier, v Value, depth int) (Value, error) {
	o := (*Array)(v.Ptr)
	if err := cp.walk.visit(len(o.Elements)); err != nil {
		return Undefined, err
	}
	if err := cp.grow(ArrayFootprint(len(o.Elements))); err != nil {
		return Undefined, err
	}
	c := make([]Value, len(o.Elements))
	for i, e := range o.Elements {
		t, err := cp.copy(e, depth+1)
		if err != nil {
			return Undefined, err
		}
		c[i] = t
	}
	return NewArrayValue(c, false), nil
}

// PURE by contract
func arrayTypeAccessIndex(v Value, index Value) (Value, bool, error) {
	elems := (*Array)(v.Ptr).Elements
	i, ok, err := readIndex(index, int64(len(elems)))
	if !ok {
		return Undefined, false, err
	}
	return elems[i], true, nil
}

// PURE by contract — x@(k1, …, kn): a new array of the kept elements, in key order
func arrayTypeGather(vm VM, _ Value, _ []Value, vals []Value, kept []bool) (Value, error) {
	if err := Charge(vm, "subset", ArrayFootprint(keptCount(kept))); err != nil {
		return Undefined, err
	}
	return NewArrayValue(keptValues(vals, kept), false), nil
}

// PURE by contract — x[k1, …, kn]: the elements at the keys, read as arrayTypeAccessIndex reads one
func arrayTypeAccessIndexMany(v Value, keys []Value, vals []Value, found []bool) (int, error) {
	elems := (*Array)(v.Ptr).Elements
	missed := 0
	for i, k := range keys {
		j, ok, err := readIndex(k, int64(len(elems)))
		if err != nil {
			return missed, err
		}
		if !ok {
			vals[i], found[i] = Undefined, false
			missed++
			continue
		}
		vals[i], found[i] = elems[j], true
	}
	return missed, nil
}

// IMPURE by contract: writes into the receiver. Not folded by the optimizer. See docs/purity.md.
func arrayTypeAssignIndex(v Value, index Value, r Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	elems := (*Array)(v.Ptr).Elements
	i, err := resolveIndex("index assign", index, len(elems))
	if err != nil {
		return err
	}
	elems[i] = r
	return nil
}

// IMPURE by contract — x[k1, …, kn] = v: every index resolved before the first write, so a failing multi-write
// leaves the array as it was; a repeated index is written in order.
func arrayTypeAssignIndexMany(v Value, keys []Value, vals []Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	elems := (*Array)(v.Ptr).Elements
	at := make([]int, len(keys))
	for i, k := range keys {
		j, err := resolveIndex("index assign", k, len(elems))
		if err != nil {
			return err
		}
		at[i] = j
	}
	for i, j := range at {
		elems[j] = vals[i]
	}
	return nil
}

// PURE by contract. a[i:j] always answers an independently-owned copy; sharing is slice_view's job.
func arrayTypeSlice(vm VM, v Value, s Value, e Value, soft SliceSoft) (Value, error) {
	elems := (*Array)(v.Ptr).Elements
	si, ei, err := ResolveSliceBounds("slice", s, e, soft, len(elems))
	if err != nil {
		return Undefined, err
	}
	if err := Charge(vm, "slice", ArrayFootprint(ei-si)); err != nil {
		return Undefined, err
	}
	out := make([]Value, ei-si)
	copy(out, elems[si:ei])
	return NewArrayValue(out, false), nil
}

// arrayPieces answers the pieces cut / cut_exact name by their ends (readCutWidths), in an array: each a new,
// mutable array holding its span of elems shallowly, as the strict slice of that span answers it.
func arrayPieces(vm VM, name string, elems []Value, ends []int) (Value, error) {
	// the outer array, a body per piece, and the pieces' elements: the span the last end closes
	size := ArrayFootprint(len(ends)) + int64(len(ends))*ArrayHeaderSize
	if len(ends) > 0 {
		size += int64(ends[len(ends)-1]) * ValueSize
	}
	if err := Charge(vm, name, size); err != nil {
		return Undefined, err
	}
	pieces := make([]Value, len(ends))
	at := 0
	for i, e := range ends {
		out := make([]Value, e-at)
		copy(out, elems[at:e])
		pieces[i] = NewArrayValue(out, false)
		at = e
	}
	return NewArrayValue(pieces, false), nil
}

// PURE by contract
func arrayTypeSliceStep(vm VM, v Value, s Value, e Value, step Value, soft SliceSoft) (Value, error) {
	elems := (*Array)(v.Ptr).Elements
	start, end, st, err := ResolveSliceStep(s, e, step, soft, len(elems))
	if err != nil {
		return Undefined, err
	}
	n := sliceStepCount(start, end, st)
	if err := Charge(vm, "slice", ArrayFootprint(n)); err != nil {
		return Undefined, err
	}
	out := make([]Value, 0, n)
	if st > 0 {
		for i := start; i < end; i += st {
			out = append(out, elems[i])
		}
	} else {
		for i := start; i > end; i += st {
			out = append(out, elems[i])
		}
	}
	return NewArrayValue(out, false), nil
}

// ---------------------------------------------------------------------------
// The match members, value form: contains / contains_only / count / keep / remove (+ _in_place).
//
// Every member takes at least one argument (the dispatcher refuses none). Every argument is ONE ELEMENT, compared
// with == — an array argument included (an array can hold arrays): a member never unpacks a collection, the
// caller spreads it (xs...). Several arguments form a set of elements.
//
// A function is never a value to match: it raises at the argument, naming the test form (the _if family, below).
// ---------------------------------------------------------------------------

// arrayReadElements reads a value form's arguments as a set of elements; test names its test form, for the
// refusal of a function, and params the declared parameters the arguments bind (seq.ArgName: x, more; set), which
// the refusal names.
func arrayReadElements(name, test string, args []Value, params ...string) ([]Value, error) {
	for i, a := range args {
		if IsFunctionValue(a) {
			return nil, functionAsValueError(name, seq.ArgName(i, params...), matchValueKind, test, a)
		}
	}
	return args, nil
}

// arrayInSet reports whether the element e equals one of the set (EqualChecked: two containers nested past
// MaxNestingDepth raise the fatal NestingError).
func arrayInSet(vm VM, e Value, set []Value) (bool, error) {
	for _, x := range set {
		if eq, err := equalAt(vm, equalityOp, e, x, 0); eq || err != nil {
			return eq, err
		}
	}
	return false, nil
}

// equalityOp names the element comparisons of the array members in the nesting bound's error (NestingError).
const equalityOp = "equality"

// arrayFiltered answers the elements that are in the set (want true: keep's) or not (want false: remove's), in
// order. Shared by keep and remove (their _in_place twins compact: arrayCompactFiltered); name is the member called
// and test its test form, for the errors.
func arrayFiltered(vm VM, name, test string, v Value, args []Value, want bool) ([]Value, error) {
	set, err := arrayReadElements(name, test, args, "x", "more")
	if err != nil {
		return nil, err
	}
	elems := (*Array)(v.Ptr).Elements
	if err := Charge(vm, name, ArrayFootprint(len(elems))); err != nil { // the result's capacity: every element
		return nil, err
	}
	out := make([]Value, 0, len(elems))
	for _, e := range elems {
		in, err := arrayInSet(vm, e, set)
		if err != nil {
			return nil, err
		}
		if in == want {
			out = append(out, e)
		}
	}
	return out, nil
}

// arrayCompactFiltered is the body of keep_in_place (want true) and remove_in_place (want false): arrayFiltered's
// answer, compacted into the receiver's own storage. Every verdict is decided before the first write (an argument
// may be the receiver itself, or hold it).
func arrayCompactFiltered(vm VM, name, test string, v Value, args []Value, want bool) error {
	set, err := arrayReadElements(name, test, args, "x", "more")
	if err != nil {
		return err
	}
	o := (*Array)(v.Ptr)
	elems := o.Elements
	var buf seq.BitsBuf
	keep := seq.MakeBits(len(elems), &buf)
	for i, e := range elems {
		in, err := arrayInSet(vm, e, set)
		if err != nil {
			return err
		}
		if in == want {
			keep.Set(i)
		}
	}
	arrayTruncate(o, elems, seq.Compact(elems, keep))
	return nil
}

// arraySpliceInto is the write of splice_in_place, once every argument is read: elems[start:end] replaced by items
// in the receiver's own storage when the result fits its capacity — the tail moved (copy is overlap-safe), the
// items copied in, the slots a shrink vacates cleared — and otherwise in one new backing array grown as append
// grows it. When the result fits, items that share the receiver's storage are copied first, so that moving the
// tail cannot change them; a new backing array leaves the old one intact, so the items need no copy there.
func arraySpliceInto(vm VM, name string, o *Array, start, end int, items []Value) error {
	elems := o.Elements
	n := len(elems) - (end - start) + len(items)
	if err := chargeGrowth(vm, name, elems, n-len(elems), ValueSize); err != nil {
		return err
	}
	if n > cap(elems) {
		out := slices.Grow(elems[:start], n-start)[:n]
		copy(out[start:], items)
		copy(out[start+len(items):], elems[end:])
		o.Set(out)
		return nil
	}
	if seq.Overlaps(items, elems) { // the in-place moves below would overwrite items read from the receiver
		items = slices.Clone(items)
	}
	out := elems[:n]
	copy(out[start+len(items):], elems[end:])
	copy(out[start:], items)
	if n < len(elems) {
		clear(elems[n:])
	}
	o.Set(out)
	return nil
}

// arrayTruncate installs the first n elements of elems — the receiver's storage as a compaction twin captured it
// at entry, its kept elements moved to the front — as the receiver's body, and clears the vacated slots so that
// the collector can free what they held.
func arrayTruncate(o *Array, elems []Value, n int) {
	clear(elems[n:])
	o.Set(elems[:n])
}

// ---------------------------------------------------------------------------
// The match members, test form: keep_if / remove_if (+ _in_place) / count_if / contains_if / contains_only_if /
// index_if / index_last_if / first_if / last_if / separate_if / replace_if (+ _in_place) / trim_if, trim_start_if,
// trim_end_if (+ _in_place), the quantifiers any / all / none, and the pair take_while / drop_while. The test is
// f/1(element) or f/2(index, element) (readElemCallback); anything else raises as map's argument does.
// ---------------------------------------------------------------------------

// arrayFilteredIf answers the elements whose test result is want, in order: keep_if's (want true) and
// remove_if's (want false) (their _in_place twins compact: arrayCompactFilteredIf); name is the member called, for
// the errors.
func arrayFilteredIf(vm VM, name string, v Value, args []Value, want bool) ([]Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, err
	}
	elems := (*Array)(v.Ptr).Elements
	if err := Charge(vm, name, ArrayFootprint(len(elems))); err != nil { // the result's capacity: every element
		return nil, err
	}
	out := make([]Value, 0, len(elems))
	for i, e := range elems {
		hit, err := cb.Test(i, e)
		if err != nil {
			return nil, err
		}
		if hit == want {
			out = append(out, e)
		}
	}
	return out, nil
}

// arrayCompactFilteredIf is the body of keep_if_in_place (want true) and remove_if_in_place (want false):
// arrayFilteredIf's answer, compacted into the receiver's own storage. The test runs on every element, in order,
// before the first write, so a test that raises leaves the receiver untouched; the pass reads the elements
// captured at entry (P-31: a test that changes the receiver leaves the result unspecified, never a panic).
func arrayCompactFilteredIf(vm VM, name string, v Value, args []Value, want bool) error {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return err
	}
	o := (*Array)(v.Ptr)
	elems := o.Elements
	var buf seq.BitsBuf
	keep := seq.MakeBits(len(elems), &buf)
	for i, e := range elems {
		hit, err := cb.Test(i, e)
		if err != nil {
			return err
		}
		if hit == want {
			keep.Set(i)
		}
	}
	arrayTruncate(o, elems, seq.Compact(elems, keep))
	return nil
}

// arraySomeIf reports whether some element passes the test: the body of any, contains_if and (negated) none.
func arraySomeIf(vm VM, name string, v Value, args []Value) (bool, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return false, err
	}
	for i, e := range (*Array)(v.Ptr).Elements {
		hit, err := cb.Test(i, e)
		if err != nil || hit {
			return hit, err
		}
	}
	return false, nil
}

// arrayEveryIf reports whether every element passes the test (true on an empty array): the body of all and
// contains_only_if.
func arrayEveryIf(vm VM, name string, v Value, args []Value) (bool, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return false, err
	}
	for i, e := range (*Array)(v.Ptr).Elements {
		hit, err := cb.Test(i, e)
		if err != nil || !hit {
			return false, err
		}
	}
	return true, nil
}

// arrayLocateIf is the body of index_if and index_last_if: the position of the first / last element passing the
// test; a miss raises not_found unless the trailing default is given.
func arrayLocateIf(vm VM, name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	idx := -1
	for i, e := range (*Array)(v.Ptr).Elements {
		hit, err := cb.Test(i, e)
		if err != nil {
			return Undefined, err
		}
		if hit {
			idx = i
			if !last {
				break
			}
		}
	}
	return locatorAnswer(name, idx, args[1:])
}

// arrayFindIf is the body of first_if and last_if: the first / last element passing the test (last_if walks from
// the end); a miss — nothing passes, or the array is empty — raises unless the trailing default is given.
func arrayFindIf(vm VM, name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	elems := (*Array)(v.Ptr).Elements
	for k := range elems {
		i := k
		if last {
			i = len(elems) - 1 - k
		}
		hit, err := cb.Test(i, elems[i])
		if err != nil {
			return Undefined, err
		}
		if hit {
			return elems[i], nil
		}
	}
	return noPassResult(name, args[1:])
}

// arrayPassingEnds answers the bounds [lo, hi) of the receiver without its leading (start) and/or trailing (end)
// run of elements that pass the test: the body of trim_if / trim_start_if / trim_end_if (+ _in_place), take_while
// (elements[:lo]) and drop_while (elements[lo:]). The test gets each element's position in the receiver, the
// trailing run's included; the trailing run is read from the end and stops at the leading one.
func arrayPassingEnds(vm VM, name string, v Value, args []Value, start, end bool) ([]Value, int, int, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, 0, 0, err
	}
	elems := (*Array)(v.Ptr).Elements
	lo, hi := 0, len(elems)
	if start {
		for lo < hi {
			hit, err := cb.Test(lo, elems[lo])
			if err != nil {
				return nil, 0, 0, err
			}
			if !hit {
				break
			}
			lo++
		}
	}
	if end {
		for hi > lo {
			hit, err := cb.Test(hi-1, elems[hi-1])
			if err != nil {
				return nil, 0, 0, err
			}
			if !hit {
				break
			}
			hi--
		}
	}
	return elems, lo, hi, nil
}

// arraySeparated answers the two piles of separate: the elements equal to one of the arguments, and the rest, each
// in order — exactly keep's and remove's answers, in one pass. name is the member called, for the errors.
func arraySeparated(vm VM, name string, v Value, args []Value) (Value, error) {
	set, err := arrayReadElements(name, "separate_if", args, "x", "more")
	if err != nil {
		return Undefined, err
	}
	elems := (*Array)(v.Ptr).Elements
	if err := Charge(vm, name, arraySeparatedSize(len(elems))); err != nil {
		return Undefined, err
	}
	in, out := make([]Value, 0, len(elems)), make([]Value, 0, len(elems))
	for _, e := range elems {
		hit, err := arrayInSet(vm, e, set)
		if err != nil {
			return Undefined, err
		}
		if hit {
			in = append(in, e)
		} else {
			out = append(out, e)
		}
	}
	return NewArrayValue([]Value{NewArrayValue(in, false), NewArrayValue(out, false)}, false), nil
}

// arraySeparatedIf answers the two piles of separate_if: the elements that pass the test, and the rest, each in
// order — exactly keep_if's and remove_if's answers, in one pass with one call per element.
func arraySeparatedIf(vm VM, name string, v Value, args []Value) (Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	elems := (*Array)(v.Ptr).Elements
	if err := Charge(vm, name, arraySeparatedSize(len(elems))); err != nil {
		return Undefined, err
	}
	in, out := make([]Value, 0, len(elems)), make([]Value, 0, len(elems))
	for i, e := range elems {
		hit, err := cb.Test(i, e)
		if err != nil {
			return Undefined, err
		}
		if hit {
			in = append(in, e)
		} else {
			out = append(out, e)
		}
	}
	return NewArrayValue([]Value{NewArrayValue(in, false), NewArrayValue(out, false)}, false), nil
}

// arraySeparatedSize is what separate / separate_if make for n elements: two piles, each with room for every
// element, and the pair holding them.
func arraySeparatedSize(n int) int64 {
	return 2*ArrayFootprint(n) + ArrayFootprint(2)
}

// arrayReplacedIf answers the receiver with every element that passes the test (args[0]) replaced by new
// (args[1]), one element whatever its type; the body of replace_if (its twin writes in place:
// arrayWriteReplacedIf).
func arrayReplacedIf(vm VM, name string, v Value, args []Value) ([]Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return nil, err
	}
	repl := args[1]
	elems := (*Array)(v.Ptr).Elements
	if err := Charge(vm, name, ArrayFootprint(len(elems))); err != nil {
		return nil, err
	}
	out := make([]Value, len(elems))
	for i, e := range elems {
		hit, err := cb.Test(i, e)
		if err != nil {
			return nil, err
		}
		if hit {
			out[i] = repl
		} else {
			out[i] = e
		}
	}
	return out, nil
}

// arrayWriteReplacedIf is the body of replace_if_in_place: arrayReplacedIf's answer, written element for element
// into the receiver's own storage — a view writes through into its source. The test runs on every element, in
// order, before the first write, so a test that raises leaves the receiver untouched; the pass reads the elements
// captured at entry (P-31).
func arrayWriteReplacedIf(vm VM, name string, v Value, args []Value) error {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return err
	}
	repl := args[1]
	elems := (*Array)(v.Ptr).Elements
	var buf seq.BitsBuf
	hits := seq.MakeBits(len(elems), &buf)
	for i, e := range elems {
		hit, err := cb.Test(i, e)
		if err != nil {
			return err
		}
		if hit {
			hits.Set(i)
		}
	}
	for i := range elems {
		if hits.Has(i) {
			elems[i] = repl
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// The locators: index(x[, default]) / index_last(x[, default]) — the position of the first / last element equal to
// x, which is one element whatever its type (an array can hold one of anything). A function raises (the test form
// is index_if / index_last_if). A miss raises not_found unless the trailing default is given. Never variadic: the
// second slot is the default.
// ---------------------------------------------------------------------------

// arrayNeedle checks the value index / index_last (name) locates: one element, never a function — that is a test, and
// test names its form.
func arrayNeedle(name, test string, x Value) error {
	if IsFunctionValue(x) {
		return functionAsValueError(name, "x", matchValueKind, test, x)
	}
	return nil
}

// arrayLocate is the body of index and index_last; name is the member called and test its test form, for the
// errors.
func arrayLocate(vm VM, name, test string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	if err := arrayNeedle(name, test, args[0]); err != nil {
		return Undefined, err
	}
	needle, dflt := args[0], args[1:]
	idx := -1
	for i, e := range (*Array)(v.Ptr).Elements {
		eq, err := equalAt(vm, equalityOp, e, needle, 0)
		if err != nil {
			return Undefined, err
		}
		if eq {
			idx = i
			if !last {
				break
			}
		}
	}
	return locatorAnswer(name, idx, dflt)
}

// ---------------------------------------------------------------------------
// The structural members: the trim family, the anchored pair (has_/remove_ prefix/suffix), replace, and the pads.
// The verb fixes the role of an argument, never its type; none of them takes a test (the test forms are above):
//   - trim*            ELEMENT verb: a set of elements, stripped repeat-while; no argument = undefined alone; a
//                      function raises, naming the test form (trim_if, …)
//   - *_prefix/suffix  SEQUENCE verb: every argument an array (a run); the longest anchored run wins; remove_*
//                      removes it once
//   - replace(old, new) ELEMENT verb: every element equal to old becomes the one element new; a function as old
//                      raises, naming replace_if
//   - pad_*(n[, fill]) n counts elements; the fill is any one value, undefined by default
// ---------------------------------------------------------------------------

// arrayReadRunSet reads the anchored pair's set of runs: every argument must be an array, the declared type of x
// and more. A function raises with the hint hint; any other value with the hint to wrap it.
func arrayReadRunSet(name string, args []Value, hint string) ([][]Value, error) {
	runs := make([][]Value, 0, len(args))
	for i, a := range args {
		if a.Type != value.Array {
			e := paramTypeError(name, seq.ArgName(i, "x", "more"), "array", a)
			if IsFunctionValue(a) {
				e.Hint = func() string { return hint }
			} else {
				e.Hint = func() string { return "to match one element, wrap it: [x]" }
			}
			return nil, e
		}
		runs = append(runs, (*Array)(a.Ptr).Elements)
	}
	return runs, nil
}

// arrayEqualRun reports whether two runs hold equal elements, in order.
func arrayEqualRun(vm VM, a, b []Value) (bool, error) {
	if len(a) != len(b) {
		return false, nil
	}
	for i := range a {
		if eq, err := equalAt(vm, equalityOp, a[i], b[i], 0); !eq || err != nil {
			return false, err
		}
	}
	return true, nil
}

// arrayTrimmed answers the receiver without its leading (start) and/or trailing (end) elements that belong to the
// set (arrayTrimSpan), in a new slice.
func arrayTrimmed(vm VM, name, test string, v Value, args []Value, start, end bool) ([]Value, error) {
	elems, lo, hi, err := arrayTrimSpan(vm, name, test, v, args, start, end)
	if err != nil {
		return nil, err
	}
	return arrayCloned(vm, name, elems[lo:hi])
}

// arrayTrimSpan answers the receiver's elements and the bounds [lo, hi) of what remains without the leading (start)
// and/or trailing (end) elements that belong to the set: trim's (+ _start, _end) decision, shared by the pure form
// and the _in_place twin (arrayKeepSpan). The name is the member called and test its test form, for the errors: a
// function is never an element of the set, it raises naming the test form.
func arrayTrimSpan(vm VM, name, test string, v Value, args []Value, start, end bool) ([]Value, int, int, error) {
	if _, err := arrayReadElements(name, test, args, "set"); err != nil {
		return nil, 0, 0, err
	}
	inSet := func(e Value) (bool, error) {
		if len(args) == 0 {
			return e.Type == value.Undefined, nil
		}
		return arrayInSet(vm, e, args)
	}
	elems := (*Array)(v.Ptr).Elements
	lo, hi := 0, len(elems)
	if start {
		for lo < hi {
			in, err := inSet(elems[lo])
			if err != nil {
				return nil, 0, 0, err
			}
			if !in {
				break
			}
			lo++
		}
	}
	if end {
		for hi > lo {
			in, err := inSet(elems[hi-1])
			if err != nil {
				return nil, 0, 0, err
			}
			if !in {
				break
			}
			hi--
		}
	}
	return elems, lo, hi, nil
}

// arrayKeepSpan installs the span elems[lo:hi] — of the receiver's storage as a twin captured it at entry — as the
// receiver's body, in the same storage: moved down to the front when lo > 0, the vacated tail cleared
// (arrayTruncate). The cut of trim, trim_if, remove_prefix and remove_suffix (+ _start, _end) in place.
func arrayKeepSpan(o *Array, elems []Value, lo, hi int) {
	if lo > 0 {
		copy(elems, elems[lo:hi])
	}
	arrayTruncate(o, elems, hi-lo)
}

// arrayAnchoredRun answers the length of the longest run of the argument set found at the start (or, with suffix,
// the end) of the receiver, or -1 when none is. The empty run is anchored everywhere. The name is the member
// called, for the errors.
func arrayAnchoredRun(vm VM, name string, v Value, args []Value, suffix bool) (int, error) {
	runs, err := arrayReadRunSet(name, args, anchoredFunctionHint(suffix))
	if err != nil {
		return 0, err
	}
	elems := (*Array)(v.Ptr).Elements
	best := -1
	for _, r := range runs {
		if len(r) > len(elems) || len(r) <= best {
			continue
		}
		at := elems[:len(r)]
		if suffix {
			at = elems[len(elems)-len(r):]
		}
		eq, err := arrayEqualRun(vm, at, r)
		if err != nil {
			return 0, err
		}
		if eq {
			best = len(r)
		}
	}
	return best, nil
}

// arrayWithoutAnchored answers the receiver without its longest matching prefix (or suffix) — removed once;
// unchanged when nothing matches. The name is the member called, for the errors.
func arrayWithoutAnchored(vm VM, name string, v Value, args []Value, suffix bool) ([]Value, error) {
	best, err := arrayAnchoredRun(vm, name, v, args, suffix)
	if err != nil {
		return nil, err
	}
	elems := (*Array)(v.Ptr).Elements
	switch {
	case best <= 0:
		return arrayCloned(vm, name, elems)
	case suffix:
		return arrayCloned(vm, name, elems[:len(elems)-best])
	default:
		return arrayCloned(vm, name, elems[best:])
	}
}

// arrayCloned answers a new slice holding elems, charged to the run first (name: the member called).
func arrayCloned(vm VM, name string, elems []Value) ([]Value, error) {
	if err := Charge(vm, name, ArrayFootprint(len(elems))); err != nil {
		return nil, err
	}
	return slices.Clone(elems), nil
}

// arrayReplaced answers the receiver with every element equal to old (args[0]) replaced by new (args[1]); both are
// one element whatever their type. old is a value to match, so a function raises, naming the test form test; new
// may be any value, a function included. The name is the member called, for the errors. Its twin writes in place:
// arrayWriteReplaced.
func arrayReplaced(vm VM, name, test string, v Value, args []Value) ([]Value, error) {
	old, repl := args[0], args[1]
	if IsFunctionValue(old) {
		return nil, functionAsValueError(name, "old", matchValueKind, test, old)
	}
	elems := (*Array)(v.Ptr).Elements
	if err := Charge(vm, name, ArrayFootprint(len(elems))); err != nil {
		return nil, err
	}
	out := make([]Value, len(elems))
	for i, e := range elems {
		eq, err := equalAt(vm, equalityOp, e, old, 0)
		if err != nil {
			return nil, err
		}
		if eq {
			out[i] = repl
		} else {
			out[i] = e
		}
	}
	return out, nil
}

// arrayWriteReplaced is the body of replace_in_place: arrayReplaced's answer, written at each match directly into
// the receiver's own storage — a view writes through into its source. Only old can raise, and it is checked first;
// an old that shares the receiver's storage (the receiver itself, a view of it) is copied first, so that the writes
// cannot change what it matches.
func arrayWriteReplaced(vm VM, name, test string, v Value, args []Value) error {
	old, repl := args[0], args[1]
	if IsFunctionValue(old) {
		return functionAsValueError(name, "old", matchValueKind, test, old)
	}
	elems := (*Array)(v.Ptr).Elements
	if old.Type == value.Array && seq.Overlaps((*Array)(old.Ptr).Elements, elems) {
		old = NewArrayValue(slices.Clone((*Array)(old.Ptr).Elements), old.Immutable)
	}
	var buf seq.BitsBuf
	hits := seq.MakeBits(len(elems), &buf)
	for i, e := range elems { // every verdict before the first write: the bound raises before anything changes
		eq, err := equalAt(vm, equalityOp, e, old, 0)
		if err != nil {
			return err
		}
		if eq {
			hits.Set(i)
		}
	}
	for i := range elems {
		if hits.Has(i) {
			elems[i] = repl
		}
	}
	return nil
}

// arrayPadded answers the receiver filled at the front (start) or the end up to n elements; a width at or below
// the length leaves it unchanged. The fill is any one value. The name is the member called, for the errors.
func arrayPadded(vm VM, name string, v Value, args []Value, start bool) ([]Value, error) {
	if len(args) > 2 {
		return nil, ErrArgCount
	}
	n, err := IntArg(name, "n", args[0])
	if err != nil {
		return nil, err
	}
	fill := Undefined
	if len(args) == 2 {
		fill = args[1]
	}
	elems := (*Array)(v.Ptr).Elements
	if n <= int64(len(elems)) {
		return arrayCloned(vm, name, elems)
	}
	width, err := seq.PadWidth(name, n)
	if err != nil {
		return nil, err
	}
	// the fill and the padded result: count-driven
	if err := Charge(vm, name, ArrayFootprint(2*width)); err != nil {
		return nil, err
	}
	pad := slices.Repeat([]Value{fill}, width-len(elems))
	if start {
		return slices.Concat(pad, elems), nil
	}
	return slices.Concat(elems, pad), nil
}

// ---------------------------------------------------------------------------
// The callback members: for_each, map, flat_map, reduce. A per-element callback is f/1(element) or
// f/2(index, element); reduce's is f/2(acc, element) or f/3(acc, index, element).
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// The add and edit members: chunk, slice_view, splice, insert, concat, concat_first, push, push_first (slice is
// the Slice hook's member spelling). concat/concat_first join arrays, as the + operator does (arrayConcatItems);
// push/push_first/insert and splice's items are elements and never spread.
// ---------------------------------------------------------------------------

// arrayNoFunctionElement refuses the elements of unique / dedup (+ _in_place), name the member called, when any
// of them is a function — a function has no equality, wherever it sits and however many there are. It runs before
// the result is built, so an _in_place twin changes nothing when it raises. A function nested inside an element
// is a slot of that element's equality (Value.Equal), not refused.
func arrayNoFunctionElement(name string, elems []Value) error {
	for _, e := range elems {
		if functionTypes[e.Type] {
			return FunctionEqualityError(name, "element", e)
		}
	}
	return nil
}

// arrayNoFunctionKey refuses a key of unique_by / dedup_by (+ _in_place) that is a function, as
// arrayNoFunctionElement refuses an element.
func arrayNoFunctionKey(name string, key Value) error {
	if functionTypes[key.Type] {
		return FunctionEqualityError(name, "key", key)
	}
	return nil
}

// arrayDeduped answers the elements with each run of equal neighbors (Value.Equal) collapsed to one; a function
// element raises (arrayNoFunctionElement).
func arrayDeduped(vm VM, name string, elems []Value) ([]Value, error) {
	if err := arrayNoFunctionElement(name, elems); err != nil {
		return nil, err
	}
	if err := Charge(vm, name, ArrayFootprint(len(elems))); err != nil { // the result's capacity: every element
		return nil, err
	}
	out := make([]Value, 0, len(elems))
	for i, e := range elems {
		if i > 0 {
			eq, err := equalAt(vm, equalityOp, out[len(out)-1], e, 0)
			if err != nil {
				return nil, err
			}
			if eq {
				continue
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// arrayUniqueElements answers the elements without repeats (Value.Equal), each kept at its first occurrence; a
// function element raises (arrayNoFunctionElement).
func arrayUniqueElements(vm VM, name string, elems []Value) ([]Value, error) {
	if err := arrayNoFunctionElement(name, elems); err != nil {
		return nil, err
	}
	if err := Charge(vm, name, ArrayFootprint(len(elems))); err != nil { // the result's capacity: every element
		return nil, err
	}
	out := make([]Value, 0, len(elems))
	for _, e := range elems {
		seen, err := arrayIsSeen(vm, out, e)
		if err != nil {
			return nil, err
		}
		if !seen {
			out = append(out, e)
		}
	}
	return out, nil
}

// arrayCompactDeduped is the body of dedup_in_place: arrayDeduped's answer, compacted into the receiver's own
// storage — every element compared with the one last kept, as dedup compares it. A function element raises before
// anything is written; otherwise only the nesting bound can raise (fatal: the run stops, the receiver unspecified),
// so the compaction runs in the same pass (an element holding the receiver itself is compared against the receiver
// as compacted so far).
func arrayCompactDeduped(vm VM, name string, o *Array) error {
	elems := o.Elements
	if err := arrayNoFunctionElement(name, elems); err != nil {
		return err
	}
	w := 0
	for i, e := range elems {
		if i > 0 {
			eq, err := equalAt(vm, equalityOp, elems[w-1], e, 0)
			if err != nil {
				return err
			}
			if eq {
				continue
			}
		}
		elems[w] = e
		w++
	}
	arrayTruncate(o, elems, w)
	return nil
}

// arrayCompactUnique is the body of unique_in_place: arrayUniqueElements' answer, compacted into the receiver's
// own storage — the elements kept so far, at its front, are the ones seen. A function element raises before
// anything is written; otherwise only the nesting bound can raise (fatal: the run stops, the receiver unspecified),
// so the compaction runs in the same pass (an element holding the receiver itself is compared against the receiver
// as compacted so far).
func arrayCompactUnique(vm VM, name string, o *Array) error {
	elems := o.Elements
	if err := arrayNoFunctionElement(name, elems); err != nil {
		return err
	}
	w := 0
	for _, e := range elems {
		seen, err := arrayIsSeen(vm, elems[:w], e)
		if err != nil {
			return err
		}
		if !seen {
			elems[w] = e
			w++
		}
	}
	arrayTruncate(o, elems, w)
	return nil
}

// arrayIsSeen reports whether x equals one of seen (EqualChecked), for unique / unique_by.
func arrayIsSeen(vm VM, seen []Value, x Value) (bool, error) {
	for _, u := range seen {
		if eq, err := equalAt(vm, equalityOp, u, x, 0); eq || err != nil {
			return eq, err
		}
	}
	return false, nil
}

// arrayTypeContains is the `in` operator: contains' reading — the operand is one element, whatever its type (an
// array operand included). A function raises — an operator operand is always a value.
func arrayTypeContains(vm VM, v Value, e Value) (bool, error) {
	if IsFunctionValue(e) {
		return false, inTestRefusal(true)
	}
	return arrayInSet(vm, e, (*Array)(v.Ptr).Elements)
}

// arrayConcatItems reads concat/concat_first's operands: every argument is a SEQUENCE — an array, whose elements
// are joined in argument order. Anything else raises, naming push (push_first for the front twins), the element
// verb: the verb fixes the role, the argument's type never chooses. A range, a string, runes, bytes are not
// arrays: their elements join only once the call site spells the array (`a.concat(r.array())`). name is the
// member called, push the element verb its refusal names. It answers the number of elements the operands join — a
// SUM over the arguments, which a spread of one shared array (`concat(xs...)` with `xs = [big] * n`) makes far
// larger than what the run holds — held to seq.MaxSequenceLen; the caller charges it and joins the operands
// (arrayAppendItems).
func arrayConcatItems(name, push string, args []Value) (int, error) {
	n := int64(0)
	for _, a := range args {
		if a.Type != value.Array {
			e := paramTypeError(name, "xs", "array", a)
			e.Hint = func() string { return "concat joins sequences; to add one element, use " + push }
			return 0, e
		}
		n += int64(len((*Array)(a.Ptr).Elements))
	}
	return seq.AllocLen(name, n)
}

// arrayAppendItems appends the elements of every operand arrayConcatItems accepted to dst, in argument order. An
// operand that is the receiver itself is read as it was at entry: the receiver's body changes only when the
// caller installs the result.
func arrayAppendItems(dst []Value, args []Value) []Value {
	for _, a := range args {
		dst = append(dst, (*Array)(a.Ptr).Elements...)
	}
	return dst
}

// arrayTypeAppend is the Append hook: concat's reading (arrayConcatItems), reported as concat / concat_in_place.
// MUTATE-DEPENDENT by contract (see ValueTypeDescr.Append).
func arrayTypeAppend(vm VM, v Value, args []Value, mutate bool) (Value, error) {
	name := "concat"
	if mutate {
		name = "concat_in_place"
	}
	return arrayTypeConcat(vm, v, name, "push", args, mutate)
}

// mutate=true: IMPURE, mutates the receiver's own backing struct in place via Set (concat_in_place()) — reuses
// spare capacity or reallocates exactly like Go's append, visible to every other live alias into this body.
// Rejects an immutable receiver (not_mutable), then a view (not_resizable — a view's length is fixed, so its
// storage is never grown into the source's next elements nor detached), before reading the arguments. Not folded by the optimizer. mutate=false: PURE,
// returns a fresh, independent array with the items joined (concat()) — never touches the receiver's backing
// storage, works regardless of the receiver's mutability. Both accept zero arguments as a legal no-op. name is
// the member called, push the element verb a refusal names. See docs/purity.md.
func arrayTypeConcat(vm VM, v Value, name, push string, args []Value, mutate bool) (Value, error) {
	o := (*Array)(v.Ptr)
	if mutate && v.Immutable {
		return Undefined, notMutableError(name, v)
	}
	if mutate && o.IsView {
		return Undefined, notResizableError(name, v)
	}
	n, err := arrayConcatItems(name, push, args)
	if err != nil {
		return Undefined, err
	}

	if mutate {
		if _, err := seq.AllocLen(name, int64(len(o.Elements))+int64(n)); err != nil {
			return Undefined, err
		}
		if err := chargeGrowth(vm, name, o.Elements, n, ValueSize); err != nil {
			return Undefined, err
		}
		o.Set(arrayAppendItems(slices.Grow(o.Elements, n), args))
		return v, nil
	}

	// Pure: build a fresh, independent array — never touch o's own backing storage (per docs/conventions.md's
	// variadic/slice argument immutability rule; append(o.Elements, ...) would risk writing into o's own array).
	total, err := chargeSum(vm, name, int64(len(o.Elements))+int64(n), ArrayFootprint)
	if err != nil {
		return Undefined, err
	}
	t := make([]Value, 0, total)
	t = append(t, o.Elements...)
	t = arrayAppendItems(t, args)
	return NewArrayValue(t, false), nil
}

// arrayTypeAsRunes reads every element as an element of a runes (ElementsToRunes): an int or a bool in the rune
// domain, a rune, a byte as text (ASCII as itself, a high octet as its escape) — all-or-nothing.
func arrayTypeAsRunes(v Value) ([]rune, bool) {
	rs, err := ElementsToRunes("runes", (*Array)(v.Ptr).Elements)
	return rs, err == nil
}

// arrayTypeAsBytes reads every element as an element of a bytes (ElementsToBytes): an int or a bool in [0, 255], a
// byte, an ASCII rune or an escape — all-or-nothing; text and every other element fail.
func arrayTypeAsBytes(v Value) ([]byte, bool) {
	bs, err := ElementsToBytes("bytes", (*Array)(v.Ptr).Elements)
	return bs, err == nil
}

// ---------------------------------------------------------------------------
// The order members: sort / rsort (+ _in_place), the function forms sort_by / rsort_by / sort_with (+ _in_place),
// min_by / max_by, unique_by / dedup_by (+ _in_place), group_by / count_by. Every sort is STABLE (seq.StableOrder):
// elements the order cannot tell apart keep their original order, descending included — rsort is not
// sort().reverse(). A function form compares what fn answers for each element (its key) and answers the ORIGINAL
// elements; sort_by / rsort_by compute the keys once, element by element in order, each function in order, before
// anything is compared, while min_by / max_by / unique_by / dedup_by call fn as they go. A _in_place twin is
// all-or-nothing: the receiver changes only once the whole result is known.
// ---------------------------------------------------------------------------

// valueBefore reports whether a goes strictly before b in ascending order: a < b, the order sort uses. Values the
// < operator cannot compare raise its error; an undefined answer (< with undefined) reads as false.
func valueBefore(vm VM, a, b Value) (bool, error) {
	less, err := a.BinaryOp(vm, tokens.Less, b)
	if err != nil {
		return false, err
	}
	return less.IsTrue()
}

// arrayStableOrder answers the order of elems sorted stably by <, ascending or — desc — descending (equal elements
// keep their order either way): the positions of elems, as seq.StableOrder answers them. elems is not touched.
func arrayStableOrder(vm VM, elems []Value, desc bool) ([]int, error) {
	return seq.StableOrder(len(elems), func(a, b int) (bool, error) {
		if desc {
			return valueBefore(vm, elems[b], elems[a])
		}
		return valueBefore(vm, elems[a], elems[b])
	})
}

// arrayGathered answers the elements at the positions order, in that order, in a new slice.
func arrayGathered(elems []Value, order []int) []Value {
	out := make([]Value, len(order))
	for k, i := range order {
		out[k] = elems[i]
	}
	return out
}

// arraySortedTo answers a sort's result from elems — the receiver's elements as the sort captured them at entry —
// and the finished order: a new array (mutate false), or — mutate true — the receiver itself with elems permuted in
// their own storage (seq.Permute), visible to every alias sharing it, a view writing through into its source. Only
// a finished order reaches here, so an _in_place twin that raised has left the receiver untouched.
func arraySortedTo(vm VM, name string, v Value, elems []Value, order []int, mutate bool) (Value, error) {
	if !mutate {
		if err := Charge(vm, name, ArrayFootprint(len(order))); err != nil {
			return Undefined, err
		}
		return NewArrayValue(arrayGathered(elems, order), false), nil
	}
	seq.Permute(elems, order)
	return v, nil
}

// arrayFnSort is the body of sort, rsort and their _in_place twins (desc: descending). mutate=false: PURE, a fresh,
// independently-owned sorted array, source untouched. mutate=true: rejects an immutable receiver, then permutes the
// receiver's elements in their own storage once the order is known (arraySortedTo).
func arrayFnSort(vm VM, name string, v Value, mutate, desc bool) (Value, error) {
	if mutate && v.Immutable {
		return Undefined, notMutableError(name, v)
	}
	elems := (*Array)(v.Ptr).Elements
	order, err := arrayStableOrder(vm, elems, desc)
	if err != nil {
		return Undefined, err
	}
	return arraySortedTo(vm, name, v, elems, order, mutate)
}

// arrayKeys computes the keys of a function form: for each element in order, each callback in order — n × k calls,
// key j of element i at i*k+j. The n × k slots are held to the sequence ceiling before they are allocated.
func arrayKeys(vm VM, name string, elems []Value, cbs []*ElemCallback) ([]Value, error) {
	size, err := seq.RepeatTotal(name, len(cbs), len(elems))
	if err != nil {
		return nil, err
	}
	if err := Charge(vm, name, ArrayFootprint(size)); err != nil {
		return nil, err
	}
	keys := make([]Value, size)
	PushRootFixed(vm, keys) // the keys so far, while the next callback runs
	defer PopRoot(vm)
	k := len(cbs)
	for i, e := range elems {
		for j, cb := range cbs {
			if keys[i*k+j], err = cb.Call(i, e); err != nil {
				return nil, err
			}
		}
	}
	return keys, nil
}

// arraySortedBy is the body of sort_by, rsort_by and their _in_place twins: the elements ordered by their keys
// (arrayKeys), lexicographically — the first function's results, later ones breaking ties — ascending, or
// descending under every function when desc; stable, so elements equal under every function keep their order. The
// results of one function must be mutually comparable, as sort requires of elements.
func arraySortedBy(vm VM, name string, v Value, args []Value, mutate, desc bool) (Value, error) {
	if mutate && v.Immutable {
		return Undefined, notMutableError(name, v)
	}
	cbs, err := readElemCallbacks(vm, name, args)
	if err != nil {
		return Undefined, err
	}
	elems := (*Array)(v.Ptr).Elements
	keys, err := arrayKeys(vm, name, elems, cbs)
	if err != nil {
		return Undefined, err
	}
	k := len(cbs)
	order, err := seq.StableOrder(len(elems), func(a, b int) (bool, error) {
		if desc {
			a, b = b, a
		}
		for j := range k {
			x, y := keys[a*k+j], keys[b*k+j]
			lt, err := valueBefore(vm, x, y)
			if err != nil || lt {
				return lt, err
			}
			gt, err := valueBefore(vm, y, x)
			if err != nil || gt {
				return false, err
			}
		}
		return false, nil
	})
	if err != nil {
		return Undefined, err
	}
	return arraySortedTo(vm, name, v, elems, order, mutate)
}

// arraySortedWith is the body of sort_with and sort_with_in_place: the elements ordered by the comparator before
// (args[0]), which must accept two arguments and answers true when its first goes ahead of its second; a
// result that is not a bool raises. Stable: an element goes ahead of an earlier one only when before(later, earlier)
// is true, so where neither goes first the original order is kept. An inconsistent before terminates
// (seq.StableOrder); an error it raises stops the sort and surfaces unchanged.
func arraySortedWith(vm VM, name string, v Value, args []Value, mutate bool) (Value, error) {
	if mutate && v.Immutable {
		return Undefined, notMutableError(name, v)
	}
	fn := args[0]
	if !fn.IsCallable() {
		return Undefined, callbackTypeError(name, "before", fn, shapePair)
	}
	if _, ok := CallbackForm(fn, 2, 2); !ok {
		return Undefined, callbackFormError(name, "before", "f/2", fn, shapePair)
	}
	elems := (*Array)(v.Ptr).Elements
	var buf [2]Value // the callee never retains or mutates its arguments
	order, err := seq.StableOrder(len(elems), func(a, b int) (bool, error) {
		buf[0], buf[1] = elems[a], elems[b]
		res, err := fn.Call(vm, buf[:])
		if err != nil {
			return false, err
		}
		if res.Type != value.Bool {
			return false, errs.NewInvalidArgumentTypeError(name, "before's result", "bool", res.TypeName())
		}
		return res.IsTrue()
	})
	if err != nil {
		return Undefined, err
	}
	return arraySortedTo(vm, name, v, elems, order, mutate)
}

// arrayExtremeBy is the body of min_by (largest false) and max_by: the ELEMENT whose key is smallest (by <) or largest
// (by >, as max compares), the first such element on a tie; an empty array answers the trailing default or raises
// as min / max do (emptySeqResult). The callback is read before the receiver.
func arrayExtremeBy(vm VM, name string, v Value, args []Value, largest bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "fn", args)
	if err != nil {
		return Undefined, err
	}
	elems := (*Array)(v.Ptr).Elements
	if len(elems) == 0 {
		return emptySeqResult(name, args[1:])
	}
	var op token.Token = tokens.Less
	if largest {
		op = tokens.Greater
	}
	best := 0
	bestKey, err := cb.Call(0, elems[0])
	if err != nil {
		return Undefined, err
	}
	PushRootValue(vm, &bestKey) // the best key so far, while the next callback runs
	defer PopRoot(vm)
	for i := 1; i < len(elems); i++ {
		key, err := cb.Call(i, elems[i])
		if err != nil {
			return Undefined, err
		}
		res, err := key.BinaryOp(vm, op, bestKey)
		if err != nil {
			return Undefined, err
		}
		wins, err := res.IsTrue()
		if err != nil {
			return Undefined, err
		}
		if wins {
			best, bestKey = i, key
		}
	}
	return elems[best], nil
}

// arrayUniqueBy answers the elements of unique_by (its twin compacts: arrayCompactUniqueBy): the first element for
// each distinct key, in original order — keys compared as unique compares elements; a function key raises
// (arrayNoFunctionKey).
func arrayUniqueBy(vm VM, name string, v Value, args []Value) ([]Value, error) {
	cb, err := readElemCallback(vm, name, "fn", args)
	if err != nil {
		return nil, err
	}
	elems := (*Array)(v.Ptr).Elements
	// the result's capacity; seen, the keys kept, is the pass's own buffer, bounded by the elements held
	if err := Charge(vm, name, ArrayFootprint(len(elems))); err != nil {
		return nil, err
	}
	out := make([]Value, 0, len(elems))
	seen := make([]Value, 0, len(elems))
	PushRoot(vm, &seen) // the keys kept, while the next callback runs
	defer PopRoot(vm)
	for i, e := range elems {
		key, err := cb.Call(i, e)
		if err != nil {
			return nil, err
		}
		if err := arrayNoFunctionKey(name, key); err != nil {
			return nil, err
		}
		was, err := arrayIsSeen(vm, seen, key)
		if err != nil {
			return nil, err
		}
		if !was {
			seen = append(seen, key)
			out = append(out, e)
		}
	}
	return out, nil
}

// arrayCompactUniqueBy is the body of unique_by_in_place: arrayUniqueBy's answer, compacted into the receiver's
// own storage. Every key is computed, in order, before the first write, so a function that raises or answers a
// function key leaves the receiver untouched; the pass reads the elements captured at entry (P-31).
func arrayCompactUniqueBy(vm VM, name string, v Value, args []Value) error {
	cb, err := readElemCallback(vm, name, "fn", args)
	if err != nil {
		return err
	}
	o := (*Array)(v.Ptr)
	elems := o.Elements
	var buf seq.BitsBuf
	keep := seq.MakeBits(len(elems), &buf)
	seen := make([]Value, 0, len(elems))
	PushRoot(vm, &seen) // the keys kept, while the next callback runs
	defer PopRoot(vm)
	for i, e := range elems {
		key, err := cb.Call(i, e)
		if err != nil {
			return err
		}
		if err := arrayNoFunctionKey(name, key); err != nil {
			return err
		}
		was, err := arrayIsSeen(vm, seen, key)
		if err != nil {
			return err
		}
		if !was {
			seen = append(seen, key)
			keep.Set(i)
		}
	}
	arrayTruncate(o, elems, seq.Compact(elems, keep))
	return nil
}

// arrayDedupBy answers the elements of dedup_by (its twin compacts: arrayCompactDedupBy): one element, the first,
// for each run of neighbors whose keys are equal — compared with the key of the element last kept, as dedup
// compares elements (a function key raises: arrayNoFunctionKey).
func arrayDedupBy(vm VM, name string, v Value, args []Value) ([]Value, error) {
	cb, err := readElemCallback(vm, name, "fn", args)
	if err != nil {
		return nil, err
	}
	elems := (*Array)(v.Ptr).Elements
	if err := Charge(vm, name, ArrayFootprint(len(elems))); err != nil { // the result's capacity: every element
		return nil, err
	}
	out := make([]Value, 0, len(elems))
	var last Value
	PushRootValue(vm, &last) // the key last kept, while the next callback runs
	defer PopRoot(vm)
	for i, e := range elems {
		key, err := cb.Call(i, e)
		if err != nil {
			return nil, err
		}
		if err := arrayNoFunctionKey(name, key); err != nil {
			return nil, err
		}
		if i > 0 {
			eq, err := equalAt(vm, equalityOp, last, key, 0)
			if err != nil {
				return nil, err
			}
			if eq {
				continue
			}
		}
		last = key
		out = append(out, e)
	}
	return out, nil
}

// arrayCompactDedupBy is the body of dedup_by_in_place: arrayDedupBy's answer, compacted into the receiver's own
// storage. Every key is computed, in order, before the first write, so a function that raises or answers a
// function key leaves the receiver untouched; the pass reads the elements captured at entry (P-31).
func arrayCompactDedupBy(vm VM, name string, v Value, args []Value) error {
	cb, err := readElemCallback(vm, name, "fn", args)
	if err != nil {
		return err
	}
	o := (*Array)(v.Ptr)
	elems := o.Elements
	var buf seq.BitsBuf
	keep := seq.MakeBits(len(elems), &buf)
	var last Value
	PushRootValue(vm, &last) // the key last kept, while the next callback runs
	defer PopRoot(vm)
	for i, e := range elems {
		key, err := cb.Call(i, e)
		if err != nil {
			return err
		}
		if err := arrayNoFunctionKey(name, key); err != nil {
			return err
		}
		if i > 0 {
			eq, err := equalAt(vm, equalityOp, last, key, 0)
			if err != nil {
				return err
			}
			if eq {
				continue
			}
		}
		last = key
		keep.Set(i)
	}
	arrayTruncate(o, elems, seq.Compact(elems, keep))
	return nil
}

// arrayGroupKey reads what the callback cb of group_by / count_by answered as a dict key exactly as dict(...) reads
// the key of an entry (ElementsToEntries, keyText): text, a rune or a byte; a number, a bool or any other result
// raises what dict(...) raises, a conversion error — with the hint of a number or a bool key, the conversion
// written inside the callback in its own form.
//
// PURE by contract.
func arrayGroupKey(vm VM, name string, cb *ElemCallback, key Value) (string, error) {
	// a runes or bytes answer is converted to a new text each call: charged before (a runes symbol at most 4 octets)
	switch key.Type {
	case value.Runes:
		if err := Charge(vm, name, StringFootprint(4*len((*Runes)(key.Ptr).Elements))); err != nil {
			return "", err
		}
	case value.Bytes:
		if err := Charge(vm, name, StringFootprint(len((*Bytes)(key.Ptr).Elements))); err != nil {
			return "", err
		}
	}
	k, ok := keyText(key)
	if !ok {
		err := errs.NewConversionError(arrayTypeName, "dict", fmt.Sprintf("(%s) the function answered %s, which is no key (keys are text)", name, key.TypeName()))
		err.Hint = groupKeyHint(name, cb.arity, key.Type)
		return "", err
	}
	return k, nil
}

// joinedBytes is the join with a byte / bytes separator: the text join, then its octets as new bytes, charged
// before they are copied.
func joinedBytes(vm VM, name string, elems []Value, sep string) (Value, error) {
	s, err := joinElementsToStringCharged(vm, name, elems, sep)
	if err != nil {
		return Undefined, err
	}
	if err := Charge(vm, name, BytesFootprint(len(s))); err != nil {
		return Undefined, err
	}
	return NewBytesValue([]byte(s), false), nil
}

// joinSeqWithSep performs the join given pre-resolved seq elements and a separator value, charged to vm for the
// operation name (joinElementsToStringCharged / joinElementsToRunesCharged: the parts read, then the result before
// it is built). Returns a value whose type is determined by the sep type.
func joinSeqWithSep(vm VM, elems []Value, sep Value, name string) (Value, error) {
	switch sep.Type {
	case value.String:
		s, err := joinElementsToStringCharged(vm, name, elems, *(*string)(sep.Ptr))
		if err != nil {
			return Undefined, err
		}
		return NewStringValue(s), nil

	case value.Runes:
		rs, err := joinElementsToRunesCharged(vm, name, elems, (*Runes)(sep.Ptr).Elements)
		if err != nil {
			return Undefined, err
		}
		return NewRunesValue(rs, false), nil

	case value.Rune:
		rs, err := joinElementsToRunesCharged(vm, name, elems, []rune{rune(sep.Data)})
		if err != nil {
			return Undefined, err
		}
		return NewRunesValue(rs, false), nil

	case value.Byte:
		return joinedBytes(vm, name, elems, string([]byte{byte(sep.Data)}))

	case value.Bytes:
		return joinedBytes(vm, name, elems, string((*Bytes)(sep.Ptr).Elements))

	default:
		e := paramTypeError(name, "sep", "string | runes | bytes", sep)
		if sep.Type == value.Enum {
			e.Hint = enumNameHint() // an element is no text: its name is
		}
		return Undefined, e
	}
}

// flattenAppend appends each element of src to dst, unwrapping nested arrays up to `depth` levels.
// depth == 0 means no unwrapping (shallow copy).
// depth < 0 means unbounded (fully recursive).
func flattenAppend(dst []Value, src []Value, depth int) []Value {
	if depth == 0 {
		return append(dst, src...)
	}
	next := depth
	if next > 0 {
		next--
	}
	for _, e := range src {
		if e.Type == value.Array {
			inner := (*Array)(e.Ptr).Elements
			dst = flattenAppend(dst, inner, next)
		} else {
			dst = append(dst, e)
		}
	}
	return dst
}
