package schema

import (
	"net/url"
	"strconv"
	"strings"
	"unicode"

	"github.com/gonzalop/hago/internal/dtutil"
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

// Time is cv.time: a datetime.time, or a string dt_util.parse_time reads.
func Time(v any) (any, error) {
	if t, ok := v.(pyval.Time); ok {
		return t, nil
	}
	if t, ok := dtutil.ParseTime(pyval.Str(v)); ok {
		return t, nil
	}
	return nil, Errorf("Invalid time specified: " + pyval.Str(v))
}

// Date is cv.date: a datetime.date, or a "%Y-%m-%d" string.
func Date(v any) (any, error) {
	switch x := v.(type) {
	case pyval.Date:
		return x, nil
	case pyval.DateTime:
		return x, nil // a datetime is a date
	case string:
		if d, ok := dtutil.ParseDate(x); ok {
			return d, nil
		}
		return nil, Errorf("Could not parse date")
	}
	return nil, Errorf("Not a parseable type")
}

// Datetime is cv.datetime: a datetime.datetime, or an ISO 8601 string.
func Datetime(v any) (any, error) {
	if dt, ok := v.(pyval.DateTime); ok {
		return dt, nil
	}
	if s, ok := v.(string); ok {
		if dt, ok := dtutil.ParseDatetime(s); ok {
			return dt, nil
		}
	}
	return nil, Errorf("Invalid datetime specified: " + pyval.Str(v))
}
