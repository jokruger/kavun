package core

import (
	"fmt"
	"maps"
	"math/bits"
	"slices"
	"strings"

	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
)

// TypeIDSet is a set of type ids: what one type name stands for (`function` is four ids, `module` every module's).
type TypeIDSet [4]uint64

// TypeIDsOf answers the set of the given ids.
func TypeIDsOf(ids ...uint8) TypeIDSet {
	var s TypeIDSet
	for _, t := range ids {
		s.Add(t)
	}
	return s
}

// Has reports whether t is in the set.
func (s TypeIDSet) Has(t uint8) bool { return s[t>>6]&(1<<(t&63)) != 0 }

// Add puts t in the set.
func (s *TypeIDSet) Add(t uint8) { s[t>>6] |= 1 << (t & 63) }

// Remove takes t out of the set.
func (s *TypeIDSet) Remove(t uint8) { s[t>>6] &^= 1 << (t & 63) }

// IDs answers the ids of the set, ascending.
func (s TypeIDSet) IDs() []uint8 {
	var ids []uint8
	for w, word := range s {
		for word != 0 {
			b := bits.TrailingZeros64(word)
			ids = append(ids, uint8(w*64+b))
			word &^= 1 << b
		}
	}
	return ids
}

// first answers the lowest id of the set; false when it is empty.
func (s TypeIDSet) first() (uint8, bool) {
	for w, word := range s {
		if word != 0 {
			return uint8(w*64 + bits.TrailingZeros64(word)), true
		}
	}
	return 0, false
}

// The type-name registry: the one static name each type is declared under (a type position names a type by it),
// distinct from the per-value Name hook, which renders a value (`immutable-array`, `<compiled-function:f/2>`).
//
// The builtin names are spelled as type_name answers them; `function` is the one builtin name shared by several ids
// (its four kinds), and `module` stands for every registered module type (ModuleBuilder.Register adds each).
// `undefined` is registered — the compiler decides its one legal use. `any` is no type: it is a word of the
// compiler, and no type may take it. A module-owned type is registered under its full name (`fin.year_fraction`)
// by ModuleBuilder.Type, a host type by SetValueType; each refuses an empty name, a builtin's name, a reserved
// name and a name another type holds.

// moduleTypeName is the type name of every module value.
const moduleTypeName = "module"

// builtinTypeNames are the builtin types a declaration names, with their ids.
var builtinTypeNames = map[string][]uint8{
	undefinedTypeName: {value.Undefined},
	boolTypeName:      {value.Bool},
	intTypeName:       {value.Int},
	floatTypeName:     {value.Float},
	decimalTypeName:   {value.Decimal},
	byteTypeName:      {value.Byte},
	runeTypeName:      {value.Rune},
	stringTypeName:    {value.String},
	runesTypeName:     {value.Runes},
	bytesTypeName:     {value.Bytes},
	arrayTypeName:     {value.Array},
	dictTypeName:      {value.Dict},
	recordTypeName:    {value.Record},
	intRangeTypeName:  {value.IntRange},
	dateTypeName:      {value.Date},
	timeTypeName:      {value.Time},
	uuidTypeName:      {value.UUID},
	errorTypeName:     {value.Error},
	"function":        {value.CompiledFunction, value.BuiltinFunction, value.BuiltinClosure, value.BoundMember},
	moduleTypeName:    nil, // every module's type id, added as the module registers
}

// reservedTypeNames are names no type may register although none is a type name of a declaration: the compiler's
// word `any`, the word `var` (the parser refuses it where a type is written: `var x` is no declaration), and the
// names builtin values render under that are no declared type — a frozen container's (`immutable-array` is an
// `array`), the iterators', the format spec's and the value pointer's.
var reservedTypeNames = map[string]bool{
	"any":                    true,
	"var":                    true,
	immutableArrayTypeName:   true,
	immutableDictTypeName:    true,
	immutableRecordTypeName:  true,
	immutableRunesTypeName:   true,
	immutableBytesTypeName:   true,
	arrayIteratorTypeName:    true,
	dictIteratorTypeName:     true,
	intRangeIteratorTypeName: true,
	bytesIteratorTypeName:    true,
	runesIteratorTypeName:    true,
	formatSpecTypeName:       true,
	valuePtrTypeName:         true,
}

