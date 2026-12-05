package core_test

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jokruger/fin128/civil"

	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/member/members"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/binary"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/vm"
)

func TestValueMarkImmutableDeep(t *testing.T) {
	t.Run("scalar", func(t *testing.T) {
		v := core.IntValue(5)
		v.MarkImmutableDeep()
		require.True(t, v.Immutable)
	})

	t.Run("array with nested array", func(t *testing.T) {
		inner := core.NewArrayValue([]core.Value{core.IntValue(1), core.IntValue(2)}, false)
		outer := core.NewArrayValue([]core.Value{inner, core.IntValue(3)}, false)
		require.False(t, outer.Immutable)
		require.False(t, inner.Immutable)

		outer.MarkImmutableDeep()

		require.True(t, outer.Immutable)
		elems, ok := outer.AsArray()
		require.True(t, ok)
		require.True(t, elems[0].Immutable, "nested array element should have become immutable")
		require.True(t, elems[1].Immutable, "scalar element should have become immutable")

		nested, ok := elems[0].AsArray()
		require.True(t, ok)
		require.True(t, nested[0].Immutable, "doubly-nested element should have become immutable")
		require.True(t, nested[1].Immutable, "doubly-nested element should have become immutable")
	})

	t.Run("dict with nested record", func(t *testing.T) {
		rec := core.NewRecordValue(map[string]core.Value{"x": core.IntValue(1)}, false)
		d := core.NewDictValue(map[string]core.Value{"r": rec}, false)

		d.MarkImmutableDeep()

		require.True(t, d.Immutable)
		m, ok := d.AsDict()
		require.True(t, ok)
		require.True(t, m["r"].Immutable, "nested record should have become immutable")

		rm, ok := m["r"].AsDict()
		require.True(t, ok)
		require.True(t, rm["x"].Immutable, "record field should have become immutable")
	})

	t.Run("record with nested array", func(t *testing.T) {
		arr := core.NewArrayValue([]core.Value{core.IntValue(1), core.IntValue(2)}, false)
		rec := core.NewRecordValue(map[string]core.Value{"items": arr}, false)

		rec.MarkImmutableDeep()

		require.True(t, rec.Immutable)
		m, ok := rec.AsDict()
		require.True(t, ok)
		require.True(t, m["items"].Immutable, "nested array field should have become immutable")

		elems, ok := m["items"].AsArray()
		require.True(t, ok)
		require.True(t, elems[0].Immutable)
		require.True(t, elems[1].Immutable)
	})

	t.Run("error payload", func(t *testing.T) {
		payload := core.NewArrayValue([]core.Value{core.IntValue(1)}, false)
		e := core.NewErrorValue(payload, core.KindUser, errs.CategoryUser, false)
		require.False(t, payload.Immutable)

		e.MarkImmutableDeep()

		require.True(t, e.Immutable)
		got := (*core.Error)(e.Ptr)
		require.True(t, got.Payload.Immutable, "error payload should have become immutable")
		elems, ok := got.Payload.AsArray()
		require.True(t, ok)
		require.True(t, elems[0].Immutable, "element inside error payload should have become immutable")
	})

	t.Run("does not clone: source alias observes the flip", func(t *testing.T) {
		inner := core.NewArrayValue([]core.Value{core.IntValue(1)}, false)
		outer := core.NewArrayValue([]core.Value{inner}, false)

		outer.MarkImmutableDeep()

		// inner was captured by value above (a Value header, not a copy of the underlying array), but its Ptr
		// aliases the same backing Array as the element now stored inside outer — MarkImmutableDeep flips the
		// Immutable flag on the *slot* holding inner inside outer's Elements, not on inner's own local header, so
		// this only demonstrates no cloning happened to the shared backing array, not that the local `inner`
		// variable's header flips too (it can't: Immutable lives in the Value struct itself, not behind Ptr).
		elems, ok := outer.AsArray()
		require.True(t, ok)
		require.True(t, inner.Ptr == elems[0].Ptr)
	})
}

// TestDateStartOfDaySweep pins d.time_in(z) over every day of a decade in zones whose DST changes fall at or
// next to midnight (Santiago and Havana swallow midnight, Tehran and Kyiv do not): the answer is the FIRST
// instant whose local date is d — it reads d, and one nanosecond earlier does not.
func TestDateStartOfDaySweep(t *testing.T) {
	for _, z := range []string{"America/Santiago", "America/Havana", "Asia/Tehran", "Europe/Kyiv", "UTC"} {
		loc, err := core.LoadZone(z)
		require.NoError(t, err)
		first, _ := civil.New(2020, 1, 1)
		for i := int32(0); i < 3653; i++ {
			d, _ := first.AddDays(i)
			v, err := core.DateValue(d).CallMember(nil, member.Unknown, "time_in", []core.Value{core.NewStringValue(z)})
			require.NoError(t, err)
			got, _ := v.AsTime()
			y, m, dd := got.In(loc).Date()
			require.True(t, y == d.Year() && int(m) == int(d.Month()) && dd == d.Day(), "%s %s: %s reads another day", z, d, got)
			py, pm, pd := got.Add(-time.Nanosecond).In(loc).Date()
			require.False(t, py == d.Year() && int(pm) == int(d.Month()) && pd == d.Day(), "%s %s: %s is not the first instant", z, d, got)
		}
	}
}

