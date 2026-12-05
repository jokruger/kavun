package hint_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jokruger/kavun/internal/hint"
)

func TestDidYouMean(t *testing.T) {
	members := []string{"contains", "count", "filter_x", "first", "len", "length_of", "slice", "trim_start", "upper"}
	for _, c := range []struct {
		name       string
		candidates []string
		want       string
	}{
		// a swapped adjacent pair is ONE edit
		{"lenght", []string{"length"}, "did you mean length?"},
		{"lenght", members, ""}, // len is 3 edits away, length_of 4
		{"lne", []string{"len"}, "did you mean len?"},
		{"frist", members, "did you mean first?"},
		// case and underscores first
		{"Len", members, "did you mean len?"},
		{"trimstart", members, "did you mean trim_start?"},
		{"TRIM_START", members, "did you mean trim_start?"},
		{"Trim_Start", []string{"trim_start", "trimstart", "trim"}, "did you mean trim_start or trimstart?"},
		// the case step wins over a nearer edit: "LEN" matches len by case before lens by distance
		{"LEN", []string{"lens", "len"}, "did you mean len?"},
		// thresholds: 1 or 2 runes → the case / underscore step only; 3 or 4 → one inserted or deleted rune (same
		// first rune) or one swapped adjacent pair, never a substitution; 5 to 9 → 1 edit; 10 and more → 2
		{"abcd", []string{"abcx"}, ""},
		{"abcd", []string{"abc"}, "did you mean abc?"},
		{"abcd", []string{"abcde"}, "did you mean abcde?"},
		{"abcd", []string{"xabcd"}, ""},
		{"abcd", []string{"bcd"}, ""},
		{"abcd", []string{"abcdef"}, ""},
		{"abcd", []string{"abdc"}, "did you mean abdc?"},
		{"uper", []string{"upper"}, "did you mean upper?"},
		{"totl", []string{"total"}, "did you mean total?"},
		{"jsn", []string{"json"}, "did you mean json?"},
		{"Jsn", []string{"json"}, "did you mean json?"}, // the insert / delete step ignores case throughout
		{"UPER", []string{"upper"}, "did you mean upper?"},
		{"uPr", []string{"upper"}, ""},
		{"JSN", []string{"json"}, "did you mean json?"},
		{"TOTL", []string{"total", "title"}, "did you mean total?"},
		{"ABDC", []string{"abcd"}, "did you mean abcd?"},
		{"SQRT", []string{"sort"}, ""},
		{"sqrt", []string{"sort"}, ""},
		{"rune", []string{"runes"}, "did you mean runes?"},
		{"ab", []string{"abc"}, ""},
		{"ab", []string{"ba"}, ""},
		{"ab", []string{"AB"}, "did you mean AB?"},
		{"abcd", []string{"bacd"}, "did you mean bacd?"},
		{"set", []string{"get"}, ""},
		{"cap", []string{"map"}, ""},
		{"z", []string{"x"}, ""},
		{"pv", []string{"pi"}, ""},
		{"abcde", []string{"abcxy"}, ""},
		{"abcde", []string{"abcdx"}, "did you mean abcdx?"},
		{"abcde", []string{"abcd"}, "did you mean abcd?"},
		{"abcdefghi", []string{"abcdefgxy"}, ""},
		{"abcdefghi", []string{"abcdefghx"}, "did you mean abcdefghx?"},
		{"abcdefghi", []string{"abcdefgh"}, "did you mean abcdefgh?"},
		{"abcdefghij", []string{"abcdefghxy"}, "did you mean abcdefghxy?"},
		{"abcdefghij", []string{"abcdefgxyz"}, ""},
		{"abcdefghij", []string{"abcdefgh"}, "did you mean abcdefgh?"},
		{"abcdefghij", []string{"abcdefg"}, ""},
		{"abc", []string{"a"}, ""},
		{"abcde", []string{"abc"}, ""},
		// the candidate begins with the same rune (ignoring case), unless the first two runes are swapped
		{"power", []string{"lower"}, ""},
		{"bound", []string{"round"}, ""},
		{"data", []string{"date"}, ""},
		{"rtim", []string{"trim"}, "did you mean trim?"},
		{"Uper", []string{"upper"}, "did you mean upper?"}, // the insert / delete step ignores case throughout
		{"uppper", []string{"upper"}, "did you mean upper?"},
		{"xbcdefghij", []string{"abcdefghij"}, ""},
		{"bacdefghiz", []string{"abcdefghij"}, "did you mean abcdefghij?"},
		// nearest first, ties alphabetical, three at most
		{"strat", []string{"start", "strap", "stratum", "strata"}, "did you mean start, strap or strata?"},
		{"abcdefghij", []string{"abcdefghxy", "abcdefghik"}, "did you mean abcdefghik or abcdefghxy?"},
		{"abcdefghij", []string{"abcdefghxy", "Abcdefghij"}, "did you mean Abcdefghij?"},
		{"abcdefghij", []string{"abcdefghxy", "abcdefghji"}, "did you mean abcdefghji or abcdefghxy?"},
		// a candidate that would break the one short line is none: a control character, a line or paragraph
		// separator, more than MaxCandidateLen runes
		{"name", []string{"nam\n", "nmae"}, "did you mean nmae?"},
		{"name", []string{"na\te"}, ""},
		{"name", []string{"nam\u2028"}, ""},
		{"name", []string{"Nam\u2029e"}, ""},
		{"name", []string{"NAME\x00"}, ""},
		{strings.Repeat("a", 40) + "b", []string{strings.Repeat("a", 40) + "bc"}, ""},
		{strings.Repeat("a", 39) + "b", []string{strings.Repeat("a", 39) + "c"}, "did you mean " + strings.Repeat("a", 39) + "c?"},
		// candidates that pass alone but whose sentence is longer than MaxLen: no hint at all
		{strings.Repeat("a", 35) + "x", []string{strings.Repeat("a", 35) + "b", strings.Repeat("a", 35) + "c", strings.Repeat("a", 35) + "d"}, ""},
		// never the name itself; duplicates once
		{"len", []string{"len"}, ""},
		{"lne", []string{"len", "len"}, "did you mean len?"},
		{"nmae", []string{"name", "name"}, "did you mean name?"},
		{"Len", []string{"len", "len", "Len"}, "did you mean len?"},
		// nothing to offer
		{"", members, ""},
		{"x", nil, ""},
		{"zzzzzzzz", members, ""},
	} {
		if got := hint.DidYouMean(c.name, c.candidates); got != c.want {
			t.Errorf("DidYouMean(%q, %v) = %q, want %q", c.name, c.candidates, got, c.want)
		}
	}
}

