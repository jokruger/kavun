package kavun_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/compiler"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/member/members"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/registry"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/vm"
)

var (
	MyCounter             = kavun.UserDefinedType + 1
	MyCustomNumber        = kavun.UserDefinedType + 2
	MyStringArray         = kavun.UserDefinedType + 3
	MyStringCircle        = kavun.UserDefinedType + 4
	MyStringDict          = kavun.UserDefinedType + 5
	MyStringArrayIterator = kavun.UserDefinedType + 6
	MyBox                 = kavun.UserDefinedType + 7
	MyPanicker            = kavun.UserDefinedType + 8
	MyTabled              = kavun.UserDefinedType + 9
	MyHooked              = kavun.UserDefinedType + 10
)

// A member name the embedder binds for its own type, in the embedder range. Its other member, label, reuses the
// builtin id: an embedder may declare entries under builtin ids as well as its own.
const (
	memberScaled = member.FirstUserDefined
	memberLabel  = member.FirstUserDefined + 1
)

func NewCounterValue(val int64) core.Value {
	o := &Counter{value: val}
	return core.Value{Type: MyCounter, Ptr: unsafe.Pointer(o)}
}

func NewCustomNumberValue(val int64) core.Value {
	o := &CustomNumber{value: val}
	return core.Value{Type: MyCustomNumber, Ptr: unsafe.Pointer(o)}
}

func NewStringArrayValue(vals []string) core.Value {
	o := &StringArray{Value: vals}
	return core.Value{Type: MyStringArray, Ptr: unsafe.Pointer(o)}
}

func NewStringCircleValue(vals []string) core.Value {
	o := &StringCircle{Value: vals}
	return core.Value{Type: MyStringCircle, Ptr: unsafe.Pointer(o)}
}

func NewStringDictValue(vals map[string]string) core.Value {
	o := &StringDict{Value: vals}
	return core.Value{Type: MyStringDict, Ptr: unsafe.Pointer(o)}
}

func NewBoxValue(inner core.Value) core.Value {
	o := &Box{inner: inner}
	return core.Value{Type: MyBox, Ptr: unsafe.Pointer(o)}
}

func NewStringArrayIteratorValue(arr *StringArray) core.Value {
	o := &StringArrayIterator{strArr: arr, idx: 0}
	return core.Value{Type: MyStringArrayIterator, Ptr: unsafe.Pointer(o)}
}

type Counter struct {
	value int64
}

func toCounter(v core.Value) *Counter {
	if v.Type != MyCounter {
		panic(fmt.Sprintf("invalid type: expected Counter, got %s", v.TypeName()))
	}
	return (*Counter)(v.Ptr)
}

type CustomNumber struct {
	value int64
}

func toCustomNumber(v core.Value) *CustomNumber {
	if v.Type != MyCustomNumber {
		panic(fmt.Sprintf("invalid type: expected CustomNumber, got %s", v.TypeName()))
	}
	return (*CustomNumber)(v.Ptr)
}

// Box wraps any single Value and is deliberately "compatible" with every other type: it compares
// equal to whatever it wraps and applies operators to the wrapped value. Its whole reason to exist is
// to exercise the delegate paths from the *builtin* side — nothing in core/*.go can name MyBox, so
// every `builtin == box` / `builtin op box` row can only ever work if the builtin's own hook
// delegates to the type it doesn't recognize. See docs/extending_types.md.
type Box struct {
	inner core.Value
}

func toBox(v core.Value) *Box {
	if v.Type != MyBox {
		panic(fmt.Sprintf("invalid type: expected Box, got %s", v.TypeName()))
	}
	return (*Box)(v.Ptr)
}

type StringArray struct {
	Value []string
}

func toStringArray(v core.Value) *StringArray {
	if v.Type != MyStringArray {
		panic(fmt.Sprintf("invalid type: expected StringArray, got %s", v.TypeName()))
	}
	return (*StringArray)(v.Ptr)
}

type StringCircle struct {
	Value []string
}

func toStringCircle(v core.Value) *StringCircle {
	if v.Type != MyStringCircle {
		panic(fmt.Sprintf("invalid type: expected StringCircle, got %s", v.TypeName()))
	}
	return (*StringCircle)(v.Ptr)
}

type StringDict struct {
	Value map[string]string
}

func toStringDict(v core.Value) *StringDict {
	if v.Type != MyStringDict {
		panic(fmt.Sprintf("invalid type: expected StringDict, got %s", v.TypeName()))
	}
	return (*StringDict)(v.Ptr)
}

type StringArrayIterator struct {
	strArr *StringArray
	idx    int
}

func toStringArrayIterator(v core.Value) *StringArrayIterator {
	if v.Type != MyStringArrayIterator {
		panic(fmt.Sprintf("invalid type: expected StringArrayIterator, got %s", v.TypeName()))
	}
	return (*StringArrayIterator)(v.Ptr)
}

// NewPanickerValue answers a value whose every hook panics — a stand-in for a defective host type, used to pin that
// the runtime contains such a panic instead of letting it cross into the host process.
func NewPanickerValue() core.Value {
	return core.Value{Type: MyPanicker, Ptr: unsafe.Pointer(&Panicker{})}
}

type Panicker struct{}

// mustRegister panics on a refused registration at init: a test setup mistake.
func mustRegister(err error) {
	if err != nil {
		panic(err)
	}
}

// hostLevel is the embedder enum the tests register.
var hostLevel *core.Enum

