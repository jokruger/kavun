package core

import (
	"fmt"

	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
)

const boolTypeName = value.BoolName

func BoolValue(b bool) Value {
	if b {
		return True
	}
	return False
}

// The two truth values, `true` and `false`.
//
// ## Overview
//
// `bool` is a scalar with no elements. Next to a number it **is** a number — `true` is `1`, `false` is `0` — in
// arithmetic, ordering and equality, the one meaning every language that has the conversion agrees on (the
// Iverson bracket: `(a > 0) * 10.25d`). Two distinct questions about a value's truth meet here and stay separate:
//
// - **Conversion** — `bool(x)` / `x.bool()`: a numeric zero test, or a text *parse*.
// - **Truthiness** — `is_true(x)` / `x.is_true()` / `!!x`: is this value different from its type's zero value?
// Truthiness is defined for every type but `function`, which has no truth value (see the
// [function](kavun:type/function) page); the logical operators `&&`/`||`/`!` and `if`/`for` conditions use it, not
// the conversion.
//
// The two disagree on purpose: `bool("false")` → `false` (parses the word), `is_true("false")` → `true`
// (a non-empty string).
//
// `bool` values are immutable.
//
// ## Literals and Construction
//
// ```go
// t := true
// f := false
// bool()          // => false — the zero value
// ```
//
// ## Operators
//
// | operator | with `bool` | with `int` / `float` / `decimal` | with `byte` | with `rune` | with `time` / `date` |
// | --- | --- | --- | --- | --- | --- |
// | `+` `-` `*` `/` `%` `<<` `>>` | `int` — both read as 0 / 1 | that number — the bool reads as 0 / 1 of it | `int` — both read as ints | an offset: `rune ± bool` is a `rune`, as `rune ± int` | an offset of 1 ns / 1 day, as an `int` |
// | `<` `<=` `>` `>=` | `false < true` | by value | by value | by code point | raises |
// | `==` `!=` | by value | by value (`true == 1`, `true == 1.0d`) | by value | by code point (`'a' == true` is `false`) | `false` at run time; a compile error where both types are known |
// | `&` `\|` `^` | `bool` — AND / OR / XOR, both sides evaluated | raises | raises | raises | raises |
// | `&^` | raises | raises | raises | raises | raises |
//
// Text is never equal to a `bool` (or a number): for an untyped `b` holding `true`, `b == "true"` and `b == "1"` are
// `false`; `true == "true"`, with both types known, is a compile error.
//
// | unary | result |
// | --- | --- |
// | `-x` | `int`: `-1` / `0` |
// | `+x` | `int`: `1` / `0` |
// | `^x` | `bool`: the complement |
// | `!x` | `bool`: the truthiness negated |
//
// ### Arithmetic — a bool is 0 / 1
//
// Wherever a number is expected a `bool` reads as `1` or `0` of the number it meets, losing nothing; between two
// bools the arithmetic is on ints. A shift, `/` and `%` follow the other side's rules (`1 / false` divides by zero):
//
// ```go
// true + 1               // => 2
// 1.5 * true             // => 1.5
// (3 > 0) * 10.25d       // => 10.25d
// true + true            // => 2
// true / false           // Error: division_by_zero
// -true                  // => -1
// +true                  // => 1
// true + byte(255)       // => 256 — a byte and a bool meet as ints
// 'a' + true             // => 'b' — an offset, as 'a' + 1
// d"2026-01-01" + true   // => date("2026-01-02") — one day
// [true, true, false].sum()   // => 2
// [true].sum()                // => true — one element, no operator runs
// ```
//
// A bool variable meeting arithmetic becomes an int (`f += 1` makes `f` the int `2`). `avg` divides as `/` does, so
// the mean of bools is an int; a rate converts first:
//
// ```go
// [true, false, true].avg()              // => 0
// [true, false, true].map(float).avg()   // => 0.6666666666666666
// ```
//
// ### Bitwise — boolean between two bools
//
// `&`, `|` and `^` are AND, OR and XOR of two bools; both sides are evaluated (no short-circuit — that is `&&` /
// `||`, which read any operand's truthiness). Next to anything but a bool they raise: `member & x > 0` reads
// `(member & x) > 0`, and raising there is what keeps it from answering silently. `&=`, `|=` and `^=` follow:
//
// ```go
// true & false    // => false
// true | false    // => true
// true ^ true     // => false
// true & 1        // Error: invalid_binary_operator: bool & int
// 3 | true        // Error: invalid_binary_operator: int | bool
// ```
//
// Unary `^` is boolean negation of a `bool` (same-type complement); `!` is the universal truthiness negation:
//
// ```go
// ^true           // => false
// !true           // => false
// ```
//
// ### Comparison
//
// `false < true`; against the numeric scalars a `bool` compares as 0/1, by exact value:
//
// ```go
// false < true    // => true
// true <= true    // => true
// true == 1       // => true
// false == 0      // => true
// true < 2        // => true
// true < 1.5      // => true
// true == 1.0d    // => true
// true == b'\x01' // => true
// true == 2       // => false — equality is by value, not truthiness
// b := true
// b == "true"     // => false — text is never equal to a bool or a number (`true == "true"` does not compile)
// [1, true, 0].sort()   // => [0, 1, true] — stable: true ties with 1
// ```
//
// ### Logical operators — truthiness, any type, short-circuiting
//
// `&&`, `||` and `!` read the *truthiness* of any operand type and answer a `bool`; `&&` and `||` short-circuit.
// A fallback for an absent value is `??`, not `||`:
//
// ```go
// 1 && "a"         // => true — left is truthy, right decides
// 0 && "a"         // => false — left decides, right never evaluated
// "" || "x"        // => true
// "y" || "x"       // => true
// true && 0 || 2   // => true
// undefined ?? "x" // => "x"
// !5               // => false
// !""              // => true
// !!"x"            // => true — the idiomatic "as bool" spelling
// ```
//
// A value whose truthiness is an error state raises rather than answering:
//
// ```go
// float("nan") && true   // Error: invalid_value: float NaN is neither true nor false in a boolean context
// ```
//
// So does a function — it has no truth value (most often it is a member not called):
//
// ```go
// "".is_empty && true     // Error: invalid_value: a function is neither true nor false in a boolean context
// ```
//
// ## Conversions
//
// Every conversion is `x.T([default])`: a valid `T`, or a catchable raise, or the default if one is given.
//
// `int()`, `float()`, `decimal()` and `byte()` answer 1 / 0 in that type (`float(true)` is `1.0`, `decimal(true)` is
// `1d`, `byte(true)` is `byte(1)`): a `bool` widens to each of those numbers, and the conversion gives the value a
// declared slot of the type stores. There is no `rune()` member — a rune is a unit of text, not a number, so
// `rune(true)` raises, and so do the text list conversions holding a bool (`runes([true])`, `[true].string()`) —
// and no `time()` / container targets exist.
//
// ## The free `bool(x)` conversion — zero test or parse
//
// `bool(x)` (≡ `x.bool()` where the member exists) is defined on exactly two domains:
//
// **Numeric** — the `bool → int` edge read backwards, a zero test:
//
// ```go
// bool(0)               // => false
// bool(2)               // => true
// bool(-1)              // => true
// bool(0.0)             // => false
// bool(0.5)             // => true
// bool(decimal("0"))    // => false
// ```
//
// **Text** — a parse of the wide literal set, case-insensitive: `true`/`false`, `1`/`0`, `t`/`f`, `yes`/`no`.
// Invalid text **raises** (never a silent `false`); the member's optional default rescues it:
//
// ```go
// bool("false")         // => false
// bool("FALSE")         // => false
// bool("Yes")           // => true
// bool("t")             // => true
// bool("0")             // => false
// bool("abc")           // Error: conversion: cannot convert string to bool
// bool("")              // Error: conversion — empty is not a boolean word
// "abc".bool(false)     // => false — the member's default rescues bad data
// "false".bool()        // => false — same operation, member spelling
// ```
//
// Nothing else converts: `bool([])` and `bool(b'\x00')` raise — for every other type the question is
// truthiness, spelled `is_true`/`!!x`.
//
//kavun:type bool

