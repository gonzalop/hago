package pyval

import (
	"math"
	"math/big"
	"time"
)

var timedeltaArgs = []string{"days", "seconds", "microseconds", "milliseconds", "minutes", "hours", "weeks"}

// microseconds per unit of timedeltaArgs.
var timedeltaFactors = []int64{86400e6, 1e6, 1, 1e3, 60e6, 3600e6, 604800e6}

// TimeDeltaNew is the datetime.timedelta constructor. Float components are
// summed exactly and rounded half to even, as CPython does.
func TimeDeltaNew(args []any, kwargs []Kwarg) (any, error) {
	zero := make([]any, len(timedeltaArgs))
	for i := range zero {
		zero[i] = int64(0)
	}
	v, err := BindArgs("timedelta", args, kwargs, timedeltaArgs, zero)
	if err != nil {
		return nil, err
	}
	sum := new(big.Rat)
	for i, x := range v {
		var r *big.Rat
		switch n := x.(type) {
		case bool:
			r = new(big.Rat)
			if n {
				r.SetInt64(1)
			}
		case int64:
			r = new(big.Rat).SetInt64(n)
		case *big.Int:
			r = new(big.Rat).SetInt(n)
		case float64:
			if math.IsNaN(n) {
				return nil, ValueError("cannot convert float NaN to integer")
			}
			if math.IsInf(n, 0) {
				return nil, Errorf("OverflowError", "cannot convert float infinity to integer")
			}
			r = new(big.Rat).SetFloat64(n)
		default:
			return nil, TypeError("unsupported type for timedelta %s component: %s", timedeltaArgs[i], TypeName(x))
		}
		sum.Add(sum, r.Mul(r, new(big.Rat).SetInt64(timedeltaFactors[i])))
	}
	us := roundHalfEven(sum)
	limit := new(big.Int).Mul(big.NewInt(maxDeltaDays+1), big.NewInt(86400e6))
	if us.CmpAbs(limit) >= 0 {
		days := new(big.Int).Div(us, big.NewInt(86400e6))
		return nil, Errorf("OverflowError", "days=%s; must have magnitude <= %d", days, maxDeltaDays)
	}
	return deltaFromMicros(us), nil
}

// FromTimestamp is datetime.fromtimestamp(ts, tz): the seconds are split
// like CPython's _PyTime_ObjectToTimeval, with the microseconds rounded
// half to even.
func FromTimestamp(ts any, tz *TZInfo) (DateTime, error) {
	var sec, us int64
	switch n := ts.(type) {
	case bool:
		if n {
			sec = 1
		}
	case int64:
		sec = n
	case float64:
		if math.IsNaN(n) {
			return DateTime{}, ValueError("Invalid value NaN (not a number)")
		}
		if math.IsInf(n, 0) {
			return DateTime{}, Errorf("OverflowError", "cannot convert float infinity to integer")
		}
		ip, fp := math.Modf(n)
		fp = math.RoundToEven(fp * 1e6)
		if fp >= 1e6 {
			fp -= 1e6
			ip++
		} else if fp < 0 {
			fp += 1e6
			ip--
		}
		if ip < -1<<62 || ip > 1<<62 {
			return DateTime{}, Errorf("OverflowError", "timestamp out of range for platform time_t")
		}
		sec, us = int64(ip), int64(fp)
	case *big.Int:
		return DateTime{}, Errorf("OverflowError", "timestamp out of range for platform time_t")
	default:
		return DateTime{}, TypeError("'%s' object cannot be interpreted as an integer", TypeName(ts))
	}
	// datetime's range is years 1..9999.
	if sec < -62135596800 || sec > 253402300799 {
		return DateTime{}, ValueError("year is out of range")
	}
	return FromInstant(time.Unix(sec, us*1000).UTC(), tz), nil
}
