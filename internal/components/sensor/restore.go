package sensor

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"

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
	return pyval.DictOf("native_value", v, "native_unit_of_measurement", pyAny(d.NativeUnitOfMeasurement))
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
			if dt, ok := ParseDatetime(s); ok {
				nv = dt
			} else {
				nv = nil
			}
		case "<class 'datetime.date'>":
			s, ok := get("isoformat")
			if !ok {
				return nil
			}
			if dd, ok := ParseDate(s); ok {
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

var isoDateTimeRe = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})[T ](\d{1,2}):(\d{1,2})(?::(\d{1,2})(?:\.(\d{1,6})\d{0,6})?)?(Z|[+-]\d{2}(?::?\d{2})?)?$`)

var isoBareDateRe = regexp.MustCompile(`^(\d{4})-?(\d{2})-?(\d{2})$`)

// ParseDatetime is dt_util.parse_datetime: an ISO 8601 date and time,
// naive when it has no offset.
func ParseDatetime(s string) (pyval.DateTime, bool) {
	// ciso8601 also accepts a bare date (midnight, naive).
	if m := isoBareDateRe.FindStringSubmatch(s); m != nil {
		y, _ := strconv.Atoi(m[1])
		mo, _ := strconv.Atoi(m[2])
		d, _ := strconv.Atoi(m[3])
		if mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) {
			return pyval.DateTime{}, false
		}
		return pyval.NewDateTime(time.Date(y, time.Month(mo), d, 0, 0, 0, 0, time.UTC), nil), true
	}
	m := isoDateTimeRe.FindStringSubmatch(s)
	if m == nil {
		return pyval.DateTime{}, false
	}
	n := func(i int) int { v, _ := strconv.Atoi(m[i]); return v }
	us := 0
	if m[7] != "" {
		us, _ = strconv.Atoi((m[7] + "00000")[:6])
	}
	y, mo, d := n(1), n(2), n(3)
	if mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) || n(4) > 23 || n(5) > 59 || n(6) > 59 {
		return pyval.DateTime{}, false
	}
	wall := time.Date(y, time.Month(mo), d, n(4), n(5), n(6), us*1000, time.UTC)
	var tz *pyval.TZInfo
	switch z := m[8]; {
	case z == "Z":
		tz = pyval.UTC
	case z != "":
		h, _ := strconv.Atoi(z[1:3])
		mins := 0
		if rest := strings.TrimPrefix(z[3:], ":"); rest != "" {
			mins, _ = strconv.Atoi(rest)
		}
		off := h*3600 + mins*60
		if z[0] == '-' {
			off = -off
		}
		tz = pyval.FixedTZ(off)
	}
	return pyval.NewDateTime(wall, tz), true
}

func daysIn(y, m int) int {
	return time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

var isoDateRe = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})$`)

// ParseDate is dt_util.parse_date (strptime with "%Y-%m-%d").
func ParseDate(s string) (pyval.Date, bool) {
	m := isoDateRe.FindStringSubmatch(s)
	if m == nil {
		return pyval.Date{}, false
	}
	y, _ := strconv.Atoi(m[1])
	mo, _ := strconv.Atoi(m[2])
	d, _ := strconv.Atoi(m[3])
	if y < 1 || mo < 1 || mo > 12 || d < 1 || d > daysIn(y, mo) {
		return pyval.Date{}, false
	}
	return pyval.Date{Year: y, Month: time.Month(mo), Day: d}, true
}