// Member tables: the ID path, the name fallback, and what SetValueType refuses. Every id and type used here is in
// the user ranges, so nothing collides with a builtin binding.
const (
	tblRead    = member.FirstUserDefined + 500
	tblWrite   = member.FirstUserDefined + 501
	tblBump    = member.FirstUserDefined + 502 // bound, never tabled
	tblUnbound = member.FirstUserDefined + 503 // never bound
)

func init() {
	member.Define(tblRead, "core_test_read")
	member.Define(tblWrite, "core_test_write_in_place")
	member.Define(tblBump, "core_test_bump")
}

func TestMemberTables(t *testing.T) {
	const tt = uint8(200)
	readFn := func(_ core.VM, v core.Value, id member.ID, args []core.Value) (core.Value, error) {
		return core.NewStringValue("table:" + id.String()), nil
	}
	err := core.SetValueType(tt, core.ValueTypeDescr{
		Name: func(core.Value) string { return "tabled" },
		Methods: []core.Method{
			tblRead:  core.NewPureMethod("()", readFn),
			tblWrite: core.NewMethod("()", readFn),
		},
		Properties: []core.Property{
			tblRead: core.NewProperty(func(_ core.VM, _ core.Value, id member.ID) (core.Value, error) {
				return core.NewStringValue("prop:" + id.String()), nil
			}, nil),
		},
		// a name switch answers its own names and ends in the lookup fallback, like every builtin name switch
		CallNamedMethod: func(vm core.VM, v core.Value, name string, args []core.Value) (core.Value, error) {
			switch name {
			case "core_test_named", "core_test_bump":
				return core.NewStringValue("named:" + name), nil
			}
			return core.CallMemberByLookup(vm, v, name, args)
		},
		IsNamedMethodPure: func(name string) bool { return name == "core_test_named_pure" },
	})
	require.NoError(t, err)
	v := core.Value{Type: tt}

	call := func(id member.ID, name string) string {
		r, err := v.CallMember(nil, id, name, nil)
		require.NoError(t, err)
		s, _ := r.AsString()
		return s
	}
	require.Equal(t, "table:core_test_read", call(tblRead, "core_test_read"), "id path")
	require.Equal(t, "table:core_test_read", call(member.Unknown, "core_test_read"), "id 0: name switch misses, lookup finds the slot")
	require.Equal(t, "named:core_test_bump", call(tblBump, "core_test_bump"), "a bound but empty slot goes to the name switch")
	require.Equal(t, "named:core_test_named", call(member.Unknown, "core_test_named"), "id 0, name-switch hit")
	_, err = v.CallMember(nil, member.Unknown, "whatever", nil)
	require.Error(t, err, "unknown everywhere: invalid_method after the lookup")

	p, found, err := v.AccessProperty(nil, member.Unknown, "core_test_read")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, `"prop:core_test_read"`, p.String())
	_, found, err = v.AccessProperty(nil, member.Unknown, "nope")
	require.NoError(t, err, "default AccessNamedProperty answers a miss, not an error")
	require.False(t, found, "default AccessNamedProperty misses")
	require.Equal(t, `invalid_selector: type tabled has no property "nope"`, core.MissError(v, core.NewStringValue("nope"), true).Error())
	err = v.AssignProperty(nil, tblRead, "core_test_read", core.IntValue(1))
	require.Error(t, err, "Get without Set is read-only: assignment misses to the default AssignNamedProperty")

	require.True(t, core.MemberIsPure(tt, "core_test_read"))
	require.False(t, core.MemberIsPure(tt, "core_test_write_in_place"))
	require.True(t, core.MemberIsPure(tt, "core_test_named_pure"), "an untabled name asks IsNamedMethodPure")
	require.False(t, core.MemberIsPure(tt, "core_test_bump"))

	require.True(t, core.HasMember(tt, "core_test_read"))
	require.False(t, core.HasMember(tt, "core_test_bump"))
	require.False(t, core.HasMember(tt, "whatever"))
}

func TestMemberTablesValidation(t *testing.T) {
	noop := func(core.VM, core.Value, member.ID, []core.Value) (core.Value, error) { return core.Undefined, nil }
	get := func(core.VM, core.Value, member.ID) (core.Value, error) { return core.Undefined, nil }
	cases := []struct {
		name string
		d    core.ValueTypeDescr
	}{
		{"method at an unbound id", core.ValueTypeDescr{Methods: []core.Method{tblUnbound: core.NewMethod("()", noop)}}},
		{"property at an unbound id", core.ValueTypeDescr{Properties: []core.Property{tblUnbound: core.NewProperty(get, nil)}}},
		{"pure _in_place member", core.ValueTypeDescr{Methods: []core.Method{tblWrite: core.NewPureMethod("()", noop)}}},
		{"Methods longer than member.Max", core.ValueTypeDescr{Methods: make([]core.Method, int(member.Max)+1)}},
		{"Properties longer than member.Max", core.ValueTypeDescr{Properties: make([]core.Property, int(member.Max)+1)}},
		// a member named after a conversion is the conversion: pure, with the template ([default])
		{"impure conversion member", core.ValueTypeDescr{Methods: []core.Method{members.Int: core.NewMethod("([default])", noop)}}},
		{"conversion member with another template", core.ValueTypeDescr{Methods: []core.Method{members.Int: core.NewPureMethod("(x)", noop)}}},
		{"conversion member with no template", core.ValueTypeDescr{Methods: []core.Method{members.String: {Fn: noop, Pure: true, Sig: core.SignatureOf(0, true)}}}},
	}
	for _, c := range cases {
		err := core.SetValueType(201, c.d)
		require.Error(t, err, c.name)
		e, ok := err.(*errs.Error)
		require.True(t, ok, c.name)
		require.Equal(t, errs.KindHost, e.Kind, c.name)
		require.True(t, core.ValueTypes[201].Methods == nil, c.name+": a refused type is not registered")
	}

	err := core.SetValueType(201, core.ValueTypeDescr{Methods: []core.Method{members.Time: core.NewMethod("(zone)", noop)}})
	require.Error(t, err)
	require.Equal(t, "host: (SetValueType) type 201: Methods[109] (time) is a conversion: it must be pure with the template ([default])", err.Error())
}

