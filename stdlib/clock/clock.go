package clock

import (
	"fmt"
	"time"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
)

// The world's time: the current instant, the distance to one, and waiting.
//
// It is the only place a script reads the wall clock, so it needs a grant. `sleep` is cancellable: an abort of the
// run ends the wait at once, and the run with it.
//
// ```go
// clock := import("clock")
// clock.now().in_zone("Europe/Kyiv").format("#datetime")
// start := clock.now()
// clock.sleep(10.milliseconds())
// clock.since(start).in_seconds()     // ≈ 0.01
// ```
//
// Durations are **int members**, not module functions: `30.seconds()`, `1.5.hours()`, `d.in_minutes()`,
// `d.duration_string()`, `"1h30m".nanoseconds()` (see [reference/types/int.md § Durations](kavun:type/int#durations)).
// Construction, parsing, zones, calendar arithmetic and calendar facts are on the `time` and `date` types —
// `time(…)`, `t.in_zone(z)`, `t.add_months(n, rule)`, `t.is_leap_year()`.
//
// **Arguments.** `since` and `until` take a `time` parameter: a `time` only — unix seconds, a `date` and time text
// are converted explicitly (`time(n)`, `time(d)`, `time(s)`). `sleep` takes an `int` parameter, the duration in
// nanoseconds: an `int`, a `byte` or a `bool`; a `float` and text raise whatever their value. See [the parameter
// decides the role](kavun:doc/stdlib#the-parameter-decides-the-role).
//
// **Failures.** An argument the parameter does not read (`since`, `until`: anything but a `time`; `sleep`: a
// `float`, text, a `time`, …) raises kind `invalid_argument_type`; a distance from `since`/`until` that does not fit
// an `int` duration (about ±292 years) raises `invalid_value`; a wrong count, `wrong_num_arguments`.
//
//kavun:module clock id=value.ModuleClock impure

// Answer the current instant, in UTC.
//
//kavun:fn now slot=0 impure func() time
func clockNow(_ core.VM, args []core.Value) (core.Value, error) {
	return core.NewTimeValue(time.Now().UTC()), nil
}

// Answer the duration from `t` to now, in nanoseconds; `t` is a `time` parameter (a `time` only: unix seconds, a
// `date` and time text are converted with `time(x)`).
//
// A distance that does not fit an `int` duration (about ±292 years) raises `invalid_value`.
//
// ```go
// clock := import("clock")
// clock.since(time(0)) > 0                        // => true — unix seconds, converted
// clock.since(t"2000-01-01T00:00:00Z") > 0        // => true
// clock.since(time(d"2000-01-01")) > 0            // => true
// clock.since(0)                                  // Error: invalid_argument_type — hint: convert explicitly: time(n)
// clock.since("2000-01-01T00:00:00Z")             // Error: invalid_argument_type
// clock.since(time(d"0001-01-01"))                // Error: invalid_value
// ```
//
//kavun:fn since slot=1 impure func(time t) int
func clockSince(_ core.VM, args []core.Value) (core.Value, error) {
	t, err := core.TimeArg("clock.since", "t", args[0])
	if err != nil {
		return core.Undefined, err
	}
	return distance("clock.since", t, time.Now())
}

// Answer the duration from now to `t`, in nanoseconds; `t` is a `time` parameter (a `time` only: unix seconds, a
// `date` and time text are converted with `time(x)`).
//
// A distance that does not fit an `int` duration (about ±292 years) raises `invalid_value`.
//
// ```go
// clock := import("clock")
// clock.until(time(0)) < 0                        // => true — the epoch is in the past
// clock.until("2000-01-01T00:00:00Z".time()) < 0  // => true
// clock.until(t"9999-12-31T00:00:00Z")            // Error: invalid_value
// ```
//
//kavun:fn until slot=2 impure func(time t) int
func clockUntil(_ core.VM, args []core.Value) (core.Value, error) {
	t, err := core.TimeArg("clock.until", "t", args[0])
	if err != nil {
		return core.Undefined, err
	}
	now := time.Now()
	return distance("clock.until", now, t)
}

// distance answers to - from as an int duration in nanoseconds. Go's Sub saturates at the duration bounds instead
// of overflowing, so a result is exact only when adding it back lands on to; any other raises invalid_value.
func distance(name string, from, to time.Time) (core.Value, error) {
	d := to.Sub(from)
	if !from.Add(d).Equal(to) {
		return core.Undefined, errs.NewInvalidValueError(fmt.Sprintf("(%s) the duration does not fit an int", name))
	}
	return core.IntValue(int64(d)), nil
}

// Wait `d` nanoseconds, an `int` duration (`clock.sleep(2.seconds())`); zero or a negative duration returns at
// once.
//
// An abort of the run (the host's `VM.Abort`, a `RunContext` deadline or cancel) ends the wait at once and ends the
// run with it: nothing in the script observes it — no `recover()` or `defer` runs, nor any statement after the
// call. See [cancellation](kavun:doc/embedding#cancelling-a-run).
//
// `d` is an `int` parameter: an `int`, a `byte` or a `bool`; a `float` and text raise `invalid_argument_type`
// whatever their value, never truncating.
//
// ```go
// clock := import("clock")
// clock.sleep(0)                                  // => undefined
// clock.sleep(-1.seconds())                       // => undefined
// clock.sleep(0.0)                                // Error: invalid_argument_type
// clock.sleep(1.5)                                // Error: invalid_argument_type
// clock.sleep("0")                                // Error: invalid_argument_type
// ```
//
//kavun:fn sleep slot=3 impure func(int d) undefined
func clockSleep(vm core.VM, args []core.Value) (core.Value, error) {
	d, err := core.IntArg("clock.sleep", "d", args[0])
	if err != nil {
		return core.Undefined, err
	}
	if d <= 0 {
		return core.Undefined, nil
	}
	timer := time.NewTimer(time.Duration(d))
	select {
	case <-timer.C:
		return core.Undefined, nil
	case <-vm.Context().Done():
		timer.Stop()
		return core.Undefined, core.ErrAborted
	}
}
