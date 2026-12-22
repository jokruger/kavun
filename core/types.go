package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
	"uuid"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/ast/pos"
	"github.com/jokruger/kavun/internal/registry"
)

// ErrAborted is what a native function answers when the run is aborted (VM.Abort, a RunContext deadline or
// cancel) while it blocks: it selects on VM.Context().Done() and returns core.Undefined, ErrAborted. It is
// deliberately not an *errs.Error, so errs.IsCritical reads it as fatal: it bypasses every recover() and defer, every
// member propagates it unchanged, and Run answers it as the abort it is — no error (RunContext answers ctx.Err()).
// Never translate it into an errs.Error at a module boundary. Answer it only when vm.Context() is done: from a run
// that was not aborted, Run reports it as a fatal internal error.
var ErrAborted = errors.New("aborted")

// ExitError is what os.exit answers: the script asked to end its run with Code. Like ErrAborted it is deliberately
// not an *errs.Error, so errs.IsCritical reads it as fatal: no further instruction runs, no recover() sees it, no
// deferred call runs, every member propagates it unchanged. Run answers it as it is (vm.ExitError is this type) —
// not a runtime error: what an exit means is the host's to decide (the kavun command exits the process with Code).
// Never translate it into an errs.Error at a module boundary.
type ExitError struct {
	Code int
}

// Error renders the exit as a process's exit status reads: "exit status 3".
func (e *ExitError) Error() string {
	return fmt.Sprintf("exit status %d", e.Code)
}

type VM interface {
	Abort()                             // aborts execution of the current script
	Context() context.Context           // cancelled when the run is aborted (Abort, a RunContext deadline); never nil
	IsStackEmpty() bool                 // returns true if there are no frames on the call stack
	Call(Value, []Value) (Value, error) // calls a compiled function
	Run() error                         // runs the VM until completion
	Recover() Value                     // returns the in-flight error if in "deferred-for" frame
	Stdin() io.Reader                   // the reader the io module reads from
	Stdout() io.Writer                  // the writer the io module prints to
	Args() []string                     // the script arguments os.args() answers (vm.VM.SetArgs); read only, never changed
	// InitialisingModule answers the name of the source module whose initialisation (its top-level code, run by its
	// first import in a run) is running, the innermost; "" when none is: a world module's function refuses to run
	// while one is (docs/language.md § Modules).
	InitialisingModule() string
	// Charge charges n bytes for the operation name to the run's memory budget (vm.Limits.MaxMemory) BEFORE the
	// allocation they pay for: always counted (vm.Usage.Allocated), and a charge that cannot fit is refused with
	// the fatal memory_limit. Call it through core.Charge (nil-safe); answer a non-nil error unchanged.
	Charge(name string, n int64) error
	// PushRoot makes the values *vs points at — read through the pointer at each measurement, so a slice that grows
	// is seen whole — part of what the run holds until the matching PopRoot: a native that keeps values across the
	// callbacks it makes (map's results, sort_by's keys, reduce's accumulator) registers them for the duration of the
	// call, or a callback's allocations are measured without them. LIFO: pop on every exit (defer), never reorder.
	// Call it through core.PushRoot / PushRootFixed / PushRootValue / PopRoot (nil-safe).
	PushRoot(vs *[]Value)
	// PushRootFixed is PushRoot for a slice filled in place, whose length does not change while it is pushed (a
	// map's results written by index): no pointer to keep, so nothing escapes to the heap.
	PushRootFixed(vs []Value)
	// PushRootValue is PushRoot for one value (*v read at each measurement).
	PushRootValue(v *Value)
	// PopRoot ends the innermost PushRoot / PushRootValue.
	PopRoot()
}

type NativeFunc = func(VM, []Value) (Value, error)

// Pos is a source position (the parser's, the AST's and the compiler's; see internal/ast/pos).
type Pos = pos.Pos

// NoPos is no position.
const NoPos = pos.NoPos

const (
	// Builtin function slots: a module's functions live at its type id × ModuleSlotSize + index
	ModuleSlotSize = 128
	GlobalSlotBase = 0 // the global builtins' slot base: not a module, no type
)

// Builtin function registry, indexed by slot (see ModuleSlotSize)
var BuiltinFunctions [256 * ModuleSlotSize]*BuiltinFunction

// Primitive value (used in static storage)
type Primitive struct {
	Type uint8
	Data uint64
}

func (p Primitive) Value() Value {
	return Value{Type: p.Type, Immutable: true, Data: p.Data}
}

