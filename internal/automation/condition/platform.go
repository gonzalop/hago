package condition

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/sun"
	"github.com/gonzalop/hago/internal/template"
)

// platformCondition is a Condition class of an integration's condition
// platform.
type platformCondition struct {
	// topLevel are the option keys an old-style config has at the top
	// level (move_top_level_schema_fields_to_options).
	topLevel []string
	// options validates the options (async_validate_config).
	options schema.Validator
	make    func(e *Env, options *pyval.Dict) Checker
	// makeTarget is make for a condition with a target.
	makeTarget func(e *Env, options, target *pyval.Dict) (Checker, error)
}

// platforms are the ported condition platforms: a nil condition is one
// hago lacks.
var platforms = map[string]map[string]*platformCondition{
	"homeassistant": {
		"host_reboot_required": sysStateCond(func(s core.SystemState) bool { return s.HostRebootRequired }),
		"restart_required":     sysStateCond(func(s core.SystemState) bool { return s.RestartRequired() }),
	},
	"sun": {
		"_":                   sunCondition,
		"is_up":               sunStateCondErr(sunIsUp),
		"is_set":              sunStateCondErr(func(e *Env) (bool, error) { up, err := sunIsUp(e); return !up, err }),
		"is_ascending":        sunStateCond(func(e *Env) bool { _, rising := solarPosition(e); return rising }),
		"is_descending":       sunStateCond(func(e *Env) bool { _, rising := solarPosition(e); return !rising }),
		"elevation":           sunElevationCondition(),
		"is_night":            sunStateCond(func(e *Env) bool { el, _ := solarPosition(e); return el <= elevationAstronomical }),
		"is_morning_twilight": sunTwilightCondition(true),
		"is_evening_twilight": sunTwilightCondition(false),
		"is_golden_hour":      sunHourCondition(elevationGoldenHourLow, elevationGoldenHourHigh),
		"is_blue_hour":        sunHourCondition(elevationBlueHourLow, elevationBlueHourHigh),
		"is_midnight_sun":     sunStateCond(func(e *Env) bool { return lastSolarExtremeElevation(e, sun.EventMidnight) > elevationHorizon }),
		"is_polar_night":      sunStateCond(func(e *Env) bool { return lastSolarExtremeElevation(e, sun.EventNoon) < elevationHorizon }),
	},
	"zone": {
		"_":                         zoneCondition,
		"in_zone":                   zoneTargetCond(true),
		"not_in_zone":               zoneTargetCond(false),
		"occupancy_is_detected":     zoneOccupancyCond(true),
		"occupancy_is_not_detected": zoneOccupancyCond(false),
	},
}

// completeSchema is models._CONDITION_SCHEMA.
var completeSchema = schema.NewDict(schema.PreventExtra, append(append([]schema.Field{}, baseFields...),
	schema.F(schema.Optional("options"), func(v any) (any, error) { return v, nil }),
	schema.F(schema.Optional("target"), schema.All(entity.TargetFields, cv.ExcludeRequiresTarget)),
)...).Validate

// validate is async_validate_complete_config.
func (p *platformCondition) validate(_ *Env, config *pyval.Dict) (*pyval.Dict, error) {
	var movedKeys map[string]bool
	if _, ok := config.GetStr("options"); !ok && p.topLevel != nil {
		config = config.Copy()
		options := pyval.NewDict()
		_ = config.Set("options", options)
		movedKeys = make(map[string]bool, len(p.topLevel))
		for _, k := range p.topLevel {
			if v, ok := config.GetStr(k); ok {
				_ = options.Set(k, v)
				config.Delete(k)
				movedKeys[k] = true
			}
		}
	}
	v, err := completeSchema(config)
	if err != nil {
		stripOptionsPath(err, movedKeys)
		return nil, err
	}
	out := v.(*pyval.Dict)
	specific := pyval.NewDict()
	for _, k := range []string{"options", "target"} {
		if x, ok := out.GetStr(k); ok {
			_ = specific.Set(k, x)
			out.Delete(k)
		}
	}
	sv, err := p.options(specific)
	if err != nil {
		stripOptionsPath(err, movedKeys)
		return nil, err
	}
	sd := sv.(*pyval.Dict)
	for _, k := range []string{"options", "target"} {
		if x, ok := sd.GetStr(k); ok {
			_ = out.Set(k, x)
		}
	}
	return out, nil
}

