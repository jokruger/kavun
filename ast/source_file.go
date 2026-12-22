package ast

import (
	"bytes"
	"fmt"
	"sort"
	"unicode/utf8"

	"github.com/jokruger/kavun/internal/ast/pos"
)

// SourceFilePos represents a position information in the file.
//
// Column is a character column, starting at 1: the characters (Kavun symbols — a valid UTF-8 sequence counts one,
// each undecodable octet counts one) before the position on its line, plus one. It is counted from the file's
// source text, which only a file whose source is known in memory has (a file read by the scanner); without it —
// a program decoded from bytecode — Column is 0: unknown, and the position renders as file:line. Offset is always
// the byte offset in the file.
type SourceFilePos struct {
	Filename string // filename, if any
	Offset   int    // byte offset, starting at 0
	Line     int    // line number, starting at 1
	Column   int    // character column, starting at 1; 0 when unknown (the file's source text is not available)
}

// IsValid returns true if the position is valid.
func (p SourceFilePos) IsValid() bool {
	return p.Line > 0
}

// String returns a string in one of several forms:
//
//	file:line:column    valid position with file name
//	file:line           valid position with file name but no column (column == 0)
//	line:column         valid position without file name
//	line                valid position without file name and no column (column == 0)
//	file                invalid position with file name
//	-                   invalid position without file name
func (p SourceFilePos) String() string {
	s := p.Filename
	if p.IsValid() {
		if s != "" {
			s += ":"
		}
		s += fmt.Sprintf("%d", p.Line)
		if p.Column != 0 {
			s += fmt.Sprintf(":%d", p.Column)
		}
	}
	if s == "" {
		s = "-"
	}
	return s
}

// SourceFileSet represents a set of source files.
type SourceFileSet struct {
	Base     int           // base offset for the next file
	Files    []*SourceFile // list of files in the order added to the set
	LastFile *SourceFile   // cache of last file looked up
}

// NewFileSet creates a new file set.
func NewFileSet() *SourceFileSet {
	return &SourceFileSet{
		Base: 1, // 0 == NoPos
	}
}

// Size of all files in this set in bytes.
func (s *SourceFileSet) Size() (size int64) {
	for _, f := range s.Files {
		size += int64(f.Size)
	}
	return size
}

// AddFile adds a new file in the file set.
func (s *SourceFileSet) AddFile(filename string, base, size int) *SourceFile {
	if base < 0 {
		base = s.Base
	}
	if base < s.Base || size < 0 {
		panic("illegal base or size")
	}
	f := &SourceFile{
		set:   s,
		Name:  filename,
		Base:  base,
		Size:  size,
		Lines: []int{0},
	}
	base += size + 1 // +1 because EOF also has a position
	if base < 0 {
		panic("offset overflow (> 2G of source code in file set)")
	}

	// add the file to the file set
	s.Base = base
	s.Files = append(s.Files, f)
	s.LastFile = f
	return f
}

// File returns the file that contains the position p. If no such file is
// found (for instance for p == NoPos), the result is nil.
func (s *SourceFileSet) File(p pos.Pos) (f *SourceFile) {
	if p != pos.NoPos {
		f = s.file(p)
	}
	return
}

// Position converts a SourcePos p in the file-set into a SourceFilePos value. A position in an embedded file (the
// expression of an f-string's interpolation, Embed) is answered as the place in the enclosing file it was read from.
func (s *SourceFileSet) Position(p pos.Pos) (fpos SourceFilePos) {
	for p.IsValid() {
		f := s.file(p)
		if f == nil {
			return
		}
		if f.Origin == 0 {
			return f.position(p)
		}
		p = f.EnclosingPos(p)
	}
	return
}

func (s *SourceFileSet) file(p pos.Pos) *SourceFile {
	// common case: p is in last file
	f := s.LastFile
	if f != nil && f.Base <= int(p) && int(p) <= f.Base+f.Size {
		return f
	}

	// p is not in last file - search all files
	if i := searchFiles(s.Files, int(p)); i >= 0 {
		f := s.Files[i]

		// f.base <= int(p) by definition of searchFiles
		if int(p) <= f.Base+f.Size {
			s.LastFile = f // race is ok - s.last is only a cache
			return f
		}
	}
	return nil
}

