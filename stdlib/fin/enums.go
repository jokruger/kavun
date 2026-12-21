package fin

import (
	"github.com/jokruger/kavun/core"
)

// The fin enums: builtin enums of the module, declared here and registered as Kavun's own (internal/builtinenum: no
// extension, no host version, carried in bytecode by reference). Each is named by the module and its own name
// (`fin.day_count`): that name stands in every type position with no import, and a script reaches the elements
// through the module (`fin := import("fin")`, then `fin.day_count.act_360`). The readers are tables.go's timingArg,
// bandingArg and dayCountArg.

// When an annuity's payments fall in their period: at its end (`arrears`) or at its start (`advance`).
//
// ```go
// fin := import("fin")
// fin.payment(0.005d, 60, 25000, 0, fin.timing.arrears, 2, rounding.half_even)   // => -483.32d
// fin.payment(0.005d, 60, 25000, 0, fin.timing.advance, 2, rounding.half_even)   // => -480.92d
// ```
//
// ## Overview
//
// `fin.timing` is a builtin enum of the module [fin](kavun:module/fin) ([enum](kavun:type/enum) describes every
// enum). Every time-value-of-money and schedule function takes one, required — `payment`, `present_value`,
// `future_value`, `periods`, `rate`, `annuity_factor_pv`, `annuity_factor_fv`, `balance`, `charge_part`,
// `principal_part`:
//
// | element | payments fall | spreadsheet `type` |
// | --- | --- | --- |
// | `fin.timing.arrears` | at the end of each period (an ordinary annuity: a loan) | `0` |
// | `fin.timing.advance` | at the start of each period (an annuity due: a lease, rent) | `1` |
//
// Its name stands in every type position as written, with no import (`fin.timing t`, `x is fin.timing`); its
// elements and namespace forms are reached through the module; they hold no value. A timing read from configuration
// converts with `fin.timing(s)`, which raises for a name that is no element, or with
// [`fin.parse_timing(s)`](kavun:module/fin/parse_timing), which ignores case and separators and takes a default:
//
// ```go
// fin := import("fin")
// fin.timing t = fin.timing("advance")
// t                                                              // => fin.timing.advance
// fin.annuity_factor_pv(0.05d, 10, t, 4, rounding.half_even)     // => 8.1078d
// fin.timing("end")                                              // Error: conversion
// fin.payment(0.005d, 60, 25000, 0, "arrears", 2, rounding.half_even)   // Error: invalid_argument_type
// ```
//
//kavun:enum fin.timing arrears advance
var Timing *core.Enum

// How a tiered table prices an amount: the band it lands in applies to all of it (`whole`), or each slice at its own
// band's rate (`marginal`).
//
// ```go
// fin := import("fin")
// tr := fin.tiered_rates("0:0.005, 1000:0.007, 10000:0.009")
// tr.charge(15000, fin.banding.whole, 2, rounding.half_even)      // => 135.00d — all of it at the 10000 band's rate
// tr.charge(15000, fin.banding.marginal, 2, rounding.half_even)   // => 113.00d — 5.00 + 63.00 + 45.00
// ```
//
// ## Overview
//
// `fin.banding` is a builtin enum of the module [fin](kavun:module/fin) ([enum](kavun:type/enum) describes every
// enum). The amount-banded tables' members take one, required, as their `rule`: a
// [`fin.tiered_rates`](kavun:type/fin.tiered_rates)' `charge`, `rate`, `charge_parts` and `accrue`, a
// [`fin.tiered_charges`](kavun:type/fin.tiered_charges)' `charge` and `charge_parts`:
//
// | element | rule |
// | --- | --- |
// | `fin.banding.whole` | the band the amount lands in applies to all of it (a savings rate) |
// | `fin.banding.marginal` | each slice of the amount at its own band's rate (a tax bracket) |
//
// Its name stands in every type position as written, with no import (`fin.banding b`, `x is fin.banding`); its
// elements and namespace forms are reached through the module; they hold no value.
// [`fin.parse_banding(s)`](kavun:module/fin/parse_banding) reads an element's name leniently:
//
// ```go
// fin := import("fin")
// fin.banding b = fin.banding("marginal")
// b                                                                          // => fin.banding.marginal
// array(fin.banding)                                                         // => [fin.banding.whole, fin.banding.marginal]
// fin.tiered_rates("0:0.01").charge(100, "whole", 2, rounding.half_even)     // Error: invalid_argument_type
// ```
//
//kavun:enum fin.banding whole marginal
var Banding *core.Enum

