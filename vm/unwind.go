package vm

import (
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/jokruger/kavun/core"
	bc "github.com/jokruger/kavun/core/bytecode"
	"github.com/jokruger/kavun/core/bytecode/opcodes"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/hint"
)

// runUntilSuspend repeatedly drives v.run() and the cooperative unwinder. It returns when either v.err is nil
// (clean Suspend) or v.err is set with an error that escapes past the trampoline frame at index stopAt.
//
// stopAt is the index of the frame above which the runner is allowed to unwind. Frames at or below stopAt are not
// touched; an error reaching stopAt is reported back to the caller (via v.err remaining set).
func (v *VM) runUntilSuspend(stopAt int) {
	for {
		v.run()
		if v.err == nil {
			return
		}
		if errs.IsCritical(v.err) {
			return
		}
		if !v.tryRecover(stopAt) {
			return
		}
	}
}

// tryRecover walks frames above stopAt (top-down), running their deferred calls in LIFO order. If some defer recovers
// (clears the in-flight error), the surrounding function exits with its named-result value (or undefined), the VM state
// is set up to resume in the caller, and tryRecover returns true with v.err cleared. If no defer recovers, the frame
// chain is left INTACT (frames are not popped) so the surrounding error reporter can still produce a useful stack
// trace, and v.err is set to the propagated error.
func (v *VM) tryRecover(stopAt int) bool {
	errVal := v.makeVMErrorValue(v.err)
	from, callee := errVal, calleeTraceOf(v.err) // a callback's frames stay with the error while it is still this one
	v.err = nil

	// Walk frames from innermost to outermost without popping.
	for idx := v.framesIndex - 1; idx >= stopAt; idx-- {
		v.endInits(idx) // the raise left the frames above: a module body among them is no longer initialising
		f := &v.frames[idx]
		if f.fn == callbackTrampolineFn {
			// Trampoline boundary — propagate to the host caller.
			v.err = keepCalleeTrace(unwrapKavunError(errVal), errVal, from, callee)
			return false
		}
		if len(f.defers) == 0 {
			continue
		}
		// The raise ends f's expression: nothing resumes mid-expression in f (a recovery resumes at its end or returns
		// from it), so its operands and the slots of the frames above are left before its defers run — cleared, and
		// the defers run from f's locals up. A trace reads the frames' functions and positions, never these slots.
		if top := f.basePointer + f.fn.NumLocals; v.sp > top {
			v.vacate(top, v.sp)
			v.sp = top
		}
		f.inFlightErr = errVal
		// Run f's defers on its behalf. We don't move v.curFrame/v.curInsts/v.ip here: deferred bodies don't access
		// f's locals directly — they access them through closure free vars (boxed *core.Value), and invokeDeferred
		// sets up its own frame for the deferred body and restores dispatch state on exit.
		for len(f.defers) > 0 {
			d := f.defers[len(f.defers)-1]
			f.defers[len(f.defers)-1] = deferred{} // taken: the queue keeps no reference to it
			f.defers = f.defers[:len(f.defers)-1]
			v.invokeDeferred(idx, d)
			if v.err != nil {
				if errs.IsCritical(v.err) {
					return false
				}
				// the defer's error replaces the in-flight one, and its trace with it
				f.inFlightErr = v.makeVMErrorValue(v.err)
				from, callee = f.inFlightErr, calleeTraceOf(v.err)
				v.err = nil
			}
		}
		if f.inFlightErr.Type == value.Undefined {
			// Recovered: a recovered exit is reaching the end. Several unnamed results have nothing to answer there:
			// resume f at its end, which raises (NoResults).
			if at := noResultsAt(f.fn); at >= 0 {
				v.resumeAtEnd(idx, at)
				return true
			}
			// A source module's body: resume at the code that builds the module value, so the import answers the
			// module with its exports as they stand.
			if at := moduleValueAt(f.fn); at >= 0 {
				v.resumeAtEnd(idx, at)
				v.recoveredEnd = false
				return true
			}
			// Otherwise simulate normal return from f, popping all frames between f and the (now-current) top.
			res := core.Undefined
			if f.fn.HasNamedResult() {
				res = v.readNamedResult(f)
			}
			v.unwindToFrameAndReturn(idx, res)
			return true
		}
		// Update propagating error and continue outward.
		errVal = f.inFlightErr
		f.inFlightErr = core.Undefined
	}

	v.endInits(stopAt - 1) // the raise leaves every frame it walked
	v.err = keepCalleeTrace(unwrapKavunError(errVal), errVal, from, callee)
	return false
}

