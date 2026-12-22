package main

// This file holds `kavun doc`: the language reference embedded in the binary (kavun.Reference), looked up by name
// (D-24) or searched by keyword (D-26), shown rendered for a terminal or as raw Markdown (D-25).

import (
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/muesli/termenv"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/jokruger/kavun"
	"github.com/jokruger/kavun/cmd/kavun/internal/mdterm"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/internal/kavundocs"
	"github.com/jokruger/kavun/reference"
)

// docOptions are the flags of `kavun doc`.
type docOptions struct {
	keyword  bool
	markdown bool
	color    string
}

// docWidth is the width rendered text is wrapped to when the terminal's is not known.
const docWidth = 80

// docCommand is `kavun doc [flags] <name>` and `kavun doc -k <word>…`.
func (c *cli) docCommand() *cobra.Command {
	var opts docOptions
	cmd := &cobra.Command{
		Use:   "doc [flags] <name> | kavun doc -k <word>…",
		Short: "Show the language reference of a type, member, builtin function or module",
		Long: `Show the entry of the language reference — the one built into this kavun — for a name:

  kavun doc string                a type: its page, every member with it
  kavun doc fin                   a module: its page, every function and constant with it
  kavun doc string.pad_start      a member, a module's function or constant: owner.name
  kavun doc fin.dated_rates.at    a member of a module's type
  kavun doc calendar.month.march  an enum's element: the enum's page
  kavun doc pad_start             every member, module function and constant of that name (types
                                  first, then the modules)
  kavun doc type/string/pad_start the qualified name, as the reference's own links write it:
                                  type/<type>[/<member>], builtin/<name>, builtins,
                                  module/<module>[/<name>]

A plain name that names a type, a builtin function or a module shows those pages in full (len: the
builtin function); the members and module functions of that name are then listed after them, by
qualified name, under "Also:". Any other plain name shows every entry of that name. Each entry is
headed by its qualified name, and a link inside an entry is shown as the qualified name to pass to
kavun doc. An unknown name is an error, exit 1, with a hint: for another language's name the advice
the language gives for it (filter: use keep_if), else the names it may be a misspelling of.

kavun doc -k <word>… searches instead: every entry whose qualified name, summary line or the names
other languages give it (the foreign names of the hints: filter finds keep_if) holds every word,
ignoring case; one line per entry, "qualified name — summary", a foreign name that matched in
parentheses. None found: exit 1.

Options go before the name (or the words): kavun doc --markdown string.

On a terminal with colour on (--color, as for errors: auto is stdout a terminal, NO_COLOR unset or
empty, TERM not dumb) the entry is rendered — headings, emphasis, code blocks, in the terminal's own
16 colours — and wrapped to the terminal's width; otherwise, and always with --markdown, it is
written as Markdown.`,
		Example: `  kavun doc pad_start
  kavun doc string.pad_start
  kavun doc fin
  kavun doc -k filter
  kavun doc --markdown type/array/keep_if > keep_if.md`,
		Args: func(cmd *cobra.Command, args []string) error {
			if opts.keyword {
				if len(args) == 0 {
					return usageError("Error: kavun doc -k needs a word to search for")
				}
				for _, a := range args {
					if optionNamed(cmd.Flags(), a) != nil {
						return withHint(usageError("Error: kavun doc -k: %q is an option, written after the words", a),
							c.optionsFirstHint(cmd, args, "words"))
					}
				}
				return nil
			}
			return c.exactOperands(1, "a name (kavun doc -k <word>… searches)", "name")(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.doc(&opts, args)
		},
	}
	f := cmd.Flags()
	f.SetInterspersed(false)
	f.BoolVarP(&opts.keyword, "keyword", "k", false, "search: list the entries whose name, summary or foreign names hold every word")
	f.BoolVar(&opts.markdown, "markdown", false, "write Markdown, never rendered")
	f.StringVar(&opts.color, "color", "auto", "render for the terminal in `mode` auto (stdout a terminal, NO_COLOR unset or empty,\nTERM not dumb), always or never")
	return cmd
}

// doc runs `kavun doc`: the lookup of args[0], or the search for args under -k.
func (c *cli) doc(opts *docOptions, args []string) error {
	render, err := useColor(opts.color, isTerminal(c.stdout), c.getenv)
	if err != nil {
		return usageErrorOf(err)
	}
	render = render && !opts.markdown
	ix, err := loadDocIndex()
	if err != nil {
		return failure("Error: reading the embedded reference: " + err.Error())
	}
	if opts.keyword {
		lines := ix.search(args)
		if len(lines) == 0 {
			return failure(fmt.Sprintf("Error: no entry of the reference matches %q", strings.Join(args, " ")))
		}
		_, err := io.WriteString(c.stdout, strings.Join(lines, "\n")+"\n")
		return writeFailure(err)
	}
	entries, also := ix.lookup(args[0])
	if len(entries) == 0 {
		return &exitError{code: exitFailure, msg: fmt.Sprintf("Error: no entry %q in the reference", args[0]), hint: ix.suggest(args[0])}
	}
	var pages []string
	for _, e := range entries {
		pages = append(pages, ix.markdown(e))
	}
	if len(also) > 0 {
		pages = append(pages, alsoLine(also))
	}
	md := strings.Join(pages, "\n\n") + "\n"
	if render {
		md = c.renderMarkdown(md)
	}
	_, err = io.WriteString(c.stdout, md)
	return writeFailure(err)
}

// alsoLine is the paragraph after the pages of a plain name listing the other entries of that name, by qualified
// name: "Also: `type/array/len`, `type/bytes/len`".
func alsoLine(also []*docEntry) string {
	names := make([]string, len(also))
	for i, e := range also {
		names[i] = "`" + e.qname + "`"
	}
	return "Also: " + strings.Join(names, ", ")
}

// writeFailure answers the exit-1 error of a failed write to stdout, or nil.
func writeFailure(err error) error {
	if err == nil {
		return nil
	}
	return failure("Error: " + err.Error())
}

// renderMarkdown renders md for the terminal (renderDoc), wrapped to the terminal's width (docWidth when it is no
// terminal or its width is unknown). Nothing is asked of the terminal: the style is mdterm's, the 16 basic colours,
// whatever its background. A Windows console is switched to virtual terminal processing, restored when Main returns.
func (c *cli) renderMarkdown(md string) string {
	width := docWidth
	if f, ok := c.stdout.(interface{ Fd() uintptr }); ok && isTerminal(c.stdout) {
		if w, _, err := term.GetSize(int(f.Fd())); err == nil && w > 0 {
			width = w
		}
		if c.restoreConsole == nil {
			if restore, err := termenv.EnableVirtualTerminalProcessing(termenv.NewOutput(c.stdout)); err == nil {
				c.restoreConsole = restore
			}
		}
	}
	return renderDoc(md, width)
}

// renderDoc renders md for a terminal, in colour, wrapped to width: headings, emphasis, lists, tables and code blocks
// (Kavun code coloured by Kavun's own scanner), in the terminal's own 16 colours and no background (mdterm).
func renderDoc(md string, width int) string {
	return mdterm.Render(md, mdterm.Options{Width: width, Color: true})
}

// The kinds of a doc entry, in the order D-24 shows several matches: types (a type, then its members), the builtins,
// the modules (a module, then its functions and constants).
const (
	docType = iota
	docBuiltin
	docModule
)

// docEntry is one entry of the reference as kavun doc finds it: a type, a member, the builtins block, a builtin
// function, a module, a module's function or constant.
type docEntry struct {
	kind    int
	qname   string   // the qualified name, a kavun: link's path: type/string/pad_start, builtin/range, builtins
	dname   string   // the dotted name: string.pad_start, fin.irr, range; "" for the builtins block
	name    string   // the entry's own name (pad_start); "" for a type, a module or the builtins block
	summary string   // the summary as declared (Markdown)
	foreign []string // the names the hint tables give it from other languages (filter, select, where)

	typ      *reference.Type
	module   *reference.Module
	builtins *reference.Builtins
	callable *reference.Callable
	constant *reference.Constant
}

// docIndex is the embedded reference indexed for kavun doc.
type docIndex struct {
	ref     *reference.Reference
	entries []*docEntry            // in D-24's order: kind, then the reference's order (by name)
	byQName map[string]*docEntry   // qualified name → entry
	byDName map[string][]*docEntry // dotted name → entries (a type and a builtin may share one: range)
	byName  map[string][]*docEntry // an entry's own name → the members, module functions and constants of that name
}

// loadDocIndex reads the reference embedded in the binary and indexes it.
func loadDocIndex() (*docIndex, error) {
	ref, err := kavun.Reference()
	if err != nil {
		return nil, err
	}
	return newDocIndex(ref), nil
}

// newDocIndex indexes ref: every entry, by qualified, dotted and own name, with the hint tables' foreign names.
func newDocIndex(ref *reference.Reference) *docIndex {
	ix := &docIndex{ref: ref, byQName: map[string]*docEntry{}, byDName: map[string][]*docEntry{}, byName: map[string][]*docEntry{}}
	add := func(e *docEntry) {
		ix.entries = append(ix.entries, e)
		ix.byQName[e.qname] = e
		if e.dname != "" {
			ix.byDName[e.dname] = append(ix.byDName[e.dname], e)
		}
		if e.name != "" {
			ix.byName[e.name] = append(ix.byName[e.name], e)
		}
	}
	for i := range ref.Types {
		t := &ref.Types[i]
		add(&docEntry{kind: docType, qname: "type/" + t.Name, dname: t.Name, summary: t.Summary, typ: t})
		for j := range t.Members {
			m := &t.Members[j]
			add(&docEntry{kind: docType, qname: "type/" + t.Name + "/" + m.Name, dname: t.Name + "." + m.Name, name: m.Name,
				summary: m.Summary, typ: t, callable: m})
		}
	}
	if b := ref.Builtins; b != nil {
		add(&docEntry{kind: docBuiltin, qname: "builtins", builtins: b})
		for i := range b.Functions {
			f := &b.Functions[i]
			add(&docEntry{kind: docBuiltin, qname: "builtin/" + f.Name, dname: f.Name, summary: f.Summary, builtins: b, callable: f})
		}
	}
	for i := range ref.Modules {
		m := &ref.Modules[i]
		add(&docEntry{kind: docModule, qname: "module/" + m.Name, dname: m.Name, summary: m.Summary, module: m})
		for j := range m.Functions {
			f := &m.Functions[j]
			add(&docEntry{kind: docModule, qname: "module/" + m.Name + "/" + f.Name, dname: m.Name + "." + f.Name, name: f.Name,
				summary: f.Summary, module: m, callable: f})
		}
		for j := range m.Constants {
			k := &m.Constants[j]
			add(&docEntry{kind: docModule, qname: "module/" + m.Name + "/" + k.Name, dname: m.Name + "." + k.Name, name: k.Name,
				summary: k.Summary, module: m, constant: k})
		}
	}
	slices.SortStableFunc(ix.entries, func(a, b *docEntry) int { return a.kind - b.kind })
	ix.addForeignNames()
	return ix
}

// addForeignNames gives each entry the names the hint tables answer it for, where a row pairs a name with it
// unambiguously: a row naming ONE target, its written names to that target — a row of table A on each type it
// applies to (the target a member there), a row of table B to its target (`io.print`, `float.abs`, `builtin:min`).
// A row naming several targets pairs no name with any one of them (math.floor is round_floor or round_ceiling, the
// table does not say which), and table C names no target.
func (ix *docIndex) addForeignNames() {
	attach := func(written []string, targets []*docEntry) {
		for _, e := range targets {
			for _, w := range written {
				if !slices.Contains(e.foreign, w) {
					e.foreign = append(e.foreign, w)
				}
			}
		}
	}
	for i := range hint.Members {
		r := &hint.Members[i]
		if len(r.Targets) != 1 {
			continue
		}
		for _, t := range ix.ref.Types {
			if r.Applies(t.Name, ix.hasOn(t.Name)) {
				attach(r.Written, ix.target(t.Name, r.Targets[0]))
			}
		}
	}
	for i := range hint.Names {
		r := &hint.Names[i]
		if len(r.Targets) == 1 {
			attach(r.Written, ix.target("", r.Targets[0]))
		}
	}
}

// hasOn answers the resolver of a hint row's targets on the type typ ("" anywhere else): whether the target exists.
func (ix *docIndex) hasOn(typ string) func(target string) bool {
	return func(target string) bool { return len(ix.target(typ, target)) > 0 }
}

// target answers the entries a hint row's target names: "builtin:name" the builtin function, "owner.name" a type's
// member or a module's function, a plain name a member of the type typ ("" none).
func (ix *docIndex) target(typ, target string) []*docEntry {
	if name, ok := strings.CutPrefix(target, hint.BuiltinTarget); ok {
		if e := ix.byQName["builtin/"+name]; e != nil {
			return []*docEntry{e}
		}
		return nil
	}
	if strings.Contains(target, ".") {
		return ix.byDName[target]
	}
	if typ == "" {
		return nil
	}
	if e := ix.byQName["type/"+typ+"/"+target]; e != nil {
		return []*docEntry{e}
	}
	return nil
}

// lookup answers the entries of a name (D-24), in D-24's order, or nil — shown, the entries shown in full; also,
// the other entries of a plain name, listed after them by qualified name:
//   - a qualified name (with a "/", or builtins; a leading kavun: is allowed) is that one entry;
//   - a dotted name (string.pad_start, fin.irr, fin.dated_rates.at) is that entry; a name of a type, a builtin
//     function or a module is each of them (range: the type and the builtin), and for a plain one (no dot) also
//     every member, module function and constant of that name (len: the builtin, also type/array/len, …);
//   - any other plain name is every member, module function and constant of that name;
//   - an enum's element (calendar.month.march) is its enum's page.
func (ix *docIndex) lookup(q string) (shown, also []*docEntry) {
	q = strings.TrimPrefix(q, reference.LinkScheme)
	if strings.Contains(q, "/") || q == "builtins" {
		if e := ix.byQName[q]; e != nil {
			return []*docEntry{e}, nil
		}
		return nil, nil
	}
	if es := ix.byDName[q]; len(es) > 0 {
		if !strings.Contains(q, ".") {
			also = ix.byName[q]
		}
		return es, also
	}
	if !strings.Contains(q, ".") {
		return ix.byName[q], nil
	}
	owner, element, _ := cutLast(q, ".")
	for _, e := range ix.byDName[owner] {
		if e.typ != nil && e.callable == nil && slices.Contains(e.typ.Elements, element) {
			return []*docEntry{e}, nil
		}
	}
	return nil, nil
}

// hintPlace is a place a hint table's rows are written for, as kavun doc reads a name not found: a type (table A,
// the rows whose Where names it), a module (table B, its rows) or a bare name (table B's identifier and import
// rows).
type hintPlace struct {
	table hint.Table
	where string // the type's or the module's name, hint.Identifier, hint.Import
	typ   string // the type a row's plain targets are members of; "" for a module or a bare name
	query string // the qualified name of the place's entry of a name, before the name: "type/array/", "module/io/"; "" bare
}

func (ix *docIndex) typePlace(name string) hintPlace {
	return hintPlace{table: hint.Members, where: name, typ: name, query: "type/" + name + "/"}
}

func (ix *docIndex) modulePlace(name string) hintPlace {
	return hintPlace{table: hint.Names, where: name, query: "module/" + name + "/"}
}

var barePlaces = []hintPlace{{table: hint.Names, where: hint.Identifier}, {table: hint.Names, where: hint.Import}}

// placesOf answers the places a name not found is read at — owner the dotted name's owner (fin.dated_rates, io),
// or, for a qualified name, its kind and owner — and the name itself: a type's or a module's places for a dotted or
// qualified name (an owner both a type and a module, regex, is both); the bare places for builtin/name; for a plain
// name (plain true) the bare places first, then every type and every module (rowsFor prefers a bare place's row).
func (ix *docIndex) placesOf(q string) (places []hintPlace, name string, plain bool) {
	if rest, ok := strings.CutPrefix(q, "type/"); ok {
		owner, name, _ := cutLast(rest, "/")
		if ix.byQName["type/"+owner] != nil {
			places = append(places, ix.typePlace(owner))
		}
		return places, name, false
	}
	if rest, ok := strings.CutPrefix(q, "module/"); ok {
		owner, name, _ := cutLast(rest, "/")
		if ix.byQName["module/"+owner] != nil {
			places = append(places, ix.modulePlace(owner))
		}
		return places, name, false
	}
	if name, ok := strings.CutPrefix(q, "builtin/"); ok {
		return barePlaces, name, false
	}
	if strings.Contains(q, "/") {
		return nil, q, false
	}
	owner, name, dotted := cutLast(q, ".")
	if dotted {
		if ix.byQName["type/"+owner] != nil {
			places = append(places, ix.typePlace(owner))
		}
		if ix.byQName["module/"+owner] != nil {
			places = append(places, ix.modulePlace(owner))
		}
		return places, name, false
	}
	places = slices.Clone(barePlaces)
	for _, t := range ix.ref.Types {
		places = append(places, ix.typePlace(t.Name))
	}
	for _, m := range ix.ref.Modules {
		places = append(places, ix.modulePlace(m.Name))
	}
	return places, name, true
}

// rowAt answers the row of p's table the language answers for name at p — the first that applies at p, every target
// existing there, and lists name (hint.Table.Lookup's row) — or nil.
func (ix *docIndex) rowAt(p hintPlace, name string) *hint.Row {
	has := ix.hasOn(p.typ)
	for i := range p.table {
		r := &p.table[i]
		if r.Applies(p.where, has) && slices.Contains(r.Written, name) {
			return r
		}
	}
	return nil
}

// rowMatch is a row the language answers for a name at a place.
type rowMatch struct {
	place hintPlace
	row   *hint.Row
}

// rowsFor answers the rows answering name at places, one per place at most: for a plain name (plain) the bare
// places' first match alone when there is one (the name as written), else every type's and module's.
func (ix *docIndex) rowsFor(places []hintPlace, name string, plain bool) []rowMatch {
	var ms []rowMatch
	for _, p := range places {
		if r := ix.rowAt(p, name); r != nil {
			if plain && p.query == "" {
				return []rowMatch{{p, r}}
			}
			ms = append(ms, rowMatch{p, r})
		}
	}
	return ms
}

// rowAdvice answers the hint of the rows ms (rowsFor) — the advice the language gives for the name there, never a
// target a row does not pair the name with:
//   - one advice (every row's text the same): that text, as the compiler and the runtime answer it, followed by the
//     name to pass to kavun doc for its target ("use keep_if; see kavun doc keep_if") when every row names ONE target,
//     the same, and that name finds it;
//   - several (the name means another thing on another type or module): where each is read, by its qualified
//     name, one per advice ("it depends where: kavun doc type/array/find or type/regex/find").
func (ix *docIndex) rowAdvice(ms []rowMatch, name string) string {
	var texts []string
	var places []string
	for _, m := range ms {
		if !slices.Contains(texts, m.row.Hint) {
			texts = append(texts, m.row.Hint)
			places = append(places, m.place.query+name)
		}
	}
	if len(texts) > 1 {
		if slices.Contains(places, name) { // a bare place has no qualified name of its own
			return ""
		}
		return hint.Fit("it depends where: kavun doc " + joinOr(places))
	}
	text := texts[0]
	target := ""
	for i, m := range ms {
		if len(m.row.Targets) != 1 || i > 0 && m.row.Targets[0] != target {
			return text
		}
		target = m.row.Targets[0]
	}
	typ := ""
	if len(ms) == 1 {
		typ = ms[0].place.typ
	}
	q := ix.targetQuery(typ, target)
	if q == "" {
		return text
	}
	// the name given must find (show, or list under Also) an entry the rows name
	shown, also := ix.lookup(q)
	found := slices.ContainsFunc(slices.Concat(shown, also), func(e *docEntry) bool {
		return slices.ContainsFunc(ms, func(m rowMatch) bool { return slices.Contains(ix.target(m.place.typ, target), e) })
	})
	if !found {
		return text
	}
	if h := hint.Fit(text + "; see kavun doc " + q); h != "" {
		return h
	}
	return text
}

// targetQuery answers the name to pass to kavun doc for a row's target on the type typ ("" for the rows of several
// types, or none): a builtin's name, a qualified target as it is written, a member as typ.member, else the member's
// own name (every member of that name).
func (ix *docIndex) targetQuery(typ, target string) string {
	if name, ok := strings.CutPrefix(target, hint.BuiltinTarget); ok {
		return name
	}
	if strings.Contains(target, ".") || typ == "" {
		return target
	}
	return typ + "." + target
}

// suggest answers the hint of a name lookup does not find, as the language answers an unknown name (internal/hint
// Table.Unknown's order) with kavun doc's names as the candidates, first that applies:
//   - a guide page (kavun:doc/embedding): its URL, when the reference links to that page;
//   - the advice of the hint tables' rows for the name where it is read (rowAdvice): a type's or a module's rows for
//     an owner's name (array.filter, type/array/filter, json.parse), the identifier and import rows for a plain name
//     (null → use undefined) or builtin/name, else every type's and module's;
//   - nothing for a name a row lists but does not apply to there (another language's name is no misspelling);
//   - did-you-mean over the reference's names (qualified ones for a qualified name);
//   - a row's written name one swapped pair away (lenght → length): that name's advice.
func (ix *docIndex) suggest(q string) string {
	q = strings.TrimPrefix(q, reference.LinkScheme)
	if h, ok := ix.guideHint(q); ok {
		return h
	}
	places, name, plain := ix.placesOf(q)
	if ms := ix.rowsFor(places, name, plain); len(ms) > 0 {
		return ix.rowAdvice(ms, name)
	}
	for _, p := range places {
		for i := range p.table {
			if r := &p.table[i]; r.Applies(p.where, nil) && slices.Contains(r.Written, name) {
				return ""
			}
		}
	}
	if strings.Contains(q, "/") {
		if h := hint.DidYouMean(q, slices.Sorted(maps.Keys(ix.byQName))); h != "" {
			return h
		}
	} else {
		candidates := map[string]bool{"builtins": true}
		for dn := range ix.byDName {
			candidates[dn] = true
		}
		for n := range ix.byName {
			candidates[n] = true
		}
		if h := hint.DidYouMean(q, slices.Sorted(maps.Keys(candidates))); h != "" {
			return h
		}
	}
	prefix := strings.TrimSuffix(q, name)
	for _, p := range places {
		for i := range p.table {
			r := &p.table[i]
			if !r.Applies(p.where, ix.hasOn(p.typ)) {
				continue
			}
			for _, w := range r.Written {
				if nearWritten(name, w) {
					return ix.suggest(prefix + w)
				}
			}
		}
	}
	return ""
}

// nearWritten reports whether name is a row's written name w through one swapped adjacent pair (lenght, length) —
// the rule of hint.Table.NearRow, asked of a table of w alone.
func nearWritten(name, w string) bool {
	return hint.Table{{ID: "w", Where: []string{hint.Anywhere}, Written: []string{w}, Hint: "w"}}.NearRow("", name, nil) != ""
}

// guideHint answers the hint of a qualified name that is a guide page beside the reference (doc/embedding): the
// page's URL under the reference's docs root — when the reference itself links to that page, so it is known to
// exist; ok false for any other name.
func (ix *docIndex) guideHint(q string) (string, bool) {
	t, err := reference.ParseLink(reference.LinkScheme + q)
	if err != nil || t.Kind != reference.OwnerDoc {
		return "", false
	}
	if ix.ref.Docs == "" || !ix.guidePages()[t.Owner] {
		return "", true
	}
	url := ix.ref.Docs + "/" + t.Owner + ".md"
	if t.Fragment != "" {
		if h := hint.Fit("a guide page, not an entry: " + url + "#" + t.Fragment); h != "" {
			return h, true
		}
	}
	return hint.Fit("a guide page, not an entry: " + url), true
}

// guidePages answers the guide pages the reference links to (kavun:doc/<page>), by name.
func (ix *docIndex) guidePages() map[string]bool {
	pages := map[string]bool{}
	note := func(md string) {
		for _, l := range reference.FindLinks(md) {
			if t, err := reference.ParseLink(l.Target); err == nil && t.Kind == reference.OwnerDoc {
				pages[t.Owner] = true
			}
		}
	}
	doc := func(d reference.Doc) {
		for _, b := range d {
			if b.Kind == reference.BlockText {
				note(b.Markdown)
			}
		}
	}
	for _, e := range ix.entries {
		note(e.summary)
		switch {
		case e.callable != nil:
			doc(e.callable.Doc)
		case e.constant != nil:
			doc(e.constant.Doc)
		case e.typ != nil:
			doc(e.typ.Doc)
		case e.module != nil:
			doc(e.module.Doc)
		case e.builtins != nil:
			doc(e.builtins.Doc)
		}
	}
	return pages
}

// cutLast cuts s around the last sep: fin.dated_rates.at → fin.dated_rates, at.
func cutLast(s, sep string) (before, after string, found bool) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):], true
	}
	return "", s, false
}