func init() {
	// an embedder with its own types sets its host version beside registering them (bytecode codec, docs/embedding.md)
	core.SetHostVersion(1, 0)

	// an embedder's enum: named globally, as rounding is (TestRegisteredEnums)
	hostLevel = core.MustRegisterEnum("host_level", "low", "mid", "high")
	testEnums["host_level"] = true

	member.Define(memberScaled, "scaled")
	member.Define(memberLabel, "label")

	// Register Tabled — an int wrapper whose members are table entries: scaled under the embedder's own id, the
	// label property under the builtin id, raw answered by name.
	mustRegister(core.SetValueType(MyTabled, "tabled", core.ValueTypeDescr{
		Name:   func(core.Value) string { return "tabled" },
		String: func(v core.Value) string { return fmt.Sprintf("tabled(%d)", int64(v.Data)) },
		Methods: []core.Method{
			memberScaled: core.NewPureMethod("(x)", func(_ core.VM, v core.Value, id member.ID, args []core.Value) (core.Value, error) {
				n, ok := args[0].AsInt()
				if !ok {
					return core.Undefined, errs.NewInvalidArgumentTypeError(id.String(), "x", "int", args[0].TypeName())
				}
				return core.IntValue(int64(v.Data) * n), nil
			}),
			// conversion entries (registration holds them pure, with the template ([default])): the free form calls them
			members.String: core.NewPureMethod("([default])", func(_ core.VM, v core.Value, _ member.ID, args []core.Value) (core.Value, error) {
				return core.ConvMember("string", "tabled", args, true, core.NewStringValue(fmt.Sprintf("member:%d", int64(v.Data))))
			}),
			members.Array: core.NewPureMethod("([default])", func(_ core.VM, v core.Value, _ member.ID, args []core.Value) (core.Value, error) {
				return core.ConvMember("array", "tabled", args, true, core.NewArrayValue([]core.Value{core.NewStringValue("member"), v}, false))
			}),
		},
		// the hook the free int(x) falls back to, since the type has no int entry
		AsInt: func(v core.Value) (int64, bool) { return int64(v.Data), true },
		Properties: []core.Property{
			memberLabel: core.NewPureProperty(func(_ core.VM, v core.Value, _ member.ID) (core.Value, error) {
				return core.NewStringValue(fmt.Sprintf("#%d", int64(v.Data))), nil
			}, nil),
		},
		// raw is a name-path member, so the type binds it itself; scaled binds through its table entry
		AccessNamedProperty: func(_ core.VM, v core.Value, name string) (core.Value, bool, error) {
			if name == "raw" {
				return core.NewBoundMemberValue(v, member.Unknown, name), true, nil
			}
			return core.Undefined, false, nil // a miss: the VM raises it
		},
		CallNamedMethod: func(_ core.VM, v core.Value, name string, args []core.Value) (core.Value, error) {
			if name == "raw" && len(args) == 0 {
				return core.IntValue(int64(v.Data)), nil
			}
			return core.Undefined, errs.NewInvalidMethodError(name, "tabled")
		},
	}))

	// Register Hooked — no Methods table: the free conversions reach it through its hooks only. AsArray answers
	// [n, n + 1] for a positive n and declines otherwise. EncodeJSON answers by n (TestEmbedderTypeJSON): 1 a nested
	// object, 2 an unfinished one, 3 an object with a duplicate name, 4 a string with invalid UTF-8, 5 a raw
	// float; any other n refuses.
	mustRegister(core.SetValueType(MyHooked, "hooked", core.ValueTypeDescr{
		Name:   func(core.Value) string { return "hooked" },
		String: func(v core.Value) string { return fmt.Sprintf("hooked(%d)", int64(v.Data)) },
		Equal:  func(v core.Value, r core.Value, _ bool) bool { return r.Type == MyHooked && r.Data == v.Data },
		AsString: func(v core.Value) (string, bool) {
			return fmt.Sprintf("hook:%d", int64(v.Data)), true
		},
		AsArray: func(v core.Value) ([]core.Value, bool) {
			if n := int64(v.Data); n > 0 {
				return []core.Value{core.IntValue(n), core.IntValue(n + 1)}, true
			}
			return nil, false
		},
		EncodeJSON: func(v core.Value) ([]byte, error) { // PURE by contract
			switch v.Data {
			case 1:
				return []byte(` {"x":[1,{"y":2}],"e":{}} `), nil
			case 2:
				return []byte(`{"x":`), nil
			case 3:
				return []byte(`{"a":1,"a":2}`), nil
			case 4:
				return []byte("\"\xff\""), nil
			case 5:
				return []byte(`3.0`), nil
			case 7:
				return []byte(`{"s":"a\udcffb","t":"\u0041\u00e9"}`), nil
			case 8:
				return []byte(`["\ud800"]`), nil
			}
			return nil, errs.NewNoJSONEncodingError(v.TypeName())
		},
	}))

	// Register Counter
	mustRegister(core.SetValueType(MyCounter, "counter", core.ValueTypeDescr{
		Interface: func(v core.Value) any { return toCounter(v) },
		Name:      func(v core.Value) string { return "counter" },
		String:    func(v core.Value) string { return fmt.Sprintf("Counter(%d)", toCounter(v).value) },
		AsString:  func(v core.Value) (string, bool) { return v.String(), true },
		BinaryOp: func(vm core.VM, v core.Value, rhs core.Value, op token.Token, _ bool) (core.Value, error) {
			if rhs.Type == value.Int {
				o := toCounter(v)
				switch op {
				case tokens.Add:
					return NewCounterValue(o.value + int64(rhs.Data)), nil
				case tokens.Sub:
					return NewCounterValue(o.value - int64(rhs.Data)), nil
				}
			}
			if rhs.Type == MyCounter {
				o := toCounter(v)
				r := toCounter(rhs)
				switch op {
				case tokens.Add:
					return NewCounterValue(o.value + r.value), nil
				case tokens.Sub:
					return NewCounterValue(o.value - r.value), nil
				}
			}
			return core.Undefined, errors.New("invalid operator")
		},
		IsTrue: func(v core.Value) (bool, error) { return toCounter(v).value != 0, nil },
		Equal: func(v core.Value, r core.Value, _ bool) bool {
			if r.Type != MyCounter {
				return false
			}
			return toCounter(v).value == toCounter(r).value
		},
		Copy: func(vm core.VM, v core.Value, _ bool) (core.Value, error) {
			return NewCounterValue(toCounter(v).value), nil
		},
		Call: func(vm core.VM, v core.Value, args []core.Value) (core.Value, error) {
			return core.IntValue(toCounter(v).value), nil
		},
		IsCallable: func(v core.Value) bool { return true },
		// IMPURE: c.value = n sets the count — a selector write, but no multi-write (no AssignIndexMany)
		AssignNamedProperty: func(_ core.VM, v core.Value, name string, r core.Value) error {
			n, ok := r.AsInt()
			if name != "value" || !ok {
				return errs.NewNotAssignableError(v.TypeName())
			}
			toCounter(v).value = n
			return nil
		},
	}))

	// Register CustomNumber
	mustRegister(core.SetValueType(MyCustomNumber, "number", core.ValueTypeDescr{
		Name:   func(v core.Value) string { return "Number" },
		String: func(v core.Value) string { return strconv.FormatInt(toCustomNumber(v).value, 10) },
		BinaryOp: func(vm core.VM, v core.Value, rhs core.Value, op token.Token, _ bool) (core.Value, error) {
			r, ok := rhs.AsInt()
			if !ok {
				return core.Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), rhs.TypeName())
			}
			i := toCustomNumber(v).value
			switch op {
			case tokens.Less:
				return core.BoolValue(i < r), nil
			case tokens.Greater:
				return core.BoolValue(i > r), nil
			case tokens.LessEq:
				return core.BoolValue(i <= r), nil
			case tokens.GreaterEq:
				return core.BoolValue(i >= r), nil
			}
			t := core.IntValue(i)
			return core.Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), t.TypeName())
		},
	}))

	// Register Box
	mustRegister(core.SetValueType(MyBox, "box", core.ValueTypeDescr{
		Name:   func(v core.Value) string { return "box" },
		String: func(v core.Value) string { return "box(" + toBox(v).inner.String() + ")" },
		// Recognizes every type, so it never needs the delegate itself and `final` is irrelevant —
		// the unrecognized-type obligation in docs/extending_types.md doesn't arise here.
		Equal: func(v core.Value, other core.Value, _ bool) bool {
			inner := toBox(v).inner
			if other.Type == MyBox {
				return inner.Equal(toBox(other).inner)
			}
			return inner.Equal(other)
		},
		BinaryOp: func(vm core.VM, v core.Value, other core.Value, op token.Token, reflected bool) (core.Value, error) {
			inner := toBox(v).inner
			if other.Type == MyBox {
				other = toBox(other).inner
			}
			if reflected {
				// v is the ORIGINAL rhs, so the expression written was "other op inner".
				return other.BinaryOp(vm, op, inner)
			}
			return inner.BinaryOp(vm, op, other)
		},
		// the memory walk sees the wrapped value (TestEmbedderTypeFootprint)
		Footprint: func(v core.Value, visit func(core.Value)) int64 {
			visit(toBox(v).inner)
			return int64(unsafe.Sizeof(Box{}))
		},
	}))

	// Register StringArray
	mustRegister(core.SetValueType(MyStringArray, "string_array", core.ValueTypeDescr{
		Name:   func(v core.Value) string { return "string-array" },
		String: func(v core.Value) string { return strings.Join(toStringArray(v).Value, ", ") },
		BinaryOp: func(vm core.VM, v core.Value, rhs core.Value, op token.Token, _ bool) (core.Value, error) {
			if rhs.Type == MyStringArray && op == tokens.Add {
				l := toStringArray(v)
				r := toStringArray(rhs)
				if len(r.Value) == 0 {
					return v, nil
				}
				return NewStringArrayValue(append(l.Value, r.Value...)), nil
			}
			return core.Undefined, errs.NewInvalidBinaryOperatorError(op.String(), v.TypeName(), rhs.TypeName())
		},
		IsTrue: func(v core.Value) (bool, error) { return len(toStringArray(v).Value) != 0, nil },
		Equal: func(v core.Value, rhs core.Value, _ bool) bool {
			if rhs.Type == MyStringArray {
				l := toStringArray(v)
				r := toStringArray(rhs)
				if len(l.Value) != len(r.Value) {
					return false
				}
				for i, v := range l.Value {
					if v != r.Value[i] {
						return false
					}
				}
				return true
			}
			return false
		},
		Copy: func(vm core.VM, v core.Value, _ bool) (core.Value, error) {
			return NewStringArrayValue(append([]string{}, toStringArray(v).Value...)), nil
		},
		Len:        func(v core.Value) int64 { return int64(len(toStringArray(v).Value)) },
		Positional: true, // x[k] reads by position: an int outside it raises index_out_of_bounds
		// PURE: x[lo:hi], the bounds resolved by the slice rule; with Len and AccessIndex, what a rest destructuring
		// target reads
		Slice: func(vm core.VM, v core.Value, s, e core.Value, soft core.SliceSoft) (core.Value, error) {
			o := toStringArray(v)
			i, j, err := core.ResolveSliceBounds("slice", s, e, soft, len(o.Value))
			if err != nil {
				return core.Undefined, err
			}
			return NewStringArrayValue(append([]string{}, o.Value[i:j]...)), nil
		},
		AccessIndex: func(v core.Value, index core.Value) (core.Value, bool, error) {
			o := toStringArray(v)
			intIdx, ok := index.AsInt()
			if ok {
				if intIdx >= 0 && intIdx < int64(len(o.Value)) {
					return core.NewStringValue(o.Value[intIdx]), true, nil
				}
				return core.Undefined, false, nil
			}
			strIdx, ok := index.AsString()
			if ok {
				for vidx, str := range o.Value {
					if strIdx == str {
						return core.IntValue(int64(vidx)), true, nil
					}
				}
				return core.Undefined, false, nil
			}
			return core.Undefined, false, errs.NewInvalidIndexTypeError("StringArray access", "int or string", index.TypeName())
		},
		AssignIndex: func(v core.Value, index core.Value, value core.Value) error {
			o := toStringArray(v)
			strVal, ok := value.AsString()
			if !ok {
				return errs.NewInvalidIndexTypeError("StringArray assignment", "string(compatible)", value.TypeName())
			}
			intIdx, ok := index.AsInt()
			if ok {
				if intIdx >= 0 && intIdx < int64(len(o.Value)) {
					o.Value[intIdx] = strVal
					return nil
				}
				return errs.NewIndexOutOfBoundsError("StringArray assignment", int(intIdx), len(o.Value))
			}
			return errs.NewInvalidIndexTypeError("StringArray assignment", "int", v.TypeName())
		},
		Call: func(vm core.VM, v core.Value, args []core.Value) (core.Value, error) {
			if len(args) != 1 {
				// a host Call hook has no declaration for the dispatcher to check: it reports through the checker
				return core.Undefined, core.ArgCountError(core.SignatureOf(1, false), "StringArray.Call", args)
			}
			s1, ok := args[0].AsString()
			if !ok {
				return core.Undefined, errs.NewInvalidArgumentTypeError("StringArray.Call", "s", "string(compatible)", args[0].TypeName())
			}
			o := toStringArray(v)
			for i, v := range o.Value {
				if v == s1 {
					return core.IntValue(int64(i)), nil
				}
			}
			return core.Undefined, nil
		},
		IsCallable: func(v core.Value) bool { return true },
		Iterator: func(vm core.VM, v core.Value) (core.Value, error) {
			return NewStringArrayIteratorValue(toStringArray(v)), nil
		},
		IsIterable: func(v core.Value) bool { return true },
	}))

	// Register StringCircle
	mustRegister(core.SetValueType(MyStringCircle, "string_circle", core.ValueTypeDescr{
		Name:   func(v core.Value) string { return "string-circle" },
		String: func(v core.Value) string { return "" },
		AccessIndex: func(v core.Value, index core.Value) (core.Value, bool, error) {
			intIdx, ok := index.AsInt()
			if !ok {
				return core.Undefined, false, errs.NewInvalidIndexTypeError("StringCircle access", "int", index.TypeName())
			}
			o := toStringCircle(v)
			r := int(intIdx) % len(o.Value)
			if r < 0 {
				r = len(o.Value) + r
			}
			return core.NewStringValue(o.Value[r]), true, nil
		},
		AssignIndex: func(v core.Value, index core.Value, value core.Value) error {
			intIdx, ok := index.AsInt()
			if !ok {
				return errs.NewInvalidIndexTypeError("StringCircle assignment", "int", index.TypeName())
			}
			o := toStringCircle(v)
			r := int(intIdx) % len(o.Value)
			if r < 0 {
				r = len(o.Value) + r
			}
			strVal, ok := value.AsString()
			if !ok {
				return errs.NewInvalidIndexTypeError("StringCircle assignment", "string(compatible)", value.TypeName())
			}
			o.Value[r] = strVal
			return nil
		},
	}))

	// Register StringDict
	mustRegister(core.SetValueType(MyStringDict, "string_dict", core.ValueTypeDescr{
		Name:        func(v core.Value) string { return "string-dict" },
		String:      func(v core.Value) string { return "" },
		AccessIndex: stringDictRead, // PURE
		// PURE: x[k1, …, kn] — exactly what AccessIndex answers key by key, in one call
		AccessIndexMany: func(v core.Value, keys []core.Value, vals []core.Value, found []bool) (int, error) {
			stringDictManyCalls.Add(1)
			missed := 0
			for i, k := range keys {
				r, ok, err := stringDictRead(v, k)
				if err != nil {
					return missed, err
				}
				if !ok {
					missed++
				}
				vals[i], found[i] = r, ok
			}
			return missed, nil
		},
		// PURE: x@(k1, …, kn) — a new string-dict of the kept keys, each lowercased as AssignIndex stores it
		Gather: func(vm core.VM, v core.Value, keys []core.Value, vals []core.Value, kept []bool) (core.Value, error) {
			m := map[string]string{}
			for i, k := range keys {
				if kept[i] {
					ks, _ := k.AsString()
					vs, _ := vals[i].AsString()
					m[strings.ToLower(ks)] = vs
				}
			}
			return NewStringDictValue(m), nil
		},
		AssignIndex: func(v core.Value, index core.Value, value core.Value) error {
			strIdx, ok := index.AsString()
			if !ok {
				return errs.NewInvalidIndexTypeError("StringDict assignment", "string", index.TypeName())
			}
			strVal, ok := value.AsString()
			if !ok {
				return errs.NewInvalidIndexTypeError("StringDict assignment", "string(compatible)", value.TypeName())
			}
			o := toStringDict(v)
			o.Value[strings.ToLower(strIdx)] = strVal
			return nil
		},
		// IMPURE: x[k1, …, kn] = v, all-or-nothing — every key and value checked as AssignIndex checks one, then written
		AssignIndexMany: func(v core.Value, keys []core.Value, vals []core.Value) error {
			stringDictWriteManyCalls.Add(1)
			ks, vs := make([]string, len(keys)), make([]string, len(keys))
			for i, k := range keys {
				var ok bool
				if ks[i], ok = k.AsString(); !ok {
					return errs.NewInvalidIndexTypeError("StringDict assignment", "string", k.TypeName())
				}
				if vs[i], ok = vals[i].AsString(); !ok {
					return errs.NewInvalidIndexTypeError("StringDict assignment", "string(compatible)", vals[i].TypeName())
				}
			}
			o := toStringDict(v)
			for i, k := range ks {
				o.Value[strings.ToLower(k)] = vs[i]
			}
			return nil
		},
	}))

	// Register StringArrayIterator
	mustRegister(core.SetValueType(MyStringArrayIterator, "string_array_iterator", core.ValueTypeDescr{
		Name:   func(v core.Value) string { return "string-array-iterator" },
		String: func(v core.Value) string { return "" },
		Next: func(v core.Value) bool {
			i := toStringArrayIterator(v)
			i.idx++
			return i.idx <= len(i.strArr.Value)
		},
		Key: func(v core.Value) (core.Value, error) {
			i := toStringArrayIterator(v)
			return core.IntValue(int64(i.idx - 1)), nil
		},
		Value: func(v core.Value) (core.Value, error) {
			i := toStringArrayIterator(v)
			return core.NewStringValue(i.strArr.Value[i.idx-1]), nil
		},
	}))

	// Register Panicker — a deliberately defective host type whose method hook panics.
	mustRegister(core.SetValueType(MyPanicker, "panicker", core.ValueTypeDescr{
		Name:   func(core.Value) string { return "panicker" },
		String: func(core.Value) string { return "panicker" },
		CallNamedMethod: func(_ core.VM, _ core.Value, _ string, _ []core.Value) (core.Value, error) {
			panic("host hook exploded")
		},
	}))
}

