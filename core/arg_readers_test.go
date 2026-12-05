package core_test

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	"github.com/jokruger/kavun/internal/require"
)

// argCell is one cell of a parameter reader's row: an argument, and either the value read (want) or the error kind
// it raises (kind), with an optional fragment of the message (msg).
type argCell struct {
	name string
	arg  core.Value
	want any
	kind string
	msg  string
}

const (
	argOK    = ""
	argType  = errs.KindInvalidArgumentType
	argValue = errs.KindInvalidValue
)

func frozenString(s string) core.Value {
	v := core.NewStringValue(s)
	v.Immutable = true
	return v
}

func decArg(s string) core.Value { return core.NewDecimalValue(dec128.FromString(s)) }

func mustDate(t *testing.T, y, m, d int) civil.Date {
	t.Helper()
	c, ok := civil.New(y, civil.Month(m), d)
	require.True(t, ok)
	return c
}

// checkArgCells runs every cell through read, comparing the value with eq or the error kind and message fragment.
func checkArgCells[T any](t *testing.T, read func(name, pos string, a core.Value) (T, error), eq func(got T, want any) bool, cells []argCell) {
	t.Helper()
	for _, c := range cells {
		got, err := read("f", "first", c.arg)
		if c.kind == argOK {
			require.NoError(t, err, c.name)
			require.True(t, eq(got, c.want), "%s: got %v, want %v", c.name, got, c.want)
			continue
		}
		require.Error(t, err, c.name)
		e := errs.AsError(err)
		require.True(t, e != nil, "%s: not an errs.Error: %v", c.name, err)
		require.Equal(t, c.kind, e.Kind, c.name)
		if c.msg != "" {
			require.True(t, strings.Contains(err.Error(), c.msg), "%s: %q lacks %q", c.name, err.Error(), c.msg)
		}
	}
}

// TestIntArg walks the int row of the parameter table (docs/stdlib.md § The parameter decides the role).
func TestIntArg(t *testing.T) {
	checkArgCells(t, core.IntArg, func(got int64, want any) bool { return got == want.(int64) }, []argCell{
		{"int", core.IntValue(-7), int64(-7), argOK, ""},
		{"byte", core.ByteValue(200), int64(200), argOK, ""},
		{"whole float", core.FloatValue(2.0), int64(2), argOK, ""},
		{"fractional float", core.FloatValue(2.5), nil, argValue, "(f) argument first must be a whole number, got 2.5"},
		{"NaN float", core.FloatValue(math.NaN()), nil, argValue, "whole number"},
		{"Inf float", core.FloatValue(math.Inf(1)), nil, argValue, "does not fit an int"},
		{"float past int", core.FloatValue(1e19), nil, argValue, "does not fit an int"},
		{"float -2^63", core.FloatValue(-9223372036854775808.0), int64(math.MinInt64), argOK, ""},
		{"float 2^63", core.FloatValue(9223372036854775808.0), nil, argValue, "does not fit an int"},
		{"whole decimal", decArg("3.00"), int64(3), argOK, ""},
		{"fractional decimal", decArg("3.5"), nil, argValue, "must be a whole number"},
		{"decimal past int", decArg("99999999999999999999"), nil, argValue, "does not fit an int"},
		{"int text", core.NewStringValue("3"), int64(3), argOK, ""},
		{"signed int text", core.NewStringValue("-42"), int64(-42), argOK, ""},
		{"frozen int text", frozenString("5"), int64(5), argOK, ""},
		{"int runes", core.NewRunesValue([]rune("12"), false), int64(12), argOK, ""},
		{"frozen int runes", core.NewRunesValue([]rune("12"), true), int64(12), argOK, ""},
		{"float text", core.NewStringValue("3.0"), nil, argType, "expects type int, got string: the text does not read as an int"},
		{"padded text", core.NewStringValue(" 3"), nil, argType, "does not read as an int"},
		{"text past int", core.NewStringValue("99999999999999999999"), nil, argType, "does not read as an int"},
		{"bytes", core.NewBytesValue([]byte("3"), false), nil, argType, "expects type int, got bytes"},
		{"bool", core.BoolValue(true), nil, argType, "expects type int, got bool"},
		{"rune", core.RuneValue('3'), nil, argType, "got rune"},
		{"date", core.DateValue(mustDate(t, 2026, 1, 1)), nil, argType, "got date"},
		{"time", core.NewTimeValue(time.Unix(0, 0).UTC()), nil, argType, "got time"},
		{"undefined", core.Undefined, nil, argType, "got undefined"},
	})
}

