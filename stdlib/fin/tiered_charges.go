package fin

import (
	"errors"
	"unsafe"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128"

	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/core/member/members"
	"github.com/jokruger/kavun/core/value"
	"github.com/jokruger/kavun/fspec"
)

// fin.tiered_charges is an immutable amount-banded fee table: per band a rate plus a fixed amount, and the computed
// charge clamped to [min, max] (a max of 0 means no cap). It has no rate() and no accrue(): a fixed component is
// money, not a rate (fin128's own reasoning). Built only by fin.tiered_charges(text) or
// fin.tiered_charges(bands, min, max).

const tieredChargesTypeName = "fin.tiered_charges"

// TieredChargesDefault is the type's default value, the zero-rate table "0:0" with no bounds.
var TieredChargesDefault = func() fin128.TieredCharges {
	t, _ := fin128.ParseTieredCharges("0:0")
	return t
}()

func NewTieredChargesValue(t fin128.TieredCharges) core.Value {
	return core.Value{Type: value.FinTieredCharges, Immutable: true, Ptr: unsafe.Pointer(&t)}
}

func TieredChargesOf(v core.Value) fin128.TieredCharges {
	return *(*fin128.TieredCharges)(v.Ptr)
}

// NewTieredChargesFrom is fin.tiered_charges for a Go caller: the table from its text form (bounds included:
// "…; min=25, max=500"), from an array of {from, rate, fixed} records plus the bounds, or with no argument the zero
// table. Any other count raises wrong_num_arguments named ctx, quoting the function's declared template (its entry in
// the module's table, so the two cannot drift).
func NewTieredChargesFrom(ctx string, args []core.Value) (core.Value, error) {
	if len(args) == 0 {
		return NewTieredChargesValue(TieredChargesDefault), nil
	}
	r, err := tieredChargesFrom(ctx, args)
	if errors.Is(err, core.ErrArgCount) {
		// the sentinel is the dispatcher's to translate; a Go caller has no dispatcher, so it is answered here
		return core.Undefined, core.ArgCountError(core.ValueTypes[value.ModuleFin].Methods[members.TieredCharges].Sig, ctx, args)
	}
	return r, err
}

// tieredChargesFrom is NewTieredChargesFrom's body, also the fin.tiered_charges table entry's: it refuses a count
// with core.ErrArgCount, which only a dispatcher (or the exported wrapper) may translate.
func tieredChargesFrom(ctx string, args []core.Value) (core.Value, error) {
	if len(args) == 1 && isTableText(args[0]) {
		text, err := tableText(ctx, args[0])
		if err != nil {
			return core.Undefined, err
		}
		t, err := fin128.ParseTieredCharges(text)
		if err != nil {
			return core.Undefined, Error(ctx, err)
		}
		return NewTieredChargesValue(t), nil
	}
	switch len(args) {
	case 1:
		// the text reading: anything but text is the wrong type for it, never the wrong count
		return core.Undefined, core.ParamTypeError(ctx, "table", "string", args[0])
	case 3:
	default:
		return core.Undefined, core.ErrArgCount
	}
	var bands []fin128.ChargeBand
	err := bandArray(ctx, "bands", "array", args[0], func(at string, e core.Value) error {
		m, err := recordFields(ctx, at, e, "from", "rate", "fixed")
		if err != nil {
			return err
		}
		var f [3]dec128.Dec128
		for i, k := range []string{"from", "rate", "fixed"} {
			if f[i], err = core.DecimalArg(ctx, at+"."+k, m[k]); err != nil {
				return err
			}
		}
		bands = append(bands, fin128.ChargeBand{From: f[0], Rate: f[1], Fixed: f[2]})
		return nil
	})
	if err != nil {
		return core.Undefined, err
	}
	minimum, err := core.DecimalArg(ctx, "min", args[1])
	if err != nil {
		return core.Undefined, err
	}
	maximum, err := core.DecimalArg(ctx, "max", args[2])
	if err != nil {
		return core.Undefined, err
	}
	t, err := fin128.NewTieredCharges(bands, minimum, maximum)
	if err != nil {
		return core.Undefined, Error(ctx, err)
	}
	return NewTieredChargesValue(t), nil
}

