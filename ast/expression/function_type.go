package expression

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core"
)

// FunctionType represents a function type definition: the parameter list and the result declaration after it.
type FunctionType struct {
	FuncPos core.Pos
	Params  *Identifiers

	// Results is the result declaration written after the parameter list, one entry per result: empty when none is
	// written (`func(a) { }`), one for `func(a) int { }` or `func(a) any r { }`, several for a result list
	// (`func(a, b) int q = 0, int r = 0 { }`). A lambda has none.
	Results []*Result
}

// Result is one result of a function's result declaration: a type expression, optionally a name ('?' marks it soft)
// and the value the named result starts with.
type Result struct {
	Type    *ast.TypeExpr
	Soft    bool           // ?name
	Name    *Identifier    // nil: unnamed
	Value   ast.Expression // nil: none
	SoftPos core.Pos       // the '?' of a soft name; NoPos when none

	// ValueText is the value as the descriptor quotes it, read by the parser from the source as written (as
	// Param.DefaultText); "" for a tree built without one.
	ValueText string
}

func (r *Result) Pos() core.Pos {
	return r.Type.Pos()
}

func (r *Result) End() core.Pos {
	switch {
	case r.Value != nil:
		return r.Value.End()
	case r.Name != nil:
		return r.Name.End()
	}
	return r.Type.End()
}

func (r *Result) String() string {
	s := r.declString()
	if r.Value != nil {
		s += " = " + r.Value.String()
	}
	return s
}

// declString renders the result without its value: the type and the name.
func (r *Result) declString() string {
	s := r.Type.String()
	if r.Name != nil {
		s += " "
		if r.Soft {
			s += "?"
		}
		s += r.Name.Name
	}
	return s
}

// Text renders the result as the descriptor quotes it: as String, the value by its source text when the parser read
// one.
func (r *Result) Text() string {
	if r.Value == nil || r.ValueText == "" {
		return r.String()
	}
	return r.declString() + " = " + r.ValueText
}

func (e *FunctionType) Pos() core.Pos {
	return e.FuncPos
}

func (e *FunctionType) End() core.Pos {
	if n := len(e.Results); n > 0 {
		return e.Results[n-1].End()
	}
	return e.Params.End()
}

// ResultsString renders the result declaration as written, "" when there is none.
func (e *FunctionType) ResultsString() string {
	if len(e.Results) == 0 {
		return ""
	}
	list := make([]string, len(e.Results))
	for i, r := range e.Results {
		list[i] = r.String()
	}
	return strings.Join(list, ", ")
}

func (e *FunctionType) String() string {
	if r := e.ResultsString(); r != "" {
		return "func" + e.Params.String() + " " + r
	}
	return "func" + e.Params.String()
}

func (e *FunctionType) IsUndefinedLiteral() bool {
	return false
}

func (e *FunctionType) IsScalarLiteral() bool {
	return false
}

func (e *FunctionType) IsCompositeLiteral() bool {
	return false
}

func (e *FunctionType) IsCallExpression() bool {
	return false
}

func (e *FunctionType) LiteralToValue() (core.Value, bool) {
	return core.Undefined, false
}
