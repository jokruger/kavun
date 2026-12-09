// Package mymod is an embedder module: functions and a constant, named by the member names package gadget declares.
package mymod

import (
	"example.com/kavunembed/gadget"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

// ModuleID is the module's type id, in the embedder range.
const ModuleID = value.FirstUserDefinedType + 9

// The embedder's own module, beside Kavun's: a [gadget](kavun:type/gadget)'s companion.
//
//kavun:module mymod id=ModuleID pure

// Answer twice n.
//
// ```go
// m := import("mymod")
// m.double(4)   // => 8
// m.double("x")   // Error: invalid_argument_type
// ```
//
//kavun:fn double slot=0 pure func(int n) int
func modDouble(_ core.VM, args []core.Value) (core.Value, error) {
	n, err := core.IntArg("mymod.double", "first", args[0])
	if err != nil {
		return core.Undefined, err
	}
	return core.IntValue(2 * n), nil
}

// Answer a [gadget](kavun:type/gadget) holding n.
//
// ```go
// import("mymod").gadget(3)   // => gadget(3)
// ```
//
//kavun:fn gadget slot=1 pure func(int n) gadget
func modGadget(_ core.VM, args []core.Value) (core.Value, error) {
	n, err := core.IntArg("mymod.gadget", "first", args[0])
	if err != nil {
		return core.Undefined, err
	}
	return gadget.New(n), nil
}

// Answer the whole number a [gadget](kavun:type/gadget) holds, made non-negative.
//
// ```go
// m := import("mymod")
// m.abs(m.gadget(-3))   // => 3
// ```
//
//kavun:fn abs slot=2 pure func(gadget g) int
func modAbs(_ core.VM, args []core.Value) (core.Value, error) {
	if args[0].Type != gadget.TypeGadget {
		return core.Undefined, errs.NewInvalidArgumentTypeError("mymod.abs", "first", "gadget", args[0].TypeName())
	}
	n := int64(args[0].Data)
	if n < 0 {
		n = -n
	}
	return core.IntValue(n), nil
}

// The module's label, a [`string`](kavun:type/string).
//
// ```go
// import("mymod").label   // => "embedded"
// ```
//
//kavun:const label -> string
var constLabel = core.NewStringValue("embedded")
