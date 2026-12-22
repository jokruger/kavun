package mock

import (
	"context"
	"io"

	"github.com/jokruger/kavun/core"
)

var Vm = &VM{}

type VM struct{}

func (v *VM) Abort()                   {}
func (v *VM) Context() context.Context { return context.Background() }
func (v *VM) IsStackEmpty() bool       { return false }
func (v *VM) Call(core.Value, []core.Value) (core.Value, error) {
	return core.Undefined, nil
}
func (v *VM) Run() error                 { return nil }
func (v *VM) Recover() core.Value        { return core.Undefined }
func (v *VM) Stdin() io.Reader           { return nil }
func (v *VM) Stdout() io.Writer          { return io.Discard }
func (v *VM) Args() []string             { return nil }
func (v *VM) InitialisingModule() string { return "" }
func (v *VM) Charge(string, int64) error { return nil }
func (v *VM) PushRoot(*[]core.Value)     {}
func (v *VM) PushRootFixed([]core.Value) {}
func (v *VM) PushRootValue(*core.Value)  {}
func (v *VM) PopRoot()                   {}