// joinOr joins names as did-you-mean does: "a", "a or b", "a, b or c".
func joinOr(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// search answers the lines of `kavun doc -k words…` (D-26): every entry whose qualified name, summary or foreign
// names hold every word, ignoring case, in D-24's order, as "qualified name — summary" — in parentheses after the
// name, the foreign names that hold a word its name and summary do not (the reason the entry is listed). The builtins block, which has no summary, is not listed.
func (ix *docIndex) search(words []string) []string {
	for i, w := range words {
		words[i] = strings.ToLower(w)
	}
	var lines []string
	for _, e := range ix.entries {
		if e.qname == "builtins" {
			continue
		}
		summary := plainSummary(e.summary)
		own := strings.ToLower(e.qname + "\n" + summary)
		hay := own + "\n" + strings.ToLower(strings.Join(e.foreign, "\n"))
		if !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(hay, w) }) {
			line := e.qname
			var marked []string
			for _, f := range e.foreign {
				lf := strings.ToLower(f)
				if slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(own, w) && strings.Contains(lf, w) }) {
					marked = append(marked, f)
				}
			}
			if len(marked) > 0 {
				line += " (" + strings.Join(marked, ", ") + ")"
			}
			lines = append(lines, line+" — "+summary)
		}
	}
	return lines
}

