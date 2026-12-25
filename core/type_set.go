package core

import (
	"fmt"
	"slices"
	"strings"
	"unsafe"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/text"
)

// TypeSet is a declared type — of a parameter, a result, a variable: the types it lists, in declared order
// (TypeMember); Soft, the `?` on the declared name, which also accepts undefined; Any, no contract — every value,
// undefined included, nothing converted. A slot without a declaration is never checked and has no TypeSet.
//
// The zero TypeSet (no member, not Any) is no declared type: NewTypeSet never answers it, and a Store into it that
// finds nothing to store answers a fatal internal error — a defect of whatever built it.
type TypeSet struct {
	Members []TypeMember
	Soft    bool
	Any     bool
}

// TypeMember is one type a TypeSet lists: the ids its name stands for (`function` is four), or — for `module` —
// every module type, read from the module registry when a value is stored, so a module registered after the set
// was built is a member too, or — for a script enum — the enum by identity: its ids are the kind's, {value.Enum},
// and a value is of the member's type when it is an element of that very enum (EnumTypeMember). The name `enum`
// itself (a native's declaration: an element's copy() answers an `enum`) is the member of the kind: every enum's
// elements.
type TypeMember struct {
	IDs    TypeIDSet
	Module bool

	// EnumIndex is the enum member's type as bytecode carries it: its Static.Enums index, set when the check is added
	// to the static pool (TypeSet.WithEnumIndexes); Static.LinkEnums points enum at that entry after a decode.
	EnumIndex int32
	enum      *Enum // the enum member's type; nil for every other member (gob never carries it)
}

// EnumTypeMember answers the type member of the script enum e: its elements, and nothing else.
func EnumTypeMember(e *Enum) TypeMember {
	return TypeMember{IDs: TypeIDsOf(value.Enum), enum: e}
}

// Enum answers the member's script enum, nil when the member is no enum.
func (m TypeMember) Enum() *Enum {
	return m.enum
}

// Has reports whether a value of type t can be of the member's type: for an enum member, whether t is the kind of
// every enum (which elements of it are, holds answers).
func (m TypeMember) Has(t uint8) bool {
	return m.IDs.Has(t) || m.Module && isModuleType(t)
}

// holds reports whether v is of the member's type: its type is listed, and an enum member's value is an element
// of that enum.
func (m TypeMember) holds(v Value) bool {
	if m.enum != nil {
		return v.Type == value.Enum && v.Ptr == unsafe.Pointer(m.enum) && v.Data != enumTypeOrdinal
	}
	return m.Has(v.Type)
}

// String answers the member's type name.
func (m TypeMember) String() string {
	if m.Module {
		return moduleTypeName
	}
	if m.enum != nil {
		return m.enum.name
	}
	if t, ok := m.IDs.first(); ok && StaticTypeName(t) != "" {
		return StaticTypeName(t)
	}
	return "<none>"
}

// NewTypeSet answers the type set of the type names written (`int`, `string`, `fin.year_fraction`, …), in their
// order, soft for a `?` name. A name listed again is dropped — the list keeps each type's first place (`b | a | b`
// is `b | a`), which stores exactly as the longer list would, since a later duplicate is never chosen: a type alias's
// types are expanded into the list before the duplicates are dropped (`n | int` with `type n = int | float`), while
// the compiler refuses a name written twice in one type expression before it gets here. `any` alone is the set with
// no contract. The refusals — no name, an unknown name, `any` with another name — are plain Go errors for the caller
// (the compiler) to report in its own terms; no script ever sees one.
func NewTypeSet(soft bool, names ...string) (TypeSet, error) {
	if len(names) == 0 {
		return TypeSet{}, fmt.Errorf("a type set needs a type name")
	}
	s := TypeSet{Soft: soft}
	for _, name := range names {
		if name == "any" {
			if len(names) > 1 {
				return TypeSet{}, fmt.Errorf("any is not combinable with another type")
			}
			s.Any = true
			return s, nil
		}
		var m TypeMember
		if e, ok := registeredEnums[name]; ok {
			m = EnumTypeMember(e) // a registered enum: its elements, by identity
		} else if name == moduleTypeName {
			m.Module = true
		} else {
			ids, ok := LookupTypeName(name)
			if !ok {
				return TypeSet{}, fmt.Errorf("unknown type name %q", name)
			}
			m.IDs = ids
		}
		if !slices.Contains(s.Members, m) {
			s.Members = append(s.Members, m)
		}
	}
	return s, nil
}

