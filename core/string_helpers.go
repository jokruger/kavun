package core

// string's helpers: argument readers and member bodies shared by the entries of TypeString.Methods
// (core/string_members.go). Hooks and constructors stay in string.go.

import (
	"slices"
	"strings"
	"unsafe"

	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/internal/seq"
	"github.com/jokruger/kavun/internal/text"
)

// ---------------------------------------------------------------------------
// The match members: contains / contains_only / count / keep / remove and their test forms (the _if family, any,
// all, none) — the same readings as on runes (see the runes match members), over the string's SYMBOLS.
// contains, count, the locators, count_if and the index_if pair read the receiver in place (stringReadMatchArgs
// answers the runs as text, matched with text.RunAt/FindRun); keep, remove, contains_only and the other test forms
// build or visit every symbol and decode once (runesReadMatchArgs, the runes test helpers). No _in_place twins: a
// string is immutable by construction.
// ---------------------------------------------------------------------------

// stringMatch is a match member's argument list after reading, as text.
type stringMatch struct {
	runs []string // contains/count: a set of runs, as text
}

// stringReadMatchArgs reads contains's and count's arguments — runesReadMatchArgs's run reading, answered as text
// (the symbol-set reading is contains_only's, which stays on runesReadMatchArgs): a symbol is a run of one, so a set
// may mix symbols and runs; test names the test form, for the refusal of a function.
// PURE by contract.
func stringReadMatchArgs(name, test string, args []Value) (stringMatch, error) {
	if err := textParams(name, stringTypeName, test, "s", args, "x", "more"); err != nil {
		return stringMatch{}, err
	}
	runs := make([]string, 0, len(args))
	for _, a := range args {
		run, _, matchable, err := textMatchArg(name, a)
		if err != nil {
			return stringMatch{}, err
		}
		if matchable { // a run that can never occur in a string matches nothing; runs stays non-nil
			runs = append(runs, run)
		}
	}
	return stringMatch{runs: runs}, nil
}

// ---------------------------------------------------------------------------
// The locators: index(x[, default]) / index_last(x[, default]) — the position of the first / last match,
// counted in symbols. The argument's type selects the reading:
//   - text content     a contiguous run (string, runes or bytes)
//   - anything else    one symbol, compared with ==; a value that is not one symbol raises
// A function raises (the test form is index_if / index_last_if). A miss raises not_found unless the trailing
// default is given. Never variadic: the second slot is the default.
// ---------------------------------------------------------------------------

// stringLocate is the body of index and index_last; name is the member called and test its test form, for the
// errors. A run is searched as text (text.FindRun) and its octet offset converted to the symbol offset by counting
// the symbols before it — O(position), no decode; the other readings walk the symbols one at a time.
// PURE by contract.
func stringLocate(name, test string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	if err := textParam(name, "x", stringTypeName, test, "", args[0]); err != nil {
		return Undefined, err
	}
	s := *(*string)(v.Ptr)
	needle, dflt := args[0], args[1:]

	if needle.Type == value.String || needle.Type == value.Runes || needle.Type == value.Bytes {
		run, _, matchable, err := textMatchArg(name, needle)
		if err != nil {
			return Undefined, err
		}
		if !matchable {
			return locatorAnswer(name, -1, dflt)
		}
		at := text.FindRun(s, run, last)
		if at < 0 {
			return locatorAnswer(name, -1, dflt)
		}
		return locatorAnswer(name, text.TextRuneCount(s[:at]), dflt)
	}

	enc, isElement, err := runesMatchArg(name, needle)
	if err != nil {
		return Undefined, err
	}
	if !isElement || len(enc) != 1 {
		return Undefined, seq.ErrNotOneElement(name)
	}
	idx := -1
	for off, i := 0, 0; off < len(s); i++ {
		r, w := text.TextFirst(s[off:])
		off += w
		if r == enc[0] {
			idx = i
			if !last {
				break
			}
		}
	}
	return locatorAnswer(name, idx, dflt)
}

