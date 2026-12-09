package scalar

import "github.com/jokruger/kavun/internal/ast/pos"

// Int represents an integer literal.
type Int struct {
	Value    int64
	ValuePos pos.Pos
	Literal  string
}

func (e *Int) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Int) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal))
}

func (e *Int) String() string {
	return e.Literal
}

func (e *Int) IsUndefinedLiteral() bool {
	return false
}

func (e *Int) IsScalarLiteral() bool {
	return true
}

func (e *Int) IsCompositeLiteral() bool {
	return false
}

func (e *Int) IsCallExpression() bool {
	return false
}
