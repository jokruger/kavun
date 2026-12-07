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
//kavun:fn decode slot=1 pure (s) -> bytes
func hexDecodeString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	s1, err := core.TextArg("hex.decode", "first", args[0])
	if err != nil {
		return core.Undefined, core.WithoutHint(err) // encoded text: a number's text is no reading of it
	}
	res, err := hex.DecodeString(s1)
	if err != nil {
		return modkit.RaiseGo(errs.KindConversion, "hex.decode", err)
	}
	return core.NewBytesValue(res, false), nil
}

// Encode `data` as hexadecimal text.
//
// `data` is [bytes-compatible](kavun:doc/stdlib#the-parameter-decides-the-role): `bytes`, a `string` or `runes` (the
// octets of its text), or an array whose elements store as `bytes` elements do — each an `int` in [0, 255], a `byte`
// or a `bool` (0 / 1); text or any other element raises `invalid_argument_type`, an `int` out of range
// `invalid_value`.
//
// ```go
// hex := import("hex")
// hex.encode(b"ok")          // => "6f6b"
// hex.encode([111, 107])     // => "6f6b"
// hex.encode([1, true])      // => "0101"
// hex.encode(["1"])          // Error: invalid_argument_type
// hex.encode([256])          // Error: invalid_value
// ```
//
//kavun:fn encode slot=0 pure (data) -> string
func hexEncodeToString(vm core.VM, args []core.Value) (ret core.Value, err error) {
	y1, err := core.OctetsArg("hex.encode", "first", args[0])
	if err != nil {
		return core.Undefined, err
	}
	res := hex.EncodeToString(y1)
	return core.NewStringValue(res), nil
}
