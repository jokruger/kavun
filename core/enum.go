package core

import (
	"bytes"
	"encoding/gob"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"unsafe"

	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/builtinenum"
	"github.com/jokruger/kavun/internal/format"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/internal/registry"
	"github.com/jokruger/kavun/internal/text"
)

// enumKindName is the name of the kind every script enum is a type of: its reference page, and what a value of the
// kind with no enum behind it (a decode target) is called. No declaration writes it: an enum's elements are of the
// enum's own type, named by its declaration.
const enumKindName = "enum"

// MaxEnumElements is the most elements one enum declares: an element's position travels in the 16-bit operand of the
// instruction that loads it.
const MaxEnumElements = 1 << 16

// enumTypeOrdinal is the Data of an enum's namespace value (Enum.TypeValue): no element's position.
const enumTypeOrdinal = math.MaxUint64

// Enum is a script enum type, `type status = enum { pending, shipped }`: its name and its elements in declaration
// order, each with three faces — its identifier (the source spelling, `status.pending`), its name (the text form:
// declared with `as "…"`, else the identifier) and its value (a deeply frozen constant, undefined when none is
// declared) — and the value type a typed enum declares. An enum is its own type by identity — this descriptor: two declarations make two types, also
// with the same name and elements, and an element is `Value{Type: value.Enum, Data: its position, Ptr: the
// descriptor}`. The compiler makes one per declaration (a declaration in a function body too: one type per
// program, not per call); bytecode carries it in its static pool (Static.Enums), decoded once per decode, so the
// identity holds within one decoded program. An enum declared in Go (RegisterEnum, Kavun's own `rounding`) is one
// descriptor per process: bytecode carries it by reference, so its identity holds across decodes.
type Enum struct {
	name      string
	at        Loc            // where the enum is declared (its name): what tells two enums of one name apart in a refusal
	ids       []string       // the elements' identifiers, as the source writes them (status.pending)
	names     []string       // the elements' names: the text an element is (string(e))
	values    []Value        // the elements' values, deeply frozen; undefined for an element declared without one
	valueType *TypeSet       // the declared value type (`enum int { … }`); nil for an untyped enum
	index     map[string]int // the elements' positions by identifier
	nameIndex map[string]int // the elements' positions by name
	elems     []Value

	// registered marks an enum declared in Go (RegisterEnum): one descriptor per process, named globally, carried in
	// bytecode by its name and resolved to that descriptor on decode (Static.LinkEnums).
	registered bool
	embedder   bool // registered by an embedder (RegisterEnum), not by Kavun: an extension (HasExtensions)
	serial     int  // the registration's number in this process: what names one of two host enums of one name

	// parser is a builtin enum's parse function (`calendar.parse_month`), the first EnumParser built over it — at
	// init, by the package declaring the function: a conversion's miss on text it reads hints that call. nil for a
	// script or host enum.
	parser *EnumParser
}

// EnumElementDecl declares one element of an enum (NewEnumOf, RegisterEnumOf): its identifier, its name ("" for the
// identifier) and its value (the zero Value or Undefined for none).
type EnumElementDecl struct {
	Identifier string
	Name       string
	Value      Value
}

// NewEnum answers a new enum type named name with the elements names, in declaration order, declared nowhere in
// particular (a host's or a test's enum); NewEnumAt is the compiler's.
func NewEnum(name string, names []string) *Enum {
	return NewEnumAt(name, Loc{}, names)
}

// NewEnumAt answers a new enum type named name, declared at at, with the elements names, in declaration order: each
// element's identifier is its name, and it has no value. The caller has checked the declaration: names are distinct
// identifiers, at least one and at most MaxEnumElements.
func NewEnumAt(name string, at Loc, names []string) *Enum {
	elems := make([]EnumElementDecl, len(names))
	for i, n := range names {
		elems[i] = EnumElementDecl{Identifier: n}
	}
	return NewEnumOf(name, at, nil, elems)
}

// NewEnumOf answers a new enum type named name, declared at at, with the value type valueType (nil for an untyped
// enum) and the elements elems, in declaration order. Each value is marked immutable throughout, in place: the caller
// hands over values nothing else can reach (the compiler's constants). The caller has checked the declaration:
// identifiers and names are distinct, at least one element and at most MaxEnumElements, each value held to the value
// type.
func NewEnumOf(name string, at Loc, valueType *TypeSet, elems []EnumElementDecl) *Enum {
	n := len(elems)
	e := &Enum{name: name, at: at, ids: make([]string, n), names: make([]string, n), values: make([]Value, n),
		index: make(map[string]int, n), nameIndex: make(map[string]int, n)}
	if valueType != nil {
		vt := *valueType
		e.valueType = &vt
	}
	e.elems = make([]Value, n)
	for i, d := range elems {
		e.ids[i] = d.Identifier
		e.names[i] = d.Name
		if d.Name == "" {
			e.names[i] = d.Identifier
		}
		v := d.Value
		if v.Type == value.Undefined {
			v = Undefined
		}
		// bounded already: a host's values are deep copies (Copy raises past the bound), the compiler's are constants
		_ = v.MarkImmutableDeep()
		e.values[i] = v
		e.index[d.Identifier] = i
		e.nameIndex[e.names[i]] = i
		e.elems[i] = Value{Type: value.Enum, Immutable: true, Data: uint64(i), Ptr: unsafe.Pointer(e)}
	}
	return e
}

// Name answers the enum's name, as its declaration writes it: what type_name answers for its elements.
func (e *Enum) Name() string { return e.name }

// Declared answers where the enum is declared, the zero Loc when nowhere in particular (NewEnum).
func (e *Enum) Declared() Loc { return e.at }

// qualifiedName is the enum's name with where it is declared, `status (declared at q.kvn:2:6)`: a refusal names
// both sides so when an element of another enum of the same name is refused.
func (e *Enum) qualifiedName() string {
	switch {
	case e.registered && !e.embedder:
		return e.name + " (builtin)"
	case e.registered:
		// a registry reset (tests: internal/registry) lets a name be registered again: the two are told apart by
		// registration
		return fmt.Sprintf("%s (registered by the host, #%d)", e.name, e.serial)
	case !e.at.IsValid():
		return e.name
	}
	return e.name + " (declared at " + e.at.String() + ")"
}

// Len answers the count of the enum's elements.
func (e *Enum) Len() int { return len(e.names) }

// Names answers the elements' names in declaration order (a copy): the text each element is, string(e).
func (e *Enum) Names() []string { return slices.Clone(e.names) }

// Identifiers answers the elements' identifiers in declaration order (a copy): how the source writes each element,
// status.pending.
func (e *Enum) Identifiers() []string { return slices.Clone(e.ids) }

// Identifier answers the identifier of the element at position i (0 ≤ i < Len()).
func (e *Enum) Identifier(i int) string { return e.ids[i] }

// ElementName answers the name of the element at position i (0 ≤ i < Len()).
func (e *Enum) ElementName(i int) string { return e.names[i] }

