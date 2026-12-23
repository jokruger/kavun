package json

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/text"
)

// utf8BOM is the byte order mark json.decode skips once at the start of its input (RFC 8259 §8.1 lets a parser
// ignore it; Windows tools write it).
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// Decode parses the one JSON value in data and answers it as a Kavun value: null → undefined, true / false → bool,
// a string → string (a lone `\udc80`–`\udcff` escape is the octet it stands for), a number → int (no fraction or
// exponent, fits int64) or float, an array → array, an object → record. data holds exactly one value, with
// optional whitespace around it and one optional leading UTF-8 BOM; no value at all, duplicate object names,
// invalid UTF-8, other lone surrogate escapes and nesting deeper than core.MaxNestingDepth are errors. An error's
// text is `<reason> at line L, column C[, within <JSON pointer>]` (column in characters), or `the input holds no
// JSON value` when there is none.
func Decode(data []byte) (res core.Value, err error) {
	return decode(nil, data)
}

// decode is Decode charging what it builds to vm's run (nil: nothing) — every string, array element and record
// entry before it is made, against the cumulative size of the result (core.Growth), so a small input that would
// build far more than its size (`[[],[],…]`, `["",…]`: an element per two or three octets) is refused at the step
// that would pass the budget. A charge's refusal (the fatal memory_limit) is answered unchanged.
//
// The token reader is jsontext.Decoder (syntax, 10 000 levels), reading with invalid UTF-8 and duplicate names
// allowed: it would mangle an octet escape (`\udcff`) to U+FFFD or refuse it, so the strings' UTF-8, their
// unescaping (text.AppendJSONUnquote) and the duplicate names are checked here. The token → core.Value loop, the
// number rule, the charge, the one-value check and the error text are ours. A panic inside is contained here and
// reported as a fatal internal error rather than crossing into the host.
func decode(vm core.VM, data []byte) (res core.Value, err error) {
	d := decoderPool.Get().(*decodeState)
	defer func() {
		if p := recover(); p != nil {
			res = core.Undefined
			err = errs.NewInternalError(fmt.Sprintf("json decoder: %v", p))
		}
		d.release()
	}()

	d.vm, d.orig = vm, data
	if bytes.HasPrefix(data, utf8BOM) {
		d.base = len(utf8BOM)
	}
	d.in = *bytes.NewBuffer(data[d.base:]) // jsontext parses a bytes.Buffer in place, without copying
	d.dec.Reset(&d.in, jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))

	if d.dec.PeekKind() == jsontext.KindInvalid {
		if isBlank(data[d.base:]) {
			return core.Undefined, &decodeError{msg: "the input holds no JSON value"}
		}
		_, err := d.dec.ReadToken() // the peek's error
		if err == nil {
			err = errors.New("JSON reader answered a token where no value starts")
		}
		return core.Undefined, d.translate(err)
	}
	res, err = d.value()
	if err != nil {
		return core.Undefined, d.translate(err)
	}

	// exactly one value: the stream reader would read a second one, so what follows the first is checked here
	end := d.base + int(d.dec.InputOffset())
	for i := end; i < len(data); i++ {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return core.Undefined, d.errorAt("invalid character "+quoteRune(data[i:])+" after top-level value", i, "")
	}
	return res, nil
}

// decodeState is one decode's reader and its charge; pooled (decoderPool), so the reader's buffers are reused.
type decodeState struct {
	dec  jsontext.Decoder
	in   bytes.Buffer // the input after a skipped BOM, read in place by dec
	orig []byte       // the input as given: positions are reported in it
	base int          // the octets skipped before in (a BOM): in's offset 0 is orig's base

	unq []byte // scratch for unquoting a string with escapes

	vm    core.VM     // the run charged for what is built (nil: nothing is charged)
	total int64       // the estimated size of everything built so far
	grow  core.Growth // the charges of total
	depth int         // the arrays and objects open around the value being decoded
}

var decoderPool = sync.Pool{New: func() any { return new(decodeState) }}

// release drops every reference to the input and the run and returns d to the pool.
func (d *decodeState) release() {
	d.in = bytes.Buffer{}
	d.dec.Reset(&d.in) // the reader no longer aliases the input
	d.orig, d.base, d.vm, d.total, d.grow, d.depth = nil, 0, nil, 0, core.Growth{}, 0
	if cap(d.unq) > 64<<10 {
		d.unq = nil
	}
	decoderPool.Put(d)
}