// TestFloatArg walks the float row of the parameter table.
func TestFloatArg(t *testing.T) {
	checkArgCells(t, core.FloatArg, func(got float64, want any) bool {
		w := want.(float64)
		return got == w || (math.IsNaN(got) && math.IsNaN(w))
	}, []argCell{
		{"float", core.FloatValue(1.5), 1.5, argOK, ""},
		{"NaN float", core.FloatValue(math.NaN()), math.NaN(), argOK, ""},
		{"Inf float", core.FloatValue(math.Inf(-1)), math.Inf(-1), argOK, ""},
		{"int", core.IntValue(3), 3.0, argOK, ""},
		{"int 2^53", core.IntValue(1 << 53), float64(1 << 53), argOK, ""},
		{"int -2^53", core.IntValue(-(1 << 53)), -float64(1 << 53), argOK, ""},
		{"int 2^53+1", core.IntValue(1<<53 + 1), nil, argValue, "(f) argument first is not exactly representable as a float, got 9007199254740993"},
		{"int -2^53-1", core.IntValue(-(1 << 53) - 1), nil, argValue, "not exactly representable"},
		{"byte", core.ByteValue(7), 7.0, argOK, ""},
		{"float text", core.NewStringValue("1.5"), 1.5, argOK, ""},
		{"exponent text", core.NewStringValue("1e3"), 1000.0, argOK, ""},
		{"frozen float text", frozenString("2"), 2.0, argOK, ""},
		{"float runes", core.NewRunesValue([]rune("0.25"), false), 0.25, argOK, ""},
		{"frozen float runes", core.NewRunesValue([]rune("0.25"), true), 0.25, argOK, ""},
		{"inf text", core.NewStringValue("inf"), nil, argValue, `(f) argument first must be a finite number, got "inf"`},
		{"nan text", core.NewStringValue("nan"), nil, argValue, `got "nan"`},
		{"-Inf runes", core.NewRunesValue([]rune("-Inf"), false), nil, argValue, "finite number"},
		{"bad text", core.NewStringValue("x"), nil, argType, "expects type float or int, got string: the text does not read as a float"},
		{"overflowing text", core.NewStringValue("1e400"), nil, argType, "does not read as a float"},
		{"decimal", decArg("1.5"), nil, argType, "expects type float or int, got decimal"},
		{"bytes", core.NewBytesValue([]byte("1"), false), nil, argType, "got bytes"},
		{"bool", core.BoolValue(false), nil, argType, "got bool"},
		{"rune", core.RuneValue('1'), nil, argType, "got rune"},
		{"date", core.DateValue(mustDate(t, 2026, 1, 1)), nil, argType, "got date"},
		{"time", core.NewTimeValue(time.Unix(0, 0).UTC()), nil, argType, "got time"},
	})
}

// TestDecimalArg walks the decimal row of the parameter table.
func TestDecimalArg(t *testing.T) {
	checkArgCells(t, core.DecimalArg, func(got dec128.Dec128, want any) bool {
		w := dec128.FromString(want.(string))
		return got.Equal(w) && got.Scale() == w.Scale() // the scale is part of the reading
	}, []argCell{
		{"decimal", decArg("1.50"), "1.50", argOK, ""},
		{"int", core.IntValue(-3), "-3", argOK, ""},
		{"byte", core.ByteValue(9), "9", argOK, ""},
		{"decimal text keeps its scale", core.NewStringValue("5.250"), "5.250", argOK, ""},
		{"frozen decimal text", frozenString("0.005"), "0.005", argOK, ""},
		{"decimal runes", core.NewRunesValue([]rune("12.5"), false), "12.5", argOK, ""},
		{"frozen decimal runes", core.NewRunesValue([]rune("12.5"), true), "12.5", argOK, ""},
		{"bad text", core.NewStringValue("1.2.3"), nil, argType, "expects type decimal or int, got string: the text does not read as a decimal"},
		{"float", core.FloatValue(0.1), nil, argType, "expects type decimal or int, got float"},
		{"bytes", core.NewBytesValue([]byte("1"), false), nil, argType, "got bytes"},
		{"bool", core.BoolValue(true), nil, argType, "got bool"},
		{"rune", core.RuneValue('1'), nil, argType, "got rune"},
		{"date", core.DateValue(mustDate(t, 2026, 1, 1)), nil, argType, "got date"},
		{"time", core.NewTimeValue(time.Unix(0, 0).UTC()), nil, argType, "got time"},
	})
}