// ---------------------------------------------------------------------------
// The test forms that walk the receiver in place, symbol by symbol (text.TextFirst, and text.TextLast from the end):
// count_if / index_if / index_last_if / first_if / last_if, the trim_if family with take_while / drop_while,
// separate_if, replace_if, split_if and split_once_if. They call the test in the same order and with the same
// indexes as the runes helpers; the callback is read before the receiver.
// ---------------------------------------------------------------------------

// stringCountPassing counts the symbols of v that pass the test: the body of count_if.
// PURE by contract.
func stringCountPassing(vm VM, name string, v Value, args []Value) (Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	s := *(*string)(v.Ptr)
	n := int64(0)
	for off, i := 0, 0; off < len(s); i++ {
		r, w := text.TextFirst(s[off:])
		off += w
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return Undefined, err
		}
		if hit {
			n++
		}
	}
	return IntValue(n), nil
}

// stringLocateIf is the body of index_if and index_last_if: the symbol offset of the first / last symbol of v
// passing the test; a miss raises not_found unless the trailing default is given.
// PURE by contract.
func stringLocateIf(vm VM, name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	s := *(*string)(v.Ptr)
	idx := -1
	for off, i := 0, 0; off < len(s); i++ {
		r, w := text.TextFirst(s[off:])
		off += w
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return Undefined, err
		}
		if hit {
			idx = i
			if !last {
				break
			}
		}
	}
	return locatorAnswer(name, idx, args[1:])
}

// stringFindIf is the body of first_if and last_if: the first / last symbol of v passing the test, walked in place
// (last_if from the end, text.TextLast, the index counted down from the cached symbol count); a miss raises unless
// the trailing default is given.
// PURE by contract.
func stringFindIf(vm VM, name string, v Value, args []Value, last bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	s := *(*string)(v.Ptr)
	if last {
		for hi, i := len(s), int(v.Data)-1; hi > 0; i-- {
			r, w := text.TextLast(s[:hi])
			hi -= w
			hit, err := cb.Test(i, RuneValue(r))
			if err != nil {
				return Undefined, err
			}
			if hit {
				return RuneValue(r), nil
			}
		}
		return noPassResult(name, args[1:])
	}
	for off, i := 0, 0; off < len(s); i++ {
		r, w := text.TextFirst(s[off:])
		off += w
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return Undefined, err
		}
		if hit {
			return RuneValue(r), nil
		}
	}
	return noPassResult(name, args[1:])
}

// stringPassingEnds answers the octet bounds [lo, hi) of v without its leading (start) and/or trailing (end) run of
// symbols that pass the test, and the symbols in each run: the body of trim_if / trim_start_if / trim_end_if,
// take_while and drop_while, walked in place from either end. The test gets each symbol's position in the receiver
// (the trailing run's counted down from the cached symbol count); the trailing run stops at the leading one.
// PURE by contract.
func stringPassingEnds(vm VM, name string, v Value, args []Value, start, end bool) (lo, hi, front, back int, err error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return 0, 0, 0, 0, err
	}
	s := *(*string)(v.Ptr)
	lo, hi = 0, len(s)
	if start {
		for lo < hi {
			r, w := text.TextFirst(s[lo:hi])
			hit, err := cb.Test(front, RuneValue(r))
			if err != nil {
				return 0, 0, 0, 0, err
			}
			if !hit {
				break
			}
			lo, front = lo+w, front+1
		}
	}
	if end {
		for hi > lo {
			r, w := text.TextLast(s[lo:hi])
			hit, err := cb.Test(int(v.Data)-1-back, RuneValue(r))
			if err != nil {
				return 0, 0, 0, 0, err
			}
			if !hit {
				break
			}
			hi, back = hi-w, back+1
		}
	}
	return lo, hi, front, back, nil
}

