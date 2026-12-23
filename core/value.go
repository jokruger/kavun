package core

import (
	"fmt"
	"strings"
	"time"
	"unsafe"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
)

// Value represents a boxed Kavun value.
type Value struct {
	Type      uint8
	Immutable bool
	Data      uint64
	Ptr       unsafe.Pointer
}

// RefValue is a dummy constructor used in internal generics.
func RefValue(v Value) Value {
	return v
}

func (v *Value) Set(val Value) {
	*v = val
}

// PURE by contract
// EncodeJSON is the SINGLE translation point for the EncodeJSON hooks: a hook may answer a raw Go error, and this
// turns it into a recoverable json_encoding error exactly once. Script-reachable via json.encode, so a bare hook
// error must never travel further — errs.IsCritical reads a non-*errs.Error as fatal and would stop the VM.
//
// A json_encoding error coming back up from a nested element is already translated and already carries its path,
// so it passes through untouched; prefixing at every level used to produce
// "json encoding failed for type array: json encoding failed for type array: …".
func (v Value) EncodeJSON() ([]byte, error) {
	b, err := ValueTypes[v.Type].EncodeJSON(v)
	if err == nil {
		return b, nil
	}
	return nil, jsonEncodeError(v, err)
}

// jsonEncodeError is EncodeJSON's translation of a hook's error for v: a json_encoding error, a fatal one (the
// nesting bound), the encoder's size limit (invalid_value, jsonSizeError) and the run's abort unchanged, anything
// else a json_encoding error naming v's type.
func jsonEncodeError(v Value, err error) error {
	if err == ErrAborted || isJSONSizeError(err) {
		return err
	}
	e := errs.AsError(err)
	if e != nil && (e.Kind == errs.KindJSONEncoding || e.IsFatal()) { // a fatal error (the nesting bound) unchanged
		return err
	}
	je := errs.NewJSONEncodingError(fmt.Sprintf("(%s) %s", v.TypeName(), err.Error()))
	if e != nil {
		je.Hint = e.Hint // the translated error keeps the hook's hint
	}
	return je
}

// binaryCodecError is the SINGLE translation point for the EncodeBinary/DecodeBinary hooks. Those hooks may answer
// raw Go errors internally — the nesting inside a container hook is theirs to shape — but exactly one binary_encoding
// error comes back out, so nothing raw can reach errs.IsCritical and be read as fatal. An error already translated
// by a nested level passes through untouched; one a container wrapped with its own context ("array element at index
// 0: %w") is folded into a single *errs.Error whose message is the element path and the nested reason.
func binaryCodecError(typeName string, err error) error {
	if isFatalError(err) { // the nesting bound: unchanged
		return err
	}
	if e := errs.AsError(err); e != nil && e.Kind == errs.KindBinaryEncoding {
		if err == error(e) {
			return err
		}
		be := errs.NewBinaryEncodingError(strings.Replace(err.Error(), e.Error(), e.Message, 1))
		be.Hint = e.Hint
		return be
	}
	be := errs.NewBinaryEncodingError(fmt.Sprintf("(%s) %s", typeName, err.Error()))
	if e := errs.AsError(err); e != nil {
		be.Hint = e.Hint
	}
	return be
}

// codeEncodeBinary and codeDecodeBinary are the codec hooks of every callable and of a module: the value codec
// carries user DATA, and a function or module is code — it means something only inside one application and
// configuration, and code travels only in bytecode, signed and versioned with it (docs/embedding.md). Both refuse,
// directly or as an element of a container, naming the script-facing type and never the value: a decode target has
// no body to name.
func codeEncodeBinary(v Value) ([]byte, error) {
	return nil, errs.NewNoBinaryEncodingError(codeTypeName(v))
}

func codeDecodeBinary(v *Value, _ []byte) error {
	return errs.NewNoBinaryEncodingError(codeTypeName(*v))
}

func codeTypeName(v Value) string {
	if v.IsCallable() {
		return "function"
	}
	return "module"
}

