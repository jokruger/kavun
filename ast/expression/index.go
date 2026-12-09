package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Index represents an index expression x[k]; Soft marks the slot x[?k] — a miss answers undefined.
type Index struct {
	Expr   ast.Expression
	LBrack pos.Pos
	Index  ast.Expression
	RBrack pos.Pos
	Soft   bool
}

func (e *Index) Pos() pos.Pos {
	return e.Expr.Pos()
}

func (e *Index) End() pos.Pos {
	return e.RBrack + 1
}

func (e *Index) String() string {
	var index string
	if e.Index != nil {
		index = e.Index.String()
	}
	if e.Soft {
		index = "?" + index
	}
	return e.Expr.String() + "[" + index + "]"
}

func (e *Index) IsUndefinedLiteral() bool {
	return false
}

func (e *Index) IsScalarLiteral() bool {
	return false
}

func (e *Index) IsCompositeLiteral() bool {
	return false
}

func (e *Index) IsCallExpression() bool {
	return false
}
