package signature_test

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/internal/require"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/signature"
)

// req and opt build a Param: required, or at optional depth d.
func req(name string) signature.Param        { return signature.Param{Name: name} }
func opt(name string, d int) signature.Param { return signature.Param{Name: name, Optional: d} }

// typed builds a required Param declared typ: `typ name`.
func typed(name, typ string) signature.Param { return signature.Param{Name: name, Type: typ} }

// soft and dflt build a marked optional Param at depth d: `?name`, `name = text`.
func soft(name string, d int) signature.Param {
	return signature.Param{Name: name, Optional: d, Marked: true, Soft: true}
}
func dflt(name, text string, d int) signature.Param {
	return signature.Param{Name: name, Optional: d, Marked: true, Default: text}
}

// rd builds a Reading without a rest; rdRest one with.
func rd(params ...signature.Param) signature.Reading {
	return signature.Reading{Params: append([]signature.Param{}, params...)}
}
func rdRest(rest string, params ...signature.Param) signature.Reading {
	r := rd(params...)
	r.Rest = rest
	return r
}

func TestParseReadings(t *testing.T) {
	cases := []struct {
		template string
		readings []signature.Reading
	}{
		{"()", []signature.Reading{rd()}},
		{"(x)", []signature.Reading{rd(req("x"))}},
		{"(...args)", []signature.Reading{rdRest("args")}},
		{"([sep])", []signature.Reading{rd(opt("sep", 1))}},
		{"(width[, fill])", []signature.Reading{rd(req("width"), opt("fill", 1))}},
		{"(start, stop[, step])", []signature.Reading{rd(req("start"), req("stop"), opt("step", 1))}},
		{"(a, ...rest)", []signature.Reading{rdRest("rest", req("a"))}},
		{"(a[, b, c])", []signature.Reading{rd(req("a"), opt("b", 1), opt("c", 1))}},
		{"(a[, b[, c]])", []signature.Reading{rd(req("a"), opt("b", 1), opt("c", 2))}},
		{"([start[, delete_count]])", []signature.Reading{rd(opt("start", 1), opt("delete_count", 2))}},
		{"([a, b[, c[, d]]])", []signature.Reading{rd(opt("a", 1), opt("b", 1), opt("c", 2), opt("d", 3))}},
		{"() | (start, stop[, step])", []signature.Reading{rd(), rd(req("start"), req("stop"), opt("step", 1))}},
		{"(a) | (a, b, c, ...rest)", []signature.Reading{rd(req("a")), rdRest("rest", req("a"), req("b"), req("c"))}},
		// a name is a script identifier: upper case, Unicode letters, digits after the first symbol
		{"(A)", []signature.Reading{rd(req("A"))}},
		{"(aB, Width[, fillChar])", []signature.Reading{rd(req("aB"), req("Width"), opt("fillChar", 1))}},
		{"(ширина, β, 名前)", []signature.Reading{rd(req("ширина"), req("β"), req("名前"))}},
		{"(x1, a2b3, _9, x٣)", []signature.Reading{rd(req("x1"), req("a2b3"), req("_9"), req("x٣"))}},
		{"(First, ...Rest)", []signature.Reading{rdRest("Rest", req("First"))}},
		{"(...ціна)", []signature.Reading{rdRest("ціна")}},
		// the blank repeats
		{"(_, _)", []signature.Reading{rd(req("_"), req("_"))}},
		{"(a, _[, _])", []signature.Reading{rd(req("a"), req("_"), opt("_", 1))}},
		{"(_, ..._)", []signature.Reading{rdRest("_", req("_"))}},
		// a script function's header: marked optional parameters, each at a depth of its own; types and defaults
		// read as written
		{"(a, ?b)", []signature.Reading{rd(req("a"), soft("b", 1))}},
		{"(a, ?b, c = a * 2)", []signature.Reading{rd(req("a"), soft("b", 1), dflt("c", "a * 2", 2))}},
		{"(?a = 1, ...rest)", []signature.Reading{rdRest("rest", signature.Param{Name: "a", Optional: 1, Marked: true, Soft: true, Default: "1"})}},
		{"(any a, any ?b, any ...r)", []signature.Reading{{Rest: "r", RestType: "any", Params: []signature.Param{
			{Name: "a", Type: "any"}, {Name: "b", Type: "any", Optional: 1, Marked: true, Soft: true}}}}},
		{"(int | fs.file x)", []signature.Reading{rd(signature.Param{Name: "x", Type: "int | fs.file"})}},
		{`(xs = [1, 2], s = "a, b)", r = ')', t = ` + "`x)`" + `, f = func(x) { return {a: x} })`, []signature.Reading{rd(
			dflt("xs", "[1, 2]", 1), dflt("s", `"a, b)"`, 2), dflt("r", `')'`, 3), dflt("t", "`x)`", 4),
			dflt("f", "func(x) { return {a: x} }", 5))}},
		{`(s = "q\"), ")`, []signature.Reading{rd(dflt("s", `"q\"), "`, 1))}},
		{"(?a[, b])", []signature.Reading{rd(soft("a", 1), opt("b", 2))}},
		// a native declaration's group: typed parameters, read as written
		{"([any default])", []signature.Reading{rd(signature.Param{Name: "default", Type: "any", Optional: 1})}},
		{"(any key[, any default])", []signature.Reading{rd(signature.Param{Name: "key", Type: "any"},
			signature.Param{Name: "default", Type: "any", Optional: 1})}},
		// a group's parameter may take undefined too ("[, T ?name]"): still the group's, not marked
		{"(any x[, int ?default])", []signature.Reading{rd(signature.Param{Name: "x", Type: "any"},
			signature.Param{Name: "default", Type: "int", Optional: 1, Soft: true})}},
		{"(a[, ?b])", []signature.Reading{rd(req("a"), signature.Param{Name: "b", Optional: 1, Soft: true})}},
		{"([string | runes | bytes spec])", []signature.Reading{rd(signature.Param{Name: "spec", Type: "string | runes | bytes", Optional: 1})}},
		{"(int n[, string | rune fill[, fs.file f]])", []signature.Reading{rd(signature.Param{Name: "n", Type: "int"},
			signature.Param{Name: "fill", Type: "string | rune", Optional: 1}, signature.Param{Name: "f", Type: "fs.file", Optional: 2})}},
		{"(int n, string | rune fill = ' ')", []signature.Reading{rd(signature.Param{Name: "n", Type: "int"},
			signature.Param{Name: "fill", Type: "string | rune", Optional: 1, Marked: true, Default: "' '"})}},
		// several headers: readings joined by " | ", a type union inside a reading
		{"() | (int stop) | (int start, int stop, int step = 1)", []signature.Reading{rd(),
			rd(signature.Param{Name: "stop", Type: "int"}),
			rd(signature.Param{Name: "start", Type: "int"}, signature.Param{Name: "stop", Type: "int"},
				signature.Param{Name: "step", Type: "int", Optional: 1, Marked: true, Default: "1"})}},
		{"(int | float x) | (int | float x, int | float y)", []signature.Reading{
			rd(signature.Param{Name: "x", Type: "int | float"}),
			rd(signature.Param{Name: "x", Type: "int | float"}, signature.Param{Name: "y", Type: "int | float"})}},
	}
	for _, tc := range cases {
		s, err := signature.Parse(tc.template)
		require.NoError(t, err, tc.template)
		require.Equal(t, tc.template, s.Template, tc.template)
		require.True(t, reflect.DeepEqual(tc.readings, s.Readings), "%s: readings %+v", tc.template, s.Readings)
		for _, r := range s.Readings {
			require.True(t, r.Params != nil, "%s: Params must never be nil", tc.template)
		}
	}
}

