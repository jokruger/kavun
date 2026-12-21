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
// conversion `calendar.month(s)`, `for m in calendar.month` and `array(calendar.month)`, the elements in
// declaration order — are reached through the module:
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
// **The module name.** The enums are read through the module name, `calendar.month.march`, declared `calendar :=
// import("calendar")` under any name, or through the import written in place, `import("calendar").month.march`. A
// module name is a namespace: it cannot be assigned again or passed on, and every read through it is resolved when
// the script compiles. An enum is no value either: `calendar.month` alone and a destructuring target naming an enum
// (`month, weekday := import("calendar")`) are compile errors. In a type position the enum's name is written with
// no import: `calendar.month m`.
//
// ```go
// month_name := m => string(m)
// cal := import("calendar")
// month_name(cal.month.june)                     // => "june"
// import("calendar").weekday.friday              // => calendar.weekday.friday
// ```
//
// **Text.** `calendar.month(s)` and its siblings are the enums' exact conversions: the element whose name is `s`.
// The parse functions — [`parse_month`](#parse_month), [`parse_weekday`](#parse_weekday),
// [`parse_frequency`](#parse_frequency), [`parse_month_step`](#parse_month_step) — read text leniently, ignoring case,
// spaces, `_`, `-`, `/` and `.`, and also read the `short` and `long` fields of a month's or a weekday's value; with
// a default they answer it for text that names no element.
//
// ```go
// calendar := import("calendar")
// calendar.parse_month("Dec")                              // => calendar.month.december
// calendar.parse_weekday("sat", undefined) != undefined    // => true
// ```
//
// **Failures.** A parameter declared an enum takes an element of it only: text raises `invalid_argument_type`, with a
// hint writing the element when the text names one (`calendar.frequency(s)` converts text read at run time). A number
// outside a helper's range raises `invalid_value`; text a parse function cannot read without a default raises
// `conversion`.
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

// Answer the month the text `s` names, read leniently: the reader of a month stored as text.
//
// The text is compared, ignoring case, spaces, `_`, `-`, `/` and `.`, with each month's name (`"september"`) and the
// `short` and `long` fields of its value (`"Sep"`, `"September"`). Text that names no month answers `default` when one
// is passed — a `calendar.month`, or `undefined` —, else raises `conversion`. `calendar.month(s)` is the enum's exact
// conversion.
//
// ```go
// calendar := import("calendar")
// calendar.parse_month("Mar")                                  // => calendar.month.march
// calendar.parse_month("march")                                // => calendar.month.march
// calendar.parse_month("MARCH")                                // => calendar.month.march
// calendar.parse_month("sep.")                                 // => calendar.month.september
// calendar.parse_month("Marz", undefined)                      // => undefined
// calendar.parse_month("Marz", calendar.month.january)         // => calendar.month.january
// calendar.parse_month("Marz")                                 // Error: conversion
// calendar.parse_month(3)                                      // Error: invalid_argument_type
// ```
//
//kavun:fn parse_month slot=5 pure func(string s[, calendar.month ?default]) calendar.month ?value
func calendarParseMonth(_ core.VM, args []core.Value) (core.Value, error) {
	return monthParser.Call(args)
}

// Answer the weekday the text `s` names, read leniently: the reader of a weekday stored as text.
//
// The text is compared, ignoring case, spaces, `_`, `-`, `/` and `.`, with each weekday's name (`"thursday"`) and the
// `short` and `long` fields of its value (`"Thu"`, `"Thursday"`). Text that names no weekday answers `default` when
// one is passed — a `calendar.weekday`, or `undefined` —, else raises `conversion`.
//
// ```go
// calendar := import("calendar")
// calendar.parse_weekday("Thu")                    // => calendar.weekday.thursday
// calendar.parse_weekday("THURSDAY")               // => calendar.weekday.thursday
// calendar.parse_weekday("thu.")                   // => calendar.weekday.thursday
// calendar.parse_weekday("Thurs", undefined)       // => undefined
// calendar.parse_weekday("Thurs")                  // Error: conversion
// ```
//
//kavun:fn parse_weekday slot=6 pure func(string s[, calendar.weekday ?default]) calendar.weekday ?value
func calendarParseWeekday(_ core.VM, args []core.Value) (core.Value, error) {
	return weekdayParser.Call(args)
}

// Answer the frequency the text `s` names, read leniently: the reader of a frequency stored as text.
//
// The text is compared with each frequency's name ignoring case, spaces, `_`, `-`, `/` and `.`. Text that names no
// frequency answers `default` when one is passed — a `calendar.frequency`, or `undefined` —, else raises
// `conversion`.
//
// ```go
// calendar := import("calendar")
// calendar.parse_frequency("Semi-Annual")                    // => calendar.frequency.semiannual
// calendar.parse_frequency("QUARTERLY")                      // => calendar.frequency.quarterly
// calendar.parse_frequency("fortnightly", undefined)         // => undefined
// calendar.parse_frequency("fortnightly")                    // Error: conversion
// ```
//
//kavun:fn parse_frequency slot=7 pure func(string s[, calendar.frequency ?default]) calendar.frequency ?value
func calendarParseFrequency(_ core.VM, args []core.Value) (core.Value, error) {
	return frequencyParser.Call(args)
}

// Answer the end-of-month rule the text `s` names, read leniently: the reader of a rule stored as text.
//
// The text is compared with each rule's name ignoring case, spaces, `_`, `-`, `/` and `.`. Text that names no rule
// answers `default` when one is passed — a `calendar.month_step`, or `undefined` —, else raises `conversion`.
//
// ```go
// calendar := import("calendar")
// calendar.parse_month_step("Keep Month-End")                 // => calendar.month_step.keep_month_end
// calendar.parse_month_step("CLAMP")                          // => calendar.month_step.clamp
// calendar.parse_month_step("last_day", undefined)            // => undefined
// calendar.parse_month_step("last_day")                       // Error: conversion
// ```
//
//kavun:fn parse_month_step slot=8 pure func(string s[, calendar.month_step ?default]) calendar.month_step ?value
func calendarParseMonthStep(_ core.VM, args []core.Value) (core.Value, error) {
	return monthStepParser.Call(args)
}

// The parse functions' tables: each enum's candidates normalised once (core.EnumParser).
var (
	monthParser     = core.MustEnumParser("calendar.parse_month", core.CalendarMonth, nil)
	weekdayParser   = core.MustEnumParser("calendar.parse_weekday", core.CalendarWeekday, nil)
	frequencyParser = core.MustEnumParser("calendar.parse_frequency", core.CalendarFrequency, nil)
	monthStepParser = core.MustEnumParser("calendar.parse_month_step", core.CalendarMonthStep, nil)
)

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
