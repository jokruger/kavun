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

// Enum is a script enum type, `type status = enum { pending, shipped }`: its name and its elements' names in
// declaration order. An enum is its own type by identity — this descriptor: two declarations make two types, also
// with the same name and elements, and an element is `Value{Type: value.Enum, Data: its position, Ptr: the
// descriptor}`. The compiler makes one per declaration (a declaration in a function body too: one type per
// program, not per call); bytecode carries it in its static pool (Static.Enums), decoded once per decode, so the
// identity holds within one decoded program. An enum declared in Go (RegisterEnum, Kavun's own `rounding`) is one
// descriptor per process: bytecode carries it by reference, so its identity holds across decodes.
type Enum struct {
	name   string
	at     Loc // where the enum is declared (its name): what tells two enums of one name apart in a refusal
	names  []string
	index  map[string]int
	elems  []Value
	byName map[string]Value // the elements by name, for the namespace's iterator

	// registered marks an enum declared in Go (RegisterEnum): one descriptor per process, named globally, carried in
	// bytecode by its name and resolved to that descriptor on decode (Static.LinkEnums).
	registered bool
	embedder   bool // registered by an embedder (RegisterEnum), not by Kavun: an extension (HasExtensions)
	serial     int  // the registration's number in this process: what names one of two host enums of one name
}

// NewEnum answers a new enum type named name with the elements names, in declaration order, declared nowhere in
// particular (a host's or a test's enum); NewEnumAt is the compiler's.
func NewEnum(name string, names []string) *Enum {
	return NewEnumAt(name, Loc{}, names)
}

// NewEnumAt answers a new enum type named name, declared at at, with the elements names, in declaration order. The
// compiler has checked the declaration: names are distinct identifiers, at least one and at most MaxEnumElements.
func NewEnumAt(name string, at Loc, names []string) *Enum {
	e := &Enum{name: name, at: at, names: slices.Clone(names), index: make(map[string]int, len(names))}
	e.elems = make([]Value, len(names))
	e.byName = make(map[string]Value, len(names))
	for i, n := range e.names {
		e.index[n] = i
		e.elems[i] = Value{Type: value.Enum, Immutable: true, Data: uint64(i), Ptr: unsafe.Pointer(e)}
		e.byName[n] = e.elems[i]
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
		// a host may unregister an enum and register the name again: the two are told apart by registration
		return fmt.Sprintf("%s (registered by the host, #%d)", e.name, e.serial)
	case !e.at.IsValid():
		return e.name
	}
	return e.name + " (declared at " + e.at.String() + ")"
}

// Len answers the count of the enum's elements.
func (e *Enum) Len() int { return len(e.names) }

// Names answers the elements' names in declaration order (a copy).
func (e *Enum) Names() []string { return slices.Clone(e.names) }

// Element answers the element at position i (0 ≤ i < Len()).
func (e *Enum) Element(i int) Value { return e.elems[i] }

// Elements answers the elements in declaration order (a copy).
func (e *Enum) Elements() []Value { return slices.Clone(e.elems) }

// Lookup answers the element named name, false when the enum has none of that name (the name exactly: case counts).
func (e *Enum) Lookup(name string) (Value, bool) {
	i, ok := e.index[name]
	if !ok {
		return Undefined, false
	}
	return e.elems[i], true
}

// TypeValue answers the enum's namespace value: what the compiled forms of the enum's name read at run time —
// `x in status` (Contains) and `for name, e in status` (Iterator). It is no value of the language: the compiler
// refuses the enum's name anywhere else, so a script never holds it.
func (e *Enum) TypeValue() Value {
	return Value{Type: value.Enum, Immutable: true, Data: enumTypeOrdinal, Ptr: unsafe.Pointer(e)}
}

// Convert is `status(x)`: the element whose name is exactly the text x (a string, runes, bytes, a rune or a byte),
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
	if v, ok := e.Lookup(s); ok {
		return v, nil
	}
	err := errs.NewConversionError(DeclaredTypeName(x), e.name, "no element named "+strconv.Quote(s))
	if e.registered && !e.embedder {
		if conv := builtinConvertHints[e.name]; conv != nil {
			if h := conv(s); h != "" {
				err.Hint = func() string { return h }
				return Undefined, err
			}
		}
	}
	if near := hint.DidYouMean(s, e.names); near != "" && hint.Quotable(s) {
		err.Hint = func() string { return near } // the element names are declared, never data
	}
	return Undefined, err
}

