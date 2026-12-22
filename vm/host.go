package vm

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
)

// The host configuration a VM carries across runs (Reset keeps it): which builtin modules an import may load, the
// standard streams and the script arguments.

const (
	grantPure  = uint8(iota) // default: only the pure modules (core.ModuleDef.Pure)
	grantNamed               // SetAllowedModules: exactly the named modules
	grantAll                 // AllowAllModules: every module
)

// SetAllowedModules grants exactly the named builtin modules to the scripts this VM runs. Without a call only the
// pure modules are granted. This is the VM's half of the grant (the compiler checks the same rule), so bytecode
// compiled under a wider grant cannot run under a narrower one: Reset checks the modules the bytecode imports
// (Bytecode.Imports), and Run refuses a bytecode importing any other with module_not_allowed, before its first
// instruction. The list is part of the bytecode: the check holds for trusted bytecode only (vm.Signer).
func (v *VM) SetAllowedModules(names ...string) error {
	var grant [4]uint64
	for _, name := range names {
		def, ok := core.LookupModule(name)
		if !ok {
			// a host setup mistake, not a script fault: fatal, kind "host"
			return errs.NewHostError(fmt.Sprintf("(SetAllowedModules) unknown module '%s'", name))
		}
		grant[def.Type/64] |= 1 << (def.Type % 64)
	}
	v.grant = grant
	v.grantMode = grantNamed
	v.granted = nil
	return nil
}

// AllowAllModules grants every builtin module, world-touching ones included.
func (v *VM) AllowAllModules() {
	v.grantMode = grantAll
	v.granted = nil
}

// checkImports answers the refusal of the first module b imports that is not registered (a host setup mistake:
// fatal, kind "host") or not granted (module_not_allowed), or nil.
func (v *VM) checkImports(b *Bytecode) error {
	for _, t := range b.Imports {
		def := core.ModuleByType(t)
		if def == nil {
			return errs.NewHostError(fmt.Sprintf("(import) builtin module not found for ID: %d", t))
		}
		if !v.moduleAllowed(def) {
			e := errs.NewModuleNotAllowedError(def.Name)
			e.Hint = core.ModuleGrantHint(def.Name, true)
			return e
		}
	}
	return nil
}

func (v *VM) moduleAllowed(def *core.ModuleDef) bool {
	switch v.grantMode {
	case grantAll:
		return true
	case grantNamed:
		return v.grant[def.Type/64]&(1<<(def.Type%64)) != 0
	default:
		return def.Pure
	}
}

// defaultStdin is os.Stdin behind one buffer shared by every VM that reads it, so no VM's buffer swallows input
// another one should see.
var defaultStdin = bufio.NewReader(os.Stdin)

// SetStdin sets the reader the io module reads from (default os.Stdin). The VM reads it through one buffer, so a
// line read followed by a read of the rest loses nothing.
func (v *VM) SetStdin(r io.Reader) {
	if br, ok := r.(*bufio.Reader); ok {
		v.stdin = br
		return
	}
	v.stdin = bufio.NewReader(r)
}

// SetStdout sets the writer the io module prints to (default os.Stdout).
func (v *VM) SetStdout(w io.Writer) {
	v.stdout = w
}

// Stdin answers the reader the io module reads from: a *bufio.Reader, so every reader of it shares one buffer.
func (v *VM) Stdin() io.Reader {
	return v.stdin
}

// Stdout answers the writer the io module prints to.
func (v *VM) Stdout() io.Writer {
	return v.stdout
}

// SetArgs sets the script arguments os.args() answers in the runs that follow, in the shape of Python's sys.argv:
// the script's name, then its arguments — what the host chooses, never read from the process. Without a call they
// are empty. The slice is copied now and applied at the next Reset, as SetLimits is: a run already started keeps
// its arguments.
func (v *VM) SetArgs(args []string) {
	v.nextArgs = slices.Clone(args)
	v.argsPending = true
}

// Args answers the script arguments of the current or last run (those SetArgs set, once a Reset applied them); nil
// when none were set. The slice is the VM's: read it, never change it.
func (v *VM) Args() []string {
	return v.args
}