// Value answers the value of the element at position i (0 ≤ i < Len()): the one shared, deeply frozen value,
// undefined when the element declares none.
func (e *Enum) Value(i int) Value { return e.values[i] }

// ValueType answers the declared value type of a typed enum (`enum int { … }`), false for an untyped one.
func (e *Enum) ValueType() (TypeSet, bool) {
	if e.valueType == nil {
		return TypeSet{}, false
	}
	return *e.valueType, true
}

// Element answers the element at position i (0 ≤ i < Len()).
func (e *Enum) Element(i int) Value { return e.elems[i] }

// Elements answers the elements in declaration order (a copy).
func (e *Enum) Elements() []Value { return slices.Clone(e.elems) }

// IndexValueType sets the EnumIndex of each enum member of a typed enum's value type to index(its enum) — the static
// pool's index of that enum, for the bytecode (TypeSet.WithEnumIndexes); Static.LinkEnums points the member back at
// the entry after a decode. An untyped enum has nothing to index.
func (e *Enum) IndexValueType(index func(*Enum) int) {
	if e.valueType == nil {
		return
	}
	vt := e.valueType.WithEnumIndexes(index)
	e.valueType = &vt
}

// Lookup answers the element whose identifier is id, false when the enum has none (the identifier exactly: case
// counts): what status.pending reads.
func (e *Enum) Lookup(id string) (Value, bool) {
	i, ok := e.index[id]
	if !ok {
		return Undefined, false
	}
	return e.elems[i], true
}

// LookupName answers the element whose name is name, false when the enum has none (the name exactly: case counts):
// what the conversion status(s) reads.
func (e *Enum) LookupName(name string) (Value, bool) {
	i, ok := e.nameIndex[name]
	if !ok {
		return Undefined, false
	}
	return e.elems[i], true
}

// TypeValue answers the enum's namespace value: what the compiled forms of the enum's name read at run time —
// `for e in status` (Iterator) and `array(status)` (the member array). It is no value of the language: the compiler
// refuses the enum's name anywhere else, so a script never holds it.
func (e *Enum) TypeValue() Value {
	return Value{Type: value.Enum, Immutable: true, Data: enumTypeOrdinal, Ptr: unsafe.Pointer(e)}
}

// Convert is `status(x)`: the element whose name (not its identifier) is exactly the text x (a string, runes, bytes, a rune or a byte),
// x itself when it is an element of this enum. Any other value — an unknown name, another enum's element, a value
// that is no text — raises conversion.
//
// PURE by contract.
func (e *Enum) Convert(x Value) (Value, error) {
	if x.Type == value.Enum && x.Ptr == unsafe.Pointer(e) && x.Data != enumTypeOrdinal {
		return x, nil
	}
	var s string
	switch x.Type {
	case value.String:
		s = *(*string)(x.Ptr)
	case value.Runes, value.Bytes, value.Rune, value.Byte:
		s, _ = x.AsString()
	default:
		return Undefined, errs.NewConversionError(DeclaredTypeName(x), e.name, "")
	}
	if v, ok := e.LookupName(s); ok {
		return v, nil
	}
	err := errs.NewConversionError(DeclaredTypeName(x), e.name, "no element named "+strconv.Quote(s))
	// text the builtin enum's parse function reads (`calendar.month("Sep")`): that call, which answers the element
	if p := e.parser; p != nil && hint.Quotable(s) {
		if _, ok := p.Position(s); ok {
			h := hint.Fit("read it leniently: " + p.callSpelling(s))
			err.Hint = func() string { return h }
			return Undefined, err
		}
	}
	// the element names are declared, never data; each is written as the string literal to pass, since a name need
	// not be an identifier ("ACT/360")
	if near := hint.DidYouMeanQuoted(s, e.names, func(n string) string { return NewStringValue(n).String() }); near != "" && hint.Quotable(s) {
		err.Hint = func() string { return near }
	}
	return Undefined, err
}

// enumGob is an enum as the static pool carries it: a script enum's identifiers, names, value type and values (the
// values through the binary value codec). A registered enum is carried by reference: its name and its identifiers,
// which the decode resolves to the one registered descriptor (Static.LinkEnums) and checks.
type enumGob struct {
	Name       string
	At         Loc
	Idents     []string
	Names      []string
	ValueType  *TypeSet
	Values     []Value
	Registered bool
}

