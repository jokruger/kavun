package statement

import "github.com/jokruger/kavun/internal/ast/pos"

// Invalid represents invalid statement.
type Invalid struct {
	From pos.Pos
	To   pos.Pos
}

func (s *Invalid) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *Invalid) Pos() pos.Pos {
	return s.From
}

// End returns the position of first character immediately after the node.
func (s *Invalid) End() pos.Pos {
	return s.To
}

func (s *Invalid) String() string {
	return "<bad statement>"
}
