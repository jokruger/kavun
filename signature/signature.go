// Package signature is the signature-template grammar: it parses a template — "(width[, fill])",
// "(int n, string | rune fill = ' ')", "() | (int stop) | (int start, int stop, int step = 1)" — into its readings,
// their parameters and the argument counts they accept.
// package core builds core.Signature on it, cmd/kavun-gen validates declarations with it, and tools reading
// templates (the reference, an editor) use it directly; it does not import core.
//
// The grammar is strict and admits only its canonical spelling:
//
//	template := reading { " | " reading }
//	reading  := "(" [ list ] ")"
//	list     := group | rest | param { ", " param } [ ", " rest | group ]
//	param    := [ type " " ] ( name | marked )
//	marked   := "?" name [ " = " default ] | name " = " default
//	rest     := [ type " " ] "..." name
//	group    := "[" ( ", " if a name precedes it ) gparam { ", " gparam } [ group ] "]"
//	gparam   := [ type " " ] name
//	type     := tname { " | " tname }
//	tname    := name { "." name }
//	name     := letter { letter | digit }
//
// A marked parameter — "?name", "name = default" — is optional on its own: a call may omit it, and every one after
// it (a script function's header: "(a, ?b, c = a * 2)"). It follows the required parameters, comes before a rest,
// and never sits inside a group. A group's parameter may be typed ("([any default])", "(any key[, any default])")
// and soft ("(any x[, int ?default])": it also takes undefined) but takes no default: the group is a native
// declaration's notation for "with and without these parameters". A default is the text of an expression, read only for where it ends: the first
// ", " or ")" outside brackets and quotes. A type and a default are read for the counts only: Param keeps them, the
// counts never depend on them.
//
// A name is a Kavun script identifier: letter is an ASCII letter, "_" or a Unicode letter, digit an ASCII or
// Unicode decimal digit — the scanner's rule (parser/scanner.go isLetter/isDigit), so the grammar accepts every
// parameter list a script can write. Native declarations are stricter: cmd/kavun-gen refuses a native parameter
// name that is not lowercase ASCII snake_case ([a-z_][a-z0-9_]*), and a repeated one, the blank included.
//
// An optional group continues the list it closes, so it opens with ", " inside the bracket ("(width[, fill])"),
// except at the start of an empty list ("([sep])"). A group is the last thing in its list; a rest
// ("...name") is the last item of a reading and never sits inside a group. A name appears once per reading
// (its rest included), except the blank "_", which may repeat: "(_, _)".
// Every reading must accept at least one argument count that no other reading of the template accepts: a
// reading whose counts the others already cover (an identical reading included) is refused as redundant.
//
// Groups nest and never sit side by side, so the parameters of one nesting depth form one group and the
// brackets are recoverable from Param.Optional exactly: "([start[, delete_count]])" is start 1, delete_count 2.
// A marked parameter opens a depth of its own: "(a, ?b, c = 1)" is b 1, c 2 (Param.Marked tells it from a group).
//
// Arity is the fewest arguments any reading accepts; the template is variadic when it accepts any other count.
package signature

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Shape is what a template names: its readings and the argument-count set their union accepts.
type Shape struct {
	Template string    // the template verbatim
	Readings []Reading // in template order
	Counts   []int     // the finite accepted counts besides Arity, sorted, distinct, each below RestFrom when HasRest; nil when none
	Arity    int       // the fewest arguments accepted
	RestFrom int       // with HasRest: every count >= RestFrom is accepted
	HasRest  bool      // whether the accepted set is open-ended
	Variadic bool      // whether any count other than Arity is accepted
}

// Reading is one parenthesised alternative of a template.
type Reading struct {
	Params []Param `json:"params"`         // the named parameters in order; never nil: "()" is an empty list
	Rest   string  `json:"rest,omitempty"` // the name after "..."; "" without a rest
	// RestType is the type the rest was written with ("int ...xs"); "" when none. Read for the counts only.
	RestType string `json:"rest_type,omitempty"`
}

