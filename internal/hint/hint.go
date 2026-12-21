// Package hint holds the shared helpers a hint closure calls (errs.Error.Hint): did-you-mean over a list of names,
// the camelCase → snake_case spelling fix, the foreign-name tables' types and lookup, and the style check every
// hint keeps. There is no registry of hints and no central resolver: a hint is a short string a closure at
// the raise site answers, and these are plain functions it may call.
//
// The package imports nothing of the runtime: the names a closure offers as candidates are read from the runtime
// registries by its caller (core.MemberNames, core.ModuleDef.ExportNames) and passed in.
package hint

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxCandidates is the most candidates DidYouMean scans; the rest of a longer list is ignored, so a hint can never
// be expensive by accident.
const MaxCandidates = 4096

// MaxNameLen is the longest name, in runes, DidYouMean looks at; a longer name gets no suggestion.
const MaxNameLen = 64

// MaxCandidateLen is the longest candidate, in runes, DidYouMean offers: a longer one would break the hint's one
// short line, so it is no candidate (nor is a name holding a control character, a line or a paragraph separator).
const MaxCandidateLen = 40

// TinyName is the longest name, in runes, matched by did-you-mean only ignoring case and underscores: a name this
// short is close to too many others for any edit to be telling.
const TinyName = 2

// ShortName is the longest name, in runes, matched by did-you-mean (after the case / underscore step) only by one
// inserted or deleted rune or one swapped adjacent pair, never by a substitution: a missing or doubled letter is the
// commonest typo in a short name (`uper` → `upper`), a changed letter as often names another word (`data`, `date`).
const ShortName = 4

// OneEdit is the longest name, in runes, within ONE edit of its candidates; a longer name may be two edits away.
const OneEdit = 9

// maxSuggestions is the most candidates one did-you-mean sentence names.
const maxSuggestions = 3

// MaxLen is the longest hint CheckStyle accepts, in runes.
const MaxLen = 100

// DidYouMean answers "did you mean X?", "did you mean X or Y?" or "did you mean X, Y or Z?" naming the candidates
// close to name, or "" when none is.
//
// First the candidates equal to name ignoring case and underscores (`Len` → `len`, `trimstart` → `trim_start`);
// when there is none, the candidates within an edit distance where a swapped adjacent pair counts as one edit
// (optimal string alignment) — none for a name of up to TinyName runes; for a name of up to ShortName runes one
// inserted or deleted rune or one swapped adjacent pair, compared ignoring case, never a substitution; at most 1 edit for a name of up to
// OneEdit runes, 2 for a longer one — and beginning with the same rune as name, compared ignoring case, unless the
// candidate swaps name's first two runes. At most
// three, nearest first, ties in alphabetical order; name itself is never suggested. The answer depends only on the
// arguments (sorted, never map order).
//
// A candidate longer than MaxCandidateLen, or holding a control character (a tab, a line break) or a line or
// paragraph separator, is never offered; a sentence that would still break the hint style (Fit) is answered as "".
//
// The work is bounded: only the first MaxCandidates candidates are scanned, a candidate whose length differs from
// name's by more than the allowed distance is skipped without measuring, and a name longer than MaxNameLen gets
// no suggestion.
func DidYouMean(name string, candidates []string) string {
	return Fit(sentence(nearest(name, candidates)))
}

// DidYouMeanQuoted is DidYouMean for candidates that are text, not names: the same candidates, each written by
// quote as the literal to write (`did you mean "Low"?`) — for a name that need not be an identifier, an enum
// element's name read by a conversion.
func DidYouMeanQuoted(name string, candidates []string, quote func(string) string) string {
	near := nearest(name, candidates)
	for i, c := range near {
		near[i] = quote(c)
	}
	return Fit(sentence(near))
}

// Fit answers h when it keeps the hint style (CheckStyle), else "" — a hint that would break the style is no hint.
func Fit(h string) string {
	if h == "" || CheckStyle(h) != nil {
		return ""
	}
	return h
}

// Quotable reports whether a name or a key written by the script may appear in a hint: not empty, at most
// MaxCandidateLen runes, and no control character, line separator or paragraph separator in it. A hint naming
// something that is not quotable falls back to its generic form.
func Quotable(s string) bool {
	return candidate(s)
}

// candidate reports whether c may be offered: not empty, at most MaxCandidateLen runes, and no control character,
// line separator or paragraph separator in it.
func candidate(c string) bool {
	if c == "" {
		return false
	}
	n := 0
	for _, r := range c {
		n++
		if n > MaxCandidateLen || unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return false
		}
	}
	return true
}