// jsonPathPrefix prepends one path segment to a nested json_encoding failure, so the error names WHERE in the
// structure it happened: "[0].price: (function) value type function does not support JSON encoding". A segment is
// "[i]" for an array index and ".key" for a dict/record key; consecutive segments join directly, and the first one
// is separated from the reason by ": ".
func jsonPathPrefix(seg string, err error) error {
	e := errs.AsError(err)
	if e == nil || e.Kind != errs.KindJSONEncoding {
		return err
	}
	var je *errs.Error
	if strings.HasPrefix(e.Message, "[") || strings.HasPrefix(e.Message, ".") {
		je = errs.NewJSONEncodingError(seg + e.Message)
	} else {
		je = errs.NewJSONEncodingError(seg + ": " + e.Message)
	}
	je.Hint = e.Hint
	return je
}

// PURE by contract
func (v Value) EncodeBinary() ([]byte, error) {
	b, err := ValueTypes[v.Type].EncodeBinary(v)
	return binaryEnvelope(v, b, err)
}

// binaryEnvelope is v's encoding around its body b (the type, the immutable flag), or err translated
// (binaryCodecError).
func binaryEnvelope(v Value, b []byte, err error) ([]byte, error) {
	if err != nil {
		return nil, binaryCodecError(v.TypeName(), err)
	}
	i := byte(0)
	if v.Immutable {
		i = byte(1)
	}
	return append([]byte{v.Type, i}, b...), nil
}

// IMPURE by contract (mutates target)
func (v *Value) DecodeBinary(data []byte) error {
	if len(data) < 2 {
		return errs.NewBinaryEncodingError(fmt.Sprintf("(decode) type header: expected at least 2 bytes, got %d", len(data)))
	}
	var t Value
	t.Type = data[0]
	t.Immutable = data[1] != 0
	if err := ValueTypes[t.Type].DecodeBinary(&t, data[2:]); err != nil {
		return binaryCodecError(t.TypeName(), err)
	}
	*v = t
	return nil
}

// GobEncode wraps binary encoding so gob does not reflect over unsafe.Pointer field.
func (v Value) GobEncode() ([]byte, error) {
	return v.EncodeBinary()
}

// GobDecode wraps binary decoding to mirror GobEncode.
func (v *Value) GobDecode(data []byte) error {
	return v.DecodeBinary(data)
}

// LOCALISED-STATE by contract (advances iterator cursor)
func (v Value) Next() bool {
	return ValueTypes[v.Type].Next(v)
}

// LOCALISED-STATE by contract (reads iterator cursor)
func (v Value) Key() (Value, error) {
	return ValueTypes[v.Type].Key(v)
}

// LOCALISED-STATE by contract (reads iterator cursor)
// Elem is the single-variable for-in binding: the container's ELEMENT — the Value hook everywhere except map
// iterators, whose element is the KEY (the value is the attachment; the two-variable form reads both).
func (v Value) Elem() (Value, error) {
	return ValueTypes[v.Type].Elem(v)
}

func (v Value) Value() (Value, error) {
	return ValueTypes[v.Type].Value(v)
}

// PURE by contract
func (v Value) TypeName() string {
	return ValueTypes[v.Type].Name(v)
}

// PURE by contract
func (v Value) Format(sp fspec.FormatSpec) (string, error) {
	return ValueTypes[v.Type].Format(v, sp)
}

// PURE by contract
func (v Value) String() string {
	return ValueTypes[v.Type].String(v)
}

// PURE by contract
func (v Value) Interface() any {
	return ValueTypes[v.Type].Interface(v)
}

// PURE by contract
func (v Value) Arity() int {
	return ValueTypes[v.Type].Arity(v)
}

// FuncInfo answers a callable's descriptor — name, definition location, signature, result (see FuncInfo) — and
// false for a value that is not callable.
// PURE by contract
func (v Value) FuncInfo() (FuncInfo, bool) {
	return ValueTypes[v.Type].FuncInfo(v)
}

// PURE by contract
// IsExtensionType reports whether type t is one the language core does not know by id — a module-owned type
// (144–191) or an embedder type (192+). The free builtins len, copy_shallow and freeze_shallow answer such a value
// through its own hooks instead of refusing it; the free conversions fall back to hooks for an embedder type only
// (Value.IsUserDefined), since a module-owned type declares its conversions as members.
func IsExtensionType(t uint8) bool {
	return t >= value.FirstModuleOwnedType
}

func (v Value) IsPrimitive() bool {
	return v.Type <= value.LastPrimitiveType
}

