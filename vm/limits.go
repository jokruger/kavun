package vm

import (
	"errors"
	"fmt"
	"math"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
)

// Limits bounds what one run of a VM may use. A zero field takes its default; a negative field is refused. The
// run's time is bounded by the context given to RunContext, never by a Limits field.
type Limits struct {
	// MaxFrames is the number of call frames: a deeper call raises the fatal stack_overflow. 0 = DefaultMaxFrames.
	MaxFrames int

	// StackSize is the number of operand stack slots: a function needing more raises the fatal stack_overflow.
	// 0 = DefaultStackSize.
	StackSize int

	// MaxMemory is the number of bytes the run may hold, estimated. 0 = no limit.
	MaxMemory int64
}

// Usage reports what the last run used, read after it ends (VM.Usage). Reset clears it: a run starts there.
type Usage struct {
	// Allocated is the bytes charged during the run.
	Allocated int64

	// PeakHeld is the largest estimate of the bytes held that a measurement of the run found; 0 when MaxMemory is 0.
	// A run is measured at its first charge, at every memory check, and at its end (unless nothing was charged
	// since the last measurement; made when Usage is first read after the run): the largest MEASURED value, which
	// can be up to one pacing interval below the true peak between two measurements.
	PeakHeld int64
}

// resolved answers l with every zero field replaced by its default, or a host error naming the first negative field;
// fn names the function asked (NewVM, SetLimits).
func (l Limits) resolved(fn string) (Limits, error) {
	switch {
	case l.MaxFrames < 0:
		return l, errs.NewHostError(fmt.Sprintf("(%s) Limits.MaxFrames is negative: %d", fn, l.MaxFrames))
	case l.StackSize < 0:
		return l, errs.NewHostError(fmt.Sprintf("(%s) Limits.StackSize is negative: %d", fn, l.StackSize))
	case l.MaxMemory < 0:
		return l, errs.NewHostError(fmt.Sprintf("(%s) Limits.MaxMemory is negative: %d", fn, l.MaxMemory))
	}
	if l.MaxFrames == 0 {
		l.MaxFrames = DefaultMaxFrames
	}
	if l.StackSize == 0 {
		l.StackSize = DefaultStackSize
	}
	return l, nil
}

// SetLimits sets the limits of the runs that follow: checked now (a negative field is refused and nothing changes),
// applied at the next Reset, where the call frames and the operand stack are reallocated when their size changes. A
// run already started keeps its limits.
func (v *VM) SetLimits(l Limits) error {
	r, err := l.resolved("SetLimits")
	if err != nil {
		return err
	}
	v.nextLimits = r
	v.limitsPending = true
	return nil
}

// Limits answers the limits in effect, the defaults resolved: those given to NewVM, or to the last SetLimits once a
// Reset applied them.
func (v *VM) Limits() Limits {
	return v.limits
}

// Usage answers what the last run used (see Usage); zero before the first run. After a run with a limit that
// charged something since its last measurement, the first call measures what the run left (its globals, the
// modules it initialised) before answering: the run's end state is part of PeakHeld, at no cost to a host that does
// not ask.
func (v *VM) Usage() Usage {
	if v.endPending {
		v.endPending = false
		v.measureAtEnd()
	}
	return v.usage
}

// applyLimits installs l: the frames and the stack are reallocated when their size differs from l's.
func (v *VM) applyLimits(l Limits) {
	if len(v.frames) != l.MaxFrames {
		v.frames = make([]frame, l.MaxFrames)
	}
	if len(v.stack) != l.StackSize {
		v.stack = make([]core.Value, l.StackSize)
	}
	v.limits = l
}