// Every builtin type's Equal must delegate to an unrecognized type's own hook, so that an embedder
// type can own its pairings with builtins from its own side and have them work in BOTH written
// orders. `builtin == box` is the direction that only works because the builtin delegates: before
// that was made unconditional, array/dict/record/bytes/time/error/int_range/the iterators/
// compiled_function/format_spec and the DefaultValueType fallback all returned a flat false here,
// which made an embedder type structurally unable to be equal to any of them. undefined is the one
// sanctioned exception — see core/undefined.go's undefinedTypeEqual.
// TestEmbedderTypeFootprint pins the memory walk over host types: a type with a Footprint hook (box) reports its body
// and hands the walk what it holds, so a box holding a 100 000-element array counts the array — a chain of boxes
// included, and a box holding a box holding it — while a type without the hook (string_array) counts
// core.HostValueSize, whatever it holds.
func TestEmbedderTypeFootprint(t *testing.T) {
	t.Parallel()
	big := core.NewArrayValue(make([]core.Value, 100_000), false)
	chain := big
	for range 10_000 {
		chain = NewBoxValue(chain)
	}
	measure := func(t *testing.T, x core.Value) int64 {
		t.Helper()
		c, err := kavun.NewScript([]byte(`out = 1`), "out", "x").Compile()
		require.NoError(t, err)
		require.NoError(t, c.Set("x", x))
		m, err := vm.NewVM(vm.Limits{MaxMemory: 1 << 30})
		require.NoError(t, err)
		require.NoError(t, c.Run(m))
		return m.Usage().PeakHeld
	}
	want := core.ArrayFootprint(100_000)
	got := measure(t, NewBoxValue(big))
	require.True(t, got >= want && got < want+1024, "box: measured %d, want about %d", got, want)
	got = measure(t, chain)
	require.True(t, got >= want && got < want+10_000*int64(unsafe.Sizeof(Box{}))+1024, "chain: measured %d", got)
	got = measure(t, NewStringArrayValue(make([]string, 100_000)))
	require.True(t, got >= core.HostValueSize && got < 1024, "string_array: measured %d", got)
}

func TestEmbedderTypeEqualityDelegation(t *testing.T) {
	t.Parallel()
	fs := &core.FormatSpec{Text: "d"}
	builtins := []struct {
		name string
		v    core.Value
	}{
		{"bool", core.True},
		{"byte", core.ByteValue(7)},
		{"rune", core.RuneValue('x')},
		{"int", core.IntValue(7)},
		{"float", core.FloatValue(7.5)},
		{"decimal", core.NewDecimalValue(dec128.FromInt64(7))},
		{"string", core.NewStringValue("ab")},
		{"bytes", core.NewBytesValue([]byte("ab"), false)},
		{"runes", core.NewRunesValue([]rune("ab"), false)},
		{"array", core.NewArrayValue([]core.Value{core.IntValue(1)}, false)},
		{"dict", core.NewDictValue(map[string]core.Value{"a": core.IntValue(1)}, false)},
		{"record", core.NewRecordValue(map[string]core.Value{"a": core.IntValue(1)}, false)},
		{"time", core.NewTimeValue(time.Date(2024, time.June, 1, 12, 0, 0, 0, time.UTC))},
		{"error", core.NewErrorValue(core.Undefined, core.KindUser, errs.CategoryUser, false)},
		{"int-range", core.NewIntRangeValue(0, 10, 1)},
		{"int-range-iterator", core.NewIntRangeIteratorValue(0, 10, 1)},
		{"dict-iterator", core.NewDictIteratorValue(map[string]core.Value{"a": core.IntValue(1)})},
		{"array-iterator", core.NewArrayIteratorValue([]core.Value{core.IntValue(1)})},
		{"bytes-iterator", core.NewBytesIteratorValue([]byte("ab"))},
		{"runes-iterator", core.NewRunesIteratorValue([]rune("ab"))},
		{"format-spec", core.NewStaticFormatSpecValue(fs)},
	}

	for _, c := range builtins {
		t.Run("box("+c.name+") == "+c.name, func(t *testing.T) {
			require.True(t, NewBoxValue(c.v).Equal(c.v))
		})
		t.Run(c.name+" == box("+c.name+") -- only works if the builtin delegates", func(t *testing.T) {
			require.True(t, c.v.Equal(NewBoxValue(c.v)))
		})
		t.Run(c.name+" == box(unrelated) -> false", func(t *testing.T) {
			require.False(t, c.v.Equal(NewBoxValue(core.NewStringValue("no-such-value"))))
		})
	}

	// a function is the other exception, from the language's side: it has no equality, so in Value.Equal (the slot
	// rule) a function equals every function and nothing else, before any type's hook — a box claiming a function
	// equal is never asked.
	fn := core.NewBuiltinClosureValue("f", core.SignatureOf(0, false), func(core.VM, []core.Value) (core.Value, error) { return core.Undefined, nil })
	t.Run("box(builtin-closure) == builtin-closure -> false (a function equals only a function)", func(t *testing.T) {
		require.False(t, NewBoxValue(fn).Equal(fn))
	})
	t.Run("builtin-closure == box(builtin-closure) -> false", func(t *testing.T) {
		require.False(t, fn.Equal(NewBoxValue(fn)))
	})

	// undefined: the one type that deliberately never delegates, so the pairing is asymmetric BY
	// DESIGN. Pinned here so the exception stays a decision rather than an accident.
	t.Run("box(undefined) == undefined -> true (box recognizes it directly)", func(t *testing.T) {
		require.True(t, NewBoxValue(core.Undefined).Equal(core.Undefined))
	})
	t.Run("undefined == box(undefined) -> false (undefined never delegates)", func(t *testing.T) {
		require.False(t, core.Undefined.Equal(NewBoxValue(core.Undefined)))
	})
}

