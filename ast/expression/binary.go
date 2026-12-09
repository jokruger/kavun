package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Binary represents a binary operator expression.
type Binary struct {
	LHS      ast.Expression
	RHS      ast.Expression
	Token    token.Token
	TokenPos pos.Pos
}

func (e *Binary) Pos() pos.Pos {
	return e.LHS.Pos()
}

func (e *Binary) End() pos.Pos {
	return e.RHS.End()
}

func (e *Binary) String() string {
	return "(" + e.LHS.String() + " " + e.Token.String() + " " + e.RHS.String() + ")"
}

func (e *Binary) IsUndefinedLiteral() bool {
	return false
}

func (e *Binary) IsScalarLiteral() bool {
	return false
}

func (e *Binary) IsCompositeLiteral() bool {
	return false
}

func (e *Binary) IsCallExpression() bool {
	return false
}
