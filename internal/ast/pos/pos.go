// Package pos holds the source position the parser, the AST and the compiler share: a leaf, so neither the parser
// nor the AST depends on the runtime (core re-exports it as core.Pos / core.NoPos).
package pos

// Pos is a position in a file set: the file's base plus the byte offset in it (see ast.SourceFileSet); NoPos is no
// position.
type Pos int

// NoPos is the zero Pos: no position.
const NoPos Pos = 0

// IsValid reports whether p is a position (not NoPos).
func (p Pos) IsValid() bool {
	return p != NoPos
}
