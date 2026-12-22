package core

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"unsafe"

	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/binary"
	"github.com/jokruger/kavun/internal/format"
	"github.com/jokruger/kavun/internal/seq"
	"github.com/jokruger/kavun/internal/text"
)

const (
	dictTypeName          = value.DictName
	immutableDictTypeName = "immutable-dict"
)

type Dict struct {
	Elements map[string]Value
	mark     heldMark // the memory walk's visit mark (core/held.go)
	// IsView reports whether Elements is shared with another value (a record it
	// was viewed from); set only by the explicit _view constructors
	IsView bool
}

func (o *Dict) Set(elements map[string]Value) {
	o.Elements = elements
}

// sortedKeys returns the dict's keys in lexical order. EVERY key enumeration on a map goes through this (or
// through the iterator, which sorts the same way): members, iteration, rendering and encoding alike. Key order
// is part of the language contract, not an implementation detail — never walk o.Elements directly to produce
// an observable sequence, or the Go map's randomized order leaks into script behaviour.
func (o *Dict) sortedKeys() []string {
	keys := make([]string, 0, len(o.Elements))
	for k := range o.Elements {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func NewDictValue(m map[string]Value, immutable bool) Value {
	if m == nil {
		// a nil map reads fine but PANICS the host on assignment — every dict must be writable
		m = make(map[string]Value)
	}
	o := &Dict{Elements: m}
	return Value{Type: value.Dict, Immutable: immutable, Ptr: unsafe.Pointer(o)}
}

// Mutable string-keyed maps.
//
// ## Overview
//
// **A dict is a set of keys, each with an attached value: the key is the element, the value is the attachment.**
// That one sentence generates the whole surface. Search members (`contains`, `contains_only`, `count`) match keys,
// and the tests (`any`, `all`, `index_if`, `keep_if`, …) are given the key; `keys()` and `values()` name the two
// axes; `keep`/`remove` keep or drop whole entries; `map` transforms the attachment with the keys fixed. Any operation that would have to choose between the key axis and the value
// axis is deliberately absent — instead you name the collection you mean: `d.values().contains(x)`,
// `d.values().sum()`, `d.keys().min()`.
//
// Dicts are reference-typed: `b = a` shares the underlying map, `copy()` makes an independent one — see
// [container semantics](kavun:doc/container_semantics). Keys are always strings. Values can be anything.
//
// `dict` and [`record`](kavun:type/record) are the same map shape with two access grammars: on a `dict`, `d[k]` is
// element access and `d.name(...)` is a member-function call; on a `record`, `r.k` is field access and there are no
// member functions at all. Conversions between them are one call in either direction (see [`record()`](#record) and
// [`dict()`](#dict)).
//
// The two failure modes shared by the surface:
//
// - Every `_in_place` twin raises `not_mutable` on a frozen receiver; on success it mutates the shared map and
// returns the receiver, so mutators chain.
// - The match members require their argument: a bare `d.keep()` / `d.contains()` / `d.count()` raises
// `wrong_num_arguments`.
//
// There is **no `.string()`** on dict, and the free `string(d)` raises too — a map's content has no text form.
// The rendering is `format()` / f-strings.
//
// ## Literals and construction
//
// There is no dict literal — `{a: 1}` is a [record](kavun:type/record) literal. A dict is built by the `dict()`
// constructor:
//
// ```go
// d := dict({a: 1, b: 2})      // from a record literal: dict({"a": 1, "b": 2})
// q := dict({"x y": 1})        // string key form for keys that aren't identifiers
// e := dict()                  // empty dict — a real, writable map:
// e["x"] = 1
// e                            // => dict({"x": 1})
//
// // a dict argument is copied, never aliased — a constructor constructs
// c := dict(d)                 // a new, independent dict (shallow: values are shared)
// c["a"] = 9                   // d["a"] is still 1
// dict(freeze(d))              // mutable again
// ```
//
// ### The entries form
//
// `dict([[k, v], ...])` constructs from a list of entries, where each element must be exactly a 2-element array —
// anything else raises (`conversion`). A key is read as `d[k]` reads one (below): text, or a `rune` or a `byte` as
// its one-symbol text; a number, a `bool` or any other key raises `conversion` — the conversion is written,
// `[string(k), v]`. A duplicate key is last-one-wins. `arr.dict()` is the same reading as a member on `array`:
//
// ```go
// dict([["a", 1], ["b", 2]])       // => dict({"a": 1, "b": 2})
// [["a", 1], ["b", 2]].dict()      // same
// dict([[1, "x"], [2.5, "y"]])     // Error: conversion — a number is no key
// dict([[string(1), "x"], [string(2.5), "y"]])   // => dict({"1": "x", "2.5": "y"})
// dict([[1, 2, 3]])                // Error: conversion — an entry is exactly [key, value]
// ```
//
// The reverse edge is [`d.array()`](#array), which answers the
// entries key-sorted — the two round-trip up to ordering.
//
// ### From a record
//
// ```go
// dict({a: 1})          // independent dict with the record's entries
// dict_view({a: 1})     // a dict sharing the record's map — see record: views
// ```
//
// The `_view` pair is the one place the constructor rule does **not** apply: `dict()` / `record()` always build
// a new value, and `dict_view()` / `record_view()` always share storage — that is their entire job, and the only
// way to get shared storage in the language. On an argument that is already the target type there is nothing to
// borrow — `d` already owns its map — so `dict_view(d)` answers `d` itself and `is_view(d)` stays `false`.
//
// ## Keys and the index operator
//
// Keys are strings. A key written in the index slot (`d[k]`, `d[k] = v`, `k in d`, a key list, a subset access)
// converts per type only: text (`string`, `runes`, `bytes`) is its text, and a `rune` or a `byte` widens to its
// one-symbol text — `d['a']` and `d[b'A']` key `"a"` and `"A"`, a high octet like `b'\xFF'` keys its escape text
// `"\xff"`. A number or a `bool` is no key — its text depends on its format — and raises `invalid_index_type` (the
// hint writes the conversion, `d[string(n)]`); so does every other type (a `dict`, a `record`, a callable,
// `undefined`). An `array` or a `range` is never a key: in the index slot it is a **list of keys** (see below),
// read and written as the keys it lists.
//
// ```go
// d := dict({a: 1})
// d["1"] = "x"          // stored under "1"
// d['b'] = "y"          // stored under "b" — a rune widens to its text
// d[b'A'] = "w"         // stored under "A" — a byte's text is its ASCII symbol
// d[b'\xFF'] = "v"      // stored under "\xff" — a high octet's text is its escape
// d[1] = "z"            // Error: invalid_index_type — a number is no key
// d[string(1)]          // => "x" — the conversion, written
// d[true]               // Error: invalid_index_type
//
// d[{k: 1}]             // Error: invalid_index_type — a record is no key
// d[dict()]             // Error: invalid_index_type
// d[func() { return 1 }]  // Error: invalid_index_type
// d[undefined]          // Error: invalid_index_type
// d[b'\xFF']            // => "v" — the same entry d[b'\xFF'] wrote, under "\xff"
// d[["1", "b"]]         // => ["x", "y"] — a list of keys
// d[["1", "b"]] = [0, 0]  // a list of keys: the multi-write of both
// d[["1", "b"]] = 0     // Error: invalid_unpack_type — the value is unpacked, one per key
// ```
//
// Reading a missing key raises `key_not_found`; presence is tested with `in` (or `contains`), and a key that holds
// `undefined` is present:
//
// ```go
// d := dict({a: 1, u: undefined})
// d["nope"]             // Error: key_not_found
// "nope" in d           // => false
// d.contains("nope")    // => false
// d["u"]                // => undefined — the key is there
// "u" in d              // => true
// ```
//
// The soft read `d[?k]` answers `undefined` for a missing key (and `d[k]` for a present one); it excuses a miss
// only. `d[k] ?= v` writes `v` only when the key is missing or holds `undefined`, and evaluates `v` only then
// ([language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname)):
//
// ```go
// d := dict({a: 1})
// d[?"nope"]            // => undefined
// d[?"a"]               // => 1
// d[?{k: 1}]            // Error: invalid_index_type — a key of the wrong type is no miss
// d["n"] ?= 0           // creates "n"
// d["a"] ?= 0           // "a" is there: untouched
// d                     // => dict({"a": 1, "n": 0})
// ```
//
// ### Reading many keys
//
// `d[k1, k2, …]` answers an **array** of the values, one per key, in key order — each read exactly as `d[k]`
// reads it. An `array` or a `range` among the keys is a list of keys and contributes its elements (`d[ks]`,
// `d["a", ks]`); a list cannot hold a list. A `?` marks a key soft — or every key of a list (`d[?ks]`): a soft miss
// answers `undefined` at its position, a strict one raises `key_not_found`. The array unpacks like any other, which
// is how a script renames what it reads ([language § Key lists](kavun:doc/language#key-lists-xk1-k2)):
//
// ```go
// d := dict({a: 1, b: 2})
// d["b", "a"]           // => [2, 1]
// d["a", ?"zz"]         // => [1, undefined]
// d[["a", "b"]]         // => [1, 2]
// d[?["zz", "b"]]       // => [undefined, 2]
// d["a", "zz"]          // Error: key_not_found
// x, ?y := d["a", ?"zz"]
// y                     // => undefined
// ```
//
// `d[k1, k2, …] = v` writes several keys at once: `v` is unpacked by position (it must have positions — an `array`,
// text, a `range` — exactly one per key), each key written as `d[k] = x` writes it, a missing one created, and every
// key is checked before the first write ([language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v)). A
// keyed value is not copied by name:
//
// ```go
// d := dict({a: 1})
// d["a", "b"] = [5, 6]
// d                     // => dict({"a": 5, "b": 6})
// d[["c"]] = "z"
// d["c"]                // => 'z'
// d["x", {}] = [1, 2]   // Error: invalid_index_type
// d["x", "y"] = dict({x: 1, y: 2})  // Error: invalid_unpack_type
// ```
//
// `d[k] = v` is a statement, not an expression. On a frozen dict it raises `not_assignable`:
//
// ```go
// f := dict({a: 1}).freeze()
// f["b"] = 2            // Error: not_assignable
// ```
//
// Dot access on a dict is **not** element access — that namespace belongs to member functions, and it is refused
// in **both directions**: `d.a` (read) and `d.a = 5` (write) each raise `invalid_selector`
// (`type dict has no property a`). In a chain the refusal hits at the first dot — `d.x.y = 1` raises at `.x`.
// Element access is always `d["a"]` / `d["a"] = 5`; the selector grammar is [`record`](kavun:type/record)'s
// feature.
//
// ## Operators
//
// | operator | meaning | result |
// | --- | --- | --- |
// | `d1 + d2` | merge, last (right) wins on key collision | `dict` |
// | `dict + record`, `record + dict` | merge — either operand being a `dict` makes the result a `dict` | `dict` |
// | `d - x` | **not defined** — whatever `x` is (an `undefined` operand raises with its own guidance); removal is [`remove`](#remove) | raises |
// | `k in d` | key membership: `k` read as `d[k]` reads it (below) | `bool` |
// | `d[k]` | the value at key `k` — text, or a `rune` / `byte` read as its text; a number, a `bool` or any other type raises `invalid_index_type`; a missing key raises `key_not_found`; [`get`](#get) is its member twin | value |
// | `d[?k]` | the soft read: a missing key answers `undefined`. See [language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname) | value |
// | `d[k1, k2, …]`, `d[k,]` | the key list (one key and a comma: a key list of one): an **array** of the values, each read as `d[k]`; an `array` key is a list of keys; `d.get([k1, k2])` is its member twin. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2) | `array` |
// | `d@(k1, k2, …)` | the subset access: a new dict of the keys read (a repeated key held once, a soft miss `?` left out) — the key list of `d[…]`; [`pick`](#pick) is its member twin. See [language § Subset access](kavun:doc/language#subset-access-xk1-k2) | `dict` |
// | `d[k] = v` | sets the key (read as `d[k]` reads it): a missing key is created, a present one overwritten; a frozen dict raises `not_assignable` | — |
// | `d[k1, k2, …] = v` | the multi-write: `v` must have positions, one per key, written in key order, all or nothing. See [language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v) | — |
// | `==` / `!=` | deep structural equality, each value by `==` (`dict({a: 1}) == dict({a: "1"})` is `false`); crosses `dict`/`record` freely; a function value is a slot — it matches any function, uncompared, and nothing else | `bool` |
// | `< > <= >=` | **not defined** — a map has no total order | raises |
//
// ```go
// dict({a: 1, b: 2}) + dict({b: 9, c: 3})   // => dict({"a": 1, "b": 9, "c": 3})
// dict({a: 1}) + {b: 2}                     // => dict({"a": 1, "b": 2})
// {a: 1} + dict({b: 2})                     // => dict({"a": 1, "b": 2})
//
//
// dict({a: 1, b: 2}) - "a"                  // Error: invalid_binary_operator: dict - string — hint: - is not defined on a collection: use remove
// dict({a: 1, b: 2}).remove("a")            // => dict({"b": 2}) — the receiver is untouched
// ```
//
// `in` asks key membership and reads its operand as `d[k]` reads a key — text, a rune, a byte — and raises on
// everything else, never answering a silent `false` for an operand it cannot read:
//
// ```go
//
//	"a" in dict({a: 1})               // => true
//	"z" in dict({a: 1})               // => false
//	'a' in dict({a: 1})               // => true — a rune widens to its text
//	1 in dict([["1", 5]])             // Error: invalid_argument_type — a number is no key: string(1) in d
//
//	dict({a: 1}) in dict({a: 1, b: 2})     // Error: not_implemented — the submap reading is reserved
//	(func() { return 1 }) in dict({a: 1})  // Error: invalid_value — an operator operand is always a value;
//	                                       // hint: to test the elements, use contains_if(f) or any(f)
//	undefined in dict({a: 1})              // Error: invalid_argument_type — not convertible to a key
//
// ```
//
// Equality is deep — element values compare by their own equality, key order never matters, and `dict` and
// `record` compare across each other:
//
// ```go
// dict({a: [1, 2]}) == dict({a: [1, 2]})   // => true
// dict({a: [1, 2]}) == dict({a: [1, 3]})   // => false
// dict({a: 1}) == {a: 1}                   // => true — dict/record cross freely
// ```
//
// ## Iteration
//
// A map's element is its key, so the single-variable form yields **keys**; the two-variable form yields
// `(key, value)`; values alone are spelled with the blank:
//
// ```go
// d := dict({b: 2, a: 1})
// for k in d {}             // k: "a", "b" — the keys
// for k, v in d {}          // ("a", 1), ("b", 2)
// for _, v in d {}          // 1, 2 — the values spelling
// ```
//
// **Key order is lexical, everywhere.** Iteration, every member that visits keys (`for_each`, `reduce`, `index_if`,
// `map`, `keep`, `count`, `any`, `all`, …), `keys()`/`values()`, the `array()` entries, and rendering and
// encoding all walk the same single order, so a map-driven program answers the same thing on every run — a
// display, a `json.encode` payload and a binary blob included. Keys are strings and sort as strings do
// (byte-wise: `"10"` before `"2"`, uppercase before lowercase).
//
// ```go
// d := dict({zebra: 1, apple: 2, mango: 3})
// d.keys()                       // => ["apple", "mango", "zebra"]
// for k in d {}                 // "apple", "mango", "zebra" — the same order
// array(d)                       // => [["apple", 2], ["mango", 3], ["zebra", 1]]
// ```
//
// Order is a *contract*, not an insertion memory: a dict has no insertion order to preserve, and re-inserting a
// key does not move it. It is also not a sortable sequence.
//
// ## Callbacks
//
// A member that takes a function — the test forms of the search members (`keep_if`, `any`, …), `map`, `for_each`,
// `reduce` — calls it in the **fewest form it accepts**, read from the callable's arity and whether it is variadic,
// never from what kind of callable it is:
//
// - a per-element callback gets the key when it accepts one argument, else `(key, value)`; anything else raises;
// - a `reduce` callback gets `(acc, key)` when it accepts two arguments, else `(acc, key, value)`; anything else
// raises.
//
// So `func(x, ...rest)` and `func(...args)` get the key, and a builtin or a bound member is a callback like any other
// (`min` and `"abc".contains` accept one argument). A lambda is the one way to call a callable in another form — choose
// the form, reorder, fix or drop arguments:
//
// ```go
// d := dict({a: 1, b: 2})
// d.keep_if(func(k, v) { return v > 1 })                // => dict({"b": 2}) — accepts two, not one
// d.count_if(func(k, ...rest) { return k == "a" })      // => 1 — accepts one: the key
// d.keep_if(["b", "c"].contains)                        // => dict({"b": 2})
// d.reduce(0, func(acc, k, v) { return acc + v })       // => 3
// ```
//
// A callback must not change the receiver of the member calling it — no element written, added, removed or
// reordered, by any path. One that does breaks the contract: the answer is unspecified, and after an `_in_place`
// twin so is the receiver's state; nothing checks it. Side effects anywhere else are the callback's own business
// ([P-31](kavun:doc/design_principles#p-31-a-callback-leaves-its-members-receiver-alone)). An `_in_place` twin
// checks its call before its first write, so a refused call changes nothing; a raise from inside the pass (a
// callback, key or comparator that raises, elements that cannot be compared) leaves the receiver in an unspecified
// state ([P-15](kavun:doc/design_principles#p-15-non-mutating-by-default-_in_place-mutates-the-body)).
//
// ## Destructuring
//
// A dict destructures by name: each target reads the key named like it, as `d["name"]` does, so a missing key
// raises; `?name` binds `undefined` instead, and `...name` binds a new dict without the named keys (see
// [language.md § Destructuring assignment](kavun:doc/language#destructuring-assignment)):
//
// ```go
// d := dict({host: "h", port: 80, tls: true})
// host, ?user, ...others := d
// user                            // => undefined
// others                          // => dict({"port": 80, "tls": true})
// host, user := d                 // Error: key_not_found
// ```
//
//kavun:type dict

var TypeDict = ValueTypeDescr{
	Name:                MutabilityNameHook(dictTypeName, immutableDictTypeName), // PURE by contract
	String:              dictTypeString,                                          // PURE by contract
	Format:              dictTypeFormat,                                          // PURE by contract
	Interface:           dictTypeInterface,                                       // PURE by contract
	EncodeJSON:          dictTypeEncodeJSON,                                      // PURE by contract
	EncodeBinary:        dictTypeEncodeBinary,                                    // PURE by contract
	DecodeBinary:        dictTypeDecodeBinary,                                    // IMPURE by contract (mutates target)
	IsTrue:              dictTypeIsTrue,                                          // PURE by contract
	IsIterable:          ConstHook(true),                                         // PURE by contract
	Iterator:            dictTypeIterator,                                        // PURE by contract (constructs fresh iterator)
	Equal:               dictTypeEqual,                                           // PURE by contract
	BinaryOp:            dictTypeBinaryOp,                                        // PURE by contract
	Copy:                dictTypeCopy,                                            // PURE by contract
	Len:                 dictTypeLen,                                             // PURE by contract
	AccessIndex:         dictTypeAccessIndex,                                     // PURE by contract
	AccessIndexMany:     dictTypeAccessIndexMany,                                 // PURE by contract
	Gather:              dictTypeGather,                                          // PURE by contract
	AccessNamedProperty: PropertyByLookup,                                        // PURE by contract — a dict's keys are data, reached by d[k] only; d.name reads members
	AssignIndex:         dictTypeAssignIndex,                                     // IMPURE by contract
	AssignIndexMany:     dictTypeAssignIndexMany,                                 // IMPURE by contract
	AssignNamedProperty: dictTypeAssignNamedProperty,                             // IMPURE by contract
	Contains:            dictTypeContains,                                        // PURE by contract
	Delete:              dictTypeDelete,                                          // MUTATE-DEPENDENT by contract
	AsBool:              dictTypeAsBool,                                          // PURE by contract
	AsDict:              dictTypeAsDict,                                          // PURE by contract

	// _in_place are the mutating methods; every other method, including concat/splice, is pure. Higher-order
	// methods (keep/count/all/any/for_each/find/map/reduce) are gated the same way as string's.

	Methods: dictMethods,
}

func dictTypeString(v Value) string {
	return renderText(v)
}

// dictRender appends the dict's render at nesting level depth (renderer.render): its values one level deeper, keys
// in order.
func dictRender(r *renderer, v Value, depth int) error {
	o := (*Dict)(v.Ptr)
	if err := r.walk.visit(len(o.Elements)); err != nil {
		return err
	}
	if err := r.write("dict({"); err != nil {
		return err
	}
	for i, k := range o.sortedKeys() {
		if i > 0 {
			if err := r.write(", "); err != nil {
				return err
			}
		}
		if err := r.write(strconv.Quote(k) + ": "); err != nil {
			return err
		}
		if err := r.render(o.Elements[k], depth+1); err != nil {
			return err
		}
	}
	return r.write("})")
}

func dictTypeInterface(v Value) any {
	return interfaceAt(v, 0)
}

func dictTypeEncodeJSON(v Value) ([]byte, error) {
	return dictEncodeJSON(jsonWalk(), v, 0)
}

// dictEncodeJSON is the dict's JSON at nesting level depth (encodeJSONAt): its values one level deeper.
func dictEncodeJSON(w *valueWalk, v Value, depth int) ([]byte, error) {
	o := (*Dict)(v.Ptr)
	if err := w.visit(len(o.Elements)); err != nil {
		return nil, err
	}
	var b []byte
	b = append(b, '{')
	keys := o.sortedKeys()
	len1 := len(keys) - 1
	for idx, key := range keys {
		b = text.AppendJSONString(b, key)
		b = append(b, ':')
		eb, err := encodeJSONAt(w, o.Elements[key], depth+1)
		if err != nil {
			return nil, jsonPathPrefix("."+key, err)
		}
		b = append(b, eb...)
		if idx < len1 {
			b = append(b, ',')
		}
	}
	b = append(b, '}')
	return b, nil
}

func dictTypeEncodeBinary(v Value) ([]byte, error) {
	return dictEncodeBinary(v, 0)
}

// dictEncodeBinary is the dict's binary body at nesting level depth (encodeBinaryAt): its values one level deeper.
func dictEncodeBinary(v Value, depth int) ([]byte, error) {
	o := (*Dict)(v.Ptr)

	b := binary.AppendUint64(nil, uint64(len(o.Elements)))
	for _, key := range o.sortedKeys() {
		b = binary.AppendBytes(b, []byte(key))
		eb, err := encodeBinaryAt(o.Elements[key], depth+1)
		if err != nil {
			if isFatalError(err) {
				return nil, err
			}
			return nil, fmt.Errorf("dict value at key %q: %w", key, err)
		}
		b = binary.AppendBytes(b, eb)
	}
	return b, nil
}

func dictTypeDecodeBinary(v *Value, data []byte) error {
	offset := 0
	count, err := binary.ReadUint64(data, &offset, "dict (elements count)")
	if err != nil {
		return err
	}

	value := make(map[string]Value, int(count))
	for i := 0; i < int(count); i++ {
		kb, err := binary.ReadBytes(data, &offset, fmt.Sprintf("dict key at index %d", i))
		if err != nil {
			return err
		}
		key := string(kb)
		eb, err := binary.ReadBytes(data, &offset, fmt.Sprintf("dict value at key %q", key))
		if err != nil {
			return err
		}
		var element Value
		if err := element.DecodeBinary(eb); err != nil {
			return fmt.Errorf("dict value at key %q: %w", key, err)
		}
		value[key] = element
	}
	if offset != len(data) {
		return fmt.Errorf("dict: trailing %d bytes", len(data)-offset)
	}

	*v = NewDictValue(value, v.Immutable)

	return nil
}

func dictTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(v.TypeName(), sp, fspec.AlignLeft), nil
	}
	if sp.Verb != 'v' {
		if err := format.ValidateContainerSpec(dictTypeName, sp); err != nil {
			return "", err
		}
	}
	s, err := Render(nil, v, "format")
	if err != nil || sp.Verb == 'v' {
		return s, err
	}
	return fspec.ApplyGenerics(s, sp, fspec.AlignLeft), nil
}