// A host type whose IsCallable hook answers true is not the Kavun type `function`: it keeps its own Equal and IsTrue
// hooks — `==` / `!=`, container equality, boolean contexts, unique / dedup all ask them — and gets no function
// hint. It is a value everywhere a value is taken: the default of first / last / min / max / sum / avg, and the
// argument of the value forms (contains, in, index, count, keep, remove, separate, the trim set, replace's old),
// which an array compares through its Equal hook and a text, range or dict receiver refuses as any other value of
// a type it does not read — exactly as a plain host value (box) is treated. Only a builtin function operand raises:
// `a == len`. string-array is callable AND a container with its own Equal, IsTrue and Len; counter is callable with
// its own Equal and IsTrue.
func TestHostCallableKeepsEqualityAndTruth(t *testing.T) {
	t.Parallel()
	sa := func(xs ...string) core.Value { return NewStringArrayValue(xs) }
	for _, oc := range []*compiler.OptimizationConfig{compiler.O0(), compiler.O3()} {
		opts := func() *testOpts {
			return Opts().Optimize(oc).Symbol("a", sa("x", "y")).Symbol("b", sa("x", "y")).Symbol("c", sa("z")).
				Symbol("e", sa()).Symbol("n", NewCounterValue(3)).Symbol("m", NewCounterValue(3)).Symbol("z", NewCounterValue(0)).
				Symbol("q", NewBoxValue(core.IntValue(3))).Skip2ndPass()
		}
		// == / != by the type's own Equal hook
		expectRun(t, `out = [a == b, a != b, a == c, a != c, n == m, n != m, n == z, a == n, a == 1, a == undefined]`, opts(), ARR{true, false, false, true, true, false, false, false, false, false})
		// container equality through the hook, no slot rule
		expectRun(t, `out = [[a] == [b], [a] == [c], {k: a} == {k: b}, {k: a} == {k: c}, [n] == [m], [n] == [z], error(a) == error(b), error(a) == error(c)]`, opts(), ARR{true, false, true, false, true, false, true, false})
		// a boolean context by the type's own IsTrue hook
		expectRun(t, `out = [if e then 1 else 2, if a then 1 else 2, !e, !a, is_true(a), if z then 1 else 2, if n then 1 else 2, e || false, a && true]`, opts(), ARR{2, 1, true, false, true, 2, 1, false, true})
		expectRun(t, `out = 0; if e { out = 1 } else { out = 2 }`, opts(), 2)
		expectRun(t, `out = [a, e, c].keep_if(x => x).len()`, opts(), 2)
		// searches and unique / dedup treat it as any other value
		expectRun(t, `out = [[a, c].contains_if(x => x == b), [a, c].index_if(x => x == c), [a, c].count_if(x => x != b), [a, b, c].unique().len(), [a, b, c, c].dedup().len(), [a, c, b].unique_by(x => x).len(), [[a], [c]] == [[b], [c]]]`, opts(), ARR{true, 1, 1, 2, 2, 2, true})
		expectRun(t, `xs := [a, b, c, c]; xs.unique_in_place(); ys := [n, m, z]; ys.dedup_in_place(); out = [xs.len(), ys.len()]`, opts(), ARR{2, 2})
		// a value form takes it as a value: an array's element verbs compare it through its Equal hook
		expectRun(t, `out = [[a, c].contains(b), b in [a, c], [a, c].contains(n), n in [a, c], [a, b].contains_only(b), [a, c].contains_only(b),
			[a, c, b].count(b), [a, c, b].index(b), [a, c, b].index_last(b), [a, c].index(n, -1)]`, opts(), ARR{true, true, false, false, true, false, 2, 0, 2, -1})
		expectRun(t, `out = [[a, c, b].keep(b).len(), [a, c, b].remove(b).len(), [a, c, b].separate(b).map(p => p.len()), [b, c, a].trim(a).len(),
			[b, c].trim_start(a).len(), [c, b].trim_end(a).len(), [a, c].replace(b, c) == [c, c], [n, z].replace(m, z) == [z, z]]`, opts(), ARR{2, 1, ARR{2, 1}, 1, 1, 1, true, true})
		expectRun(t, `xs := [a, c, b]; xs.keep_in_place(b); ys := [a, c, b]; ys.remove_in_place(b); zs := [b, c, a]; zs.trim_in_place(a)
			ws := [a, c]; ws.replace_in_place(b, c); out = [xs.len(), ys.len(), zs.len(), ws == [c, c]]`, opts(), ARR{2, 1, 1, true})
		// … the default of first / last / min / max / sum / avg: answered as-is on an empty receiver, unused on a
		// non-empty one
		for _, recv := range []string{`[]`, `""`, `runes("")`, `bytes("")`, `range(0, 0)`} {
			members := []string{"first", "last", "min", "max"}
			if recv == `[]` || recv == `range(0, 0)` {
				members = append(members, "sum", "avg")
			}
			for _, mem := range members {
				if recv == `range(0, 0)` { // a range's default is an int, as its answer is
					expectError(t, `out = `+recv+`.`+mem+`(n)`, opts(), "invalid_argument_type: ("+mem+") argument default expects type int, got counter")
					expectError(t, `out = `+recv+`.`+mem+`(a)`, opts(), "invalid_argument_type: ("+mem+") argument default expects type int, got string_array")
					continue
				}
				if recv == `""` || recv == `runes("")` { // a text's default is a rune, as its answer is
					expectError(t, `out = `+recv+`.`+mem+`(n)`, opts(), "invalid_argument_type: ("+mem+") argument default expects type rune, got counter")
					expectError(t, `out = `+recv+`.`+mem+`(a)`, opts(), "invalid_argument_type: ("+mem+") argument default expects type rune, got string_array")
					continue
				}
				if recv == `bytes("")` { // bytes' default is a byte, as its answer is
					expectError(t, `out = `+recv+`.`+mem+`(n)`, opts(), "invalid_argument_type: ("+mem+") argument default expects type byte, got counter")
					expectError(t, `out = `+recv+`.`+mem+`(a)`, opts(), "invalid_argument_type: ("+mem+") argument default expects type byte, got string_array")
					continue
				}
				expectRun(t, `out = `+recv+`.`+mem+`(n) == m`, opts(), true)
				expectRun(t, `out = `+recv+`.`+mem+`(a) == b`, opts(), true)
			}
		}
		expectRun(t, `out = [[3, 1].first(n), [3, 1].last(n), [3, 1].min(n), [3, 1].max(n), [3, 1].sum(n), [3, 1].avg(n), range(1, 3).sum()]`, opts(), ARR{3, 1, 1, 3, 4, 2, 3})
		expectError(t, `out = "ab".first(n)`, opts(), "invalid_argument_type: (first) argument default expects type rune, got counter") // read whether a miss happens or not
		expectError(t, `out = bytes("ab").first(n)`, opts(), "invalid_argument_type: (first) argument default expects type byte, got counter")
		expectError(t, `out = range(1, 3).sum(a)`, opts(), "invalid_argument_type: (sum) argument default expects type int, got string_array")
		// as a plain host value (box) is answered in the same places
		expectRun(t, `out = [[q, 1].contains(q), q in [1, q], [1, q].index(q), [q, 1].keep(q).len(), [q, 1].replace(q, 2) == [2, 1], [].first(q) == q, [1].max(q)]`, opts(), ARR{true, true, 1, 1, true, true, 1})
		// … and a text, range or dict receiver refuses it as it refuses a plain host value (box): the same error,
		// no function hint; a dict's `in` and its key parameters (contains, count, …) read a key as d[k] does — text,
		// a rune or a byte — so counter is no key there
		textForms := []string{`contains(%s)`, `contains_only(%s)`, `count(%s)`, `index(%s)`, `index_last(%s)`, `keep(%s)`, `remove(%s)`,
			`separate(%s)`, `trim(%s)`, `trim_start(%s)`, `replace(%s, "x")`, `split(%s)`}
		for _, recv := range []struct {
			src, expects string
			forms        []string
		}{
			{`"ab"`, "string", textForms},
			{`runes("ab")`, "runes", textForms},
			{`bytes("ab")`, "bytes", textForms},
			{`range(0, 3)`, "int", []string{`contains(%s)`, `contains_only(%s)`, `count(%s)`, `index(%s)`, `index_last(%s)`}},
		} {
			for _, form := range recv.forms {
				name := form[:strings.Index(form, "(")]
				for v, tn := range map[string]string{"q": "box", "n": "counter", "a": "string-array"} {
					src := "out = " + recv.src + "." + fmt.Sprintf(form, v)
					// the refusal names the parameter and the static type name
					param := map[string]string{"trim": "set", "trim_start": "set", "replace": "old", "split": "seps"}[name]
					if param == "" {
						param = "x"
					}
					arg, got := "argument "+param, strings.ReplaceAll(tn, "-", "_")
					expectErrorHint(t, src, opts(), "invalid_argument_type: ("+name+") "+arg+" expects type "+recv.expects+", got "+got, "")
				}
			}
		}
		for v, tn := range map[string]string{"q": "box", "n": "counter", "a": "string-array"} {
			static := strings.ReplaceAll(tn, "-", "_") // a typed parameter's refusal names the static type name
			expectErrorHint(t, `out = dict({a: 1}).contains(`+v+`)`, opts(), "invalid_argument_type: (contains) argument x expects type string, got "+static, "")
			expectErrorHint(t, `out = dict({a: 1}).count(`+v+`)`, opts(), "invalid_argument_type: (count) argument x expects type string, got "+static, "")
			expectErrorHint(t, `out = `+v+` in "ab"`, opts(), "invalid_argument_type: (in) argument expects type text content (symbols, octets, or text), got "+tn, "")
		}
		expectErrorHint(t, `out = n in dict({"Counter(3)": 1})`, opts(), "invalid_argument_type: (in) argument operand expects type a key (text, rune or byte), got counter", "")
		// a host value is no key even with a text conversion (its text depends on the format, as a number's does):
		// the index, a key write and get refuse it as they refuse a date
		expectErrorHint(t, `out = dict({"Counter(3)": 1})[n]`, opts(), "invalid_index_type: (key access) expected string, got counter", "")
		expectErrorHint(t, `d := dict({}); d[n] = 1`, opts(), "invalid_index_type: (key assign) expected string, got counter", "")
		expectErrorHint(t, `out = dict({"Counter(3)": 1}).get(n, 0)`, opts(), "invalid_index_type: (get) argument key expects type string | array, got counter", "")
		expectErrorHint(t, `out = {"Counter(3)": 1}[n]`, opts(), "invalid_index_type: (key access) expected string, got counter", "")
		expectErrorHint(t, `out = dict({"2026-01-01": 1})[d"2026-01-01"]`, opts(), "invalid_index_type: (key access) expected string, got date", "")
		expectErrorHint(t, `out = n in "ab"`, opts(), "invalid_argument_type: (in) argument expects type text content (symbols, octets, or text), got counter", "")
		expectErrorHint(t, `out = n in range(0, 3)`, opts(), "got counter", "")
		// only a builtin function is refused there, with the test form's hint
		expectErrorHint(t, `out = [a, c].contains(len)`, opts(), "invalid_argument_type: (contains)", "a function is a test: use contains_if or any")
		expectErrorHint(t, `out = [].first(len)`, opts(), "invalid_argument_type: (first)", "a function is a test: use first_if")
		// a builtin function operand still raises, with the function hint; the host value gets none of its own
		expectErrorHint(t, `out = a == len`, opts(), "invalid_binary_operator: string-array ==", core.FunctionEqualityHint)
		expectErrorHint(t, `out = len != n`, opts(), "invalid_binary_operator:", core.FunctionEqualityHint)
		expectRun(t, `out = [[a] == [len], [len] == [a]]`, opts(), ARR{false, false})
	}
}