func stripOptionsPath(err error, movedKeys map[string]bool) {
	if len(movedKeys) == 0 {
		return
	}
	var iv *schema.Invalid
	if !errors.As(err, &iv) {
		return
	}
	for _, sub := range iv.Leaves() {
		if len(sub.Path) > 1 && sub.Path[0] == "options" {
			if k, ok := sub.Path[1].(string); ok && movedKeys[k] {
				sub.Path = sub.Path[1:]
			}
		}
	}
}

var sunEvent = schema.All(schema.Lower, schema.AnyLiteral(sun.EventSunset, sun.EventSunrise))

var sunCondition = &platformCondition{
	topLevel: []string{"before", "before_offset", "after", "after_offset"},
	options: schema.NewDict(schema.PreventExtra, schema.F(schema.Required("options"), schema.All(
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Optional("before"), sunEvent),
			schema.F(schema.Optional("before_offset"), schema.TimePeriod),
			schema.F(schema.Optional("after"), sunEvent),
			schema.F(schema.Optional("after_offset"), schema.TimePeriod),
		).Validate,
		schema.AtLeastOneKey("before", "after"),
	))).Validate,
	make: func(e *Env, o *pyval.Dict) Checker {
		before, after := optStr(o, "before"), optStr(o, "after")
		offset := func(k string) time.Duration {
			v, _ := o.GetStr(k)
			d, _ := v.(pyval.TimeDelta)
			return d.Duration()
		}
		bo, ao := offset("before_offset"), offset("after_offset")
		return CheckerFunc(func(ctx context.Context, _ map[string]any) (Result, error) {
			return boolResult(e.Sun(ctx, pyval.Deref(before, ""), pyval.Deref(after, ""), bo, ao)), nil
		})
	},
}

// Observer is get_astral_observer: the configured location.
func (e *Env) Observer() sun.Observer { return e.observer() }

func (e *Env) observer() sun.Observer {
	c := e.config()
	if c == nil {
		return sun.Observer{}
	}
	lat, lon := c.Location()
	return sun.Observer{Latitude: lat, Longitude: lon, Elevation: c.Elevation()}
}

