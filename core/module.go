package core

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"unsafe"

	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

// ModuleDef is a registered builtin module: a TYPE (module id == type id) whose Methods entries are its functions and
// whose Properties entries answer its function values and constants. Scripts reach its value through import.
type ModuleDef struct {
	Name string
	Type uint8        // type id == module id
	Pure bool         // the default grant is every module with Pure (compiler and VM)
	New  func() Value // the value import answers; builtin modules answer one singleton

	roster Value   // frozen record name → value, functions and constants: the names it exports
	types  []uint8 // the types the module owns (registered with it, ModuleBuilder.Type)
}

var (
	moduleDefs   [256]*ModuleDef
	moduleByName = map[string]*ModuleDef{}
	typeOwners   [256]*ModuleDef // the module that registered a module-owned type
)

// LookupModule answers the module registered under name.
func LookupModule(name string) (*ModuleDef, bool) {
	def, ok := moduleByName[name]
	return def, ok
}

// ModuleByType answers the module registered at type id t, or nil.
func ModuleByType(t uint8) *ModuleDef {
	return moduleDefs[t]
}

// HasMember reports whether m.name answers a value on the module — one of its functions or constants — exactly the
// hits of the module's property access. The compiler uses it to check every name a script reads through the module.
func (d *ModuleDef) HasMember(name string) bool {
	id := member.Lookup(name)
	if id == member.Unknown {
		return false
	}
	t := &ValueTypes[d.Type]
	return (int(id) < len(t.Properties) && t.Properties[id].Get != nil) ||
		(int(id) < len(t.Methods) && t.Methods[id].Fn != nil)
}

// IsFunction reports whether m.name is one of the module's functions (a constant is not): the compiler refuses a
// call of a constant.
func (d *ModuleDef) IsFunction(name string) bool {
	id := member.Lookup(name)
	if id == member.Unknown {
		return false
	}
	t := &ValueTypes[d.Type]
	return int(id) < len(t.Methods) && t.Methods[id].Fn != nil
}

// ExportNames answers the names the module exports — its functions and constants, from its registered roster —
// sorted. For hints: the candidates of an unknown module member's did-you-mean.
func (d *ModuleDef) ExportNames() []string {
	if d.roster.Type != value.Record {
		return nil
	}
	return slices.Sorted(maps.Keys((*Record)(d.roster.Ptr).Elements))
}

// MissHint answers the hint of a read of name, a name the module does not export — called (call: m.name(…)), read
// (m.name), or one of several (index: m.(a, b), the subset, a destructuring): the module's rows of the hint tables,
// the spelling fix, did-you-mean over its exports; the compiler gives it to the compile error of such a read.
func (d *ModuleDef) MissHint(name string, call, index bool) string {
	return moduleMemberHint(d.Type, d.Name, name, call, index)()
}

