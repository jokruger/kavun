package kavungen

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	kparser "github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/reference"
	"github.com/jokruger/kavun/signature"
)

// The header form of a function-declaring directive: the declaration is a script function's header,
//
//	//kavun:member pad_start pure func(int n, string | rune fill = ' ') string
//	//kavun:builtin range slot=3 pure func() | func(int stop) | func(int start, int stop, int step = 1) range
//
// parsed by the compiler's parser (parser.ParseFuncHeader), with two notations a native declaration has and a script
// function has not: several headers joined by " | " (the argument count chooses one; the result is written once,
// after the last), and the optional group "[, T name]" (with and without these parameters: the body knows whether
// they were written). The parser reads neither, so each header is given to it once per form its groups stand for —
// "func(any key[, any default]) any" as "func(any key) any" and "func(any key, any default) any" — rebuilt from the
// template's readings (signature.Parse), which reads both. The template is the parameter lists as written, joined by
// " | ": "(int n, string | rune fill = ' ')", the callable's template in count errors and in the reference.

// headerKeyword starts a declaration in the header form.
const headerKeyword = "func"

// isHeaderForm reports whether a function-declaring directive's declaration is in the header form.
func isHeaderForm(decl string) bool {
	return strings.HasPrefix(decl, headerKeyword+"(")
}

// conversionHeader is the declaration of a conversion member (member.IsConversion) T in the header form: it answers
// exactly a T, and its trailing default — answered when the receiver does not convert — is a T or undefined:
// `func([int ?default]) int ?value`.
func conversionHeader(t string) string {
	return "func([" + t + " ?default]) " + t + " ?value"
}

// isConversionDecl reports whether a member directive is declared as a conversion member (member.IsConversion) must
// be: pure, conversionHeader(T) in the header form — T the member's own name —, or `([default]) -> …` in the other.
func isConversionDecl(d Directive) bool {
	if !d.Pure {
		return false
	}
	if !d.Header {
		return d.Template == conversionTemplate
	}
	return d.Template == "(["+d.Name+" ?default])" && len(d.Results) == 1 && d.Results[0] == reference.Result{Name: "value", Type: d.Name, Soft: true}
}

// setHeader fills the template, signature, result and results of a directive declared in the header form; decl is
// the declaration as written. It refuses what a native declaration may not write: an untyped parameter, a name
// that is not lowercase ASCII snake_case or repeats, `undefined` but as a whole result, `any` combined with other
// types, a named result with a value, a missing result, a result spelled otherwise than the parser renders it — and
// what the compiler refuses in a script function's header: a named result repeated or named like a parameter, a
// default reading a parameter at or after its own or a named result. Type names are checked once the run's types are known
// (checkTypeNames).
func (d *Directive) setHeader(decl string) error {
	fail := func(format string, args ...any) error {
		return fmt.Errorf("malformed directive: //kavun:%s %s %q: %s", d.Kind, d.Name, decl, fmt.Sprintf(format, args...))
	}
	lists, results, err := splitHeaders(decl)
	if err != nil {
		return fail("%v", err)
	}
	tmpl := strings.Join(lists, " | ")
	sig, err := signature.Parse(tmpl)
	if err != nil {
		return err
	}

	var forms []*expression.FunctionType // every form of every reading, a reading's fullest last
	var full []*expression.FunctionType  // the fullest form of each reading
	for _, r := range sig.Readings {
		texts := readingForms(r)
		for i, text := range texts {
			ft, err := kparser.ParseFuncHeader(headerKeyword + text + " " + results)
			if err != nil {
				return fail("header %q: %s", headerKeyword+text+" "+results, parseMessage(err))
			}
			forms = append(forms, ft)
			if i == len(texts)-1 {
				full = append(full, ft)
			}
		}
	}
	if err := checkSameReadings(sig, full); err != nil {
		return fail("%v", err)
	}
	if err := checkCounts(sig, forms); err != nil {
		return fail("%v", err)
	}

	var typeNames []string
	for i, ft := range full {
		seen := map[string]bool{}
		for j, id := range ft.Params.List {
			prm := ft.Params.Param(j)
			if !namePattern.MatchString(id.Name) {
				return fail("parameter name %q is not lowercase ASCII snake_case ([a-z_][a-z0-9_]*), which every native parameter name is", id.Name)
			}
			if seen[id.Name] {
				return fail("parameter name %q repeats in header %d, and a native declaration names each parameter once", id.Name, i+1)
			}
			seen[id.Name] = true
			if prm.Type == nil {
				return fail("parameter %q has no type: a native parameter declares one (`any %s` for any value)", id.Name, id.Name)
			}
			if err := checkTypeExpr(prm.Type, false); err != nil {
				return fail("parameter %q: %v", id.Name, err)
			}
			typeNames = appendTypeNames(typeNames, prm.Type)
		}
	}

	res := full[0].Results
	if len(res) == 0 {
		return fail("no result: a native declares what it answers after the header (`undefined` when it answers no value)")
	}
	out := make([]reference.Result, 0, len(res))
	rendered := make([]string, 0, len(res))
	resultNames := map[string]bool{}
	for _, r := range res {
		name := ""
		if r.Name != nil {
			name = r.Name.Name
			switch {
			case name == "_":
				return fail("named result cannot be '_'")
			case !namePattern.MatchString(name):
				return fail("result name %q is not lowercase ASCII snake_case ([a-z_][a-z0-9_]*)", name)
			case r.Value != nil:
				return fail("result %q has a value: a native's named result takes none (the name documents a part of what it answers): write %s", name, strings.TrimSuffix(r.String(), " = "+r.Value.String()))
			case resultNames[name]:
				return fail("named result %q declared twice", name)
			case slices.ContainsFunc(full, func(ft *expression.FunctionType) bool {
				return slices.ContainsFunc(ft.Params.List, func(id *expression.Identifier) bool { return id.Name == name })
			}):
				return fail("named result %q conflicts with parameter name", name)
			}
			resultNames[name] = true
		}
		rendered = append(rendered, r.String())
		if err := checkTypeExpr(r.Type, len(res) == 1 && r.Name == nil); err != nil {
			return fail("result: %v", err)
		}
		typeNames = appendTypeNames(typeNames, r.Type)
		out = append(out, reference.Result{Name: name, Type: r.Type.String(), Soft: r.Soft})
	}
	if want := strings.Join(rendered, ", "); results != want {
		return fail("the parser reads the result %s as %s: write it in that spelling", results, want)
	}
	for _, ft := range full {
		if err := checkDefaultReads(ft, resultNames); err != nil {
			return fail("%v", err)
		}
	}

	d.Header = true
	d.Template, d.Sig = tmpl, sig
	d.Result, d.Results = results, out
	d.TypeNames = typeNames
	return nil
}

