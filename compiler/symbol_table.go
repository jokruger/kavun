package compiler

import (
	"errors"
	"fmt"
	"slices"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/parser"
	"github.com/jokruger/kavun/vm"
)

// SymbolScope represents a symbol scope.
type SymbolScope string

// List of symbol scopes
const (
	ScopeGlobal  SymbolScope = "GLOBAL"
	ScopeLocal   SymbolScope = "LOCAL"
	ScopeBuiltin SymbolScope = "BUILTIN"
	ScopeFree    SymbolScope = "FREE"
	// ScopeAlias is a type alias (`type number = int | float`): a name of type position, no value and no slot. It
	// is in the table only so that it shares the scope rules of variables — a variable or another alias of its name
	// in the same block is a redeclaration — and so that a use of it as a value is refused.
	ScopeAlias SymbolScope = "ALIAS"
)

// Symbol represents a symbol in the symbol table.
type Symbol struct {
	Name          string
	Scope         SymbolScope
	Index         int
	LocalAssigned bool // if the local symbol is assigned at least once

	// Type is the declared type of a typed variable (`int x = 1`, `int ?x`): every store into it is checked (the
	// CheckType instruction). nil for an undeclared variable — and for `any` — which is never checked.
	Type *core.TypeSet
	// Result is the function a named result belongs to (`func(a) int r = 0`): a refused store into it reads
	// "(f) result r expects type int, …" rather than a variable's "(r) expects …". "" for any other variable.
	Result string
	// Rest marks a typed rest (`int ...t = v`, `func(int ...xs)`): Type is the type of each ELEMENT, and the
	// variable holds an array — every store into it is an array whose elements are each checked (CheckElements).
	Rest bool
	// Unset marks a bare typed named result (`func(a) int r { }`): it starts undefined, so the compiler reads it as
	// possibly undefined (as a '?' name) though its stores refuse undefined, and `r ?= v` may assign it.
	Unset bool
	// Alias is the type names a type alias stands for, expanded (ScopeAlias only).
	Alias []string
	// AliasTypes is the same as the alias statement resolved them (an enum's by its declaration's position): what
	// a source module exporting the alias hands its importers.
	AliasTypes []ast.TypeName
	// EnumPos is an enum declaration's identity, the position of its `type` word (ast.TypeName.Enum).
	EnumPos core.Pos

	// Enum is the enum type an enum declaration defines (ScopeAlias, `type status = enum { … }`): the symbol's name is
	// the enum's namespace — status.pending, status(x), for-in, x in status, len / keys / values — and no value.
	Enum *core.Enum

	// ModVar marks a variable declared from an import of a builtin module (`m := import("calendar")`): its module's
	// enums are reached through it at compile time (m.month.january, m.month(s), …) until a store into it. Shared by
	// pointer with every free copy of the symbol (enum.go, moduleVar). nil for any other variable.
	ModVar *moduleVar
}

// SymbolTable represents a symbol table.
type SymbolTable struct {
	parent         *SymbolTable
	block          bool
	store          map[string]*Symbol
	numDefinition  int
	maxDefinition  int
	freeSymbols    []*Symbol
	builtinSymbols []*Symbol
	bindings       []*Symbol // the host's bindings, in definition order (root table only)
}

// NewSymbolTable creates a SymbolTable.
func NewSymbolTable() *SymbolTable {
	return &SymbolTable{
		store: make(map[string]*Symbol),
	}
}

// Define adds a new symbol in the current scope.
func (t *SymbolTable) Define(name string) *Symbol {
	symbol := &Symbol{Name: name, Index: t.nextIndex()}
	t.numDefinition++

	if t.Parent(true) == nil {
		symbol.Scope = ScopeGlobal

		// if symbol is defined in a block of global scope, symbol index must
		// be tracked at the root-level table instead.
		if p := t.parent; p != nil {
			for p.parent != nil {
				p = p.parent
			}
			t.numDefinition--
			p.numDefinition++
		}

	} else {
		symbol.Scope = ScopeLocal
	}
	t.store[name] = symbol
	t.updateMaxDefs(symbol.Index + 1)
	return symbol
}

