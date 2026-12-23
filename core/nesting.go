package core

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/seq"
	"github.com/jokruger/kavun/internal/text"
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

// jsonEncoder is the state of one JSON encoding: the walk (abort polls) and ONE jsontext.Encoder writing every part
// of the value into one buffer — the builtin values as tokens (a float as a raw number in its own spelling,
// appendJSONFloat; text holding octets that are not symbols as a raw string, text.AppendJSONText), every other
// type's EncodeJSON output through WriteValue, which checks its syntax and re-indents it to its depth (its strings
// are checked by text.CheckJSONText). Pooled (jsonEncoderPool): the encoder's state and the buffer are reused.
//
// The encoder runs with three options (jsonAllowDuplicateNames, …): duplicate names allowed (a dict's or record's keys are unique; a host
// type's output holding a duplicate is its embedder's documented, unchecked contract), invalid UTF-8 allowed and
// raw strings preserved — so the `\udcXX` escapes this package writes pass as written (jsontext refuses or mangles
// them otherwise); the UTF-8 of a host type's output is checked here instead.
type jsonEncoder struct {
	walk      valueWalk
	enc       *jsontext.Encoder
	out       bytes.Buffer
	num       []byte // scratch for a float's spelling
	str       []byte // scratch for text holding octets that are not symbols, quoted
	multiline bool   // multiline JSON (EncodeJSONIndent)
	indent    int64  // the octets of one level's indent of multiline JSON
}

var (
	jsonAllowDuplicateNames = jsontext.AllowDuplicateNames(true)
	jsonAllowInvalidUTF8    = jsontext.AllowInvalidUTF8(true)
	jsonPreserveRawStrings  = jsontext.PreserveRawStrings(true)
)

var jsonEncoderPool = sync.Pool{New: func() any {
	e := new(jsonEncoder)
	e.enc = jsontext.NewEncoder(&e.out)
	return e
}}

// release drops the run and returns e to the pool, keeping a buffer only up to 64 KB.
func (e *jsonEncoder) release() {
	e.walk = valueWalk{}
	if e.out.Cap() > 64<<10 {
		e.out = bytes.Buffer{}
	}
	if cap(e.str) > 64<<10 {
		e.str = nil
	}
	e.out.Reset()
	e.enc.Reset(&e.out)
	jsonEncoderPool.Put(e)
}

// EncodeJSONChecked is Value.EncodeJSON polling vm's abort as it goes (valueWalk: every abortPollParts parts,
// ErrAborted once the run is aborted) — json.encode's encoder: a shared structure is encoded once per occurrence,
// so the encoding can run far longer than what the run holds suggests. The JSON is compact.
func EncodeJSONChecked(vm VM, v Value) ([]byte, error) {
	return encodeJSON(vm, v, false, "")
}

// EncodeJSONIndent is EncodeJSONChecked writing multiline JSON: one array element or object member per line,
// indented by indent once per level, a space after each name (`"a": 1`), an empty array or object as `[]` / `{}`.
// indent holds only spaces and tabs, at most MaxJSONIndent of them (CheckJSONIndent: invalid_value otherwise; ""
// puts each part on its own line, unindented). The JSON grows by depth × len(indent) per part, so a caller bounds
// the size first (ChargeJSONIndent, which refuses JSON estimated past seq.MaxSequenceLen octets): the encoder itself
// refuses JSON passing that limit only as each part is written.
func EncodeJSONIndent(vm VM, v Value, indent string) ([]byte, error) {
	if err := checkJSONIndentText("json.encode", indent); err != nil {
		return nil, err
	}
	return encodeJSON(vm, v, true, indent)
}

// MaxJSONIndent is the longest indent of one level of multiline JSON (CheckJSONIndent): 255 spaces or tabs.
const MaxJSONIndent = 255

// jsonIndentSpaces holds the indent of an int n (CheckJSONIndent): its first n octets.
var jsonIndentSpaces = strings.Repeat(" ", MaxJSONIndent)

