package mdterm

import (
	"regexp"
	"strings"
	"testing"

	"github.com/jokruger/kavun/internal/require"
)

var sgrSeq = regexp.MustCompile("\x1b\\[[0-9;]*m")

func strip(s string) string { return sgrSeq.ReplaceAllString(s, "") }

// sgr answers text in the style's SGR sequence, as Render writes a styled span.
func sgr(st Style, text string) string { return "\x1b[" + st.sgr() + "m" + text + "\x1b[0m" }

func render(md string, width int, color bool) string {
	return Render(md, Options{Width: width, Color: color})
}

// Headings are bold and coloured by level; without colour their level is written as #s.
func TestHeadings(t *testing.T) {
	t.Parallel()
	md := "# One\n\n## Two\n\n### Three\n\n#### Four"
	out := render(md, 80, true)
	for _, want := range []string{sgr(h1Style, "One"), sgr(h2Style, "Two"), sgr(h3Style, "Three"), sgr(hStyle, "Four")} {
		require.True(t, strings.Contains(out, want), "%q in %q", want, out)
	}
	require.Equal(t, "# One\n\n## Two\n\n### Three\n\n#### Four\n", render(md, 80, false))
}

// Emphasis, strong, inline code and links.
func TestInline(t *testing.T) {
	t.Parallel()
	out := render("a *b* **c** `d e` [f](https://x.y) [g](#frag) <https://z.w> \\*h\\* &amp;", 80, true)
	for _, want := range []string{
		sgr(Style{Italic: true}, "b"), sgr(Style{Bold: true}, "c"), sgr(codeSpanStyle, "d e"),
		"f (" + sgr(linkStyle, "https://x.y") + ")", " g ", sgr(linkStyle, "https://z.w"), "*h* &",
	} {
		require.True(t, strings.Contains(out, want), "%q in %q", want, out)
	}
	require.Equal(t, "a b c d e f (https://x.y) g https://z.w *h* &\n",
		render("a *b* **c** `d e` [f](https://x.y) [g](#frag) <https://z.w> \\*h\\* &amp;", 80, false))
}

// Paragraphs are wrapped to the width; a hard line break is kept; a word wider than the width stands alone.
func TestWrap(t *testing.T) {
	t.Parallel()
	require.Equal(t, "one two three four\nfive six seven\n", render("one two three four five six seven", 20, false))
	require.Equal(t, "one\ntwo\n", render("one  \ntwo", 20, false))
	long := strings.Repeat("x", 30)
	require.Equal(t, "a\n"+long+"\nb\n", render("a "+long+" b", 20, false))
	// a styled run keeps its style across the space between its words, and the line ends reset
	out := render("`aaaa bbbb cccc dddd eeee ffff`", 20, true)
	require.Equal(t, sgr(codeSpanStyle, "aaaa bbbb cccc dddd")+"\n"+sgr(codeSpanStyle, "eeee ffff")+"\n", out)
}

// Lists: bullets and numbers, nested and indented, items wrapped under their text; a loose list's items apart.
func TestLists(t *testing.T) {
	t.Parallel()
	md := "- one\n- two words that wrap\n  - nested\n  - again\n- three\n\n8. eight\n9. nine\n10. ten"
	want := "• one\n• two words that\n  wrap\n  • nested\n  • again\n• three\n\n 8. eight\n 9. nine\n10. ten\n"
	require.Equal(t, want, render(md, 20, false))
	require.Equal(t, "• a\n\n• b\n", render("- a\n\n- b", 20, false))
}

// Block quotes carry a bar; a thematic break spans the width.
func TestQuoteAndRule(t *testing.T) {
	t.Parallel()
	require.Equal(t, "│ quoted text that\n│ wraps\n\n"+strings.Repeat("─", 20)+"\n", render("> quoted text that wraps\n\n---", 20, false))
}

// A table is drawn fitted to the width, its cells wrapped; one too wide for it becomes a list.
func TestTable(t *testing.T) {
	t.Parallel()
	md := "| op | meaning |\n| --- | --- |\n| `+` | concatenation of the text content |\n| `*` | repeat |"
	want := strings.Join([]string{
		"┌────┬────────────────────┐",
		"│ op │ meaning            │",
		"├────┼────────────────────┤",
		"│ +  │ concatenation of   │",
		"│    │ the text content   │",
		"├────┼────────────────────┤",
		"│ *  │ repeat             │",
		"└────┴────────────────────┘",
	}, "\n") + "\n"
	require.Equal(t, want, render(md, 27, false))
	out := render(md, 80, true)
	require.True(t, strings.Contains(out, sgr(tableHeadStyle, "op")), out)
	require.True(t, strings.Contains(out, sgr(codeSpanStyle, "+")), out)
	for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		require.True(t, textWidth(strip(l)) <= 80, "%q", l)
	}

	// its words and borders wider than the width: a list
	want = "• op: +\n  meaning:\n  concatenation of\n  the text content\n\n• op: *\n  meaning: repeat\n"
	require.Equal(t, want, render(md, 20, false))
}

