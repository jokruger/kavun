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
)

// errAborted is what a callback answers when the VM is aborted (Abort, a RunContext deadline) before or while it
// runs — core.ErrAborted, the same sentinel a blocking native answers. It is not an *errs.Error, so errs.IsCritical
// reads it as fatal: it bypasses every recover(), every member propagates it unchanged, and Run answers it as the
// abort it is — no error.
var errAborted = core.ErrAborted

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
	freeVars []*core.Value          // captured free variables for closures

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
	frames      []frame      // call frame stack
	stack       []core.Value // operand stack
	framesIndex int          // number of active frames; updated on calls, returns, and synthetic callback frames

	// Cold diagnostic state: only used when execution aborts or a stack trace is formatted.
	fileSet      *ast.SourceFileSet // source positions for runtime stack traces
	err          error              // last runtime error captured by run()
	activeDefers []activeDefer      // the deferred calls being run, innermost last (invokeDeferred)

	// Host configuration, kept across Reset (vm/host.go)
	grant     [4]uint64 // granted module type ids, when grantMode is grantNamed
	grantMode uint8
	granted   *Bytecode // the bytecode whose imports were last checked against the grant (Reset); nil: none
	loadErr   error     // that check's refusal, answered by Run before the first instruction
	stdin     *bufio.Reader
	stdout    io.Writer

	// concurrent state
	abort  int64      // flag for aborting execution
	runMu  sync.Mutex // guards runCtx/cancel: Abort may come from another goroutine
	runCtx context.Context
	cancel context.CancelFunc
}

// NewVM creates a VM.
func NewVM(maxFrames int, maxStack int) *VM {
	if maxFrames <= 0 {
		maxFrames = DefaultMaxFrames
	}

	if maxStack <= 0 {
		maxStack = DefaultStackSize
	}

	v := &VM{
		frames: make([]frame, maxFrames),
		stack:  make([]core.Value, maxStack),
		stdin:  defaultStdin,
		stdout: os.Stdout,
	}
	v.runCtx, v.cancel = context.WithCancel(context.Background())
	return v
}

// Reset resets the VM state to run new main function.
func (v *VM) Reset(bytecode *Bytecode, globals []core.Value) {
	if globals == nil {
		globals = make([]core.Value, GlobalsSize)
	}

	v.ip = -1
	v.sp = 0
	v.newRun()
	v.static = &bytecode.Static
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

	if bytecode != v.granted {
		v.loadErr = v.checkImports(bytecode)
		v.granted = bytecode
	}
}