func tieredChargesEqual(a, b fin128.TieredCharges) bool {
	x, y := a.Bands(), b.Bands()
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		if !decimalsEqual(x[i].From, y[i].From) || !decimalsEqual(x[i].Rate, y[i].Rate) || !decimalsEqual(x[i].Fixed, y[i].Fixed) {
			return false
		}
	}
	amin, amax := a.Bounds()
	bmin, bmax := b.Bounds()
	return decimalsEqual(amin, bmin) && decimalsEqual(amax, bmax)
}

func chargeBandValue(b fin128.ChargeBand) core.Value {
	return core.NewRecordValue(map[string]core.Value{
		"from":  core.NewDecimalValue(b.From),
		"rate":  core.NewDecimalValue(b.Rate),
		"fixed": core.NewDecimalValue(b.Fixed),
	}, false)
}

// An immutable amount-banded fee table: per band a rate plus a fixed amount, the charge clamped.
//
// ## Overview
//
// `fin.tiered_charges` is owned by the [`fin`](kavun:module/fin) module (see [Rate and charge
// tables](kavun:module/fin#rate-and-charge-tables) for what the four tables share). It is built from a one-line text
// form or from band records:
//
// | text form | band record |
// | --- | --- |
// | `"0:0.015+2.00, 1000:0.01; min=25, max=500"` — a rate plus a fixed amount per band, the charge clamped | `{from, rate, fixed}`, with `(bands, min, max)`; `max` 0 = no cap |
//
// `rule` is a [`fin.banding`](kavun:type/fin.banding): `fin.banding.whole` (the band the amount lands in applies to
// all of it) or `fin.banding.marginal` (each slice at its own band's rate). A tiered charge has no `rate` member: a fixed charge is money, not a rate (`tc.rate(…)` is `invalid_method`).
//
//kavun:type fin.tiered_charges

// TypeTieredCharges is the fin.tiered_charges type descriptor.
var TypeTieredCharges = core.ValueTypeDescr{
	Name: core.ConstHook(tieredChargesTypeName), // PURE by contract
	String: func(v core.Value) string {
		return tableSource(tieredChargesTypeName, TieredChargesOf(v).String())
	}, // PURE by contract
	Format: func(v core.Value, sp fspec.FormatSpec) (string, error) { // PURE by contract
		return tableFormat(v, tieredChargesTypeName, TieredChargesOf(v).String(), sp)
	},
	Interface:    func(v core.Value) any { return TieredChargesOf(v) },                                      // PURE by contract
	EncodeJSON:   func(v core.Value) ([]byte, error) { return tableJSON(TieredChargesOf(v).String()), nil }, // PURE by contract: the text form, as a JSON string
	EncodeBinary: func(v core.Value) ([]byte, error) { return []byte(TieredChargesOf(v).String()), nil },    // PURE by contract
	DecodeBinary: func(v *core.Value, data []byte) error { // IMPURE by contract (mutates target): re-validated through the constructor
		r, err := tieredChargesFrom(tieredChargesTypeName, []core.Value{core.NewStringValue(string(data))})
		if err != nil {
			return err
		}
		*v = r
		return nil
	},
	IsTrue: func(v core.Value) (bool, error) { // PURE by contract
		return !tieredChargesEqual(TieredChargesOf(v), TieredChargesDefault), nil
	},
	Len: core.ConstHook(int64(1)), // PURE by contract
	Equal: func(v core.Value, other core.Value, final bool) bool { // PURE by contract: band by band and the bounds, numerically
		if other.Type == value.FinTieredCharges {
			return tieredChargesEqual(TieredChargesOf(v), TieredChargesOf(other))
		}
		if final {
			return false
		}
		return core.ValueTypes[other.Type].Equal(other, v, true)
	},
	AsString: func(v core.Value) (string, bool) { return TieredChargesOf(v).String(), true }, // PURE by contract
	Footprint: func(v core.Value, _ func(core.Value)) int64 { // PURE by contract: the table and its bands
		return tableFootprint(unsafe.Sizeof(fin128.TieredCharges{}), TieredChargesOf(v).Len(), unsafe.Sizeof(fin128.ChargeBand{}))
	},

	Methods: tieredChargesMethods,
}
