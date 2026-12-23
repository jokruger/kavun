package json

import (
	"fmt"
	"strings"
	"sync"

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
// `encode` writes compact JSON, or indented JSON when given an indent (`json.encode(v, 2)`); a `float` keeps a float
// spelling (`3.0`), so `decode(encode(x))` answers a float for a float and an int for an int. To re-indent JSON text,
// decode it and encode it with an indent: `json.encode(json.decode(s), 2)` (names sorted, numbers respelled).
//
// **Failures.** `decode` raises kind `json_decoding` on malformed input. `decode` is strict: it reads
// exactly one value and raises on anything else — empty input, data after the value, a duplicate object member
// name, invalid UTF-8, an invalid surrogate escape (`"\ud800"`, `"\udcff"`), input nested deeper than 10 000 arrays
// and objects. Its message names the place: `(json.decode) <reason> at line L, column C, within <JSON pointer>` —
// the column counted in characters, the pointer (RFC 6901) to the value being read, left out at the top level:
// `(json.decode) invalid character '}' in literal true (expecting 'e') at line 2, column 12, within /1/x`.
// `decode` reads a number without a fraction or exponent as `int` and any other as `float`, and raises
// `json_decoding` when it does not fit — an integer outside int64 (`(json.decode) number 9223372036854775808 is out
// of int range at line 1, column 1`) or a float that would be ±Inf (`1e999`); it never wraps or clamps. A host
// passing JSON it decoded itself (`json.Number` through `kavun.ValueOf`) gets the same rule —
// [embedding.md § Converting Go values](kavun:doc/embedding#converting-go-values). `encode` raises
// kind `json_encoding` on a value with no JSON representation, naming the path to it once — `.items[0].price: value
// type <compiled-function:price/0> does not support JSON encoding` — and on text holding octets that are not symbols (JSON is
// UTF-8 by definition; encode such text as `bytes`, which goes as base64).
//
//kavun:module json id=value.ModuleJson pure

// Decode JSON text (`bytes` or `string`) into a Kavun value.
//
// `null` is `undefined`, `true` / `false` a `bool`, a string a `string`, a number an `int` (no fraction or exponent)
// or a `float` (`-0` is `0`, `1.0` is `1.0`), an array an `array`, an object a `record`.
//
// The text holds exactly one JSON value, with optional whitespace around it; one UTF-8 byte order mark at the very
// start is skipped (anywhere else it is invalid). Duplicate object member names, invalid UTF-8 and invalid
// surrogate escapes raise `json_decoding`, worded with the place:
//
// ```go
// json := import("json")
// json.decode(b"\xef\xbb\xbf{\"a\": [1, 2.5, null]}")   // => {"a": [1, 2.5, undefined]}
// json.decode("{\"a\": 1, \"a\": 2}")    // Error: json_decoding
// json.decode("1 2")                      // Error: json_decoding
// json.decode("")                         // Error: json_decoding
// ```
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

// Encode a Kavun value as JSON `bytes`: compact, or indented when `indent` is given.
//
// Compact JSON has no spaces. With `indent` the JSON is multiline: one array element or object member per line, a
// space after each name, an empty array or object as `[]` / `{}`. An `int` n ≥ 0 indents n spaces per level, a
// `string` of spaces and tabs is the indent of one level; `0` and `""` put each part on its own line unindented.
// A negative int or a string holding any other character raises `invalid_value`.
//
// ```go
// json := import("json")
// json.encode({b: [1, 2.0], a: "x"}).string()    // => "{\"a\":\"x\",\"b\":[1,2.0]}"
// json.encode({b: [1, {}], a: []}, 2).string()    // => "{\n  \"a\": [],\n  \"b\": [\n    1,\n    {}\n  ]\n}"
// json.encode([1, 2], "\t").string()              // => "[\n\t1,\n\t2\n]"
// json.encode([1, 2], 0).string()                 // => "[\n1,\n2\n]"
// json.encode([1], -1)                            // Error: invalid_value
// json.encode([1], "--")                          // Error: invalid_value
// ```
//
// | Kavun value | JSON |
// | --- | --- |
// | `undefined` | `null` |
// | `bool` | `true` / `false` |
// | `int`, `byte`, `rune` | a number |
// | `float` | a number that reads back as a float: a whole value gets `.0` (`3.0`, `-0.0`), and an exponent below 1e-6 and from 1e21 (`1e-7`, `1e+21`); NaN and ±Inf raise |
// | `decimal` | a string, its exact text |
// | `string`, `runes` | a string |
// | `bytes` | a base64 string |
// | `time`, `date`, `uuid`, `regex`, an enum element | a string: RFC 3339, the ISO date, the canonical form, the pattern, the name |
// | `array` | an array |
// | `record`, `dict` | an object, its names sorted |
// | `error` | `{"error": <its payload's text>}` |
// | a host type | what its `EncodeJSON` hook answers, checked as JSON and indented with the rest |
//
// The same value always encodes to the same octets: object names are sorted. Strings are escaped as JSON requires
// and no further — no HTML escaping, U+2028 and U+2029 as they are. A `range`, a function and every other value
// without a JSON form raise `json_encoding`, naming the path to it; so does a host type's hook answering text that
// is no JSON value.
//
// ```go
// json := import("json")
// json.encode([3.0, -0.0, 1e20, 1e21, 0.5]).string()   // => "[3.0,-0.0,100000000000000000000.0,1e+21,0.5]"
// json.decode(json.encode(3.0))                         // => 3.0
// json.encode({items: [{price: 1..3}]})                 // Error: json_encoding
// ```
//
//kavun:fn encode slot=1 pure func(any value[, int | string indent]) bytes
func jsonEncode(vm core.VM, args []core.Value) (core.Value, error) {
	if len(args) > 2 {
		return core.Undefined, core.ErrArgCount
	}
	if len(args) == 1 {
		// the encoder's text, estimated as the render it resembles and charged before it is built: a shared body
		// is encoded once per occurrence, so the text can be far larger than what the run holds
		if err := core.ChargeJSON(vm, "json.encode", args[0]); err != nil {
			return core.Undefined, err
		}
		// polls the run's abort: a shared body is encoded per occurrence
		b, err := core.EncodeJSONChecked(vm, args[0])
		return encodeResult(vm, b, err)
	}

	indent, err := indentArg(vm, args[1])
	if err != nil {
		return core.Undefined, err
	}
	// the text with its indentation, estimated and charged before it is built, and refused past the octet limit
	// before anything is built (with or without a memory limit); then the indent itself
	if err := core.ChargeJSONIndent(vm, "json.encode", args[0], indent.n); err != nil {
		return core.Undefined, err
	}
	if indent.s == "" && indent.n > 0 {
		if err := core.Charge(vm, "json.encode", core.StringFootprint(indent.n)); err != nil {
			return core.Undefined, err
		}
		indent.s = strings.Repeat(" ", indent.n)
	}
	b, err := core.EncodeJSONIndent(vm, args[0], indent.s)
	return encodeResult(vm, b, err)
}

// encodeResult answers the JSON b as bytes, charged at its exact size (the estimate paid for the build), or err as it
// stands: the encoder already translated it into json_encoding (or it is fatal, or the run's abort).
func encodeResult(vm core.VM, b []byte, err error) (core.Value, error) {
	if err != nil {
		return core.Undefined, err
	}
	if err := core.Charge(vm, "json.encode", core.BytesFootprint(len(b))); err != nil {
		return core.Undefined, err
	}
	return core.NewBytesValue(b, false), nil
}

// indentSpec is the indent of one level of json.encode's multiline JSON: its text s, or — for an int — n spaces
// not yet built (s ""); n is the indent's length either way.
type indentSpec struct {
	s string
	n int
}

// indentSlot is the declared type of json.encode's indent parameter, `int | string`: an argument is stored into it
// as a declared slot stores it (a byte, a bool to an int; runes, bytes, a rune to a string).
var indentSlot = sync.OnceValues(func() (core.TypeSet, error) { return core.NewTypeSet(false, "int", "string") })

// indentArg reads json.encode's indent: an int n ≥ 0 (n spaces), or a string of spaces and tabs (core.CheckJSONIndent).
// Any other value of either is invalid_value, checked here — jsontext's WithIndent panics on any other character —
// and so is an indent past seq.MaxSequenceLen octets.
func indentArg(vm core.VM, a core.Value) (indentSpec, error) {
	ts, err := indentSlot()
	if err != nil {
		return indentSpec{}, err
	}
	a, err = ts.StoreCharged(vm, a, core.StoreSite{Form: core.StoreArgument, Func: "json.encode", Name: "indent"})
	if err != nil {
		// a number's text is no indent (2.5 is no "2.5"): no string(x) hint; int(f) for a whole float stays
		if e := errs.AsError(err); e != nil && e.Hint != nil && strings.Contains(e.Hint(), "string(") {
			return indentSpec{}, core.WithoutHint(err)
		}
		return indentSpec{}, err
	}
	if a.Type == value.Int {
		n, _ := a.AsInt()
		switch {
		case n < 0:
			return indentSpec{}, errs.NewInvalidValueError(fmt.Sprintf("(json.encode) indent %d is negative", n))
		case n > seq.MaxSequenceLen:
			return indentSpec{}, errs.NewInvalidValueError(fmt.Sprintf("(json.encode) indent %d is past the %d octet limit", n, seq.MaxSequenceLen))
		}
		return indentSpec{n: int(n)}, nil
	}
	s, _ := a.AsString()
	if err := core.CheckJSONIndent("json.encode", s); err != nil {
		return indentSpec{}, err
	}
	return indentSpec{s: s, n: len(s)}, nil
}