// Substring answers s[i:j] for the operation name (a member, builtin or module function answering a piece of a
// string it was given): the piece SHARES s's octets only when it is the whole of s or s is small (at most
// SmallStringShare octets), and is otherwise a copy, charged (Charge, its octets; the string value's header is the
// caller's, as for any string it makes) before it is made. A Go substring keeps all of its source alive, so a piece
// kept after its text is dropped would hold the whole text while the memory walk counts the piece — and any relative
// rule (share a piece of at least half its source) compounds along a chain of pieces: what a piece holds is what it
// counts only when it owns its octets. A piece of a small source holds at most SmallStringShare octets of backing,
// which the walk counts for every string (heldStringSize), so sharing it is never under-counted, chains included. EVERY path
// that answers a substring of a script's string as a value goes through it (or SubstringOf). A nil vm charges
// nothing. A non-nil error is the fatal memory_limit.
func Substring(vm VM, name string, s string, i, j int) (string, error) {
	if substringShares(len(s), j-i) {
		return s[i:j], nil
	}
	if err := Charge(vm, name, int64(j-i)); err != nil {
		return "", err
	}
	return strings.Clone(s[i:j]), nil
}

// SubstringOf is Substring for a piece a Go function answered (strings.Cut, path.Base, a regexp match): piece is a
// substring of src, or a string of its own (then kept as it is — a fresh string's octets are its own).
func SubstringOf(vm VM, name string, src, piece string) (string, error) {
	if len(piece) == 0 {
		return "", nil // an empty piece may still point into src
	}
	if substringShares(len(src), len(piece)) {
		return piece, nil
	}
	lo := uintptr(unsafe.Pointer(unsafe.StringData(src)))
	p := uintptr(unsafe.Pointer(unsafe.StringData(piece)))
	if p < lo || p >= lo+uintptr(len(src)) {
		return piece, nil // not inside src: nothing of src is kept
	}
	if err := Charge(vm, name, int64(len(piece))); err != nil {
		return "", err
	}
	return strings.Clone(piece), nil
}

// SmallStringShare is the size up to which a piece of a string shares its source's octets (Substring): the memory
// walk counts every string as at least this many octets (heldStringSize), so what such a piece keeps alive is
// counted whichever piece of it is held.
const SmallStringShare = 32

// substringShares reports Substring's rule: a piece of n octets of a source of srcLen octets shares the source only
// when it is all of it or the source is small (SmallStringShare).
func substringShares(srcLen, n int) bool {
	return n == srcLen || srcLen <= SmallStringShare
}

// substringValue is Substring as a string value holding symbols symbols (the sharing case inlined).
func substringValue(vm VM, name string, s string, i, j, symbols int) (Value, error) {
	if substringShares(len(s), j-i) {
		return newStringValueCounted(s[i:j], int64(symbols)), nil
	}
	return substringCopy(vm, name, s[i:j], symbols)
}

// substringCopy is substringValue's copy: piece charged, then cloned.
func substringCopy(vm VM, name string, piece string, symbols int) (Value, error) {
	if err := Charge(vm, name, int64(len(piece))); err != nil {
		return Undefined, err
	}
	return newStringValueCounted(strings.Clone(piece), int64(symbols)), nil
}

// stringSub answers the substring s[lo:hi] of v holding symbols symbols (Substring) — the receiver itself when that
// is all of it.
func stringSub(vm VM, name string, v Value, lo, hi, symbols int) (Value, error) {
	s := *(*string)(v.Ptr)
	if lo == 0 && hi == len(s) {
		return v, nil
	}
	return substringValue(vm, name, s, lo, hi, symbols)
}

// stringSeparatedIf answers the two piles of separate_if: the symbols of v that pass the test and the rest, each in
// order — their octets joined as keep_if's and remove_if's symbols are —, walked in place, one call per symbol.
// PURE by contract.
func stringSeparatedIf(vm VM, name string, v Value, args []Value) (Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	s := *(*string)(v.Ptr)
	// the two texts hold the receiver's octets between them (each builder grows as it is written), and the pair
	if err := Charge(vm, name, 2*StringFootprint(len(s))+ArrayFootprint(2)); err != nil {
		return Undefined, err
	}
	var in, out strings.Builder
	for off, i := 0, 0; off < len(s); i++ {
		r, w := text.TextFirst(s[off:])
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return Undefined, err
		}
		if hit {
			in.WriteString(s[off : off+w])
		} else {
			out.WriteString(s[off : off+w])
		}
		off += w
	}
	return NewArrayValue([]Value{NewStringValue(in.String()), NewStringValue(out.String())}, false), nil
}

