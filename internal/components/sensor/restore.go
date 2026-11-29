package sensor

import (
	"errors"
	"regexp"
	"strings"

	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// ExtraStoredData is SensorExtraStoredData: the native value and unit
// saved with the state.
type ExtraStoredData struct {
	NativeValue             any
	NativeUnitOfMeasurement *string
}

// AsDict implements entity.ExtraStoredData.
func (d *ExtraStoredData) AsDict() *pyval.Dict {
	v := d.NativeValue
	switch x := v.(type) {
	case pyval.Date:
		v = pyval.DictOf("__type", "<class 'datetime.date'>", "isoformat", x.PyStr())
	case pyval.DateTime:
		v = pyval.DictOf("__type", "<class 'datetime.datetime'>", "isoformat", x.IsoFormat("T"))
	case Decimal:
		v = pyval.DictOf("__type", "<class 'decimal.Decimal'>", "decimal_str", string(x))
	}
	return pyval.DictOf("native_value", v, "native_unit_of_measurement", pyval.Ptr(d.NativeUnitOfMeasurement))
}

// ExtraStoredDataFromDict is SensorExtraStoredData.from_dict; nil when the
// data is incomplete or invalid.
func ExtraStoredDataFromDict(restored *pyval.Dict) *ExtraStoredData {
	if restored == nil {
		return nil
	}
	nv, ok1 := restored.GetStr("native_value")
	nu, ok2 := restored.GetStr("native_unit_of_measurement")
	if !ok1 || !ok2 {
		return nil
	}
	if d, ok := nv.(*pyval.Dict); ok {
		typ, ok := d.GetStr("__type")
		if !ok {
			return nil
		}
		get := func(k string) (string, bool) {
			v, ok := d.GetStr(k)
			s, _ := v.(string)
			return s, ok
		}
		switch typ {
		case "<class 'datetime.datetime'>":
			s, ok := get("isoformat")
			if !ok {
				return nil
			}
			if dt, ok := dtutil.ParseDatetime(s); ok {
				nv = dt
			} else {
				nv = nil
			}
		case "<class 'datetime.date'>":
			s, ok := get("isoformat")
			if !ok {
				return nil
			}
			if dd, ok := dtutil.ParseDate(s); ok {
				nv = dd
			} else {
				nv = nil
			}
		case "<class 'decimal.Decimal'>":
			s, ok := get("decimal_str")
			if !ok {
				return nil
			}
			dec, err := ParseDecimal(s)
			if err != nil {
				return nil
			}
			nv = dec
		}
	}
	var unit *string
	if s, ok := nu.(string); ok {
		unit = &s
	}
	return &ExtraStoredData{NativeValue: nv, NativeUnitOfMeasurement: unit}
}

var decimalRe = regexp.MustCompile(`^[+-]?((\d(_?\d)*)?(\.(\d(_?\d)*)?)?([eE][+-]?\d(_?\d)*)?|(?i:inf|infinity|s?nan\d*))$`)

// ParseDecimal is Decimal(s) for a string; the result keeps s (trimmed) as
// its str().
func ParseDecimal(s string) (Decimal, error) {
	t := strings.TrimSpace(s)
	if !decimalRe.MatchString(t) || strings.Trim(t, "+-.eE_") == "" || !strings.ContainsAny(t, "0123456789nNiI") {
		return "", errors.New("InvalidOperation")
	}
	return Decimal(t), nil
}

// RestoreEntity is RestoreSensor: a sensor saving its native value and
// unit for the next run.
type RestoreEntity struct {
	Entity
	entity.Restore
}

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (e *RestoreEntity) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	p := e.props()
	return &ExtraStoredData{NativeValue: p.NativeValue(), NativeUnitOfMeasurement: p.NativeUnitOfMeasurement()}, nil
}

// LastSensorData returns the native value and unit saved by the previous
// run (async_get_last_sensor_data), or nil.
func (e *RestoreEntity) LastSensorData() *ExtraStoredData {
	x := e.LastExtraData()
	if x == nil {
		return nil
	}
	return ExtraStoredDataFromDict(x.AsDict())
}