// CheckJSONIndent answers the indent of one level of multiline JSON (EncodeJSONIndent) that indent asks for, read
// for the operation name: an int n in 0…MaxJSONIndent is n spaces, a string of spaces and tabs of at most
// MaxJSONIndent characters is itself. Any other int or string is invalid_value — jsontext's WithIndent panics on any
// character but a space or a tab — and so is a value of any other type.
func CheckJSONIndent(name string, indent Value) (string, error) {
	switch indent.Type {
	case value.Int:
		n, _ := indent.AsInt()
		switch {
		case n < 0:
			return "", errs.NewInvalidValueError(fmt.Sprintf("(%s) indent %d is negative", name, n))
		case n > MaxJSONIndent:
			return "", errs.NewInvalidValueError(fmt.Sprintf("(%s) indent %d is past %d", name, n, MaxJSONIndent))
		}
		return jsonIndentSpaces[:n], nil
	case value.String:
		s := *(*string)(indent.Ptr)
		if err := checkJSONIndentText(name, s); err != nil {
			return "", err
		}
		return s, nil
	}
	return "", errs.NewInvalidValueError(fmt.Sprintf("(%s) an indent is an int or a string, got %s", name, indent.TypeName()))
}

// checkJSONIndentText is CheckJSONIndent of a string.
func checkJSONIndentText(name, indent string) error {
	if len(indent) > MaxJSONIndent {
		return errs.NewInvalidValueError(fmt.Sprintf("(%s) an indent holds at most %d characters", name, MaxJSONIndent))
	}
	if i := strings.IndexFunc(indent, func(r rune) bool { return r != ' ' && r != '\t' }); i >= 0 {
		r, _ := utf8.DecodeRuneInString(indent[i:])
		return errs.NewInvalidValueError("(" + name + ") an indent holds only spaces and tabs, got " + strconv.QuoteRune(r))
	}
	return nil
}

// jsonSizeError is the refusal, for the operation name, of JSON that would pass seq.MaxSequenceLen octets: a
// declared limit the argument reaches, so invalid_value (an indent or a shared structure written once per
// occurrence is what makes JSON that long).
func jsonSizeError(name string) error {
	return errs.NewInvalidValueError(fmt.Sprintf("(%s) the result would be past the %d octet limit", name, seq.MaxSequenceLen))
}

// jsonSizeMessage is the encoder's own jsonSizeError message, which jsonEncodeError passes through unchanged.
var jsonSizeMessage = jsonSizeError("json.encode").(*errs.Error).Message

// isJSONSizeError reports whether err is the encoder's jsonSizeError.
func isJSONSizeError(err error) bool {
	e := errs.AsError(err)
	return e != nil && e.Kind == errs.KindInvalidValue && e.Message == jsonSizeMessage
}

// encodeJSON is v's JSON, compact or multiline with indent per level (indent checked by the caller: jsontext's
// WithIndent panics on any other character).
func encodeJSON(vm VM, v Value, multiline bool, indent string) ([]byte, error) {
	e := jsonEncoderPool.Get().(*jsonEncoder)
	defer e.release()
	e.walk = valueWalk{vm: vm, op: "json.encode"}
	e.multiline, e.indent = multiline, int64(len(indent))
	if multiline {
		e.enc.Reset(&e.out, jsonAllowDuplicateNames, jsonAllowInvalidUTF8, jsonPreserveRawStrings, jsontext.WithIndent(indent))
	} else {
		e.enc.Reset(&e.out, jsonAllowDuplicateNames, jsonAllowInvalidUTF8, jsonPreserveRawStrings)
	}
	if err := e.value(v, 0); err != nil {
		return nil, jsonEncodeError(v, err)
	}
	b := bytes.TrimSuffix(e.out.Bytes(), []byte{'\n'}) // the encoder ends a top-level value with a newline
	return bytes.Clone(b), nil
}

// value writes v at nesting level depth.
func (e *jsonEncoder) value(v Value, depth int) error {
	switch v.Type {
	case value.Undefined:
		return e.write(v, e.enc.WriteToken(jsontext.Null))
	case value.Bool:
		return e.write(v, e.enc.WriteToken(jsontext.Bool(v.Data != 0)))
	case value.Int, value.Byte, value.Rune:
		return e.write(v, e.enc.WriteToken(jsontext.Int(int64(v.Data))))
	case value.Float:
		b, err := appendJSONFloat(e.num[:0], math.Float64frombits(v.Data))
		if err != nil {
			return err
		}
		e.num = b
		return e.write(v, e.enc.WriteValue(b))
	case value.String:
		return e.text(v, *(*string)(v.Ptr))
	}
	if !nestingTypes[v.Type] {
		b, err := v.EncodeJSON()
		if err != nil {
			return err
		}
		if err := e.room(e.valueBound(b, depth)); err != nil {
			return err
		}
		if err := e.write(v, e.enc.WriteValue(b)); err != nil { // its syntax checked, re-indented to its depth
			return err
		}
		if at, badUTF8 := text.CheckJSONText(b); at >= 0 { // its strings: the encoder lets invalid UTF-8 pass
			reason := "invalid UTF-8"
			if !badUTF8 {
				reason = text.JSONEscapeReason(b[at:])
			}
			return errs.NewJSONEncodingError(fmt.Sprintf("(%s) its JSON is invalid: %s", v.TypeName(), reason))
		}
		return nil
	}
	if depth >= MaxNestingDepth {
		return NestingError("json.encode")
	}
	switch v.Type {
	case value.Array:
		return arrayEncodeJSON(e, v, depth)
	case value.Dict:
		return dictEncodeJSON(e, v, depth)
	case value.Record:
		return recordEncodeJSON(e, v, depth)
	default:
		return errorEncodeJSON(e, v, depth)
	}
}

