package core

import (
	"encoding/binary"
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

const runeTypeName = value.RuneName

func RuneValue(c rune) Value {
	return Value{
		Type:      value.Rune,
		Immutable: true,
		Data:      uint64(c),
	}
}

// One Unicode code point.
//
// ## Overview
//
// `rune` is an ordinal scalar with text content: the element type of [`string`](kavun:type/string) and
// [`runes`](kavun:type/runes). It holds a single code point (`U+0000`–`U+10FFFF`, excluding the surrogate range),
// whatever its UTF-8 length — `'A'` and `'є'` are both one rune.
//
// Its **domain** is exactly what can be encoded back to octets: a Unicode scalar value, **or** one of the 128
// [octet escapes](kavun:type/string#undecodable-octets) (`U+DC80`–`U+DCFF`) standing for an octet that is not a symbol.
// Everything else — a high surrogate, a negative, anything past `U+10FFFF` — raises where it is written, so no
// conversion *out* of a `rune` can fail. `is_utf8()` distinguishes the two: a real symbol, or an escape.
//
// `rune` is ordinal, not numeric: it is comparable and supports offset arithmetic, but has no `*`/`/`, no
// `sum`/`avg` participation, and **its overflow policy is raise** — an arithmetic result that leaves the
// code-point space is an error, never a silent `U+FFFD`.
//
// `rune` values are immutable.
//
// No sequence members — one code point has no elements.
//
// ## Literals and Construction
//
// ```go
// a := 'A'             // U+0041
// ye := 'є'            // U+0454 — any code point, directly
// nl := '\n'           // escapes accepted
// x := '\x41'          // => 'A'
// u := '\u0454'        // => 'є'
// top := '\U0010FFFF'
// e := '\udcff'        // => '\udcff' — the octet escape for 0xFF
// ```
//
// An [octet escape](kavun:type/string#undecodable-octets) is spelled `'\udcNN'` (or `'\U0000DCNN'`), NN = `80`–`ff`;
// every other surrogate is a parse error. `'\xff'` is `U+00FF` (`ÿ`), a symbol — not the escape. The `v` and `q`
// renders write an escape in the same spelling, so a render always reads back as the rune it came from:
//
// ```go
// '\udcff' == "\xff"[0]       // => true — the escape a string reads for the octet
// '\udcff'.byte()              // => byte(255)
// '\udcff'.format("q")         // => "'\\udcff'"
// '\xff'.format("q")           // => "'ÿ'"
// ```
//
// ```go
// rune()               // => '\x00' — the zero value (NUL)
// rune(65)             // => 'A' — conversion from int
// rune(1114112)        // Error: conversion — above U+10FFFF
// rune(55296)          // Error: conversion — the surrogate range U+D800–U+DFFF is not a code point
// (1114112).rune('?')  // => '?' — the member's optional default rescues the failure
// ```
//
// Promotion into a sequence: there is no `repeat()` on scalars — go through the one-symbol string:
//
// ```go
// 'a'.string().repeat(3)   // => "aaa"
// u"".pad_end(3, 'a')      // => u"aaa"
// ```
//
// ## Operators
//
// ### Arithmetic — offsets raise on overflow
//
// `rune + int` and `rune - int` move along the code-point axis and return a `rune`; a result outside
// `U+0000`–`U+10FFFF`, or inside the surrogate range, **raises** — never a replacement character:
//
// ```go
// 'a' + 1              // => 'b'
// 'a' - 1              // => '`'
// 1 + 'a'              // => 'b'
// 'a' + true           // => 'b' — a bool is the offset 0 / 1
// '\U0010FFFF' + 1     // Error: invalid_value: rune overflow: 1114112 is outside a rune's domain
// '\uD7FF' + 1         // Error: invalid_value: rune overflow: 55296 is outside a rune's domain — a surrogate
// 'a' - 98             // Error: invalid_value: rune overflow: -1 is outside a rune's domain
// ```
//
// `rune - rune` is the distance between two code points — a plain `int`, not a rune. `rune - byte` reads the
// same way once the byte is read as text (`byte.rune()`: ASCII as itself, a high octet as its
// [escape](kavun:type/string#undecodable-octets)):
//
// ```go
// 'd' - 'a'            // => 3
// 'a' - b'a'           // => 0
// '\udce9' - b'\xe9'   // => 0 — a high octet is its escape
// ```
//
// A `bool` is the offset 0 / 1, as an `int` is: `'a' + true` is `'b'`.
//
// | operator | with `int` / `bool` | with `rune` | with `byte` | with `float` / `decimal` |
// | --- | --- | --- | --- | --- |
// | `+` | `rune` (guarded) | raises | raises | raises |
// | `-` | `rune` (guarded); `int - rune` raises | `int` — the distance | `int` — the distance | raises |
// | `*` `/` `%` | raises | raises | raises | raises |
//
// There is no `rune + rune`: adding two code points has no meaning.
//
// ### Comparison
//
// Comparisons order by code point and accept the numeric-valued scalars — `rune`, `byte`, `int`, `bool`
// (as 0/1), `float`. A `byte` is read as text first, as `byte.rune()` reads it: an ASCII octet is that symbol, a
// higher one its [escape](kavun:type/string#undecodable-octets) — never its Latin-1 code point:
//
// ```go
// 'a' < 'b'            // => true
// 'a' == 97            // => true
// 97 == 'a'            // => true
// 'a' == b'a'          // => true
// 'a' < 97.5           // => true
// 'é' == b'\xe9'       // => false — the octet 0xE9 is not the symbol é
// '\udce9' == b'\xe9'  // => true — it is its escape
// 'ÿ' < b'\xff'        // => true — U+00FF < U+DCFF
// ```
//
// A rune has one conversion to a number (its code point) and one to text (its one-symbol text), so `==` meets both:
// `'a' == 97` and `'a' == "a"`. Text itself is never equal to a number, so equality through a rune is not
// transitive:
//
// ```go
// 'a' == "a"           // => true
// s := "a"
// s == 97              // => false — text is never equal to a number
// 'a' in "abc"         // => true
// 97 in "abc"          // Error: invalid_argument_type — an int is no text: write rune(97) in "abc"
// ```
//
// ### As text content
//
// Next to `string`/`runes` a rune is itself — one symbol; into `bytes` it is its UTF-8 octets (1–4 of them).
// A scalar on the left takes the sequence's type:
//
// ```go
// "ab" + 'c'             // => "abc"
// 'a' + "bc"             // => "abc" — scalar on the left, result is still a string
// u"ab" + 'є'            // => u"abє"
// bytes("ab") + 'є'      // => bytes([97, 98, 209, 148]) — the 2-octet UTF-8 encoding
// "абв".contains('б')    // => true — same acceptance as the operators
// ```
//
// ## Conversions
//
// Every conversion is `x.T([default])`: a valid `T`, or a catchable raise, or the default if one is given.
//
// | member | result | partial? |
// | --- | --- | --- |
// | `int()` | the code point's value | total |
// | `rune()` | identity | total |
// | `byte()` | the same symbol as one octet | ASCII, **or an escape** — raises otherwise |
// | `string()` / `runes()` | the symbol as text; an escape gives its octet | total (the default is never used) |
// | `bytes()` | the symbol's UTF-8 octets; an escape gives its one octet | total |
// | `array()` | `[r]`, the rune as one element | total |
//
// `byte()` is encoding-based: it succeeds iff the symbol's UTF-8 representation is a single octet — exactly
// ASCII. `U+0080`–`U+00FF` do *not* convert (their UTF-8 form is two octets); the Latin-1 numeric reading is
// `.int()` explicitly.
//
// The other way, `rune(b)` / `b.rune()` is total and the exact inverse: an ASCII octet is that symbol, a higher
// one its escape — so `rune(b).byte() == b` for every byte, and `rune(b'\xff')` is `'\udcff'`, not `'ÿ'`.
//
// There is deliberately no `bool()`, `float()`, or `decimal()` (through `.int()` — `int` is the sole gateway).
// Text never parses into `rune` — `"65".rune()` raises; write
// `"65".int().rune()`.
//
//kavun:type rune

var TypeRune = ValueTypeDescr{
	Name:         ConstHook(runeTypeName),                                                         // PURE by contract
	String:       func(v Value) string { return text.QuoteRune(rune(v.Data)) },                    // PURE by contract
	Format:       runeTypeFormat,                                                                  // PURE by contract
	Interface:    func(v Value) any { return rune(v.Data) },                                       // PURE by contract
	EncodeJSON:   runeTypeEncodeJSON,                                                              // PURE by contract
	EncodeBinary: runeTypeEncodeBinary,                                                            // PURE by contract
	DecodeBinary: runeTypeDecodeBinary,                                                            // IMPURE by contract (mutates target)
	IsTrue:       func(v Value) (bool, error) { return v.Data != 0, nil },                         // PURE by contract
	Len:          ConstHook(int64(1)),                                                             // PURE by contract
	Equal:        runeTypeEqual,                                                                   // PURE by contract
	BinaryOp:     runeTypeBinaryOp,                                                                // PURE by contract
	AsString:     func(v Value) (string, bool) { return text.EncodeRuneText(rune(v.Data)), true }, // PURE by contract
	AsInt:        func(v Value) (int64, bool) { return int64(v.Data), true },                      // PURE by contract
	AsBool:       func(v Value) (bool, bool) { return v.Data != 0, true },                         // PURE by contract
	AsRune:       func(v Value) (rune, bool) { return rune(v.Data), true },                        // PURE by contract
	AsByte:       runeTypeAsByte,                                                                  // PURE by contract

	Methods: runeMethods,
}

func runeTypeEncodeJSON(v Value) ([]byte, error) {
	c := rune(v.Data)
	s := strconv.FormatInt(int64(c), 10)
	return []byte(s), nil
}

func runeTypeEncodeBinary(v Value) ([]byte, error) {
	b := make([]byte, 4)
	binary.LittleEndian.PutUint32(b, uint32(v.Data))
	return b, nil
}

func runeTypeDecodeBinary(v *Value, data []byte) error {
	if len(data) < 4 {
		return fmt.Errorf("rune: expected 4 bytes, got %d", len(data))
	}
	// the data may come from anywhere: a value outside the domain (a valid rune or an escape) is refused, read as
	// an int32 so that FF FF FF FF is -1, not 0xFFFFFFFF
	r := rune(int32(binary.LittleEndian.Uint32(data)))
	if !text.RuneInDomain(r) {
		return fmt.Errorf("rune: %#x is not a rune", r)
	}
	v.Data = uint64(uint32(r))
	return nil
}

func runeTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'v' {
		return text.QuoteRune(rune(v.Data)), nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(runeTypeName, sp, fspec.AlignLeft), nil
	}

	if sp.HasUnconsumedTail() {
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}

	if sp.HasPrec || sp.CoerceZero || sp.Bare {
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}

	r := rune(v.Data)
	verb := sp.Verb
	if verb == 0 {
		verb = 'c'
	}

	switch verb {
	case 'c':
		if sp.Sign != fspec.SignDefault || sp.Grouping != 0 || sp.ZeroPad {
			return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
		}
		return fspec.ApplyGenerics(text.EncodeRuneText(r), sp, fspec.AlignLeft), nil

	case 'q':
		if sp.Sign != fspec.SignDefault || sp.Grouping != 0 || sp.ZeroPad {
			return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
		}
		return fspec.ApplyGenerics(text.QuoteRune(r), sp, fspec.AlignLeft), nil

	case 'd':
		if sp.Grouping == ',' || sp.Grouping == '_' || sp.Grouping == 0 {
			// fine
		} else {
			return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
		}
		negative := r < 0
		var digits string
		if negative {
			digits = strconv.FormatUint(uint64(-int64(r)), 10)
		} else {
			digits = strconv.FormatUint(uint64(r), 10)
		}
		if sp.Grouping != 0 {
			digits = fspec.GroupDigits(digits, sp.Grouping, 3)
		}
		sign := fspec.SignPrefix(sp.Sign, negative)
		if negative {
			sign = "-"
		}
		body := sign + digits
		return fspec.ApplyGenerics(body, sp, fspec.AlignRight), nil

	case 'x', 'X':
		if sp.Grouping == ',' {
			return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
		}
		// per docs: rune hex has no "0x" prefix (unlike int/byte).
		digits := strconv.FormatUint(uint64(uint32(r)), 16)
		if verb == 'X' {
			digits = strings.ToUpper(digits)
		}
		if sp.Grouping == '_' {
			digits = fspec.GroupDigits(digits, '_', 4)
		}
		body := fspec.SignPrefix(sp.Sign, false) + digits
		return fspec.ApplyGenerics(body, sp, fspec.AlignRight), nil

	case 'U':
		if sp.Sign != fspec.SignDefault || sp.Grouping != 0 || sp.ZeroPad {
			return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
		}
		digits := strings.ToUpper(strconv.FormatUint(uint64(uint32(r)), 16))
		if len(digits) < 4 {
			digits = strings.Repeat("0", 4-len(digits)) + digits
		}
		return fspec.ApplyGenerics("U+"+digits, sp, fspec.AlignRight), nil

	default:
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}
}

