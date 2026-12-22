package core_test

import (
	"bytes"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128/civil"

	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/member/members"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/binary"
	"github.com/jokruger/kavun/internal/registry"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/vm"
)

func TestValueMarkImmutableDeep(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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

// The types several tests use, registered once, at init, as an embedder registers: the member-table type
// (TestMemberTables), the store samples' module and host type (storeSamples) and a host type with an AsBytes hook
// (TestReaderStoreParity). A test that registers more resets the registries (resetRegistry).
const (
	tabledType  = uint8(200)
	samplesType = uint8(220) // storeSamples' module
	hostType    = uint8(221) // storeSamples' host type
	octetsType  = uint8(232) // TestReaderStoreParity's host type with AsBytes
)

func init() {
	member.Define(tblRead, "core_test_read")
	member.Define(tblWrite, "core_test_write_in_place")
	member.Define(tblBump, "core_test_bump")

	readFn := func(_ core.VM, v core.Value, id member.ID, args []core.Value) (core.Value, error) {
		return core.NewStringValue("table:" + id.String()), nil
	}
	mustRegister(core.SetValueType(tabledType, "tabled", core.ValueTypeDescr{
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
	}))
	mustRegister(core.NewModule(samplesType, "core_test_samples", true).Register())
	mustRegister(core.SetValueType(hostType, "core_test.host", core.ValueTypeDescr{Name: func(core.Value) string { return "core_test.host" }}))
	mustRegister(core.SetValueType(octetsType, "core_test.octets", core.ValueTypeDescr{
		Name:    func(core.Value) string { return "core_test.octets" },
		AsBytes: func(core.Value) ([]byte, bool) { return []byte("ab"), true },
	}))
}

func mustRegister(err error) {
	if err != nil {
		panic(err)
	}
}

// resetRegistry restores the registries as init left them, now and when the test ends, so the test registers as if
// first in the process (and again on a rerun, -count=2). A test that calls it is not parallel: registry.Reset is not
// safe for concurrent use.
func resetRegistry(t *testing.T) {
	t.Helper()
	registry.Reset()
	t.Cleanup(registry.Reset)
}

func TestMemberTables(t *testing.T) {
	t.Parallel()
	const tt = tabledType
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
	_, err := v.CallMember(nil, member.Unknown, "whatever", nil)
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
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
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
		// a member named after a conversion T is the conversion: pure, with the template ([T ?default]) or ([default])
		{"impure conversion member", core.ValueTypeDescr{Methods: []core.Method{members.Int: core.NewMethod("([default])", noop)}}},
		{"impure typed conversion member", core.ValueTypeDescr{Methods: []core.Method{members.Int: core.NewMethod("([any default])", noop)}}},
		{"conversion member with another type", core.ValueTypeDescr{Methods: []core.Method{members.Int: core.NewPureMethod("([int default])", noop)}}},
		{"conversion member with another template", core.ValueTypeDescr{Methods: []core.Method{members.Int: core.NewPureMethod("(x)", noop)}}},
		{"conversion member with no template", core.ValueTypeDescr{Methods: []core.Method{members.String: {Fn: noop, Pure: true, Sig: core.SignatureOf(0, true)}}}},
	}
	for _, c := range cases {
		err := core.SetValueType(201, "core_test.t201", c.d)
		require.Error(t, err, c.name)
		e, ok := err.(*errs.Error)
		require.True(t, ok, c.name)
		require.Equal(t, errs.KindHost, e.Kind, c.name)
		require.True(t, core.ValueTypes[201].Methods == nil, c.name+": a refused type is not registered")
	}

	err := core.SetValueType(201, "core_test.t201", core.ValueTypeDescr{Methods: []core.Method{members.Time: core.NewMethod("(zone)", noop)}})
	require.Error(t, err)
	require.Equal(t, "host: (SetValueType) type 201: Methods[109] (time) is a conversion: it must be pure with the template ([time ?default])", err.Error())

	// both spellings of the conversion template register (type 207: 201 must stay unregistered for the cases above),
	// each as the first registration of 207; the earlier `([any default])` is refused
	for _, tpl := range []string{"([int ?default])", "([default])"} {
		registry.Reset()
		require.NoError(t, core.SetValueType(207, "core_test.conversion", core.ValueTypeDescr{Methods: []core.Method{members.Int: core.NewPureMethod(tpl, noop)}}), tpl)
		require.Equal(t, tpl, core.ValueTypes[207].Methods[members.Int].Sig.Template(), tpl)
	}
	registry.Reset()
	err = core.SetValueType(207, "core_test.conversion", core.ValueTypeDescr{Methods: []core.Method{members.Int: core.NewPureMethod("([any default])", noop)}})
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "(int) is a conversion: it must be pure with the template ([int ?default])"), err.Error())
}

// SetValueType refuses a descriptor whose hooks are incoherent — checked as given, before the defaults are
// installed — with one error per rule naming the missing hook; a coherent one registers.
func TestDescriptorHookValidation(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	read := func(core.Value, core.Value) (core.Value, bool, error) { return core.Undefined, false, nil }
	readMany := func(core.Value, []core.Value, []core.Value, []bool) (int, error) { return 0, nil }
	gather := func(core.VM, core.Value, []core.Value, []core.Value, []bool) (core.Value, error) {
		return core.Undefined, nil
	}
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
	// shape is what a registration of 202 would change: its positional flag and which index hooks it has
	shape := func() string {
		d := core.ValueTypes[202]
		return fmt.Sprint(d.Positional, d.Len != nil, d.AccessIndex != nil, d.AccessIndexMany != nil, d.Gather != nil,
			d.AssignIndex != nil, d.AssignIndexMany != nil)
	}
	for _, c := range cases {
		// a refused registration changes nothing: the descriptor stays what it was (none)
		before := shape()
		err := core.SetValueType(202, "core_test.t202", c.d)
		require.Error(t, err, c.msg)
		require.Equal(t, "host: (SetValueType) type 202: "+c.msg, err.Error())
		require.Equal(t, before, shape(), c.msg+": a refused type is not registered")
	}
	require.NoError(t, core.SetValueType(202, "core_test.t202", core.ValueTypeDescr{Positional: true, Len: length, AccessIndex: read,
		AccessIndexMany: readMany, Gather: gather, AssignIndex: write, AssignIndexMany: writeMany}))
}