// GobEncode writes a static pool entry: its name, its declaration's location and its identifiers — and, for a script
// enum, its names, value type and values; for a registered enum, the mark that it is one.
func (e *Enum) GobEncode() ([]byte, error) {
	g := enumGob{Name: e.name, At: e.at, Idents: e.ids, Registered: e.registered}
	if !e.registered {
		g.Names, g.ValueType, g.Values = e.names, e.valueType, e.values
	}
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(g); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// GobDecode builds the enum GobEncode wrote: one new type per pool entry, so a decoded program's enums are its own.
// A registered enum's entry is a reference: a placeholder that Static.LinkEnums replaces by the registered
// descriptor, so identity holds across an encode and a decode.
func (e *Enum) GobDecode(data []byte) error {
	var g enumGob
	if err := gob.NewDecoder(bytes.NewReader(data)).Decode(&g); err != nil {
		return err
	}
	if g.Name == "" || len(g.Idents) < 1 || len(g.Idents) > MaxEnumElements {
		return fmt.Errorf("enum %q: %d elements", g.Name, len(g.Idents))
	}
	if g.Registered {
		*e = Enum{name: g.Name, ids: g.Idents, names: g.Idents, registered: true}
		return nil
	}
	if len(g.Names) != len(g.Idents) || len(g.Values) != len(g.Idents) {
		return fmt.Errorf("enum %q: %d elements, %d names, %d values", g.Name, len(g.Idents), len(g.Names), len(g.Values))
	}
	elems := make([]EnumElementDecl, len(g.Idents))
	for i := range elems {
		elems[i] = EnumElementDecl{Identifier: g.Idents[i], Name: g.Names[i], Value: g.Values[i]}
	}
	*e = *NewEnumOf(g.Name, g.At, g.ValueType, elems)
	// the elements point at the descriptor NewEnumOf built: point them at e, the pool's own
	for i := range e.elems {
		e.elems[i].Ptr = unsafe.Pointer(e)
	}
	return nil
}

// EnumOf answers the enum type of an enum element, false for any other value.
func EnumOf(v Value) (*Enum, bool) {
	if v.Type != value.Enum || v.Ptr == nil || v.Data == enumTypeOrdinal {
		return nil, false
	}
	return (*Enum)(v.Ptr), true
}

// EnumElementName answers the name of an enum element — what string(e) answers — false for any other value. A
// host reads an enum value it receives through it (or through Value.Interface, which answers the same name).
func EnumElementName(v Value) (string, bool) {
	e, ok := EnumOf(v)
	if !ok {
		return "", false
	}
	return e.names[v.Data], true
}

// IsEnumTypeValue reports whether v is an enum's namespace value (Enum.TypeValue).
func IsEnumTypeValue(v Value) bool {
	return v.Type == value.Enum && v.Ptr != nil && v.Data == enumTypeOrdinal
}

// A closed set of named values: a script's own, declared by a type statement, or a builtin one such as rounding.
//
// ```go
// type status = enum { pending, shipped, delivered, canceled }
// ```
//
// ## Overview
//
// An enum declaration makes a new type and its elements. The type's name stands in every type position (a typed
// variable, parameter, result, for-in name), as a type alias does, and is the namespace of its elements: an
// element is written `status.pending`. Each declaration is its own type — two enums never share elements, also
// when their names and elements agree — and every element is a value of that type: `type_name(status.pending)` is
// `"status"`. This page is about all of them. The name `enum` stands for every enum's elements in the declarations
// of the builtin functions and members (an element's `copy()` answers an `enum`); a script never writes it — it
// names the enum it declares.
//
// A builtin enum — Kavun's [`rounding`](kavun:type/rounding), one the host registers — is declared once per
// process and named globally, with no declaration in the script; it is the same kind and answers everything this
// page says ([Builtin enums](kavun:doc/language#builtin-enums)).
//
// The elements are separated by commas; a trailing comma and line breaks are allowed. An enum has at least one
// element and at most 65536, each identifier declared once, `_` never. An element is immutable and has no zero
// value: a variable that may have no element is declared `status ?s`.
//
// ```go
// type status = enum {
// pending,
// shipped,
// delivered,
// canceled,
// }
// s := status.shipped
// type_name(s)                   // => "status"
// s == status.shipped            // => true
// string(s)                      // => "shipped"
// ```
//
// Each element has three faces: its literal (`status.shipped`, the source spelling and the element's identity),
// its name (the one text it is, what `string(e)` answers) and its value (one constant, [`value()`](#value)). The
// declaration writes them `identifier [as "name"] [= constant]`, and `type name = enum T { … }` declares the value
// type `T`:
//
// | part | written | when left out |
// | --- | --- | --- |
// | name | `as "Low"`: a non-empty string literal, unique in the enum (declared and defaulted names together); it need not be an identifier | the identifier |
// | value | `= constant`: a scalar or text literal, an array or record literal of constants, unary `-` on a number; evaluated when the script compiles, deeply frozen, need not be unique | `undefined` |
// | value type | `enum T { … }`, any type expression: every element needs a value, which is checked and converted as a typed slot's (`enum decimal { low = 5 }` holds `5d`), and `value()` is of type `T` | none: any constant per element, `value()` of type `any` |
//
// A variable, a call, an operator, another element, a function literal, a range or a regex literal as a value is a
// compile error. The name and the value take no part in `==`, order or `is`: the element is its identity.
//
// ```go
// type level = enum { low as "Low" = 1, high as "High" = 2 }
// type http = enum int { ok = 200, not_found = 404 }
// string(level.high)             // => "High"
// level("High")                  // => level.high
// level.high.value()             // => 2
// http.not_found.value()         // => 404
// [level.low, level.high]        // => [level.low, level.high]
// ```
//
// ## The enum's name
//
// The enum's name is no value: it is written only in these four forms, each compiled from the declaration, and in
// every type position (a typed slot, `x is status`).
//
// | form | result |
// | --- | --- |
// | `status.pending` | the element; a name the enum does not declare is a compile error |
// | `status(x)` | the element whose name is exactly the text `x` (`x` an element of `status`: itself); anything else raises `conversion` |
// | `for e in status { … }` | the elements in declaration order, one name |
// | `array(status)` | the elements in declaration order, a new mutable array each time |
//
// ```go
// type status = enum { pending, shipped, delivered }
// status("shipped")              // => status.shipped
// status(u"pending")             // => status.pending
// status("Shipped")              // Error: conversion
// status(1)                      // Error: conversion
// array(status)                  // => [status.pending, status.shipped, status.delivered]
// array(status).len()            // => 3
// array(status).map(e => e.string())                    // => ["pending", "shipped", "delivered"]
// array(status).map(e => e.string()).contains("lost")   // => false
// ```
//
// Anywhere else the name is a compile error, and an enum is no dictionary: `x in status`, `len(status)`,
// `keys(status)`, `values(status)`, `for name, e in status`, `status[0]`, `x := status`, `f(status)`,
// `status.len()`, `status = …`, `status == x`, `string(status)` and the like are refused. Where a form above
// answers what was written — `in`, `len`, `keys`, `values`, the two-name `for`, an index, the name stored, returned,
// passed to a function or listed in a literal — the error's hint writes it; elsewhere there is no hint.
//
// ## Operators
//
// | expression | result | meaning |
// | --- | --- | --- |
// | `e1 == e2` / `e1 != e2` | `bool` | the same element of the same enum |
// | `e == x` / `e != x` | `bool` | `false` / `true` against any other value: another enum's element, the element's name, a number; a compile error where the declared types prove it |
// | `e1 < e2` (`<=` `>` `>=`) | `bool` | declaration order, within one enum |
// | `e < x`, `x < e` (`x` not of `e`'s enum) | raises | no common order; a compile error where the declared types prove it |
// | `e + x`, `x + e`, `e - x`, `e * x`, … | raises | an element is no number and no text (`string(e)` is its name) |
// | `-e`, `+e`, `^e` | raises | |
// | `!e`, `if e`, `e && x`, `e \|\| x` | raises | an element is neither true nor false: compare it (`e == status.pending`), or, for an untyped or `?` slot, test presence with `e != undefined` |
// | `x in e` | raises | an element is no container |
// | `e in d` (`d` a dict or a record), `e in s` (`s` text) | raises | an element is no key and no text: its name is, `e.string() in d` (the hint: add `.string()` to the element) |
//
// ```go
// type status = enum { pending, shipped, delivered }
// type color = enum { pending, red }
// status.pending < status.delivered     // => true
// e := status.pending
// e == color.pending                    // => false
// e == "pending"                        // => false
// e < color.red                         // Error: invalid_binary_operator
// status.pending + 1                    // Error: invalid_binary_operator
// "x" + status.pending                  // Error: invalid_binary_operator
// !status.pending                       // Error: invalid_value
// [status.delivered, status.pending].sort()   // => [status.pending, status.delivered]
// ```
//
// Where the compiler knows both sides' types and they can never be equal, `==` and `!=` are a compile error rather
// than a constant answer: an element written `status.pending` or held by a variable declared `status s`, beside
// another enum's element (`status.pending == color.pending`), a string (`s == "pending"`, hinted `s == status.pending`
// when the text names an element) or `undefined` (`s == undefined`: a `status s` always holds an element; a
// `status ?s` may hold none). So are `<` `<=` `>` `>=` beside anything but the same enum's element
// (`status.pending < color.red`). An untyped value (`e := status.pending`) is compared at run time, as above.
//
// ## Text and keys
//
// An element becomes text only by rendering: its name is what `string(e)`, `e.string()`, an f-string `{e}`,
// `format(e)`, `e.format(spec)` (the string specs, `T` the enum's name), `join`, `json.encode` and `io.print` write.
// Every position that uses text refuses an element, and the hint asks for its name — add `.string()` to the
// element (`status.pending.string()`, `e.string()`; a `group_by` / `count_by` key through the function,
// `count_by(x => fn(x).string())`): a key of a dict or
// a record in every form — `d[e]`, `d[e] = x`, `e in d`, a key list, a subset access, every key parameter of a
// member or a builtin (`contains`, `count`, `keep`, `remove`, `get`, `pick`, `remove(d, k)`, …), the keys a
// `group_by` / `count_by` function answers and `dict(pairs)` —, `+` and `concat` with text, and every text slot or
// parameter.
//
// ```go
// type status = enum { pending, shipped }
// f"{status.shipped}"            // => "shipped"
// f"{status.shipped:>9}"         // => "  shipped"
// f"{status.shipped:T}"          // => "status"
// [status.pending, status.shipped].join("/")   // => "pending/shipped"
// d := dict()
// d[status.pending] = 1          // Error: invalid_index_type
// d[status.pending.string()] = 1
// d                              // => dict({"pending": 1})
// status.pending in d            // Error: invalid_argument_type
// status.pending.string() in d   // => true
// "x" + status.pending           // Error: invalid_binary_operator
// ```
//
// The binary value codec refuses every element — of a script's enum, a builtin one or a host's — as it refuses a
// function: an element's position in its enum is internal, so stored bytes never depend on it, and an enum crosses
// the boundary as text, its name. Encode `string(e)` and convert it back with `status(name)`.
//
// The members are the universal ones — `string`, `format`, `array`, `copy`, `freeze` and `is_true` — and `value`.
//
// ## Typed slots
//
// A slot declared with an enum's name holds that enum's elements only: another enum's element, a string or any
// other value is refused (`invalid_type`, or `invalid_argument_type` for an argument), and nothing converts into it.
// Where two enums of one name meet — a declaration in an inner block or a function — the refusal says where each is
// declared: `expects type status (declared at q.kvn:1:6), got status (declared at q.kvn:4:10)`.
//
// ```go
// type status = enum { pending, shipped }
// type color = enum { red }
// status s = status.pending
// next := func(status s) status { return if s == status.pending then status.shipped else s }
// next(status.pending)           // => status.shipped
// next(color.red)                // Error: invalid_argument_type
// next("pending")                // Error: invalid_argument_type
// ```
//
// ## For hosts
//
// A host reads an element's name with `core.EnumElementName(v)`, or `v.Interface()`, which answers the same name
// as a Go string; `core.EnumOf(v)` answers the enum type (its name, its elements). A host declares an enum of its own
// with `core.RegisterEnum` or, each element with its identifier, name and value, `core.RegisterEnumOf`
// ([embedding](kavun:doc/embedding#enums)).
//
//kavun:type enum

// TypeEnum is the descriptor of every script enum's elements (and of the namespace value, Enum.TypeValue).
var TypeEnum = ValueTypeDescr{
	Name:         enumTypeName,         // PURE by contract
	String:       enumTypeString,       // PURE by contract
	Format:       enumTypeFormat,       // PURE by contract
	Interface:    enumTypeInterface,    // PURE by contract
	EncodeJSON:   enumTypeEncodeJSON,   // PURE by contract
	EncodeBinary: enumTypeEncodeBinary, // PURE by contract: refuses
	DecodeBinary: enumTypeDecodeBinary, // IMPURE by contract (mutates target): refuses, writing nothing
	IsTrue:       enumTypeIsTrue,       // PURE by contract: raises
	Equal:        enumTypeEqual,        // PURE by contract
	BinaryOp:     enumTypeBinaryOp,     // PURE by contract
	IsIterable:   IsEnumTypeValue,      // PURE by contract: the namespace only
	Iterator:     enumTypeIterator,     // PURE by contract (constructs fresh iterator)

	Methods: enumMethods,
}

// enumName answers the name a value of the kind reports: its enum's, `enum` for one with no enum behind it.
func enumName(v Value) string {
	if v.Ptr == nil {
		return enumKindName
	}
	return (*Enum)(v.Ptr).name
}

// PURE by contract
func enumTypeName(v Value) string {
	return enumName(v)
}

// enumTypeString renders an element as the source writes it, `status.pending` (its identifier, not its name); the
// namespace as its name.
// PURE by contract
func enumTypeString(v Value) string {
	if v.Ptr == nil || v.Data == enumTypeOrdinal {
		return enumName(v)
	}
	e := (*Enum)(v.Ptr)
	return e.name + "." + e.ids[v.Data]
}

// elementName answers the name of element v (not the namespace).
func elementName(v Value) string {
	return (*Enum)(v.Ptr).names[v.Data]
}

// PURE by contract
func enumTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if v.Ptr == nil || v.Data == enumTypeOrdinal {
		return "", errs.NewNoFormattingError(enumName(v))
	}
	if sp.Verb == 'v' {
		return fspec.ApplyGenerics(enumTypeString(v), sp, fspec.AlignLeft), nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(enumName(v), sp, fspec.AlignLeft), nil
	}
	return format.FormatStringLike(enumName(v), sp, elementName(v), false)
}

