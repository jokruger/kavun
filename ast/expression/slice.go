package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Slice represents a slice expression x[lo:hi] / x[lo:hi:step]; SoftLow and SoftHigh mark a soft bound, x[?lo:?hi]
// — an out-of-range soft bound is clamped instead of raising.
type Slice struct {
	Expr     ast.Expression
	LBrack   pos.Pos
	Low      ast.Expression
	High     ast.Expression
	Step     ast.Expression
	RBrack   pos.Pos
	SoftLow  bool
	SoftHigh bool
}

func (e *Slice) Pos() pos.Pos {
	return e.Expr.Pos()
}

func (e *Slice) End() pos.Pos {
	return e.RBrack + 1
}

func (e *Slice) String() string {
	var low, high string
	if e.Low != nil {
		low = e.Low.String()
	}
	if e.High != nil {
		high = e.High.String()
	}
	if e.SoftLow {
		low = "?" + low
	}
	if e.SoftHigh {
		high = "?" + high
	}
	if e.Step != nil {
		return e.Expr.String() + "[" + low + ":" + high + ":" + e.Step.String() + "]"
	}
	return e.Expr.String() + "[" + low + ":" + high + "]"
}

func (e *Slice) IsUndefinedLiteral() bool {
	return false
}

func (e *Slice) IsScalarLiteral() bool {
	return false
}

func (e *Slice) IsCompositeLiteral() bool {
	return false
}

func (e *Slice) IsCallExpression() bool {
	return false
}