// Param is one named parameter of a reading.
type Param struct {
	Name string `json:"name"`
	// Type is the type expression the parameter was written with, verbatim ("string | rune"); "" when none.
	Type     string `json:"type,omitempty"`
	Optional int    `json:"optional,omitempty"` // optional-group nesting depth; 0 = required
	// Soft and Default are what a marked parameter was written with: "?name", the default's text verbatim ("' '");
	// false / "" when none. Marked reports an optional parameter written "?name" or "name = default" rather than
	// in a group. Type, Soft and Default are read for the counts only.
	Soft    bool   `json:"soft,omitempty"`
	Default string `json:"default,omitempty"`
	Marked  bool   `json:"-"`
}

// Parse parses a signature template (the grammar is in the package doc). A malformed template answers an error
// naming the template, the problem and its byte offset.
func Parse(template string) (Shape, error) {
	if template == "" {
		return Shape{}, fmt.Errorf("signature %q: empty template", template)
	}

	p := signatureParser{src: template}
	var readings []Reading
	var spans [][2]int // each reading's byte offsets, for the redundancy error

	for {
		start := p.pos
		r, err := p.reading()
		if err != nil {
			return Shape{}, err
		}
		readings = append(readings, r)
		spans = append(spans, [2]int{start, p.pos})

		if p.pos == len(template) {
			break
		}
		if !p.skip(" | ") {
			return Shape{}, p.fail(p.pos, "readings must be joined by ` | `")
		}
	}

	var counts []int
	restFrom, hasRest := 0, false
	for _, r := range readings {
		rc, rf, hr := r.Counts()
		counts = append(counts, rc...)
		if hr && (!hasRest || rf < restFrom) {
			restFrom, hasRest = rf, true
		}
	}

	for i := range readings {
		if isCoveredByOthers(readings, i) {
			sp := spans[i]
			return Shape{}, p.fail(sp[0], "redundant reading %s: every count it accepts is accepted by another reading",
				template[sp[0]:sp[1]])
		}
	}

	s := newShape(counts, restFrom, hasRest)
	s.Template = template
	s.Readings = readings
	return s, nil
}

// Accepts reports whether the template accepts exactly k arguments. A negative k is never accepted.
func (s Shape) Accepts(k int) bool {
	if k < 0 {
		return false
	}
	return k == s.Arity || (s.HasRest && k >= s.RestFrom) || slices.Contains(s.Counts, k)
}

// Max answers the largest argument count the template names and whether the accepted set is open above it. For a
// closed set n is its largest member; for an open set (a "...rest") n is the count the open run starts at — every
// k >= n is accepted.
func (s Shape) Max() (n int, open bool) {
	if s.HasRest {
		return s.RestFrom, true
	}
	if len(s.Counts) > 0 {
		return s.Counts[len(s.Counts)-1], false
	}
	return s.Arity, false
}

// Counts answers the argument counts this reading alone accepts: the finite ones, sorted and distinct, and with a
// rest the count it opens at (the number of required parameters — every count >= restFrom is accepted). A rest
// reading has no optional group (its optional parameters are marked ones, before the rest), so its finite counts are
// empty: every count it accepts starts at restFrom.
func (r Reading) Counts() (counts []int, restFrom int, hasRest bool) {
	if r.Rest != "" {
		required := 0
		for _, prm := range r.Params {
			if prm.Optional == 0 {
				required++
			}
		}
		return nil, required, true
	}
	// Groups nest and are last, so each depth closes a count: the parameters at that depth or shallower.
	n := 0
	for i, prm := range r.Params {
		if i == 0 || prm.Optional != r.Params[i-1].Optional {
			counts = append(counts, n)
		}
		n++
	}
	counts = append(counts, n)
	if len(r.Params) > 0 && r.Params[0].Optional == 0 {
		counts = counts[1:] // the leading 0 is a count only when the list starts with a group
	}
	return counts, 0, false
}