// noResultsAt answers the position of fn's NoResults — the end of a function declaring several unnamed results,
// which the compiler keeps as its last instruction — or -1 when fn has none.
func noResultsAt(fn *core.CompiledFunction) int {
	if fn.HasNamedResult() {
		// the checks of its bare typed named results (CheckResult), right before the final return: the end answers
		// them through those checks
		ins := fn.Instructions
		i, at := len(ins)-1, -1
		if i >= 0 && ins[i].Op == opcodes.Return {
			i--
		}
		for ; i >= 0 && ins[i].Op == opcodes.CheckResult; i-- {
			at = i
		}
		return at
	}
	for i := len(fn.Instructions) - 1; i >= 0 && i >= len(fn.Instructions)-2; i-- {
		if fn.Instructions[i].Op == opcodes.NoResults {
			return i
		}
	}
	return -1
}

// moduleValueAt answers the position of the code that builds a source module's value — the module body ends with it:
// MakeModule (its Op2 back from it to that code's start), then the returns — or -1 when fn is no module body.
func moduleValueAt(fn *core.CompiledFunction) int {
	ins := fn.Instructions
	for i := len(ins) - 1; i >= 0 && i >= len(ins)-4; i-- {
		if ins[i].Op == opcodes.MakeModule {
			return i - int(ins[i].Op2)
		}
	}
	return -1
}

// resumeAtEnd pops the frames above frameIdx and resumes that frame at its NoResults instruction (at), with an empty
// operand stack: the raise of the end its recovered exit reached, positioned and traced as the end is.
func (v *VM) resumeAtEnd(frameIdx int, at int) {
	v.dropFrames(frameIdx+1, v.framesIndex)
	v.framesIndex = frameIdx + 1
	v.curFrame = &v.frames[frameIdx]
	v.curInsts = v.curFrame.fn.Instructions
	v.ip = at - 1
	sp := v.curFrame.basePointer + v.curFrame.fn.NumLocals
	v.vacate(sp, max(v.sp, sp)) // the operands of the raise and the frames above
	v.sp = sp
	v.recoveredEnd = true
}

// noResultsError is the error of NoResults: a function declaring k unnamed results reached its end — through its
// last statement, or (v.recoveredEnd) after a raise a deferred function recovered, whose hint names the results so
// the deferred function can set them. One unnamed typed result (k = 1) answers the refusal of the undefined the end
// answers by the result's store check (the static TypeChecks entry Op3): `(f) result expects type int, got
// undefined`.
func (v *VM) noResultsError(ci bc.Instruction) error {
	fn, k := v.curFrame.fn, int(ci.Op1)
	if k == 1 {
		recovered := v.recoveredEnd
		v.recoveredEnd = false
		tc := &v.static.TypeChecks[ci.Op3]
		_, err := tc.Check(core.Undefined)
		if err == nil {
			return errs.NewInternalError(fmt.Sprintf("(%s) the end of the body answered no value", fn.Info.DisplayName()))
		}
		if e, ok := err.(*errs.Error); ok {
			params, typ := fn.Info.Sig.Template(), tc.Set.String()
			if recovered {
				// a recovered raise ended the body: a named result is what the deferred function can set
				e.Hint = func() string { return recoveredResultHint(params, typ) }
			} else {
				e.Hint = func() string { return endResultHint(typ) }
			}
		}
		return err
	}
	if !v.recoveredEnd {
		return errs.NewResultCountError(fn.Info.DisplayName(), k, "undefined: the body ended without return")
	}
	v.recoveredEnd = false
	e := errs.NewResultCountError(fn.Info.DisplayName(), k, "undefined: a recovered raise ended the body")
	params := fn.Info.Sig.Template()
	types := fn.Info.Result
	e.Hint = func() string { return recoveredEndHint(params, types, k) }
	return e
}

// recoveredEndHint advises naming the k results — of the types the declaration types writes ("int, string"; `any`
// when it cannot be read) — of a function whose parameter list is params, so a deferred function can set what a
// recovered exit answers: "name the results to set them in the deferred function: func(a) int r1, string r2";
// without the parameter list when the line would be too long.
func recoveredEndHint(params, types string, k int) string {
	// the declared types, from the result declaration as written ("int, string"): a type expression holds no comma
	declared := strings.Split(types, ", ")
	names := make([]string, k)
	for i := range names {
		typ := "any"
		if len(declared) == k {
			typ = declared[i]
		}
		names[i] = fmt.Sprintf("%s r%d", typ, i+1)
	}
	list := strings.Join(names, ", ")
	const lead = "name the results to set them in the deferred function: "
	if params != "" {
		if h := hint.Fit(lead + "func" + params + " " + list); h != "" {
			return h
		}
	}
	return hint.Fit(lead + list)
}