func TestReadingCounts(t *testing.T) {
	cases := []struct {
		template string
		counts   []int
		restFrom int
		hasRest  bool
	}{
		{"()", []int{0}, 0, false},
		{"(x)", []int{1}, 0, false},
		{"(width, fill)", []int{2}, 0, false},
		{"([sep])", []int{0, 1}, 0, false},
		{"(width[, fill])", []int{1, 2}, 0, false},
		{"(start, stop[, step])", []int{2, 3}, 0, false},
		{"(a[, b, c])", []int{1, 3}, 0, false},
		{"(a[, b[, c]])", []int{1, 2, 3}, 0, false},
		{"([a[, b]])", []int{0, 1, 2}, 0, false},
		{"([a, b[, c]])", []int{0, 2, 3}, 0, false},
		{"(...args)", nil, 0, true},
		{"(first, ...rest)", nil, 1, true},
		{"(a, b, c, ...rest)", nil, 3, true},
		{"(a, ?b, c = 1)", []int{1, 2, 3}, 0, false},
		{"(?a)", []int{0, 1}, 0, false},
		{"(a, ?b, ...rest)", nil, 1, true},
	}
	for _, tc := range cases {
		s, err := signature.Parse(tc.template)
		require.NoError(t, err, tc.template)
		require.Equal(t, 1, len(s.Readings), tc.template)
		counts, restFrom, hasRest := s.Readings[0].Counts()
		require.True(t, slices.Equal(tc.counts, counts), "%s: counts %v", tc.template, counts)
		require.Equal(t, tc.restFrom, restFrom, tc.template)
		require.Equal(t, tc.hasRest, hasRest, tc.template)
	}
}

