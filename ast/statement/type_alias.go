package statement

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// TypeAlias represents a type alias statement, `type number = int | float | decimal`: Name stands for Type in every
// type position after the statement, to the end of the block holding it. It declares no value. With an enum right
// side, `type status = enum { pending, shipped }`, it declares an enum type (Enum): Name is the new type, in type
// position, and the namespace of its elements (status.pending); Type then holds Name alone.
type TypeAlias struct {
	TypePos pos.Pos // the word `type`
	Name    string
	NamePos pos.Pos
	Type    *ast.TypeExpr
	Enum    *EnumSpec // the enum declared, nil for a type alias

	// Assign is the '='; NoPos when it is missing (`type n int`), a statement the compiler refuses — with the hint
	// writing the '=' where the statement written with it compiles.
	Assign pos.Pos
	// SoftPos is the first '?' written before a name of Type (`type opt = ?int`), which the compiler refuses: '?'
	// belongs to a declared name. NoPos when none is written.
	SoftPos pos.Pos
}

func (s *TypeAlias) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *TypeAlias) Pos() pos.Pos {
	return s.TypePos
}

// End returns the position of first character immediately after the node.
func (s *TypeAlias) End() pos.Pos {
	if s.Enum != nil {
		return s.Enum.RBrace + 1
	}
	return s.Type.End()
}

func (s *TypeAlias) String() string {
	if s.Enum != nil {
		return "type " + s.Name + " = " + s.Enum.String()
	}
	return "type " + s.Name + " = " + s.Type.String()
}

// EnumSpec is the right side of an enum declaration, `enum { pending, shipped }`: its elements' names as written,
// in declaration order. The parser keeps what it reads; the compiler refuses an empty list, a name written twice and
// `_` (checkEnum).
type EnumSpec struct {
	EnumPos  pos.Pos // the word `enum`
	LBrace   pos.Pos
	Elements []ast.TypeName // each element's name and position (a TypeName for its span; no type)
	RBrace   pos.Pos
}

func (e *EnumSpec) String() string {
	names := make([]string, len(e.Elements))
	for i, n := range e.Elements {
		names[i] = n.Name
	}
	if len(names) == 0 {
		return "enum {}"
	}
	return "enum { " + strings.Join(names, ", ") + " }"
}