// isCoveredByOthers reports whether every count readings[i] accepts is also accepted by some other reading.
// A rest reading accepts every count from its start upwards, so it covers a finite count at or above its
// start, and another rest only when it opens at or below that rest's start.
func isCoveredByOthers(readings []Reading, i int) bool {
	type accepted struct {
		counts   []int
		restFrom int
		hasRest  bool
	}
	all := make([]accepted, len(readings))
	for j, r := range readings {
		all[j].counts, all[j].restFrom, all[j].hasRest = r.Counts()
	}

	acceptedByOther := func(k int) bool {
		for j, o := range all {
			if j != i && ((o.hasRest && k >= o.restFrom) || slices.Contains(o.counts, k)) {
				return true
			}
		}
		return false
	}

	r := all[i]
	for _, k := range r.counts {
		if !acceptedByOther(k) {
			return false
		}
	}
	if r.hasRest {
		for j, o := range all {
			if j != i && o.hasRest && o.restFrom <= r.restFrom {
				return true
			}
		}
		return false
	}
	return true
}

// newShape normalises the union of the readings' counts: it drops counts the rest already covers, takes the fewest
// as the arity and keeps the others sorted and distinct.
func newShape(counts []int, restFrom int, hasRest bool) Shape {
	slices.Sort(counts)
	counts = slices.Compact(counts)
	if hasRest {
		counts = slices.DeleteFunc(counts, func(c int) bool { return c >= restFrom })
	}

	s := Shape{RestFrom: restFrom, HasRest: hasRest}
	switch {
	case len(counts) == 0: // only a rest reading is left: it opens at its fixed count
		s.Arity = restFrom
	default: // counts are below restFrom, so the smallest is the arity
		s.Arity = counts[0]
		counts = counts[1:]
	}
	if len(counts) > 0 {
		s.Counts = slices.Clip(counts)
	}
	s.Variadic = hasRest || len(s.Counts) > 0
	return s
}

// signatureParser reads a template left to right; every method either consumes its construct or fails.
type signatureParser struct {
	src      string
	pos      int
	params   []Param // the parameters of the current reading
	restType string  // the type of the current reading's rest
}

// fail builds the error for a problem found at offset at.
func (p *signatureParser) fail(at int, format string, args ...any) error {
	return fmt.Errorf("signature %q: %s at offset %d", p.src, fmt.Sprintf(format, args...), at)
}

// skip consumes lit when the input continues with it.
func (p *signatureParser) skip(lit string) bool {
	if strings.HasPrefix(p.src[p.pos:], lit) {
		p.pos += len(lit)
		return true
	}
	return false
}