// stringReplacedIf answers v with every symbol that passes the test (args[0]) replaced by new (args[1], read as
// replace reads it), walked in place: the tests first, then the result's size checked (seq.ReplaceTotal), then
// the build; building joins octets, so the result is recounted.
// PURE by contract.
func stringReplacedIf(vm VM, name string, v Value, args []Value) (Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	repl, err := stringReadReplacement(name, args[1])
	if err != nil {
		return Undefined, err
	}
	s := *(*string)(v.Ptr)
	hits := make([]bool, 0, int(v.Data))
	n, kept := 0, 0
	for off, i := 0, 0; off < len(s); i++ {
		r, w := text.TextFirst(s[off:])
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return Undefined, err
		}
		hits = append(hits, hit)
		if hit {
			n++
		} else {
			kept += w
		}
		off += w
	}
	size, err := seq.ReplaceTotal(name, kept, n, len(repl))
	if err != nil {
		return Undefined, err
	}
	if err := Charge(vm, name, StringFootprint(size)); err != nil {
		return Undefined, err
	}
	var b strings.Builder
	b.Grow(size)
	for off, i := 0, 0; off < len(s); i++ {
		_, w := text.TextFirst(s[off:])
		if hits[i] {
			b.WriteString(repl)
		} else {
			b.WriteString(s[off : off+w])
		}
		off += w
	}
	return NewStringValue(b.String()), nil
}

// stringSplitPieces answers split_if's pieces: a cut at every symbol of v that passes the test, the symbol dropped —
// n passing symbols make n+1 pieces, empty ones included —, each a substring with its symbol count, walked in place.
// PURE by contract.
func stringSplitPieces(vm VM, name string, v Value, args []Value) (Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	s := *(*string)(v.Ptr)
	// the pieces are substrings (Substring: a charged copy unless whole); their array grows a piece
	// at a time, charged before each step
	var g Growth
	pieces := make([]Value, 0, 4)
	start, startSym := 0, 0
	for off, i := 0, 0; off < len(s); i++ {
		r, w := text.TextFirst(s[off:])
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return Undefined, err
		}
		if hit {
			if err := g.Grow(vm, name, piecesSize(len(pieces)+1)); err != nil {
				return Undefined, err
			}
			p, err := substringValue(vm, name, s, start, off, i-startSym)
			if err != nil {
				return Undefined, err
			}
			pieces = append(pieces, p)
			start, startSym = off+w, i+1
		}
		off += w
	}
	if err := g.Grow(vm, name, piecesSize(len(pieces)+1)); err != nil {
		return Undefined, err
	}
	p, err := substringValue(vm, name, s, start, len(s), int(v.Data)-startSym)
	if err != nil {
		return Undefined, err
	}
	pieces = append(pieces, p)
	return NewArrayValue(pieces, false), nil
}

// stringCutAtPassing answers split_once_if: the receiver cut around its first symbol that passes the test, walked in
// place — always three parts, each a substring; on a miss the receiver whole, then undefined twice.
// PURE by contract.
func stringCutAtPassing(vm VM, name string, v Value, args []Value) (Value, error) {
	cb, err := readElemCallback(vm, name, "pred", args)
	if err != nil {
		return Undefined, err
	}
	s := *(*string)(v.Ptr)
	for off, i := 0, 0; off < len(s); i++ {
		r, w := text.TextFirst(s[off:])
		hit, err := cb.Test(i, RuneValue(r))
		if err != nil {
			return Undefined, err
		}
		if hit {
			head, err := substringValue(vm, name, s, 0, off, i)
			if err != nil {
				return Undefined, err
			}
			tail, err := substringValue(vm, name, s, off+w, len(s), int(v.Data)-i-1)
			if err != nil {
				return Undefined, err
			}
			sym, err := substringValue(vm, name, s, off, off+w, 1)
			if err != nil {
				return Undefined, err
			}
			return NewArrayValue([]Value{head, sym, tail}, false), nil
		}
		off += w
	}
	return NewArrayValue([]Value{v, Undefined, Undefined}, false), nil
}