// Static variables
type Static struct {
	Primitives        []Primitive
	Decimals          []dec128.Dec128
	Strings           []string
	StringLens        []int64 // rune count per static string — always len(Strings) entries, see BuildStringLens
	Runes             []Runes
	Bytes             []Bytes
	Times             []time.Time
	FormatSpecs       []FormatSpec
	CompiledFunctions []CompiledFunction
	Unpacks           [][]UnpackTarget // one target list per destructuring assignment (the Unpack instruction's Op3), or the names of a name form x.(a, ?b) (AccessPropertyN's Op3)
	Ranges            []IntRange
	UUIDs             []uuid.UUID
	Regexes           []*Regex    // one compiled pattern per distinct re"…" source (the LoadStaticRegex instruction's Op3); gob carries the source, decoding compiles it
	TypeChecks        []TypeCheck // one store check per typed variable and site (the CheckType instruction's Op3)
	Enums             []*Enum     // one type per enum declaration (the LoadStaticEnum / EnumConvert instructions' Op3, a TypeChecks member's EnumIndex); decoded once per decode, so a program's elements keep their identity
}

// LinkEnums points every enum member of the TypeChecks and of a script enum's value type at its Static.Enums entry (TypeMember.EnumIndex): gob carries
// a member's enum as that index, and a decoded program's checks must hold the very types its elements are of. It
// must run at every point a Static is decoded; idempotent. A member naming no entry is an error: the bytecode is
// not this engine's output.
//
// A registered enum's entry (GobDecode's placeholder) is first replaced by the registered descriptor; a name this
// process does not register, or other elements, is ErrUnknownEnum.
func (s *Static) LinkEnums() error {
	for i, e := range s.Enums {
		if e != nil && e.registered && registeredEnums[e.name] != e {
			reg, err := resolveRegistered(e)
			if err != nil {
				return err
			}
			s.Enums[i] = reg
		}
	}
	for i, e := range s.Enums {
		if e == nil || e.registered || e.valueType == nil {
			continue
		}
		ms := e.valueType.Members
		for j := range ms {
			if !ms[j].IDs.Has(value.Enum) {
				continue
			}
			k := ms[j].EnumIndex
			if k < 0 || int(k) >= len(s.Enums) {
				return fmt.Errorf("enum %d value type: enum %d of %d", i, k, len(s.Enums))
			}
			ms[j].enum = s.Enums[k]
		}
	}
	for i := range s.TypeChecks {
		ms := s.TypeChecks[i].Set.Members
		for j := range ms {
			if !ms[j].IDs.Has(value.Enum) {
				continue
			}
			k := ms[j].EnumIndex
			if k < 0 || int(k) >= len(s.Enums) {
				return fmt.Errorf("type check %d: enum %d of %d", i, k, len(s.Enums))
			}
			ms[j].enum = s.Enums[k]
		}
	}
	return nil
}

// BuildStringLens populates StringLens with the rune count of each static string. It must run at every point a
// Static is finalized (compiler build, bytecode decode) so the VM's LoadStaticString never recounts on the hot
// path. Idempotent.
func (s *Static) BuildStringLens() {
	if len(s.StringLens) == len(s.Strings) {
		return
	}
	lens := make([]int64, len(s.Strings))
	for i := range s.Strings {
		lens[i] = int64(utf8.RuneCountInString(s.Strings[i]))
	}
	s.StringLens = lens
}

