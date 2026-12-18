package statement

import (
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/internal/ast/pos"
)

// Export represents an export statement: it marks names of a module's top level, which an importer reads as the
// module's members. `export a, b` names declared names (Names). `export x := 1`, `export int n = 3` and `export type
// t = …` export what a declaration declares: the parser places the declaration (Decl) in the statement list right
// before the export, which then names what it declares — so every pass sees the declaration as written, and the
// export as the names form. Any other form (`export {a: 1}`, `export f`'s value forms) keeps the expression in
// Value, for the compiler to refuse.
type Export struct {
	ExportPos pos.Pos
	Names     []ast.Identifier
	Decl      ast.Statement  // the declaration the export is written on, placed before it; nil for the names form
	Value     ast.Expression // a value form (refused); nil for the others
}

func (s *Export) StatementNode() {}

// Pos returns the position of first character belonging to the node.
func (s *Export) Pos() pos.Pos {
	return s.ExportPos
}

// End returns the position of first character immediately after the node.
func (s *Export) End() pos.Pos {
	switch {
	case s.Value != nil:
		return s.Value.End()
	case len(s.Names) > 0:
		return s.Names[len(s.Names)-1].End()
	}
	return s.ExportPos + pos.Pos(len("export"))
}

func (s *Export) String() string {
	if s.Value != nil {
		return "export " + s.Value.String()
	}
	names := make([]string, len(s.Names))
	for i, n := range s.Names {
		names[i] = n.String()
	}
	return "export " + strings.Join(names, ", ")
}
