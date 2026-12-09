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
}

// TypeExpr is a type expression: one type name, or several joined by '|' (`int | string`). It is no value: the
// parser builds it only where a declaration writes a type — before a declared variable, parameter or for-in name,
// and as a function's result declaration.
type TypeExpr struct {
	Names []TypeName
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

func (e *TypeExpr) String() string {
	if e == nil {
		return ""
	}
	names := make([]string, len(e.Names))
	for i, n := range e.Names {
		names[i] = n.Name
	}
	return strings.Join(names, " | ")
}

// IsAny reports whether the expression is the single name `any`.
func (e *TypeExpr) IsAny() bool {
	return e != nil && len(e.Names) == 1 && e.Names[0].Name == "any"
}
