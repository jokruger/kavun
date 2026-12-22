package json

import (
	"bytes"
	gojson "encoding/json"
	"fmt"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/seq"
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
// **Failures.** `decode` and `indent` raise kind `json_decoding` on malformed input — for `decode` also on input
// nested deeper than 10 000 arrays and objects (`(json.decode) nesting deeper than 10000 levels`). `decode` reads a number without a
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

	v, err := decode(vm, b)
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
	// the encoder's text, estimated as the render it resembles and charged before it is built: a shared body is
	// encoded once per occurrence, so the text can be far larger than what the run holds
	if err := core.ChargeRender(vm, "json.encode", args[0]); err != nil {
		return core.Undefined, err
	}
	b, err := core.EncodeJSONChecked(vm, args[0]) // polls the run's abort: a shared body is encoded per occurrence
	if err != nil {
		// Value.EncodeJSON already translated this into a json_encoding error; raise it as it stands.
		return core.Undefined, err
	}

	// the result, held by the run: charged at its exact size (the estimate above paid for the build)
	if err := core.Charge(vm, "json.encode", core.BytesFootprint(len(b))); err != nil {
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

	// the result's exact size, charged before it is built: a deep input grows by depth × indent per line
	size := indentSize(b, prefix, indent)
	if size > seq.MaxSequenceLen {
		return core.Undefined, errs.NewInvalidValueError(fmt.Sprintf("(json.indent) the result would be past the %d octet limit", seq.MaxSequenceLen))
	}
	if err := core.Charge(vm, "json.indent", core.BytesFootprint(int(size))); err != nil {
		return core.Undefined, err
	}
	var dst bytes.Buffer
	dst.Grow(int(size))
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

	size := htmlEscapeSize(b)
	if err := core.Charge(vm, "json.html_escape", core.BytesFootprint(size)); err != nil {
		return core.Undefined, err
	}
	var dst bytes.Buffer
	dst.Grow(size)
	gojson.HTMLEscape(&dst, b)
	return core.NewBytesValue(dst.Bytes(), false), nil
}

// indentSize is the size of what encoding/json's Indent writes for src (its algorithm, counting instead of
// appending, read with this package's scanner): every octet but the space between tokens, ": " for ':', and a line —
// '\n', prefix, depth × indent — after an opening bracket (unless the composite is empty), each ',' and before a
// closing bracket. Up to a syntax error it counts what Indent builds before refusing. It stops counting once the
// size passes seq.MaxSequenceLen (the caller refuses that), so it never overflows.
func indentSize(src []byte, prefix, indent string) int64 {
	var scan scanner
	scan.reset()
	needIndent := false
	depth := int64(0)
	size := int64(0)
	line := func() int64 { return 1 + int64(len(prefix)) + depth*int64(len(indent)) }
	for _, c := range src {
		if size > seq.MaxSequenceLen {
			break
		}
		scan.bytes++
		v := scan.step(&scan, c)
		if v == scanSkipSpace {
			continue
		}
		if v == scanError {
			break
		}
		if needIndent && v != scanEndObject && v != scanEndArray {
			needIndent = false
			depth++
			size += line()
		}
		if v == scanContinue {
			size++
			continue
		}
		switch c {
		case '{', '[':
			needIndent = true
			size++
		case ',':
			size += 1 + line()
		case ':':
			size += 2
		case '}', ']':
			if needIndent {
				needIndent = false
			} else {
				depth--
				size += line()
			}
			size++
		default:
			size++
		}
	}
	return size
}

// htmlEscapeSize is the size of what encoding/json's HTMLEscape writes for src: <, > and & become \u003c (six
// octets), U+2028 and U+2029 (three octets) \u2028 / \u2029.
func htmlEscapeSize(src []byte) int {
	size := len(src)
	for i, c := range src {
		switch {
		case c == '<' || c == '>' || c == '&':
			size += 5
		case c == 0xE2 && i+2 < len(src) && src[i+1] == 0x80 && src[i+2]&^1 == 0xA8:
			size += 3
		}
	}
	return size
}
