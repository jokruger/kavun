package ast_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
	"github.com/jokruger/kavun/internal/require"
)

// sourceFile adds src to a new file set as the scanner does — its lines and its source — and answers the file.
func sourceFile(name, src string) *ast.SourceFile {
	f := ast.NewFileSet().AddFile(name, -1, len(src))
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			f.AddLine(i + 1)
		}
	}
	f.SetSource([]byte(src))
	return f
}

// The column index (SetSource) answers what counting the line's prefix answers, at every offset: ASCII text, text
// with multi-octet characters and undecodable octets, lines longer than the index's stride, and an offset inside a
// character.
func TestSourceColumns(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("aé\xff日", 300) // 2 100 octets: several strides on one line
	for _, src := range []string{
		"",
		"x := 1\ny := 2\n",
		"s := \"日本\"; x := 1\n\xffé\n" + long + "\nend",
		long + long,
		strings.Repeat("a", 1000) + "é" + strings.Repeat("b", 1000),
	} {
		f := sourceFile("t", src)
		line := 0
		for off := 0; off <= len(src); off++ {
			if off > 0 && src[off-1] == '\n' && off < len(src) { // the file adds no line at its end (AddLine)
				line = off
			}
			want := utf8.RuneCountInString(src[line:off]) + 1
			got := f.Position(f.FileSetPos(off))
			require.Equal(t, want, got.Column, "offset %d", off)
			require.Equal(t, off, got.Offset)
		}
	}
}

// A byte order mark at the very start of a file is no character of its first line; one further on is a character.
func TestSourceColumnsBOM(t *testing.T) {
	t.Parallel()
	f := sourceFile("t", "\ufeffx := \ny\ufeff")
	require.Equal(t, 1, f.Position(f.FileSetPos(3)).Column) // 'x', right after the mark
	require.Equal(t, 6, f.Position(f.FileSetPos(8)).Column) // the end of line 1
	require.Equal(t, 2, f.Position(f.FileSetPos(10)).Column)
	require.Equal(t, 3, f.Position(f.FileSetPos(13)).Column) // after the second mark: a character
}

// SetSource keeps a copy: a caller that reuses its buffer afterwards changes no column.
func TestSourceCopied(t *testing.T) {
	t.Parallel()
	buf := []byte("s := \"é\"; x")
	f := ast.NewFileSet().AddFile("t", -1, len(buf))
	f.SetSource(buf)
	copy(buf, "s := \"ab\"; ") // 'é' (two octets) becomes two characters
	require.Equal(t, 11, f.Position(f.FileSetPos(11)).Column)
}

// An embedded file's positions are reported as the places in the enclosing file they were read from: offset o is
// Origin + o + the shifts below o.
func TestSourceEmbedded(t *testing.T) {
	t.Parallel()
	src := `x := f"{\"a\" + y}"`
	set := ast.NewFileSet()
	outer := set.AddFile("t", -1, len(src))
	outer.SetSource([]byte(src))
	text := `"a" + y` // the interpolation with its \" undone: one octet shorter at offsets 0 and 2
	inner := set.AddFile("<fstring>", -1, len(text))
	inner.SetSource([]byte(text))
	inner.Embed(outer.FileSetPos(8), []int{0, 2})
	for _, c := range []struct{ off, col int }{{0, 9}, {1, 11}, {2, 12}, {3, 14}, {6, 17}, {7, 18}} {
		p := set.Position(inner.FileSetPos(c.off))
		require.Equal(t, "t", p.Filename)
		require.Equal(t, c.col, p.Column, "offset %d", c.off)
	}
	require.Equal(t, outer.FileSetPos(16), inner.EnclosingPos(inner.FileSetPos(6)))
	require.Equal(t, pos.Pos(5), outer.EnclosingPos(5)) // a file of its own: unchanged
}

// BenchmarkColumnLongLine resolves positions spread over one long line of non-ASCII text (≈ 600 KB): with the
// column index each costs at most two strides of counting, not the line's prefix.
func BenchmarkColumnLongLine(b *testing.B) {
	src := "x := \"日\"; " + strings.Repeat("f := func(a) { return a + 1 }; ", 20_000)
	f := sourceFile("t", src)
	set := f.Set()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		for off := 0; off < len(src); off += len(src) / 1000 {
			_ = set.Position(f.FileSetPos(off))
		}
	}
}
