package core

import (
	"fmt"
	"math"
	"time"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/errs"
)

// The parameter readers: one per parameter role (int, float, decimal, date, time, text, octets), shared by every member,
// builtin and module function that takes such a parameter. A parameter's type is declared, so it converts per type only,
// as the operators do: it accepts its own type and the types every value of which has exactly one counterpart in
// it — a bool is 0 / 1, a byte its value, an int a decimal — and refuses every other type whatever the value (text
// does not always read as a number, a float is not always whole, a number is not a date). The conversion is
// written by the caller (int(s), int(f), decimal(s), date(s), time(n), …), and the refusal's hint names it where
// following it keeps the value. One per-value check is named: a float parameter given an int past 2^53 raises (a
// range check, never a rounding).
//
// name is the member's name or the module-qualified function name ("fin.pmt"); pos names the declared parameter ("n",
// "exponent"). A refused type raises invalid_argument_type, worded as a script function's typed parameter refuses
// (paramTypeError: `(f) argument x expects type int, got string`, the declared type and the static type name); an
// accepted type whose value does not fit raises invalid_value. Each reader checks its common types first and
// allocates nothing for them.

// paramTypeError is a reader's refusal of a's type for the parameter pos of name, declared expected — one wording
// with a script function's typed parameter (errs.NewParameterTypeError, as core.StoreTypeError builds it):
// `(f) argument x expects type int, got string`, the "got" side a's DeclaredTypeName.
func paramTypeError(name, pos, expected string, a Value) *errs.Error {
	return errs.NewParameterTypeError(name, pos, expected, DeclaredTypeName(a))
}

// ParamTypeError is paramTypeError for the natives outside core: the refusal of a parameter declared a type no
// reader reads (a module-owned type, a uuid, a record), worded as a script function's typed parameter's.
func ParamTypeError(name, pos, expected string, a Value) *errs.Error {
	return paramTypeError(name, pos, expected, a)
}

// PartError turns a reader's refusal of one PART of an array or record parameter — an element (core.TextArg given
// xs[i], with pos "xs[i]") or a field ("solver.lo") — into invalid_value, its message and hint kept: the array or
// record is the declared type and is accepted; that its parts must be of declared types is a restriction within it —
// a value check, as a one-symbol restriction is (P-28). A non-refusal (nil, or another kind) is answered as it is.
func PartError(err error) error {
	e := errs.AsError(err)
	if e == nil || e.Kind != errs.KindInvalidArgumentType {
		return err
	}
	v := errs.NewInvalidValueError(e.Message)
	v.Hint = e.Hint
	return v
}

// maxExactFloatInt is 2^53: every int of at most this magnitude is exactly a float.
const maxExactFloatInt = 1 << 53

// IntArg reads an int parameter (a count, a width, a position, an exponent, a duration in nanoseconds): an int, a
// byte (its value), a bool (0 / 1). A float, a decimal and text are refused whatever their value — the hint names
// int(f) / int(n) / int(s) where that keeps the value (a whole float, int text) — and so are rune, date, time,
// bytes and everything else (invalid_argument_type).
//
// PURE by contract.
func IntArg(name, pos string, a Value) (int64, error) {
	switch a.Type {
	case value.Int, value.Byte:
		return int64(a.Data), nil
	case value.Bool:
		i, _ := boolTypeAsInt(a)
		return i, nil
	}
	e := paramTypeError(name, pos, "int", a)
	e.Hint = intParamHint(a)
	return 0, e
}

// wholeInt reports whether a float or a decimal holds an int exactly — whole and within int's range — and answers
// it (readsAsInt's reading, for the hints that name int()).
//
// PURE by contract.
func wholeInt(a Value) (int64, bool) {
	if a.Type == value.Float {
		f := math.Float64frombits(a.Data)
		if f != math.Trunc(f) || math.IsNaN(f) || f < math.MinInt64 || f >= math.MaxInt64 {
			return 0, false
		}
		return int64(f), true
	}
	d := *(*dec128.Dec128)(a.Ptr)
	if !d.IsInteger() {
		return 0, false
	}
	i, err := d.Int64()
	if err != nil {
		return 0, false
	}
	return i, true
}

