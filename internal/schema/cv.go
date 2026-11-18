package schema

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"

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

// Icon is cv.icon.
func Icon(v any) (any, error) {
	s, err := String(v)
	if err != nil {
		return nil, err
	}
	if !strings.Contains(s.(string), ":") {
		return nil, Errorf(`Icons should be specified in the form "prefix:name"`)
	}
	return s, nil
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

var (
	// Latitude is cv.latitude.
	Latitude = Msg(All(CoerceFloat, Range(RangeOpts{Min: -90.0, Max: 90.0})), "invalid latitude")
	// Longitude is cv.longitude.
	Longitude = Msg(All(CoerceFloat, Range(RangeOpts{Min: -180.0, Max: 180.0})), "invalid longitude")
)

// URL is cv.url: an http or https URL with a host.
func URL(v any) (any, error) {
	s := strings.TrimSpace(pyval.Str(v))
	if strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return nil, Errorf("invalid url")
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.ContainsFunc(u.Hostname(), unicode.IsSpace) {
		return nil, Errorf("invalid url")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n > 65535 {
			return nil, Errorf("invalid url")
		}
	}
	if u.Host == "" {
		return nil, Errorf("expected a URL")
	}
	return s, nil
}

// URLNoPath is cv.url_no_path.
func URLNoPath(v any) (any, error) {
	s, err := URL(v)
	if err != nil {
		return nil, err
	}
	if u, _ := url.Parse(s.(string)); u.Path != "" && u.Path != "/" {
		return nil, Errorf("url is not allowed to have a path component")
	}
	return s, nil
}