// PURE by contract
func enumTypeInterface(v Value) any {
	if s, ok := EnumElementName(v); ok {
		return s
	}
	return nil
}

// PURE by contract
func enumTypeEncodeJSON(v Value) ([]byte, error) {
	if _, ok := EnumOf(v); !ok {
		return nil, errs.NewNoJSONEncodingError(enumName(v))
	}
	return text.AppendJSONText(nil, elementName(v)), nil
}

// enumCodecError is the binary codec's refusal of an element, of every enum: an element's position is internal and
// stored bytes never depend on it; its name is the boundary form. The hint encodes the name, which converts back
// with the enum's conversion.
func enumCodecError(v Value) error {
	e := errs.NewNoBinaryEncodingError(enumName(v))
	h := hint.Fit("encode its name, string(…), and convert it back with " + enumName(v) + "(name)")
	e.Hint = func() string { return h }
	return e
}

// PURE by contract
func enumTypeEncodeBinary(v Value) ([]byte, error) {
	return nil, enumCodecError(v)
}

// IMPURE by contract (mutates target): refuses before writing
func enumTypeDecodeBinary(v *Value, _ []byte) error {
	return enumCodecError(*v)
}

// enumTypeIsTrue: an element is neither true nor false — no element is the enum's zero.
// PURE by contract
func enumTypeIsTrue(v Value) (bool, error) {
	e := errs.NewInvalidValueError("an enum element is neither true nor false in a boolean context")
	if v.Ptr != nil && v.Data != enumTypeOrdinal {
		el := enumTypeString(v)
		if module, rest, dotted := strings.Cut(el, "."); dotted && strings.Contains(rest, ".") {
			el = "import(\"" + module + "\")." + rest // a module's enum: through the import, which compiles anywhere
		}
		h := hint.Fit("compare it with an element: == " + el)
		e.Hint = func() string { return h }
	}
	return false, e
}

