package fin

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jokruger/dec128"
	"github.com/jokruger/dec128/state"
	"github.com/jokruger/fin128"
	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/fin128/daycount"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/fspec"
	"github.com/jokruger/kavun/internal/hint"
	"github.com/jokruger/kavun/internal/text"
)

// Shared machinery of the fin module's types (fin.year_fraction and the four rate/charge tables) and functions:
// the single fin128 → Kavun error translation, the argument readers the table members share with the module, and
// the band ↔ record codec the table constructors and bands() use.

// Error is the one translation point from a fin128 or dec128 error to a Kavun error, for the fin module's
// functions and its types' members alike. ctx names the operation ("fin.payment", "charge").
func Error(ctx string, err error) error {
	msg := strings.TrimPrefix(err.Error(), "fin128: ")
	switch {
	case errors.Is(err, state.DivisionByZero.Error()):
		return errs.NewDivisionByZeroError()
	case errors.Is(err, fin128.ErrSyntax):
		return errs.NewConversionError("string", ctx, msg)
	case errors.Is(err, fin128.ErrRoundingUnset), errors.Is(err, fin128.ErrNotBuilt), errors.Is(err, fin128.ErrTiming),
		errors.Is(err, fin128.ErrRule), errors.Is(err, fin128.ErrSolverSpec):
		// the binding validates all of these before calling fin128: reaching one is a defect, not a script fault
		return errs.NewInternalError(fmt.Sprintf("(%s) unexpected %v", ctx, err))
	case errors.Is(err, fin128.ErrBracket):
		// the solver found no root in its bracket: a miss of the data, not a misuse — fin.brackets tests it first
		return errs.NewNotFoundError(ctx, msg)
	}
	return errs.NewInvalidValueError(fmt.Sprintf("(%s) %s", ctx, msg))
}

// atMiss is Error for a dated table's at(on) without a fallback: a date before the first band (fin128.ErrNoBand)
// is the miss of a selection — not_found, its hint naming the fallback (self is the receiver as the hint spells
// it, "dr" or "dc"); any other error is Error's. apply keeps Error's reading: its fallback is an input rate.
func atMiss(ctx, self string, err error) error {
	if !errors.Is(err, fin128.ErrNoBand) {
		return Error(ctx, err)
	}
	e := errs.NewNotFoundError(ctx, strings.TrimPrefix(err.Error(), "fin128: "))
	e.Hint = func() string { return hint.Fit("pass a fallback: " + self + ".at(on, fallback)") }
	return e
}

// isNoBand reports whether err is a tiered table's miss: no band covers the amount (fin128.ErrNoBand).
func isNoBand(err error) bool {
	return errors.Is(err, fin128.ErrNoBand)
}

// bandMiss is Error for a tiered table's band(amount) without a default: an amount no band covers (a negative one —
// the bands start at zero) is the miss of a selection, not_found, its hint naming the default; any other error is
// Error's.
func bandMiss(ctx string, err error) error {
	if !isNoBand(err) {
		return Error(ctx, err)
	}
	e := errs.NewNotFoundError(ctx, strings.TrimPrefix(err.Error(), "fin128: "))
	e.Hint = func() string { return hint.Fit("pass a default: t.band(amount, undefined)") }
	return e
}

// decimal answers a fin128 (value, error) pair as a Kavun decimal or the translated error.
func decimal(ctx string, d dec128.Dec128, err error) (core.Value, error) {
	if err != nil {
		return core.Undefined, Error(ctx, err)
	}
	return core.DecimalResult(ctx, d)
}

// dayCountNames are the market names of fin.day_count's elements, in the enum's order (DayCount): what
// fin.day_count_name answers, each the canonical name of fin128's frozen table (daycount.Names) for the element's
// convention (dayCounts).
var dayCountNames = [...]string{
	"ACT/360", "ACT/365", "ACT/366", "ACT/ACT", "NL/365", "30U/360", "30B/360", "30E/360", "30E3/360", "30E-ISDA/360",
}

// dayCounts are fin.day_count's conventions, in the enum's order: each element's market name read by fin128's frozen
// table, so the binding names no convention of its own.
var dayCounts = func() (out [len(dayCountNames)]daycount.Convention) {
	for i, name := range dayCountNames {
		c, ok := daycount.ByName(name)
		if n, named := c.Name(); !ok || !named || n != name {
			panic("fin: " + name + " is no canonical day-count name of fin128")
		}
		out[i] = c
	}
	return out
}()

// dayCountArg reads a day-count convention parameter: an element of fin.day_count, nothing else (core.EnumArg). Text
// that fin.parse_day_count reads — a market name, `"ACT/365F"` — is hinted to the element it names.
//
// PURE by contract.
func dayCountArg(ctx, pos string, v core.Value) (daycount.Convention, error) {
	i, err := dayCountIndex(ctx, pos, v)
	if err != nil {
		return daycount.Convention{}, err
	}
	return dayCounts[i], nil
}

