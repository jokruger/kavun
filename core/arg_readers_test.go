package core_test

import (
	"fmt"
	"math"
	"slices"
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

// TestIntArg walks the int row of the parameter table (docs/stdlib.md § The parameter decides the role): an int
// parameter converts per type only — int, byte, bool — and refuses every other type whatever its value.
func TestIntArg(t *testing.T) {
	checkArgCells(t, core.IntArg, func(got int64, want any) bool { return got == want.(int64) }, []argCell{
		{"int", core.IntValue(-7), int64(-7), argOK, ""},
		{"byte", core.ByteValue(200), int64(200), argOK, ""},
		{"true", core.BoolValue(true), int64(1), argOK, ""},
		{"false", core.BoolValue(false), int64(0), argOK, ""},
		{"whole float", core.FloatValue(2.0), nil, argType, "(f) argument first expects type int, got float"},
		{"fractional float", core.FloatValue(2.5), nil, argType, "got float"},
		{"NaN float", core.FloatValue(math.NaN()), nil, argType, "got float"},
		{"whole decimal", decArg("3.00"), nil, argType, "expects type int, got decimal"},
		{"int text", core.NewStringValue("3"), nil, argType, "expects type int, got string"},
		{"frozen int text", frozenString("5"), nil, argType, "got string"},
		{"int runes", core.NewRunesValue([]rune("12"), false), nil, argType, "got runes"},
		{"bytes", core.NewBytesValue([]byte("3"), false), nil, argType, "expects type int, got bytes"},
		{"rune", core.RuneValue('3'), nil, argType, "got rune"},
		{"date", core.DateValue(mustDate(t, 2026, 1, 1)), nil, argType, "got date"},
		{"time", core.NewTimeValue(time.Unix(0, 0).UTC()), nil, argType, "got time"},
		{"undefined", core.Undefined, nil, argType, "got undefined"},
	})
}

// TestFloatArg walks the float row of the parameter table: float, int (exact: |n| <= 2^53, past it a range check),
// byte, bool; decimal and text are refused whatever their value.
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
		{"true", core.BoolValue(true), 1.0, argOK, ""},
		{"false", core.BoolValue(false), 0.0, argOK, ""},
		{"float text", core.NewStringValue("1.5"), nil, argType, "(f) argument first expects type float or int, got string"},
		{"float runes", core.NewRunesValue([]rune("0.25"), false), nil, argType, "got runes"},
		{"decimal", decArg("1.5"), nil, argType, "expects type float or int, got decimal"},
		{"bytes", core.NewBytesValue([]byte("1"), false), nil, argType, "got bytes"},
		{"rune", core.RuneValue('1'), nil, argType, "got rune"},
		{"date", core.DateValue(mustDate(t, 2026, 1, 1)), nil, argType, "got date"},
		{"time", core.NewTimeValue(time.Unix(0, 0).UTC()), nil, argType, "got time"},
	})
}

// TestDecimalArg walks the decimal row of the parameter table: decimal, int, byte, bool; float and text are refused
// whatever their value.
func TestDecimalArg(t *testing.T) {
	checkArgCells(t, core.DecimalArg, func(got dec128.Dec128, want any) bool {
		w := dec128.FromString(want.(string))
		return got.Equal(w) && got.Scale() == w.Scale() // the scale is part of the reading
	}, []argCell{
		{"decimal keeps its scale", decArg("1.50"), "1.50", argOK, ""},
		{"int", core.IntValue(-3), "-3", argOK, ""},
		{"byte", core.ByteValue(9), "9", argOK, ""},
		{"true", core.BoolValue(true), "1", argOK, ""},
		{"false", core.BoolValue(false), "0", argOK, ""},
		{"decimal text", core.NewStringValue("5.250"), nil, argType, "(f) argument first expects type decimal or int, got string"},
		{"decimal runes", core.NewRunesValue([]rune("12.5"), true), nil, argType, "got immutable-runes"},
		{"float", core.FloatValue(0.1), nil, argType, "expects type decimal or int, got float"},
		{"bytes", core.NewBytesValue([]byte("1"), false), nil, argType, "got bytes"},
		{"rune", core.RuneValue('1'), nil, argType, "got rune"},
		{"date", core.DateValue(mustDate(t, 2026, 1, 1)), nil, argType, "got date"},
		{"time", core.NewTimeValue(time.Unix(0, 0).UTC()), nil, argType, "got time"},
	})
}