// NewTypeSetOf answers the type set of members already resolved — the compiler's, where a name stands for a script
// enum (EnumTypeMember) — in their order, soft for a `?` name; a member listed again is dropped, as NewTypeSet drops a
// name listed again. No member is refused, and there is no `any` among them: that is NewTypeSet's.
func NewTypeSetOf(soft bool, members ...TypeMember) TypeSet {
	s := TypeSet{Soft: soft}
	for _, m := range members {
		if !slices.ContainsFunc(s.Members, func(o TypeMember) bool { return o.IDs == m.IDs && o.Module == m.Module && o.enum == m.enum }) {
			s.Members = append(s.Members, m)
		}
	}
	return s
}

// WithEnumIndexes answers the set with each enum member's EnumIndex set to index(its enum) — the static pool's
// index of the enum, for the bytecode — on a copy of the members; the set itself is not changed.
func (s TypeSet) WithEnumIndexes(index func(*Enum) int) TypeSet {
	if !slices.ContainsFunc(s.Members, func(m TypeMember) bool { return m.enum != nil }) {
		return s
	}
	s.Members = slices.Clone(s.Members)
	for i := range s.Members {
		if s.Members[i].enum != nil {
			s.Members[i].EnumIndex = int32(index(s.Members[i].enum))
		}
	}
	return s
}

// String renders the declared type as a message names it: its members' registered names joined by " | " in
// declared order (`int | string`), `any` for no contract. The `?` is not shown: it belongs to the name, and a soft
// slot never refuses undefined, so a refusal is always about a value.
func (s TypeSet) String() string {
	if s.Any {
		return "any"
	}
	names := make([]string, len(s.Members))
	for i, m := range s.Members {
		names[i] = m.String()
	}
	return strings.Join(names, " | ")
}

// AcceptsType reports whether a value of type t can be stored — as is or converted — before any per-value check (a
// range): the outcome of Store for every value of t except a refused range. undefined is accepted by a soft set,
// by Any and by a set listing `undefined`.
func (s TypeSet) AcceptsType(t uint8) bool {
	if s.Any {
		return true
	}
	for _, m := range s.Members {
		if m.Has(t) {
			return true
		}
	}
	if t == value.Undefined {
		return s.Soft
	}
	for _, m := range s.Members {
		if _, ok := memberWidening(m, t); ok {
			return true
		}
	}
	return false
}

// StoreForm is what a store writes: a variable, an argument into a parameter, or a function's result. It chooses
// the refusal's kind and message (NewStoreError builds them).
type StoreForm uint8

const (
	StoreVariable StoreForm = iota // (n) expects type int, got string — invalid_type
	StoreArgument                  // (pad) argument width expects type int, got string — invalid_argument_type
	StoreResult                    // (pad) result expects type string, got int — invalid_type
)

// StoreSite names a store for its refusal: the form, the function (argument and result forms) and the slot's name
// — the variable, the parameter, a named result ("" for an unnamed one).
type StoreSite struct {
	Form StoreForm
	Func string
	Name string
}

// Store answers what the slot holds after storing v, or the refusal. One rule for every declared slot:
//
//  1. exact — a value whose type is listed is stored as is;
//  2. undefined — stored as is by a soft set (`?`), refused otherwise (no widening accepts it);
//  3. declared order — otherwise the first listed type that accepts v's TYPE (storeWidenings) takes it, converted:
//     a new value. Its per-value check (a range) then raises invalid_value; it never falls through to a later
//     member, so `300` into `byte | float` raises on byte's range;
//  4. refused — invalid_type, or invalid_argument_type for an argument (NewStoreError).
//
// Any stores every value as is. PURE by contract. Uncharged: StoreCharged is the form a run's store calls.
func (s TypeSet) Store(v Value, at StoreSite) (Value, error) {
	return s.StoreCharged(nil, v, at)
}