// endResultHint advises, for one unnamed result of type typ whose end was reached, a return on every path or a
// named result with a value the end answers: "return a value on every path, or give the result a value: int r = …".
func endResultHint(typ string) string {
	return hint.Fit("return a value on every path, or give the result a value: " + typ + " r = …")
}

// checkResult is CheckResult: the bare typed named result Op1 (`int r`), checked against the static TypeChecks entry
// Op3 when the function answers it — a bare return, the end of the body, or (v.recoveredEnd, cleared after the last
// check) a raise a deferred function recovered. Only undefined is refused: every store into it was checked.
//
//go:noinline
func (v *VM) checkResult(ci bc.Instruction) error {
	recovered := v.recoveredEnd
	if v.curInsts[v.ip+1].Op != opcodes.CheckResult {
		v.recoveredEnd = false
	}
	f := v.curFrame
	tc := &v.static.TypeChecks[ci.Op3]
	_, err := tc.Check(derefLocal(v.stack[f.basePointer+f.fn.NamedResultSlot()+int(ci.Op1)]))
	if err == nil {
		return nil
	}
	v.recoveredEnd = false
	if e, ok := err.(*errs.Error); ok {
		name, typ := tc.Site.Name, tc.Set.String()
		e.Hint = func() string { return namedEndHint(name, typ, recovered) }
	}
	return err
}

// namedEndHint advises setting the named result name (of type typ) the function answered undefined — on every path,
// or in the deferred function after a recovered raise — or giving it a value in its declaration: "set r on every
// path, or give it a value: int r = …".
func namedEndHint(name, typ string, recovered bool) string {
	where := " on every path"
	if recovered {
		where = " in the deferred function"
	}
	return hint.Fit("set " + name + where + ", or give it a value: " + typ + " " + name + " = …")
}

// recoveredResultHint advises naming the one typed result (of type typ) of a function whose parameter list is params,
// so a recovered exit answers what the deferred function set: "name the result to set it in the deferred function:
// func(a) int r"; without the parameter list when the line would be too long.
func recoveredResultHint(params, typ string) string {
	const lead = "name the result to set it in the deferred function: "
	if params != "" {
		if h := hint.Fit(lead + "func" + params + " " + typ + " r"); h != "" {
			return h
		}
	}
	return hint.Fit(lead + typ + " r")
}

// unwindToFrameAndReturn pops all frames above and including frameIdx, resetting their per-call state, and resumes
// execution in the caller of frameIdx with `res` placed in the callee result slot. Mirrors the Return handler's tail
// logic.
func (v *VM) unwindToFrameAndReturn(frameIdx int, res core.Value) {
	// The popped frames drop their references, and the slots they used are cleared.
	sp := v.frames[frameIdx].basePointer
	v.vacate(sp, max(v.sp, sp))
	v.dropFrames(frameIdx, v.framesIndex)
	v.framesIndex = frameIdx
	v.curFrame = &v.frames[v.framesIndex-1]
	v.curInsts = v.curFrame.fn.Instructions
	v.ip = v.curFrame.ip
	v.sp = sp
	v.stack[sp-1] = res
}

// invokeDeferred runs a single deferred call belonging to frames[ownerIdx]. While it runs, the call is recorded in
// v.activeDefers, so a trace taken inside it reads the owner's line as the defer statement; an error that escapes it
// leaves carrying its trace (calleeTraceError), taken before the call's frames are dropped.
func (v *VM) invokeDeferred(ownerIdx int, d deferred) {
	v.activeDefers = append(v.activeDefers, activeDefer{owner: ownerIdx, ip: d.ip, trampoline: v.framesIndex})
	v.runDeferred(ownerIdx, d)
	v.activeDefers = v.activeDefers[:len(v.activeDefers)-1]
	if v.err != nil && !errors.Is(v.err, errAborted) && calleeTraceOf(v.err) == nil {
		// raised before the call had frames (a native, a wrong count) or by a native: the defer statement is its line
		v.err = &calleeTraceError{err: v.err, trace: v.deferredCallTrace(ownerIdx, d.ip)}
	}
}

