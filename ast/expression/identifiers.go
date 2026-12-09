package expression

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core"
)

// Identifiers represents a parameter list: the names (List) and, when any parameter declares more than its name,
// each parameter's declaration (Params).
type Identifiers struct {
	LParen  core.Pos
	VarArgs bool
	List    []*Identifier
	// Params is nil when every parameter is a bare name (`(a, b)`, `(a, ...rest)`); otherwise it holds one entry
	// per name of List, in order.
	Params []Param
	RParen core.Pos
}

// Param is what a parameter declares beyond its name: a type (`int a`), the '?' that makes it optional (`?a`,
// `int ?a`), a default value (`a = 1`). The rest parameter's '...' is Identifiers.VarArgs.
type Param struct {
	Type    *ast.TypeExpr  // nil: untyped
	Soft    bool           // ?name
	SoftPos core.Pos       // the '?' of a soft name; NoPos when none
	Default ast.Expression // nil: none
	// DefaultText is the default as a callable's template quotes it, read by the parser from the source as written
	// (comments dropped, the space between tokens one space): the same at every optimization level.
	DefaultText string
}

// Param answers the declaration of parameter i: the zero Param for a bare name.
func (e *Identifiers) Param(i int) Param {
	if e == nil || i >= len(e.Params) {
		return Param{}
	}
	return e.Params[i]
}

func (e *Identifiers) Pos() core.Pos {
	if e.LParen.IsValid() {
		return e.LParen
	}
	if len(e.List) > 0 {
		return e.List[0].Pos()
	}
	return core.NoPos
}

func (e *Identifiers) End() core.Pos {
	if e.RParen.IsValid() {
		return e.RParen + 1
	}
	if l := len(e.List); l > 0 {
		if d := e.Param(l - 1).Default; d != nil {
			return d.End()
		}
		return e.List[l-1].End()
	}
	return core.NoPos
}

func (e *Identifiers) NumFields() int {
	if e == nil {
		return 0
	}
	return len(e.List)
}

func (e *Identifiers) String() string {
	list := make([]string, 0, len(e.List))
	for i, x := range e.List {
		d := e.Param(i)
		s := ""
		if d.Type != nil {
			s = d.Type.String() + " "
		}
		if e.VarArgs && i == len(e.List)-1 {
			s += "..."
		}
		if d.Soft {
			s += "?"
		}
		s += x.String()
		if d.Default != nil {
			s += " = " + d.Default.String()
		}
		list = append(list, s)
	}
	return "(" + strings.Join(list, ", ") + ")"
}

func (e *Identifiers) IsUndefinedLiteral() bool {
	return false
}

func (e *Identifiers) IsScalarLiteral() bool {
	return false
}

func (e *Identifiers) IsCompositeLiteral() bool {
	return false
}

func (e *Identifiers) IsCallExpression() bool {
	return false
}

func (e *Identifiers) LiteralToValue() (core.Value, bool) {
	return core.Undefined, false
}
