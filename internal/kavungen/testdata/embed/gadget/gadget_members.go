package gadget

import (
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/member"
)

// Answer twice the gadget's number.
//
// ```go
// g := import("mymod").gadget(21)
// g.double()   // => 42
// ```
//
//kavun:member double pure func() int
func gadgetDouble(_ core.VM, v core.Value, _ member.ID, _ []core.Value) (core.Value, error) {
	return core.IntValue(2 * int64(v.Data)), nil
}

// Answer the gadget's number.
//
// ```go norun a fragment: g is a gadget
// g.len()
// ```
//
//kavun:member len pure func() int
func gadgetLen(_ core.VM, v core.Value, _ member.ID, _ []core.Value) (core.Value, error) {
	return core.IntValue(int64(v.Data)), nil
}
