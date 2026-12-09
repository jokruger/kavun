package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Parenthesis represents a parenthesis wrapped expression.
type Parenthesis struct {
	Expr   ast.Expression
	LParen pos.Pos
	RParen pos.Pos
}

func (e *Parenthesis) Pos() pos.Pos {
	return e.LParen
}

func (e *Parenthesis) End() pos.Pos {
	return e.RParen + 1
}

func (e *Parenthesis) String() string {
	return "(" + e.Expr.String() + ")"
}

func (e *Parenthesis) IsUndefinedLiteral() bool {
	return false
}

func (e *Parenthesis) IsScalarLiteral() bool {
	return false
}

func (e *Parenthesis) IsCompositeLiteral() bool {
	return false
}

func (e *Parenthesis) IsCallExpression() bool {
	return false
}