// deep=true recursively copies every value (today's copy() semantics); deep=false only clones the top-level
// map header, leaving nested containers sharing the source (copy_shallow()).
func dictTypeCopy(vm VM, v Value, deep bool) (Value, error) {
	if deep {
		return copyDeep(vm, v)
	}
	o := (*Dict)(v.Ptr)
	if err := Charge(vm, "copy", MapFootprint(len(o.Elements), 0)); err != nil {
		return Undefined, err
	}
	c := make(map[string]Value, len(o.Elements))
	for k, e := range o.Elements {
		c[k] = e
	}
	return NewDictValue(c, false), nil
}

// dictCopyDeep is the dict's deep copy at nesting level depth (copier.copy): the top level charged to the copy's
// cumulative size, its values copied one level deeper.
func dictCopyDeep(cp *copier, v Value, depth int) (Value, error) {
	o := (*Dict)(v.Ptr)
	if err := cp.walk.visit(len(o.Elements)); err != nil {
		return Undefined, err
	}
	if err := cp.grow(MapFootprint(len(o.Elements), 0)); err != nil {
		return Undefined, err
	}
	c := make(map[string]Value, len(o.Elements))
	for k, e := range o.Elements {
		t, err := cp.copy(e, depth+1)
		if err != nil {
			return Undefined, err
		}
		c[k] = t
	}
	return NewDictValue(c, false), nil
}

