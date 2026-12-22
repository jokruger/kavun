package core

import (
	"fmt"
	"math"
	"reflect"

	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/seq"
	"github.com/jokruger/kavun/internal/text"
)

// WriteMany answers the multi-write x[item1, …, itemN] = v: a positional unpack of v into the parts the key list
// names. The key list is the read's (ReadMany): an item that is a list (IsKeyList) contributes its elements, and a
// list held by a list raises invalid_index_type. v must have positions (Positional) and exactly one per key — the
// i-th key receives v[i] — else it raises unpack_count; a value with no positions raises invalid_unpack_type (one
// value is never written to every part, and a keyed value is not copied by name). Every check — v, the count, then
// the receiver, every key and every value, by the type's AssignIndexMany — runs before the first part is written,
// so a failing multi-write leaves the receiver as it was. A type without the hook takes no multi-write: it raises
// not_assignable before anything is written, also for one key (x[k,] = v) and for an empty key list. A repeated key
// is written in order: the last value wins. An empty key list writes nothing on a receiver that takes a multi-write,
// and raises on one that does not (a frozen container, a string, a range, a module, a scalar, a type without
// AssignIndexMany).
//
// items is only read — it may be the VM's stack. Nothing proportional to a range among the keys is allocated before
// the count matched len(v), and then the write is a count-driven request to vm's memory budget (its key and value
// buffers and the entries it writes, charged before the make; nil vm: no budget).
// IMPURE by contract (mutates recv)
func WriteMany(vm VM, recv Value, items []Value, v Value) error {
	n, err := multiWriteLen(v)
	if err != nil {
		return err
	}
	total := int64(0)
	for _, it := range items {
		k := int64(1)
		switch it.Type {
		case value.Array:
			k = int64(len((*Array)(it.Ptr).Elements))
		case value.IntRange:
			k = (*IntRange)(it.Ptr).Len()
		}
		if k > math.MaxInt64-total {
			total = math.MaxInt64 // past any value's length
			break
		}
		total += k
	}
	if total != n {
		return errs.NewMultiWriteCountError(total, fmt.Sprintf("%s of length %d", v.TypeName(), n))
	}
	if n == 0 {
		return assignIndexMany(recv, nil, nil) // writes nothing, but a receiver that is not assignable raises
	}
	if _, err := seq.AllocLen("multi-write", n); err != nil {
		return err
	}
	if err := Charge(vm, "multi-write", n*2*ValueSize+MapWriteCharge(recv, int(n))); err != nil { // keys and values read, the entries
		return err
	}
	keys := make([]Value, 0, n)
	for _, it := range items {
		switch it.Type {
		case value.Array:
			for _, k := range (*Array)(it.Ptr).Elements {
				if IsKeyList(k) {
					e := errs.NewInvalidIndexTypeError("multi-write", "a key", k.TypeName())
					e.Message += ": a list of keys cannot hold a list"
					return e
				}
				keys = append(keys, k)
			}
		case value.IntRange:
			r := (*IntRange)(it.Ptr)
			for i := range r.Len() {
				k, _ := r.Get(i)
				keys = append(keys, IntValue(k))
			}
		default:
			keys = append(keys, it)
		}
	}
	vals, err := positionalParts(v, n)
	if err != nil {
		return err
	}
	return assignIndexMany(recv, keys, vals)
}

// WriteNames answers the multi-write by name r.(a, b) = v: the positional unpack of v (as WriteMany checks it)
// into the parts the names select. Only a record takes it — its fields are its keys, so it is written all-or-nothing
// through its AssignIndexMany with the names as string keys. Any other receiver raises, and nothing is written on
// this path: an embedder type, or a type that takes a selector write (TakesSelectorWrite), raises not_assignable
// "does not support the multi-write", since its selector writes are not atomic; a builtin type that takes none
// (every builtin type but record) raises what the single write x.a = v raises for the first name (dict:
// invalid_selector; array, module, undefined: not_assignable) — a write its descriptor guarantees to refuse.
// names is the name form's static list: only read.
// IMPURE by contract (mutates recv)
func WriteNames(vm VM, recv Value, names []UnpackTarget, v Value) error {
	n, err := multiWriteLen(v)
	if err != nil {
		return err
	}
	if int64(len(names)) != n {
		return errs.NewMultiWriteCountError(int64(len(names)), fmt.Sprintf("%s of length %d", v.TypeName(), n))
	}
	vals, err := positionalParts(v, n)
	if err != nil {
		return err
	}
	if recv.Type == value.Record {
		keys := make([]Value, len(names))
		for i, nm := range names {
			keys[i] = NewStringValue(nm.Name)
		}
		return assignIndexMany(recv, keys, vals)
	}
	if embedderTypes[recv.Type] || len(names) == 0 || ValueTypes[recv.Type].TakesSelectorWrite() {
		return errs.NewNoMultiWriteError(recv.TypeName(), "x.(a, b) = v")
	}
	// the type takes no selector write: the first name's single write raises (its error), writing nothing
	nm := names[0].Name
	if err := recv.AssignProperty(vm, member.Lookup(nm), nm, vals[0]); err != nil {
		return err
	}
	return errs.NewInternalError(fmt.Sprintf("(multi-write) type %s took a selector write", recv.TypeName())) // unreachable
}

