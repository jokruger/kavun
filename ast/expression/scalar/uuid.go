package scalar

import (
	"uuid"

	"github.com/jokruger/kavun/internal/ast/pos"
)

// UUID represents a uuid literal (uuid"...").
type UUID struct {
	Value    uuid.UUID
	ValuePos pos.Pos
	Literal  string
}

func (e *UUID) Pos() pos.Pos {
	return e.ValuePos
}

func (e *UUID) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal) + 4) // +4 for the 'uuid' prefix
}

func (e *UUID) String() string {
	return "uuid" + e.Literal
}

func (e *UUID) IsUndefinedLiteral() bool {
	return false
}

func (e *UUID) IsScalarLiteral() bool {
	return true
}

func (e *UUID) IsCompositeLiteral() bool {
	return false
}

func (e *UUID) IsCallExpression() bool {
	return false
}