// enumOperandError is the refusal of `left op right`, one side an element and the other side other: an element is no
// text, so `+` with text (string, runes, bytes) is hinted with the element's name, which joins.
func enumOperandError(op token.Token, left, right, other Value) error {
	e := errs.NewInvalidBinaryOperatorError(op.String(), left.TypeName(), right.TypeName())
	if op == tokens.Add && (other.Type == value.String || other.Type == value.Runes || other.Type == value.Bytes) {
		e.Hint = enumNameHint()
	}
	return e
}

// enumTypeEqual: the same element of the same enum; never any other value.
// PURE by contract
func enumTypeEqual(v Value, other Value, final bool) bool {
	if other.Type == value.Enum {
		return v.Ptr == other.Ptr && v.Data == other.Data
	}
	if final {
		return false
	}
	return ValueTypes[other.Type].Equal(other, v, true)
}

// enumTypeBinaryOp orders two elements of one enum by declaration; every other operator, and an order against
// anything else, raises.
// PURE by contract
func enumTypeBinaryOp(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) {
	if reflected {
		return Undefined, enumOperandError(op, other, v, other)
	}
	if other.Type == value.Enum {
		if other.Ptr == v.Ptr && v.Data != enumTypeOrdinal && other.Data != enumTypeOrdinal {
			switch op {
			case tokens.Less:
				return BoolValue(v.Data < other.Data), nil
			case tokens.LessEq:
				return BoolValue(v.Data <= other.Data), nil
			case tokens.Greater:
				return BoolValue(v.Data > other.Data), nil
			case tokens.GreaterEq:
				return BoolValue(v.Data >= other.Data), nil
			}
		}
		if o, ok := EnumOf(other); ok && o != (*Enum)(v.Ptr) && o.name == enumName(v) { // two enums of one name
			return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), (*Enum)(v.Ptr).qualifiedName(), o.qualifiedName())
		}
		return Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), other.TypeName())
	}
	if other.Type == value.String || other.Type == value.Runes || other.Type == value.Bytes {
		return Undefined, enumOperandError(op, v, other, other) // joined with text: the text decides, not the element
	}
	return ValueTypes[other.Type].BinaryOp(vm, other, v, op, true)
}

// enumTypeIterator is the namespace's for-in, `for e in status`: the elements in declaration order (the compiler
// refuses the two-variable form).
// PURE by contract (constructs fresh iterator; the iterator only reads the elements)
func enumTypeIterator(vm VM, v Value) (Value, error) {
	if !IsEnumTypeValue(v) {
		return Undefined, errs.NewNotIterableError(v.TypeName())
	}
	return NewArrayIteratorValue((*Enum)(v.Ptr).elems), nil
}

// EnumArg reads a parameter declared the enum e (a registered one: rounding, calendar.month, an embedder's) and
// answers the element's position: an element of e, nothing else — no text converts into an enum slot (P-26). Any
// other value is refused as a wrong type is (invalid_argument_type, the enum's name the declared type); a string
// whose text names an element gets a hint writing that element (EnumElementHint).
//
// PURE by contract.
func EnumArg(name, pos string, e *Enum, a Value) (int, error) {
	if x, ok := EnumOf(a); ok && x == e && a.Data != enumTypeOrdinal {
		return int(a.Data), nil
	}
	err := paramTypeError(name, pos, e.name, a)
	if a.Type == value.String {
		if s := *(*string)(a.Ptr); hint.Quotable(s) {
			if v, ok := e.LookupName(s); ok {
				h := EnumElementHint(e, e.ids[v.Data])
				err.Hint = func() string { return h }
			}
		}
	}
	return 0, err
}

// EnumElementHint is the hint that writes the element elem of the registered enum e where text was given: the
// element, or the conversion of text read at run time (`pass an element of the enum rounding: rounding.half_even,
// or convert text: rounding(s)`); a module's enum (`calendar.month`) is reached through its module, so the hint
// writes the import in place, which compiles wherever it is written (`pass the element
// import("calendar").month.may`).
func EnumElementHint(e *Enum, elem string) string {
	if module, own, dotted := strings.Cut(e.name, "."); dotted {
		return hint.Fit("pass the element import(\"" + module + "\")." + own + "." + elem)
	}
	return hint.Fit("pass an element of the enum " + e.name + ": " + e.name + "." + elem + ", or convert text: " + e.name + "(s)")
}

// The registered enums: enums declared in Go — by Kavun itself (rounding) or by an embedder (RegisterEnum) — each
// named globally, as a builtin type is: its name stands in every type position (rounding r), it is the namespace of
// its elements in every script (rounding.half_even, rounding(s), for-in, len / keys / values), a script variable of
// its name hides it there (not in type position), and bytecode carries it by reference. A registered name is a type
// name (LookupTypeName answers the kind's id for it; NewTypeSet the enum by identity).
var registeredEnums = map[string]*Enum{}

// ErrUnknownEnum is the refusal of decoded bytecode naming a registered enum this process has not registered, or
// one whose elements differ from the registered ones: a decode refuses it as incompatible (recompile from source).
var ErrUnknownEnum = errors.New("unknown registered enum")

// RegisterEnum registers an embedder's enum named name with the elements names, in declaration order, and answers
// its descriptor: the one type its elements are of, in every script and every decoded bytecode of this process. It
// refuses a name that is no writable type name (lowercase snake_case identifiers, no keyword), a name a type, another
// enum, a builtin function or a module holds (a module or builtin registered later refuses the enum's name in
// turn), no element, more than MaxEnumElements, an element that is no identifier, `_` or one named twice. A dotted
// name, `module.x`, is the enum of the embedder's module `module` (checkModuleEnumName): it stands in type position as
// written, and a script reaches its elements through the module (`m := import("module"); m.x.element`). An
// embedder's enum is an extension (HasExtensions): encoding and decoding bytecode then needs a host version. An enum
// is registered once, at init — a kavun_gen.go generated from a //kavun:enum directive does it in its init(): a name
// registered already is refused (the same enum registered again included), and so is every call after the
// registries are sealed (the first compile, decode or run). Every refusal is a host error (kind host), opened by
// the function the host called: `(RegisterEnum) enum "x": …`.
func RegisterEnum(name string, names ...string) (*Enum, error) {
	return registerEmbedderEnum("RegisterEnum", name, identifierDecls(names, nil))
}

// RegisterEnumOf is RegisterEnum with each element declared in full: its identifier (how a script writes it,
// `level.low`), its name (the text it renders as and converts from, `level("Low")`; "" for the identifier — a host may
// declare a name distinct from the identifier, any non-empty text, unique among the enum's names) and its value (what
// `e.value()` answers; the zero Value or Undefined for none). A value is constant data — undefined, a bool, a
// number, text, a date, a time, or an array or a record of such values —; anything else (a function, a dict, a host
// type, an enum element) is refused. The enum keeps a deep copy of each value, frozen: the host's own value is
// neither frozen nor shared, and a later change to it changes nothing the enum answers. Bytecode carries a
// registered enum by its name and identifiers; its names and values come from the registration of the process that
// decodes it.
func RegisterEnumOf(name string, elems ...EnumElementDecl) (*Enum, error) {
	return registerEmbedderEnum("RegisterEnumOf", name, elems)
}