// StoreCharged is Store with the converted value — a widening into a text type makes a copy of v's text — charged to
// vm before it is made (nil: no charge); a non-nil error may be the fatal memory_limit.
func (s TypeSet) StoreCharged(vm VM, v Value, at StoreSite) (Value, error) {
	if s.Any {
		return v, nil
	}
	for _, m := range s.Members {
		if m.holds(v) {
			return v, nil
		}
	}
	if len(s.Members) == 0 {
		return Undefined, errs.NewInternalError("(type check) a type set with no type")
	}
	if v.Type == value.Undefined {
		if s.Soft {
			return v, nil
		}
		return Undefined, NewStoreError(at, s, v)
	}
	for _, m := range s.Members {
		if target, ok := memberWidening(m, v.Type); ok {
			if err := chargeWidening(vm, at, target, v); err != nil {
				return Undefined, err
			}
			return widenValue(target, v, at)
		}
	}
	return Undefined, NewStoreError(at, s, v)
}

// NewStoreError is the refusal of v's type by a declared slot — the one place its message forms are built:
//
//	variable      (n) expects type int, got string                invalid_type
//	argument      (pad) argument width expects type int, got string   invalid_argument_type
//	result        (pad) result expects type string, got int        invalid_type
//	named result  (divmod) result q expects type int, got string    invalid_type
//	list result   (f) result 2 expects type string, got int         invalid_type (an unnamed result's 1-based position)
//
// The declared type is rendered by TypeSet.String, the value's type by its static name — as a declaration writes it
// (`bytes` for a frozen bytes, `function` for every kind of function); a type with none by the name its value reports.
//
// The hint is the explicit conversion into a declared type, as the parameter readers advise it (storeHint): given
// only where the converted value stores.
//
// An element of an enum that has the name of an enum the set lists is another type all the same: both sides then
// name where their enum is declared, `expects type status (declared at q.kvn:2:6), got status (declared at
// q.kvn:5:7)`.
func NewStoreError(at StoreSite, s TypeSet, v Value) *errs.Error {
	var e *errs.Error
	if ev, ok := EnumOf(v); ok && s.listsEnumNamed(ev.name) {
		names := make([]string, len(s.Members))
		for i, m := range s.Members {
			names[i] = m.String()
			if m.enum != nil && m.enum.name == ev.name {
				names[i] = m.enum.qualifiedName()
			}
		}
		e = storeTypeError(at, strings.Join(names, " | "), ev.qualifiedName())
	} else {
		e = StoreTypeError(at, s, DeclaredTypeName(v))
	}
	e.Hint = storeHint(s, v)
	return e
}

// listsEnumNamed reports whether the set lists a script enum named name.
func (s TypeSet) listsEnumNamed(name string) bool {
	return slices.ContainsFunc(s.Members, func(m TypeMember) bool { return m.enum != nil && m.enum.name == name })
}

// StoreTypeError is the refusal, with no hint, of a value whose type is spelled got (as a declaration writes it —
// `int | undefined` for a source that may have no value) by the slot declared s at the store at: NewStoreError's
// message forms, for the compiler, which refuses a store by the types it knows without the value.
func StoreTypeError(at StoreSite, s TypeSet, got string) *errs.Error {
	return storeTypeError(at, s.String(), got)
}

// EnumStoreRefused reports whether the slot declared s can never hold a value of the source type src the compiler
// knows: src lists the elements of enums only (and undefined when soft), and s lists none of those enums, nor the
// kind every enum is of (a native's `enum`). An undefined source the slot takes leaves it to run time.
func EnumStoreRefused(s, src TypeSet) bool {
	if s.Any || src.Any || len(src.Members) == 0 || src.Soft && s.Soft {
		return false
	}
	for _, m := range src.Members {
		if m.enum == nil {
			return false
		}
		if slices.ContainsFunc(s.Members, func(x TypeMember) bool { return x.enum == m.enum || x.enum == nil && x.IDs.Has(value.Enum) }) {
			return false
		}
	}
	return true
}

// EnumStoreError is the refusal of a source of the enum type src by the slot declared s (EnumStoreRefused): an enum
// of the other side's name but another declaration is named with where each is declared, as NewStoreError names it;
// a source that may have no value is spelled `T | undefined`. A slot that takes text is hinted with the element's
// name, the source expression as written (source, the compiler's spelling of it as a receiver) with .string()
// (enumNameSpelled: `string s = status.pending` → status.pending.string(); the run-time store, which cannot see
// the source, asks to add .string() to the element) — not for a source that may have no value, whose name there is none.
func EnumStoreError(at StoreSite, s, src TypeSet, source string) *errs.Error {
	e := enumStoreError(at, s, src)
	if !src.Soft && slices.ContainsFunc(s.Members, func(m TypeMember) bool {
		return m.IDs.Has(value.String) || m.IDs.Has(value.Runes) || m.IDs.Has(value.Bytes)
	}) {
		e.Hint = enumNameSpelled(source + ".string()")
	}
	return e
}

