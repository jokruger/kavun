package hex

import (
	"encoding/hex"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/stdlib/internal/modkit"
)

// Hexadecimal encoding and decoding of bytes.
//
// Example:
//
// ```go
// hex := import("hex")
// hex.encode(bytes("ok"))
// ```
//
// **Failures.** A malformed input raises kind `conversion`: `(hex.decode) encoding/hex: invalid byte …`.
//
//kavun:module hex id=value.ModuleHex pure

// Decode hexadecimal text.
//
// `s` is a `string`.
//
//kavun:fn decode slot=1 pure func(string s) bytes
func hexDecodeString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s1, err := core.TextArg("hex.decode", "s", args[0])
	if err != nil {
		return core.Undefined, core.WithoutHint(err) // encoded text: a number's text is no reading of it
	}
	if err := core.Charge(vm, "hex.decode", core.BytesFootprint(hex.DecodedLen(len(s1)))); err != nil {
		return core.Undefined, err
	}
	res, err := hex.DecodeString(s1)
	if err != nil {
		return modkit.RaiseGo(errs.KindConversion, "hex.decode", err)
	}
	return core.NewBytesValue(res, false), nil
}

// Encode `data` as hexadecimal text.
//
// `data` is a [`bytes` parameter](kavun:doc/stdlib#the-parameter-decides-the-role): `bytes`, or text — a `string`,
// `runes`, a `rune` or a `byte` — as the octets of its text. An array raises `invalid_argument_type`: `bytes(xs)`
// converts an array of octets.
//
// ```go
// hex := import("hex")
// hex.encode(b"ok")          // => "6f6b"
// hex.encode("ok")           // => "6f6b"
// hex.encode([111, 107])     // Error: invalid_argument_type — hint: convert explicitly: bytes(xs)
// hex.encode(bytes([111, 107]))   // => "6f6b"
// ```
//
//kavun:fn encode slot=0 pure func(bytes data) string
func hexEncodeToString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	y1, err := core.OctetsArg("hex.encode", "data", args[0])
	if err != nil {
		return core.Undefined, err
	}
	if err := core.Charge(vm, "hex.encode", core.StringFootprint(hex.EncodedLen(len(y1)))); err != nil {
		return core.Undefined, err
	}
	res := hex.EncodeToString(y1)
	return core.NewStringValue(res), nil
}