// SetValueType refuses a descriptor whose hooks are incoherent — checked as given, before the defaults are
// installed — with one error per rule naming the missing hook; a coherent one registers.
func TestDescriptorHookValidation(t *testing.T) {
	read := func(core.Value, core.Value) (core.Value, bool, error) { return core.Undefined, false, nil }
	readMany := func(core.Value, []core.Value, []core.Value, []bool) (int, error) { return 0, nil }
	gather := func(core.Value, []core.Value, []core.Value, []bool) (core.Value, error) { return core.Undefined, nil }
	write := func(core.Value, core.Value, core.Value) error { return nil }
	writeMany := func(core.Value, []core.Value, []core.Value) error { return nil }
	length := func(core.Value) int64 { return 0 }
	cases := []struct {
		d   core.ValueTypeDescr
		msg string
	}{
		{core.ValueTypeDescr{Positional: true, AccessIndex: read}, "Positional requires Len"},
		{core.ValueTypeDescr{Positional: true, Len: length}, "Positional requires AccessIndex"},
		{core.ValueTypeDescr{AccessIndexMany: readMany}, "AccessIndexMany requires AccessIndex"},
		{core.ValueTypeDescr{Gather: gather}, "Gather requires AccessIndex"},
		{core.ValueTypeDescr{AssignIndexMany: writeMany}, "AssignIndexMany requires AssignIndex"},
		{core.ValueTypeDescr{AccessIndex: read, AssignIndexMany: writeMany}, "AssignIndexMany requires AssignIndex"},
	}
	for _, c := range cases {
		err := core.SetValueType(202, c.d)
		require.Error(t, err, c.msg)
		require.Equal(t, "host: (SetValueType) type 202: "+c.msg, err.Error())
		require.False(t, core.ValueTypes[202].Positional, c.msg+": a refused type is not registered")
	}
	require.NoError(t, core.SetValueType(202, core.ValueTypeDescr{Positional: true, Len: length, AccessIndex: read,
		AccessIndexMany: readMany, Gather: gather, AssignIndex: write, AssignIndexMany: writeMany}))
}

// A multi-write on a type without AssignIndexMany is refused before anything is written, also with one key and with
// none; the name form takes only a record, and refuses an embedder type whatever selector writes it takes.
func TestWriteManyRefusals(t *testing.T) {
	cells := []string{"a", "b"}
	require.NoError(t, core.SetValueType(203, core.ValueTypeDescr{
		Name:        func(core.Value) string { return "cells" },
		AccessIndex: func(core.Value, core.Value) (core.Value, bool, error) { return core.Undefined, false, nil },
		AssignIndex: func(_ core.Value, k core.Value, r core.Value) error { // IMPURE
			cells[int(k.Data)], _ = r.AsString()
			return nil
		},
		AssignNamedProperty: func(_ core.VM, _ core.Value, _ string, r core.Value) error { // IMPURE
			cells[0], _ = r.AsString()
			return nil
		},
	}))
	x := core.Value{Type: 203}
	ab := core.NewArrayValue([]core.Value{core.NewStringValue("x"), core.NewStringValue("y")}, false)
	one := core.NewArrayValue([]core.Value{core.NewStringValue("x")}, false)
	none := core.NewArrayValue(nil, false)
	for _, c := range []struct {
		items []core.Value
		v     core.Value
	}{
		{[]core.Value{core.IntValue(0), core.IntValue(1)}, ab},
		{[]core.Value{core.NewArrayValue([]core.Value{core.IntValue(1)}, false)}, one},
		{[]core.Value{none}, none},
	} {
		err := core.WriteMany(x, c.items, c.v)
		require.Equal(t, "not_assignable: type cells does not support the multi-write x[k1, k2] = v", err.Error())
	}
	err := core.WriteNames(nil, x, []core.UnpackTarget{{Name: "a"}, {Name: "b"}}, ab)
	require.Equal(t, "not_assignable: type cells does not support the multi-write x.(a, b) = v", err.Error())
	require.True(t, cells[0] == "a" && cells[1] == "b", "a refused multi-write wrote %v", cells)

	// a builtin receiver refuses as its single write does
	err = core.WriteMany(core.NewStringValue("ab"), []core.Value{core.IntValue(0)}, one)
	require.Equal(t, "not_assignable: type string does not support assignment via indexing or field access", err.Error())
	err = core.WriteNames(nil, core.NewDictValue(map[string]core.Value{}, false), []core.UnpackTarget{{Name: "a"}}, one)
	require.Equal(t, `invalid_selector: type dict has no property a`, err.Error())
}