func dateOf(t time.Time) time.Time {
	y, m, d := t.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// Sun is the sun condition's sun(); before and after are "" or a sun
// event. ctx gets the trace results.
func (e *Env) Sun(ctx context.Context, before, after string, beforeOffset, afterOffset time.Duration) bool {
	loc := e.location()
	o := e.observer()
	utcnow := e.now()
	today := dateOf(utcnow.In(loc))
	event := func(name string, date time.Time) *time.Time {
		t, err := sun.Event(o, name, date)
		if err != nil {
			return nil
		}
		return &t
	}
	sunrise := event(sun.EventSunrise, today)
	sunset := event(sun.EventSunset, today)
	hasSunrise := before == sun.EventSunrise || after == sun.EventSunrise
	hasSunset := before == sun.EventSunset || after == sun.EventSunset
	tomorrow := today.AddDate(0, 0, 1)
	if sunrise != nil && today.After(dateOf(sunrise.In(loc))) && hasSunrise {
		sunrise = event(sun.EventSunrise, tomorrow)
	}
	if sunset != nil && today.After(dateOf(sunset.In(loc))) && hasSunset {
		sunset = event(sun.EventSunset, tomorrow)
	}
	if sunrise == nil && hasSunrise {
		trace.SetResult(ctx, "result", false, "message", "no sunrise today")
		return false
	}
	if sunset == nil && hasSunset {
		trace.SetResult(ctx, "result", false, "message", "no sunset today")
		return false
	}
	wanted := func(k string, t time.Time) time.Time {
		trace.UpdateResult(ctx, k, pyval.FromInstant(t, dtutil.Zone(time.UTC)))
		return t
	}
	if before == sun.EventSunrise && after == sun.EventSunset {
		b := wanted("wanted_time_before", sunrise.Add(beforeOffset))
		a := wanted("wanted_time_after", sunset.Add(afterOffset))
		return utcnow.Before(b) || utcnow.After(a)
	}
	if before == sun.EventSunrise && utcnow.After(wanted("wanted_time_before", sunrise.Add(beforeOffset))) {
		return false
	}
	if before == sun.EventSunset && utcnow.After(wanted("wanted_time_before", sunset.Add(beforeOffset))) {
		return false
	}
	if after == sun.EventSunrise && utcnow.Before(wanted("wanted_time_after", sunrise.Add(afterOffset))) {
		return false
	}
	if after == sun.EventSunset && utcnow.Before(wanted("wanted_time_after", sunset.Add(afterOffset))) {
		return false
	}
	return true
}

var zoneCondition = &platformCondition{
	topLevel: []string{"entity_id", "zone"},
	options: schema.NewDict(schema.PreventExtra, schema.F(schema.Optional("options"), schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("entity_id"), entity.EntityIDs),
		schema.F(schema.Required("zone"), entity.EntityIDs),
	).Validate)).Validate,
	make: func(e *Env, o *pyval.Dict) Checker {
		ids, _ := o.GetStr("entity_id")
		zones, _ := o.GetStr("zone")
		entityIDs, zoneIDs := pyval.Strings(ids), pyval.Strings(zones)
		return CheckerFunc(func(context.Context, map[string]any) (Result, error) {
			var errs []Error
			allOK := true
			for _, id := range entityIDs {
				ok := false
				for _, z := range zoneIDs {
					in, err := e.Zone(z, id)
					if err != nil {
						m, isMsg := err.(*Message)
						if !isMsg {
							return False, err
						}
						errs = append(errs, msgf("zone", "error matching "+id+" with "+z+": "+m.Message))
					} else if in {
						ok = true
					}
				}
				if !ok {
					allOK = false
				}
			}
			if errs != nil && !allOK {
				return False, &Container{Type: "zone", Errors: errs}
			}
			return boolResult(allOK), nil
		})
	},
}

// Zone is the zone condition's zone(): whether entity is in zone.
func (e *Env) Zone(zoneID, entityID string) (bool, error) {
	z := e.Hass.States.Get(zoneID)
	if z == nil {
		return false, msgf("zone", "unknown zone "+zoneID)
	}
	st := e.Hass.States.Get(entityID)
	if st == nil {
		return false, msgf("zone", "unknown entity "+entityID)
	}
	return ZoneState(z, st)
}

// ZoneState is zone() over the zone and entity states.
func ZoneState(z, st *core.State) (bool, error) {
	entityID := st.EntityID
	if unavailable(st.State) {
		return false, nil
	}
	if st.Domain == "person" || st.Domain == "device_tracker" {
		if in, ok := st.Attributes.GetStr("in_zones"); ok && in != nil {
			ok, _ := pyval.Contains(in, z.EntityID)
			return ok, nil
		}
	}
	lat, _ := st.Attributes.GetStr("latitude")
	lon, _ := st.Attributes.GetStr("longitude")
	if lat == nil {
		return false, msgf("zone", "entity "+entityID+" has no 'latitude' attribute")
	}
	if lon == nil {
		return false, msgf("zone", "entity "+entityID+" has no 'longitude' attribute")
	}
	acc, ok := st.Attributes.GetStr("gps_accuracy")
	if !ok {
		acc = int64(0)
	}
	la, _ := pyval.AsFloat(lat)
	lo, _ := pyval.AsFloat(lon)
	r, _ := pyval.AsFloat(acc)
	return inZone(z, la, lo, r), nil
}

// inZone is zone.in_zone.
func inZone(z *core.State, lat, lon, radius float64) bool {
	if z.State == entity.StateUnavailable {
		return false
	}
	zl, _ := z.Attributes.GetStr("latitude")
	zo, _ := z.Attributes.GetStr("longitude")
	zr, _ := z.Attributes.GetStr("radius")
	la, ok1 := pyval.AsFloat(zl)
	lo, ok2 := pyval.AsFloat(zo)
	if !ok1 || !ok2 || zr == nil {
		return false
	}
	km, ok := template.Vincenty(lat, lon, la, lo)
	if !ok {
		return false
	}
	r, _ := pyval.AsFloat(zr)
	return km*1000-radius < r
}