// textMatchArg is runesMatchArg's reading — text content, an element class (rune / byte) or a run class (string /
// runes / bytes); an int is refused — answered as TEXT instead of symbols, for the members that read the receiver
// in place. Same acceptance, same errors, byte for byte. A string argument costs nothing; a rune, runes or bytes
// argument is encoded (an allocation the size of the ARGUMENT — never of the receiver).
//
// Reading this text symbol by symbol (text.TextFirst/TextLast) yields the symbols runesMatchArg answers,
// with one exception the codec cannot avoid: a runes argument whose escapes spell a valid sequence once encoded
// (the escapes for E2 82 A9 read as "₩"). Such a run of symbols can never occur in a string, so matchable is
// false and the caller answers a miss without searching; for every other argument matchable is true.
// PURE by contract.
func textMatchArg(name string, a Value) (txt string, isElement bool, matchable bool, err error) {
	switch a.Type {
	case value.Rune:
		return text.EncodeRuneText(rune(a.Data)), true, true, nil
	case value.Byte:
		// TOTAL: the octet itself, as bytes([b]); alone it reads as one symbol (its escape above ASCII)
		return string([]byte{byte(a.Data)}), true, true, nil
	case value.Int:
		// a parameter converts per type only: an int is no text (not every int is a code point)
		return "", false, false, codePointArgError(name, a)
	case value.String:
		return *(*string)(a.Ptr), false, true, nil
	case value.Runes:
		rs := (*Runes)(a.Ptr).Elements
		txt := text.EncodeText(rs)
		return txt, false, text.RunesAreValid(rs) || text.TextSpellsRunes(txt, rs), nil
	case value.Bytes:
		return string((*Bytes)(a.Ptr).Elements), false, true, nil
	}
	return "", false, false, text.ErrNotTextContent(name, a.TypeName())
}

// ---------------------------------------------------------------------------
// The structural members: the trim family, the anchored pair (has_/remove_ prefix/suffix), replace, and the pads.
// Every argument is text content (runesEncodeMatchArg); none of them takes a test (the test forms are above).
//   - trim*            a set of single symbols, stripped repeat-while; no argument = whitespace ∪ NUL (text.IsBlankRune);
//                      a function raises, naming the test form (trim_if, …)
//   - *_prefix/suffix  a set of runs (a symbol a run of one); the longest anchored run wins; remove_* removes it once
//   - replace(old, new) every occurrence of the run old, leftmost and non-overlapping; an empty old matches nothing
//   - pad_*(n[, fill]) n counts symbols; the fill is exactly one symbol, the space by default
// ---------------------------------------------------------------------------

// stringTrimmed answers the receiver without its leading (start) and/or trailing (end) symbols that belong to the
// set — a substring, with the symbol count carried over; the receiver itself when nothing is stripped. The ends
// are read one symbol at a time (text.TextFirst/TextLast), so the cost is the symbols removed, never the
// receiver's length; an undecodable octet is its escape here too, so a stray octet can be trimmed by passing it
// as the set (s.trim(s[0])). The name is the member called and test its test form, for the errors
// (textSymbolSet).
// PURE by contract.
func stringTrimmed(vm VM, name, test string, v Value, args []Value, start, end bool) (Value, error) {
	set, err := textSymbolSet(name, stringTypeName, test, args)
	if err != nil {
		return Undefined, err
	}
	inSet := func(r rune) bool {
		if len(args) == 0 {
			return text.IsBlankRune(r)
		}
		return slices.Contains(set, r)
	}
	s := *(*string)(v.Ptr)
	lo, hi, removed := 0, len(s), 0
	if start {
		for lo < hi {
			r, w := text.TextFirst(s[lo:hi])
			if !inSet(r) {
				break
			}
			lo, removed = lo+w, removed+1
		}
	}
	if end {
		for hi > lo {
			r, w := text.TextLast(s[lo:hi])
			if !inSet(r) {
				break
			}
			hi, removed = hi-w, removed+1
		}
	}
	if removed == 0 {
		return v, nil
	}
	return substringValue(vm, name, s, lo, hi, int(v.Data)-removed)
}