// registerEmbedderEnum registers an embedder's enum; origin, the function the host called, opens every refusal, each
// a host error.
func registerEmbedderEnum(origin, name string, elems []EnumElementDecl) (*Enum, error) {
	if registry.Sealed() {
		return nil, sealedError(origin)
	}
	if module, _, dotted := strings.Cut(name, "."); dotted && value.IsBuiltinModuleName(module) {
		// a builtin module's enums are Kavun's (core or the module's package declares them, the module's page lists
		// them, internal/builtinenum registers a module's own): an embedder's enum
		// under it would read as the module's own, and whether it is depends on no registration order
		return nil, enumHostError(origin, fmt.Errorf("enum %q: %q is a builtin module: an embedder's enum is named under its own module", name, module))
	}
	e, err := registerEnum(name, elems)
	if err != nil {
		return nil, enumHostError(origin, err)
	}
	e.embedder = true
	return e, nil
}

// enumHostError is a refusal of an embedder's enum registration as the host error it is, opened by origin.
func enumHostError(origin string, err error) error {
	return errs.NewHostError(fmt.Sprintf("(%s) %v", origin, err))
}

// identifierDecls declares the elements ids, each named by its identifier, with the values values (nil for none:
// every element without one). The caller has checked that values, when given, has one entry per identifier.
func identifierDecls(ids []string, values []Value) []EnumElementDecl {
	elems := make([]EnumElementDecl, len(ids))
	for i, id := range ids {
		elems[i] = EnumElementDecl{Identifier: id}
		if values != nil {
			elems[i].Value = values[i]
		}
	}
	return elems
}

// valuesDecls is identifierDecls for a registration given its values as a list (MustRegisterEnumValues, a generated
// //kavun:enum with values=), refusing a list whose length is not the count of the identifiers.
func valuesDecls(name string, values []Value, ids []string) ([]EnumElementDecl, error) {
	if len(values) != len(ids) {
		return nil, fmt.Errorf("enum %q: %d values for %d elements (one value per element, Undefined for none)", name, len(values), len(ids))
	}
	return identifierDecls(ids, values), nil
}

// hasEmbedderEnums reports whether an embedder's enum is registered.
func hasEmbedderEnums() bool {
	for _, e := range registeredEnums {
		if e.embedder {
			return true
		}
	}
	return false
}

// MustRegisterEnum is RegisterEnum that panics on a refusal: for the generated registration at init.
func MustRegisterEnum(name string, names ...string) *Enum {
	e, err := registerEmbedderEnum("MustRegisterEnum", name, identifierDecls(names, nil))
	if err != nil {
		panic(err)
	}
	return e
}

// MustRegisterEnumOf is RegisterEnumOf that panics on a refusal.
func MustRegisterEnumOf(name string, elems ...EnumElementDecl) *Enum {
	e, err := registerEmbedderEnum("MustRegisterEnumOf", name, elems)
	if err != nil {
		panic(err)
	}
	return e
}

// MustRegisterEnumValues registers an embedder's enum whose elements are named by their identifiers ids and hold the
// values values, one per element in the same order (Undefined for none), as RegisterEnumOf does; it panics on a
// refusal. It is what a kavun_gen.go generated from a //kavun:enum directive with values= calls.
func MustRegisterEnumValues(name string, values []Value, ids ...string) *Enum {
	elems, err := valuesDecls(name, values, ids)
	if err != nil {
		panic(enumHostError("MustRegisterEnumValues", err))
	}
	e, err := registerEmbedderEnum("MustRegisterEnumValues", name, elems)
	if err != nil {
		panic(err)
	}
	return e
}

// mustRegisterBuiltinEnum registers one of Kavun's own enums (core's kavun_gen.go): no extension, no values.
func mustRegisterBuiltinEnum(name string, ids ...string) *Enum {
	e, err := registerEnum(name, identifierDecls(ids, nil))
	if err != nil {
		panic(err)
	}
	return e
}

// mustRegisterBuiltinEnumValues registers one of Kavun's own enums whose elements hold the values values, one per
// element (core's kavun_gen.go, a //kavun:enum with values=): no extension.
func mustRegisterBuiltinEnumValues(name string, values []Value, ids ...string) *Enum {
	elems, err := valuesDecls(name, values, ids)
	if err != nil {
		panic(err)
	}
	e, err := registerEnum(name, elems)
	if err != nil {
		panic(err)
	}
	return e
}

// The registration path of a builtin module's enums (internal/builtinenum, which embedders cannot import): a module's
// package declares them (`fin.timing` in stdlib/fin) and its generated init registers them as Kavun's own.
func init() {
	builtinenum.Register = func(name string, names ...string) any {
		checkBuiltinModuleEnumName(name)
		return mustRegisterBuiltinEnum(name, names...)
	}
	builtinenum.RegisterValues = func(name string, values any, ids ...string) any {
		checkBuiltinModuleEnumName(name)
		vs, ok := values.([]Value)
		if !ok {
			panic(fmt.Sprintf("enum %q: the values are a %T, not a []core.Value", name, values))
		}
		return mustRegisterBuiltinEnumValues(name, vs, ids...)
	}
}

// checkBuiltinModuleEnumName panics unless name is a builtin module's enum's, `module.own` with module a builtin
// module (builtinenum's registration path).
func checkBuiltinModuleEnumName(name string) {
	module, _, dotted := strings.Cut(name, ".")
	if !dotted || !value.IsBuiltinModuleName(module) {
		panic(fmt.Sprintf("enum %q: a builtin module's enum is named after its builtin module", name))
	}
}

