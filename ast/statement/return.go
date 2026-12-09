package statement

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Return represents a return statement: `return`, `return e`, `return a, b`, or the spread `return xs...`.
type Return struct {
	ReturnPos pos.Pos
	Results   []ast.Expression // empty for a bare return
	Ellipsis  pos.Pos          // the '...' of `return xs...`; NoPos otherwise
}

// Result answers the one expression of `return e`, nil for a bare return, a list or a spread.
func (s *Return) Result() ast.Expression {
	if len(s.Results) != 1 || s.Ellipsis.IsValid() {
		return nil
	}
	return s.Results[0]
}

func (s *Return) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *Return) Pos() pos.Pos {
	return s.ReturnPos
}

// End returns the position of first character immediately after the node.
func (s *Return) End() pos.Pos {
	if s.Ellipsis.IsValid() {
		return s.Ellipsis + 3
	}
	if n := len(s.Results); n > 0 {
		return s.Results[n-1].End()
	}
	return s.ReturnPos + 6
}

func (s *Return) String() string {
	if len(s.Results) == 0 {
		return "return"
	}
	list := make([]string, len(s.Results))
	for i, x := range s.Results {
		list[i] = x.String()
	}
	r := "return " + strings.Join(list, ", ")
	if s.Ellipsis.IsValid() {
		r += "..."
	}
	return r
}
