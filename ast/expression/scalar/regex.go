package scalar

import (
	"regexp"

	"github.com/jokruger/kavun/internal/ast/pos"
)

// Regex represents a regex literal (re"..."): Pattern is the source as written between the quotes (raw: nothing is
// unescaped), already checked by the parser to compile; Compiled is that compiled form, kept so the compiler never
// compiles one literal again (nil on a node built without it: the compiler compiles Pattern where it needs it).
type Regex struct {
	Pattern  string
	Compiled *regexp.Regexp
	ValuePos pos.Pos
	Literal  string
}

func (e *Regex) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Regex) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal) + 2) // +2 for the 're' prefix
}

func (e *Regex) String() string {
	return "re" + e.Literal
}

func (e *Regex) IsUndefinedLiteral() bool {
	return false
}

func (e *Regex) IsScalarLiteral() bool {
	return true
}

func (e *Regex) IsCompositeLiteral() bool {
	return false
}

func (e *Regex) IsCallExpression() bool {
	return false
}
