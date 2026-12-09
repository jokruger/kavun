package expression

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core"
)

// UnpackTarget is a target of an assignment's target list other than a plain name: `?name` (soft), `...name`
// (rest: Ellipsis valid), and every declared target — a type before the name (`int x`, `any ?b`, `int ...tail`).
// Name may be `_`. It is never a value: the parser builds it only in the target list of an assignment or a
// declaration.
type UnpackTarget struct {
	From     core.Pos      // the target's first position: the type, the '...' or the '?'
	Type     *ast.TypeExpr // the declared type; nil for an undeclared target
	Ellipsis core.Pos      // the '...' of a rest target; NoPos otherwise
	Soft     bool          // ?name (and the refused ...?name)
	Name     *Identifier
}

// DeclaredType reports whether the target declares a type.
func (e *UnpackTarget) DeclaredType() bool {
	return e.Type != nil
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
	if e.Type != nil {
		s = e.Type.String() + " "
	}
	if e.Ellipsis.IsValid() {
		s += "..."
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