// enumStoreError is EnumStoreError's refusal, without its hint.
func enumStoreError(at StoreSite, s, src TypeSet) *errs.Error {
	soft := src.Soft
	src.Soft = false
	expected, got := s.String(), src.String()
	if s.collides(src) || src.collides(s) {
		plain := s
		plain.Soft = false
		expected, got = EqualTypeNames(plain, src)
	}
	if soft {
		got += " | undefined"
	}
	return storeTypeError(at, expected, got)
}

// collides reports whether s lists an enum that o lists another enum of the same name beside.
func (s TypeSet) collides(o TypeSet) bool {
	return slices.ContainsFunc(s.Members, func(m TypeMember) bool {
		return m.enum != nil && slices.ContainsFunc(o.Members, func(x TypeMember) bool { return x.enum != nil && x.enum != m.enum && x.enum.name == m.enum.name })
	})
}

// storeTypeError is StoreTypeError with the declared type spelled expected.
func storeTypeError(at StoreSite, expected, got string) *errs.Error {
	switch at.Form {
	case StoreArgument:
		return errs.NewParameterTypeError(at.Func, at.Name, expected, got)
	case StoreResult:
		slot := "result"
		if at.Name != "" {
			slot += " " + at.Name
		}
		return errs.NewInvalidTypeError(at.Func, slot, expected, got)
	}
	return errs.NewInvalidTypeError(at.Name, "", expected, got)
}

// storeHint is the hint of v refused by s: the explicit conversion the parameter reader of the first listed type
// that has one for v advises (intParamHint, floatParamHint, decimalParamHint, dateParamHint, timeParamHint,
// textParamHint) — each given only where the conversion keeps v's value, so the converted value is of that type and
// stores as is; nil when no listed type has one (undefined has none).
//
// PURE by contract.
func storeHint(s TypeSet, v Value) func() string {
	for _, m := range s.Members {
		var h func() string
		switch {
		case m.IDs.Has(value.Int):
			h = intParamHint(v)
		case m.IDs.Has(value.Float):
			h = floatParamHint(v)
		case m.IDs.Has(value.Decimal):
			h = decimalParamHint(v)
		case m.IDs.Has(value.Date):
			h = dateParamHint(v)
		case m.IDs.Has(value.Time):
			h = timeParamHint(v)
		case m.IDs.Has(value.String), m.IDs.Has(value.Runes), m.IDs.Has(value.Bytes):
			h = textParamHint(v)
		}
		if h != nil {
			return h
		}
	}
	return nil
}

// storeRangeError is the refusal of a value of an accepted type whose value the declared type cannot hold
// (invalid_value): the store's prefix — `(b)`, `(pad) argument width`, `(pad) result`, `(divmod) result q` — then
// detail, e.g. `(b) byte value out of range [0, 255]: 300`.
func storeRangeError(at StoreSite, detail string) *errs.Error {
	var prefix string
	switch at.Form {
	case StoreArgument:
		prefix = fmt.Sprintf("(%s) argument %s ", at.Func, at.Name)
	case StoreResult:
		prefix = fmt.Sprintf("(%s) result ", at.Func)
		if at.Name != "" {
			prefix += at.Name + " "
		}
	default:
		prefix = fmt.Sprintf("(%s) ", at.Name)
	}
	return errs.NewInvalidValueError(prefix + detail)
}

// storeWidenings is the widening table — the one place it is written: for each declared type, the other types it
// accepts, converted (widenValue). Every type not listed accepts only itself. The parameter readers
// (arg_readers.go) agree with it, pinned by a test that walks every cell through both.
var storeWidenings = [...]struct {
	target uint8
	from   TypeIDSet
}{
	{value.Int, TypeIDsOf(value.Byte, value.Bool)},
	{value.Float, TypeIDsOf(value.Int, value.Byte, value.Bool)},
	{value.Decimal, TypeIDsOf(value.Int, value.Byte, value.Bool)},
	{value.String, TypeIDsOf(value.Runes, value.Bytes, value.Rune, value.Byte)},
	{value.Runes, TypeIDsOf(value.String, value.Bytes, value.Rune, value.Byte)},
	{value.Bytes, TypeIDsOf(value.String, value.Runes, value.Rune, value.Byte)},
	{value.Byte, TypeIDsOf(value.Int, value.Rune, value.Bool)},
	{value.Rune, TypeIDsOf(value.Int, value.Byte)},
}