// Table cells: wide symbols (CJK, emoji) take two cells each, a wrapped cell's lines are aligned in its column, the
// shorter cells of a row filled with blank lines, and the delimiter row's alignment is kept — a wrapped header too.
func TestTableCells(t *testing.T) {
	t.Parallel()
	md := "| name | value you get | n |\n|:--|:-:|--:|\n| 漢字 | 😀 ok | 1 |\n| long words wrapped here | x | 22 |"
	want := strings.Join([]string{
		"┌────────────────┬───────┬────┐",
		"│ name           │ value │  n │",
		"│                │  you  │    │",
		"│                │  get  │    │",
		"├────────────────┼───────┼────┤",
		"│ 漢字           │ 😀 ok │  1 │",
		"├────────────────┼───────┼────┤",
		"│ long words     │   x   │ 22 │",
		"│ wrapped here   │       │    │",
		"└────────────────┴───────┴────┘",
	}, "\n") + "\n"
	require.Equal(t, want, render(md, 31, false))
	// every line of the table as wide as its borders; in colour the borders carry no style
	out := render(md, 31, true)
	for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		require.Equal(t, 31, textWidth(strip(l)))
		require.True(t, strings.HasPrefix(l, "│") || strings.HasPrefix(l, "┌") || strings.HasPrefix(l, "├") ||
			strings.HasPrefix(l, "└"), "%q", l)
	}
	require.True(t, strings.Contains(out, "│ "+sgr(tableHeadStyle, "value")+" │"), out)
}

// Kavun code (info go, kavun or none) is coloured by Kavun's scanner: keywords, literals, comments, type names.
func TestKavunCode(t *testing.T) {
	t.Parallel()
	md := "```go\nfunc f(int n) { if n > 0 { return \"yes\" } } // c\nx := [1, 2.5, true, re\"a+\", 'r']\n```"
	out := render(md, 80, true)
	for _, want := range []string{
		sgr(keywordStyle, "func"), sgr(keywordStyle, "if"), sgr(keywordStyle, "return"), sgr(typeStyle, "int"),
		sgr(stringStyle, `"yes"`), sgr(commentStyle, "// c"), sgr(numberStyle, "1"), sgr(numberStyle, "2.5"),
		sgr(constantStyle, "true"), sgr(stringStyle, `re"a+"`), sgr(stringStyle, "'r'"),
	} {
		require.True(t, strings.Contains(out, want), "%q in %q", want, out)
	}
	require.Equal(t, "  func f(int n) { if n > 0 { return \"yes\" } } // c\n  x := [1, 2.5, true, re\"a+\", 'r']\n",
		render(md, 80, false))
	for _, info := range []string{"", "kavun", "go norun a fragment"} {
		out := render("```"+info+"\nif x\n```", 80, true)
		require.True(t, strings.Contains(out, sgr(keywordStyle, "if")), "%q: %q", info, out)
	}
	// another language: plain
	require.Equal(t, "  if x \"s\"\n", render("```python\nif x \"s\"\n```", 80, true))
}

// Code the scanner refuses is coloured up to where it refuses, the rest plain — never a panic.
func TestMalformedCode(t *testing.T) {
	t.Parallel()
	out := render("```go\nif x := \"open\nfunc y\n```", 80, true)
	require.True(t, strings.Contains(out, sgr(keywordStyle, "if")), out)
	require.True(t, strings.Contains(out, "\"open\n  func y\n"), "plain after the error: %q", out)
	for _, code := range []string{"\"", "`", "'", "'ab'", "re\"(\"", "b'\\xzz'", "\x00", "f\"{", "1e", "0x", "\xff\xfe", "/*"} {
		out := render("```go\n"+code+"\n```", 80, true)
		require.True(t, strings.Contains(strip(out), strings.TrimSpace(code)), "%q: %q", code, out)
	}
}

// A code line wider than the width is broken at a space, its continuation marked; a token wider than the line is
// broken at the width.
func TestCodeWrap(t *testing.T) {
	t.Parallel()
	out := render("```text\n    aaaa bbbb cccc dddd eeee\n"+strings.Repeat("z", 30)+"\n```", 20, false)
	want := "      aaaa bbbb cccc\n      ↪ dddd eeee\n  zzzzzzzzzzzzzzzzzz\n  ↪ zzzzzzzzzzzz\n"
	require.Equal(t, want, out)
	// a token wider than the line after a break: broken at the width, every piece after the continuation mark
	out = render("```text\na "+strings.Repeat("z", 40)+"\n```", 20, false)
	want = "  a\n  ↪ zzzzzzzzzzzzzzzz\n  ↪ zzzzzzzzzzzzzzzz\n  ↪ zzzzzzzz\n"
	require.Equal(t, want, out)
}