// ValueTypeDescr is a Kavun data type descriptor structure.
// See docs/purity.md for purity contract.
type ValueTypeDescr struct {
	Name         func(v Value) string                                                             // PURE by contract
	String       func(v Value) string                                                             // PURE by contract
	Format       func(v Value, sp fspec.FormatSpec) (string, error)                               // PURE by contract
	Interface    func(v Value) any                                                                // PURE by contract
	EncodeJSON   func(v Value) ([]byte, error)                                                    // PURE by contract
	EncodeBinary func(v Value) ([]byte, error)                                                    // PURE by contract
	DecodeBinary func(v *Value, data []byte) error                                                // IMPURE by contract (mutates target)
	IsTrue       func(v Value) (bool, error)                                                      // PURE by contract
	Copy         func(vm VM, v Value, deep bool) (Value, error)                                   // PURE by contract: deep=true recursively copies nested Values (copy()); deep=false copies only the top-level container/wrapper, sharing nested structure (copy_shallow())
	Equal        func(v Value, other Value, final bool) bool                                      // PURE by contract
	UnaryOp      func(vm VM, v Value, op token.Token) (Value, error)                              // PURE by contract
	BinaryOp     func(vm VM, v Value, other Value, op token.Token, reflected bool) (Value, error) // PURE by contract

	IsIterable func(v Value) bool                                                                // PURE by contract
	Iterator   func(vm VM, v Value) (Value, error)                                               // PURE by contract (constructs fresh iterator)
	Len        func(v Value) int64                                                               // PURE by contract
	Contains   func(vm VM, v Value, e Value) (bool, error)                                       // PURE by contract — the `in` operator: contains' VALUE readings (element | run | family), raising on an unacceptable operand; a callable raises, an operator operand is always a value
	Append     func(vm VM, v Value, args []Value, mutate bool) (Value, error)                    // MUTATE-DEPENDENT by contract: mutate=true mutates the receiver in place (concat_in_place()) — not_mutable on an immutable receiver, not_resizable on a view; mutate=false returns an independent value with the items joined (concat())
	Delete     func(vm VM, v Value, key Value, mutate bool) (Value, error)                       // MUTATE-DEPENDENT by contract: mutate=true mutates the receiver in place (delete_in_place()); mutate=false returns an independent container without the key (delete())
	Slice      func(vm VM, v Value, s Value, e Value, soft SliceSoft) (Value, error)             // PURE by contract — an undefined bound is omitted; soft marks the bounds written x[?lo:?hi] (see SliceSoft)
	SliceStep  func(vm VM, v Value, s Value, e Value, step Value, soft SliceSoft) (Value, error) // PURE by contract — step is never undefined: Value.SliceStep answers an undefined (omitted) step through Slice

	IsCallable func(v Value) bool                                // PURE by contract
	IsVariadic func(v Value) bool                                // PURE by contract
	Arity      func(v Value) int                                 // PURE by contract
	Call       func(vm VM, v Value, args []Value) (Value, error) // CALLABLE-DEPENDENT by contract
	FuncInfo   func(v Value) (FuncInfo, bool)                    // PURE by contract — a callable's descriptor (name, location, signature, result); false for a non-callable

	// The single reads answer three outcomes: the part (found), a miss (found == false, nil error: an index outside
	// the sequence, a key or field not held, a name the type does not answer), or an error for anything that is not
	// a miss (a key of the wrong type, a receiver with no parts). A hook never decides what a miss does: the caller
	// does (the VM raises it through MissError on a strict read, and answers undefined on a soft one, x[?k]).
	AccessIndex         func(v Value, k Value) (Value, bool, error)            // PURE by contract — x[k]
	AccessNamedProperty func(vm VM, v Value, name string) (Value, bool, error) // PURE by contract — x.name

	// AccessIndexMany is the multi-read x[k1, …, kn] over one run of plain keys (never a list among them; the caller
	// splices lists): for every keys[i] it writes vals[i] and found[i] — the part and whether AccessIndex would have
	// found it, vals[i] undefined on a miss — and answers the count of misses. err is for anything that is not a
	// miss, as AccessIndex's (the caller then finds the failing key itself, in key order). Strictness is the
	// caller's: the hook never raises a miss. keys may be the VM's stack or a list's storage: never mutated, never
	// retained; vals and found have len(keys). Optional — nil reads each key with AccessIndex — and an
	// implementation must answer exactly what AccessIndex answers key by key.
	AccessIndexMany func(v Value, keys []Value, vals []Value, found []bool) (int, error) // PURE by contract — x[k1, …, kn]

	// Gather rebuilds the subset access x@(k1, …, kn) in the type that answers it, from the reads of its keys
	// (ReadSubset has read them, flattened — never a list among keys — and raised every strict miss): keys[i] the
	// key, vals[i] what AccessIndex answered for it and kept[i] false for a soft miss, which the result leaves out.
	// A positional result holds the parts in key order, a repeated key repeated; a keyed one is ordered as the type
	// orders its keys, a repeated key held once. It answers a NEW, independent value — mutable also from an immutable
	// receiver, unless the type is immutable by construction (a string) — its parts shared shallowly as x[k] answers
	// them; keys, vals and kept are the caller's: never mutated, never retained. Optional — without it x@(…) raises
	// not_accessible.
	Gather func(vm VM, v Value, keys []Value, vals []Value, kept []bool) (Value, error) // PURE by contract — x@(k1, …, kn)

	// Positional says how x[k] reads the type's parts: true — by position, as a sequence does (an int index,
	// negative counting from the end; a miss is a position outside it and raises index_out_of_bounds); false — by
	// key (a key or field not held raises key_not_found). A fact, not a hook: Value.IsPositional answers it.
	Positional bool

	AssignIndex         func(v Value, k Value, r Value) error            // IMPURE by contract (mutates target) — x[k] = r
	AssignNamedProperty func(vm VM, v Value, name string, r Value) error // IMPURE by contract (mutates target) — x.name = r

	// AssignIndexMany is the multi-write x[k1, …, kn] = v, all-or-nothing: vals[i] is written at keys[i] exactly as
	// AssignIndex writes one part, but only once the receiver, EVERY key and EVERY value passed the checks the single
	// write makes (in key order, a key before its value), so a failing call leaves the receiver as it was. A repeated
	// key is written in order: the last value wins. The caller (WriteMany) has spliced the lists (never a list among
	// keys), unpacked v (len(vals) == len(keys)) and checked the count. With no keys the hook writes nothing and checks
	// only the receiver: a receiver that takes no write raises as AssignIndex would. keys and vals are the caller's:
	// never mutated, never retained. Optional, and the only way a type takes a multi-write: without it every
	// multi-write is refused before anything is written — not_assignable, "type T does not support the multi-write"
	// on a type that declares AssignIndex, the single write's not_assignable on one that declares neither. A
	// descriptor that declares it must declare AssignIndex (SetValueType refuses it otherwise).
	AssignIndexMany func(v Value, keys []Value, vals []Value) error // IMPURE by contract (mutates target) — x[k1, …, kn] = v

	CallNamedMethod   func(vm VM, v Value, name string, args []Value) (Value, error) // METHOD-DEPENDENT by contract: purity varies per member name, reported by IsNamedMethodPure (see docs/purity.md)
	IsNamedMethodPure func(name string) bool                                         // optimizer information only: true only for a name the type answers on the name path and whose call is pure

	Next  func(v Value) bool           // LOCALISED-STATE by contract (advances iterator cursor)
	Key   func(v Value) (Value, error) // LOCALISED-STATE by contract (reads iterator cursor)
	Value func(v Value) (Value, error) // LOCALISED-STATE by contract (reads iterator cursor)
	Elem  func(v Value) (Value, error) // LOCALISED-STATE by contract: the single-variable for-in binding — the container's ELEMENT. Defaults to the Value hook; a map iterator answers the KEY, because a map's element is its key

	AsBool     func(v Value) (bool, bool)             // PURE by contract
	AsByte     func(v Value) (byte, bool)             // PURE by contract
	AsRune     func(v Value) (rune, bool)             // PURE by contract
	AsInt      func(v Value) (int64, bool)            // PURE by contract
	AsFloat    func(v Value) (float64, bool)          // PURE by contract
	AsDecimal  func(v Value) (dec128.Dec128, bool)    // PURE by contract
	AsDate     func(v Value) (civil.Date, bool)       // PURE by contract
	AsTime     func(v Value) (time.Time, bool)        // PURE by contract
	AsBytes    func(v Value) ([]byte, bool)           // PURE by contract
	AsString   func(v Value) (string, bool)           // PURE by contract
	AsRunes    func(v Value) ([]rune, bool)           // PURE by contract
	AsArray    func(v Value) ([]Value, bool)          // PURE by contract
	AsDict     func(v Value) (map[string]Value, bool) // PURE by contract
	AsIntRange func(v Value) (IntRange, bool)         // PURE by contract

	// Footprint reports what a value of a host type holds, for the memory walk of a run with a memory limit
	// (vm.Limits.MaxMemory, core/held.go): it answers the bytes of v's own body, estimated (the footprint.go sizes
	// help), and calls visit once for each Value it references, so the walk counts those with everything else the
	// run holds — a body shared by several values counted once. It must not retain visit, call back into a run or
	// change v; it runs on the run's goroutine, during a pause of that run only. Optional: without it a value of the
	// type counts HostValueSize and nothing it references is seen.
	Footprint func(v Value, visit func(Value)) int64 // PURE by contract

	// Member functions and properties by member ID (core/member). Each is a keyed slice literal — the literal is
	// the table — and a zero entry (nil Fn/Get/Set) is the miss that falls through to the named hook.
	Methods    []Method   // x.name(args): answered by Methods[id].Fn, else CallNamedMethod
	Properties []Property // x.name and x.name = r: answered by Properties[id].Get/Set, else the named hooks
}

