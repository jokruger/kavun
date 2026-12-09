package scalar

import "github.com/jokruger/kavun/internal/ast/pos"

// Runes represents a unicode string literal (u"...").
type Runes struct {
	Value    []rune
	ValuePos pos.Pos
	Literal  string
}

func (e *Runes) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Runes) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal) + 1) // +1 for the 'u' prefix
}

func (e *Runes) String() string {
	return "u" + e.Literal
}

func (e *Runes) IsUndefinedLiteral() bool {
	return false
}

func (e *Runes) IsScalarLiteral() bool {
	return true
}

func (e *Runes) IsCompositeLiteral() bool {
	return false
}

func (e *Runes) IsCallExpression() bool {
	return false
}
