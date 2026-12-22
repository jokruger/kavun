package core

import (
	"fmt"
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
	"github.com/jokruger/kavun/internal/text"
)

const (
	recordTypeName          = value.RecordName
	immutableRecordTypeName = "immutable-record"
)

type Record struct {
	Elements map[string]Value
	mark     heldMark // the memory walk's visit mark (core/held.go)
	// IsView reports whether Elements is shared with another value (a dict it
	// was viewed from); set only by the explicit _view constructors
	IsView bool
}

func (o *Record) Set(elements map[string]Value) {
	o.Elements = elements
}

// sortedKeys returns the record's keys in lexical order — the same contract as dict (see Dict.sortedKeys).
// Iteration, rendering and encoding are all ordered, so a display, a JSON payload, a binary blob and a
// `for k in r` pass are all reproducible run to run.
func (o *Record) sortedKeys() []string {
	keys := make([]string, 0, len(o.Elements))
	for k := range o.Elements {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func NewRecordValue(m map[string]Value, immutable bool) Value {
	if m == nil {
		// a nil map reads fine but PANICS the host on assignment — every record must be writable
		m = make(map[string]Value)
	}
	o := &Record{Elements: m}
	return Value{Type: value.Record, Immutable: immutable, Ptr: unsafe.Pointer(o)}
}

// The field-access shape.
//
// ## Overview
//
// A record is the same string-keyed map as a [`dict`](kavun:type/dict), carried in the **field-access shape**: `{a: 1}`
// is a record literal and `r.a` reads a field. That grammar is the whole design — on a record, `r.anything` is
// field access, so **member functions can never exist on it**: `r.len` would be the field `"len"`, not an
// operation. A record therefore has **no member surface at all**, and every operation that must reach one has a
// free-builtin spelling instead (`len(r)`, `copy(r)`, `remove(r, k)`, …) — which is exactly why those free
// builtins exist for every type.
//
// Records are reference-typed: `b = a` shares the map, `copy()` makes an independent one — see [container
// semantics](kavun:doc/container_semantics). Use a record where the data is object-shaped and read by name; use a
// `dict` where you need the map operations (`merge`, `keep`, `keys`, …) — the two convert into each other with one
// call, and compare equal across the boundary.
//
// ## Literals and construction
//
// ```go
// r := {name: "Alice", age: 30}     // record literal
// q := {"x y": 1}                  // string key form for keys that aren't identifiers
// n := {a: {b: 1}}                 // nests freely; n.a.b is 1
// e := record()                    // the empty record: {}
// ```
//
// `record([[k, v], ...])` constructs from a list of entries — each element exactly a 2-element `[key, value]`
// array, anything else raises (`conversion`); a key is text, or a `rune` or a `byte` as its one-symbol text (a
// number, a `bool` or any other key raises `conversion`), last one wins:
//
// ```go
// record([["a", 1], ["b", 2]])     // => {"a": 1, "b": 2}
// record(["bad"])                  // Error: conversion — an entry is exactly [key, value]
// record([[1, "x"]])               // Error: conversion — a number is no key
// ```
//
// `record(r)` on a record is **not** a pass-through: a constructor constructs, so it answers a new,
// independent, mutable record — a shallow copy (`record(freeze(r))` is writable again; the field *values* keep
// their own state). A record literal is likewise built at run time, which is why it is mutable while a text
// literal is a shared constant — see [Constant literals and constructed
// literals](kavun:doc/language#constant-literals-and-constructed-literals).
//
// ```go
// r := {a: 1}
// c := record(r)                   // a new record
// c.a = 9                          // r.a is still 1
// ```
//
// `record(m)` / `record_view(m)` convert from a dict — see [Conversions](#conversions-to-and-from-dict).
//
// ## Field access
//
// `r.k` and `r["k"]` are the same access. Reading a missing field raises `key_not_found`; where a missing field is
// an acceptable answer, the soft read `r.?k` / `r[?"k"]` answers `undefined`, and `r.k ?= v` adds the field only
// when it is missing or holds `undefined` ([language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname)).
// Assignment adds or overwrites a field; on a frozen record it raises `not_assignable`:
//
// ```go
// r := {a: 1}
// r.a               // => 1
// r["a"]            // => 1
// r.missing         // Error: key_not_found
// r["missing"]      // Error: key_not_found
// r[1]              // Error: invalid_index_type — a number is no field name
// "missing" in r    // => false
// r.?missing        // => undefined — the soft read answers a miss with undefined
// r[?"missing"]     // => undefined
//
// r.c = 3           // adds a field: {"a": 1, "c": 3}
// r["d"] = 4        // same operation, index spelling
// r.e ?= 5          // adds e: it was missing
// r.a ?= 9          // a is there: untouched
// r                 // => {"a": 1, "c": 3, "d": 4, "e": 5}
//
// f := freeze({a: 1})
// f.a = 2           // Error: not_assignable
// ```
//
// Several fields read at once answer an **array** of their values, in the order asked: the key list
// `r["a", "b"]` (an `array` or a `range` among the keys is a list of keys) and the name form `r.(a, b)`, the
// selector read pointwise. `?` marks one field soft — or every key of a list. The array unpacks, which renames what
// was read ([language § Key lists](kavun:doc/language#key-lists-xk1-k2)):
//
// ```go
// p := {x: 1, y: 2}
// p["y", "x"]       // => [2, 1]
// p.(x, ?z)         // => [1, undefined]
// p[["x", "y"]]     // => [1, 2]
// p.(x, z)          // Error: key_not_found
// px, py := p.(x, y)
// py                // => 2
// ```
//
// The same forms write several fields at once — `r.(a, b) = v`, `r["a", "b"] = v`: `v` is unpacked by position
// (exactly one value per name), each field written as `r.a = x` writes it, a missing one created, and nothing is
// written unless every name and value passed ([language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v)):
//
// ```go
// p := {x: 1, y: 2}
// p.(x, z) = [10, 30]
// p                 // => {"x": 10, "y": 2, "z": 30}
// one := [1]
// p.(x, y) = one    // Error: unpack_count
// p.(x, y) = {x: 1, y: 2}  // Error: invalid_unpack_type — a keyed value is not copied by name
// ```
//
// A field holding a function is called through the same access — `r.f()` is "read field `f`, call it", which is
// precisely the grammar member functions would collide with:
//
// ```go
// r := {f: func() { return 7 }}
// r.f()             // => 7
// ```
//
// That holds for every name, the universal ones included: a record has no `is_true` member, so `r.is_true()` calls a
// field named `is_true` — truthiness is the free `is_true(r)`:
//
// ```go
// {is_true: func() { return "field" }}.is_true()   // => "field"
// {a: 1}.is_true()                                // Error: invalid_method: type record has no method is_true
// is_true({a: 1})                                 // => true
// ```
//
// ## The free-builtin surface
//
// Everything a member would do elsewhere is a free builtin here. Free and member forms share one domain — each of
// these also works on every other type that has the corresponding member:
//
// | free builtin | answer |
// | --- | --- |
// | `len(r)` | number of fields |
// | `copy(r)` / `copy_shallow(r)` | independent deep copy / new map sharing the field values |
// | `freeze(r)` / `freeze_shallow(r)` | deep-frozen / map-only-frozen record |
// | `format(r[, spec])` | the render (records have no `.string()` — `string(r)` raises) |
// | `is_true(r)` | truthiness: non-empty |
// | `remove(r, k)` / `remove_in_place(r, k)` | field removal — non-mutating / mutating |
// | `is_view(r)` | whether `r` is borrowing another value's map (a `_view` result) |
// | `array(r)` | the entries, key-sorted: `[[k, v], ...]` |
// | `r is record` / `is_immutable(r)` | the type test / the storage predicate |
//
// ```go
// r := {name: "Alice", age: 30}
// len(r)                       // => 2
// format(r)                    // => "{\"age\": 30, \"name\": \"Alice\"}" — a map renders key-sorted
// is_true(record())            // => false — empty
// is_true(r)                   // => true
//
// remove(r, "age")             // => {"name": "Alice"} — r untouched
// remove_in_place(r, "age")    // mutates r; raises not_mutable on a frozen record
//
// array({b: 2, a: 1})          // => [["a", 1], ["b", 2]] — entries, key-sorted
// ```
//
// Rendering, encoding **and iteration** are all key-sorted, so a display, a `json.encode` payload, a binary blob
// and a `for k in r` pass are the same on every run (see [Iteration](#iteration)).
//
// `copy`/`copy_shallow` and `freeze`/`freeze_shallow` behave exactly as on [`dict`](kavun:type/dict/copy):
// the unsuffixed forms are deep, the `_shallow` twins stop one level down.
//
// ## Operators
//
// | operator | meaning | result |
// | --- | --- | --- |
// | `r1 + r2` | merge, last (right) wins | `record` |
// | `record + dict`, `dict + record` | merge — either operand being a `dict` makes the result a `dict` | `dict` |
// | `k in r` | key membership, same rules as on `dict` | `bool` |
// | `r[k]`, `r.k` | the field named `k` — text, or a `rune` / `byte` read as its text; a number, a `bool` or any other type raises `invalid_index_type`, as on `dict`; a missing field raises `key_not_found` | value |
// | `r[?k]`, `r.?k` | the soft read: a missing field answers `undefined`. See [language § Soft reads](kavun:doc/language#soft-reads-xk-and-xname) | value |
// | `r[k1, k2, …]`, `r[k,]`, `r.(a, b)` | the key list (one key and a comma: a key list of one) and the name form (also for one name): an **array** of the fields, each read as `r[k]`; an `array` key is a list of names. See [language § Key lists](kavun:doc/language#key-lists-xk1-k2) | `array` |
// | `r@(k1, k2, …)` | the subset access: a new record of the fields read (a repeated name held once, a soft miss `?` left out) — the key list of `r[…]`, the fields named by string keys (`r@("a", "b")`). See [language § Subset access](kavun:doc/language#subset-access-xk1-k2) | `record` |
// | `r[k] = v`, `r.k = v` | sets the field: a missing one is created, a present one overwritten; a frozen record raises `not_assignable` | — |
// | `r[k1, k2, …] = v`, `r.(a, b) = v` | the multi-write: `v` must have positions, one per name, written in order, all or nothing. See [language § Multi-write](kavun:doc/language#multi-write-xk1-k2--v) | — |
// | `==` / `!=` | deep structural equality, each field by `==` (`{a: 1} == {a: "1"}` is `false`); crosses `record`/`dict` freely; a function field is a slot — it matches any function, uncompared, and nothing else | `bool` |
// | `r - "key"` | **not defined** — raises; field removal is the free `remove(r, k)` | raises |
// | `< > <= >=` | **not defined** — a map has no total order | raises |
//
// ```go
// {a: 1} + {b: 9, c: 3}        // => {"a": 1, "b": 9, "c": 3}
// {a: 1} + dict({b: 2})        // => dict({"a": 1, "b": 2})
// "a" in {a: 1}                // => true
// {a: [1]} == {a: [1]}         // => true — deep
// dict({a: 1}) == {a: 1}       // => true — dict/record cross freely
// ```
//
// A function has no equality ([function](kavun:type/function)), so two records compare their data — the same
// fields, the same data values, a function wherever the other has one:
//
// ```go
// make_point := func(x) { return {x: x, area: func() { return x * x }} }
// make_point(1) == make_point(1)          // => true — the functions are not compared
// {x: 1, area: len} == {x: 1, area: 3}    // => false
// {x: 1, area: len} == {x: 1}             // => false
// {a: 1, b: 2} - "a"           // Error: invalid_binary_operator — use remove({a: 1, b: 2}, "a")
// ```
//
// ## Iteration
//
// Same as `dict`: the single-variable form yields **keys**, the two-variable form `(key, value)`, and **key
// order is lexical** — a `record` and a `dict` share one iterator, so they agree exactly:
//
// ```go
// for k in {a: 1, b: 2} {}           // "a", "b" — the keys
// for k, v in {a: 1, b: 2} {}        // ("a", 1), ("b", 2)
// for _, v in {a: 1, b: 2} {}        // 1, 2 — the values spelling
// ```
//
// For anything beyond a loop — `keep`, `map`, `merge` with several sources, the key/value arrays — convert to a
// `dict` and use its members.
//
// ## Conversions, to and from dict
//
// Each direction has an independent-copy form and a `_view` form; the view shares the same underlying map — the
// performance opt-in when the copy would be pure overhead:
//
// ```go
// r := {a: 1}
// d := dict(r)         // independent dict — writes to d never reach r
// w := dict_view(r)    // shares r's map:
// w["b"] = 2
// r.b                  // => 2 — the record sees the write
// is_view(w)           // => true
//
// d2 := dict({a: 1})
// r2 := d2.record()        // independent record
// v2 := d2.record_view()   // shares d2's map
// d2["c"] = 9
// v2.c                     // => 9 — live
// ```
//
// The entries boundary works in both directions and round-trips up to ordering: `array(r)` answers the key-sorted
// `[[k, v], ...]` entries, `record([[k, v], ...])` builds from them.
//
// ## Destructuring
//
// A record destructures by name: each target reads the field named like it, so a missing field raises; `?name`
// binds `undefined` instead, and `...name` binds a new record without the named fields (see [language.md § Destructuring assignment](kavun:doc/language#destructuring-assignment)):
//
// ```go
// user := {name: "Ann", age: 30}
// name, ?email, ...others := user
// email                           // => undefined
// others                          // => {"age": 30}
// name, email := user             // Error: key_not_found
// ```
//
//kavun:type record

var TypeRecord = ValueTypeDescr{
	Name:                MutabilityNameHook(recordTypeName, immutableRecordTypeName), // PURE by contract
	String:              recordTypeString,                                            // PURE by contract
	Format:              recordTypeFormat,                                            // PURE by contract
	Interface:           recordTypeInterface,                                         // PURE by contract
	EncodeJSON:          recordTypeEncodeJSON,                                        // PURE by contract
	EncodeBinary:        recordTypeEncodeBinary,                                      // PURE by contract
	DecodeBinary:        recordTypeDecodeBinary,                                      // IMPURE by contract (mutates target)
	IsTrue:              recordTypeIsTrue,                                            // PURE by contract
	IsIterable:          ConstHook(true),                                             // PURE by contract
	Iterator:            recordTypeIterator,                                          // PURE by contract (constructs fresh iterator)
	Copy:                recordTypeCopy,                                              // PURE by contract
	Len:                 recordTypeLen,                                               // PURE by contract
	Equal:               recordTypeEqual,                                             // PURE by contract
	BinaryOp:            recordTypeBinaryOp,                                          // PURE by contract
	CallNamedMethod:     recordTypeCallNamedMethod,                                   // METHOD-DEPENDENT by contract: purity varies per method name, reported by IsNamedMethodPure (see docs/purity.md)
	AccessNamedProperty: recordTypeAccessNamedProperty,                               // PURE by contract
	AccessIndex:         recordTypeAccessIndex,                                       // PURE by contract
	Gather:              recordTypeGather,                                            // PURE by contract
	AssignNamedProperty: recordTypeAssignNamedProperty,                               // IMPURE by contract
	AssignIndex:         recordTypeAssignIndex,                                       // IMPURE by contract
	AssignIndexMany:     recordTypeAssignIndexMany,                                   // IMPURE by contract
	Contains:            recordTypeContains,                                          // PURE by contract
	Delete:              recordTypeDelete,                                            // MUTATE-DEPENDENT by contract
	AsBool:              recordTypeAsBool,                                            // PURE by contract
	AsDict:              recordTypeAsDict,                                            // PURE by contract
	IsNamedMethodPure:   func(string) bool { return false },                          // method calls are redirected to the value keys, so conservatively assume they are impure
}

func recordTypeString(v Value) string {
	return renderText(v)
}

// recordRender appends the record's render at nesting level depth (renderer.render): its values one level deeper, keys
// in order.
func recordRender(r *renderer, v Value, depth int) error {
	o := (*Record)(v.Ptr)
	if err := r.walk.visit(len(o.Elements)); err != nil {
		return err
	}
	if err := r.write("{"); err != nil {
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
	return r.write("}")
}

func recordTypeInterface(v Value) any {
	return interfaceAt(v, 0)
}

func recordTypeEncodeJSON(v Value) ([]byte, error) {
	return recordEncodeJSON(jsonWalk(), v, 0)
}

// recordEncodeJSON is the record's JSON at nesting level depth (encodeJSONAt): its values one level deeper.
func recordEncodeJSON(w *valueWalk, v Value, depth int) ([]byte, error) {
	o := (*Record)(v.Ptr)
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

func recordTypeEncodeBinary(v Value) ([]byte, error) {
	return recordEncodeBinary(v, 0)
}

// recordEncodeBinary is the record's binary body at nesting level depth (encodeBinaryAt): its values one level deeper.
func recordEncodeBinary(v Value, depth int) ([]byte, error) {
	o := (*Record)(v.Ptr)

	b := binary.AppendUint64(nil, uint64(len(o.Elements)))
	for _, key := range o.sortedKeys() {
		b = binary.AppendBytes(b, []byte(key))
		eb, err := encodeBinaryAt(o.Elements[key], depth+1)
		if err != nil {
			if isFatalError(err) {
				return nil, err
			}
			return nil, fmt.Errorf("record value at key %q: %w", key, err)
		}
		b = binary.AppendBytes(b, eb)
	}
	return b, nil
}

func recordTypeDecodeBinary(v *Value, data []byte) error {
	offset := 0
	count, err := binary.ReadUint64(data, &offset, "record (elements count)")
	if err != nil {
		return err
	}

	value := make(map[string]Value, int(count))
	for i := 0; i < int(count); i++ {
		kb, err := binary.ReadBytes(data, &offset, fmt.Sprintf("record key at index %d", i))
		if err != nil {
			return err
		}
		key := string(kb)
		eb, err := binary.ReadBytes(data, &offset, fmt.Sprintf("record value at key %q", key))
		if err != nil {
			return err
		}
		var element Value
		if err := element.DecodeBinary(eb); err != nil {
			return fmt.Errorf("record value at key %q: %w", key, err)
		}
		value[key] = element
	}
	if offset != len(data) {
		return fmt.Errorf("record: trailing %d bytes", len(data)-offset)
	}

	*v = NewRecordValue(value, v.Immutable)

	return nil
}

func recordTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(v.TypeName(), sp, fspec.AlignLeft), nil
	}
	if sp.Verb != 'v' {
		if err := format.ValidateContainerSpec(recordTypeName, sp); err != nil {
			return "", err
		}
	}
	s, err := Render(nil, v, "format")
	if err != nil || sp.Verb == 'v' {
		return s, err
	}
	return fspec.ApplyGenerics(s, sp, fspec.AlignLeft), nil
}

// deep=true recursively copies every value (copy()); deep=false only clones the top-level map header, leaving nested
// containers sharing the source (copy_shallow()). record has no member surface (docs/reference/types/record.md), so
// neither is reachable as a member call — only via the free copy()/copy_shallow() builtins, through the Value.Copy
// hook.
func recordTypeCopy(vm VM, v Value, deep bool) (Value, error) {
	if deep {
		return copyDeep(vm, v)
	}
	o := (*Record)(v.Ptr)
	if err := Charge(vm, "copy", MapFootprint(len(o.Elements), 0)); err != nil {
		return Undefined, err
	}
	c := make(map[string]Value, len(o.Elements))
	for k, e := range o.Elements {
		c[k] = e
	}
	return NewRecordValue(c, false), nil
}

// recordCopyDeep is the record's deep copy at nesting level depth (copier.copy): the top level charged to the copy's
// cumulative size, its values copied one level deeper.
func recordCopyDeep(cp *copier, v Value, depth int) (Value, error) {
	o := (*Record)(v.Ptr)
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
	return NewRecordValue(c, false), nil
}

// RecordToDict converts a record to a dict. share=true reuses the record's own map directly (dict_view(record_val),
// the explicit sharing opt-in); share=false (dict(record_val)) builds an independent shallow copy — a new
// top-level map, elements copied by reference (not recursively cloned), matching every other type's own `.dict()`
// conversion. Only reached via the free `dict`/`dict_view` constructors: record has no member surface
// (docs/reference/types/record.md), so there is no `record_val.dict()` member form. The copy is charged to vm
// before it is made (the conversion dict).
func RecordToDict(vm VM, v Value, share bool) (Value, error) {
	o := (*Record)(v.Ptr)
	if share {
		d := NewDictValue(o.Elements, v.Immutable)
		(*Dict)(d.Ptr).IsView = true
		return d, nil
	}
	if err := Charge(vm, "dict", MapFootprint(len(o.Elements), 0)); err != nil {
		return Undefined, err
	}
	c := make(map[string]Value, len(o.Elements))
	for k, e := range o.Elements {
		c[k] = e
	}
	return NewDictValue(c, false), nil
}

func recordTypeEqual(v Value, other Value, final bool) bool {
	switch other.Type {
	case value.Record, value.Dict:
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
func recordTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), other.TypeName(), v.TypeName())
	}

	switch other.Type {
	case value.Record:
		switch op {
		case tokens.Add:
			m, err := mergeMaps(vm, op.String(), (*Record)(v.Ptr).Elements, (*Record)(other.Ptr).Elements)
			if err != nil {
				return Undefined, err
			}
			return NewRecordValue(m, false), nil
		}
	}

	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}