// The work is bounded: the scan stops after MaxCandidates candidates, and a name longer than MaxNameLen is not
// looked at.
func TestDidYouMeanCaps(t *testing.T) {
	cands := make([]string, hint.MaxCandidates+1)
	for i := range cands {
		cands[i] = fmt.Sprintf("zz%05d", i)
	}
	cands[hint.MaxCandidates] = "lenght"
	if got := hint.DidYouMean("length", cands); got != "" {
		t.Errorf("a candidate past MaxCandidates was scanned: %q", got)
	}
	cands[hint.MaxCandidates-1] = "lenght"
	if got := hint.DidYouMean("length", cands); got != "did you mean lenght?" {
		t.Errorf("the last scanned candidate: %q", got)
	}

	// a name of MaxNameLen runes that folds to a short candidate (the underscores) is looked at; one rune more is not
	long := strings.Repeat("a_", hint.MaxNameLen/2)
	short := strings.Repeat("a", hint.MaxNameLen/2)
	if got := hint.DidYouMean(long+"_", []string{short}); got != "" {
		t.Errorf("a name past MaxNameLen was looked at: %q", got)
	}
	if got := hint.DidYouMean(long, []string{short}); got == "" {
		t.Errorf("a name of MaxNameLen runes was not looked at")
	}
}

func TestSnakeCase(t *testing.T) {
	for in, want := range map[string]string{
		"isEmpty":     "is_empty",
		"flatMap":     "flat_map",
		"HTMLEscape":  "html_escape",
		"forEach":     "for_each",
		"toUpperCase": "to_upper_case",
		"IsEmpty":     "is_empty",
		"utf8Encode":  "utf8_encode",
		"parseURL":    "parse_url",
		"is_empty":    "is_empty",
		"len":         "len",
		"trim_Start":  "trim_start",
		"":            "",
	} {
		if got := hint.SnakeCase(in); got != want {
			t.Errorf("SnakeCase(%q) = %q, want %q", in, got, want)
		}
	}
}

