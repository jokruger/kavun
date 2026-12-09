package scalar

import (
	"time"

	"github.com/jokruger/kavun/internal/ast/pos"
)

// Time represents a time literal (t"...").
type Time struct {
	Value    time.Time
	ValuePos pos.Pos
	Literal  string
}

func (e *Time) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Time) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal) + 1) // +1 for the 't' prefix
}

func (e *Time) String() string {
	return "t" + e.Literal
}

func (e *Time) IsUndefinedLiteral() bool {
	return false
}

func (e *Time) IsScalarLiteral() bool {
	return true
}

func (e *Time) IsCompositeLiteral() bool {
	return false
}

func (e *Time) IsCallExpression() bool {
	return false
}
