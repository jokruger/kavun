// Package mdterm renders Markdown (CommonMark and GFM tables) for a terminal: headings, emphasis, lists, block
// quotes, tables and code blocks, word-wrapped to a width, in the 16 basic ANSI colours and no background — so the
// output follows the terminal's own theme, dark or light — or without colour at all. Kavun code blocks are coloured
// by Kavun's own scanner. Nothing is asked of the terminal.
package mdterm

import (
	"fmt"
	"strings"

	"github.com/yuin/goldmark"
	gast "github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Options say how Render renders.
type Options struct {
	Width int  // the width to wrap to, in terminal cells (MinWidth at least)
	Color bool // colour and attributes as SGR sequences; off: plain text
}

// MinWidth is the narrowest width Render wraps to; a narrower Options.Width is taken as it.
const MinWidth = 20

// The styles of the Markdown elements.
var (
	h1Style        = Style{FG: Magenta, Bold: true}
	h2Style        = Style{FG: Blue, Bold: true}
	h3Style        = Style{FG: Cyan, Bold: true}
	hStyle         = Style{Bold: true}
	codeSpanStyle  = Style{FG: Red}
	linkStyle      = Style{FG: Cyan, Underline: true}
	ruleStyle      = Style{Faint: true}
	quoteBarStyle  = Style{Faint: true}
	continueStyle  = Style{Faint: true}
	tableHeadStyle = Style{Bold: true}
)

var md = goldmark.New(goldmark.WithExtensions(extension.Table))

// Render answers the Markdown text src rendered for a terminal, ending in a line break.
func Render(src string, opts Options) string {
	if opts.Width < MinWidth {
		opts.Width = MinWidth
	}
	source := []byte(src)
	doc := md.Parser().Parse(text.NewReader(source))
	r := &renderer{src: source, opts: opts}
	lines := r.blocks(doc, opts.Width)
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.encode(opts.Color))
		b.WriteByte('\n')
	}
	return b.String()
}

type renderer struct {
	src  []byte
	opts Options
}

// blocks answers the block children of n rendered to width, a blank line between two blocks — none in a tight
// list's item.
func (r *renderer) blocks(n gast.Node, width int) []line {
	tight := false
	if item, ok := n.(*gast.ListItem); ok {
		if list, ok := item.Parent().(*gast.List); ok {
			tight = list.IsTight
		}
	}
	var out []line
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		ls := r.block(c, width)
		if len(ls) == 0 {
			continue
		}
		if len(out) > 0 && !tight {
			out = append(out, nil)
		}
		out = append(out, ls...)
	}
	return out
}

// block answers one block rendered to width.
func (r *renderer) block(n gast.Node, width int) []line {
	width = max(width, MinWidth/2)
	switch n := n.(type) {
	case *gast.Heading:
		return r.heading(n, width)
	case *gast.Paragraph, *gast.TextBlock:
		// a paragraph with no words (one that held only link reference definitions) is nothing at all
		ws := words(r.inlines(n, Style{}))
		if len(ws) == 0 {
			return nil
		}
		return wrapWords(ws, width)
	case *gast.Blockquote:
		bar := line{{text: "│ ", style: quoteBarStyle}}
		var out []line
		for _, l := range r.blocks(n, width-2) {
			out = append(out, prefixed(bar, l))
		}
		return out
	case *gast.List:
		return r.list(n, width)
	case *gast.ThematicBreak:
		return []line{{{text: strings.Repeat("─", width), style: ruleStyle}}}
	case *gast.FencedCodeBlock:
		lang := ""
		if n.Info != nil {
			lang, _, _ = strings.Cut(strings.TrimSpace(string(n.Info.Segment.Value(r.src))), " ")
		}
		return r.code(r.rawLines(n), lang, width)
	case *gast.CodeBlock:
		return r.code(r.rawLines(n), "", width)
	case *gast.HTMLBlock:
		code := r.rawLines(n)
		if n.HasClosure() {
			code += string(n.ClosureLine.Value(r.src))
		}
		var out []line
		for _, l := range plainLines(strings.TrimRight(code, "\n")) {
			out = append(out, wrapCode(l, width, nil)...)
		}
		return out
	case *east.Table:
		return r.table(n, width)
	default:
		if n.Type() == gast.TypeInline {
			return wrapProse(r.inline(n, Style{}), width)
		}
		return r.blocks(n, width)
	}
}

// rawLines answers the text of a block's lines as written.
func (r *renderer) rawLines(n gast.Node) string {
	var b strings.Builder
	segs := n.Lines()
	for i := range segs.Len() {
		s := segs.At(i)
		b.Write(s.Value(r.src))
	}
	return b.String()
}

// heading renders a heading: bold, coloured by level (1 magenta, 2 blue, 3 cyan, deeper the text colour); without
// colour its level is written as Markdown's #s.
func (r *renderer) heading(n *gast.Heading, width int) []line {
	st := hStyle
	switch n.Level {
	case 1:
		st = h1Style
	case 2:
		st = h2Style
	case 3:
		st = h3Style
	}
	spans := r.inlines(n, Style{})
	for i := range spans {
		spans[i].style = merge(spans[i].style, st)
	}
	if !r.opts.Color {
		spans = append([]span{{text: strings.Repeat("#", n.Level) + " "}}, spans...)
	}
	return wrapProse(spans, width)
}

