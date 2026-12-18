package vm

import (
	"errors"
	"fmt"
	"strings"
	"uuid"

	"github.com/jokruger/dec128"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/member/members"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/text"
)

var BuiltinFunctions = make(map[string]core.Value)
var BuiltinFunctionNames []string

// This page is the complete, authoritative list of global built-in functions (everything callable without an
// `import(...)`).
//
// For the full list of *member* functions on each type (e.g. `[1,2,3].sort()`), see
// [Detailed type documentation](kavun:doc/language#detailed-type-documentation) — this page only covers top-level
// functions.
//
// ## Value constructors / conversions
//
// `bool`, `byte`, `rune`, `int`, `float`, `decimal`, `time`, `date`, `string`, `runes`, `bytes`, `array`, `dict`,
// `record`, and `range` are all callable as top-level functions named after the type. Conversion is
// construction — the free form `T(x)` and the member form `x.T()` are one operation, and they share one
// failure contract:
//
// - **0 args** — the type's zero value (`int()` → `0`, `array()` → `[]`, `range()` → the empty range).
// - **1 arg, already the target type** — a **new, independent value**: a constructor constructs. For the five
// types with a mutable body (`array`, `dict`, `record`, `bytes`, `runes`) the result is a fresh **mutable**
// **shallow** copy — exactly `x.copy_shallow()` — so `b := array(a)` never writes through to `a`, and
// `bytes(b"ab")` gives a writable body built from a constant literal's content. The elements are the values
// handed in, so a frozen element stays frozen; `x.copy()` is the deep spelling. `string` and the scalars are
// immutable and carry no identity, so there is nothing to observe: they answer the same value.
// - **1 arg, any other type** — converted. A conversion that cannot succeed **raises** a catchable error — it
// never answers a silent `undefined` or a silent zero.
// - **The free form calls the member.** When `x`'s type has the conversion member `x.T([default])` (a pure entry),
// `T(x)` is that call, so the two spellings answer the same value or raise the same error. A type without the
// member — a module-owned type as much as a builtin one — has no conversion to `T`: the free form raises. The free-only receivers are `undefined` (absence converts to
// nothing), `record`, which has no members (`array(r)`, `dict(r)`, `record(r)`, and the components forms
// `time(r)` / `date(r)`), and an embedder's own type, whose hooks answer when it declares no member.
// - **The explicit fallback is the member form's**: `x.T(default)` answers the default instead of raising on a
// failed conversion. The fallback is the *opt-out*: on every builtin and module-owned type the member declares it
// `[T ?default]` — a `T` or `undefined`, an accepted type converted and another raising `invalid_argument_type`. A
// default of the conversion's own type is answered **as-is** —
// a container default is **not** copied, unlike a converted value: nothing was converted, so nothing was
// built. `undefined.array(def)` answers `def` itself; `array(def)` answers a new array. The free form takes
// no fallback — `int("bad", 0)` raises `wrong_num_arguments`.
// - **A free constructor's second argument is a construction parameter, never a default.** Only two families
// take one: the sequence constructors' **count** (`T(x, n)`, below) and `time`'s / `date`'s **layout** for text
// (`time("29/08/2026", "%d/%m/%Y")`). The member conversion `s.time([default])` reads the canonical grammar like
// `time(s)`; the layout reading has its own member, `s.parse_time(layout[, default])` (`s.parse_date` for a
// date), whose default comes after the layout; see [time.md](kavun:type/time#text-layouts).
//
// Parsing always raises on invalid input, for every type — there is no in-band NaN-on-failed-parse:
// `decimal("bad")` raises exactly like `int("bad")` does (use the member form's default when a bad parse is
// expected: `"bad".decimal(0d)` → `0`).
//
// ## Building a sequence from copies: `T(x, count)`
//
// The four sequence constructors — `array`, `string`, `bytes`, `runes` — take a second **count** argument:
// `T(x, n)` builds a sequence of `n` copies of `x`, with `x` kept whole whatever its type (like `push`/`insert`,
// never spreading). For the text types, whose elements are scalars, this degenerates to content repetition —
// `T(x, n)` equals `T(x).repeat(n)`; for `array` it equals `[x].repeat(n)`. There is no sizing form — a single
// argument is always the conversion (`array(3)` → `[3]`, `runes(10)` → `u"10"`); preallocation is the explicit
// `undefined` fill:
//
// ```go
// array(undefined, 3)    // => [undefined, undefined, undefined] — preallocation, fill explicit
// array(0, 3)            // => [0, 0, 0]
// array([1, 2], 2)       // => [[1, 2], [1, 2]] — x stays whole, never spreads
// bytes(b'A', 3)         // => bytes([65, 65, 65])
// string("ab", 2)        // => "abab"
// runes("ab", 2)         // => u"abab"
// array(3)               // => [3] — arity 1 is the conversion, never a size
// runes(10)              // => u"10"
// array([1, 2])          // => [1, 2] — passthrough
// array(range(1, 4))     // => [1, 2, 3] — conversion
// ```
//
// The count is an int parameter — an `int`, a `byte` or a `bool`; a `float` or text raises whatever its value — and
// non-negative (a negative count raises a recoverable `invalid_value` error); a count of `0` answers the empty
// sequence.
//
// ## `dict`/`record` are outliers
//
// `dict()` and `record()` — mirror images, converting in opposite directions — follow the shared convention above
// (the zero value, a same-type copy, a raise on any other type) and add two shapes of their own: the `_view`
// constructors, which share storage instead of copying, and the entries form, which builds from an array of
// `[key, value]` pairs:
//
// - `dict()` / `record()` — empty dict / record.
// - `dict(d)` / `record(r)` where the argument is already the target type — a new, independent shallow copy, as
// every constructor answers.
// - `dict(r)` where `r` is a `record`, and `record(d)` where `d` is a `dict` — converted to an independent
// **shallow** copy: a fresh top-level container, but nested values are not recursively cloned (same convention
// every other type's own `.record()`/`.dict()` conversion already follows). Mutating the result's own keys never
// affects the source's keys, or vice versa; mutating a *nested* container reachable from both still affects both
// (shallow, not deep). Result is always mutable, regardless of the source's mutability — same convention as
// `copy()`.
// - `dict_view(r)` / `record_view(d)` are the explicit `_view` twins: share the source's underlying storage
// directly instead of copying — both the top-level key set and nested values are the *same* backing map, so
// mutating either side through either wrapper is visible through both. Result's mutability is inherited from
// the source's (shares its immutability, not always-mutable like the copying form). Maximum performance when
// you've confirmed nothing else needs to observe the source independently.
// - `dict(entries)` / `record(entries)` where `entries` is an array — the ENTRIES reading: each element must be
// exactly a 2-element array `[key, value]` (`dict([["a", 1]])` → `dict({"a": 1})`); keys go through their
// string conversion, later entries overwrite earlier ones. The same reading powers `arr.dict()` and
// `d.array()` (which answers key-sorted entries), so the two directions round-trip up to ordering.
// - `dict(x)` / `record(x)` for any other type — **raises a runtime error**, like every failed conversion.
//
// The same member-call spellings exist on the relevant receiver: `dict_val.record()` / `dict_val.record_view()`.
// `record` has no member functions at all (a dot on a record is field access — see `docs/reference/types/record.md`),
// so `record_val.dict()` doesn't exist; `dict(record_val)`/`dict_view(record_val)` are its only spellings for that
// direction.
//
// ```go
// dict()                 // => dict({})
// dict({a: 1})            // => dict({"a": 1}) — from record, independent shallow copy
// record(dict({a: 1}))    // => {"a": 1} — from dict, independent shallow copy
// dict_view({a: 1})       // => dict({"a": 1}) — shares storage with the record literal
// dict(42)                // Error: conversion: cannot convert int to dict
// ```
//
// ## Collections and helpers
//
// A free function exists exactly where a member cannot do the job: nullary construction (`int()`), a multi-input
// subject (`min(a, b, c)` selects among its ARGUMENTS; `arr.min()` aggregates over elements, and so does `min(arr)`,
// which calls it — one meaning, two delivery mechanisms), or a receiver that cannot have members — `record` has no member surface at all, which is
// why `len`, the copy/freeze family, `remove`/`remove_in_place`, `format`, `is_true` and `is_view` all keep free
// spellings. A free form that would merely duplicate a member does not exist (there is no free `push`).
//
// ## Type predicates
//
// Each `is_T` predicate (except `is_callable`/`is_iterable`/`is_immutable`) checks the value's *exact*
// runtime type — no coercion, and no "is-a" relationship between related types (e.g. `is_int(byte(1))` is `false`).
//
//kavun:builtins