// TestDateArg walks the date row of the parameter table: a date, nothing else.
func TestDateArg(t *testing.T) {
	d := mustDate(t, 2026, 3, 1)
	checkArgCells(t, core.DateArg, func(got civil.Date, want any) bool { return got == want.(civil.Date) }, []argCell{
		{"date", core.DateValue(d), d, argOK, ""},
		{"epoch days", core.IntValue(int64(d.Days())), nil, argType, "(f) argument first expects type date, got int"},
		{"date text", core.NewStringValue("2026-03-01"), nil, argType, "expects type date, got string"},
		{"date runes", core.NewRunesValue([]rune("2026-03-01"), false), nil, argType, "got runes"},
		{"time", core.NewTimeValue(time.Unix(0, 0).UTC()), nil, argType, "(f) argument first expects type date, got time"},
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
	require.Equal(t, "(f) argument first expects type date, got time", e.Message)
	require.Equal(t, "convert a time with t.date() or t.date_in(zone)", e.Hint())
}

// TestTimeArg walks the time row of the parameter table: a time, nothing else.
func TestTimeArg(t *testing.T) {
	at := time.Date(2026, 3, 1, 12, 30, 0, 0, time.UTC)
	checkArgCells(t, core.TimeArg, func(got time.Time, want any) bool { return got.Equal(want.(time.Time)) }, []argCell{
		{"time", core.NewTimeValue(at), at, argOK, ""},
		{"unix seconds", core.IntValue(at.Unix()), nil, argType, "(f) argument first expects type time, got int"},
		{"float unix seconds", core.FloatValue(1.5), nil, argType, "got float"},
		{"decimal unix seconds", decArg("1.000000001"), nil, argType, "got decimal"},
		{"date", core.DateValue(mustDate(t, 2026, 3, 1)), nil, argType, "expects type time, got date"},
		{"time text", core.NewStringValue("2026-03-01T12:30:00Z"), nil, argType, "got string"},
		{"time runes", core.NewRunesValue([]rune("2026-03-01T12:30:00Z"), true), nil, argType, "got immutable-runes"},
		{"byte", core.ByteValue(1), nil, argType, "got byte"},
		{"bool", core.BoolValue(true), nil, argType, "got bool"},
		{"rune", core.RuneValue('1'), nil, argType, "got rune"},
		{"bytes", core.NewBytesValue([]byte("2026-03-01"), false), nil, argType, "got bytes"},
	})
}

// TestTextArg walks the text row of the parameter table: text (string, runes, bytes) as its text, a rune or a byte
// as its one-symbol text; a number, a bool and every other type refused whatever the value.
func TestTextArg(t *testing.T) {
	checkArgCells(t, core.TextArg, func(got string, want any) bool { return got == want.(string) }, []argCell{
		{"string", core.NewStringValue("ab"), "ab", argOK, ""},
		{"frozen string", frozenString("ab"), "ab", argOK, ""},
		{"runes", core.NewRunesValue([]rune("añ"), false), "añ", argOK, ""},
		{"bytes", core.NewBytesValue([]byte("ab"), false), "ab", argOK, ""},
		{"rune", core.RuneValue('ñ'), "ñ", argOK, ""},
		{"byte", core.ByteValue('a'), "a", argOK, ""},
		{"int", core.IntValue(12), nil, argType, "(f) argument first expects type text (string, runes, bytes, rune or byte), got int"},
		{"float", core.FloatValue(1.5), nil, argType, "got float"},
		{"decimal", decArg("1"), nil, argType, "got decimal"},
		{"bool", core.BoolValue(true), nil, argType, "got bool"},
		{"date", core.DateValue(mustDate(t, 2026, 3, 1)), nil, argType, "got date"},
		{"time", core.NewTimeValue(time.Unix(0, 0).UTC()), nil, argType, "got time"},
		{"undefined", core.Undefined, nil, argType, "got undefined"},
		{"array", core.NewArrayValue([]core.Value{core.NewStringValue("a")}, false), nil, argType, "got array"},
	})
}

// TestParamRefusalHints pins the hint of every refusal of a parameter reader: the explicit conversion, named only
// where following it keeps the value (a whole float, text the conversion reads, epoch days or unix seconds in range);
// none otherwise. TestSituationalHintAdvice (kavun_test.go) runs each advice.
func TestParamRefusalHints(t *testing.T) {
	hintOf := func(err error) string {
		e := errs.AsError(err)
		require.True(t, e != nil, "not an errs.Error: %v", err)
		if e.Hint == nil {
			return ""
		}
		return e.Hint()
	}
	d := mustDate(t, 2026, 3, 1)
	for _, c := range []struct {
		name string
		read func(a core.Value) error
		arg  core.Value
		hint string
	}{
		{"int ← int text", func(a core.Value) error { _, err := core.IntArg("f", "first", a); return err }, core.NewStringValue("3"), "convert explicitly: int(s)"},
		{"int ← int runes", func(a core.Value) error { _, err := core.IntArg("f", "first", a); return err }, core.NewRunesValue([]rune("3"), false), "convert explicitly: int(s)"},
		{"int ← whole float", func(a core.Value) error { _, err := core.IntArg("f", "first", a); return err }, core.FloatValue(2.0), "convert explicitly: int(f)"},
		{"int ← whole decimal", func(a core.Value) error { _, err := core.IntArg("f", "first", a); return err }, decArg("3.00"), "convert explicitly: int(n)"},
		{"int ← fractional float", func(a core.Value) error { _, err := core.IntArg("f", "first", a); return err }, core.FloatValue(2.5), ""},
		{"int ← float past int", func(a core.Value) error { _, err := core.IntArg("f", "first", a); return err }, core.FloatValue(1e19), ""},
		{"int ← float text", func(a core.Value) error { _, err := core.IntArg("f", "first", a); return err }, core.NewStringValue("3.0"), ""},
		{"int ← rune", func(a core.Value) error { _, err := core.IntArg("f", "first", a); return err }, core.RuneValue('3'), ""},
		{"float ← float text", func(a core.Value) error { _, err := core.FloatArg("f", "first", a); return err }, core.NewStringValue("1.5"), "convert explicitly: float(s)"},
		{"float ← inf text", func(a core.Value) error { _, err := core.FloatArg("f", "first", a); return err }, core.NewStringValue("inf"), ""},
		{"float ← bad text", func(a core.Value) error { _, err := core.FloatArg("f", "first", a); return err }, core.NewStringValue("x"), ""},
		{"float ← decimal", func(a core.Value) error { _, err := core.FloatArg("f", "first", a); return err }, decArg("0.5"), ""},
		{"float ← int past 2^53", func(a core.Value) error { _, err := core.FloatArg("f", "first", a); return err }, core.IntValue(1<<53 + 1), ""},
		{"decimal ← decimal text", func(a core.Value) error { _, err := core.DecimalArg("f", "first", a); return err }, core.NewStringValue("0.005"), "convert explicitly: decimal(s)"},
		{"decimal ← bad text", func(a core.Value) error { _, err := core.DecimalArg("f", "first", a); return err }, core.NewStringValue("1.2.3"), ""},
		{"decimal ← float", func(a core.Value) error { _, err := core.DecimalArg("f", "first", a); return err }, core.FloatValue(0.5), ""},
		{"date ← date text", func(a core.Value) error { _, err := core.DateArg("f", "first", a); return err }, core.NewStringValue("2026-03-01"), "convert explicitly: date(s)"},
		{"date ← epoch days", func(a core.Value) error { _, err := core.DateArg("f", "first", a); return err }, core.IntValue(int64(d.Days())), "convert explicitly: date(n)"},
		{"date ← epoch days out of range", func(a core.Value) error { _, err := core.DateArg("f", "first", a); return err }, core.IntValue(1 << 40), ""},
		{"date ← non-canonical text", func(a core.Value) error { _, err := core.DateArg("f", "first", a); return err }, core.NewStringValue("2026-3-1"), ""},
		{"date ← float", func(a core.Value) error { _, err := core.DateArg("f", "first", a); return err }, core.FloatValue(1.0), ""},
		{"time ← unix seconds", func(a core.Value) error { _, err := core.TimeArg("f", "first", a); return err }, core.IntValue(1700000000), "convert explicitly: time(n)"},
		{"time ← float unix seconds", func(a core.Value) error { _, err := core.TimeArg("f", "first", a); return err }, core.FloatValue(1.5), "convert explicitly: time(n)"},
		{"time ← NaN", func(a core.Value) error { _, err := core.TimeArg("f", "first", a); return err }, core.FloatValue(math.NaN()), ""},
		{"time ← date", func(a core.Value) error { _, err := core.TimeArg("f", "first", a); return err }, core.DateValue(d), "convert explicitly: time(d)"},
		{"time ← time text", func(a core.Value) error { _, err := core.TimeArg("f", "first", a); return err }, core.NewStringValue("2026-03-01T12:30:00Z"), "convert explicitly: time(s)"},
		{"time ← bad text", func(a core.Value) error { _, err := core.TimeArg("f", "first", a); return err }, core.NewStringValue("noon"), ""},
		{"time ← byte", func(a core.Value) error { _, err := core.TimeArg("f", "first", a); return err }, core.ByteValue(1), ""},
		{"text ← int", func(a core.Value) error { _, err := core.TextArg("f", "first", a); return err }, core.IntValue(12), "convert explicitly: string(x)"},
		{"text ← float", func(a core.Value) error { _, err := core.TextArg("f", "first", a); return err }, core.FloatValue(1.5), "convert explicitly: string(x)"},
		{"text ← decimal", func(a core.Value) error { _, err := core.TextArg("f", "first", a); return err }, decArg("1.5"), "convert explicitly: string(x)"},
		{"text ← bool", func(a core.Value) error { _, err := core.TextArg("f", "first", a); return err }, core.BoolValue(false), "convert explicitly: string(x)"},
		{"text ← date", func(a core.Value) error { _, err := core.TextArg("f", "first", a); return err }, core.DateValue(d), ""},
		{"text ← array", func(a core.Value) error { _, err := core.TextArg("f", "first", a); return err }, core.NewArrayValue(nil, false), ""},
	} {
		err := c.read(c.arg)
		require.Error(t, err, c.name)
		require.Equal(t, c.hint, hintOf(err), c.name)
	}
}

// The parameter readers agree with the widening table: every declared type that has a reader, given a value of
// every type (and the values at the edges of the per-value checks), is accepted by its reader exactly where
// TypeSet.Store accepts it (the argument form), with the same value read and the same refusal kind. A text
// parameter of any of the three text types reads through TextArg, a bytes parameter through OctetsArg.
// readerParityExceptions lists the cells where a reader departs from the table today.
func TestReaderStoreParity(t *testing.T) {
	readers := map[string]func(a core.Value) (core.Value, error){
		"int": func(a core.Value) (core.Value, error) {
			n, err := core.IntArg("f", "first", a)
			return core.IntValue(n), err
		},
		"float": func(a core.Value) (core.Value, error) {
			f, err := core.FloatArg("f", "first", a)
			return core.FloatValue(f), err
		},
		"decimal": func(a core.Value) (core.Value, error) {
			d, err := core.DecimalArg("f", "first", a)
			return core.NewDecimalValue(d), err
		},
		"date": func(a core.Value) (core.Value, error) {
			d, err := core.DateArg("f", "first", a)
			return core.DateValue(d), err
		},
		"time": func(a core.Value) (core.Value, error) {
			tm, err := core.TimeArg("f", "first", a)
			return core.NewTimeValue(tm), err
		},
		"string": func(a core.Value) (core.Value, error) {
			s, err := core.TextArg("f", "first", a)
			return core.NewStringValue(s), err
		},
		"runes": func(a core.Value) (core.Value, error) {
			s, err := core.TextArg("f", "first", a)
			return core.NewStringValue(s), err // the text read; Store's runes compared as text
		},
		"bytes": func(a core.Value) (core.Value, error) {
			b, err := core.OctetsArg("f", "first", a)
			return core.NewBytesValue(b, false), err
		},
	}
	// readerParityExceptions: declared type ← sample, where the reader accepts what § 2 refuses (or the reverse).
	readerParityExceptions := map[string]string{
		"bytes ← array":                  "OctetsArg reads an array of octets; the bytes row accepts no array",
		"bytes ← byte":                   "OctetsArg refuses a byte; the bytes row accepts one",
		"bytes ← byte 255":               "OctetsArg refuses a byte; the bytes row accepts one",
		"bytes ← rune":                   "OctetsArg refuses a rune; the bytes row accepts one",
		"bytes ← rune escape":            "OctetsArg refuses a rune; the bytes row accepts one",
		"bytes ← host type with AsBytes": "OctetsArg reads a host type through its AsBytes hook; a host type is accepted only by its own name",
	}
	require.NoError(t, core.SetValueType(232, "core_test.octets", core.ValueTypeDescr{
		Name:    func(core.Value) string { return "core_test.octets" },
		AsBytes: func(core.Value) ([]byte, bool) { return []byte("ab"), true },
	}))
	samples := storeSamples(t)
	samples = append(samples,
		storeSample{"int", "int 2^53+1", core.IntValue(1<<53 + 1)},
		storeSample{"int", "int -(2^53+1)", core.IntValue(-(1<<53 + 1))},
		storeSample{"int", "int 2^53", core.IntValue(1 << 53)},
		storeSample{"byte", "byte 255", core.ByteValue(255)},
		storeSample{"rune", "rune escape", core.RuneValue(0xDCFF)},
		storeSample{"bytes", "bytes, not UTF-8", core.NewBytesValue([]byte{0xff, 'a'}, false)},
		storeSample{"string", "string, frozen", frozenString("ab")},
		storeSample{"core_test.octets", "host type with AsBytes", core.Value{Type: 232}},
	)
	at := core.StoreSite{Form: core.StoreArgument, Func: "f", Name: "first"}
	var departures []string // every cell where the two disagree, reported together
	seen := map[string]bool{}
	for declared, read := range readers {
		set, err := core.NewTypeSet(false, declared)
		require.NoError(t, err)
		for _, s := range samples {
			cell := declared + " ← " + s.what
			stored, storeErr := set.Store(s.v, at)
			got, readErr := read(s.v)
			if why, ok := readerParityExceptions[cell]; ok {
				seen[cell] = true
				require.True(t, (storeErr == nil) != (readErr == nil), "%s: listed as a departure (%s), but the two agree", cell, why)
				continue
			}
			switch {
			case (storeErr == nil) != (readErr == nil):
				departures = append(departures, fmt.Sprintf("%s: store %v, reader %v", cell, storeErr, readErr))
			case storeErr != nil:
				if sk, rk := errs.AsError(storeErr).Kind, errs.AsError(readErr).Kind; sk != rk {
					departures = append(departures, fmt.Sprintf("%s: store raises %s, reader %s", cell, sk, rk))
				}
			default:
				if declared == "runes" {
					text, _ := stored.AsString()
					stored = core.NewStringValue(text)
				}
				if !stored.Equal(got) {
					departures = append(departures, fmt.Sprintf("%s: store %s, reader %s", cell, stored, got))
				}
			}
		}
	}
	slices.Sort(departures)
	require.True(t, len(departures) == 0, "the readers depart from the widening table:\n%s", strings.Join(departures, "\n"))
	for cell := range readerParityExceptions {
		require.True(t, seen[cell], "exception %q names no cell", cell)
	}
}