// DefineAlias defines name in the current scope as a type alias standing for the type names given (expanded): a
// symbol of no slot, never captured by a closure.
func (t *SymbolTable) DefineAlias(name string, names []string) *Symbol {
	symbol := &Symbol{Name: name, Scope: ScopeAlias, Index: -1, Alias: names}
	t.store[name] = symbol
	return symbol
}

// Lookup answers the symbol name resolves to from this scope, as Resolve answers it — and its depth, the count of
// scopes between this one and the one defining it — but defines nothing: it never records a free variable.
func (t *SymbolTable) Lookup(name string) (*Symbol, int, bool) {
	depth := 0
	for s := t; s != nil; s, depth = s.parent, depth+1 {
		sym, ok := s.store[name]
		if !ok || s == t && sym.Scope == ScopeLocal && !sym.LocalAssigned {
			continue
		}
		return sym, depth, true
	}
	return nil, 0, false
}

// DefineBinding defines name as an embedder's binding: a global the host sets and reads (kavun.Script's bindings),
// declared ts — every store into it is checked as a typed variable's — or untyped for nil (ParseBinding answers
// both). The bindings are defined before any other global, so the n-th binding defined is global slot n (the
// bytecode's Bindings and BindingChecks). A binding named like a free builtin function is refused — a host error,
// raised before anything compiles: the host would otherwise replace a builtin for every script it runs, unseen by
// their authors. A script may still define the name itself (min := …), where the reader sees it. A name already
// bound is refused too.
func (t *SymbolTable) DefineBinding(name string, ts *core.TypeSet) (*Symbol, error) {
	if _, ok := vm.BuiltinFunctions[name]; ok {
		e := errs.NewHostError(fmt.Sprintf("binding %q is the name of a builtin function", name))
		e.Hint = func() string { return hint.Fit("choose another name") }
		return nil, e
	}
	root := t
	for root.parent != nil {
		root = root.parent
	}
	for _, b := range root.bindings {
		if b.Name == name {
			return nil, errs.NewHostError(fmt.Sprintf("binding %q is declared twice", name))
		}
	}
	symbol := t.Define(name)
	symbol.Type = ts
	root.bindings = append(root.bindings, symbol)
	return symbol, nil
}

// ParseBinding reads the declaration of a host binding (kavun.NewScript): a bare name (`limit`) or a typed one as a
// declaration writes it (`int limit`, `string | rune sep`, `int ?limit`), answering the name and its declared type —
// nil for a bare name and for `any` (an untyped binding). A declaration that is neither, a type a variable may not
// declare (an unknown name, `any` or `undefined` with others, `undefined` alone), `?` with no type, a rest and a
// value are refused, each a host error raised before anything compiles: `binding "my-var": neither a name nor a
// typed declaration (int limit)`, with a hint where one helps.
func ParseBinding(decl string) (name string, ts *core.TypeSet, err error) {
	te, id, soft, perr := parser.ParseBinding(decl)
	if perr != nil {
		msg, h := perr.Error(), ""
		var pe *parser.Error
		if errors.As(perr, &pe) {
			msg, h = pe.Msg, pe.Hint
		}
		return "", nil, bindingError(decl, msg, h)
	}
	if te == nil {
		return id.Name, nil, nil
	}
	if _, h, msg := typeExprRefusal(te, slotVariable, id.Name); msg != "" {
		return "", nil, bindingError(decl, msg, h)
	}
	if te.IsAny() {
		return id.Name, nil, nil
	}
	ts, err = typeSetOf(te, soft)
	if err != nil {
		return "", nil, bindingError(decl, err.Error(), "")
	}
	return id.Name, ts, nil
}

// bindingError is ParseBinding's refusal of decl: a host error, `binding "decl": msg`, hinted h ("" for none).
func bindingError(decl, msg, h string) error {
	e := errs.NewHostError(fmt.Sprintf("binding %q: %s", decl, msg))
	if h != "" {
		e.Hint = func() string { return h }
	}
	return e
}

