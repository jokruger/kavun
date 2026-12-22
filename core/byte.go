package core

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/text"
)

const byteTypeName = value.ByteName

func ByteValue(v byte) Value {
	return Value{
		Type:      value.Byte,
		Immutable: true,
		Data:      uint64(v),
	}
}

// One octet: an unsigned 8-bit value, 0–255.
//
// ## Overview
//
// `byte` is an ordinal scalar with text content. It is two things at once:
//
// - **A number-like value** for binary data — and **the only modular type in the language**: `byte` with `byte`
// arithmetic wraps modulo 256. Next to any other number a byte widens to `int` (and on to `float` / `decimal`), so
// `1 + byte(255)` is `256`. Every other numeric type (`int`, `float`, `decimal`, `rune`) raises on overflow.
// - **A symbol in ASCII, an octet above it.** As text content, an octet reads as a symbol in `0x00`–`0x7F`;
// `0x80`–`0xFF` alone is not valid UTF-8, so its text is the **octet itself**, which reads back as that
// octet's [escape](kavun:type/string#undecodable-octets) and converts back to this same byte. The conversion is
// total and lossless in both directions, and a `rune` reads the byte the same way (`rune(b'\xff')` is the escape
// `'\udcff'`). The Latin-1 reading is never assumed — `b'\xFF' == "ÿ"` and `b'\xFF' == 'ÿ'` are both `false` —
// and the Latin-1 value is reachable explicitly through `.int()`.
//
// `byte` values are immutable. The element type of [`bytes`](kavun:type/bytes).
//
// No sequence members (`len`, `repeat`, …) — a `byte` has no elements.
//
// ## Literals and Construction
//
// ```go
// b := b'A'          // => byte(65)
// nl := b'\n'        // => byte(10) — byte-sized escapes accepted
// ff := b'\xFF'      // => byte(255)
// ```
//
// A `b'...'` literal reads its content the way `b"..."` does — a character contributes its UTF-8 octets, `\xNN`
// one octet, `\uNNNN` the UTF-8 of the code point — and must come to exactly one octet. An ASCII character or
// escape spells itself; every other octet is written `\xNN`. `b'ÿ'` and `b'\u00ff'` are compile errors (two octets
// each: write `b'\xff'`), as are empty and multi-character contents.
//
// ```go
// byte()              // => byte(0) — the zero value
// byte(65)            // => byte(65) — conversion from int, raises outside 0..255
// byte(256)           // Error: conversion: cannot convert int to byte
// (256).byte(b'\x00') // => byte(0) — the member's optional default rescues the failure
// ```
//
// Promotion into a sequence is the count constructor's job (there is no `repeat()` on scalars):
//
// ```go
// bytes(b'A', 3)     // => bytes([65, 65, 65])
// ```
//
// ## Operators
//
// ### Arithmetic — byte with byte wraps mod 256; with a number the richer type wins
//
// `+` and `-` between two bytes answer a `byte`, reduced mod 256. With an `int` or a `bool` (read as 0 / 1) on
// either side the byte widens to `int` and the arithmetic is int arithmetic — checked, never wrapping; with a `float`
// or a `decimal` it widens through `int` to that type. With a `rune`, `-` is the code-point distance (an `int`) once
// the byte is read as text — `.rune()`: ASCII as itself, a high octet as its
// [escape](kavun:type/string#undecodable-octets) — and `+` raises, as `rune + rune` does:
//
// ```go
// byte(10) + byte(3)   // => byte(13)
// b'\xFF' + b'\x01'    // => byte(0) — wraps
// b'\x00' - b'\x01'    // => byte(255)
// b'\xFF' + 1          // => 256 — an int: the richer type wins
// 1 + b'\xFF'          // => 256 — either operand order
// byte(0) - 300        // => -300
// 1000 * byte(2)       // => 2000
// true + byte(255)     // => 256
// b'A' + 1.5           // => 66.5 — through int to float
// byte(1) + 1.5d       // => 2.5d
// -b'\x01'             // => byte(255) — unary minus is the additive inverse mod 256
// +b'\x01'             // => byte(1) — unary plus is the identity
// b'B' - 'A'           // => 1 — a distance, an int
// b'\xe9' - 'é'        // => 56320 — U+DCE9 − U+00E9: the octet is its escape, never U+00E9
// b'A' + 'A'           // Error: invalid_binary_operator: byte + rune
// byte(2) * byte(3)    // Error: invalid_binary_operator: byte * byte
// ```
//
// For modular arithmetic keep both operands bytes: `b + byte(1)`, not `b + 1`. A `bytes` element store takes an
// int in range and never wraps, so `bs[i] += 1` raises at 255 and `bs[i] += byte(1)` wraps to 0
// ([bytes](kavun:type/bytes)).
//
// | operator | with `byte` | with `int` / `bool` | with `rune` | with `float` / `decimal` |
// | --- | --- | --- | --- | --- |
// | `+` | `byte`, wraps | `int` | raises | `float` / `decimal` |
// | `-` | `byte`, wraps | `int` | `int` — the distance, the byte read as text | `float` / `decimal` |
// | `*` `/` `%` | raises | `int` | raises | `float` / `decimal` |
// | `<<` `>>` | `byte` | `byte` — the int is the count | raises | raises |
// | `&` `\|` `^` `&^` | `byte` | `int` with an `int`; raises with a `bool` | raises | raises |
// | `<` `<=` `>` `>=` `==` `!=` | by value | by value | by code point, the byte read as text | by value |
//
// ### Bitwise
//
// `& | ^ &^` between two bytes answer a `byte`; with an `int` the byte widens and the result is an `int`; with a
// `bool` they raise (`& | ^` take two bools or two numbers). A shift keeps the type of the shifted operand: a byte
// shifted by an `int` (or a `bool`, the count 0 / 1) stays a byte — modular, a count of 8 or more answers 0, a
// negative count raises `invalid_value` — and an int shifted by a byte stays an int:
//
// ```go
// b'\x0F' & b'\x03'    // => byte(3)
// b'\x0F' | b'\x30'    // => byte(63)
// b'\x0F' ^ b'\xFF'    // => byte(240)
// ^b'\x00'             // => byte(255) — unary complement
// b'\x01' << 3         // => byte(8) — int shift count is fine
// b'\x81' << 1         // => byte(2) — modular
// b'\x01' & 5          // => 1 — an int: the byte widens
// b'\x01' & true       // Error: invalid_binary_operator: byte & bool
// 1 << b'\x03'         // => 8 — the shifted int keeps its type
// ```
//
// ### Comparison
//
// `==`/`!=`/`<`/`<=`/`>`/`>=` compare `byte` with the other numeric-valued scalars by numeric value —
// `byte`, `int`, `bool` (as 0/1), and `float`. Against a `rune` the byte is read as text first (`.rune()`: ASCII
// as itself, a high octet as its escape), then compared by code point — never as its Latin-1 code point. Next to
// *text*, equality reads the canonical text — the symbol — exactly like `rune` (ordering against text raises):
//
// ```go
// b'A' == 65           // => true
// b'A' < 66            // => true
// 65 == b'A'           // => true
// b'A' < b'B'          // => true
// b'A' == 'A'          // => true — same code point
// b'A' < 65.5          // => true
// "A" == b'A'          // => true — equality against text reads the symbol, like rune
// "65" == b'A'         // => false — the text is the symbol, never the number
// b'\xe9' == 233       // => true — the number
// b'\xe9' == 'é'       // => false — against a rune the byte is text: its escape, not U+00E9
// b'\xe9' == '\udce9'  // => true
// ```
//
// ### As text content
//
// Next to the text types, a `byte` is an **octet of text** — exactly what the one-element `bytes([b])` is. An
// ASCII octet is its symbol; a higher one, alone never a symbol, is the octet itself in a `string` and its
// [escape](kavun:type/string#undecodable-octets) in `runes`. A scalar on the left takes the sequence's type:
//
// ```go
// "abc" + b'a'         // => "abca"
// b'a' + "bc"          // => "abc" — scalar on the left, result is still a string
// u"ab" + b'c'         // => u"abc"
// "abc" + byte(200)    // => "abc\xc8" — the octet, as + bytes([200]) adds it
// u"ab" + byte(200)    // => u"ab\udcc8" — its escape on runes
// ```
//
// Into `bytes` a byte is always exactly one octet — no symbol question arises:
//
// ```go
// bytes("ab") + b'\xFF'   // => bytes([97, 98, 255]) — any octet, unconditionally
// ```
//
// The same acceptance applies to search arguments:
//
// ```go
// "abc".contains(b'a')       // => true
// "abc".index(b'c')          // => 2
// "abc".contains(byte(200))  // => false — the octet's escape, absent here
// "ab\xc8".contains(byte(200))  // => true — found as bytes([200]) is
// bytes("abc").contains(b'b') // => true — always fine on bytes
// ```
//
// The symbol is the `byte`'s **canonical text**: every convert-to-string surface answers it (matching `.string()`), and
// a high octet — having no symbol — answers its escape there. Dict keys, `join`, and record membership all read it:
//
// ```go
// d := dict(); d[b'A'] = 1
// d.keys()                   // => ["A"] — a byte key stores under its symbol
// d[b'\xFF'] = 1             // stored under "\xff" — a high octet's text is its escape
// ["x", b'A'].join("-")      // => "x-A"
// ["x", b'\xFF'].join("-")   // => "x-\xff" — the octet's escape
// b'A' in {A: 1}             // => true — a record key is the symbol too
// ```
//
// Display renders — `format()`, f-strings — are a different question and stay *numeric*; see
// [`format`](#format).
//
// ## Conversions
//
// Every conversion is `x.T([default])`: a valid `T`, or a catchable raise, or the default if one is given — a `T`
// or `undefined` (`x.T([T ?default]) T ?value`; an accepted type is converted, another raises
// `invalid_argument_type`).
//
// | member | result | partial? |
// | --- | --- | --- |
// | `int()` | the octet's value, 0–255 | total |
// | `float()` / `decimal()` | the octet's value, 0–255, in that type | total |
// | `byte()` | identity | total |
// | `rune()` | the symbol its one-octet text reads as | **total** — ASCII as itself, above `0x7F` the octet's escape |
// | `string()` / `runes()` | the one-octet text holding it | **total** — above `0x7F` the text holds the octet |
// | `bytes()` | the one-octet `bytes` holding it | total |
// | `array()` | `[b]`, the byte as one element | total |
//
// Every conversion is total. `rune()` answers the symbol the one-octet text holding the byte reads as — the
// ASCII symbol itself, or above `0x7F` the octet's [escape](kavun:type/string#undecodable-octets) `U+DC80`–`U+DCFF` — so
// it is the exact inverse of `rune.byte()`; the Latin-1 reading is `.int().rune()`. A `byte` widens to `int`, `float`
// and `decimal`, so each of those conversions gives the value a declared slot of the type stores. There is
// deliberately no `bool()` member: a byte does not widen to a `bool`, and the zero test is spelled through `int`
// (`b'0'.int().bool()`).
// Text never parses directly into `byte` either — `"65".byte()` raises; write `"65".int().byte()`.
//
//kavun:type byte