// stringAnchored answers the longest run of the argument set anchored at the start (or, with suffix, the end) of
// the receiver — its width in octets and in symbols — or octets -1 when none is. The empty run is anchored
// everywhere. The arguments are checked first (anchoredParams: a function raises with the hint to test the element
// at the member's end); then the set — a symbol being a run of one — is read argument by argument, matching as it
// goes: nothing is
// materialized and a miss costs the argument's length, not the receiver's. The name is the member called, for
// the errors.
// PURE by contract.
func stringAnchored(name string, v Value, args []Value, suffix bool) (octets, symbols int, err error) {
	if err := anchoredParams(name, stringTypeName, args, suffix); err != nil {
		return 0, 0, err
	}
	s := *(*string)(v.Ptr)
	octets = -1
	for _, a := range args {
		p, _, matchable, err := textMatchArg(name, a)
		if err != nil {
			return 0, 0, err
		}
		if !matchable {
			continue // a run that can never occur in a string matches nothing
		}
		var o, n int
		var ok bool
		if suffix {
			o, n, ok = text.SuffixRun(s, p)
		} else {
			o, n, ok = text.PrefixRun(s, p)
		}
		if ok && o > octets {
			octets, symbols = o, n
		}
	}
	return octets, symbols, nil
}

// stringWithoutAnchored answers the receiver without its longest matching prefix (or suffix), removed once — a
// substring, with the symbol count carried over; unchanged (the receiver itself, which is immutable) when
// nothing matches. The name is the member called, for the errors.
// PURE by contract.
func stringWithoutAnchored(vm VM, name string, v Value, args []Value, suffix bool) (Value, error) {
	octets, symbols, err := stringAnchored(name, v, args, suffix)
	if err != nil {
		return Undefined, err
	}
	if octets <= 0 {
		return v, nil
	}
	s := *(*string)(v.Ptr)
	if suffix {
		return substringValue(vm, name, s, 0, len(s)-octets, int(v.Data)-symbols)
	}
	return substringValue(vm, name, s, octets, len(s), int(v.Data)-symbols)
}

// stringReplaced answers the receiver with every occurrence of the run old (args[0]) replaced by new (args[1]),
// leftmost and non-overlapping; each argument is read on its own, an element being a run of one; an empty old
// matches nothing. A valid-UTF-8 old is strings.ReplaceAll (a valid run's octet matches are its symbol matches);
// one holding octet escapes is rebuilt symbol by symbol. The replacement needs no validity: its text is appended
// as is — building joins octets, so it may complete a sequence with its neighbors, as any string building does —
// and the result is recounted. A function as old raises, naming the test form replace_if; new is read by
// stringReadReplacement. The name is the member called, for the errors.
// PURE by contract.
func stringReplaced(vm VM, name string, v Value, args []Value) (Value, error) {
	if err := textParam(name, "old", stringTypeName, "replace_if", "", args[0]); err != nil {
		return Undefined, err
	}
	old, _, matchable, err := textMatchArg(name, args[0])
	if err != nil {
		return Undefined, err
	}
	repl, err := stringReadReplacement(name, args[1])
	if err != nil {
		return Undefined, err
	}
	if !matchable {
		return v, nil // an old run that can never occur in a string: nothing to replace
	}
	s := *(*string)(v.Ptr)
	if len(old) == 0 {
		return v, nil
	}
	if text.TextIsValid(old) {
		hits := strings.Count(s, old)
		size, err := seq.ReplaceTotal(name, len(s)-hits*len(old), hits, len(repl))
		if err != nil {
			return Undefined, err
		}
		if err := Charge(vm, name, StringFootprint(size)); err != nil {
			return Undefined, err
		}
		return NewStringValue(strings.ReplaceAll(s, old, repl)), nil
	}
	hits, kept := 0, 0
	for i := 0; i < len(s); {
		if o, _, ok := text.PrefixRun(s[i:], old); ok {
			hits++
			i += o
			continue
		}
		_, w := text.TextFirst(s[i:])
		kept += w
		i += w
	}
	size, err := seq.ReplaceTotal(name, kept, hits, len(repl))
	if err != nil {
		return Undefined, err
	}
	if err := Charge(vm, name, StringFootprint(size)); err != nil {
		return Undefined, err
	}
	var b strings.Builder
	b.Grow(size)
	for i := 0; i < len(s); {
		if o, _, ok := text.PrefixRun(s[i:], old); ok {
			b.WriteString(repl)
			i += o
			continue
		}
		_, w := text.TextFirst(s[i:])
		b.WriteString(s[i : i+w])
		i += w
	}
	return NewStringValue(b.String()), nil
}