// inlineLink matches an inline Markdown link: [text](target).
var inlineLink = regexp.MustCompile(`\[([^\]]*)\]\([^)\s]*\)`)

// plainSummary answers a summary as one line of text: its links as their text, its line breaks as spaces.
func plainSummary(s string) string {
	s = inlineLink.ReplaceAllString(s, "$1")
	return strings.Join(strings.Fields(s), " ")
}

// markdown answers an entry as kavun doc shows it, Markdown: the same blocks as its page or its entry on the page
// docs/reference/ holds (kavun-docs), headed by its qualified name, its links shown as text says.
func (ix *docIndex) markdown(e *docEntry) string {
	var blocks []string
	block := func(s string) {
		if s != "" {
			blocks = append(blocks, s)
		}
	}
	text := ix.text
	doc := func(d reference.Doc) string {
		out := make(reference.Doc, len(d))
		for i, b := range d {
			if b.Kind == reference.BlockText {
				b.Markdown = text(b.Markdown)
			}
			out[i] = b
		}
		return out.Markdown()
	}
	entries := func(heading string, cs []reference.Callable) {
		block("## " + heading)
		var index []string
		for _, c := range cs {
			index = append(index, "- "+kavundocs.RenderSignature(c))
		}
		block(strings.Join(index, "\n"))
		for _, c := range cs {
			block("### " + kavundocs.RenderSignature(c))
			block(text(c.Summary))
			block(doc(c.Doc))
		}
	}
	block("# " + e.qname)
	switch {
	case e.callable != nil:
		block(kavundocs.RenderSignature(*e.callable))
		block(text(e.callable.Summary))
		block(doc(e.callable.Doc))
	case e.constant != nil:
		block(kavundocs.RenderConstant(*e.constant))
		block(text(e.constant.Summary))
		block(doc(e.constant.Doc))
	case e.typ != nil:
		t := e.typ
		block(text(t.Summary))
		block(doc(t.Doc))
		if len(t.Elements) > 0 {
			block("## " + kavundocs.ElementsHeading)
			var lines []string
			for _, el := range t.Elements {
				lines = append(lines, "- `"+t.Name+"."+el+"`")
			}
			block(strings.Join(lines, "\n"))
			block(text(kavundocs.EnumElementsNote))
		}
		if len(t.Members) > 0 {
			entries(kavundocs.MembersHeading, t.Members)
		}
	case e.module != nil:
		m := e.module
		block(text(m.Summary))
		block(text(kavundocs.GrantLine(m.Pure)))
		block(doc(m.Doc))
		entries(kavundocs.FunctionsHeading, m.Functions)
		if len(m.Constants) > 0 {
			block("## " + kavundocs.ConstantsHeading)
			cs := slices.SortedFunc(slices.Values(m.Constants), func(a, b reference.Constant) int { return strings.Compare(a.Name, b.Name) })
			var index []string
			for _, k := range cs {
				index = append(index, "- "+kavundocs.RenderConstant(k))
			}
			block(strings.Join(index, "\n"))
			for _, k := range cs {
				block("### " + kavundocs.RenderConstant(k))
				block(text(k.Summary))
				block(doc(k.Doc))
			}
		}
		var enums []string
		for _, t := range ix.ref.Types {
			if t.Module == m.Name && len(t.Elements) > 0 {
				enums = append(enums, fmt.Sprintf("- `%s` — `%s`: %s", t.Name, strings.Join(t.Elements, "`, `"), text(t.Summary)))
			}
		}
		if len(enums) > 0 {
			block("## " + kavundocs.EnumsHeading)
			block(strings.Join(enums, "\n"))
		}
	case e.builtins != nil:
		block(doc(e.builtins.Doc))
		entries(kavundocs.FunctionsHeading, e.builtins.Functions)
	}
	return strings.Join(blocks, "\n\n")
}

