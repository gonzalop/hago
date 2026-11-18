package template

import (
	"math"
	"time"

	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
)

// dateStrFormat is DATE_STR_FORMAT, timestamp_custom's default format.
const dateStrFormat = "%Y-%m-%d %H:%M:%S"

// zone is DEFAULT_TIME_ZONE.
func (e *Env) zone() *pyval.TZInfo {
	if e.Zone != nil {
		return e.Zone()
	}
	return pyval.UTC
}

// now is dt_util.now(): the current time in the default zone.
func (e *Env) now() pyval.DateTime {
	var t time.Time
	if e.Now != nil {
		t = e.Now()
	} else {
		t = time.Now()
	}
	return pyval.FromInstant(t.UTC().Truncate(time.Microsecond), e.zone())
}

// asLocal is dt_util.as_local.
func (e *Env) asLocal(dt pyval.DateTime) pyval.DateTime {
	z := e.zone()
	if dt.TZ == z {
		return dt
	}
	if dt.TZ == nil {
		dt = pyval.NewDateTime(dt.Wall(), z)
	}
	return dt.AsTimezone(z)
}

// usesTime records that the render read the clock (render_info.has_time).
func (r *Renderer) usesTime() {
	if r.Info != nil {
		r.Info.HasTime = true
	}
}

// precisionArg is a precision argument as _get_timestring compares it:
// one that equals no unit count (a str, 1.5) shows all units, like 0.
func precisionArg(v any) int {
	if f, ok := v.(float64); ok && f == math.Trunc(f) && math.Abs(f) < 1<<31 {
		return int(f)
	}
	if n, ok := pyval.AsIndex(v); ok {
		return n
	}
	return 0
}