func searchFiles(a []*SourceFile, x int) int {
	return sort.Search(len(a), func(i int) bool { return a[i].Base > x }) - 1
}

// SourceFile represents a source file.
type SourceFile struct {
	// SourceFile set for the file
	set *SourceFileSet
	// SourceFile name as provided to AddFile
	Name string
	// SourcePos value range for this file is [base...base+size]
	Base int
	// SourceFile size as provided to AddFile
	Size int
	// Lines contains the offset of the first character for each line
	// (the first entry is always 0)
	Lines []int

	// Origin is, for an embedded file (Embed) — the text of an f-string's interpolation, read by a parser of its
	// own —, the file-set position its offset 0 was read from in the enclosing file; 0 for a file of its own.
	Origin int
	// Shifts are, for an embedded file, its offsets (ascending) at which a byte of the enclosing text was dropped
	// when the text was read: an `\"` of the f-string body is the `"` at that offset. Offset o of the embedded
	// file was read from Origin + o + (the number of shifts below o).
	Shifts []int

	// src is the file's source text, kept in memory only (unexported: never encoded with the file set) to count a
	// position's character column when it is reported; nil when the source is not known (a decoded program).
	src []byte
	// ascii: src holds no octet ≥ 0x80, so a column is the byte column plus one
	ascii bool
	// marks: for a src that is not ASCII, the rune count at the first character boundary at or after every
	// markStride bytes (column counts at most markStride bytes); built once by SetSource, never written after it — a
	// file set is read concurrently by the VMs that share a program
	marks []srcMark
}

// srcMark is a point of the source text whose rune count is known: Runes characters precede byte offset Offset.
type srcMark struct {
	Offset, Runes int32
}

// markStride is the distance in bytes between two marks of a source text that is not ASCII.
const markStride = 256

// bom is the UTF-8 byte order mark; one at the very start of a file is no character of its first line.
var bom = []byte{0xEF, 0xBB, 0xBF}

// SetSource records a copy of src, the file's source text, which reported positions count their character columns
// from, and indexes it (one pass) so that counting a column reads a bounded part of a line. The scanner sets it
// when it reads the file. The text is kept in memory only: it is never encoded with the file set. Run it before
// the file set is shared: the file is not changed afterwards.
func (f *SourceFile) SetSource(src []byte) {
	f.src = bytes.Clone(src)
	if f.src == nil {
		f.src = []byte{}
	}
	f.ascii, f.marks = true, nil
	for _, b := range f.src {
		if b >= utf8.RuneSelf {
			f.ascii = false
			break
		}
	}
	if f.ascii {
		return
	}
	f.marks = make([]srcMark, 0, len(f.src)/markStride+1)
	f.marks = append(f.marks, srcMark{})
	next, runes := markStride, 0
	for i := 0; i < len(f.src); {
		if i >= next {
			f.marks = append(f.marks, srcMark{Offset: int32(i), Runes: int32(runes)})
			next = (i/markStride + 1) * markStride
		}
		if f.src[i] < utf8.RuneSelf {
			i++
		} else {
			_, n := utf8.DecodeRune(f.src[i:])
			i += n
		}
		runes++
	}
}

// Embed makes f an embedded file: its offset 0 was read from the file-set position origin of the enclosing file,
// and shifts are its offsets (ascending) at which one byte of the enclosing text was dropped (Shifts). Positions in
// f are then reported as the places in the enclosing file (SourceFileSet.Position).
func (f *SourceFile) Embed(origin pos.Pos, shifts []int) {
	f.Origin, f.Shifts = int(origin), shifts
}

