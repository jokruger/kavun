// Package mymod is an embedder module: functions and a constant, named by the member names package gadget declares.
package mymod

import (
	"slices"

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
	n, err := core.IntArg("mymod.double", "n", args[0])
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
	n, err := core.IntArg("mymod.gadget", "n", args[0])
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
		return core.Undefined, errs.NewParameterTypeError("mymod.abs", "g", "gadget", core.DeclaredTypeName(args[0]))
	}
	n := int64(args[0].Data)
	if n < 0 {
		n = -n
	}
	return core.IntValue(n), nil
}

// Answer `value_to_hold` held within [`lower_bound_inclusive`, `upper_bound_inclusive`]; without the upper bound,
// held at or above `lower_bound_inclusive`.
//
// Its two readings make a template too long for one generated line: kavun-gen writes it over several (the wrapped
// form this fixture pins).
//
//kavun:fn clamp slot=3 pure func(int value_to_hold, int lower_bound_inclusive) | func(int value_to_hold, int lower_bound_inclusive, int upper_bound_inclusive) int
func modClamp(_ core.VM, args []core.Value) (core.Value, error) {
	var b [3]int64
	for i, pos := range []string{"value_to_hold", "lower_bound_inclusive", "upper_bound_inclusive"}[:len(args)] {
		n, err := core.IntArg("mymod.clamp", pos, args[i])
		if err != nil {
			return core.Undefined, err
		}
		b[i] = n
	}
	n := max(b[0], b[1])
	if len(args) == 3 {
		n = min(n, b[2])
	}
	return core.IntValue(n), nil
}

// Answer the position of a [level](kavun:type/level) element in its declaration.
//
// ```go
// import("mymod").index(level.high)   // => 1
// import("mymod").index("high")       // Error: invalid_argument_type
// ```
//
//kavun:fn index slot=4 pure func(level l) int
func modIndex(_ core.VM, args []core.Value) (core.Value, error) {
	e, ok := core.EnumOf(args[0])
	if !ok || e != gadget.Level {
		return core.Undefined, errs.NewParameterTypeError("mymod.index", "l", "level", core.DeclaredTypeName(args[0]))
	}
	name, _ := core.EnumElementName(args[0])
	return core.IntValue(int64(slices.Index(e.Names(), name))), nil
}

// A shade a gadget is drawn in: the embedder module's own enum, named by its module.
//
// ```go
// m := import("mymod")
// m.shade.dark > m.shade.light     // => true
// m.shade("dark")                  // => mymod.shade.dark
// mymod.shade s = m.shade.light
// type_name(s)                     // => "mymod.shade"
// ```
//
//kavun:enum mymod.shade light dark
var Shade *core.Enum

// Answer the other [shade](kavun:type/mymod.shade).
//
// ```go
// m := import("mymod")
// m.reverse(m.shade.light)   // => mymod.shade.dark
// m.reverse("light")         // Error: invalid_argument_type
// ```
//
//kavun:fn reverse slot=5 pure func(mymod.shade s) mymod.shade
func modReverse(_ core.VM, args []core.Value) (core.Value, error) {
	i, err := core.EnumArg("mymod.reverse", "s", Shade, args[0])
	if err != nil {
		return core.Undefined, err
	}
	return Shade.Element(1 - i), nil
}

// The module's label, a [`string`](kavun:type/string).
//
// ```go
// import("mymod").label   // => "embedded"
// ```
//
//kavun:const string label
var constLabel = core.NewStringValue("embedded")
