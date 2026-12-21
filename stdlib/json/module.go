package json

import (
	"bytes"
	gojson "encoding/json"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

// JSON encoding and decoding of Kavun values.
//
// Example:
//
// ```go
// json := import("json")
// json.encode({"a": 1, "b": true})
// ```
//
// **Failures.** `decode` and `indent` raise kind `json_decoding` on malformed input. `decode` reads a number without a
// fraction or exponent as `int` and any other as `float`, and raises `json_decoding` when it does not fit — an integer
// outside int64 (`(json.decode) number 9223372036854775808 is out of int range`) or a float that would be ±Inf
// (`1e999`); it never wraps or clamps. A host passing JSON it decoded itself (`json.Number` through `kavun.ValueOf`)
// gets the same rule — [embedding.md § Converting Go values](kavun:doc/embedding#converting-go-values). `encode` raises
// kind `json_encoding` on a value with no JSON representation, naming the path to it once — `.items[0].price: value
// type <compiled-function:price/0> does not support JSON encoding` — and on text holding octets that are not symbols (JSON is
// UTF-8 by definition; encode such text as `bytes`, which goes as base64).
//
//kavun:module json id=value.ModuleJson pure

// Decode JSON text (`bytes` or `string`) into a Kavun value.
//
// `data` is a [`bytes` parameter](kavun:doc/stdlib#the-parameter-decides-the-role): `bytes`, or text — a `string`,
// `runes`, a `rune` or a `byte` — as the octets of its text. An array raises `invalid_argument_type`: `bytes(xs)`
// converts an array of octets.
//
//kavun:fn decode slot=0 pure func(bytes data) any
func jsonDecode(vm core.VM, args []core.Value) (core.Value, error) {

	b, err := jsonDataArg("json.decode", args[0])
	if err != nil {
		return core.Undefined, err
	}

	v, err := Decode(b)
	if err != nil {
		// Single translation point for the decoder's Go errors; an internal one (a contained decoder panic) is
		// already an *errs.Error and passes through with its own fatal severity.
		if e := errs.AsError(err); e != nil {
			return core.Undefined, err
		}
		return core.Undefined, errs.NewJSONDecodingError("(json.decode) " + err.Error())
	}

	return v, nil
}

// jsonDataArg reads the JSON text parameter data of name (core.OctetsArg), without the hint of an enum element's
// name (e.string()): an element's name is rarely JSON text, so following it would not decode.
func jsonDataArg(name string, a core.Value) ([]byte, error) {
	b, err := core.OctetsArg(name, "data", a)
	if err != nil && a.Type == value.Enum {
		return nil, core.WithoutHint(err)
	}
	return b, err
}

// Encode a Kavun value as JSON bytes.
//
//kavun:fn encode slot=1 pure func(any value) bytes
func jsonEncode(vm core.VM, args []core.Value) (core.Value, error) {

	b, err := Encode(args[0])
	if err != nil {
		// Value.EncodeJSON already translated this into a json_encoding error; raise it as it stands.
		return core.Undefined, err
	}

	return core.NewBytesValue(b, false), nil
}

// Pretty-format JSON text with a line `prefix` and an `indent` per level.
//
// `data` is a [`bytes` parameter](kavun:doc/stdlib#the-parameter-decides-the-role): `bytes`, or text — a `string`,
// `runes`, a `rune` or a `byte` — as the octets of its text. An array raises `invalid_argument_type`: `bytes(xs)`
// converts an array of octets.
// `prefix` and `indent` are text.
//
//kavun:fn indent slot=2 pure func(bytes data, string prefix, string indent) bytes
func jsonIndent(vm core.VM, args []core.Value) (core.Value, error) {

	b, err := jsonDataArg("json.indent", args[0])
	if err != nil {
		return core.Undefined, err
	}

	// a number is no prefix or indent its text spells (indent 2 is two spaces, not "2"): no string(x) hint
	prefix, err := core.TextArg("json.indent", "prefix", args[1])
	if err != nil {
		return core.Undefined, core.WithoutHint(err)
	}

	indent, err := core.TextArg("json.indent", "indent", args[2])
	if err != nil {
		return core.Undefined, core.WithoutHint(err)
	}

	var dst bytes.Buffer
	err = gojson.Indent(&dst, b, prefix, indent)
	if err != nil {
		return core.Undefined, errs.NewJSONDecodingError("(json.indent) " + err.Error())
	}

	return core.NewBytesValue(dst.Bytes(), false), nil
}

// Escape JSON text for safe embedding in HTML.
//
// `data` is a [`bytes` parameter](kavun:doc/stdlib#the-parameter-decides-the-role): `bytes`, or text — a `string`,
// `runes`, a `rune` or a `byte` — as the octets of its text. An array raises `invalid_argument_type`: `bytes(xs)`
// converts an array of octets.
//
//kavun:fn html_escape slot=3 pure func(bytes data) bytes
func jsonHTMLEscape(vm core.VM, args []core.Value) (core.Value, error) {

	b, err := jsonDataArg("json.html_escape", args[0])
	if err != nil {
		return core.Undefined, err
	}

	var dst bytes.Buffer
	gojson.HTMLEscape(&dst, b)
	return core.NewBytesValue(dst.Bytes(), false), nil
}