// A non-record type below the embedder space that takes a selector write — a property Set, or an AssignNamedProperty
// hook of its own — is refused the name form with not_assignable before anything is written: the multi-write never
// runs a single write that could succeed. The descriptor is installed straight into the registry at a free builtin
// id (no builtin type takes a selector write today, TestBuiltinSelectorWrites) and restored afterwards.
func TestWriteNamesSelectorWriter(t *testing.T) {
	id := uint8(value.FirstUserDefinedType - 1)
	for builtinTypeIDs[id] {
		id--
	}
	saved := core.ValueTypes[id]
	t.Cleanup(func() { core.ValueTypes[id] = saved })

	written := []string{}
	set := func(_ core.VM, _ core.Value, mid member.ID, _ core.Value) error { // IMPURE
		written = append(written, "set:"+mid.String())
		return nil
	}
	get := func(core.VM, core.Value, member.ID) (core.Value, error) { return core.Undefined, nil }
	hook := func(_ core.VM, _ core.Value, name string, _ core.Value) error { // IMPURE
		written = append(written, "hook:"+name)
		return nil
	}
	ab := core.NewArrayValue([]core.Value{core.IntValue(1), core.IntValue(2)}, false)
	for _, c := range []struct {
		name string
		edit func(d *core.ValueTypeDescr)
	}{
		{"property Set", func(d *core.ValueTypeDescr) {
			d.Properties = []core.Property{tblWrite: core.NewProperty(get, set)}
		}},
		{"own AssignNamedProperty", func(d *core.ValueTypeDescr) { d.AssignNamedProperty = hook }},
	} {
		d := core.DefaultValueType
		d.Name = func(core.Value) string { return "selector_writer" }
		c.edit(&d)
		core.ValueTypes[id] = d
		require.True(t, d.TakesSelectorWrite(), c.name)
		x := core.Value{Type: id}
		err := core.WriteNames(nil, x, []core.UnpackTarget{{Name: "core_test_write_in_place"}, {Name: "b"}}, ab)
		require.Error(t, err, c.name)
		e, ok := err.(*errs.Error)
		require.True(t, ok, c.name)
		require.Equal(t, errs.KindNotAssignable, e.Kind, c.name)
		require.Equal(t, "not_assignable: type selector_writer does not support the multi-write x.(a, b) = v", err.Error())
		require.True(t, len(written) == 0, "%s: a refused multi-write wrote %v", c.name, written)

		// the single write is the type's own: it writes
		require.NoError(t, x.AssignProperty(nil, tblWrite, "core_test_write_in_place", core.IntValue(1)), c.name)
		require.True(t, len(written) == 1, "%s: the single write wrote %v", c.name, written)
		written = written[:0]
	}
}

// Which builtin types take a selector write x.name = v: record only. Every other builtin type refuses each selector
// write, which is what lets the name form x.(a, b) = v answer the single write's error for it. A builtin type that
// starts taking selector writes changes this list on purpose.
func TestBuiltinSelectorWrites(t *testing.T) {
	takes := []uint8{}
	for id := range core.ValueTypes {
		if builtinTypeIDs[uint8(id)] && core.ValueTypes[id].TakesSelectorWrite() {
			takes = append(takes, uint8(id))
		}
	}
	require.True(t, slices.Equal(takes, []uint8{value.Record}), "builtin types taking a selector write: %v", takes)
	require.False(t, core.DefaultValueType.TakesSelectorWrite(), "the default hook refuses")
}

// builtinTypeIDs is the registry as core's init left it: test-package variables initialise before any test runs, so
// no embedder type a test registers is in it.
var builtinTypeIDs = func() map[uint8]bool {
	defaultName := reflect.ValueOf(core.DefaultValueType.Name).Pointer()
	ids := map[uint8]bool{}
	for id := range core.ValueTypes {
		if reflect.ValueOf(core.ValueTypes[id].Name).Pointer() != defaultName {
			ids[uint8(id)] = true
		}
	}
	return ids
}()

// The type-id layout: Undefined is 0, the primitives are contiguous below 16, each iterator sits at its container
// + 32, every builtin descriptor is registered below 192, the module ids fill 112–143 and the module-owned ids
// 144–191, and the embedder space starts at 192.
func TestTypeIDLayout(t *testing.T) {
	require.Equal(t, uint8(0), value.Undefined)
	require.Equal(t, uint8(15), value.LastPrimitiveType)
	for _, id := range []uint8{value.Undefined, value.Bool, value.Byte, value.Rune, value.Int, value.Float, value.Date} {
		require.True(t, core.Value{Type: id}.IsPrimitive(), "type %d", id)
	}
	for _, id := range []uint8{value.ValuePtr, value.String, value.Array, value.FinYearFraction} {
		require.False(t, core.Value{Type: id}.IsPrimitive(), "type %d", id)
	}

	for container, iterator := range map[uint8]uint8{
		value.Array: value.ArrayIterator, value.Dict: value.DictIterator, value.IntRange: value.IntRangeIterator,
		value.Bytes: value.BytesIterator, value.Runes: value.RunesIterator,
	} {
		require.Equal(t, container+32, iterator, "iterator of type %d", container)
	}

	require.True(t, builtinTypeIDs[value.Array])
	require.False(t, builtinTypeIDs[value.FinDatedCharges]) // module-owned: registered by its module, not by core
	for id := range builtinTypeIDs {
		require.True(t, id < value.FirstUserDefinedType, "builtin type registered in the embedder space: %d", id)
	}

	for _, id := range []uint8{
		value.ModuleBase64, value.ModuleClock, value.ModuleExec, value.ModuleFin, value.ModuleFs, value.ModuleHex,
		value.ModuleIo, value.ModuleJson, value.ModuleMath, value.ModuleOs, value.ModulePath, value.ModuleRand,
		value.ModuleRe, value.ModuleUuid,
	} {
		require.True(t, id >= 112 && id <= 143, "module type %d", id)
	}
	for _, id := range []uint8{
		value.ExecProcess, value.FinYearFraction, value.FinTieredRates, value.FinTieredCharges, value.FinDatedRates,
		value.FinDatedCharges, value.FsFile, value.RandGenerator, value.RePattern, value.ExecCommand,
	} {
		require.True(t, id >= 144 && id <= 191, "module-owned type %d", id)
	}

	require.Equal(t, uint8(192), value.FirstUserDefinedType)
}