// PURE by contract
func (v Value) IsUserDefined() bool {
	return v.Type >= value.FirstUserDefinedType
}

// PURE by contract
func (v Value) IsTrue() (bool, error) {
	if functionTypes[v.Type] {
		return false, functionTruthError(v) // a function has no truth value (core/function.go)
	}
	return ValueTypes[v.Type].IsTrue(v)
}

// PURE by contract
func (v Value) IsIterable() bool {
	return ValueTypes[v.Type].IsIterable(v)
}

// PURE by contract
func (v Value) IsCallable() bool {
	return ValueTypes[v.Type].IsCallable(v)
}

// PURE by contract
func (v Value) IsVariadic() bool {
	return ValueTypes[v.Type].IsVariadic(v)
}

// PURE by contract
// Contains is the `in` operator: exactly the contains member's VALUE readings — element | run | family,
// full member acceptance — raising on an unacceptable operand. A callable operand raises too: an operator
// operand is always a value; a test is the member's (contains_if(f) ≡ any(f)).
//
// vm is the run's VM (nil outside a run): the comparisons of an array's elements poll its abort.
func (v Value) Contains(vm VM, e Value) (bool, error) {
	return ValueTypes[v.Type].Contains(vm, v, e)
}

// PURE by contract
func (v Value) AsValue() (Value, bool) {
	return v, true
}

// PURE by contract
func (v Value) AsBool() (bool, bool) {
	return ValueTypes[v.Type].AsBool(v)
}

// PURE by contract
func (v Value) AsRune() (rune, bool) {
	return ValueTypes[v.Type].AsRune(v)
}

// PURE by contract
func (v Value) AsByte() (byte, bool) {
	return ValueTypes[v.Type].AsByte(v)
}

// PURE by contract
func (v Value) AsInt() (int64, bool) {
	return ValueTypes[v.Type].AsInt(v)
}

// PURE by contract
func (v Value) AsFloat() (float64, bool) {
	return ValueTypes[v.Type].AsFloat(v)
}

// PURE by contract
func (v Value) AsDecimal() (dec128.Dec128, bool) {
	return ValueTypes[v.Type].AsDecimal(v)
}

// PURE by contract
func (v Value) AsTime() (time.Time, bool) {
	return ValueTypes[v.Type].AsTime(v)
}

// PURE by contract
func (v Value) AsDate() (civil.Date, bool) {
	return ValueTypes[v.Type].AsDate(v)
}

// PURE by contract
func (v Value) AsString() (string, bool) {
	return ValueTypes[v.Type].AsString(v)
}

// PURE by contract
func (v Value) AsRunes() ([]rune, bool) {
	return ValueTypes[v.Type].AsRunes(v)
}

// PURE by contract
func (v Value) AsBytes() ([]byte, bool) {
	return ValueTypes[v.Type].AsBytes(v)
}

// PURE by contract
func (v Value) AsArray() ([]Value, bool) {
	return ValueTypes[v.Type].AsArray(v)
}

// PURE by contract
func (v Value) AsIntRange() (IntRange, bool) {
	return ValueTypes[v.Type].AsIntRange(v)
}

// PURE by contract
func (v Value) AsDict() (map[string]Value, bool) {
	return ValueTypes[v.Type].AsDict(v)
}

// PURE by contract.
//
// A function is a slot (core/function.go): it equals every function, uncompared, and no other value.
func (v Value) Equal(rhs Value) bool {
	if functionTypes[v.Type] || functionTypes[rhs.Type] {
		return functionSlotEqual(v, rhs)
	}
	return ValueTypes[v.Type].Equal(v, rhs, false)
}

// PURE by contract.
func (v Value) BinaryOp(vm VM, op token.Token, rhs Value) (Value, error) {
	return ValueTypes[v.Type].BinaryOp(vm, v, rhs, op, false)
}

// PURE by contract
func (v Value) UnaryOp(vm VM, op token.Token) (Value, error) {
	return ValueTypes[v.Type].UnaryOp(vm, v, op)
}

// PURE by contract: deep=true recursively copies nested Values (copy()); deep=false copies only the top-level
// container/wrapper, sharing nested structure (copy_shallow()).
func (v *Value) Copy(vm VM, deep bool) (Value, error) {
	return ValueTypes[v.Type].Copy(vm, *v, deep)
}