var TypeByte = ValueTypeDescr{
	Name:         ConstHook(byteTypeName),                                         // PURE by contract
	String:       func(v Value) string { return fmt.Sprintf("byte(%d)", v.Data) }, // PURE by contract
	Format:       byteTypeFormat,                                                  // PURE by contract
	Interface:    func(v Value) any { return byte(v.Data) },                       // PURE by contract
	EncodeJSON:   byteTypeEncodeJSON,                                              // PURE by contract
	EncodeBinary: byteTypeEncodeBinary,                                            // PURE by contract
	DecodeBinary: byteTypeDecodeBinary,                                            // IMPURE by contract (mutates target)
	IsTrue:       func(v Value) (bool, error) { return v.Data != 0, nil },         // PURE by contract
	Len:          ConstHook(int64(1)),                                             // PURE by contract
	Equal:        byteTypeEqual,                                                   // PURE by contract
	UnaryOp:      byteTypeUnaryOp,                                                 // PURE by contract
	BinaryOp:     byteTypeBinaryOp,                                                // PURE by contract

	// A byte's canonical TEXT matches .string(): its ASCII symbol, or for a high octet (0x80-0xFF) the one-octet
	// text that reads as its escape — so a byte dict key stores under "A" (or "\xff"), and join renders it.
	// Display renders stay numeric: String (byte(65)), Format, EncodeJSON.
	AsString: func(v Value) (string, bool) { return text.ByteSymbolString(byte(v.Data)) }, // PURE by contract
	AsInt:    func(v Value) (int64, bool) { return int64(v.Data), true },                  // PURE by contract
	AsRune:   byteTypeAsRune,                                                              // PURE by contract
	AsByte:   func(v Value) (byte, bool) { return byte(v.Data), true },                    // PURE by contract

	Methods: byteMethods,
}

