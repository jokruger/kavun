package expression

import "github.com/jokruger/kavun/internal/ast/pos"

// Invalid represents invalid expression.
type Invalid struct {
	From pos.Pos
	To   pos.Pos
}

func (e *Invalid) Pos() pos.Pos {
	return e.From
}

func (e *Invalid) End() pos.Pos {
	return e.To
}

func (e *Invalid) String() string {
	return "<invalid expression>"
}

func (e *Invalid) IsUndefinedLiteral() bool {
	return false
}

func (e *Invalid) IsScalarLiteral() bool {
	return false
}

func (e *Invalid) IsCompositeLiteral() bool {
	return false
}

func (e *Invalid) IsCallExpression() bool {
	return false
}