// The BinaryOp counterpart: an embedder type's reflected branch is reachable only through a
// builtin's rule-3 delegate, so `builtin op box` exercises exactly that path — including the
// non-commutative operators, where the reflected branch has to compute "other op v", not "v op
// other".
func TestEmbedderTypeBinaryOpDelegation(t *testing.T) {
	t.Parallel()
	box := func(v core.Value) core.Value { return NewBoxValue(v) }

	cases := []struct {
		name string
		lhs  core.Value
		op   token.Token
		rhs  core.Value
		want core.Value
	}{
		{"box(int) + int", box(core.IntValue(10)), tokens.Add, core.IntValue(4), core.IntValue(14)},
		{"int + box(int)", core.IntValue(10), tokens.Add, box(core.IntValue(4)), core.IntValue(14)},
		{"box(int) - int", box(core.IntValue(10)), tokens.Sub, core.IntValue(4), core.IntValue(6)},
		{"int - box(int) -- reflected, operand order matters", core.IntValue(10), tokens.Sub, box(core.IntValue(4)), core.IntValue(6)},
		{"box(int) / int", box(core.IntValue(10)), tokens.Quo, core.IntValue(4), core.IntValue(2)},
		{"int / box(int) -- reflected, operand order matters", core.IntValue(10), tokens.Quo, box(core.IntValue(4)), core.IntValue(2)},
		{"box(string) + string", box(core.NewStringValue("a")), tokens.Add, core.NewStringValue("b"), core.NewStringValue("ab")},
		{"string + box(string) -- reflected, content order matters", core.NewStringValue("a"), tokens.Add, box(core.NewStringValue("b")), core.NewStringValue("ab")},
		{"box(int) < int", box(core.IntValue(1)), tokens.Less, core.IntValue(2), core.True},
		{"int < box(int) -- reflected", core.IntValue(1), tokens.Less, box(core.IntValue(2)), core.True},
		{"int > box(int) -- reflected", core.IntValue(1), tokens.Greater, box(core.IntValue(2)), core.False},
		{"box(decimal) + int", box(core.NewDecimalValue(dec128.FromInt64(10))), tokens.Add, core.IntValue(4), core.NewDecimalValue(dec128.FromInt64(14))},
		{"decimal + box(int) -- reflected", core.NewDecimalValue(dec128.FromInt64(10)), tokens.Add, box(core.IntValue(4)), core.NewDecimalValue(dec128.FromInt64(14))},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.lhs.BinaryOp(nil, c.op, c.rhs)
			require.NoError(t, err)
			require.Equal(t, c.want, got)
		})
	}

	// end-to-end through the VM, the way an embedder actually sees it
	expectRun(t, `out = b == 42`, Opts().Symbol("b", NewBoxValue(core.IntValue(42))).Skip2ndPass(), true)
	expectRun(t, `out = 42 == b`, Opts().Symbol("b", NewBoxValue(core.IntValue(42))).Skip2ndPass(), true)
	expectRun(t, `out = 50 - b`, Opts().Symbol("b", NewBoxValue(core.IntValue(8))).Skip2ndPass(), 42)
}

// stringDictManyCalls counts the calls of string-dict's AccessIndexMany, so a test can tell it ran.
var stringDictManyCalls atomic.Int64

// stringDictWriteManyCalls counts the calls of string-dict's AssignIndexMany, so a test can tell it ran.
var stringDictWriteManyCalls atomic.Int64

// stringDictRead is string-dict's single read: a case-insensitive key.
func stringDictRead(v core.Value, index core.Value) (core.Value, bool, error) {
	strIdx, ok := index.AsString()
	if !ok {
		return core.Undefined, false, errs.NewInvalidIndexTypeError("StringDict access", "string", index.TypeName())
	}
	o := toStringDict(v)
	for k, v := range o.Value {
		if strings.EqualFold(strIdx, k) {
			return core.NewStringValue(v), true, nil
		}
	}
	return core.Undefined, false, nil
}

func TestIndexable(t *testing.T) {
	dict := func() core.Value {
		return NewStringDictValue(map[string]string{"a": "foo", "b": "bar"})
	}

	expectRun(t, `out = d["a"]`, Opts().Symbol("d", dict()).Skip2ndPass(), "foo")
	expectRun(t, `out = d["B"]`, Opts().Symbol("d", dict()).Skip2ndPass(), "bar")
	expectError(t, `d["x"]`, Opts().Symbol("d", dict()).Skip2ndPass(), `key_not_found: (index access) "x" not found in string-dict`)

	strCir := func() core.Value {
		return NewStringCircleValue([]string{"one", "two", "three"})
	}

	expectRun(t, `out = cir[0]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "one")
	expectRun(t, `out = cir[1]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "two")
	expectRun(t, `out = cir[-1]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "three")
	expectRun(t, `out = cir[-2]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "two")
	expectRun(t, `out = cir[3]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "one")
	expectError(t, `cir["a"]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "invalid_index_type")

	strArr := func() core.Value {
		return NewStringArrayValue([]string{"one", "two", "three"})
	}

	expectRun(t, `out = arr["one"]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), 0)
	expectRun(t, `out = arr["three"]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), 2)
	expectError(t, `arr["four"]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), `key_not_found: (index access) "four" not found in string-array`)
	expectRun(t, `out = arr[0]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "one")
	expectRun(t, `out = arr[1]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "two")
	expectError(t, `arr[-1]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "index_out_of_bounds: (index access) -1 out of range [0, 3]")
	expectError(t, `arr[3]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "index_out_of_bounds: (index access) 3 out of range [0, 3]")

	// the multi-read: the type's AccessIndexMany when it has one (string-dict), else AccessIndex key by key
	before := stringDictManyCalls.Load()
	expectRun(t, `out = d["a", "B", "a"]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{"foo", "bar", "foo"})
	expectRun(t, `out = d[?"x", "b"]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{core.Undefined, "bar"})
	expectRun(t, `out = d[?["x", "A"]]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{core.Undefined, "foo"})
	expectError(t, `d["a", "x"]`, Opts().Symbol("d", dict()).Skip2ndPass(), `key_not_found: (index access) "x" not found in string-dict`)
	expectError(t, `d["x", 1.5]`, Opts().Symbol("d", dict()).Skip2ndPass(), `key_not_found: (index access) "x" not found in string-dict`) // in key order
	expectError(t, `d[["a", ["b"]]]`, Opts().Symbol("d", dict()).Skip2ndPass(), `invalid_index_type: (StringDict access) expected string, got array: a list of keys cannot hold a list`)
	expectRun(t, `out = d[?"x", []]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{core.Undefined}) // an empty list adds no key
	require.True(t, stringDictManyCalls.Load() > before, "AccessIndexMany was not called")
	expectRun(t, `out = cir[0, 4, -1]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), ARR{"one", "two", "three"})
	expectRun(t, `out = cir[0..2]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), ARR{"one", "two"})
	expectError(t, `cir[0, "a"]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "invalid_index_type: (StringCircle access) expected int, got string")
	expectRun(t, `out = arr[0, "two", ?5]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), ARR{"one", 1, core.Undefined})
	expectError(t, `arr[0, 5]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "index_out_of_bounds: (index access) 5 out of range [0, 3]")
	expectRun(t, `out = arr.(?zz)`, Opts().Symbol("arr", strArr()).Skip2ndPass(), ARR{core.Undefined})

	// the subset access: rebuilt by the type's Gather hook (string-dict); without one it raises once the keys are read
	expectRun(t, `x := d@("A", ?"x", "a"); out = [type_name(x), x["a"], x[?"b"], x["A"]]`, Opts().Symbol("d", dict()).Skip2ndPass(),
		ARR{"string-dict", "foo", core.Undefined, "foo"})
	expectRun(t, `x := d@(?"x"); x["n"] = "v"; out = [x["n"], d[?"n"]]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{"v", core.Undefined})
	expectError(t, `d@("a", "x")`, Opts().Symbol("d", dict()).Skip2ndPass(), `key_not_found: (index access) "x" not found in string-dict`)
	expectRun(t, `x := d@("A",); out = [type_name(x), x["a"]]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{"string-dict", "foo"})
	expectRun(t, `out = d["A",]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{"foo"})
	expectRun(t, `out = arr[1,]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), ARR{"two"})
	expectError(t, `cir@(0, 1)`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "not_accessible: type string-circle does not support the subset access x@(k1, k2)")
	expectError(t, `cir@(0, "a")`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "invalid_index_type: (StringCircle access) expected int, got string")
	expectError(t, `arr@(9)`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "index_out_of_bounds: (index access) 9 out of range [0, 3]")
}