// indexArg reads an int position of the indexing and slicing operators — a[i], a[i] = x, each key of a key list or
// a subset access, and each bound and the step of a[i:j] / a[i:j:k]. A position converts only per type: an int, a
// byte and a bool (0 / 1) are positions; text, a float and a decimal are not, whatever their value (not every text
// reads as an int, not every float is whole), so the conversion is written — the hint names it. A refused type
// raises the operators' own kind, invalid_index_type — an operator never raises invalid_argument_type — and its
// messages name the position, never an "argument". name is the operation ("index access", "slice"), pos the
// position ("index", "start", "end", "step").
//
// PURE by contract.
func indexArg(name, pos string, a Value) (int64, error) {
	switch a.Type {
	case value.Int, value.Byte, value.Bool:
		return int64(a.Data), nil
	}
	e := errs.NewInvalidIndexTypeError(name, "int", a.TypeName())
	if pos == "index" {
		e.Hint = positionHint(a)
	}
	return 0, e
}

// floatRangeDetail is the one wording of an int too large to be exactly a float (|n| > 2^53), where a float is
// read or stored: FloatArg's and the declared float slot's (TypeSet.Store).
func floatRangeDetail(n int64) string {
	return fmt.Sprintf("is not exactly representable as a float, got %d", n)
}

// FloatArg reads a float parameter: a float as-is (NaN and ±Inf included — it is the parameter's own type); an int
// only when exactly representable, |n| <= 2^53 (past it raises invalid_value: a range check, never a rounding); a
// byte (its value); a bool (0.0 / 1.0). A decimal is refused (float is not exact for most decimals), and so is text
// whatever it holds — the hint names float(s) where the text reads as a finite float — and rune, date, time, bytes
// and everything else (invalid_argument_type).
//
// PURE by contract.
func FloatArg(name, pos string, a Value) (float64, error) {
	switch a.Type {
	case value.Float:
		return math.Float64frombits(a.Data), nil
	case value.Int:
		n := int64(a.Data)
		if n < -maxExactFloatInt || n > maxExactFloatInt {
			return 0, errs.NewInvalidValueError(fmt.Sprintf("(%s) argument %s %s", name, pos, floatRangeDetail(n)))
		}
		return float64(n), nil
	case value.Byte:
		return float64(a.Data), nil
	case value.Bool:
		i, _ := boolTypeAsInt(a)
		return float64(i), nil
	}
	e := paramTypeError(name, pos, "float", a)
	e.Hint = floatParamHint(a)
	return 0, e
}

// DecimalArg reads a decimal parameter (money, a rate, a factor, an operand): a decimal as-is; an int or a byte (its
// value); a bool (0 / 1). A float is refused — a float is not exact as a decimal for most values — and so is text
// whatever it holds — the hint names decimal(s) where the text reads as a decimal — and rune, date, time, bytes and
// everything else (invalid_argument_type).
//
// PURE by contract.
func DecimalArg(name, pos string, a Value) (dec128.Dec128, error) {
	switch a.Type {
	case value.Decimal:
		return *(*dec128.Dec128)(a.Ptr), nil
	case value.Int, value.Byte:
		return dec128.FromInt64(int64(a.Data)), nil
	case value.Bool:
		i, _ := boolTypeAsInt(a)
		return dec128.FromInt64(i), nil
	}
	e := paramTypeError(name, pos, "decimal", a)
	e.Hint = decimalParamHint(a)
	return dec128.Dec128{}, e
}