// The pacing of the memory checks (memoryCheck): after a measurement found the run holding `held` bytes, the next
// check is due once the run has charged max(pacingFactor × held, pacingMinInterval, MaxMemory / pacingFloorDiv)
// more — but no more than what still fits under MaxMemory, so the run cannot pass the limit unmeasured — and never
// less than the floor, max(pacingFloorMin, MaxMemory / pacingNearDiv), even where less fits: near the limit a run
// would otherwise be walked at every small charge. So the run's peak may pass MaxMemory by at most that floor (≈ 1.5 %
// of it), and a single charge larger than the floor always reaches a check. A walk costs about what the run holds
// (≈ 70 µs per MB estimated on an Apple M5 Pro, BenchmarkMemoryWalk), and the run charges at least twice that between
// two walks — or the floor, near the limit — so the walks' work is a bounded fraction of the run's own allocation work
// (BenchmarkAlloc under a 16 MB limit: about 6 % for a run that builds and holds a few MB, 7 % when it also churns —
// the costliest shapes); pacingMinInterval keeps a run holding little from being walked at every small allocation.
const (
	pacingFactor      = 2
	pacingMinInterval = 256 << 10
	pacingFloorDiv    = 16
	pacingFloorMin    = 64 << 10
	pacingNearDiv     = 64
)

// startBudget starts a run's memory budget: the usage cleared, no measurement yet, and the first check due at the
// run's first charge — never without a limit. That first check measures what the run starts out holding (the
// values the host bound, which no charge paid for) before the run allocates anything, so the headroom every later
// charge is checked against is the real one. Reset calls it: a run starts there.
func (v *VM) startBudget() {
	v.usage = Usage{}
	v.walks = 0
	v.dropRoots()
	v.measured = false
	v.endPending = false
	v.chargeNext = math.MaxInt64
	if v.limits.MaxMemory > 0 {
		v.chargeNext = 0
	}
}

// Charge charges n bytes for the operation name (core.Charge; the sizes are in core/footprint.go) BEFORE the allocation
// they pay for (core.VM). Every charge counts in Usage.Allocated. Without a limit the check point is never reached:
// a charge is one add and one compare. With a limit, reaching it runs memoryCheck, which measures what the run holds
// and refuses with the fatal memory_limit a run holding more than MaxMemory, or a charge that cannot fit — before
// the make, so nothing is allocated.
func (v *VM) Charge(name string, n int64) error {
	if v.charge(n) {
		return v.memoryCheck(name, n)
	}
	return nil
}

// charge is Charge's fast path, small enough to inline into the dispatch loop: it counts n and answers whether the
// check point is reached (then the caller runs memoryCheck(name, n)).
func (v *VM) charge(n int64) bool {
	v.usage.Allocated += n
	return v.usage.Allocated >= v.chargeNext
}

// memoryCheck runs when the bytes charged reach chargeNext, n being the charge (already counted) that reached it, for
// the operation name; only with a limit. It measures what the run holds (measureHeld, recorded in Usage.PeakHeld); a
// run holding more than MaxMemory is stopped with the fatal memory_limit; a charge that does not fit what is left
// (MaxMemory − held) is refused with it — taken back off Allocated: never made —; otherwise the next check is set by
// the pacing: at most what is left after n further on, but at least the floor (pacingFloor). So chargeNext is never
// further than max(headroom, floor) past the point a check left Allocated at: a single charge that cannot fit always
// reaches a check, and what passes between two checks unmeasured is at most the floor past the limit.
//
//go:noinline
func (v *VM) memoryCheck(name string, n int64) error {
	limit := v.limits.MaxMemory
	held := v.measureHeld()
	// the measurement saw the run before the request n is made: recorded as taken there, so the end measurement
	// (measureAtEnd) still runs when the run's last request passed this check and nothing was charged after it
	v.measuredAt = v.usage.Allocated - n
	if held > limit {
		v.usage.Allocated -= n // never made
		return errs.NewMemoryLimitError(fmt.Sprintf("(%s) the run holds about %d bytes, more than %d (MaxMemory)",
			name, held, limit))
	}
	if n > limit-held {
		v.usage.Allocated -= n // never made
		return errs.NewMemoryLimitError(fmt.Sprintf("(%s) the run would hold more than %d bytes (MaxMemory): a request of %d bytes",
			name, limit, n))
	}
	interval := max(pacingFactor*held, pacingMinInterval, limit/pacingFloorDiv)
	interval = max(min(interval, limit-held-n), pacingFloor(limit))
	v.chargeNext = v.usage.Allocated + interval
	return nil
}

