package kavun

import (
	"context"
	"fmt"
	"io"
	"maps"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/vm"
)

// Compiled is a compiled instance of the user script. Use Script.Compile() to create Compiled object.
type Compiled struct {
	bytecode *vm.Bytecode
	bindings map[string]int // variable name to index in globals
	globals  []core.Value   // global variables - must be set before each execution
}

// Clone creates a new copy of Compiled.
func (c *Compiled) Clone() (*Compiled, error) {
	clone := &Compiled{
		bytecode: c.bytecode,
		bindings: make(map[string]int, len(c.bindings)),
		globals:  make([]core.Value, len(c.globals)),
	}

	maps.Copy(clone.bindings, c.bindings)
	for i, v := range c.globals {
		t, err := v.Copy(nil, true)
		if err != nil {
			return nil, err
		}
		clone.globals[i] = t
	}

	return clone, nil
}

// Encode writes the compiled script — its code and its bindings (names and types), not the values bound to them — as
// a bytecode envelope, tagged by signer (nil: unsigned). DecodeCompiled reads it back. See docs/embedding.md §
// Bytecode.
func (c *Compiled) Encode(w io.Writer, signer vm.Signer) error {
	return c.bytecode.Encode(w, signer)
}

// DecodeCompiled reads a script written by Compiled.Encode (or compiled by the kavun CLI, which has no bindings),
// refusing it as vm.Bytecode.Decode does: untrusted, incompatible, not bytecode. Every binding starts undefined, and
// keeps its declared type: Set and Run check a typed binding as they do before the round trip.
func DecodeCompiled(r io.Reader, signer vm.Signer) (*Compiled, error) {
	b := &vm.Bytecode{}
	if err := b.Decode(r, signer); err != nil {
		return nil, err
	}
	bindings := make(map[string]int, len(b.Bindings))
	for i, name := range b.Bindings {
		bindings[name] = i
	}
	return &Compiled{
		bytecode: b,
		bindings: bindings,
		globals:  make([]core.Value, max(b.NumGlobals, len(b.Bindings))),
	}, nil
}

// Reset sets all global variable values to Undefined.
func (c *Compiled) Reset() {
	for i := range c.globals {
		c.globals[i] = core.Undefined
	}
}

// Set sets bound variable. A typed binding (`int limit`) is checked as a store into a typed variable is: a value of
// its type is stored as is, one its type widens is stored converted (an int into `float rate` stores 3.0), and any
// other value — undefined included, unless the binding may be unset (`int ?limit`) — is refused with the *errs.Error
// a script's store raises (invalid_type, `(limit) expects type int, got string`), storing nothing.
func (c *Compiled) Set(name string, val core.Value) error {
	i, ok := c.bindings[name]
	if !ok {
		return fmt.Errorf("binding for variable '%s' not found", name)
	}
	if core.IsModule(val.Type) {
		return core.HostModuleError("Compiled.Set", core.ModuleValueName(val))
	}
	if tc := c.bindingCheck(i); tc != nil {
		s, err := tc.Check(val)
		if err != nil {
			return err
		}
		val = s
	}
	c.globals[i] = val
	return nil
}

// bindingCheck answers the store check of the binding in global slot i, nil for an untyped one — and, as
// vm.Bytecode.BindingDecl reads it, for one whose check the bytecode does not hold (no compiler writes that; Run
// on such bytecode answers a contained internal error).
func (c *Compiled) bindingCheck(i int) *core.TypeCheck {
	b := c.bytecode
	if i >= len(b.BindingChecks) || b.BindingChecks[i] < 0 || b.BindingChecks[i] >= len(b.Static.TypeChecks) {
		return nil
	}
	return &b.Static.TypeChecks[b.BindingChecks[i]]
}

// BindingType answers the declared type of binding name as an error message writes it: `int`, `string | rune`, with
// " | undefined" appended for a binding that may be unset (`int ?limit` answers `int | undefined`), `any` for an
// untyped binding, and "" for a name that is not a binding.
func (c *Compiled) BindingType(name string) string {
	i, ok := c.bindings[name]
	if !ok {
		return ""
	}
	tc := c.bindingCheck(i)
	if tc == nil {
		return "any"
	}
	if tc.Set.Soft {
		return tc.Set.String() + " | undefined"
	}
	return tc.Set.String()
}

// MustSet sets bound variable. It panics if binding is not found or refuses the value.
func (c *Compiled) MustSet(name string, val core.Value) {
	if err := c.Set(name, val); err != nil {
		panic(err)
	}
}

// Get returns the value of bound variable.
func (c *Compiled) Get(name string) (core.Value, error) {
	if i, ok := c.bindings[name]; ok {
		return c.globals[i], nil
	}
	return core.Undefined, fmt.Errorf("binding for variable '%s' not found", name)
}

// MustGet returns the value of bound variable. It panics if binding is not found.
func (c *Compiled) MustGet(name string) core.Value {
	v, err := c.Get(name)
	if err != nil {
		panic(err)
	}
	return v
}

// GetAll returns a map of all bindings with their values.
func (c *Compiled) GetAll() map[string]core.Value {
	result := make(map[string]core.Value, len(c.bindings))
	for name, i := range c.bindings {
		result[name] = c.globals[i]
	}
	return result
}

// Executes script in the provided virtual machine. It is the caller's responsibility to set all global variables to new
// values before calling Run.
func (c *Compiled) Run(v *vm.VM) error {
	v.Reset(c.bytecode, c.globals)
	return v.Run()
}

// Run executes the compiled script in the provided virtual machine with a context for cancellation. It is the caller's
// responsibility to set all global variables to new values before calling Run.
func (c *Compiled) RunContext(ctx context.Context, v *vm.VM) (err error) {
	v.Reset(c.bytecode, c.globals)

	ch := make(chan error, 1)
	go func() {
		defer func() {
			// VM.Run contains its own panics; this is the backstop for anything raised outside it.
			if r := recover(); r != nil {
				ch <- errs.NewInternalError(fmt.Sprintf("panic: %v", r))
			}
		}()
		ch <- v.Run()
	}()

	select {
	case <-ctx.Done():
		v.Abort()
		<-ch
		err = ctx.Err()
	case err = <-ch:
	}

	return
}