// WideningCell is one cell of the widening table: a declared type To accepts a value of type From, converted.
type WideningCell struct{ To, From uint8 }

// WideningCells answers every cell of the widening table, in table order, for the readings held to it by tests (the
// parameter readers; the explicit conversions T(x) / x.T(), which give the value the T slot stores).
func WideningCells() []WideningCell {
	var cells []WideningCell
	for _, w := range storeWidenings {
		for t := 0; t < 256; t++ {
			if w.from.Has(uint8(t)) {
				cells = append(cells, WideningCell{To: w.target, From: uint8(t)})
			}
		}
	}
	return cells
}

// memberWidening answers the type of member m that accepts a value of type t through the widening table.
func memberWidening(m TypeMember, t uint8) (uint8, bool) {
	for _, w := range storeWidenings {
		if m.IDs.Has(w.target) && w.from.Has(t) {
			return w.target, true
		}
	}
	return 0, false
}

// widenValue converts v — of a type the widening table lets target accept — into a new value of target, or
// raises the target's per-value check: a float from an int past 2^53, a byte from an int outside [0, 255] or a rune
// with no octet, a rune from an int outside the rune domain. Numbers convert by value (a bool is 0 / 1, a byte its
// number); a byte and a rune convert into each other by their text, as the conversions and the element stores do
// (a byte 128…255 is its octet escape, a rune is a byte when ASCII or an escape); text by its text, each result its
// own copy.
func widenValue(target uint8, v Value, at StoreSite) (Value, error) {
	switch target {
	case value.Int:
		return IntValue(int64(v.Data)), nil // a byte's value, a bool's 0 / 1
	case value.Float:
		n := int64(v.Data)
		if v.Type == value.Int && (n < -maxExactFloatInt || n > maxExactFloatInt) {
			return Undefined, storeRangeError(at, floatRangeDetail(n))
		}
		return FloatValue(float64(n)), nil
	case value.Decimal:
		return NewDecimalValue(dec128.FromInt64(int64(v.Data))), nil
	case value.Byte:
		if v.Type == value.Rune {
			r := rune(v.Data)
			switch {
			case text.IsEscapeRune(r):
				return ByteValue(text.EscapeRuneOctet(r)), nil
			case r <= 0x7F:
				return ByteValue(byte(r)), nil
			}
			return Undefined, storeRangeError(at, runeOctetDetail(v))
		}
		n := int64(v.Data)
		if n < 0 || n > 255 {
			return Undefined, storeRangeError(at, byteRangeDetail(n))
		}
		return ByteValue(byte(n)), nil
	case value.Rune:
		if v.Type == value.Byte {
			return RuneValue(text.OctetRune(byte(v.Data))), nil
		}
		n := int64(v.Data)
		if !text.IntInRuneDomain(n) {
			return Undefined, storeRangeError(at, runeRangeDetail(n))
		}
		return RuneValue(rune(n)), nil
	}
	s, _ := v.AsString() // the text family, a rune and a byte: their text
	switch target {
	case value.String:
		return NewStringValue(s), nil
	case value.Runes:
		return NewRunesValue(text.DecodeText(s), false), nil
	default: // value.Bytes
		return NewBytesValue([]byte(s), false), nil
	}
}

// chargeWidening charges to vm, before widenValue makes it, the text value a widening into the text type target
// makes from v (a number's or a rune's widening is a scalar: nothing): v's text, when it is not already a string,
// and the new value. The operation is named as the store site's form names it.
func chargeWidening(vm VM, at StoreSite, target uint8, v Value) error {
	if vm == nil || (target != value.String && target != value.Runes && target != value.Bytes) {
		return nil
	}
	octets := 4 // a rune's or a byte's text
	switch v.Type {
	case value.String:
		octets = len(*(*string)(v.Ptr))
	case value.Bytes:
		octets = len((*Bytes)(v.Ptr).Elements)
	case value.Runes:
		octets = textEncodedLen((*Runes)(v.Ptr).Elements)
	}
	var n int64
	if v.Type != value.String {
		n = StringFootprint(octets) // v's text, read first
	}
	switch target {
	case value.String:
		n += StringHeaderSize
	case value.Runes:
		n += RunesFootprint(octets) // a symbol per octet at most
	default:
		n += BytesFootprint(octets)
	}
	return Charge(vm, "store", n)
}

