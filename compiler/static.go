package compiler

import (
	"encoding/binary"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"uuid"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
)

type StaticBuilder struct {
	static            core.Static
	primitives        map[core.Primitive]int
	decimals          map[string]int
	strings           map[string]int
	runes             map[string]int
	bytes             map[string]int
	times             map[string]int
	formatSpecs       map[string]int
	compiledFunctions map[string]int
	unpacks           map[string]int
	ranges            map[core.IntRange]int
	uuids             map[uuid.UUID]int
	regexes           map[string]int
	typeChecks        map[string]int
	enums             map[*core.Enum]int      // the pool index of each enum added
	enumDecls         map[core.Pos]*core.Enum // the enum of each declaration, by the position of its `type` word
}

func NewStaticBuilder() *StaticBuilder {
	s := core.Static{
		Primitives:        make([]core.Primitive, 0),
		Decimals:          make([]dec128.Dec128, 0),
		Strings:           make([]string, 0),
		Runes:             make([]core.Runes, 0),
		Bytes:             make([]core.Bytes, 0),
		Times:             make([]time.Time, 0),
		FormatSpecs:       make([]core.FormatSpec, 0),
		CompiledFunctions: make([]core.CompiledFunction, 0),
		Unpacks:           make([][]core.UnpackTarget, 0),
		Ranges:            make([]core.IntRange, 0),
		UUIDs:             make([]uuid.UUID, 0),
		Regexes:           make([]*core.Regex, 0),
	}

	return &StaticBuilder{
		static:            s,
		primitives:        make(map[core.Primitive]int),
		decimals:          make(map[string]int),
		strings:           make(map[string]int),
		runes:             make(map[string]int),
		bytes:             make(map[string]int),
		times:             make(map[string]int),
		formatSpecs:       make(map[string]int),
		compiledFunctions: make(map[string]int),
		unpacks:           make(map[string]int),
		ranges:            make(map[core.IntRange]int),
		uuids:             make(map[uuid.UUID]int),
		regexes:           make(map[string]int),
		typeChecks:        make(map[string]int),
		enums:             make(map[*core.Enum]int),
		enumDecls:         make(map[core.Pos]*core.Enum),
	}
}

func (b *StaticBuilder) Build() core.Static {
	s := core.Static{
		Primitives:        slices.Clip(b.static.Primitives),
		Decimals:          slices.Clip(b.static.Decimals),
		Strings:           slices.Clip(b.static.Strings),
		Runes:             slices.Clip(b.static.Runes),
		Bytes:             slices.Clip(b.static.Bytes),
		Times:             slices.Clip(b.static.Times),
		FormatSpecs:       slices.Clip(b.static.FormatSpecs),
		CompiledFunctions: slices.Clip(b.static.CompiledFunctions),
		Unpacks:           slices.Clip(b.static.Unpacks),
		Ranges:            slices.Clip(b.static.Ranges),
		UUIDs:             slices.Clip(b.static.UUIDs),
		Regexes:           slices.Clip(b.static.Regexes),
		TypeChecks:        slices.Clip(b.static.TypeChecks),
		Enums:             slices.Clip(b.static.Enums),
	}
	s.BuildStringLens()
	return s
}

func (b *StaticBuilder) AddPrimitive(v core.Value) int {
	if v.Type > value.LastPrimitiveType {
		panic(fmt.Errorf("unexpected non-primitive value type %v", v.Type))
	}
	p := core.Primitive{Type: v.Type, Data: v.Data}
	if i, ok := b.primitives[p]; ok {
		return i
	}
	i := len(b.static.Primitives)
	b.primitives[p] = i
	b.static.Primitives = append(b.static.Primitives, p)
	return i
}

func (b *StaticBuilder) AddDecimal(v dec128.Dec128) int {
	// Keyed on the SCALE-PRESERVING string: String() trims trailing zeros, which would collapse 1.5d and 1.50d
	// into one constant and let whichever literal the compiler saw first decide the scale for both.
	s := v.StringFixed()
	if i, ok := b.decimals[s]; ok {
		return i
	}
	i := len(b.static.Decimals)
	b.decimals[s] = i
	b.static.Decimals = append(b.static.Decimals, v)
	return i
}

func (b *StaticBuilder) AddString(v string) int {
	if i, ok := b.strings[v]; ok {
		return i
	}
	i := len(b.static.Strings)
	b.strings[v] = i
	b.static.Strings = append(b.static.Strings, v)
	return i
}

// AddRunes keys a literal by its runes, four octets each: string(runes) would turn every escape rune (a surrogate)
// into U+FFFD, and text.EncodeText would join escapes that spell a symbol, so either would hand one literal
// another's constant.
func (b *StaticBuilder) AddRunes(v core.Runes) int {
	s := runesKey(v.Elements)
	if i, ok := b.runes[s]; ok {
		return i
	}
	i := len(b.static.Runes)
	b.runes[s] = i
	b.static.Runes = append(b.static.Runes, v)
	return i
}

// runesKey spells rs losslessly as a map key: each rune as its four little-endian octets.
func runesKey(rs []rune) string {
	key := make([]byte, 0, 4*len(rs))
	for _, r := range rs {
		key = binary.LittleEndian.AppendUint32(key, uint32(r))
	}
	return string(key)
}

func (b *StaticBuilder) AddBytes(v core.Bytes) int {
	s := string(v.Elements)
	if i, ok := b.bytes[s]; ok {
		return i
	}
	i := len(b.static.Bytes)
	b.bytes[s] = i
	b.static.Bytes = append(b.static.Bytes, v)
	return i
}

