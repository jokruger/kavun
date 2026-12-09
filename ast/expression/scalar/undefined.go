package scalar

import (
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Undefined represents an undefined literal.
type Undefined struct {
	TokenPos pos.Pos
}

func (e *Undefined) Pos() pos.Pos {
	return e.TokenPos
}

func (e *Undefined) End() pos.Pos {
	return e.TokenPos + 9 // len(undefined) == 9
}

func (e *Undefined) String() string {
	return "undefined"
}

func (e *Undefined) IsUndefinedLiteral() bool {
	return true
}

func (e *Undefined) IsScalarLiteral() bool {
	return true
}

func (e *Undefined) IsCompositeLiteral() bool {
	return false
}

func (e *Undefined) IsCallExpression() bool {
	return false
}