const (
	elevationHorizon        = -0.833
	elevationCivil          = -6.0
	elevationNautical       = -12.0
	elevationAstronomical   = -18.0
	elevationGoldenHourLow  = -4.0
	elevationGoldenHourHigh = 6.0
	elevationBlueHourLow    = -6.0
	elevationBlueHourHigh   = -4.0
)

var noOptionsSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.RequiredDefault("options", pyval.NewDict()), schema.NewDict(schema.PreventExtra).Validate),
).Validate

func sysStateCond(check func(core.SystemState) bool) *platformCondition {
	return &platformCondition{
		options: noOptionsSchema,
		make: func(e *Env, _ *pyval.Dict) Checker {
			return CheckerFunc(func(context.Context, map[string]any) (Result, error) {
				return boolResult(check(e.Hass.SystemState())), nil
			})
		},
	}
}

func sunStateCond(check func(*Env) bool) *platformCondition {
	return sunStateCondErr(func(e *Env) (bool, error) { return check(e), nil })
}

func sunStateCondErr(check func(*Env) (bool, error)) *platformCondition {
	return &platformCondition{
		options: noOptionsSchema,
		make: func(e *Env, _ *pyval.Dict) Checker {
			return CheckerFunc(func(context.Context, map[string]any) (Result, error) {
				ok, err := check(e)
				if err != nil {
					return False, err
				}
				return boolResult(ok), nil
			})
		},
	}
}

func sunIsUp(e *Env) (bool, error) {
	o, now, loc := e.observer(), e.now(), e.location()
	rise, err := sun.Next(o, sun.EventSunrise, now, loc, 0)
	if err != nil {
		return false, err
	}
	set, err := sun.Next(o, sun.EventSunset, now, loc, 0)
	if err != nil {
		return false, err
	}
	return rise.After(set), nil
}

func solarPosition(e *Env) (float64, bool) {
	o, now := e.observer(), e.now()
	el := sun.Elevation(o, now)
	return el, sun.Elevation(o, now.Add(time.Minute)) > el
}

var twilightBands = map[string][2]float64{
	"any":          {elevationAstronomical, elevationHorizon},
	"civil":        {elevationCivil, elevationHorizon},
	"nautical":     {elevationNautical, elevationCivil},
	"astronomical": {elevationAstronomical, elevationNautical},
}

func sunTwilightCondition(wantRising bool) *platformCondition {
	opts := schema.NewDict(schema.PreventExtra,
		schema.F(schema.RequiredDefault("options", pyval.NewDict()), schema.NewDict(schema.PreventExtra,
			schema.F(schema.Default("type", "any"), schema.In("any", "civil", "nautical", "astronomical")),
		).Validate),
	).Validate
	return &platformCondition{
		options: opts,
		make: func(e *Env, o *pyval.Dict) Checker {
			typ, _ := o.GetStr("type")
			band := twilightBands[pyval.Str(typ)]
			return CheckerFunc(func(context.Context, map[string]any) (Result, error) {
				el, rising := solarPosition(e)
				return boolResult(rising == wantRising && band[0] <= el && el <= band[1]), nil
			})
		},
	}
}

func sunHourCondition(low, high float64) *platformCondition {
	opts := schema.NewDict(schema.PreventExtra,
		schema.F(schema.RequiredDefault("options", pyval.NewDict()), schema.NewDict(schema.PreventExtra,
			schema.F(schema.Default("period", "any"), schema.In("any", "morning", "evening")),
		).Validate),
	).Validate
	return &platformCondition{
		options: opts,
		make: func(e *Env, o *pyval.Dict) Checker {
			p, _ := o.GetStr("period")
			period := pyval.Str(p)
			return CheckerFunc(func(context.Context, map[string]any) (Result, error) {
				el, rising := solarPosition(e)
				if el < low || el > high {
					return False, nil
				}
				switch period {
				case "morning":
					return boolResult(rising), nil
				case "evening":
					return boolResult(!rising), nil
				}
				return True, nil
			})
		},
	}
}