// splitHeaders splits a declaration in the header form into the parameter list of each header, verbatim with its
// parentheses, and the result declaration written after the last one.
func splitHeaders(decl string) (lists []string, results string, err error) {
	rest := decl
	for {
		if !isHeaderForm(rest) {
			return nil, "", fmt.Errorf("a header starts with `func(`, then the parameter list")
		}
		end, err := closingParen(rest, len(headerKeyword))
		if err != nil {
			return nil, "", err
		}
		lists = append(lists, rest[len(headerKeyword):end+1])
		rest = rest[end+1:]
		if after, ok := strings.CutPrefix(rest, " | "+headerKeyword+"("); ok {
			rest = headerKeyword + "(" + after
			continue
		}
		break
	}
	results = strings.TrimPrefix(rest, " ")
	switch {
	case strings.HasPrefix(strings.TrimSpace(rest), "|"):
		return nil, "", fmt.Errorf("headers are joined by ` | func(`: %q", ")"+rest)
	case strings.TrimSpace(results) == "":
		return nil, "", fmt.Errorf("no result: a native declares what it answers after the header (`undefined` when it answers no value)")
	case rest != " "+strings.TrimSpace(results):
		return nil, "", fmt.Errorf("the result follows the last header after one space: %q", ")"+rest)
	case strings.Contains(results, headerKeyword+"("):
		return nil, "", fmt.Errorf("the result is written once, after the last header: `func(…) | func(…) result`")
	}
	return lists, results, nil
}

// closingParen answers the offset of the ")" closing the "(" at offset open of s: brackets of every kind nest, and
// a quoted literal ('…', "…", `…`) is skipped whole, a backslash escaping the byte after it but in a raw "`".
func closingParen(s string, open int) (int, error) {
	var stack []byte
	for i := open; i < len(s); i++ {
		switch c := s[i]; c {
		case '(':
			stack = append(stack, ')')
		case '[':
			stack = append(stack, ']')
		case '{':
			stack = append(stack, '}')
		case ')', ']', '}':
			if len(stack) == 0 || stack[len(stack)-1] != c {
				return 0, fmt.Errorf("unbalanced `%c` at offset %d", c, i)
			}
			stack = stack[:len(stack)-1]
			if len(stack) == 0 {
				return i, nil
			}
		case '"', '\'', '`':
			j := i + 1
			for ; j < len(s) && s[j] != c; j++ {
				if s[j] == '\\' && c != '`' {
					j++
				}
			}
			if j >= len(s) {
				return 0, fmt.Errorf("unterminated `%c` at offset %d", c, i)
			}
			i = j
		}
	}
	return 0, fmt.Errorf("unbalanced `(` at offset %d", open)
}

