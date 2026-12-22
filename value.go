package kavun

import (
	"encoding/json"
	"fmt"
	"time"
	"uuid"

	"github.com/jokruger/dec128"
	"github.com/jokruger/fin128/civil"
	"github.com/jokruger/kavun/core"
	"github.com/jokruger/kavun/errs"
	kjson "github.com/jokruger/kavun/stdlib/json"
)

func MustValueOf(v any) core.Value {
	nv, err := ValueOf(v)
	if err != nil {
		panic(err)
	}
	return nv
}

func ValueOf(v any) (core.Value, error) {
	return valueOf(v, 0)
}

// valueOf is ValueOf at nesting level depth: a Go slice or map nested past core.MaxNestingDepth (one holding itself
// included) is refused with the fatal core.NestingError.
func valueOf(v any, depth int) (core.Value, error) {
	switch v.(type) {
	case []any, map[string]any:
		if depth >= core.MaxNestingDepth {
			return core.Undefined, core.NestingError("ValueOf")
		}
	}
	switch v := v.(type) {
	case nil:
		return core.Undefined, nil

	case bool:
		return core.BoolValue(v), nil

	case byte:
		return core.ByteValue(v), nil

	case []byte:
		return core.NewBytesValue(v, false), nil

	case rune:
		return core.RuneValue(v), nil

	case []rune:
		return core.NewRunesValue(v, false), nil

	case int:
		return core.IntValue(int64(v)), nil

	case int64:
		return core.IntValue(v), nil

	case float64:
		return core.FloatValue(v), nil

	case string:
		return core.NewStringValue(v), nil

	case json.Number:
		// What encoding/json keeps under UseNumber: converted by json.decode's rule (int, else float; a
		// magnitude that does not fit is an error), never through float64 first.
		nv, err := kjson.DecodeNumber(string(v))
		if err != nil {
			return core.Undefined, fmt.Errorf("cannot convert json.Number: %w", err)
		}
		return nv, nil

	case dec128.Dec128:
		return core.NewDecimalValue(v), nil

	case time.Time:
		return core.NewTimeValue(v), nil

	case civil.Date:
		return core.DateValue(v), nil

	case uuid.UUID:
		return core.UUIDValue(v), nil

	case error:
		return core.NewErrorValue(core.NewStringValue(v.Error()), core.KindUser, errs.CategoryUser, false), nil

	case []string:
		arr := make([]core.Value, len(v))
		for i, e := range v {
			nv, err := valueOf(e, depth+1)
			if err != nil {
				return core.Undefined, err
			}
			arr[i] = nv
		}
		return core.NewArrayValue(arr, false), nil

	case []any:
		arr := make([]core.Value, len(v))
		for i, e := range v {
			nv, err := valueOf(e, depth+1)
			if err != nil {
				return core.Undefined, err
			}
			arr[i] = nv
		}
		return core.NewArrayValue(arr, false), nil

	case map[string]any:
		kv := make(map[string]core.Value)
		for vk, vv := range v {
			nv, err := valueOf(vv, depth+1)
			if err != nil {
				return core.Undefined, err
			}
			kv[vk] = nv
		}
		return core.NewRecordValue(kv, false), nil

	case core.NativeFunc:
		return core.NewBuiltinClosureValue("anonymous", core.SignatureOf(0, true), v), nil

	case core.Value:
		if core.IsModule(v.Type) {
			return core.Undefined, core.HostModuleError("ValueOf", core.ModuleValueName(v))
		}
		return v, nil

	case []core.Value:
		for _, e := range v {
			if core.IsModule(e.Type) {
				return core.Undefined, core.HostModuleError("ValueOf", core.ModuleValueName(e))
			}
		}
		return core.NewArrayValue(v, false), nil

	case map[string]core.Value:
		for _, e := range v {
			if core.IsModule(e.Type) {
				return core.Undefined, core.HostModuleError("ValueOf", core.ModuleValueName(e))
			}
		}
		return core.NewRecordValue(v, false), nil

	default:
		return core.Undefined, fmt.Errorf("cannot convert to object: %T", v)
	}
}
