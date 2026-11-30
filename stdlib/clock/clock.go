package clock

import (
	"time"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
)

// The world's time: the current instant, the distance to one, and waiting.
//
// It is the only place a script reads the wall clock, so it needs a grant.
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
// **Arguments.** `since` and `until` take anything that converts to a `time`, read as `x.time()` reads it: a
// `time` as-is, a `date` at midnight UTC, an `int`, `float` or `decimal` as unix seconds, time text (`string` or
// `runes`). `sleep` takes an `int` duration in nanoseconds, read as `x.int()` reads it (a `float` truncates).
//
// **Failures.** An argument that does not convert to `time` (`since`, `until`) — text that does not parse
// included — or to an `int` duration (`sleep`) raises kind `invalid_argument_type`; a wrong count,
// `wrong_num_arguments`.
//
//kavun:module clock id=value.ModuleClock impure

// Answer the current instant, in UTC.
//
//kavun:fn now slot=0 impure () -> time
func clockNow(_ core.VM, args []core.Value) (core.Value, error) {
	return core.NewTimeValue(time.Now().UTC()), nil
}

// Answer the duration from `t` to now, in nanoseconds; `t` is anything that converts to a `time`, read
// as `x.time()` reads it.
//
// ```go
// clock := import("clock")
// clock.since(0) > 0                              // => true — an int is unix seconds
// clock.since("2000-01-01T00:00:00Z") > 0         // => true
// clock.since(d"2000-01-01") > 0                  // => true
// clock.since(b"2000")                            // Error: invalid_argument_type
// ```
//
//kavun:fn since slot=1 impure (t) -> int
func clockSince(_ core.VM, args []core.Value) (core.Value, error) {
	t, ok := args[0].AsTime()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("clock.since", "first", "time(compatible)", args[0].TypeName())
	}
	return core.IntValue(int64(time.Since(t))), nil
}

// Answer the duration from now to `t`, in nanoseconds; `t` is anything that converts to a `time`, read
// as `x.time()` reads it.
//
// ```go
// clock := import("clock")
// clock.until(0) < 0                              // => true — the epoch is in the past
// clock.until("2000-01-01T00:00:00Z".time()) < 0  // => true
// ```
//
//kavun:fn until slot=2 impure (t) -> int
func clockUntil(_ core.VM, args []core.Value) (core.Value, error) {
	t, ok := args[0].AsTime()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("clock.until", "first", "time(compatible)", args[0].TypeName())
	}
	return core.IntValue(int64(time.Until(t))), nil
}

// Wait `d` nanoseconds, an `int` duration (`clock.sleep(2.seconds())`) read as `x.int()` reads it (a `float`
// truncates); zero or a negative duration returns at once.
//
// ```go
// clock := import("clock")
// clock.sleep(0)                                  // => undefined
// clock.sleep(-1.seconds())                       // => undefined
// ```
//
//kavun:fn sleep slot=3 impure (d) -> undefined
func clockSleep(_ core.VM, args []core.Value) (core.Value, error) {
	d, ok := args[0].AsInt()
	if !ok {
		return core.Undefined, errs.NewInvalidArgumentTypeError("clock.sleep", "first", "int(compatible)", args[0].TypeName())
	}
	time.Sleep(time.Duration(d))
	return core.Undefined, nil
}
