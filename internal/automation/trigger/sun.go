package trigger

import (
	"math"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/sun"
)

// The sun component's elevations (sun/const.py).
const (
	elevationHorizon         = -0.833
	elevationGoldenHourLow   = -4.0
	elevationGoldenHourHigh  = 6.0
	elevationBlueHourLow     = -6.0
	elevationBlueHourHigh    = -4.0
	minPolarLatitude         = 65.0
	twilightCivil            = "civil"
	periodAny, periodMorning = "any", "morning"
	periodEvening            = "evening"
)

var twilightDepressions = map[string]float64{
	twilightCivil: sun.Civil, "nautical": sun.Nautical, "astronomical": sun.Astronomical,
}

// offsetFields are _OFFSET_OPTIONS.
func offsetFields() []schema.Field {
	return []schema.Field{
		f(schema.RequiredDefault("offset", pyval.TimeDelta{}), schema.TimePeriod),
		f(opt("offset_type"), schema.In("after", "before")),
	}
}

// applyOffsetType is _apply_offset_type.
func applyOffsetType(x any) (any, error) {
	d := x.(*pyval.Dict)
	t, ok := d.GetStr("offset_type")
	if ok {
		d.Delete("offset_type")
	}
	if t == "before" {
		off, _ := d.GetStr("offset")
		td, _ := off.(pyval.TimeDelta)
		_ = d.Set("offset", pyval.NewTimeDelta(-td.Days, -td.Seconds, -td.Microseconds))
	}
	return d, nil
}

func eventOptions(fields ...schema.Field) func(*Env, *pyval.Dict) (*pyval.Dict, error) {
	return optionsSchema(true, schema.All(schema.NewDict(schema.PreventExtra, append(fields, offsetFields()...)...).Validate,
		applyOffsetType))
}

// sunNext returns the next fire time after now; ok false leaves the
// trigger unscheduled.
type sunNext func(e *Env, now time.Time) (t time.Time, ok bool, err error)

func optOffset(o *pyval.Dict) time.Duration {
	v, _ := o.GetStr("offset")
	td, _ := v.(pyval.TimeDelta)
	return td.Duration()
}

func astralNext(event string, offset time.Duration) sunNext {
	return func(e *Env, now time.Time) (time.Time, bool, error) {
		t, err := sun.Next(e.Cond.Observer(), event, now, e.Hass.TimeZone(), offset)
		return t, err == nil, err
	}
}

// sunEvent is a SunEventTrigger: next schedules it, name is the
// description's event, payload the extra trigger payload.
func sunEvent(e *Env, next sunNext, name string, payload func() *pyval.Dict, run Runner) (func(), error) {
	h := e.Hass
	var mu sync.Mutex
	var cancel func()
	removed := false
	var handle func(time.Time)
	schedule := func() error {
		t, ok, err := next(e, h.Now())
		if err != nil || !ok {
			return err
		}
		c := h.TrackPointInUTCTime(t, handle)
		mu.Lock()
		if removed {
			mu.Unlock()
			c()
			return nil
		}
		cancel = c
		mu.Unlock()
		return nil
	}
	handle = func(time.Time) {
		mu.Lock()
		cancel = nil
		mu.Unlock()
		if err := schedule(); err != nil {
			// shortcut: HA's job raises and the loop logs the traceback.
			h.Log.Error("Error scheduling sun event: "+err.Error(), "logger", "homeassistant.components.sun.trigger")
		}
		run(payload(), "sun event "+name, nil)
	}
	unsubConfig, err := h.Bus.Listen(core.EventCoreConfigUpdate, func(*core.Event) {
		mu.Lock()
		c := cancel
		cancel = nil
		mu.Unlock()
		if c != nil {
			c()
		}
		if err := schedule(); err != nil {
			h.Log.Error("Error scheduling sun event: "+err.Error(), "logger", "homeassistant.components.sun.trigger")
		}
	}, nil)
	if err != nil {
		return nil, err
	}
	if err := schedule(); err != nil {
		unsubConfig()
		return nil, err
	}
	return func() {
		mu.Lock()
		removed = true
		c := cancel
		cancel = nil
		mu.Unlock()
		if c != nil {
			c()
		}
		unsubConfig()
	}, nil
}

