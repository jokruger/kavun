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
// `calendar.month` is a builtin enum of the module [calendar](kavun:module/calendar): a fixed set of names in
// calendar order, January first ([enum](kavun:type/enum) describes every enum: its text, its order, its operators,
// its keys). Its name stands in every type position as written, with no import (`calendar.month m`,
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
// len(calendar.month)                        // => 12
// ```
//
// The number of a month is [`calendar.month_number(m)`](kavun:module/calendar/month_number) (1–12) and the month of a
// number [`calendar.month_of(n)`](kavun:module/calendar/month_of); the English name, capitalised, is a date's
// [`month_name()`](kavun:type/date/month_name).
//
//kavun:enum calendar.month january february march april may june july august september october november december
var CalendarMonth *Enum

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
//kavun:enum calendar.weekday monday tuesday wednesday thursday friday saturday sunday
var CalendarWeekday *Enum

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
// keys(calendar.frequency)                   // => ["annual", "semiannual", "quarterly", "monthly", "weekly", "daily"]
// ```
//
// [`calendar.per_year(f)`](kavun:module/calendar/per_year) is the count of periods a year: exact for `annual` (1),
// `semiannual` (2), `quarterly` (4) and `monthly` (12); the market's conventional 52 for `weekly` and 365 for `daily`,
// which is a compounding count and never the length of a period.
//
//kavun:enum calendar.frequency annual semiannual quarterly monthly weekly daily
var CalendarFrequency *Enum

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
