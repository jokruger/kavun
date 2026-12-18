package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// TypeOperand is the right operand of the type test `x is T`: the type expression T, as written (a Binary with the
// token `is` holds it). It is no value — the compiler reads its types, and compiles it only as the test's operand.
// SoftPos is the position of a '?' written before a name of it (`x is ?int`), which the compiler refuses: '?' marks a
// declared name, and a test has none; NoPos when there is none.
type TypeOperand struct {
	Type    *ast.TypeExpr
	SoftPos pos.Pos
}

func (e *TypeOperand) Pos() pos.Pos {
	if e.SoftPos.IsValid() && e.SoftPos < e.Type.Pos() {
		return e.SoftPos
	}
	return e.Type.Pos()
}

func (e *TypeOperand) End() pos.Pos {
	return e.Type.End()
}

func (e *TypeOperand) String() string {
	return e.Type.String()
}

func (e *TypeOperand) IsUndefinedLiteral() bool {
	return false
}

func (e *TypeOperand) IsScalarLiteral() bool {
	return false
}

func (e *TypeOperand) IsCompositeLiteral() bool {
	return false
}

func (e *TypeOperand) IsCallExpression() bool {
	return false
}
