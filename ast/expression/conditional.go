package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core"
)

// Conditional is the conditional value `if Cond then Then else Else`: Then when Cond is true, else Else; only the
// chosen one is evaluated.
type Conditional struct {
	IfPos   core.Pos
	Cond    ast.Expression
	ThenPos core.Pos
	Then    ast.Expression
	ElsePos core.Pos
	Else    ast.Expression
}

func (e *Conditional) Pos() core.Pos {
	return e.IfPos
}

func (e *Conditional) End() core.Pos {
	return e.Else.End()
}

func (e *Conditional) String() string {
	return "(if " + e.Cond.String() + " then " + e.Then.String() + " else " + e.Else.String() + ")"
}

func (e *Conditional) IsUndefinedLiteral() bool {
	return false
}

func (e *Conditional) IsScalarLiteral() bool {
	return false
}

func (e *Conditional) IsCompositeLiteral() bool {
	return false
}

func (e *Conditional) IsCallExpression() bool {
	return false
}

func (e *Conditional) LiteralToValue() (core.Value, bool) {
	return core.Undefined, false
}
