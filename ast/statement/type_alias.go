package statement

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// TypeAlias represents a type alias statement, `type number = int | float | decimal`: Name stands for Type in every
// type position after the statement, to the end of the block holding it. It declares no value.
type TypeAlias struct {
	TypePos pos.Pos // the word `type`
	Name    string
	NamePos pos.Pos
	Type    *ast.TypeExpr

	// Assign is the '='; NoPos when it is missing (`type n int`), a statement the compiler refuses — with the hint
	// writing the '=' where the statement written with it compiles.
	Assign pos.Pos
	// SoftPos is the first '?' written before a name of Type (`type opt = ?int`), which the compiler refuses: '?'
	// belongs to a declared name. NoPos when none is written.
	SoftPos pos.Pos
}

func (s *TypeAlias) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *TypeAlias) Pos() pos.Pos {
	return s.TypePos
}

// End returns the position of first character immediately after the node.
func (s *TypeAlias) End() pos.Pos {
	return s.Type.End()
}

func (s *TypeAlias) String() string {
	return "type " + s.Name + " = " + s.Type.String()
}