func TestShapeAcceptsAndMax(t *testing.T) {
	const limit = 12
	open := func(from int) []int { // every count from `from` up to the probe limit
		var out []int
		for k := from; k <= limit; k++ {
			out = append(out, k)
		}
		return out
	}

	cases := []struct {
		template string
		arity    int
		variadic bool
		accepts  []int // within 0..limit
		max      int
		open     bool
	}{
		{"()", 0, false, []int{0}, 0, false},
		{"(x)", 1, false, []int{1}, 1, false},
		{"(width, fill)", 2, false, []int{2}, 2, false},
		{"([sep])", 0, true, []int{0, 1}, 1, false},
		{"(width[, fill])", 1, true, []int{1, 2}, 2, false},
		{"(start, stop[, step])", 2, true, []int{2, 3}, 3, false},
		{"(a[, b, c])", 1, true, []int{1, 3}, 3, false},
		{"(a[, b[, c]])", 1, true, []int{1, 2, 3}, 3, false},
		{"([a[, b]])", 0, true, []int{0, 1, 2}, 2, false},
		{"(...parts)", 0, true, open(0), 0, true},
		{"(first, ...rest)", 1, true, open(1), 1, true},
		{"() | (components) | (start, stop[, step])", 0, true, []int{0, 1, 2, 3}, 3, false},
		{"(text) | (bands, min, max)", 1, true, []int{1, 3}, 3, false},
		{"(a) | (a, b, c, ...rest)", 1, true, append([]int{1}, open(3)...), 3, true},
		{"(x_1, _y)", 2, false, []int{2}, 2, false},
		{"(a, a_[, b]) | (b)", 1, true, []int{1, 2, 3}, 3, false},
		{"(a) | (a, b)", 1, true, []int{1, 2}, 2, false},
		{"(x, i = 0)", 1, true, []int{1, 2}, 2, false},
		{"(a, ?b = 2, ...r)", 1, true, open(1), 1, true},
		{"([any default])", 0, true, []int{0, 1}, 1, false},
		{"(any key[, any default])", 1, true, []int{1, 2}, 2, false},
		{"(int n, string | rune fill = ' ')", 1, true, []int{1, 2}, 2, false},
		{"() | (int stop) | (int start, int stop, int step = 1)", 0, true, []int{0, 1, 2, 3}, 3, false},
	}
	for _, tc := range cases {
		s, err := signature.Parse(tc.template)
		require.NoError(t, err, tc.template)
		require.Equal(t, tc.arity, s.Arity, tc.template)
		require.Equal(t, tc.variadic, s.Variadic, tc.template)
		require.False(t, s.Accepts(-1), tc.template)
		var got []int
		for k := 0; k <= limit; k++ {
			if s.Accepts(k) {
				got = append(got, k)
			}
		}
		require.True(t, slices.Equal(tc.accepts, got), "%s: accepts %v", tc.template, got)
		n, open := s.Max()
		require.Equal(t, tc.max, n, tc.template)
		require.Equal(t, tc.open, open, tc.template)
		// Max is consistent with Accepts: max is accepted, and above it only an open set accepts
		require.True(t, s.Accepts(n), tc.template)
		require.Equal(t, open, s.Accepts(n+1), tc.template)
	}

	accepts := func(template string, k int) bool {
		s, err := signature.Parse(template)
		require.NoError(t, err, template)
		return s.Accepts(k)
	}
	require.True(t, accepts("(...parts)", 1000))
	require.True(t, accepts("(first, ...rest)", 1000))
	require.False(t, accepts("(a[, b[, c]])", 1000))
}