// EnclosingPos answers the file-set position in the enclosing file that the position p of the embedded file f was
// read from (p itself when f is no embedded file).
func (f *SourceFile) EnclosingPos(p pos.Pos) pos.Pos {
	if f.Origin == 0 {
		return p
	}
	o := int(p) - f.Base
	return pos.Pos(f.Origin + o + sort.SearchInts(f.Shifts, o))
}

// Set returns SourceFileSet.
func (f *SourceFile) Set() *SourceFileSet {
	return f.set
}

// LineCount returns the current number of lines.
func (f *SourceFile) LineCount() int {
	return len(f.Lines)
}

// AddLine adds a new line.
func (f *SourceFile) AddLine(offset int) {
	i := len(f.Lines)
	if (i == 0 || f.Lines[i-1] < offset) && offset < f.Size {
		f.Lines = append(f.Lines, offset)
	}
}

// LineStart returns the position of the first character in the line.
func (f *SourceFile) LineStart(line int) pos.Pos {
	if line < 1 {
		panic("illegal line number (line numbering starts at 1)")
	}
	if line > len(f.Lines) {
		panic("illegal line number")
	}
	return pos.Pos(f.Base + f.Lines[line-1])
}

// FileSetPos returns the position in the file set.
func (f *SourceFile) FileSetPos(offset int) pos.Pos {
	if offset > f.Size {
		panic("illegal file offset")
	}
	return pos.Pos(f.Base + offset)
}

// Offset translates the file set position into the file offset.
func (f *SourceFile) Offset(p pos.Pos) int {
	if int(p) < f.Base || int(p) > f.Base+f.Size {
		panic("illegal SourcePos value")
	}
	return int(p) - f.Base
}

// Position translates the file set position into the file position: in f itself, also for an embedded file (Embed)
// — SourceFileSet.Position answers an embedded file's position in the enclosing file.
func (f *SourceFile) Position(p pos.Pos) (fpos SourceFilePos) {
	if p.IsValid() {
		if int(p) < f.Base || int(p) > f.Base+f.Size {
			panic("illegal SourcePos value")
		}
		fpos = f.position(p)
	}
	return
}

func (f *SourceFile) position(p pos.Pos) (fpos SourceFilePos) {
	offset := int(p) - f.Base
	fpos.Offset = offset
	fpos.Filename, fpos.Line, fpos.Column = f.unpack(offset)
	return
}

func (f *SourceFile) unpack(offset int) (filename string, line, column int) {
	filename = f.Name
	if i := searchInts(f.Lines, offset); i >= 0 {
		line = i + 1
		column = f.column(f.Lines[i], offset)
	}
	return
}

// column answers the 1-based character column of offset on the line starting at lineStart, counted from the
// source text (utf8.RuneCount: a valid sequence one, each undecodable octet one; a byte order mark at the start of
// the file none), or 0 when the source is not known. Run only when a position is reported; it reads at most
// 2 × markStride bytes (the index SetSource built).
func (f *SourceFile) column(lineStart, offset int) int {
	if f.src == nil || offset > len(f.src) || lineStart > offset {
		return 0
	}
	col := f.runesBefore(offset) - f.runesBefore(lineStart) + 1
	if lineStart == 0 && offset >= len(bom) && bytes.HasPrefix(f.src, bom) {
		col--
	}
	return col
}

// runesBefore answers the number of characters of src before byte offset x, from the nearest mark at or before it.
func (f *SourceFile) runesBefore(x int) int {
	if f.ascii {
		return x
	}
	i := sort.Search(len(f.marks), func(i int) bool { return int(f.marks[i].Offset) > x }) - 1
	m := f.marks[i] // marks[0] is offset 0
	return int(m.Runes) + utf8.RuneCount(f.src[m.Offset:x])
}

func searchInts(a []int, x int) int {
	// This function body is a manually inlined version of:
	//   return sort.Search(len(a), func(i int) bool { return a[i] > x }) - 1
	i, j := 0, len(a)
	for i < j {
		h := i + (j-i)/2 // avoid overflow when computing h
		// i ≤ h < j
		if a[h] <= x {
			i = h + 1
		} else {
			j = h
		}
	}
	return i - 1
}