var typeNames, staticTypeNames = initTypeNames()

func initTypeNames() (map[string]TypeIDSet, *[256]string) {
	names := make(map[string]TypeIDSet, len(builtinTypeNames))
	var static [256]string
	for name, ids := range builtinTypeNames {
		names[name] = TypeIDsOf(ids...)
		for _, t := range ids {
			static[t] = name
		}
	}
	return names, &static
}

// LookupTypeName answers the type ids registered under name: one id for most names, four for `function`, every
// registered module's for `module`. `any` is no registered name.
func LookupTypeName(name string) (TypeIDSet, bool) {
	ids, ok := typeNames[name]
	return ids, ok
}

// StaticTypeName answers the name type id t is registered under, "" for a type with none (an iterator, an unused id).
func StaticTypeName(t uint8) string {
	return staticTypeNames[t]
}

// TypeNames answers every registered type name, sorted. For hints: the candidates of an unknown type name.
func TypeNames() []string {
	return slices.Sorted(maps.Keys(typeNames))
}

// checkTypeName reports why type t cannot be registered under name: no name, a builtin's or a reserved name, or a
// name another type holds — or a name a declaration cannot write (writableTypeName). t registering again under its
// own name is no conflict.
func checkTypeName(t uint8, name string) error {
	if name == "" {
		return fmt.Errorf("a type needs a name")
	}
	if _, ok := builtinTypeNames[name]; ok {
		return fmt.Errorf("%q is a builtin type's name", name)
	}
	if reservedTypeNames[name] {
		return fmt.Errorf("%q is a reserved name", name)
	}
	if !writableTypeName(name) {
		return fmt.Errorf("%q is no type name a declaration can write: dot-separated lowercase snake_case identifiers ([a-z_][a-z0-9_]*), no keyword", name)
	}
	if ids, ok := typeNames[name]; ok && ids != TypeIDsOf(t) {
		other, _ := ids.first()
		return fmt.Errorf("name %q is already type %d", name, other)
	}
	return nil
}

// writableTypeName reports whether name can be written in type position: one or more identifiers joined by ".",
// each lowercase ASCII snake_case ([a-z_][a-z0-9_]*, the rule kavun-gen holds native names to) and no keyword.
func writableTypeName(name string) bool {
	for seg := range strings.SplitSeq(name, ".") {
		if seg == "" || token.Lookup(seg) != tokens.Ident {
			return false
		}
		for i, c := range seg {
			if !(c >= 'a' && c <= 'z' || c == '_' || i > 0 && c >= '0' && c <= '9') {
				return false
			}
		}
	}
	return true
}

// bindTypeName registers type t under name (checkTypeName has accepted it), dropping the name t held before.
func bindTypeName(t uint8, name string) {
	unbindTypeName(t)
	typeNames[name] = TypeIDsOf(t)
	staticTypeNames[t] = name
}

// unbindTypeName drops the name type t is registered under: its own name, or t from `module`.
func unbindTypeName(t uint8) {
	name := staticTypeNames[t]
	if name == "" {
		return
	}
	staticTypeNames[t] = ""
	if name == moduleTypeName {
		ids := typeNames[moduleTypeName]
		ids.Remove(t)
		typeNames[moduleTypeName] = ids
		return
	}
	delete(typeNames, name)
}

// bindModuleType registers the module type t under `module`.
func bindModuleType(t uint8) {
	unbindTypeName(t)
	ids := typeNames[moduleTypeName]
	ids.Add(t)
	typeNames[moduleTypeName] = ids
	staticTypeNames[t] = moduleTypeName
}
