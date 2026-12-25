package core

import (
	"fmt"
	"strings"
	"time"
	"unsafe"
	"uuid"

	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
)

// uuid is a 128-bit identifier (RFC 9562). It is a heap scalar: Ptr points to an immutable uuid.UUID (the Go
// standard library's, [16]byte), which parses, renders and orders it; the version, variant and timestamp reading
// are Kavun code.

const uuidTypeName = value.UUIDName

// UUIDValue wraps a uuid; the value holds its own copy of the 16 octets.
func UUIDValue(u uuid.UUID) Value {
	p := new(uuid.UUID)
	*p = u
	return Value{Type: value.UUID, Immutable: true, Ptr: unsafe.Pointer(p)}
}

// NewStaticUUIDValue answers a uuid sharing u, a static pool slot: never written through, since a uuid is immutable.
func NewStaticUUIDValue(u *uuid.UUID) Value {
	return Value{Type: value.UUID, Immutable: true, Ptr: unsafe.Pointer(u)}
}

// UUIDOf unwraps a uuid value.
func UUIDOf(v Value) uuid.UUID {
	return *(*uuid.UUID)(v.Ptr)
}

// A 128-bit universally unique identifier, [RFC 9562](https://www.rfc-editor.org/rfc/rfc9562).
//
// ## Overview
//
// `uuid` is a domain scalar for identifiers: a record key, a correlation id, a reference another system issued.
// It is 16 octets and nothing else — it reads text in the spellings identifiers arrive in, always renders one
// canonical spelling, compares by its octets and orders by them.
//
// Key rules, each expanded below:
//
// - One rendering, canonical lowercase `8-4-4-4-12` hex, for `.string()`, f-strings and JSON; the other spellings
// are [render specs](#format).
// - Text and octets are different conversions: `uuid(text)` parses, `uuid(bytes)` takes exactly 16 raw octets, so
// `u.bytes() != u.string().bytes()`.
// - A uuid equals only a uuid: `==` against its own string is `false` at run time, and a compile error where both
// types are known.
// - `uuid()` is the Nil uuid (all zero octets), the type's zero value and its only falsy value.
//
// `uuid` values are immutable.
//
// ## Construction
//
// A uuid written in the source is a literal, `uuid"…"`: its text is read at compile time in the spellings
// `uuid(text)` reads (below), so bad text is a compile error, and the value is a constant. The `uuid` prefix is part
// of the literal, not a call: it works where the name `uuid` is bound to something else.
//
// ```go
// uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"              // a literal
// uuid"{F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6}"            // => uuid("f81d4fae-7dec-11d0-a765-00a0c91e6bf6")
// uuid"urn:uuid:f81d4fae-7dec-11d0-a765-00a0c91e6bf6" == uuid"f81d4fae7dec11d0a76500a0c91e6bf6"   // => true
// ```
//
// Text that arrives at run time converts with `uuid(text)` or the member form:
//
// ```go
// uuid("f81d4fae-7dec-11d0-a765-00a0c91e6bf6")            // the canonical text
// uuid("{F81D4FAE-7DEC-11D0-A765-00A0C91E6BF6}")          // => uuid("f81d4fae-7dec-11d0-a765-00a0c91e6bf6")
// uuid("urn:uuid:f81d4fae-7dec-11d0-a765-00a0c91e6bf6")   // => uuid("f81d4fae-7dec-11d0-a765-00a0c91e6bf6")
// uuid("f81d4fae7dec11d0a76500a0c91e6bf6")                // => uuid("f81d4fae-7dec-11d0-a765-00a0c91e6bf6")
// "f81d4fae-7dec-11d0-a765-00a0c91e6bf6".uuid()           // member form on text
// "not a uuid".uuid(undefined)                            // => undefined — the default
// uuid()                                                  // => uuid("00000000-0000-0000-0000-000000000000") — Nil
// undefined.uuid(uuid())                                  // => uuid("00000000-0000-0000-0000-000000000000") — the maybe-missing form
// ```
//
// Text is read in exactly four spellings: canonical `8-4-4-4-12`, the same in braces `{…}`, the URN
// `urn:uuid:…`, and 32 bare hex digits; the hex digits in any case. Nothing else is read — no surrounding
// whitespace, no other dash positions — and bad text raises `conversion`:
//
// ```go
// uuid(" f81d4fae-7dec-11d0-a765-00a0c91e6bf6")    // Error: conversion
// uuid("f81d4fae7-dec-11d0-a765-00a0c91e6bf6")     // Error: conversion
// uuid("f81d4fae7dec11d0a76500a0c91e6bf")          // Error: conversion — 31 hex digits
// ```
//
// `bytes` are the 16 raw octets in network order, never text: anything but exactly 16 raises `conversion`.
// Text held in bytes converts through `string` first:
//
// ```go
// u := uuid"f81d4fae-7dec-11d0-a765-00a0c91e6bf6"
// uuid(u.bytes()) == u            // => true
// uuid(bytes("f81d4fae7dec11d0a76500a0c91e6bf6"))   // Error: conversion — 32 octets, not 16
// uuid(string(bytes("f81d4fae7dec11d0a76500a0c91e6bf6"))) == u   // => true
// ```
//
// New identifiers come from the [`uuid`](kavun:module/uuid) module (versions 1, 4, 6, 7 and 8, over a
// [`rand.generator`](kavun:type/rand.generator) and a time the script passes) or from the defaults
// [`os.uuid_v4()`](kavun:module/os/uuid_v4) and [`os.uuid_v7()`](kavun:module/os/uuid_v7). A v7 UUID carries its
// creation time to the millisecond, readable by anyone with `time(u)`. Where an identifier leaves the system and its
// creation time is sensitive, use v4.
//
// ## Operators
//
// | expression | result | meaning |
// | --- | --- | --- |
// | `u1 == u2` / `u1 != u2` | `bool` | the same 16 octets |
// | `u == x` / `u != x` | `bool` | `false`/`true` against any non-uuid, its own string included; a compile error where both types are known |
// | `u1 < u2` (`<=` `>` `>=`) | `bool` | octet order (RFC 9562 §6.11): for versions 6 and 7, creation order |
// | `u < x`, `x < u` (`x` not a uuid) | raises | no common order; a compile error where both types are known |
// | `u + x`, `u - x`, `u * x`, `u / x`, `u % x` (and the reverse) | raises | no meaning for an identifier |
// | `x in u` | raises | a uuid is no container (`u in a` is the array's `in`) |
// | `-u`, `^u` | raises | no meaning for an identifier |
// | `!u` | `bool` | truthiness — `true` only for `uuid()`, the Nil uuid |
//
// ```go
// a := uuid"017f22e2-79b0-7cc3-98c4-dc0c0c07398f"
// b := uuid"017f22e2-79b1-7cc3-98c4-dc0c0c07398f"
// a < b                                           // => true
// a == "017f22e2-79b0-7cc3-98c4-dc0c0c07398f"     // => false — compare a.string(), or parse the text
// [b, a].sort() == [a, b]                         // => true
// a < 1                                           // Error: invalid_binary_operator
// a + 1                                           // Error: invalid_binary_operator
// 1 in a                                          // Error: invalid_binary_operator
// a in [b, a]                                     // => true
// -a                                              // Error: invalid_unary_operator
// !a                                              // => false
// !uuid()                                         // => true
// ```
//
// ## Conversions out
//
// Every conversion is `x.T([default])`; each has its own entry. `string` and `runes` are the canonical text,
// `bytes` the 16 octets, `time` the timestamp a version 1, 6 or 7 uuid carries.
//
// `json.encode(u)` is the canonical text as a JSON string; `json.decode` never produces a uuid (JSON has no uuid
// type), so a config reads it back with `uuid(cfg.id)`. The binary codec is the 16 octets.
//
// ## For hosts
//
// `kavun.ValueOf` accepts the standard library's `uuid.UUID` directly, and a uuid's `Interface()` is a
// `uuid.UUID`.
//
//kavun:type uuid