// runDeferred runs the deferred call d of frames[ownerIdx].
// It pushes a synthetic trampoline frame (so the deferred's Return suspends back into Go) plus the deferred call's
// frame, then runs the VM with cooperative unwinding bounded by the trampoline. On exit, the trampoline + any remaining
// sub-frames are unwound and v.err reflects any error that escaped the deferred subtree.
func (v *VM) runDeferred(ownerIdx int, d deferred) {
	owner := &v.frames[ownerIdx]

	// Method-call form: dispatch directly. The receiver's type method table is not required to produce a Kavun-level
	// frame, so any recover() inside is meaningless; this matches Go's "recover only in a deferred function" rule
	// (here: only in deferred function values, not deferred method calls).
	if d.name != "" {
		_, err := d.fn.CallMember(v, d.id, d.name, d.args)
		if err != nil {
			v.err = err
		}
		return
	}

	callee := d.fn
	args := d.args
	numArgs := len(args)

	// Snapshot dispatch state so we can restore on every exit path.
	savedIp := v.ip
	savedSp := v.sp
	savedCurInsts := v.curInsts
	savedCurFrame := v.curFrame
	savedFramesIndex := v.framesIndex

	// Builtin and other non-compiled callables run directly without a new frame; their result is discarded.
	// recover() inside such a builtin would not work (it requires deferredFor on a real frame), but builtins typically
	// can't reach script-level recover anyway.
	switch callee.Type {
	case value.CompiledFunction:
		// fall through to the framed path
	case value.BuiltinFunction:
		_, err := core.BuiltinFunctions[callee.Data].Call(v, args)
		if err != nil {
			v.err = err
		}
		return
	case value.BuiltinClosure:
		_, err := (*core.BuiltinClosure)(callee.Ptr).Call(v, args)
		if err != nil {
			v.err = err
		}
		return
	default:
		_, err := callee.Call(v, args)
		if err != nil {
			v.err = err
		}
		return
	}

	cfn := (*core.CompiledFunction)(callee.Ptr)

	// an aborted VM runs no further script code, deferred bodies included
	if atomic.LoadInt64(&v.abort) != 0 {
		v.err = errAborted
		return
	}

	// Capacity checks.
	if v.framesIndex+2 > len(v.frames) {
		v.err = errs.NewStackOverflowError("deferred call frames")
		return
	}
	// the callee slot, then the passed arguments (more than the parameter slots before a rest is rolled up), and the
	// callee's working stack — its locals (the parameters included) and its operand stack — as CallFunction checks it
	if v.sp+1+max(numArgs, cfn.NumParameters, cfn.NumLocals+cfn.MaxStack) > len(v.stack) {
		v.err = errs.NewStackOverflowError("deferred call operand stack")
		return
	}

	// Push trampoline frame so deferred's Return cleanly exits run().
	tf := &v.frames[v.framesIndex]
	tf.ip = -1
	tf.basePointer = v.sp
	tf.fn = callbackTrampolineFn
	tf.freeVars = nil
	tf.defers = nil
	tf.inFlightErr = core.Undefined
	tf.deferredFor = nil
	trampolineIdx := v.framesIndex
	v.framesIndex++

	// Push callee + args (matches CallFunction layout: callee slot, then args).
	// Ownership transfers from the defer queue into the stack slots; Return clears the call's locals, and the restore
	// below the callee slot.
	v.stack[v.sp] = callee
	v.sp++
	for _, a := range args {
		v.stack[v.sp] = a
		v.sp++
	}

	// Fill the omitted optional arguments, or roll up variadic params, if needed.
	if numArgs >= cfn.Arity() && numArgs < cfn.NumFixed() {
		v.pushOmitted(cfn, nil, numArgs) // the arguments are pushed; the capacity check above holds the other slots
		numArgs = cfn.NumParameters
	} else if cfn.VarArgs {
		realArgs := int(cfn.NumParameters) - 1
		varArgsLen := numArgs - realArgs
		if varArgsLen >= 0 {
			arr := make([]core.Value, varArgsLen)
			spStart := v.sp - varArgsLen
			for i := spStart; i < v.sp; i++ {
				arr[i-spStart] = v.stack[i]
			}
			v.stack[spStart] = core.NewArrayValue(arr, true)
			if v.sp > spStart+1 {
				v.vacate(spStart+1, v.sp) // the arguments now in the rest array
			}
			v.sp = spStart + 1
			numArgs = realArgs + 1
		}
	}
	if numArgs != int(cfn.NumParameters) {
		v.err = cfn.ArgCountError(args)
		v.vacate(savedSp, v.sp)
		v.dropFrames(savedFramesIndex, v.framesIndex) // the trampoline
		v.framesIndex = savedFramesIndex
		v.sp = savedSp
		v.ip = savedIp
		v.curInsts = savedCurInsts
		v.curFrame = savedCurFrame
		return
	}
	if cfn.ParamChecks != nil {
		// typed parameters: a refusal is the deferred call's, at its defer statement (invokeDeferred)
		if err := v.checkArgs(cfn, v.sp-numArgs, len(args)); err != nil {
			v.vacate(savedSp, v.sp)
			v.dropFrames(savedFramesIndex, v.framesIndex) // the trampoline
			v.err = err
			v.framesIndex = savedFramesIndex
			v.sp = savedSp
			v.ip = savedIp
			v.curInsts = savedCurInsts
			v.curFrame = savedCurFrame
			return
		}
	}

	// Push deferred function's frame, marking it as running on behalf of `owner` so recover() (VM.Recover) can find the in-flight
	// error.
	df := &v.frames[v.framesIndex]
	df.ip = -1
	df.basePointer = v.sp - numArgs
	df.fn = cfn
	df.freeVars = cfn.Free
	df.defers = nil
	df.inFlightErr = core.Undefined
	df.deferredFor = owner
	v.curFrame = df
	v.curInsts = cfn.Instructions
	v.ip = -1
	v.framesIndex++
	v.initFrameLocals(df, numArgs)
	v.sp = v.sp - numArgs + cfn.NumLocals

	// Run, allowing cooperative unwinding inside the deferred subtree (everything above the trampoline).
	// Errors that escape past the trampoline land in v.err and we report them to the outer unwinder.
	v.runUntilSuspend(trampolineIdx)

	// a frame still above the trampoline means run() left on an abort check inside the deferred body: report it, or
	// the owner would carry on as if the defer had completed
	if v.err == nil && v.framesIndex > trampolineIdx+1 {
		v.err = errAborted
	}
	if v.err != nil && !errors.Is(v.err, errAborted) {
		// the deferred call's frames are still above the trampoline: take the trace before the restore drops them
		v.err = v.withCalleeTrace(v.err)
	}

	// Restore the outer dispatch state regardless of how the inner run exited. The trampoline and any frames still
	// above it are dropped, and the slots the call used are cleared.
	v.vacate(savedSp, max(v.sp, savedSp))
	v.dropFrames(savedFramesIndex, v.framesIndex)
	v.framesIndex = savedFramesIndex
	v.sp = savedSp
	v.ip = savedIp
	v.curInsts = savedCurInsts
	v.curFrame = savedCurFrame
}