// METHOD-DEPENDENT by contract: purity varies per method name, reported by IsNamedMethodPure (see docs/purity.md)
func recordTypeCallNamedMethod(vm VM, v Value, name string, args []Value) (Value, error) {
	// r.f(args) compiles as a member call, so a callable field is called from here.
	e, ok := recordField(v, name)
	if !ok {
		return CallMemberByLookup(vm, v, name, args)
	}
	if !e.IsCallable() {
		return Undefined, errs.NewRecoverableError(errs.KindNotCallable, fmt.Sprintf("%s.%s is not callable, got %s", v.TypeName(), name, e.TypeName()))
	}
	return e.Call(vm, args)
}

// recordField is the one field lookup behind every record member and index path: r.f(...), r.f, r["f"].
func recordField(v Value, name string) (Value, bool) {
	e, ok := (*Record)(v.Ptr).Elements[name]
	return e, ok
}

// recordSetField is the one field write behind r.f = x and r["f"] = x.
func recordSetField(v Value, name string, r Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	(*Record)(v.Ptr).Elements[name] = r
	return nil
}

// PURE by contract — a missing field is a miss
func recordTypeAccessNamedProperty(_ VM, v Value, name string) (Value, bool, error) {
	e, ok := recordField(v, name)
	return e, ok, nil
}