// An embedder sequence (Positional, Len, AccessIndex, Slice) destructures by position like a builtin one.
func TestEmbedderPositionalUnpack(t *testing.T) {
	t.Parallel()
	opts := func() *testOpts {
		return Opts().Symbol("arr", NewStringArrayValue([]string{"one", "two", "three"})).Skip2ndPass()
	}
	expectRun(t, `a, b, c := arr; out = [a, b, c]`, opts(), ARR{"one", "two", "three"})
	expectRun(t, `a, _, c := arr; out = [a, c]`, opts(), ARR{"one", "three"})
	expectRun(t, `a, b, c, ?d := arr; out = [a, d]`, opts(), ARR{"one", core.Undefined})
	expectRun(t, `a, ...r := arr; x, y := r; out = [a, type_name(r), x, y]`, opts(), ARR{"one", "string-array", "two", "three"})
	expectRun(t, `a, b, ...p := arr; out = [type_name(p), p[0], a, b]`, opts(), ARR{"string-array", "three", "one", "two"})
	expectRun(t, `a, ?b, ?c, ?d, ...p := arr; ?e, ?f := p; out = [a, c, d, e]`, opts(), ARR{"one", "three", core.Undefined, core.Undefined})
	expectRun(t, `a, b, c, ...r := arr; ?x, ?y := r; out = [type_name(r), x, y]`, opts(), ARR{"string-array", core.Undefined, core.Undefined})
	expectError(t, `a, b := arr`, opts(), "unpack_count: (unpack) expected 2 positions, got string-array of length 3")
	expectError(t, `a, b, c, d := arr`, opts(), "unpack_count: (unpack) expected 4 positions, got string-array of length 3")
	expectError(t, `a, b, c, d, ...r := arr`, opts(), "unpack_count: (unpack) expected at least 4 positions, got string-array of length 3")
	// an embedder type that is not Positional has no positions to destructure, whatever its AccessIndex reads
	expectError(t, `a, ...r := cir`, Opts().Symbol("cir", NewStringCircleValue([]string{"x"})).Skip2ndPass(), "invalid_unpack_type: cannot destructure value of type string-circle")
}