// DictToRecord converts a dict to a record. share=true reuses the dict's own map directly (record_view() /
// record_view(dict_val) — the explicit performance opt-in, today's original dict.record() behavior preserved
// under the new name); share=false (record() / dict_val.record()) builds an independent shallow copy — a new
// top-level map, elements copied by reference (not recursively cloned), matching every other type's own
// `.record()` conversion (array/bytes/runes/string/range all shallow-copy the same way). Used by both the
// dict.record()/dict.record_view() member cases and the free record()/record_view() constructors. The copy is
// charged to vm before it is made (the conversion record).
func DictToRecord(vm VM, v Value, share bool) (Value, error) {
	o := (*Dict)(v.Ptr)
	if share {
		r := NewRecordValue(o.Elements, v.Immutable)
		(*Record)(r.Ptr).IsView = true
		return r, nil
	}
	if err := Charge(vm, "record", MapFootprint(len(o.Elements), 0)); err != nil {
		return Undefined, err
	}
	c := make(map[string]Value, len(o.Elements))
	for k, e := range o.Elements {
		c[k] = e
	}
	return NewRecordValue(c, false), nil
}

// PURE: constructs a fresh iterator. Iterator advancement is a separate hook. See docs/purity.md.
func dictTypeIterator(vm VM, v Value) (Value, error) {
	m := (*Dict)(v.Ptr).Elements
	if err := Charge(vm, "for-in", int64(len(m))*StringHeaderSize); err != nil { // the iterator's sorted keys
		return Undefined, err
	}
	return newDictIteratorOf(v, m), nil
}