func (b *StaticBuilder) AddTime(v time.Time) int {
	data, err := v.MarshalBinary()
	if err != nil {
		panic(fmt.Errorf("failed to encode static time: %w", err))
	}
	s := string(data)
	if i, ok := b.times[s]; ok {
		return i
	}
	i := len(b.static.Times)
	b.times[s] = i
	b.static.Times = append(b.static.Times, v)
	return i
}

func (b *StaticBuilder) AddFormatSpec(v core.FormatSpec) int {
	s := v.Text
	if i, ok := b.formatSpecs[s]; ok {
		return i
	}
	i := len(b.static.FormatSpecs)
	b.formatSpecs[s] = i
	b.static.FormatSpecs = append(b.static.FormatSpecs, v)
	return i
}

// AddUnpack adds the target list of a destructuring assignment; equal lists share one entry.
func (b *StaticBuilder) AddUnpack(v []core.UnpackTarget) int {
	var key strings.Builder
	for _, t := range v {
		fmt.Fprintf(&key, "%d %t %s\x00", t.Kind, t.Soft, t.Name)
	}
	s := key.String()
	if i, ok := b.unpacks[s]; ok {
		return i
	}
	i := len(b.static.Unpacks)
	b.unpacks[s] = i
	b.static.Unpacks = append(b.static.Unpacks, v)
	return i
}

func (b *StaticBuilder) AddRange(v core.IntRange) int {
	if i, ok := b.ranges[v]; ok {
		return i
	}
	i := len(b.static.Ranges)
	b.ranges[v] = i
	b.static.Ranges = append(b.static.Ranges, v)
	return i
}

func (b *StaticBuilder) AddUUID(v uuid.UUID) int {
	if i, ok := b.uuids[v]; ok {
		return i
	}
	i := len(b.static.UUIDs)
	b.uuids[v] = i
	b.static.UUIDs = append(b.static.UUIDs, v)
	return i
}

// AddRegex adds a regex constant, keyed on its source: equal sources share one entry. compiled is src as the parser
// compiled it, reused; nil compiles src here. A source that does not compile is refused.
func (b *StaticBuilder) AddRegex(src string, compiled *regexp.Regexp) (int, error) {
	if i, ok := b.regexes[src]; ok {
		return i, nil
	}
	var r *core.Regex
	if compiled != nil {
		r = core.StaticRegexOf(compiled)
	} else {
		var err error
		if r, err = core.NewStaticRegex(src); err != nil {
			return 0, err
		}
	}
	i := len(b.static.Regexes)
	b.regexes[src] = i
	b.static.Regexes = append(b.static.Regexes, r)
	return i, nil
}

// DeclareEnum answers the enum type of the declaration whose `type` word is at pos, making it the first time: one
// type per declaration, whichever compile of the program (a function's body, every lowering of the tree) asks. at
// is where its name is written (a refusal naming two enums of one name says where each is declared).
func (b *StaticBuilder) DeclareEnum(pos core.Pos, name string, at core.Loc, valueType *core.TypeSet, elems []core.EnumElementDecl) *core.Enum {
	if e, ok := b.enumDecls[pos]; ok {
		return e
	}
	e := core.NewEnumOf(name, at, valueType, elems)
	b.enumDecls[pos] = e
	return e
}

// EnumAt answers the enum type of the declaration whose `type` word is at pos (DeclareEnum), nil when none was made.
func (b *StaticBuilder) EnumAt(pos core.Pos) *core.Enum {
	return b.enumDecls[pos]
}

// AddEnum adds an enum type to the pool, once, with the enums its value type names.
func (b *StaticBuilder) AddEnum(e *core.Enum) int {
	if i, ok := b.enums[e]; ok {
		return i
	}
	i := len(b.static.Enums)
	b.enums[e] = i
	b.static.Enums = append(b.static.Enums, e)
	e.IndexValueType(b.AddEnum) // an enum its value type names travels in the pool too
	return i
}

// AddTypeCheck adds the store check of a typed variable; equal checks share one entry. An enum member's type is added
// to the pool, and the check holds its index (core.TypeSet.WithEnumIndexes).
func (b *StaticBuilder) AddTypeCheck(v core.TypeCheck) int {
	v.Set = v.Set.WithEnumIndexes(b.AddEnum)
	// the key names each member by identity, never by its name: two enums of one name are two types
	var sb strings.Builder
	for _, m := range v.Set.Members {
		fmt.Fprintf(&sb, "%v/%t/%t/%d ", m.IDs, m.Module, m.Enum() != nil, m.EnumIndex)
	}
	s := fmt.Sprintf("%s %t %t %d %q %q", sb.String(), v.Set.Soft, v.Set.Any, v.Site.Form, v.Site.Func, v.Site.Name)
	if i, ok := b.typeChecks[s]; ok {
		return i
	}
	i := len(b.static.TypeChecks)
	b.typeChecks[s] = i
	b.static.TypeChecks = append(b.static.TypeChecks, v)
	return i
}

func (b *StaticBuilder) AddCompiledFunction(v core.CompiledFunction) int {
	s := fmt.Sprintf("%v %v %d %d %d %d %v %d %q %q %d %d %q %q %v", v.Instructions, v.SourceMap, v.NumLocals, v.MaxStack, v.NumParameters, v.NumOptional, v.VarArgs, v.NamedResults,
		v.Info.Name, v.Info.Loc.File, v.Info.Loc.Line, v.Info.Loc.Column, v.Info.Sig.Template(), v.Info.Result, v.ParamChecks)
	if i, ok := b.compiledFunctions[s]; ok {
		return i
	}
	i := len(b.static.CompiledFunctions)
	b.compiledFunctions[s] = i
	b.static.CompiledFunctions = append(b.static.CompiledFunctions, v)
	return i
}