// nearest answers the candidates close to name, nearest first, by DidYouMean's rules (all of them, not only the
// first three), or nil.
func nearest(name string, candidates []string) []string {
	n := utf8.RuneCountInString(name)
	if n == 0 || n > MaxNameLen {
		return nil
	}
	if len(candidates) > MaxCandidates {
		candidates = candidates[:MaxCandidates]
	}

	// step 1: the same name, ignoring case and underscores
	folded := fold(name)
	var same []string
	for _, c := range candidates {
		if c != name && candidate(c) && fold(c) == folded {
			same = append(same, c)
		}
	}
	if len(same) > 0 {
		slices.Sort(same)
		return slices.Compact(same)
	}

	// step 2: edit distance, a swapped adjacent pair as one edit
	if n <= TinyName {
		return nil
	}
	limit := 2
	if n <= OneEdit {
		limit = 1
	}
	type near struct {
		name string
		dist int
	}
	src := []rune(name)
	var found []near
	for _, c := range candidates {
		if c == name || !candidate(c) {
			continue
		}
		m := utf8.RuneCountInString(c)
		if m-n > limit || n-m > limit {
			continue
		}
		cr := []rune(c)
		if !sameStart(src, cr) {
			continue
		}
		if n <= ShortName {
			// compared ignoring case throughout: `UPER` → `upper`
			ls, lc := lowerRunes(src), lowerRunes(cr)
			if swappedPair(string(ls), string(lc)) || ls[0] == lc[0] && oneIndel(ls, lc) {
				found = append(found, near{c, 1})
			}
			continue
		}
		if d := osaDistance(src, cr); d <= limit {
			found = append(found, near{c, d})
		}
	}
	if len(found) == 0 {
		return nil
	}
	slices.SortFunc(found, func(a, b near) int {
		if a.dist != b.dist {
			return a.dist - b.dist
		}
		return strings.Compare(a.name, b.name)
	})
	names := make([]string, 0, len(found))
	for _, f := range found {
		if len(names) == 0 || names[len(names)-1] != f.name {
			names = append(names, f.name)
		}
	}
	return names
}

// sentence names up to maxSuggestions of names, in order.
func sentence(names []string) string {
	if len(names) > maxSuggestions {
		names = names[:maxSuggestions]
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return "did you mean " + names[0] + "?"
	default:
		return "did you mean " + strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1] + "?"
	}
}

// fold is name lower-cased with its underscores removed.
func fold(name string) string {
	var b strings.Builder
	b.Grow(len(name))
	for _, r := range name {
		if r != '_' {
			b.WriteRune(unicode.ToLower(r))
		}
	}
	return b.String()
}

// lowerRunes answers r lower-cased, rune by rune (a new slice).
func lowerRunes(r []rune) []rune {
	out := make([]rune, len(r))
	for i, c := range r {
		out[i] = unicode.ToLower(c)
	}
	return out
}

// sameStart reports whether c begins with the same rune as name, compared ignoring case, or swaps name's first two
// runes (`rtim` → `trim`); `data` → `date` begins alike, `cap` → `map` does not.
func sameStart(name, c []rune) bool {
	if len(name) == 0 || len(c) == 0 {
		return false
	}
	if unicode.ToLower(name[0]) == unicode.ToLower(c[0]) {
		return true
	}
	return len(name) > 1 && len(c) > 1 && name[0] == c[1] && name[1] == c[0]
}

// osaDistance is the optimal string alignment distance of a and b: insertions, deletions, substitutions and swaps
// of two adjacent runes each count as one edit.
func osaDistance(a, b []rune) int {
	// three rows: i-2, i-1, i
	prev2 := make([]int, len(b)+1)
	prev := make([]int, len(b)+1)
	cur := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d := min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d = min(d, prev2[j-2]+1)
			}
			cur[j] = d
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[len(b)]
}

// swappedPair reports whether a is b with exactly one pair of adjacent, different runes swapped (`lenght` and
// `length`): every other rune in place, and no other edit.
func swappedPair(a, b string) bool {
	if len(a) != len(b) || a == b {
		return false
	}
	ra, rb := []rune(a), []rune(b)
	if len(ra) != len(rb) {
		return false
	}
	i := 0
	for i < len(ra) && ra[i] == rb[i] {
		i++
	}
	if i+1 >= len(ra) || ra[i] != rb[i+1] || ra[i+1] != rb[i] {
		return false
	}
	return string(ra[i+2:]) == string(rb[i+2:])
}

// oneIndel reports whether a and b differ by exactly one inserted or deleted rune (`uper` and `upper`, `jsn` and
// `json`): the shorter is the longer with one rune removed, every other rune in place.
func oneIndel(a, b []rune) bool {
	if len(a) > len(b) {
		a, b = b, a
	}
	if len(b)-len(a) != 1 {
		return false
	}
	i := 0
	for i < len(a) && a[i] == b[i] {
		i++
	}
	return slices.Equal(a[i:], b[i+1:])
}