// A day-count convention: how the days between two dates are counted and over which year length.
//
// ```go
// fin := import("fin")
// fin.days_between(d"2026-02-01", d"2026-03-01", fin.day_count.thirty_360_eurobond)   // => 30
// fin.day_count_name(fin.day_count.act_365)                                          // => "ACT/365"
// fin.parse_day_count("Actual/365 Fixed")                                            // => fin.day_count.act_365
// ```
//
// ## Overview
//
// `fin.day_count` is a builtin enum of the module [fin](kavun:module/fin) ([enum](kavun:type/enum) describes every
// enum). Every day-count parameter takes one, required, as its `convention`: `year_fraction_between`,
// `year_fraction_between_final`, `days_between`, `days_between_final`, `days_in_year`, `xnpv`, `xirr`, and a
// [`fin.dated_rates`](kavun:type/fin.dated_rates)' `accrue_between` and `accrue_parts_between`. The elements, with
// the market name [`fin.day_count_name(c)`](kavun:module/fin/day_count_name) answers:
//
// | element | market name | days over a year of |
// | --- | --- | --- |
// | `fin.day_count.act_360` | `ACT/360` | actual days over 360 |
// | `fin.day_count.act_365` | `ACT/365` | actual days over 365, leap years included (ACT/365 Fixed) |
// | `fin.day_count.act_366` | `ACT/366` | actual days over 366 |
// | `fin.day_count.act_act` | `ACT/ACT` | actual days over each calendar year's own length (ISDA: split at the year end) |
// | `fin.day_count.nl_365` | `NL/365` | actual days without 29 February, over 365 |
// | `fin.day_count.thirty_360_us` | `30U/360` | 30/360 US over 360 |
// | `fin.day_count.thirty_360_bond` | `30B/360` | 30/360 Bond Basis over 360 |
// | `fin.day_count.thirty_360_eurobond` | `30E/360` | 30E/360 Eurobond over 360 |
// | `fin.day_count.thirty_360_german` | `30E3/360` | German 30E/360 over 360 |
// | `fin.day_count.thirty_360_isda` | `30E-ISDA/360` | 30E/360 ISDA over 360: a termination at the end of February counts differently |
//
// Its name stands in every type position as written, with no import (`fin.day_count c`, `x is fin.day_count`); its
// elements and namespace forms are reached through the module.
//
// ## The value
//
// Each element's [`value()`](kavun:type/enum/value) is a frozen record with one field, `market` (`string`): the
// market name `fin.day_count_name` answers.
//
// ```go
// fin := import("fin")
// fin.day_count.act_365.value()                        // => {"market": "ACT/365"}
// fin.day_count.thirty_360_isda.value().market         // => "30E-ISDA/360"
// ```
//
// ## A convention from configuration
//
// Products store a convention by its market name — `"ACT/365F"`, `"30/360 US"`, `"Actual/360"` — and two readers
// convert text:
//
// - [`fin.parse_day_count(s)`](kavun:module/fin/parse_day_count) reads an element's name, its market name and its
// aliases, ignoring case, spaces, `_`, `-`, `/` and `.` (the list is on its entry); any other text answers the
// default when one is passed, else raises `conversion`.
// - `fin.day_count(s)` is the enum's conversion: the element whose name is exactly `s` (`"act_365"`), as for every
// enum; a market name raises `conversion`, and the hint writes `parse_day_count`.
//
// ```go
// fin := import("fin")
// fin.parse_day_count("30/360 US")                     // => fin.day_count.thirty_360_us
// fin.parse_day_count("30/360", undefined)             // => undefined
// fin.day_count("thirty_360_us")                       // => fin.day_count.thirty_360_us
// fin.day_count("30U/360")                             // Error: conversion
// array(fin.day_count).map(fin.day_count_name)         // => ["ACT/360", "ACT/365", "ACT/366", "ACT/ACT", "NL/365", "30U/360", "30B/360", "30E/360", "30E3/360", "30E-ISDA/360"]
// fin.days_between(d"2026-01-01", d"2026-03-01", "ACT/360")   // Error: invalid_argument_type
// ```
//
// Conventions outside the named set (a custom year length, a host-defined name table, a script-defined convention)
// are not available; a stated fraction, [`fin.year_fraction(n, d)`](kavun:module/fin/year_fraction), covers the
// functions that take `f`.
//
//kavun:enum fin.day_count values=dayCountValues act_360 act_365 act_366 act_act nl_365 thirty_360_us thirty_360_bond thirty_360_eurobond thirty_360_german thirty_360_isda
var DayCount *core.Enum
