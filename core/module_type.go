package core

import (
	"fmt"
	"slices"

	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
)

// A builtin module, as `import` answers it.
//
// ## Overview
//
// `import("math")` answers a value of type `module`: the module's functions and constants are its **members**, it
// is read-only, and it has no content of its own to convert. Every builtin module — the standard library ones and
// any an embedder registers — is its own type with this one Kavun type name, so scripts see one shape:
//
// ```go
// math := import("math")
// type_name(math)        // => "module"
// math.cbrt(27)          // => 3.0 — a member call
// math.pi                // => 3.141592653589793 — a constant member
// [8, 27].map(math.cbrt) // => [2.0, 3.0] — a function member read as a value
// format(math)           // `import("math")` — it renders as the expression that answers it
// ```
//
// A source module (`import("./helpers")`, or one added with `Script.AddCustomModule`) is a `module` value too: its
// members are the names it `export`s, each frozen, beside the members every module answers. See
// [language.md § Modules](kavun:doc/language#modules).
//
// Which builtin modules a script may import is the host's decision. By default only the **pure** ones (they only
// compute) are importable; a world-touching module (`clock`, `exec`, `fs`, `io`, `os`) needs a grant, checked at
// compile time and again by the VM before the bytecode runs (`module_not_allowed`). See [embedding.md § The module
// grant](kavun:doc/embedding#the-module-grant).
//
// ## Operators
//
// | operator | reading | example |
// | --- | --- | --- |
// | `==` / `!=` | the same module (for a builtin module: the same import) | `import("math") == import("math")` → `true` |
// | `in` | a member name | `"pi" in math` → `true`; `1 in math` → `false` |
// | `!` | truthiness — a module is always truthy | `!math` → `false` |
// | `m[k]` | the member named `k`, as `m.k` reads it; `k` a string | `math["pi"]` → `3.141592653589793` |
// | `m[?k]` | the soft read: a name the module lacks answers `undefined` | `math[?"zz"]` → `undefined` |
// | `m[k1, k2]`, `m[k,]`, `m.(a, b)` | an array of the members (a key list, the name form — also for one key or name) | `math["cbrt", "pi"]` → `[math.cbrt, math.pi]` |
// | `m@(k1, k2)` | a new **record** of the named members (the subset access; a module holds no subset of its own) | `math@("cbrt", "pi")` → `{cbrt: math.cbrt, pi: math.pi}` |
// | `m[k] = v`, `m[k1, k2] = v`, `m.k = v` | **not defined** — a module is read-only: each raises `not_assignable` | `math["pi"] = 1` |
// | everything else | raises `invalid_binary_operator` / `invalid_unary_operator` | `math + 1`, `math < math`, `-math` |
//
// A module is not sliceable and not callable. Its index takes a member name: `math["pi"]` is `math.pi` (below).
//
// ## Functions and constants
//
// A module answers its own functions and constants (listed on its module page), plus the universal members every
// module answers, listed below. It has **no** `string()`: a module has no text content, so `string(math)` raises
// `conversion` and `math.string()` raises like any missing member.
//
// | member | answers |
// | --- | --- |
// | its functions | `m.f(args)` calls; `m.f` is the [function](kavun:type/function) value — the same value every time (`math.cbrt == math.cbrt`) |
// | its constants | the constant's value |
//
// A name the module does not have raises, naming the module — as a read and as a call:
//
// ```go
// math := import("math")
// math.pii       // Error: invalid_selector: module 'math' has no member 'pii'
// math.pii()     // Error: invalid_method: module 'math' has no member 'pii'
// math.pi = 1    // Error: not_assignable: module 'math' is read-only: cannot assign member 'pi'
// ```
//
// The soft selector `m.?name` reads a member that may be absent: a missing name answers `undefined` instead of
// raising, so a script can probe for an optional member:
//
// ```go
// math := import("math")
// math.?pi          // => 3.141592653589793
// math.?pii         // => undefined
// math.?pii()       // Error: not_callable
// ```
//
// The index reads a member by a name computed at run time: `m["name"]` is `m.name`, with the same miss
// (`invalid_selector`, or `undefined` for `m[?"name"]`); a key that is not a string raises `invalid_index_type`. A key
// list `m["a", "b"]` and the name form `m.(a, b)` read several members into an array, which unpacks — the way to
// import names under names of one's own ([language § Key lists](kavun:doc/language#key-lists-xk1-k2)):
//
// ```go
// math := import("math")
// math["pi"] == math.pi       // => true
// math[?"pii"]                // => undefined
// math["pii"]                 // Error: invalid_selector: module 'math' has no member 'pii'
// math[1]                     // Error: invalid_index_type
// root, tau := math["cbrt", "pi"]
// root(27)                    // => 3.0
// root2, ?nope := import("math").(cbrt, ?nope)
// nope                        // => undefined
// ```
//
// ## Size and iteration
//
// `len(m)` counts its functions and constants; `for k, v in m` visits them sorted by name, with functions as
// [function](kavun:type/function) values:
//
// ```go
// h := import("hex")
// len(h)                                  // => 2
// names := []
// for k, _ in h { names.push_in_place(k) }
// names                                   // => ["decode", "encode"]
// ```
//
// ## Destructuring
//
// A module destructures by name: each target reads the member named like it, as `m.name` does, and `?name` binds
// `undefined` for a member the module lacks. A module cannot be narrowed, so a named `...rest` raises. When the
// value is written `import("<builtin module>")`, the compiler checks the names (see [language.md § Destructuring assignment](kavun:doc/language#destructuring-assignment)):
//
// ```go
// cbrt, pi, ?nope := import("math")
// cbrt(27)                        // => 3.0
// nope                            // => undefined
// m := import("math")
// pi2, ...rest := m               // Error: invalid_unpack_type
// ```
//
//kavun:type module