func byteTypeEncodeJSON(v Value) ([]byte, error) {
	s := strconv.FormatInt(int64(v.Data), 10)
	return []byte(s), nil
}

func byteTypeEncodeBinary(v Value) ([]byte, error) {
	b := make([]byte, 1)
	b[0] = byte(v.Data)
	return b, nil
}

func byteTypeDecodeBinary(v *Value, data []byte) error {
	if len(data) < 1 {
		return fmt.Errorf("byte: expected 1 byte, got %d", len(data))
	}
	v.Data = uint64(data[0])
	return nil
}

func byteTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'v' {
		return fmt.Sprintf("byte(%d)", v.Data), nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(byteTypeName, sp, fspec.AlignLeft), nil
	}

	if sp.HasUnconsumedTail() {
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}

	if sp.HasPrec || sp.CoerceZero {
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}

	n := uint64(byte(v.Data))
	verb := sp.Verb
	if verb == 0 || verb == 'v' {
		verb = 'd'
	}

	// 'c' renders the octet itself — the byte's text, as string(b) answers it; only width/fill/align apply.
	if verb == 'c' {
		if sp.Sign != fspec.SignDefault || sp.Grouping != 0 || sp.ZeroPad || sp.Bare {
			return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
		}
		return fspec.ApplyGenerics(string([]byte{byte(n)}), sp, fspec.AlignLeft), nil
	}

	// 'q' renders the byte as a byte literal that reads back to it: b'A', b'\n', b'\xff'.
	if verb == 'q' {
		if sp.Sign != fspec.SignDefault || sp.Grouping != 0 || sp.ZeroPad || sp.Bare {
			return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
		}
		return fspec.ApplyGenerics(text.QuoteByte(byte(n)), sp, fspec.AlignLeft), nil
	}

	var base int
	var prefix string
	var groupEvery int
	var upper bool

	switch verb {
	case 'd':
		base = 10
		groupEvery = 3
		if sp.Bare {
			return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
		}

	case 'b':
		base = 2
		prefix = "0b"
		groupEvery = 4

	case 'o':
		base = 8
		prefix = "0o"
		groupEvery = 4

	case 'x':
		base = 16
		prefix = "0x"
		groupEvery = 4

	case 'X':
		base = 16
		prefix = "0x"
		groupEvery = 4
		upper = true

	default:
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}

	if sp.Bare {
		prefix = ""
	}

	// grouping rules: ',' is decimal-only; '_' allowed for any base.
	if sp.Grouping == ',' && base != 10 {
		return "", groupingRefusal()
	}

	digits := strconv.FormatUint(n, base)
	if upper {
		digits = strings.ToUpper(digits)
	}
	if sp.Grouping != 0 {
		digits = fspec.GroupDigits(digits, sp.Grouping, groupEvery)
	}

	body := fspec.SignPrefix(sp.Sign, false) + prefix + digits
	return fspec.ApplyGenerics(body, sp, fspec.AlignRight), nil
}

