package sensor

import (
	"errors"
	"math/big"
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

// ParseRat parses a finite numeric state string into an exact *big.Rat,
// rejecting NaN, Inf, and non-numeric strings.
func ParseRat(s string) (*big.Rat, bool) {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil, false
	}
	low := strings.ToLower(strings.TrimLeft(t, "+-"))
	if strings.HasPrefix(low, "inf") || strings.HasPrefix(low, "nan") || strings.HasPrefix(low, "snan") {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(t)
	if !ok {
		return nil, false
	}
	return r, true
}

// RoundRatHalfEven rounds r to digits decimal places using IEEE/Python
// ROUND_HALF_EVEN and returns it as a Decimal string.
func RoundRatHalfEven(r *big.Rat, digits int) Decimal {
	if r == nil {
		return ""
	}
	neg := r.Sign() < 0
	absR := new(big.Rat).Abs(r)

	pow10 := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(max(digits, 0))), nil)
	scaled := new(big.Rat).Mul(absR, new(big.Rat).SetInt(pow10))

	num := scaled.Num()
	den := scaled.Denom()
	q, rem := new(big.Int).QuoRem(num, den, new(big.Int))

	twoRem := new(big.Int).Lsh(rem, 1)
	cmp := twoRem.Cmp(den)
	if cmp > 0 || (cmp == 0 && q.Bit(0) == 1) {
		q.Add(q, big.NewInt(1))
	}

	var sb strings.Builder
	if neg && q.Sign() != 0 {
		sb.WriteByte('-')
	}
	s := q.String()
	if digits <= 0 {
		sb.WriteString(s)
		return Decimal(sb.String())
	}
	if len(s) <= digits {
		sb.WriteString("0.")
		sb.WriteString(strings.Repeat("0", digits-len(s)))
		sb.WriteString(s)
	} else {
		split := len(s) - digits
		sb.WriteString(s[:split])
		sb.WriteByte('.')
		sb.WriteString(s[split:])
	}
	return Decimal(sb.String())
}

// FormatRatDecimal formats an exact rational as a clean Decimal string,
// stripping trailing fractional zeros.
func FormatRatDecimal(r *big.Rat) Decimal {
	if r == nil {
		return ""
	}
	if r.Sign() == 0 {
		return "0"
	}
	if r.IsInt() {
		return Decimal(r.Num().String())
	}
	s := string(RoundRatHalfEven(r, 18))
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
	}
	return Decimal(s)
}
