package core

import (
	"errors"
	"fmt"

	"github.com/jokruger/kavun/core/value"
)

// NOTE: builtin functions are addressed by the index stored in Value.Data, not by Value.Ptr!

// BuiltinFunction is a native function a script calls by name: a free builtin (vm.BuiltinFunctions) or a module
// function. Build it with NewBuiltinFunction.
//
// Its FuncInfo stores the bare Name ("abs", even for math.abs) and Sig, what Func accepts; Loc and Result stay
// empty (a native has no position; results live in the reference). The FuncInfo hook answers the name a script
// calls it by instead (QualifiedName: "math.abs").
type BuiltinFunction struct {
	FuncInfo
	Func   NativeFunc
	Module string // the owning module's name; "" for a free builtin
	Pure   bool   // the optimizer may fold a call (docs/purity.md)
}

// NewBuiltinFunction creates a builtin function named name. template is its signature template ("(x[, default])");
// a malformed one panics, like regexp.MustCompile — it is a programming error caught at init. pure is true when
// the function has no side effects, reads no external state, and always answers the same output for the same input.
func NewBuiltinFunction(name string, template string, fn NativeFunc, pure bool) *BuiltinFunction {
	return &BuiltinFunction{FuncInfo: FuncInfo{Name: name, Sig: MustSignature(template)}, Func: fn, Pure: pure}
}

// WithResult sets the function's result declaration as written ("int", "int quotient, int remainder"), which its
// FuncInfo answers as Result, and answers the function. The generated tables set it for a function declared by a
// function header; "" declares none.
func (f *BuiltinFunction) WithResult(result string) *BuiltinFunction {
	f.Result = result
	return f
}

// BuiltinFunctionValue creates new boxed builtin function value.
func BuiltinFunctionValue(id uint64) Value {
	return Value{
		Type:      value.BuiltinFunction,
		Immutable: true,
		Data:      id,
	}
}

var TypeBuiltinFunction = ValueTypeDescr{
	Name:         builtinFunctionTypeName,                                    // PURE by contract
	String:       func(v Value) string { return builtinFunctionTypeName(v) }, // PURE by contract
	Format:       callableFormat,                                             // PURE by contract
	EncodeBinary: codeEncodeBinary,                                           // PURE by contract (refuses: code, not data)
	DecodeBinary: codeDecodeBinary,                                           // IMPURE by contract (refuses: code, not data)
	IsTrue:       functionTypeIsTrue,                                         // PURE by contract
	Equal:        functionTypeEqual,                                          // PURE by contract
	IsCallable:   ConstHook(true),                                            // PURE by contract
	IsVariadic:   builtinFunctionTypeIsVariadic,                              // PURE by contract
	Arity:        builtinFunctionTypeArity,                                   // PURE by contract
	Call:         builtinFunctionTypeCall,                                    // CALLABLE-DEPENDENT by contract
	FuncInfo:     builtinFunctionTypeFuncInfo,                                // PURE by contract

	Methods: functionMethods,
}

// builtinFunctionAt answers the function registered at slot, or nil for a slot out of range or empty.
func builtinFunctionAt(slot uint64) *BuiltinFunction {
	if slot >= uint64(len(BuiltinFunctions)) {
		return nil
	}
	return BuiltinFunctions[slot]
}

func builtinFunctionTypeName(v Value) string {
	o := builtinFunctionAt(v.Data)
	if o == nil {
		return "<builtin-function>" // only a refused decode names a value that holds no function
	}
	if o.Sig.IsVariadic() {
		if o.Module != "" {
			return fmt.Sprintf("<builtin-function:%s.%s/%d+>", o.Module, o.Name, o.Sig.Arity())
		}
		return fmt.Sprintf("<builtin-function:%s/%d+>", o.Name, o.Sig.Arity())
	}
	if o.Module != "" {
		return fmt.Sprintf("<builtin-function:%s.%s/%d>", o.Module, o.Name, o.Sig.Arity())
	}
	return fmt.Sprintf("<builtin-function:%s/%d>", o.Name, o.Sig.Arity())
}

func builtinFunctionTypeIsVariadic(v Value) bool {
	// the slot holds a function: every value is built from a registered slot, and decode refuses any other
	return BuiltinFunctions[v.Data].Sig.IsVariadic()
}

func builtinFunctionTypeArity(v Value) int {
	// the slot holds a function: every value is built from a registered slot, and decode refuses any other
	return BuiltinFunctions[v.Data].Sig.Arity()
}

// builtinFunctionTypeFuncInfo answers the function's descriptor, named as a script calls it ("math.abs").
func builtinFunctionTypeFuncInfo(v Value) (FuncInfo, bool) {
	o := builtinFunctionAt(v.Data)
	if o == nil {
		return FuncInfo{}, true // only a refused decode holds no function; it is still a builtin-function value
	}
	info := o.FuncInfo
	info.Name = o.QualifiedName()
	return info, true
}

// CALLABLE-DEPENDENT: purity is a property of the specific BuiltinFunction being called (see the Pure field). The
// optimizer folds Call only when the callable is a BuiltinFunction with Pure=true. See docs/purity.md.
func builtinFunctionTypeCall(vm VM, v Value, args []Value) (Value, error) {
	// the slot holds a function: every value is built from a registered slot, and decode refuses any other
	return BuiltinFunctions[v.Data].Call(vm, args)
}

// Call runs the function: the count check against Sig, then Func, then the translation of a body's ErrArgCount —
// the path every call of a builtin or module function takes (the Call hook and the VM's fast track).
// CALLABLE-DEPENDENT by contract: purity is the function's (Pure).
func (f *BuiltinFunction) Call(vm VM, args []Value) (Value, error) {
	if !f.Sig.admitsFloor(len(args)) {
		return builtinCountRefused(f, args)
	}
	res, err := f.Func(vm, args)
	if err != nil {
		return builtinResult(f, args, res, err)
	}
	return res, nil
}

// builtinCountRefused and builtinResult are Call's error paths, out of line so Call stays small enough to inline.
func builtinCountRefused(f *BuiltinFunction, args []Value) (Value, error) {
	return Undefined, ArgCountError(f.Sig, f.QualifiedName(), args)
}

// builtinResult translates a body's ErrArgCount; a free conversion given a default (int("x", 0)) gets the hint of
// the member form (freeConversionCountHint) — the first argument's type is read here, the args never kept.
func builtinResult(f *BuiltinFunction, args []Value, res Value, err error) (Value, error) {
	if len(args) == 2 && f.Module == "" && errors.Is(err, ErrArgCount) {
		return Undefined, withHint(ArgCountError(f.Sig, f.QualifiedName(), args), freeConversionCountHint(f.Name, args[0].Type))
	}
	return countResult(f.Sig, f.QualifiedName(), args, res, err)
}

// QualifiedName answers the name a script calls the function by: "min" for a free builtin, "math.abs" for a module
// function.
func (f *BuiltinFunction) QualifiedName() string {
	if f.Module != "" {
		return f.Module + "." + f.Name
	}
	return f.Name
}
