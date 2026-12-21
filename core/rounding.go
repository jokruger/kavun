package core

// The rule that brings a number to fewer digits: the mode every rounding member, and every function of a builtin
// module that rounds, takes.
//
// ```go
// (2.345d).round(2, rounding.half_even)   // => 2.34d
// ```
//
// ## Overview
//
// `rounding` is a builtin enum: a closed set of named elements holding no value, declared by Kavun itself, as a
// script declares its own with `type name = enum { … }` ([enum](kavun:type/enum) describes every enum: its faces,
// its text, its order, its operators). Its name stands in every type position and is the namespace of its elements in every script, as a builtin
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
// never falls back to a default. [`parse_rounding(s)`](kavun:builtin/parse_rounding) is the lenient reader: it
// ignores case, spaces, `_`, `-`, `/` and `.` (`"HALF-EVEN"` reads as `half_even`), and with a default it answers the
// default for text that names no mode — `parse_rounding(s, undefined) != undefined` tests whether a text names one.
// The elements are `array(rounding)`, in the order above; they hold no value.
//
// ```go
// rule := "half_even"                       // typically read from configuration
// (2.345d).round(2, rounding(rule))         // => 2.34d
// rounding("bank")                          // Error: conversion
// parse_rounding("Half Even")               // => rounding.half_even
// parse_rounding("bank", undefined) != undefined   // => false
// array(rounding).map(e => e.string())      // => ["ceiling", "floor", "down", "up", "half_down", "half_up", "half_even"]
// ```
//
// A script variable named `rounding` hides the enum's namespace in its scope (`rounding.half_even` then reads the
// variable); the type position is never hidden.
//
//kavun:enum rounding ceiling floor down up half_down half_up half_even
var Rounding *Enum

// roundingModeArg reads a rounding-mode parameter: an element of rounding, nothing else (EnumArg).
//
// PURE by contract.
func roundingModeArg(name, pos string, a Value) (roundingMode, error) {
	i, err := EnumArg(name, pos, Rounding, a)
	if err != nil {
		return 0, err
	}
	return roundingModes[Rounding.names[i]], nil
}
