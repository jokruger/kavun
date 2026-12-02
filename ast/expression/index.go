package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core"
)

// Index represents an index expression x[k]; Soft marks the slot x[?k] — a miss answers undefined.
type Index struct {
	Expr   ast.Expression
	LBrack core.Pos
	Index  ast.Expression
	RBrack core.Pos
	Soft   bool
}

func (e *Index) Pos() core.Pos {
	return e.Expr.Pos()
}

func (e *Index) End() core.Pos {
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

func (e *Index) LiteralToValue() (core.Value, bool) {
	return core.Undefined, false
}