// DateArg reads a date parameter: a date, nothing else. Date text, an int of epoch days and a time are refused
// whatever they hold (text does not always parse, a number is no date, a time's date drops the time of day and
// depends on the zone) — the hint names date(s) for text that parses, date(n) for epoch days in range, t.date() or
// t.date_in(zone) for a time — and so is every other type. Every refusal is invalid_argument_type.
//
// PURE by contract.
func DateArg(name, pos string, a Value) (civil.Date, error) {
	if a.Type == value.Date {
		return DateOf(a), nil
	}
	e := paramTypeError(name, pos, "date", a)
	e.Hint = dateParamHint(a)
	return civil.Date{}, e
}

// TimeArg reads a time parameter: a time, nothing else. Unix seconds (an int, a float, a decimal), a date and time
// text are refused whatever they hold (a number is no time, a date has no time of day or zone, text does not
// always parse) — the hint names time(n), time(d) or time(s) where that conversion reads the value — and so is
// every other type. Every refusal is invalid_argument_type.
//
// PURE by contract.
func TimeArg(name, pos string, a Value) (time.Time, error) {
	if a.Type == value.Time {
		return *(*time.Time)(a.Ptr), nil
	}
	e := paramTypeError(name, pos, "time", a)
	e.Hint = timeParamHint(a)
	return time.Time{}, e
}

// TextArg reads a text parameter (a path, a name, a command argument, an environment entry, a pattern, encoded
// text): text — a string, runes or bytes — as its text, a rune or a byte as its one-symbol text (the text family
// converts per type). A number and a bool are refused whatever their value — a number's text depends on its format
// — with the hint string(x), which writes the canonical text; a module whose parameter is no text a number spells
// (encoded data, an indent) drops the hint (WithoutHint). Every other type is refused with no hint. Every refusal
// is invalid_argument_type.
//
// PURE by contract.
func TextArg(name, pos string, a Value) (string, error) {
	switch a.Type {
	case value.String:
		return *(*string)(a.Ptr), nil
	case value.Runes, value.Bytes, value.Rune, value.Byte:
		s, _ := a.AsString()
		return s, nil
	}
	e := paramTypeError(name, pos, "string", a)
	e.Hint = textParamHint(a)
	return "", e
}

// OctetsArg reads a bytes parameter (data to encode, to decode as JSON, to write), declared `bytes`: bytes as its
// octets, a string, runes, a rune or a byte as the octets of its text (as a declared bytes slot stores them). An
// array is refused (no widening makes an array bytes) with the hint bytes(xs) where every element is an octet, so
// following it works; every other type — a host type too, whatever its AsBytes hook answers — is refused
// (invalid_argument_type).
// No hint for a number: a number's text is no reading of data; an enum element's name is text,
// e.string() (enumNameHint).
//
// PURE by contract.
func OctetsArg(name, pos string, a Value) ([]byte, error) {
	switch a.Type {
	case value.Bytes:
		return (*Bytes)(a.Ptr).Elements, nil
	case value.Array:
		e := paramTypeError(name, pos, "bytes", a)
		e.Hint = octetsArrayHint(a)
		return nil, e
	case value.String, value.Runes:
		b, _ := a.AsBytes() // the octets of its text
		return b, nil
	case value.Rune, value.Byte:
		s, _ := a.AsString() // its one symbol's text, as a bytes slot stores it
		return []byte(s), nil
	}
	e := paramTypeError(name, pos, "bytes", a)
	if a.Type == value.Enum {
		e.Hint = enumNameHint()
	}
	return nil, e
}

// KeyArg reads a key parameter of a dict or a record (the remove builtins), declared `string`: text, a rune or a
// byte as its text (keyText, as d[k] reads a key). Every other type is refused worded as the typed parameter's, a
// number or a bool with the hint string(k), an enum element with its name, e.string() (keyArgError).
//
// PURE by contract.
func KeyArg(name, pos string, a Value) (string, error) {
	if s, ok := keyText(a); ok {
		return s, nil
	}
	return "", keyArgError(name, pos, a)
}