// stringReadReplacement reads the new of replace and replace_if as text (textMatchArg), appended as is — building
// joins octets; anything that is not text — an array (one value), a function — is refused (textParam).
func stringReadReplacement(name string, a Value) (string, error) {
	if err := textParam(name, "new", stringTypeName, "", "", a); err != nil {
		return "", err
	}
	repl, _, _, err := textMatchArg(name, a)
	return repl, err
}

// stringPadded answers the receiver filled at the front (start) or the end up to n symbols; a width at or below the
// length answers the receiver unchanged. The width is in symbols and the receiver's count is cached, so nothing is
// decoded: the result is built in one allocation, the fill (one symbol — an escape is one octet) repeated
// width-count times around the receiver's text. A valid fill symbol is complete and cannot join its neighbors, so
// the result has exactly width symbols; an escape fill can complete a sequence with the receiver's edge octets
// (a string is its octets), so that result is recounted. The name is the member called, for the errors.
// PURE by contract.
func stringPadded(vm VM, name string, v Value, args []Value, start bool) (Value, error) {
	if len(args) > 2 {
		return Undefined, ErrArgCount
	}
	n, err := IntArg(name, "n", args[0])
	if err != nil {
		return Undefined, err
	}
	fill := ' '
	if len(args) == 2 {
		if fill, err = oneSymbol(name, "fill", stringTypeName, "", "", args[1], func() string { return fillRunHint }); err != nil {
			return Undefined, err
		}
	}
	count := int64(v.Data)
	if n <= count {
		return v, nil
	}
	width, err := seq.PadWidth(name, n) // the ceiling is checked BEFORE any allocation (makeslice panics, this raises)
	if err != nil {
		return Undefined, err
	}
	s := *(*string)(v.Ptr)
	fillText := text.EncodeRuneText(fill)
	if err := Charge(vm, name, StringFootprint(len(s))+int64(width-int(count))*int64(len(fillText))); err != nil {
		return Undefined, err
	}
	var b strings.Builder
	b.Grow(len(s) + (width-int(count))*len(fillText))
	if !start {
		b.WriteString(s)
	}
	for i := int(count); i < width; i++ {
		b.WriteString(fillText)
	}
	if start {
		b.WriteString(s)
	}
	if text.IsEscapeRune(fill) {
		return NewStringValue(b.String()), nil
	}
	return newStringValueCounted(b.String(), int64(width)), nil
}

// ---------------------------------------------------------------------------
// split(...seps) and split_once(sep, ...more): a separator is a run (an element being a run of one) or a set of
// runs; split's no-argument form is whitespace ∪ NUL (text.IsBlankRune). Runs match leftmost-longest and never
// overlap; an empty run matches nothing. A function raises, naming the test form (stringReadSeparators): split_if /
// split_once_if cut at every / the first symbol that passes, walking the text in place.
// ---------------------------------------------------------------------------

// stringPiece is one piece of split/split_once, as a string.
func stringPiece(elems []rune) Value {
	return NewStringValue(text.EncodeText(elems))
}

