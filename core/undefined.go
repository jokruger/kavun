package core

import (
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
)

const undefinedTypeName = "undefined"

// The absence of a value.
//
// ## Overview
//
// `undefined` is what the language answers where there is nothing to answer: a locator miss, a function that
// returns nothing. (An **aggregation** on an empty sequence is not in that list — `[].first()`
// raises, because an element can itself be `undefined` and the two cases must stay distinguishable. See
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
// is_undefined(undefined)   // => true
// ```
//
// ## Where it appears
//
// ```go
// [1, 2].index(9)      // => undefined — a locator miss (never -1)
//
// f := func() { }      // no return value
// f()                  // => undefined
//
// g := func() out { }  // a named result starts as undefined
// g()                  // => undefined — until the body (or a deferred handler) assigns it
// ```
//
// A locator miss also takes an optional trailing default that replaces the `undefined` answer:
// `[1, 2].index(9, -1)` → `-1`. An aggregation on an empty sequence is not absence: it raises unless a trailing
// default is given, which it then answers — `[].first(0)` → `0`. A read of a missing part is not absence either:
// `d["missing"]` and `r.missing` raise (see [dict](kavun:type/dict) and [record](kavun:type/record)).
//
// ## Operators
//
// One rule governs everything here: `undefined` **propagates through operators and raises on the action plane**.
// Arithmetic, concatenation, ordering and slicing flow through and answer `undefined`. *Actions* — calling,
// membership, iteration, member calls — raise: absence performs nothing (`undefined.zz()` raises `invalid_method`;
// only its own members below answer). And `undefined` **has no parts**: an index or a selector on it reads a part
// that is not there, so it raises like any other missing part — and a soft read answers `undefined`.
//
// On the data plane, arithmetic, concatenation, and ordering answer `undefined` rather than raising — with
// equality as the one exception that answers a real `bool`:
//
// ```go
// undefined + 1              // => undefined
// undefined + "a"            // => undefined
// undefined - 1              // => undefined
// undefined < 1              // => undefined — ordering has no answer against absence
// undefined == undefined     // => true — the exception: equality is answerable
// undefined != undefined     // => false
// undefined == 0             // => false — absence equals nothing but itself
// undefined && true          // => undefined
// undefined || 5             // => 5 — the usual "fallback" spelling
// ```
//
// The action plane refuses instead of flowing:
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
// `decimal`, `time`, `date`, `string`, `runes`, `bytes`, `array`, `dict`, `record` — with a **mandatory default**, and
// the member answers the default. This is the terminal step of a propagated chain — materialize the absence with
// a fallback — and it replaces the test-for-undefined dance:
//
// ```go
// [1, 2].index(9).int(-1)     // => -1 — instead of: i := [1, 2].index(9); if i == undefined { ... }
// (undefined + 1).string("-") // => "-"
// [1, 2].index(2).int(-1)     // => 1 — on a present value the member is the ordinary conversion
// ```
//
// The default is answered **as-is** — an explicit opt-out, not a type-checked replacement value
// (`undefined.int("n/a")` answers `"n/a"`). *As-is* includes identity: the default is **not copied**, so a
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
	// the name — only its members answer; a slice of it is a read like an index (soft bound: undefined). It
	// propagates through operators and raises on the ACTION plane (call, iteration, membership, member calls).
	// Getting an iterator is an action, so IsIterable answers false and for-in raises.
	IsIterable: ConstHook(false), // PURE by contract

	Equal:               undefinedTypeEqual,                                                             // PURE by contract
	UnaryOp:             undefinedTypeUnaryOp,                                                           // PURE by contract
	BinaryOp:            undefinedTypeBinaryOp,                                                          // PURE by contract
	AccessIndex:         func(Value, Value) (Value, bool, error) { return Undefined, false, nil },       // PURE by contract — a miss, whatever the key
	Gather:              func(Value, []Value, []Value, []bool) (Value, error) { return Undefined, nil }, // PURE by contract — every key missed softly (a strict one raised): nothing to rebuild
	AccessNamedProperty: PropertyByLookup,                                                               // PURE by contract — its members, else a miss
	Slice:               undefinedTypeSlice,                                                             // PURE by contract
	SliceStep:           undefinedTypeSliceStep,                                                         // PURE by contract
	AsBool:              func(Value) (bool, bool) { return false, true },                                // PURE by contract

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
func undefinedTypeSlice(v Value, s Value, e Value, soft SliceSoft) (Value, error) {
	if soft != 0 {
		return Undefined, nil
	}
	return Undefined, undefinedSliceError(s, e, Undefined)
}

// PURE by contract
func undefinedTypeSliceStep(v Value, s Value, e Value, step Value, soft SliceSoft) (Value, error) {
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

func undefinedTypeBinaryOp(Value, Value, token.Token, bool) (Value, error) {
	// undefined is propagated unconditionally
	return Undefined, nil
}

func undefinedTypeUnaryOp(Value, token.Token) (Value, error) {
	// undefined is propagated unconditionally
	return Undefined, nil
}