func TestParseErrors(t *testing.T) {
	cases := []struct {
		name     string
		template string
		problem  string // a fragment the error must carry
	}{
		{"empty template", "", "empty template"},
		{"no parentheses", "a, b", "parenthesised"},
		{"no closing parenthesis", "(a", "expected `)`"},
		{"no opening parenthesis", "a)", "parenthesised"},
		{"comma without space", "(a,b)", "separated by `, `"},
		{"space inside parentheses", "( a )", "parameter name"},
		{"trailing space", "(a )", "expected `)`"},
		{"space before comma", "(a ,b)", "expected `)`"},
		{"two spaces after comma", "(a,  b)", "parameter name"},
		{"pipe without space after", "(a) |(b)", "` | `"},
		{"pipe without space before", "(a)| (b)", "` | `"},
		{"pipe without spaces", "(a)|(b)", "` | `"},
		{"trailing pipe", "(a) | ", "parenthesised"},
		{"name starts with a digit", "(1a)", "parameter name"},
		{"name starts with a Unicode digit", "(٣a)", `expected a parameter name (a letter or ` + "`_`" + `, then letters, digits, ` + "`_`" + `), found "٣"`},
		{"name starts with a symbol", "(€)", `found "€"`},
		{"name holds a symbol", "(a€)", "expected `)`"},
		{"rest name starts with a digit", "(a, ...1r)", "parameter name"},
		{"hyphen in name", "(a-b)", "invalid parameter name"},
		{"trailing comma", "(a, )", "parameter name"},
		{"trailing comma, no space", "(a,)", "separated by `, `"},
		{"leading comma", "(, a)", "parameter name"},
		{"empty optional group", "([])", "empty optional group"},
		{"empty continued group", "(a[, ])", "empty optional group"},
		{"group without continuation", "(a[b])", "`[, `"},
		{"group at start with leading comma", "([, a])", "no leading `, `"},
		{"group after a comma", "(a, [b])", "parameter name"},
		{"group nested at group start", "([[a]])", "must begin with a parameter"},
		{"item after a group", "(a[, b], c)", "last thing in its list"},
		{"item after a start group", "([a], b)", "last thing in its list"},
		{"item after a nested group", "(a[, b[, c], d])", "last thing in its list"},
		{"rest not last", "(...a, b)", "rest must be the last"},
		{"rest before a group", "(...a[, b])", "rest must be the last"},
		{"rest inside a group", "(a[, ...b])", "inside an optional group"},
		{"rest without a name", "(...)", "parameter name"},
		{"duplicate name", "(a, a)", "duplicate parameter name"},
		{"duplicate name in group", "(a[, a])", "duplicate parameter name"},
		{"duplicate rest name", "(a, ...a)", "duplicate parameter name"},
		{"duplicate upper-case name", "(Rest, ...Rest)", `duplicate parameter name "Rest"`},
		{"duplicate Unicode name", "(β[, β])", `duplicate parameter name "β"`},
		{"duplicate name beside blanks", "(_a, _, _, _a)", `duplicate parameter name "_a"`},
		{"duplicate reading", "(a) | (a)", "redundant reading (a): every count it accepts is accepted by another reading at offset 0"},
		{"duplicate reading, not adjacent", "(a) | () | (a)", "redundant reading (a): every count it accepts is accepted by another reading at offset 0"},
		{"same count, other names", "(a) | (b)", "redundant reading (a)"},
		{"same count, swapped names", "(a, b) | (b, a)", "redundant reading (a, b)"},
		{"two rests from the same start", "(...a) | (...b)", "redundant reading (...a)"},
		{"fixed count under a rest", "(a, b, c) | (...rest)", "redundant reading (a, b, c)"},
		{"fixed count under a later rest", "(...rest) | (a, b, c)", "redundant reading (a, b, c): every count it accepts is accepted by another reading at offset 12"},
		{"count under a rest of the same start", "(x) | (x, ...rest)", "redundant reading (x)"},
		{"empty reading under an optional group", "([a]) | ()", "redundant reading ()"},
		{"optional group spelled out", "(a[, b]) | (a, b)", "redundant reading (a, b)"},
		{"fixed count under a lower rest", "(a, ...r) | (a, b)", "redundant reading (a, b)"},
		{"unclosed group", "(a[, b)", "unbalanced `[`"},
		{"unclosed group at end", "(a[, b", "unbalanced `[`"},
		{"extra closing bracket", "(a])", "expected `)`"},
		{"extra closing bracket after group", "(a[, b]])", "expected `)`"},
		{"extra closing parenthesis", "(a))", "` | `"},
		{"reading not parenthesised", "(a) | b", "parenthesised"},
		{"bare names", "a", "parenthesised"},
		{"required after a marked one", "(?a, b)", "a required parameter cannot follow an optional one"},
		{"required after a default", "(a = 1, b)", "a required parameter cannot follow an optional one"},
		{"rest with a default", "(...a = 1)", "a rest takes no default"},
		{"soft rest", "(...?a)", "parameter name"},
		{"default inside a group", "(a[, int b = 1])", "a parameter with a default cannot sit inside an optional group"},
		{"untyped default inside a group", "([b = 1])", "a parameter with a default cannot sit inside an optional group"},
		{"typed rest inside a group", "(a[, int ...b])", "inside an optional group"},
		{"union alone in a group", "([a | b])", "a parameter after its type"},
		{"empty default", "(a = )", "a default value"},
		{"default to the end", "(a = (1)", "runs to the end"},
		{"unbalanced default", "(a = [1))", "unbalanced `)`"},
		{"unterminated quote", "(a = 'x)", "unterminated"},
		{"dotted name alone", "(a.b)", "a parameter after its type"},
		{"union alone", "(a | b)", "a parameter after its type"},
		{"equals without spaces", "(a=1)", "expected `)`"},
	}
	for _, tc := range cases {
		_, err := signature.Parse(tc.template)
		require.Error(t, err, tc.name)
		msg := err.Error()
		require.True(t, strings.Contains(msg, tc.problem), tc.name+": "+msg)
		require.True(t, strings.Contains(msg, `"`+tc.template+`"`), tc.name+": the error names the template: "+msg)
	}
	// a byte that is not UTF-8 ends a name like any other symbol a name cannot hold
	_, err := signature.Parse("(a\xffb)")
	require.Error(t, err)
	require.True(t, strings.Contains(err.Error(), `expected `+"`)`"+`, found "\xff" at offset 2`), err.Error())
}

