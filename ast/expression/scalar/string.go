package scalar

import "github.com/jokruger/kavun/internal/ast/pos"

// String represents a string literal.
type String struct {
	Value    string
	ValuePos pos.Pos
	Literal  string
}

func (e *String) Pos() pos.Pos {
	return e.ValuePos
}

func (e *String) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal))
}

func (e *String) String() string {
	return e.Literal
}

func (e *String) IsUndefinedLiteral() bool {
	return false
}

func (e *String) IsScalarLiteral() bool {
	return true
}

func (e *String) IsCompositeLiteral() bool {
	return false
}

func (e *String) IsCallExpression() bool {
	return false
}