func runeTypeAsByte(v Value) (byte, bool) {
	// a symbol converts to one octet iff its UTF-8 form IS one octet — ASCII;
	// U+0080-U+00FF would produce an octet that is not a representation of the
	// symbol (its UTF-8 form is two octets). The Latin-1 reading is .int() explicitly.
	// An ESCAPE converts too, and to the octet it stands for: that is the whole point of
	// the escape, and it is the repair path — b'\xff' back out of the text that holds it
	c := rune(v.Data)
	if text.IsEscapeRune(c) {
		return text.EscapeRuneOctet(c), true
	}
	if c > 0x7F {
		return byte(c), false
	}
	return byte(c), true
}

func runeTypeEqual(v Value, other Value, final bool) bool {
	switch other.Type {
	case value.Rune, value.Bool:
		return v.Data == other.Data
	case value.Byte:
		// a byte meeting a rune is an octet of text: ASCII as itself, a high octet as its escape
		return rune(v.Data) == text.OctetRune(byte(other.Data))
	}

	// default to false if final
	if final {
		return false
	}

	// delegate
	return ValueTypes[other.Type].Equal(other, v, true)
}

// PURE by contract.
// runeArithResult guards rune arithmetic: a result outside the code-point space (or inside the surrogate
// range) raises instead of silently becoming U+FFFD — one overflow policy per type, and rune's is raise.
func runeArithResult(r int64) (Value, error) {
	if !text.IntInRuneDomain(r) {
		return Undefined, errs.NewInvalidValueError(fmt.Sprintf("rune overflow: %d is outside a rune's domain", r))
	}
	return RuneValue(rune(r)), nil
}

func runeTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		switch other.Type {
		case value.Int:
			l := int64(other.Data)
			r := int64(v.Data)
			switch op {
			case tokens.Add:
				return runeArithResult(l + r)
			case tokens.Less:
				return BoolValue(l < r), nil
			case tokens.Greater:
				return BoolValue(l > r), nil
			case tokens.LessEq:
				return BoolValue(l <= r), nil
			case tokens.GreaterEq:
				return BoolValue(l >= r), nil
			}

		case value.Byte:
			l := int64(text.OctetRune(byte(other.Data))) // the byte read as text, never its Latin-1 code point
			r := int64(v.Data)
			switch op {
			case tokens.Sub:
				return IntValue(l - r), nil
			case tokens.Less:
				return BoolValue(l < r), nil
			case tokens.Greater:
				return BoolValue(l > r), nil
			case tokens.LessEq:
				return BoolValue(l <= r), nil
			case tokens.GreaterEq:
				return BoolValue(l >= r), nil
			}

		}

		// a bool on the left reaches here as the int it reads as (bool's own hook widens it)
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}

	switch other.Type {
	case value.Rune, value.Byte:
		l := int64(v.Data)
		r := int64(other.Data)
		if other.Type == value.Byte {
			r = int64(text.OctetRune(byte(other.Data))) // the byte read as text, never its Latin-1 code point
		}
		switch op {
		case tokens.Sub:
			return IntValue(l - r), nil
		case tokens.Less:
			return BoolValue(l < r), nil
		case tokens.Greater:
			return BoolValue(l > r), nil
		case tokens.LessEq:
			return BoolValue(l <= r), nil
		case tokens.GreaterEq:
			return BoolValue(l >= r), nil
		}

	case value.Int, value.Bool:
		// an int is an offset along the code-point axis; a bool is the offset 0 / 1
		l := int64(v.Data)
		r := int64(other.Data)
		switch op {
		case tokens.Add:
			return runeArithResult(l + r)
		case tokens.Sub:
			return runeArithResult(l - r)
		case tokens.Less:
			return BoolValue(l < r), nil
		case tokens.Greater:
			return BoolValue(l > r), nil
		case tokens.LessEq:
			return BoolValue(l <= r), nil
		case tokens.GreaterEq:
			return BoolValue(l >= r), nil
		}
	}

	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}
