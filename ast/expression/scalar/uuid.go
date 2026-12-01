package scalar

import (
	"uuid"

	"github.com/jokruger/kavun/core"
)

// UUID represents a uuid literal (uuid"...").
type UUID struct {
	Value    uuid.UUID
	ValuePos core.Pos
	Literal  string
}

func (e *UUID) Pos() core.Pos {
	return e.ValuePos
}

func (e *UUID) End() core.Pos {
	return core.Pos(int(e.ValuePos) + len(e.Literal) + 4) // +4 for the 'uuid' prefix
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

func (e *UUID) LiteralToValue() (core.Value, bool) {
	return core.UUIDValue(e.Value), true
}