// registerEnum checks and registers an enum declared in Go, keeping a frozen deep copy of each element's value.
func registerEnum(name string, elems []EnumElementDecl) (*Enum, error) {
	if registry.Sealed() {
		return nil, sealedError("registerEnum") // Kavun's own, at init: never sealed by then
	}
	if err := checkTypeName(value.Enum, name); err != nil {
		return nil, fmt.Errorf("enum %q: %w", name, err)
	}
	if _, ok := registeredEnums[name]; ok {
		return nil, fmt.Errorf("enum %q: the name is a registered enum's already: an enum is registered once", name)
	}
	module, own, dotted := strings.Cut(name, ".")
	if dotted {
		if err := checkModuleEnumName(name, module, own); err != nil {
			return nil, err
		}
	}
	// a builtin function's or a module's name hides the enum in every script (a builtin is a global symbol, a module
	// is named so by import): refused, as a module or builtin registered after the enum refuses its name
	if name == "type" { // the type statement's word: `type.a` would start a type statement
		return nil, fmt.Errorf("enum %q: the name is the type statement's word", name)
	}
	if IsBuiltinFunction(name) {
		return nil, fmt.Errorf("enum %q: the name is a builtin function's, which would hide the enum", name)
	}
	if _, ok := moduleByName[name]; ok {
		return nil, fmt.Errorf("enum %q: the name is a module's", name)
	}
	if !dotted { // after the module check, which names the cause first; in name order, so the message is one
		for _, other := range slices.Sorted(maps.Keys(registeredEnums)) {
			if m, _, ok := strings.Cut(other, "."); ok && m == name {
				return nil, fmt.Errorf("enum %q: the name is the module part of enum %s, which would hide it", name, other)
			}
		}
	}
	if _, ok := typeNames[name]; ok {
		return nil, fmt.Errorf("enum %q: the name is a type's already", name)
	}
	if len(elems) == 0 || len(elems) > MaxEnumElements {
		return nil, fmt.Errorf("enum %q: %d elements (an enum has 1 to %d)", name, len(elems), MaxEnumElements)
	}
	seen := make(map[string]bool, len(elems))
	named := make(map[string]string, len(elems)) // name → the identifier of the element it names
	decls := make([]EnumElementDecl, len(elems))
	for i, d := range elems {
		n := d.Identifier
		switch {
		case n == "_" || !writableTypeName(n) || strings.Contains(n, "."):
			return nil, fmt.Errorf("enum %q: element %q is no element name (a lowercase snake_case identifier, not _)", name, n)
		case seen[n]:
			return nil, fmt.Errorf("enum %q: element %q is declared twice", name, n)
		}
		seen[n] = true
		text := d.Name
		if text == "" {
			text = n
		}
		if other, dup := named[text]; dup {
			return nil, fmt.Errorf("enum %q: elements %s and %s are both named %q (a name names one element)", name, other, n, text)
		}
		named[text] = n
		v, err := registeredEnumValue(name, n, d.Value)
		if err != nil {
			return nil, err
		}
		decls[i] = EnumElementDecl{Identifier: n, Name: d.Name, Value: v}
	}
	e := NewEnumOf(name, Loc{}, nil, decls)
	e.registered = true
	enumRegistrations++
	e.serial = enumRegistrations
	registeredEnums[name] = e
	typeNames[name] = TypeIDsOf(value.Enum)
	return e, nil
}

// registeredEnumValue answers the value v of the element id of the registered enum name as the enum keeps it: a deep
// copy (NewEnumOf freezes it, and the caller's own value must stay as it is), refusing what is no constant data —
// the values a script enum's element may hold (undefined, a bool, a number, text, a date, a time, an array or a
// record of such values).
func registeredEnumValue(name, id string, v Value) (Value, error) {
	if v.Type == value.Undefined {
		return Undefined, nil
	}
	if bad, ok := nonConstantPart(v, 0); ok {
		return Undefined, fmt.Errorf("enum %q: element %s: a value is constant data (undefined, a bool, a number, text, a date, a time, an array or a record of such values), not a %s", name, id, bad)
	}
	c, err := v.Copy(nil, true)
	if err != nil {
		return Undefined, fmt.Errorf("enum %q: element %s: %w", name, id, err)
	}
	return c, nil
}

// nonConstantPart answers the type name of the first part of v that is no constant data (registeredEnumValue), false
// when every part is; depth is v's nesting level — a value nested past MaxNestingDepth (one holding itself
// included) is refused as such.
func nonConstantPart(v Value, depth int) (string, bool) {
	if (v.Type == value.Array || v.Type == value.Record) && depth >= MaxNestingDepth {
		return "value nested deeper than " + strconv.Itoa(MaxNestingDepth) + " levels", true
	}
	switch v.Type {
	case value.Undefined, value.Bool, value.Int, value.Float, value.Decimal, value.String, value.Rune, value.Byte,
		value.Runes, value.Bytes, value.Date, value.Time:
		return "", false
	case value.Array:
		for _, x := range (*Array)(v.Ptr).Elements {
			if bad, ok := nonConstantPart(x, depth+1); ok {
				return bad, true
			}
		}
		return "", false
	case value.Record:
		for _, k := range slices.Sorted(maps.Keys((*Record)(v.Ptr).Elements)) {
			if bad, ok := nonConstantPart((*Record)(v.Ptr).Elements[k], depth+1); ok {
				return bad, true
			}
		}
		return "", false
	}
	return DeclaredTypeName(v), true
}

// checkModuleEnumName reports why the dotted enum name, `module.own`, cannot be registered: a module's enum is
// named by its module's name and its own, one dot, and is reached in a script through the module (`m.own.x`), so
// module must be able to name a module — no builtin type, function or other enum holds it —, neither part is a
// builtin type's name or reserved, and a module of that name that is registered already must not export own (a function or constant of the name would hide the enum;
// ModuleBuilder.Register refuses the export in turn, whichever registers first).
func checkModuleEnumName(name, module, own string) error {
	switch {
	case strings.Contains(own, "."):
		return fmt.Errorf("enum %q: a module's enum is named module.name, one dot", name)
	case value.IsBuiltinTypeName(module) || registeredEnums[module] != nil:
		return fmt.Errorf("enum %q: %q is a type's name, not a module's", name, module)
	case IsBuiltinFunction(module):
		return fmt.Errorf("enum %q: %q is a builtin function's name, not a module's", name, module)
	}
	// the parts are held to what kavun-gen holds a //kavun:enum to: no builtin type's name, nothing reserved (the
	// keywords are refused by the name's pattern)
	for _, part := range []string{module, own} {
		if value.IsBuiltinTypeName(part) || reservedTypeNames[part] || part == "type" {
			return fmt.Errorf("enum %q: %q is a builtin type's name or reserved: an enum takes a name of its own", name, part)
		}
	}
	if def, ok := moduleByName[module]; ok && def.HasMember(own) {
		return fmt.Errorf("enum %q: module %s exports %q already", name, module, own)
	}
	return nil
}

// ModuleEnums answers the registered enums of the module named module — those named `module.x` — sorted by name:
// the enums a script reaches through the module (`m.x.element`).
func ModuleEnums(module string) []*Enum {
	var out []*Enum
	for _, name := range slices.Sorted(maps.Keys(registeredEnums)) {
		if m, _, ok := strings.Cut(name, "."); ok && m == module {
			out = append(out, registeredEnums[name])
		}
	}
	return out
}

// enumRegistrations counts the enums registered in this process (Enum.serial).
var enumRegistrations int

// LookupEnum answers the registered enum named name (RegisterEnum, or one of Kavun's own), false when none is.
func LookupEnum(name string) (*Enum, bool) {
	e, ok := registeredEnums[name]
	return e, ok
}

// RegisteredEnums answers every registered enum, sorted by name.
func RegisteredEnums() []*Enum {
	out := make([]*Enum, 0, len(registeredEnums))
	for _, name := range slices.Sorted(maps.Keys(registeredEnums)) {
		out = append(out, registeredEnums[name])
	}
	return out
}

// IsRegistered reports whether the enum is declared in Go (RegisterEnum): named globally and carried in bytecode by
// reference.
func (e *Enum) IsRegistered() bool { return e.registered }

// IsBuiltin reports whether the enum is one of Kavun's own (rounding, calendar.month, fin.day_count …), not a
// script's or an embedder's: each has a parse function (`parse_rounding`, `calendar.parse_month`).
func (e *Enum) IsBuiltin() bool { return e.registered && !e.embedder }

