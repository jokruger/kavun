package vm

import (
	"errors"
	"slices"
	"strings"

	"github.com/jokruger/kavun/ast"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

// RuntimeError is what Run, RunContext and Eval answer when a script fails at run time. It carries the classification
// the host needs — kind, severity, payload, stack trace — so a caller never has to parse the message.
//
// Error() renders the stable text "Runtime Error: <kind>: <message>" followed by one trace line per frame, innermost
// first: "\n\tat file:line:col in <function>", with " (deferred)" appended on the line of a deferred call. Unwrap()
// exposes the underlying cause, so errors.Is(err, errs.ErrStackOverflow), errs.AsError(err) and errs.IsCritical(err)
// all keep working on the returned error.
//
// Compile errors are NOT RuntimeErrors — they come from Script.Compile and have their own type.
type RuntimeError struct {
	// Kind is the stable tag: an errs.Kind* constant for a runtime failure, core.KindUser for a script's own
	// error(...)/raise(...), or "" if the failure carried no kind at all.
	Kind string

	// Category is where the error came from: a builtin/member/module (Runtime), the script's own raise (User) or
	// require (Requirement), or the VM itself (System). One kind, one category.
	Category errs.Category

	// Fatal reports that the error bypassed every recover() and stopped the VM. A fatal error means the script was
	// stopped; a recoverable one means the script simply did not handle it.
	Fatal bool

	// Message is the human-readable detail, without the kind prefix. For a raise(x) it is the rendering of x.
	Message string

	// Payload is the Kavun error value's payload: the message string for a runtime error, and whatever the script
	// passed for raise(x) / require(cond, x) — a dict, a record, any value.
	Payload core.Value

	// Trace lists the frames the error passed through, innermost first — the frames of a callback or of a deferred
	// call included, ahead of the call (or the defer statement) that ran them.
	Trace []TraceFrame

	// cause is the error as the VM produced it, kept so the Unwrap chain reaches the *errs.Error underneath.
	cause error

	// hint is the error's hint closure (errs.Error.Hint), carried through recover() and a re-raise; nil for none.
	hint func() string
}

// Hint answers advice for the script's author — what to write instead, such as "did you mean len?" — or "" when the
// error has none. It runs the error's hint closure on demand, each time it is called; a hint that panics answers "",
// never a panic or an error. Error(), Message and Payload never contain the hint: printing it is the host's choice.
func (e *RuntimeError) Hint() (h string) {
	if e == nil || e.hint == nil {
		return ""
	}
	defer func() {
		if recover() != nil {
			h = ""
		}
	}()
	return e.hint()
}

func (e *RuntimeError) Error() string {
	var b strings.Builder
	b.WriteString("Runtime Error: ")
	b.WriteString(e.cause.Error())
	for _, f := range e.Trace {
		b.WriteString("\n\t")
		b.WriteString(f.String())
	}
	return b.String()
}

// TraceFrame is one line of a RuntimeError's trace: a source position and the function whose code holds it.
type TraceFrame struct {
	// Pos is the position in the frame's function: where the error was raised (the innermost frame), the call that
	// left the frame (the others), or the defer statement of a deferred call. Its Column is a 1-based character
	// column while the program's source is known (compiled in this process), and 0 for a program decoded from
	// bytecode, which keeps no source: the position then renders as file:line.
	Pos ast.SourceFilePos

	// Function is the display name of the function whose code holds Pos: its name, "anonymous@file:line:col" for an
	// anonymous function, or the file stem for a script's main body ("(main)" for Script and Eval).
	Function string

	// Deferred reports that the frame above this one was a deferred call, run by the defer statement at Pos.
	Deferred bool
}

// String renders the trace line without its leading tab: "at file:line:col in name" ("at file:line in name" when
// the column is unknown), plus " (deferred)" when the line is a defer statement.
func (f TraceFrame) String() string {
	s := "at " + f.Pos.String() + " in " + f.Function
	if f.Deferred {
		s += " (deferred)"
	}
	return s
}

// Unwrap answers the cause as the VM produced it. Its own chain ends in an *errs.Error, which is what makes
// errors.Is / errs.AsError / errs.IsCritical work through a RuntimeError.
func (e *RuntimeError) Unwrap() error {
	return e.cause
}

// newRuntimeError classifies err and collects the stack trace: the one err carries when it was raised in frames that
// are gone (a callback's, a deferred call's), else the current frame chain. It consumes the chain (framesIndex is
// wound back to the main frame, the frames above it drop their references) — Run resets it before the next run.
func (v *VM) newRuntimeError(err error) *RuntimeError {
	e := &RuntimeError{cause: err}

	// makeVMErrorValue already normalises every error shape the VM can produce — a wrapped Kavun value, a raise()d
	// value, an *errs.Error, or a bare Go error — into one error value; read the classification off that.
	if ev := v.makeVMErrorValue(err); ev.Type == value.Error {
		o := (*core.Error)(ev.Ptr)
		e.Kind = o.Kind
		e.Category = o.Category
		e.Fatal = o.Fatal
		e.Payload = o.Payload
		e.hint = o.Hint
		e.Message = core.MessageText(o.Payload) // capped: the payload reaches the host whole, in Payload
	} else {
		e.Category = errs.CategorySystem
		e.Payload = core.Undefined
		e.Message = errs.CapMessage(err.Error())
	}

	// an error raised in frames that are gone from the chain carries its whole trace, taken before they were dropped
	if ct := calleeTraceOf(err); ct != nil {
		e.Trace = slices.Clone(ct.trace)
	} else {
		e.Trace = v.appendFrameTrace(nil)
	}
	v.endChain()
	v.activeDefers = v.activeDefers[:0] // a contained panic can leave a deferred call recorded
	return e
}

// appendFrameTrace appends the trace lines of the frame chain, from the current frame down to the main one, innermost
// first. It leaves the frame chain as it is.
func (v *VM) appendFrameTrace(trace []TraceFrame) []TraceFrame {
	trace = append(trace, traceFrame(v.fileSet, v.curFrame.fn, v.ip, false))
	return v.appendTraceFrom(trace, v.framesIndex-2)
}

// appendTraceFrom appends the trace lines of frames[top] and the frames below it, innermost first, each at its
// saved ip. A synthetic trampoline frame is no line: a callback's is skipped, and a deferred call's is replaced by
// its owner's defer statement, marked deferred — the walk then continues below the owner, since the frames between
// the owner and the trampoline (those an error was unwinding when the defer ran) are not the deferred call's callers.
func (v *VM) appendTraceFrom(trace []TraceFrame, top int) []TraceFrame {
	ad := len(v.activeDefers) - 1
	for i := top; i >= 0; i-- {
		f := &v.frames[i]
		if f.fn != callbackTrampolineFn {
			trace = append(trace, traceFrame(v.fileSet, f.fn, f.ip, false))
			continue
		}
		for ad >= 0 && v.activeDefers[ad].trampoline > i {
			ad--
		}
		if ad >= 0 && v.activeDefers[ad].trampoline == i {
			d := v.activeDefers[ad]
			trace = append(trace, traceFrame(v.fileSet, v.frames[d.owner].fn, d.ip, true))
			i = d.owner // the loop's i-- continues with the owner's caller
		}
	}
	return trace
}

// deferredCallTrace answers the trace of an error raised by a deferred call of frames[owner], which the defer
// statement at ip queued, once the call's own frames are gone (or before they existed): the owner's defer statement,
// marked deferred, then the owner's callers.
func (v *VM) deferredCallTrace(owner, ip int) []TraceFrame {
	trace := []TraceFrame{traceFrame(v.fileSet, v.frames[owner].fn, ip, true)}
	return v.appendTraceFrom(trace, owner-1)
}

// traceFrame is the trace line of fn at ip. With no file set (a bytecode built without one) the position is unknown.
func traceFrame(fs *ast.SourceFileSet, fn *core.CompiledFunction, ip int, deferred bool) TraceFrame {
	f := TraceFrame{Function: fn.Info.DisplayName(), Deferred: deferred}
	if fs != nil {
		f.Pos = fs.Position(fn.SourcePos(ip))
	}
	return f
}

// calleeTraceError is an error raised in frames that are gone by the time it escapes the script, carrying the whole
// trace taken while they still existed, innermost first: VM.Call restores the caller's frame chain before it returns,
// and so does a deferred call's invocation. The trace runs down to the main frame, so an error that already carries
// one keeps it as it leaves further callbacks or deferred calls. It renders and unwraps as the error itself, so
// classification and errors.Is/As see through it.
type calleeTraceError struct {
	err   error
	trace []TraceFrame
}

func (e *calleeTraceError) Error() string { return e.err.Error() }

func (e *calleeTraceError) Unwrap() error { return e.err }

// withCalleeTrace wraps err, which is leaving the frames it was raised in (a callback's in VM.Call, a deferred call's
// in invokeDeferred), with the trace of the current frame chain — unless err already carries one, taken deeper down.
func (v *VM) withCalleeTrace(err error) error {
	if calleeTraceOf(err) != nil {
		return err
	}
	return &calleeTraceError{err: err, trace: v.appendFrameTrace(nil)}
}

// calleeTraceOf answers the callee trace err carries, or nil.
func calleeTraceOf(err error) *calleeTraceError {
	ct, _ := errors.AsType[*calleeTraceError](err)
	return ct
}

// keepCalleeTrace answers err — a Kavun error value turned back into a Go error by the unwinder — with the callee
// trace of the error it was made from, as long as it is still that error (from is the in-flight value it started
// as, or the one a defer raised in its place, ct the trace that one carried).
func keepCalleeTrace(err error, errVal, from core.Value, ct *calleeTraceError) error {
	if ct == nil || errVal.Ptr != from.Ptr {
		return err
	}
	return &calleeTraceError{err: err, trace: ct.trace}
}