// PURE by contract — x@(k1, …, kn): a new record of the kept fields (a repeated name is held once)
func recordTypeGather(vm VM, _ Value, keys []Value, vals []Value, kept []bool) (Value, error) {
	if err := Charge(vm, "subset", MapFootprint(keptCount(kept), 0)); err != nil {
		return Undefined, err
	}
	return NewRecordValue(keptMap(keys, vals, kept), false), nil
}

// PURE by contract — r[k] is r.k for a string k
func recordTypeAccessIndex(v Value, index Value) (Value, bool, error) {
	k, ok := keyText(index)
	if !ok {
		return Undefined, false, keyTypeError("key access", v, index)
	}
	e, ok := recordField(v, k)
	return e, ok, nil
}

// PURE: constructs a fresh iterator. Iterator advancement is a separate hook. See docs/purity.md.
func recordTypeIterator(vm VM, v Value) (Value, error) {
	m := (*Record)(v.Ptr).Elements
	if err := Charge(vm, "for-in", int64(len(m))*StringHeaderSize); err != nil { // the iterator's sorted keys
		return Undefined, err
	}
	return newDictIteratorOf(v, m), nil
}

func recordTypeIsTrue(v Value) (bool, error) {
	return len((*Record)(v.Ptr).Elements) > 0, nil
}