// dayCountIndex reads a fin.day_count parameter as the element's position: core.EnumArg, whose refusal of a string
// that is a market name or an alias parseDayCount reads gets the hint naming the element it reads as.
func dayCountIndex(ctx, pos string, v core.Value) (int, error) {
	i, err := core.EnumArg(ctx, pos, DayCount, v)
	if err != nil {
		if e := errs.AsError(err); e != nil && e.Hint == nil && v.Type == value.String {
			if j, ok := parseDayCount(*(*string)(v.Ptr)); ok {
				h := core.EnumElementHint(DayCount, DayCount.Names()[j])
				e.Hint = func() string { return h }
			}
		}
		return 0, err
	}
	return i, nil
}

// parseDayCount answers the position in fin.day_count of the convention the text s names as fin.parse_day_count
// reads it (dayCountParser: an element's name, its market name or an alias, normalised), false for any other text.
func parseDayCount(s string) (int, bool) {
	return dayCountParser.Position(s)
}

// dayCountAliases are the market's other names of fin.day_count's elements, by identifier: the aliases fin128's
// frozen name table (daycount.ByName) reads, each read by fin.parse_day_count as the same element (the doc comment
// of parse_day_count lists them).
var dayCountAliases = map[string][]string{
	"act_360":             {"A/360", "ACTUAL/360", "a360"},
	"act_365":             {"ACT/365F", "ACT365F", "ACTUAL/365F", "ACTUAL/365 FIXED", "a365"},
	"act_366":             {"A/366", "ACTUAL/366"},
	"act_act":             {"ACT/ACT ISDA", "ACTUAL/ACTUAL ISDA", "aa"},
	"nl_365":              {"NL365"},
	"thirty_360_us":       {"30/360 US", "30US/360", "nasd"},
	"thirty_360_bond":     {"BOND BASIS", "30/360 BOND BASIS"},
	"thirty_360_eurobond": {"EUROBOND", "EUROBOND BASIS", "european"},
	"thirty_360_german":   {"30G/360"},
	"thirty_360_isda":     {"30E/360 ISDA"},
}

// dayCountValues are fin.day_count's values, in the enum's order: `{market}`, the market name day_count_name answers.
var dayCountValues = func() []core.Value {
	out := make([]core.Value, len(dayCountNames))
	for i, name := range dayCountNames {
		out[i] = core.NewRecordValue(map[string]core.Value{"market": core.NewStringValue(name)}, true)
	}
	return out
}()

// The parse functions' tables, each enum's candidates normalised once (core.EnumParser). The enums are registered by
// the package's generated init, after its variables are initialised, so moduleExtras builds them (buildParsers): the
// generated module init calls it, after the generated enum init of the same file — a broken table panics at init.
var dayCountParser, timingParser, bandingParser *core.EnumParser

// buildParsers builds the parse functions' tables; called once, from moduleExtras.
func buildParsers() {
	dayCountParser = core.MustEnumParser("fin.parse_day_count", DayCount, dayCountAliases)
	timingParser = core.MustEnumParser("fin.parse_timing", Timing, nil)
	bandingParser = core.MustEnumParser("fin.parse_banding", Banding, nil)
}

// timingArg reads an annuity's timing parameter: an element of fin.timing, nothing else (core.EnumArg).
//
// PURE by contract.
func timingArg(ctx, pos string, v core.Value) (fin128.Timing, error) {
	i, err := core.EnumArg(ctx, pos, Timing, v)
	if err != nil {
		return 0, err
	}
	return [...]fin128.Timing{fin128.Arrears, fin128.Advance}[i], nil
}

// bandingArg reads a tiered table's banding rule: an element of fin.banding, nothing else (core.EnumArg) — whole
// (the band the amount lands in applies to all of it) or marginal (each slice at its own band's rate).
//
// PURE by contract.
func bandingArg(ctx, pos string, v core.Value) (fin128.Rule, error) {
	i, err := core.EnumArg(ctx, pos, Banding, v)
	if err != nil {
		return 0, err
	}
	return [...]fin128.Rule{fin128.Whole, fin128.Marginal}[i], nil
}

// roundingArgs reads the trailing (scale, mode) pair at args[i] — decimal's own parser and messages.
func roundingArgs(ctx string, args []core.Value, i int) (fin128.Rounding, error) {
	scale, mode, err := core.ScaleModeArgs(ctx, "scale", args, i)
	if err != nil {
		return fin128.Rounding{}, err
	}
	return fin128.NewRounding(scale, mode), nil
}