// astralClass is a SunEventTrigger on one astral event.
func astralClass(event string) *class {
	return &class{validate: eventOptions(), attach: func(e *Env, o *pyval.Dict, run Runner, _ *Info) (func(), error) {
		return sunEvent(e, astralNext(event, optOffset(o)), event, func() *pyval.Dict { return pyval.NewDict() }, run)
	}}
}

// dawnDuskClass is SunDawnDuskTrigger.
func dawnDuskClass(event string) *class {
	return &class{
		validate: eventOptions(f(schema.Default("type", twilightCivil), schema.In("civil", "nautical", "astronomical"))),
		attach: func(e *Env, o *pyval.Dict, run Runner, _ *Info) (func(), error) {
			twilight := pyval.Str(o.Value("type"))
			depression := twilightDepressions[twilight]
			offset := optOffset(o)
			next := func(e *Env, now time.Time) (time.Time, bool, error) {
				t, err := sun.NextDepression(e.Cond.Observer(), event, now, e.Hass.TimeZone(), offset, depression)
				return t, err == nil, err
			}
			return sunEvent(e, next, event, func() *pyval.Dict { return pyval.DictOf("type", twilight) }, run)
		},
	}
}

// goldenBlueClass is _GoldenBlueHourTrigger.
func goldenBlueClass(name string, rising, setting float64) *class {
	return &class{
		validate: eventOptions(f(schema.Default("period", periodAny), schema.In(periodAny, periodMorning, periodEvening))),
		attach: func(e *Env, o *pyval.Dict, run Runner, _ *Info) (func(), error) {
			period := pyval.Str(o.Value("period"))
			offset := optOffset(o)
			next := func(e *Env, now time.Time) (time.Time, bool, error) {
				type crossing struct {
					event     string
					elevation float64
				}
				var crossings []crossing
				if period == periodAny || period == periodMorning {
					crossings = append(crossings, crossing{sun.EventDawn, rising})
				}
				if period == periodAny || period == periodEvening {
					crossings = append(crossings, crossing{sun.EventDusk, setting})
				}
				var best time.Time
				found := false
				for _, c := range crossings {
					t, err := sun.NextDepression(e.Cond.Observer(), c.event, now, e.Hass.TimeZone(), offset, -c.elevation)
					if err != nil {
						// The sun never reaches this boundary here.
						continue
					}
					if !found || t.Before(best) {
						best, found = t, true
					}
				}
				return best, found, nil
			}
			return sunEvent(e, next, name, func() *pyval.Dict { return pyval.DictOf("period", period) }, run)
		},
	}
}

// polarClass is _MidnightSunPolarNightTrigger.
func polarClass(name, event string, targetAbove bool) *class {
	return &class{validate: eventOptions(), attach: func(e *Env, o *pyval.Dict, run Runner, _ *Info) (func(), error) {
		offset := optOffset(o)
		next := func(e *Env, now time.Time) (time.Time, bool, error) {
			t, ok := nextPolarTransition(e.Cond.Observer(), event, now, e.Hass.TimeZone(), targetAbove, offset)
			return t, ok, nil
		}
		return sunEvent(e, next, name, func() *pyval.Dict { return pyval.NewDict() }, run)
	}}
}

// nextPolarTransition is _next_polar_transition.
func nextPolarTransition(o sun.Observer, event string, now time.Time, loc *time.Location, targetAbove bool,
	offset time.Duration) (time.Time, bool) {
	if math.Abs(o.Latitude) < minPolarLatitude {
		return time.Time{}, false
	}
	y, m, d := now.Add(-offset).In(loc).Date()
	date := time.Date(y, m, d-2, 0, 0, 0, 0, time.UTC)
	f := sun.Noon
	if event == sun.EventMidnight {
		f = sun.Midnight
	}
	var prev *bool
	for range 400 {
		t := f(o, date)
		above := sun.Elevation(o, t) > elevationHorizon
		if prev != nil && above == targetAbove && above != *prev {
			if fire := t.Add(offset); fire.After(now) {
				return fire, true
			}
		}
		prev = &above
		date = date.AddDate(0, 0, 1)
	}
	return time.Time{}, false
}