// charge counts n more bytes about to be built and charges the cumulative total (core.Growth) before they are.
func (d *decodeState) charge(n int64) error {
	d.total += n
	return d.grow.Grow(d.vm, "json.decode", d.total)
}

// value reads the next value (its first token not yet read) and builds it.
func (d *decodeState) value() (core.Value, error) {
	switch d.dec.PeekKind() {
	case '"':
		raw, err := d.dec.ReadValue()
		if err != nil {
			return core.Undefined, err
		}
		if err := d.charge(core.StringFootprint(len(raw))); err != nil { // the quoted text bounds its octets
			return core.Undefined, err
		}
		s, err := d.unquote(raw, false)
		if err != nil {
			return core.Undefined, err
		}
		return core.NewStringValue(s), nil

	case '0':
		raw, err := d.dec.ReadValue()
		if err != nil {
			return core.Undefined, err
		}
		v, err := numberBytes(raw)
		if err != nil {
			return core.Undefined, d.errorAt(err.Error(), d.rawOffset(raw), string(d.dec.StackPointer()))
		}
		return v, nil

	case 'n', 't', 'f':
		tok, err := d.dec.ReadToken()
		if err != nil {
			return core.Undefined, err
		}
		if tok.Kind() == 'n' {
			return core.Undefined, nil
		}
		return core.BoolValue(tok.Bool()), nil

	case '[':
		if err := d.nest(); err != nil {
			return core.Undefined, err
		}
		if _, err := d.dec.ReadToken(); err != nil {
			return core.Undefined, err
		}
		v, err := d.array()
		d.depth--
		return v, err

	case '{':
		if err := d.nest(); err != nil {
			return core.Undefined, err
		}
		if _, err := d.dec.ReadToken(); err != nil {
			return core.Undefined, err
		}
		v, err := d.object()
		d.depth--
		return v, err

	default: // KindInvalid, or a token that cannot start a value: the read answers the reader's error
		_, err := d.dec.ReadToken()
		if err == nil {
			err = errors.New("JSON reader answered a token where no value starts")
		}
		return core.Undefined, err
	}
}

// array builds an array, its '[' read.
func (d *decodeState) array() (core.Value, error) {
	if err := d.charge(core.ArrayHeaderSize); err != nil {
		return core.Undefined, err
	}
	var arr []core.Value
	for d.dec.PeekKind() != ']' {
		v, err := d.value()
		if err != nil {
			return core.Undefined, err
		}
		if err := d.charge(core.ValueSize); err != nil {
			return core.Undefined, err
		}
		arr = append(arr, v)
	}
	if _, err := d.dec.ReadToken(); err != nil {
		return core.Undefined, err
	}
	return core.NewArrayValue(arr, false), nil
}

// object builds a record, its '{' read.
func (d *decodeState) object() (core.Value, error) {
	if err := d.charge(core.MapHeaderSize); err != nil {
		return core.Undefined, err
	}
	m := make(map[string]core.Value)
	for {
		switch d.dec.PeekKind() {
		case '}':
			if _, err := d.dec.ReadToken(); err != nil {
				return core.Undefined, err
			}
			return core.NewRecordValue(m, false), nil
		case '"':
		default: // not a name: the read answers the reader's error
			_, err := d.dec.ReadToken()
			if err == nil {
				err = errors.New("JSON reader answered a non-string object name")
			}
			return core.Undefined, err
		}
		raw, err := d.dec.ReadValue()
		if err != nil {
			return core.Undefined, err
		}
		if err := d.charge(core.MapEntrySize + int64(len(raw))); err != nil { // the quoted key bounds its octets
			return core.Undefined, err
		}
		key, err := d.unquote(raw, true)
		if err != nil {
			return core.Undefined, err
		}
		at := d.rawOffset(raw)
		v, err := d.value()
		if err != nil {
			return core.Undefined, err
		}
		// a duplicate name leaves the map's size as it was: found without a second lookup (the member's value is read
		// first, so an error inside it is reported before the duplicate)
		n := len(m)
		m[key] = v
		if len(m) == n {
			return core.Undefined, d.errorAt("duplicate object member name "+strconv.Quote(key), at, string(d.dec.StackPointer().Parent()))
		}
	}
}

