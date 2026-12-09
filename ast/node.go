package ast

import "github.com/jokruger/kavun/internal/ast/pos"

// Node represents a node in the AST.
type Node interface {
	Pos() pos.Pos   // Returns the position of first character belonging to the node.
	End() pos.Pos   // Returns the position of first character immediately after the node.
	String() string // Returns a string representation of the node.
}
