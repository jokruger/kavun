package composite

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// RecordElement represents a record element.
type RecordElement struct {
	Key      string
	KeyPos   pos.Pos
	ColonPos pos.Pos
	Value    ast.Expression
}

func (e *RecordElement) Pos() pos.Pos {
	return e.KeyPos
}

func (e *RecordElement) End() pos.Pos {
	return e.Value.End()
}

func (e *RecordElement) String() string {
	return e.Key + ": " + e.Value.String()
}

func (e *RecordElement) IsUndefinedLiteral() bool {
	return false
}

func (e *RecordElement) IsScalarLiteral() bool {
	return false
}

func (e *RecordElement) IsCompositeLiteral() bool {
	return false
}

func (e *RecordElement) IsCallExpression() bool {
	return false
}