func dictTypeEqual(v Value, other Value, final bool) bool {
	switch other.Type {
	case value.Dict, value.Record:
		return equalHook(v, other)
	}

	// default to false if final
	if final {
		return false
	}

	// delegate
	return ValueTypes[other.Type].Equal(other, v, true)

}

// PURE by contract.
func dictTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		switch other.Type {
		case value.Record:
			r := (*Dict)(v.Ptr).Elements
			switch op {
			case tokens.Add:
				l := (*Record)(other.Ptr).Elements
				return dictMerged(vm, op, l, r)
			}
		}
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}

	l := (*Dict)(v.Ptr).Elements
	switch other.Type {
	case value.Dict:
		r := (*Dict)(other.Ptr).Elements
		switch op {
		case tokens.Add:
			return dictMerged(vm, op, l, r)
		}

	case value.Record:
		r := (*Record)(other.Ptr).Elements
		switch op {
		case tokens.Add:
			return dictMerged(vm, op, l, r)
		}

	}

	// `-` is not defined on a collection: removal is the member remove. The universal operator rules come first
	// (an undefined or an error operand raises through its own hook)
	if op == tokens.Sub && other.Type != value.Undefined && other.Type != value.Error {
		return Undefined, collectionSubRefusal(v, other)
	}

	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}

