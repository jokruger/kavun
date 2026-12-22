package mdterm

import (
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

// textWidth answers the display width of plain text (no escape sequences), in terminal cells.
func textWidth(s string) int {
	return ansi.StringWidth(s)
}

// word is a run of text with no breakable space in it, possibly in several styles (`x`, is two spans); hardBreak
// marks the place of a hard line break instead of a word. A word holding a code span's spaces is spaced: it is
// broken at those spaces only where it is wider than the line.
type word struct {
	spans     line
	hardBreak bool
	spaced    bool
}

// isBreakSpace reports whether prose may be broken at r: a space other than a no-break space.
func isBreakSpace(r rune) bool {
	switch r {
	case '\u00a0', '\u2007', '\u202f': // no-break, figure and narrow no-break space
		return false
	}
	return unicode.IsSpace(r)
}

// words splits inline spans at their spaces into words; a "\n" is a hard line break. The spaces of a kept span (a
// code span) belong to its word.
func words(spans []span) []word {
	var out []word
	var cur line
	spaced := false
	flush := func() {
		if len(cur) > 0 {
			out = append(out, word{spans: cur, spaced: spaced})
			cur, spaced = nil, false
		}
	}
	add := func(r rune, st Style) {
		if n := len(cur); n > 0 && cur[n-1].style == st {
			cur[n-1].text += string(r)
			return
		}
		cur = append(cur, span{text: string(r), style: st})
	}
	for _, s := range spans {
		for _, r := range s.text {
			switch {
			case r == '\n':
				flush()
				out = append(out, word{hardBreak: true})
			case s.keep && r == ' ':
				add(r, s.style)
				spaced = true
			case isBreakSpace(r):
				flush()
			default:
				add(r, s.style)
			}
		}
	}
	flush()
	return out
}

// wrapProse fills lines of at most width cells with the words of spans, one space between words; a word wider than
// width stands alone on its line (it is never broken), but a spaced one is broken at its spaces.
func wrapProse(spans []span, width int) []line {
	return wrapWords(words(spans), width)
}

// wrapCell is wrapProse for a table's cell: a word wider than width, which the column was not fitted to (a URL), is
// broken at its last space that fits, else at the width.
func wrapCell(spans []span, width int) []line {
	var ws []word
	for _, w := range words(spans) {
		for !w.hardBreak && w.spans.width() > width {
			head, tail := cutLine(w.spans, width)
			ws = append(ws, word{spans: head.trimRight()}, word{hardBreak: true})
			w.spans = trimLeftSpaces(tail)
		}
		ws = append(ws, w)
	}
	return wrapWords(ws, width)
}

// wrapWords fills lines of at most width cells with words, one space between them. A word wider than width stands
// alone on its line; a spaced one (a code span) is broken at its spaces instead, its first piece filling the rest
// of the current line, and only a piece wider than width between two spaces stands alone.
func wrapWords(ws []word, width int) []line {
	var lines []line
	var cur line
	curW := 0
	newLine := func() {
		lines = append(lines, cur)
		cur, curW = nil, 0
	}
	lead := func() int { // the cells taken on the current line before the next word
		if curW > 0 {
			return curW + 1
		}
		return 0
	}
	put := func(spans line) {
		if curW > 0 {
			// a space inside a styled run (`a b`) keeps the run's style
			sp := span{text: " "}
			if prev := cur[len(cur)-1].style; prev == spans[0].style {
				sp.style = prev
			}
			cur = append(cur, sp)
			curW++
		}
		cur = append(cur, spans...)
		curW += spans.width()
	}
	for _, w := range ws {
		if w.hardBreak {
			newLine()
			continue
		}
		spans := w.spans
		for w.spaced && lead()+spans.width() > width {
			if spans.width() <= width {
				newLine() // it fits a line of its own: unbroken
				break
			}
			if head, tail, ok := cutAtSpace(spans, width-lead(), true); ok {
				put(head)
				newLine()
				spans = tail
				continue
			}
			if curW > 0 {
				newLine()
				continue
			}
			head, tail, ok := cutAtSpace(spans, width, false)
			if !ok {
				break
			}
			put(head) // its first piece is wider than the line: alone
			newLine()
			spans = tail
		}
		if curW > 0 && curW+1+spans.width() > width {
			newLine()
		}
		put(spans)
	}
	if len(cur) > 0 || len(lines) == 0 {
		lines = append(lines, cur)
	}
	return lines
}

// wordsWidth answers the width of the widest word of spans but a URL — of a spaced word, its widest piece between
// spaces: the narrowest width wrapCell fits them in without breaking a word other than a URL.
func wordsWidth(spans []span) int {
	m := 0
	for _, w := range words(spans) {
		for _, piece := range strings.Split(plainText(w.spans), " ") {
			if !strings.Contains(piece, "://") {
				m = max(m, textWidth(piece))
			}
		}
	}
	return m
}

// wrapCode breaks one line of code into lines of at most width cells, keeping its spaces as they are: at the last
// space that fits, else (a token wider than the line) at the width itself. Each continuation line starts with cont.
func wrapCode(l line, width int, cont line) []line {
	contW := cont.width()
	if width-contW < 8 {
		cont, contW = nil, 0
	}
	var lines []line
	var pre line
	avail := width
	for {
		if l.width() <= avail {
			lines = append(lines, prefixed(pre, l))
			break
		}
		head, tail := cutLine(l, avail)
		lines = append(lines, prefixed(pre, head))
		if l = trimLeftSpaces(tail); l.width() == 0 {
			break
		}
		pre, avail = cont, width-contW
	}
	return lines
}

// cell is one grapheme cluster of a line: its text, the index of its span and its width.
type cell struct {
	text string
	si   int
	w    int
}

// cells answers the grapheme clusters of l.
func (l line) cells() []cell {
	var cs []cell
	for si, s := range l {
		g := uniseg.NewGraphemes(s.text)
		for g.Next() {
			cs = append(cs, cell{g.Str(), si, g.Width()})
		}
	}
	return cs
}

// join answers cells of l as a line, each in its span's style.
func (l line) join(cs []cell) line {
	var out line
	for _, c := range cs {
		st := l[c.si].style
		if n := len(out); n > 0 && out[n-1].style == st {
			out[n-1].text += c.text
			continue
		}
		out = append(out, span{text: c.text, style: st})
	}
	return out
}

// cutLine cuts l at most width cells in: after the last space that leaves a non-empty head, else at width.
func cutLine(l line, width int) (head, tail line) {
	cells := l.cells()
	w, cut, lastSpace, text := 0, 0, -1, false
	for i, c := range cells {
		if w+c.w > width {
			break
		}
		w += c.w
		cut = i + 1
		if c.text != " " {
			text = true
		} else if text {
			lastSpace = i + 1
		}
	}
	if cut < len(cells) && cells[cut].text != " " && lastSpace > 0 {
		cut = lastSpace
	}
	if cut == 0 {
		cut = 1 // a cell wider than the line: it still makes progress
	}
	return l.join(cells[:cut]), l.join(cells[cut:])
}

// cutAtSpace cuts l at a space with text on both sides, the spaces there dropped: the last one leaving a head of at
// most width cells, else — unless strict — the first one; ok is false when there is no such space.
func cutAtSpace(l line, width int, strict bool) (head, tail line, ok bool) {
	cells := l.cells()
	first, last := -1, -1 // the first and last cells of text
	for i, c := range cells {
		if c.text != " " {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	at, w := -1, 0
	for i, c := range cells {
		if i > first && i < last && c.text == " " && cells[i-1].text != " " {
			if w <= width {
				at = i
			} else if !strict && at < 0 {
				at = i
				break
			} else {
				break
			}
		}
		w += c.w
	}
	if at < 0 {
		return nil, l, false
	}
	return l.join(cells[:at]), trimLeftSpaces(l.join(cells[at:])), true
}

// trimLeftSpaces answers l without leading spaces.
func trimLeftSpaces(l line) line {
	for len(l) > 0 {
		t := strings.TrimLeft(l[0].text, " ")
		if t != "" {
			return prefixed(line{{text: t, style: l[0].style}}, l[1:])
		}
		l = l[1:]
	}
	return l
}
