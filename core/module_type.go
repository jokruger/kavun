package core

import (
	"fmt"

	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
)

// A module: what `import` binds a name to.
//
// ## Overview
//
// A module is a **namespace**, not a value. `m := import("math")` declares the module name `m` (as does `module m =
// import("math")`), and the name is used only to read what the module exports: its functions and constants for a
// builtin module, the names a source module marks with `export`. Every builtin module — the standard library ones
// and any an embedder registers — and every source module is of this one type, `module`:
//
// ```go
// math := import("math")
// math.hypot(3, 4)       // => 5.0 — a function called through the module
// math.pi                // => 3.141592653589793 — a constant
// [0, 0.0].map(math.cos) // => [1.0, 1.0] — a function read as a value
// hypot, pi := math      // destructuring by name
// hypot(6, 8)            // => 10.0
// math@("pi", "e")       // => {"e": 2.718281828459045, "pi": 3.141592653589793} — a record of the named exports
// ```
//
// Every use of a module is decided at compile time: a name the module does not export is a compile error, and so is
// any use of the module name that is not a read of its exports — passing it (`f(math)`), storing it (`x := math`,
// `[math]`), comparing it, testing it, iterating it (`for k in math`, `len(math)`), reading a name computed at run
// time (`math[k]`), a soft read (`math.?pi`), or a rest target. `math@("hypot", "pi")` is the way to pass what a module
// exports as a value: a record of the names it lists. See [language.md § Modules](kavun:doc/language#modules).
//
// Which builtin modules a script may import is the host's decision. By default only the **pure** ones (they only
// compute) are importable; a world-touching module (`clock`, `exec`, `fs`, `io`, `os`) needs a grant, checked at
// compile time and again by the VM before the bytecode runs (`module_not_allowed`). See [embedding.md § The module
// grant](kavun:doc/embedding#the-module-grant).
//
// ## Reads
//
// | form | reads |
// | --- | --- |
// | `m.name` | the export: a function value or a constant |
// | `m.name(args)` | the export, called |
// | `m.(a, b)` | an array of the exports, in the order written |
// | `a, b := m` | the exports named like the targets |
// | `m@("a", "b")` | a new **record** of the named exports (literal names only) |
//
// A module has no members of its own: no conversion, no `format`, no `copy`. A module is never assigned, and nothing
// is assigned into it.
//
// ## Source modules
//
// A source module initialises at most once per run: its first import runs its top-level code, and every later import
// is the same module. It holds nothing that changes — when its top-level code ends, every value its scope reaches is
// frozen, the variables its closures captured included, and a function of the module storing into a module-scope
// variable is a compile error — and initialising it
// has no world effects: a world module's function called in its top-level code is a compile error, and one reached
// indirectly while it initialises raises `module_not_allowed`. See [language.md § What a module
// holds](kavun:doc/language#what-a-module-holds).
//
//kavun:type module

// moduleDescr is the descriptor every module type starts from; ModuleBuilder adds the module's functions (its
// Methods) and its Properties. The hooks reach the module through moduleDefs[v.Type]. A script reaches a module only
// through the reads the compiler checks, so the descriptor answers those reads and nothing else.
func moduleDescr() ValueTypeDescr {
	d := DefaultValueType
	d.Name = ConstHook("module")                             // PURE by contract
	d.String = moduleTypeString                              // PURE by contract
	d.Format = moduleTypeFormat                              // PURE by contract
	d.EncodeBinary = codeEncodeBinary                        // PURE by contract (refuses: code, not data)
	d.DecodeBinary = codeDecodeBinary                        // IMPURE by contract (refuses: code, not data)
	d.IsTrue = moduleTypeIsTrue                              // PURE by contract (raises: a module is no value)
	d.AccessNamedProperty = PropertyByLookup                 // PURE by contract
	d.AccessIndex = moduleTypeAccessIndex                    // PURE by contract (the subset's read of a name)
	d.Gather = moduleTypeGather                              // PURE by contract (m@("a", "b"): a record)
	d.Positional = false                                     // a keyed read
	d.CallNamedMethod = moduleTypeCallNamedMethod            // METHOD-DEPENDENT by contract
	d.IsNamedMethodPure = func(string) bool { return false } // every member is in the table
	return d
}

func moduleName(v Value) string {
	if def := moduleDefs[v.Type]; def != nil {
		return def.Name
	}
	if v.Type == value.SourceModule {
		return sourceModuleOf(v).name
	}
	return fmt.Sprintf("<module:%d>", v.Type)
}

// A module renders as <module math>: it is no value a script holds, so only a host or a message renders one.
func moduleTypeString(v Value) string {
	return "<module " + moduleName(v) + ">"
}

func moduleTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics("module", sp, fspec.AlignLeft), nil
	}
	return fspec.ApplyGenerics(ValueTypes[v.Type].String(v), sp, fspec.AlignLeft), nil // an embedder may amend String
}

// A module has no truth value: no script holds one, and a host refuses to pass one, so nothing may read a module as
// false.
func moduleTypeIsTrue(Value) (bool, error) {
	return false, errs.NewInvalidValueError("a module is neither true nor false: a module is a namespace, not a value")
}

func moduleTypeCallNamedMethod(vm VM, v Value, name string, args []Value) (Value, error) {
	d := &ValueTypes[v.Type]
	if id := member.Lookup(name); id != member.Unknown && int(id) < len(d.Methods) && d.Methods[id].Fn != nil {
		return d.Methods[id].Call(vm, v, id, args)
	}
	return Undefined, newModuleNoMemberError(errs.KindInvalidMethod, v.Type, moduleName(v), name, false)
}

// The subset m@("name", …) reads each name as m.name does; a name the module does not have is the miss. Only a string
// is a name.
func moduleTypeAccessIndex(v Value, k Value) (Value, bool, error) {
	if k.Type != value.String {
		return Undefined, false, errs.NewInvalidIndexTypeError("key access", "string", k.TypeName())
	}
	name := *(*string)(k.Ptr)
	return v.AccessProperty(nil, member.Lookup(name), name)
}

// m@("a", "b"): a module holds no subset of its own, so the named members come back as a new record.
func moduleTypeGather(vm VM, _ Value, keys []Value, vals []Value, kept []bool) (Value, error) {
	if err := Charge(vm, "subset", MapFootprint(keptCount(kept), 0)); err != nil {
		return Undefined, err
	}
	return NewRecordValue(keptMap(keys, vals, kept), false), nil
}

// newModuleNoMemberError is a module's miss, as a selector (kind invalid_selector) or a call (invalid_method), of
// module t named module — read by name (m.name, m.name(…)) or by key (index: the subset, m.(a, b)); its hint is
// moduleMemberHint's.
func newModuleNoMemberError(kind string, t uint8, module string, name string, index bool) *errs.Error {
	e := errs.NewRecoverableError(kind, fmt.Sprintf("module '%s' has no member '%s'", module, name))
	e.Hint = moduleMemberHint(t, module, name, kind == errs.KindInvalidMethod, index)
	return e
}
