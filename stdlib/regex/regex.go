package regex

import (
	"regexp"
	"strings"

	"github.com/jokruger/kavun/core"
)

// Helpers for the [`regex`](kavun:type/regex) type: escaping text into a pattern, and patterns for the text Kavun's
// own conversions read.
//
// A pattern is a value of the builtin type `regex` — written as the literal `re"…"` when it is a constant, built by
// the conversion [`regex(s)`](kavun:type/regex) when it is made at run time — and matched by its members ([`has_match`](kavun:type/regex/has_match), [`match_first`](kavun:type/regex/match_first),
// [`replace`](kavun:type/regex/replace), …). The module holds what is not a pattern's member: one function and a few
// ready patterns.
//
// | name | what |
// | --- | --- |
// | [`escape(s)`](#escape) | `s` with every pattern metacharacter escaped, to match `s` exactly inside a pattern |
// | [`int`](#int) | the text `int(s)` reads |
// | [`number`](#number) | the finite number text `float(s)` and `decimal(s)` both read |
// | [`date`](#date) | the text `date(s)` reads |
// | [`time`](#time) | the text `time(s)` reads, every form of the canonical grammar |
// | [`uuid`](#uuid) | the text `uuid(s)` reads, the four spellings, the hex digits in either case |
//
// The module is bound as `re`. The literal `re"…"` is read by its prefix — `re` directly followed by a quote — so the
// variable `re` and the literal live side by side in one script. Bound as `regex`, the name would shadow the
// conversion `regex(s)` in that script (the literal and the member form `s.regex()` stay available either way).
//
// ```go
// re := import("regex")
// re"[0-9]+".match_first("v12").text                        // => "12"
// version := "v1.2+"
// regex(f"^{re.escape(version)}$").is_full_match("v1.2+")   // => true
// regex(f"^{re.escape(version)}$").is_full_match("v1.22")   // => false
// re.date.match_all("from 2026-01-31 to 2026-02-28").map(m => m.text)   // => ["2026-01-31", "2026-02-28"]
// ```
//
// The constants are unanchored and have no `\b`: `has_match` and `match_all` find the text inside a longer one, and
// [`is_full_match`](kavun:type/regex/is_full_match) asks whether the whole text is one. Each matches exactly the text
// its conversion reads, except for range and calendar: a match may still fail the conversion (`2026-02-30` is no
// day, `99999999999999999999` is past `int`, `1e999` past `float`, `1e-25` past the scale of `decimal`). A constant is a building block too — its
// source is `string(re.int)`:
//
// ```go
// re := import("regex")
// amount := regex(f"^(?P<n>{re.number}) (?P<cur>[A-Z]{{3}})$")
// m := amount.match_full("12.50 EUR")
// [decimal(m.names.n.text), m.names.cur.text]   // => [12.50d, "EUR"]
// ```
//
// **Failures.** `escape` given a value that is not text raises `invalid_argument_type`.
//
//kavun:module regex id=value.ModuleRegex pure

// The pattern of the text `int(s)` reads.
//
// An optional sign and decimal digits, leading zeros allowed (`7`, `+7`, `-007`); no underscores, no base prefix,
// no surrounding space. Its source:
//
// ```text
// [+-]?[0-9]+
// ```
//
// ```go
// re := import("regex")
// [re.int.is_full_match("-007"), re.int.is_full_match("1_000"), re.int.is_full_match("1.5")]   // => [true, false, false]
// re.int.match_all("x=12, y=-3").map(m => int(m.text))   // => [12, -3]
// ```
//
// A match past the int range (`99999999999999999999`) still fails `int(s)`.
//
//kavun:const regex int
var constInt = core.RegexValue(regexp.MustCompile(`[+-]?[0-9]+`))

// The pattern of the finite number text both `float(s)` and `decimal(s)` read.
//
// An optional sign, digits with an optional fraction (`1`, `1.5`, `.5`, `1.`), an optional exponent in either case
// (`1e3`, `1E-3`); not the words `inf` and `nan`, which only `float(s)` reads. Its source:
//
// ```text
// [+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?
// ```
//
// ```go
// re := import("regex")
// [re.number.is_full_match("-1.5e3"), re.number.is_full_match(".5"), re.number.is_full_match("inf"), re.number.is_full_match("1,5")]   // => [true, true, false, false]
// re.number.match_all("w 1.25 h 3").map(m => decimal(m.text))   // => [1.25d, 3d]
// ```
//
// A match past the range of the conversion still fails it: `1e999` is past `float` (and `decimal`), and `1e-25` —
// which `float(s)` reads — is past `decimal`'s scale of 19 fraction digits.
//
//kavun:const regex number
var constNumber = core.RegexValue(regexp.MustCompile(`[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?`))