// A multi-write on a type without AssignIndexMany is refused before anything is written, also with one key and with
// none; the name form takes only a record, and refuses an embedder type whatever selector writes it takes.
func TestWriteManyRefusals(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	cells := []string{"a", "b"}
	require.NoError(t, core.SetValueType(203, "cells", core.ValueTypeDescr{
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
		err := core.WriteMany(nil, x, c.items, c.v)
		require.Equal(t, "not_assignable: type cells does not support the multi-write x[k1, k2] = v", err.Error())
	}
	err := core.WriteNames(nil, x, []core.UnpackTarget{{Name: "a"}, {Name: "b"}}, ab)
	require.Equal(t, "not_assignable: type cells does not support the multi-write x.(a, b) = v", err.Error())
	require.True(t, cells[0] == "a" && cells[1] == "b", "a refused multi-write wrote %v", cells)

	// a builtin receiver refuses as its single write does
	err = core.WriteMany(nil, core.NewStringValue("ab"), []core.Value{core.IntValue(0)}, one)
	require.Equal(t, "not_assignable: type string does not support assignment via indexing or field access", err.Error())
	err = core.WriteNames(nil, core.NewDictValue(map[string]core.Value{}, false), []core.UnpackTarget{{Name: "a"}}, one)
	require.Equal(t, `invalid_selector: type dict has no property a`, err.Error())
}

// A non-record type below the embedder space that takes a selector write — a property Set, or an AssignNamedProperty
// hook of its own — is refused the name form with not_assignable before anything is written: the multi-write never
// runs a single write that could succeed. The descriptor is installed straight into the registry at a free builtin
// id (no builtin type takes a selector write today, TestBuiltinSelectorWrites) and restored afterwards by the registry reset.
func TestWriteNamesSelectorWriter(t *testing.T) {
	// not parallel: writes the type table directly (SetValueType takes embedder ids only, and an embedder type never
	// reaches the check under test), so it resets the registries around the writes (resetRegistry): the snapshot is
	// taken before them and the reset drops them
	resetRegistry(t)
	id := uint8(value.FirstUserDefinedType - 1)
	for builtinTypeIDs[id] {
		id--
	}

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
	t.Parallel()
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
	t.Parallel()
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
		value.ModuleUuid, value.ModuleRegex, value.ModuleCalendar,
	} {
		require.True(t, id >= 112 && id <= 143, "module type %d", id)
	}
	for _, id := range []uint8{
		value.ExecProcess, value.FinYearFraction, value.FinTieredRates, value.FinTieredCharges, value.FinDatedRates,
		value.FinDatedCharges, value.FsFile, value.RandGenerator, value.ExecCommand,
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
	t.Parallel()
	proto := &core.FunctionProto{
		Instructions:  bc.Instructions{{Op: opcodes.Return, Op1: 0}},
		SourceMap:     map[int]core.Pos{0: 7},
		NumLocals:     5,
		MaxStack:      2,
		NumParameters: 3,
		NamedResults:  2,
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

	// the optional parameters are a field of their own: a round trip keeps them, every truncation is refused, more
	// optional than fixed parameters is refused, and an empty template is the pair they make
	opt := *proto
	opt.NumOptional = 1
	opt.Info.Sig = core.MustSignature("(a, ?b, ...rest)")
	data, err = (&core.CompiledFunction{FunctionProto: &opt}).EncodeBinary()
	require.NoError(t, err)
	require.NoError(t, got.DecodeBinary(data))
	require.True(t, reflect.DeepEqual(opt, *got.FunctionProto), "%+v", *got.FunctionProto)
	for n := range len(data) {
		var cf core.CompiledFunction
		require.Error(t, cf.DecodeBinary(data[:n]), "truncated at %d", n)
	}
	field := slices.Concat(binary.AppendUint64(nil, 3), binary.AppendUint64(nil, 1)) // the slots, then the optional ones
	require.Equal(t, 1, bytes.Count(data, field))
	forged := slices.Concat(binary.AppendUint64(nil, 3), binary.AppendUint64(nil, 3))
	err = cf.DecodeBinary(bytes.Replace(data, field, forged, 1))
	require.True(t, err != nil && strings.Contains(err.Error(), "num optional 3 out of range"), "%v", err)
	forged = slices.Concat(binary.AppendUint64(nil, 3), binary.AppendUint64(nil, 1<<63))
	err = cf.DecodeBinary(bytes.Replace(data, field, forged, 1))
	require.True(t, err != nil && strings.Contains(err.Error(), "out of range"), "%v", err)
	opt.Info = core.FuncInfo{}
	data, err = (&core.CompiledFunction{FunctionProto: &opt}).EncodeBinary()
	require.NoError(t, err)
	require.NoError(t, cf.DecodeBinary(data))
	require.True(t, core.SignatureOf(1, true) == cf.Info.Sig, "%+v", cf.Info.Sig)
	opt.VarArgs, opt.NumOptional = false, 3 // all optional: the pair is 0+
	data, err = (&core.CompiledFunction{FunctionProto: &opt}).EncodeBinary()
	require.NoError(t, err)
	require.NoError(t, cf.DecodeBinary(data))
	require.True(t, core.SignatureOf(0, true) == cf.Info.Sig, "%+v", cf.Info.Sig)

	// the parameter checks are a field of their own: a round trip keeps them (-1: an untyped parameter), every
	// truncation is refused, an index past MaxInt32 is refused, never a panic
	typed := *proto
	typed.ParamChecks = []int{-1, 0x5EED07, 2}
	data, err = (&core.CompiledFunction{FunctionProto: &typed}).EncodeBinary()
	require.NoError(t, err)
	require.NoError(t, got.DecodeBinary(data))
	require.True(t, reflect.DeepEqual(typed, *got.FunctionProto), "%+v", *got.FunctionProto)
	for n := range len(data) {
		var cf core.CompiledFunction
		require.Error(t, cf.DecodeBinary(data[:n]), "truncated at %d", n)
	}
	mark := binary.AppendUint64(nil, 0x5EED07+1)
	require.Equal(t, 1, bytes.Count(data, mark))
	err = cf.DecodeBinary(bytes.Replace(data, mark, binary.AppendUint64(nil, 1<<63), 1))
	require.True(t, err != nil && strings.Contains(err.Error(), "parameter check 1"), "%v", err)

	// crafted layout and source map fields above MaxInt32 (a negative int once converted) are refused, never a
	// panic: with an empty template a negative NumParameters would reach SignatureOf with a negative arity
	marked := core.FunctionProto{
		Instructions:  proto.Instructions,
		SourceMap:     map[int]core.Pos{0x5EED0005: 0x5EED0006},
		NumLocals:     0x5EED0001,
		MaxStack:      0x5EED0002,
		NumParameters: 0x2EED0003, // with NamedResults, within NumLocals: a real layout
		NamedResults:  0x2EED0004,
		VarArgs:       true,
	}
	data, err = (&core.CompiledFunction{FunctionProto: &marked}).EncodeBinary()
	require.NoError(t, err)
	require.NoError(t, cf.DecodeBinary(data))
	for _, marker := range []uint64{0x5EED0001, 0x5EED0002, 0x2EED0003, 0x2EED0004, 0x5EED0005, 0x5EED0006} {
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
	t.Parallel()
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
	t.Parallel()
	x := core.IntValue(1)
	require.Equal(t, "<value-ptr:int>", core.NewValuePtrValue(&x).TypeName())
	require.Equal(t, "<value-ptr:nil>", core.NewValuePtrValue(nil).TypeName())
}

// A function's display name is its Name, or for an anonymous one "anonymous@" and its location spelled as a trace
// line spells it ("anonymous" alone with no location); the render and the wrong-count error use it.
func TestFuncInfoDisplayName(t *testing.T) {
	t.Parallel()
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
	one := []core.Value{core.IntValue(1)}
	require.Equal(t, "wrong_num_arguments: (anonymous@q.kvn:12:5) expected (a, b), got (int)", proto.ArgCountError(one).Error())
	proto.Info.Name = "x.h"
	require.Equal(t, "<compiled-function:x.h/2>", v.TypeName())
	three := []core.Value{core.NewStringValue("s"), core.Undefined, core.NewBytesValue([]byte("b"), true)}
	require.Equal(t, "wrong_num_arguments: (x.h) expected (a, b), got (string, undefined, bytes)", proto.ArgCountError(three).Error())
	bare := &core.FunctionProto{NumParameters: 2, VarArgs: true, Info: core.FuncInfo{Name: "f"}} // no template: the pair
	require.Equal(t, "wrong_num_arguments: (f) expected 1 or more arguments, got ()", bare.ArgCountError(nil).Error())
	// optional parameters: the arity counts the required ones, the pair is variadic, the render shows it
	opt := &core.FunctionProto{NumParameters: 3, NumOptional: 2, Info: core.FuncInfo{Name: "g"}}
	require.Equal(t, 1, opt.Arity())
	require.True(t, opt.IsVariadic())
	require.Equal(t, "<compiled-function:g/1+>", core.NewCompiledFunctionValue(opt, nil).TypeName())
	require.Equal(t, "wrong_num_arguments: (g) expected 1 or more arguments, got ()", opt.ArgCountError(nil).Error())
	// past 8 types the count error counts the others; the args are read, never changed
	many := make([]core.Value, 500)
	for i := range many {
		many[i] = core.IntValue(int64(i))
	}
	require.Equal(t, "wrong_num_arguments: (x.h) expected (a, b), got (int, int, int, int, int, int, int, int, …, 492 more)",
		proto.ArgCountError(many).Error())
	nine := many[:9]
	require.Equal(t, "wrong_num_arguments: (x.h) expected (a, b), got (int, int, int, int, int, int, int, int, …, 1 more)",
		proto.ArgCountError(nine).Error())
	require.Equal(t, "wrong_num_arguments: (x.h) expected (a, b), got (int, int, int, int, int, int, int, int)",
		proto.ArgCountError(many[:8]).Error())
	require.True(t, many[0].Type == value.Int && many[499].Data == 499)
}

// The single-read hooks answer three outcomes — the part, a miss (found false, nil error), or an error for what is
// not a miss — and never build a miss error themselves; MissError is the one that does.
func TestSingleReadOutcomes(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
		r, err := recv.Slice(nil, i(1), i(3), 0)
		ok(r, err, 2)
		r, err = recv.Slice(nil, i(-3), u, 0)
		ok(r, err, 3)
		r, err = recv.Slice(nil, i(3), i(3), 0)
		ok(r, err, 0)
		r, err = recv.Slice(nil, i(1), i(4), 0)
		raises(r, err, "index_out_of_bounds: (slice) end 4 out of range [-3, 3] for length 3")
		r, err = recv.Slice(nil, i(-4), u, 0)
		raises(r, err, "index_out_of_bounds: (slice) start -4 out of range")
		r, err = recv.Slice(nil, i(2), i(1), 0)
		raises(r, err, "index_out_of_bounds: (slice) start 2 is after end 1")
		r, err = recv.Slice(nil, i(1), i(99), core.SliceSoftHigh)
		ok(r, err, 2)
		r, err = recv.Slice(nil, i(-9), i(2), core.SliceSoftLow)
		ok(r, err, 2)
		r, err = recv.Slice(nil, i(-9), i(2), core.SliceSoftHigh) // the soft mark is per bound
		raises(r, err, "start -9 out of range")
		r, err = recv.Slice(nil, i(2), i(1), core.SliceSoftHigh)
		ok(r, err, 0)
		r, err = recv.Slice(nil, i(9), i(1), soft)
		ok(r, err, 0)
		r, err = recv.SliceStep(nil, u, u, i(-1), 0)
		ok(r, err, 3)
		r, err = recv.SliceStep(nil, i(2), i(0), i(-1), 0)
		ok(r, err, 2)
		r, err = recv.SliceStep(nil, i(0), i(2), i(-1), 0)
		raises(r, err, "index_out_of_bounds: (slice) start 0 is before end 2 for step -1")
		r, err = recv.SliceStep(nil, i(0), i(2), i(-1), core.SliceSoftLow)
		ok(r, err, 0)
		r, err = recv.SliceStep(nil, i(0), i(99), i(2), 0)
		raises(r, err, "end 99 out of range")
		r, err = recv.SliceStep(nil, i(0), i(99), i(2), core.SliceSoftHigh)
		ok(r, err, 2)
		r, err = recv.SliceStep(nil, i(2), i(-99), i(-1), core.SliceSoftHigh) // clamped past position 0: reaches it
		ok(r, err, 3)
		r, err = recv.SliceStep(nil, u, u, i(0), soft)
		raises(r, err, "step cannot be zero")
		r, err = recv.SliceStep(nil, i(1), i(3), u, 0) // an undefined step is the two-part slice
		ok(r, err, 2)
	}

	_, err := core.Undefined.Slice(nil, i(0), i(1), 0)
	require.True(t, err != nil && strings.Contains(err.Error(), "key_not_found: (slice) [0:1] not found in undefined"), "%v", err)
	_, err = core.Undefined.SliceStep(nil, u, u, i(2), 0)
	require.True(t, err != nil && strings.Contains(err.Error(), "key_not_found: (slice) [::2] not found in undefined"), "%v", err)
	r, err := core.Undefined.Slice(nil, i(0), i(1), core.SliceSoftHigh)
	require.NoError(t, err)
	require.Equal(t, value.Undefined, r.Type)
	r, err = core.Undefined.SliceStep(nil, i(0), i(1), i(2), core.SliceSoftLow)
	require.NoError(t, err)
	require.Equal(t, value.Undefined, r.Type)

	_, err = core.IntValue(5).Slice(nil, u, u, soft)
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
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	const tt = uint8(204)
	var hookErr error
	require.NoError(t, core.SetValueType(tt, "codec_hint", core.ValueTypeDescr{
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

// storeSample is one value of a type, named by the type name a declaration writes (the four kinds of function by
// their kind, so a cell names which).
type storeSample struct {
	name string // the type name of the value (function kinds: "function")
	what string // the cell's label
	v    core.Value
}

// storeSamples answers one value of every type a declaration names — a module's value through an embedder module
// registered at init — and of a host type and an iterator, which no builtin name accepts.
func storeSamples(t *testing.T) []storeSample {
	t.Helper()
	proto := &core.FunctionProto{NumParameters: 1, Info: core.FuncInfo{Name: "f", Sig: core.MustSignature("(x)")}}
	native := func(core.VM, []core.Value) (core.Value, error) { return core.Undefined, nil }
	return []storeSample{
		{"undefined", "undefined", core.Undefined},
		{"bool", "bool", core.True},
		{"byte", "byte", core.ByteValue('a')},
		{"rune", "rune", core.RuneValue('a')},
		{"int", "int", core.IntValue(97)},
		{"float", "float", core.FloatValue(2.5)},
		{"decimal", "decimal", core.NewDecimalValue(dec128.FromString("1.5"))},
		{"string", "string", core.NewStringValue("ab")},
		{"runes", "runes", core.NewRunesValue([]rune("ab"), false)},
		{"bytes", "bytes", core.NewBytesValue([]byte("ab"), false)},
		{"bytes", "bytes, frozen", core.NewBytesValue([]byte("ab"), true)},
		{"array", "array", core.NewArrayValue([]core.Value{core.IntValue(97)}, false)},
		{"dict", "dict", core.NewDictValue(map[string]core.Value{"a": core.IntValue(1)}, false)},
		{"record", "record", core.NewRecordValue(map[string]core.Value{"a": core.IntValue(1)}, false)},
		{"range", "range", core.NewIntRangeValue(0, 3, 1)},
		{"date", "date", core.DateValue(civil.Date{})},
		{"time", "time", core.NewTimeValue(time.Unix(0, 0).UTC())},
		{"uuid", "uuid", core.UUIDValue(uuid.UUID{})},
		{"error", "error", core.NewErrorValue(core.NewStringValue("x"), core.KindUser, errs.CategoryUser, false)},
		{"function", "compiled function", core.NewCompiledFunctionValue(proto, nil)},
		{"function", "builtin function", vm.BuiltinFunctions["len"]},
		{"function", "builtin closure", core.NewBuiltinClosureValue("c", core.MustSignature("(x)"), native)},
		{"function", "bound member", core.NewBoundMemberValue(core.NewArrayValue(nil, false), members.Len, "len")},
		{"module", "module", core.ModuleByType(samplesType).Value()},
		{"core_test.host", "host type", core.Value{Type: hostType}},
		{"", "array iterator", core.Value{Type: value.ArrayIterator}},
	}
}

// declaredTypeNames are the builtin type names a declaration writes, spelled as type_name answers them.
var declaredTypeNames = []string{"bool", "int", "float", "decimal", "byte", "rune", "string", "runes", "bytes", "array",
	"dict", "record", "range", "date", "time", "uuid", "error", "function", "module", "undefined"}

// The registry answers every builtin name with its ids — `function` its four kinds — and back; `any`, a frozen
// container's render name and the iterators' are no type names.
func TestTypeNameRegistryBuiltins(t *testing.T) {
	t.Parallel()
	want := map[string][]uint8{
		"undefined": {value.Undefined}, "bool": {value.Bool}, "byte": {value.Byte}, "rune": {value.Rune},
		"int": {value.Int}, "float": {value.Float}, "date": {value.Date}, "string": {value.String},
		"decimal": {value.Decimal}, "time": {value.Time}, "error": {value.Error}, "uuid": {value.UUID},
		"array": {value.Array}, "dict": {value.Dict}, "record": {value.Record}, "range": {value.IntRange},
		"bytes": {value.Bytes}, "runes": {value.Runes},
		"function": {value.BuiltinFunction, value.BuiltinClosure, value.CompiledFunction, value.BoundMember},
	}
	for _, name := range declaredTypeNames {
		ids, ok := core.LookupTypeName(name)
		require.True(t, ok, name)
		require.True(t, slices.Contains(core.TypeNames(), name), name)
		if name == "module" {
			continue // every registered module: TestTypeNameRegistryModules
		}
		require.True(t, slices.Equal(want[name], ids.IDs()), "%s: %v", name, ids.IDs())
		for _, id := range ids.IDs() {
			require.Equal(t, name, core.StaticTypeName(id))
		}
	}
	for _, name := range []string{"any", "immutable-array", "immutable-dict", "array-iterator", "range-iterator", "format-spec", "value-ptr", "Int", ""} {
		_, ok := core.LookupTypeName(name)
		require.False(t, ok, name)
	}
	require.Equal(t, "", core.StaticTypeName(value.ArrayIterator))
	require.Equal(t, "", core.StaticTypeName(value.FormatSpec))
	require.Equal(t, "", core.StaticTypeName(value.Reserved7))
}

// A host type registers once, under one static name: a builtin's, a reserved one, an empty one and one another type
// holds are refused (kind host) and leave nothing registered; an id registered already is refused, under its own
// name (the same registration repeated) as under another.
func TestTypeNameRegistryHost(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	descr := core.ValueTypeDescr{Name: func(core.Value) string { return "money" }}
	require.NoError(t, core.SetValueType(222, "core_test.money", descr))
	ids, ok := core.LookupTypeName("core_test.money")
	require.True(t, ok && ids == core.TypeIDsOf(222))
	require.Equal(t, "core_test.money", core.StaticTypeName(222))
	for _, name := range []string{"core_test.money", "core_test.cash"} {
		err := core.SetValueType(222, name, descr)
		require.True(t, errs.AsError(err) != nil && errs.AsError(err).Kind == errs.KindHost, name)
		require.Equal(t, `host: (SetValueType) type 222 is registered already, as "core_test.money": a type is registered once`, err.Error())
	}
	_, ok = core.LookupTypeName("core_test.cash")
	require.False(t, ok, "a refused registration binds no name")
	require.Equal(t, "core_test.money", core.StaticTypeName(222))

	for _, c := range []struct{ name, msg string }{
		{"core_test.money", `name "core_test.money" is already type 222`},
		{"int", `"int" is a builtin type's name`},
		{"function", `"function" is a builtin type's name`},
		{"module", `"module" is a builtin type's name`},
		{"undefined", `"undefined" is a builtin type's name`},
		{"any", `"any" is a reserved name`},
		{"immutable-array", `"immutable-array" is a reserved name`},
		{"array-iterator", `"array-iterator" is a reserved name`},
		{"", "a type needs a name"},
		// a name a declaration cannot write
		{"Money", `"Money" is no type name a declaration can write: dot-separated lowercase snake_case identifiers ([a-z_][a-z0-9_]*), no keyword`},
		{"my-type", `"my-type" is no type name`},
		{"acme..x", `"acme..x" is no type name`},
		{".x", `".x" is no type name`},
		{"x.", `"x." is no type name`},
		{"1x", `"1x" is no type name`},
		{"acme.if", `"acme.if" is no type name`},
		{"func", `"func" is no type name`},
		{"café", `"café" is no type name`},
		{"acme x", `"acme x" is no type name`},
	} {
		err := core.SetValueType(229, c.name, descr)
		require.Error(t, err, c.name)
		e := errs.AsError(err)
		require.True(t, e != nil && e.Kind == errs.KindHost, c.name)
		require.True(t, strings.HasPrefix(err.Error(), "host: (SetValueType) type 229: "+c.msg), err.Error())
		require.Equal(t, "<unknown:229>", core.Value{Type: 229}.TypeName(), c.name+": a refused type is not registered")
		require.Equal(t, "", core.StaticTypeName(229), c.name)
	}

	for _, name := range []string{"x", "_x", "x_1", "acme.account", "a.b.c_d"} {
		registry.Reset() // each name is 223's first registration
		require.NoError(t, core.SetValueType(223, name, descr), name)
	}
}

// A module registers its value's type under `module` and each type it owns under the name it declares it with,
// refusing the same names a host type is refused, and its ids and name once registered; a reset frees them.
func TestTypeNameRegistryModules(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	descr := core.ValueTypeDescr{Name: func(core.Value) string { return "core_test_mod.thing" }}
	require.NoError(t, core.NewModule(224, "core_test_mod", true).Type(225, "core_test_mod.thing", descr).Register())
	ids, ok := core.LookupTypeName("core_test_mod.thing")
	require.True(t, ok && ids == core.TypeIDsOf(225))
	mods, _ := core.LookupTypeName("module")
	require.True(t, mods.Has(224))
	require.Equal(t, "module", core.StaticTypeName(224))

	require.NoError(t, core.SetValueType(230, "core_test_mod2.taken", descr))
	positional := core.ValueTypeDescr{Positional: true}
	for _, c := range []struct {
		b   *core.ModuleBuilder
		msg string
	}{
		{core.NewModule(226, "core_test_mod2", true).Type(227, "core_test_mod.thing", descr), `type 227: name "core_test_mod.thing" does not start with "core_test_mod2."`},
		{core.NewModule(226, "core_test_mod2", true).Type(227, "int", descr), `type 227: name "int" does not start with "core_test_mod2."`},
		{core.NewModule(226, "core_test_mod2", true).Type(227, "core_test_mod2", descr), `type 227: name "core_test_mod2" does not start with "core_test_mod2."`},
		{core.NewModule(226, "core_test_mod2", true).Type(227, "", descr), `type 227: name "" does not start with "core_test_mod2."`},
		{core.NewModule(226, "core_test_mod2", true).Type(227, "core_test_mod2.Thing", descr), `type 227: "core_test_mod2.Thing" is no type name a declaration can write`},
		{core.NewModule(226, "core_test_mod2", true).Type(227, "core_test_mod2.taken", descr), `type 227: name "core_test_mod2.taken" is already type 230`},
		// every owned descriptor is checked before anything is installed: the good type 227 is not left behind
		{core.NewModule(226, "core_test_mod2", true).Type(227, "core_test_mod2.a", descr).Type(228, "core_test_mod2.b", positional), "type 228: Positional requires Len"},
		{core.NewModule(226, "core_test_mod2", true).Type(227, "core_test_mod2.a", descr).Type(228, "core_test_mod2.a", descr), `type 228: name "core_test_mod2.a" declared twice`},
		{core.NewModule(226, "core_test_mod2", true).Type(224, "core_test_mod2.a", descr), "type id 224 is module 'core_test_mod'"},
	} {
		err := c.b.Register()
		require.Error(t, err, c.msg)
		require.True(t, strings.HasPrefix(err.Error(), "host: (module core_test_mod2) "+c.msg), err.Error())
		require.True(t, core.ModuleByType(226) == nil, c.msg)
		require.Equal(t, "", core.StaticTypeName(226), c.msg)
		require.Equal(t, "", core.StaticTypeName(227), c.msg)
		require.Equal(t, "<unknown:227>", core.Value{Type: 227}.TypeName(), c.msg)
	}
	_, ok = core.LookupTypeName("core_test_mod2.a")
	require.False(t, ok, "a refused module binds no name")

	// a refused registration leaves nothing behind, functions included: the same registration is retried
	double := func(_ core.VM, args []core.Value) (core.Value, error) {
		return core.IntValue(int64(args[0].Data) * 2), nil
	}
	build := func(d core.ValueTypeDescr) *core.ModuleBuilder {
		return core.NewModule(226, "core_test_mod2", true).PureFn(members.Len, 0, "(x)", double).
			Type(227, "core_test_mod2.a", descr).Type(228, "core_test_mod2.b", d)
	}
	require.Error(t, build(positional).Register())
	require.NoError(t, build(descr).Register(), "a retry after a refused Register")
	require.Equal(t, "core_test_mod2.b", core.StaticTypeName(228))
	r, err := core.ModuleByType(226).Value().CallMember(nil, members.Len, "len", []core.Value{core.IntValue(4)})
	require.NoError(t, err)
	require.True(t, r == core.IntValue(8))

	// a module is registered once: the same module again, its name under another id, an owned id a host type holds
	for _, c := range []struct {
		b   *core.ModuleBuilder
		msg string
	}{
		{core.NewModule(224, "core_test_mod", true).Type(225, "core_test_mod.thing", descr), "host: (module core_test_mod) type id 224 is already module 'core_test_mod'"},
		{core.NewModule(233, "core_test_mod", true), "host: (module core_test_mod) name already registered"},
		{core.NewModule(233, "core_test_mod3", true).Type(230, "core_test_mod3.x", descr), "host: (module core_test_mod3) type id 230 is already a registered type"},
	} {
		err := c.b.Register()
		require.Error(t, err, c.msg)
		require.Equal(t, c.msg, err.Error())
	}
	require.True(t, core.ModuleByType(233) == nil)

	// a module's type and a module-owned type are the module's: SetValueType refuses both
	err = core.SetValueType(224, "core_test.over", descr)
	require.Equal(t, "host: (SetValueType) type 224 is module 'core_test_mod'", err.Error())
	err = core.SetValueType(225, "core_test.over", descr)
	require.Equal(t, "host: (SetValueType) type 225 is owned by module 'core_test_mod'", err.Error())
	require.Equal(t, "core_test_mod.thing", core.StaticTypeName(225))

	registry.Reset()
	_, ok = core.LookupTypeName("core_test_mod.thing")
	require.False(t, ok)
	mods, _ = core.LookupTypeName("module")
	require.False(t, mods.Has(224))
	require.Equal(t, "", core.StaticTypeName(224))
	require.True(t, core.ModuleByType(224) == nil && core.ModuleByType(226) == nil)
}

// The registries are registered once and sealed at their first use (the first compile, decode or run; here
// registry.Seal): the same registration repeated is refused by every registry, every registration after the seal
// is refused (a host error; SetHostVersion and member.Define panic), and a reset restores the registries as init
// left them and lifts the seal.
func TestRegistrySeal(t *testing.T) {
	// not parallel: registers and seals (resetRegistry)
	resetRegistry(t)
	descr := core.ValueTypeDescr{Name: func(core.Value) string { return "core_test.sealed" }}
	module := func(id uint8, name string) *core.ModuleBuilder { return core.NewModule(id, name, true) }
	panics := func(want string, f func()) {
		t.Helper()
		defer func() {
			p := recover()
			require.True(t, p != nil && strings.Contains(fmt.Sprint(p), want), "panic %v, want %q", p, want)
		}()
		f()
	}
	require.NoError(t, core.SetValueType(235, "core_test.sealed", descr))
	require.NoError(t, module(234, "core_test_seal_mod").Register())
	_, err := core.RegisterEnum("core_test_seal_enum", "a", "b")
	require.NoError(t, err)
	core.SetHostVersion(2, 1)
	member.Define(member.FirstUserDefined+600, "core_test_sealed_member")

	// the same registration repeated is refused
	err = core.SetValueType(235, "core_test.sealed", descr)
	require.Equal(t, `host: (SetValueType) type 235 is registered already, as "core_test.sealed": a type is registered once`, err.Error())
	err = module(234, "core_test_seal_mod").Register()
	require.Equal(t, "host: (module core_test_seal_mod) type id 234 is already module 'core_test_seal_mod'", err.Error())
	for origin, err := range map[string]error{
		"RegisterEnum": func() error { _, err := core.RegisterEnum("core_test_seal_enum", "a", "b"); return err }(),
		"RegisterEnumOf": func() error {
			_, err := core.RegisterEnumOf("core_test_seal_enum", core.EnumElementDecl{Identifier: "a"}, core.EnumElementDecl{Identifier: "b"})
			return err
		}(),
	} {
		e := errs.AsError(err)
		require.True(t, e != nil && e.Kind == errs.KindHost, "%s: %v", origin, err)
		require.Equal(t, "host: ("+origin+`) enum "core_test_seal_enum": the name is a registered enum's already: an enum is registered once`, err.Error())
	}
	panics(`(MustRegisterEnum) enum "core_test_seal_enum": the name is a registered enum's already`, func() { core.MustRegisterEnum("core_test_seal_enum", "a", "b") })
	panics("(SetHostVersion) the host version is 2.1 already: it is set once, at init", func() { core.SetHostVersion(2, 2) })
	panics("(SetHostVersion) the host version is 2.1 already: it is set once, at init", func() { core.SetHostVersion(2, 1) })
	panics("id already bound", func() { member.Define(member.FirstUserDefined+600, "core_test_sealed_member") })

	// after the seal every registration is refused
	registry.Seal()
	require.True(t, registry.Sealed())
	for origin, err := range map[string]error{
		"SetValueType":          core.SetValueType(236, "core_test.late", descr),
		"module core_test_late": module(237, "core_test_late").Register(),
		"RegisterEnum":          func() error { _, err := core.RegisterEnum("core_test_late_enum", "a"); return err }(),
		"RegisterEnumOf": func() error {
			_, err := core.RegisterEnumOf("core_test_late_enum", core.EnumElementDecl{Identifier: "a"})
			return err
		}(),
	} {
		e := errs.AsError(err)
		require.True(t, e != nil && e.Kind == errs.KindHost, "%s: %v", origin, err)
		require.Equal(t, "host: ("+origin+") "+registry.SealedMessage, err.Error())
	}
	require.True(t, core.StaticTypeName(236) == "" && core.ModuleByType(237) == nil)
	_, ok := core.LookupEnum("core_test_late_enum")
	require.False(t, ok, "a refused enum is not registered")
	panics("(SetHostVersion) "+registry.SealedMessage, func() { core.SetHostVersion(2, 1) })
	panics(registry.SealedMessage, func() { member.Define(member.FirstUserDefined+601, "core_test_late_member") })
	require.True(t, member.Lookup("core_test_late_member") == member.Unknown)

	// a reset restores the registries as init left them, and registration works again
	registry.Reset()
	require.False(t, registry.Sealed())
	_, ok = core.LookupTypeName("core_test.sealed")
	require.False(t, ok)
	require.True(t, core.StaticTypeName(235) == "" && core.ModuleByType(234) == nil)
	_, ok = core.LookupEnum("core_test_seal_enum")
	require.False(t, ok)
	require.True(t, core.HostVersion() == core.Version{})
	require.True(t, member.Lookup("core_test_sealed_member") == member.Unknown)
	require.Equal(t, "core_test.host", core.StaticTypeName(hostType), "init's registrations stay")
	require.True(t, member.Lookup("core_test_read") == tblRead, "init's member names stay")
	require.NoError(t, core.SetValueType(235, "core_test.sealed", descr))
	require.NoError(t, module(234, "core_test_seal_mod").Register())
	core.SetHostVersion(3, 0)
	member.Define(member.FirstUserDefined+600, "core_test_sealed_member")
}

// storeAccepts is design § 2, written out: what each declared builtin type accepts besides itself.
var storeAccepts = map[string][]string{
	"int":     {"byte", "bool"},
	"float":   {"int", "byte", "bool"},
	"decimal": {"int", "byte", "bool"},
	"string":  {"runes", "bytes", "rune", "byte"},
	"runes":   {"string", "bytes", "rune", "byte"},
	"bytes":   {"string", "runes", "rune", "byte"},
	"byte":    {"int", "rune", "bool"},
	"rune":    {"int", "byte"},
}

func mustTypeSet(t *testing.T, soft bool, names ...string) core.TypeSet {
	t.Helper()
	s, err := core.NewTypeSet(soft, names...)
	require.NoError(t, err, strings.Join(names, " | "))
	return s
}

var storeAtX = core.StoreSite{Form: core.StoreVariable, Name: "x"}

// Every cell of the widening table: each declared builtin type given a value of every type accepts its own type as
// is, the types § 2 lists converted (a new value of the declared type), and refuses every other type —
// undefined included — with invalid_type; AcceptsType answers the same.
func TestTypeSetStoreCells(t *testing.T) {
	converted := map[[2]string]core.Value{
		{"int", "byte"}: core.IntValue(97), {"int", "bool"}: core.IntValue(1),
		{"float", "int"}: core.FloatValue(97), {"float", "byte"}: core.FloatValue(97), {"float", "bool"}: core.FloatValue(1),
		{"decimal", "int"}: core.NewDecimalValue(dec128.FromInt64(97)), {"decimal", "byte"}: core.NewDecimalValue(dec128.FromInt64(97)),
		{"decimal", "bool"}: core.NewDecimalValue(dec128.FromInt64(1)),
		{"string", "runes"}: core.NewStringValue("ab"), {"string", "bytes"}: core.NewStringValue("ab"),
		{"string", "rune"}: core.NewStringValue("a"), {"string", "byte"}: core.NewStringValue("a"),
		{"runes", "string"}: core.NewRunesValue([]rune("ab"), false), {"runes", "bytes"}: core.NewRunesValue([]rune("ab"), false),
		{"runes", "rune"}: core.NewRunesValue([]rune("a"), false), {"runes", "byte"}: core.NewRunesValue([]rune("a"), false),
		{"bytes", "string"}: core.NewBytesValue([]byte("ab"), false), {"bytes", "runes"}: core.NewBytesValue([]byte("ab"), false),
		{"bytes", "rune"}: core.NewBytesValue([]byte("a"), false), {"bytes", "byte"}: core.NewBytesValue([]byte("a"), false),
		{"byte", "int"}: core.ByteValue(97), {"byte", "rune"}: core.ByteValue(97), {"byte", "bool"}: core.ByteValue(1),
		{"rune", "int"}: core.RuneValue(97), {"rune", "byte"}: core.RuneValue(97),
	}
	samples := storeSamples(t)
	for _, declared := range append(slices.Clone(declaredTypeNames), "core_test.host") {
		set := mustTypeSet(t, false, declared)
		ids, _ := core.LookupTypeName(declared)
		for _, s := range samples {
			cell := declared + " ← " + s.what
			got, err := set.Store(s.v, storeAtX)
			switch {
			case ids.Has(s.v.Type):
				require.NoError(t, err, cell)
				require.True(t, got == s.v, cell+": stored as is")
			case slices.Contains(storeAccepts[declared], s.name):
				require.NoError(t, err, cell)
				want := converted[[2]string{declared, s.name}]
				require.True(t, ids.Has(got.Type), cell+": "+got.TypeName())
				require.True(t, got.Equal(want), "%s: got %s, want %s", cell, got, want)
				require.False(t, got.Ptr != nil && got.Ptr == s.v.Ptr, cell+": a converted value is a new value")
			default:
				require.Error(t, err, cell)
				got := s.name // the static name, as a declaration writes it; a type with none by its value's name
				if got == "" {
					got = s.v.TypeName()
				}
				require.Equal(t, "invalid_type: (x) expects type "+declared+", got "+got, err.Error())
			}
			require.Equal(t, err == nil, set.AcceptsType(s.v.Type), cell+": AcceptsType")
		}
	}
	// a converted bytes / runes is its own mutable copy
	b := core.NewBytesValue([]byte("ab"), true)
	r, err := mustTypeSet(t, false, "runes").Store(b, storeAtX)
	require.NoError(t, err)
	require.False(t, r.Immutable)
	str := core.NewStringValue("ab")
	bs, err := mustTypeSet(t, false, "bytes").Store(str, storeAtX)
	require.NoError(t, err)
	require.False(t, bs.Immutable)
	(*core.Bytes)(bs.Ptr).Elements[0] = 'z'
	require.Equal(t, `"ab"`, str.String(), "the stored bytes are a copy")
}

// The per-value checks of an accepted type: byte holds an int in 0…255, rune an int in the rune domain, float an
// int within ±2^53; a byte and a rune convert by their text — a byte 128…255 is its octet escape, a rune is a byte
// when ASCII or an escape. Past them the store raises invalid_value.
func TestTypeSetStoreRanges(t *testing.T) {
	t.Parallel()
	cells := []struct {
		declared string
		v        core.Value
		want     core.Value
		msg      string
	}{
		{"byte", core.IntValue(0), core.ByteValue(0), ""},
		{"byte", core.IntValue(255), core.ByteValue(255), ""},
		{"byte", core.IntValue(256), core.Undefined, "invalid_value: (x) byte value out of range [0, 255]: 256"},
		{"byte", core.IntValue(-1), core.Undefined, "invalid_value: (x) byte value out of range [0, 255]: -1"},
		{"byte", core.RuneValue(0), core.ByteValue(0), ""},
		{"byte", core.RuneValue(0x7F), core.ByteValue(0x7F), ""},
		{"byte", core.RuneValue(0x80), core.Undefined, "invalid_value: (x) cannot convert rune to byte: '\\u0080' is neither ASCII nor an octet escape"},
		{"byte", core.RuneValue(0xFF), core.Undefined, "invalid_value: (x) cannot convert rune to byte: 'ÿ' is neither ASCII nor an octet escape"},
		{"byte", core.RuneValue(0x100), core.Undefined, "invalid_value: (x) cannot convert rune to byte: 'Ā' is neither ASCII nor an octet escape"},
		{"byte", core.RuneValue(0xDC80), core.ByteValue(0x80), ""},
		{"byte", core.RuneValue(0xDCFF), core.ByteValue(0xFF), ""},
		{"rune", core.IntValue(0x10FFFF), core.RuneValue(0x10FFFF), ""},
		{"rune", core.IntValue(0xDCFF), core.RuneValue(0xDCFF), ""}, // an octet escape is a rune
		{"rune", core.IntValue(0x110000), core.Undefined, "invalid_value: (x) rune value out of range (not a code point): 1114112"},
		{"rune", core.IntValue(0xD800), core.Undefined, "invalid_value: (x) rune value out of range (not a code point): 55296"},
		{"rune", core.IntValue(-1), core.Undefined, "invalid_value: (x) rune value out of range (not a code point): -1"},
		{"rune", core.ByteValue(0), core.RuneValue(0), ""},
		{"rune", core.ByteValue(0x7F), core.RuneValue(0x7F), ""},
		{"rune", core.ByteValue(0x80), core.RuneValue(0xDC80), ""},
		{"rune", core.ByteValue(200), core.RuneValue(0xDCC8), ""},
		{"rune", core.ByteValue(0xFF), core.RuneValue(0xDCFF), ""},
		{"float", core.IntValue(1 << 53), core.FloatValue(1 << 53), ""},
		{"float", core.IntValue(-(1 << 53)), core.FloatValue(-(1 << 53)), ""},
		{"float", core.IntValue(1<<53 + 1), core.Undefined, "invalid_value: (x) is not exactly representable as a float, got 9007199254740993"},
		{"float", core.IntValue(-(1<<53 + 1)), core.Undefined, "invalid_value: (x) is not exactly representable as a float, got -9007199254740993"},
	}
	for _, c := range cells {
		got, err := mustTypeSet(t, false, c.declared).Store(c.v, storeAtX)
		cell := c.declared + " ← " + c.v.String()
		if c.msg == "" {
			require.NoError(t, err, cell)
			require.True(t, got.Type == c.want.Type && got.Equal(c.want), "%s: got %s", cell, got)
			continue
		}
		require.Error(t, err, cell)
		require.Equal(t, c.msg, err.Error())
		require.True(t, mustTypeSet(t, false, c.declared).AcceptsType(c.v.Type), cell+": the type is accepted, the value is not")
	}
}

// Several types: an exact member first, else the first listed type that accepts the value's TYPE, converted — never a
// rank of widenings, never the particular value (300 into byte | float picks byte and raises).
func TestTypeSetStoreSeveral(t *testing.T) {
	t.Parallel()
	cells := []struct {
		declared []string
		v        core.Value
		want     core.Value
		msg      string
	}{
		// design § 3 "Several types"
		{[]string{"float", "int"}, core.IntValue(3), core.IntValue(3), ""},
		{[]string{"float", "int"}, core.FloatValue(3), core.FloatValue(3), ""},
		{[]string{"int", "string"}, core.True, core.IntValue(1), ""},
		{[]string{"float", "decimal"}, core.IntValue(3), core.FloatValue(3), ""},
		{[]string{"decimal", "float"}, core.IntValue(3), core.NewDecimalValue(dec128.FromInt64(3)), ""},
		// exact before order
		{[]string{"runes", "string"}, core.NewStringValue("ab"), core.NewStringValue("ab"), ""},
		{[]string{"bytes", "int", "byte"}, core.ByteValue(7), core.ByteValue(7), ""},
		// declared order among widenings
		{[]string{"int", "float"}, core.ByteValue(7), core.IntValue(7), ""},
		{[]string{"float", "int"}, core.ByteValue(7), core.FloatValue(7), ""},
		{[]string{"string", "int"}, core.ByteValue(97), core.NewStringValue("a"), ""},
		// chosen by type: the range of the chosen member raises, no fall-through
		{[]string{"byte", "float"}, core.IntValue(300), core.Undefined, "invalid_value: (x) byte value out of range [0, 255]: 300"},
		{[]string{"float", "decimal"}, core.IntValue(1<<53 + 1), core.Undefined, "invalid_value: (x) is not exactly representable as a float, got 9007199254740993"},
		// refused by every member
		{[]string{"int", "string"}, core.FloatValue(1.5), core.Undefined, "invalid_type: (x) expects type int | string, got float"},
		{[]string{"date", "time"}, core.Undefined, core.Undefined, "invalid_type: (x) expects type date | time, got undefined"},
	}
	for _, c := range cells {
		cell := strings.Join(c.declared, " | ") + " ← " + c.v.String()
		got, err := mustTypeSet(t, false, c.declared...).Store(c.v, storeAtX)
		if c.msg == "" {
			require.NoError(t, err, cell)
			require.True(t, got.Type == c.want.Type && got.Equal(c.want), "%s: got %s (%s)", cell, got, got.TypeName())
			continue
		}
		require.Error(t, err, cell)
		require.Equal(t, c.msg, err.Error())
	}
}

// undefined is stored only by a soft set (`?`), by Any and by a set listing `undefined`; Any stores every value as is
// and converts nothing.
func TestTypeSetStoreAbsence(t *testing.T) {
	soft := mustTypeSet(t, true, "int")
	got, err := soft.Store(core.Undefined, storeAtX)
	require.NoError(t, err)
	require.True(t, got == core.Undefined)
	got, err = soft.Store(core.True, storeAtX)
	require.NoError(t, err)
	require.True(t, got == core.IntValue(1), "a soft set converts as any set does")
	_, err = soft.Store(core.NewStringValue("a"), storeAtX)
	require.Equal(t, "invalid_type: (x) expects type int, got string", err.Error())
	require.True(t, soft.AcceptsType(value.Undefined))

	_, err = mustTypeSet(t, false, "int").Store(core.Undefined, storeAtX)
	require.Equal(t, "invalid_type: (x) expects type int, got undefined", err.Error())
	require.False(t, mustTypeSet(t, false, "int").AcceptsType(value.Undefined))

	none := mustTypeSet(t, false, "undefined")
	_, err = none.Store(core.Undefined, storeAtX)
	require.NoError(t, err)
	_, err = none.Store(core.IntValue(1), storeAtX)
	require.Equal(t, "invalid_type: (x) expects type undefined, got int", err.Error())

	for _, s := range []bool{false, true} {
		anySet := mustTypeSet(t, s, "any")
		require.True(t, anySet.Any)
		for _, sample := range storeSamples(t) {
			got, err := anySet.Store(sample.v, storeAtX)
			require.NoError(t, err, sample.what)
			require.True(t, got == sample.v, sample.what+": any converts nothing")
			require.True(t, anySet.AcceptsType(sample.v.Type), sample.what)
		}
	}
}

// The refusal's three message forms (variable, argument, result) and the range refusal's prefix, built in one place;
// the declared set renders as its members' names joined by " | ", `any` for none.
func TestTypeSetStoreMessages(t *testing.T) {
	t.Parallel()
	set := mustTypeSet(t, false, "int")
	cases := []struct {
		at   core.StoreSite
		v    core.Value
		kind string
		msg  string
	}{
		{core.StoreSite{Form: core.StoreVariable, Name: "n"}, core.NewStringValue("a"), errs.KindInvalidType, "(n) expects type int, got string"},
		{core.StoreSite{Form: core.StoreArgument, Func: "pad", Name: "width"}, core.NewStringValue("a"), errs.KindInvalidArgumentType, "(pad) argument width expects type int, got string"},
		{core.StoreSite{Form: core.StoreResult, Func: "pad"}, core.FloatValue(1.5), errs.KindInvalidType, "(pad) result expects type int, got float"},
		{core.StoreSite{Form: core.StoreArgument, Func: "pad", Name: "width"}, core.Undefined, errs.KindInvalidArgumentType, "(pad) argument width expects type int, got undefined"},
		{core.StoreSite{Form: core.StoreResult, Func: "divmod", Name: "q"}, core.NewStringValue("a"), errs.KindInvalidType, "(divmod) result q expects type int, got string"},
		// the "got" side is the static type name
		{core.StoreSite{Form: core.StoreVariable, Name: "n"}, core.NewBytesValue([]byte("ab"), true), errs.KindInvalidType, "(n) expects type int, got bytes"},
		{core.StoreSite{Form: core.StoreVariable, Name: "n"}, core.NewArrayValue(nil, true), errs.KindInvalidType, "(n) expects type int, got array"},
		{core.StoreSite{Form: core.StoreVariable, Name: "n"}, core.NewBuiltinClosureValue("c", core.MustSignature("(x)"), nil), errs.KindInvalidType, "(n) expects type int, got function"},
	}
	for _, c := range cases {
		_, err := set.Store(c.v, c.at)
		e := errs.AsError(err)
		require.True(t, e != nil && e.Recoverable, c.msg)
		require.Equal(t, c.kind, e.Kind)
		require.Equal(t, c.msg, e.Message)
		require.Equal(t, c.msg, core.NewStoreError(c.at, set, c.v).Message)
	}
	byteSet := mustTypeSet(t, false, "byte")
	for at, msg := range map[core.StoreSite]string{
		{Form: core.StoreVariable, Name: "b"}:                 "(b) byte value out of range [0, 255]: 300",
		{Form: core.StoreArgument, Func: "pad", Name: "fill"}: "(pad) argument fill byte value out of range [0, 255]: 300",
		{Form: core.StoreResult, Func: "pad"}:                 "(pad) result byte value out of range [0, 255]: 300",
		{Form: core.StoreResult, Func: "divmod", Name: "q"}:   "(divmod) result q byte value out of range [0, 255]: 300",
	} {
		_, err := byteSet.Store(core.IntValue(300), at)
		e := errs.AsError(err)
		require.True(t, e != nil && e.Kind == errs.KindInvalidValue && e.Recoverable, msg)
		require.Equal(t, msg, e.Message)
	}

	require.Equal(t, "int | string", mustTypeSet(t, false, "int", "string").String())
	require.Equal(t, "int", mustTypeSet(t, true, "int").String(), "the ? belongs to the name")
	require.Equal(t, "function | module", mustTypeSet(t, false, "function", "module").String())
	require.Equal(t, "any", mustTypeSet(t, false, "any").String())
	require.Equal(t, "core_test.host", mustTypeSet(t, false, "core_test.host").String())
	for _, names := range [][]string{{}, {"nope"}, {"any", "int"}, {"int", "any"}, {"immutable-array"}} {
		_, err := core.NewTypeSet(false, names...)
		require.Error(t, err, strings.Join(names, " | "))
	}
}

// An int too large to be exactly a float reads the same wherever it is refused: the float parameter reader and a
// declared float slot's argument store answer one message.
func TestFloatRangeOneWording(t *testing.T) {
	t.Parallel()
	n := core.IntValue(1<<53 + 1)
	_, readErr := core.FloatArg("f", "x", n)
	_, storeErr := mustTypeSet(t, false, "float").Store(n, core.StoreSite{Form: core.StoreArgument, Func: "f", Name: "x"})
	require.Equal(t, "invalid_value: (f) argument x is not exactly representable as a float, got 9007199254740993", readErr.Error())
	require.Equal(t, readErr.Error(), storeErr.Error())
}

// A type listed again is dropped, keeping each type's first place; the set stores and renders as the shorter list.
func TestTypeSetDuplicates(t *testing.T) {
	t.Parallel()
	set := mustTypeSet(t, false, "string", "int", "string", "int")
	require.Equal(t, 2, len(set.Members))
	require.Equal(t, "string | int", set.String())
	require.True(t, slices.Equal(set.Members, mustTypeSet(t, false, "string", "int").Members))
	got, err := set.Store(core.True, storeAtX)
	require.NoError(t, err)
	require.True(t, got == core.IntValue(1))
	require.Equal(t, "module", mustTypeSet(t, false, "module", "module").String())
}

// The zero TypeSet is no declared type: a store into it that finds nothing to store is a fatal internal error.
func TestTypeSetZero(t *testing.T) {
	t.Parallel()
	_, err := core.TypeSet{}.Store(core.IntValue(1), storeAtX)
	e := errs.AsError(err)
	require.True(t, e != nil && e.Kind == errs.KindInternal && !e.Recoverable, "%v", err)
	_, err = core.TypeSet{Soft: true}.Store(core.Undefined, storeAtX)
	require.True(t, errs.AsError(err).Kind == errs.KindInternal)
}

// `module` is every module type at the time of the store, a module registered after the set was built included;
// another member's ids are fixed.
func TestTypeSetModuleIsLive(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	set := mustTypeSet(t, false, "module")
	require.False(t, set.AcceptsType(231))
	require.NoError(t, core.NewModule(231, "core_test_late", true).Register())
	m := core.ModuleByType(231).Value()
	got, err := set.Store(m, storeAtX)
	require.NoError(t, err)
	require.True(t, got == m)
	require.True(t, set.AcceptsType(231))
	_, err = mustTypeSet(t, false, "function").Store(m, storeAtX)
	require.Equal(t, "invalid_type: (x) expects type function, got module", err.Error())
}

// TestMapGrowthMatchesFootprint pins MapGrowth's fast path (one entry below a step of MapFootprint's model is
// MapEntrySize, decided without computing the model) against the model itself, across the group, the table
// doublings and the splits.
func TestMapGrowthMatchesFootprint(t *testing.T) {
	t.Parallel()
	for n := 0; n < 300_000; n++ {
		want := max(core.MapEntrySize, core.MapFootprint(n+1, 0)-core.MapFootprint(n, 0))
		if got := core.MapGrowth(n, 1); got != want {
			t.Fatalf("MapGrowth(%d, 1) = %d, want %d", n, got, want)
		}
	}
	require.Equal(t, core.MapFootprint(1000, 0)-core.MapFootprint(0, 0), core.MapGrowth(0, 1000))
}
