package statement

import (
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Branch represents a branch statement.
type Branch struct {
	Token    token.Token
	TokenPos pos.Pos
}

func (s *Branch) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *Branch) Pos() pos.Pos {
	return s.TokenPos
}

// End returns the position of first character immediately after the node.
func (s *Branch) End() pos.Pos {
	return pos.Pos(int(s.TokenPos) + len(s.Token.String()))
}

func (s *Branch) String() string {
	return s.Token.String()
}
