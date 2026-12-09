package scalar

import "github.com/jokruger/kavun/internal/ast/pos"

// Byte represents a byte literal.
type Byte struct {
	Value    byte
	ValuePos pos.Pos
	Literal  string
}

func (e *Byte) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Byte) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal) + 1) // +1 for the 'b' prefix
}

func (e *Byte) String() string {
	return "b" + e.Literal
}

func (e *Byte) IsUndefinedLiteral() bool {
	return false
}

func (e *Byte) IsScalarLiteral() bool {
	return true
}

func (e *Byte) IsCompositeLiteral() bool {
	return false
}

func (e *Byte) IsCallExpression() bool {
	return false
}