// The value codec carries data: a callable — alone or as an element of a container — is refused on encode and on
// decode with one binary_encoding error naming the script-facing type and, inside a container, the element's path.
// A refused decode leaves the target untouched. A module value is refused the same way (TestModuleValue).
// A compiled function's pool encoding carries its proto and descriptor, and its decode refuses malformed input
// with an error, never a panic: every truncation, trailing bytes, a template that does not parse, a layout or
// source map field out of range, a variadic proto with no parameter slot. An empty template decodes as the bare pair.
func TestCompiledFunctionCodec(t *testing.T) {
	proto := &core.FunctionProto{
		Instructions:  bc.Instructions{{Op: opcodes.Return, Op1: 0}},
		SourceMap:     map[int]core.Pos{0: 7},
		NumLocals:     3,
		MaxStack:      2,
		NumParameters: 3,
		NamedResult:   3,
		VarArgs:       true,
		Info:          core.FuncInfo{Name: "x.h", Loc: core.Loc{File: "q.kvn", Line: 12, Column: 5}, Sig: core.MustSignature("(a, ...rest)"), Result: "int"},
	}
	data, err := (&core.CompiledFunction{FunctionProto: proto}).EncodeBinary()
	require.NoError(t, err)

	var got core.CompiledFunction
	require.NoError(t, got.DecodeBinary(data))
	require.True(t, reflect.DeepEqual(*proto, *got.FunctionProto), "%+v", *got.FunctionProto)
	require.Equal(t, 0, len(got.Free))

	for n := range len(data) {
		var cf core.CompiledFunction
		require.Error(t, cf.DecodeBinary(data[:n]), "truncated at %d", n)
	}
	var cf core.CompiledFunction
	require.Error(t, cf.DecodeBinary(append(slices.Clone(data), 0)))

	bad := bytes.Replace(data, []byte("(a, ...rest)"), []byte("(a, ...Re-t)"), 1)
	require.False(t, bytes.Equal(bad, data))
	err = cf.DecodeBinary(bad)
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "compiled function signature"), err.Error())

	bare := *proto
	bare.Info = core.FuncInfo{}
	data, err = (&core.CompiledFunction{FunctionProto: &bare}).EncodeBinary()
	require.NoError(t, err)
	require.NoError(t, cf.DecodeBinary(data))
	require.True(t, core.SignatureOf(2, true) == cf.Info.Sig, "%+v", cf.Info.Sig)

	// crafted layout and source map fields above MaxInt32 (a negative int once converted) are refused, never a
	// panic: with an empty template a negative NumParameters would reach SignatureOf with a negative arity
	marked := core.FunctionProto{
		Instructions:  proto.Instructions,
		SourceMap:     map[int]core.Pos{0x5EED0005: 0x5EED0006},
		NumLocals:     0x5EED0001,
		MaxStack:      0x5EED0002,
		NumParameters: 0x5EED0003,
		NamedResult:   0x5EED0004,
		VarArgs:       true,
	}
	data, err = (&core.CompiledFunction{FunctionProto: &marked}).EncodeBinary()
	require.NoError(t, err)
	require.NoError(t, cf.DecodeBinary(data))
	for _, marker := range []uint64{0x5EED0001, 0x5EED0002, 0x5EED0003, 0x5EED0004, 0x5EED0005, 0x5EED0006} {
		for _, forged := range []uint64{1 << 63, 1<<64 - 1, 1 << 31} {
			old := binary.AppendUint64(nil, marker)
			require.Equal(t, 1, bytes.Count(data, old), "marker %#x", marker)
			crafted := bytes.Replace(data, old, binary.AppendUint64(nil, forged), 1)
			var cf core.CompiledFunction
			err := cf.DecodeBinary(crafted)
			require.Error(t, err, "marker %#x forged %#x", marker, forged)
			require.True(t, strings.Contains(err.Error(), "out of range"), err.Error())
		}
	}

	// a variadic proto with no parameter slot is refused, with or without a template
	for _, info := range []core.FuncInfo{{}, {Sig: core.MustSignature("(...rest)")}} {
		noSlot := core.FunctionProto{Instructions: proto.Instructions, MaxStack: 1, VarArgs: true, Info: info}
		data, err = (&core.CompiledFunction{FunctionProto: &noSlot}).EncodeBinary()
		require.NoError(t, err)
		err = cf.DecodeBinary(data)
		require.Error(t, err)
		require.True(t, strings.Contains(err.Error(), "variadic with no parameter slot"), err.Error())
	}

	_, err = (&core.CompiledFunction{}).EncodeBinary()
	require.Error(t, err)
}

