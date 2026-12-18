package ast

import (
	"strings"

	"github.com/jokruger/kavun/internal/ast/pos"
)

// TypeName is one name of a type expression, as written: a plain name (`int`, `any`, `undefined`) or a dotted one
// (`fs.file`, `acme.account`), its parts joined by '.'.
type TypeName struct {
	Name    string
	NamePos pos.Pos
	NameEnd pos.Pos // the position right after the name's last character

	// Enum is the position of the `type` word of the enum declaration the name stands for (`type status = enum { … }`),
	// set by the compiler where it resolves the name — written there, or through a type alias of it; NoPos for every
	// other name. Two declarations are two types, also of one name: the position is the type's identity.
	Enum pos.Pos
}

// TypeExpr is a type expression: one type name, or several joined by '|' (`int | string`). It is no value: the
// parser builds it only where a declaration writes a type — before a declared variable, parameter or for-in name,
// as a function's result declaration, and as what a type alias stands for (`type number = int | float`).
type TypeExpr struct {
	Names []TypeName

	// Written is the expression as written when the compiler has expanded a type alias in it: Names then holds the
	// alias's types in its place (each at the position of the alias's name), Written the names the source wrote.
	// nil when no alias was expanded: Names is as written.
	Written []TypeName
}

// WrittenNames answers the names as the source wrote them: Written when an alias was expanded, else Names.
func (e *TypeExpr) WrittenNames() []TypeName {
	if e.Written != nil {
		return e.Written
	}
	return e.Names
}

func (e *TypeExpr) Pos() pos.Pos {
	if e == nil || len(e.Names) == 0 {
		return pos.NoPos
	}
	return e.Names[0].NamePos
}

func (e *TypeExpr) End() pos.Pos {
	if e == nil || len(e.Names) == 0 {
		return pos.NoPos
	}
	return e.Names[len(e.Names)-1].NameEnd
}

// String renders the expression as written: an expanded alias by its name.
func (e *TypeExpr) String() string {
	if e == nil {
		return ""
	}
	written := e.WrittenNames()
	names := make([]string, len(written))
	for i, n := range written {
		names[i] = n.Name
	}
	return strings.Join(names, " | ")
}

// IsAny reports whether the expression is the single name `any`.
func (e *TypeExpr) IsAny() bool {
	return e != nil && len(e.Names) == 1 && e.Names[0].Name == "any"
}