// pacingFloor is the least interval between two checks under the limit (see pacingFactor): MaxMemory / 64, at least
// 64 KB.
func pacingFloor(limit int64) int64 {
	return max(pacingFloorMin, limit/pacingNearDiv)
}

// measureHeld measures what the run holds now, in bytes (core.HeldWalker: estimated, a shared body counted once),
// and records it in Usage.PeakHeld. The roots are everything the run can still reach: the globals, the operand stack
// up to sp (every live frame's locals and operands), every live frame's closure, captured cells, deferred calls with
// their arguments and in-flight error, the modules initialised in the run, the error being raised, and what the
// natives in progress keep across their callbacks (PushRoot). A slot the run vacated is cleared (the VM drops every reference it leaves), so it holds
// nothing the walk would miss.
func (v *VM) measureHeld() int64 {
	w := &v.walker
	w.Begin(v.static)
	w.AddValues(v.globals)
	w.AddValues(v.stack[:v.sp])
	for i := 0; i < v.framesIndex; i++ {
		f := &v.frames[i]
		w.AddClosure(f.fn)
		for _, fv := range f.freeVars {
			w.AddCell(fv)
		}
		for j := range f.defers {
			d := &f.defers[j]
			w.AddBytes(deferredSize + int64(len(d.args))*core.ValueSize)
			w.Add(d.fn)
			w.AddValues(d.args)
		}
		w.Add(f.inFlightErr)
	}
	w.AddValues(v.modules)
	for _, r := range v.roots {
		switch {
		case r.vs != nil:
			w.AddValues(*r.vs)
		case r.v != nil:
			w.Add(*r.v)
		default:
			w.AddValues(r.fixed)
		}
	}
	var raised interface{ KavunValue() core.Value }
	if v.err != nil && errors.As(v.err, &raised) {
		w.Add(raised.KavunValue())
	}
	held := w.Held()
	v.walks++
	v.measured = true
	v.measuredAt = v.usage.Allocated
	v.usage.PeakHeld = max(v.usage.PeakHeld, held)
	return held
}

// measureAtEnd measures what a run with a limit left when it ended, unless nothing was charged since the last
// measurement (which then measured at least as much) — so Usage.PeakHeld covers the end state too, whether or not a
// check ran after the run's first charge (the calibration run: a generous limit reaches none). Run marks it due as
// it returns (endPending); the first Usage call after the run makes it.
func (v *VM) measureAtEnd() {
	if v.limits.MaxMemory > 0 && (!v.measured || v.usage.Allocated != v.measuredAt) && v.static != nil {
		v.measureHeld()
	}
}

// root is a native's values in progress (core.VM.PushRoot): a slice read through vs, a slice filled in place, or one
// value read through v.
type root struct {
	vs    *[]core.Value
	fixed []core.Value
	v     *core.Value
}

// PushRoot makes *vs part of what the run holds until the matching PopRoot (core.VM): a native keeping values across
// its callbacks registers them for the duration of the call. Always kept, with or without a limit — one append.
func (v *VM) PushRoot(vs *[]core.Value) {
	v.roots = append(v.roots, root{vs: vs})
}

// PushRootFixed is PushRoot for a slice filled in place (its length fixed while it is pushed).
func (v *VM) PushRootFixed(vs []core.Value) {
	v.roots = append(v.roots, root{fixed: vs})
}

// PushRootValue is PushRoot for one value.
func (v *VM) PushRootValue(p *core.Value) {
	v.roots = append(v.roots, root{v: p})
}

// PopRoot ends the innermost PushRoot / PushRootValue, dropping its reference.
func (v *VM) PopRoot() {
	if n := len(v.roots); n > 0 {
		v.roots[n-1] = root{}
		v.roots = v.roots[:n-1]
	}
}

// dropRoots ends every PushRoot still registered (Reset, the end of a run on any path): a native pops its own on
// every exit, so this only drops what a contained panic left behind.
func (v *VM) dropRoots() {
	clear(v.roots)
	v.roots = v.roots[:0]
}
