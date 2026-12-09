package core

import (
	"fmt"
	"unsafe"

	"github.com/jokruger/kavun/core/value"
)

// BuiltinClosure is a native function built at run time (a Go closure handed to a script). Build its value with
// NewBuiltinClosureValue.
//
// Its FuncInfo stores the Name it was given and Sig, what Func accepts; Loc and Result stay empty.
type BuiltinClosure struct {
	FuncInfo
	Func NativeFunc
}

// Set fills the closure in place.
func (f *BuiltinClosure) Set(fn NativeFunc, name string, sig Signature) {
	f.Func = fn
	f.Name = name
	f.Sig = sig
}

// NewBuiltinClosureValue boxes fn as a builtin closure named name. sig is pre-built — MustSignature held in a
// package variable, ParseSignature, or SignatureOf when there is no template — so nothing is parsed on this path.
func NewBuiltinClosureValue(name string, sig Signature, fn NativeFunc) Value {
	o := &BuiltinClosure{}
	o.Set(fn, name, sig)
	return Value{Type: value.BuiltinClosure, Immutable: true, Ptr: unsafe.Pointer(o)}
}

var TypeBuiltinClosure = ValueTypeDescr{
	Name:       builtinClosureTypeName,                                    // PURE by contract
	String:     func(v Value) string { return builtinClosureTypeName(v) }, // PURE by contract
	Format:     callableFormat,                                            // PURE by contract
	IsTrue:     functionTypeIsTrue,                                        // PURE by contract
	Equal:      functionTypeEqual,                                         // PURE by contract
	IsCallable: ConstHook(true),                                           // PURE by contract
	IsVariadic: builtinClosureTypeIsVariadic,                              // PURE by contract
	Arity:      builtinClosureTypeArity,                                   // PURE by contract
	Call:       builtinClosureTypeCall,                                    // CALLABLE-DEPENDENT by contract
	FuncInfo:   builtinClosureTypeFuncInfo,                                // PURE by contract

	Methods: functionMethods,
}

func builtinClosureTypeName(v Value) string {
	o := (*BuiltinClosure)(v.Ptr)
	if o.Sig.IsVariadic() {
		return fmt.Sprintf("<builtin-closure:%s/%d+>", o.Name, o.Sig.Arity())
	}
	return fmt.Sprintf("<builtin-closure:%s/%d>", o.Name, o.Sig.Arity())
}

func builtinClosureTypeIsVariadic(v Value) bool {
	return (*BuiltinClosure)(v.Ptr).Sig.IsVariadic()
}

func builtinClosureTypeArity(v Value) int {
	return (*BuiltinClosure)(v.Ptr).Sig.Arity()
}

// builtinClosureTypeFuncInfo answers the closure's descriptor.
func builtinClosureTypeFuncInfo(v Value) (FuncInfo, bool) {
	return (*BuiltinClosure)(v.Ptr).FuncInfo, true
}

// CALLABLE-DEPENDENT: purity depends on the underlying builtin and the captured environment. Not folded by the
// optimizer unless a future analysis proves both are pure. See docs/purity.md.
func builtinClosureTypeCall(vm VM, v Value, args []Value) (Value, error) {
	return (*BuiltinClosure)(v.Ptr).Call(vm, args)
}

// Call runs the closure: the count check against Sig, then Func, then the translation of a body's ErrArgCount —
// the path every call of a builtin closure takes (the Call hook and the VM's fast track).
// CALLABLE-DEPENDENT by contract.
func (f *BuiltinClosure) Call(vm VM, args []Value) (Value, error) {
	if !f.Sig.admitsFloor(len(args)) {
		return closureCountRefused(f, args)
	}
	res, err := f.Func(vm, args)
	if err != nil {
		return closureResult(f, args, res, err)
	}
	return res, nil
}

// closureCountRefused and closureResult are Call's error paths, out of line so Call stays small enough to inline.
func closureCountRefused(f *BuiltinClosure, args []Value) (Value, error) {
	return Undefined, ArgCountError(f.Sig, f.Name, args)
}

func closureResult(f *BuiltinClosure, args []Value, res Value, err error) (Value, error) {
	return countResult(f.Sig, f.Name, args, res, err)
}