var TypeBool = ValueTypeDescr{
	Name:         ConstHook(boolTypeName),                                 // PURE by contract
	String:       boolTypeString,                                          // PURE by contract
	Format:       boolTypeFormat,                                          // PURE by contract
	Interface:    func(v Value) any { return v.Data != 0 },                // PURE by contract
	EncodeJSON:   boolTypeEncodeJSON,                                      // PURE by contract
	EncodeBinary: boolTypeEncodeBinary,                                    // PURE by contract
	DecodeBinary: boolTypeDecodeBinary,                                    // IMPURE by contract (mutates target)
	IsTrue:       func(v Value) (bool, error) { return v.Data != 0, nil }, // PURE by contract
	Equal:        boolTypeEqual,                                           // PURE by contract
	BinaryOp:     boolTypeBinaryOp,                                        // PURE by contract
	UnaryOp:      boolTypeUnaryOp,                                         // PURE by contract
	Len:          ConstHook(int64(1)),                                     // PURE by contract
	AsString:     boolTypeAsString,                                        // PURE by contract
	AsInt:        boolTypeAsInt,                                           // PURE by contract
	AsBool:       func(v Value) (bool, bool) { return v.Data != 0, true }, // PURE by contract

	Methods: boolMethods,
}

func boolTypeEncodeJSON(v Value) ([]byte, error) {
	s := boolTypeString(v)
	return []byte(s), nil
}

