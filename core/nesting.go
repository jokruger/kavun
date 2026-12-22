package core

import (
	"errors"
	"strconv"
	"unicode/utf8"

	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

// MaxNestingDepth bounds every recursive operation over a value — render (String / Format, a render's estimate),
// equality, deep copy, deep freeze, JSON and binary encoding, the Go conversion (Interface), flatten: a value nested
// deeper — or one that holds itself, which is infinitely deep — raises the fatal stack_overflow (NestingError)
// instead of exhausting the Go stack, which no recover() reaches and which stops the whole host process. Fatal, as a
// deep call chain is: it is the same condition, the stack the operation needs. The depth counts the builtin
// containers (array, dict, record, error) the operation descends through; the outermost value is level 0.
const MaxNestingDepth = 10_000

// NestingError is the refusal of an operation (op: "format", "==", "copy", …) that would descend past
// MaxNestingDepth: the fatal stack_overflow.
func NestingError(op string) *errs.Error {
	return errs.NewStackOverflowError("nesting deeper than " + strconv.Itoa(MaxNestingDepth) + " levels (" + op + ")")
}

// isFatalError reports whether err is a fatal error, which passes through a translation point (a json_encoding or
// binary_encoding boundary) unchanged: the nesting bound, or any other fatal kind.
func isFatalError(err error) bool {
	e := errs.AsError(err)
	return e != nil && e.IsFatal()
}

// nestingTypes are the builtin containers the recursive operations descend through, the levels MaxNestingDepth
// counts.
var nestingTypes = [256]bool{
	value.Array:  true,
	value.Dict:   true,
	value.Record: true,
	value.Error:  true,
}

// Render answers v's render — the text String answers — or the fatal NestingError for the operation op when v is
// nested deeper than MaxNestingDepth (or holds itself). A run renders through it (or through a Format hook); the
// String hooks of the containers answer the error's text instead, having no error to answer. With a VM at hand the
// render polls the run's abort as it goes (valueWalk) and answers ErrAborted once the run is aborted.
func Render(vm VM, v Value, op string) (string, error) {
	r := renderer{walk: valueWalk{vm: vm, op: op}}
	err := r.render(v, 0)
	return string(r.b), err
}

// MaxMessageLen bounds the text of a value rendered into an error message (a raised payload, a key a read missed):
// past it the render STOPS — the rest is never built — and the message ends with MessageCut. The value itself is
// kept whole where the error carries it (an error's payload, vm.RuntimeError.Payload).
//
// It is errs.MaxMessageLen, the cap every error constructor applies to its message.
const MaxMessageLen = errs.MaxMessageLen

// MessageCut ends a message cut at MaxMessageLen.
const MessageCut = errs.MessageCut

// MessageText is v as an error message says it, at most MaxMessageLen octets of it (then MessageCut): a text value
// (string, bytes, runes, rune, byte, and the scalars that answer AsString) its text, an error value its payload's
// text, anything else its render — built only up to the cap, so a value that renders far larger (a shared structure
// rendered once per occurrence) costs the cap, never its full render. Past MaxNestingDepth the bound's message in
// angle brackets.
func MessageText(v Value) string {
	for depth := 0; v.Type == value.Error; depth++ {
		if depth >= MaxNestingDepth {
			return "<" + NestingError("string").Error() + ">"
		}
		v = (*Error)(v.Ptr).Payload
	}
	switch v.Type {
	case value.String:
		return capMessage(*(*string)(v.Ptr))
	case value.Bytes:
		if e := (*Bytes)(v.Ptr).Elements; len(e) > MaxMessageLen {
			return capMessage(string(e[:MaxMessageLen+1]))
		}
	case value.Runes:
		if e := (*Runes)(v.Ptr).Elements; len(e) > MaxMessageLen {
			s, _ := NewRunesValue(e[:MaxMessageLen+1], true).AsString()
			return capMessage(s)
		}
	}
	if !nestingTypes[v.Type] {
		if s, ok := v.AsString(); ok {
			return capMessage(s)
		}
	}
	return RenderCapped(v, MaxMessageLen)
}

// capMessage is errs.CapMessage: s cut at MaxMessageLen octets, then MessageCut.
func capMessage(s string) string {
	return errs.CapMessage(s)
}

// RenderCapped is v's render cut at limit octets (then MessageCut): the render stops at the cap, so what it costs is
// bounded by limit, never by the full render. Past MaxNestingDepth the bound's message in angle brackets, as a
// String hook answers it.
func RenderCapped(v Value, limit int) string {
	r := renderer{walk: valueWalk{op: "string"}, limit: limit}
	switch err := r.render(v, 0); {
	case err == errRenderCut:
		n := limit // r.b holds more than limit octets: cut at a symbol's start
		for n > 0 && n > limit-utf8.UTFMax && !utf8.RuneStart(r.b[n]) {
			n--
		}
		return string(r.b[:n]) + MessageCut
	case err != nil:
		return "<" + err.Error() + ">"
	}
	return string(r.b)
}

// errRenderCut is how a capped render (renderer.limit) stops once it reached its cap: every level returns at once.
var errRenderCut = errors.New("render cut")

// renderer is the state of one render: the text built so far, the cap (0: none) and the walk (abort polls).
type renderer struct {
	walk  valueWalk
	b     []byte
	limit int
}

// write appends s, or — past the cap — what fits and a few octets more (RenderCapped cuts at a symbol's start),
// answering errRenderCut.
func (r *renderer) write(s string) error {
	if r.limit > 0 && len(r.b)+len(s) > r.limit {
		r.b = append(r.b, s[:min(len(s), r.limit+utf8.UTFMax-len(r.b))]...)
		return errRenderCut
	}
	r.b = append(r.b, s...)
	return nil
}

// render appends the render of v at nesting level depth.
func (r *renderer) render(v Value, depth int) error {
	if !nestingTypes[v.Type] {
		return r.leaf(v)
	}
	if depth >= MaxNestingDepth {
		return NestingError(r.walk.op)
	}
	switch v.Type {
	case value.Array:
		return arrayRender(r, v, depth)
	case value.Dict:
		return dictRender(r, v, depth)
	case value.Record:
		return recordRender(r, v, depth)
	default:
		return errorRender(r, v, depth)
	}
}

// leaf appends the render of a value that is no container (its String hook). Under a cap, a text value longer than
// what is left renders only a prefix that reaches past the cap — the rest would be cut anyway.
func (r *renderer) leaf(v Value) error {
	if r.limit > 0 {
		k := r.limit - len(r.b) + 8 // past the cap: the prefix's own closing quote and a cut sequence fall beyond it
		switch v.Type {
		case value.String:
			if s := *(*string)(v.Ptr); len(s) > k {
				v = NewStringValue(s[:k])
			}
		case value.Bytes:
			if e := (*Bytes)(v.Ptr).Elements; len(e) > k {
				v = NewBytesValue(e[:k], true)
			}
		case value.Runes:
			if e := (*Runes)(v.Ptr).Elements; len(e) > k {
				v = NewRunesValue(e[:k], true)
			}
		}
	}
	return r.write(v.String())
}

// renderText is the String hook of a container: its render, or — nested past MaxNestingDepth — the bound's message
// in angle brackets (a String hook has no error to answer; Render raises it).
func renderText(v Value) string {
	s, err := Render(nil, v, "string")
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return s
}

// abortPollParts is how many parts a recursive operation over values visits between two polls of the run's abort.
const abortPollParts = 4096

// valueWalk is the state every recursive operation over values (render, equality, deep copy) carries: the VM at hand
// (nil: none — Go code outside a run, a hook without a VM) and the parts visited since the last poll of the run's
// abort. A shared structure is walked once per OCCURRENCE (`a = [a, a]` thirty times over is 2^30 parts), so a walk
// can run far longer than what the run holds suggests: it polls the abort every abortPollParts parts and answers
// ErrAborted once the run is aborted (VM.Abort, a RunContext deadline) — fatal, the run's abort.
type valueWalk struct {
	vm    VM
	op    string
	parts int
}

// visit counts n parts, polling the run's abort when they pass abortPollParts.
func (w *valueWalk) visit(n int) error {
	w.parts += n
	if w.parts < abortPollParts {
		return nil
	}
	w.parts = 0
	if w.vm != nil && w.vm.Context().Err() != nil {
		return ErrAborted
	}
	return nil
}

// EqualChecked is Value.Equal with the nesting bound raised: past MaxNestingDepth (or comparing values that hold
// themselves, element for element) the fatal NestingError for the operation op instead of an answer. Value.Equal
// and the Equal hooks answer false there, having no error to answer. With a VM at hand it polls the run's abort
// (valueWalk).
func EqualChecked(vm VM, op string, a, b Value) (bool, error) {
	return equalAt(vm, op, a, b, 0)
}

// equalAt is a == b at nesting level depth, polling vm's abort (nil: none) as it goes: two builtin containers of
// matching kinds compared part by part one level deeper, everything else by Value.Equal.
func equalAt(vm VM, op string, a, b Value, depth int) (bool, error) {
	if !nestingTypes[a.Type] {
		return a.Equal(b), nil
	}
	w := valueWalk{vm: vm, op: op}
	return w.equal(a, b, depth)
}

// equal is equalAt's walk.
func (w *valueWalk) equal(a, b Value, depth int) (bool, error) {
	switch a.Type {
	case value.Array:
		if b.Type != value.Array {
			break
		}
		if depth >= MaxNestingDepth {
			return false, NestingError(w.op)
		}
		l, r := (*Array)(a.Ptr).Elements, (*Array)(b.Ptr).Elements
		if len(l) != len(r) {
			return false, nil
		}
		if err := w.visit(len(l)); err != nil {
			return false, err
		}
		for i, e := range l {
			if eq, err := w.equal(e, r[i], depth+1); !eq || err != nil {
				return false, err
			}
		}
		return true, nil
	case value.Dict, value.Record:
		if b.Type != value.Dict && b.Type != value.Record {
			break
		}
		if depth >= MaxNestingDepth {
			return false, NestingError(w.op)
		}
		l, _ := a.AsDict()
		r, _ := b.AsDict()
		if len(l) != len(r) {
			return false, nil
		}
		if err := w.visit(len(l)); err != nil {
			return false, err
		}
		for k, e := range l {
			x, ok := r[k]
			if !ok {
				return false, nil
			}
			if eq, err := w.equal(e, x, depth+1); !eq || err != nil {
				return false, err
			}
		}
		return true, nil
	case value.Error:
		if b.Type != value.Error {
			break
		}
		if depth >= MaxNestingDepth {
			return false, NestingError(w.op)
		}
		if err := w.visit(1); err != nil {
			return false, err
		}
		return w.equal((*Error)(a.Ptr).Payload, (*Error)(b.Ptr).Payload, depth+1)
	}
	return a.Equal(b), nil
}

// equalHook is the Equal hook's answer for two containers of matching kinds: equalAt, false past the bound.
func equalHook(a, b Value) bool {
	eq, _ := equalAt(nil, "==", a, b, 0)
	return eq
}

// copyDeep is the deep copy of v (Value.Copy(vm, true)) charged to vm as ONE result: every part it makes — each
// container, each bytes or runes body, once per OCCURRENCE (a body shared n times is copied n times) — is added to
// one Growth, checked against the copy's cumulative size before the part is made, so a copy of a shared structure
// that cannot fit is refused before it is built, however small each part is. It polls vm's abort as it goes.
func copyDeep(vm VM, v Value) (Value, error) {
	c := copier{walk: valueWalk{vm: vm, op: "copy"}}
	return c.copy(v, 0)
}

// copier is the state of one deep copy: the walk, and the copy's cumulative size charged through g.
type copier struct {
	walk  valueWalk
	g     Growth
	total int64
}

// grow charges a part of n bytes the copy is about to make, against the copy's cumulative size.
func (c *copier) grow(n int64) error {
	c.total += n
	return c.g.Grow(c.walk.vm, "copy", c.total)
}

// copy is the deep copy of v at nesting level depth: a builtin container copies its parts one level deeper; a bytes
// or runes body is charged here and copied uncharged; anything else through its own Copy hook (a host type charges
// its own).
func (c *copier) copy(v Value, depth int) (Value, error) {
	if !nestingTypes[v.Type] {
		switch v.Type {
		case value.Bytes:
			if err := c.grow(BytesFootprint(len((*Bytes)(v.Ptr).Elements))); err != nil {
				return Undefined, err
			}
			return v.Copy(nil, true)
		case value.Runes:
			if err := c.grow(RunesFootprint(len((*Runes)(v.Ptr).Elements))); err != nil {
				return Undefined, err
			}
			return v.Copy(nil, true)
		}
		return v.Copy(c.walk.vm, true)
	}
	if depth >= MaxNestingDepth {
		return Undefined, NestingError("copy")
	}
	switch v.Type {
	case value.Array:
		return arrayCopyDeep(c, v, depth)
	case value.Dict:
		return dictCopyDeep(c, v, depth)
	case value.Record:
		return recordCopyDeep(c, v, depth)
	default:
		return errorCopyDeep(c, v, depth)
	}
}

// markImmutableAt is MarkImmutableDeep at nesting level depth.
func markImmutableAt(v *Value, depth int) error {
	v.Immutable = true
	if !nestingTypes[v.Type] {
		return nil
	}
	if depth >= MaxNestingDepth {
		return NestingError("freeze")
	}
	switch v.Type {
	case value.Array:
		o := (*Array)(v.Ptr)
		for i := range o.Elements {
			if err := markImmutableAt(&o.Elements[i], depth+1); err != nil {
				return err
			}
		}
	case value.Dict, value.Record:
		m, _ := v.AsDict()
		for k, e := range m {
			if err := markImmutableAt(&e, depth+1); err != nil {
				return err
			}
			m[k] = e
		}
	case value.Error:
		return markImmutableAt(&(*Error)(v.Ptr).Payload, depth+1)
	}
	return nil
}

// encodeJSONAt is Value.EncodeJSON at nesting level depth.
func encodeJSONAt(w *valueWalk, v Value, depth int) ([]byte, error) {
	if !nestingTypes[v.Type] {
		return v.EncodeJSON()
	}
	if depth >= MaxNestingDepth {
		return nil, NestingError("json.encode")
	}
	switch v.Type {
	case value.Array:
		return arrayEncodeJSON(w, v, depth)
	case value.Dict:
		return dictEncodeJSON(w, v, depth)
	case value.Record:
		return recordEncodeJSON(w, v, depth)
	default:
		return errorEncodeJSON(w, v, depth)
	}
}

// jsonWalk is the walk of an EncodeJSON hook called without a VM: nothing to poll.
func jsonWalk() *valueWalk {
	return &valueWalk{op: "json.encode"}
}

// EncodeJSONChecked is Value.EncodeJSON polling vm's abort as it goes (valueWalk: every abortPollParts parts,
// ErrAborted once the run is aborted) — json.encode's encoder: a shared structure is encoded once per occurrence,
// so the encoding can run far longer than what the run holds suggests.
func EncodeJSONChecked(vm VM, v Value) ([]byte, error) {
	if !nestingTypes[v.Type] {
		return v.EncodeJSON()
	}
	w := valueWalk{vm: vm, op: "json.encode"}
	b, err := encodeJSONAt(&w, v, 0)
	if err != nil {
		return nil, jsonEncodeError(v, err)
	}
	return b, nil
}

// encodeBinaryAt is Value.EncodeBinary at nesting level depth: the element header (type, immutable flag), then the
// body — a builtin container's parts one level deeper.
func encodeBinaryAt(v Value, depth int) ([]byte, error) {
	if !nestingTypes[v.Type] {
		return v.EncodeBinary()
	}
	if depth >= MaxNestingDepth {
		return nil, NestingError("binary encoding")
	}
	var b []byte
	var err error
	switch v.Type {
	case value.Array:
		b, err = arrayEncodeBinary(v, depth)
	case value.Dict:
		b, err = dictEncodeBinary(v, depth)
	case value.Record:
		b, err = recordEncodeBinary(v, depth)
	default:
		b, err = errorEncodeBinary(v, depth)
	}
	return binaryEnvelope(v, b, err)
}

// interfaceAt is Value.Interface at nesting level depth; a part past MaxNestingDepth is the NestingError itself (the
// Go conversion has no error to answer — an error value, as an error converts, marks where it was cut).
func interfaceAt(v Value, depth int) any {
	if !nestingTypes[v.Type] || v.Type == value.Error {
		return v.Interface()
	}
	if depth >= MaxNestingDepth {
		return NestingError("interface")
	}
	if v.Type == value.Array {
		elems := (*Array)(v.Ptr).Elements
		res := make([]any, len(elems))
		for i, e := range elems {
			res[i] = interfaceAt(e, depth+1)
		}
		return res
	}
	m, _ := v.AsDict()
	res := make(map[string]any, len(m))
	for k, e := range m {
		res[k] = interfaceAt(e, depth+1)
	}
	return res
}