// nest opens one more array or object, before its first token is read: past core.MaxNestingDepth the input is
// nested deeper than any value may be — malformed input, which json.decode raises as the recoverable
// json_decoding (a script decoding untrusted text can answer it). jsontext's own limit is the same 10 000 levels;
// this check runs first, so the message is ours.
func (d *decodeState) nest() error {
	if d.depth >= core.MaxNestingDepth {
		return d.errorAt(fmt.Sprintf("nesting deeper than %d levels", core.MaxNestingDepth), d.nextOffset(), d.nextPointer())
	}
	d.depth++
	return nil
}

// unquote answers the text of raw, the string just read (an object member's name when name is set), whose syntax
// the reader has checked but not its UTF-8 or its surrogate escapes: without a backslash its octets as they stand
// once they are valid UTF-8, else unescaped through the scratch buffer (text.AppendJSONUnquote: a lone
// `\udc80`–`\udcff` is its octet). A raw octet that starts no UTF-8 sequence, or an escape that is no character,
// is refused at its place.
func (d *decodeState) unquote(raw []byte, name bool) (string, error) {
	inner := raw[1 : len(raw)-1]
	if bytes.IndexByte(inner, '\\') < 0 {
		if utf8.Valid(inner) {
			return string(inner), nil
		}
		_, at, _ := text.AppendJSONUnquote(nil, inner) // finds the octet: no backslash, so nothing is appended
		return "", d.stringError(raw, name, at, true)
	}
	b, at, badUTF8 := text.AppendJSONUnquote(d.unq[:0], inner)
	d.unq = b
	if at >= 0 {
		return "", d.stringError(raw, name, at, badUTF8)
	}
	return string(b), nil
}

// stringError is the refusal of the string raw just read (a name when name is set) at offset at of its inside:
// invalid UTF-8, or the escape there. Positioned at that octet or backslash, within the value's pointer (a name's
// object's).
func (d *decodeState) stringError(raw []byte, name bool, at int, badUTF8 bool) error {
	offset := d.rawOffset(raw) + 1 + at
	reason := "invalid UTF-8"
	if !badUTF8 {
		reason = text.JSONEscapeReason(d.orig[offset:])
	}
	p := d.dec.StackPointer()
	if name {
		p = p.Parent()
	}
	return d.errorAt(reason, offset, string(p))
}

// rawOffset answers the offset in the original input of raw, the value just read.
func (d *decodeState) rawOffset(raw []byte) int {
	return d.base + int(d.dec.InputOffset()) - len(raw)
}

// isBlank reports whether b holds JSON whitespace only (nothing at all included).
func isBlank(b []byte) bool {
	for _, c := range b {
		switch c {
		case ' ', '\t', '\r', '\n':
		default:
			return false
		}
	}
	return true
}

// nextOffset answers the offset in the original input of the next value's first octet (the reader has peeked
// it): past the whitespace and the one ',' or ':' after the last token read. Error path only.
func (d *decodeState) nextOffset() int {
	data, i := d.orig, d.base+int(d.dec.InputOffset())
	delim := false
	for ; i < len(data); i++ {
		switch c := data[i]; {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
		case (c == ',' || c == ':') && !delim:
			delim = true
		default:
			return i
		}
	}
	return i
}

// nextPointer answers the JSON pointer of the value about to be read (the reader's StackPointer names the last one
// read): in an array the next index, in an object the member whose name was just read. Error path only.
func (d *decodeState) nextPointer() string {
	p := d.dec.StackPointer()
	kind, n := d.dec.StackIndex(d.dec.StackDepth())
	if kind != '[' {
		return string(p)
	}
	if n > 0 {
		p = p.Parent()
	}
	return string(p) + "/" + strconv.FormatInt(n, 10)
}

// translate turns the reader's error into the reported text — `<reason> at line L, column C, within <pointer>` —
// keeping every error this package built itself (its own texts, and a charge's refusal) as it is.
func (d *decodeState) translate(err error) error {
	var serr *jsontext.SyntacticError
	if !errors.As(err, &serr) {
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return d.errorAt("unexpected EOF", len(d.orig), "")
		}
		return err
	}
	reason := "syntax error"
	if serr.Err != nil {
		reason = strings.TrimPrefix(serr.Err.Error(), "jsontext: ")
	}
	return d.errorAt(reason, d.base+int(serr.ByteOffset), string(serr.JSONPointer))
}