// legacySunClass is LegacySunTrigger (platform: sun).
func legacySunClass() *class {
	options := schema.NewDict(schema.PreventExtra,
		f(req("event"), schema.All(schema.Lower, schema.AnyLiteral(sun.EventSunset, sun.EventSunrise))),
		f(schema.Default("offset", pyval.TimeDelta{}), schema.TimePeriod),
	).Validate
	return &class{
		topLevel: []string{"event", "offset"},
		validate: optionsSchema(false, options),
		attach: func(e *Env, o *pyval.Dict, run Runner, _ *Info) (func(), error) {
			event := pyval.Str(o.Value("event"))
			off, _ := o.GetStr("offset")
			td, _ := off.(pyval.TimeDelta)
			return sunEvent(e, astralNext(event, td.Duration()), event, func() *pyval.Dict {
				return pyval.DictOf("event", event, "offset", td)
			}, run)
		},
	}
}

func sunElevationChanged(n *condition.Numeric) *class {
	opts := optionsSchema(true, schema.NewDict(schema.PreventExtra,
		f(req("threshold"), n.Selector("changed")),
	).Validate)
	t := numericChanged(n, false)
	return &class{
		validate: opts,
		attach: func(e *Env, o *pyval.Dict, run Runner, info *Info) (func(), error) {
			return t.attach(e, o, pyval.DictOf("entity_id", pyval.NewList("sun.sun")), run, info)
		},
	}
}

func sunElevationCrossed(n *condition.Numeric) *class {
	opts := optionsSchema(true, schema.NewDict(schema.PreventExtra,
		f(req("threshold"), n.Selector("crossed")),
		f(opt("for"), acv.PositiveTimePeriod),
	).Validate)
	t := numericCrossed(n, false)
	return &class{
		validate: opts,
		attach: func(e *Env, o *pyval.Dict, run Runner, info *Info) (func(), error) {
			return t.attach(e, o, pyval.DictOf("entity_id", pyval.NewList("sun.sun")), run, info)
		},
	}
}

func sunClasses() map[string]*class {
	el := &condition.Numeric{Specs: attrSpec("sun", "elevation"), ValidUnit: "°"}
	return map[string]*class{
		"_":                           legacySunClass(),
		"sunrise":                     astralClass(sun.EventSunrise),
		"sunset":                      astralClass(sun.EventSunset),
		"solar_noon":                  astralClass(sun.EventNoon),
		"solar_midnight":              astralClass(sun.EventMidnight),
		"dawn":                        dawnDuskClass(sun.EventDawn),
		"dusk":                        dawnDuskClass(sun.EventDusk),
		"golden_hour_started":         goldenBlueClass("golden_hour_started", elevationGoldenHourLow, elevationGoldenHourHigh),
		"golden_hour_ended":           goldenBlueClass("golden_hour_ended", elevationGoldenHourHigh, elevationGoldenHourLow),
		"blue_hour_started":           goldenBlueClass("blue_hour_started", elevationBlueHourLow, elevationBlueHourHigh),
		"blue_hour_ended":             goldenBlueClass("blue_hour_ended", elevationBlueHourHigh, elevationBlueHourLow),
		"midnight_sun_started":        polarClass("midnight_sun_started", sun.EventMidnight, true),
		"midnight_sun_ended":          polarClass("midnight_sun_ended", sun.EventMidnight, false),
		"polar_night_started":         polarClass("polar_night_started", sun.EventNoon, false),
		"polar_night_ended":           polarClass("polar_night_ended", sun.EventNoon, true),
		"elevation_changed":           sunElevationChanged(el),
		"elevation_crossed_threshold": sunElevationCrossed(el),
	}
}