// recordFields reads a band record (or dict) with EXACTLY the given keys: a missing or unknown key raises. Another
// type is refused worded as a `record | dict` parameter's (an element of a table: bandArray makes it invalid_value).
func recordFields(ctx, at string, v core.Value, keys ...string) (map[string]core.Value, error) {
	var m map[string]core.Value
	switch v.Type {
	case value.Record:
		m = (*core.Record)(v.Ptr).Elements
	case value.Dict:
		m = (*core.Dict)(v.Ptr).Elements
	default:
		return nil, core.ParamTypeError(ctx, at, "record | dict", v)
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.Contains(keys, k) {
			return nil, errs.NewInvalidValueError(fmt.Sprintf("(%s) %s: unknown key %q, expected: %s", ctx, at, k, strings.Join(keys, ", ")))
		}
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return nil, errs.NewInvalidValueError(fmt.Sprintf("(%s) %s: missing key %q (a band has: %s)", ctx, at, k, strings.Join(keys, ", ")))
		}
	}
	return m, nil
}

// bandArray reads the array parameter pos of band records (declared expected: `array`, or `string | array` where a
// text form is the other reading), calling read for each, at pos[k]. The array is the declared type; what its
// elements must be is a restriction within it, so an element's refusal raises invalid_value (core.PartError).
func bandArray(ctx, pos, expected string, v core.Value, read func(at string, e core.Value) error) error {
	if v.Type != value.Array {
		return core.ParamTypeError(ctx, pos, expected, v)
	}
	elems := (*core.Array)(v.Ptr).Elements
	for k, e := range elems {
		if err := read(fmt.Sprintf("%s[%d]", pos, k), e); err != nil {
			return core.PartError(err)
		}
	}
	return nil
}

// isTableText reports whether v is a table's text form: text, a rune or a byte (a `string` parameter's types).
func isTableText(v core.Value) bool {
	switch v.Type {
	case value.String, value.Runes, value.Bytes, value.Rune, value.Byte:
		return true
	}
	return false
}

// tableText reads a table's text form, refusing the empty (or blank) text: fin128 parses it to its zero value,
// an undefined table, which a Kavun value never is.
func tableText(ctx string, v core.Value) (string, error) {
	s, _ := v.AsString()
	if strings.TrimSpace(s) == "" {
		return "", Error(ctx, fin128.ErrEmpty)
	}
	return s, nil
}

// tableSource is a table's source form, `fin.tiered_rates("0:0.005, 1000:0.007")` — its constructor call.
func tableSource(typeName, text string) string {
	return fmt.Sprintf("%s(%q)", typeName, text)
}

// tableJSON is a table's JSON: its text form as a JSON string. The text grammar has no quote, backslash or
// control character, so it needs no escaping.
func tableJSON(text string) []byte {
	return []byte(`"` + text + `"`)
}

// decimalsEqual compares two decimals numerically (1.50 == 1.5).
func decimalsEqual(a, b dec128.Dec128) bool {
	return a.Equal(b)
}

// tableFormat renders a table: the text form, or the source form under `v`; only the generic width/alignment
// fields apply.
func tableFormat(v core.Value, typeName, text string, sp fspec.FormatSpec) (string, error) {
	if sp.Verb == 'v' {
		return tableSource(typeName, text), nil
	}
	if sp.Verb == 'T' {
		return fspec.ApplyGenerics(typeName, sp, fspec.AlignLeft), nil
	}
	if sp.Verb != 0 || sp.HasUnconsumedTail() || sp.Sign != fspec.SignDefault || sp.Grouping != 0 || sp.HasPrec || sp.ZeroPad || sp.CoerceZero || sp.Bare {
		return "", errs.NewUnsupportedFormatSpec(v.TypeName(), sp)
	}
	return fspec.ApplyGenerics(text, sp, fspec.AlignLeft), nil
}

// The members every table has — is_true(), copy/freeze (identities on an immutable value), string(), runes(),
// array(), format([spec]) — are entries in each table's member table, each its own function: copy/freeze answer
// the receiver, format calls core.FormatWithSpec, string and runes call tableString / tableRunes below.

// tableString is string([string ?default]): the table's canonical text, the form its constructor reads back. Total:
// the default is read (core.WithDefault) and never used.
//
// The text is built by fin128, which charges nothing: it is charged before the run holds it.
func tableString(vm core.VM, v core.Value, text string, args []core.Value) (core.Value, error) {
	args, err := core.WithDefault(args, 0, core.ConvDefault("string", "string"), nil)
	if err != nil {
		return core.Undefined, err
	}
	if err := core.Charge(vm, "string", core.StringFootprint(len(text))); err != nil {
		return core.Undefined, err
	}
	return core.ConvMember("string", v.TypeName(), args, true, core.NewStringValue(text))
}

