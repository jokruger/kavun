package json

import (
	"strings"
	"sync"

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
// `encode` writes compact JSON, or indented JSON when given an indent (`json.encode(v, 2)`); a `float` keeps a float
// spelling (`3.0`), so `decode(encode(x))` answers a float for a float and an int for an int. To re-indent JSON text,
// decode it and encode it with an indent: `json.encode(json.decode(s), 2)` (names sorted, numbers respelled).
//
// **Text round-trips.** JSON text is UTF-8; a Kavun string may hold octets that are not symbols
// ([string: Undecodable octets](kavun:type/string#undecodable-octets)). `encode` writes each such octet as the JSON
// escape of its octet escape, `\udcXX` (`"a\udcffb"` for the octets `61 FF 62`), and `decode` reads a lone
// `\udc80`–`\udcff` back as that octet — Python's way, so `decode(encode(s)) == s` for every string. A strict reader
// elsewhere may refuse such JSON; encode the octets as `bytes` (base64) when it must read them.
//
// **Failures.** `decode` raises kind `json_decoding` on malformed input. `decode` is strict: it reads
// exactly one value and raises on anything else — input holding no value, data after the value, a duplicate object
// member name, invalid UTF-8, a lone surrogate escape other than `\udc80`–`\udcff` (`"\ud800"`, `"\udc7f"`), input
// nested deeper than 10 000 arrays and objects. Its message names the place: `(json.decode) <reason> at line L,
// column C, within <JSON pointer>` — the column counted in characters, the pointer (RFC 6901) to the value being
// read, left out at the top level: `(json.decode) invalid character '}' in literal true (expecting 'e') at line 2,
// column 12, within /1/x`; input holding no value at all (empty, whitespace, a byte order mark) reads
// `(json.decode) the input holds no JSON value`.
// `decode` reads a number without a fraction or exponent as `int` and any other as `float`, and raises
// `json_decoding` when it does not fit — an integer outside int64 (`(json.decode) number 9223372036854775808 is out
// of int range at line 1, column 1`) or a float that would be ±Inf (`1e999`); it never wraps or clamps. A host
// passing JSON it decoded itself (`json.Number` through `kavun.ValueOf`) gets the same rule —
// [embedding.md § Converting Go values](kavun:doc/embedding#converting-go-values). `encode` raises
// kind `json_encoding` on a value with no JSON representation, naming the path to it once — `.items[0].price: value
// type <compiled-function:price/0> does not support JSON encoding`.
//
//kavun:module json id=value.ModuleJson pure

// Decode JSON text (`bytes` or `string`) into a Kavun value.
//
// `null` is `undefined`, `true` / `false` a `bool`, a string a `string`, a number an `int` (no fraction or exponent)
// or a `float` (`-0` is `0`, `1.0` is `1.0`), an array an `array`, an object a `record`.
//
// The text holds exactly one JSON value, with optional whitespace around it; one UTF-8 byte order mark at the very
// start is skipped (anywhere else it is invalid). A lone escape `\udc80`–`\udcff` is the octet it stands for
// (`"\udcff"` is the octet FF, what `encode` writes for it); a valid surrogate pair is its symbol. Input holding no
// value, duplicate object member names, invalid UTF-8 and every other lone surrogate escape raise `json_decoding`,
// worded with the place:
//
// ```go
// json := import("json")
// json.decode(b"\xef\xbb\xbf{\"a\": [1, 2.5, null]}")   // => {"a": [1, 2.5, undefined]}
// json.decode("\"a\\udcffb\"") == bytes([0x61, 0xFF, 0x62]).string()   // => true
// json.decode("{\"a\": 1, \"a\": 2}")    // Error: json_decoding
// json.decode("\"\\ud800\"")              // Error: json_decoding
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
// space after each name, an empty array or object as `[]` / `{}`. An `int` from 0 to 255 indents that many spaces
// per level, a `string` of at most 255 spaces and tabs is the indent of one level; `0` and `""` put each part on its
// own line unindented. Any other int or string raises `invalid_value`.
//
// ```go
// json := import("json")
// json.encode({b: [1, 2.0], a: "x"}).string()    // => "{\"a\":\"x\",\"b\":[1,2.0]}"
// json.encode({b: [1, {}], a: []}, 2).string()    // => "{\n  \"a\": [],\n  \"b\": [\n    1,\n    {}\n  ]\n}"
// json.encode([1, 2], "\t").string()              // => "[\n\t1,\n\t2\n]"
// json.encode([1, 2], 0).string()                 // => "[\n1,\n2\n]"
// json.encode([1], 255).len()                     // => 260
// json.encode([1], -1)                            // Error: invalid_value
// json.encode([1], 256)                           // Error: invalid_value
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
// | `string`, `runes` | a string; an octet that is not a symbol as `\udcXX` |
// | `bytes` | a base64 string |
// | `time`, `date`, `uuid`, `regex`, an enum element | a string: RFC 3339, the ISO date, the canonical form, the pattern, the name |
// | `array` | an array |
// | `record`, `dict` | an object, its names sorted |
// | `error` | `{"error": <its payload's text>}` |
// | a host type | what its `EncodeJSON` hook answers, checked as JSON and indented with the rest |
//
// The same value always encodes to the same octets: object names are sorted. Strings are escaped as JSON requires
// and no further — no HTML escaping, U+2028 and U+2029 as they are — and an octet that is not a symbol is written as
// `\udcXX`, in values, names and an error's text alike, so `decode` gives the text back. A `range`, a function and
// every other value without a JSON form raise `json_encoding`, naming the path to it; so does a host type's hook
// answering text that is no JSON value.
//
// ```go
// json := import("json")
// json.encode([3.0, -0.0, 1e20, 1e21, 0.5]).string()   // => "[3.0,-0.0,100000000000000000000.0,1e+21,0.5]"
// json.decode(json.encode(3.0))                         // => 3.0
// s := bytes([0x61, 0xFF]).string()
// json.encode({s: s}).string()                          // => "{\"s\":\"a\\udcff\"}"
// json.decode(json.encode([s]))[0] == s                 // => true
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
	// before anything is built (with or without a memory limit)
	if err := core.ChargeJSONIndent(vm, "json.encode", args[0], len(indent)); err != nil {
		return core.Undefined, err
	}
	b, err := core.EncodeJSONIndent(vm, args[0], indent)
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

// indentSlot is the declared type of json.encode's indent parameter, `int | string`: an argument is stored into it
// as a declared slot stores it (a byte, a bool to an int; runes, bytes, a rune to a string).
var indentSlot = sync.OnceValues(func() (core.TypeSet, error) { return core.NewTypeSet(false, "int", "string") })

// indentArg reads json.encode's indent and answers the indent of one level: an int in 0…255 (that many spaces), or
// a string of at most 255 spaces and tabs (core.CheckJSONIndent: invalid_value otherwise — jsontext's WithIndent
// panics on any other character).
func indentArg(vm core.VM, a core.Value) (string, error) {
	ts, err := indentSlot()
	if err != nil {
		return "", err
	}
	a, err = ts.StoreCharged(vm, a, core.StoreSite{Form: core.StoreArgument, Func: "json.encode", Name: "indent"})
	if err != nil {
		// a number's text is no indent (2.5 is no "2.5"): no string(x) hint; int(f) for a whole float stays
		if e := errs.AsError(err); e != nil && e.Hint != nil && strings.Contains(e.Hint(), "string(") {
			return "", core.WithoutHint(err)
		}
		return "", err
	}
	return core.CheckJSONIndent("json.encode", a)
}
