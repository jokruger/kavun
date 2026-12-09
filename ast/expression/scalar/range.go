package scalar

import (
	"fmt"

	"github.com/jokruger/kavun/internal/ast/pos"
)

// Range represents a folded constant range value. Unlike the other scalar literal nodes, it never comes from
// source text — it only ever replaces an eligible *expression.Range or range(...) *expression.Call subtree during
// constant folding (see compiler/optimizer_impl.go safeValueToLiteral), carrying the already-computed
// bounds (the compiler builds the value from them).
type Range struct {
	Start    int64
	Stop     int64
	Step     int64
	ValuePos pos.Pos
}

func (e *Range) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Range) End() pos.Pos {
	return e.ValuePos + 1
}

func (e *Range) String() string {
	if e.Step == 1 {
		return fmt.Sprintf("range(%d, %d)", e.Start, e.Stop)
	}
	return fmt.Sprintf("range(%d, %d, %d)", e.Start, e.Stop, e.Step)
}

func (e *Range) IsUndefinedLiteral() bool {
	return false
}

func (e *Range) IsScalarLiteral() bool {
	return true
}

func (e *Range) IsCompositeLiteral() bool {
	return false
}

func (e *Range) IsCallExpression() bool {
	return false
}
