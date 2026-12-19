package core

import (
	"fmt"
	"maps"
	"slices"
	"unsafe"

	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
)

// SourceModule is the value `import` answers for a module written in Kavun — a file in a mount the embedder gives the
// compiler (Script.MountModules): the names the module exports (`export limit := 10`, `export f, g`), each read as a member,
// the way a builtin module's functions and constants are. Its Kavun type is `module`, the builtin modules' one; its
// own type id, value.SourceModule, is the kind every source module shares, as value.Enum is every enum's. The
// module's types (an exported alias or enum) are no members: the compiler resolves them, and they reach no value.
type SourceModule struct {
	name   string // the module's name: its path from the mount root, without the extension (`rules/vat`)
	roster Value  // a frozen record: export name -> value
}

// NewSourceModuleValue answers the module value of the source module name exporting exports (a record, frozen in
// place: the module is read-only).
func NewSourceModuleValue(name string, exports Value) Value {
	exports.Immutable = true
	m := &SourceModule{name: name, roster: exports}
	return Value{Type: value.SourceModule, Immutable: true, Ptr: unsafe.Pointer(m)}
}

// FreezeModule ends the initialisation of the source module m holds: every value it reaches is marked immutable in
// place — its exports, everything they hold, and the variables its functions capture (a closure's free variables,
// each marked Frozen so a store into it raises, through containers, an error's payload and a bound member's
// receiver) — so nothing reachable from the module's
// scope changes after it (docs/language.md § Modules). The VM calls it once per module per run (StoreModule), when
// nothing outside the module can reach those values yet. Cycles are walked once.
func FreezeModule(m Value) {
	if m.Type != value.SourceModule {
		return
	}
	freezeReachable(&sourceModuleOf(m).roster, make(map[unsafe.Pointer]bool))
}

// freezeReachable marks v and everything it reaches immutable, in place; seen holds the bodies already walked.
func freezeReachable(v *Value, seen map[unsafe.Pointer]bool) {
	v.Immutable = true
	switch v.Type {
	case value.Array, value.Dict, value.Record, value.Error, value.CompiledFunction, value.BoundMember:
	default:
		return
	}
	if v.Ptr == nil || seen[v.Ptr] {
		return
	}
	seen[v.Ptr] = true
	switch v.Type {
	case value.Array:
		o := (*Array)(v.Ptr)
		for i := range o.Elements {
			freezeReachable(&o.Elements[i], seen)
		}
	case value.Dict:
		o := (*Dict)(v.Ptr)
		for k, e := range o.Elements {
			freezeReachable(&e, seen)
			o.Elements[k] = e
		}
	case value.Record:
		o := (*Record)(v.Ptr)
		for k, e := range o.Elements {
			freezeReachable(&e, seen)
			o.Elements[k] = e
		}
	case value.Error:
		freezeReachable(&(*Error)(v.Ptr).Payload, seen)
	case value.CompiledFunction:
		for _, p := range (*CompiledFunction)(v.Ptr).Free {
			if p != nil {
				p.Frozen = true // a store into it raises (the VM's StoreFree)
				freezeReachable(&p.Value, seen)
			}
		}
	case value.BoundMember:
		freezeReachable(&(*BoundMember)(v.Ptr).Receiver, seen)
	}
}

// ExportNames answers the names a source module value exports, sorted.
func (m *SourceModule) ExportNames() []string {
	return slices.Sorted(maps.Keys((*Record)(m.roster.Ptr).Elements))
}

// TypeSourceModule is the descriptor of every source module value: a module's (moduleDescr), whose members are the
// module's exports, read from its roster.
var TypeSourceModule = func() ValueTypeDescr {
	d := moduleDescr()
	d.AccessNamedProperty = sourceModuleAccessNamedProperty // PURE by contract
	d.CallNamedMethod = sourceModuleCallNamedMethod         // CALLABLE-DEPENDENT by contract (calls the export)
	return d
}()

// IsModule reports whether t is a module type — a builtin or an embedder's module, or the source modules' kind: a
// value of it is of the Kavun type `module`.
func IsModule(t uint8) bool {
	return moduleDefs[t] != nil || t == value.SourceModule
}

// HostModuleError is the refusal of a module value a host hands to a script (a binding, an argument of VM.Call, a
// value ValueOf converts): a module is a namespace, not a value (docs/language.md § Modules), on both sides of the
// host boundary. context names the entry (`Compiled.Set`).
func HostModuleError(context, name string) error {
	return errs.NewHostError("(" + context + ") module " + name + " is no value: a script imports a module itself; pass what it exports as a record")
}

// ModuleValueName answers how a refusal names the module v holds.
func ModuleValueName(v Value) string {
	if v.Type == value.SourceModule {
		return sourceModuleOf(v).name
	}
	if d := moduleDefs[v.Type]; d != nil {
		return d.Name
	}
	return "?"
}

// isModuleType is IsModule.
func isModuleType(t uint8) bool { return IsModule(t) }

// sourceModuleOf answers the source module v holds.
func sourceModuleOf(v Value) *SourceModule {
	return (*SourceModule)(v.Ptr)
}

// m.name: the export named name; false is the miss.
func sourceModuleAccessNamedProperty(_ VM, v Value, name string) (Value, bool, error) {
	e, ok := recordField(sourceModuleOf(v).roster, name)
	return e, ok, nil
}

// m.name(args): the export named name, called.
func sourceModuleCallNamedMethod(vm VM, v Value, name string, args []Value) (Value, error) {
	e, ok := recordField(sourceModuleOf(v).roster, name)
	if !ok {
		return Undefined, newModuleNoMemberErrorOf(errs.KindInvalidMethod, v, name, false)
	}
	if !e.IsCallable() {
		return Undefined, errs.NewRecoverableError(errs.KindNotCallable, fmt.Sprintf("module '%s': %s is not callable, got %s", sourceModuleOf(v).name, name, e.TypeName()))
	}
	return e.Call(vm, args)
}

// newModuleNoMemberErrorOf is newModuleNoMemberError for the module value v: a source module's miss is hinted with
// did-you-mean over its exports only — its name is its author's, never a builtin module's.
func newModuleNoMemberErrorOf(kind string, v Value, name string, index bool) *errs.Error {
	if v.Type != value.SourceModule {
		return newModuleNoMemberError(kind, v.Type, moduleName(v), name, index)
	}
	m := sourceModuleOf(v)
	e := errs.NewRecoverableError(kind, fmt.Sprintf("module '%s' has no member '%s'", m.name, name))
	exports := m.ExportNames()
	e.Hint = func() string {
		if !hint.Quotable(name) {
			return ""
		}
		return hint.DidYouMean(name, exports)
	}
	return e
}