func lastSolarExtremeElevation(e *Env, event string) float64 {
	o, now, loc := e.observer(), e.now(), e.location()
	y, m, d := now.In(loc).Date()
	date := time.Date(y, m, d-2, 0, 0, 0, 0, time.UTC)
	fn := sun.Noon
	if event == sun.EventMidnight {
		fn = sun.Midnight
	}
	latest := fn(o, date)
	for range 4 {
		date = date.AddDate(0, 0, 1)
		cand := fn(o, date)
		if !cand.After(now) {
			latest = cand
		} else {
			break
		}
	}
	return sun.Elevation(o, latest)
}

func sunElevationCondition() *platformCondition {
	n := &Numeric{Specs: attrSpec("sun", "elevation"), ValidUnit: "°"}
	opts := schema.NewDict(schema.PreventExtra,
		schema.F(schema.RequiredDefault("options", pyval.NewDict()), schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("threshold"), n.Selector("is")),
		).Validate),
	).Validate
	base := numericCondition(n, false)
	return &platformCondition{
		options: func(v any) (any, error) {
			out, err := opts(v)
			if err != nil {
				return nil, err
			}
			sd := out.(*pyval.Dict)
			od, _ := sd.GetStr("options")
			_ = od.(*pyval.Dict).Set("behavior", behaviorAny)
			_ = sd.Set("target", pyval.DictOf("entity_id", pyval.NewList("sun.sun")))
			return sd, nil
		},
		makeTarget: base.makeTarget,
	}
}

func inTargetZone(st *core.State, zoneID string) bool {
	if st.Domain != "person" && st.Domain != "device_tracker" {
		return false
	}
	inZones, ok := st.Attributes.GetStr("in_zones")
	if !ok || inZones == nil || !pyval.Truthy(inZones) {
		return false
	}
	found, _ := pyval.Contains(inZones, zoneID)
	return found
}

func zoneTargetCond(in bool) *platformCondition {
	specs := map[string]DomainSpec{
		"person":         {ValueSource: "in_zones"},
		"device_tracker": {ValueSource: "in_zones"},
	}
	c := &entityCondition{
		specs:    specs,
		required: true,
		fields:   []schema.Field{schema.F(schema.Required("zone"), cv.EntityDomain("zone"))},
		configure: func(_ *core.Hass, o *pyval.Dict) *entityCondition {
			z, _ := o.GetStr("zone")
			zoneID := pyval.Str(z)
			return &entityCondition{
				specs: specs,
				validState: func(st *core.State) bool {
					matched := inTargetZone(st, zoneID)
					if in {
						return matched
					}
					return !matched
				},
			}
		},
	}
	return c.platform()
}

// ParseIntState parses a state string as a Python int() literal.
func ParseIntState(s string) (*big.Int, bool) {
	n, ok := new(big.Int).SetString(strings.TrimSpace(s), 10)
	return n, ok
}

func zoneOccupancyCond(detected bool) *platformCondition {
	base := &entityCondition{
		specs: specsOf("zone"),
		validState: func(st *core.State) bool {
			n, ok := ParseIntState(st.State)
			if !ok {
				return false
			}
			if detected {
				return n.Sign() > 0
			}
			return n.Sign() == 0
		},
	}
	opts := schema.NewDict(schema.PreventExtra,
		schema.F(schema.RequiredDefault("options", pyval.NewDict()), schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("zone"), cv.EntityDomain("zone")),
			schema.F(schema.Optional("for"), cv.PositiveTimePeriod),
		).Validate),
	).Validate
	return &platformCondition{
		options: func(v any) (any, error) {
			out, err := opts(v)
			if err != nil {
				return nil, err
			}
			sd := out.(*pyval.Dict)
			od, _ := sd.GetStr("options")
			z, _ := od.(*pyval.Dict).GetStr("zone")
			_ = od.(*pyval.Dict).Set("behavior", behaviorAny)
			_ = sd.Set("target", pyval.DictOf("entity_id", pyval.NewList(z)))
			return sd, nil
		},
		makeTarget: base.make,
	}
}