func TestCodeIsNotData(t *testing.T) {
	ins := bc.Instructions{{Op: opcodes.Return, Op1: 0}}
	for _, c := range []struct {
		v    core.Value
		name string
	}{
		{vm.BuiltinFunctions["len"], "function"},
		{core.NewBoundMemberValue(core.NewStringValue("ab"), members.Upper, "upper"), "function"},
		{core.NewCompiledFunctionValue(&core.FunctionProto{Instructions: ins, MaxStack: 1}, nil), "function"},
	} {
		reason := "value type " + c.name + " does not support binary encoding"

		_, err := c.v.EncodeBinary()
		e, ok := err.(*errs.Error)
		require.True(t, ok, "%s: %v", c.v.TypeName(), err)
		require.Equal(t, errs.KindBinaryEncoding, e.Kind)
		require.Equal(t, reason, e.Message)

		for _, w := range []struct {
			v    core.Value
			path string
		}{
			{core.NewArrayValue([]core.Value{core.IntValue(1), c.v}, false), "array element at index 1: "},
			{core.NewDictValue(map[string]core.Value{"f": c.v}, false), "dict"},
			{core.NewRecordValue(map[string]core.Value{"f": c.v}, false), "record"},
			{core.NewErrorValue(c.v, "user", errs.CategoryUser, false), "error"},
		} {
			_, err := w.v.EncodeBinary()
			e, ok := err.(*errs.Error)
			require.True(t, ok, "%s in %s: %v", c.v.TypeName(), w.v.TypeName(), err)
			require.Equal(t, errs.KindBinaryEncoding, e.Kind)
			require.True(t, strings.HasPrefix(e.Message, w.path) && strings.HasSuffix(e.Message, reason), "%q", e.Message)
		}

		// decode: the type byte alone decides, whatever the body
		target := core.IntValue(7)
		e, ok = target.DecodeBinary([]byte{c.v.Type, 1, 0, 0, 0, 0, 0, 0, 0, 0}).(*errs.Error)
		require.True(t, ok)
		require.Equal(t, errs.KindBinaryEncoding, e.Kind)
		require.Equal(t, reason, e.Message)
		require.Equal(t, core.IntValue(7), target)

		// ... and as an element: an array whose second element is forged as code
		data, err := core.NewArrayValue([]core.Value{core.IntValue(1), core.IntValue(2)}, false).EncodeBinary()
		require.NoError(t, err)
		elem, err := core.IntValue(2).EncodeBinary()
		require.NoError(t, err)
		i := bytes.LastIndex(data, elem)
		require.True(t, i > 0)
		data[i] = c.v.Type
		var v core.Value
		e, ok = v.DecodeBinary(data).(*errs.Error)
		require.True(t, ok)
		require.Equal(t, errs.KindBinaryEncoding, e.Kind)
		require.Equal(t, "array element at index 1: "+reason, e.Message)
		require.Equal(t, core.Undefined, v)
	}
}

func TestValuePtrTypeName(t *testing.T) {
	x := core.IntValue(1)
	require.Equal(t, "<value-ptr:int>", core.NewValuePtrValue(&x).TypeName())
	require.Equal(t, "<value-ptr:nil>", core.NewValuePtrValue(nil).TypeName())
}

// A function's display name is its Name, or for an anonymous one "anonymous@" and its location spelled as a trace
// line spells it ("anonymous" alone with no location); the render and the wrong-count error use it.
func TestFuncInfoDisplayName(t *testing.T) {
	loc := core.Loc{File: "q.kvn", Line: 12, Column: 5}
	require.Equal(t, "q.kvn:12:5", loc.String())
	require.Equal(t, "12:5", core.Loc{Line: 12, Column: 5}.String())
	require.Equal(t, "-", core.Loc{}.String())
	require.False(t, core.Loc{}.IsValid())
	require.Equal(t, "x.h", core.FuncInfo{Name: "x.h", Loc: loc}.DisplayName())
	require.Equal(t, "anonymous@q.kvn:12:5", core.FuncInfo{Loc: loc}.DisplayName())
	require.Equal(t, "anonymous", core.FuncInfo{}.DisplayName())

	proto := &core.FunctionProto{NumParameters: 2, Info: core.FuncInfo{Loc: loc, Sig: core.MustSignature("(a, b)")}}
	v := core.NewCompiledFunctionValue(proto, nil)
	require.Equal(t, "<compiled-function:anonymous@q.kvn:12:5/2>", v.TypeName())
	require.Equal(t, "wrong_num_arguments: (anonymous@q.kvn:12:5) expected (a, b), got 1 argument", proto.ArgCountError(1).Error())
	proto.Info.Name = "x.h"
	require.Equal(t, "<compiled-function:x.h/2>", v.TypeName())
	require.Equal(t, "wrong_num_arguments: (x.h) expected (a, b), got 3 arguments", proto.ArgCountError(3).Error())
	bare := &core.FunctionProto{NumParameters: 2, VarArgs: true, Info: core.FuncInfo{Name: "f"}} // no template: the pair
	require.Equal(t, "wrong_num_arguments: (f) expected 1 or more arguments, got 0 arguments", bare.ArgCountError(0).Error())
}