// The pattern of the text `date(s)` reads.
//
// `YYYY-MM-DD`, every field fixed width. Its source:
//
// ```text
// [0-9]{4}-[0-9]{2}-[0-9]{2}
// ```
//
// ```go
// re := import("regex")
// [re.date.is_full_match("2026-01-31"), re.date.is_full_match("2026-1-31")]   // => [true, false]
// re.date.match_first("due 2026-01-31.").text   // => "2026-01-31"
// ```
//
// A match that is no day of the calendar (`2026-02-30`, `2026-13-01`) still fails `date(s)`.
//
//kavun:const regex date
var constDate = core.RegexValue(regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}`))

// The pattern of the text `time(s)` reads, every form of its canonical grammar.
//
// A date `YYYY-MM-DD`; optionally `T` or a space and a clock `HH:MM`, `HH:MM:SS` or `HH:MM:SS.f` with 1 to 9
// fraction digits; optionally a zone `Z`, `±HH:MM` or `±HHMM` (the grammar is on [the time page](kavun:type/time)).
// Its source:
//
// ```text
// [0-9]{4}-[0-9]{2}-[0-9]{2}(?:[T ][0-9]{2}:[0-9]{2}(?::[0-9]{2}(?:\.[0-9]{1,9})?)?)?(?:Z|[+-][0-9]{2}:?[0-9]{2})?
// ```
//
// ```go
// re := import("regex")
// [re.time.is_full_match("2026-01-31T12:30:05.25+02:00"), re.time.is_full_match("2026-01-31 12:30"), re.time.is_full_match("2026-01-31T12")]   // => [true, true, false]
// re.time.match_first("at 2026-01-31T12:30Z, done").text   // => "2026-01-31T12:30Z"
// ```
//
// A match whose fields are out of range (`25:00`, an offset `+24:00`, `2026-02-30`) still fails `time(s)`.
//
//kavun:const regex time
var constTime = core.RegexValue(regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}(?:[T ][0-9]{2}:[0-9]{2}(?::[0-9]{2}(?:\.[0-9]{1,9})?)?)?(?:Z|[+-][0-9]{2}:?[0-9]{2})?`))

// The pattern of the text `uuid(s)` reads, its hex digits in either case.
//
// The canonical 8-4-4-4-12 hex digits, the same in braces `{…}` or after a lower-case `urn:uuid:`, or 32 hex digits.
// Its source:
//
// ```text
// \{[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}\}|(?:urn:uuid:)?[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}|[0-9A-Fa-f]{32}
// ```
//
// ```go
// re := import("regex")
// [re.uuid.is_full_match("{6BA7B810-9DAD-11D1-80B4-00C04FD430C8}"), re.uuid.is_full_match("6ba7b8109dad11d180b400c04fd430c8"), re.uuid.is_full_match("6ba7b810-9dad")]   // => [true, true, false]
// uuid(re.uuid.match_first("id=urn:uuid:6ba7b810-9dad-11d1-80b4-00c04fd430c8;").text)   // => uuid("6ba7b810-9dad-11d1-80b4-00c04fd430c8")
// ```
//
//kavun:const regex uuid
var constUUID = core.RegexValue(regexp.MustCompile(`\{[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}\}|(?:urn:uuid:)?[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}|[0-9A-Fa-f]{32}`))

// Answer `s` with every pattern metacharacter (`\.+*?()|[]{}^$`) escaped by a backslash, so that the result, as a
// pattern, matches exactly the text `s`.
//
// `s` is a `string`. It is how text from data enters a pattern: `regex(f"^{re.escape(name)}$")` matches the text
// `name` and nothing else, whatever it holds — with two limits:
//
// - The escaping holds outside a character class only: `-` is not escaped, so inside `[…]` the escaped text can
// still form a range (`[{re.escape("a-z")}]` is the class `a` to `z`).
// - A pattern must be valid UTF-8, so text holding undecodable octets cannot become one: `re.escape` answers it with
// the octets kept, and `regex(…)` of the result raises `conversion`.
//
// ```go
// re := import("regex")
// re.escape("v1.2+")                                   // => "v1\\.2\\+"
// v := "v1.2+"
// regex(f"^{re.escape(v)}$").is_full_match("v1.2+")    // => true
// regex(f"^{v}$").is_full_match("v1x22")               // => true — unescaped, . and + are metacharacters
// regex(f"^{re.escape(v)}$").is_full_match("v1x22")    // => false
// regex(re.escape("a\xffb"))                          // Error: conversion
// ```
//
//kavun:fn escape slot=0 pure func(string s) string
func regexEscape(vm core.VM, args []core.Value) (core.Value, error) {
	s, err := core.TextArg("regex.escape", "s", args[0])
	if err != nil {
		return core.Undefined, err
	}
	// QuoteMeta's result: a backslash before each special octet
	n := len(s)
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(`\.+*?()|[]{}^$`, s[i]) >= 0 {
			n++
		}
	}
	if err := core.Charge(vm, "regex.escape", core.StringFootprint(n)); err != nil {
		return core.Undefined, err
	}
	return core.NewStringValue(regexp.QuoteMeta(s)), nil
}