// SnakeCase answers name in snake_case: a camelCase or PascalCase name is split before each upper-case letter that
// starts a word (`isEmpty` → `is_empty`, `flatMap` → `flat_map`, `HTMLEscape` → `html_escape`) and lower-cased; a
// name already in snake_case is answered unchanged.
func SnakeCase(name string) string {
	rs := []rune(name)
	var b strings.Builder
	b.Grow(len(name) + 4)
	for i, r := range rs {
		if unicode.IsUpper(r) {
			if i > 0 && rs[i-1] != '_' {
				prev := rs[i-1]
				nextLower := i+1 < len(rs) && unicode.IsLower(rs[i+1])
				if unicode.IsLower(prev) || unicode.IsDigit(prev) || (unicode.IsUpper(prev) && nextLower) {
					b.WriteByte('_')
				}
			}
			b.WriteRune(unicode.ToLower(r))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// CheckStyle reports how hint breaks the hint style, or nil: one line (no line or paragraph separator), no tab, no
// leading or trailing space, a start that is not an upper-case letter (a lower-case word, an identifier, a quote, a
// backquote or an operator are fine), no final period, at most MaxLen runes. Every hint the runtime answers passes
// it: the tests hold the written hints to it, and Fit drops an assembled one that fails it.
func CheckStyle(hint string) error {
	switch {
	case hint == "":
		return errors.New("hint: empty")
	case strings.ContainsAny(hint, "\n\r\u2028\u2029"):
		return errors.New("hint: more than one line")
	case strings.ContainsRune(hint, '\t'):
		return errors.New("hint: holds a tab")
	case strings.TrimSpace(hint) != hint:
		return errors.New("hint: leading or trailing space")
	case utf8.RuneCountInString(hint) > MaxLen:
		return errors.New("hint: longer than 100 characters")
	case strings.HasSuffix(hint, ".") && !strings.HasSuffix(hint, "..."):
		return errors.New("hint: ends with a period")
	}
	if r, _ := utf8.DecodeRuneInString(hint); unicode.IsUpper(r) {
		return errors.New("hint: starts with an upper-case letter")
	}
	return nil
}

// removedTypeTests maps each type-test function the type test `x is T` replaced to its T: a builtin by its name, a
// module function by its qualified name (`fin.is_dated_rates` → `fin.dated_rates`). A script naming one where no scope
// defines it, or reading a module's that the module no longer has, gets the test written as its hint (`is_int(n)` →
// `use the type test: n is int`).
var removedTypeTests = map[string]string{
	"is_string":    "string",
	"is_runes":     "runes",
	"is_int":       "int",
	"is_float":     "float",
	"is_decimal":   "decimal",
	"is_bool":      "bool",
	"is_byte":      "byte",
	"is_rune":      "rune",
	"is_bytes":     "bytes",
	"is_array":     "array",
	"is_record":    "record",
	"is_dict":      "dict",
	"is_range":     "range",
	"is_date":      "date",
	"is_uuid":      "uuid",
	"is_time":      "time",
	"is_error":     "error",
	"is_undefined": "undefined",
	"is_function":  "function",

	"fin.is_year_fraction":  "fin.year_fraction",
	"fin.is_tiered_rates":   "fin.tiered_rates",
	"fin.is_tiered_charges": "fin.tiered_charges",
	"fin.is_dated_rates":    "fin.dated_rates",
	"fin.is_dated_charges":  "fin.dated_charges",
}

// RemovedTypeTest answers the type T of name when name is a type-test builtin the type test `x is T` replaced
// (`is_int` → `int`), also spelled in camelCase (`isInt`); false for any other name.
func RemovedTypeTest(name string) (string, bool) {
	if strings.Contains(name, ".") {
		return "", false
	}
	t, ok := removedTypeTests[name]
	if !ok {
		t, ok = removedTypeTests[SnakeCase(name)]
	}
	return t, ok
}

// RemovedModuleTypeTest answers the type T of module's function name when it is a type-test function the type test
// `x is T` replaced (`fin`, `is_dated_rates` → `fin.dated_rates`), the name also spelled in camelCase
// (`isDatedRates`); false for any other module or name.
func RemovedModuleTypeTest(module, name string) (string, bool) {
	if module == "" || strings.Contains(name, ".") {
		return "", false
	}
	t, ok := removedTypeTests[module+"."+name]
	if !ok {
		t, ok = removedTypeTests[module+"."+SnakeCase(name)]
	}
	return t, ok
}

// RemovedTypeTests answers the names of the removed type-test functions, in no particular order: a builtin's by its
// name (`is_int`), a module function's by its qualified name (`fin.is_dated_rates`).
func RemovedTypeTests() []string {
	names := make([]string, 0, len(removedTypeTests))
	for name := range removedTypeTests {
		names = append(names, name)
	}
	return names
}
