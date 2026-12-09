package statement

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Branch represents a branch statement.
type Branch struct {
	Token    token.Token
	TokenPos pos.Pos
	Label    ast.Identifier
}

func (s *Branch) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *Branch) Pos() pos.Pos {
	return s.TokenPos
}

// End returns the position of first character immediately after the node.
func (s *Branch) End() pos.Pos {
	if s.Label != nil {
		return s.Label.End()
	}

	return pos.Pos(int(s.TokenPos) + len(s.Token.String()))
}

func (s *Branch) String() string {
	if s.Label != nil {
		t := s.Label.String()
		if t != "" {
			return s.Token.String() + " " + t
		}
	}
	return s.Token.String()
}