// The single-read hooks answer three outcomes — the part, a miss (found false, nil error), or an error for what is
// not a miss — and never build a miss error themselves; MissError is the one that does.
func TestSingleReadOutcomes(t *testing.T) {
	arr := core.NewArrayValue([]core.Value{core.IntValue(1), core.IntValue(2)}, false)
	dict := core.NewDictValue(map[string]core.Value{"a": core.IntValue(1), "u": core.Undefined}, false)
	rec := core.NewRecordValue(map[string]core.Value{"a": core.IntValue(1)}, false)
	str := core.NewStringValue("ab")

	read := func(v, k core.Value) (core.Value, bool, error) { return v.AccessIndex(k) }
	hit := func(v, k core.Value, want core.Value) {
		r, found, err := read(v, k)
		require.NoError(t, err)
		require.True(t, found, "%s[%s] is a hit", v.String(), k.String())
		require.True(t, r.Equal(want), "%s[%s] = %s", v.String(), k.String(), r.String())
	}
	miss := func(v, k core.Value) {
		r, found, err := read(v, k)
		require.NoError(t, err, "%s[%s]: a miss is not an error", v.String(), k.String())
		require.False(t, found, "%s[%s] is a miss", v.String(), k.String())
		require.Equal(t, value.Undefined, r.Type)
	}
	hit(arr, core.IntValue(-1), core.IntValue(2))
	miss(arr, core.IntValue(2))
	miss(arr, core.IntValue(-3))
	hit(str, core.IntValue(1), core.RuneValue('b'))
	miss(str, core.IntValue(2))
	hit(dict, core.NewStringValue("u"), core.Undefined) // present, holding undefined
	miss(dict, core.NewStringValue("zz"))
	miss(rec, core.NewStringValue("zz"))
	miss(core.Undefined, core.IntValue(0))

	_, found, err := arr.AccessIndex(core.NewStringValue("x"))
	require.Error(t, err, "a key of the wrong type is an error, not a miss")
	require.False(t, found)
	_, _, err = core.IntValue(5).AccessIndex(core.IntValue(0))
	require.Error(t, err, "a receiver with no parts is an error, not a miss")

	_, found, err = rec.AccessNamedProperty(nil, "zz")
	require.NoError(t, err)
	require.False(t, found)
	_, found, err = arr.AccessProperty(nil, member.Unknown, "zz")
	require.NoError(t, err)
	require.False(t, found)
	_, found, err = core.Undefined.AccessProperty(nil, member.Unknown, "zz")
	require.NoError(t, err)
	require.False(t, found)

	kind := func(err error) string { return err.(*errs.Error).Kind }
	require.Equal(t, errs.KindIndexOutOfBounds, kind(core.MissError(arr, core.IntValue(2), false)))
	require.Equal(t, "index_out_of_bounds: (index access) -3 out of range [0, 2]", core.MissError(arr, core.IntValue(-3), false).Error())
	require.Equal(t, `key_not_found: (key access) "zz" not found in dict`, core.MissError(dict, core.NewStringValue("zz"), false).Error())
	require.Equal(t, `key_not_found: (field access) "zz" not found in record`, core.MissError(rec, core.NewStringValue("zz"), true).Error())
	require.Equal(t, `invalid_selector: type array has no property "zz"`, core.MissError(arr, core.NewStringValue("zz"), true).Error())
	require.Equal(t, "invalid_selector: type dict has no property zz", core.MissError(dict, core.NewStringValue("zz"), true).Error())
	require.Equal(t, `key_not_found: (index access) 0 not found in undefined`, core.MissError(core.Undefined, core.IntValue(0), false).Error())
	// a dict or record key is spelled as the lookup read it: its text
	require.Equal(t, `key_not_found: (key access) "1" not found in dict`, core.MissError(dict, core.IntValue(1), false).Error())
	require.Equal(t, `key_not_found: (key access) "1" not found in record`, core.MissError(rec, core.IntValue(1), false).Error())

	// the positional flag: the sequences read by position, the keyed types by key
	for _, v := range []core.Value{arr, str, core.NewBytesValue([]byte{1}, false), core.NewRunesValue([]rune{'a'}, false), core.NewIntRangeValue(0, 3, 1)} {
		require.True(t, v.IsPositional(), "%s is positional", v.TypeName())
	}
	for _, v := range []core.Value{dict, rec, core.Undefined, core.IntValue(1)} {
		require.False(t, v.IsPositional(), "%s is not positional", v.TypeName())
	}
}

