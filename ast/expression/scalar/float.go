package scalar

import "github.com/jokruger/kavun/internal/ast/pos"

// Float represents a floating point literal.
type Float struct {
	Value    float64
	ValuePos pos.Pos
	Literal  string
}

func (e *Float) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Float) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal))
}

func (e *Float) String() string {
	return e.Literal
}

func (e *Float) IsUndefinedLiteral() bool {
	return false
}

func (e *Float) IsScalarLiteral() bool {
	return true
}

func (e *Float) IsCompositeLiteral() bool {
	return false
}

func (e *Float) IsCallExpression() bool {
	return false
}