// selectorWriteRefusals are the AssignNamedProperty hooks that write nothing of their own: each writes only through
// a property's Set (AssignPropertyByLookup) and otherwise refuses.
var selectorWriteRefusals = [...]func(VM, Value, string, Value) error{
	defaultAssignNamedProperty,  // not_assignable
	dictTypeAssignNamedProperty, // invalid_selector: d.name = v is refused, as d.name is
}

// TakesSelectorWrite reports whether the type can take a selector write x.name = v at all: a property with a Set, or
// an AssignNamedProperty hook other than core's refusing ones. False means every selector write raises without
// writing anything.
// PURE by contract
func (d *ValueTypeDescr) TakesSelectorWrite() bool {
	for _, p := range d.Properties {
		if p.Set != nil {
			return true
		}
	}
	if d.AssignNamedProperty == nil {
		return false // not installed: installValueType gives it defaultAssignNamedProperty
	}
	hook := reflect.ValueOf(d.AssignNamedProperty).Pointer()
	for _, refuse := range selectorWriteRefusals {
		if reflect.ValueOf(refuse).Pointer() == hook {
			return false
		}
	}
	return true
}

// multiWriteLen answers the count of positions of a multi-write's value, raising for a value with none.
func multiWriteLen(v Value) (int64, error) {
	if !v.IsPositional() {
		keyed := v.Type == value.Dict || v.Type == value.Record || isModuleType(v.Type)
		return 0, errs.NewMultiWriteValueError(v.TypeName(), keyed)
	}
	return v.Len(), nil
}

// positionalParts answers v[0] … v[n-1] of a positional value in a new slice — what each single read v[i] answers:
// an array's elements, the runes of a string or runes, the bytes of bytes, the ints of a range. The parts are read
// before anything is written, so a value that is the receiver itself (a[1, 0] = a) unpacks as it was.
func positionalParts(v Value, n int64) ([]Value, error) {
	vals := make([]Value, n)
	switch v.Type {
	case value.Array:
		copy(vals, (*Array)(v.Ptr).Elements)
	case value.String:
		for i, r := range text.DecodeText(*(*string)(v.Ptr)) {
			vals[i] = RuneValue(r)
		}
	case value.Runes:
		for i, r := range (*Runes)(v.Ptr).Elements {
			vals[i] = RuneValue(r)
		}
	case value.Bytes:
		for i, b := range (*Bytes)(v.Ptr).Elements {
			vals[i] = ByteValue(b)
		}
	case value.IntRange:
		r := (*IntRange)(v.Ptr)
		for i := range vals {
			k, _ := r.Get(int64(i))
			vals[i] = IntValue(k)
		}
	default:
		// an embedder sequence: its single read, in runs
		var keys [readChunk]Value
		var found [readChunk]bool
		for at := int64(0); at < n; at += readChunk {
			m := int(min(n-at, readChunk))
			for k := range m {
				keys[k] = IntValue(at + int64(k))
			}
			missed, err := accessIndexMany(v, keys[:m], vals[at:at+int64(m)], found[:m])
			if err != nil {
				return nil, err
			}
			if missed > 0 {
				for k := range m {
					if !found[k] {
						return nil, withoutHint(MissError(v, keys[k], false))
					}
				}
			}
		}
	}
	return vals, nil
}

// assignIndexMany runs the type's AssignIndexMany (with no keys too: it checks the receiver). Every installed type
// has one: a type that declares none refuses (installValueType).
// IMPURE by contract (mutates recv)
func assignIndexMany(recv Value, keys []Value, vals []Value) error {
	return ValueTypes[recv.Type].AssignIndexMany(recv, keys, vals)
}

// multiWriteNames reads the keys of a multi-write into the keyed value recv (dict, record) as the single write reads
// one: a key (keyText), else invalid_index_type.
//
// PURE by contract.
func multiWriteNames(recv Value, keys []Value) ([]string, error) {
	names := make([]string, len(keys))
	for i, k := range keys {
		s, ok := keyText(k)
		if !ok {
			return nil, keyTypeError("key assign", recv, k)
		}
		names[i] = s
	}
	return names, nil
}