// runFrameDefers executes the defers of frames[idx] in LIFO order at normal return time. Mirrors the unwind path but
// starts with f.inFlightErr cleared. If a deferred raises an error (and isn't recovered by a later defer), it is left
// in f.inFlightErr so the Return handler can route the frame into the unwind path instead of normal return; from and
// ct answer the newest such error and its callee trace. A critical error is left in v.err.
func (v *VM) runFrameDefers(idx int) (from core.Value, ct *calleeTraceError) {
	f := &v.frames[idx]
	for len(f.defers) > 0 {
		d := f.defers[len(f.defers)-1]
		f.defers[len(f.defers)-1] = deferred{} // taken: the queue keeps no reference to it
		f.defers = f.defers[:len(f.defers)-1]
		v.invokeDeferred(idx, d)
		if v.err != nil {
			if errs.IsCritical(v.err) {
				return
			}
			f.inFlightErr = v.makeVMErrorValue(v.err)
			from, ct = f.inFlightErr, calleeTraceOf(v.err)
			v.err = nil
		}
	}
	return
}

// readNamedResult returns what frame f's named results answer — the one named result as is, several as a new array
// of their values in order — dereferencing the value-pointer indirection that LoadLocalPtr installs when a slot is
// captured by a closure (e.g. when a deferred function assigns to res).
func (v *VM) readNamedResult(f *frame) core.Value {
	n := f.fn.NamedResults
	if n == 0 {
		return core.Undefined
	}
	base := f.basePointer + f.fn.NamedResultSlot()
	if n == 1 {
		return derefLocal(v.stack[base])
	}
	elems := make([]core.Value, n)
	for i := range elems {
		elems[i] = derefLocal(v.stack[base+i])
	}
	return core.NewArrayValue(elems, false)
}

// derefLocal answers the value a local slot holds, through the value pointer of a captured one.
func derefLocal(val core.Value) core.Value {
	if val.Type == value.ValuePtr {
		return *(*core.Value)(val.Ptr)
	}
	return val
}

