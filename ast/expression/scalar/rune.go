package scalar

import "github.com/jokruger/kavun/internal/ast/pos"

// Rune represents a character literal.
type Rune struct {
	Value    rune
	ValuePos pos.Pos
	Literal  string
}

func (e *Rune) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Rune) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal))
}

func (e *Rune) String() string {
	return e.Literal
}

func (e *Rune) IsUndefinedLiteral() bool {
	return false
}

func (e *Rune) IsScalarLiteral() bool {
	return true
}

func (e *Rune) IsCompositeLiteral() bool {
	return false
}

func (e *Rune) IsCallExpression() bool {
	return false
}
