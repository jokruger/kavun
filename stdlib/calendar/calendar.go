package calendar

import (
	"fmt"

	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
)

// The calendar's closed sets of names — months, weekdays, frequencies, the end-of-month rule — and their numbers.
//
// The module exports four builtin enums. Their names stand in every type position as written, with no import
// (`calendar.month m`, `x is calendar.weekday`); their elements and the other forms that name an enum — the
// conversion `calendar.month(s)`, `for name, m in calendar.month`, `len`, `keys`, `values`, `s in calendar.month` —
// are reached through the module:
//
// | enum | elements | answered or taken by |
// | --- | --- | --- |
// | [`calendar.month`](kavun:type/calendar.month) | `january` … `december` | `date.month()`, `time.month()` |
// | [`calendar.weekday`](kavun:type/calendar.weekday) | `monday` … `sunday` (ISO 8601 order) | `date.weekday()`, `time.weekday()` |
// | [`calendar.frequency`](kavun:type/calendar.frequency) | `annual`, `semiannual`, `quarterly`, `monthly`, `weekly`, `daily` | [`per_year`](#per_year) |
// | [`calendar.month_step`](kavun:type/calendar.month_step) | `clamp`, `keep_month_end` | `add_months`, `add_years`, `months_since` |
//
// ```go
// calendar := import("calendar")
// d := d"2026-12-19"
// d.month() == calendar.month.december                     // => true
// d.weekday()                                              // => calendar.weekday.saturday
// calendar.weekday_number(d.weekday())                     // => 6
// d"2026-01-31".add_months(1, calendar.month_step.clamp)   // => date("2026-02-28")
// calendar.per_year(calendar.frequency.monthly)            // => 12
// ```
//
// **The module name.** An enum is no value, so the compiler resolves `m.month.january` where it can see that `m` is
// the module: a variable declared `m := import("calendar")` — under any name — and never assigned again (a variable
// of the name declared elsewhere is another variable), or `import("calendar")` written in place. A module variable
// assigned again is refused where an enum is read through it, so are an enum alone as a value (`calendar.month`) and a
// destructuring target naming one (`month, weekday := import("calendar")`); read through a module value the compiler
// cannot see (a parameter, a copy), the module has no member of the enum's name, and the read raises.
//
// ```go
// month_name := m => string(m)
// cal := import("calendar")
// month_name(cal.month.june)                     // => "june"
// import("calendar").weekday.friday              // => calendar.weekday.friday
// ```
//
// **Failures.** A parameter declared an enum takes an element of it only: text raises `invalid_argument_type`, with a
// hint writing the element when the text names one (`calendar.frequency(s)` converts text read at run time). A number
// outside a helper's range raises `invalid_value`.
//
//kavun:module calendar id=value.ModuleCalendar pure

// Answer the number of the month `m`, 1 (January) … 12 (December).
//
// ```go
// calendar := import("calendar")
// calendar.month_number(calendar.month.march)    // => 3
// calendar.month_number(d"2026-08-29".month())   // => 8
// calendar.month_number(3)                       // Error: invalid_argument_type
// ```
//
//kavun:fn month_number slot=0 pure func(calendar.month m) int
func calendarMonthNumber(_ core.VM, args []core.Value) (core.Value, error) {
	i, err := core.EnumArg("calendar.month_number", "m", core.CalendarMonth, args[0])
	if err != nil {
		return core.Undefined, err
	}
	return core.IntValue(int64(i + 1)), nil
}

// Answer the month numbered `n`, 1 (January) … 12 (December).
//
// ```go
// calendar := import("calendar")
// calendar.month_of(1)     // => calendar.month.january
// calendar.month_of(12)    // => calendar.month.december
// calendar.month_of(13)    // Error: invalid_value
// calendar.month_of("1")   // Error: invalid_argument_type
// ```
//
//kavun:fn month_of slot=1 pure func(int n) calendar.month
func calendarMonthOf(_ core.VM, args []core.Value) (core.Value, error) {
	n, err := numberArg("calendar.month_of", args[0], 12)
	if err != nil {
		return core.Undefined, err
	}
	return core.MonthValue(n), nil
}

// Answer the ISO 8601 number of the weekday `w`, 1 (Monday) … 7 (Sunday).
//
// ```go
// calendar := import("calendar")
// calendar.weekday_number(calendar.weekday.monday)   // => 1
// calendar.weekday_number(d"2026-12-20".weekday())   // => 7 — a Sunday
// ```
//
//kavun:fn weekday_number slot=2 pure func(calendar.weekday w) int
func calendarWeekdayNumber(_ core.VM, args []core.Value) (core.Value, error) {
	i, err := core.EnumArg("calendar.weekday_number", "w", core.CalendarWeekday, args[0])
	if err != nil {
		return core.Undefined, err
	}
	return core.IntValue(int64(i + 1)), nil
}

// Answer the weekday of the ISO 8601 number `n`, 1 (Monday) … 7 (Sunday).
//
// ```go
// calendar := import("calendar")
// calendar.weekday_of(1)   // => calendar.weekday.monday
// calendar.weekday_of(7)   // => calendar.weekday.sunday
// calendar.weekday_of(0)   // Error: invalid_value — Sunday is 7
// ```
//
//kavun:fn weekday_of slot=3 pure func(int n) calendar.weekday
func calendarWeekdayOf(_ core.VM, args []core.Value) (core.Value, error) {
	n, err := numberArg("calendar.weekday_of", args[0], 7)
	if err != nil {
		return core.Undefined, err
	}
	return core.CalendarWeekday.Element(n - 1), nil
}

// Answer how many periods a year the frequency `f` has: the compounding count of a rate.
//
// `annual`, `semiannual`, `quarterly` and `monthly` are exact (1, 2, 4, 12); `weekly` and `daily` answer the market's
// conventional 52 and 365, a compounding count that is never the length of a period.
//
// ```go
// calendar := import("calendar")
// calendar.per_year(calendar.frequency.monthly)              // => 12
// calendar.per_year(calendar.frequency.daily)                // => 365
// calendar.per_year(calendar.frequency("semiannual"))        // => 2 — text read at run time
// calendar.per_year("monthly")                               // Error: invalid_argument_type
// ```
//
//kavun:fn per_year slot=4 pure func(calendar.frequency f) int
func calendarPerYear(_ core.VM, args []core.Value) (core.Value, error) {
	i, err := core.EnumArg("calendar.per_year", "f", core.CalendarFrequency, args[0])
	if err != nil {
		return core.Undefined, err
	}
	return core.IntValue(int64(civil.Frequency(i + 1).PerYear())), nil // the enum's order is civil's, from Annual
}

// numberArg reads the int parameter n of name, which counts 1 … max.
func numberArg(name string, a core.Value, max int64) (int, error) {
	n, err := core.IntArg(name, "n", a)
	if err != nil {
		return 0, err
	}
	if n < 1 || n > max {
		return 0, errs.NewInvalidValueError(fmt.Sprintf("(%s) n %d out of range 1 … %d", name, n, max))
	}
	return int(n), nil
}
