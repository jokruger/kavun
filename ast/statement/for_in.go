package statement

import (
	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// ForIn represents a for-in statement.
type ForIn struct {
	ForPos   pos.Pos
	Key      ast.Identifier
	Value    ast.Identifier
	Iterable ast.Expression
	Body     *Block
	// Solo marks the single-variable form (`for x in seq`), which binds the container's
	// ELEMENT — the value everywhere except maps, whose element is the key. The
	// two-variable form always binds (key, value).
	Solo bool

	// KeyDecl and ValueDecl are the declarations written for the names (`for i, string name in xs`, `for int ?v
	// in xs`): nil for a name written bare. In the single-variable form the one name is Value.
	KeyDecl, ValueDecl *ForInDecl
}

// ForInDecl is what a for-in name declares: a type (nil for `?v`, an undeclared name), and the '?' that lets it
// hold undefined.
type ForInDecl struct {
	Type *ast.TypeExpr
	Soft bool
}

func (s *ForIn) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *ForIn) Pos() pos.Pos {
	return s.ForPos
}

// End returns the position of first character immediately after the node.
func (s *ForIn) End() pos.Pos {
	return s.Body.End()
}

func forInName(name ast.Identifier, d *ForInDecl) string {
	if d == nil {
		return name.String()
	}
	s := ""
	if d.Type != nil {
		s = d.Type.String() + " "
	}
	if d.Soft {
		s += "?"
	}
	return s + name.String()
}

func (s *ForIn) String() string {
	if s.Solo {
		return "for " + forInName(s.Value, s.ValueDecl) + " in " + s.Iterable.String() + " " + s.Body.String()
	}
	if s.Value != nil {
		return "for " + forInName(s.Key, s.KeyDecl) + ", " + forInName(s.Value, s.ValueDecl) + " in " +
			s.Iterable.String() + " " + s.Body.String()
	}
	return "for " + forInName(s.Key, s.KeyDecl) + " in " + s.Iterable.String() + " " + s.Body.String()
}
