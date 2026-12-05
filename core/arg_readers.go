package core

import (
	"fmt"
	"math"
	"time"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/text"
)

// The parameter readers: one per parameter role (int, float, decimal, date, time), shared by every member, builtin
// and module function that takes such a parameter. The parameter decides the role: an argument is read through the
// conversion of the parameter's type where that conversion is EXACT and keeps the argument's meaning; a lossy or
// meaning-changing conversion is never implicit, so the caller writes it (x.int(), x.float(), t.date(), …).
// Text means string or runes (bytes is never text here) and is read by the conversion's own parser, so a parameter
// accepts exactly the text x.T() accepts. An int position of the indexing and slicing operators reads the way an
// int parameter does (indexArg), and `*` reads its count as repeat does; the arithmetic operators are not
// parameters and keep their numeric typing.
//
// name is the member's name or the module-qualified function name ("fin.pmt"); pos names the argument ("first",
// "exponent"). A refused type raises invalid_argument_type; an accepted type whose value is not exact raises
// invalid_value. Each reader checks its common types first and allocates nothing for them.

// maxExactFloatInt is 2^53: every int of at most this magnitude is exactly a float.
const maxExactFloatInt = 1 << 53

// IntArg reads an int parameter (a count, a width, a position, an exponent, a duration in nanoseconds): an int; a
// byte; a float or decimal only when whole and within int's range (2.0 is 2, 2.5 raises invalid_value); int text,
// exactly what "3".int() reads ("3.0" and " 3" are refused). bool, rune, date, time, bytes and everything else
// raise invalid_argument_type.
//
// PURE by contract.
func IntArg(name, pos string, a Value) (int64, error) {
	switch a.Type {
	case value.Int, value.Byte:
		return int64(a.Data), nil
	case value.Float, value.Decimal:
		return wholeInt(name, pos, false, a)
	case value.String, value.Runes:
		i, ok := ValueTypes[a.Type].AsInt(a)
		if !ok {
			return 0, argTextError(name, pos, "int", a, "the text does not read as an int")
		}
		return i, nil
	}
	return 0, errs.NewInvalidArgumentTypeError(name, pos, "int", a.TypeName())
}

// wholeInt reads a float or a decimal as an int, IntArg's way: whole and within int's range, else invalid_value.
// operand marks an operator's position (an index, a bound, a step, `*`'s count), whose messages name the position
// alone ("(index access) index must be …"); a parameter's say "argument" ("(repeat) argument first must be …").
func wholeInt(name, pos string, operand bool, a Value) (int64, error) {
	if a.Type == value.Float {
		f := math.Float64frombits(a.Data)
		if f != math.Trunc(f) || math.IsNaN(f) {
			return 0, intArgNotWhole(name, pos, operand, a)
		}
		if f < math.MinInt64 || f >= math.MaxInt64 {
			return 0, intArgTooLarge(name, pos, operand, a)
		}
		return int64(f), nil
	}
	d := *(*dec128.Dec128)(a.Ptr)
	if !d.IsInteger() {
		return 0, intArgNotWhole(name, pos, operand, a)
	}
	i, err := d.Int64()
	if err != nil {
		return 0, intArgTooLarge(name, pos, operand, a)
	}
	return i, nil
}

// indexArg reads an int position of the indexing and slicing operators — a[i], a[i] = x, and each bound and the
// step of a[i:j] / a[i:j:k] — with exactly IntArg's acceptance, so a position reads the same as an int parameter
// ("1", 1.0, 1d and byte(1) are 1; 1.5 raises invalid_value). A refused type, or text that does not read as an
// int, raises the operators' own kind, invalid_index_type — an operator never raises invalid_argument_type — and its
// messages name the position, never an "argument". name is the operation ("index access", "slice"), pos the
// position ("index", "start", "end", "step").
//
// PURE by contract.
func indexArg(name, pos string, a Value) (int64, error) {
	switch a.Type {
	case value.Int, value.Byte:
		return int64(a.Data), nil
	case value.Float, value.Decimal:
		return wholeInt(name, pos, true, a) // a float or a decimal is an accepted type: only invalid_value can come back
	case value.String, value.Runes:
		if i, ok := ValueTypes[a.Type].AsInt(a); ok {
			return i, nil
		}
		e := errs.NewInvalidIndexTypeError(name, "int", a.TypeName())
		e.Message += ": the text does not read as an int"
		return 0, e
	}
	return 0, errs.NewInvalidIndexTypeError(name, "int", a.TypeName())
}