// enumGob is an enum as the static pool carries it. A registered enum is carried by reference: its name and its
// element names, which the decode resolves to the one registered descriptor (Static.LinkEnums) and checks.
type enumGob struct {
	Name       string
	At         Loc
	Names      []string
	Registered bool
}

// GobEncode writes a static pool entry as its name, its declaration's location and its element names — and, for a
// registered enum, the mark that it is one.
func (e *Enum) GobEncode() ([]byte, error) {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(enumGob{Name: e.name, At: e.at, Names: e.names, Registered: e.registered}); err != nil {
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
	if g.Name == "" || len(g.Names) < 1 || len(g.Names) > MaxEnumElements {
		return fmt.Errorf("enum %q: %d elements", g.Name, len(g.Names))
	}
	if g.Registered {
		*e = Enum{name: g.Name, names: g.Names, registered: true}
		return nil
	}
	*e = *NewEnumAt(g.Name, g.At, g.Names)
	// the elements point at the descriptor NewEnum built: point them at e, the pool's own
	for i := range e.elems {
		e.elems[i].Ptr = unsafe.Pointer(e)
		e.byName[e.names[i]] = e.elems[i]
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
// of the builtin functions and members (a dict key is `string | enum`); a script never writes it — it names the
// enum it declares.
//
// A builtin enum — Kavun's [`rounding`](kavun:type/rounding), one the host registers — is declared once per
// process and named globally, with no declaration in the script; it is the same kind and answers everything this
// page says ([Builtin enums](kavun:doc/language#builtin-enums)).
//
// The elements are identifiers, separated by commas; a trailing comma and line breaks are allowed. An enum has at
// least one element and at most 65536, each named once, `_` never. An element is immutable and has no zero value:
// a variable that may have no element is declared `status ?s`.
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
// ## The enum's name
//
// The enum's name is no value: it is written only in these forms, each compiled from the declaration.
//
// | form | result |
// | --- | --- |
// | `status.pending` | the element; a name the enum does not declare is a compile error |
// | `status(x)` | the element whose name is exactly the text `x` (`x` an element of `status`: itself); anything else raises `conversion` |
// | `for name, e in status { … }`, `for name in status { … }` | the names and elements in declaration order |
// | `len(status)` | the count of elements |
// | `x in status` | whether the text `x` names an element |
// | `keys(status)`, `values(status)` | the names, the elements, in declaration order |
//
// ```go
// type status = enum { pending, shipped, delivered }
// status("shipped")              // => status.shipped
// status(u"pending")             // => status.pending
// status("Shipped")              // Error: conversion
// status(1)                      // Error: conversion
// len(status)                    // => 3
// "pending" in status            // => true
// "lost" in status               // => false
// keys(status)                   // => ["pending", "shipped", "delivered"]
// values(status)                 // => [status.pending, status.shipped, status.delivered]
// ```
//
// Anywhere else — `x := status`, `f(status)`, `status[0]`, `status = …` — the name is a compile error.
//
// ## Operators
//
// | expression | result | meaning |
// | --- | --- | --- |
// | `e1 == e2` / `e1 != e2` | `bool` | the same element of the same enum |
// | `e == x` / `e != x` | `bool` | `false` / `true` against any other value: another enum's element, the element's name, a number; a compile error where the declared types prove it |
// | `e1 < e2` (`<=` `>` `>=`) | `bool` | declaration order, within one enum |
// | `e < x`, `x < e` (`x` not of `e`'s enum) | raises | no common order |
// | `e + x`, `x + e`, `e - x`, `e * x`, … | raises | an element is no number and no text (`string(e)` is its name) |
// | `-e`, `+e`, `^e` | raises | |
// | `!e`, `if e`, `e && x`, `e \|\| x` | raises | an element is neither true nor false: compare it (`e == status.pending`), or, for an untyped or `?` slot, test presence with `e != undefined` |
// | `x in e` | raises | an element is no container |
// | `e in d` (`d` a dict or a record) | `bool` | whether `d` has the key named by the element: `d.contains(e)` |
//
// ```go
// type status = enum { pending, shipped, delivered }
// type color = enum { pending, red }
// status.pending < status.delivered     // => true
// e := status.pending
// e == color.pending                    // => false
// e == "pending"                        // => false
// status.pending < color.red            // Error: invalid_binary_operator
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
// `status ?s` may hold none). An untyped value (`e := status.pending`) is compared at run time, as above.
//
// ## Text and keys
//
// An element's text is its name — `string(e)`, an f-string `{e}`, `format(e)`, `e.format(spec)` (the string
// specs, `T` the enum's name), `join`, `json.encode` and `io.print` — and never anything implicit: no operator, no
// declared `string` slot converts it.
//
// An element is a key of a dict or a record wherever a key is read, and the key it is is its name: `d[e]`,
// `d[e] = x`, `e in d`, a key list, a subset access, every key parameter of a member or a builtin (`contains`,
// `count`, `keep`, `remove`, `get`, `pick`, `remove(d, k)`, …, declared `string | enum`), the keys a `group_by` /
// `count_by` function answers and `dict(pairs)`. The map holds the name, so its keys come back as strings.
//
// ```go
// type status = enum { pending, shipped }
// f"{status.shipped}"            // => "shipped"
// f"{status.shipped:>9}"         // => "  shipped"
// f"{status.shipped:T}"          // => "status"
// d := dict()
// d[status.pending] = 1
// d["pending"]                   // => 1
// keys(d)                        // => ["pending"]
// status.pending in d            // => true
// d.contains(status.shipped)     // => false
// [status.pending, status.shipped].join("/")   // => "pending/shipped"
// ```
//
// The binary value codec refuses every element — of a script's enum, a builtin one or a host's — as it refuses a
// function: an element's position in its enum is internal, so stored bytes never depend on it, and an enum crosses
// the boundary as text, its name. Encode `string(e)` and convert it back with `status(name)`.
//
// The members are the universal ones only: `string`, `format`, `array`, `copy`, `freeze` and `is_true`.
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
// as a Go string; `core.EnumOf(v)` answers the enum type (its name, its elements).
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
	Contains:     enumTypeContains,     // PURE by contract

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

// enumTypeString renders an element as the source writes it, `status.pending`; the namespace as its name.
// PURE by contract
func enumTypeString(v Value) string {
	if v.Ptr == nil || v.Data == enumTypeOrdinal {
		return enumName(v)
	}
	e := (*Enum)(v.Ptr)
	return e.name + "." + e.names[v.Data]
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
	return text.AppendJSONString(nil, elementName(v)), nil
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
		e.Hint = func() string { return "convert explicitly: string(…)" }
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
func enumTypeBinaryOp(v Value, other Value, op token.Token, reflected bool) (Value, error) {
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
	return ValueTypes[other.Type].BinaryOp(other, v, op, true)
}

// enumTypeIterator is the namespace's for-in: the names and elements in declaration order (a map iterator: the
// one-variable form binds the name).
// PURE by contract (constructs fresh iterator)
func enumTypeIterator(v Value) (Value, error) {
	if !IsEnumTypeValue(v) {
		return Undefined, errs.NewNotIterableError(v.TypeName())
	}
	e := (*Enum)(v.Ptr)
	return Value{Type: value.DictIterator, Ptr: unsafe.Pointer(&DictIterator{Elements: e.byName, Keys: e.names, i: -1})}, nil
}

// enumTypeContains is `x in status` on the namespace: whether the text x names an element. An element is refused —
// whether a value is of the enum is a type test, not a name test — and so is any value that is no text. An element
// is no container: `x in e` raises.
// PURE by contract
func enumTypeContains(v Value, x Value) (bool, error) {
	if !IsEnumTypeValue(v) {
		return false, errs.NewInvalidBinaryOperatorError("in", x.TypeName(), v.TypeName())
	}
	e := (*Enum)(v.Ptr)
	switch x.Type {
	case value.String:
		_, ok := e.index[*(*string)(x.Ptr)]
		return ok, nil
	case value.Runes, value.Bytes, value.Rune, value.Byte:
		s, _ := x.AsString()
		_, ok := e.index[s]
		return ok, nil
	}
	err := errs.NewInvalidArgumentTypeError("in", "operand", "text (an element name)", x.TypeName())
	if x.Type == value.Enum && x.Ptr != nil && x.Data != enumTypeOrdinal {
		h := hint.Fit("test its name: string(e) in " + e.name)
		err.Hint = func() string { return h }
	}
	return false, err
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
			if _, ok := e.Lookup(s); ok {
				h := EnumElementHint(e, s)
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
// embedder's enum is an extension (HasExtensions): encoding and decoding bytecode then needs a host version. Call it
// at init, before any script compiles; a kavun_gen.go generated from a //kavun:enum directive does. The registry is
// not synchronized, as the type registry is not: it must not run while any script compiles, decodes or runs.
func RegisterEnum(name string, names ...string) (*Enum, error) {
	if module, _, dotted := strings.Cut(name, "."); dotted && value.IsBuiltinModuleName(module) {
		// a builtin module's enums are Kavun's (core or the module's package declares them, the module's page lists
		// them, internal/builtinenum registers a module's own): an embedder's enum
		// under it would read as the module's own, and whether it is depends on no registration order
		return nil, fmt.Errorf("enum %q: %q is a builtin module: an embedder's enum is named under its own module", name, module)
	}
	e, err := registerEnum(name, names)
	if err != nil {
		return nil, err
	}
	e.embedder = true
	return e, nil
}

// UnregisterEnum removes an embedder's enum (RegisterEnum) and its type name. For host teardown and test harnesses:
// bytecode naming it no longer decodes, and a script naming it no longer compiles. Kavun's own enums are refused.
// The registry is not synchronized, as the type registry is not: it must not run while any script compiles,
// decodes or runs (a compiled program keeps the descriptor; one compiled after a re-registration has another).
func UnregisterEnum(name string) error {
	e, ok := registeredEnums[name]
	if !ok {
		return errs.NewHostError(fmt.Sprintf("(UnregisterEnum) no enum named %q", name))
	}
	if !e.embedder {
		return errs.NewHostError(fmt.Sprintf("(UnregisterEnum) cannot unregister builtin enum %q", name))
	}
	delete(registeredEnums, name)
	delete(typeNames, name)
	return nil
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
	e, err := RegisterEnum(name, names...)
	if err != nil {
		panic(err)
	}
	return e
}

// mustRegisterBuiltinEnum registers one of Kavun's own enums (core's kavun_gen.go): no extension.
func mustRegisterBuiltinEnum(name string, names ...string) *Enum {
	e, err := registerEnum(name, names)
	if err != nil {
		panic(err)
	}
	return e
}

// The registration path of a builtin module's enums (internal/builtinenum, which embedders cannot import): a module's
// package declares them (`fin.timing` in stdlib/fin) and its generated init registers them as Kavun's own.
func init() {
	builtinenum.Register = func(name string, names ...string) any {
		module, _, dotted := strings.Cut(name, ".")
		if !dotted || !value.IsBuiltinModuleName(module) {
			panic(fmt.Sprintf("enum %q: a builtin module's enum is named after its builtin module", name))
		}
		return mustRegisterBuiltinEnum(name, names...)
	}
	builtinenum.SetConvertHint = func(name string, hint func(s string) string) {
		builtinConvertHints[name] = hint
	}
}

// builtinConvertHints are the conversion hints builtin modules set for their enums (builtinenum.SetConvertHint), by
// the enum's name: the advice of text that names no element when the module has a reader of its own for such text
// (`fin.day_count("ACT/360")` → `fin.parse_day_count`).
var builtinConvertHints = map[string]func(s string) string{}

// registerEnum checks and registers an enum declared in Go.
func registerEnum(name string, names []string) (*Enum, error) {
	if err := checkTypeName(value.Enum, name); err != nil {
		return nil, fmt.Errorf("enum %q: %w", name, err)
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
	if len(names) == 0 || len(names) > MaxEnumElements {
		return nil, fmt.Errorf("enum %q: %d elements (an enum has 1 to %d)", name, len(names), MaxEnumElements)
	}
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		switch {
		case n == "_" || !writableTypeName(n) || strings.Contains(n, "."):
			return nil, fmt.Errorf("enum %q: element %q is no element name (a lowercase snake_case identifier, not _)", name, n)
		case seen[n]:
			return nil, fmt.Errorf("enum %q: element %q is declared twice", name, n)
		}
		seen[n] = true
	}
	e := NewEnum(name, names)
	e.registered = true
	enumRegistrations++
	e.serial = enumRegistrations
	registeredEnums[name] = e
	typeNames[name] = TypeIDsOf(value.Enum)
	return e, nil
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

// resolveRegistered answers the registered descriptor a decoded pool entry refers to (GobDecode's placeholder),
// refusing a name this process has not registered and elements that differ from the registered ones: an element is
// loaded by its position, so the two lists must agree.
func resolveRegistered(e *Enum) (*Enum, error) {
	reg, ok := registeredEnums[e.name]
	if !ok {
		return nil, fmt.Errorf("%w %q: this application registers none of that name", ErrUnknownEnum, e.name)
	}
	if !slices.Equal(reg.names, e.names) {
		return nil, fmt.Errorf("%w %q: its elements are %s here, %s in the bytecode", ErrUnknownEnum, e.name,
			strings.Join(reg.names, ", "), strings.Join(e.names, ", "))
	}
	return reg, nil
}