// Colour off: no escape sequence at all; colour on: only SGR sequences of the 16 basic colours and attributes.
func TestPalette(t *testing.T) {
	t.Parallel()
	md := "# h\n\n*a* **b** `c` [d](https://e)\n\n> q\n\n- l\n\n| x | y |\n|---|---|\n| 1 | 2 |\n\n```go\nx := \"s\" // c\n```\n\n---"
	require.True(t, !strings.Contains(render(md, 40, false), "\x1b"))
	out := render(md, 40, true)
	require.True(t, strings.Contains(out, "\x1b["))
	allowed := regexp.MustCompile(`^(0|1|2|3|4|3[0-7]|9[0-7])$`)
	for _, seq := range sgrSeq.FindAllString(out, -1) {
		for _, p := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(seq, "\x1b["), "m"), ";") {
			require.True(t, allowed.MatchString(p), "%q", seq)
		}
	}
	require.True(t, !strings.Contains(sgrSeq.ReplaceAllString(out, ""), "\x1b"), "only SGR sequences")
}

// A paragraph that held only link reference definitions renders nothing: no blank lines in its place.
func TestLinkReferenceDefinition(t *testing.T) {
	t.Parallel()
	require.Equal(t, "a\n\nb\n", render("a\n\n[r]: https://ref.example/\n\nb", 20, false))
	require.Equal(t, "a\n\nsee x (https://ref.example/)\n",
		render("a\n\n[r]: https://ref.example/\n\nsee [x][r]", 40, false))
	require.Equal(t, "", render("[r]: https://ref.example/", 20, false))
}

// A code span keeps its text as written: its interior spaces, one space stripped at either end when both are there,
// a line ending as a space. It is one unit where it fits, broken at its spaces only when wider than the line.
func TestCodeSpanSpacing(t *testing.T) {
	t.Parallel()
	require.Equal(t, "x  =  1 and `a` b   c\n", render("`x  =  1` and `` `a` `` b `  c`", 40, false))
	require.Equal(t, "a b\n", render("`a\nb`", 40, false))
	// moved whole to the next line where it fits there
	require.Equal(t, "see the\nx  =  1  +  2\n", render("see the `x  =  1  +  2`", 20, false))
	// wider than the line: its first piece fills the line, then broken at its spaces, kept spaces inside the pieces
	out := render("see `aaaa  bbbb cccc dddd eeee ffff gggg hhhh`", 20, false)
	require.Equal(t, "see aaaa  bbbb cccc\ndddd eeee ffff gggg\nhhhh\n", out)
	// a piece wider than the line between two spaces stands alone
	long := strings.Repeat("z", 25)
	require.Equal(t, "a\n"+long+"\nb c\n", render("a `"+long+" b c`", 20, false))
	// in colour, one span per line
	out = render("`aaaa  bbbb cccc dddd eeee`", 20, true)
	require.Equal(t, sgr(codeSpanStyle, "aaaa  bbbb cccc dddd")+"\n"+sgr(codeSpanStyle, "eeee")+"\n", out)
	// a table: the column narrows to the code span's widest piece, its spaces kept
	md := "| a | b |\n|---|---|\n| `x  y` | `p  q r` |"
	require.True(t, strings.Contains(render(md, 40, false), "│ x  y │ p  q r │"), render(md, 40, false))
}

// A no-break space is never a place to break a line, and stays a space glyph.
func TestNoBreakSpace(t *testing.T) {
	t.Parallel()
	require.Equal(t, "aaaa bbbb cccc\ndddd\u00a0eeee\n", render("aaaa bbbb cccc dddd&nbsp;eeee", 20, false))
	require.Equal(t, "aaaa bbbb cccc\ndddd\u00a0eeee\n", render("aaaa bbbb cccc dddd\u00a0eeee", 20, false))
	require.Equal(t, 9, textWidth("cccc\u00a0dddd"))
}

// In Kavun code a number and a builtin type name are told apart by colour.
func TestKavunNumberAndTypeColours(t *testing.T) {
	t.Parallel()
	require.True(t, numberStyle != typeStyle)
	out := render("```go\nint n = 42\n```", 40, true)
	require.True(t, strings.Contains(out, sgr(Style{FG: Cyan}, "int")), out)
	require.True(t, strings.Contains(out, sgr(Style{FG: Yellow}, "42")), out)
}