// TypeUUID is the uuid type descriptor.
var TypeUUID = ValueTypeDescr{
	Name:         ConstHook(uuidTypeName),                                             // PURE by contract
	String:       uuidTypeString,                                                      // PURE by contract
	Format:       uuidTypeFormat,                                                      // PURE by contract
	Interface:    func(v Value) any { return UUIDOf(v) },                              // PURE by contract
	EncodeJSON:   uuidTypeEncodeJSON,                                                  // PURE by contract
	EncodeBinary: uuidTypeEncodeBinary,                                                // PURE by contract
	DecodeBinary: uuidTypeDecodeBinary,                                                // IMPURE by contract (mutates target)
	IsTrue:       func(v Value) (bool, error) { return UUIDOf(v) != uuid.Nil(), nil }, // PURE by contract: falsy iff uuid() (Nil)
	Len:          ConstHook(int64(1)),                                                 // PURE by contract
	Equal:        uuidTypeEqual,                                                       // PURE by contract
	BinaryOp:     uuidTypeBinaryOp,                                                    // PURE by contract
	AsString:     func(v Value) (string, bool) { return UUIDOf(v).String(), true },    // PURE by contract

	Methods: uuidMethods,
}

// PURE by contract
func uuidTypeString(v Value) string {
	return fmt.Sprintf("uuid(%q)", UUIDOf(v).String())
}

// PURE by contract
func uuidTypeEncodeJSON(v Value) ([]byte, error) {
	return []byte(`"` + UUIDOf(v).String() + `"`), nil
}

// PURE by contract
func uuidTypeEncodeBinary(v Value) ([]byte, error) {
	u := UUIDOf(v)
	return u[:], nil
}

// IMPURE by contract (mutates target)
func uuidTypeDecodeBinary(v *Value, data []byte) error {
	if len(data) != 16 {
		return fmt.Errorf("uuid: expected 16 bytes, got %d", len(data))
	}
	*v = UUIDValue(uuid.UUID(data))
	return nil
}

