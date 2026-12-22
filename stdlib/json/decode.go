// A modified version of Go's JSON implementation.

// Copyright 2010 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package json

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
)

// Decode parses the JSON-encoded data and returns the result object.
//
// The decoder signals a scanner/decoder disagreement by panicking with phasePanicMsg (inherited from Go's
// encoding/json). checkValid should make that unreachable, but nothing enforces the two staying in step, so the panic
// is contained here and reported as a fatal internal error rather than crossing into the host.
func Decode(data []byte) (res core.Value, err error) {
	return decode(nil, data)
}

// decode is Decode charging what it builds to vm's run (nil: nothing) — every string, array element and record
// entry before it is made, against the cumulative size of the result (core.Growth), so a small input that would
// build far more than its size (`[[],[],…]`, `["",…]`: an element per two or three octets) is refused at the step
// that would pass the budget. A charge's refusal (the fatal memory_limit) is answered unchanged.
func decode(vm core.VM, data []byte) (res core.Value, err error) {
	defer func() {
		if p := recover(); p != nil {
			res = core.Undefined
			err = errs.NewInternalError(fmt.Sprintf("json decoder: %v", p))
		}
	}()

	d := decodeState{vm: vm}
	err = checkValid(data, &d.scan)
	if err != nil {
		return core.Undefined, err
	}
	d.init(data)
	d.scan.reset()
	d.scanWhile(scanSkipSpace)
	return d.value()
}

// decodeState represents the state while decoding a JSON value.
type decodeState struct {
	data   []byte
	off    int // next read offset in data
	opcode int // last read result
	scan   scanner

	vm    core.VM     // the run charged for what is built (nil: nothing is charged)
	total int64       // the estimated size of everything built so far
	grow  core.Growth // the charges of total
	depth int         // the arrays and objects open around the value being decoded
}

// nest opens one more array or object, before the decoder recurses into it (once per level): past
// core.MaxNestingDepth the input is nested deeper than any value may be — malformed input, which json.decode
// raises as the recoverable json_decoding (a script decoding untrusted text can answer it).
func (d *decodeState) nest() error {
	if d.depth >= core.MaxNestingDepth {
		return fmt.Errorf("nesting deeper than %d levels", core.MaxNestingDepth)
	}
	d.depth++
	return nil
}

// charge counts n more bytes about to be built and charges the cumulative total (core.Growth) before they are.
func (d *decodeState) charge(n int64) error {
	d.total += n
	return d.grow.Grow(d.vm, "json.decode", d.total)
}

// readIndex returns the position of the last byte read.
func (d *decodeState) readIndex() int {
	return d.off - 1
}

const phasePanicMsg = "JSON decoder out of sync - data changing underfoot?"

func (d *decodeState) init(data []byte) *decodeState {
	d.data = data
	d.off = 0
	return d
}

// scanNext processes the byte at d.data[d.off].
func (d *decodeState) scanNext() {
	if d.off < len(d.data) {
		d.opcode = d.scan.step(&d.scan, d.data[d.off])
		d.off++
	} else {
		d.opcode = d.scan.eof()
		d.off = len(d.data) + 1 // mark processed EOF with len+1
	}
}

// scanWhile processes bytes in d.data[d.off:] until it
// receives a scan code not equal to op.
func (d *decodeState) scanWhile(op int) (isFloat bool) {
	s, data, i := &d.scan, d.data, d.off
	for i < len(data) {
		if data[i] == '.' || data[i] == 'e' || data[i] == 'E' {
			isFloat = true
		}
		newOp := s.step(s, data[i])
		i++
		if newOp != op {
			d.opcode = newOp
			d.off = i
			return
		}
	}

	d.off = len(data) + 1 // mark processed EOF with len+1
	d.opcode = d.scan.eof()
	return
}

func (d *decodeState) value() (core.Value, error) {
	switch d.opcode {
	default:
		panic(phasePanicMsg)
	case scanBeginArray:
		if err := d.nest(); err != nil {
			return core.Undefined, err
		}
		o, err := d.array()
		d.depth--
		if err != nil {
			return core.Undefined, err
		}
		d.scanNext()
		return o, nil
	case scanBeginObject:
		if err := d.nest(); err != nil {
			return core.Undefined, err
		}
		o, err := d.object()
		d.depth--
		if err != nil {
			return core.Undefined, err
		}
		d.scanNext()
		return o, nil
	case scanBeginLiteral:
		return d.literal()
	}
}

