package expression

import (
	"github.com/jokruger/kavun/core"
)

// UnpackTarget is a target of a destructuring list other than a plain name: `?name` (soft), `...name` (rest:
// Ellipsis valid). Name may be `_`. It is never a value: the parser builds it only in the target list of an
// assignment.
type UnpackTarget struct {
	From     core.Pos // the target's first position: the '...' or the '?'
	Ellipsis core.Pos // the '...' of a rest target; NoPos for ?name
	Soft     bool     // ?name (and the refused ...?name)
	Name     *Identifier
}

// IsRest reports whether the target is ...name.
func (e *UnpackTarget) IsRest() bool {
	return e.Ellipsis.IsValid()
}

func (e *UnpackTarget) Pos() core.Pos {
	return e.From
}

func (e *UnpackTarget) End() core.Pos {
	return e.Name.End()
}

func (e *UnpackTarget) String() string {
	s := ""
	if e.Ellipsis.IsValid() {
		s = "..."
	}
	if e.Soft {
		s += "?"
	}
	return s + e.Name.String()
}

func (e *UnpackTarget) IsUndefinedLiteral() bool {
	return false
}

func (e *UnpackTarget) IsScalarLiteral() bool {
	return false
}

func (e *UnpackTarget) IsCompositeLiteral() bool {
	return false
}

func (e *UnpackTarget) IsCallExpression() bool {
	return false
}

func (e *UnpackTarget) LiteralToValue() (core.Value, bool) {
	return core.Undefined, false
}