// PURE by contract
func uuidTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'v' {
		return uuidTypeString(v), nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(uuidTypeName, sp, fspec.AlignLeft), nil
	}
	if sp.Sign != fspec.SignDefault || sp.Grouping != 0 || sp.HasPrec || sp.ZeroPad || sp.CoerceZero || sp.Bare {
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}
	u := UUIDOf(v)
	canonical := u.String()
	upper := false
	switch sp.Verb {
	case 0, '#':
	case 'X':
		upper = true
	default:
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}
	body := canonical
	if sp.Verb == '#' || sp.Tail != "" {
		switch sp.Tail {
		case "urn":
			body = "urn:uuid:" + canonical
		case "braces":
			body = "{" + canonical + "}"
		case "hex":
			body = strings.ReplaceAll(canonical, "-", "")
		default:
			return "", errs.NewFormattingError(fmt.Sprintf("uuid: unknown render %q (expected #urn, #braces or #hex)", "#"+sp.Tail))
		}
	}
	if upper {
		// the hex digits only: the urn: prefix stays as written
		prefix := ""
		if rest, ok := strings.CutPrefix(body, "urn:uuid:"); ok {
			prefix, body = "urn:uuid:", rest
		}
		body = prefix + strings.ToUpper(body)
	}
	return fspec.ApplyGenerics(body, sp, fspec.AlignLeft), nil
}

// PURE by contract
func uuidTypeEqual(v Value, other Value, final bool) bool {
	if other.Type == value.UUID {
		return UUIDOf(v) == UUIDOf(other)
	}
	if final {
		return false
	}
	return ValueTypes[other.Type].Equal(other, v, true)
}

// PURE by contract
func uuidTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}
	if other.Type == value.UUID {
		c := UUIDOf(v).Compare(UUIDOf(other))
		switch op {
		case tokens.Less:
			return BoolValue(c < 0), nil
		case tokens.LessEq:
			return BoolValue(c <= 0), nil
		case tokens.Greater:
			return BoolValue(c > 0), nil
		case tokens.GreaterEq:
			return BoolValue(c >= 0), nil
		}
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), other.TypeName())
	}
	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}

// uuidGregorianOffset is the count of 100 ns intervals from 1582-10-15T00:00:00Z, the epoch of the version 1 and 6
// timestamps, to 1970-01-01T00:00:00Z.
const uuidGregorianOffset = 122192928000000000

// uuidTimestamp is the instant a uuid's timestamp field holds: only the RFC 9562 variant (octet 8 is 10xxxxxx) defines
// the version field, and only versions 1 and 6 (60-bit count of 100 ns since 1582-10-15) and 7 (48-bit unix
// milliseconds) carry a timestamp. The time is UTC; a version 7 timestamp past year 9999 has no time.
func uuidTimestamp(u uuid.UUID) (time.Time, error) {
	if u[8]>>6 != 2 {
		return time.Time{}, fmt.Errorf("not an RFC 9562 uuid (variant bits %02b), so it has no timestamp", u[8]>>6)
	}
	var ticks int64
	switch ver := u[6] >> 4; ver {
	case 1: // time_low(32) time_mid(16) ver+time_high(12)
		ticks = int64(u[6]&0x0f)<<56 | int64(u[7])<<48 | int64(u[4])<<40 | int64(u[5])<<32 |
			int64(u[0])<<24 | int64(u[1])<<16 | int64(u[2])<<8 | int64(u[3])
	case 6: // time_high(32) time_mid(16) ver+time_low(12)
		ticks = int64(u[0])<<52 | int64(u[1])<<44 | int64(u[2])<<36 | int64(u[3])<<28 |
			int64(u[4])<<20 | int64(u[5])<<12 | int64(u[6]&0x0f)<<8 | int64(u[7])
	case 7: // unix_ts_ms(48); rand_a is not read: another generator may hold anything there
		ms := int64(u[0])<<40 | int64(u[1])<<32 | int64(u[2])<<24 | int64(u[3])<<16 | int64(u[4])<<8 | int64(u[5])
		t := time.UnixMilli(ms).UTC()
		if !TimeInRange(t) { // the 48-bit field reaches year 10889
			return time.Time{}, fmt.Errorf("its timestamp is in year %d, outside years 1..9999", t.Year())
		}
		return t, nil
	default:
		return time.Time{}, fmt.Errorf("version %d has no timestamp (only 1, 6 and 7 do)", ver)
	}
	d := ticks - uuidGregorianOffset
	sec, rem := d/10_000_000, d%10_000_000
	if rem < 0 {
		sec--
		rem += 10_000_000
	}
	return time.Unix(sec, rem*100).UTC(), nil
}

// textUUIDMember is the text receivers' `uuid([default])` conversion: the four spellings uuid.Parse reads. A miss
// answers the default as-is, or raises.
func textUUIDMember(name, from, text string, args []Value) (Value, error) {
	if len(args) > 1 {
		return Undefined, ErrArgCount
	}
	if u, err := uuid.Parse(text); err == nil {
		return UUIDValue(u), nil
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return Undefined, errs.NewConversionError(from, name, "expected 8-4-4-4-12 hex digits, {…}, urn:uuid:… or 32 hex digits")
}