// registerDatetime is the datetime extension (template/extensions/datetime.py).
func registerDatetime(e *Env) {
	e.define("as_datetime", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("as_datetime", args, kwargs, []string{"value", "default"}, pyval.Required, missing)
		if err != nil {
			return nil, err
		}
		switch v := a[0].(type) {
		case pyval.DateTime:
			return v, nil
		case pyval.Date:
			return pyval.NewDateTime(time.Date(v.Year, v.Month, v.Day, 0, 0, 0, 0, time.UTC), nil), nil
		}
		if f, err := pyFloat(a[0]); err == nil {
			dt, err := pyval.FromTimestamp(f, pyval.UTC)
			if err == nil || !catchable(err) {
				return dt, err
			}
		} else if !catchable(err) {
			return nil, err
		}
		if s, ok := a[0].(string); ok {
			if dt, ok := dtutil.ParseDatetime(s); ok {
				return dt, nil
			}
		}
		if a[1] != missing {
			return a[1], nil
		}
		if _, ok := a[0].(string); ok {
			return nil, nil
		}
		return nil, r.NoDefault("as_datetime", a[0])
	}, true, true, false)
	e.define("as_local", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("as_local", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		dt, ok := a[0].(pyval.DateTime)
		if !ok {
			return nil, pyval.Errorf("AttributeError", "'%s' object has no attribute 'tzinfo'", pyval.TypeName(a[0]))
		}
		return r.env.asLocal(dt), nil
	}, true, true, false)
	e.define("as_timedelta", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("as_timedelta", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		s, ok := a[0].(string)
		if !ok {
			return nil, pyval.TypeError("expected string or bytes-like object, got '%s'", pyval.TypeName(a[0]))
		}
		if d, ok := dtutil.ParseDuration(s); ok {
			return d, nil
		}
		return nil, nil
	}, true, true, false)
	e.define("as_timestamp", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("as_timestamp", args, kwargs, []string{"value", "default"}, pyval.Required, missing)
		if err != nil {
			return nil, err
		}
		if dt, ok := a[0].(pyval.DateTime); ok {
			return dt.Timestamp(), nil
		}
		s, err := r.Str(a[0])
		if err != nil {
			return nil, err
		}
		if dt, ok := dtutil.ParseDatetime(s); ok {
			return dt.Timestamp(), nil
		}
		if a[1] != missing {
			return a[1], nil
		}
		return nil, r.NoDefault("as_timestamp", a[0])
	}, true, true, false)
	e.define("strptime", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("strptime", args, kwargs, []string{"string", "fmt", "default"}, pyval.Required, pyval.Required, missing)
		if err != nil {
			return nil, err
		}
		s, sok := a[0].(string)
		f, fok := a[1].(string)
		if sok && fok {
			dt, err := pyval.Strptime(s, f)
			if err == nil {
				return dt, nil
			}
			if !catchable(err) {
				return nil, err
			}
		}
		if a[2] != missing {
			return a[2], nil
		}
		return nil, r.NoDefault("strptime", a[0])
	}, true, false, false)
	e.Globals["timedelta"] = &pyval.Func{Name: "timedelta", Fn: pyval.TimeDeltaNew}

	// fromTimestamp is the try block of the timestamp_* filters.
	fromTimestamp := func(name string, defaults []any, names []string, do func(r *Renderer, dt pyval.DateTime, a []any) (any, error)) hostFn {
		return func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind(name, args, kwargs, names, defaults...)
			if err != nil {
				return nil, err
			}
			dt, err := pyval.FromTimestamp(a[0], pyval.UTC)
			var res any
			if err == nil {
				res, err = do(r, dt, a)
			}
			if err == nil || !catchable(err) {
				return res, err
			}
			if d := a[len(a)-1]; d != missing {
				return d, nil
			}
			return nil, r.NoDefault(name, a[0])
		}
	}
	e.define("timestamp_custom", fromTimestamp("timestamp_custom",
		[]any{pyval.Required, dateStrFormat, true, missing}, []string{"value", "date_format", "local", "default"},
		func(r *Renderer, dt pyval.DateTime, a []any) (any, error) {
			if pyval.Truthy(a[2]) {
				dt = r.env.asLocal(dt)
			}
			f, ok := a[1].(string)
			if !ok {
				return nil, pyval.TypeError("strftime() argument 1 must be str, not %s", pyval.TypeName(a[1]))
			}
			return pyval.Strftime(dt, f), nil
		}), false, true, false)
	e.define("timestamp_local", fromTimestamp("timestamp_local",
		[]any{pyval.Required, missing}, []string{"value", "default"},
		func(r *Renderer, dt pyval.DateTime, _ []any) (any, error) {
			return r.env.asLocal(dt).IsoFormat("T"), nil
		}), false, true, false)
	e.define("timestamp_utc", fromTimestamp("timestamp_utc",
		[]any{pyval.Required, missing}, []string{"value", "default"},
		func(_ *Renderer, dt pyval.DateTime, _ []any) (any, error) {
			return dt.IsoFormat("T"), nil
		}), false, true, false)
	e.Tests["datetime"] = func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (bool, error) {
		_, ok := v.(pyval.DateTime)
		return ok, nil
	}
	e.Tests["timedelta"] = func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (bool, error) {
		_, ok := v.(pyval.TimeDelta)
		return ok, nil
	}

	e.define("now", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if _, err := bind("now", args, kwargs, nil); err != nil {
			return nil, err
		}
		r.usesTime()
		return r.env.now(), nil
	}, true, false, false)
	e.define("utcnow", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if _, err := bind("utcnow", args, kwargs, nil); err != nil {
			return nil, err
		}
		r.usesTime()
		return r.env.now().AsTimezone(pyval.UTC), nil
	}, true, false, false)
	e.define("today_at", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("today_at", args, kwargs, []string{"time_str"}, "")
		if err != nil {
			return nil, err
		}
		r.usesTime()
		// start_of_local_day
		w := r.env.now().Wall()
		today := pyval.NewDateTime(time.Date(w.Year(), w.Month(), w.Day(), 0, 0, 0, 0, time.UTC), r.env.zone())
		if !pyval.Truthy(a[0]) {
			return today, nil
		}
		s := pyval.Str(a[0])
		t, ok := dtutil.ParseTime(s)
		if !ok {
			return nil, pyval.ValueError("could not convert %s to datetime: '%s'", pyval.TypeName(a[0]), s)
		}
		return pyval.NewDateTime(time.Date(w.Year(), w.Month(), w.Day(), t.Hour, t.Minute, t.Second, 0, time.UTC), r.env.zone()), nil
	}, true, true, false)
	relative := func(name string, future bool, defPrecision any) hostFn {
		names := []string{"value", "precision"}
		defaults := []any{pyval.Required, defPrecision}
		if defPrecision == nil { // relative_time has no precision
			names, defaults = names[:1], defaults[:1]
		}
		return func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind(name, args, kwargs, names, defaults...)
			if err != nil {
				return nil, err
			}
			r.usesTime()
			dt, ok := a[0].(pyval.DateTime)
			if !ok {
				return a[0], nil
			}
			if dt.Naive() {
				dt = r.env.asLocal(dt)
			}
			precision := 1
			if len(a) > 1 {
				precision = precisionArg(a[1])
			}
			now := r.env.now()
			if future {
				if now.Instant().After(dt.Instant()) {
					return dt, nil
				}
				s, err := dtutil.Remaining(now, dt, precision)
				if err != nil {
					return nil, pyval.ValueError("%s", err)
				}
				return s, nil
			}
			if now.Instant().Before(dt.Instant()) {
				return dt, nil
			}
			s, err := dtutil.Age(now, dt, precision)
			if err != nil {
				return nil, pyval.ValueError("%s", err)
			}
			return s, nil
		}
	}
	e.define("relative_time", relative("relative_time", false, nil), true, true, false)
	e.define("time_since", relative("time_since", false, int64(1)), true, true, false)
	e.define("time_until", relative("time_until", true, int64(1)), true, true, false)
	e.define("timedelta_string", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("timedelta_string", args, kwargs, []string{"value", "precision"}, pyval.Required, int64(1))
		if err != nil {
			return nil, err
		}
		d, ok := a[0].(pyval.TimeDelta)
		if !ok {
			return a[0], nil
		}
		return dtutil.DeltaString(d, precisionArg(a[1])), nil
	}, true, true, false)
}

// catchable reports whether err is a ValueError or TypeError, which the
// forgiving datetime functions turn into their default.
func catchable(err error) bool {
	pe, ok := err.(*pyval.Error)
	return ok && (pe.Kind == "ValueError" || pe.Kind == "TypeError")
}
