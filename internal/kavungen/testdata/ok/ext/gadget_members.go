package ext

import (
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/member"
)

// Answer the number of parts.
//
//kavun:member len pure func() int
func gadgetLen(_ core.VM, v core.Value, id member.ID, args []core.Value) (core.Value, error) {
	return v, nil
}

// Render the gadget.
//
//kavun:member format pure func([string spec]) string
func gadgetFormat(vm core.VM, v core.Value, id member.ID, args []core.Value) (core.Value, error) {
	return core.FormatWithSpec(vm, v, id, args)
}