// Method is one slot of a type's Methods table. It is built by the constructors (NewMethod, NewPureMethod), or by
// ModuleBuilder from a Signature it has already parsed — never as a struct literal elsewhere: the constructor names
// every fact, so an entry reads "a pure method, (sep), stringSplit".
type Method struct {
	// Fn is the body. The dispatcher (Method.Call) has checked the floor of Sig before it runs — exactly the arity
	// when fixed, at least the arity when variadic — so a fixed body indexes its arguments unguarded; a body bounds
	// or gaps its rest itself and refuses a count by returning ErrArgCount.
	Fn   func(vm VM, v Value, id member.ID, args []Value) (Value, error)
	Pure bool // the optimizer's claim (docs/purity.md); on the call path only the free conversions read it

	// Sig is what Fn accepts: the dispatcher's count check and error text, and a bound member's Arity and
	// IsVariadic, which callback-taking members dispatch on.
	Sig Signature

	name string // the name count errors report when set (a module function: "math.abs"); see countName

	// result is the result declaration as written ("bool", "int quotient, int remainder"), FuncInfo.Result of a bound
	// member; "" when none is declared. Set by WithResult.
	result string
}

// WithResult answers the entry with its result declaration as written — what a function header declares after the
// parameter list ("bool", "int quotient, int remainder") — which a bound member's FuncInfo answers as Result. The
// generated tables set it for a member declared by a function header; "" declares none.
func (m Method) WithResult(result string) Method {
	m.result = result
	return m
}

