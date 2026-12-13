package core

import (
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/internal/seq"
	"github.com/jokruger/kavun/internal/text"
)

// regexSubject is the text a regex member reads, kept in the subject's own type so the results follow it: the
// pieces in that type, the positions in its indices. Go's regexp reads octets (s) and answers octet offsets; the
// subject maps them back. Go decodes UTF-8 and takes an undecodable octet as one unit of width 1, exactly as the
// text codec takes it as one symbol, so for a string and bytes Go's units are the subject's symbols. A runes subject
// is matched as the text its runes spell: every rune encodes to whole octets (an escape rune to its one octet), so
// every offset Go answers lands on a rune boundary — but escape runes that together spell a valid UTF-8 sequence are
// one unit to Go (`.` matches them together, a pattern `é` matches them), an accepted cost stated on the type page.
type regexSubject struct {
	typ uint8  // value.String, value.Runes or value.Bytes
	s   string // the octets Go matches
	b   []byte // a bytes subject's octets
	rs  []rune // a runes subject's runes
	at  []int  // runes: the octet offset each rune starts at, len(rs)+1 entries
	// string: the last mapped offset and its symbol index, so a walk forward counts only the new octets
	ascii            bool
	lastOff, lastIdx int
}

// regexSubjectError is the one refusal of a regex member's subject, declared `string | runes | bytes`: worded as the
// declared slot's refusal, with the text parameters' hint.
func regexSubjectError(name, pos string, a Value) error {
	e := paramTypeError(name, pos, "string | runes | bytes", a)
	e.Hint = textParamHint(a.Type)
	return e
}

// regexText reads the subject of a member whose answer does not depend on its type (has_match, is_full_match): its
// octets, refused as readRegexSubject refuses.
func regexText(name, pos string, a Value) (string, error) {
	switch a.Type {
	case value.String, value.Runes, value.Bytes, value.Rune, value.Byte:
		s, _ := a.AsString()
		return s, nil
	}
	return "", regexSubjectError(name, pos, a)
}

// readRegexSubject reads the parameter pos of the regex member name, declared `string | runes | bytes`: a string,
// runes or bytes as itself; a rune or a byte as a string (its one-symbol text, as the declared slot stores it);
// anything else refused (regexSubjectError).
func readRegexSubject(name, pos string, a Value) (*regexSubject, error) {
	switch a.Type {
	case value.String:
		s := *(*string)(a.Ptr)
		return &regexSubject{typ: value.String, s: s, ascii: text.IsASCIIText(s)}, nil
	case value.Bytes:
		b := (*Bytes)(a.Ptr).Elements
		return &regexSubject{typ: value.Bytes, s: string(b), b: b}, nil
	case value.Runes:
		rs := (*Runes)(a.Ptr).Elements
		at := make([]int, len(rs)+1)
		var buf []byte
		for i, r := range rs {
			at[i] = len(buf)
			buf = text.AppendRuneText(buf, r)
		}
		at[len(rs)] = len(buf)
		return &regexSubject{typ: value.Runes, s: string(buf), rs: rs, at: at}, nil
	case value.Rune, value.Byte:
		s, _ := a.AsString()
		return &regexSubject{typ: value.String, s: s, ascii: text.IsASCIIText(s)}, nil
	}
	return nil, regexSubjectError(name, pos, a)
}

// pos maps an octet offset Go answered to the subject's own index.
func (x *regexSubject) pos(off int) int {
	switch x.typ {
	case value.Bytes:
		return off
	case value.Runes:
		return sort.SearchInts(x.at, off)
	}
	if x.ascii {
		return off
	}
	if off >= x.lastOff {
		x.lastIdx += text.TextRuneCount(x.s[x.lastOff:off])
	} else {
		x.lastIdx -= text.TextRuneCount(x.s[off:x.lastOff])
	}
	x.lastOff = off
	return x.lastIdx
}

// piece answers the subject's text between two octet offsets, in the subject's type: a new value of its own.
func (x *regexSubject) piece(lo, hi int) Value {
	switch x.typ {
	case value.Bytes:
		return NewBytesValue(slices.Clone(x.b[lo:hi]), false)
	case value.Runes:
		return NewRunesValue(slices.Clone(x.rs[x.pos(lo):x.pos(hi)]), false)
	}
	return NewStringValue(x.s[lo:hi])
}

// text answers octets the member built (a replacement) in the subject's type.
func (x *regexSubject) text(s string) Value {
	switch x.typ {
	case value.Bytes:
		return NewBytesValue([]byte(s), false)
	case value.Runes:
		return NewRunesValue(text.DecodeText(s), false)
	}
	return NewStringValue(s)
}