// peek answers the next byte, or 0 at the end of the input.
func (p *signatureParser) peek() byte {
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

// reading parses one "(...)" into its parameters and rest.
func (p *signatureParser) reading() (Reading, error) {
	p.params, p.restType = []Param{}, ""
	if !p.skip("(") {
		return Reading{}, p.fail(p.pos, "a reading must be parenthesised")
	}
	if p.skip(")") {
		return Reading{Params: p.params}, nil
	}
	rest, err := p.list(0)
	if err != nil {
		return Reading{}, err
	}
	if !p.skip(")") {
		return Reading{}, p.unexpected("`)`")
	}
	return Reading{Params: p.params, Rest: rest, RestType: p.restType}, nil
}

// list parses a non-empty parameter list at optional depth depth — the top of a reading (0) or inside an optional
// group — recording its parameters, and answers its rest's name ("" without one; a group never has one).
func (p *signatureParser) list(depth int) (rest string, err error) {
	inGroup := depth > 0
	if p.peek() == '[' {
		if inGroup {
			return "", p.fail(p.pos, "an optional group must begin with a parameter")
		}
		if err := p.group(true, depth+1); err != nil {
			return "", err
		}
		return "", p.groupIsLast()
	}

	marked := depth // the depth of the last marked parameter: each one opens its own
	for {
		start := p.pos
		typ, err := p.typeExpr()
		if err != nil {
			return "", err
		}
		if strings.HasPrefix(p.src[p.pos:], "...") {
			if inGroup {
				return "", p.fail(p.pos, "a rest cannot sit inside an optional group")
			}
			p.pos += len("...")
			name, err := p.name()
			if err != nil {
				return "", err
			}
			if p.peek() == ',' || p.peek() == '[' {
				return "", p.fail(p.pos, "a rest must be the last parameter")
			}
			if strings.HasPrefix(p.src[p.pos:], " = ") {
				return "", p.fail(p.pos, "a rest takes no default")
			}
			p.restType = typ
			return name, nil
		}

		prm := Param{Type: typ, Optional: depth}
		if p.peek() == '?' {
			prm.Soft = true
			p.pos++
		}
		at := p.pos
		if prm.Name, err = p.name(); err != nil {
			return "", err
		}
		if inGroup && strings.HasPrefix(p.src[p.pos:], " = ") {
			return "", p.fail(start, "a parameter with a default cannot sit inside an optional group: a group's parameters have none")
		}
		if p.skip(" = ") {
			if prm.Default, err = p.defaultText(); err != nil {
				return "", err
			}
		}
		if inGroup && prm.Soft {
			// "[, T ?name]": a group's parameter that also takes undefined — still the group's, not marked
		} else if prm.Soft || prm.Default != "" {
			marked++
			prm.Marked, prm.Optional = true, marked
		} else if marked > depth {
			return "", p.fail(at, "a required parameter cannot follow an optional one")
		}
		p.params = append(p.params, prm)

		switch {
		case p.skip(", "):
			continue
		case p.peek() == ',':
			return "", p.fail(p.pos, "parameters must be separated by `, `")
		case p.peek() == '[':
			if err := p.group(false, marked+1); err != nil {
				return "", err
			}
			return "", p.groupIsLast()
		default:
			return "", nil
		}
	}
}

// typeExpr parses the type a parameter may begin with — names joined by " | ", each dot-separated — and answers it
// verbatim; "" when the parameter begins with its name. A type is recognised by what follows it: " | ", or a space
// and then the parameter ("name", "?name", "...name").
func (p *signatureParser) typeExpr() (string, error) {
	start := p.pos
	for {
		if _, ok := p.identAt(p.pos); !ok {
			p.pos = start
			return "", nil
		}
		for {
			n, _ := p.identAt(p.pos)
			p.pos += n
			if p.peek() != '.' {
				break
			}
			p.pos++
			if _, ok := p.identAt(p.pos); !ok {
				return "", p.unexpected("a type name after `.`")
			}
		}
		if p.skip(" | ") {
			continue
		}
		if p.peek() == ' ' {
			if n := p.src[p.pos+1:]; strings.HasPrefix(n, "?") || strings.HasPrefix(n, "...") {
				break
			}
			if _, ok := p.identAt(p.pos + 1); ok {
				break
			}
		}
		if strings.Contains(p.src[start:p.pos], " | ") || strings.Contains(p.src[start:p.pos], ".") {
			return "", p.unexpected("a parameter after its type")
		}
		p.pos = start // a name alone: the parameter itself
		return "", nil
	}
	t := p.src[start:p.pos]
	p.pos++ // the space before the parameter
	return t, nil
}

// identAt answers the byte length of the identifier starting at offset at, and whether there is one.
func (p *signatureParser) identAt(at int) (int, bool) {
	i := at
	for i < len(p.src) {
		r, size := utf8.DecodeRuneInString(p.src[i:])
		if r == utf8.RuneError && size <= 1 {
			break
		}
		if isIdentLetter(r) || (i > at && isIdentDigit(r)) {
			i += size
			continue
		}
		break
	}
	return i - at, i > at
}

// defaultText reads a default value's text up to the ", " or ")" that ends it outside brackets and quotes, and
// answers it.
func (p *signatureParser) defaultText() (string, error) {
	start := p.pos
	var open []byte // the closers the open brackets expect
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch c {
		case '"', '\'', '`':
			if err := p.skipQuoted(c); err != nil {
				return "", err
			}
			continue
		case '(', '[', '{':
			open = append(open, map[byte]byte{'(': ')', '[': ']', '{': '}'}[c])
		case ')', ']', '}':
			if len(open) == 0 {
				if c == ')' {
					return p.defaultOf(start)
				}
				return "", p.fail(p.pos, "unbalanced `%c` in a default", c)
			}
			if open[len(open)-1] != c {
				return "", p.fail(p.pos, "unbalanced `%c` in a default", c)
			}
			open = open[:len(open)-1]
		case ',':
			if len(open) == 0 {
				return p.defaultOf(start)
			}
		}
		p.pos++
	}
	return "", p.fail(start, "a default runs to the end of the template")
}