// Bindings answers the bindings defined (DefineBinding), in definition order: binding i is global slot i.
func (t *SymbolTable) Bindings() []*Symbol {
	for t.parent != nil {
		t = t.parent
	}
	return t.bindings
}

// DefineBuiltin adds a symbol for builtin function. A builtin never displaces a name already defined in the root
// scope: a global of an earlier compilation on the same table keeps its definition, as a script definition shadows
// a builtin. (An embedder binding never takes a builtin's name: DefineBinding refuses it.) Defining the same builtin
// again answers the symbol already defined. An empty name is a slot no builtin holds (vm.BuiltinFunctionNames): nothing
// is defined, and the answer is nil.
func (t *SymbolTable) DefineBuiltin(index int, name string) *Symbol {
	if name == "" {
		return nil
	}
	if t.parent != nil {
		return t.parent.DefineBuiltin(index, name)
	}

	prev, defined := t.store[name]
	if defined && prev.Scope == ScopeBuiltin && prev.Index == index {
		return prev
	}
	if defined {
		for _, s := range t.builtinSymbols {
			if s.Name == name && s.Index == index {
				return s // already defined, and shadowed
			}
		}
	}
	symbol := &Symbol{
		Name:  name,
		Index: index,
		Scope: ScopeBuiltin,
	}
	if !defined {
		t.store[name] = symbol
	}
	t.builtinSymbols = append(t.builtinSymbols, symbol)
	return symbol
}

// Resolve resolves a symbol with a given name.
func (t *SymbolTable) Resolve(
	name string,
	recur bool,
) (*Symbol, int, bool) {
	symbol, ok := t.store[name]
	if ok {
		// symbol can be used if
		if symbol.Scope != ScopeLocal || // it's not of local scope, OR,
			symbol.LocalAssigned || // it's assigned at least once, OR,
			recur { // it's defined in higher level
			return symbol, 0, true
		}
	}

	if t.parent == nil {
		return nil, 0, false
	}

	symbol, depth, ok := t.parent.Resolve(name, true)
	if !ok {
		return nil, 0, false
	}
	depth++

	// if symbol is defined in parent table and if it's not global/builtin
	// then it's free variable.
	if !t.block && depth > 0 &&
		symbol.Scope != ScopeGlobal &&
		symbol.Scope != ScopeBuiltin &&
		symbol.Scope != ScopeAlias { // an alias has no value to capture
		return t.defineFree(symbol), depth, true
	}
	return symbol, depth, true
}

// DefinedOutside answers the symbol a scope enclosing this one — an outer block or function, the globals, the
// builtins — defines for name, the innermost; nil when none does. It defines nothing (unlike Resolve, it never
// records a free variable).
func (t *SymbolTable) DefinedOutside(name string) *Symbol {
	for s := t.parent; s != nil; s = s.parent {
		if sym, ok := s.store[name]; ok {
			return sym
		}
	}
	return nil
}

// Fork creates a new symbol table for a new scope.
func (t *SymbolTable) Fork(block bool) *SymbolTable {
	return &SymbolTable{
		store:  make(map[string]*Symbol),
		parent: t,
		block:  block,
	}
}

// Parent returns the outer scope of the current symbol table.
func (t *SymbolTable) Parent(skipBlock bool) *SymbolTable {
	if skipBlock && t.block {
		return t.parent.Parent(skipBlock)
	}
	return t.parent
}

// MaxSymbols returns the total number of symbols defined in the scope.
func (t *SymbolTable) MaxSymbols() int {
	return t.maxDefinition
}

// FreeSymbols returns free symbols for the scope.
func (t *SymbolTable) FreeSymbols() []*Symbol {
	return t.freeSymbols
}

// BuiltinSymbols returns builtin symbols for the scope.
func (t *SymbolTable) BuiltinSymbols() []*Symbol {
	if t.parent != nil {
		return t.parent.BuiltinSymbols()
	}
	return t.builtinSymbols
}