func intArgNotWhole(name, pos string, operand bool, a Value) error {
	return errs.NewInvalidValueError(fmt.Sprintf("(%s) %s must be a whole number, got %s", name, intArgSubject(pos, operand), a.String()))
}

func intArgTooLarge(name, pos string, operand bool, a Value) error {
	return errs.NewInvalidValueError(fmt.Sprintf("(%s) %s does not fit an int, got %s", name, intArgSubject(pos, operand), a.String()))
}

// intArgSubject names the position in a message: an operator's position alone, a parameter as "argument <pos>".
func intArgSubject(pos string, operand bool) string {
	if operand {
		return pos
	}
	return "argument " + pos
}

// FloatArg reads a float parameter: a float as-is (NaN and ±Inf included — it is the parameter's own type); an int
// only when exactly representable, |n| <= 2^53 (past it raises invalid_value); a byte; float text, exactly what
// "1.5".float() reads, except text that reads as NaN or ±Inf ("nan", "inf"), which raises invalid_value. A decimal
// is refused (float is not exact for most decimals: the caller writes x.float()), and so are bool, rune, date,
// time, bytes and everything else (invalid_argument_type).
//
// PURE by contract.
func FloatArg(name, pos string, a Value) (float64, error) {
	switch a.Type {
	case value.Float:
		return math.Float64frombits(a.Data), nil
	case value.Int:
		n := int64(a.Data)
		if n < -maxExactFloatInt || n > maxExactFloatInt {
			return 0, errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s is not exactly representable as a float, got %d", name, pos, n))
		}
		return float64(n), nil
	case value.Byte:
		return float64(a.Data), nil
	case value.String, value.Runes:
		f, ok := ValueTypes[a.Type].AsFloat(a)
		if !ok {
			return 0, argTextError(name, pos, "float or int", a, "the text does not read as a float")
		}
		if math.IsNaN(f) || math.IsInf(f, 0) {
			s, _ := a.AsString()
			return 0, errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s must be a finite number, got %q", name, pos, s))
		}
		return f, nil
	}
	return 0, errs.NewInvalidArgumentTypeError(name, pos, "float or int", a.TypeName())
}

// DecimalArg reads a decimal parameter (money, a rate, a factor, an operand): a decimal as-is; an int or a byte;
// decimal text, exactly what "5.25".decimal() reads, its scale kept ("5.250" is scale 3). A float is refused — a
// float is not exact as a decimal for most values, so the caller writes x.decimal() — and so are bool, rune, date,
// time, bytes and everything else (invalid_argument_type).
//
// PURE by contract.
func DecimalArg(name, pos string, a Value) (dec128.Dec128, error) {
	switch a.Type {
	case value.Decimal:
		return *(*dec128.Dec128)(a.Ptr), nil
	case value.Int:
		return dec128.FromInt64(int64(a.Data)), nil
	case value.Byte:
		return dec128.FromInt64(int64(a.Data)), nil
	case value.String, value.Runes:
		d, ok := ValueTypes[a.Type].AsDecimal(a)
		if !ok {
			return dec128.Dec128{}, argTextError(name, pos, "decimal or int", a, "the text does not read as a decimal")
		}
		return d, nil
	}
	return dec128.Dec128{}, errs.NewInvalidArgumentTypeError(name, pos, "decimal or int", a.TypeName())
}