func (d *decodeState) array() (core.Value, error) {
	if err := d.charge(core.ArrayHeaderSize); err != nil {
		return core.Undefined, err
	}
	var arr []core.Value
	for {
		// Look ahead for ] - can only happen on first iteration.
		d.scanWhile(scanSkipSpace)
		if d.opcode == scanEndArray {
			break
		}
		o, err := d.value()
		if err != nil {
			return core.Undefined, err
		}
		if err := d.charge(core.ValueSize); err != nil {
			return core.Undefined, err
		}
		arr = append(arr, o)

		// Next token must be , or ].
		if d.opcode == scanSkipSpace {
			d.scanWhile(scanSkipSpace)
		}
		if d.opcode == scanEndArray {
			break
		}
		if d.opcode != scanArrayValue {
			panic(phasePanicMsg)
		}
	}
	return core.NewArrayValue(arr, false), nil
}

func (d *decodeState) object() (core.Value, error) {
	if err := d.charge(core.MapHeaderSize); err != nil {
		return core.Undefined, err
	}
	m := make(map[string]core.Value)
	for {
		// Read opening " of string key or closing }.
		d.scanWhile(scanSkipSpace)
		if d.opcode == scanEndObject {
			// closing } - can only happen on first iteration.
			break
		}
		if d.opcode != scanBeginLiteral {
			panic(phasePanicMsg)
		}

		// Read string key.
		start := d.readIndex()
		d.scanWhile(scanContinue)
		item := d.data[start:d.readIndex()]
		if err := d.charge(core.MapEntrySize + int64(len(item))); err != nil { // the quoted key bounds its octets
			return core.Undefined, err
		}
		key, ok := unquote(item)
		if !ok {
			panic(phasePanicMsg)
		}

		// Read : before value.
		if d.opcode == scanSkipSpace {
			d.scanWhile(scanSkipSpace)
		}
		if d.opcode != scanObjectKey {
			panic(phasePanicMsg)
		}
		d.scanWhile(scanSkipSpace)

		// Read value.
		o, err := d.value()
		if err != nil {
			return core.Undefined, err
		}

		m[key] = o

		// Next token must be , or }.
		if d.opcode == scanSkipSpace {
			d.scanWhile(scanSkipSpace)
		}
		if d.opcode == scanEndObject {
			break
		}
		if d.opcode != scanObjectValue {
			panic(phasePanicMsg)
		}
	}
	return core.NewRecordValue(m, false), nil
}

func (d *decodeState) literal() (core.Value, error) {
	// All bytes inside literal return scanContinue op code.
	start := d.readIndex()
	isFloat := d.scanWhile(scanContinue)

	item := d.data[start:d.readIndex()]

	switch c := item[0]; c {
	case 'n': // null
		return core.Undefined, nil

	case 't', 'f': // true, false
		return core.BoolValue(c == 't'), nil

	case '"': // string
		if err := d.charge(core.StringFootprint(len(item))); err != nil { // the quoted text bounds its octets
			return core.Undefined, err
		}
		s, ok := unquote(item)
		if !ok {
			panic(phasePanicMsg)
		}
		return core.NewStringValue(s), nil

	default: // number
		if c != '-' && (c < '0' || c > '9') {
			panic(phasePanicMsg)
		}
		return number(string(item), isFloat)
	}
}

// DecodeNumber reads text holding exactly one JSON number — what encoding/json keeps in a json.Number — with
// the same rule as Decode, so a host that decoded JSON itself hands a script the value json.decode would have.
// Anything else (empty, surrounding space, a non-number token, malformed syntax) is an error.
func DecodeNumber(text string) (core.Value, error) {
	// A JSON number starts with '-' or a digit and ends with a digit; with checkValid passing, that leaves
	// exactly one number and nothing around it.
	if text == "" || (text[0] != '-' && (text[0] < '0' || text[0] > '9')) || text[len(text)-1] < '0' || text[len(text)-1] > '9' {
		return core.Undefined, fmt.Errorf("%q is not a JSON number", text)
	}
	var scan scanner
	if err := checkValid([]byte(text), &scan); err != nil {
		return core.Undefined, fmt.Errorf("%q is not a JSON number", text)
	}
	return number(text, strings.ContainsAny(text, ".eE"))
}

