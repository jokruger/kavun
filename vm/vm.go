package vm

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/member"
	"github.com/jokruger/kavun/core/token"
	"github.com/jokruger/kavun/core/token/tokens"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/registry"
)

// errAborted is what a callback answers when the VM is aborted (Abort, a RunContext deadline) before or while it
// runs — core.ErrAborted, the same sentinel a blocking native answers. It is not an *errs.Error, so errs.IsCritical
// reads it as fatal: it bypasses every recover(), every member propagates it unchanged, and Run answers it as the
// abort it is — no error.
var errAborted = core.ErrAborted

// ExitError is what Run, and a host's VM.Call, answer when the script called os.exit(code): the run ended there — no
// further instruction, no recover(), no deferred call. It is no RuntimeError (the script did not fail; kavun.Diagnose
// answers nil for it): what an exit means is the host's to decide. Read the code with errors.As.
type ExitError = core.ExitError

// stopsRun reports whether err ends the run without being a runtime error: the abort, or an exit (os.exit). Neither
// takes a trace.
func stopsRun(err error) bool {
	if errors.Is(err, errAborted) {
		return true
	}
	_, ok := errors.AsType[*ExitError](err)
	return ok
}

var (
	callbackTrampolineInstructions = bc.Instructions{bc.Instruction{Op: opcodes.Suspend}}
	callbackTrampolineFn           = &core.CompiledFunction{FunctionProto: &core.FunctionProto{Instructions: callbackTrampolineInstructions[:]}}
)

// deferred is a queued deferred call captured by Defer/DeferMember. Arguments are evaluated at defer time and
// stored here; the call itself runs when the surrounding function exits (LIFO order).
// When name is empty, fn is called as a regular function with args.
// When name is non-empty, fn is the receiver value and id/name identify the member function to invoke with args.
type deferred struct {
	fn   core.Value
	args []core.Value
	id   member.ID
	name string
	ip   int // the Defer/DeferMember instruction in the owner's code: the defer statement's trace line
}

// deferredSize is one entry of a frame's defer queue, its arguments not included (the memory budget's estimate).
const deferredSize = int64(unsafe.Sizeof(deferred{}))

// activeDefer is a deferred call being run: the frame that owns it, the ip of its defer statement in the owner's code,
// and the frame slot of the trampoline its frames start at (the deferred call's own trampoline, or a native deferred
// call's VM.Call trampoline). Read only when a trace is taken.
type activeDefer struct {
	owner      int
	ip         int
	trampoline int
}

// frame represents a function call frame.
type frame struct {
	// Hot scalar fields first: read and written on every instruction fetch and return.
	ip          int // instruction pointer within fn.Instructions; -1 means "before first instruction"
	basePointer int // index into VM stack where this frame's locals start

	// Pointer fields: accessed on closure captures and function entry/exit.
	fn       *core.CompiledFunction // the function being executed
	freeVars []*core.FreeVar        // captured free variables for closures

	// Deferred-call queue (LIFO). Nil unless Defer was executed.
	defers []deferred

	// inFlightErr is the error currently propagating through this frame. Set by the unwinder when this frame is on the
	// unwind path; read and cleared by recover() called from a deferred function.
	// Undefined when no error is in flight.
	inFlightErr core.Value

	// deferredFor, if non-nil, points to the frame that owns this defer. Set when this frame is invoked as a deferred
	// call. Used by recover() (VM.Recover) to identify the "owner" frame whose in-flight error it should clear.
	// Per Go semantics, recover() works only when called directly from a deferred function — other functions called
	// from the deferred do not inherit deferredFor.
	deferredFor *frame
}

// VM is a virtual machine that executes the bytecode compiled by Compiler.
// VM must be used in a single-threaded context only.
type VM struct {
	// Dispatch state
	ip       int             // instruction pointer into curInsts
	sp       int             // stack pointer (index of next free slot)
	curInsts bc.Instructions // instructions of the current frame
	curFrame *frame          // frame currently being executed

	// Runtime state
	static      *core.Static // static data from bytecode
	globals     []core.Value // global variable storage used by global load/store/select opcodes
	bindChecks  []int        // the bytecode's BindingChecks: the typed bindings Run checks before the first instruction
	numBindings int          // the bytecode's binding slots: none may hold a module (a host refusal, checkBindings)
	frames      []frame      // call frame stack
	stack       []core.Value // operand stack
	framesIndex int          // number of active frames; updated on calls, returns, and synthetic callback frames

	// Working storage of the multi-reads (core.ReadMany, ReadSubset), reused across them: off the hot path.
	readScratch core.ReadScratch

	// Source modules: each initialises once per run — its first import runs its body (ImportModule), whose module
	// value StoreModule caches here by the module's slot; Reset clears it. inits holds the initialisations running,
	// innermost last (nested imports included): a world module's function refuses to run while one is
	// (InitialisingModule). A raise that leaves a module's body ends its initialisation (endInits).
	modules []core.Value
	inits   []initEntry

	// Cold diagnostic state: only used when execution aborts or a stack trace is formatted.
	fileSet      *ast.SourceFileSet // source positions for runtime stack traces
	err          error              // last runtime error captured by run()
	activeDefers []activeDefer      // the deferred calls being run, innermost last (invokeDeferred)
	recoveredEnd bool               // tryRecover resumed a function at its NoResults: the end a recovered raise reached
	contained    bool               // a panic backstop is in place: inside Run, or a host's VM.Call (hostCall)

	// Host configuration, kept across Reset (vm/host.go)
	grant     [4]uint64 // granted module type ids, when grantMode is grantNamed
	grantMode uint8
	granted   *Bytecode // the bytecode whose imports were last checked against the grant (Reset); nil: none
	loadErr   error     // that check's refusal, answered by Run before the first instruction
	stdin     *bufio.Reader
	stdout    io.Writer

	// Script arguments (os.args()): those in effect, and those SetArgs set, applied at the next Reset.
	args        []string
	nextArgs    []string
	argsPending bool

	// Limits (vm/limits.go): those in effect, those SetLimits asked for (applied at the next Reset), and what the
	// current or last run used (cleared by Reset).
	limits        Limits
	nextLimits    Limits
	limitsPending bool
	usage         Usage

	// Memory budget (vm/limits.go): Charge measures what the run holds when usage.Allocated reaches chargeNext
	// (math.MaxInt64 without a limit: never).
	chargeNext int64
	measured   bool            // a measurement ran in the current run
	measuredAt int64           // usage.Allocated at the last measurement, its pending request not counted (the end measurement is made when it moved)
	endPending bool            // a run ended: the first Usage call measures what it left (measureAtEnd)
	walker     core.HeldWalker // the measurement's storage, reused across walks
	roots      []root          // the values natives keep across their callbacks (PushRoot), innermost last
	walks      int             // the measurements of the current run (for the pacing's tests)

	// concurrent state
	abort  int64      // flag for aborting execution
	runMu  sync.Mutex // guards runCtx/cancel: Abort may come from another goroutine
	runCtx context.Context
	cancel context.CancelFunc
}

// NewVM creates a VM with the limits l (a zero field takes its default). A negative field is refused with a host
// error naming it.
func NewVM(l Limits) (*VM, error) {
	r, err := l.resolved("NewVM")
	if err != nil {
		return nil, err
	}
	v := &VM{
		stdin:  defaultStdin,
		stdout: os.Stdout,
	}
	v.applyLimits(r)
	v.startBudget()
	v.runCtx, v.cancel = context.WithCancel(context.Background())
	return v, nil
}

// Reset resets the VM state to run new main function. Every run starts here, so it seals the registries
// (internal/registry): no type, module, enum, member name or host version can be registered after the first run.
func (v *VM) Reset(bytecode *Bytecode, globals []core.Value) {
	registry.Seal()
	if globals == nil {
		globals = make([]core.Value, GlobalsSize)
	}

	if v.limitsPending {
		v.applyLimits(v.nextLimits)
		v.limitsPending = false
	}
	if v.argsPending {
		v.args = v.nextArgs
		v.argsPending = false
	}
	v.startBudget()

	v.ip = -1
	v.sp = 0
	v.newRun()
	v.static = &bytecode.Static
	v.bindChecks = bytecode.BindingChecks
	v.numBindings = len(bytecode.Bindings)
	// hand-built bytecode may lack the derived rune counts LoadStaticString relies on;
	// a compiled or decoded bytecode already has them, making this a length check only
	v.static.BuildStringLens()
	v.globals = globals

	v.frames[0].fn = bytecode.MainFunction
	v.frames[0].ip = -1
	v.frames[0].basePointer = 0
	v.frames[0].defers = nil
	v.frames[0].inFlightErr = core.Undefined
	v.frames[0].deferredFor = nil
	v.frames[0].freeVars = nil
	v.curFrame = &v.frames[0]
	v.curInsts = v.curFrame.fn.Instructions
	v.framesIndex = 1

	v.fileSet = bytecode.FileSet
	v.err = nil
	v.recoveredEnd = false
	clear(v.modules) // a run initialises its modules afresh
	v.inits = v.inits[:0]

	if bytecode != v.granted {
		v.loadErr = v.checkImports(bytecode)
		v.granted = bytecode
	}
}

// Clear drops the VM's Go references to the last run's bytecode, globals, source modules and error, so the Go garbage
// collector can reclaim them while the VM stays idle. A run leaves no references on the operand stack or in the call
// frames (every slot and frame it leaves is cleared as it is left); what it keeps as a whole until the next Reset is
// what Clear drops. Clear is optional: Reset replaces all of it anyway.
func (v *VM) Clear() {
	v.static = nil
	v.modules = nil
	v.bindChecks = nil
	v.numBindings = 0
	v.globals = nil
	v.granted = nil
	v.loadErr = nil
	v.curInsts = nil
	v.fileSet = nil
	v.err = nil
	for i := range v.frames {
		v.frames[i].fn = nil
		v.frames[i].freeVars = nil
		v.frames[i].defers = nil
		v.frames[i].inFlightErr = core.Undefined
		v.frames[i].deferredFor = nil
	}
}

// newRun starts a run's abort state: the flag cleared and a fresh context (the previous one cancelled, releasing
// it), so a VM reused after an abort runs normally. Reset is the one place a run starts: an Abort that lands between
// Reset and Run (a RunContext deadline already past) is kept — the run stops at its first abort poll, and a blocking
// native called before that returns at once.
func (v *VM) newRun() {
	ctx, cancel := context.WithCancel(context.Background())
	v.runMu.Lock()
	atomic.StoreInt64(&v.abort, 0)
	old := v.cancel
	v.runCtx, v.cancel = ctx, cancel
	v.runMu.Unlock()
	if old != nil {
		old()
	}
}

