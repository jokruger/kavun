package statement

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/ast/expression/scalar"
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

// EnumSpec is the right side of an enum declaration, `enum [T] { element, … }`: its value type as written (nil for
// none) and its elements in declaration order. The parser keeps what it reads; the compiler checks the elements and
// evaluates their values (checkEnum).
type EnumSpec struct {
	EnumPos   pos.Pos       // the word `enum`
	ValueType *ast.TypeExpr // the value type, `enum decimal { … }`; nil when none is written
	LBrace    pos.Pos
	Elements  []*EnumElement
	RBrace    pos.Pos
}

func (e *EnumSpec) String() string {
	head := "enum "
	if e.ValueType != nil {
		head += e.ValueType.String() + " "
	}
	if len(e.Elements) == 0 {
		return head + "{}"
	}
	elems := make([]string, len(e.Elements))
	for i, el := range e.Elements {
		elems[i] = el.String()
	}
	return head + "{ " + strings.Join(elems, ", ") + " }"
}

// EnumElement is one element of an enum declaration, `identifier [as "name"] [= constant]`: the identifier (a
// TypeName for its span; no type), the declared name (`as` is a word only here) and the value, each nil when not
// written.
type EnumElement struct {
	Ident  ast.TypeName
	As     pos.Pos        // the word `as`; NoPos when no name is declared
	Name   *scalar.String // the declared name; nil when none (the identifier is the name)
	Assign pos.Pos        // the '='; NoPos when no value is written
	Value  ast.Expression // the value as written; nil when none
}

func (e *EnumElement) String() string {
	s := e.Ident.Name
	if e.Name != nil {
		s += " as " + e.Name.String()
	}
	if e.Value != nil {
		s += " = " + e.Value.String()
	}
	return s
}