// multiForm holds every distinct multi-form template ("... ) | ( ...") declared in the repository's sources, with
// the readings it must parse to. TestMultiFormTemplates walks the sources both ways: a declared template missing
// here fails, and so does a row no declaration uses any more.
var multiForm = map[string][]signature.Reading{
	"(int start = 0) | (int start, int delete_count, any ...items)": {
		rd(signature.Param{Name: "start", Type: "int", Optional: 1, Marked: true, Default: "0"}),
		{Rest: "items", RestType: "any", Params: []signature.Param{{Name: "start", Type: "int"}, {Name: "delete_count", Type: "int"}}},
	},
	"(int start = 0) | (int start, int delete_count, string | rune ...items)": {
		rd(signature.Param{Name: "start", Type: "int", Optional: 1, Marked: true, Default: "0"}),
		{Rest: "items", RestType: "string | rune", Params: []signature.Param{{Name: "start", Type: "int"}, {Name: "delete_count", Type: "int"}}},
	},
	"(int start = 0) | (int start, int delete_count, runes | rune ...items)": {
		rd(signature.Param{Name: "start", Type: "int", Optional: 1, Marked: true, Default: "0"}),
		{Rest: "items", RestType: "runes | rune", Params: []signature.Param{{Name: "start", Type: "int"}, {Name: "delete_count", Type: "int"}}},
	},
	"(int start = 0) | (int start, int delete_count, bytes | byte ...items)": {
		rd(signature.Param{Name: "start", Type: "int", Optional: 1, Marked: true, Default: "0"}),
		{Rest: "items", RestType: "bytes | byte", Params: []signature.Param{{Name: "start", Type: "int"}, {Name: "delete_count", Type: "int"}}},
	},
	"() | (range | dict | record x) | (int start, int stop, int step = 1)": {
		rd(), rd(signature.Param{Name: "x", Type: "range | dict | record"}),
		rd(signature.Param{Name: "start", Type: "int"}, signature.Param{Name: "stop", Type: "int"},
			signature.Param{Name: "step", Type: "int", Optional: 1, Marked: true, Default: "1"}),
	},
	"(any x) | (string template, array | dict | record args)": {
		rd(signature.Param{Name: "x", Type: "any"}),
		rd(signature.Param{Name: "template", Type: "string"}, signature.Param{Name: "args", Type: "array | dict | record"}),
	},
	"([any x]) | (string text, string layout)": {
		rd(signature.Param{Name: "x", Type: "any", Optional: 1}),
		rd(signature.Param{Name: "text", Type: "string"}, signature.Param{Name: "layout", Type: "string"}),
	},
	"(decimal amount, date on, int scale, string mode) | (decimal amount, date on, decimal fallback, int scale, string mode)": {
		rd(typed("amount", "decimal"), typed("on", "date"), typed("scale", "int"), typed("mode", "string")),
		rd(typed("amount", "decimal"), typed("on", "date"), typed("fallback", "decimal"), typed("scale", "int"), typed("mode", "string")),
	},
	"(int n, decimal pmt, decimal pv, decimal fv, string timing, int scale, string mode) | (int n, decimal pmt, decimal pv, decimal fv, string timing, record | dict solver, int scale, string mode)": {
		rd(typed("n", "int"), typed("pmt", "decimal"), typed("pv", "decimal"), typed("fv", "decimal"), typed("timing", "string"), typed("scale", "int"), typed("mode", "string")),
		rd(typed("n", "int"), typed("pmt", "decimal"), typed("pv", "decimal"), typed("fv", "decimal"), typed("timing", "string"), typed("solver", "record | dict"), typed("scale", "int"), typed("mode", "string")),
	},
	"(array cf, int scale, string mode) | (array cf, record | dict solver, int scale, string mode)": {
		rd(typed("cf", "array"), typed("scale", "int"), typed("mode", "string")),
		rd(typed("cf", "array"), typed("solver", "record | dict"), typed("scale", "int"), typed("mode", "string")),
	},
	"() | (int n1, int d1[, int n2, int d2])": {
		rd(), rd(typed("n1", "int"), typed("d1", "int"), signature.Param{Name: "n2", Type: "int", Optional: 1}, signature.Param{Name: "d2", Type: "int", Optional: 1}),
	},
	"(array flows, string convention, int scale, string mode) | (array flows, string convention, record | dict solver, int scale, string mode)": {
		rd(typed("flows", "array"), typed("convention", "string"), typed("scale", "int"), typed("mode", "string")),
		rd(typed("flows", "array"), typed("convention", "string"), typed("solver", "record | dict"), typed("scale", "int"), typed("mode", "string")),
	},
	"() | (string text) | (array bands, decimal min, decimal max)": {
		rd(), rd(typed("text", "string")), rd(typed("bands", "array"), typed("min", "decimal"), typed("max", "decimal")),
	},
	"(function f, int scale, string mode) | (function f, record | dict solver, int scale, string mode)": {
		rd(typed("f", "function"), typed("scale", "int"), typed("mode", "string")),
		rd(typed("f", "function"), typed("solver", "record | dict"), typed("scale", "int"), typed("mode", "string")),
	},
	"() | (int hi) | (int lo, int hi)": {
		rd(), rd(typed("hi", "int")), rd(typed("lo", "int"), typed("hi", "int")),
	},
	"() | (float hi) | (float lo, float hi)": {
		rd(), rd(typed("hi", "float")), rd(typed("lo", "float"), typed("hi", "float")),
	},
	"(string | runes | bytes | array | range xs) | (any a, any b, any ...rest)": {
		rd(signature.Param{Name: "xs", Type: "string | runes | bytes | array | range"}),
		{Rest: "rest", RestType: "any", Params: []signature.Param{{Name: "a", Type: "any"}, {Name: "b", Type: "any"}}},
	},
}

