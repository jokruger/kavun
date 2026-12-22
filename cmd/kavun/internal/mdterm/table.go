package mdterm

import (
	"strings"

	east "github.com/yuin/goldmark/extension/ast"
)

// table renders a GFM table fitted to width: drawn with box lines (no style on them), a line between every two rows,
// each cell's text wrapped to its column, one space either side, aligned as the delimiter row says (left by
// default), the columns narrowed towards their widest word as far as needed. A table that cannot fit — its widest
// words and borders wider than width — is written as a list instead, one item per row, "header: cell" per column.
func (r *renderer) table(n *east.Table, width int) []line {
	var head [][]span
	var rows [][][]span
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		var cells [][]span
		for cell := c.FirstChild(); cell != nil; cell = cell.NextSibling() {
			cells = append(cells, r.inlines(cell, Style{}))
		}
		if _, ok := c.(*east.TableHeader); ok {
			for _, cell := range cells {
				for i := range cell {
					cell[i].style = merge(cell[i].style, tableHeadStyle)
				}
			}
			head = cells
			continue
		}
		rows = append(rows, cells)
	}
	cols := len(head)
	for _, row := range rows {
		cols = max(cols, len(row))
	}
	if cols == 0 {
		return nil
	}
	all := append([][][]span{head}, rows...)
	cell := func(row [][]span, c int) []span {
		if c < len(row) {
			return row[c]
		}
		return nil
	}

	// natural and narrowest widths of each column
	natural := make([]int, cols)
	narrow := make([]int, cols)
	for _, row := range all {
		for c := range cols {
			for _, l := range wrapProse(cell(row, c), 1<<30) {
				natural[c] = max(natural[c], l.width())
			}
			narrow[c] = max(narrow[c], wordsWidth(cell(row, c)))
		}
	}
	avail := width - (3*cols + 1) // │ x │ y │: a border and a space either side of each cell
	widths := fitColumns(natural, narrow, avail)
	if widths == nil {
		return r.tableList(head, rows, width)
	}

	align := func(c int) east.Alignment {
		if c < len(n.Alignments) {
			return n.Alignments[c]
		}
		return east.AlignNone
	}
	rule := func(left, mid, right string) line {
		var b strings.Builder
		b.WriteString(left)
		for c, w := range widths {
			if c > 0 {
				b.WriteString(mid)
			}
			b.WriteString(strings.Repeat("─", w+2))
		}
		b.WriteString(right)
		return plain(b.String())
	}
	out := []line{rule("┌", "┬", "┐")}
	for i, row := range all {
		if i > 0 {
			out = append(out, rule("├", "┼", "┤"))
		}
		out = append(out, r.tableRow(row, widths, align)...)
	}
	return append(out, rule("└", "┴", "┘"))
}

// tableRow answers the lines of one table row: each cell wrapped to its column's width and aligned in it, the
// cells top-aligned, a shorter cell filled with blank lines.
func (r *renderer) tableRow(row [][]span, widths []int, align func(int) east.Alignment) []line {
	cells := make([][]line, len(widths))
	height := 1
	for c, w := range widths {
		if c < len(row) {
			cells[c] = wrapCell(row[c], w)
		}
		height = max(height, len(cells[c]))
	}
	out := make([]line, height)
	for i := range out {
		var b strings.Builder
		b.WriteString("│")
		for c, w := range widths {
			var l line
			if i < len(cells[c]) {
				l = cells[c][i].trimRight()
			}
			gap := max(w-l.width(), 0)
			left := 0
			switch align(c) {
			case east.AlignRight:
				left = gap
			case east.AlignCenter:
				left = gap / 2
			}
			b.WriteString(" " + strings.Repeat(" ", left) + l.encode(r.opts.Color) + strings.Repeat(" ", gap-left) + " │")
		}
		out[i] = plain(b.String())
	}
	return out
}

// fitColumns answers the widths of columns whose text is natural cells wide unwrapped and narrow cells at its widest
// word, in avail cells all together: each its natural width when they all fit, else the narrowest widths with the
// rest of avail shared by the columns wrapped most; nil when even the narrowest do not fit.
func fitColumns(natural, narrow []int, avail int) []int {
	sum := func(xs []int) int {
		s := 0
		for _, x := range xs {
			s += x
		}
		return s
	}
	if sum(natural) <= avail {
		return natural
	}
	if sum(narrow) > avail {
		return nil
	}
	widths := append([]int(nil), narrow...)
	for left := avail - sum(widths); left > 0; left-- {
		best, deficit := -1, 0
		for c := range widths {
			if d := natural[c] - widths[c]; d > deficit {
				best, deficit = c, d
			}
		}
		if best < 0 {
			break
		}
		widths[best]++
	}
	return widths
}

// tableList renders a table's rows as a list, for a width the table cannot fit in.
func (r *renderer) tableList(head [][]span, rows [][][]span, width int) []line {
	var out []line
	for i, row := range rows {
		if i > 0 {
			out = append(out, nil)
		}
		for c, cell := range row {
			var spans []span
			if c < len(head) && len(head[c]) > 0 {
				spans = append(spans, head[c]...)
				spans = append(spans, span{text: ": ", style: tableHeadStyle})
			}
			spans = append(spans, cell...)
			marker := "  "
			if c == 0 {
				marker = "• "
			}
			for j, l := range wrapProse(spans, width-2) {
				if j == 0 {
					out = append(out, prefixed(plain(marker), l))
				} else {
					out = append(out, prefixed(plain("  "), l))
				}
			}
		}
	}
	return out
}