// list renders a list: each item after its marker — • or its number — and indented by it.
func (r *renderer) list(n *gast.List, width int) []line {
	var markers []string
	for c, i := n.FirstChild(), 0; c != nil; c, i = c.NextSibling(), i+1 {
		if n.IsOrdered() {
			markers = append(markers, fmt.Sprintf("%d. ", n.Start+i))
		} else {
			markers = append(markers, "• ")
		}
	}
	mw := 0
	for _, m := range markers {
		mw = max(mw, textWidth(m))
	}
	var out []line
	for c, i := n.FirstChild(), 0; c != nil; c, i = c.NextSibling(), i+1 {
		if i > 0 && !n.IsTight {
			out = append(out, nil)
		}
		body := r.blocks(c, width-mw)
		if len(body) == 0 {
			body = []line{nil}
		}
		m := markers[i]
		if n.IsOrdered() {
			m = strings.Repeat(" ", mw-textWidth(m)) + m
		}
		out = append(out, prefixed(plain(m), body[0]))
		pad := plain(strings.Repeat(" ", mw))
		for _, l := range body[1:] {
			if len(l) == 0 {
				out = append(out, nil)
				continue
			}
			out = append(out, prefixed(pad, l))
		}
	}
	return out
}

// code renders a code block, indented by two spaces: Kavun code (info go, kavun or none) coloured by Kavun's scanner,
// any other plain. A line wider than the width is broken, its continuation marked ↪.
func (r *renderer) code(code, lang string, width int) []line {
	code = strings.TrimSuffix(code, "\n")
	var lines []line
	switch lang {
	case "", "go", "kavun":
		lines = highlightKavun(code)
	default:
		lines = plainLines(code)
	}
	indent := plain("  ")
	var out []line
	for _, l := range lines {
		lead := strings.Repeat(" ", leadingSpaces(l))
		cont := line{{text: lead}, {text: "↪ ", style: continueStyle}}
		for _, w := range wrapCode(l, width-2, cont) {
			out = append(out, prefixed(indent, w))
		}
	}
	return out
}

// leadingSpaces answers the count of spaces l starts with.
func leadingSpaces(l line) int {
	n := 0
	for _, s := range l {
		t := strings.TrimLeft(s.text, " ")
		n += len(s.text) - len(t)
		if t != "" {
			break
		}
	}
	return n
}

// inlines answers the inline children of n as spans in style st.
func (r *renderer) inlines(n gast.Node, st Style) []span {
	var out []span
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		out = append(out, r.inline(c, st)...)
	}
	return out
}

// inline answers one inline node as spans in style st (a line break is a span "\n").
func (r *renderer) inline(n gast.Node, st Style) []span {
	switch n := n.(type) {
	case *gast.Text:
		v := n.Segment.Value(r.src)
		if !n.IsRaw() {
			v = unescape(v)
		}
		out := []span{{text: string(v), style: st}}
		switch {
		case n.HardLineBreak():
			out = append(out, span{text: "\n", style: st})
		case n.SoftLineBreak():
			out = append(out, span{text: " ", style: st})
		}
		return out
	case *gast.String:
		v := n.Value
		if !n.IsRaw() && !n.IsCode() {
			v = unescape(v)
		}
		return []span{{text: string(v), style: st}}
	case *gast.CodeSpan:
		cs := merge(st, codeSpanStyle)
		var b strings.Builder
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			switch t := c.(type) {
			case *gast.Text:
				b.Write(t.Segment.Value(r.src))
			case *gast.String:
				b.Write(t.Value)
			}
		}
		// its text as written: goldmark has already stripped the one space at either end (when both are there and
		// the text is not all spaces); a line ending is a space
		return []span{{text: strings.ReplaceAll(b.String(), "\n", " "), style: cs, keep: true}}
	case *gast.Emphasis:
		inner := st
		if n.Level >= 2 {
			inner.Bold = true
		} else {
			inner.Italic = true
		}
		return r.inlines(n, inner)
	case *gast.Link:
		out := r.inlines(n, st)
		dest := string(n.Destination)
		if dest != "" && !strings.HasPrefix(dest, "#") && dest != plainText(out) {
			out = append(out, span{text: " (", style: st}, span{text: dest, style: merge(st, linkStyle)}, span{text: ")", style: st})
		}
		return out
	case *gast.AutoLink:
		return []span{{text: string(n.URL(r.src)), style: merge(st, linkStyle)}}
	case *gast.Image:
		out := r.inlines(n, st)
		if dest := string(n.Destination); dest != "" {
			out = append(out, span{text: " (", style: st}, span{text: dest, style: merge(st, linkStyle)}, span{text: ")", style: st})
		}
		return out
	case *gast.RawHTML:
		var b strings.Builder
		for i := range n.Segments.Len() {
			s := n.Segments.At(i)
			b.Write(s.Value(r.src))
		}
		return []span{{text: b.String(), style: st}}
	default:
		return r.inlines(n, st)
	}
}

// unescape answers Markdown text with its backslash escapes and character references resolved.
func unescape(v []byte) []byte {
	return util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(v)))
}

// plainText answers the text of spans.
func plainText(spans []span) string {
	var b strings.Builder
	for _, s := range spans {
		b.WriteString(s.text)
	}
	return b.String()
}

// merge answers the style inner within outer: inner's colour where it has one, the attributes of both.
func merge(outer, inner Style) Style {
	s := outer
	if inner.FG != NoColor {
		s.FG = inner.FG
	}
	s.Bold = s.Bold || inner.Bold
	s.Faint = s.Faint || inner.Faint
	s.Italic = s.Italic || inner.Italic
	s.Underline = s.Underline || inner.Underline
	return s
}