func recordTypeLen(v Value) int64 {
	o := (*Record)(v.Ptr)
	return int64(len(o.Elements))
}

// IMPURE: writes a field into the receiver. Not folded by the optimizer. See docs/purity.md.
func recordTypeAssignNamedProperty(_ VM, v Value, name string, r Value) error {
	return recordSetField(v, name, r)
}

// IMPURE: writes a field into the receiver; r[k] = x is r.k = x for a string k. See docs/purity.md.
func recordTypeAssignIndex(v Value, index Value, r Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	k, ok := keyText(index)
	if !ok {
		return keyTypeError("key assign", v, index)
	}
	return recordSetField(v, k, r)
}

// IMPURE: x[k1, …, kn] = v and r.(a, b) = v — every field name read before the first write, so a failing multi-write
// leaves the record as it was; a missing field is created, a repeated one written in order. See docs/purity.md.
func recordTypeAssignIndexMany(v Value, keys []Value, vals []Value) error {
	if v.Immutable {
		return errs.NewNotAssignableError(v.TypeName())
	}
	names, err := multiWriteNames(v, keys)
	if err != nil {
		return err
	}
	elems := (*Record)(v.Ptr).Elements
	for i, k := range names {
		elems[k] = vals[i]
	}
	return nil
}

// recordTypeContains is the `in` operator on the KEY axis, exactly dict's rule.
func recordTypeContains(_ VM, v Value, e Value) (bool, error) {
	return mapContainsKey(v.Type, (*Record)(v.Ptr).Elements, e, false)
}

