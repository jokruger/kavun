package core

import (
	"fmt"
	"strings"

	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/seq"
)

// UnpackKind is what one target of a destructuring list takes from the value.
type UnpackKind uint8

const (
	// UnpackOne takes one part: the next position, or the key named like the target (`name`, `_`, `?name`).
	UnpackOne UnpackKind = iota
	// UnpackRest takes all that is left (`...name`, `..._`): the tail by position, the value without the named keys
	// by name.
	UnpackRest
)

// UnpackTarget is one target of a destructuring list, as the static pool holds it (core.Static.Unpacks).
type UnpackTarget struct {
	Name string     // the bound name; "" for '_', whose part is taken (and checked) but never bound
	Kind UnpackKind // what the target takes
	Soft bool       // ?name: a part the value does not hold is acceptable
}

// Unpack destructures v into targets — the run-time half of a destructuring assignment. Every check runs before
// the first part is read, and nothing is bound by the caller unless Unpack answers nil, so a destructuring is all-or-nothing.
// dst receives one part per named target (Name != ""), in target order; its length is the count of named targets.
//
// By position — a value whose type is Positional (array, string, bytes, runes, range, an embedder sequence): the
// list's positions must match the value's length exactly (unpack_count); a soft target's position may be past the
// end (undefined); a rest target takes the tail. One position reads as v[i] (AccessIndex), the rest as v[i:]
// (Slice) — an array for a range, which has no slice.
//
// By name — dict, record, module: each named target reads the key (the member, for a module) named like it, a miss
// raising as the strict single read does (MissError) unless the target is soft; a rest target binds a dict or a
// record without the keys the list names (soft names included). A named rest target on a module raises
// invalid_unpack_type. Any other value raises invalid_unpack_type.
//
// IMPURE by contract when v is a module (AccessNamedProperty takes the VM); PURE otherwise.
func Unpack(vm VM, v Value, targets []UnpackTarget, dst []Value) error {
	switch {
	case v.IsPositional():
		return unpackPositions(vm, v, targets, dst)
	case v.Type == value.Dict || v.Type == value.Record || isModuleType(v.Type):
		return unpackNames(vm, v, targets, dst)
	}
	return errs.NewInvalidUnpackTypeError(v.TypeName())
}

// unpackPositions is Unpack by position.
func unpackPositions(vm VM, v Value, targets []UnpackTarget, dst []Value) error {
	// the count, from the list's shape alone; only then the reads
	length := v.Len()
	least, most, hasRest := UnpackBounds(targets)
	if length < least || (!hasRest && length > most) {
		e := errs.NewUnpackCountError(UnpackExpected(least, most, hasRest), fmt.Sprintf("%s of length %d", v.TypeName(), length))
		e.Hint = unpackCountHint
		return e
	}

	pos, d := int64(0), 0
	for _, t := range targets {
		var part Value
		var err error
		switch t.Kind {
		case UnpackOne:
			if t.Name != "" {
				part = Undefined
				if pos < length {
					idx := IntValue(pos)
					var found bool
					part, found, err = v.AccessIndex(idx)
					if err == nil && !found {
						err = withoutHint(MissError(v, idx, false))
					}
				}
			}
			pos++
		case UnpackRest:
			if t.Name != "" {
				part, err = unpackPart(vm, v, min(pos, length), length)
			}
			pos = length
		}
		if err != nil {
			return err
		}
		if t.Name != "" {
			dst[d] = part
			d++
		}
	}
	return nil
}

// UnpackBounds answers the positions a target list takes by position, from its shape alone: at least least (every
// position up to the end of its last strict target), at most most unless it has a rest target (hasRest: no upper
// bound). The compiler's literal count check and Unpack read the same rule here.
func UnpackBounds(targets []UnpackTarget) (least, most int64, hasRest bool) {
	for _, t := range targets {
		switch t.Kind {
		case UnpackOne:
			most++
		case UnpackRest:
			hasRest = true
		}
		if !t.Soft && t.Kind != UnpackRest {
			least = most // a strict target needs every position up to its own end
		}
	}
	return least, most, hasRest
}