// TestDateArg walks the date row of the parameter table.
func TestDateArg(t *testing.T) {
	d := mustDate(t, 2026, 3, 1)
	checkArgCells(t, core.DateArg, func(got civil.Date, want any) bool { return got == want.(civil.Date) }, []argCell{
		{"date", core.DateValue(d), d, argOK, ""},
		{"epoch days", core.IntValue(int64(d.Days())), d, argOK, ""},
		{"first day", core.IntValue(int64(mustDate(t, 1, 1, 1).Days())), mustDate(t, 1, 1, 1), argOK, ""},
		{"last day", core.IntValue(int64(mustDate(t, 9999, 12, 31).Days())), mustDate(t, 9999, 12, 31), argOK, ""},
		{"before the first day", core.IntValue(int64(mustDate(t, 1, 1, 1).Days()) - 1), nil, argValue, "(f) argument first: -719163 epoch days is outside 0001-01-01…9999-12-31"},
		{"after the last day", core.IntValue(int64(mustDate(t, 9999, 12, 31).Days()) + 1), nil, argValue, "epoch days is outside"},
		{"date text", core.NewStringValue("2026-03-01"), d, argOK, ""},
		{"frozen date text", frozenString("2026-03-01"), d, argOK, ""},
		{"date runes", core.NewRunesValue([]rune("2026-03-01"), false), d, argOK, ""},
		{"frozen date runes", core.NewRunesValue([]rune("2026-03-01"), true), d, argOK, ""},
		{"non-canonical text", core.NewStringValue("2026-3-1"), nil, argType, "expects type date (or date text, or epoch days), got string: "},
		{"time text", core.NewStringValue("2026-03-01T00:00:00Z"), nil, argType, "got string: "},
		{"time", core.NewTimeValue(time.Unix(0, 0).UTC()), nil, argType, "(f) argument first expects type date (or date text, or epoch days), got time"},
		{"float", core.FloatValue(1.0), nil, argType, "got float"},
		{"decimal", decArg("1"), nil, argType, "got decimal"},
		{"byte", core.ByteValue(1), nil, argType, "got byte"},
		{"bool", core.BoolValue(true), nil, argType, "got bool"},
		{"rune", core.RuneValue('1'), nil, argType, "got rune"},
		{"bytes", core.NewBytesValue([]byte("2026-03-01"), false), nil, argType, "got bytes"},
	})
}

// A time given to a date parameter is refused with the conversion to write as the hint; the message is the fact.
func TestDateArgTimeHint(t *testing.T) {
	_, err := core.DateArg("f", "first", core.NewTimeValue(time.Unix(0, 0).UTC()))
	e := errs.AsError(err)
	require.True(t, e != nil && e.Hint != nil)
	require.Equal(t, "(f) argument first expects type date (or date text, or epoch days), got time", e.Message)
	require.Equal(t, "convert a time with t.date() or t.date_in(zone)", e.Hint())
}

// TestTimeArg walks the time row of the parameter table.
func TestTimeArg(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC)
	checkArgCells(t, core.TimeArg, func(got time.Time, want any) bool { return got.Equal(want.(time.Time)) }, []argCell{
		{"time", core.NewTimeValue(at), at, argOK, ""},
		{"unix seconds", core.IntValue(at.Unix()), at, argOK, ""},
		{"float unix seconds", core.FloatValue(1.5), time.Unix(1, 500_000_000), argOK, ""},
		{"decimal unix seconds", decArg("1.000000001"), time.Unix(1, 1), argOK, ""},
		{"NaN float", core.FloatValue(math.NaN()), nil, argValue, "(f) argument first is outside the time range"},
		{"Inf float", core.FloatValue(math.Inf(1)), nil, argValue, "outside the time range"},
		{"decimal past int", decArg("99999999999999999999"), nil, argValue, "outside the time range"},
		{"date at midnight UTC", core.DateValue(mustDate(t, 2026, 3, 1)), time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC), argOK, ""},
		{"time text", core.NewStringValue("2026-03-01T12:30:00Z"), at, argOK, ""},
		{"frozen time text", frozenString("2026-03-01 12:30"), at, argOK, ""},
		{"time runes", core.NewRunesValue([]rune("2026-03-01T12:30:00Z"), false), at, argOK, ""},
		{"frozen time runes", core.NewRunesValue([]rune("2026-03-01T12:30:00Z"), true), at, argOK, ""},
		{"bad text", core.NewStringValue("noon"), nil, argType, "expects type time (or time text, unix seconds, or a date), got string: "},
		{"byte", core.ByteValue(1), nil, argType, "got byte"},
		{"bool", core.BoolValue(true), nil, argType, "got bool"},
		{"rune", core.RuneValue('1'), nil, argType, "got rune"},
		{"bytes", core.NewBytesValue([]byte("2026-03-01"), false), nil, argType, "got bytes"},
	})
}