// dictMerged is the dict + operator op: a new dict of l's entries, then r's (mergeMaps, charged to vm).
func dictMerged(vm VM, op token.Token, l, r map[string]Value) (Value, error) {
	m, err := mergeMaps(vm, op.String(), l, r)
	if err != nil {
		return Undefined, err
	}
	return NewDictValue(m, false), nil
}

// PURE by contract
func dictTypeAccessIndex(v Value, index Value) (Value, bool, error) {
	k, ok := keyText(index)
	if !ok {
		return Undefined, false, keyTypeError("key access", v, index)
	}
	r, ok := (*Dict)(v.Ptr).Elements[k]
	return r, ok, nil
}

// PURE by contract — x@(k1, …, kn): a new dict of the kept keys (a repeated key is held once)
func dictTypeGather(vm VM, _ Value, keys []Value, vals []Value, kept []bool) (Value, error) {
	if err := Charge(vm, "subset", MapFootprint(keptCount(kept), 0)); err != nil {
		return Undefined, err
	}
	return NewDictValue(keptMap(keys, vals, kept), false), nil
}

// PURE by contract — x[k1, …, kn]: the values at the keys, read as dictTypeAccessIndex reads one
func dictTypeAccessIndexMany(v Value, keys []Value, vals []Value, found []bool) (int, error) {
	elems := (*Dict)(v.Ptr).Elements
	missed := 0
	for i, index := range keys {
		k, ok := keyText(index)
		if !ok {
			return missed, keyTypeError("key access", v, index)
		}
		r, ok := elems[k]
		if !ok {
			r = Undefined
			missed++
		}
		vals[i], found[i] = r, ok
	}
	return missed, nil
}