// text answers Markdown of the reference with its links as kavun doc shows them (D-25): a link into the reference,
// [text](kavun:type/array/splice), as its text followed by the qualified name to pass to kavun doc — text
// (`type/array/splice`), a heading's fragment dropped; a kavun:doc/ link to a guide page as a link to its URL
// under the reference's docs root (when it has one); any other link as it is. The name is written out rather than
// kept as a link's target: it is no URL, and a terminal renderer would show it as one.
func (ix *docIndex) text(md string) string {
	var names []string
	md = reference.ReplaceLinks(md, func(l reference.Link) string {
		name, ok := ix.docLink(l.Target)
		if !ok {
			return name
		}
		names = append(names, name)
		return fmt.Sprintf("\x00%d\x00", len(names)-1)
	})
	if names == nil {
		return md
	}
	var b strings.Builder
	next := 0
	for _, m := range nameLink.FindAllStringSubmatchIndex(md, -1) {
		n, _ := strconv.Atoi(md[m[4]:m[5]])
		b.WriteString(md[next:m[0]])
		b.WriteString(md[m[2]:m[3]] + " (`" + names[n] + "`)")
		next = m[1]
	}
	b.WriteString(md[next:])
	// a link of another form (an autolink, a link reference definition): the name in place of its target
	return nameMark.ReplaceAllStringFunc(b.String(), func(mark string) string {
		n, _ := strconv.Atoi(strings.Trim(mark, "\x00"))
		return names[n]
	})
}

var (
	// nameLink matches an inline link whose target text put a name mark in: [text](\x00n\x00).
	nameLink = regexp.MustCompile("\\[([^\\[\\]]*)\\]\\(\\s*<?\x00(\\d+)\x00>?\\)")
	// nameMark matches a name mark.
	nameMark = regexp.MustCompile("\x00\\d+\x00")
)

// docLink answers what kavun doc shows for a link's target: for a kavun: link into the reference the qualified name
// to pass to kavun doc (type/array/splice, builtin/range, module/fin) and true; for a kavun:doc/ link the guide
// page's URL under the reference's docs root (when it has one); any other target as it is.
func (ix *docIndex) docLink(target string) (string, bool) {
	if !strings.HasPrefix(target, reference.LinkScheme) {
		return target, false
	}
	t, err := reference.ParseLink(target)
	if err != nil {
		return target, false
	}
	if t.Kind == reference.OwnerDoc {
		if ix.ref.Docs == "" {
			return target, false
		}
		url := ix.ref.Docs + "/" + t.Owner + ".md"
		if t.Fragment != "" {
			url += "#" + t.Fragment
		}
		return url, false
	}
	t.Fragment = ""
	return strings.TrimPrefix(t.String(), reference.LinkScheme), true
}
