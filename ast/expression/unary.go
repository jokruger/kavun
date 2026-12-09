package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Unary represents an unary operator expression.
type Unary struct {
	Expr     ast.Expression
	Token    token.Token
	TokenPos pos.Pos
}

func (e *Unary) Pos() pos.Pos {
	return e.Expr.Pos()
}

func (e *Unary) End() pos.Pos {
	return e.Expr.End()
}

func (e *Unary) String() string {
	return "(" + e.Token.String() + e.Expr.String() + ")"
}

func (e *Unary) IsUndefinedLiteral() bool {
	return false
}

func (e *Unary) IsScalarLiteral() bool {
	return false
}

func (e *Unary) IsCompositeLiteral() bool {
	return false
}

func (e *Unary) IsCallExpression() bool {
	return false
}
