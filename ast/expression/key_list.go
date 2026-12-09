package expression

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// KeyItem is one item of a key list: an expression answering a key, or a list of keys (an array or a range), and
// its soft mark — x[?k] makes the key soft, x[?ks] every key of the list.
type KeyItem struct {
	Key  ast.Expression
	Soft bool
}

func (i KeyItem) String() string {
	if i.Soft {
		return "?" + i.Key.String()
	}
	return i.Key.String()
}

// IndexList represents a multi-read x[k1, ?k2, …] — two or more items, or one item followed by a comma (x[k,]),
// always answering an array; one item without the comma is an Index (x[k]), whose key may still be a list at run
// time — or, with Subset, the subset access x@(k1, ?k2, …) of one item or more, which answers the receiver's own
// type. LBrack and RBrack hold the '(' and ')' of a subset access.
type IndexList struct {
	Expr   ast.Expression
	At     pos.Pos // the '@' of x@(…); valid only with Subset
	Subset bool
	LBrack pos.Pos
	Items  []KeyItem
	RBrack pos.Pos
}

func (e *IndexList) Pos() pos.Pos {
	return e.Expr.Pos()
}

func (e *IndexList) End() pos.Pos {
	return e.RBrack + 1
}

func (e *IndexList) String() string {
	parts := make([]string, len(e.Items))
	for i, it := range e.Items {
		parts[i] = it.String()
	}
	if e.Subset {
		return e.Expr.String() + "@(" + strings.Join(parts, ", ") + ")"
	}
	if len(parts) == 1 {
		return e.Expr.String() + "[" + parts[0] + ",]" // x[k,]: a key list of one key
	}
	return e.Expr.String() + "[" + strings.Join(parts, ", ") + "]"
}

func (e *IndexList) IsUndefinedLiteral() bool {
	return false
}

func (e *IndexList) IsScalarLiteral() bool {
	return false
}

func (e *IndexList) IsCompositeLiteral() bool {
	return false
}

func (e *IndexList) IsCallExpression() bool {
	return false
}

// NameItem is one name of the name form x.(a, ?b): the selector name and its soft mark.
type NameItem struct {
	Name    string
	NamePos pos.Pos
	Soft    bool
}

func (i NameItem) String() string {
	if i.Soft {
		return "?" + i.Name
	}
	return i.Name
}

// NameList represents the name form x.(a, ?b, …) — the selector read pointwise, [x.a, x.?b, …], an array also for
// one name; one name or more.
type NameList struct {
	Expr   ast.Expression
	LParen pos.Pos
	Names  []NameItem
	RParen pos.Pos
}

func (e *NameList) Pos() pos.Pos {
	return e.Expr.Pos()
}

func (e *NameList) End() pos.Pos {
	return e.RParen + 1
}

func (e *NameList) String() string {
	parts := make([]string, len(e.Names))
	for i, n := range e.Names {
		parts[i] = n.String()
	}
	return e.Expr.String() + ".(" + strings.Join(parts, ", ") + ")"
}

func (e *NameList) IsUndefinedLiteral() bool {
	return false
}

func (e *NameList) IsScalarLiteral() bool {
	return false
}

func (e *NameList) IsCompositeLiteral() bool {
	return false
}

func (e *NameList) IsCallExpression() bool {
	return false
}
