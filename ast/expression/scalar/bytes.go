package scalar

import "github.com/jokruger/kavun/internal/ast/pos"

// Bytes represents a bytes string literal (b"...").
type Bytes struct {
	Value    []byte
	ValuePos pos.Pos
	Literal  string
}

func (e *Bytes) Pos() pos.Pos {
	return e.ValuePos
}

func (e *Bytes) End() pos.Pos {
	return pos.Pos(int(e.ValuePos) + len(e.Literal) + 1) // +1 for the 'b' prefix
}

func (e *Bytes) String() string {
	return "b" + e.Literal
}

func (e *Bytes) IsUndefinedLiteral() bool {
	return false
}

func (e *Bytes) IsScalarLiteral() bool {
	return true
}

func (e *Bytes) IsCompositeLiteral() bool {
	return false
}

func (e *Bytes) IsCallExpression() bool {
	return false
}