// number converts the text of a syntactically valid JSON number: one without a fraction or exponent is an int,
// any other a float. The only failure left is a magnitude that does not fit (int64 overflow, or a float that
// would round to ±Inf); that raises rather than clamping.
func number(text string, isFloat bool) (core.Value, error) {
	if isFloat {
		n, err := strconv.ParseFloat(text, 64)
		if err != nil {
			return core.Undefined, fmt.Errorf("number %s is out of float range", text)
		}
		return core.FloatValue(n), nil
	}
	n, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return core.Undefined, fmt.Errorf("number %s is out of int range", text)
	}
	return core.IntValue(n), nil
}

// getu4 decodes \uXXXX from the beginning of s, returning the hex value,
// or it returns -1.
func getu4(s []byte) rune {
	if len(s) < 6 || s[0] != '\\' || s[1] != 'u' {
		return -1
	}
	var r rune
	for _, c := range s[2:6] {
		switch {
		case '0' <= c && c <= '9':
			c = c - '0'
		case 'a' <= c && c <= 'f':
			c = c - 'a' + 10
		case 'A' <= c && c <= 'F':
			c = c - 'A' + 10
		default:
			return -1
		}
		r = r*16 + rune(c)
	}
	return r
}

// unquote converts a quoted JSON string literal s into an actual string t.
// The rules are different than for Go, so cannot use strconv.Unquote.
func unquote(s []byte) (t string, ok bool) {
	s, ok = unquoteBytes(s)
	t = string(s)
	return
}

func unquoteBytes(s []byte) (t []byte, ok bool) {
	if len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"' {
		return
	}
	s = s[1 : len(s)-1]

	// Check for unusual characters. If there are none, then no unquoting is
	// needed, so return a slice of the original bytes.
	r := 0
	for r < len(s) {
		c := s[r]
		if c == '\\' || c == '"' || c < ' ' {
			break
		}
		if c < utf8.RuneSelf {
			r++
			continue
		}
		rr, size := utf8.DecodeRune(s[r:])
		if rr == utf8.RuneError && size == 1 {
			break
		}
		r += size
	}
	if r == len(s) {
		return s, true
	}

	b := make([]byte, len(s)+2*utf8.UTFMax)
	w := copy(b, s[0:r])
	for r < len(s) {
		// Out of room? Can only happen if s is full of
		// malformed UTF-8 and we're replacing each
		// byte with RuneError.
		if w >= len(b)-2*utf8.UTFMax {
			nb := make([]byte, (len(b)+utf8.UTFMax)*2)
			copy(nb, b[0:w])
			b = nb
		}
		switch c := s[r]; {
		case c == '\\':
			r++
			if r >= len(s) {
				return
			}
			switch s[r] {
			default:
				return
			case '"', '\\', '/', '\'':
				b[w] = s[r]
				r++
				w++
			case 'b':
				b[w] = '\b'
				r++
				w++
			case 'f':
				b[w] = '\f'
				r++
				w++
			case 'n':
				b[w] = '\n'
				r++
				w++
			case 'r':
				b[w] = '\r'
				r++
				w++
			case 't':
				b[w] = '\t'
				r++
				w++
			case 'u':
				r--
				rr := getu4(s[r:])
				if rr < 0 {
					return
				}
				r += 6
				if utf16.IsSurrogate(rr) {
					rr1 := getu4(s[r:])
					dec := utf16.DecodeRune(rr, rr1)
					if dec != unicode.ReplacementChar {
						// A valid pair; consume.
						r += 6
						w += utf8.EncodeRune(b[w:], dec)
						break
					}
					// Invalid surrogate; fall back to replacement rune.
					rr = unicode.ReplacementChar
				}
				w += utf8.EncodeRune(b[w:], rr)
			}
		// Quote, control characters are invalid.
		case c == '"', c < ' ':
			return
		// ASCII
		case c < utf8.RuneSelf:
			b[w] = c
			r++
			w++
		// Coerce to well-formed UTF-8.
		default:
			rr, size := utf8.DecodeRune(s[r:])
			r += size
			w += utf8.EncodeRune(b[w:], rr)
		}
	}
	return b[0:w], true
}