// Result answers the entry's result declaration as written, "" when none is declared (WithResult).
func (m *Method) Result() string {
	return m.result
}

// Call runs the entry for receiver v as member id: the count check against Sig, then the body, then the
// translation of a body's ErrArgCount — the one path every table-driven member call takes. Value.CallMember, the hot
// path, writes the same three steps out in place (Call is too large to inline); the errors are built out of line
// (methodCountError, methodResult) in both.
// METHOD-DEPENDENT by contract: purity is the entry's (Pure).
func (m *Method) Call(vm VM, v Value, id member.ID, args []Value) (Value, error) {
	if !m.Sig.admitsFloor(len(args)) {
		return methodCountError(m, v, id, args)
	}
	res, err := m.Fn(vm, v, id, args)
	if err != nil {
		return methodResult(m, v, id, args, res, err)
	}
	return res, nil
}

// methodCountError is Call's refusal of a count below the floor (out of line, off the hot path). The hint names
// the function form when the first argument is a function (functionCountHint: an element function's _by / _if
// form, a comparator's sort_with), or rsort when sort is given the bool true (reverseSortHint) — the args are read
// here, never kept.
func methodCountError(m *Method, v Value, id member.ID, args []Value) (Value, error) {
	name := id.String()
	h := functionCountHint(v.Type, name, firstFunction(args))
	if h == nil {
		h = reverseSortHint(v.Type, name, oneTrue(args))
	}
	return Undefined, withHint(ArgCountError(m.Sig, m.countName(v, id), args), h)
}

// methodResult is Call's handling of a body's error (out of line): ErrArgCount becomes the entry's
// wrong_num_arguments error (with methodCountError's hint); a core type's conversion member called with no default
// that failed gets the hint of its default (conversionMemberHint — an extension type's body is its own, so its
// default is not vouched for); anything else passes through.
func methodResult(m *Method, v Value, id member.ID, args []Value, res Value, err error) (Value, error) {
	if errors.Is(err, ErrArgCount) {
		return methodCountError(m, v, id, args)
	}
	if len(args) == 0 && member.IsConversion(id) && moduleDefs[v.Type] == nil && !IsExtensionType(v.Type) {
		return res, conversionMemberHint(err, id)
	}
	return res, err
}

// countName answers the name the entry's count errors report: the module-qualified name of a module function
// ("math.abs"), "<type>.<member>" for a member of a module-owned type ("fs.file.seek" — its type name carries
// the module prefix), and the bare member name for a core type's member ("join").
func (m *Method) countName(v Value, id member.ID) string {
	if m.name != "" {
		return m.name
	}
	if t := v.TypeName(); strings.Contains(t, ".") {
		return t + "." + id.String()
	}
	return id.String()
}

// NewMethod is a member function the optimizer never folds: the safe default, for a member that is not pure.
// template is the signature template ("(width[, fill])", receiver excluded); a malformed one panics, like
// regexp.MustCompile — it is a programming error caught at init.
func NewMethod(template string, fn func(vm VM, v Value, id member.ID, args []Value) (Value, error)) Method {
	return Method{Fn: fn, Sig: MustSignature(template)}
}

// NewPureMethod is a member function the optimizer may fold: an explicit purity claim (docs/purity.md). template
// is as for NewMethod.
func NewPureMethod(template string, fn func(vm VM, v Value, id member.ID, args []Value) (Value, error)) Method {
	return Method{Fn: fn, Pure: true, Sig: MustSignature(template)}
}

// Property is one slot of a type's Properties table. Build it with NewProperty or NewPureProperty.
type Property struct {
	Get  func(vm VM, v Value, id member.ID) (Value, error)
	Set  func(vm VM, v Value, id member.ID, r Value) error // nil: assignment falls through to AssignNamedProperty
	Pure bool                                              // purity of Get; Set is impure by definition
}

// NewProperty is a property whose Get the optimizer never folds; set may be nil (read-only through the table).
func NewProperty(get func(vm VM, v Value, id member.ID) (Value, error), set func(vm VM, v Value, id member.ID, r Value) error) Property {
	return Property{Get: get, Set: set}
}

// NewPureProperty is a property whose Get the optimizer may fold; set may be nil (read-only through the table).
func NewPureProperty(get func(vm VM, v Value, id member.ID) (Value, error), set func(vm VM, v Value, id member.ID, r Value) error) Property {
	return Property{Get: get, Set: set, Pure: true}
}