// IsBuiltin reports whether name, looked up from this scope outwards, is a builtin symbol: the innermost scope that
// defines the name decides, so a binding, a global, a local or a parameter of the name answers false. It defines
// nothing (unlike Resolve, it never records a free variable): for the optimizer, which asks about a whole tree
// before any of its scopes exist.
func (t *SymbolTable) IsBuiltin(name string) bool {
	for s := t; s != nil; s = s.parent {
		if sym, ok := s.store[name]; ok {
			return sym.Scope == ScopeBuiltin
		}
	}
	return false
}

// ResolveBuiltin looks up the fixed index of the builtin originally registered under name, via BuiltinSymbols
// rather than the (possibly shadowed) name->symbol store consulted by Resolve. Unlike Resolve, this is never
// affected by a later `name := ...` reassignment anywhere in scope — it always finds the true builtin binding.
// Used to compile language constructs that are sugar for a specific builtin (e.g. the "low..high" range literal
// for range()) without letting the sugar be shadowed the way writing the call by hand would be.
func (t *SymbolTable) ResolveBuiltin(name string) (*Symbol, bool) {
	for _, sym := range t.BuiltinSymbols() {
		if sym.Name == name {
			return sym, true
		}
	}
	return nil, false
}

// snapshotGlobals returns a fresh root SymbolTable with the same builtins and global-scope symbol names as t's root,
// backed by independent storage so mutations against the snapshot never affect t. Used to validate an unoptimized
// AST against an isolated shadow compiler before the real optimize+compile pass runs.
func snapshotGlobals(t *SymbolTable) *SymbolTable {
	root := t
	for root.parent != nil {
		root = root.parent
	}

	snap := NewSymbolTable()
	for _, sym := range root.BuiltinSymbols() {
		snap.DefineBuiltin(sym.Index, sym.Name)
	}
	for name, sym := range root.store {
		if sym.Scope == ScopeGlobal {
			s := snap.Define(name)
			s.Type, s.Rest, s.ModVar = sym.Type, sym.Rest, sym.ModVar
		}
	}
	return snap
}

// VisibleNames answers the names an identifier can resolve to here, sorted, each once: the symbols of this scope
// that Resolve would answer, those of every enclosing scope, the globals and the builtins. For hints: the
// candidates of an unresolved reference's did-you-mean.
func (t *SymbolTable) VisibleNames() []string {
	var names []string
	for s, inner := t, true; s != nil; s, inner = s.parent, false {
		for name, sym := range s.store {
			if inner && sym.Scope == ScopeLocal && !sym.LocalAssigned {
				continue // not yet assigned in its own scope: Resolve does not answer it
			}
			if sym.Scope == ScopeAlias {
				continue // a type alias is no value
			}
			if name != "_" {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Names returns the name of all the symbols.
func (t *SymbolTable) Names() []string {
	names := make([]string, 0, len(t.store))
	for name := range t.store {
		names = append(names, name)
	}
	return names
}

func (t *SymbolTable) nextIndex() int {
	if t.block {
		return t.parent.nextIndex() + t.numDefinition
	}
	return t.numDefinition
}

func (t *SymbolTable) updateMaxDefs(numDefs int) {
	if numDefs > t.maxDefinition {
		t.maxDefinition = numDefs
	}
	if t.block {
		t.parent.updateMaxDefs(numDefs)
	}
}

func (t *SymbolTable) defineFree(original *Symbol) *Symbol {
	// TODO: should we check duplicates?
	t.freeSymbols = append(t.freeSymbols, original)
	symbol := &Symbol{
		Name:   original.Name,
		Index:  len(t.freeSymbols) - 1,
		Scope:  ScopeFree,
		Type:   original.Type, // a store from the closure is checked as the variable's own
		Result: original.Result,
		Rest:   original.Rest,
		Unset:  original.Unset,
		ModVar: original.ModVar,
	}
	t.store[original.Name] = symbol
	return symbol
}