// dateArgExpected names what a date parameter accepts, in every refusal DateArg raises.
const dateArgExpected = "date (or date text, or epoch days)"

// DateArg reads a date parameter: a date as-is; date text, the strict YYYY-MM-DD form "…".date() reads; an int as
// epoch days, as (n).date() reads it (outside 0001-01-01…9999-12-31 raises invalid_value: an accepted type with a
// value out of range). A time is refused with a hint — its date drops the time of day and depends on the zone, so
// the caller writes t.date() or t.date_in(zone) — and so are float, decimal, byte, bool, rune, bytes and everything
// else; text that does not parse is refused too. Every refusal is invalid_argument_type.
//
// PURE by contract.
func DateArg(name, pos string, a Value) (civil.Date, error) {
	switch a.Type {
	case value.Date:
		return DateOf(a), nil
	case value.String, value.Runes:
		s, _ := a.AsString()
		d, err := ParseDateText(s)
		if err != nil {
			e := errs.NewInvalidArgumentTypeError(name, pos, dateArgExpected, a.TypeName())
			e.Message += ": " + err.Error()
			return civil.Date{}, e
		}
		return d, nil
	case value.Int:
		d, ok := intTypeAsDate(a)
		if !ok {
			return civil.Date{}, errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s: %d epoch days is outside 0001-01-01…9999-12-31", name, pos, int64(a.Data)))
		}
		return d, nil
	case value.Time:
		e := errs.NewInvalidArgumentTypeError(name, pos, dateArgExpected, a.TypeName())
		e.Hint = func() string { return "convert a time with t.date() or t.date_in(zone)" }
		return civil.Date{}, e
	}
	return civil.Date{}, errs.NewInvalidArgumentTypeError(name, pos, dateArgExpected, a.TypeName())
}

// timeArgExpected names what a time parameter accepts, in every refusal TimeArg raises.
const timeArgExpected = "time (or time text, unix seconds, or a date)"

// TimeArg reads a time parameter: a time as-is; an int, float or decimal as unix seconds, as x.time() reads it (a
// float or decimal to the nanosecond; one outside the time range, or a NaN/±Inf float, raises invalid_value); a
// date at midnight UTC; time text, the canonical grammar "…".time() reads (text that does not parse raises
// invalid_argument_type with the reason). byte, bool, rune, bytes and everything else raise invalid_argument_type.
//
// PURE by contract.
func TimeArg(name, pos string, a Value) (time.Time, error) {
	switch a.Type {
	case value.Time:
		return *(*time.Time)(a.Ptr), nil
	case value.Int:
		return time.Unix(int64(a.Data), 0).UTC(), nil
	case value.Float, value.Decimal:
		t, ok := ValueTypes[a.Type].AsTime(a)
		if !ok {
			return time.Time{}, errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s is outside the time range, got %s", name, pos, a.String()))
		}
		return t, nil
	case value.Date:
		return dateMidnightUTC(DateOf(a)), nil
	case value.String:
		return timeArgText(name, pos, a, *(*string)(a.Ptr))
	case value.Runes:
		return timeArgText(name, pos, a, text.EncodeText((*Runes)(a.Ptr).Elements))
	}
	return time.Time{}, errs.NewInvalidArgumentTypeError(name, pos, timeArgExpected, a.TypeName())
}

func timeArgText(name, pos string, a Value, s string) (time.Time, error) {
	t, err := ParseTimeText(s)
	if err != nil {
		e := errs.NewInvalidArgumentTypeError(name, pos, timeArgExpected, a.TypeName())
		e.Message += ": " + err.Error()
		return time.Time{}, e
	}
	return t, nil
}

// argTextError is the refusal of text that the parameter's conversion does not read: invalid_argument_type, the
// reason appended, as the date reader reports it.
func argTextError(name, pos, expected string, a Value, reason string) error {
	e := errs.NewInvalidArgumentTypeError(name, pos, expected, a.TypeName())
	e.Message += ": " + reason
	return e
}