// readingForms answers the parameter lists a template reading stands for, parenthesised, the fullest last: one per
// depth of its optional groups ("(any key[, any default])" is "(any key)" and "(any key, any default)"); a reading
// without a group is itself. Marked parameters ("?name", "name = default") and the rest are in every form: they are
// the parser's own.
func readingForms(r signature.Reading) []string {
	var depths []int // the optional-group depths, ascending
	for _, prm := range r.Params {
		if prm.Optional > 0 && !prm.Marked && !slices.Contains(depths, prm.Optional) {
			depths = append(depths, prm.Optional)
		}
	}
	slices.Sort(depths)
	cuts := append([]int{0}, depths...)
	forms := make([]string, 0, len(cuts))
	for _, cut := range cuts {
		var items []string
		for _, prm := range r.Params {
			if prm.Optional == 0 || prm.Marked || prm.Optional <= cut {
				items = append(items, paramText(prm.Type, prm.Soft, prm.Name, prm.Default, false))
			}
		}
		if r.Rest != "" {
			items = append(items, paramText(r.RestType, false, r.Rest, "", true))
		}
		forms = append(forms, "("+strings.Join(items, ", ")+")")
	}
	return forms
}

// paramText renders one parameter as a header writes it: `int n`, `?x`, `string | rune fill = ' '`, `any ...xs`.
func paramText(typ string, soft bool, name, dflt string, rest bool) string {
	var b strings.Builder
	if typ != "" {
		b.WriteString(typ + " ")
	}
	if rest {
		b.WriteString("...")
	}
	if soft {
		b.WriteString("?")
	}
	b.WriteString(name)
	if dflt != "" {
		b.WriteString(" = " + dflt)
	}
	return b.String()
}

// checkSameReadings holds the template's readings to the parser's: the fullest form of each reading, as the parser
// reads it (names, types, '?', default text, the rest), must be the reading as the template grammar reads it — a
// default the parser reads in another spelling is written in the parser's.
func checkSameReadings(sig signature.Shape, full []*expression.FunctionType) error {
	for i, r := range sig.Readings {
		ft := full[i]
		var want, got []string
		for _, prm := range r.Params {
			want = append(want, paramText(prm.Type, prm.Soft, prm.Name, prm.Default, false))
		}
		if r.Rest != "" {
			want = append(want, paramText(r.RestType, false, r.Rest, "", true))
		}
		for j, id := range ft.Params.List {
			prm := ft.Params.Param(j)
			got = append(got, paramText(prm.Type.String(), prm.Soft, id.Name, prm.DefaultText, ft.Params.VarArgs && j == len(ft.Params.List)-1))
		}
		if !slices.Equal(want, got) {
			return fmt.Errorf("the parser reads (%s) as (%s): write it in that spelling", strings.Join(want, ", "), strings.Join(got, ", "))
		}
	}
	return nil
}

// checkDefaultReads refuses a default that reads a parameter at or after its own, or a named result — what the
// compiler refuses in a script function's header (a default runs before the parameters after it are set, and a
// named result is set only when the body runs). The default's identifiers are read from its tokens: a name after
// "." (a selector) or before ":" (a record key) names no variable. Whether a default is a valid value of its
// parameter's type is the default probe's to hold (kavun_test.go), not the generator's.
func checkDefaultReads(ft *expression.FunctionType, results map[string]bool) error {
	const rule = "a default may read only the parameters before it"
	for j := range ft.Params.List {
		prm := ft.Params.Param(j)
		if prm.Default == nil {
			continue
		}
		for _, name := range defaultIdents(prm.DefaultText) {
			if results[name] {
				return fmt.Errorf("%s: '%s' here is the named result %s, set only when the body runs", rule, name, name)
			}
			for k := j; k < len(ft.Params.List); k++ {
				if ft.Params.List[k].Name != name {
					continue
				}
				if k == j {
					return fmt.Errorf("%s: '%s' here is the parameter %s itself", rule, name, name)
				}
				return fmt.Errorf("%s: '%s' here is the parameter %s, declared after this default", rule, name, name)
			}
		}
	}
	return nil
}