// runeOctetDetail is the refusal of a rune that stands for no octet — neither ASCII nor an octet escape — stored
// into a byte, worded as the conversion's.
func runeOctetDetail(r Value) string {
	return fmt.Sprintf("cannot convert rune to byte: %s is neither ASCII nor an octet escape", r.String())
}

// TypeCheck is a store check as the bytecode holds it (core.Static.TypeChecks, the CheckType instruction's Op3): the
// declared type of a typed variable and the site its refusal names. The compiler emits one before every store into
// a typed variable; an undeclared variable has none.
type TypeCheck struct {
	Set  TypeSet
	Site StoreSite
}

// Check answers what the slot holds after storing v (TypeSet.Store). PURE by contract. Uncharged: CheckCharged is
// the form a run's store calls.
func (c *TypeCheck) Check(v Value) (Value, error) {
	return c.Set.Store(v, c.Site)
}

// CheckCharged is Check with a converted value charged to vm before it is made (TypeSet.StoreCharged).
func (c *TypeCheck) CheckCharged(vm VM, v Value) (Value, error) {
	return c.Set.StoreCharged(vm, v, c.Site)
}

// CheckElements answers the array a typed rest holds: each element of xs stored into the set (TypeSet.Store), the
// first refusal raised. xs itself when every element is stored as is, else a new array of the stored values. A part
// that is no array is refused: a typed rest takes the elements of an array (restPartError). PURE by contract.
// Uncharged: CheckElementsCharged is the form a run's store calls.
func (c *TypeCheck) CheckElements(xs Value) (Value, error) {
	return c.CheckElementsCharged(nil, xs)
}

// CheckElementsCharged is CheckElements with the new array and every converted element charged to vm before each
// is made.
func (c *TypeCheck) CheckElementsCharged(vm VM, xs Value) (Value, error) {
	if xs.Type != value.Array {
		return Undefined, restPartError(c.Site, xs)
	}
	elems := (*Array)(xs.Ptr).Elements
	var out []Value
	for i, e := range elems {
		s, err := c.Set.StoreCharged(vm, e, c.Site)
		if err != nil {
			return Undefined, err
		}
		if out == nil && (s.Type != e.Type || s.Data != e.Data || s.Ptr != e.Ptr) {
			if err := Charge(vm, "store", ArrayFootprint(len(elems))); err != nil {
				return Undefined, err
			}
			out = make([]Value, len(elems))
			copy(out, elems[:i])
		}
		if out != nil {
			out[i] = s
		}
	}
	if out == nil {
		return xs, nil
	}
	return NewArrayValue(out, false), nil
}

// restPartError is the refusal of a typed rest whose part is no array — the rest of a string, bytes or runes value
// (in its own type) or of a dict or a record (by name): `(tail) a typed rest takes the elements of an array, got
// string`.
func restPartError(at StoreSite, v Value) *errs.Error {
	return errs.NewTypedRestError(at.Name, DeclaredTypeName(v))
}

// DeclaredTypeName is v's type as a declaration writes it — the "got" side of every refusal of a declared slot and
// of a parameter reader: the static name (`bytes` for a frozen bytes, `function` for every kind of function), or,
// for a type with none, the name its value reports. An enum element's type is its enum's name (`status`), as its
// declaration writes it.
func DeclaredTypeName(v Value) string {
	if e, ok := EnumOf(v); ok {
		return e.name
	}
	if got := StaticTypeName(v.Type); got != "" {
		return got
	}
	return v.TypeName()
}

// The equality relation between the builtin types, as their Equal hooks answer `==`: a value of type a can be equal
// to a value of type b when the two share a class — the numbers (bool, byte, rune, int, float, decimal: a bool is 0
// or 1, a byte and a rune their code), the text (string, runes, bytes, and a rune or a byte as its one-symbol text),
// the maps (dict and record, by their entries) — or are the same type. Every other pair never is: text is never
// equal to a number or a bool, an array only to an array, a date only to a date, an element of an enum only to an
// element of the same enum. A type the relation does not list (a function, a module, an iterator, a module-owned or
// a host type) is unknown to it. TestEqualTypesMatchesRuntime pins the relation against the hooks, pair by pair.
const (
	eqSelf   uint8 = 1 << iota // equal to its own type only
	eqNumber                   // the numbers
	eqText                     // the text
	eqMap                      // dict and record
)

