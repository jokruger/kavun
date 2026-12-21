package core

import (
	"time"

	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

// The calendar enums: builtin enums of the module calendar (stdlib/calendar), declared here because the date and
// time members answer and take them and core never imports a module. Each is named by its module and its own name
// (`calendar.month`): that name stands in every type position with no import, and a script reaches the elements
// through the module (`calendar := import("calendar")`, then `calendar.month.january`).

// A month of the year, January to December: what a date's and a time's `month()` answers.
//
// ```go
// d"2026-12-19".month()                          // => calendar.month.december
// calendar := import("calendar")
// d"2026-12-19".month() == calendar.month.december   // => true
// ```
//
// ## Overview
//
// `calendar.month` is a builtin enum of the module [calendar](kavun:module/calendar): a closed set of named
// elements in calendar order, January first, each carrying a value — its number, quarter and names, below
// ([enum](kavun:type/enum) describes every enum: its text, its order, its operators). Its name stands in every type position as written, with no import (`calendar.month m`,
// `x is calendar.month`); its elements, its conversion and its other namespace forms are reached through the module:
//
// ```go
// calendar := import("calendar")
// calendar.month m = calendar.month.march
// string(m)                                  // => "march"
// m < calendar.month.april                   // => true — calendar order
// calendar.month("may")                      // => calendar.month.may
// calendar.month_number(m)                   // => 3
// calendar.month_of(12)                      // => calendar.month.december
// d"2026-03-05".month() is calendar.month    // => true
// array(calendar.month).len()                // => 12
// ```
//
// The number of a month is [`calendar.month_number(m)`](kavun:module/calendar/month_number) (1–12) and the month of a
// number [`calendar.month_of(n)`](kavun:module/calendar/month_of); the English name, capitalised, is a date's
// [`month_name()`](kavun:type/date/month_name).
//
// ## The value
//
// Each element's [`value()`](kavun:type/enum/value) is a frozen record:
//
// | field | type | holds |
// | --- | --- | --- |
// | `number` | `int` | 1 (January) … 12 (December), as `calendar.month_number` answers |
// | `short` | `string` | the English abbreviation, as the layout directive `%b` writes it: `"Mar"` |
// | `long` | `string` | the English name, as `%B` writes it: `"March"` |
// | `quarter` | `int` | the calendar quarter, 1 (January to March) … 4 (October to December) |
//
// ```go
// calendar := import("calendar")
// calendar.month.march.value()                       // => {"long": "March", "number": 3, "quarter": 1, "short": "Mar"}
// calendar.month.march.value().long                  // => "March"
// d"2026-11-02".month().value().quarter              // => 4
// array(calendar.month).map(m => m.value().short)[:3]   // => ["Jan", "Feb", "Mar"]
// ```
//
// ## A month from text
//
// [`calendar.parse_month(s)`](kavun:module/calendar/parse_month) reads a month written as text: its element's name,
// its `short` or its `long` form, ignoring case, spaces, `_`, `-`, `/` and `.`. `calendar.month(s)` is the enum's
// exact conversion, the element named `s`.
//
// ```go
// calendar := import("calendar")
// calendar.parse_month("Sep.")                       // => calendar.month.september
// calendar.parse_month("SEPTEMBER")                  // => calendar.month.september
// calendar.month("September")                        // Error: conversion
// ```
//
//kavun:enum calendar.month values=calendarMonthValues january february march april may june july august september october november december
var CalendarMonth *Enum

// calendarMonthValues are calendar.month's values, in calendar order: `{number, short, long, quarter}`, the names as
// the layout directives %b and %B write them.
var calendarMonthValues = func() []Value {
	out := make([]Value, 12)
	for i := range out {
		long := time.Month(i + 1).String()
		out[i] = NewRecordValue(map[string]Value{
			"number":  IntValue(int64(i + 1)),
			"short":   NewStringValue(long[:3]),
			"long":    NewStringValue(long),
			"quarter": IntValue(int64(i/3 + 1)),
		}, true)
	}
	return out
}()

// A day of the week, Monday to Sunday (ISO 8601 order): what a date's and a time's `weekday()` answers.
//
// ```go
// d"2026-12-19".weekday()                        // => calendar.weekday.saturday
// ```
//
// ## Overview
//
// `calendar.weekday` is a builtin enum of the module [calendar](kavun:module/calendar), in ISO 8601 order: Monday
// first, Sunday last ([enum](kavun:type/enum) describes every enum). Its name stands in every type position as
// written, with no import; its elements and namespace forms are reached through the module:
//
// ```go
// calendar := import("calendar")
// w := d"2026-12-19".weekday()
// w == calendar.weekday.saturday             // => true
// w >= calendar.weekday.saturday             // => true — the weekend: Saturday and Sunday come last
// calendar.weekday_number(w)                 // => 6 — Monday is 1 … Sunday is 7 (ISO 8601)
// calendar.weekday_of(1)                     // => calendar.weekday.monday
// calendar.weekday("sunday")                 // => calendar.weekday.sunday
// ```
//
// The number of a weekday is [`calendar.weekday_number(w)`](kavun:module/calendar/weekday_number) (ISO: Monday = 1 …
// Sunday = 7) and the weekday of a number [`calendar.weekday_of(n)`](kavun:module/calendar/weekday_of); the English
// name, capitalised, is a date's [`weekday_name()`](kavun:type/date/weekday_name).
//
// ## The value
//
// Each element's [`value()`](kavun:type/enum/value) is a frozen record:
//
// | field | type | holds |
// | --- | --- | --- |
// | `number` | `int` | the ISO 8601 number, 1 (Monday) … 7 (Sunday), as `calendar.weekday_number` answers |
// | `short` | `string` | the English abbreviation, as the layout directive `%a` writes it: `"Mon"` |
// | `long` | `string` | the English name, as `%A` writes it: `"Monday"` |
//
// ```go
// calendar := import("calendar")
// calendar.weekday.monday.value()                    // => {"long": "Monday", "number": 1, "short": "Mon"}
// d"2026-12-20".weekday().value().short              // => "Sun"
// ```
//
// ## A weekday from text
//
// [`calendar.parse_weekday(s)`](kavun:module/calendar/parse_weekday) reads a weekday written as text: its element's
// name, its `short` or its `long` form, ignoring case, spaces, `_`, `-`, `/` and `.`.
//
// ```go
// calendar := import("calendar")
// calendar.parse_weekday("Thu")                      // => calendar.weekday.thursday
// calendar.parse_weekday("someday", undefined)       // => undefined
// ```
//
//kavun:enum calendar.weekday values=calendarWeekdayValues monday tuesday wednesday thursday friday saturday sunday
var CalendarWeekday *Enum

// calendarWeekdayValues are calendar.weekday's values, in ISO order: `{number, short, long}`, the names as the
// layout directives %a and %A write them.
var calendarWeekdayValues = func() []Value {
	out := make([]Value, 7)
	for i := range out {
		long := time.Weekday((i + 1) % 7).String() // ISO order: Monday first, Go's Sunday (0) last
		out[i] = NewRecordValue(map[string]Value{
			"number": IntValue(int64(i + 1)),
			"short":  NewStringValue(long[:3]),
			"long":   NewStringValue(long),
		}, true)
	}
	return out
}()

// How often an event recurs in a year: a payment, a coupon, a compounding period.
//
// ```go
// calendar := import("calendar")
// calendar.per_year(calendar.frequency.quarterly)   // => 4
// ```
//
// ## Overview
//
// `calendar.frequency` is a builtin enum of the module [calendar](kavun:module/calendar), from the rarest to the
// most frequent ([enum](kavun:type/enum) describes every enum). Its name stands in every type position as written,
// with no import; its elements and namespace forms are reached through the module. A frequency read from
// configuration converts with `calendar.frequency(s)`, which raises for a name that is no element:
//
// ```go
// calendar := import("calendar")
// calendar.frequency f = calendar.frequency("monthly")
// calendar.per_year(f)                       // => 12
// calendar.frequency("fortnightly")          // Error: conversion
// array(calendar.frequency).map(e => e.string())   // => ["annual", "semiannual", "quarterly", "monthly", "weekly", "daily"]
// ```
//
// [`calendar.per_year(f)`](kavun:module/calendar/per_year) is the count of periods a year: exact for `annual` (1),
// `semiannual` (2), `quarterly` (4) and `monthly` (12); the market's conventional 52 for `weekly` and 365 for `daily`,
// which is a compounding count and never the length of a period.
//
// ## The value
//
// Each element's [`value()`](kavun:type/enum/value) is a frozen record with one field, `per_year` (`int`): the count
// `calendar.per_year` answers.
//
// ```go
// calendar := import("calendar")
// calendar.frequency.weekly.value()                  // => {"per_year": 52}
// array(calendar.frequency).map(f => f.value().per_year)   // => [1, 2, 4, 12, 52, 365]
// ```
//
// [`calendar.parse_frequency(s)`](kavun:module/calendar/parse_frequency) reads a frequency's name leniently,
// ignoring case, spaces, `_`, `-`, `/` and `.`: `calendar.parse_frequency("Semi-Annual")` is
// `calendar.frequency.semiannual`.
//
//kavun:enum calendar.frequency values=calendarFrequencyValues annual semiannual quarterly monthly weekly daily
var CalendarFrequency *Enum

// calendarFrequencyValues are calendar.frequency's values, in the enum's order (civil's, from Annual): `{per_year}`.
var calendarFrequencyValues = func() []Value {
	out := make([]Value, 6)
	for i := range out {
		out[i] = NewRecordValue(map[string]Value{"per_year": IntValue(int64(civil.Frequency(i + 1).PerYear()))}, true)
	}
	return out
}()

// The end-of-month rule of a step by whole months or years: what lands where the target month is shorter.
//
// ```go
// calendar := import("calendar")
// d"2026-04-30".add_months(1, calendar.month_step.clamp)            // => date("2026-05-30")
// d"2026-04-30".add_months(1, calendar.month_step.keep_month_end)   // => date("2026-05-31")
// ```
//
// ## Overview
//
// `calendar.month_step` is a builtin enum of the module [calendar](kavun:module/calendar) ([enum](kavun:type/enum)
// describes every enum). A date's and a time's [`add_months`](kavun:type/date/add_months),
// [`add_years`](kavun:type/date/add_years) and [`months_since`](kavun:type/date/months_since) take one, required:
//
// | element | rule |
// | --- | --- |
// | `calendar.month_step.clamp` | keep the day of the month, clamped to the target month's length |
// | `calendar.month_step.keep_month_end` | as `clamp`, and a month-end start stays a month end |
//
// The two differ only when the start is the last day of its month:
//
// ```go
// calendar := import("calendar")
// d"2026-01-31".add_months(1, calendar.month_step.clamp)            // => date("2026-02-28")
// d"2026-02-28".add_months(1, calendar.month_step.clamp)            // => date("2026-03-28")
// d"2026-02-28".add_months(1, calendar.month_step.keep_month_end)   // => date("2026-03-31")
// d"2026-01-31".add_months(1, "clamp")                              // Error: invalid_argument_type
// ```
//
// Its elements hold no value. [`calendar.parse_month_step(s)`](kavun:module/calendar/parse_month_step) reads an
// element's name leniently (`"Keep Month-End"` is `keep_month_end`).
//
//kavun:enum calendar.month_step clamp keep_month_end
var CalendarMonthStep *Enum

// MonthValue answers the element of calendar.month for the month m (1–12).
func MonthValue(m int) Value {
	return CalendarMonth.Element(m - 1)
}

// WeekdayValue answers the element of calendar.weekday for the Go weekday w (Sunday = 0): ISO order puts Monday
// first.
func WeekdayValue(w time.Weekday) Value {
	return CalendarWeekday.Element((int(w) + 6) % 7)
}

// monthStepArg reads an end-of-month rule parameter: an element of calendar.month_step, nothing else (EnumArg). The
// text "last_day", the other common name of the month-end rule, is hinted to keep_month_end.
//
// PURE by contract.
func monthStepArg(name, pos string, a Value) (civil.EOMRule, error) {
	i, err := EnumArg(name, pos, CalendarMonthStep, a)
	if err != nil {
		if e := errs.AsError(err); e != nil && a.Type == value.String && *(*string)(a.Ptr) == "last_day" {
			h := EnumElementHint(CalendarMonthStep, "keep_month_end")
			e.Hint = func() string { return h }
		}
		return 0, err
	}
	if CalendarMonthStep.names[i] == "keep_month_end" {
		return civil.EOMLastDay, nil
	}
	return civil.EOMClamp, nil
}