// writeNamedResult writes val into frame f's one named-result slot, going through the value-pointer indirection if
// the slot has been captured by a closure (so deferred functions observing the slot by name see the update). A
// function with several named results never returns a value (`return a, b` stores into them, then returns bare).
func (v *VM) writeNamedResult(f *frame, val core.Value) {
	if f.fn.NamedResults != 1 {
		return
	}
	sp := f.basePointer + f.fn.NamedResultSlot()
	if v.stack[sp].Type == value.ValuePtr {
		*(*core.Value)(v.stack[sp].Ptr) = val
		return
	}
	v.stack[sp] = val
}

// makeVMErrorValue converts a Go error into a Kavun error value.
// Reads Kind from the source *errs.Error but takes the message from the OUTERMOST error text, so detail added by a
// wrapper (`fmt.Errorf("%w: detail", sentinel)`) survives into the script-visible payload. If the error doesn't
// implement *errs.Error (shouldn't happen for recoverable errors but possible for legacy inline errors) we fall back
// to an empty kind and use err.Error() as the message body.
func (v *VM) makeVMErrorValue(err error) core.Value {
	// If the error already carries a Kavun error value, unwrap it from any wrapper chain.
	var w *kavunErrorWrap
	if errors.As(err, &w) {
		return w.val
	}
	// raise() bubbles a user-origin Kavun error directly; preserve it through wrappers too.
	type raisedErrorIface interface{ KavunValue() core.Value }
	var r raisedErrorIface
	if errors.As(err, &r) {
		return r.KavunValue()
	}
	kind := ""
	fatal := false
	category := errs.CategorySystem // a Go error with no errs.Error underneath is a VM/host defect, not a script fault
	msg := err.Error()
	var hint func() string
	if e := errs.AsError(err); e != nil {
		hint = e.Hint
		kind = e.Kind
		category = e.Category
		fatal = !e.Recoverable
		// errs.Error.Error() renders as "kind: message" (or bare "kind" when the message is empty), and a wrapper
		// keeps that prefix in front of its own detail. Strip it so the payload is the detail alone; a bare kind
		// means the error carried no detail at all, and the kind is the most informative thing left to say.
		msg = strings.TrimPrefix(msg, kind+": ")
	}
	ev := core.NewRuntimeErrorValue(kind, category, fatal, msg)
	(*core.Error)(ev.Ptr).Hint = hint // the hidden part: the host asks for it, a script never sees it
	return ev
}

// kavunErrorWrap carries a Kavun error value through the Go-error channel so that propagation across frames preserves
// user-visible payload and metadata.
type kavunErrorWrap struct {
	val core.Value
	str string
	err error
}

// unwrapKavunError converts a Kavun error value back into a Go error.
func unwrapKavunError(v core.Value) error {
	if v.Type != value.Error {
		// The unwinder only ever carries error values; anything else is a VM invariant violation, not a script fault.
		return errs.NewInternalError("non-error value on the unwind path: " + core.RenderCapped(v, core.MaxMessageLen))
	}
	o := (*core.Error)(v.Ptr)

	// Reproduce the *errs.Error "kind: message" formatting so that runtime errors flowing back to the host
	// (via formatRuntimeError) keep the stable display form scripts and tests expect.
	var str string
	if o.Payload.Type != value.Undefined {
		str = core.MessageText(o.Payload) // capped (core.MaxMessageLen): the value itself is carried whole
	}
	msg := str
	if o.Kind != "" && o.Kind != core.KindUser {
		// "kind: detail", collapsing to a bare "kind" when there is no detail to add.
		if str == "" || str == o.Kind {
			str = o.Kind
		} else {
			str = o.Kind + ": " + str
		}
	}

	return &kavunErrorWrap{
		val: v,
		str: str,
		err: &errs.Error{
			Kind:        o.Kind,
			Category:    o.Category,
			Recoverable: !o.Fatal,
			Message:     msg,
			Hint:        o.Hint,
		},
	}
}

func (w *kavunErrorWrap) Error() string {
	return w.str
}

// Unwrap re-creates an *errs.Error from the wrapped Kavun error value so that errors.Is(hostErr, errs.ErrXxx) keeps
// working at the host boundary. Recoverability is derived directly from the boxed value.Error's Fatal flag so a fatal
// error round-tripping through this path is still reported as fatal.
func (w *kavunErrorWrap) Unwrap() error {
	return w.err
}