// CallMember answers x.name(args): the type's Methods[id] when that slot is filled, else its CallNamedMethod hook.
// id is a hint and name the truth — id Unknown (bytecode compiled before the name was bound, or a name never
// bound) is looked up again here, and a miss is always answered by name.
// METHOD-DEPENDENT by contract: purity varies per member, reported by MemberIsPure (see docs/purity.md)
func (v Value) CallMember(vm VM, id member.ID, name string, args []Value) (Value, error) {
	d := &ValueTypes[v.Type]
	if id != member.Unknown && int(id) < len(d.Methods) && d.Methods[id].Fn != nil {
		// Method.Call written out in place: it cannot inline, and this is the hot path of every member call
		m := &d.Methods[id]
		if !m.Sig.admitsFloor(len(args)) {
			return methodCountError(m, v, id, args)
		}
		res, err := m.Fn(vm, v, id, args)
		if err != nil {
			return methodResult(m, v, id, args, res, err)
		}
		return res, nil
	}
	return d.CallNamedMethod(vm, v, name, args)
}

// AccessProperty answers x.name: the type's Properties[id].Get when that slot has one, else a bound member when
// Methods[id] has one (a member function read as a value), else AccessNamedProperty. false is the miss, for the
// caller to answer (MissError is the strict read's error).
// PURE by contract
func (v Value) AccessProperty(vm VM, id member.ID, name string) (Value, bool, error) {
	d := &ValueTypes[v.Type]
	if id != member.Unknown && int(id) < len(d.Properties) && d.Properties[id].Get != nil {
		r, err := d.Properties[id].Get(vm, v, id)
		return r, true, err
	}
	if id != member.Unknown && int(id) < len(d.Methods) && d.Methods[id].Fn != nil {
		if err := Charge(vm, name, BoundMemberSize); err != nil {
			return Undefined, true, err
		}
		return NewBoundMemberValue(v, id, name), true, nil
	}
	return d.AccessNamedProperty(vm, v, name)
}

// AssignProperty answers x.name = r: the type's Properties[id].Set when that slot has one, else
// AssignNamedProperty — so a property with Get and no Set is read-only through the table.
// IMPURE by contract (mutates target)
func (v Value) AssignProperty(vm VM, id member.ID, name string, r Value) error {
	d := &ValueTypes[v.Type]
	if id != member.Unknown && int(id) < len(d.Properties) && d.Properties[id].Set != nil {
		return d.Properties[id].Set(vm, v, id, r)
	}
	return d.AssignNamedProperty(vm, v, name, r)
}

// CallNamedMethod calls the type's name-path hook directly, bypassing the Methods table and the universal members.
// METHOD-DEPENDENT by contract
func (v Value) CallNamedMethod(vm VM, name string, args []Value) (Value, error) {
	return ValueTypes[v.Type].CallNamedMethod(vm, v, name, args)
}

// PURE by contract — false is the miss (see AccessProperty)
func (v Value) AccessNamedProperty(vm VM, name string) (Value, bool, error) {
	return ValueTypes[v.Type].AccessNamedProperty(vm, v, name)
}

// IMPURE by contract (mutates target)
func (v Value) AssignNamedProperty(vm VM, name string, r Value) error {
	return ValueTypes[v.Type].AssignNamedProperty(vm, v, name, r)
}

// PURE by contract — x[k]; false is the miss, for the caller to answer (MissError is the strict read's error)
func (v Value) AccessIndex(k Value) (Value, bool, error) {
	return ValueTypes[v.Type].AccessIndex(v, k)
}

// IsPositional reports whether x[k] reads v's parts by position (a sequence) rather than by key — the type's
// ValueTypeDescr.Positional.
func (v Value) IsPositional() bool {
	return ValueTypes[v.Type].Positional
}

// IMPURE by contract (mutates target) — x[k] = r
func (v Value) AssignIndex(k Value, r Value) error {
	return ValueTypes[v.Type].AssignIndex(v, k, r)
}

// PURE by contract (constructs new iterator)
func (v Value) Iterator(vm VM) (Value, error) {
	return ValueTypes[v.Type].Iterator(vm, v)
}

// CALLABLE-DEPENDENT by contract
func (v Value) Call(vm VM, args []Value) (Value, error) {
	return ValueTypes[v.Type].Call(vm, v, args)
}