// group answers the frozen group record {text, begin, end} of the octet span lo:hi, or undefined for a group that
// took no part (Go marks it -1).
func (x *regexSubject) group(lo, hi int) Value {
	if lo < 0 || hi < 0 {
		return Undefined
	}
	return NewRecordValue(map[string]Value{
		"text":  x.piece(lo, hi),
		"begin": IntValue(int64(x.pos(lo))),
		"end":   IntValue(int64(x.pos(hi))),
	}, true)
}

// matchValue answers the match value of one submatch index list m (Go's FindSubmatchIndex form): the frozen record
// {text, begin, end, groups, names}.
func (x *regexSubject) matchValue(re *regexp.Regexp, m []int) Value {
	groups := make([]Value, len(m)/2)
	for i := range groups {
		groups[i] = x.group(m[2*i], m[2*i+1])
	}
	names := map[string]Value{}
	for i, n := range re.SubexpNames() {
		if n != "" && i < len(groups) {
			names[n] = groups[i]
		}
	}
	return NewRecordValue(map[string]Value{
		"text":   x.piece(m[0], m[1]),
		"begin":  IntValue(int64(x.pos(m[0]))),
		"end":    IntValue(int64(x.pos(m[1]))),
		"groups": NewArrayValue(groups, true),
		"names":  NewRecordValue(names, true),
	}, true)
}

// regexCount reads the `count` parameter of match_all and split: an int, -1 (or any negative) for all, clamped so a
// huge count asks for no more than Go can answer.
func regexCount(name string, args []Value, at int) (int, error) {
	if len(args) <= at {
		return -1, nil
	}
	n, err := IntArg(name, "count", args[at])
	if err != nil {
		return 0, err
	}
	return int(max(min(n, 1<<31), -1)), nil
}

// regexSplitSpans answers the octet spans of the pieces re cuts s into, at most n (-1: all) — regexp.Split's
// reading, kept as spans so the pieces can follow the subject's type — except that empty text is one empty piece
// whatever the pattern (Go answers [] for an empty pattern there).
func regexSplitSpans(re *regexp.Regexp, s string, n int) [][2]int {
	if n == 0 {
		return nil
	}
	if len(s) == 0 {
		return [][2]int{{0, 0}}
	}
	matches := re.FindAllStringIndex(s, n)
	spans := make([][2]int, 0, len(matches)+1)
	beg, end := 0, 0
	for _, m := range matches {
		if n > 0 && len(spans) == n-1 {
			break
		}
		end = m[0]
		if m[1] != 0 {
			spans = append(spans, [2]int{beg, end})
		}
		beg = m[1]
	}
	if end != len(s) {
		spans = append(spans, [2]int{beg, len(s)})
	}
	return spans
}

// regexReplace expands every match of re in src with repl, handing the text between matches to gap (octet offsets
// into src) and each expansion to exp. It answers false — having handed out part of the result — when the result
// would grow past seq.MaxSequenceLen.
//
// The ceiling is needed because the result size is driven entirely by the script's own arguments: a template like
// "$0$0$0…" against a long subject multiplies the subject's size by the number of group references, so a handful
// of short strings can ask for terabytes. Every other count-driven allocation in Kavun checks the same ceiling
// before allocating (see seq.MaxSequenceLen); this one has to, for the same reason.
//
// Two checks, because one is not enough on its own. The bound BEFORE the loop is arithmetic and conservative —
// every reference in the template can at most reproduce the whole subject — so an abusive call is rejected
// without doing any of the work. The running check inside the loop is exact, and is what actually guarantees the
// ceiling for a template the bound waved through.
func regexReplace(re *regexp.Regexp, src, repl string, gap func(lo, hi int), exp func([]byte)) bool {
	matches := re.FindAllStringSubmatchIndex(src, -1)

	if n := len(matches); n > 0 {
		perMatch := len(repl) + strings.Count(repl, "$")*len(src)
		if perMatch > 0 && n > (seq.MaxSequenceLen-len(src))/perMatch {
			return false
		}
	}

	idx, size := 0, 0
	var buf []byte
	for _, m := range matches {
		buf = re.ExpandString(buf[:0], repl, src, m)
		size += (m[0] - idx) + len(buf)
		if size > seq.MaxSequenceLen {
			return false
		}
		gap(idx, m[0])
		exp(buf)
		idx = m[1]
	}
	if idx < len(src) {
		if size+(len(src)-idx) > seq.MaxSequenceLen {
			return false
		}
		gap(idx, len(src))
	}
	return true
}