// errorAt answers reason located at offset in the original input, within the JSON pointer (none at top level).
func (d *decodeState) errorAt(reason string, offset int, pointer string) error {
	line, col := lineColumn(d.orig, offset)
	msg := reason + " at line " + strconv.Itoa(line) + ", column " + strconv.Itoa(col)
	if pointer != "" {
		msg += ", within " + truncatePointer(pointer)
	}
	return &decodeError{msg: msg}
}

// truncatePointer shortens a JSON pointer longer than 100 octets to its head and tail around "…", cut at '/'
// where it can be (a name keeps its octets whole), as the reader's own messages do.
func truncatePointer(p string) string {
	const n = 100
	if len(p) <= n {
		return p
	}
	head := p[:n/2]
	if i := strings.LastIndexByte(head, '/'); i > 0 {
		head = head[:i+1]
	} else {
		for len(head) > 0 && !utf8.RuneStart(p[len(head)]) {
			head = head[:len(head)-1]
		}
	}
	j := len(p) - n/2
	if k := strings.IndexByte(p[j:], '/'); k >= 0 {
		j += k
	} else {
		for j < len(p) && !utf8.RuneStart(p[j]) {
			j++
		}
	}
	return head + "…" + p[j:]
}

// decodeError is a located decode error; jsonDecode raises it as json_decoding.
type decodeError struct{ msg string }

func (e *decodeError) Error() string { return e.msg }

// lineColumn answers the 1-based line and column of offset in data: lines end at '\n', a column counts
// characters (a UTF-8 sequence is one, so is an octet that starts none).
func lineColumn(data []byte, offset int) (line, col int) {
	offset = min(max(offset, 0), len(data))
	head := data[:offset]
	line = 1 + bytes.Count(head, []byte{'\n'})
	if i := bytes.LastIndexByte(head, '\n'); i >= 0 {
		head = head[i+1:]
	}
	return line, 1 + utf8.RuneCount(head) // RuneCount counts an invalid octet as one
}

// quoteRune spells the character at the start of b the way the reader's own messages do: a Go rune literal, or
// '\xNN' for an octet that starts no UTF-8 sequence.
func quoteRune(b []byte) string {
	r, n := utf8.DecodeRune(b)
	if r == utf8.RuneError && n == 1 {
		return `'\x` + strconv.FormatUint(uint64(b[0]), 16) + `'`
	}
	return strconv.QuoteRune(r)
}

// DecodeNumber reads text holding exactly one JSON number — what encoding/json keeps in a json.Number — with
// the same rule as Decode, so a host that decoded JSON itself hands a script the value json.decode would have.
// Anything else (empty, surrounding space, a non-number token, malformed syntax) is an error.
func DecodeNumber(text string) (core.Value, error) {
	// A JSON number starts with '-' or a digit and ends with a digit; a valid value with those ends is exactly one
	// number and nothing around it.
	if text == "" || (text[0] != '-' && (text[0] < '0' || text[0] > '9')) || text[len(text)-1] < '0' || text[len(text)-1] > '9' ||
		!jsontext.Value(text).IsValid() {
		return core.Undefined, fmt.Errorf("%q is not a JSON number", text)
	}
	return number(text, strings.ContainsAny(text, ".eE"))
}

// numberBytes converts raw, a number the reader has validated: an integer of up to 18 digits directly (no
// allocation), any other through number.
func numberBytes(raw []byte) (core.Value, error) {
	digits := raw
	neg := len(digits) > 0 && digits[0] == '-'
	if neg {
		digits = digits[1:]
	}
	if len(digits) > 0 && len(digits) <= 18 {
		var n int64
		for _, c := range digits {
			if c < '0' || c > '9' {
				return number(string(raw), true) // '.', 'e', 'E' (the reader allows nothing else)
			}
			n = n*10 + int64(c-'0')
		}
		if neg {
			n = -n
		}
		return core.IntValue(n), nil
	}
	return number(string(raw), bytes.ContainsAny(raw, ".eE"))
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