// byteTypeAsRune: TOTAL — a byte reads as the one symbol its one-octet text reads as: ASCII as itself, 0x80-0xFF
// (alone, never a symbol) as the octet's escape U+DC80-U+DCFF. The inverse of the rune → byte conversion; the
// Latin-1 reading is never assumed, and is reachable through .int() explicitly.
func byteTypeAsRune(v Value) (rune, bool) {
	return text.OctetRune(byte(v.Data)), true
}

func byteTypeEqual(v Value, other Value, final bool) bool {
	switch other.Type {
	case value.Byte:
		return byte(v.Data) == byte(other.Data)

	case value.Bool:
		// compare directly — equality is part of the settled comparison design
		// and must not ride on the conversion surface (bool has no byte edge)
		var r byte
		if other.Data != 0 {
			r = 1
		}
		return byte(v.Data) == r
	}

	// default to false if final
	if final {
		return false
	}

	// delegate
	return ValueTypes[other.Type].Equal(other, v, true)
}

// PURE by contract.
//
// byte with byte is modular (+ - and the bitwise operators). Next to an int or a bool (read as 0 / 1) the byte
// widens to int: the arithmetic answers an int and the order compares the values — except a shift, whose int count
// keeps the byte's type. Next to a float or a decimal the byte widens through int. The bitwise operators stay
// same-type.
func byteTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		// int, bool, float, decimal and rune answer their pairings with byte non-reflected, so nothing numeric
		// delegates into byte
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}

	switch other.Type {
	case value.Byte:
		switch op {
		case tokens.Add:
			return ByteValue(byte(v.Data) + byte(other.Data)), nil
		case tokens.Sub:
			return ByteValue(byte(v.Data) - byte(other.Data)), nil
		case tokens.And:
			return ByteValue(byte(v.Data) & byte(other.Data)), nil
		case tokens.Or:
			return ByteValue(byte(v.Data) | byte(other.Data)), nil
		case tokens.Xor:
			return ByteValue(byte(v.Data) ^ byte(other.Data)), nil
		case tokens.AndNot:
			return ByteValue(byte(v.Data) &^ byte(other.Data)), nil
		case tokens.Shl:
			return ByteValue(byte(v.Data) << byte(other.Data)), nil
		case tokens.Shr:
			return ByteValue(byte(v.Data) >> byte(other.Data)), nil
		case tokens.Less:
			return BoolValue(byte(v.Data) < byte(other.Data)), nil
		case tokens.Greater:
			return BoolValue(byte(v.Data) > byte(other.Data)), nil
		case tokens.LessEq:
			return BoolValue(byte(v.Data) <= byte(other.Data)), nil
		case tokens.GreaterEq:
			return BoolValue(byte(v.Data) >= byte(other.Data)), nil
		}

	case value.Int, value.Bool:
		switch op {
		case tokens.Add, tokens.Sub, tokens.Mul, tokens.Quo, tokens.Rem,
			tokens.Less, tokens.Greater, tokens.LessEq, tokens.GreaterEq:
			res, _, err := intIntBinaryOp(int64(byte(v.Data)), int64(other.Data), op)
			return res, err
		case tokens.Shl, tokens.Shr:
			// the shifted operand decides the type: a byte shifted by an int (or a bool, 0 / 1) stays a byte, modular
			return byteShift(byte(v.Data), int64(other.Data), op)
		case tokens.And, tokens.Or, tokens.Xor, tokens.AndNot:
			if other.Type == value.Bool {
				return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), other.TypeName())
			}
			res, _, err := intIntBinaryOp(int64(byte(v.Data)), int64(other.Data), op)
			return res, err
		}

	case value.Float, value.Decimal:
		switch op {
		case tokens.Add, tokens.Sub, tokens.Mul, tokens.Quo, tokens.Rem,
			tokens.Less, tokens.Greater, tokens.LessEq, tokens.GreaterEq:
			return ValueTypes[value.Int].BinaryOp(vm, IntValue(int64(byte(v.Data))), other, op, false)
		}
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), other.TypeName())
	}

	// delegate
	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}

// byteShift is b << n / b >> n for an int count n: a byte, modular — the bits shifted past the octet are dropped,
// so a count of 8 or more answers 0; a negative count raises invalid_value, as int's shifts do.
//
// PURE by contract.
func byteShift(b byte, n int64, op token.Token) (Value, error) {
	if n < 0 {
		return Undefined, errs.NewInvalidValueError(fmt.Sprintf("(%s) negative shift count %d", op.String(), n))
	}
	if n >= 8 {
		return ByteValue(0), nil
	}
	if op == tokens.Shl {
		return ByteValue(b << uint(n)), nil
	}
	return ByteValue(b >> uint(n)), nil
}

// PURE by contract
func byteTypeUnaryOp(vm VM, v Value, op token.Token) (Value, error) {
	i := byte(v.Data)
	switch op {
	case tokens.Add: // see also fast track in VM UnaryPlus
		return v, nil

	case tokens.Sub:
		return ByteValue(-i), nil

	case tokens.Xor:
		return ByteValue(^i), nil

	default:
		return Undefined, errs.NewInvalidUnaryOperatorError(op.String(), v.TypeName())
	}
}