// stringReadSeparators reads the separators of split / split_once, bound to params (split's `seps`, split_once's
// `sep`, `more`): the text parameters checked in order — a function names the test form test —, then a set of runs,
// a symbol being a run of one (textRunSet).
func stringReadSeparators(name, test string, args []Value, params ...string) ([][]rune, error) {
	if err := textParams(name, stringTypeName, test, "s", args, params...); err != nil {
		return nil, err
	}
	return textRunSet(name, args)
}

// ---------------------------------------------------------------------------
// The callback members: map, flat_map, reduce (for_each is stringForEach, below). A per-element callback is f/1(symbol) or
// f/2(index, symbol); reduce's is f/2(acc, symbol) or f/3(acc, index, symbol).
// ---------------------------------------------------------------------------

// ---------------------------------------------------------------------------
// The add and edit members: concat, concat_first, push, push_first, chunk, splice, insert (slice is the Slice
// hook's member spelling). No _in_place twins and no views: a string is immutable by construction.
// concat/concat_first take what + takes — text or a symbol, joined in argument order; splice's inserts are text
// content (a run, or a symbol — an int code point included); push/push_first/insert take exactly one symbol per
// argument. An array argument raises everywhere: the caller spreads it.
// ---------------------------------------------------------------------------

// stringConcatItems reads concat/concat_first's operands: each is what the + operator accepts
// (textConcatParams), joined in argument order — x.concat("ab", 'c') is x + "ab" + 'c'. push is the element
// verb a refusal names.
func stringConcatItems(vm VM, name, push string, n int, args []Value) ([]rune, error) {
	if err := textConcatParams(name, stringTypeName, push, args); err != nil {
		return nil, err
	}
	return stringAddItems(vm, name, n, args)
}

// stringAddItems reads text content in argument order (concat's operands once checked, splice's inserts): a run
// joins its symbols, a symbol — a rune, a byte, an int code point — is one. n is the receiver's octets: the items
// and the string they join are charged before the items are read (stringAddCharge).
func stringAddItems(vm VM, name string, n int, args []Value) ([]rune, error) {
	if err := stringAddCharge(vm, name, n, args); err != nil {
		return nil, err
	}
	items := make([]rune, 0, len(args))
	for _, a := range args {
		enc, _, err := runesEncodeMatchArg(name, a)
		if err != nil {
			return nil, err
		}
		items = append(items, enc...)
	}
	return items, nil
}

// runeSpanToByteSpan translates the rune-offset span [si, ei) into the byte-offset span of str that contains
// exactly those symbols. Offsets must already be normalized. O(1) on ASCII, one scan otherwise.
// stringPieces answers the pieces cut / cut_exact name by their ends (readCutWidths, in symbols), in an array: each
// the strict slice of its span, the symbol offsets translated to octet offsets as runeSpanToByteSpan translates them
// — in one walk over the text for all the ends.
func stringPieces(vm VM, name string, v Value, ends []int) (Value, error) {
	str := *(*string)(v.Ptr)
	offs := make([]int, len(ends)) // the octet offset of each end
	if stringASCIIFastPath(v, str) {
		copy(offs, ends)
	} else {
		j, k := 0, 0 // the symbol at octet bi, the next end to place
		for bi := range str {
			for k < len(ends) && ends[k] == j {
				offs[k] = bi
				k++
			}
			j++
		}
		for ; k < len(ends); k++ {
			offs[k] = len(str)
		}
	}
	pieces := make([]Value, len(ends))
	at, atb := 0, 0
	for i, e := range ends {
		p, err := substringValue(vm, name, str, atb, offs[i], e-at)
		if err != nil {
			return Undefined, err
		}
		pieces[i] = p
		at, atb = e, offs[i]
	}
	return NewArrayValue(pieces, false), nil
}

func runeSpanToByteSpan(v Value, str string, si, ei int64) (int64, int64) {
	if stringASCIIFastPath(v, str) {
		return si, ei
	}
	bs, be := int64(len(str)), int64(len(str))
	j := int64(0)
	for bi := range str { // range yields the byte offset of each rune in turn
		if j == si {
			bs = int64(bi)
		}
		if j == ei {
			be = int64(bi)
			break
		}
		j++
	}
	return bs, be
}
