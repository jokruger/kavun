package statement

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Defer represents a defer statement.
type Defer struct {
	DeferPos pos.Pos
	Call     ast.Expression
}

func (s *Defer) StatementNode() {}

func (s *Defer) Pos() pos.Pos {
	return s.DeferPos
}

func (s *Defer) End() pos.Pos {
	return s.Call.End()
}

func (s *Defer) String() string {
	return "defer " + s.Call.String()
}
