package statement

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Assign represents an assignment statement, or a declaration: a target list whose targets carry a type
// (expression.UnpackTarget.Type) declares them. A bare declaration (`any x`, `int ?x`) has no RHS and no token
// position.
type Assign struct {
	LHS      []ast.Expression
	RHS      []ast.Expression
	Token    token.Token
	TokenPos pos.Pos

	// Declared marks a ':=' the compiler rewrote from a declaration whose types are all `any` (`any a, any b = v`):
	// an advice on its targets writes them declared.
	Declared bool
}

func (s *Assign) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *Assign) Pos() pos.Pos {
	return s.LHS[0].Pos()
}

// End returns the position of first character immediately after the node.
func (s *Assign) End() pos.Pos {
	if len(s.RHS) == 0 {
		return s.LHS[len(s.LHS)-1].End()
	}
	return s.RHS[len(s.RHS)-1].End()
}

// IsDeclaration reports whether the statement declares its targets by type (`int x = 1`, `any a, any ?b = v`,
// `any x`).
func (s *Assign) IsDeclaration() bool {
	for _, e := range s.LHS {
		if t, ok := e.(interface{ DeclaredType() bool }); ok && t.DeclaredType() {
			return true
		}
	}
	return false
}

func (s *Assign) String() string {
	lhs := make([]string, 0, len(s.LHS))
	for _, e := range s.LHS {
		lhs = append(lhs, e.String())
	}
	rhs := make([]string, 0, len(s.RHS))
	for _, e := range s.RHS {
		rhs = append(rhs, e.String())
	}
	if len(s.RHS) == 0 {
		return strings.Join(lhs, ", ")
	}
	return strings.Join(lhs, ", ") + " " + s.Token.String() + " " + strings.Join(rhs, ", ")
}
