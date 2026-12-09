package scalar

import (
	"github.com/jokruger/dec128"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Decimal represents a decimal literal.
type Decimal struct {
	Value    dec128.Dec128
	ValuePos pos.Pos
	Literal  string
}

func (e *Decimal) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Decimal) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal))
}

func (e *Decimal) String() string {
	return e.Literal
}

func (e *Decimal) IsUndefinedLiteral() bool {
	return false
}

func (e *Decimal) IsScalarLiteral() bool {
	return true
}

func (e *Decimal) IsCompositeLiteral() bool {
	return false
}

func (e *Decimal) IsCallExpression() bool {
	return false
}