// defaultIdents answers the names a default's text reads as variables: its identifier tokens but those after "."
// and those before ":".
func defaultIdents(text string) []string {
	src := []byte(text)
	file := ast.NewFileSet().AddFile("", -1, len(src))
	sc := kparser.NewScanner(file, src, func(ast.SourceFilePos, string) {}, kparser.DoNotInsertSemis)
	type tok struct {
		t   token.Token
		lit string
	}
	var toks []tok
	for {
		t, lit, _ := sc.Scan()
		if t == tokens.EOF || t == tokens.Illegal {
			break
		}
		toks = append(toks, tok{t, lit})
	}
	var names []string
	for i, k := range toks {
		if k.t != tokens.Ident || i > 0 && toks[i-1].t == tokens.Period || i+1 < len(toks) && toks[i+1].t == tokens.Colon {
			continue
		}
		names = append(names, k.lit)
	}
	return names
}

// checkCounts holds the argument counts the template accepts (signature.Shape) to the ones the parsed headers
// accept, every form of every reading together: the same counts below and past the largest, open-ended alike.
func checkCounts(sig signature.Shape, forms []*expression.FunctionType) error {
	limit := 0
	var accepts []func(int) bool
	open, from := false, 0 // whether any form has a rest; the fewest arguments one of those accepts
	for _, ft := range forms {
		slots, required, rest := len(ft.Params.List), 0, ft.Params.VarArgs
		if rest {
			slots--
		}
		for j := range slots {
			if prm := ft.Params.Param(j); !prm.Soft && prm.Default == nil {
				required++
			}
		}
		limit = max(limit, slots)
		if rest && (!open || required < from) {
			open, from = true, required
		}
		accepts = append(accepts, func(k int) bool { return k >= required && (k <= slots || rest) })
	}
	limit = max(limit, sig.Arity) + 2
	if n, _ := sig.Max(); n+2 > limit {
		limit = n + 2
	}
	var mine, theirs []int
	for k := 0; k <= limit; k++ {
		if slices.ContainsFunc(accepts, func(f func(int) bool) bool { return f(k) }) {
			mine = append(mine, k)
		}
		if sig.Accepts(k) {
			theirs = append(theirs, k)
		}
	}
	if !slices.Equal(mine, theirs) || open != sig.HasRest {
		return fmt.Errorf("the headers accept %s arguments, the template %q %s", countsText(mine, open, from), sig.Template, countsText(theirs, sig.HasRest, sig.RestFrom))
	}
	return nil
}

// countsText renders a count set for a message: "1, 2"; open-ended from from, "0, 2 or more".
func countsText(counts []int, open bool, from int) string {
	var parts []string
	for _, k := range counts {
		if !open || k < from {
			parts = append(parts, fmt.Sprint(k))
		}
	}
	if open {
		parts = append(parts, fmt.Sprintf("%d or more", from))
	}
	if len(parts) == 0 {
		return "no"
	}
	return strings.Join(parts, ", ")
}

// checkTypeExpr refuses what a native declaration's type expression may not hold: `undefined` but as a whole result
// (whole: the one unnamed result) and `any` combined with other types.
func checkTypeExpr(te *ast.TypeExpr, whole bool) error {
	for _, n := range te.Names {
		switch {
		case n.Name == "undefined" && !(whole && len(te.Names) == 1):
			return fmt.Errorf("`undefined` is a whole result only (`func(…) undefined`): a value that may be absent is a named result marked `?` (`T ?name`), an optional parameter `T ?name`, `[, T name]` or one with a default")
		case n.Name == "any" && len(te.Names) > 1:
			return fmt.Errorf("`any` is no type to combine: %s", te.String())
		}
	}
	return nil
}

// appendTypeNames adds the type names of te that are to be resolved (every name but `any` and `undefined`) to names,
// each once.
func appendTypeNames(names []string, te *ast.TypeExpr) []string {
	for _, n := range te.Names {
		if n.Name != "any" && n.Name != "undefined" && !slices.Contains(names, n.Name) {
			names = append(names, n.Name)
		}
	}
	return names
}

// parseMessage answers the first parse error's message with its column: "expected ')' at column 12".
func parseMessage(err error) string {
	var perr *kparser.Error
	if errors.As(err, &perr) {
		if perr.Pos.IsValid() {
			return fmt.Sprintf("%s at column %d", perr.Msg, perr.Pos.Column)
		}
		return perr.Msg
	}
	return err.Error()
}