// visit counts the n parts of a container about to be written (abort polls, valueWalk).
func (e *jsonEncoder) visit(n int) error {
	return e.walk.visit(n)
}

// room refuses (jsonSizeError) a write of up to n octets that would take the JSON past seq.MaxSequenceLen octets —
// checked before a write that can be long on its own (a long string, a host value's re-indented JSON); every write
// is checked after it too (write, text), so JSON growing part by part stops at the first part past the limit.
func (e *jsonEncoder) room(n int64) error {
	if n > seq.MaxSequenceLen-e.enc.OutputOffset() {
		return jsonSizeError("json.encode")
	}
	return nil
}

// valueBound is an upper bound of the octets writing b, a type's EncodeJSON output, at nesting level depth adds:
// b itself, and in multiline JSON a line — a newline, an indent up to its depth, a space — before every part b can
// hold (each of its structural characters starts at most one). Capped just past seq.MaxSequenceLen, never overflowing.
func (e *jsonEncoder) valueBound(b []byte, depth int) int64 {
	n := int64(len(b))
	if !e.multiline {
		return n
	}
	var c int64 // structural characters, those in strings included: an upper bound of b's parts and depth
	for _, x := range b {
		switch x {
		case ',', ':', '[', ']', '{', '}':
			c++
		}
	}
	const past = seq.MaxSequenceLen + 1
	levels := int64(depth) + c
	if e.indent > 0 && levels > past/e.indent {
		return past
	}
	line := 2 + levels*e.indent
	if c+1 > past/line {
		return past
	}
	return min(n+(c+1)*line, past)
}

// token writes a structural token (an array's or object's delimiter), which cannot fail on a well-formed walk.
func (e *jsonEncoder) token(v Value, t jsontext.Token) error {
	return e.write(v, e.enc.WriteToken(t))
}

// text writes s, text of v, as a JSON string (an object's name, an error's payload text too: v is then the
// container): valid UTF-8 as a string token, text holding octets that are not symbols quoted here
// (text.AppendJSONText: each such octet as `\udcXX`) and written as a raw string.
//
// A string that could pass seq.MaxSequenceLen octets escaped (six octets per octet at most) has its exact JSON
// length counted first and is refused (jsonSizeError) before it is written when that does not fit.
func (e *jsonEncoder) text(v Value, s string) error {
	if rest := seq.MaxSequenceLen - e.enc.OutputOffset(); 6*int64(len(s))+2 > rest && text.JSONTextLen(s) > rest {
		return jsonSizeError("json.encode")
	}
	if utf8.ValidString(s) {
		return e.write(v, e.enc.WriteToken(jsontext.String(s)))
	}
	e.str = text.AppendJSONText(e.str[:0], s)
	return e.write(v, e.enc.WriteValue(e.str))
}

// write checks a write for v: the encoder's refusal err, or JSON the write took past seq.MaxSequenceLen octets —
// one compare per part written, inlined (writeFailed is the slow path).
func (e *jsonEncoder) write(v Value, err error) error {
	if err == nil && e.enc.OutputOffset() <= seq.MaxSequenceLen {
		return nil
	}
	return e.writeFailed(v, err)
}

// writeFailed refuses a write for v (write): with no error from the encoder, JSON past seq.MaxSequenceLen octets
// (jsonSizeError); else the encoder's refusal — a type's EncodeJSON output that is no JSON value or nests too
// deep — translated into json_encoding naming v's type.
func (e *jsonEncoder) writeFailed(v Value, err error) error {
	if err == nil {
		return jsonSizeError("json.encode")
	}
	reason := err.Error()
	var se *jsontext.SyntacticError
	if errors.As(err, &se) && se.Err != nil {
		reason = se.Err.Error()
	}
	reason = strings.TrimPrefix(reason, "jsontext: ")
	return errs.NewJSONEncodingError(fmt.Sprintf("(%s) its JSON is invalid: %s", v.TypeName(), reason))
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