// declaredTemplate extracts the template of a //kavun:member, //kavun:builtin or //kavun:fn directive in the form
// `<template> -> <result>`; declaredHeader the declaration of one in the form `func(…)[ | func(…)…] <result>`, whose
// template is its parameter lists joined by " | " (headerTemplate).
var (
	declaredTemplate = regexp.MustCompile(`^//kavun:(?:member|builtin|fn) .*? (?:pure|impure) (\(.*\)) -> `)
	declaredHeader   = regexp.MustCompile(`^//kavun:(?:member|builtin|fn) .*? (?:pure|impure) func(\(.*\)) `)
)

// headerTemplate answers the template of a declaration's headers, "(a) | func(b, c)" with its leading "func" cut:
// "(a) | (b, c)".
func headerTemplate(headers string) string {
	return strings.ReplaceAll(headers, ") | func(", ") | (")
}

// declaredMultiForm answers every multi-form template declared under core, vm and stdlib, one entry per directive.
func declaredMultiForm(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, dir := range []string{"../core", "../vm", "../stdlib"} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer f.Close()
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				if m := declaredTemplate.FindStringSubmatch(sc.Text()); m != nil && strings.Contains(m[1], ") | (") {
					out = append(out, m[1])
				}
				if m := declaredHeader.FindStringSubmatch(sc.Text()); m != nil && strings.Contains(m[1], ") | func(") {
					out = append(out, headerTemplate(m[1]))
				}
			}
			return sc.Err()
		})
		require.NoError(t, err, dir)
	}
	return out
}