// Answer the runtime type name of `x` (`"function"` for every callable).
//
// ```go
// type_name({})      // => "record"
// ```
//
//kavun:builtin type_name slot=28 pure func(any x) string
func builtinTypeName(vm core.VM, args []core.Value) (core.Value, error) {
	// classification names types: scripts branch on bare lowercase names, so the
	// four function kinds answer "function" uniformly and the kind/arity detail
	// lives in the render (format(), f-strings). Custom host-defined callable
	// types keep their own registered name — is_callable is their unifier.
	if core.IsFunctionKind(args[0].Type) {
		return core.NewStringValue("function"), nil
	}
	return core.NewStringValue(args[0].TypeName()), nil
}

// Report whether `x` is exactly a `string`, with no coercion.
//
//kavun:builtin is_string slot=14 pure func(any x) bool
func builtinIsString(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.String {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `runes`, with no coercion.
//
//kavun:builtin is_runes slot=37 pure func(any x) bool
func builtinIsRunes(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Runes {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly an `int`, with no coercion.
//
//kavun:builtin is_int slot=12 pure func(any x) bool
func builtinIsInt(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Int {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `float`, with no coercion.
//
//kavun:builtin is_float slot=13 pure func(any x) bool
func builtinIsFloat(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Float {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `decimal`, with no coercion.
//
//kavun:builtin is_decimal slot=35 pure func(any x) bool
func builtinIsDecimal(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Decimal {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `bool`, with no coercion.
//
//kavun:builtin is_bool slot=15 pure func(any x) bool
func builtinIsBool(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Bool {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `byte`, with no coercion.
//
//kavun:builtin is_byte slot=39 pure func(any x) bool
func builtinIsByte(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Byte {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `rune`, with no coercion.
//
//kavun:builtin is_rune slot=16 pure func(any x) bool
func builtinIsRune(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Rune {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `bytes`, with no coercion.
//
//kavun:builtin is_bytes slot=17 pure func(any x) bool
func builtinIsBytes(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Bytes {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly an `array`, with no coercion.
//
// ```go
// is_array([1, 2])   // => true
// ```
//
//kavun:builtin is_array slot=18 pure func(any x) bool
func builtinIsArray(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Array {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `record`, with no coercion.
//
//kavun:builtin is_record slot=20 pure func(any x) bool
func builtinIsRecord(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Record {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `dict`, with no coercion.
//
//kavun:builtin is_dict slot=31 pure func(any x) bool
func builtinIsDict(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Dict {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly a `range`, with no coercion.
//
//kavun:builtin is_range slot=32 pure func(any x) bool
func builtinIsRange(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.IntRange {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` cannot be mutated through this reference.
//
// `is_immutable(x)` answers true unless the value can be mutated **through that reference** — it reads
// the header, exceptionlessly, so `is_immutable(undefined)` is `true`. It is not a promise that the content
// cannot change: a frozen header over a body something else still owns (a frozen view, or any
// `freeze_shallow`ed sibling) refuses *your* writes while the other holder's writes remain visible through it —
// see [container semantics: views](kavun:doc/container_semantics#views).
//
//kavun:builtin is_immutable slot=19 pure func(any x) bool
func builtinIsImmutable(vm core.VM, args []core.Value) (core.Value, error) {
	// true unless the value can be mutated — exception-less; undefined cannot be, so it answers true
	// even though the constant's header does not carry the flag
	return core.BoolValue(args[0].Immutable || args[0].Type == value.Undefined), nil
}

// Report whether `x` is exactly a `date`, with no coercion.
//
//kavun:builtin is_date slot=54 pure func(any x) bool
func builtinIsDate(vm core.VM, args []core.Value) (core.Value, error) {
	return core.BoolValue(args[0].Type == value.Date), nil
}

// Report whether `x` is exactly a `uuid`, with no coercion.
//
//kavun:builtin is_uuid slot=56 pure func(any x) bool
func builtinIsUUID(vm core.VM, args []core.Value) (core.Value, error) {
	return core.BoolValue(args[0].Type == value.UUID), nil
}

// Report whether `x` is exactly a `time`, with no coercion.
//
//kavun:builtin is_time slot=23 pure func(any x) bool
func builtinIsTime(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Time {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is exactly an `error`, with no coercion.
//
//kavun:builtin is_error slot=24 pure func(any x) bool
func builtinIsError(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Error {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is `undefined`.
//
//kavun:builtin is_undefined slot=25 pure func(any x) bool
func builtinIsUndefined(vm core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type == value.Undefined {
		return core.True, nil
	}
	return core.False, nil
}

// Report whether `x` is a function: `type_name(x) == "function"`.
//
// `is_function(x)` is the type predicate (`type_name(x) == "function"`, true for functions, closures and builtin
// functions alike); `is_callable(x)` is the capability predicate — it additionally covers host-defined callable
// types, which keep their own `type_name`.
//
// The equivalence holds for Kavun's own types; a host-defined type is never a function, whatever name it registers,
// so one that names itself `"function"` breaks it — see [types.md § Member functions are
// values](kavun:doc/types#member-functions-are-values).
//
//kavun:builtin is_function slot=26 pure func(any x) bool
func builtinIsFunction(vm core.VM, args []core.Value) (core.Value, error) {
	return core.BoolValue(core.IsFunctionKind(args[0].Type)), nil
}

// Report whether `x` can be called, host-defined callable types included; see [`is_function`](#is_function).
//
// ```go
// is_callable(len)   // => true
// ```
//
//kavun:builtin is_callable slot=27 pure func(any x) bool
func builtinIsCallable(vm core.VM, args []core.Value) (core.Value, error) {
	return core.BoolValue(args[0].IsCallable()), nil
}

// Report whether `x` can be iterated with `for … in`.
//
//kavun:builtin is_iterable slot=22 pure func(any x) bool
func builtinIsIterable(vm core.VM, args []core.Value) (core.Value, error) {
	return core.BoolValue(args[0].IsIterable()), nil
}

// Report whether `x` is a borrowing header — a `_view` result.
//
// ```go norun — a signature summary
// is_view(x)                                   // is x a borrowing header — a `_view` result?
// ```
//
// `is_view(x)` reports whether `x` is a **borrowing header** — a value produced by
// `slice_view`/`chunk_view`/`dict_view`/`record_view`, which reads and writes another value's body instead of
// owning one. It is a property of `x` alone: it does not say whether anything is viewing `x` (after
// `r = d.record_view()`, `is_view(r)` is `true` and `is_view(d)` is `false`), and it is not a general "is this
// body shared" test — plain assignment (`e := d`) and `freeze_shallow` also share a body without producing a
// view.
//
//kavun:builtin is_view slot=51 pure func(any x) bool
func builtinIsView(vm core.VM, args []core.Value) (core.Value, error) {
	// Free-only with universal domain (is_view(5) is false, not an error): predicates ABOUT a value — type,
	// capability, storage — read the header and must answer honestly on every value, record views included,
	// which no member could reach.
	switch args[0].Type {
	case value.Array:
		return core.BoolValue((*core.Array)(args[0].Ptr).IsView), nil
	case value.Bytes:
		return core.BoolValue((*core.Bytes)(args[0].Ptr).IsView), nil
	case value.Runes:
		return core.BoolValue((*core.Runes)(args[0].Ptr).IsView), nil
	case value.Dict:
		return core.BoolValue((*core.Dict)(args[0].Ptr).IsView), nil
	case value.Record:
		return core.BoolValue((*core.Record)(args[0].Ptr).IsView), nil
	}
	return core.False, nil
}

// Report the truthiness of `x`, the free spelling of `x.is_true()`.
//
// A function has no truth value: `is_true(f)` raises `invalid_value`, as float NaN does.
//
// ```go norun — a signature summary
// is_true(x)                                   // truthiness (the free spelling of x.is_true())
// ```
//
//kavun:builtin is_true slot=50 pure func(any x) bool
func builtinIsTrue(vm core.VM, args []core.Value) (core.Value, error) {
	// NOT equality with `true`: is_true([1]) is true while [1] == true is false. Raises on an error-state
	// value (NaN).
	t, err := args[0].IsTrue()
	if err != nil {
		return core.Undefined, err
	}
	return core.BoolValue(t), nil
}

// Answer the length of a collection, text or range.
//
// ```go norun — a signature summary
// len(x)                                       // length of a collection/text/range; raises on types with no length
// ```
//
// `len(x)` raises on a type with no length — it never answers a made-up number. A rune and a byte are one-symbol
// text, as a `string` parameter takes them: their length is 1. The name of an [enum](kavun:type/enum) is no value,
// but `len(status)` is written with it: the count of its elements.
//
// ```go
// len("héllo")       // => 5
// len(5)             // Error: invalid_argument_type
// len('a')           // => 1
// type status = enum { pending, shipped }
// len(status)        // => 2
// ```
//
//kavun:builtin len slot=0 pure func(string | runes | bytes | array | dict | record | range | module x) int
func builtinLen(vm core.VM, args []core.Value) (core.Value, error) {
	// the free form and the member are one operation with one domain: the types
	// that have a length. len(5) answering 1 was total and nonsensical — record
	// is why the free form exists at all (it can never have members)
	x := args[0]
	if n, ok := core.EnumTypeLen(x); ok { // len(status): the compiler passes the enum's namespace
		return core.IntValue(int64(n)), nil
	}
	switch x.Type {
	case value.String, value.Runes, value.Bytes, value.Array, value.Dict, value.Record, value.IntRange:
		return core.IntValue(x.Len()), nil
	case value.Rune, value.Byte: // a string parameter takes a symbol as its one-symbol text
		s, _ := x.AsString()
		return core.IntValue(core.NewStringValue(s).Len()), nil
	}
	if core.ModuleByType(x.Type) != nil || x.IsUserDefined() { // a module: its member count; a host type: its Len hook
		return core.IntValue(x.Len()), nil
	}
	return core.Undefined, errs.NewParameterTypeError("len", "x", lenTypes, core.DeclaredTypeName(x))
}

// lenTypes is the declared type of len's x.
const lenTypes = "string | runes | bytes | array | dict | record | range | module"

// Answer the smallest element of one sequence, or the smallest of two or more arguments.
//
// ```go norun — a signature summary
// min(xs); max(xs)                 // the smallest/largest ELEMENT: xs.min(), xs.max()
// min(a, b, ...); max(a, b, ...)   // the smallest/largest ARGUMENT
// ```
//
// One argument is read as a sequence and answered by its member — `min(xs)` is `xs.min()` — so `min` is a callback
// that answers each row's smallest element (`rows.map(min)`). Two or more arguments are compared with `<`, and a
// `reduce` callback is called with two, `(acc, element)`. The free form takes no default: an empty sequence raises
// `not_found`, and the member form `xs.min(default)` answers one instead. One argument that is no sequence (a number)
// raises: there is nothing to select among. A rune or a byte is one-symbol text, as a `string` parameter takes it:
// `min('a')` and `min(b'a')` answer the rune `'a'`, the smallest symbol of that text. Two values that do not order raise the operator's
// `invalid_binary_operator`. A call that spreads always compares values: `min(xs...)` with one
// element answers that element, and with none raises `wrong_num_arguments`. Reading one argument as a sequence is the
// documented exception to
// [one argument is one thing](kavun:doc/design_principles#p-11-one-argument-is-one-thing-a-member-never-unpacks-a-collection).
//
// ```go
// min(3, 1, 2)             // => 1
// min("banana", "apple")   // => "apple"
// min([3, 1, 2])           // => 1 — one sequence: its smallest element
// min("cab")               // => 'a'
// [[3, 1], [2]].map(min)   // => [1, 2]
// [4, 2, 5].reduce(9, min) // => 2
// min([])                  // Error: not_found
// min(5)                   // Error: invalid_argument_type
// min([[3, 1]]...)         // => [3, 1] — a spread: one value, compared with nothing
// min()                    // Error: wrong_num_arguments
// ```
//
//kavun:builtin min slot=43 pure func(string | runes | bytes | array | range xs) | func(any a, any b, any ...rest) any
func builtinMin(vm core.VM, args []core.Value) (core.Value, error) {
	if len(args) == 1 {
		return minMaxOfSequence(vm, members.Min, args[0])
	}
	return minMaxReduce(args, tokens.Less)
}

// Answer the largest element of one sequence, or the largest of two or more arguments; see [`min`](#min).
//
// ```go
// max(3, 1, 2)             // => 3
// max([3, 1, 2])           // => 3
// [[3, 1], [2]].map(max)   // => [3, 2]
// max([])                  // Error: not_found
// ```
//
//kavun:builtin max slot=44 pure func(string | runes | bytes | array | range xs) | func(any a, any b, any ...rest) any
func builtinMax(vm core.VM, args []core.Value) (core.Value, error) {
	if len(args) == 1 {
		return minMaxOfSequence(vm, members.Max, args[0])
	}
	return minMaxReduce(args, tokens.Greater)
}

// minMaxTypes is the declared type of min's and max's one sequence xs.
const minMaxTypes = "string | runes | bytes | array | range"

// slotMin and slotMax are the frozen builtin slots of min and max (their //kavun:builtin directives).
const slotMin, slotMax = 43, 44

// isFreeMinMax reports whether fn is the free builtin min or max — the callee VALUE, compared with the registered
// entries themselves, so an alias (f := min) is it and a script or embedder binding of the name is not. The VM gives
// a call of it that spreads the values reading whatever the count: min(xs...) with one element answers that element.
func isFreeMinMax(fn *core.BuiltinFunction) bool {
	return fn == core.BuiltinFunctions[slotMin] || fn == core.BuiltinFunctions[slotMax]
}

// minMaxOfSequence answers the one-argument reading of min / max: the receiver's own member (id, through the
// member dispatch), so the free form and xs.min() cannot drift. xs is declared `string | runes | bytes | array |
// range`, a rune or a byte read as its one-symbol text (a string); a host type is called when its pure table entry exists — the
// builtin is pure, and a record's or a module's name path could reach any function. Any other value raises; the advice to pass two values or call the member is given only for a value that orders (xs < xs
// answers), where min(a, b) works — a dict, record, module, function or undefined gets none. An empty sequence's not_found keeps its kind,
// with the hint naming the member form's default, which the free form does not take.
func minMaxOfSequence(vm core.VM, id member.ID, xs core.Value) (core.Value, error) {
	name := id.String()
	switch xs.Type {
	case value.Rune, value.Byte: // a string parameter takes a symbol as its one-symbol text
		s, _ := xs.AsString()
		xs = core.NewStringValue(s)
	}
	ms := core.ValueTypes[xs.Type].Methods
	sequence := xs.Type == value.String || xs.Type == value.Runes || xs.Type == value.Bytes || xs.Type == value.Array ||
		xs.Type == value.IntRange || xs.IsUserDefined()
	if !sequence || int(id) >= len(ms) || ms[id].Fn == nil || !ms[id].Pure {
		e := errs.NewParameterTypeError(name, "xs", minMaxTypes, core.DeclaredTypeName(xs))
		if _, oerr := xs.BinaryOp(tokens.Less, xs); oerr == nil {
			e.Hint = core.FreeMinMaxOneHint(name) // a value that orders: min(a, b) is what was meant
		}
		return core.Undefined, e
	}
	r, err := xs.CallMember(vm, id, name, nil)
	if err != nil {
		return core.Undefined, core.FreeMinMaxEmptyHint(err, name)
	}
	return r, nil
}

// minMaxReduce answers min / max of two or more arguments (the dispatcher has refused fewer than one, and one is
// the sequence reading).
func minMaxReduce(args []core.Value, op token.Token) (core.Value, error) {
	best := args[0]
	for i := 1; i < len(args); i++ {
		better, err := args[i].BinaryOp(op, best)
		if err != nil {
			return core.Undefined, err
		}
		bt, terr := better.IsTrue()
		if terr != nil {
			return core.Undefined, terr
		}
		if bt {
			best = args[i]
		}
	}

	return best, nil
}

// Wrap `payload` as an error value; with `fatal` true, raising it bypasses every `recover()`.
//
// ```go
// error("msg")                                 // error value with a string payload
// error({code: 42})                            // error value with a structured payload
// ```
//
// `error(...)` requires at least one argument (an error without a payload carries no information — and note every
// error value is truthy).
//
//kavun:builtin error slot=33 pure func(any payload[, bool fatal]) error
func builtinError(vm core.VM, args []core.Value) (core.Value, error) {
	switch len(args) {
	case 1:
		if args[0].Type == value.Error {
			return args[0], nil
		}
		return core.NewErrorValue(args[0], core.KindUser, errs.CategoryUser, false), nil
	case 2:
		if args[1].Type != value.Bool {
			return core.Undefined, errs.NewParameterTypeError("error", "fatal", "bool", core.DeclaredTypeName(args[1]))
		}
		fatal, _ := args[1].AsBool()
		if args[0].Type == value.Error {
			o := (*core.Error)(args[0].Ptr)
			if o.Fatal == fatal {
				return args[0], nil
			}
			return o.WithFatal(fatal), nil
		}
		return core.NewErrorValue(args[0], core.KindUser, errs.CategoryUser, fatal), nil
	default:
		return core.Undefined, core.ErrArgCount
	}
}

// Raise `err` — wrapped as an error first if it is not one — so a deferred `recover()` can catch it.
//
// ```go norun — a signature summary
// raise(err)                                   // raise an error so a deferred recover() can catch it
// ```
//
//kavun:builtin raise slot=40 impure func(any err[, bool fatal]) undefined
func builtinRaise(vm core.VM, args []core.Value) (core.Value, error) {
	var val core.Value
	switch len(args) {
	case 1:
		val = args[0]
		if val.Type != value.Error {
			val = core.NewErrorValue(val, core.KindUser, errs.CategoryUser, false)
		}
	case 2:
		if args[1].Type != value.Bool {
			return core.Undefined, errs.NewParameterTypeError("raise", "fatal", "bool", core.DeclaredTypeName(args[1]))
		}
		fatal, _ := args[1].AsBool()
		if args[0].Type == value.Error {
			val = (*core.Error)(args[0].Ptr).WithFatal(fatal)
		} else if fatal {
			val = core.NewErrorValue(args[0], core.KindUser, errs.CategoryUser, true)
		} else {
			val = core.NewErrorValue(args[0], core.KindUser, errs.CategoryUser, false)
		}
	default:
		return core.Undefined, core.ErrArgCount
	}
	return core.Undefined, newRaisedError(val)
}

// Answer `undefined` when `cond` is true; otherwise raise a recoverable error of kind `requirement` carrying `payload`
// untouched.
//
// ```go norun — a signature summary
// require(cond, payload)                       // input check: undefined if cond is true, else raise kind "requirement"
// ```
//
//kavun:builtin require slot=52 impure func(any cond, any payload) undefined
func builtinRequire(vm core.VM, args []core.Value) (core.Value, error) {
	// Not pure: whether it raises depends on runtime state, so the optimizer must never fold it away.
	ok, err := args[0].IsTrue()
	if err != nil {
		return core.Undefined, err
	}
	if ok {
		return core.Undefined, nil
	}
	return core.Undefined, newRaisedError(
		core.NewErrorValue(args[1], errs.KindRequirement, errs.CategoryRequirement, false))
}

// Inside a deferred function, answer the in-flight error and stop the unwinding; otherwise `undefined`.
//
// ```go
// recover()                                    // inside a deferred function, return & clear the in-flight error
// ```
//
// It must be called directly inside the deferred function — any indirection answers `undefined`.
//
//kavun:builtin recover slot=41 impure func() any
func builtinRecover(vm core.VM, args []core.Value) (core.Value, error) {
	return vm.Recover(), nil
}

// Build a `range`: empty with no argument, from a range or a components record, or from `start`, `stop` and an
// optional `step`.
//
// ```go
// range({start: 1, stop: 4})  // => range(1, 4) — rebuilds from a components record
// range(1..4)                 // => range(1, 4) — a range answers itself: it is immutable, so it is its own copy
// ```
//
// ```go
// range(0, 10)                                 // range(start, stop[, step]) — sugar: 0..10, 0..10:step
// ```
//
// `start`, `stop` and `step` are int parameters: an `int`, a `byte` or a `bool` (0 / 1); a `float`, a `decimal` and
// text raise whatever their value (`int(f)`, `int(s)` convert). The range literal `a..b` reads its bounds the same
// way. The fields of a components record are read the same way, but the record is the conversion's input: a field
// of another type or a step that is not positive raises `conversion`, naming the field (`r.start`, `r.step`), and
// so does a range an int cannot count, naming the range.
//
// ```go
// range(byte(1), 3)            // => range(1, 3)
// range(0, true)               // => range(0, 1)
// range(int("1"), 3)           // => range(1, 3)
// range(5)                     // Error: conversion: cannot convert int to range — one int is no count: range(0, 5)
// range(1.0, 3)                // Error: invalid_argument_type
// range("1", 3)                // Error: invalid_argument_type
// range({start: 1.5, stop: 4}) // Error: conversion: r.start is float, not an int
// range({start: 0, stop: 4, step: 0}) // Error: conversion: r.step must be greater than 0, got 0
// 0.."2"                       // Error: invalid_argument_type
// ```
//
//kavun:builtin range slot=30 pure func() | func(any x) | func(int start, int stop, int step = 1) range
func builtinRange(vm core.VM, args []core.Value) (core.Value, error) {
	numArgs := len(args)
	switch numArgs {
	case 0:
		// range() is the type's zero form — the empty range — so generic code can
		// spell "the zero value of range" the way it can for every other type
		return core.NewIntRangeValue(0, 0, 1), nil
	case 1:
		// one argument is the conversion, which takes any value: a range answers itself (a constructor on its own
		// type copies, and an immutable value is its own copy); a components MAP rebuilds the range: {start,
		// stop[, step]}, strict keys; anything else has no range — one int is no count form (range(0, n) is) —
		// and raises conversion, as every free conversion does
		var m map[string]core.Value
		switch args[0].Type {
		case value.IntRange:
			return args[0], nil
		case value.Dict:
			m = (*core.Dict)(args[0].Ptr).Elements
		case value.Record:
			m = (*core.Record)(args[0].Ptr).Elements
		case value.Undefined:
			return core.Undefined, errs.NewConversionError(args[0].TypeName(), "range", "value is missing")
		default:
			return core.Undefined, errs.NewConversionError(core.DeclaredTypeName(args[0]), "range", "no conversion exists")
		}
		return core.RangeFromComponents(core.StaticTypeName(args[0].Type), m) // "dict" / "record"
	case 2, 3:
	default:
		return core.Undefined, core.ErrArgCount
	}

	start, err := core.IntArg("range", "start", args[0])
	if err != nil {
		return core.Undefined, err
	}

	stop, err := core.IntArg("range", "stop", args[1])
	if err != nil {
		return core.Undefined, err
	}

	step := int64(1)
	if numArgs == 3 {
		step, err = core.IntArg("range", "step", args[2])
		if err != nil {
			return core.Undefined, err
		}
	}

	return core.NewIntRange(start, stop, step)
}

// Render one value, or fill a template's placeholders from `args`.
//
// ```go norun — a signature summary
// format(x); format(template, args)            // render one value / runtime template formatting (see below)
// ```
//
// ```go
// format("hello {x} from {y}!", {x: "Kavun", y: "Kherson"})  // => "hello Kavun from Kherson!"
// format("hello {0} from {1}!", ["Kavun", "Kherson"])        // => "hello Kavun from Kherson!"
// format("pi = {x:.3f}", {x: 3.14159})                       // => "pi = 3.142"
// format("n = {x:{fmt}}", {x: 42, fmt: "05d"})               // => "n = 00042"
// ```
//
// `format(template, args)` is the runtime counterpart to f-strings. The template uses the same `{name}` / `{0}`
// placeholder syntax and the same [Format Mini-Language](kavun:doc/format_mini_language) for `:fspec`. `args` must be an
// `array` (for indexed placeholders) or a `dict` / `record` (for named placeholders); the two modes cannot be mixed
// in one template, and expressions are not allowed inside `{...}`. See [`format`](kavun:doc/format_function) for the full
// reference.
//
//kavun:builtin format slot=29 pure func(any x) | func(string template, array | dict | record args) string
func builtinFormat(vm core.VM, args []core.Value) (core.Value, error) {
	// one operation graded by arity: format(x) renders any value (a template
	// with nothing to fill is its own rendering) — the render's callable form,
	// and record's render spelling; format(tmpl, args) fills placeholders
	if len(args) > 2 {
		return core.Undefined, core.ErrArgCount
	}
	if len(args) == 1 {
		out, err := args[0].Format(fspec.FormatSpec{})
		if err != nil {
			return core.Undefined, err
		}
		return core.NewStringValue(out), nil
	}
	tmplStr, err := core.TextArg("format", "template", args[0])
	if err != nil {
		return core.Undefined, err
	}

	var arr []core.Value
	var dict map[string]core.Value
	switch args[1].Type {
	case value.Array:
		arr = (*core.Array)(args[1].Ptr).Elements
	case value.Dict:
		dict = (*core.Dict)(args[1].Ptr).Elements
	case value.Record:
		dict = (*core.Record)(args[1].Ptr).Elements
	default:
		return core.Undefined, errs.NewParameterTypeError("format", "args", "array | dict | record", core.DeclaredTypeName(args[1]))
	}

	tmpl, err := fspec.ParseTemplate(tmplStr)
	if err != nil {
		return core.Undefined, errs.FromFormatSpecError("format", err)
	}

	switch tmpl.Mode {
	case fspec.TemplateModeIndexed:
		if args[1].Type != value.Array {
			return core.Undefined, errs.NewInvalidValueError(fmt.Sprintf("(format) an indexed template takes args as an array, got %s", core.DeclaredTypeName(args[1])))
		}
	case fspec.TemplateModeNamed:
		if args[1].Type == value.Array {
			return core.Undefined, errs.NewInvalidValueError(fmt.Sprintf("(format) a named template takes args as a dict or a record, got %s", core.DeclaredTypeName(args[1])))
		}
	}

	lookup := func(seg fspec.TemplateSegment) (core.Value, error) {
		if tmpl.Mode == fspec.TemplateModeIndexed {
			if seg.Index < 0 || seg.Index >= len(arr) {
				return core.Undefined, errs.NewIndexOutOfBoundsError("format", seg.Index, len(arr))
			}
			return arr[seg.Index], nil
		}
		v, ok := dict[seg.Name]
		if !ok {
			return core.Undefined, errs.NewInvalidValueError(fmt.Sprintf("format: missing key %q", seg.Name))
		}
		return v, nil
	}

	lookupRef := func(seg fspec.TemplateSegment) (core.Value, error) {
		if tmpl.Mode == fspec.TemplateModeIndexed {
			if seg.SpecRefIndex < 0 || seg.SpecRefIndex >= len(arr) {
				return core.Undefined, errs.NewIndexOutOfBoundsError("format spec ref", seg.SpecRefIndex, len(arr))
			}
			return arr[seg.SpecRefIndex], nil
		}
		v, ok := dict[seg.SpecRefName]
		if !ok {
			return core.Undefined, errs.NewInvalidValueError(fmt.Sprintf("format: missing spec ref key %q", seg.SpecRefName))
		}
		return v, nil
	}

	var sb strings.Builder
	for _, seg := range tmpl.Segments {
		if seg.Kind == fspec.TemplateLiteral {
			sb.WriteString(seg.Literal)
			continue
		}
		val, err := lookup(seg)
		if err != nil {
			return core.Undefined, err
		}
		spec := seg.Spec
		if seg.HasSpec && seg.SpecIsRef {
			refVal, err := lookupRef(seg)
			if err != nil {
				return core.Undefined, err
			}
			// the spec is text (string, runes, bytes, rune or byte), as for the format member; it is a part of the
			// accepted args, so another type is a value check (core.PartError, P-28): invalid_value naming the part
			ref := "args." + seg.SpecRefName
			if tmpl.Mode == fspec.TemplateModeIndexed {
				ref = fmt.Sprintf("args[%d]", seg.SpecRefIndex)
			}
			specStr, err := core.TextArg("format", ref, refVal)
			if err != nil {
				return core.Undefined, core.PartError(err)
			}
			parsed, ferr := fspec.Parse(specStr)
			if ferr != nil {
				return core.Undefined, errs.FromFormatSpecError("format", ferr)
			}
			spec = parsed
		}
		out, ferr := val.Format(spec)
		if ferr != nil {
			return core.Undefined, ferr
		}
		sb.WriteString(out)
	}
	return core.NewStringValue(sb.String()), nil
}

// Answer a deep, mutable copy of `x`.
//
// ```go norun — a signature summary
// copy(x)                                      // deep mutable copy
// ```
//
// `copy`/`freeze` work on every type except `undefined` (absence has no identity to copy).
//
//kavun:builtin copy slot=1 pure func(any x) any
func builtinCopy(vm core.VM, args []core.Value) (core.Value, error) {
	// absence has no identity to copy; handle missing data explicitly (is_undefined)
	if args[0].Type == value.Undefined {
		return core.Undefined, absentArgError("copy")
	}
	return args[0].Copy(true)
}

// absentArgError is copy's and freeze's (name) refusal of undefined: x is declared any, but absence has no identity
// to copy or freeze — invalid_argument_type, worded as the exception it is (no declared type to name).
func absentArgError(name string) error {
	e := errs.NewParameterTypeError(name, "x", "", "undefined")
	e.Message = fmt.Sprintf("(%s) argument x expects a value, got undefined", name)
	return e
}

// Answer a shallow, mutable copy of an `array`, `dict` or `record`.
//
// ```go norun — a signature summary
// copy_shallow(x)                              // shallow mutable copy (array/dict/record only — elsewhere unobservable)
// ```
//
//kavun:builtin copy_shallow slot=2 pure func(array | dict | record x) array | dict | record
func builtinCopyShallow(vm core.VM, args []core.Value) (core.Value, error) {
	// the twin exists only where the distinction is observable: the types whose
	// elements can themselves be containers
	switch args[0].Type {
	case value.Array, value.Dict, value.Record:
		return args[0].Copy(false)
	}
	if args[0].IsUserDefined() { // a host type: its Copy hook
		return args[0].Copy(false)
	}
	return core.Undefined, errs.NewParameterTypeError("copy_shallow", "x", "array | dict | record", core.DeclaredTypeName(args[0]))
}

// Answer a deep-immutable copy of `x`, leaving the source untouched.
//
// ```go norun — a signature summary
// freeze(x)                                    // deep copy, then deep-immutable; source untouched
// ```
//
// `freeze`/`freeze_shallow` differ in shape because immutability lives on the value header, not the shared body:
// `freeze(x)` detaches first (a deep copy) and marks the clone immutable, never affecting other bindings;
// `freeze_shallow(x)` returns `x` with its own header flagged — the caller must reassign
// (`x = freeze_shallow(x)`), and a sibling binding that still points at the same body stays mutable.
//
//kavun:builtin freeze slot=48 pure func(any x) any
func builtinFreeze(vm core.VM, args []core.Value) (core.Value, error) {
	// absence has no mutability; freezing it was a header-flag artifact
	if args[0].Type == value.Undefined {
		return core.Undefined, absentArgError("freeze")
	}
	return args[0].Freeze()
}

// Answer `x` with its own header marked immutable; see [`freeze`](#freeze).
//
// ```go norun — a signature summary
// freeze_shallow(x)                            // x, header marked immutable; needs `x = freeze_shallow(x)` to stick
// ```
//
//kavun:builtin freeze_shallow slot=49 pure func(array | dict | record x) array | dict | record
func builtinFreezeShallow(vm core.VM, args []core.Value) (core.Value, error) {
	switch args[0].Type {
	case value.Array, value.Dict, value.Record:
		return args[0].ToImmutable()
	}
	if args[0].IsUserDefined() { // a host type: its header
		return args[0].ToImmutable()
	}
	return core.Undefined, errs.NewParameterTypeError("freeze_shallow", "x", "array | dict | record", core.DeclaredTypeName(args[0]))
}

// Convert `x` to a `string`, or build `count` copies of it; with no argument, `""`.
//
// ```go
// string(99)            // => "99"
// string(bytes([0x61, 0x80])) // => "a\x80" — total: the octets as they are, exactly .string()
// string(undefined)     // Error: conversion — absence has no textual form
// ```
//
//kavun:builtin string slot=5 pure func([any x[, int count]]) string
func builtinString(vm core.VM, args []core.Value) (core.Value, error) {
	// .string() is a CONVERSION — the receiver's text content — not the render:
	// dict/record/callables have no text content and raise; format(x) renders.
	// string(x, n) is the count form: convert, then repeat the content n times.
	if len(args) == 2 {
		r, err := builtinString(vm, args[:1])
		if err != nil {
			return core.Undefined, err
		}
		return ctorRepeat(vm, "string", r, args[1])
	}
	return convertBuiltin(vm, members.String, args, core.EmptyString, nil, func(src core.Value) (core.Value, bool) {
		s, ok := src.AsString()
		return core.NewStringValue(s), ok
	})
}

// Convert `x` to `runes`, or build `count` copies of it; with no argument, empty `runes`.
//
// ```go
// runes("abc")          // => u"abc"
// ```
//
//kavun:builtin runes slot=36 pure func([any x[, int count]]) runes
func builtinRunes(vm core.VM, args []core.Value) (core.Value, error) {
	// mirrors .string() as symbols on every receiver that has text content —
	// note runes(65) is the CONVERSION runes("65"), never sizing; runes(x, n)
	// is the count form: convert, then repeat the content n times.
	if len(args) == 2 {
		r, err := builtinRunes(vm, args[:1])
		if err != nil {
			return core.Undefined, err
		}
		return ctorRepeat(vm, "runes", r, args[1])
	}
	return convertBuiltin(vm, members.Runes, args, core.NewRunesValue(nil, false), nil, func(src core.Value) (core.Value, bool) {
		s, ok := src.AsString()
		return core.NewRunesValue(text.DecodeText(s), false), ok
	})
}

// Convert `x` to `bytes`, or build `count` copies of it; with no argument, empty `bytes`.
//
// ```go
// bytes(b"ab")          // => bytes([97, 98]) — mutable; the literal itself stays an immutable constant
// ```
//
//kavun:builtin bytes slot=10 pure func([any x[, int count]]) bytes
func builtinBytes(vm core.VM, args []core.Value) (core.Value, error) {
	// bytes(x) is the CONVERSION — x's content as octets; a byte is one octet, a rune its UTF-8
	// encoding. bytes(int) RAISES: bytes plays a double role (ASCII text vs memory chunk), so an
	// int argument is ambiguous — spell the octet explicitly (bytes(b'A')) or the text (bytes("65")).
	// bytes(x, n) is the count form: convert, then repeat the content n times — the old sizing
	// form's spelling is an explicit fill, bytes(b'\x00', 5).
	if len(args) == 2 {
		r, err := builtinBytes(vm, args[:1])
		if err != nil {
			return core.Undefined, err
		}
		return ctorRepeat(vm, "bytes", r, args[1])
	}
	return convertBuiltin(vm, members.Bytes, args, core.NewBytesValue(nil, false), nil, func(src core.Value) (core.Value, bool) {
		b, ok := src.AsBytes()
		return core.NewBytesValue(b, false), ok
	})
}

// Convert `x` to an `array`, or build `count` copies of it as elements; with no argument, `[]`.
//
// ```go
// array([1, 2])         // => [1, 2] — a NEW array: writing into it never touches the argument
// ```
//
//kavun:builtin array slot=42 pure func([any x[, int count]]) array
func builtinArray(vm core.VM, args []core.Value) (core.Value, error) {
	// Two arities, two operations. array(x) is "represent x as a sequence": a convertible
	// (text, range, map entries) DECOMPOSES into its elements, anything else is one element —
	// array(5) is [5]; undefined raises (a conversion slot). array(x, n) is "n copies of x as
	// ONE element" — the never-spreading (push-family) reading, exactly [x].repeat(n):
	// array("ab", 2) is ["ab", "ab"], and undefined IS allowed there — array(undefined, 5)
	// is the explicit preallocation. The decomposing repetition is spelled convert-then-repeat:
	// array("ab").repeat(2).
	if len(args) == 2 {
		wrapped := core.NewArrayValue([]core.Value{args[0]}, false)
		return ctorRepeat(vm, "array", wrapped, args[1])
	}
	return convertBuiltin(vm, members.Array, args, core.NewArrayValue(nil, false), isRecordType, func(src core.Value) (core.Value, bool) {
		if src.Type == value.Record {
			// a map's conversion elements are its entries, key-sorted — as dict.array() answers
			return core.NewArrayValue(core.MapToSortedEntries((*core.Record)(src.Ptr).Elements), false), true
		}
		// an embedder type without the member: its sequence reading, else one element
		if elems, ok := src.AsArray(); ok {
			return core.NewArrayValue(elems, false), true
		}
		return core.NewArrayValue([]core.Value{src}, false), true
	})
}

// isRecordType is the free-only edge of the conversions a record reaches only through the free form: a record has
// no members.
func isRecordType(t uint8) bool {
	return t == value.Record
}

// Convert `x` to a `dict`; with no argument, the empty dict; see [the outliers](#dictrecord-are-outliers).
//
//kavun:builtin dict slot=21 pure func([any x]) dict
func builtinDict(vm core.VM, args []core.Value) (core.Value, error) {
	return convertBuiltin(vm, members.Dict, args, core.NewDictValue(nil, false), isRecordType, func(src core.Value) (core.Value, bool) {
		if src.Type == value.Record {
			return core.RecordToDict(src, false), true
		}
		return core.Undefined, false
	})
}

// Convert `x` to a `record`; with no argument, the empty record; see [the outliers](#dictrecord-are-outliers).
//
//kavun:builtin record slot=46 pure func([any x]) record
func builtinRecord(vm core.VM, args []core.Value) (core.Value, error) {
	return convertBuiltin(vm, members.Record, args, core.NewRecordValue(nil, false), isRecordType, func(src core.Value) (core.Value, bool) {
		if src.Type == value.Record {
			return ctorSameType(src)
		}
		return core.Undefined, false
	})
}

// Convert `x` to a `time`, or read `text` under a `layout`; with no argument, the zero time (unix 0, UTC).
//
// ```go
// time("2024-01-01")    // time value (the canonical grammar; anything else names its layout)
// time("01/02/2024", "%d/%m/%Y")  // time value -- the second argument is the layout
// ```
//
//kavun:builtin time slot=11 pure func([any x]) | func(string text, string layout) time
func builtinTime(vm core.VM, args []core.Value) (core.Value, error) {
	if err := checkTextLayoutReading("time", args); err != nil {
		return core.Undefined, err
	}
	if len(args) == 2 {
		text, layout, err := textLayoutArgs("time", args)
		if err != nil {
			return core.Undefined, err
		}
		t, err := core.ParseTimeLayout(text, layout)
		if err != nil {
			var le *core.LayoutError
			if errors.As(err, &le) {
				return core.Undefined, errs.NewInvalidValueError("(time) " + err.Error())
			}
			return core.Undefined, errs.NewConversionError(args[0].TypeName(), "time", err.Error())
		}
		return core.NewTimeValue(t), nil
	}
	// a record's components rebuild the instant, as dict.time() does for a dict; unknown keys
	// raise inside TimeFromComponents, so a typo never silently means year 1
	if len(args) == 1 && args[0].Type == value.Record {
		t, err := core.TimeFromComponents("record", (*core.Record)(args[0].Ptr).Elements)
		if err != nil {
			return core.Undefined, err
		}
		return core.NewTimeValue(t), nil
	}
	return convertBuiltin(vm, members.Time, args, core.NewTimeValue(core.ZeroTime), nil, func(src core.Value) (core.Value, bool) {
		t, ok := src.AsTime()
		return core.NewTimeValue(t), ok
	})
}

// Convert `x` to a `date`, or read `text` under a `layout`; with no argument, `1970-01-01`.
//
//kavun:builtin date slot=53 pure func([any x]) | func(string text, string layout) date
func builtinDate(vm core.VM, args []core.Value) (core.Value, error) {
	if err := checkTextLayoutReading("date", args); err != nil {
		return core.Undefined, err
	}
	if len(args) == 2 {
		text, layout, err := textLayoutArgs("date", args)
		if err != nil {
			return core.Undefined, err
		}
		d, err := core.ParseDateLayout(text, layout)
		if err != nil {
			var le *core.LayoutError
			if errors.As(err, &le) {
				return core.Undefined, errs.NewInvalidValueError("(date) " + err.Error())
			}
			return core.Undefined, errs.NewConversionError(args[0].TypeName(), "date", err.Error())
		}
		return core.DateValue(d), nil
	}
	// a record's components build the date, as dict.date() does for a dict
	if len(args) == 1 && args[0].Type == value.Record {
		d, err := core.DateFromComponents("record", (*core.Record)(args[0].Ptr).Elements)
		if err != nil {
			return core.Undefined, err
		}
		return core.DateValue(d), nil
	}
	return convertBuiltin(vm, members.Date, args, core.DateValue(core.ZeroDate), nil, func(src core.Value) (core.Value, bool) {
		d, ok := src.AsDate()
		return core.DateValue(d), ok
	})
}

// Convert `x` to a `uuid`; with no argument, the Nil uuid.
//
// Text (`string`, `runes`) is parsed in the four spellings of [uuid](kavun:type/uuid#construction); `bytes` must be
// exactly the 16 raw octets. Anything else raises.
//
// ```go
// uuid("F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6")   // => uuid("f81d4fae-7dec-11d0-a765-00a0c91e6bf6")
// uuid()                                         // => uuid("00000000-0000-0000-0000-000000000000")
// uuid("bad")                                    // Error: conversion
// uuid(1)                                        // Error: conversion
// ```
//
//kavun:builtin uuid slot=55 pure func([any x]) uuid
func builtinUUID(vm core.VM, args []core.Value) (core.Value, error) {
	// no host-type fallback: no As* hook reads a uuid, so a type without the member has no conversion
	return convertBuiltin(vm, members.Uuid, args, core.UUIDValue(uuid.Nil()), nil, func(core.Value) (core.Value, bool) {
		return core.Undefined, false
	})
}

// Convert `x` to a [`regex`](kavun:type/regex); with no argument, the empty pattern.
//
// Text (`string`, `runes`, `bytes`) is compiled as RE2 syntax; a pattern that does not compile raises `conversion`.
// A `regex` answers itself. Anything else raises. It is for a pattern built at run time: a constant pattern is the
// literal `re"…"`, which the compiler compiles.
//
// ```go
// regex("[0-9]+")          // => regex("[0-9]+")
// regex("[0-9]+") == re"[0-9]+"   // => true
// regex()                  // => regex("")
// regex("(")               // Error: conversion
// regex(1)                 // Error: conversion
// ```
//
//kavun:builtin regex slot=57 pure func([any x]) regex
func builtinRegex(vm core.VM, args []core.Value) (core.Value, error) {
	// no host-type fallback: no As* hook reads a regex, so a type without the member has no conversion
	return convertBuiltin(vm, members.Regex, args, core.EmptyRegexValue(), nil, func(core.Value) (core.Value, bool) {
		return core.Undefined, false
	})
}

// checkTextLayoutReading bounds the `func([any x]) | func(string text, string layout)` headers of time and date:
// three or more arguments are refused by count; two are the layout reading (textLayoutArgs).
func checkTextLayoutReading(name string, args []core.Value) error {
	if len(args) > 2 {
		return core.ErrArgCount
	}
	return nil
}

// textLayoutArgs reads the layout reading of time and date (name), `string text, string layout`: both text
// parameters, in order (TextArg: text, a rune or a byte).
func textLayoutArgs(name string, args []core.Value) (string, string, error) {
	text, err := core.TextArg(name, "text", args[0])
	if err != nil {
		return "", "", err
	}
	layout, err := core.TextArg(name, "layout", args[1])
	if err != nil {
		return "", "", core.WithoutHint(err) // a number's text is no layout
	}
	return text, layout, nil
}

// convertBuiltin implements the uniform free-constructor shape T([x]).
// T() is the zero value; T(x) is the conversion x.T(): when x's type has the conversion member, the free form
// calls it through the dispatcher, so the two spellings cannot drift. The free form never takes a default — the
// fallible-conversion idiom is the member's, where the receiver opts into recovery: x.T(default).
//
// What the member does not answer is free-only: an undefined argument (absence converts to nothing), a source
// freeEdge names (record, which has no members), and an embedder type without the member, whose hooks decide
// through conv. Anything else — a module-owned type and a module, whoever registered it, included — has no
// conversion.
func convertBuiltin(vm core.VM, id member.ID, args []core.Value, zero core.Value, freeEdge func(uint8) bool, conv func(core.Value) (core.Value, bool)) (core.Value, error) {
	l := len(args)
	if l == 0 {
		return zero, nil
	}
	if l > 1 {
		return core.Undefined, core.ErrArgCount
	}
	src := args[0]
	name := id.String()
	if src.Type == value.Undefined {
		e := errs.NewConversionError(src.TypeName(), name, "value is missing")
		if hasConversionMember(src, id) {
			e.Hint = core.ConversionDefaultHint(name) // undefined.int(0) answers the default
		}
		return core.Undefined, e
	}
	if hasConversionMember(src, id) {
		return src.CallMember(vm, id, name, nil)
	}
	if (freeEdge == nil || !freeEdge(src.Type)) && (!src.IsUserDefined() || core.ModuleByType(src.Type) != nil) {
		return core.Undefined, errs.NewConversionError(src.TypeName(), name, "no conversion exists")
	}
	if r, ok := conv(src); ok {
		return r, nil
	}
	return core.Undefined, errs.NewConversionError(src.TypeName(), name, "")
}

// hasConversionMember reports whether v's type answers the conversion member id. The name is the contract: type
// registration refuses a conversion-named entry that is not pure with the template `([default])`, so the entry's
// existence is enough. A module's function members are never conversions, whatever their name (registration does
// not hold a module's own type to the rule): of a module, only the universal array() is.
func hasConversionMember(v core.Value, id member.ID) bool {
	if id != members.Array && core.ModuleByType(v.Type) != nil {
		return false
	}
	ms := core.ValueTypes[v.Type].Methods
	return int(id) < len(ms) && ms[id].Fn != nil
}

// ctorSameType answers a constructor's same-type argument. A constructor CONSTRUCTS: `T(x)` where `x` is
// already a `T` builds a NEW, independent, mutable value rather than handing back the argument, so
// `b := array(a)` never writes through to `a` and `bytes(b"ab")` gives a writable body from a literal's
// shared constant. The copy is SHALLOW — exactly `x.copy_shallow()`: the elements are the values handed in,
// and a frozen element stays frozen. The deep spelling is `x.copy()`. Immutable types (string, the scalars)
// have no observable form of this: they cannot be written to and carry no identity, so their converters
// return the argument.
// PURE by contract: a fresh value that no one else holds is not external state.
func ctorSameType(src core.Value) (core.Value, bool) {
	c, err := src.Copy(false)
	if err != nil {
		return core.Undefined, false
	}
	return c, true
}

// ctorRepeat implements the sequence constructors' count form: T(x, n) is n copies of x-as-element.
// For the text types the element reading degenerates to content repetition (their elements are scalars
// only), so it is exactly T(x).repeat(n); array never spreads, so it is exactly [x].repeat(n). Both are
// implemented AS that member call, so the semantics and the non-negative check can never drift from repeat's;
// the count is read first, as the constructor name's int parameter count.
func ctorRepeat(vm core.VM, name string, seq core.Value, count core.Value) (core.Value, error) {
	n, err := core.IntArg(name, "count", count)
	if err != nil {
		return core.Undefined, err
	}
	return seq.CallMember(vm, members.Repeat, member.ID(members.Repeat).String(), []core.Value{core.IntValue(n)})
}

// Convert `x` to an `int`; with no argument, `0`.
//
// ```go
// int("42")             // => 42
// int("bad")            // Error: conversion: cannot convert string to int
// "bad".int(0)          // => 0 — explicit fallback: the member form's trailing default
// ```
//
//kavun:builtin int slot=6 pure func([any x]) int
func builtinInt(vm core.VM, args []core.Value) (core.Value, error) {
	return convertBuiltin(vm, members.Int, args, core.IntValue(0), nil, func(src core.Value) (core.Value, bool) {
		i, ok := src.AsInt()
		return core.IntValue(i), ok
	})
}

// Convert `x` to a `float`; with no argument, `0.0`.
//
// ```go
// float("3.14")         // => 3.14
// ```
//
//kavun:builtin float slot=8 pure func([any x]) float
func builtinFloat(vm core.VM, args []core.Value) (core.Value, error) {
	return convertBuiltin(vm, members.Float, args, core.FloatValue(0), nil, func(src core.Value) (core.Value, bool) {
		f, ok := src.AsFloat()
		return core.FloatValue(f), ok
	})
}

// Convert `x` to a `decimal`; with no argument, `0d`.
//
// ```go
// decimal("bad")        // Error: conversion — parse always raises on invalid input
// ```
//
//kavun:builtin decimal slot=34 pure func([any x]) decimal
func builtinDecimal(vm core.VM, args []core.Value) (core.Value, error) {
	return convertBuiltin(vm, members.Decimal, args, core.NewDecimalValue(dec128.Decimal0), nil, func(src core.Value) (core.Value, bool) {
		d, ok := src.AsDecimal()
		if ok && d.IsNaN() {
			// a NaN decimal is an error state, never a produced value
			return core.Undefined, false
		}
		return core.NewDecimalValue(d), ok
	})
}

// Convert `x` to a `bool` — exactly `x.bool()`; with no argument, `false`.
//
// ```go
// bool(0.0)             // => false — bool(x) is a numeric zero test / text parse
// bool("false")         // => false — parses; distinct from is_true("false"), which is true (non-empty)
// ```
//
//kavun:builtin bool slot=7 pure func([any x]) bool
func builtinBool(vm core.VM, args []core.Value) (core.Value, error) {
	// the conversion, not truthiness — the receiver's bool member answers it (a text parse, a numeric zero
	// test, ...); a type without the member raises. Truthiness is is_true(x) / !!x.
	return convertBuiltin(vm, members.Bool, args, core.False, nil, func(src core.Value) (core.Value, bool) {
		b, ok := src.AsBool()
		return core.BoolValue(b), ok
	})
}

// Convert `x` to a `byte` — exactly `x.byte()`; with no argument, `byte(0)`.
//
// ```go
// byte(999)             // Error: conversion — out of the octet range
// ```
//
//kavun:builtin byte slot=38 pure func([any x]) byte
func builtinByte(vm core.VM, args []core.Value) (core.Value, error) {
	// the conversion is the receiver's byte member (int, rune, byte); a type without the member raises
	return convertBuiltin(vm, members.Byte, args, core.ByteValue(0), nil, func(src core.Value) (core.Value, bool) {
		b, ok := src.AsByte()
		return core.ByteValue(b), ok
	})
}

// Convert `x` to a `rune`; with no argument, NUL.
//
// An `int` converts iff it is in the rune domain. A `byte` always converts, read as text: an ASCII octet is that
// symbol, a higher one its octet escape — the inverse of `rune.byte()`.
//
// ```go
// rune(65)             // => 'A'
// rune(b'A')           // => 'A'
// rune(b'\xe9')        // => '\udce9' — the octet's escape, never U+00E9
// rune(b'\xe9').byte() // => byte(233)
// rune(55296)          // Error: conversion
// ```
//
//kavun:builtin rune slot=9 pure func([any x]) rune
func builtinRune(vm core.VM, args []core.Value) (core.Value, error) {
	return convertBuiltin(vm, members.Rune, args, core.RuneValue(0), nil, func(src core.Value) (core.Value, bool) {
		c, ok := src.AsRune()
		return core.RuneValue(c), ok
	})
}

// Answer a `dict` sharing a record's storage; see [the outliers](#dictrecord-are-outliers).
//
//kavun:builtin dict_view slot=45 pure func([dict | record x]) dict
func builtinDictView(vm core.VM, args []core.Value) (core.Value, error) {
	l := len(args)
	if l == 0 {
		return core.NewDictValue(nil, false), nil
	}
	if l > 1 {
		return core.Undefined, core.ErrArgCount
	}

	switch args[0].Type {
	case value.Dict:
		return args[0], nil

	case value.Record:
		return core.RecordToDict(args[0], true), nil

	default:
		return core.Undefined, errs.NewParameterTypeError("dict_view", "x", "dict | record", core.DeclaredTypeName(args[0]))
	}
}

// Answer a `record` sharing a dict's storage; see [the outliers](#dictrecord-are-outliers).
//
//kavun:builtin record_view slot=47 pure func([dict | record x]) record
func builtinRecordView(vm core.VM, args []core.Value) (core.Value, error) {
	l := len(args)
	if l == 0 {
		return core.NewRecordValue(nil, false), nil
	}
	if l > 1 {
		return core.Undefined, core.ErrArgCount
	}

	switch args[0].Type {
	case value.Record:
		return args[0], nil

	case value.Dict:
		return core.DictToRecord(args[0], true), nil

	default:
		return core.Undefined, errs.NewParameterTypeError("record_view", "x", "dict | record", core.DeclaredTypeName(args[0]))
	}
}

// Answer the keys of a `dict` or a `record` as a new array, sorted — or the element names of an enum.
//
// For a dict it is [`d.keys()`](kavun:type/dict/keys); a record, which has no members, has its keys here. The name of
// an [enum](kavun:type/enum) is no value, but `keys(status)` is written with it: the names of its elements, in
// declaration order. Any other value raises.
//
// ```go
// keys({b: 2, a: 1})                // => ["a", "b"]
// keys(dict({z: 1, y: 2}))          // => ["y", "z"]
// type status = enum { pending, shipped }
// keys(status)                      // => ["pending", "shipped"]
// keys([1, 2])                      // Error: invalid_argument_type
// ```
//
//kavun:builtin keys slot=58 pure func(dict | record x) array
func builtinKeys(vm core.VM, args []core.Value) (core.Value, error) {
	if ks, ok := core.KeysOf(args[0]); ok {
		return ks, nil
	}
	return core.Undefined, errs.NewParameterTypeError("keys", "x", "dict | record", core.DeclaredTypeName(args[0]))
}

// Answer the values of a `dict` or a `record` as a new array, in `keys(x)` order — or the elements of an enum.
//
// For a dict it is [`d.values()`](kavun:type/dict/values). The name of an [enum](kavun:type/enum) is no value, but
// `values(status)` is written with it: its elements, in declaration order. Any other value raises.
//
// ```go
// values({b: 2, a: 1})              // => [1, 2]
// type status = enum { pending, shipped }
// values(status)                    // => [status.pending, status.shipped]
// values("ab")                      // Error: invalid_argument_type
// ```
//
//kavun:builtin values slot=59 pure func(dict | record x) array
func builtinValues(vm core.VM, args []core.Value) (core.Value, error) {
	if vs, ok := core.ValuesOf(args[0]); ok {
		return vs, nil
	}
	return core.Undefined, errs.NewParameterTypeError("values", "x", "dict | record", core.DeclaredTypeName(args[0]))
}

// Answer a `dict` or `record` without `key`, leaving `obj` untouched.
//
// ```go norun — a signature summary
// remove(obj, "key")                           // returns obj without "key"; does not mutate obj
// ```
//
//kavun:builtin remove slot=3 pure func(dict | record obj, string | enum key) dict | record
func builtinRemove(vm core.VM, args []core.Value) (core.Value, error) {
	return removeKey("remove", args, false)
}

// Remove `key` from a `dict` or `record` in place; see [`remove`](#remove).
//
// ```go norun — a signature summary
// remove_in_place(obj, "key")                  // mutates a record/dict in place
// ```
//
//kavun:builtin remove_in_place slot=4 impure func(dict | record obj, string | enum key) dict | record
func builtinRemoveInPlace(vm core.VM, args []core.Value) (core.Value, error) {
	return removeKey("remove_in_place", args, true)
}

// removeKey is remove / remove_in_place (name): obj a dict or a record, key text, a rune or a byte (a string
// parameter), both read before the removal. A host type's Delete hook reads its own key.
func removeKey(name string, args []core.Value, mutate bool) (core.Value, error) {
	obj := args[0]
	if obj.IsUserDefined() {
		return obj.Delete(args[1], mutate)
	}
	if obj.Type != value.Dict && obj.Type != value.Record {
		return core.Undefined, errs.NewParameterTypeError(name, "obj", "dict | record", core.DeclaredTypeName(obj))
	}
	key, err := core.KeyArg(name, "key", args[1])
	if err != nil {
		return core.Undefined, err
	}
	return obj.Delete(core.NewStringValue(key), mutate)
}