// tableRunes is the tables' runes([runes ?default]): the text form as runes, total (the default is read and never
// used).
func tableRunes(vm core.VM, v core.Value, s string, args []core.Value) (core.Value, error) {
	args, err := core.WithDefault(args, 0, core.ConvDefault("runes", "runes"), nil)
	if err != nil {
		return core.Undefined, err
	}
	if err := core.Charge(vm, "runes", core.RunesFootprint(len(s))); err != nil { // the text form is ASCII
		return core.Undefined, err
	}
	return core.ConvMember("runes", v.TypeName(), args, true, core.NewRunesValue(text.DecodeText(s), false))
}

// chargeArgs reads the amount-banded tables' (amount, rule, scale, mode): charge, rate, charge_parts.
func chargeArgs(name string, args []core.Value) (dec128.Dec128, fin128.Rule, fin128.Rounding, error) {
	amount, err := core.DecimalArg(name, "amount", args[0])
	if err != nil {
		return dec128.Dec128{}, 0, fin128.Rounding{}, err
	}
	rule, err := bandingArg(name, "rule", args[1])
	if err != nil {
		return dec128.Dec128{}, 0, fin128.Rounding{}, err
	}
	out, err := roundingArgs(name, args, 2)
	if err != nil {
		return dec128.Dec128{}, 0, fin128.Rounding{}, err
	}
	return amount, rule, out, nil
}

// accrual is the date-banded rate table's accrual request: (principal, start, end, convention, scale, mode) —
// interest over [start, end), the rate changing at band boundaries, each stretch measured by the convention.
type accrual struct {
	principal dec128.Dec128
	start     civil.Date
	end       civil.Date
	conv      daycount.Convention
	out       fin128.Rounding
}

// accrualArgs reads accrue_between/accrue_parts_between's arguments.
func accrualArgs(name string, args []core.Value) (accrual, error) {
	var a accrual
	var err error
	if a.principal, err = core.DecimalArg(name, "principal", args[0]); err != nil {
		return a, err
	}
	if a.start, err = core.DateArg(name, "start", args[1]); err != nil {
		return a, err
	}
	if a.end, err = core.DateArg(name, "end", args[2]); err != nil {
		return a, err
	}
	if a.conv, err = dayCountArg(name, "convention", args[3]); err != nil {
		return a, err
	}
	if a.out, err = roundingArgs(name, args, 4); err != nil {
		return a, err
	}
	return a, nil
}

// tierPartsValue answers ChargeParts' result for name: an array of {from, to, rate, fixed, amount}, charged before
// it is built.
func tierPartsValue(vm core.VM, name string, parts []fin128.TierPart) (core.Value, error) {
	if err := chargeRecords(vm, name, len(parts), 5, "from", "to", "rate", "fixed", "amount"); err != nil {
		return core.Undefined, err
	}
	out := make([]core.Value, len(parts))
	for i, p := range parts {
		out[i] = core.NewRecordValue(map[string]core.Value{
			"from":   core.NewDecimalValue(p.From),
			"to":     core.NewDecimalValue(p.To),
			"rate":   core.NewDecimalValue(p.Rate),
			"fixed":  core.NewDecimalValue(p.Fixed),
			"amount": core.NewDecimalValue(p.Amount),
		}, false)
	}
	return core.NewArrayValue(out, false), nil
}

// chargeRecords charges, for name, an array of n records with the fields keys, decimals of them decimal bodies
// (core.DecimalSize each), before it is built: a member answering a table's bands or a computation's parts.
func chargeRecords(vm core.VM, name string, n, decimals int, keys ...string) error {
	octets := 0
	for _, k := range keys {
		octets += len(k)
	}
	each := core.MapFootprint(len(keys), octets) + int64(decimals)*core.DecimalSize
	return core.Charge(vm, name, core.ArrayFootprint(n)+int64(n)*each)
}

// chargeTable charges, for ctx, a table built from src — its text form or an array of band records — before it is
// built: one band of bandSize bytes per record, or per comma-separated entry of the text (a few octets each).
func chargeTable(vm core.VM, ctx string, src core.Value, bandSize int64) error {
	n := 1
	switch {
	case src.Type == value.Array:
		n = len((*core.Array)(src.Ptr).Elements)
	case isTableText(src):
		if s, ok := src.AsString(); ok {
			n = strings.Count(s, ",") + 1
		}
	}
	return core.Charge(vm, ctx, int64(n)*bandSize)
}

// tableFootprint is what a fin table holds, for the memory walk (core.ValueTypeDescr.Footprint): its Go value of
// header bytes and its n bands of bandSize bytes each.
func tableFootprint(header uintptr, n int, bandSize uintptr) int64 {
	return int64(header) + int64(n)*int64(bandSize)
}
