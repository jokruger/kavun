package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core"
)

// Selector represents a selector expression x.name; Soft marks the slot x.?name — a miss answers undefined.
type Selector struct {
	Expr ast.Expression
	Sel  ast.Expression
	Soft bool
}

func (e *Selector) Pos() core.Pos {
	return e.Expr.Pos()
}

func (e *Selector) End() core.Pos {
	return e.Sel.End()
}

func (e *Selector) String() string {
	if e.Soft {
		return e.Expr.String() + ".?" + e.Sel.String()
	}
	return e.Expr.String() + "." + e.Sel.String()
}

func (e *Selector) IsUndefinedLiteral() bool {
	return false
}

func (e *Selector) IsScalarLiteral() bool {
	return false
}

func (e *Selector) IsCompositeLiteral() bool {
	return false
}

func (e *Selector) IsCallExpression() bool {
	return false
}

func (e *Selector) LiteralToValue() (core.Value, bool) {
	return core.Undefined, false
}
