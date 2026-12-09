package statement

import "github.com/jokruger/kavun/internal/ast/pos"

// Empty represents an empty statement.
type Empty struct {
	Semicolon pos.Pos
	Implicit  bool
}

func (s *Empty) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *Empty) Pos() pos.Pos {
	return s.Semicolon
}

// End returns the position of first character immediately after the node.
func (s *Empty) End() pos.Pos {
	if s.Implicit {
		return s.Semicolon
	}
	return s.Semicolon + 1
}

func (s *Empty) String() string {
	return ";"
}
