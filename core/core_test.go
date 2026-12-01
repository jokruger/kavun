package core_test

import (
	"bytes"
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

	p, err := v.AccessProperty(nil, member.Unknown, "core_test_read")
	require.NoError(t, err)
	require.Equal(t, `"prop:core_test_read"`, p.String())
	_, err = v.AccessProperty(nil, member.Unknown, "nope")
	require.Error(t, err, "default AccessNamedProperty refuses")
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
