package number

import (
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// ExtraStoredData is NumberExtraStoredData: the native values saved with
// the state.
type ExtraStoredData struct {
	NativeMaxValue          *float64
	NativeMinValue          *float64
	NativeStep              *float64
	NativeUnitOfMeasurement *string
	NativeValue             *float64
}

func optF(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

// AsDict implements entity.ExtraStoredData (dataclasses.asdict).
func (d *ExtraStoredData) AsDict() *pyval.Dict {
	var u any
	if d.NativeUnitOfMeasurement != nil {
		u = *d.NativeUnitOfMeasurement
	}
	return pyval.DictOf(
		"native_max_value", optF(d.NativeMaxValue),
		"native_min_value", optF(d.NativeMinValue),
		"native_step", optF(d.NativeStep),
		"native_unit_of_measurement", u,
		"native_value", optF(d.NativeValue),
	)
}

// ExtraStoredDataFromDict is NumberExtraStoredData.from_dict; nil when a
// key is missing. Non-numeric values become nil.
func ExtraStoredDataFromDict(restored *pyval.Dict) *ExtraStoredData {
	if restored == nil {
		return nil
	}
	keys := []string{"native_max_value", "native_min_value", "native_step", "native_unit_of_measurement", "native_value"}
	vals := make([]any, len(keys))
	for i, k := range keys {
		v, ok := restored.GetStr(k)
		if !ok {
			return nil
		}
		vals[i] = v
	}
	f := func(v any) *float64 {
		if x, ok := pyval.AsFloat(v); ok && pyval.IsNumber(v) {
			if _, isBool := v.(bool); !isBool {
				return &x
			}
		}
		return nil
	}
	d := &ExtraStoredData{NativeMaxValue: f(vals[0]), NativeMinValue: f(vals[1]), NativeStep: f(vals[2]), NativeValue: f(vals[4])}
	if s, ok := vals[3].(string); ok {
		d.NativeUnitOfMeasurement = &s
	}
	return d
}

// RestoreEntity is RestoreNumber: a number saving its native values for
// the next run.
type RestoreEntity struct {
	Entity
	entity.Restore
}

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (e *RestoreEntity) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	p := e.props()
	mx, mn := p.NativeMaxValue(), p.NativeMinValue()
	return &ExtraStoredData{
		NativeMaxValue:          &mx,
		NativeMinValue:          &mn,
		NativeStep:              p.NativeStep(),
		NativeUnitOfMeasurement: p.NativeUnitOfMeasurement(),
		NativeValue:             p.NativeValue(),
	}, nil
}

// LastNumberData returns the native values saved by the previous run
// (async_get_last_number_data), or nil.
func (e *RestoreEntity) LastNumberData() *ExtraStoredData {
	x := e.LastExtraData()
	if x == nil {
		return nil
	}
	return ExtraStoredDataFromDict(x.AsDict())
}