// Fit keeps a hint that passes CheckStyle and drops any other.
func TestFit(t *testing.T) {
	for in, want := range map[string]string{
		"use keep_if":                      "use keep_if",
		"":                                 "",
		"Use keep_if":                      "",
		"did you mean a\nb?":               "",
		strings.Repeat("a", hint.MaxLen+1): "",
	} {
		if got := hint.Fit(in); got != want {
			t.Errorf("Fit(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestQuotable(t *testing.T) {
	for in, want := range map[string]bool{
		"age": true, "a\"b": true, "é": true, strings.Repeat("a", hint.MaxCandidateLen): true,
		"": false, strings.Repeat("a", hint.MaxCandidateLen+1): false, "a\nb": false, "a\tb": false, "a\u2028b": false,
	} {
		if got := hint.Quotable(in); got != want {
			t.Errorf("Quotable(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestCheckStyle(t *testing.T) {
	for _, ok := range []string{
		"did you mean len?",
		"use keep_if",
		"+ joins two arrays; to add one element, use push",
		"`x` is a function: call it, x()",
		`"12x".int(0) takes a default`,
		"to pass several, spread it: s.contains(xs...)",
		strings.Repeat("a", hint.MaxLen),
	} {
		if err := hint.CheckStyle(ok); err != nil {
			t.Errorf("CheckStyle(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{
		"",
		"Use keep_if",
		"use keep_if.",
		" use keep_if",
		"use keep_if ",
		"use keep_if\nor remove_if",
		"use keep_if\ror remove_if",
		"use keep_if\u2028or remove_if",
		"use keep_if\u2029or remove_if",
		"use\tkeep_if",
		strings.Repeat("a", hint.MaxLen+1),
	} {
		if err := hint.CheckStyle(bad); err == nil {
			t.Errorf("CheckStyle(%q) = nil, want an error", bad)
		}
	}
}

func TestTableLookup(t *testing.T) {
	table := hint.Table{
		{ID: "T1", Where: []string{"array", "string"}, Written: []string{"filter", "select"}, Targets: []string{"keep_if"}, Hint: "use keep_if"},
		{ID: "T2", Where: []string{"array"}, Written: []string{"filter"}, Hint: "second row"},
		{ID: "T3", Where: []string{hint.Anywhere}, Written: []string{"toString"}, Targets: []string{"string"}, Hint: "use string()"},
		{ID: "T4", Where: []string{hint.Identifier}, Written: []string{"nil"}, Hint: "use undefined"},
		{ID: "T5", Where: []string{"io"}, Written: []string{"println"}, Targets: []string{"io.print"}, Hint: "use io.print"},
	}
	if err := table[2:].Check(); err != nil { // rows 0 and 1 overlap on purpose: Check refuses that
		t.Fatalf("Check: %v", err)
	}
	all := func(string) bool { return true }
	none := func(string) bool { return false }
	for _, c := range []struct {
		where, written string
		has            func(string) bool
		want           string
	}{
		{"array", "filter", all, "use keep_if"},
		{"string", "select", nil, "use keep_if"},
		{"dict", "filter", all, ""},
		{"array", "filter", none, "second row"}, // the first row's target is missing: the next row applies
		{"record", "toString", all, "use string()"},
		{"record", "toString", none, ""},
		{hint.Identifier, "nil", none, "use undefined"}, // no target: always applies
		{"io", "nil", all, ""},
		{"io", "println", all, "use io.print"},
		{hint.Identifier, "println", all, ""},
	} {
		if got := table.Lookup(c.where, c.written, c.has); got != c.want {
			t.Errorf("Lookup(%q, %q) = %q, want %q", c.where, c.written, got, c.want)
		}
	}

	for i, bad := range []hint.Table{
		{{ID: "X", Written: []string{"x"}, Hint: "use y"}},
		{{ID: "X", Where: []string{"array"}, Hint: "use y"}},
		{{ID: "X", Where: []string{"array"}, Written: []string{"x"}, Hint: "Use y."}},
		{{ID: "X", Where: []string{"array"}, Written: []string{""}, Hint: "use y"}},
		{{Where: []string{"array"}, Written: []string{"x"}, Hint: "use y"}},
		{
			{ID: "X", Where: []string{"array"}, Written: []string{"x"}, Hint: "use y"},
			{ID: "Y", Where: []string{"string", "array"}, Written: []string{"x"}, Hint: "use z"},
		},
		{
			{ID: "X", Where: []string{"array"}, Written: []string{"x"}, Hint: "use y"},
			{ID: "X", Where: []string{"string"}, Written: []string{"x"}, Hint: "use z"},
		},
		{{ID: "X", Where: []string{"array"}, Written: []string{"x"}, Targets: []string{""}, Hint: "use y"}},
		{{ID: "X", Where: []string{"array"}, Written: []string{"x"}, Targets: []string{"builtin:"}, Hint: "use y"}},
		{{ID: "X", Where: []string{"array"}, Written: []string{"x"}, Targets: []string{"builtin:a.b"}, Hint: "use y"}},
		{{ID: "X", Where: []string{"array"}, Written: []string{"x"}, Targets: []string{"a.b.c"}, Hint: "use y"}},
		{{ID: "X", Where: []string{"array"}, Written: []string{"x"}, Targets: []string{".b"}, Hint: "use y"}},
		{{ID: "X", Where: []string{"array"}, Written: []string{"x"}, Targets: []string{"other:b"}, Hint: "use y"}},
	} {
		if err := bad.Check(); err == nil {
			t.Errorf("bad table %d: Check = nil", i)
		}
	}

	for name, table := range map[string]hint.Table{"Members": hint.Members, "Names": hint.Names, "Words": hint.Words} {
		if err := table.Check(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The lookup of an unknown name, first match wins: a row, the spelling fix, did-you-mean over the receiver's own
// names, then a row's written name one swapped adjacent pair away. The resolver here is a fake: a set of the targets that exist.
func TestUnknown(t *testing.T) {
	table := hint.Table{
		{ID: "T1", Where: []string{"array", "range"}, Written: []string{"filter", "select"}, Targets: []string{"keep_if"}, Hint: "use keep_if"},
		{ID: "T2", Where: []string{"array", "range"}, Written: []string{"length"}, Targets: []string{"len"}, Hint: "use len()"},
		{ID: "T3", Where: []string{hint.Anywhere}, Written: []string{"toString"}, Targets: []string{"builtin:string"}, Hint: "use string()"},
		{ID: "T4", Where: []string{"io"}, Written: []string{"println"}, Targets: []string{"io.print"}, Hint: "use io.print"},
		{ID: "T5", Where: []string{"array"}, Written: []string{"isEmpty"}, Targets: []string{"is_empty"}, Hint: "use is_empty()"},
		{ID: "T6", Where: []string{"array"}, Written: []string{"explain"}, Hint: "there is no explain"},
	}
	require := func(ok bool, format string, args ...any) {
		t.Helper()
		if !ok {
			t.Errorf(format, args...)
		}
	}
	require(table.Check() == nil, "Check: %v", table.Check())

	exists := func(names ...string) func(string) bool {
		return func(target string) bool { return slices.Contains(names, target) }
	}
	arrayOwn := []string{"flat_map", "is_empty", "keep_if", "len", "pad_start", "push", "upper_x"}
	arrayHas := exists("keep_if", "len", "is_empty", "builtin:string", "io.print")
	rangeOwn := []string{"len"}
	rangeHas := exists("len", "builtin:string")
	ioOwn := []string{"print", "read_line"}

	for _, c := range []struct {
		where, name, qualifier string
		own                    []string
		has                    func(string) bool
		want                   string
	}{
		// 1. a row, only where its targets exist
		{"array", "filter", "", arrayOwn, arrayHas, "use keep_if"},
		{"range", "filter", "", rangeOwn, rangeHas, ""}, // range has no keep_if: no row, nothing close
		{"range", "length", "", rangeOwn, rangeHas, "use len()"},
		{"array", "toString", "", arrayOwn, arrayHas, "use string()"},
		{"array", "explain", "", arrayOwn, arrayHas, "there is no explain"}, // no target: applies wherever Where does
		{"io", "println", "io.", ioOwn, arrayHas, "use io.print"},
		// a row wins over the spelling fix
		{"array", "isEmpty", "", arrayOwn, arrayHas, "use is_empty()"},
		// 2. the spelling fix, only when the result exists
		{"array", "flatMap", "", arrayOwn, arrayHas, "use flat_map"},
		{"array", "padStart", "", arrayOwn, arrayHas, "use pad_start"},
		{"io", "readLine", "io.", ioOwn, nil, "use io.read_line"},
		{"array", "fooBar", "", arrayOwn, arrayHas, ""},
		// the fix spells a target as a row spells it, where no row applies (T5 is array's only)
		{"dict", "isEmpty", "", []string{"is_empty", "len"}, arrayHas, "use is_empty()"},
		{"dict", "IsEmpty", "", []string{"is_empty", "len"}, arrayHas, "use is_empty()"},
		// 3. did-you-mean over the own names
		{"array", "lne", "", arrayOwn, arrayHas, "did you mean len?"},
		{"array", "LEN", "", arrayOwn, arrayHas, "did you mean len?"},
		{"io", "pirnt", "io.", ioOwn, nil, "did you mean print?"},
		{"io", "pirntln", "io.", ioOwn, nil, "use io.print"}, // no own name within one edit: the row by its swap
		{"io", "prinln", "io.", ioOwn, nil, ""},              // two edits from print; a missing letter reaches no row
		// 4. no own name is close — a row's written name ONE swapped adjacent pair away, and nothing else
		{"array", "lenght", "", arrayOwn, arrayHas, "use len()"},
		{"array", "fliter", "", arrayOwn, arrayHas, "use keep_if"},
		{"array", "Filter", "", arrayOwn, arrayHas, ""}, // a difference in case is no swap
		{"array", "filtr", "", arrayOwn, arrayHas, ""},  // a missing letter
		{"array", "filtex", "", arrayOwn, arrayHas, ""}, // a substitution
		{"array", "iflter", "", arrayOwn, arrayHas, "use keep_if"},
		{"array", "filtre", "", arrayOwn, arrayHas, "use keep_if"},
		{"array", "iftler", "", arrayOwn, arrayHas, ""}, // two swaps
		{"range", "fliter", "", rangeOwn, rangeHas, ""}, // the row does not apply on range
		// select is T1's written name, and T1 does not apply on range: no other row is offered for it
		{"range", "select", "", rangeOwn, rangeHas, ""},
		{"range", "slelct", "", rangeOwn, rangeHas, ""}, // no applying row is close
		// nothing close
		{"array", "zzzzzz", "", arrayOwn, arrayHas, ""},
		{"array", "", "", arrayOwn, arrayHas, ""},
	} {
		got := table.Unknown(c.where, c.name, c.qualifier, c.own, c.has)
		require(got == c.want, "Unknown(%q, %q) = %q, want %q", c.where, c.name, got, c.want)
	}

	// NearRow alone: a written name one swapped pair away answers its row
	require(table.NearRow("array", "sleect", arrayHas) == "use keep_if", "NearRow sleect")
	require(table.NearRow("array", "selct", arrayHas) == "", "NearRow selct")
	require(table.NearRow("array", "toStirng", arrayHas) == "use string()", "NearRow toStirng")
	require(table.NearRow("array", "toStrin", arrayHas) == "", "NearRow toStrin")
	require(table.NearRow("record", "toStirng", exists()) == "", "NearRow on a receiver without the target")

	// an answer that would break the hint style is none, whichever step gives it
	long := strings.Repeat("x", 35)
	longOwn := []string{long + "a", long + "b", long + "c"}
	require(table.Unknown("array", long+"d", "", longOwn, arrayHas) == "", "three long candidates")
	require(table.Unknown("array", long+"d", "", longOwn[:1], arrayHas) == "did you mean "+long+"a?", "one long candidate")

	// Applies
	require(table[0].Applies("array", arrayHas), "T1 applies on array")
	require(!table[0].Applies("range", rangeHas), "T1 does not apply on range")
	require(!table[0].Applies("dict", nil), "T1 does not apply on dict")
	require(table[2].Applies("record", nil), "T3 applies anywhere with nil has")
}
