package schema

import (
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// Validators of helpers/config_validation.py.

// String is cv.string: str(value) except for None, lists and mappings.
func String(v any) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, Errorf("string value is None")
	case string:
		return x, nil
	case *pyval.List, *pyval.Dict, []any:
		return nil, Errorf("value should be a string")
	}
	return pyval.Str(v), nil
}

// Boolean is cv.boolean.
func Boolean(v any) (any, error) {
	switch x := v.(type) {
	case bool:
		return x, nil
	case string:
		s := strings.TrimSpace(strings.ToLower(x))
		switch s {
		case "1", "true", "yes", "on", "enable":
			return true, nil
		case "0", "false", "no", "off", "disable":
			return false, nil
		}
		return nil, Errorf("invalid boolean value " + s)
	case int64:
		return x != 0, nil
	case float64:
		return x != 0, nil
	}
	return nil, Errorf("invalid boolean value " + pyval.Str(v))
}

var (
	// Byte is cv.byte: an int in 0..255.
	Byte = All(CoerceInt, Range(RangeOpts{Min: int64(0), Max: int64(255)}))
	// SmallFloat is cv.small_float: a float in 0..1.
	SmallFloat = All(CoerceFloat, Range(RangeOpts{Min: int64(0), Max: int64(1)}))
	// PositiveInt is cv.positive_int: an int >= 0.
	PositiveInt = All(CoerceInt, Range(RangeOpts{Min: int64(0)}))
	// PositiveFloat is cv.positive_float: a float >= 0.
	PositiveFloat = All(CoerceFloat, Range(RangeOpts{Min: int64(0)}))
)
