package kavun

import (
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	_ "github.com/jokruger/kavun/stdlib" // registers the builtin modules
	"github.com/jokruger/kavun/vm"
)

const (
	// SourceFileExtDefault is the default extension for source files.
	SourceFileExtDefault = ".kvn"
	UserDefinedType      = value.FirstUserDefinedType
)

// RuntimeError is the error Compiled.Run, Compiled.RunContext and Eval answer when a script fails at run time.
// See vm.RuntimeError for the fields and the errors.Is / errors.As contract.
type RuntimeError = vm.RuntimeError

// TraceFrame is one line of a RuntimeError's trace: the position, the function holding it, and whether it is the
// defer statement of a deferred call. See vm.TraceFrame.
type TraceFrame = vm.TraceFrame

// ExitError is what Compiled.Run, Compiled.RunContext and Eval answer when the script called os.exit(code): the run
// ended there, and the host decides what the code means. It is no RuntimeError (Diagnose answers nil for it). See
// vm.ExitError.
type ExitError = vm.ExitError

// Limits bounds what one run may use: call frames, operand stack slots, memory held. See vm.Limits.
type Limits = vm.Limits

// Usage reports what a run used: bytes charged, the largest held estimate. See vm.Usage.
type Usage = vm.Usage

var (
	NewBuiltinFunction = core.NewBuiltinFunction
	ModuleNames        = core.ModuleNames
)