func dictFnKeys(vm VM, v Value) (Value, error) {
	o := (*Dict)(v.Ptr)
	if err := Charge(vm, "keys", KeysFootprint(len(o.Elements))); err != nil {
		return Undefined, err
	}
	sorted := o.sortedKeys()
	keys := make([]Value, 0, len(sorted))
	for _, k := range sorted {
		keys = append(keys, NewStringValue(k))
	}
	return NewArrayValue(keys, false), nil
}

func dictFnValues(vm VM, v Value) (Value, error) {
	o := (*Dict)(v.Ptr)
	if err := Charge(vm, "values", ArrayFootprint(len(o.Elements))); err != nil {
		return Undefined, err
	}
	sorted := o.sortedKeys()
	values := make([]Value, 0, len(sorted))
	for _, k := range sorted {
		values = append(values, o.Elements[k])
	}
	return NewArrayValue(values, false), nil
}

// KeysOf answers the keys of a keyed value as a new array — a dict's or a record's, sorted (the order every map
// member and for-in walks) — and false for any other value: the builtin keys(x). The array is charged to vm before
// it is made; a non-nil error is the fatal memory_limit.
//
// PURE by contract.
func KeysOf(vm VM, v Value) (Value, bool, error) {
	switch {
	case v.Type == value.Dict || v.Type == value.Record:
		m, _ := v.AsDict()
		if err := Charge(vm, "keys", KeysFootprint(len(m))); err != nil {
			return Undefined, true, err
		}
		keys := slices.Sorted(maps.Keys(m))
		out := make([]Value, len(keys))
		for i, k := range keys {
			out[i] = NewStringValue(k)
		}
		return NewArrayValue(out, false), true, nil
	}
	return Undefined, false, nil
}

// ValuesOf answers the values of a keyed value as a new array, in KeysOf's order, and false for any other value: the
// builtin values(x). The array is charged to vm before it is made (the sorted keys are a transient buffer bounded
// by the map); a non-nil error is the fatal memory_limit.
//
// PURE by contract.
func ValuesOf(vm VM, v Value) (Value, bool, error) {
	switch {
	case v.Type == value.Dict || v.Type == value.Record:
		m, _ := v.AsDict()
		if err := Charge(vm, "values", ArrayFootprint(len(m))); err != nil {
			return Undefined, true, err
		}
		keys := slices.Sorted(maps.Keys(m))
		out := make([]Value, len(keys))
		for i, k := range keys {
			out[i] = m[k]
		}
		return NewArrayValue(out, false), true, nil
	}
	return Undefined, false, nil
}

// ---------------------------------------------------------------------------
// The match members, value form: contains / contains_only / count / keep / remove (+ _in_place), all reading the
// KEY axis (a dict is a set of keys, each with an attached value):
//   - a string         one key; several form a set
//   - a dict/record    the submap reading: deferred, raises saying so
//
// At least one argument (the dispatcher refuses none); reach the value axis with a test form or via values(). A
// function is never a value to match: it raises at the argument, naming the test form.
// ---------------------------------------------------------------------------

// dictReadMatchArgs reads a value form's arguments as a set of keys; test names its test form, for the refusal of
// a function.
func dictReadMatchArgs(name, test string, args []Value) (map[string]struct{}, error) {
	if err := dictCheckMatchArgs(name, test, args); err != nil {
		return nil, err
	}
	keys := make(map[string]struct{}, len(args))
	for _, a := range args {
		k, _ := keyText(a)
		keys[k] = struct{}{}
	}
	return keys, nil
}

// dictCheckMatchArgs refuses a value form's arguments that are no keys, in dictReadMatchArgs's order and words;
// after it, keyText answers every argument.
func dictCheckMatchArgs(name, test string, args []Value) error {
	for i, a := range args {
		if IsFunctionValue(a) {
			return functionAsValueError(name, seq.ArgName(i, "x", "more"), keyParamType, test, a)
		}
	}
	if err := refuseArrayArgs(name, keyParamType, "d", args, "x", "more"); err != nil {
		return err
	}
	for i, a := range args {
		if a.Type == value.Dict || a.Type == value.Record {
			return submapDeferred(name)
		}
		if _, ok := keyText(a); !ok { // a key parameter converts per type only, as d[k] does
			return keyArgError(name, seq.ArgName(i, "x", "more"), a)
		}
	}
	return nil
}