// moduleDescr is the descriptor every module type starts from — its Methods a copy of the universal members, never
// the generated table itself; ModuleBuilder adds the module's functions and its Properties. The
// hooks reach the module through moduleDefs[v.Type], never through Ptr, so an embedder factory may use Ptr.
func moduleDescr() ValueTypeDescr {
	d := DefaultValueType
	d.Name = ConstHook("module")                                    // PURE by contract
	d.String = moduleTypeString                                     // PURE by contract
	d.Format = moduleTypeFormat                                     // PURE by contract
	d.EncodeBinary = codeEncodeBinary                               // PURE by contract (refuses: code, not data)
	d.DecodeBinary = codeDecodeBinary                               // IMPURE by contract (refuses: code, not data)
	d.IsTrue = Const2Hook[bool, error](true, nil)                   // PURE by contract
	d.Equal = moduleTypeEqual                                       // PURE by contract
	d.Copy = func(v Value, _ bool) (Value, error) { return v, nil } // PURE by contract
	d.IsIterable = ConstHook(true)                                  // PURE by contract
	d.Iterator = moduleTypeIterator                                 // PURE by contract (constructs fresh iterator)
	d.Len = moduleTypeLen                                           // PURE by contract
	d.Contains = moduleTypeContains                                 // PURE by contract
	d.AccessNamedProperty = PropertyByLookup                        // PURE by contract
	d.AccessIndex = moduleTypeAccessIndex                           // PURE by contract (m["name"] is m.name)
	d.Gather = moduleTypeGather                                     // PURE by contract (m@("a", "b"): a record)
	d.Positional = false                                            // a keyed read: m["name"]
	d.AssignNamedProperty = moduleTypeAssignNamedProperty           // IMPURE by contract (refuses: a module is read-only)
	d.AssignIndex = moduleTypeAssignIndex                           // IMPURE by contract (refuses: a module is read-only)
	d.AssignIndexMany = moduleTypeAssignIndexMany                   // IMPURE by contract (refuses: a module is read-only)
	d.CallNamedMethod = moduleTypeCallNamedMethod                   // METHOD-DEPENDENT by contract
	d.IsNamedMethodPure = func(string) bool { return false }        // every member is in the table

	d.Methods = slices.Clone(moduleTypeMethods) // the universal members; ModuleBuilder adds the module's functions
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

// A module renders as the expression that answers it: import("math").
func moduleTypeString(v Value) string {
	return fmt.Sprintf("import(%q)", moduleName(v))
}

func moduleTypeFormat(v Value, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics("module", sp, fspec.AlignLeft), nil
	}
	return fspec.ApplyGenerics(ValueTypes[v.Type].String(v), sp, fspec.AlignLeft), nil // an embedder may amend String
}