func TestIndexAssignable(t *testing.T) {
	dict := func() core.Value {
		return NewStringDictValue(map[string]string{"a": "foo", "b": "bar"})
	}

	expectRun(t, `d["a"] = "1984"; out = d["a"]`, Opts().Symbol("d", dict()).Skip2ndPass(), "1984")
	expectRun(t, `d["c"] = "1984"; out = d["c"]`, Opts().Symbol("d", dict()).Skip2ndPass(), "1984")
	expectRun(t, `d["c"] = 1984; out = d["C"]`, Opts().Symbol("d", dict()).Skip2ndPass(), "1984")

	strCir := func() core.Value {
		return NewStringCircleValue([]string{"one", "two", "three"})
	}

	expectRun(t, `cir[0] = "ONE"; out = cir[0]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "ONE")
	expectRun(t, `cir[1] = "TWO"; out = cir[1]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "TWO")
	expectRun(t, `cir[-1] = "THREE"; out = cir[2]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "THREE")
	expectRun(t, `cir[0] = "ONE"; out = cir[3]`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "ONE")
	expectError(t, `cir["a"] = "ONE"`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "invalid_index_type")

	strArr := func() core.Value {
		return NewStringArrayValue([]string{"one", "two", "three"})
	}

	expectRun(t, `arr[0] = "ONE"; out = arr[0]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "ONE")
	expectRun(t, `arr[1] = "TWO"; out = arr[1]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "TWO")
	expectError(t, `arr["one"] = "ONE"`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "invalid_index_type")

	// the multi-write: a type with AssignIndexMany (string-dict) is written all-or-nothing through it; one without
	// (string-array, string-circle) refuses every multi-write before anything is written, while its single write works
	try := "try := func(f) any result { defer func(){ e := recover(); if e != undefined { result = e.kind() } }(); f(); result = \"ok\" }\n"
	before := stringDictWriteManyCalls.Load()
	expectRun(t, `d["a", "C"] = ["x", "y"]; out = [d["a"], d["c"], d["b"]]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{"x", "y", "bar"})
	expectRun(t, `d["Z",] = ["z"]; ks := ["a", "b"]; d[ks] = "pq"; d[[]] = []; out = [d["z"], d["a"], d["b"]]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{"z", "p", "q"})
	expectRun(t, try+`e := try(func() { d["a", "c"] = ["x", {}] }); out = [e, d["a"], d[?"c"]]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{"invalid_index_type", "foo", core.Undefined})
	expectRun(t, try+`e := try(func() { d["a", {}] = ["x", "y"] }); out = [e, d["a"]]`, Opts().Symbol("d", dict()).Skip2ndPass(), ARR{"invalid_index_type", "foo"})
	require.True(t, stringDictWriteManyCalls.Load() > before, "AssignIndexMany was not called")
	for _, stmt := range []string{`arr[2, 0] = ["c", "a"]`, `arr[0,] = ["a"]`, `ks := [0, 1]; arr[ks] = ["a", "b"]`, `arr[[]] = []`, `arr[0..2] = "ab"`} {
		expectRun(t, try+`e := try(func() { `+stmt+` }); out = [e, arr[0], arr[1], arr[2]]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), ARR{"not_assignable", "one", "two", "three"})
	}
	expectError(t, `arr[2, 0] = ["c", "a"]`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "not_assignable: type string-array does not support the multi-write x[k1, k2] = v")
	expectError(t, `cir[0, 4] = "xy"`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "not_assignable: type string-circle does not support the multi-write x[k1, k2] = v")
	expectError(t, `cir[0,] = "x"`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "not_assignable: type string-circle does not support the multi-write x[k1, k2] = v")
	expectRun(t, `arr[0] = "ONE"; cir[1] = "TWO"; out = [arr[0], cir[1]]`, Opts().Symbol("arr", strArr()).Symbol("cir", strCir()).Skip2ndPass(), ARR{"ONE", "TWO"})
	expectError(t, `v := ["a"]; arr[0, 1] = v`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "unpack_count: (multi-write) expected 2 values, got array of length 1")
	// an embedder sequence is a value with positions: it unpacks into the parts as a builtin one does
	expectRun(t, `a := [0, 0, 0]; a[2, 1, 0] = arr; out = a`, Opts().Symbol("arr", strArr()).Skip2ndPass(), ARR{"three", "two", "one"})
	expectError(t, `a := [0, 0]; a[0, 1] = arr`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "unpack_count: (multi-write) expected 2 values, got string-array of length 3")
	expectError(t, `a := [0, 0]; a[0, 1] = cir`, Opts().Symbol("cir", strCir()).Skip2ndPass(), "invalid_unpack_type: (multi-write) cannot unpack string-circle")

	// the name form: an embedder type is never multi-written by name, whatever selector writes it takes
	counter := func() *testOpts { return Opts().Symbol("c", NewCounterValue(5)).Skip2ndPass() }
	expectRun(t, `c.value = 7; out = c()`, counter(), 7)
	expectRun(t, try+`e := try(func() { c.(value, value) = [7, 8] }); out = [e, c()]`, counter(), ARR{"not_assignable", 5})
	expectError(t, `c.(value,) = [7]`, counter(), "not_assignable: type counter does not support the multi-write x.(a, b) = v")
	expectError(t, `d.(a, b) = ["x", "y"]`, Opts().Symbol("d", dict()).Skip2ndPass(), "not_assignable: type string-dict does not support the multi-write x.(a, b) = v")
}

func TestIterable(t *testing.T) {
	t.Parallel()
	strArr := func() core.Value {
		return NewStringArrayValue([]string{"one", "two", "three"})
	}

	expectRun(t, `out = 0; for i, s in arr { out += i }`, Opts().Symbol("arr", strArr()).Skip2ndPass(), 3)
	expectRun(t, `out = ""; for i, s in arr { out += s }`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "onetwothree")
	expectRun(t, `out = ""; for i, s in arr { out += s + i.string() }`, Opts().Symbol("arr", strArr()).Skip2ndPass(), "one0two1three2")
}

func TestHostHookPanic_ContainedAsFatalInternalError(t *testing.T) {
	t.Parallel()
	// A panicking host hook must never cross Compiled.Run. It becomes a fatal internal error, so a script-level
	// recover() does NOT see it, and the same VM stays usable for the next run.
	src := `f := func() any r { defer func(){ e := recover(); if e != undefined { r = "recovered" } }(); r = p.kaboom() }
			out = f()`

	assertContained := func(t *testing.T, err error) {
		t.Helper()
		require.Error(t, err)
		e := errs.AsError(err)
		require.NotNil(t, e, "expected an *errs.Error, got %v", err)
		require.Equal(t, errs.KindInternal, e.Kind)
		require.True(t, errs.IsCritical(err), "a contained panic must be fatal")
		require.True(t, strings.Contains(err.Error(), "host hook exploded"), "got %v", err)
	}

	machine := defaultVM()

	t.Run("Run", func(t *testing.T) {
		c := compile(t, src, MAP{"out": core.Undefined, "p": nil})
		require.NoError(t, c.Set("p", NewPanickerValue()))
		assertContained(t, c.Run(machine))
		// The script's recover() did not catch it: out was never assigned.
		v, err := c.Get("out")
		require.NoError(t, err)
		require.Equal(t, core.Undefined, v)
	})

	t.Run("RunContext", func(t *testing.T) {
		c := compile(t, src, MAP{"out": core.Undefined, "p": nil})
		require.NoError(t, c.Set("p", NewPanickerValue()))
		assertContained(t, c.RunContext(context.Background(), machine))
	})

	t.Run("VMReusableAfterwards", func(t *testing.T) {
		c := compile(t, `out = 1 + 1`, MAP{"out": core.Undefined})
		require.NoError(t, c.Run(machine))
		compiledGet(t, c, "out", 2)
	})
}

func TestCompiled_CustomObject(t *testing.T) {
	t.Parallel()
	c := compile(t, `r = (t<130)`, MAP{"r": core.Undefined, "t": NewCustomNumberValue(123)})
	compiledRun(t, c)
	compiledGet(t, c, "r", true)

	c = compile(t, `r = (t>13)`, MAP{"r": core.Undefined, "t": NewCustomNumberValue(123)})
	compiledRun(t, c)
	compiledGet(t, c, "r", true)
}

// An embedder type answers members from its tables (ids bound at init, emitted by the compiler) and falls back to
// its name hook for everything else; a property with no Set is read-only.
func TestEmbedderMemberTables(t *testing.T) {
	t.Parallel()
	opts := Opts().Symbol("x", core.Value{Type: MyTabled, Data: 6}).Skip2ndPass()
	expectRun(t, `out = x.scaled(7)`, opts, 42)
	expectRun(t, `out = x.label`, opts, "#6")
	expectRun(t, `out = x.raw()`, opts, 6)
	expectError(t, `x.scaled()`, opts, "wrong_num_arguments")
	expectError(t, `x.nope()`, opts, "type tabled has no method nope")
	expectError(t, `x.label = "y"`, opts, "not_assignable: type tabled does not support assignment via indexing or field access")
	expectError(t, `out = x.missing`, opts, `invalid_selector: type tabled has no property "missing"`)
	// the hint of an unknown name on a host type: did-you-mean over its own tables; a foreign-name row only where
	// the row's targets exist on it (toString → string(), the conversion entry it declares)
	expectErrorHint(t, `out = x.scald`, opts, `invalid_selector: type tabled has no property "scald"`, "did you mean scaled?")
	expectErrorHint(t, `out = x.lable`, opts, `invalid_selector`, "did you mean label?")
	expectErrorHint(t, `out = x.toString`, opts, `invalid_selector`, "use string()")
	expectErrorHint(t, `out = x.length`, opts, `invalid_selector`, "")
	// its own name hook's error, with no hint
	expectErrorHint(t, `out = x.nope()`, opts, "type tabled has no method nope", "")
	expectRun(t, `f := x.scaled; out = f(7)`, opts, 42)          // bound through the table entry
	expectRun(t, `out = [1, 2].map(x.scaled)`, opts, ARR{6, 12}) // its declared Arity makes it a callback
	expectRun(t, `f := x.raw; out = f()`, opts, 6)               // bound by the type's own name hook
	expectRun(t, `out = format(x.raw)`, opts, "<bound-member:tabled.raw/0>")
	require.True(t, core.MemberIsPure(MyTabled, "scaled"))
	require.False(t, core.MemberIsPure(MyTabled, "raw"))
	require.True(t, core.HasMember(MyTabled, "scaled"))
	require.False(t, core.HasMember(MyTabled, "raw"))
}

// A free conversion on a host type calls the type's conversion entry; without one the type's hooks answer
// (docs/extending_types.md). An entry that is not pure with ([default]) cannot be registered (TestMemberTablesValidation).
func TestEmbedderFreeConversions(t *testing.T) {
	t.Parallel()
	tabled := Opts().Symbol("x", core.Value{Type: MyTabled, Data: 6}).Skip2ndPass()
	expectRun(t, `out = string(x)`, tabled, "member:6")
	expectRun(t, `out = x.string()`, tabled, "member:6")
	expectRun(t, `out = array(x)[0]`, tabled, "member")
	expectRun(t, `out = x.array()[0]`, tabled, "member")
	expectRun(t, `out = int(x)`, tabled, 6)             // no int entry: the AsInt hook answers the free form...
	expectError(t, `x.int()`, tabled, "invalid_method") // ...and there is no member to call
	expectError(t, `dict(x)`, tabled, "conversion")

	hooked := Opts().Symbol("x", core.Value{Type: MyHooked, Data: 2}).Skip2ndPass()
	expectRun(t, `out = string(x)`, hooked, "hook:2")
	expectRun(t, `out = array(x)`, hooked, ARR{2, 3})
	expectError(t, `dict(x)`, hooked, "conversion")
	expectError(t, `record(x)`, hooked, "conversion")
	expectError(t, `int(x)`, hooked, "conversion")
	expectError(t, `x.array()`, hooked, "invalid_method")
	empty := Opts().Symbol("x", core.Value{Type: MyHooked, Data: 0}).Skip2ndPass()
	expectRun(t, `out = array(x).len()`, empty, 1) // AsArray declines: one element
	expectRun(t, `out = array(x)[0] == x`, empty, true)
}

// json.encode writes a host type's EncodeJSON output as the hook answers it, checked as JSON and indented with the
// rest; output that is no JSON value, holds invalid UTF-8 or a lone surrogate escape other than an octet escape is
// refused as json_encoding naming the type and the path. Duplicate names are the embedder's unchecked contract: they
// pass as written. Value.EncodeJSON on a host value answers the hook's bytes as they are.
func TestEmbedderTypeJSON(t *testing.T) {
	t.Parallel()
	hooked := func(n uint64) *testOpts { return Opts().Symbol("x", core.Value{Type: MyHooked, Data: n}).Skip2ndPass() }
	const j = `json := import("json"); `
	expectRun(t, j+`out = json.encode([x]).string()`, hooked(1), `[{"x":[1,{"y":2}],"e":{}}]`)
	expectRun(t, j+`out = json.encode({h: x}, 2).string()`, hooked(1),
		"{\n  \"h\": {\n    \"x\": [\n      1,\n      {\n        \"y\": 2\n      }\n    ],\n    \"e\": {}\n  }\n}")
	expectRun(t, j+`out = json.encode(x, "\t").string()`, hooked(1), "{\n\t\"x\": [\n\t\t1,\n\t\t{\n\t\t\t\"y\": 2\n\t\t}\n\t],\n\t\"e\": {}\n}")
	expectRun(t, j+`out = json.encode([x]).string()`, hooked(5), `[3.0]`)
	expectError(t, j+`json.encode({a: [x]})`, hooked(2), "json_encoding: .a[0]: (hooked) its JSON is invalid: unexpected EOF")
	expectRun(t, j+`out = json.encode({a: [x]}).string()`, hooked(3), `{"a":[{"a":1,"a":2}]}`)
	expectRun(t, j+`out = json.encode({a: [x]}, 1).string()`, hooked(3), "{\n \"a\": [\n  {\n   \"a\": 1,\n   \"a\": 2\n  }\n ]\n}")
	expectError(t, j+`json.encode(x)`, hooked(4), "json_encoding: (hooked) its JSON is invalid: invalid UTF-8")
	expectError(t, j+`json.encode({k: x}, 2)`, hooked(4), "json_encoding: .k: (hooked) its JSON is invalid: invalid UTF-8")
	// escapes as written: an octet escape passes and decodes as its octet; another lone surrogate is refused
	expectRun(t, j+`out = json.encode(x).string()`, hooked(7), `{"s":"a\udcffb","t":"\u0041\u00e9"}`)
	expectRun(t, j+`out = json.decode(json.encode(x)).s == string(b"a\xffb")`, hooked(7), true)
	expectRun(t, j+`out = json.encode({k: x}, 2).string()`, hooked(7), "{\n  \"k\": {\n    \"s\": \"a\\udcffb\",\n    \"t\": \"\\u0041\\u00e9\"\n  }\n}")
	expectError(t, j+`json.encode([x])`, hooked(8), "json_encoding: [0]: (hooked) its JSON is invalid: invalid surrogate pair `\\ud800\"]` in string")
	for n, want := range map[uint64]string{3: `{"a":1,"a":2}`, 4: "\"\xff\"", 7: `{"s":"a\udcffb","t":"\u0041\u00e9"}`} {
		b, err := core.Value{Type: MyHooked, Data: n}.EncodeJSON()
		require.NoError(t, err)
		require.Equal(t, want, string(b))
	}
	expectError(t, j+`json.encode([x])`, hooked(6), "json_encoding: [0]: value type hooked does not support JSON encoding")
}

// A builtin that works through a type hook serves a host type implementing it (P-28), though its header names the
// builtin types only: len through Len, copy_shallow through Copy, freeze_shallow through the header; a host type
// without the hook keeps the hook's own refusal (remove: no Delete hook, not_deletable).
func TestBuiltinsServeHostTypeHooks(t *testing.T) {
	t.Parallel()
	xs := Opts().Symbol("x", NewStringArrayValue([]string{"a", "b", "c"})).Skip2ndPass()
	expectRun(t, `out = len(x)`, xs, 3)
	expectRun(t, `out = copy_shallow(x) == x`, xs, true)
	expectRun(t, `out = is_immutable(freeze_shallow(x))`, xs, true)
	expectError(t, `remove(x, "a")`, xs, "not_deletable")
}

// An embedder module is a type in the embedder range: it answers one immutable value, the same for every import, may
// amend its descriptor before Register.
func TestEmbedderModule(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	const tid = uint8(230)
	b := core.NewModule(tid, "embedder_mod", true).
		PureFn(memberScaled, 0, "(x)", func(_ core.VM, args []core.Value) (core.Value, error) {
			n, _ := args[0].AsInt()
			return core.IntValue(2 * n), nil
		}).
		Const(memberLabel, core.NewStringValue("embedder"))
	b.Descr().String = func(v core.Value) string { return fmt.Sprintf("embedder_mod@%p", v.Ptr) }
	require.NoError(t, b.Register())

	expectRun(t, `m := import("embedder_mod"); out = [m.scaled(21), m.label]`, nil, ARR{42, "embedder"})
	// a count the dispatcher refuses is refused by the compiler
	expectError(t, `m := import("embedder_mod"); m.scaled()`, nil, "wrong_num_arguments: (embedder_mod.scaled) expected (x), got ()")
	expectCompileRefused(t, `m := import("embedder_mod"); m.scaled()`, "(embedder_mod.scaled) expected (x), got 0 arguments", "", "")
	expectError(t, `m := import("embedder_mod"); m.nope`, nil, "module 'embedder_mod' has no member 'nope'") // a compile error
	expectError(t, `m := import("embedder_mod"); out = type_name(m)`, Opts().Optimize(compiler.O0()), "module 'm' used outside a read")
	// what a host sees of the module value: one singleton, rendered by the amended String hook
	def, ok := core.LookupModule("embedder_mod")
	require.True(t, ok)
	first, second := def.Value(), core.ModuleByType(tid).Value()
	require.True(t, first == second && first.Immutable && first.Type == tid, first.String())
	require.True(t, first.String() == second.String() && strings.HasPrefix(first.String(), "embedder_mod@"), first.String())
	require.True(t, slices.Contains(core.ModuleNames(), "embedder_mod"))
	require.True(t, slices.Contains(core.PureModuleNames(), "embedder_mod"))
}

// An embedder's body may accept more than its template says: the compiler refuses only what the dispatcher does.
func TestEmbedderModuleCount(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	require.NoError(t, core.NewModule(230, "embedder_count", true).
		PureFn(memberScaled, 0, "(x[, y])", func(_ core.VM, args []core.Value) (core.Value, error) {
			return core.IntValue(int64(len(args))), nil
		}).Register())
	expectRun(t, `m := import("embedder_count"); out = [m.scaled(1), m.scaled(1, 2, 3)]`, nil, ARR{1, 3})
	expectCompileRefused(t, `m := import("embedder_count"); m.scaled()`, "(embedder_count.scaled) expected (x[, y]), got 0 arguments", "", "")
	// the same for a host type's member
	expectCompileRefused(t, `f := func(tabled v) { return v.scaled() }`, "(scaled) expected (x), got 0 arguments", "", "")
	expectError(t, `f := func(tabled v) { return v.array(1, 2, 3) }; f(1)`, nil, "invalid_argument_type")
}

// A module converts to nothing — an embedder module included: a function named like a conversion with the conversion
// template is a function of the module, and a module is no value a conversion takes.
func TestEmbedderModuleConversions(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	const tid = uint8(230)
	b := core.NewModule(tid, "conv_mod", true).
		PureFn(members.Int, 0, "([default])", func(core.VM, []core.Value) (core.Value, error) { return core.IntValue(7), nil })
	b.Descr().AsInt = func(core.Value) (int64, bool) { return 9, true }
	b.Descr().AsString = func(core.Value) (string, bool) { return "hook", true }
	require.NoError(t, b.Register())

	expectRun(t, `m := import("conv_mod"); out = m.int()`, nil, 7) // a function of the module, not its conversion
	expectError(t, `m := import("conv_mod"); int(m)`, Opts().Optimize(compiler.O0()), "module 'm' used outside a read")
	expectError(t, `m := import("conv_mod"); m.array()`, nil, "module 'conv_mod' has no member 'array'")
	expectError(t, `int(import("math"))`, Opts().Optimize(compiler.O0()), "module 'math' used outside a read")
}

// The conversion-name rule holds every value type's table, a module-owned type's included, but not a module's own
// functions: they are never conversions, so an impure int(lo, hi) is just a function of the module.
func TestEmbedderModuleConversionNames(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	const tid = uint8(230)
	b := core.NewModule(tid, "conv_names", true).
		Fn(members.Int, 0, "(lo, hi)", func(_ core.VM, args []core.Value) (core.Value, error) {
			lo, _ := args[0].AsInt()
			hi, _ := args[1].AsInt()
			return core.IntValue(lo + hi), nil
		})
	require.NoError(t, b.Register())
	expectRun(t, `m := import("conv_names"); out = m.int(1, 2)`, nil, 3)

	registry.Reset() // the run sealed the registries: the next module registers as if first

	noop := func(core.VM, core.Value, member.ID, []core.Value) (core.Value, error) { return core.Undefined, nil }
	owned := core.NewModule(231, "conv_owned", true).
		Type(232, "conv_owned.thing", core.ValueTypeDescr{Methods: []core.Method{members.Int: core.NewPureMethod("(lo, hi)", noop)}})
	err := owned.Register()
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), "(int) is a conversion: it must be pure with the template ([int ?default])"), err.Error())
	require.True(t, core.ModuleByType(231) == nil, "a refused module is not registered")
}