// mutate=true: IMPURE, removes a field from the receiver in place (the free delete_in_place() builtin — record
// has no CallNamedMethod switch, so this is only ever reached that way, never as a member call). Not folded by the
// optimizer. mutate=false: PURE, returns an independent record without the key (the free delete() builtin),
// leaving the receiver untouched — works regardless of the receiver's mutability. See docs/purity.md.
func recordTypeDelete(vm VM, v Value, key Value, mutate bool) (Value, error) {
	s, ok := keyText(key) // a key converts per type only, as r[k] does
	if !ok {
		e := errs.NewInvalidIndexTypeError("delete key", "string", key.TypeName())
		e.Hint = keyParamHint(key)
		return Undefined, e
	}

	if mutate {
		if v.Immutable {
			return Undefined, notMutableError("remove_in_place", v)
		}
		delete((*Record)(v.Ptr).Elements, s)
		return v, nil
	}

	o := (*Record)(v.Ptr)
	if err := Charge(vm, "remove", MapFootprint(len(o.Elements), 0)); err != nil {
		return Undefined, err
	}
	c := make(map[string]Value, len(o.Elements))
	for k, e := range o.Elements {
		if k != s {
			c[k] = e
		}
	}
	return NewRecordValue(c, false), nil
}

func recordTypeAsBool(v Value) (bool, bool) {
	return len((*Record)(v.Ptr).Elements) > 0, true
}

func recordTypeAsDict(v Value) (map[string]Value, bool) {
	return (*Record)(v.Ptr).Elements, true
}