// The Slice / SliceStep hooks of every slicing type answer the slice rule through the one resolver: a strict bound
// out of range, or strict bounds against the step's direction, raise index_out_of_bounds; a soft bound clamps, and
// with a soft bound reversed bounds are the empty slice; undefined raises key_not_found when strict and answers
// undefined with a soft bound. The SliceSoft bits are the instructions' Op1 bits.
func TestSliceHooks(t *testing.T) {
	require.Equal(t, uint8(core.SliceSoftLow), bc.SliceSoftLow)
	require.Equal(t, uint8(core.SliceSoftHigh), bc.SliceSoftHigh)

	i := core.IntValue
	u := core.Undefined
	soft := core.SliceSoftLow | core.SliceSoftHigh
	for _, recv := range []core.Value{
		core.NewArrayValue([]core.Value{i(1), i(2), i(3)}, false),
		core.NewStringValue("abc"),
		core.NewBytesValue([]byte("abc"), false),
		core.NewRunesValue([]rune("abc"), false),
	} {
		name := recv.TypeName()
		length := func(v core.Value) int64 { return v.Len() }
		ok := func(r core.Value, err error, want int64) {
			t.Helper()
			require.NoError(t, err, name)
			require.Equal(t, want, length(r), name)
			require.Equal(t, recv.Type, r.Type, name)
		}
		raises := func(_ core.Value, err error, kind string) {
			t.Helper()
			require.Error(t, err, name)
			require.True(t, strings.Contains(err.Error(), kind), "%s: %v", name, err)
		}
		r, err := recv.Slice(i(1), i(3), 0)
		ok(r, err, 2)
		r, err = recv.Slice(i(-3), u, 0)
		ok(r, err, 3)
		r, err = recv.Slice(i(3), i(3), 0)
		ok(r, err, 0)
		r, err = recv.Slice(i(1), i(4), 0)
		raises(r, err, "index_out_of_bounds: (slice) end 4 out of range [-3, 3] for length 3")
		r, err = recv.Slice(i(-4), u, 0)
		raises(r, err, "index_out_of_bounds: (slice) start -4 out of range")
		r, err = recv.Slice(i(2), i(1), 0)
		raises(r, err, "index_out_of_bounds: (slice) start 2 is after end 1")
		r, err = recv.Slice(i(1), i(99), core.SliceSoftHigh)
		ok(r, err, 2)
		r, err = recv.Slice(i(-9), i(2), core.SliceSoftLow)
		ok(r, err, 2)
		r, err = recv.Slice(i(-9), i(2), core.SliceSoftHigh) // the soft mark is per bound
		raises(r, err, "start -9 out of range")
		r, err = recv.Slice(i(2), i(1), core.SliceSoftHigh)
		ok(r, err, 0)
		r, err = recv.Slice(i(9), i(1), soft)
		ok(r, err, 0)
		r, err = recv.SliceStep(u, u, i(-1), 0)
		ok(r, err, 3)
		r, err = recv.SliceStep(i(2), i(0), i(-1), 0)
		ok(r, err, 2)
		r, err = recv.SliceStep(i(0), i(2), i(-1), 0)
		raises(r, err, "index_out_of_bounds: (slice) start 0 is before end 2 for step -1")
		r, err = recv.SliceStep(i(0), i(2), i(-1), core.SliceSoftLow)
		ok(r, err, 0)
		r, err = recv.SliceStep(i(0), i(99), i(2), 0)
		raises(r, err, "end 99 out of range")
		r, err = recv.SliceStep(i(0), i(99), i(2), core.SliceSoftHigh)
		ok(r, err, 2)
		r, err = recv.SliceStep(i(2), i(-99), i(-1), core.SliceSoftHigh) // clamped past position 0: reaches it
		ok(r, err, 3)
		r, err = recv.SliceStep(u, u, i(0), soft)
		raises(r, err, "step cannot be zero")
		r, err = recv.SliceStep(i(1), i(3), u, 0) // an undefined step is the two-part slice
		ok(r, err, 2)
	}

	_, err := core.Undefined.Slice(i(0), i(1), 0)
	require.True(t, err != nil && strings.Contains(err.Error(), "key_not_found: (slice) [0:1] not found in undefined"), "%v", err)
	_, err = core.Undefined.SliceStep(u, u, i(2), 0)
	require.True(t, err != nil && strings.Contains(err.Error(), "key_not_found: (slice) [::2] not found in undefined"), "%v", err)
	r, err := core.Undefined.Slice(i(0), i(1), core.SliceSoftHigh)
	require.NoError(t, err)
	require.Equal(t, value.Undefined, r.Type)
	r, err = core.Undefined.SliceStep(i(0), i(1), i(2), core.SliceSoftLow)
	require.NoError(t, err)
	require.Equal(t, value.Undefined, r.Type)

	_, err = core.IntValue(5).Slice(u, u, soft)
	require.True(t, err != nil && strings.Contains(err.Error(), "not_sliceable"), "%v", err)

	// the exported resolvers an embedder's hook calls
	lo, hi, err := core.ResolveSliceBounds("slice", i(-2), u, 0, 5)
	require.NoError(t, err)
	require.True(t, lo == 3 && hi == 5, "%d:%d", lo, hi)
	_, _, err = core.ResolveSliceBounds("my_slice", i(0), i(6), 0, 5)
	require.True(t, err != nil && strings.Contains(err.Error(), "index_out_of_bounds: (my_slice) end 6 out of range [-5, 5] for length 5"), "%v", err)
	start, stop, step, err := core.ResolveSliceStep(u, u, i(-2), 0, 5)
	require.NoError(t, err)
	require.True(t, start == 4 && stop == -1 && step == -2, "%d:%d:%d", start, stop, step)
}

// binaryCodecError, the codec hooks' translation point, keeps the hint of a hook's *errs.Error: one of the codec's
// own kind (answered as-is or re-worded when wrapped) and one of another kind (re-kinded as binary_encoding).
func TestBinaryCodecErrorKeepsHint(t *testing.T) {
	const tt = uint8(204)
	var hookErr error
	require.NoError(t, core.SetValueType(tt, core.ValueTypeDescr{
		Name:         func(core.Value) string { return "codec_hint" },
		EncodeBinary: func(core.Value) ([]byte, error) { return nil, hookErr },
	}))
	hinted := func(e *errs.Error) *errs.Error {
		e.Hint = func() string { return "encode the parts" }
		return e
	}
	for name, err := range map[string]error{
		"codec kind":         hinted(errs.NewBinaryEncodingError("cannot encode")),
		"codec kind wrapped": fmt.Errorf("in field a: %w", hinted(errs.NewBinaryEncodingError("cannot encode"))),
		"other kind":         hinted(errs.NewInvalidValueError("cannot encode")),
	} {
		hookErr = err
		_, got := core.Value{Type: tt}.EncodeBinary()
		e := errs.AsError(got)
		require.True(t, e != nil && e.Kind == errs.KindBinaryEncoding, "%s: %v", name, got)
		require.True(t, e.Hint != nil, name)
		require.Equal(t, "encode the parts", e.Hint())
	}
}
