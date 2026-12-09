package scalar

import (
	"github.com/jokruger/fin128/civil"

	"github.com/jokruger/kavun/internal/ast/pos"
)

// Date represents a date literal (d"YYYY-MM-DD").
type Date struct {
	Value    civil.Date
	ValuePos pos.Pos
	Literal  string
}

func (e *Date) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Date) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal) + 1) // +1 for the 'd' prefix
}

func (e *Date) String() string {
	return "d" + e.Literal
}

func (e *Date) IsUndefinedLiteral() bool {
	return false
}

func (e *Date) IsScalarLiteral() bool {
	return true
}

func (e *Date) IsCompositeLiteral() bool {
	return false
}

func (e *Date) IsCallExpression() bool {
	return false
}
