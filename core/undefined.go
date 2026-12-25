package core

import (
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
)

const undefinedTypeName = value.UndefinedName

// The absence of a value.
//
// ## Overview
//
// `undefined` is what the language answers where there is nothing to answer: a soft read (`x[?k]`, `x.?name`), an
// absent part of a structured answer (`split_once` without the separator), a function that returns nothing. (A
// **selection** that finds nothing is not in that list — `[].first()` and `[1].index(5)` raise `not_found`, because
// an element can itself be `undefined` and the two cases must stay distinguishable. See
// [array § Overview](kavun:type/array#overview).) It is not an error and not a zero — it is *absence*, and it
// has the thinnest member surface in the language: **`format()`, `is_true()`, and the conversion members with a
// mandatory default** (`undefined.int(0)` → `0` — see [Absence and defaults](#absence-and-defaults)). Absence can
// be rendered, tested, and materialized with an explicit fallback, but there is no value there to operate on —
// which is why `copy` and `freeze` do not exist on it, as members or as free calls.
//
// ```go
// undefined.format()        // => "undefined"
// undefined.is_true()       // => false
// !!undefined               // => false
// type_name(undefined)      // => "undefined"
// undefined is undefined    // => true
// ```
//
// ## Where it appears
//
// ```go
// "abc".split_once("=")   // => ["abc", undefined, undefined] — an absent part of a structured answer
// {a: 1}.?b               // => undefined — a soft read
//
// f := func() { }          // no return value
// f()                      // => undefined
//
// g := func() any out { }  // a named result starts as undefined
// g()                      // => undefined — until the body (or a deferred handler) assigns it
// ```
//
// A selection that finds nothing is not absence: a locator miss (`[1, 2].index(9)`) and an aggregation on an empty
// sequence (`[].first()`) raise `not_found` unless a trailing default is given, which they then answer as-is —
// `[1, 2].index(9, -1)` → `-1`, `[].first(0)` → `0`, `[1, 2].index(9, undefined)` → `undefined`. A read of a missing part is not absence either:
// `d["missing"]` and `r.missing` raise (see [dict](kavun:type/dict) and [record](kavun:type/record)).
//
// ## Operators
//
// One rule governs everything here: `undefined` **answers questions about itself; any operator that needs its
// value raises** — an operation produces a valid value or raises, and absence is no exception. The test is "do we
// know the answer without knowing the value?":
//
// | operator | with `undefined` |
// | --- | --- |
// | `==` / `!=` | answers: `undefined` equals itself and nothing else |
// | `u in xs`, `u not in xs` | answer on an array: `undefined` is an element like any other, compared with `==`; a string, runes, bytes, a dict and a range raise `invalid_argument_type`, as for any argument of the wrong type |
// | `!u`, `if u`, `if u then a else b`, `u && x`, `u \|\| x`, `is_true(u)` | answer: `undefined` is falsy |
// | `u ?? x` | answers `x`, evaluated only then; any other value on the left is answered as it is |
// | `x ?= y` | assigns `y` when `x` is `undefined` |
// | `+` `-` `*` `/` `%`, `&` `\|` `^` `&^` `<<` `>>`, `<` `>` `<=` `>=` | raise `invalid_binary_operator`, with `undefined` on either side or both |
// | `+u`, `-u`, `^u` | raise `invalid_unary_operator` |
// | `x += y`, `x -= y`, …, `x++`, `x--` | raise as their operator does; the target keeps its value |
// | `xs in u`, `u[k]`, `u.name`, `u[i:j]`, `u()`, `for x in u` | raise: absence has no elements, no parts, nothing to call |
//
// ```go
// undefined == undefined     // => true
// undefined != undefined     // => false
// u := undefined
// u == 0                     // => false — absence equals nothing but itself
// undefined in [1, undefined] // => true — undefined is the element looked for
// undefined in "abc"         // Error: invalid_argument_type
// undefined in dict({a: 1})  // Error: invalid_argument_type
// undefined in (1..3)        // Error: invalid_argument_type
// undefined && true          // => false — && and || read undefined as falsy
// undefined || 5             // => true
// undefined ?? 5             // => 5
// undefined + 1              // Error: invalid_binary_operator: undefined + int — hint: undefined has no value: test for it with == / !=, or supply a fallback with ??
// "a" + undefined            // Error: invalid_binary_operator: string + undefined
// u < 1                      // Error: invalid_binary_operator: undefined < int (`undefined < 1` does not compile)
// -undefined                 // Error: invalid_unary_operator: - undefined
// +undefined                 // Error: invalid_unary_operator: + undefined
// ```
//
// Everything built on an operator follows it: `sum` and `avg` add, `min`, `max`, `sort`, `rsort`, `sort_by`,
// `rsort_by`, `min_by` and `max_by` compare with `<` / `>`, so an `undefined` element (or key) they meet raises
// (see [array](kavun:type/array)). On a one-element receiver they run no operator and answer that element:
// `[undefined].min()` and `[undefined].sum()` are `undefined`, while `[undefined, 1].min()` and
// `[undefined].avg()` (which divides) raise. An f-string formats its parts, so `f"{u}"` renders `undefined`.
//
// ```go
// [undefined].sum()          // => undefined
// [undefined].min()          // => undefined
// [undefined, 1].min()       // Error: invalid_binary_operator
// [undefined].avg()          // Error: invalid_binary_operator
// ```
//
// The ways out state what absence means: test for it, or replace it with a default.
//
// ```go
// r := {name: "Ann"}
// r.?age != undefined && r.?age >= 18   // => false — && stops before the comparison
// dict({name: "Ann"}).get("age", 0) + 1   // => 1 — the member's trailing default
// age := r.?age
// age ?= 0
// age + 1                               // => 1
// r.?age ?? 0                           // => 0 — the absence fallback
// r.?age.int(0) + 1                     // => 1 — the conversion member's default
// [3, undefined, 4].remove(undefined).sum()   // => 7
// ```
//
// The action plane raises too:
//
// ```go
//
//	1 in undefined          // Error: invalid_binary_operator — membership in an
//	                        // absent container is a program error, not an absent answer
//	u := undefined
//	u()                     // Error: not_callable
//	for x in undefined { }  // Error: not_iterable — absence has no elements,
//	                        // not zero of them; is_iterable(undefined) is false
//
// ```
//
// Indexing and selectors raise — there is no part to read, whatever the key or the name; only the members answer
// (`undefined.int` is a bound member). A slice is a read too: a strict one raises, and a soft bound answers
// `undefined`:
//
// ```go
// undefined[0]               // Error: key_not_found
// undefined["a"]             // Error: key_not_found
// undefined.a                // Error: invalid_selector
// undefined[?0]              // => undefined — a soft read answers the miss
// undefined.?a               // => undefined
// undefined[0:1]             // Error: key_not_found
// undefined[0:?1]            // => undefined
// undefined@(0)              // Error: key_not_found — the subset access reads its keys the same way
// undefined@(?0, ?1)         // => undefined — every key soft: nothing to narrow
// ```
//
// And since nothing is there to mutate, `is_immutable(undefined)` answers `true`.
//
// ## Absence and defaults
//
// `undefined` converts to nothing on its own: `int(undefined)` raises (`cannot convert undefined to int: value
// is missing`). But `undefined` carries **every conversion member** — `bool`, `byte`, `rune`, `int`, `float`,
// `decimal`, `time`, `date`, `uuid`, `string`, `runes`, `bytes`, `array`, `dict`, `record` — with a **mandatory default**, and
// the member answers the default. It materializes the absence with a fallback, and it replaces the
// test-for-undefined dance:
//
// ```go
// {a: 1}.?b.int(-1)           // => -1 — instead of: x := {a: 1}.?b; if x == undefined { ... }
// {a: 1}.?b.string("-")       // => "-"
// {a: 1}.?a.int(-1)           // => 1 — on a present value the member is the ordinary conversion
// ```
//
// The default is a value of the conversion's type, or `undefined`: a type the declared slot accepts is answered
// converted (`undefined.float(1)` answers `1.0`), any other raises `invalid_argument_type` naming `default`
// (`undefined.int("n/a")`). A default of the conversion's own type is answered **as-is**, and *as-is* includes
// identity: the default is **not copied**, so a
// container you pass as a default comes back as the very value you handed in, not a new one. This is the one
// place a conversion member does not construct, and deliberately — the default is a value you supplied, like
// the other branch of a conditional; nothing was converted, so nothing was built:
//
// ```go
// def := [1, 2]
// got := undefined.array(def)     // got IS def — the rescue answers your value
// got[0] = 9                      // def is [9, 2]
// array(def)                      // ... whereas the CONVERSION always builds a new array
// undefined.array(def.copy())     // say so explicitly when the default must be private
// undefined.float(1)              // => 1.0 — an accepted type, converted
// undefined.int("n/a")            // Error: invalid_argument_type — the default is an int, or undefined
// undefined.int(undefined)        // => undefined
// ```
//
// And the default is not optional here: with nothing to convert and no fallback there is nothing to answer, so
// the no-default form raises:
//
// ```go
// undefined.int()             // Error: conversion: cannot convert undefined to int: value is missing
// ```
//
// There is no free spelling of the rescue — constructors take one value, so `int(undefined, 0)` raises
// `wrong_num_arguments`; the default belongs to the conversion *member*.
//
//kavun:type undefined

