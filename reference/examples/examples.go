// Package examples reads and runs the examples of a language reference (package reference): the fenced ```go
// blocks of the //kavun: doc comments, which kavun-gen carries into kavun_reference.json as example blocks. Kavun
// checks its own examples with it (TestDocExamples, kavun_test.go), and an embedder checks the examples of its own
// types and modules the same way, against its own kavun_reference.json, from a test of the program that registers
// them. A whole source file is an example too (FromFile): kavun test checks the files it is given that way.
//
// An example block is a standalone Kavun script, checked line by line through its comments:
//
//	expr   // => <render>        the expression's value renders as <render>: format(value)
//	stmt   // Error: <kind>[: …] the statement raises an error of that kind
//	…      // anything else     prose, not checked
//
// A `// =>` line whose expression is a call of the declaration the block documents — `x.name(…)` on a receiver of
// the member's type, `m.name(…)` on the module for a module function, `name(…)` for a builtin — is also checked against that
// declaration's result type (Example.Callable): the value must be of a declared type (LineResultType).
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
	"bytes"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jokruger/kavun/reference"
)

// Example is one example block of a reference with the declaration it belongs to: Owner names it for messages
// ("member array.pad_start", "fn fin.irr"), File is its source file relative to the module root (the declaration's
// reference.Pos), and Block the block itself, whose Line is the line of its first code line.
//
// Callable is the member, builtin or module function whose doc holds the block — nil for the doc of a type, a
// module, the builtins block and a constant —, with Type the member's type and Module the module function's module
// ("" otherwise; both "" for a builtin). The result check reads them.
type Example struct {
	Owner    string
	File     string
	Block    reference.Block
	Callable *reference.Callable
	Type     string
	Module   string

	// mainName names the script's main body in a mapped trace (Problem.Err); "" keeps "(main)".
	mainName string
}

// FromFile answers a whole Kavun source file as one example: name is the file name its checks and problems report
// (Example.File, the path as the caller names it), src its source, whose first line is the example's line 1. It
// documents no declaration (Callable nil), so its `// =>` lines get no result-type check; an unexpected raise's trace
// names the main body by the file's stem, as the kavun command does. A leading UTF-8 byte order mark is left out, as
// the parser skips it at the start of a file (the runner puts its own code before the file's). kavun test runs each
// file it is given this way.
func FromFile(name string, src []byte) Example {
	src = bytes.TrimPrefix(src, []byte(byteOrderMark))
	base := filepath.Base(name)
	stem := strings.TrimSuffix(base, filepath.Ext(base))
	if stem == "" {
		stem = base
	}
	return Example{
		Owner:    "file " + name,
		File:     name,
		Block:    reference.Block{Kind: reference.BlockExample, Code: string(src), Line: 1},
		mainName: stem,
	}
}

// byteOrderMark is the UTF-8 byte order mark.
const byteOrderMark = "\uFEFF"

// String renders an example's place for messages: file:line (owner), the line its code starts on.
func (e Example) String() string {
	return fmt.Sprintf("%s:%d (%s)", e.File, e.Block.Line, e.Owner)
}

// All answers every example block of the reference, NoRun blocks included (a caller counting them skips them by
// Block.NoRun; Runner.Run answers an empty Result for one): each type's root block and members, the builtins block
// and functions, each module's root block, functions and constants, in that order.
func All(ref *reference.Reference) []Example {
	var out []Example
	add := func(owner string, pos reference.Pos, doc reference.Doc, of Example) {
		for _, b := range doc.Examples() {
			ex := of
			ex.Owner, ex.File, ex.Block = owner, pos.File, b
			out = append(out, ex)
		}
	}
	for _, typ := range ref.Types {
		add("type "+typ.Name, typ.Pos, typ.Doc, Example{})
		for i := range typ.Members {
			m := &typ.Members[i]
			add("member "+typ.Name+"."+m.Name, m.Pos, m.Doc, Example{Callable: m, Type: typ.Name})
		}
	}
	if b := ref.Builtins; b != nil {
		add("builtins", b.Pos, b.Doc, Example{})
		for i := range b.Functions {
			f := &b.Functions[i]
			add("builtin "+f.Name, f.Pos, f.Doc, Example{Callable: f})
		}
	}
	for _, mod := range ref.Modules {
		add("module "+mod.Name, mod.Pos, mod.Doc, Example{})
		for i := range mod.Functions {
			f := &mod.Functions[i]
			add("fn "+mod.Name+"."+f.Name, f.Pos, f.Doc, Example{Callable: f, Module: mod.Name})
		}
		for _, c := range mod.Constants {
			add("const "+mod.Name+"."+c.Name, c.Pos, c.Doc, Example{})
		}
	}
	return out
}