func TestMultiFormTemplates(t *testing.T) {
	declared := declaredMultiForm(t)
	require.True(t, len(declared) >= 20, "multi-form declarations found: %d", len(declared))
	for _, tmpl := range declared {
		_, ok := multiForm[tmpl]
		require.True(t, ok, "declared multi-form template missing from the table: %s", tmpl)
	}
	for tmpl := range multiForm {
		require.True(t, slices.Contains(declared, tmpl), "table row no declaration uses: %s", tmpl)
	}

	for tmpl, want := range multiForm {
		s, err := signature.Parse(tmpl)
		require.NoError(t, err, tmpl)
		require.True(t, reflect.DeepEqual(want, s.Readings), "%s: readings %+v", tmpl, s.Readings)

		// the union of the readings' own counts is exactly what the Shape accepts
		for k := 0; k <= 10; k++ {
			union := false
			for _, r := range s.Readings {
				counts, restFrom, hasRest := r.Counts()
				if slices.Contains(counts, k) || (hasRest && k >= restFrom) {
					union = true
				}
			}
			require.Equal(t, union, s.Accepts(k), "%s: count %d", tmpl, k)
		}
	}
}

// TestNameRuleMatchesScanner pins the grammar's name rule to the scanner's identifier rule (parser/scanner.go
// isLetter/isDigit, the source of truth, which the signature package duplicates rather than import the parser):
// for every rune below U+3000 and a sample above it, r starts a template name exactly when the scanner reads r+"x"
// as one identifier, and continues one exactly when it reads "x"+r+"x" as one.
func TestNameRuleMatchesScanner(t *testing.T) {
	scansAsIdent := func(src string) bool {
		fset := ast.NewFileSet()
		file := fset.AddFile("probe", -1, len(src))
		s := parser.NewScanner(file, []byte(src), func(ast.SourceFilePos, string) {}, 0)
		tok, lit, _ := s.Scan()
		return tok == token.Token(tokens.Ident) && lit == src
	}
	parses := func(template string) bool {
		_, err := signature.Parse(template)
		return err == nil
	}

	var runes []rune
	for r := rune(1); r < 0x3000; r++ {
		runes = append(runes, r)
	}
	runes = append(runes, '名', 'ㄱ', '가', '０', '１', 'Ａ', '𝟘', '𝐀', '😀', 0x200D, 0x10FFFF)

	for _, r := range runes {
		if !utf8.ValidRune(r) {
			continue
		}
		c := string(r)
		if r != '?' { // "(?x)" is the optional parameter x
			require.Equal(t, scansAsIdent(c+"x"), parses("("+c+"x)"), "%U starts a name", r)
		}
		if r == ' ' {
			continue // "(x x)" is the parameter x typed x
		}
		require.Equal(t, scansAsIdent("x"+c+"x"), parses("(x"+c+"x)"), "%U continues a name", r)
	}
}