// resolveRegistered answers the registered descriptor a decoded pool entry refers to (GobDecode's placeholder),
// refusing a name this process has not registered and elements that differ from the registered ones: an element is
// loaded by its position, so the two lists must agree.
func resolveRegistered(e *Enum) (*Enum, error) {
	reg, ok := registeredEnums[e.name]
	if !ok {
		return nil, fmt.Errorf("%w %q: this application registers none of that name", ErrUnknownEnum, e.name)
	}
	if !slices.Equal(reg.ids, e.ids) {
		return nil, fmt.Errorf("%w %q: its elements are %s here, %s in the bytecode", ErrUnknownEnum, e.name,
			strings.Join(reg.ids, ", "), strings.Join(e.ids, ", "))
	}
	return reg, nil
}

// EnumParser is the lenient reader of a builtin enum's elements from text: the body of its parse function
// (`calendar.parse_month(s[, default])`, `parse_rounding`). It normalises — lower-cases ASCII letters, then removes
// space (and tab), `_`, `-`, `/` and `.` — the text it reads, per call, and its candidates, once when it is built: each
// element's identifier, every text field of the element's value (a record's string fields: `short`, `long`,
// `market`) and the aliases its builder gives. No two elements share a normalised candidate (NewEnumParser refuses
// the table), so a text reads as one element or none. The exact inverse of string(e) is the enum's conversion,
// `T(s)`; a parse function is the lenient form.
type EnumParser struct {
	fn       string            // the parse function's name, as a script calls it: "calendar.parse_month"
	enum     *Enum             // the enum it reads
	dflt     TypeSet           // the default's declared type: the enum, or undefined (`T ?default`)
	index    map[string]int    // normalised candidate → the element's position
	nearOnes []string          // the identifiers normalised, compared with the normalised text by the miss's hint
	idOf     map[string]string // normalised identifier → the identifier, which the hint offers
}

// NewEnumParser builds the parse function named fn of the enum e, with the extra candidates aliases (by element
// identifier; nil for none). It refuses an alias of an identifier e does not declare, a candidate that normalises to
// nothing, and two elements that share a normalised candidate. The first parser built over one of Kavun's builtin
// enums is that enum's parse function, fn its name as a script calls it: the conversion `T(s)` hints it for text it
// reads. Build it at init.
func NewEnumParser(fn string, e *Enum, aliases map[string][]string) (*EnumParser, error) {
	p := &EnumParser{fn: fn, enum: e, index: map[string]int{}, idOf: map[string]string{}}
	ts, err := NewTypeSet(true, e.name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", fn, err)
	}
	p.dflt = ts
	add := func(i int, c string) error {
		k := normaliseEnumText(c)
		if k == "" {
			return fmt.Errorf("%s: candidate %q of %s.%s normalises to nothing", fn, c, e.name, e.ids[i])
		}
		if j, dup := p.index[k]; dup && j != i {
			return fmt.Errorf("%s: candidate %q reads as both %s.%s and %s.%s", fn, c, e.name, e.ids[j], e.name, e.ids[i])
		}
		p.index[k] = i
		return nil
	}
	for i := range e.ids {
		if err := add(i, e.ids[i]); err != nil {
			return nil, err
		}
		k := normaliseEnumText(e.ids[i])
		p.nearOnes, p.idOf[k] = append(p.nearOnes, k), e.ids[i]
		if r, ok := e.values[i].Ptr, e.values[i].Type == value.Record; ok && r != nil {
			fields := (*Record)(r).Elements
			for _, k := range slices.Sorted(maps.Keys(fields)) {
				if f := fields[k]; f.Type == value.String {
					if err := add(i, *(*string)(f.Ptr)); err != nil {
						return nil, err
					}
				}
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(aliases)) {
		i, ok := e.index[id]
		if !ok {
			return nil, fmt.Errorf("%s: aliases of %q, which %s does not declare", fn, id, e.name)
		}
		for _, a := range aliases[id] {
			if err := add(i, a); err != nil {
				return nil, err
			}
		}
	}
	if e.registered && !e.embedder && e.parser == nil {
		e.parser = p
	}
	return p, nil
}

// callSpelling is the call of the parse function on the text s as a script can write it anywhere: a module's function
// through its import (`import("calendar").parse_month("Sep")`), a builtin by its name (`parse_rounding("up")`).
func (p *EnumParser) callSpelling(s string) string {
	call := p.fn
	if module, name, ok := strings.Cut(p.fn, "."); ok {
		call = "import(" + strconv.Quote(module) + ")." + name
	}
	return call + "(" + strconv.Quote(s) + ")"
}

// MustEnumParser is NewEnumParser that panics on a refusal: for a parse function's table, built once.
func MustEnumParser(fn string, e *Enum, aliases map[string][]string) *EnumParser {
	p, err := NewEnumParser(fn, e, aliases)
	if err != nil {
		panic(err)
	}
	return p
}

// normaliseEnumText is the parse functions' normal form of text: ASCII letters lower-cased, space (and tab), `_`, `-`,
// `/` and `.` removed; every other symbol kept as it is.
func normaliseEnumText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '_' || c == '-' || c == '/' || c == '.':
			continue
		case 'A' <= c && c <= 'Z':
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	return b.String()
}

// Lookup answers the element the text s reads as, false when it reads as none.
func (p *EnumParser) Lookup(s string) (Value, bool) {
	i, ok := p.Position(s)
	if !ok {
		return Undefined, false
	}
	return p.enum.elems[i], true
}

// Position answers the position in the enum of the element the text s reads as, false when it reads as none.
func (p *EnumParser) Position(s string) (int, bool) {
	i, ok := p.index[normaliseEnumText(s)]
	return i, ok
}

// Call is the parse function, declared `func(string s[, T ?default]) T ?value`: the element s reads as; on a miss
// the default when one is passed (undefined included), else a conversion error, hinted with the identifiers close to
// s. s is text (TextArg); the default, an element of the enum or undefined, is checked whether s reads or not.
//
// PURE by contract.
func (p *EnumParser) Call(args []Value) (Value, error) {
	var s string
	args, err := withDefault(args, 1, func(a Value) (Value, error) {
		return p.dflt.Store(a, StoreSite{Form: StoreArgument, Func: p.fn, Name: "default"})
	}, func() (err error) {
		s, err = TextArg(p.fn, "s", args[0])
		return err
	})
	if err != nil {
		return Undefined, err
	}
	if v, ok := p.Lookup(s); ok {
		return v, nil
	}
	if len(args) == 2 {
		return args[1], nil
	}
	e := errs.NewConversionError(DeclaredTypeName(args[0]), p.enum.name, fmt.Sprintf("(%s) %s reads as no element", p.fn, RenderCapped(NewStringValue(s), MaxMessageLen)))
	if hint.Quotable(s) {
		if near := hint.DidYouMeanQuoted(normaliseEnumText(s), p.nearOnes, func(k string) string { return NewStringValue(p.idOf[k]).String() }); near != "" {
			e.Hint = func() string { return near }
		}
	}
	return Undefined, e
}