// DefaultValueType provides default implementations for all ValueTypeDescr hooks.
var DefaultValueType = ValueTypeDescr{
	Name:         func(v Value) string { return fmt.Sprintf("<unknown:%d>", v.Type) },                     // PURE by contract
	String:       func(v Value) string { return v.TypeName() },                                            // PURE by contract
	Format:       defaultFormat,                                                                           // PURE by contract
	Interface:    func(_ Value) any { return nil },                                                        // PURE by contract
	EncodeJSON:   func(v Value) ([]byte, error) { return nil, errs.NewNoJSONEncodingError(v.TypeName()) }, // PURE by contract
	EncodeBinary: func(v Value) ([]byte, error) { return nil, errs.NewBinaryEncodingError(v.TypeName()) }, // PURE by contract
	DecodeBinary: func(v *Value, _ []byte) error { return errs.NewBinaryEncodingError(v.TypeName()) },     // IMPURE by contract (mutates target)
	IsTrue:       Const2Hook[bool, error](false, nil),                                                     // PURE by contract
	Copy:         func(vm VM, v Value, _ bool) (Value, error) { return v, nil },                           // PURE by contract
	Equal:        defaultEqual,                                                                            // PURE by contract
	UnaryOp:      defaultUnaryOp,                                                                          // PURE by contract
	BinaryOp:     defaultBinaryOp,                                                                         // PURE by contract

	IsIterable: ConstHook(false),                                         // PURE by contract
	Iterator:   func(VM, Value) (Value, error) { return Undefined, nil }, // PURE by contract (constructs fresh iterator)
	Len:        ConstHook(int64(0)),                                      // PURE by contract

	Contains: func(_ VM, v Value, e Value) (bool, error) { // PURE by contract — a type with no membership raises, never a silent false
		return false, errs.NewInvalidBinaryOperatorError("in", e.TypeName(), v.TypeName())
	},

	Append:    defaultAppend,    // MUTATE-DEPENDENT by contract (see ValueTypeDescr.Append)
	Delete:    defaultDelete,    // IMPURE by contract
	Slice:     defaultSlice,     // PURE by contract
	SliceStep: defaultSliceStep, // PURE by contract

	IsCallable: ConstHook(false), // PURE by contract
	IsVariadic: ConstHook(false), // PURE by contract

	Arity:    ConstHook(0),    // PURE by contract
	Call:     defaultCall,     // CALLABLE-DEPENDENT by contract
	FuncInfo: defaultFuncInfo, // PURE by contract: false, or the pair of a callable that declares no hook

	AccessIndex:         defaultAccessIndex, // PURE by contract
	AccessNamedProperty: PropertyByLookup,   // PURE by contract

	AssignIndex:         func(v Value, _, _ Value) error { return errs.NewNotAssignableError(v.TypeName()) }, // IMPURE by contract
	AssignNamedProperty: defaultAssignNamedProperty,                                                          // IMPURE by contract

	// a type that declares no AssignIndex takes no write, also with no keys; one that declares AssignIndex alone takes
	// no multi-write (installValueType installs refuseMultiWrite)
	AssignIndexMany: func(v Value, _, _ []Value) error { return errs.NewNotAssignableError(v.TypeName()) }, // IMPURE by contract

	CallNamedMethod:   CallMemberByLookup,                 // METHOD-DEPENDENT by contract: purity varies per member name, reported by IsNamedMethodPure (see docs/purity.md)
	IsNamedMethodPure: func(string) bool { return false }, // conservative: a type opts in per name before the optimizer will fold a call to it

	Next:  ConstHook(false),                                                    // LOCALISED-STATE by contract (advances iterator cursor)
	Key:   ValueHook(Undefined, nil),                                           // LOCALISED-STATE by contract (reads iterator cursor)
	Value: ValueHook(Undefined, nil),                                           // LOCALISED-STATE by contract (reads iterator cursor)
	Elem:  func(v Value) (Value, error) { return ValueTypes[v.Type].Value(v) }, // LOCALISED-STATE by contract: defaults to the type's own Value hook

	AsBool:     Const2Hook(false, false),                                   // PURE by contract
	AsByte:     Const2Hook(byte(0), false),                                 // PURE by contract
	AsRune:     Const2Hook(rune(0), false),                                 // PURE by contract
	AsInt:      Const2Hook(int64(0), false),                                // PURE by contract
	AsFloat:    Const2Hook(float64(0), false),                              // PURE by contract
	AsDecimal:  Const2Hook(dec128.Decimal0, false),                         // PURE by contract
	AsDate:     Const2Hook(civil.Date{}, false),                            // PURE by contract
	AsTime:     Const2Hook(time.Time{}, false),                             // PURE by contract
	AsBytes:    Const2Hook[[]byte](nil, false),                             // PURE by contract
	AsString:   Const2Hook("", false),                                      // PURE by contract
	AsRunes:    defaultAsRunes,                                             // PURE by contract
	AsArray:    func(Value) ([]Value, bool) { return nil, false },          // PURE by contract
	AsDict:     func(Value) (map[string]Value, bool) { return nil, false }, // PURE by contract
	AsIntRange: Const2Hook(IntRange{}, false),                              // PURE by contract
}