// PURE by contract
func (v Value) Len() int64 {
	return ValueTypes[v.Type].Len(v)
}

// MUTATE-DEPENDENT by contract: mutate=true mutates the receiver in place (concat_in_place()); mutate=false
// returns an independent value with the items joined (concat()).
func (v Value) Append(vm VM, args []Value, mutate bool) (Value, error) {
	return ValueTypes[v.Type].Append(vm, v, args, mutate)
}

// MUTATE-DEPENDENT by contract: mutate=true mutates the receiver in place (delete_in_place()); mutate=false
// returns an independent container without the key (delete()).
func (v Value) Delete(vm VM, key Value, mutate bool) (Value, error) {
	return ValueTypes[v.Type].Delete(vm, v, key, mutate)
}

// PURE by contract. The slice v[s:e]: an undefined bound is omitted; soft marks the soft bounds (x[?lo:?hi]) — a
// strict bound out of range raises, a soft one clamps.
func (v Value) Slice(vm VM, s Value, e Value, soft SliceSoft) (Value, error) {
	return ValueTypes[v.Type].Slice(vm, v, s, e, soft)
}

// PURE by contract. An undefined step is an omitted one, exactly like an undefined bound: a[s:e:undefined] is
// a[s:e], answered by the Slice hook, so a SliceStep hook only ever sees a given step.
func (v Value) SliceStep(vm VM, s Value, e Value, step Value, soft SliceSoft) (Value, error) {
	if step.Type == value.Undefined {
		return ValueTypes[v.Type].Slice(vm, v, s, e, soft)
	}
	return ValueTypes[v.Type].SliceStep(vm, v, s, e, step, soft)
}

// PURE by contract: exposed to scripts as freeze_shallow() (member call and free builtin). Despite the naming
// symmetry with freeze()'s "_shallow"/deep split, this never mutates any shared storage — it returns a new
// header (Immutable flag flipped) pointing at the same body, so it's a genuinely pure operation like copy() or
// copy_shallow(), not an "_in_place"-style body mutation: the caller must capture and reassign the result
// (`x = x.freeze_shallow()` / `x = freeze_shallow(x)`) to see any effect on their own variable, and a
// pre-existing sibling binding into the same body is unaffected and stays independently mutable. Renamed from
// freeze_in_place 2026-08-17 — that name wrongly implied the same "mutates without reassignment" behavior as
// concat_in_place/splice_in_place/delete_in_place, which this operation structurally cannot do (Immutable lives
// on the header, not the body).
func (v Value) ToImmutable() (Value, error) {
	t := v
	t.Immutable = true
	return t, nil
}

// PURE by contract: never mutates the receiver or affects any existing alias into it. Deep-copies first
// (Copy(vm, true)), then marks only the fresh, not-yet-observable clone immutable throughout (MarkImmutableDeep) —
// safe for the same reason export's codegen is (see MarkImmutableDeep's own precondition): nothing outside this
// call can reach the clone yet. This is freeze()'s definition; freeze_shallow() is ToImmutable() by another
// name — the explicit twin that skips the detach and so does NOT protect against another live, still-mutable
// alias into the same body.
func (v Value) Freeze(vm VM) (Value, error) {
	c, err := v.Copy(vm, true)
	if err != nil {
		return Undefined, err
	}
	if err := c.MarkImmutableDeep(); err != nil {
		return Undefined, err
	}
	return c, nil
}

// IMPURE by contract (mutates target)
//
// MarkImmutableDeep flips Immutable to true on v and, recursively, on every Value reachable through it —
// array/dict/record elements and an error's payload — without cloning anything. Unlike ToImmutable, which only
// ever flips the top-level flag, this walks into containers so that no reachable nested Value keeps looking
// mutable after the top-level one no longer is. Only safe to call when nothing outside the caller can still
// observe v (or anything under it) as mutable. Deliberately does not recurse into a compiled function's closed-over
// free variables (CompiledFunction.Free) or ValuePtr indirection: those are variable-capture aliasing, a different
// mechanism from container nesting, and out of scope here. Bounded like every recursive walk over a value: past
// MaxNestingDepth (a cyclic container included) it stops with the fatal NestingError, the levels it reached marked.
func (v *Value) MarkImmutableDeep() error {
	return markImmutableAt(v, 0)
}