func boolTypeEncodeBinary(v Value) ([]byte, error) {
	return []byte{uint8(v.Data)}, nil
}

func boolTypeDecodeBinary(v *Value, data []byte) error {
	if len(data) < 1 {
		return fmt.Errorf("bool: expected 1 byte, got %d", len(data))
	}
	v.Data = uint64(data[0])
	return nil
}

func boolTypeString(v Value) string {
	if v.Data == 0 {
		return "false"
	}
	return "true"
}

func boolTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.HasUnconsumedTail() {
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}
	var body string
	switch sp.Verb {
	case 'v':
		return boolTypeString(v), nil

	case 'T':
		body = boolTypeName

	case 0, 't':
		if v.Data == 0 {
			body = "false"
		} else {
			body = "true"
		}

	case 'd':
		if v.Data == 0 {
			body = "0"
		} else {
			body = "1"
		}

	default:
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}

	return fspec.ApplyGenerics(body, sp, fspec.AlignLeft), nil
}

func boolTypeAsString(v Value) (string, bool) {
	if v.Data == 0 {
		return "false", true
	}
	return "true", true
}

func boolTypeAsInt(v Value) (int64, bool) {
	if v.Data == 0 {
		return 0, true
	}
	return 1, true
}

func boolTypeEqual(v Value, other Value, final bool) bool {
	switch other.Type {
	case value.Bool:
		return v.Data == other.Data
	}

	// default to false if final
	if final {
		return false
	}

	// delegate to other type's Equal if not final
	return ValueTypes[other.Type].Equal(other, v, true)
}

// PURE by contract.
//
// A bool is the int 0 / 1 wherever a number is expected: next to a number (int, float, decimal, byte, rune) and next
// to an offset's receiver (time, date) the arithmetic and order operators read it as that int, and two bools
// meet the same way (`true + true` is 2). The bitwise operators `&` `|` `^` are the boolean AND / OR / XOR between two
// bools only; next to anything else they raise.
func boolTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		// bool recognizes every pairing it answers non-reflected, so nothing ever needs to delegate into bool
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}

	switch other.Type {
	case value.Bool:
		l := v.Data != 0
		r := other.Data != 0
		switch op {
		case tokens.Less:
			return BoolValue(!l && r), nil
		case tokens.Greater:
			return BoolValue(l && !r), nil
		case tokens.LessEq:
			return BoolValue(!l || r), nil
		case tokens.GreaterEq:
			return BoolValue(l || !r), nil
		case tokens.And:
			return BoolValue(l && r), nil
		case tokens.Or:
			return BoolValue(l || r), nil
		case tokens.Xor:
			return BoolValue(l != r), nil
		}
		if boolWidensFor(op) {
			return ValueTypes[value.Int].BinaryOp(vm, boolIntValue(v), boolIntValue(other), op, false)
		}

	case value.Int, value.Float, value.Decimal, value.Byte, value.Rune, value.Time, value.Date:
		if !boolWidensFor(op) {
			return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), other.TypeName())
		}
		res, err := ValueTypes[value.Int].BinaryOp(vm, boolIntValue(v), other, op, false)
		if e, ok := err.(*errs.Error); ok && e != nil && e.Kind == errs.KindInvalidBinaryOperator {
			// the int the bool reads as is refused: the refusal names the operand as written
			return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), other.TypeName())
		}
		return res, err
	}

	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}

// boolWidensFor reports whether op reads a bool operand as the int 0 / 1: the arithmetic operators (shifts
// included) and the orderings — never the bitwise ones, which are boolean between two bools and raise otherwise.
//
// PURE by contract.
func boolWidensFor(op token.Token) bool {
	switch op {
	case tokens.Add, tokens.Sub, tokens.Mul, tokens.Quo, tokens.Rem, tokens.Shl, tokens.Shr,
		tokens.Less, tokens.Greater, tokens.LessEq, tokens.GreaterEq:
		return true
	}
	return false
}

// boolIntValue is the int a bool reads as next to a number: 1 for true, 0 for false.
//
// PURE by contract.
func boolIntValue(v Value) Value {
	i, _ := boolTypeAsInt(v)
	return IntValue(i)
}

// PURE by contract.
func boolTypeUnaryOp(vm VM, v Value, op token.Token) (Value, error) {
	switch op {
	case tokens.Xor:
		return BoolValue(v.Data == 0), nil
	case tokens.Add:
		return boolIntValue(v), nil
	case tokens.Sub:
		i, _ := boolTypeAsInt(v)
		return IntValue(-i), nil
	default:
		return Undefined, errs.NewInvalidUnaryOperatorError(op.String(), v.TypeName())
	}
}
