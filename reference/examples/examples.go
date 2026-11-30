// Package examples reads and runs the examples of a language reference (package reference): the fenced ```go
// blocks of the //kavun: doc comments, which kavun-gen carries into kavun_reference.json as example blocks. Kavun
// checks its own examples with it (TestDocExamples, kavun_test.go), and an embedder checks the examples of its own
// types and modules the same way, against its own kavun_reference.json, from a test of the program that registers
// them.
//
// An example block is a standalone Kavun script, checked line by line through its comments:
//
//	expr   // => <render>        the expression's value renders as <render>: format(value)
//	stmt   // Error: <kind>[: …] the statement raises an error of that kind
//	…      // anything else     prose, not checked
//
// A render may be followed by a note after " — " (`[1, 2] — spreads`), which is prose. A block that is not a
// runnable script (a fragment, pseudo-code, placeholders) is fenced ```go norun, optionally followed by the reason;
// the reference marks it (reference.Block.NoRun) and Runner.Run does not run it. The convention is
// docs/conventions.md § "Examples are tests".
//
// Package reference itself does not import package kavun; this package does, since it compiles and runs the
// examples.
package examples

import (
	"fmt"

	"github.com/jokruger/kavun/reference"
)

// Example is one example block of a reference with the declaration it belongs to: Owner names it for messages
// ("member array.pad_start", "fn fin.irr"), File is its source file relative to the module root (the declaration's
// reference.Pos), and Block the block itself, whose Line is the line of its first code line.
type Example struct {
	Owner string
	File  string
	Block reference.Block
}

// String renders an example's place for messages: file:line (owner), the line its code starts on.
func (e Example) String() string {
	return fmt.Sprintf("%s:%d (%s)", e.File, e.Block.Line, e.Owner)
}

// All answers every example block of the reference, NoRun blocks included (a caller counting them skips them by
// Block.NoRun; Runner.Run answers an empty Result for one): each type's root block and members, the builtins block
// and functions, each module's root block, functions and constants, in that order.
func All(ref *reference.Reference) []Example {
	var out []Example
	add := func(owner string, pos reference.Pos, doc reference.Doc) {
		for _, b := range doc.Examples() {
			out = append(out, Example{Owner: owner, File: pos.File, Block: b})
		}
	}
	for _, typ := range ref.Types {
		add("type "+typ.Name, typ.Pos, typ.Doc)
		for _, m := range typ.Members {
			add("member "+typ.Name+"."+m.Name, m.Pos, m.Doc)
		}
	}
	if b := ref.Builtins; b != nil {
		add("builtins", b.Pos, b.Doc)
		for _, f := range b.Functions {
			add("builtin "+f.Name, f.Pos, f.Doc)
		}
	}
	for _, mod := range ref.Modules {
		add("module "+mod.Name, mod.Pos, mod.Doc)
		for _, f := range mod.Functions {
			add("fn "+mod.Name+"."+f.Name, f.Pos, f.Doc)
		}
		for _, c := range mod.Constants {
			add("const "+mod.Name+"."+c.Name, c.Pos, c.Doc)
		}
	}
	return out
}