// defaultOf answers the default read from start to the current offset, refusing an empty one.
func (p *signatureParser) defaultOf(start int) (string, error) {
	if p.pos == start {
		return "", p.unexpected("a default value after ` = `")
	}
	return p.src[start:p.pos], nil
}

// skipQuoted skips a quoted literal opening at the current offset with quote q: a backslash escapes the next byte,
// except in a raw "`" literal.
func (p *signatureParser) skipQuoted(q byte) error {
	start := p.pos
	p.pos++
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == '\\' && q != '`':
			p.pos += 2
			continue
		case c == q:
			p.pos++
			return nil
		}
		p.pos++
	}
	p.pos = start
	return p.fail(start, "unterminated `%c` in a default", q)
}

// group parses an optional group — "[, names]", or "[names]" at the start of an empty list — whose parameters sit
// at optional depth depth.
func (p *signatureParser) group(first bool, depth int) error {
	open := p.pos
	p.pos++ // '['
	if first {
		if p.peek() == ',' {
			return p.fail(p.pos, "an optional group at the start of the list takes no leading `, `")
		}
	} else if !p.skip(", ") {
		return p.fail(p.pos, "an optional group after a parameter must continue the list with `[, `")
	}
	if p.peek() == ']' {
		return p.fail(p.pos, "empty optional group")
	}
	if _, err := p.list(depth); err != nil {
		return err
	}
	if !p.skip("]") {
		if p.pos == len(p.src) || p.peek() == ')' {
			return p.fail(open, "unbalanced `[`")
		}
		return p.unexpected("`]`")
	}
	return nil
}

// groupIsLast refuses anything but a closing bracket after an optional group.
func (p *signatureParser) groupIsLast() error {
	if p.peek() == ',' {
		return p.fail(p.pos, "an optional group must be the last thing in its list")
	}
	return nil
}

// name parses one parameter name — a script identifier (see the package doc) — unique within the reading (its
// rest included) unless it is the blank "_", and answers it.
func (p *signatureParser) name() (string, error) {
	start := p.pos
	for p.pos < len(p.src) {
		r, size := utf8.DecodeRuneInString(p.src[p.pos:])
		if r == utf8.RuneError && size <= 1 {
			break // not UTF-8: no name holds it
		}
		if isIdentLetter(r) || (p.pos > start && isIdentDigit(r)) {
			p.pos += size
			continue
		}
		break
	}
	if p.pos == start {
		return "", p.unexpected("a parameter name (a letter or `_`, then letters, digits, `_`)")
	}
	if p.peek() == '-' {
		// A name runs into a character it may not hold: report the name, not the separator after it.
		return "", p.fail(start, "invalid parameter name")
	}
	n := p.src[start:p.pos]
	if n != "_" && slices.ContainsFunc(p.params, func(prm Param) bool { return prm.Name == n }) {
		return "", p.fail(start, "duplicate parameter name %q", n)
	}
	return n, nil
}

// isIdentLetter reports whether r may start a script identifier (and continue one): an ASCII letter, "_" or a
// Unicode letter. It duplicates parser/scanner.go isLetter, the source of truth, so this package stays free of the
// parser; TestNameRuleMatchesScanner pins the two against each other.
func isIdentLetter(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || r == '_' ||
		r >= utf8.RuneSelf && unicode.IsLetter(r)
}

// isIdentDigit reports whether r may continue a script identifier as a digit: an ASCII or Unicode decimal digit.
// It duplicates parser/scanner.go isDigit, the source of truth (see isIdentLetter).
func isIdentDigit(r rune) bool {
	return '0' <= r && r <= '9' ||
		r >= utf8.RuneSelf && unicode.IsDigit(r)
}

// unexpected reports what was expected at the current offset and what was found there.
func (p *signatureParser) unexpected(want string) error {
	if p.pos == len(p.src) {
		return p.fail(p.pos, "expected %s, found end of template", want)
	}
	_, size := utf8.DecodeRuneInString(p.src[p.pos:])
	return p.fail(p.pos, "expected %s, found %q", want, p.src[p.pos:p.pos+size])
}