// conversionTemplateUntyped is the untyped template of a conversion member, x.T([default]), accepted beside
// x.T([T ?default]) in a table built by hand (a host type's); kavun-gen declares the typed one only.
const conversionTemplateUntyped = "([default])"

// ValueTypes is the global registry of value type descriptors, indexed by type ID.
var ValueTypes [256]ValueTypeDescr

// MemberNames answers the names type t answers as members — its Methods and Properties table entries, as the
// runtime registry holds them — sorted, each once. A type that declares its members by name only (record) answers
// none. For hints: the candidates of an unknown member's did-you-mean.
func MemberNames(t uint8) []string {
	d := &ValueTypes[t]
	var names []string
	for id, m := range d.Methods {
		if m.Fn != nil {
			if name := member.ID(id).String(); name != "" {
				names = append(names, name)
			}
		}
	}
	for id, p := range d.Properties {
		if p.Get != nil {
			if name := member.ID(id).String(); name != "" {
				names = append(names, name)
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// SetValueType registers a user-defined value type descriptor for the given type ID under name, the type's one
// static name (`acme.account`, `money`; a prefix is the convention): dot-separated lowercase snake_case identifiers,
// none a keyword. A type is registered once, at init: an id registered already is refused (the same registration
// repeated included), and so is the name of a builtin type, a reserved one (`any`, `immutable-array`, an
// iterator's, …) and one another type holds. An id that is a module's type or a type a module owns is refused: the
// module registers those. After the registries are sealed (the first compile, decode or run) every call is refused.
// The descriptor's Name hook still renders each value.
func SetValueType(t uint8, name string, f ValueTypeDescr) error {
	switch {
	case registry.Sealed():
		return sealedError("SetValueType")
	case moduleDefs[t] != nil:
		return errs.NewHostError(fmt.Sprintf("(SetValueType) type %d is module '%s'", t, moduleDefs[t].Name))
	case typeOwners[t] != nil:
		return errs.NewHostError(fmt.Sprintf("(SetValueType) type %d is owned by module '%s'", t, typeOwners[t].Name))
	case embedderTypes[t]:
		return errs.NewHostError(fmt.Sprintf("(SetValueType) type %d is registered already, as %q: a type is registered once", t, staticTypeNames[t]))
	}
	return setUserValueType(t, name, f, false, "SetValueType")
}

// setUserValueType registers an embedder type id: a value type (module false) under name, or an embedder module's
// own type (module true, whose function members are never conversions — validateTables — and whose name is
// `module`, bound by ModuleBuilder.Register; name is ignored). origin opens the errors: the caller, "SetValueType"
// or "module <name>".
func setUserValueType(t uint8, name string, f ValueTypeDescr, module bool, origin string) error {
	if t < value.FirstUserDefinedType {
		// A host setup mistake, not a script fault: fatal, kind "host".
		return errs.NewHostError(fmt.Sprintf("(%s) cannot set value type for built-in type %d", origin, t))
	}
	if !module {
		if err := checkTypeName(t, name); err != nil {
			return errs.NewHostError(fmt.Sprintf("(%s) type %d: %v", origin, t, err))
		}
	}
	if err := validateDescr(&f, module); err != nil {
		return errs.NewHostError(fmt.Sprintf("(%s) type %d: %v", origin, t, err))
	}
	installValueType(t, f)
	embedderTypes[t] = true
	if !module {
		bindTypeName(t, name)
	}
	return nil
}

// setValueType registers a builtin type: a descriptor violation is a defect in core, found at init.
func setValueType(t uint8, f ValueTypeDescr) {
	if err := validateDescr(&f, false); err != nil {
		panic(fmt.Sprintf("(setValueType) type %d: %v", t, err))
	}
	installValueType(t, f)
}

// validateDescr checks a descriptor as given, before installValueType fills its defaults: its tables
// (validateTables), then its hooks (validateHooks).
func validateDescr(f *ValueTypeDescr, module bool) error {
	if err := validateTables(f, module); err != nil {
		return err
	}
	return validateHooks(f)
}

// validateHooks checks that the hooks a descriptor declares are coherent — each feature is built on the one beneath
// it, which the type must declare itself (a default would answer for a different type): reading by position
// (Positional) needs Len and AccessIndex; the multi-read (AccessIndexMany) and the subset access (Gather) answer what
// AccessIndex answers key by key, so they need it; the multi-write (AssignIndexMany) writes what AssignIndex writes
// one key at a time, so it needs AssignIndex. One error per rule, naming the missing hook.
func validateHooks(f *ValueTypeDescr) error {
	switch {
	case f.Positional && f.Len == nil:
		return fmt.Errorf("Positional requires Len")
	case f.Positional && f.AccessIndex == nil:
		return fmt.Errorf("Positional requires AccessIndex")
	case f.AccessIndexMany != nil && f.AccessIndex == nil:
		return fmt.Errorf("AccessIndexMany requires AccessIndex")
	case f.Gather != nil && f.AccessIndex == nil:
		return fmt.Errorf("Gather requires AccessIndex")
	case f.AssignIndexMany != nil && f.AssignIndex == nil:
		return fmt.Errorf("AssignIndexMany requires AssignIndex")
	}
	return nil
}

// refuseMultiWrite is the AssignIndexMany installValueType gives a type that declares AssignIndex but no
// AssignIndexMany: a multi-write is all-or-nothing or refused, never written key by key.
// IMPURE by contract (refuses: writes nothing)
func refuseMultiWrite(v Value, _, _ []Value) error {
	return errs.NewNoMultiWriteError(v.TypeName(), "x[k1, k2] = v")
}

// installValueType fills a validated descriptor's nil hooks from DefaultValueType and stores it at t. A type that
// declares AssignIndex but no AssignIndexMany refuses every multi-write (refuseMultiWrite).
func installValueType(t uint8, f ValueTypeDescr) {
	noMultiWrite := f.AssignIndex != nil && f.AssignIndexMany == nil // a single write without the all-or-nothing hook
	fv := reflect.ValueOf(&f).Elem()
	dv := reflect.ValueOf(DefaultValueType)

	for i := 0; i < fv.NumField(); i++ {
		field := fv.Field(i)
		if k := field.Kind(); k != reflect.Func && k != reflect.Slice {
			continue // a fact (Positional), not a hook: the descriptor's own value stands
		}
		if field.IsNil() {
			field.Set(dv.Field(i))
		}
	}
	if noMultiWrite {
		f.AssignIndexMany = refuseMultiWrite
	}

	ValueTypes[t] = f
}

// validateTables checks a descriptor's Methods and Properties: within member.Max, every filled slot at a bound
// member ID, no `_in_place` member declared pure (docs/conventions.md: `_in_place` mutates the receiver), and — on a
// value type, not on a module's own type (module), whose function members are never conversions — every member named
// after a conversion (member.IsConversion) T pure with the template `([T ?default])` — its default a T or undefined —
// (or, in a table built by hand, the untyped `([default])`): the free conversion `T(x)` calls that entry,
// so the name is the contract.
func validateTables(f *ValueTypeDescr, module bool) error {
	if len(f.Methods) > int(member.Max) {
		return fmt.Errorf("Methods table too long: %d (max: %d)", len(f.Methods), member.Max)
	}
	if len(f.Properties) > int(member.Max) {
		return fmt.Errorf("Properties table too long: %d (max: %d)", len(f.Properties), member.Max)
	}
	for i, e := range f.Methods {
		if e.Fn == nil {
			continue
		}
		name := member.ID(i).String()
		if name == "" {
			return fmt.Errorf("Methods[%d] is set but member id %d is not bound", i, i)
		}
		if e.Pure && strings.HasSuffix(name, "_in_place") {
			return fmt.Errorf("Methods[%d] (%s) is declared pure but an _in_place member mutates its receiver", i, name)
		}
		if tpl := e.Sig.Template(); !module && member.IsConversion(member.ID(i)) && (!e.Pure || tpl != "(["+name+" ?default])" && tpl != conversionTemplateUntyped) {
			return fmt.Errorf("Methods[%d] (%s) is a conversion: it must be pure with the template ([%s ?default])", i, name, name)
		}
	}
	for i, e := range f.Properties {
		if e.Get == nil && e.Set == nil {
			continue
		}
		if member.ID(i).String() == "" {
			return fmt.Errorf("Properties[%d] is set but member id %d is not bound", i, i)
		}
	}
	return nil
}

// MemberIsPure answers whether a call to member name on a value of type t is pure (docs/purity.md): the bound
// Methods slot's Pure flag when the type tables the name, else the type's IsNamedMethodPure. Optimizer only.
func MemberIsPure(t uint8, name string) bool {
	d := &ValueTypes[t]
	if id := member.Lookup(name); int(id) < len(d.Methods) && d.Methods[id].Fn != nil {
		return d.Methods[id].Pure
	}
	return d.IsNamedMethodPure(name)
}

// HasMember answers whether type t tables member function name. A name answered only through CallNamedMethod is
// not reported: the name path is open-ended, so its roster cannot be enumerated.
func HasMember(t uint8, name string) bool {
	d := &ValueTypes[t]
	id := member.Lookup(name)
	return id != member.Unknown && int(id) < len(d.Methods) && d.Methods[id].Fn != nil
}