// dictFiltered answers the entries whose key is in the set (want true: keep's) or not (want false: remove's).
// Shared by keep and remove (their _in_place twins: dictFilterInPlace); name is the member called and test its
// test form, for the errors. The result, sized for the receiver, is charged to vm before it is made.
func dictFiltered(vm VM, name, test string, v Value, args []Value, want bool) (map[string]Value, error) {
	keys, err := dictReadMatchArgs(name, test, args)
	if err != nil {
		return nil, err
	}
	o := (*Dict)(v.Ptr)
	if err := Charge(vm, name, MapFootprint(len(o.Elements), 0)); err != nil {
		return nil, err
	}
	out := make(map[string]Value, len(o.Elements))
	for k, val := range o.Elements {
		if _, hit := keys[k]; hit == want {
			out[k] = val
		}
	}
	return out, nil
}

// dictFilterInPlace deletes from the receiver's own map the entries whose key is not in the set (keep true:
// keep_in_place's) or is (keep false: remove_in_place's); name is the member called and test its test form, for
// the errors. Every argument is read before the first delete, so a refusal changes nothing; the map itself stays,
// so a record_view sharing it sees the change.
func dictFilterInPlace(name, test string, v Value, args []Value, keep bool) error {
	o := (*Dict)(v.Ptr)
	if !keep { // no key set: every argument checked, then deleted straight
		if err := dictCheckMatchArgs(name, test, args); err != nil {
			return err
		}
		for _, a := range args {
			k, _ := keyText(a)
			delete(o.Elements, k)
		}
		return nil
	}
	keys, err := dictReadMatchArgs(name, test, args)
	if err != nil {
		return err
	}
	for k := range o.Elements {
		if _, hit := keys[k]; !hit {
			delete(o.Elements, k)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// The match members, test form: keep_if / remove_if (+ _in_place) / count_if / contains_if / contains_only_if /
// index_if, and the quantifiers any / all / none. The one argument is a test, f/1(key) or f/2(key, value)
// (readEntryCallback); anything else raises as map's argument does. Keys are visited in sorted order, so a test's
// side effects and short-circuiting are deterministic.
// ---------------------------------------------------------------------------

// dictFilteredIf answers the entries whose test result is want: keep_if's (want true) and remove_if's (want
// false) (their _in_place twins: dictFilterIfInPlace); name is the member called, for the errors. The result,
// sized for the receiver, is charged to vm before it is made.
func dictFilteredIf(vm VM, name string, v Value, args []Value, want bool) (map[string]Value, error) {
	cb, err := readEntryCallback(vm, name, "pred", args)
	if err != nil {
		return nil, err
	}
	o := (*Dict)(v.Ptr)
	if err := Charge(vm, name, MapFootprint(len(o.Elements), 0)); err != nil {
		return nil, err
	}
	out := make(map[string]Value, len(o.Elements))
	for _, k := range o.sortedKeys() {
		e, ok := o.Elements[k]
		if !ok { // deleted by an earlier test (P-31): no longer an entry
			continue
		}
		hit, err := cb.TestEntry(NewStringValue(k), e)
		if err != nil {
			return nil, err
		}
		if hit == want {
			out[k] = e
		}
	}
	return out, nil
}

// dictFilterIfInPlace deletes from the receiver's own map the entries whose test result is not keep:
// keep_if_in_place's (keep true) and remove_if_in_place's (keep false); name is the member called, for the errors.
// The test runs over
// every key in sorted order first and the deletes follow, so a raising test changes nothing; the map itself
// stays, so a record_view sharing it sees the change.
func dictFilterIfInPlace(vm VM, name string, v Value, args []Value, keep bool) error {
	cb, err := readEntryCallback(vm, name, "pred", args)
	if err != nil {
		return err
	}
	o := (*Dict)(v.Ptr)
	keys := o.sortedKeys()
	dropped := keys[:0] // the keys to delete, written over the ones already tested
	for _, k := range keys {
		e, ok := o.Elements[k]
		if !ok { // deleted by an earlier test (P-31): nothing to keep or delete
			continue
		}
		hit, err := cb.TestEntry(NewStringValue(k), e)
		if err != nil {
			return err
		}
		if hit != keep {
			dropped = append(dropped, k)
		}
	}
	for _, k := range dropped {
		delete(o.Elements, k)
	}
	return nil
}

// dictFirstIf answers the first key, in sorted order, whose entry passes the test (found false when none does):
// the body of any, contains_if, index_if and (negated) none.
func dictFirstIf(vm VM, name string, v Value, args []Value) (string, bool, error) {
	cb, err := readEntryCallback(vm, name, "pred", args)
	if err != nil {
		return "", false, err
	}
	o := (*Dict)(v.Ptr)
	for _, k := range o.sortedKeys() {
		e, ok := o.Elements[k]
		if !ok { // deleted by an earlier test (P-31)
			continue
		}
		hit, err := cb.TestEntry(NewStringValue(k), e)
		if err != nil || hit {
			return k, hit, err
		}
	}
	return "", false, nil
}

// dictEveryIf reports whether every entry passes the test (true on an empty dict): the body of all and
// contains_only_if.
func dictEveryIf(vm VM, name string, v Value, args []Value) (bool, error) {
	cb, err := readEntryCallback(vm, name, "pred", args)
	if err != nil {
		return false, err
	}
	o := (*Dict)(v.Ptr)
	for _, k := range o.sortedKeys() {
		e, ok := o.Elements[k]
		if !ok { // deleted by an earlier test (P-31)
			continue
		}
		hit, err := cb.TestEntry(NewStringValue(k), e)
		if err != nil || !hit {
			return false, err
		}
	}
	return true, nil
}

func dictTypeIsTrue(v Value) (bool, error) {
	return len((*Dict)(v.Ptr).Elements) > 0, nil
}

func dictTypeLen(v Value) int64 {
	o := (*Dict)(v.Ptr)
	return int64(len(o.Elements))
}

// IMPURE: writes into the receiver. Not folded by the optimizer. See docs/purity.md.
// Selector access is the record's feature: a dict refuses the dot in BOTH directions — d.a = 5 raises exactly
// like d.a, and d[k] is the dict's data spelling.
func dictTypeAssignIndex(v Value, index Value, r Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}

	k, ok := keyText(index)
	if !ok {
		return keyTypeError("key assign", v, index)
	}

	(*Dict)(v.Ptr).Elements[k] = r

	return nil
}

// IMPURE by contract — x[k1, …, kn] = v: every key read before the first write, so a failing multi-write leaves the
// dict as it was; a missing key is created, a repeated one written in order.
func dictTypeAssignIndexMany(v Value, keys []Value, vals []Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	names, err := multiWriteNames(v, keys)
	if err != nil {
		return err
	}
	elems := (*Dict)(v.Ptr).Elements
	for i, k := range names {
		elems[k] = vals[i]
	}
	return nil
}

// IMPURE by contract — d.name = r is refused, as d.name is
func dictTypeAssignNamedProperty(vm VM, v Value, name string, r Value) error {
	if ok, err := AssignPropertyByLookup(vm, v, name, r); ok {
		return err
	}
	return errs.NewInvalidSelectorError(v.TypeName(), name)
}

// dictTypeContains is the `in` operator on the KEY axis (a map's element is its key); a submap
// operand raises as deferred, a function raises — an operator operand is always a value; an array raises with
// contains' hint to spread it.
func dictTypeContains(_ VM, v Value, e Value) (bool, error) {
	if e.Type == value.Array {
		return false, seq.ErrArrayArgument("in", keyArgKind, "d.contains")
	}
	return mapContainsKey(v.Type, (*Dict)(v.Ptr).Elements, e, true)
}

// mutate=true: IMPURE, removes an entry from the receiver in place (delete_in_place()). Not folded by the
// optimizer. mutate=false: PURE, returns an independent dict without the key (delete()), leaving the receiver
// untouched — works regardless of the receiver's mutability, since nothing is mutated. See docs/purity.md.
// dictTypeMerge implements merge/merge_in_place — the map family's whole add side: variadic over maps (dict
// and record, the family's two members), entries applied in ARGUMENT ORDER with last-wins on key collision,
// exactly the + operator's rule. There is deliberately no single-entry add member: the single-entry spellings
// are d[k] = v (mutating, a statement) and d.merge(dict([[k, v]])) (non-mutating). mutate=false returns a
// fresh dict, receiver untouched; mutate=true writes into the receiver's own map, visible to every live alias,
// and returns the receiver. Both accept zero arguments as a legal no-op. The growth is charged to vm before it is
// made: merge's new map entry by entry as it grows (each new key), merge_in_place's new keys counted, then charged,
// before the first write — a refused charge changes nothing.
func dictTypeMerge(vm VM, v Value, args []Value, mutate bool) (Value, error) {
	name := "merge"
	if mutate {
		name = "merge_in_place"
	}
	if mutate && v.Immutable {
		return Undefined, notMutableError(name, v)
	}
	maps := make([]map[string]Value, 0, len(args))
	for i, a := range args {
		m, ok := a.AsDict()
		if !ok {
			return Undefined, paramTypeError(name, seq.ArgName(i, "maps"), "dict | record", a)
		}
		maps = append(maps, m)
	}

	o := (*Dict)(v.Ptr)
	if mutate {
		if err := Charge(vm, name, MapGrowth(len(o.Elements), newKeyCount(o.Elements, maps))); err != nil {
			return Undefined, err
		}
		for _, m := range maps {
			for k, e := range m {
				o.Elements[k] = e
			}
		}
		return v, nil
	}

	var g Growth
	if err := g.Grow(vm, name, MapFootprint(len(o.Elements), 0)); err != nil {
		return Undefined, err
	}
	c := make(map[string]Value, len(o.Elements)+len(args))
	for k, e := range o.Elements {
		c[k] = e
	}
	for _, m := range maps {
		for k, e := range m {
			if _, ok := c[k]; !ok {
				if err := g.Grow(vm, name, MapFootprint(len(c)+1, 0)); err != nil {
					return Undefined, err
				}
			}
			c[k] = e
		}
	}
	return NewDictValue(c, false), nil
}

// newKeyCount answers how many distinct keys of ms the map m does not hold yet: the entries a merge into m adds.
// Read only; a key repeated across ms counts once.
func newKeyCount(m map[string]Value, ms []map[string]Value) int {
	if len(ms) == 1 { // the common case: no set of keys already counted
		n := 0
		for k := range ms[0] {
			if _, ok := m[k]; !ok {
				n++
			}
		}
		return n
	}
	seen := map[string]struct{}{}
	for _, x := range ms {
		for k := range x {
			if _, ok := m[k]; !ok {
				seen[k] = struct{}{}
			}
		}
	}
	return len(seen)
}

func dictTypeDelete(vm VM, v Value, key Value, mutate bool) (Value, error) {
	s, ok := keyText(key) // a key converts per type only, as d[k] does
	if !ok {
		e := errs.NewInvalidIndexTypeError("delete key", "string", key.TypeName())
		e.Hint = keyParamHint(key)
		return Undefined, e
	}

	if mutate {
		if v.Immutable {
			return Undefined, notMutableError("remove_in_place", v)
		}
		delete((*Dict)(v.Ptr).Elements, s)
		return v, nil
	}

	o := (*Dict)(v.Ptr)
	if err := Charge(vm, "remove", MapFootprint(len(o.Elements), 0)); err != nil {
		return Undefined, err
	}
	c := make(map[string]Value, len(o.Elements))
	for k, e := range o.Elements {
		if k != s {
			c[k] = e
		}
	}
	return NewDictValue(c, false), nil
}

func dictTypeAsBool(v Value) (bool, bool) {
	return len((*Dict)(v.Ptr).Elements) > 0, true
}

func dictTypeAsDict(v Value) (map[string]Value, bool) {
	return (*Dict)(v.Ptr).Elements, true
}