// Clear drops the VM's Go references to bytecode, globals, and per-frame state so the Go garbage collector can reclaim
// them. Clear is optional and only useful when the same VM is reused for multiple runs and you want to break Go
// references between runs to reduce live-heap pressure.
func (v *VM) Clear() {
	v.static = nil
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

// releaseFrameLocals releases every local slot of f and clears it to Undefined.
func (v *VM) releaseFrameLocals(f *frame) {
	start := f.basePointer
	end := f.basePointer + f.fn.NumLocals
	for i := start; i < end; i++ {
		v.stack[i] = core.Undefined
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

// Call calls a compiled function with the given arguments and returns the result.
func (v *VM) Call(cfv core.Value, args []core.Value) (core.Value, error) {
	if cfv.Type != value.CompiledFunction {
		return core.Undefined, errs.NewInvalidArgumentTypeError("call", "function", "compiled function", cfv.TypeName())
	}
	fn := (*core.CompiledFunction)(cfv.Ptr)

	// a callback member calls back once per element: polling here is what lets an abort stop it between elements
	if atomic.LoadInt64(&v.abort) != 0 {
		return core.Undefined, errAborted
	}

	// Check argument count and roll up variadic args if needed
	numArgs := len(args)
	if fn.VarArgs {
		if numArgs < int(fn.NumParameters)-1 {
			return core.Undefined, fn.ArgCountError(numArgs)
		}
		realArgs := int(fn.NumParameters) - 1
		varArgs := numArgs - realArgs
		if varArgs >= 0 {
			// the rest array is a value the callee keeps, so it gets its own elements: args is the caller's
			// buffer (a callback member reuses one for every element)
			newArgs := make([]core.Value, realArgs+1)
			copy(newArgs, args[:realArgs])
			newArgs[realArgs] = core.NewArrayValue(slices.Clone(args[realArgs:]), true)
			args = newArgs
			numArgs = realArgs + 1
		}
	} else if numArgs != int(fn.NumParameters) {
		return core.Undefined, fn.ArgCountError(numArgs)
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

	if v.curFrame != nil { // nil only for a host call before any Reset
		v.curFrame.ip = v.ip // a trace taken inside the callee reads the caller's line from its frame
	}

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

	// Push arguments onto stack.
	for _, arg := range args {
		v.stack[v.sp] = arg
		v.sp++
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
	v.initFrameLocals(v.curFrame, numArgs)
	v.sp = v.sp - numArgs + fn.NumLocals
	if fn.HasNamedResult() {
		v.stack[v.curFrame.basePointer+fn.NamedResultSlot()] = core.Undefined
	}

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
	} else if !errors.Is(v.err, errAborted) {
		// the callee's frames are still above the trampoline: take the trace before the restore drops them
		v.err = v.withCalleeTrace(v.err)
	}

	// Restore VM state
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

// Run starts the execution.
func (v *VM) Run() (err error) {
	// A Go panic from a builtin, a host hook or a VM invariant must never cross into the host: contain it as a fatal
	// internal error, reported like any other. It bypasses recover() (fatal), so a script cannot mistake a defect in
	// host code for a condition it may handle.
	defer func() {
		p := recover()
		if p == nil {
			return
		}
		v.err = errs.NewInternalError(fmt.Sprintf("panic: %v", p))
		err = v.err
		// The frame chain is still intact, so a stack trace is available — but building it must not itself take the
		// host down if the panic left the VM mid-instruction.
		func() {
			defer func() { _ = recover() }()
			err = v.formatRuntimeError(v.err)
		}()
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

	// The grant was checked against the bytecode's imports at Reset: a refusal stops the run before any instruction.
	if v.loadErr != nil {
		v.err = v.loadErr
		return v.runError()
	}

	// A call checks its callee's stack budget on entry; the main function has no caller, so its budget is checked
	// here, before anything is pushed.
	if main := v.curFrame.fn; main.NumLocals+main.MaxStack > len(v.stack) {
		v.err = errs.NewStackOverflowError("operand stack")
		return v.runError()
	}

	v.runUntilSuspend(1)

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

// runError answers what Run reports for v.err: nothing for an abort, which stops a script without failing it,
// and the annotated runtime error otherwise. core.ErrAborted from a run that was not aborted is a native function
// misusing the sentinel: it is reported as the fatal internal error it is, never as a silent stop.
func (v *VM) runError() error {
	if errors.Is(v.err, errAborted) {
		if atomic.LoadInt64(&v.abort) == 0 {
			v.err = errs.NewInternalError("a native function answered core.ErrAborted, but the run was not aborted (answer it only when vm.Context() is done)")
			return v.formatRuntimeError(v.err)
		}
		v.err = nil
		return nil
	}
	return v.formatRuntimeError(v.err)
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
			v.releaseFrameLocals(v.curFrame)
			v.framesIndex--
			v.frames[v.framesIndex].defers = nil
			v.frames[v.framesIndex].inFlightErr = core.Undefined
			v.frames[v.framesIndex].deferredFor = nil
			v.curFrame = &v.frames[v.framesIndex-1]
			v.curInsts = v.curFrame.fn.Instructions
			v.ip = v.curFrame.ip
			v.sp = v.frames[v.framesIndex].basePointer
			v.stack[v.sp-1] = res

		case opcodes.Jump:
			v.ip = int(v.curInsts[v.ip].Op3) - 1

		case opcodes.JumpFalsy:
			v.sp--
			l := v.stack[v.sp]
			switch l.Type {
			case value.Bool: // fast track for booleans
				if l.Data == 0 {
					v.ip = int(v.curInsts[v.ip].Op3) - 1
				}
			default:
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
			case value.Bool: // fast track for booleans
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
				}
			}

		case opcodes.OrJump:
			l := v.stack[v.sp-1]
			switch l.Type {
			case value.Bool: // fast track for booleans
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
				} else {
					v.ip = int(v.curInsts[v.ip].Op3) - 1
				}
			}

		case opcodes.Pop:
			v.sp--

		case opcodes.Unpack:
			n := int(v.curInsts[v.ip].Op1)
			names := v.static.NameLists[v.curInsts[v.ip].Op3]
			rhs := v.stack[v.sp-1]
			v.sp--
			switch rhs.Type {
			case value.Array:
				for i := n - 1; i >= 0; i-- {
					idx := core.Value{Type: value.Int, Immutable: true, Data: uint64(int64(i))}
					r, err := rhs.AccessIndex(idx)
					if err != nil {
						v.err = err
						return
					}
					v.stack[v.sp] = r
					v.sp++
				}

			case value.Dict, value.Record:
				for i := n - 1; i >= 0; i-- {
					if names[i] == "" {
						v.stack[v.sp] = core.Undefined
						v.sp++
						continue
					}
					r, err := rhs.AccessIndex(core.NewStringValue(names[i]))
					if err != nil {
						v.err = err
						return
					}
					v.stack[v.sp] = r
					v.sp++
				}

			default:
				if core.ModuleByType(rhs.Type) == nil {
					v.err = errs.NewInvalidUnpackTypeError(rhs.TypeName())
					return
				}
				// a module: keyed by name, each read exactly as m.name (a miss raises, as m.name does)
				for i := n - 1; i >= 0; i-- {
					if names[i] == "" {
						v.stack[v.sp] = core.Undefined
						v.sp++
						continue
					}
					r, err := rhs.AccessNamedProperty(v, names[i])
					if err != nil {
						v.err = err
						return
					}
					v.stack[v.sp] = r
					v.sp++
				}
			}

		case opcodes.Immutable:
			if v.curInsts[v.ip].Op1 == 1 {
				// Deep form (export): flips Immutable on the slot and everything reachable through it in place.
				v.stack[v.sp-1].MarkImmutableDeep()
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
			v.sp--
			l := v.stack[v.sp]
			switch l.Type {
			case value.Int: // fast track for integers; MinInt64 has no negation and takes the raising slow path
				if int64(l.Data) == math.MinInt64 {
					res, err := l.UnaryOp(tokens.Sub)
					if err != nil {
						v.err = err
						return
					}
					v.stack[v.sp] = res
					v.sp++
					continue
				}
				v.stack[v.sp] = core.IntValue(-int64(l.Data))
				v.sp++
			case value.Float: // fast track for floats — a stored NaN/Inf must still raise, so only finite values take it
				f := math.Float64frombits(l.Data)
				if math.IsNaN(f) || math.IsInf(f, 0) {
					res, err := l.UnaryOp(tokens.Sub)
					if err != nil {
						v.err = err
						return
					}
					v.stack[v.sp] = res
					v.sp++
					continue
				}
				v.stack[v.sp] = core.FloatValue(-f)
				v.sp++
			default:
				res, err := l.UnaryOp(tokens.Sub)
				if err != nil {
					v.err = err
					return
				}
				v.stack[v.sp] = res
				v.sp++
			}

		case opcodes.UnaryNot:
			v.sp--
			l := v.stack[v.sp]
			switch l.Type {
			case value.Bool: // fast track for booleans
				v.stack[v.sp] = core.BoolValue(l.Data == 0)
				v.sp++
			default:
				lt, lerr := l.IsTrue()
				if lerr != nil {
					v.err = lerr
					return
				}
				v.stack[v.sp] = core.BoolValue(!lt)
				v.sp++
			}

		case opcodes.UnaryBitNot:
			v.sp--
			l := v.stack[v.sp]
			switch l.Type {
			case value.Int: // fast track for integer
				v.stack[v.sp] = core.IntValue(^int64(l.Data))
				v.sp++
			default:
				res, err := l.UnaryOp(tokens.Xor)
				if err != nil {
					v.err = err
					return
				}
				v.stack[v.sp] = res
				v.sp++
			}

		case opcodes.Equal:
			r := v.stack[v.sp-1]
			l := v.stack[v.sp-2]
			v.sp -= 2
			v.stack[v.sp] = core.BoolValue(l == r || l.Equal(r))
			v.sp++

		case opcodes.NotEqual:
			r := v.stack[v.sp-1]
			l := v.stack[v.sp-2]
			v.sp -= 2
			v.stack[v.sp] = core.BoolValue(!(l == r || l.Equal(r)))
			v.sp++

		case opcodes.Contains:
			r := v.stack[v.sp-1]
			l := v.stack[v.sp-2]
			found, err := r.Contains(l)
			if err != nil {
				v.sp -= 2
				v.err = err
				return
			}
			v.stack[v.sp-2] = core.BoolValue(found)
			v.sp--

		case opcodes.Slice:
			high := v.stack[v.sp-1]
			low := v.stack[v.sp-2]
			l := v.stack[v.sp-3]
			v.sp -= 3
			res, err := l.Slice(low, high)
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = res
			v.sp++

		case opcodes.SliceStep:
			step := v.stack[v.sp-1]
			high := v.stack[v.sp-2]
			low := v.stack[v.sp-3]
			l := v.stack[v.sp-4]
			v.sp -= 4
			res, err := l.SliceStep(low, high, step)
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = res
			v.sp++

		case opcodes.IterInit:
			l := v.stack[v.sp-1]
			v.sp--
			if !l.IsIterable() {
				v.err = errs.NewNotIterableError(l.TypeName())
				return
			}
			it, err := l.Iterator()
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = it
			v.sp++

		case opcodes.IterNext:
			it := v.stack[v.sp-1]
			res := core.BoolValue(it.Next())
			v.stack[v.sp-1] = res

		case opcodes.IterKey:
			it := v.stack[v.sp-1]
			v.sp--
			val, err := it.Key()
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = val
			v.sp++

		case opcodes.IterValue:
			it := v.stack[v.sp-1]
			v.sp--
			val, err := it.Value()
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = val
			v.sp++

		case opcodes.IterElem:
			// the single-variable for-in binding: the container's element — the value
			// everywhere except maps, whose element is the key
			it := v.stack[v.sp-1]
			v.sp--
			val, err := it.Elem()
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = val
			v.sp++

		case opcodes.AccessIndex:
			n := v.stack[v.sp-1]
			l := v.stack[v.sp-2]
			v.sp -= 2
			res, err := l.AccessIndex(n)
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = res
			v.sp++

		case opcodes.AccessProperty:
			ci := v.curInsts[v.ip]
			res, err := v.stack[v.sp-1].AccessProperty(v, member.ID(ci.Op2), v.static.Strings[ci.Op3])
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp-1] = res

		case opcodes.AssignIndex:
			key := v.stack[v.sp-1]
			recv := v.stack[v.sp-2]
			val := v.stack[v.sp-3]
			v.sp -= 3
			if err := recv.AssignIndex(key, val); err != nil {
				v.err = err
				return
			}

		case opcodes.AssignProperty:
			ci := v.curInsts[v.ip]
			recv := v.stack[v.sp-1]
			val := v.stack[v.sp-2]
			v.sp -= 2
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
						v.sp -= 2
						v.err = errs.NewDivisionByZeroError()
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
						v.sp -= 2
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
			res, err := l.BinaryOp(tok, r)
			if err != nil {
				v.sp -= 2
				v.err = err
				return
			}
			v.stack[v.sp-2] = res
			v.sp--

		case opcodes.CallFunction:
			numArgs := int(v.curInsts[v.ip].Op2)
			val := v.stack[v.sp-1-numArgs]
			if val.Type != value.CompiledFunction && val.Type != value.BuiltinFunction && val.Type != value.BuiltinClosure && !val.IsCallable() {
				v.err = errs.NewNotCallableError(val.TypeName())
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
					spStart := v.sp - max(numArgs-realArgs, 0)
					args := make([]core.Value, total-realArgs)
					n := copy(args, v.stack[spStart:v.sp])
					copy(args[n:], spread[fill:])
					v.sp = spStart + copy(v.stack[spStart:], spread[:fill])
					v.stack[v.sp] = core.NewArrayValue(args, true)
					v.sp++
					numArgs = callee.NumParameters
				} else if total == callee.NumParameters {
					if v.sp+len(spread) > len(v.stack) {
						v.err = errs.NewStackOverflowError("operand stack")
						return
					}
					v.sp += copy(v.stack[v.sp:], spread)
					numArgs = total
				} else {
					v.err = callee.ArgCountError(total)
					return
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
						v.sp -= numArgs + 1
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
				v.initFrameLocals(v.curFrame, numArgs)
				v.sp = v.sp - numArgs + callee.NumLocals
				if callee.HasNamedResult() {
					v.stack[v.curFrame.basePointer+callee.NamedResultSlot()] = core.Undefined
				}

			case value.BuiltinFunction: // fast track for built-in functions
				res, err := core.BuiltinFunctions[val.Data].Call(v, v.callArgs(numArgs, spread, hasSpread))
				v.sp -= numArgs + 1
				if err != nil {
					v.err = err
					return
				}
				v.stack[v.sp] = res
				v.sp++

			case value.BuiltinClosure: // fast track for built-in closure
				res, err := (*core.BuiltinClosure)(val.Ptr).Call(v, v.callArgs(numArgs, spread, hasSpread))
				v.sp -= numArgs + 1
				if err != nil {
					v.err = err
					return
				}
				v.stack[v.sp] = res
				v.sp++

			default:
				res, err := val.Call(v, v.callArgs(numArgs, spread, hasSpread))
				v.sp -= numArgs + 1
				if err != nil {
					v.err = err
					return
				}
				v.stack[v.sp] = res
				v.sp++
			}

		case opcodes.CallMember:
			ci := v.curInsts[v.ip]
			numArgs := int(ci.Op1)
			receiver := v.stack[v.sp-1-numArgs]
			res, err := receiver.CallMember(v, member.ID(ci.Op2), v.static.Strings[ci.Op3], v.stack[v.sp-numArgs:v.sp])
			v.sp -= numArgs + 1
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = res
			v.sp++

		case opcodes.CallMemberSpread:
			ci := v.curInsts[v.ip]
			numArgs := int(ci.Op1) - 1
			spread := v.popSpread() // never expanded on the operand stack (see CallFunction)
			if v.err != nil {
				return
			}
			receiver := v.stack[v.sp-1-numArgs]
			res, err := receiver.CallMember(v, member.ID(ci.Op2), v.static.Strings[ci.Op3], v.callArgs(numArgs, spread, true))
			v.sp -= numArgs + 1
			if err != nil {
				v.err = err
				return
			}
			v.stack[v.sp] = res
			v.sp++

		case opcodes.Defer:
			numArgs := int(v.curInsts[v.ip].Op2)
			// Stack layout: [..., callee, arg1, ..., argN]
			argsStart := v.sp - numArgs
			calleeIdx := argsStart - 1
			callee := v.stack[calleeIdx]
			// Copy args out of the operand stack into a fresh slice so later stack operations cannot mutate them.
			var capturedArgs []core.Value
			if numArgs > 0 {
				capturedArgs = make([]core.Value, numArgs)
				copy(capturedArgs, v.stack[argsStart:v.sp])
			}
			v.curFrame.defers = append(v.curFrame.defers, deferred{fn: callee, args: capturedArgs, ip: v.ip})
			v.sp = calleeIdx

		case opcodes.DeferMember:
			ci := v.curInsts[v.ip]
			numArgs := int(ci.Op1)
			argsStart := v.sp - numArgs
			recvIdx := argsStart - 1
			recv := v.stack[recvIdx]
			var capturedArgs []core.Value
			if numArgs > 0 {
				capturedArgs = make([]core.Value, numArgs)
				copy(capturedArgs, v.stack[argsStart:v.sp])
			}
			v.curFrame.defers = append(v.curFrame.defers, deferred{fn: recv, args: capturedArgs, id: member.ID(ci.Op2), name: v.static.Strings[ci.Op3], ip: v.ip})
			v.sp = recvIdx

		case opcodes.FormatRuntimeSpec:
			specVal := v.stack[v.sp-1]
			val := v.stack[v.sp-2]
			v.sp -= 2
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
			s, err := val.Format(fs.Spec)
			if err != nil {
				v.sp--
				v.err = err
				return
			}
			v.stack[v.sp-1] = core.NewStringValue(s)

		case opcodes.ImportBuiltinModule:
			// registered and granted: Reset checked every module the bytecode imports (Bytecode.Imports)
			v.stack[v.sp] = core.ModuleByType(uint8(v.curInsts[v.ip].Op3)).New()
			v.sp++

		case opcodes.DefineLocal:
			v.sp--
			sp := v.curFrame.basePointer + int(v.curInsts[v.ip].Op3)
			v.stack[sp] = v.stack[v.sp] // move value from stack (sp is decremented)

		case opcodes.StoreLocal:
			sp := v.curFrame.basePointer + int(v.curInsts[v.ip].Op3)
			// update pointee of v.stack[sp] instead of replacing the pointer itself.
			// this is needed because there can be free variables referencing the same local variables.
			v.sp--
			val := v.stack[v.sp] // move value from stack to local slot (sp is decremented)
			if v.stack[sp].Type == value.ValuePtr {
				// if target slot is a free variable, update the pointee value so all referencing free variables can observe the change
				*(*core.Value)(v.stack[sp].Ptr) = val
			} else {
				v.stack[sp] = val // move val from local slot to stack
			}

		case opcodes.StoreFree:
			*v.curFrame.freeVars[v.curInsts[v.ip].Op3] = v.stack[v.sp-1] // move value from stack to free variable (sp is decremented)
			v.sp--

		case opcodes.StoreGlobal:
			v.sp--
			v.globals[v.curInsts[v.ip].Op3] = v.stack[v.sp] // move value from stack to global (sp is decremented)

		case opcodes.MakeClosure:
			numFree := int(v.curInsts[v.ip].Op2)
			free := make([]*core.Value, numFree)
			for i := 0; i < numFree; i++ {
				// Compiler guarantees each free-var operand is a ValuePtr pushed by LoadLocalPtr/LoadFreePtr.
				ptr := v.stack[v.sp-numFree+i]
				free[i] = (*core.Value)(ptr.Ptr)
			}
			v.sp -= numFree
			// the closure shares its literal's proto: nothing static is copied
			v.stack[v.sp] = core.NewCompiledFunctionValue(v.static.CompiledFunctions[v.curInsts[v.ip].Op3].FunctionProto, free)
			v.sp++

		case opcodes.MakeArray:
			n := int(v.curInsts[v.ip].Op3)
			elements := make([]core.Value, 0, n)
			for i := v.sp - n; i < v.sp; i++ {
				elements = append(elements, v.stack[i])
			}
			v.sp -= n
			v.stack[v.sp] = core.NewArrayValue(elements, false)
			v.sp++

		case opcodes.MakeRecord:
			n := int(v.curInsts[v.ip].Op3)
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
				val := v.stack[sp]
				freeVar = &val
				v.stack[sp] = core.NewValuePtrValue(freeVar)
			}
			v.stack[v.sp] = core.NewValuePtrValue(freeVar)
			v.sp++

		case opcodes.LoadFree:
			v.stack[v.sp] = *v.curFrame.freeVars[v.curInsts[v.ip].Op3]
			v.sp++

		case opcodes.LoadFreePtr:
			v.stack[v.sp] = core.NewValuePtrValue(v.curFrame.freeVars[v.curInsts[v.ip].Op3])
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

		default:
			v.err = errs.NewInternalError(fmt.Sprintf("unknown opcode: %d", v.curInsts[v.ip]))
			return
		}
	}
}
