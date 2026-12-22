package base64

import (
	"encoding/base64"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/stdlib/internal/modkit"
)

// Base64 encoding and decoding: the standard and URL-safe alphabets, with or without padding.
//
// Example:
//
// ```go
// base64 := import("base64")
// base64.encode(bytes("hello"))
// ```
//
// **Failures.** A malformed input raises kind `conversion`, with the function name in the message: `(base64.decode)
// illegal base64 data at input byte 0`.
//
//kavun:module base64 id=value.ModuleBase64 pure

// Decode URL-safe Base64 text written without padding.
//
// `s` is a `string`.
//
//kavun:fn raw_url_decode slot=7 pure func(string s) bytes
func b64RawURLDecodeString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s1, err := core.TextArg("base64.raw_url_decode", "s", args[0])
	if err != nil {
		return core.Undefined, core.WithoutHint(err) // encoded text: a number's text is no reading of it
	}
	if err := core.Charge(vm, "base64.raw_url_decode", core.BytesFootprint(base64.RawURLEncoding.DecodedLen(len(s1)))); err != nil {
		return core.Undefined, err
	}
	res, err := base64.RawURLEncoding.DecodeString(s1)
	if err != nil {
		return modkit.RaiseGo(errs.KindConversion, "base64.raw_url_decode", err)
	}
	return core.NewBytesValue(res, false), nil
}

// Decode URL-safe Base64 text.
//
// `s` is a `string`.
//
//kavun:fn url_decode slot=5 pure func(string s) bytes
func b64URLDecodeString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s1, err := core.TextArg("base64.url_decode", "s", args[0])
	if err != nil {
		return core.Undefined, core.WithoutHint(err) // encoded text: a number's text is no reading of it
	}
	if err := core.Charge(vm, "base64.url_decode", core.BytesFootprint(base64.URLEncoding.DecodedLen(len(s1)))); err != nil {
		return core.Undefined, err
	}
	res, err := base64.URLEncoding.DecodeString(s1)
	if err != nil {
		return modkit.RaiseGo(errs.KindConversion, "base64.url_decode", err)
	}
	return core.NewBytesValue(res, false), nil
}

// Decode standard Base64 text written without padding.
//
// `s` is a `string`.
//
//kavun:fn raw_decode slot=3 pure func(string s) bytes
func b64RawDecodeString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s1, err := core.TextArg("base64.raw_decode", "s", args[0])
	if err != nil {
		return core.Undefined, core.WithoutHint(err) // encoded text: a number's text is no reading of it
	}
	if err := core.Charge(vm, "base64.raw_decode", core.BytesFootprint(base64.RawStdEncoding.DecodedLen(len(s1)))); err != nil {
		return core.Undefined, err
	}
	res, err := base64.RawStdEncoding.DecodeString(s1)
	if err != nil {
		return modkit.RaiseGo(errs.KindConversion, "base64.raw_decode", err)
	}
	return core.NewBytesValue(res, false), nil
}

// Decode standard Base64 text.
//
// `s` is a `string`.
//
//kavun:fn decode slot=1 pure func(string s) bytes
func b64DecodeString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s1, err := core.TextArg("base64.decode", "s", args[0])
	if err != nil {
		return core.Undefined, core.WithoutHint(err) // encoded text: a number's text is no reading of it
	}
	if err := core.Charge(vm, "base64.decode", core.BytesFootprint(base64.StdEncoding.DecodedLen(len(s1)))); err != nil {
		return core.Undefined, err
	}
	res, err := base64.StdEncoding.DecodeString(s1)
	if err != nil {
		return modkit.RaiseGo(errs.KindConversion, "base64.decode", err)
	}
	return core.NewBytesValue(res, false), nil
}

// Encode `data` as URL-safe Base64 without padding.
//
// `data` is a [`bytes` parameter](kavun:doc/stdlib#the-parameter-decides-the-role): `bytes`, or text — a `string`,
// `runes`, a `rune` or a `byte` — as the octets of its text. An array raises `invalid_argument_type`: `bytes(xs)`
// converts an array of octets.
//
//kavun:fn raw_url_encode slot=6 pure func(bytes data) string
func b64RawURLEncodeToString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	y1, err := core.OctetsArg("base64.raw_url_encode", "data", args[0])
	if err != nil {
		return core.Undefined, err
	}
	if err := core.Charge(vm, "base64.raw_url_encode", core.StringFootprint(base64.RawURLEncoding.EncodedLen(len(y1)))); err != nil {
		return core.Undefined, err
	}
	res := base64.RawURLEncoding.EncodeToString(y1)
	return core.NewStringValue(res), nil
}

// Encode `data` as URL-safe Base64.
//
// `data` is a [`bytes` parameter](kavun:doc/stdlib#the-parameter-decides-the-role): `bytes`, or text — a `string`,
// `runes`, a `rune` or a `byte` — as the octets of its text. An array raises `invalid_argument_type`: `bytes(xs)`
// converts an array of octets.
//
//kavun:fn url_encode slot=4 pure func(bytes data) string
func b64URLEncodeToString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	y1, err := core.OctetsArg("base64.url_encode", "data", args[0])
	if err != nil {
		return core.Undefined, err
	}
	if err := core.Charge(vm, "base64.url_encode", core.StringFootprint(base64.URLEncoding.EncodedLen(len(y1)))); err != nil {
		return core.Undefined, err
	}
	res := base64.URLEncoding.EncodeToString(y1)
	return core.NewStringValue(res), nil
}

// Encode `data` as standard Base64 without padding.
//
// `data` is a [`bytes` parameter](kavun:doc/stdlib#the-parameter-decides-the-role): `bytes`, or text — a `string`,
// `runes`, a `rune` or a `byte` — as the octets of its text. An array raises `invalid_argument_type`: `bytes(xs)`
// converts an array of octets.
//
//kavun:fn raw_encode slot=2 pure func(bytes data) string
func b64RawEncodeToString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	y1, err := core.OctetsArg("base64.raw_encode", "data", args[0])
	if err != nil {
		return core.Undefined, err
	}
	if err := core.Charge(vm, "base64.raw_encode", core.StringFootprint(base64.RawStdEncoding.EncodedLen(len(y1)))); err != nil {
		return core.Undefined, err
	}
	res := base64.RawStdEncoding.EncodeToString(y1)
	return core.NewStringValue(res), nil
}

// Encode `data` as standard Base64.
//
// `data` is a [`bytes` parameter](kavun:doc/stdlib#the-parameter-decides-the-role): `bytes`, or text — a `string`,
// `runes`, a `rune` or a `byte` — as the octets of its text. An array raises `invalid_argument_type`: `bytes(xs)`
// converts an array of octets.
//
//kavun:fn encode slot=0 pure func(bytes data) string
func b64EncodeToString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	y1, err := core.OctetsArg("base64.encode", "data", args[0])
	if err != nil {
		return core.Undefined, err
	}
	if err := core.Charge(vm, "base64.encode", core.StringFootprint(base64.StdEncoding.EncodedLen(len(y1)))); err != nil {
		return core.Undefined, err
	}
	res := base64.StdEncoding.EncodeToString(y1)
	return core.NewStringValue(res), nil
}
