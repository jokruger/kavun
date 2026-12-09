package scalar

import "github.com/jokruger/kavun/internal/ast/pos"

// Bool represents a boolean literal.
type Bool struct {
	Value    bool
	ValuePos pos.Pos
	Literal  string
}

func (e *Bool) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Bool) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal))
}

func (e *Bool) String() string {
	return e.Literal
}

func (e *Bool) IsUndefinedLiteral() bool {
	return false
}

func (e *Bool) IsScalarLiteral() bool {
	return true
}

func (e *Bool) IsCompositeLiteral() bool {
	return false
}

func (e *Bool) IsCallExpression() bool {
	return false
}
