package core

import (
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/internal/hint"
)

// The rule that brings a number to fewer digits: the mode every rounding member, and every function of a builtin
// module that rounds, takes.
//
// ```go
// (2.345d).round(2, rounding.half_even)   // => 2.34d
// ```
//
// ## Overview
//
// `rounding` is a builtin enum: a fixed set of names, declared by Kavun itself, as a script declares its own with
// `type name = enum { … }` ([enum](kavun:type/enum) describes every enum: its text, its order, its operators, its
// keys). Its name stands in every type position and is the namespace of its elements in every script, as a builtin
// type's name is. A rounding parameter takes an element only — never the element's name as a string, so a misspelled
// mode is a compile error, not a run-time one:
//
// ```go
// (2.5d).round(0, rounding.half_up)        // => 3d
// rounding r = rounding.floor
// (2.5d).round(0, r)                       // => 2d
// (1d).round(2, "half_even")               // Error: invalid_argument_type
// type_name(rounding.ceiling)              // => "rounding"
// rounding.down < rounding.up              // => true
// ```
//
// The seven elements are Python's `decimal` modes, lowercased and without the `ROUND_` prefix — so `down` means
// *toward zero*, as it does in Python, and the directions toward −∞ / +∞ are `floor` / `ceiling`:
//
// | element | rule | `2.5d` → 0 | `-2.5d` → 0 | `2.345d` → 2 | `-2.345d` → 2 | Python |
// | --- | --- | --- | --- | --- | --- | --- |
// | `rounding.ceiling` | toward +∞ | `3d` | `-2d` | `2.35d` | `-2.34d` | `ROUND_CEILING` |
// | `rounding.floor` | toward −∞ | `2d` | `-3d` | `2.34d` | `-2.35d` | `ROUND_FLOOR` |
// | `rounding.down` | toward zero (truncate) | `2d` | `-2d` | `2.34d` | `-2.34d` | `ROUND_DOWN` |
// | `rounding.up` | away from zero | `3d` | `-3d` | `2.35d` | `-2.35d` | `ROUND_UP` |
// | `rounding.half_down` | nearest, ties toward zero | `2d` | `-2d` | `2.34d` | `-2.34d` | `ROUND_HALF_DOWN` |
// | `rounding.half_up` | nearest, ties away from zero ("schoolbook") | `3d` | `-3d` | `2.35d` | `-2.35d` | `ROUND_HALF_UP` |
// | `rounding.half_even` | nearest, ties to even (banker's) | `2d` | `-2d` | `2.34d` | `-2.34d` | `ROUND_HALF_EVEN` |
//
// ## A mode from configuration
//
// Where the rule is configuration — text read from a file or a request — convert it with `rounding(s)`: the element
// whose name is exactly `s`, and a `conversion` error for any other text, so a misconfigured mode fails loudly and
// never falls back to a default. `s in rounding` tests a name first.
//
// ```go
// rule := "half_even"                       // typically read from configuration
// (2.345d).round(2, rounding(rule))         // => 2.34d
// rounding("bank")                          // Error: conversion
// "half_up" in rounding                     // => true
// keys(rounding)                            // => ["ceiling", "floor", "down", "up", "half_down", "half_up", "half_even"]
// ```
//
// A script variable named `rounding` hides the enum's namespace in its scope (`rounding.half_even` then reads the
// variable); the type position is never hidden.
//
//kavun:enum rounding ceiling floor down up half_down half_up half_even
var Rounding *Enum

// roundingModeArg reads a rounding-mode parameter: an element of rounding, nothing else (P-26: no text converts
// into an enum slot). A string is refused as any wrong type is; when its text names an element, the hint writes
// that element, or the explicit conversion for text read at run time.
//
// PURE by contract.
func roundingModeArg(name, pos string, a Value) (roundingMode, error) {
	if e, ok := EnumOf(a); ok && e == Rounding {
		return roundingModes[e.names[a.Data]], nil
	}
	err := paramTypeError(name, pos, Rounding.name, a)
	if a.Type == value.String {
		if s := *(*string)(a.Ptr); hint.Quotable(s) {
			if _, ok := Rounding.Lookup(s); ok {
				h := hint.Fit("pass an element of the enum " + Rounding.name + ": " + Rounding.name + "." + s + ", or convert text: " + Rounding.name + "(s)")
				err.Hint = func() string { return h }
			}
		}
	}
	return 0, err
}
