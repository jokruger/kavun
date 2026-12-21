// Package registry seals the process-wide registries — the type table, the member names, the modules, the
// registered enums and the host version — at their first use, and restores them for tests.
//
// Registration happens once, at init (in init() or before the first compile, decode or run): the first compile
// (compiler.NewCompiler, which every compile goes through: Script.Compile, Eval, the CLI; Script.Compile seals before
// it reads its bindings' types), the first bytecode decode (vm.Bytecode.Decode, which kavun.DecodeCompiled goes
// through, and vm.Inspect) and the first VM reset (vm.VM.Reset, which every run goes through) call Seal, and every
// registration function refuses once Sealed answers true. The check costs one atomic load at those entry points and
// in the registration functions; nothing on the hot path reads it.
//
// The package is internal to github.com/jokruger/kavun: an embedder can neither seal early nor reset. It imports
// nothing of Kavun's, so core and core/member can import it: each takes part through Participate, called from its
// init.
package registry

import (
	"sync"
	"sync/atomic"
)

// SealedMessage is the refusal of a registration after the seal; each registry prefixes its own origin.
const SealedMessage = "the registry is sealed: register types, modules, enums, member names and the host version " +
	"once, at init, before the first compile, decode or run"

var (
	sealed   atomic.Bool
	mu       sync.Mutex
	takers   []func() func() // each participant's snapshot: takes it, answers its restore
	restores []func()        // the restores of the one snapshot, taken at the first seal; nil before it
)

// Participate registers a participant's snapshot function: called once, at the first seal, it copies the
// participant's registries and answers the function that restores that copy (deep enough that registrations after
// the restore never write into the copy). Called from the participant's init, before any seal.
func Participate(snapshot func() (restore func())) {
	mu.Lock()
	defer mu.Unlock()
	takers = append(takers, snapshot)
}

// Sealed reports whether the registries are sealed: true from the first compile, decode or run on.
func Sealed() bool {
	return sealed.Load()
}

// Seal seals the registries. The first seal of the process takes the snapshot Reset restores. Safe from any
// goroutine; after the first call it is one atomic load.
func Seal() {
	if sealed.Load() {
		return
	}
	mu.Lock()
	defer mu.Unlock()
	if sealed.Load() {
		return
	}
	if restores == nil {
		restores = make([]func(), 0, len(takers))
		for _, take := range takers {
			restores = append(restores, take())
		}
	}
	sealed.Store(true)
}

// Reset restores every registry to the snapshot taken at the first seal (sealing first when nothing has, so the
// baseline is always the registries as init left them) and lifts the seal, so a test can register and run as if it
// were the first in the process. FOR TESTS ONLY, and:
//
//   - it is not safe for concurrent use: nothing may compile, decode, run or register while it runs, so a test that
//     calls it must not be a parallel test (nor have parallel subtests running);
//   - a value of a type, module or enum the reset drops must not be used afterwards.
func Reset() {
	Seal()
	mu.Lock()
	defer mu.Unlock()
	for _, restore := range restores {
		restore()
	}
	sealed.Store(false)
}
