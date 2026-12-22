package mdterm

import (
	"strconv"
	"strings"
)

// Color is a foreground colour: one of the 16 basic ANSI colours (its SGR code, 30–37 and 90–97), or none.
type Color uint8

// The basic colours used. The terminal maps each to its theme's own shade, so the output suits a dark or light
// background alike.
const (
	NoColor     Color = 0
	Red         Color = 31
	Green       Color = 32
	Yellow      Color = 33
	Blue        Color = 34
	Magenta     Color = 35
	Cyan        Color = 36
	BrightBlack Color = 90
)

// Style is how a piece of text is shown: a foreground colour and attributes, never a background.
type Style struct {
	FG        Color
	Bold      bool
	Faint     bool
	Italic    bool
	Underline bool
}

// sgr answers the Select Graphic Rendition parameters of s ("" for the plain style).
func (s Style) sgr() string {
	var p []string
	if s.Bold {
		p = append(p, "1")
	}
	if s.Faint {
		p = append(p, "2")
	}
	if s.Italic {
		p = append(p, "3")
	}
	if s.Underline {
		p = append(p, "4")
	}
	if s.FG != NoColor {
		p = append(p, strconv.Itoa(int(s.FG)))
	}
	return strings.Join(p, ";")
}

// span is a piece of text in one style. Its text holds no line break. A kept span (a code span) keeps its spaces as
// written: they are part of its word, and a line is broken at them only where the word is wider than the line.
type span struct {
	text  string
	style Style
	keep  bool
}

// line is one output line: spans, written left to right.
type line []span

// encode answers l as text: each styled span wrapped in its SGR sequence and a reset when color is on, the bare text
// otherwise. Trailing spaces are dropped.
func (l line) encode(color bool) string {
	var merged line
	for _, s := range l.trimRight() {
		if n := len(merged); n > 0 && merged[n-1].style == s.style {
			merged[n-1].text += s.text
			continue
		}
		merged = append(merged, s)
	}
	var b strings.Builder
	for _, s := range merged {
		if p := s.style.sgr(); color && p != "" && s.text != "" {
			b.WriteString("\x1b[" + p + "m" + s.text + "\x1b[0m")
		} else {
			b.WriteString(s.text)
		}
	}
	return b.String()
}

// trimRight answers l without trailing spaces.
func (l line) trimRight() line {
	for len(l) > 0 {
		last := l[len(l)-1]
		t := strings.TrimRight(last.text, " ")
		if t != "" {
			out := append(line(nil), l[:len(l)-1]...)
			return append(out, span{text: t, style: last.style})
		}
		l = l[:len(l)-1]
	}
	return l
}

// width answers the display width of l, in terminal cells.
func (l line) width() int {
	w := 0
	for _, s := range l {
		w += textWidth(s.text)
	}
	return w
}

// prefixed answers l after the spans of p.
func prefixed(p line, l line) line {
	return append(append(line(nil), p...), l...)
}

// plain answers a line of one unstyled span.
func plain(s string) line {
	return line{{text: s}}
}