// equalClasses is each listed type's classes (0: not listed).
var equalClasses = func() (c [256]uint8) {
	for _, t := range []uint8{value.Undefined, value.Array, value.IntRange, value.Date, value.Time, value.UUID, value.Regex, value.Error, value.Enum} {
		c[t] = eqSelf
	}
	for _, t := range []uint8{value.Bool, value.Int, value.Float, value.Decimal} {
		c[t] = eqNumber
	}
	for _, t := range []uint8{value.String, value.Runes, value.Bytes} {
		c[t] = eqText
	}
	c[value.Byte], c[value.Rune] = eqNumber|eqText, eqNumber|eqText
	c[value.Dict], c[value.Record] = eqMap, eqMap
	return c
}()

// EqualTypes reports whether a value of type a can be equal to a value of type b under `==` (can), and whether the
// relation knows the pair (known): both types are listed. An unknown pair answers can — nothing is proved.
func EqualTypes(a, b uint8) (can, known bool) {
	ca, cb := equalClasses[a], equalClasses[b]
	if ca == 0 || cb == 0 {
		return true, false
	}
	return a == b || ca&cb&^eqSelf != 0, true
}

// CanEqual reports whether a value s holds can be equal to a value o holds under `==`, the sets being what the
// compiler knows of two operands (a soft set may also hold undefined): false only when EqualTypes proves no member
// of one ever equal to a member of the other — two enum members by identity, `enum` (every enum's elements) beside
// any enum. Any, a set with no member, a module and every type the relation does not list answer true.
func (s TypeSet) CanEqual(o TypeSet) bool {
	if s.Any || o.Any || len(s.Members) == 0 || len(o.Members) == 0 || s.Soft && o.Soft {
		return true
	}
	for _, a := range s.equalMembers() {
		for _, b := range o.equalMembers() {
			if membersRelated(a, b, EqualTypes) {
				return true
			}
		}
	}
	return false
}

// equalMembers is the set's members, with undefined for a soft set.
func (s TypeSet) equalMembers() []TypeMember {
	if !s.Soft {
		return s.Members
	}
	return append(slices.Clip(s.Members), TypeMember{IDs: TypeIDsOf(value.Undefined)})
}

// membersRelated reports whether related — EqualTypes or OrderTypes — holds for a type of member a and one of member
// b, two enums by identity (CanEqual, CanOrder).
func membersRelated(a, b TypeMember, related func(a, b uint8) (can, known bool)) bool {
	if a.Module || b.Module {
		return true
	}
	if a.enum != nil && b.enum != nil {
		return a.enum == b.enum
	}
	for _, ta := range a.IDs.IDs() {
		for _, tb := range b.IDs.IDs() {
			if can, _ := related(ta, tb); can {
				return true
			}
		}
	}
	return false
}

// The order relation between the builtin types, as their BinaryOp hooks answer `<` `<=` `>` `>=` (the four accept the
// same pairs): a value of type a is ordered with a value of type b when the two share a class — the numbers (bool,
// byte, rune, int, float, decimal), the text (string, runes, bytes; not a rune or a byte, which order as numbers) —
// or are the same type of those that order with themselves only (date, time, uuid, an enum by identity). ordNone is
// a listed type with no order at all. The hooks decide at run time and never read this table;
// TestOrderTypesMatchesRuntime holds the two together, pair by pair.
const (
	ordNone   uint8 = 1 << iota // no order
	ordSelf                     // ordered with its own type only
	ordNumber                   // the numbers
	ordText                     // the text
)

// orderClasses is each listed type's class (0: not listed).
var orderClasses = func() (c [256]uint8) {
	for _, t := range []uint8{value.Undefined, value.Array, value.IntRange, value.Regex, value.Error, value.Dict, value.Record} {
		c[t] = ordNone
	}
	for _, t := range []uint8{value.Date, value.Time, value.UUID, value.Enum} {
		c[t] = ordSelf
	}
	for _, t := range []uint8{value.Bool, value.Byte, value.Rune, value.Int, value.Float, value.Decimal} {
		c[t] = ordNumber
	}
	for _, t := range []uint8{value.String, value.Runes, value.Bytes} {
		c[t] = ordText
	}
	return c
}()