func moduleTypeEqual(v Value, other Value, final bool) bool {
	if other.Type == v.Type {
		return other.Ptr == v.Ptr
	}
	if final {
		return false
	}
	return ValueTypes[other.Type].Equal(other, v, true)
}

func moduleRoster(v Value) Value {
	if v.Type == value.SourceModule {
		return sourceModuleOf(v).roster
	}
	return moduleDefs[v.Type].roster
}

// for k, v in math: the members sorted by name, as the roster record iterates.
func moduleTypeIterator(v Value) (Value, error) {
	return recordTypeIterator(moduleRoster(v))
}

func moduleTypeLen(v Value) int64 {
	return recordTypeLen(moduleRoster(v))
}

// "pi" in math: a member name.
func moduleTypeContains(v Value, e Value) (bool, error) {
	return recordTypeContains(moduleRoster(v), e)
}

func moduleTypeCallNamedMethod(vm VM, v Value, name string, args []Value) (Value, error) {
	d := &ValueTypes[v.Type]
	if id := member.Lookup(name); id != member.Unknown && int(id) < len(d.Methods) && d.Methods[id].Fn != nil {
		return d.Methods[id].Call(vm, v, id, args)
	}
	return Undefined, newModuleNoMemberError(errs.KindInvalidMethod, v.Type, moduleName(v), name, false)
}

// m["name"] reads the member name, as m.name does; a name the module does not have is the miss. Only a string is
// a member name.
func moduleTypeAccessIndex(v Value, k Value) (Value, bool, error) {
	if k.Type != value.String {
		return Undefined, false, errs.NewInvalidIndexTypeError("key access", "string", k.TypeName())
	}
	name := *(*string)(k.Ptr)
	return v.AccessProperty(nil, member.Lookup(name), name)
}

// m@("a", "b"): a module holds no subset of its own, so the named members come back as a new record.
func moduleTypeGather(_ Value, keys []Value, vals []Value, kept []bool) (Value, error) {
	return NewRecordValue(keptMap(keys, vals, kept), false), nil
}

func moduleTypeAssignNamedProperty(_ VM, v Value, name string, _ Value) error {
	return newModuleReadOnlyError(moduleName(v), name)
}

func moduleTypeAssignIndex(v Value, k Value, _ Value) error {
	name, ok := k.AsString()
	if !ok {
		name = k.String()
	}
	return newModuleReadOnlyError(moduleName(v), name)
}

// m[k1, …, kn] = v refuses as m[k1] = v does; with no keys, it names no member.
func moduleTypeAssignIndexMany(v Value, keys []Value, vals []Value) error {
	if len(keys) > 0 {
		return moduleTypeAssignIndex(v, keys[0], vals[0])
	}
	return errs.NewRecoverableError(errs.KindNotAssignable, fmt.Sprintf("module '%s' is read-only", moduleName(v)))
}

// newModuleNoMemberError is a module's miss, as a selector (kind invalid_selector) or a call (invalid_method), of
// module t named module — read by name (m.name, m.name(…)) or by key (index: m["name"], m.(a, b)); its hint is
// moduleMemberHint's.
func newModuleNoMemberError(kind string, t uint8, module string, name string, index bool) *errs.Error {
	e := errs.NewRecoverableError(kind, fmt.Sprintf("module '%s' has no member '%s'", module, name))
	e.Hint = moduleMemberHint(t, module, name, kind == errs.KindInvalidMethod, index)
	return e
}

func newModuleReadOnlyError(module string, name string) *errs.Error {
	return errs.NewRecoverableError(errs.KindNotAssignable, fmt.Sprintf("module '%s' is read-only: cannot assign member '%s'", module, name))
}