// Abort aborts the execution: the flag the VM polls — at loop back-edges, compiled-function calls and callback
// elements — is set, then the run's context is cancelled, waking a native function that blocks on Context().Done() —
// in that order, so a native woken by Done finds the VM aborted. Safe to call from another goroutine.
func (v *VM) Abort() {
	v.runMu.Lock()
	atomic.StoreInt64(&v.abort, 1)
	cancel := v.cancel
	v.runMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Context answers the current run's context, cancelled when the run is aborted (Abort, a RunContext deadline or
// cancel). A native function that blocks selects on its Done channel and answers core.ErrAborted. Never nil; nested
// Calls within a run share it, and Reset starts a fresh one.
func (v *VM) Context() context.Context {
	v.runMu.Lock()
	defer v.runMu.Unlock()
	return v.runCtx
}

// InitialisingModule answers the name of the innermost source module whose initialisation is running, "" when none
// is (core.VM). A world module's function asks it on every call; outside initialisation it answers at once.
func (v *VM) InitialisingModule() string {
	if v == nil || len(v.inits) == 0 {
		return ""
	}
	return v.inits[len(v.inits)-1].name
}

// initEntry is a source module's initialisation running: the frame its body runs in, and the module's name.
type initEntry struct {
	frame int
	name  string
}

// endInits ends the initialisations whose body runs in a frame above top: a raise unwinding past a module's body
// ended its initialisation, whether or not a frame further down recovers it.
func (v *VM) endInits(top int) {
	for len(v.inits) > 0 && v.inits[len(v.inits)-1].frame > top {
		v.inits = v.inits[:len(v.inits)-1]
	}
}

// frozenVarError is the refusal of StoreFree ci into a variable a source module's closure captured, frozen when the
// module's initialisation ended. Op2 is the static string index of the variable's name, plus one (0: none).
func (v *VM) frozenVarError(ci bc.Instruction) error {
	name := "a variable"
	if ci.Op2 > 0 && int(ci.Op2)-1 < len(v.static.Strings) {
		name = "'" + v.static.Strings[ci.Op2-1] + "'"
	}
	return errs.NewRecoverableError(errs.KindNotMutable, "cannot assign to "+name+": it belongs to a module, which holds nothing that changes")
}

// IsStackEmpty tests if the stack is empty or not.
func (v *VM) IsStackEmpty() bool {
	return v.sp == 0
}

// Recover returns the in-flight error of the surrounding "deferred-for" frame (and clears it) so the surrounding
// function returns normally; otherwise Undefined.
//
// Effective only when called directly from a deferred script function. Concretely we require:
//   - v.curFrame is a real compiled Kavun function (not the trampoline / not nil), and
//   - v.curFrame.deferredFor is non-nil (i.e. the current frame was entered as a deferred call).
//
// Calling recover() one level deeper (through another Kavun function invocation) does not work because CallFunction resets
// deferredFor on the new frame. Host builtins invoked as defers also do not flip deferredFor, so recover() from such
// a builtin returns Undefined as well. Matches Go's "recover only in a deferred function" rule.
func (v *VM) Recover() core.Value {
	if v.curFrame == nil || v.curFrame.deferredFor == nil {
		return core.Undefined
	}
	// Defensive: a real deferred-for frame is always running compiled bytecode (not the synthetic trampoline).
	if v.curFrame.fn == nil || v.curFrame.fn == callbackTrampolineFn {
		return core.Undefined
	}
	target := v.curFrame.deferredFor
	if target.inFlightErr.Type == value.Undefined {
		return core.Undefined
	}
	err := target.inFlightErr
	target.inFlightErr = core.Undefined
	return err
}

// initFrameLocals clears non-argument local slots when entering a frame.
// Stack slots are reused across calls; without this, DefineLocal may release stale values from prior frames.
func (v *VM) initFrameLocals(f *frame, numArgs int) {
	start := f.basePointer + numArgs
	end := f.basePointer + f.fn.NumLocals
	for i := start; i < end; i++ {
		v.stack[i] = core.Undefined
	}
}

// vacate clears the stack slots [from, to) the run has left (from <= to; Undefined is the zero Value).
//
// Every decrease of sp drops the references held by the slots it leaves, on every path, so the VM references nothing
// the run has dropped: the Go GC can free it, and everything the run still holds is in stack[:sp] and the live frames.
// A range is cleared here; a single slot in place, and only when the value left there references something (Ptr set)
// — an int or a bool left above sp references nothing, and the test costs less than the store. An opcode that raises
// has cleared what it popped, or leaves its operands below sp for the unwinder (or the end of the run) to clear —
// either way nothing is left above sp. The loop is kept this simple on
// purpose: run is too large for the compiler to inline anything costlier into it.
func (v *VM) vacate(from, to int) {
	for ; from < to; from++ {
		v.stack[from] = core.Value{}
	}
}

// dropFrames clears the references of the frames [from, to) the run has left: their function, free variables,
// deferred calls, in-flight error and owner. Their scalar fields are rewritten when a frame is entered.
func (v *VM) dropFrames(from, to int) {
	for i := from; i < to; i++ {
		f := &v.frames[i]
		f.fn = nil
		f.freeVars = nil
		f.defers = nil
		f.inFlightErr = core.Undefined
		f.deferredFor = nil
	}
}

// popSpread pops a call's spread argument and answers its elements, or sets v.err when it is not an array. The
// elements are the array's own storage: read them, never keep or mutate them.
func (v *VM) popSpread() []core.Value {
	v.sp--
	arg := v.stack[v.sp]
	v.stack[v.sp] = core.Undefined
	if arg.Type != value.Array {
		v.err = errs.NewInvalidArgumentTypeError("...", "spread", "array", arg.TypeName())
		return nil
	}
	return (*core.Array)(arg.Ptr).Elements
}

// callArgs answers the arguments of a call whose numArgs literal arguments are on top of the stack: that stack
// window itself, or — with a spread — a fresh slice of them followed by the spread elements, so the spread array's
// storage never reaches the callee.
func (v *VM) callArgs(numArgs int, spread []core.Value, hasSpread bool) []core.Value {
	if !hasSpread {
		return v.stack[v.sp-numArgs : v.sp]
	}
	return slices.Concat(v.stack[v.sp-numArgs:v.sp], spread)
}

// callOmitting completes a call to fn that passed total arguments — numArgs literal ones on the stack, then spread —
// fewer than its parameter slots or more than it accepts: it pushes the omitted optional ones (pushOmitted) and
// answers true, or sets v.err (wrong_num_arguments, or a stack overflow) and answers false. Out of line, so the
// common call that passes every parameter carries none of it.
//
//go:noinline
func (v *VM) callOmitting(fn *core.CompiledFunction, numArgs int, spread []core.Value, total int) bool {
	if total >= fn.Arity() && total < fn.NumFixed() {
		return v.pushOmitted(fn, spread, total)
	}
	v.err = fn.ArgCountError(v.callArgs(numArgs, spread, spread != nil))
	return false
}

// pushOmitted completes a call that passed total arguments — the literal ones on the stack, then spread — but omitted
// optional parameters of fn: it pushes the spread elements, undefined for each omitted parameter and, with a rest,
// the empty rest array, so the callee's parameter slots are all on the stack (its prologue applies the defaults). It
// sets v.err and answers false when the stack cannot hold them. Out of line: only a call omitting an argument takes it.
//
// The callee slot below the parameters — where Return writes the result, unread until then — is given the passed
// count as an int: JumpPassed reads it there, and a slot holding anything else (the callee itself) means every
// argument was passed. So a call that passes them all stores nothing for the prologue.
func (v *VM) pushOmitted(fn *core.CompiledFunction, spread []core.Value, total int) bool {
	if v.sp+len(spread)+fn.NumParameters-total > len(v.stack) {
		v.err = errs.NewStackOverflowError("operand stack")
		return false
	}
	v.sp += copy(v.stack[v.sp:], spread)
	for i := total; i < fn.NumFixed(); i++ {
		v.stack[v.sp] = core.Undefined
		v.sp++
	}
	if fn.VarArgs {
		v.stack[v.sp] = core.NewArrayValue([]core.Value{}, true)
		v.sp++
	}
	v.stack[v.sp-fn.NumParameters-1] = core.IntValue(int64(total))
	return true
}

// checkArgs checks the arguments of a call to fn — its parameter slots on the stack from base, of which the call
// passed the first passed (an omitted one holds undefined for its default, which its prologue checks) — against
// fn's typed parameters (ParamChecks): each is replaced by what its parameter holds (converted: a new value), or the
// first refusal is answered, in parameter order, a rest's extra arguments in order. The rest's array is the call's
// own (built for it), so its elements are replaced in place. Out of line: an untyped function never comes here.
//
//go:noinline
func (v *VM) checkArgs(fn *core.CompiledFunction, base, passed int) error {
	checks := fn.ParamChecks
	nf := fn.NumFixed()
	for i := range min(passed, nf) {
		if ix := checks[i]; ix >= 0 {
			s, err := v.static.TypeChecks[ix].CheckCharged(v, v.stack[base+i])
			if err != nil {
				return err
			}
			v.stack[base+i] = s
		}
	}
	if fn.VarArgs && checks[nf] >= 0 {
		tc := &v.static.TypeChecks[checks[nf]]
		elems := (*core.Array)(v.stack[base+nf].Ptr).Elements
		for j, e := range elems {
			s, err := tc.CheckCharged(v, e)
			if err != nil {
				return err
			}
			elems[j] = s
		}
	}
	return nil
}

// Call calls a compiled function with the given arguments and returns the result. The function runs against the
// bytecode the VM holds — its static pool and globals, set by Reset (Compiled.Run): a VM that holds none (never
// Reset, or Cleared since) answers a fatal host error and runs nothing.
func (v *VM) Call(cfv core.Value, args []core.Value) (core.Value, error) {
	if cfv.Type != value.CompiledFunction {
		return core.Undefined, errs.NewInvalidArgumentTypeError("call", "function", "compiled function", cfv.TypeName())
	}
	fn := (*core.CompiledFunction)(cfv.Ptr)

	// a script function's code indexes its bytecode's static pool and globals, which only Reset gives the VM
	if v.static == nil {
		return core.Undefined, errs.NewHostError("(VM.Call) the VM holds no bytecode: Reset it (Compiled.Run) before calling a script function")
	}

	// a call from the host, outside Run, has no backstop of the run's: it takes its own (a callback inside a run
	// does not pay for one)
	if !v.contained {
		for _, a := range args { // a script never holds a module: only a host can pass one
			if core.IsModule(a.Type) {
				return core.Undefined, core.HostModuleError("VM.Call", core.ModuleValueName(a))
			}
		}
		return v.hostCall(cfv, args)
	}

	// a callback member calls back once per element: polling here is what lets an abort stop it between elements
	if atomic.LoadInt64(&v.abort) != 0 {
		return core.Undefined, errAborted
	}

	// Check argument count, fill the omitted optional arguments and roll up variadic args if needed
	numArgs := len(args)
	passed, omitted := numArgs, false
	if fn.VarArgs && numArgs >= fn.NumParameters-1 {
		realArgs := fn.NumParameters - 1
		if err := v.Charge("rest", core.ArrayFootprint(numArgs-realArgs)); err != nil {
			return core.Undefined, err
		}
		// the rest array is a value the callee keeps, so it gets its own elements: args is the caller's
		// buffer (a callback member reuses one for every element)
		newArgs := make([]core.Value, realArgs+1)
		copy(newArgs, args[:realArgs])
		newArgs[realArgs] = core.NewArrayValue(slices.Clone(args[realArgs:]), true)
		args = newArgs
		numArgs = realArgs + 1
	} else if fn.VarArgs || numArgs != fn.NumParameters { // a rest below its fixed count, or not the slot count
		if numArgs < fn.Arity() || numArgs >= fn.NumFixed() {
			return core.Undefined, fn.ArgCountError(args)
		}
		omitted = true // filled on the stack below, after args: no copy of args
		numArgs = fn.NumParameters
	}

	// Save current VM state
	savedIp := v.ip
	savedSp := v.sp
	savedCurInsts := v.curInsts
	savedCurFrame := v.curFrame
	savedFramesIndex := v.framesIndex
	savedErr := v.err

	// Clear error for fresh call
	v.err = nil

	// This helper consumes two frame slots: a synthetic trampoline frame and the callee frame.
	if v.framesIndex+1 >= len(v.frames) {
		v.err = errs.NewStackOverflowError("native callback frames")
		return core.Undefined, v.err
	}

	// fn.NumLocals always includes parameters (variadic tail collapsed into one array slot above), and numArgs has been
	// reshaped to equal fn.NumParameters by this point, so numArgs <= fn.NumLocals. The check below therefore also
	// covers the push phase (callee slot + args) and is safe for stack overflow check.
	if v.sp+1+fn.NumLocals+fn.MaxStack > len(v.stack) {
		v.err = errs.NewStackOverflowError("native callback operand stack")
		return core.Undefined, v.err
	}

	v.curFrame.ip = v.ip // a trace taken inside the callee reads the caller's line from its frame

	// Create a synthetic trampoline frame that returns into Suspend.
	// The function object is immutable and shared; the per-call state lives in the frame.
	trampolineFrame := &v.frames[v.framesIndex]
	trampolineFrame.ip = -1
	trampolineFrame.basePointer = v.sp
	trampolineFrame.fn = callbackTrampolineFn
	trampolineFrame.freeVars = nil
	v.framesIndex++

	// Push callee slot (matches normal CallFunction stack layout). This is where Return will write the return value.
	v.stack[v.sp] = cfv
	v.sp++

	// Push arguments onto stack, then undefined for each omitted optional one (and the empty rest). The stack check
	// above holds them: the parameter slots are locals.
	for _, arg := range args {
		v.stack[v.sp] = arg
		v.sp++
	}
	if omitted {
		v.pushOmitted(fn, nil, passed) // the stack check above holds the parameter slots
	}
	if fn.ParamChecks != nil {
		// typed parameters: a refusal is the call's — answered to the caller, the VM as it was
		if err := v.checkArgs(fn, v.sp-numArgs, passed); err != nil {
			v.vacate(savedSp, v.sp)
			v.dropFrames(savedFramesIndex, v.framesIndex) // the trampoline
			v.ip, v.sp, v.framesIndex, v.err = savedIp, savedSp, savedFramesIndex, savedErr
			return core.Undefined, err
		}
	}

	// Set up callback frame (similar to CallFunction for CompiledFunction)
	v.curFrame = &v.frames[v.framesIndex]
	v.curFrame.ip = -1
	v.curFrame.basePointer = v.sp - numArgs // Points to first arg (after callee slot)
	v.curFrame.fn = fn
	v.curFrame.freeVars = fn.Free
	v.curFrame.defers = nil
	v.curFrame.inFlightErr = core.Undefined
	v.curFrame.deferredFor = nil
	v.curInsts = fn.Instructions
	v.ip = -1
	v.framesIndex++
	v.initFrameLocals(v.curFrame, numArgs) // the named results start undefined
	v.sp = v.sp - numArgs + fn.NumLocals

	// Execute the callback by calling run()
	// When callback returns (Return), it will return to trampoline frame.
	// Trampoline executes Suspend, which exits run().
	// Cooperative unwinding: errors raised by the callback may be caught by deferred recover() inside the callee chain,
	// bounded by the trampoline frame at savedFramesIndex.
	trampolineIdx := savedFramesIndex // the trampoline frame's index
	v.runUntilSuspend(trampolineIdx)

	// run() leaves on Suspend once the callee has returned into the trampoline, which is then the top frame; a
	// callee frame still above it means run() left on an abort check inside the callee
	if v.err == nil && v.framesIndex > trampolineIdx+1 {
		v.err = errAborted
	}

	// Extract result before restoring state
	// Return places the result at sp-1, which is the callee slot we reserved
	var result core.Value
	if v.err == nil {
		// The return value is at savedSp (the callee slot position)
		result = v.stack[savedSp]
	} else if !stopsRun(v.err) {
		// the callee's frames are still above the trampoline: take the trace before the restore drops them
		v.err = v.withCalleeTrace(v.err)
	}

	// Restore VM state: the slots and frames the call used are left — the result slot, and after a raise or an abort
	// whatever the callee's frames still held — so they are cleared
	v.vacate(savedSp, max(v.sp, savedSp+1))
	v.frames[savedFramesIndex].fn = nil // the trampoline: it holds nothing else
	v.dropFrames(savedFramesIndex+1, v.framesIndex)
	v.ip = savedIp
	v.sp = savedSp
	v.curInsts = savedCurInsts
	v.curFrame = savedCurFrame
	v.framesIndex = savedFramesIndex

	// Preserve error from callback, but restore if no error
	err := v.err
	v.err = savedErr

	return result, err
}

// hostCall is VM.Call from the host, outside Run: the call with a backstop of its own, so a Go panic inside it (a
// host hook, a VM invariant, a function whose code indexes another bytecode's static pool or globals) is answered as
// the fatal internal error Run answers it with, and the VM's state is restored as after any failed call. Out of line:
// a callback inside a run never comes here.
//
//go:noinline
func (v *VM) hostCall(cfv core.Value, args []core.Value) (res core.Value, err error) {
	savedIp, savedSp, savedCurInsts, savedCurFrame := v.ip, v.sp, v.curInsts, v.curFrame
	savedFramesIndex, savedErr := v.framesIndex, v.err
	v.contained = true
	v.inits = v.inits[:0] // outside a run no module initialises; an import the call makes counts from here
	defer func() {
		v.contained = false
		v.inits = v.inits[:0]
		p := recover()
		if p == nil {
			return
		}
		res, err = core.Undefined, v.panicError(p) // the trace reads the callee's frames, still in place
		// a panic leaves no record of how far the call reached: everything above where it started is cleared
		v.vacate(savedSp, len(v.stack))
		v.dropFrames(savedFramesIndex, len(v.frames))
		v.ip, v.sp, v.curInsts, v.curFrame = savedIp, savedSp, savedCurInsts, savedCurFrame
		v.framesIndex, v.err = savedFramesIndex, savedErr
	}()
	if err := v.checkBindings(); err != nil {
		return core.Undefined, err
	}
	return v.Call(cfv, args)
}

// checkBindings checks the value each typed binding's global holds (Bytecode.BindingChecks) and stores it converted
// (`float rate` holds 3.0 for 3) — written back only when the check changed it — or answers the first refusal. The
// compiler reads a typed binding as holding its declared type, so the host's entries into the code — Run and a host
// VM.Call — check it, whatever set it (Compiled.Set checks too); the script's own stores are checked by its code.
func (v *VM) checkBindings() error {
	for slot := 0; slot < v.numBindings && slot < len(v.globals); slot++ {
		if g := v.globals[slot]; core.IsModule(g.Type) {
			return core.HostModuleError("Run", core.ModuleValueName(g))
		}
	}
	for slot, ix := range v.bindChecks {
		if ix < 0 {
			continue
		}
		g := v.globals[slot]
		s, err := v.static.TypeChecks[ix].CheckCharged(v, g)
		if err != nil {
			return err
		}
		if s.Type != g.Type || s.Data != g.Data || s.Ptr != g.Ptr {
			v.globals[slot] = s
		}
	}
	return nil
}

// panicError answers a Go panic p caught by a backstop (Run, hostCall) as a fatal internal error, set in v.err and
// annotated with the trace of the frame chain — still intact, so a trace is available, but building it must not
// itself take the host down if the panic left the VM mid-instruction.
func (v *VM) panicError(p any) (err error) {
	v.err = errs.NewInternalError(fmt.Sprintf("panic: %v", p))
	err = v.err
	func() {
		defer func() { _ = recover() }()
		err = v.formatRuntimeError(v.err)
	}()
	return err
}

// Run starts the execution. It answers nil when the script ends (or is aborted), the *RuntimeError of a failure, and
// the *ExitError of an os.exit.
func (v *VM) Run() (err error) {
	// A Go panic from a builtin, a host hook or a VM invariant must never cross into the host: contain it as a fatal
	// internal error, reported like any other. It bypasses recover() (fatal), so a script cannot mistake a defect in
	// host code for a condition it may handle.
	v.contained = true
	defer func() {
		v.contained = false
		p := recover()
		if p == nil {
			v.dropRoots()
			v.endPending = true // measured if the host asks (Usage)
			return
		}
		v.dropRoots()
		err = v.panicError(p)
		// a panic leaves no record of how far the run reached: everything it may have used is cleared
		clear(v.stack)
		v.sp = 0
		v.dropFrames(1, len(v.frames))
		v.frames[0].defers = nil
		v.frames[0].inFlightErr = core.Undefined
	}()

	// reset VM states
	v.sp = 0
	v.curFrame = &(v.frames[0])
	v.curInsts = v.curFrame.fn.Instructions
	v.framesIndex = 1
	v.ip = -1
	v.frames[0].defers = nil
	v.frames[0].inFlightErr = core.Undefined
	v.frames[0].deferredFor = nil
	v.activeDefers = v.activeDefers[:0]
	v.inits = v.inits[:0]

	// The grant was checked against the bytecode's imports at Reset: a refusal stops the run before any instruction.
	if v.loadErr != nil {
		v.err = v.loadErr
		return v.runError()
	}

	if err := v.checkBindings(); err != nil {
		v.err = err
		return v.runError()
	}

	// A call checks its callee's stack budget on entry; the main function has no caller, so its budget is checked
	// here, before anything is pushed.
	if main := v.curFrame.fn; main.NumLocals+main.MaxStack > len(v.stack) {
		v.err = errs.NewStackOverflowError("operand stack")
		return v.runError()
	}

	v.runUntilSuspend(1)
	v.inits = v.inits[:0] // the body ended: a raise that escaped it ended every initialisation with it

	// An error or an abort stops the body mid-expression, with its operands still pushed. Drop them as a returning
	// frame does — and release the values, which would otherwise stay referenced until the next run — before a root
	// defer pushes its frames from sp. Undefined is the zero Value, so clear leaves the slots undefined.
	if v.err != nil || atomic.LoadInt64(&v.abort) != 0 {
		clear(v.stack[:v.sp])
		v.sp = 0
	}

	// The main function lives in frames[0], which runUntilSuspend never walks, so its defers are run here.
	// An abort or a critical error skips them, exactly as it skips a function frame's defers.
	if atomic.LoadInt64(&v.abort) != 0 || (v.err != nil && errs.IsCritical(v.err)) {
		v.frames[0].defers = nil
		v.frames[0].inFlightErr = core.Undefined
		if v.err == nil {
			v.endChain() // an abort leaves the frames it stopped in, and no trace reads them
			return nil
		}
		return v.runError()
	}

	// the error in flight while root defers run (the body's, or one a defer raised in its place), and its callee trace
	var rootErr core.Value
	var rootCallee *calleeTraceError
	if len(v.frames[0].defers) > 0 {
		if v.err != nil {
			// A recoverable error escaped the body: put it in flight so a root recover() can catch it.
			v.frames[0].inFlightErr = v.makeVMErrorValue(v.err)
			rootErr, rootCallee = v.frames[0].inFlightErr, calleeTraceOf(v.err)
			v.err = nil
		}
		v.runRootDefers(&rootErr, &rootCallee)
	}

	if v.err != nil {
		// Critical error raised by a root defer.
		v.frames[0].inFlightErr = core.Undefined
		return v.runError()
	}
	if v.frames[0].inFlightErr.Type != value.Undefined {
		// Nothing recovered the in-flight error (or a defer raised a new one): it escapes to the host.
		errVal := v.frames[0].inFlightErr
		v.err = keepCalleeTrace(unwrapKavunError(errVal), errVal, rootErr, rootCallee)
		v.frames[0].inFlightErr = core.Undefined
		return v.runError()
	}
	return nil
}

// runRootDefers drains the main frame's deferred calls in LIFO order, carrying frames[0].inFlightErr through them so a
// deferred recover() clears it. A defer that raises replaces the in-flight error, and *from / *ct with it and its
// callee trace; a critical error stops the drain and is left in v.err.
func (v *VM) runRootDefers(from *core.Value, ct **calleeTraceError) {
	f := &v.frames[0]
	for len(f.defers) > 0 {
		d := f.defers[len(f.defers)-1]
		f.defers[len(f.defers)-1] = deferred{} // taken: the queue keeps no reference to it
		f.defers = f.defers[:len(f.defers)-1]
		v.invokeDeferred(0, d)
		if v.err == nil {
			continue
		}
		if errs.IsCritical(v.err) {
			f.defers = nil
			return
		}
		f.inFlightErr = v.makeVMErrorValue(v.err)
		*from, *ct = f.inFlightErr, calleeTraceOf(v.err)
		v.err = nil
	}
}

// runError answers what Run reports for v.err: nothing for an abort, which stops a script without failing it, the
// *ExitError of an os.exit as it is, and the annotated runtime error otherwise. core.ErrAborted from a run that was not aborted is a native function
// misusing the sentinel: it is reported as the fatal internal error it is, never as a silent stop.
func (v *VM) runError() error {
	if ee, ok := errors.AsType[*ExitError](v.err); ok {
		v.err = nil
		v.endChain() // an exit is no error: no trace reads the frames it left
		v.activeDefers = v.activeDefers[:0]
		return ee
	}
	if errors.Is(v.err, errAborted) {
		if atomic.LoadInt64(&v.abort) == 0 {
			v.err = errs.NewInternalError("a native function answered core.ErrAborted, but the run was not aborted (answer it only when vm.Context() is done)")
			return v.formatRuntimeError(v.err)
		}
		v.err = nil
		v.endChain() // the abort is no error: no trace reads the frames it stopped in
		return nil
	}
	return v.formatRuntimeError(v.err)
}

// endChain winds the frame chain back to the main frame once nothing reads it any more (no trace is taken): the
// frames above it are left, and drop their references.
func (v *VM) endChain() {
	v.dropFrames(1, v.framesIndex)
	v.framesIndex = 1
	v.curFrame = &v.frames[0]
}

// readError answers a single read that did not produce a part: the hook's error when it raised one, else the miss
// of a strict read (core.MissError; core.CompoundTargetMissError for the read of a compound assignment's target,
// flags holding bc.ReadCompound) — a soft read answers its miss with undefined and never comes here. Out of line:
// the hit path never reaches it.
//
//go:noinline
func readError(err error, recv core.Value, key core.Value, selector bool, flags uint8) error {
	if err != nil {
		return err
	}
	if flags&bc.ReadCompound != 0 {
		return core.CompoundTargetMissError(recv, key, selector)
	}
	return core.MissError(recv, key, selector)
}

// readKeyList answers x[ks] for a list ks in a single index slot: the multi-read of its keys, every key soft when
// the slot is (x[?ks]). The list is the top of the stack, read in place; the result replaces the receiver and the
// list. Out of line: the single read's hit path never comes here.
//
//go:noinline
func (v *VM) readKeyList(recv core.Value, soft bool) error {
	var mask core.KeyMask
	if soft {
		mask.Bits = 1
	}
	res, err := core.ReadMany(v, recv, v.stack[v.sp-1:v.sp], mask, &v.readScratch)
	if err != nil {
		return err
	}
	v.sp--
	v.stack[v.sp-1] = res
	v.stack[v.sp] = core.Value{}
	return nil
}

// writeKeyList makes x[ks] = v for a list ks in the slot of a plain single write: the multi-write of its keys. The
// list is the top of the stack (value, receiver, list), read in place; the three slots are popped. Out of line: the
// single write's hit path never comes here.
//
//go:noinline
func (v *VM) writeKeyList(recv, val core.Value) error {
	err := core.WriteMany(v, recv, v.stack[v.sp-1:v.sp], val)
	v.sp -= 3
	v.vacate(v.sp, v.sp+3)
	return err
}

// accessIndexN answers the multi-read x[k1, ?k2, …] (or the subset x@(…), bc.KeyGather). Stack: recv, item1 …
// itemN (N = Op1), replaced by the result; the soft mask is in Op3, or in the static pool (bc.KeyMaskStatic).
//
//go:noinline
func (v *VM) accessIndexN(ci bc.Instruction) error {
	base := v.sp - 1 - int(ci.Op1)
	mask := core.KeyMask{Bits: ci.Op3}
	if ci.Op2&bc.KeyMaskStatic != 0 {
		mask = core.KeyMask{Ext: v.static.Bytes[ci.Op3].Elements}
	}
	var res core.Value
	var err error
	if ci.Op2&bc.KeyGather != 0 {
		res, err = core.ReadSubset(v, v.stack[base], v.stack[base+1:v.sp], mask, &v.readScratch)
	} else {
		res, err = core.ReadMany(v, v.stack[base], v.stack[base+1:v.sp], mask, &v.readScratch)
	}
	if err != nil {
		return err
	}
	v.stack[base] = res
	v.vacate(base+1, v.sp)
	v.sp = base + 1
	return nil
}

// accessPropertyN answers the name form x.(a, ?b) — the selector of each name, into an array. The receiver on top is
// replaced by the result; the names are in the static pool.
//
//go:noinline
func (v *VM) accessPropertyN(ci bc.Instruction) error {
	res, err := v.readNames(v.stack[v.sp-1], v.static.Unpacks[ci.Op3])
	if err != nil {
		return err
	}
	v.stack[v.sp-1] = res
	return nil
}

// assignIndexN makes the multi-write x[k1, …, kN] = v. Stack: value, recv, item1 … itemN (N = Op1), all popped.
//
//go:noinline
func (v *VM) assignIndexN(ci bc.Instruction) error {
	base := v.sp - 2 - int(ci.Op1)
	err := core.WriteMany(v, v.stack[base+1], v.stack[base+2:v.sp], v.stack[base])
	v.vacate(base, v.sp)
	v.sp = base
	return err
}

// assignPropertyN makes the multi-write by name x.(a, b) = v. Stack: value, recv, both popped; the names are in the
// static pool.
//
//go:noinline
func (v *VM) assignPropertyN(ci bc.Instruction) error {
	names := v.static.Unpacks[ci.Op3]
	err := v.Charge("multi-write", core.MapWriteCharge(v.stack[v.sp-1], len(names))) // the written entries, as AssignProperty
	if err == nil {
		err = core.WriteNames(v, v.stack[v.sp-1], names, v.stack[v.sp-2])
	}
	v.sp -= 2
	v.vacate(v.sp, v.sp+2)
	return err

}

// unpack makes a destructuring. Stack: the value, replaced by one part per named target (N = Op1), the first on top;
// the targets are in the static pool.
//
//go:noinline
func (v *VM) unpack(in bc.Instruction) error {
	n := int(in.Op1)
	base := v.sp - 1
	var buf [16]core.Value
	parts := buf[:0]
	if n > len(buf) {
		parts = make([]core.Value, 0, n)
	}
	parts = parts[:n]
	if err := core.Unpack(v, v.stack[base], v.static.Unpacks[in.Op3], parts); err != nil {
		if in.Op2&bc.UnpackDeclared != 0 {
			typ := ""
			if i := int(in.Op2 >> 1); i > 0 {
				typ = v.static.Strings[i-1]
			}
			return core.DeclaredUnpackHint(err, typ)
		}
		return err
	}
	for i, p := range parts {
		v.stack[base+n-1-i] = p
	}
	if n == 0 {
		v.stack[base] = core.Value{}
	}
	v.sp = base + n
	return nil
}

// checkType is a store into a typed variable: the value Op1 slots below the top, checked against the static
// TypeChecks entry Op3 and replaced by what the variable holds (converted) — or the refusal. With
// bytecode.CheckElements the value is a typed rest's array, each element checked.
//
//go:noinline
func (v *VM) checkType(ci bc.Instruction) error {
	i := v.sp - 1 - int(ci.Op1)
	tc := &v.static.TypeChecks[ci.Op3]
	var s core.Value
	var err error
	if ci.Op2&bc.CheckElements != 0 {
		s, err = tc.CheckElementsCharged(v, v.stack[i])
	} else {
		s, err = tc.CheckCharged(v, v.stack[i])
	}
	if err != nil {
		return err
	}
	v.stack[i] = s
	return nil
}

// readNames answers the name form x.(a, ?b): an array of the selector reads x.a, x.?b — each exactly the single
// selector (a member read as a bound member, a field as its value), a strict miss raising as x.a does.
func (v *VM) readNames(recv core.Value, names []core.UnpackTarget) (core.Value, error) {
	if err := v.Charge("name list", core.ArrayFootprint(len(names))); err != nil {
		return core.Undefined, err
	}
	vals := make([]core.Value, len(names))
	for i, t := range names {
		r, found, err := recv.AccessProperty(v, member.Lookup(t.Name), t.Name)
		if !found || err != nil {
			if err != nil {
				return core.Undefined, err
			}
			if !t.Soft {
				return core.Undefined, core.NameListMissError(recv, t.Name)
			}
			r = core.Undefined
		}
		vals[i] = r
	}
	return core.NewArrayValue(vals, false), nil
}

// formatRuntimeError classifies a runtime error and annotates it with a stack trace built from the current frame
// chain. Used when an error escapes all defers. See RuntimeError for what the host gets.
func (v *VM) formatRuntimeError(err error) error {
	return v.newRuntimeError(err)
}

func (v *VM) run() {
	for {
		v.ip++
		switch v.curInsts[v.ip].Op {
		case opcodes.AbortCheck:
			if atomic.LoadInt64(&v.abort) != 0 {
				return
			}

		case opcodes.Suspend:
			return

		case opcodes.Return:
			hasResult := v.curInsts[v.ip].Op1 == 1
			var res core.Value // default is core.Undefined
			if hasResult {
				res = v.stack[v.sp-1]
				// Go parity: `return EXPR` in a function with a named result is sugar for
				// `<name> = EXPR; return`. Assigning to the named-result slot lets any deferred
				// function observe (and mutate) the returned value through the named result.
				if v.curFrame.fn.HasNamedResult() && len(v.curFrame.defers) > 0 {
					v.writeNamedResult(v.curFrame, res)
				}
			} else if v.curFrame.fn.HasNamedResult() {
				// Bare return: use the named-result slot if defined.
				res = v.readNamedResult(v.curFrame)
			}
			// Run any deferred calls before popping the frame.
			if len(v.curFrame.defers) > 0 {
				from, ct := v.runFrameDefers(v.framesIndex - 1)
				if v.err != nil {
					// A critical error escaped the deferred subtree.
					return
				}
				if v.curFrame.inFlightErr.Type != value.Undefined {
					// A non-recovered error was raised by a defer. Hand off to the unwinder; clear the local in-flight
					// state since we're about to escape this frame.
					errVal := v.curFrame.inFlightErr
					v.curFrame.inFlightErr = core.Undefined
					v.err = keepCalleeTrace(unwrapKavunError(errVal), errVal, from, ct)
					return
				}
				// Defers may have updated the named-result slot; re-read it (covers both bare return and `return EXPR`
				// since the latter wrote EXPR into the slot above).
				if v.curFrame.fn.HasNamedResult() {
					res = v.readNamedResult(v.curFrame)
				}
			}
			// the callee's locals and operands are left: cleared, and the frame drops its references
			// (each reference field is read first: a store costs more than the test, and most are nil)
			f := v.curFrame
			bp := f.basePointer
			v.vacate(bp, max(v.sp, bp+f.fn.NumLocals))
			f.fn = nil
			if f.freeVars != nil {
				f.freeVars = nil
			}
			if f.defers != nil {
				f.defers = nil
			}
			if f.inFlightErr.Ptr != nil {
				f.inFlightErr = core.Value{}
			}
			if f.deferredFor != nil {
				f.deferredFor = nil
			}
			v.framesIndex--
			v.curFrame = &v.frames[v.framesIndex-1]
			v.curInsts = v.curFrame.fn.Instructions
			v.ip = v.curFrame.ip
			v.sp = bp
			v.stack[bp-1] = res

		case opcodes.Jump:
			v.ip = int(v.curInsts[v.ip].Op3) - 1

		case opcodes.JumpDefined:
			v.sp--
			if v.stack[v.sp].Type != value.Undefined {
				ci := v.curInsts[v.ip]
				if ci.Op2&bc.JumpKeep != 0 {
					v.sp++ // a ?? b: the defined value is the result
				} else {
					v.sp -= int(ci.Op1)
					v.vacate(v.sp, v.sp+int(ci.Op1)+1)
				}
				v.ip = int(ci.Op3) - 1
			} else {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.SpreadResults:
			// return xs...: the array's elements, one per declared result, the last on top
			ci := v.curInsts[v.ip]
			k := int(ci.Op1)
			xs := v.stack[v.sp-1]
			if xs.Type != value.Array {
				if ci.Op2&bc.SpreadCopy != 0 {
					k = 0
				}
				v.err = errs.NewResultSpreadError(v.curFrame.fn.Info.DisplayName(), k, xs.TypeName())
				return
			}
			elems := (*core.Array)(xs.Ptr).Elements
			if ci.Op2&bc.SpreadCopy != 0 {
				// no result declared: a new array of the elements, never xs itself
				if n := core.ArrayFootprint(len(elems)); v.charge(n) {
					if err := v.memoryCheck("return", n); err != nil {
						v.err = err
						return
					}
				}
				v.stack[v.sp-1] = core.NewArrayValue(append(make([]core.Value, 0, len(elems)), elems...), false)
				break
			}
			if len(elems) != k {
				v.err = errs.NewResultCountError(v.curFrame.fn.Info.DisplayName(), k, fmt.Sprintf("array of length %d", len(elems)))
				return
			}
			v.sp--
			v.stack[v.sp] = core.Value{}        // the array's slot: the elements overwrite it, none (k = 0) leaves it
			v.sp += copy(v.stack[v.sp:], elems) // MaxStack counts the k elements

		case opcodes.NoResults:
			v.err = v.noResultsError(v.curInsts[v.ip])
			return

		case opcodes.JumpPassed:
			// the callee slot below the frame holds the passed count when the call omitted an argument (pushOmitted)
			ci := v.curInsts[v.ip]
			if s := v.stack[v.curFrame.basePointer-1]; s.Type != value.Int || int(s.Data) > int(ci.Op2) {
				v.ip = int(ci.Op3) - 1
			}

		case opcodes.JumpFalsy:
			v.sp--
			l := v.stack[v.sp]
			switch l.Type {
			case value.Bool: // fast track for booleans; the bool left in the vacated slot references nothing
				if l.Data == 0 {
					v.ip = int(v.curInsts[v.ip].Op3) - 1
				}
			default:
				v.stack[v.sp] = core.Value{}
				lt, lerr := l.IsTrue()
				if lerr != nil {
					v.err = lerr
					return
				}
				if !lt {
					v.ip = int(v.curInsts[v.ip].Op3) - 1
				}
			}

		case opcodes.AndJump:
			l := v.stack[v.sp-1]
			switch l.Type {
			case value.Bool: // fast track for booleans; a popped bool references nothing
				if l.Data == 0 {
					v.ip = int(v.curInsts[v.ip].Op3) - 1
				} else {
					v.sp--
				}
			default:
				lt, lerr := l.IsTrue()
				if lerr != nil {
					v.err = lerr
					return
				}
				if !lt {
					v.ip = int(v.curInsts[v.ip].Op3) - 1
				} else {
					v.sp--
					v.stack[v.sp] = core.Value{}
				}
			}

		case opcodes.OrJump:
			l := v.stack[v.sp-1]
			switch l.Type {
			case value.Bool: // fast track for booleans; a popped bool references nothing
				if l.Data == 0 {
					v.sp--
				} else {
					v.ip = int(v.curInsts[v.ip].Op3) - 1
				}
			default:
				lt, lerr := l.IsTrue()
				if lerr != nil {
					v.err = lerr
					return
				}
				if !lt {
					v.sp--
					v.stack[v.sp] = core.Value{}
				} else {
					v.ip = int(v.curInsts[v.ip].Op3) - 1
				}
			}

		case opcodes.Pop:
			v.sp--
			if v.stack[v.sp].Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.Unpack:
			if err := v.unpack(v.curInsts[v.ip]); err != nil {
				v.err = err
				return
			}

		case opcodes.Immutable:
			if v.curInsts[v.ip].Op1 == 1 {
				// Deep form (export): flips Immutable on the slot and everything reachable through it in place.
				if err := v.stack[v.sp-1].MarkImmutableDeep(); err != nil {
					v.err = err
					return
				}
			} else {
				val := v.stack[v.sp-1]
				t, err := val.ToImmutable()
				if err != nil {
					v.err = err
					return
				}
				// ToImmutable only flips the immutable flag; the slot keeps ownership of the same underlying ref.
				v.stack[v.sp-1] = t
			}

		case opcodes.UnaryNeg:
			// the result replaces the operand in place; a raise leaves the operand on the stack, for the unwinder to drop
			l := v.stack[v.sp-1]
			switch l.Type {
			case value.Int: // fast track for integers; MinInt64 has no negation and takes the raising slow path
				if int64(l.Data) == math.MinInt64 {
					res, err := l.UnaryOp(v, tokens.Sub)
					if err != nil {
						v.err = err
						return
					}
					v.stack[v.sp-1] = res
					continue
				}
				v.stack[v.sp-1] = core.IntValue(-int64(l.Data))
			case value.Float: // fast track for floats — a stored NaN/Inf must still raise, so only finite values take it
				f := math.Float64frombits(l.Data)
				if math.IsNaN(f) || math.IsInf(f, 0) {
					res, err := l.UnaryOp(v, tokens.Sub)
					if err != nil {
						v.err = err
						return
					}
					v.stack[v.sp-1] = res
					continue
				}
				v.stack[v.sp-1] = core.FloatValue(-f)
			default:
				res, err := l.UnaryOp(v, tokens.Sub)
				if err != nil {
					v.err = core.UnaryOperatorHint(err, l)
					return
				}
				v.stack[v.sp-1] = res
			}

		case opcodes.UnaryPlus:
			l := v.stack[v.sp-1]
			switch l.Type {
			case value.Int, value.Byte: // fast track: the identity, in place
			case value.Float: // fast track for finite floats — a stored NaN/Inf must still raise, as for UnaryNeg
				if f := math.Float64frombits(l.Data); math.IsNaN(f) || math.IsInf(f, 0) {
					res, err := l.UnaryOp(v, tokens.Add)
					if err != nil {
						v.err = err
						return
					}
					v.stack[v.sp-1] = res
				}
			default:
				res, err := l.UnaryOp(v, tokens.Add)
				if err != nil {
					v.err = core.UnaryOperatorHint(err, l)
					return
				}
				v.stack[v.sp-1] = res
			}

		case opcodes.UnaryNot:
			l := v.stack[v.sp-1]
			switch l.Type {
			case value.Bool: // fast track for booleans
				v.stack[v.sp-1] = core.BoolValue(l.Data == 0)
			default:
				lt, lerr := l.IsTrue()
				if lerr != nil {
					v.err = lerr
					return
				}
				v.stack[v.sp-1] = core.BoolValue(!lt)
			}

		case opcodes.UnaryBitNot:
			l := v.stack[v.sp-1]
			switch l.Type {
			case value.Int: // fast track for integer
				v.stack[v.sp-1] = core.IntValue(^int64(l.Data))
			default:
				res, err := l.UnaryOp(v, tokens.Xor)
				if err != nil {
					v.err = core.UnaryOperatorHint(err, l)
					return
				}
				v.stack[v.sp-1] = res
			}

		case opcodes.Equal:
			r := v.stack[v.sp-1]
			l := v.stack[v.sp-2]
			eq, err := core.EqualOperator(v, l, r, tokens.Equal)
			if err != nil {
				v.err = err // the operands stay on the stack, for the unwinder to drop
				return
			}
			v.sp--
			v.stack[v.sp-1] = core.BoolValue(eq)
			if r.Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.NotEqual:
			r := v.stack[v.sp-1]
			l := v.stack[v.sp-2]
			eq, err := core.EqualOperator(v, l, r, tokens.NotEqual)
			if err != nil {
				v.err = err
				return
			}
			v.sp--
			v.stack[v.sp-1] = core.BoolValue(!eq)
			if r.Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.Contains:
			r := v.stack[v.sp-1]
			l := v.stack[v.sp-2]
			found, err := r.Contains(v, l)
			if err != nil {
				v.err = err
				return
			}
			v.sp--
			v.stack[v.sp-1] = core.BoolValue(found)
			if r.Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.Slice:
			high := v.stack[v.sp-1]
			low := v.stack[v.sp-2]
			l := v.stack[v.sp-3]
			res, err := l.Slice(v, low, high, core.SliceSoft(v.curInsts[v.ip].Op1))
			if err != nil {
				v.err = err
				return
			}
			v.sp -= 2
			v.stack[v.sp-1] = res
			v.vacate(v.sp, v.sp+2)

		case opcodes.SliceStep:
			step := v.stack[v.sp-1]
			high := v.stack[v.sp-2]
			low := v.stack[v.sp-3]
			l := v.stack[v.sp-4]
			res, err := l.SliceStep(v, low, high, step, core.SliceSoft(v.curInsts[v.ip].Op1))
			if err != nil {
				v.err = err
				return
			}
			v.sp -= 3
			v.stack[v.sp-1] = res
			v.vacate(v.sp, v.sp+3)

		case opcodes.IterInit:
			l := v.stack[v.sp-1]
			if !l.IsIterable() {
				v.err = errs.NewNotIterableError(l.TypeName())
				return
			}
			it, err := l.Iterator(v)
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp-1] = it

		case opcodes.IterNext:
			it := v.stack[v.sp-1]
			res := core.BoolValue(it.Next())
			v.stack[v.sp-1] = res

		case opcodes.IterKey:
			it := v.stack[v.sp-1]
			val, err := it.Key()
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp-1] = val

		case opcodes.IterValue:
			it := v.stack[v.sp-1]
			val, err := it.Value()
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp-1] = val

		case opcodes.IterElem:
			// the single-variable for-in binding: the container's element — the value
			// everywhere except maps, whose element is the key
			it := v.stack[v.sp-1]
			val, err := it.Elem()
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp-1] = val

		case opcodes.AccessIndex:
			flags := v.curInsts[v.ip].Op1
			n := v.stack[v.sp-1]
			l := v.stack[v.sp-2]
			if n.Type >= value.Array && core.IsKeyList(n) {
				// a list in the slot (x[[i, j]], x[lo..hi], x[?ks]): the multi-read of its keys. The one type test
				// above is all the hit path pays: an int or a string key is below value.Array.
				if flags&bc.ReadKeep != 0 {
					// the read of x[ks] ?= y: the conditional write takes one key, never a list, so the list reads
					// as absent and the write (bc.WriteValueOnTop) raises the receiver's own error for a key of the
					// wrong type
					v.stack[v.sp] = core.Undefined
					v.sp++
					continue
				}
				if err := v.readKeyList(l, flags&bc.ReadSoft != 0); err != nil {
					if flags&bc.ReadCompound != 0 {
						err = core.WithoutHint(err) // the key list's advice ('?') cannot be written in a target
					}
					v.err = err
					return
				}
				continue
			}
			res, found, err := l.AccessIndex(n)
			if !found || err != nil {
				if err != nil || flags&bc.ReadSoft == 0 {
					v.err = readError(err, l, n, false, flags)
					return
				}
				res = core.Undefined // the soft slot: a miss answers undefined
			}
			if flags&bc.ReadKeep != 0 {
				v.stack[v.sp] = res
				v.sp++
				continue
			}
			v.sp--
			v.stack[v.sp-1] = res
			if n.Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.AccessProperty:
			ci := v.curInsts[v.ip]
			recv := v.stack[v.sp-1]
			res, found, err := recv.AccessProperty(v, member.ID(ci.Op2), v.static.Strings[ci.Op3])
			if !found || err != nil {
				if err != nil || ci.Op1&bc.ReadSoft == 0 {
					v.err = readError(err, recv, core.NewStringValue(v.static.Strings[ci.Op3]), true, ci.Op1)
					return
				}
				res = core.Undefined // the soft slot: a miss answers undefined
			}
			if ci.Op1&bc.ReadKeep != 0 {
				v.stack[v.sp] = res
				v.sp++
			} else {
				v.stack[v.sp-1] = res
			}

		case opcodes.AccessIndexN:
			if err := v.accessIndexN(v.curInsts[v.ip]); err != nil {
				v.err = err
				return
			}

		case opcodes.AccessPropertyN:
			if err := v.accessPropertyN(v.curInsts[v.ip]); err != nil {
				v.err = err
				return
			}

		case opcodes.AssignIndex:
			flags := v.curInsts[v.ip].Op1
			key := v.stack[v.sp-1]
			recv := v.stack[v.sp-2]
			val := v.stack[v.sp-3]
			if key.Type >= value.Array && flags == 0 && core.IsKeyList(key) {
				// a list in the slot of a plain write (x[[i, j]] = v, x[lo..hi] = v): the multi-write of its keys.
				// The one type test above is all the hit path pays: an int or a string key is below value.Array.
				if err := v.writeKeyList(recv, val); err != nil {
					v.err = err
					return
				}
				continue
			}
			if flags&bc.WriteValueOnTop != 0 {
				recv, key, val = val, recv, key
			}
			// a written entry may be a new one (every growth of held data feeds the trigger): an overwrite is
			// overcharged, which a trigger allows; a map's write charges the step of its layout where one is due
			// (core.MapGrowth)
			n := core.MapEntrySize
			if recv.Type == value.Dict || recv.Type == value.Record {
				n = core.MapWriteCharge(recv, 1)
			}
			if v.charge(n) {
				if err := v.memoryCheck("index write", n); err != nil {
					v.err = err
					return
				}
			}
			v.sp -= 3
			v.vacate(v.sp, v.sp+3)
			if err := recv.AssignIndex(key, val); err != nil {
				v.err = err
				return
			}

		case opcodes.AssignIndexN:
			if err := v.assignIndexN(v.curInsts[v.ip]); err != nil {
				v.err = err
				return
			}

		case opcodes.AssignPropertyN:
			if err := v.assignPropertyN(v.curInsts[v.ip]); err != nil {
				v.err = err
				return
			}

		case opcodes.AssignProperty:
			ci := v.curInsts[v.ip]
			recv := v.stack[v.sp-1]
			val := v.stack[v.sp-2]
			if ci.Op1&bc.WriteValueOnTop != 0 {
				recv, val = val, recv
			}
			n := core.MapEntrySize
			if recv.Type == value.Record || recv.Type == value.Dict {
				n = core.MapWriteCharge(recv, 1) // the step of its layout where one is due (core.MapGrowth)
			}
			if v.charge(n) {
				if err := v.memoryCheck("selector write", n); err != nil {
					v.err = err
					return
				}
			}
			v.sp -= 2
			v.vacate(v.sp, v.sp+2)
			if err := recv.AssignProperty(v, member.ID(ci.Op2), v.static.Strings[ci.Op3], val); err != nil {
				v.err = err
				return
			}

		case opcodes.BinaryOp:
			r := v.stack[v.sp-1]
			l := v.stack[v.sp-2]
			tok := token.Token(v.curInsts[v.ip].Op1)
			if l.Type == value.Int && r.Type == value.Int {
				li := int64(l.Data)
				ri := int64(r.Data)
				switch tok {
				// the checked forms: an overflowing pair falls through to the slow
				// path, which raises int overflow (int wraps nowhere in the language)
				// the fast paths leave the right operand, an int, in the vacated slot: it references nothing
				case tokens.Add:
					if s, ok := core.IntAddChecked(li, ri); ok {
						v.stack[v.sp-2] = core.IntValue(s)
						v.sp--
						continue
					}
				case tokens.Sub:
					if s, ok := core.IntSubChecked(li, ri); ok {
						v.stack[v.sp-2] = core.IntValue(s)
						v.sp--
						continue
					}
				case tokens.Mul:
					if s, ok := core.IntMulChecked(li, ri); ok {
						v.stack[v.sp-2] = core.IntValue(s)
						v.sp--
						continue
					}
				case tokens.Quo:
					if ri == 0 {
						v.err = errs.NewDivisionByZeroError() // the operands stay on the stack, for the unwinder to drop
						return
					}
					if ri == -1 && li == math.MinInt64 {
						break // overflow: the slow path raises
					}
					v.stack[v.sp-2] = core.IntValue(li / ri)
					v.sp--
					continue
				case tokens.Rem:
					if ri == 0 {
						v.err = errs.NewDivisionByZeroError()
						return
					}
					v.stack[v.sp-2] = core.IntValue(li % ri)
					v.sp--
					continue
				case tokens.Less:
					v.stack[v.sp-2] = core.BoolValue(li < ri)
					v.sp--
					continue
				case tokens.Greater:
					v.stack[v.sp-2] = core.BoolValue(li > ri)
					v.sp--
					continue
				case tokens.LessEq:
					v.stack[v.sp-2] = core.BoolValue(li <= ri)
					v.sp--
					continue
				case tokens.GreaterEq:
					v.stack[v.sp-2] = core.BoolValue(li >= ri)
					v.sp--
					continue
				}
			}
			res, err := l.BinaryOp(v, tok, r)
			if err != nil {
				v.err = core.OperatorHint(err, tok, l, r) // the operands stay on the stack, for the unwinder to drop
				return
			}
			v.stack[v.sp-2] = res
			v.sp--
			if r.Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.CallFunction:
			numArgs := int(v.curInsts[v.ip].Op2)
			val := v.stack[v.sp-1-numArgs]
			if val.Type != value.CompiledFunction && val.Type != value.BuiltinFunction && val.Type != value.BuiltinClosure && !val.IsCallable() {
				v.err = core.NotCallableError(val)
				return
			}

			// A spread argument is never expanded on the operand stack: its elements are data, and the stack is not a
			// data-sized resource. They reach the callee as a fresh argument slice, or — for a compiled function — as
			// at most its parameter count of pushed values plus its variadic array.
			var spread []core.Value
			hasSpread := v.curInsts[v.ip].Op1 == 1
			if hasSpread {
				if spread = v.popSpread(); v.err != nil {
					return
				}
				numArgs--
			}

			switch val.Type {
			case value.CompiledFunction: // special case for compiled functions
				if atomic.LoadInt64(&v.abort) != 0 {
					return
				}
				callee := (*core.CompiledFunction)(val.Ptr)
				total := numArgs + len(spread)
				if callee.VarArgs && total >= callee.NumParameters-1 {
					// roll up the variadic tail — the literal arguments past the fixed parameters, then the spread
					// elements past them — into an array
					realArgs := callee.NumParameters - 1
					fill := max(realArgs-numArgs, 0) // spread elements that go to fixed parameters
					if v.sp+fill+1 > len(v.stack) {
						v.err = errs.NewStackOverflowError("operand stack")
						return
					}
					if n := core.ArrayFootprint(total - realArgs); v.charge(n) {
						if err := v.memoryCheck("rest", n); err != nil {
							v.err = err
							return
						}
					}
					spStart := v.sp - max(numArgs-realArgs, 0)
					args := make([]core.Value, total-realArgs)
					n := copy(args, v.stack[spStart:v.sp])
					copy(args[n:], spread[fill:])
					oldSp := v.sp
					v.sp = spStart + copy(v.stack[spStart:], spread[:fill])
					v.stack[v.sp] = core.NewArrayValue(args, true)
					v.sp++
					if oldSp > v.sp {
						v.vacate(v.sp, oldSp) // the literal arguments now in the rest array
					}
					numArgs = callee.NumParameters
				} else if total == callee.NumParameters {
					if v.sp+len(spread) > len(v.stack) {
						v.err = errs.NewStackOverflowError("operand stack")
						return
					}
					v.sp += copy(v.stack[v.sp:], spread)
					numArgs = total
				} else {
					if !v.callOmitting(callee, numArgs, spread, total) {
						return
					}
					numArgs = callee.NumParameters
				}
				if callee.ParamChecks != nil {
					// typed parameters: the arguments are checked here, so a refusal is the call's
					if err := v.checkArgs(callee, v.sp-numArgs, total); err != nil {
						v.err = err
						return
					}
				}

				// test if it's tail-call
				// Note: tail-call optimization is unsafe when the current frame has registered defers, because reusing
				// the frame would skip running them. Skip the optimization in that case so Return can run the defers
				// as usual.
				if callee == v.curFrame.fn && len(v.curFrame.defers) == 0 { // recursion
					nextOp := v.curInsts[v.ip+1].Op
					if nextOp == opcodes.Return || (nextOp == opcodes.Pop && v.curInsts[v.ip+2].Op == opcodes.Return) {
						// Move new args into the first numArgs local slots (ownership transfer).
						for p := 0; p < numArgs; p++ {
							v.stack[v.curFrame.basePointer+p] = v.stack[v.sp-numArgs+p]
						}
						if callee.NumOptional != 0 {
							// the passed count the new call's slot holds, or the callee (all passed): see pushOmitted
							v.stack[v.curFrame.basePointer-1] = v.stack[v.sp-numArgs-1]
						}
						v.sp -= numArgs + 1
						v.vacate(v.sp, v.sp+numArgs+1)
						// a new call: its other locals start undefined, the named results among them (the prologue
						// sets those with a value), as a call's do (initFrameLocals)
						v.vacate(v.curFrame.basePointer+numArgs, v.curFrame.basePointer+callee.NumLocals)
						v.ip = -1 // reset IP to beginning of the frame
						continue
					}
				}
				if v.framesIndex >= len(v.frames) {
					v.err = errs.NewStackOverflowError("call frames")
					return
				}
				if v.sp-numArgs+callee.NumLocals+callee.MaxStack > len(v.stack) {
					v.err = errs.NewStackOverflowError("operand stack")
					return
				}

				// update call frame
				v.curFrame.ip = v.ip // store current ip before call
				v.curFrame = &v.frames[v.framesIndex]
				v.curFrame.fn = callee
				v.curFrame.freeVars = callee.Free
				v.curFrame.basePointer = v.sp - numArgs
				v.curFrame.defers = nil
				v.curFrame.inFlightErr = core.Undefined
				v.curFrame.deferredFor = nil
				v.curInsts = callee.Instructions
				v.ip = -1
				v.framesIndex++
				v.initFrameLocals(v.curFrame, numArgs) // the named results start undefined
				v.sp = v.sp - numArgs + callee.NumLocals

			case value.BuiltinFunction: // fast track for built-in functions
				fn := core.BuiltinFunctions[val.Data]
				var res core.Value
				var err error
				if hasSpread && numArgs+len(spread) == 1 && isFreeMinMax(fn) {
					// a call that spreads compares values: one value is the answer, never read as a sequence — the
					// one literal argument on the stack, or the spread's one element
					if numArgs == 1 {
						res = v.stack[v.sp-1]
					} else {
						res = spread[0]
					}
				} else {
					res, err = fn.Call(v, v.callArgs(numArgs, spread, hasSpread))
				}
				if err != nil {
					if hasSpread && numArgs+len(spread) == 0 && isFreeMinMax(fn) {
						err = core.SpreadEmptyHint(err, fn.Name) // the spread left no argument: advise the member form
					}
					v.err = err // the callee and its arguments stay on the stack, for the unwinder to drop
					return
				}
				v.sp -= numArgs
				v.stack[v.sp-1] = res
				v.vacate(v.sp, v.sp+numArgs)

			case value.BuiltinClosure: // fast track for built-in closure
				res, err := (*core.BuiltinClosure)(val.Ptr).Call(v, v.callArgs(numArgs, spread, hasSpread))
				if err != nil {
					v.err = err
					return
				}
				v.sp -= numArgs
				v.stack[v.sp-1] = res
				v.vacate(v.sp, v.sp+numArgs)

			default:
				res, err := val.Call(v, v.callArgs(numArgs, spread, hasSpread))
				if err != nil {
					v.err = err
					return
				}
				v.sp -= numArgs
				v.stack[v.sp-1] = res
				v.vacate(v.sp, v.sp+numArgs)
			}

		case opcodes.CallMember:
			ci := v.curInsts[v.ip]
			numArgs := int(ci.Op1)
			receiver := v.stack[v.sp-1-numArgs]
			res, err := receiver.CallMember(v, member.ID(ci.Op2), v.static.Strings[ci.Op3], v.stack[v.sp-numArgs:v.sp])
			if err != nil {
				v.err = err // the receiver and the arguments stay on the stack, for the unwinder to drop
				return
			}
			v.sp -= numArgs
			v.stack[v.sp-1] = res
			v.vacate(v.sp, v.sp+numArgs)

		case opcodes.CallMemberSpread:
			ci := v.curInsts[v.ip]
			numArgs := int(ci.Op1) - 1
			spread := v.popSpread() // never expanded on the operand stack (see CallFunction)
			if v.err != nil {
				return
			}
			receiver := v.stack[v.sp-1-numArgs]
			res, err := receiver.CallMember(v, member.ID(ci.Op2), v.static.Strings[ci.Op3], v.callArgs(numArgs, spread, true))
			if err != nil {
				v.err = err
				return
			}
			v.sp -= numArgs
			v.stack[v.sp-1] = res
			v.vacate(v.sp, v.sp+numArgs)

		case opcodes.Defer:
			numArgs := int(v.curInsts[v.ip].Op2)
			// Stack layout: [..., callee, arg1, ..., argN]
			argsStart := v.sp - numArgs
			calleeIdx := argsStart - 1
			callee := v.stack[calleeIdx]
			// a defer in a loop grows the frame's queue: each entry is held until the function returns (charged)
			if n := deferredSize + int64(numArgs)*core.ValueSize; v.charge(n) {
				if err := v.memoryCheck("defer", n); err != nil {
					v.err = err
					return
				}
			}
			// Copy args out of the operand stack into a fresh slice so later stack operations cannot mutate them.
			var capturedArgs []core.Value
			if numArgs > 0 {
				capturedArgs = make([]core.Value, numArgs)
				copy(capturedArgs, v.stack[argsStart:v.sp])
			}
			v.curFrame.defers = append(v.curFrame.defers, deferred{fn: callee, args: capturedArgs, ip: v.ip})
			v.vacate(calleeIdx, v.sp)
			v.sp = calleeIdx

		case opcodes.DeferMember:
			ci := v.curInsts[v.ip]
			numArgs := int(ci.Op1)
			argsStart := v.sp - numArgs
			recvIdx := argsStart - 1
			recv := v.stack[recvIdx]
			if n := deferredSize + int64(numArgs)*core.ValueSize; v.charge(n) {
				if err := v.memoryCheck("defer", n); err != nil {
					v.err = err
					return
				}
			}
			var capturedArgs []core.Value
			if numArgs > 0 {
				capturedArgs = make([]core.Value, numArgs)
				copy(capturedArgs, v.stack[argsStart:v.sp])
			}
			v.curFrame.defers = append(v.curFrame.defers, deferred{fn: recv, args: capturedArgs, id: member.ID(ci.Op2), name: v.static.Strings[ci.Op3], ip: v.ip})
			v.vacate(recvIdx, v.sp)
			v.sp = recvIdx

		case opcodes.FormatRuntimeSpec:
			specVal := v.stack[v.sp-1]
			val := v.stack[v.sp-2]
			v.sp -= 2
			v.vacate(v.sp, v.sp+2)
			if specVal.Type != value.String {
				v.err = errs.NewInvalidArgumentTypeError("f-string", "spec", "string", specVal.TypeName())
				return
			}
			specText := *(*string)(specVal.Ptr)
			parsed, err := fspec.Parse(specText)
			if err != nil {
				v.err = errs.FromFormatSpecError(fmt.Sprintf("f-string %q", specText), err)
				return
			}
			if err := core.ChargeFormat(v, "f-string", val, parsed); err != nil { // before the render is built
				v.err = err
				return
			}
			s, err := val.Format(parsed)
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = core.NewStringValue(s)
			v.sp++

		case opcodes.FormatStaticSpec:
			fs := v.static.FormatSpecs[v.curInsts[v.ip].Op3]
			val := v.stack[v.sp-1]
			err := core.ChargeFormat(v, "f-string", val, fs.Spec) // before the render is built
			var s string
			if err == nil {
				s, err = val.Format(fs.Spec)
			}
			if err != nil {
				v.err = err // the value stays on the stack, for the unwinder to drop
				return
			}
			v.stack[v.sp-1] = core.NewStringValue(s)

		case opcodes.ImportBuiltinModule:
			// registered and granted: Reset checked every module the bytecode imports (Bytecode.Imports)
			v.stack[v.sp] = core.ModuleByType(uint8(v.curInsts[v.ip].Op3)).Value()
			v.sp++

		case opcodes.DefineLocal:
			v.sp--
			sp := v.curFrame.basePointer + int(v.curInsts[v.ip].Op3)
			val := v.stack[v.sp] // move value from stack (sp is decremented)
			v.stack[sp] = val
			if val.Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.StoreLocal:
			sp := v.curFrame.basePointer + int(v.curInsts[v.ip].Op3)
			// update pointee of v.stack[sp] instead of replacing the pointer itself.
			// this is needed because there can be free variables referencing the same local variables.
			v.sp--
			val := v.stack[v.sp] // move value from stack to local slot (sp is decremented)
			if val.Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}
			if v.stack[sp].Type == value.ValuePtr {
				// if target slot is a free variable, update the pointee value so all referencing free variables can observe the change
				*(*core.Value)(v.stack[sp].Ptr) = val
			} else {
				v.stack[sp] = val // move val from local slot to stack
			}

		case opcodes.StoreFree:
			fv := v.curFrame.freeVars[v.curInsts[v.ip].Op3]
			if fv.Frozen { // a source module's variable, frozen when its initialisation ended: the store path's one flag branch
				v.err = v.frozenVarError(v.curInsts[v.ip])
				return
			}
			fv.Value = v.stack[v.sp-1] // move value from stack to free variable (sp is decremented)
			v.sp--
			if fv.Value.Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.StoreGlobal:
			v.sp--
			val := v.stack[v.sp] // move value from stack to global (sp is decremented)
			v.globals[v.curInsts[v.ip].Op3] = val
			if val.Ptr != nil {
				v.stack[v.sp] = core.Value{}
			}

		case opcodes.MakeClosure:
			numFree := int(v.curInsts[v.ip].Op2)
			if n := core.ClosureFootprint(numFree); v.charge(n) {
				if err := v.memoryCheck("closure", n); err != nil {
					v.err = err
					return
				}
			}
			free := make([]*core.FreeVar, numFree)
			for i := 0; i < numFree; i++ {
				// Compiler guarantees each free-var operand is a ValuePtr pushed by LoadLocalPtr/LoadFreePtr, which point
				// at a FreeVar's Value, its first field.
				ptr := v.stack[v.sp-numFree+i]
				free[i] = (*core.FreeVar)(ptr.Ptr)
			}
			if numFree > 1 {
				v.vacate(v.sp-numFree+1, v.sp)
			}
			v.sp -= numFree
			// the closure shares its literal's proto: nothing static is copied
			v.stack[v.sp] = core.NewCompiledFunctionValue(v.static.CompiledFunctions[v.curInsts[v.ip].Op3].FunctionProto, free)
			v.sp++

		case opcodes.MakeArray:
			n := int(v.curInsts[v.ip].Op3)
			if n := core.ArrayFootprint(n); v.charge(n) {
				if err := v.memoryCheck("array", n); err != nil {
					v.err = err
					return
				}
			}
			elements := make([]core.Value, 0, n)
			for i := v.sp - n; i < v.sp; i++ {
				elements = append(elements, v.stack[i])
			}
			if n > 1 {
				v.vacate(v.sp-n+1, v.sp)
			}
			v.sp -= n
			v.stack[v.sp] = core.NewArrayValue(elements, false)
			v.sp++

		case opcodes.MakeRecord:
			n := int(v.curInsts[v.ip].Op3)
			// keys: static strings, shared
			if n := core.MapFootprint(n/2, 0); v.charge(n) {
				if err := v.memoryCheck("record", n); err != nil {
					v.err = err
					return
				}
			}
			kv := make(map[string]core.Value, n)
			for i := v.sp - n; i < v.sp; i += 2 {
				l := v.stack[i]
				e := v.stack[i+1]
				switch l.Type {
				case value.String: // fast track for strings
					kv[*(*string)(l.Ptr)] = e
				default:
					key, ok := l.AsString()
					if !ok {
						v.err = errs.NewInvalidArgumentTypeError("record", "key", "string", v.stack[i].TypeName())
						return
					}
					kv[key] = e
				}
			}
			if n > 1 {
				v.vacate(v.sp-n+1, v.sp)
			}
			v.sp -= n
			v.stack[v.sp] = core.NewRecordValue(kv, false)
			v.sp++

		case opcodes.PushUndefined:
			v.stack[v.sp] = core.Undefined
			v.sp++

		case opcodes.PushBool:
			v.stack[v.sp] = core.Value{Type: value.Bool, Immutable: true, Data: uint64(v.curInsts[v.ip].Op1)}
			v.sp++

		case opcodes.PushByte:
			v.stack[v.sp] = core.Value{Type: value.Byte, Immutable: true, Data: uint64(v.curInsts[v.ip].Op1)}
			v.sp++

		case opcodes.PushRune:
			v.stack[v.sp] = core.Value{Type: value.Rune, Immutable: true, Data: uint64(v.curInsts[v.ip].Op3)}
			v.sp++

		case opcodes.PushInt:
			v.stack[v.sp] = core.Value{Type: value.Int, Immutable: true, Data: uint64(int64(int32(v.curInsts[v.ip].Op3)))}
			v.sp++

		case opcodes.LoadLocal:
			e := v.stack[v.curFrame.basePointer+int(v.curInsts[v.ip].Op3)]
			if e.Type == value.ValuePtr {
				e = *(*core.Value)(e.Ptr)
			}
			v.stack[v.sp] = e // copy local value to stack
			v.sp++

		case opcodes.LoadLocalPtr:
			sp := v.curFrame.basePointer + int(v.curInsts[v.ip].Op3)
			var freeVar *core.Value
			if v.stack[sp].Type == value.ValuePtr {
				freeVar = (*core.Value)(v.stack[sp].Ptr)
			} else {
				// the captured variable's cell, made once
				if n := core.FreeVarSize; v.charge(n) {
					if err := v.memoryCheck("closure", n); err != nil {
						v.err = err
						return
					}
				}
				freeVar = &core.NewFreeVar(v.stack[sp]).Value // every ValuePtr points into a FreeVar (MakeClosure)
				v.stack[sp] = core.NewValuePtrValue(freeVar)
			}
			v.stack[v.sp] = core.NewValuePtrValue(freeVar)
			v.sp++

		case opcodes.LoadFree:
			v.stack[v.sp] = v.curFrame.freeVars[v.curInsts[v.ip].Op3].Value
			v.sp++

		case opcodes.LoadFreePtr:
			v.stack[v.sp] = core.NewValuePtrValue(&v.curFrame.freeVars[v.curInsts[v.ip].Op3].Value)
			v.sp++

		case opcodes.LoadBuiltinFunction:
			v.stack[v.sp] = core.BuiltinFunctionValue(uint64(v.curInsts[v.ip].Op3))
			v.sp++

		case opcodes.LoadGlobal:
			v.stack[v.sp] = v.globals[v.curInsts[v.ip].Op3]
			v.sp++

		case opcodes.LoadStaticDecimal:
			v.stack[v.sp] = core.NewStaticDecimalValue(&v.static.Decimals[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticString:
			v.stack[v.sp] = core.NewStaticStringValueCounted(&v.static.Strings[v.curInsts[v.ip].Op3], v.static.StringLens[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticRunes:
			v.stack[v.sp] = core.NewStaticRunesValue(&v.static.Runes[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticBytes:
			v.stack[v.sp] = core.NewStaticBytesValue(&v.static.Bytes[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticTime:
			v.stack[v.sp] = core.NewStaticTimeValue(&v.static.Times[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticFormatSpec:
			v.stack[v.sp] = core.NewStaticFormatSpecValue(&v.static.FormatSpecs[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticRange:
			v.stack[v.sp] = core.NewStaticIntRangeValue(&v.static.Ranges[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticCompiledFunction:
			v.stack[v.sp] = core.NewStaticCompiledFunctionValue(&v.static.CompiledFunctions[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticPrimitive:
			v.stack[v.sp] = v.static.Primitives[v.curInsts[v.ip].Op3].Value()
			v.sp++

		case opcodes.LoadStaticUUID:
			v.stack[v.sp] = core.NewStaticUUIDValue(&v.static.UUIDs[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticRegex:
			v.stack[v.sp] = core.NewStaticRegexValue(v.static.Regexes[v.curInsts[v.ip].Op3])
			v.sp++

		case opcodes.LoadStaticEnum:
			e := v.static.Enums[v.curInsts[v.ip].Op3]
			if v.curInsts[v.ip].Op1&bc.EnumType != 0 {
				v.stack[v.sp] = e.TypeValue()
			} else {
				v.stack[v.sp] = e.Element(int(v.curInsts[v.ip].Op2))
			}
			v.sp++

		case opcodes.EnumConvert:
			res, err := v.static.Enums[v.curInsts[v.ip].Op3].Convert(v.stack[v.sp-1])
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp-1] = res

		case opcodes.CheckResult:
			if err := v.checkResult(v.curInsts[v.ip]); err != nil {
				v.err = err
				return
			}

		case opcodes.CheckType:
			if err := v.checkType(v.curInsts[v.ip]); err != nil {
				v.err = err
				return
			}

		case opcodes.TypeTest:
			v.stack[v.sp-1] = core.BoolValue(v.static.TypeChecks[v.curInsts[v.ip].Op3].Set.Holds(v.stack[v.sp-1]))

		case opcodes.MakeModule:
			v.stack[v.sp-1] = core.NewSourceModuleValue(v.static.Strings[v.curInsts[v.ip].Op3], v.stack[v.sp-1])

		case opcodes.ImportModule:
			if slot := int(v.curInsts[v.ip].Op2); slot < len(v.modules) && v.modules[slot].Type != value.Undefined {
				v.stack[v.sp] = v.modules[slot] // initialised in this run: the same module, its body not run again
				v.ip += 2                       // past the body's CallFunction and StoreModule
			} else {
				body := &v.static.CompiledFunctions[v.curInsts[v.ip].Op3]
				v.stack[v.sp] = core.NewStaticCompiledFunctionValue(body)
				v.inits = append(v.inits, initEntry{frame: v.framesIndex, name: body.Info.Name}) // the frame the call pushes
			}
			v.sp++

		case opcodes.StoreModule:
			slot := int(v.curInsts[v.ip].Op2)
			if slot >= len(v.modules) {
				v.modules = append(v.modules, make([]core.Value, slot+1-len(v.modules))...)
			}
			if err := core.FreezeModule(v.stack[v.sp-1]); err != nil {
				v.err = err
				return
			}
			v.modules[slot] = v.stack[v.sp-1]
			if len(v.inits) > 0 {
				v.inits = v.inits[:len(v.inits)-1]
			}

		default:
			v.err = errs.NewInternalError(fmt.Sprintf("unknown opcode: %d", v.curInsts[v.ip]))
			return
		}
	}
}