// OrderTypes reports whether a value of type a is ordered with a value of type b under `<` `<=` `>` `>=` (can), and
// whether the relation knows the pair (known): both types are listed. An unknown pair answers can — nothing is proved.
func OrderTypes(a, b uint8) (can, known bool) {
	ca, cb := orderClasses[a], orderClasses[b]
	if ca == 0 || cb == 0 {
		return true, false
	}
	if ca == ordSelf {
		return a == b, true
	}
	return ca == cb && ca != ordNone, true
}

// CanOrder reports whether a value s holds can be ordered with a value o holds, the sets being what the compiler
// knows of two operands: false only when OrderTypes proves that no member of one is ordered with a member of the
// other — two enum members by identity, `enum` beside any enum. undefined has no order, so whether a set is soft
// takes no part. Any, a set with no member, a module and every type the relation does not list answer true.
func (s TypeSet) CanOrder(o TypeSet) bool {
	if s.Any || o.Any || len(s.Members) == 0 || len(o.Members) == 0 {
		return true
	}
	for _, a := range s.Members {
		for _, b := range o.Members {
			if membersRelated(a, b, OrderTypes) {
				return true
			}
		}
	}
	return false
}

// EqualTypeNames answers the two sets as a refusal of `==` or of an order operator between them names them: TypeSet.String, with
// ` (may be undefined)` for a soft set that does not list undefined (`int | undefined` is no type a script writes),
// and an enum that has the name of a different enum on the other side named with where it is declared
// (`status (declared at q.kvn:2:6)`).
func EqualTypeNames(s, o TypeSet) (string, string) {
	return s.equalName(o), o.equalName(s)
}

// equalName is s named beside o (EqualTypeNames).
func (s TypeSet) equalName(o TypeSet) string {
	if s.Any {
		return "any"
	}
	names := make([]string, 0, len(s.Members)+1)
	for _, m := range s.Members {
		name := m.String()
		if m.enum != nil && slices.ContainsFunc(o.Members, func(x TypeMember) bool { return x.enum != nil && x.enum != m.enum && x.enum.name == m.enum.name }) {
			name = m.enum.qualifiedName()
		}
		names = append(names, name)
	}
	name := strings.Join(names, " | ")
	if s.Soft && !slices.ContainsFunc(s.Members, func(m TypeMember) bool { return m.IDs == TypeIDsOf(value.Undefined) }) {
		name += " (may be undefined)"
	}
	return name
}

// Holds reports whether v is of a type the set lists, exactly — the type test `x is T`: no conversion, no widening
// (`true is int`, `1 is float`, `byte(1) is int` are false), an enum member by identity, `function` its four kinds,
// `module` every module, a host type by its id. undefined is held by a set listing `undefined` (a test writes it as a
// type: `x is int | undefined`) or by a soft set; Any holds every value. PURE by contract.
func (s TypeSet) Holds(v Value) bool {
	if s.Any {
		return true
	}
	for _, m := range s.Members {
		if m.holds(v) {
			return true
		}
	}
	return v.Type == value.Undefined && s.Soft
}

// CanHold reports whether a value o holds — the set being what the compiler knows of a type test's operand (a soft
// set may also hold undefined) — can be of a type s lists (Holds): false only when no member of o is a type s lists —
// an enum member by identity, beside the kind `enum` of every enum's elements. Any, a set with no member and a module
// on either side answer true: nothing is proved.
func (s TypeSet) CanHold(o TypeSet) bool {
	if s.Any || o.Any || len(s.Members) == 0 || len(o.Members) == 0 {
		return true
	}
	for _, a := range o.equalMembers() {
		if a.IDs == TypeIDsOf(value.Undefined) && s.Soft {
			return true
		}
		for _, b := range s.Members {
			if membersOverlap(a, b) {
				return true
			}
		}
	}
	return false
}

// membersOverlap reports whether a value of member a can be of member b's type (CanHold).
func membersOverlap(a, b TypeMember) bool {
	if a.Module || b.Module {
		return true
	}
	if a.enum != nil && b.enum != nil {
		return a.enum == b.enum
	}
	for i := range a.IDs {
		if a.IDs[i]&b.IDs[i] != 0 {
			return true
		}
	}
	return false
}