// ModuleNames answers every registered module name, sorted.
func ModuleNames() []string {
	names := make([]string, 0, len(moduleByName))
	for name := range moduleByName {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// PureModuleNames answers the names of the modules granted by default, sorted.
func PureModuleNames() []string {
	names := make([]string, 0, len(moduleByName))
	for name, def := range moduleByName {
		if def.Pure {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// ModuleBuilder declares a module's functions, constants and owned types, then registers it as a type:
//
//	core.NewModule(value.ModuleMath, "math", true).
//		Const(members.Pi, core.FloatValue(math.Pi)).
//		PureFn(members.Cbrt, 2, "(x)", mathCbrt).
//		Register()
//
// Builtin modules take a type id in 112–143 (their owned types 144–191), embedder modules one in 192–255 (shared
// with embedder types).
type ModuleBuilder struct {
	def    *ModuleDef
	descr  ValueTypeDescr
	roster map[string]Value
	slots  map[uint64]bool
	types  map[uint8]ownedType
	fns    map[uint64]*BuiltinFunction // the functions, by absolute slot: written into BuiltinFunctions by Register
	err    error
}

// ownedType is a type a module declares (ModuleBuilder.Type): its static name and its descriptor.
type ownedType struct {
	name  string
	descr ValueTypeDescr
}

// NewModule starts a module of type typeID. pure is the module's grant class: a pure module neither reads nor
// changes the world, and is importable without an explicit grant.
func NewModule(typeID uint8, name string, pure bool) *ModuleBuilder {
	def := &ModuleDef{Name: name, Type: typeID, Pure: pure}
	def.New = func() Value { return Value{Type: typeID, Immutable: true, Ptr: unsafe.Pointer(def)} }
	return &ModuleBuilder{def: def, descr: moduleDescr(), roster: map[string]Value{}, slots: map[uint64]bool{}, types: map[uint8]ownedType{}, fns: map[uint64]*BuiltinFunction{}}
}

// Fn declares a module function the optimizer never folds, at slot (0–127) of the module's builtin-function slots.
// template is its signature template ("(...parts)"); a malformed one is reported by Register.
func (b *ModuleBuilder) Fn(id member.ID, slot uint64, template string, fn NativeFunc) *ModuleBuilder {
	return b.fnTemplate(id, slot, template, fn, false)
}

// PureFn declares a module function the optimizer may fold: an explicit purity claim (docs/purity.md). template is
// as for Fn.
func (b *ModuleBuilder) PureFn(id member.ID, slot uint64, template string, fn NativeFunc) *ModuleBuilder {
	return b.fnTemplate(id, slot, template, fn, true)
}

// Returns sets the result declaration as written ("int", "int quotient, int remainder") of the function id declared
// before it, which the function's FuncInfo answers as Result — as a builtin-function value and as a bound member of
// the module. The generated registration calls it for a function declared by a function header. Naming no declared
// function is the builder's refusal, reported by Register.
func (b *ModuleBuilder) Returns(id member.ID, result string) *ModuleBuilder {
	if b.err != nil {
		return b
	}
	for _, f := range b.fns {
		if f.Name == id.String() && int(id) < len(b.descr.Methods) && b.descr.Methods[id].Fn != nil {
			f.Result = result
			b.descr.Methods[id].result = result
			return b
		}
	}
	return b.fail(fmt.Errorf("Returns: %q is no function of the module", id.String()))
}

// fnTemplate parses template and declares the function; a malformed template is the builder's refusal, reported
// by Register rather than panicking.
func (b *ModuleBuilder) fnTemplate(id member.ID, slot uint64, template string, fn NativeFunc, pure bool) *ModuleBuilder {
	if b.err != nil {
		return b
	}
	sig, err := ParseSignature(template)
	if err != nil {
		return b.fail(fmt.Errorf("function %q: %w", id.String(), err))
	}
	return b.fn(id, slot, fn, sig, pure)
}

func (b *ModuleBuilder) fn(id member.ID, slot uint64, fn NativeFunc, sig Signature, pure bool) *ModuleBuilder {
	name, ok := b.name(id)
	if !ok {
		return b
	}
	if slot >= ModuleSlotSize {
		return b.fail(fmt.Errorf("function %q: slot %d out of range (max: %d)", name, slot, ModuleSlotSize-1))
	}
	abs := uint64(b.def.Type)*ModuleSlotSize + slot
	if b.slots[slot] || BuiltinFunctions[abs] != nil {
		return b.fail(fmt.Errorf("function %q: slot %d already filled", name, slot))
	}
	b.slots[slot] = true
	if !b.def.Pure {
		fn = worldFunction(b.def.Name, name, fn)
	}
	b.fns[abs] = &BuiltinFunction{FuncInfo: FuncInfo{Name: name, Sig: sig}, Func: fn, Module: b.def.Name, Pure: pure}
	fnValue := BuiltinFunctionValue(abs)
	call := func(vm VM, _ Value, _ member.ID, args []Value) (Value, error) { return fn(vm, args) }
	b.method(id, Method{Fn: call, Pure: pure, Sig: sig, name: b.def.Name + "." + name})
	b.property(id, NewPureProperty(func(VM, Value, member.ID) (Value, error) { return fnValue, nil }, nil))
	b.roster[name] = fnValue
	return b
}

// worldFunction is fn, the function name of the world module module (not pure: it reads or changes the world),
// refusing to run while a source module initialises: initialising a module has no world effects (docs/language.md
// § Modules). The compiler refuses such a call written in a module's top-level code; this refuses one reached
// indirectly — through a function the top level calls, or a callback. Only a world module's functions pay the check:
// one interface call, which answers at once outside initialisation.
func worldFunction(module, name string, fn NativeFunc) NativeFunc {
	return func(vm VM, args []Value) (Value, error) {
		if vm != nil {
			if m := vm.InitialisingModule(); m != "" {
				return Undefined, errs.NewRecoverableError(errs.KindModuleNotAllowed, fmt.Sprintf("module '%s' calls %s.%s while it initialises: initialising a module has no world effects", m, module, name))
			}
		}
		return fn(vm, args)
	}
}

// Const declares a module constant.
func (b *ModuleBuilder) Const(id member.ID, val Value) *ModuleBuilder {
	name, ok := b.name(id)
	if !ok {
		return b
	}
	b.property(id, NewPureProperty(func(VM, Value, member.ID) (Value, error) { return val, nil }, nil))
	b.roster[name] = val
	return b
}

// Type declares a type the module owns (fs.file, rand.generator, …), registered together with the module: a builtin
// module's in 144–191, an embedder module's in the embedder range. This is the only way a module-owned type enters
// the type table. name is its static name, its full name: the module's name, ".", then the type's own
// (`fin.year_fraction`); Register refuses one without that prefix, and — as SetValueType does — one that is not
// dot-separated lowercase snake_case, a builtin type's, reserved, or held by another type.
func (b *ModuleBuilder) Type(typeID uint8, name string, descr ValueTypeDescr) *ModuleBuilder {
	if _, ok := b.types[typeID]; ok {
		return b.fail(fmt.Errorf("type id %d declared twice", typeID))
	}
	b.types[typeID] = ownedType{name: name, descr: descr}
	return b
}

// Descr answers the module type's descriptor so an embedder can amend hooks before Register.
func (b *ModuleBuilder) Descr() *ValueTypeDescr {
	return &b.descr
}

// New sets the value import answers (default: one immutable singleton). The descriptor's hooks reach the module
// through its type id, never through Ptr, so a per-import factory may keep its own state there.
func (b *ModuleBuilder) New(f func() Value) *ModuleBuilder {
	b.def.New = f
	return b
}

// Register installs the module and its type. Builtin registration panics on the error at init.
func (b *ModuleBuilder) Register() error {
	t, name := b.def.Type, b.def.Name
	if b.err != nil {
		return errs.NewHostError(fmt.Sprintf("(module %s) %v", name, b.err))
	}
	if t < value.ModuleBase64 || (t > value.Reserved191 && t < value.FirstUserDefinedType) {
		return errs.NewHostError(fmt.Sprintf("(module %s) type id %d is not a module type id", name, t))
	}
	if moduleDefs[t] != nil {
		return errs.NewHostError(fmt.Sprintf("(module %s) type id %d is already module '%s'", name, t, moduleDefs[t].Name))
	}
	if _, ok := moduleByName[name]; ok {
		return errs.NewHostError(fmt.Sprintf("(module %s) name already registered", name))
	}
	if _, ok := registeredEnums[name]; ok {
		return errs.NewHostError(fmt.Sprintf("(module %s) the name is a registered enum's", name))
	}
	for _, e := range ModuleEnums(name) { // the module's enums (name.x): an export of the name x would hide one
		if _, own, _ := strings.Cut(e.name, "."); b.has(own) {
			return errs.NewHostError(fmt.Sprintf("(module %s) %q is the name of its enum %s", name, own, e.name))
		}
	}
	if t >= value.FirstUserDefinedType && (typeOwners[t] != nil || embedderTypes[t]) {
		return errs.NewHostError(fmt.Sprintf("(module %s) type id %d is already a registered type", name, t))
	}
	// Everything is checked before anything is installed: a refused module leaves no type, name, owner or function
	// slot behind, and the same registration can be retried.
	for abs := range b.fns {
		if BuiltinFunctions[abs] != nil {
			return errs.NewHostError(fmt.Sprintf("(module %s) function %q: slot %d already filled", name, b.fns[abs].Name, abs-uint64(t)*ModuleSlotSize))
		}
	}
	ids := slices.Sorted(maps.Keys(b.types))
	names := map[string]bool{}
	for _, id := range ids {
		o := b.types[id]
		switch {
		case t < value.FirstUserDefinedType && (id < value.ExecProcess || id > value.Reserved191):
			return errs.NewHostError(fmt.Sprintf("(module %s) owned type id %d is outside 144–191", name, id))
		case t >= value.FirstUserDefinedType && (id < value.FirstUserDefinedType || id == t):
			return errs.NewHostError(fmt.Sprintf("(module %s) owned type id %d is not a free embedder type id", name, id))
		case typeOwners[id] != nil:
			return errs.NewHostError(fmt.Sprintf("(module %s) type id %d is already owned by module '%s'", name, id, typeOwners[id].Name))
		case moduleDefs[id] != nil:
			return errs.NewHostError(fmt.Sprintf("(module %s) type id %d is module '%s'", name, id, moduleDefs[id].Name))
		}
		if !strings.HasPrefix(o.name, name+".") {
			return errs.NewHostError(fmt.Sprintf("(module %s) type %d: name %q does not start with %q", name, id, o.name, name+"."))
		}
		if err := checkTypeName(id, o.name); err != nil {
			return errs.NewHostError(fmt.Sprintf("(module %s) type %d: %v", name, id, err))
		}
		if names[o.name] {
			return errs.NewHostError(fmt.Sprintf("(module %s) type %d: name %q declared twice", name, id, o.name))
		}
		names[o.name] = true
		d := o.descr
		if err := validateDescr(&d, false); err != nil {
			return errs.NewHostError(fmt.Sprintf("(module %s) type %d: %v", name, id, err))
		}
	}
	own := b.descr
	if err := validateDescr(&own, true); err != nil {
		return errs.NewHostError(fmt.Sprintf("(module %s) type %d: %v", name, t, err))
	}

	for abs, fn := range b.fns {
		BuiltinFunctions[abs] = fn
	}
	for _, id := range ids {
		o := b.types[id]
		installValueType(id, o.descr)
		if id >= value.FirstUserDefinedType {
			embedderTypes[id] = true
		}
		bindTypeName(id, o.name)
		typeOwners[id] = b.def
		b.def.types = append(b.def.types, id)
	}
	b.def.roster = NewRecordValue(b.roster, true)
	installValueType(t, b.descr)
	if t >= value.FirstUserDefinedType {
		embedderTypes[t] = true
	}
	bindModuleType(t)
	moduleDefs[t] = b.def
	moduleByName[name] = b.def
	return nil
}

// UnregisterModule removes an embedder module (type id 192–255): its registration, its builtin-function slots, its
// type descriptor and the types it owns. For host teardown and test harnesses.
func UnregisterModule(typeID uint8) error {
	if typeID < value.FirstUserDefinedType {
		return errs.NewHostError(fmt.Sprintf("(UnregisterModule) cannot unregister builtin module type %d", typeID))
	}
	def := moduleDefs[typeID]
	if def == nil {
		return errs.NewHostError(fmt.Sprintf("(UnregisterModule) no module at type %d", typeID))
	}
	base := uint64(typeID) * ModuleSlotSize
	clear(BuiltinFunctions[base : base+ModuleSlotSize])
	ValueTypes[typeID] = DefaultValueType
	embedderTypes[typeID] = false
	unbindTypeName(typeID)
	for _, id := range def.types {
		ValueTypes[id] = DefaultValueType
		embedderTypes[id] = false
		typeOwners[id] = nil
		unbindTypeName(id)
	}
	moduleDefs[typeID] = nil
	delete(moduleByName, def.Name)
	return nil
}

// name answers id's member name, recording the builder's first refusal: an unbound id, or a name this module already
// declares.
func (b *ModuleBuilder) name(id member.ID) (string, bool) {
	if b.err != nil {
		return "", false
	}
	name := id.String()
	switch {
	case id == member.Unknown || name == "":
		b.fail(fmt.Errorf("member id %d is not bound", id))
	case b.has(name):
		b.fail(fmt.Errorf("%q is declared twice", name))
	default:
		return name, true
	}
	return "", false
}

func (b *ModuleBuilder) has(name string) bool {
	_, ok := b.roster[name]
	return ok
}

func (b *ModuleBuilder) fail(err error) *ModuleBuilder {
	if b.err == nil {
		b.err = err
	}
	return b
}

func (b *ModuleBuilder) method(id member.ID, m Method) {
	if int(id) >= len(b.descr.Methods) {
		b.descr.Methods = slices.Grow(b.descr.Methods, int(id)+1-len(b.descr.Methods))[:id+1]
	}
	b.descr.Methods[id] = m
}

func (b *ModuleBuilder) property(id member.ID, p Property) {
	if int(id) >= len(b.descr.Properties) {
		b.descr.Properties = slices.Grow(b.descr.Properties, int(id)+1-len(b.descr.Properties))[:id+1]
	}
	b.descr.Properties[id] = p
}