// UnpackExpected spells the positions a target list takes (UnpackBounds), for the count error.
func UnpackExpected(least, most int64, hasRest bool) string {
	switch {
	case hasRest:
		return "at least " + positions(least)
	case least == most:
		return positions(most)
	}
	return fmt.Sprintf("%d to %s", least, positions(most))
}

// positions spells a count of positions.
func positions(n int64) string {
	if n == 1 {
		return "1 position"
	}
	return fmt.Sprintf("%d positions", n)
}

// unpackPart answers the positions lo … hi-1 of a positional value as one part — the rest: v[lo:hi] in the value's
// own type, an array of the elements for a range (a range has no slice).
func unpackPart(vm VM, v Value, lo, hi int64) (Value, error) {
	if v.Type != value.IntRange {
		return v.Slice(vm, IntValue(lo), IntValue(hi), 0)
	}
	n, err := seq.AllocLen("unpack", hi-lo)
	if err != nil {
		return Undefined, err
	}
	if err := Charge(vm, "unpack", ArrayFootprint(n)); err != nil { // a range's ints: count-driven
		return Undefined, err
	}
	elems := make([]Value, n)
	for i := range elems {
		idx := IntValue(lo + int64(i))
		e, found, err := v.AccessIndex(idx)
		if err == nil && !found {
			err = withoutHint(MissError(v, idx, false))
		}
		if err != nil {
			return Undefined, err
		}
		elems[i] = e
	}
	return NewArrayValue(elems, false), nil
}

// unpackNames is Unpack by name.
func unpackNames(vm VM, v Value, targets []UnpackTarget, dst []Value) error {
	module := isModuleType(v.Type)
	for _, t := range targets {
		if t.Kind == UnpackRest && t.Name != "" && module {
			return errs.NewInvalidUnpackTargetError(fmt.Sprintf("cannot destructure module '%s' with a rest target: a module cannot be narrowed", moduleName(v)))
		}
	}
	d := 0
	for _, t := range targets {
		if t.Name == "" {
			continue // '_', '..._': nothing to read, nothing to bind
		}
		var part Value
		switch t.Kind {
		case UnpackOne:
			var found bool
			var err error
			if module {
				part, found, err = v.AccessNamedProperty(vm, t.Name)
			} else {
				part, found, err = v.AccessIndex(NewStringValue(t.Name))
			}
			if err != nil {
				return err
			}
			if !found {
				if !t.Soft {
					if module {
						return MissError(v, NewStringValue(t.Name), module) // the module's name hints
					}
					return replaceHint(MissError(v, NewStringValue(t.Name), module), optionalNameHint(t.Name))
				}
				part = Undefined
			}
		case UnpackRest:
			var err error
			if part, err = unpackWithout(vm, v, targets); err != nil {
				return err
			}
		}
		dst[d] = part
		d++
	}
	return nil
}

// unpackWithout answers a dict or a record without the keys a target list names: a new, mutable value of the same
// type, charged to vm's memory budget (derived: its size is the source's; the keys are shared).
func unpackWithout(vm VM, v Value, targets []UnpackTarget) (Value, error) {
	var elems map[string]Value
	if v.Type == value.Dict {
		elems = (*Dict)(v.Ptr).Elements
	} else {
		elems = (*Record)(v.Ptr).Elements
	}
	if err := Charge(vm, "unpack", MapFootprint(len(elems), 0)); err != nil {
		return Undefined, err
	}
	out := make(map[string]Value, len(elems))
	for k, e := range elems {
		out[k] = e
	}
	for _, t := range targets {
		if t.Kind == UnpackOne && t.Name != "" {
			delete(out, t.Name)
		}
	}
	if v.Type == value.Dict {
		return NewDictValue(out, false), nil
	}
	return NewRecordValue(out, false), nil
}

// FormatUnpackTargets spells a target list as a script writes it: `a, ?b, ..._`.
func FormatUnpackTargets(targets []UnpackTarget) string {
	var b strings.Builder
	for i, t := range targets {
		if i > 0 {
			b.WriteString(", ")
		}
		if t.Kind == UnpackRest {
			b.WriteString("...")
		}
		if t.Soft {
			b.WriteByte('?')
		}
		if t.Name == "" {
			b.WriteByte('_')
		} else {
			b.WriteString(t.Name)
		}
	}
	return b.String()
}