var TypeUndefined = ValueTypeDescr{
	Name:         ConstHook(undefinedTypeName),                                  // PURE by contract
	String:       func(Value) string { return undefinedTypeName },               // PURE by contract
	Format:       undefinedTypeFormat,                                           // PURE by contract
	EncodeJSON:   func(Value) ([]byte, error) { return []byte("null"), nil },    // PURE by contract
	EncodeBinary: func(Value) ([]byte, error) { return []byte{}, nil },          // PURE by contract
	DecodeBinary: func(v *Value, _ []byte) error { *v = Undefined; return nil }, // IMPURE by contract (mutates target)
	Interface:    func(Value) any { return nil },                                // PURE by contract
	IsTrue:       Const2Hook[bool, error](false, nil),                           // PURE by contract

	// Undefined has no parts: an index or a selector on it is a miss (a strict read raises), whatever the key or
	// the name — only its members answer; a slice of it is a read like an index (soft bound: undefined). An
	// operator that needs its value raises, and so does the ACTION plane (call, iteration, membership, member calls).
	// Getting an iterator is an action, so IsIterable answers false and for-in raises.
	IsIterable: ConstHook(false), // PURE by contract

	Equal:               undefinedTypeEqual,                                                                 // PURE by contract
	UnaryOp:             undefinedTypeUnaryOp,                                                               // PURE by contract
	BinaryOp:            undefinedTypeBinaryOp,                                                              // PURE by contract
	AccessIndex:         func(Value, Value) (Value, bool, error) { return Undefined, false, nil },           // PURE by contract — a miss, whatever the key
	Gather:              func(VM, Value, []Value, []Value, []bool) (Value, error) { return Undefined, nil }, // PURE by contract — every key missed softly (a strict one raised): nothing to rebuild
	AccessNamedProperty: PropertyByLookup,                                                                   // PURE by contract — its members, else a miss
	Slice:               undefinedTypeSlice,                                                                 // PURE by contract
	SliceStep:           undefinedTypeSliceStep,                                                             // PURE by contract
	AsBool:              func(Value) (bool, bool) { return false, true },                                    // PURE by contract

	Methods: undefinedMethods,
}