// The builder refuses what would make a module ambiguous; each refusal is a host error from Register.
func TestModuleBuilderRefusals(t *testing.T) {
	// not parallel: registers (resetRegistry)
	resetRegistry(t)
	noop := func(core.VM, []core.Value) (core.Value, error) { return core.Undefined, nil }
	cases := []struct {
		name string
		b    *core.ModuleBuilder
		msg  string
	}{
		{"unbound id", core.NewModule(231, "m1", true).PureFn(member.ID(4000), 0, "()", noop), "is not bound"},
		{"same name twice", core.NewModule(231, "m1", true).PureFn(memberScaled, 0, "()", noop).Const(memberScaled, core.IntValue(1)), "declared twice"},
		{"slot twice", core.NewModule(231, "m1", true).PureFn(memberScaled, 0, "()", noop).PureFn(memberLabel, 0, "()", noop), "already filled"},
		{"slot out of range", core.NewModule(231, "m1", true).PureFn(memberScaled, 128, "()", noop), "out of range"},
		{"language type id", core.NewModule(value.Array, "m1", true), "not a module type id"},
		{"builtin name", core.NewModule(231, "math", true), "name already registered"},
		{"result of no function", core.NewModule(231, "m1", true).PureFn(memberScaled, 0, "()", noop).Returns(memberLabel, "int"), `Returns: "label" is no function of the module`},
		{"result of a constant", core.NewModule(231, "m1", true).Const(memberLabel, core.IntValue(1)).Returns(memberLabel, "int"), `Returns: "label" is no function of the module`},
		{"builtin module id", core.NewModule(value.ModuleMath, "m1", true), "already module 'math'"},
		// an owned type is checked as SetValueType checks one: its hooks must be coherent
		{"owned positional without hooks", core.NewModule(231, "m1", true).Type(232, "m1.owned", core.ValueTypeDescr{Positional: true}), "(module m1) type 232: Positional requires Len"},
		{"owned multi-write without the single write", core.NewModule(231, "m1", true).Type(232, "m1.owned", core.ValueTypeDescr{
			AssignIndexMany: func(core.Value, []core.Value, []core.Value) error { return nil }}), "(module m1) type 232: AssignIndexMany requires AssignIndex"},
		// an owned type's static name is the module's name, a dot, then a writable name
		{"owned type under another module's name", core.NewModule(231, "m1", true).Type(232, "fin.year_fraction", core.ValueTypeDescr{}), `(module m1) type 232: name "fin.year_fraction" does not start with "m1."`},
		{"owned type under a builtin name", core.NewModule(231, "m1", true).Type(232, "array", core.ValueTypeDescr{}), `(module m1) type 232: name "array" does not start with "m1."`},
		{"owned type under an unwritable name", core.NewModule(231, "m1", true).Type(232, "m1.Array", core.ValueTypeDescr{}), `(module m1) type 232: "m1.Array" is no type name a declaration can write`},
		// so is the module's own descriptor, amended through Descr
		{"own descriptor positional without hooks", func() *core.ModuleBuilder {
			b := core.NewModule(231, "m1", true)
			d := b.Descr()
			d.Positional, d.Len = true, nil
			return b
		}(), "(module m1) type 231: Positional requires Len"},
	}
	for _, c := range cases {
		err := c.b.Register()
		require.Error(t, err, c.name)
		e := errs.AsError(err)
		require.True(t, e != nil && e.Kind == errs.KindHost, c.name)
		require.True(t, strings.Contains(e.Message, c.msg), "%s: %s", c.name, e.Message)
	}
}

// The builtin modules register each type they own under its full name and their own type under `module`.
func TestModuleOwnedTypeNames(t *testing.T) {
	t.Parallel()
	for name, id := range map[string]uint8{
		"fin.year_fraction": value.FinYearFraction, "fin.tiered_rates": value.FinTieredRates,
		"fin.tiered_charges": value.FinTieredCharges, "fin.dated_rates": value.FinDatedRates,
		"fin.dated_charges": value.FinDatedCharges, "fs.file": value.FsFile,
		"exec.command": value.ExecCommand, "exec.process": value.ExecProcess, "rand.generator": value.RandGenerator,
	} {
		ids, ok := core.LookupTypeName(name)
		require.True(t, ok && ids == core.TypeIDsOf(id), name)
		require.Equal(t, name, core.StaticTypeName(id))
	}
	mods, _ := core.LookupTypeName("module")
	for _, name := range core.ModuleNames() {
		def, _ := core.LookupModule(name)
		require.True(t, mods.Has(def.Type), name)
		require.Equal(t, "module", core.StaticTypeName(def.Type), name)
	}
}
