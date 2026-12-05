package expression

import (
	"github.com/jokruger/kavun/ast/statement"
	"github.com/jokruger/kavun/core"
)

// Function represents a function literal.
type Function struct {
	Type *FunctionType
	Body *statement.Block

	// Placeholder marks a literal the compiler's placeholder pass built from a '_' form (`_.phase`, `_ > 1`) rather
	// than one the author wrote, so an error about it can name what was written.
	Placeholder bool
}

func (e *Function) Pos() core.Pos {
	return e.Type.Pos()
}

func (e *Function) End() core.Pos {
	return e.Body.End()
}

func (e *Function) String() string {
	return "func" + e.Type.Params.String() + " " + e.Body.String()
}

func (e *Function) IsUndefinedLiteral() bool {
	return false
}

func (e *Function) IsScalarLiteral() bool {
	return false
}

func (e *Function) IsCompositeLiteral() bool {
	return false
}

func (e *Function) IsCallExpression() bool {
	return false
}

func (e *Function) LiteralToValue() (core.Value, bool) {
	return core.Undefined, false
}