// PURE by contract
func undefinedTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'v' {
		return undefinedTypeName, nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(undefinedTypeName, sp, fspec.AlignLeft), nil
	}
	if sp.Verb != 0 {
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}
	return fspec.ApplyGenerics(undefinedTypeName, sp, fspec.AlignLeft), nil
}

// PURE by contract. undefined has no parts: a strict slice of it raises, as a strict index does; with a soft bound
// (x[?lo:hi], x[lo:?hi]) it answers undefined.
func undefinedTypeSlice(vm VM, v Value, s Value, e Value, soft SliceSoft) (Value, error) {
	if soft != 0 {
		return Undefined, nil
	}
	return Undefined, undefinedSliceError(s, e, Undefined)
}

// PURE by contract
func undefinedTypeSliceStep(vm VM, v Value, s Value, e Value, step Value, soft SliceSoft) (Value, error) {
	if soft != 0 {
		return Undefined, nil
	}
	return Undefined, undefinedSliceError(s, e, step)
}

// undefinedSliceError is the error of a strict slice of undefined: key_not_found, the kind of a strict index of it,
// naming the slice as written.
func undefinedSliceError(s, e, step Value) error {
	bound := func(b Value) string {
		if b.Type == value.Undefined {
			return ""
		}
		return b.String()
	}
	slice := "[" + bound(s) + ":" + bound(e)
	if step.Type != value.Undefined {
		slice += ":" + step.String()
	}
	return errs.NewKeyNotFoundError("slice", slice+"]", undefinedTypeName)
}

func undefinedTypeEqual(v Value, other Value, _ bool) bool {
	// undefined is only equal to undefined
	return v.Type == other.Type
}

// PURE by contract. undefined answers questions about itself (==, != and membership never reach this hook); an
// operator that needs its value raises, whichever side it is on. Every other type hands an undefined operand over
// to this hook (it never matches undefined itself), so the refusal is the same for every pair.
func undefinedTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		return Undefined, undefinedOperandRefusal(op, other, v)
	}
	return Undefined, undefinedOperandRefusal(op, v, other)
}

// PURE by contract. A unary operator needs the value: it raises (`!` reads truthiness and never reaches here).
func undefinedTypeUnaryOp(vm VM, v Value, op token.Token) (Value, error) {
	return Undefined, undefinedUnaryRefusal(op, v)
}
