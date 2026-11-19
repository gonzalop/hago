package template

import (
	"math"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

// NewHassEnv returns an environment like NewHAEnv plus the functions that
// read hass.
func NewHassEnv(h *Hass) *Env {
	e := NewHAEnv()
	registerState(e, h)
	registerRegistries(e, h)
	return e
}

// defineHass is define for a function that is not allowed in limited
// templates (limited_ok=False).
func (e *Env) defineHass(name string, fn hostFn, global, filter, test bool) {
	e.define(name, fn, global, filter, test)
	e.notLimited[name] = true
}

// limitedError is the error of a function used in a limited template.
func limitedError(name string) error {
	return templateError("Use of '%s' is not supported in limited templates", name)
}

// entityIDArg is an entity_id argument as hass.states.get takes it.
func entityIDArg(v any) (string, error) {
	if s, ok := v.(string); ok {
		return s, nil
	}
	if u, ok := v.(*Undefined); ok {
		return "", u.failLogged() // entity_id.lower()
	}
	return "", pyval.Errorf("AttributeError", "'%s' object has no attribute 'lower'", pyval.TypeName(v))
}

// registerState is the state extension (template/extensions/state.py).
//
// shortcut: state_translated and state_attr_translated are missing; they
// need the translations of entity states.
func registerState(e *Env, h *Hass) {
	e.hass = h
	e.Globals["states"] = allStatesGlobal{h}
	e.notLimited["states"] = true
	e.Filters["states"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		return (&allStates{r: r, h: h}).PyCall(append([]any{v}, args...), kwargs)
	}

	getState := func(r *Renderer, v any) (*templateState, error) {
		id, err := entityIDArg(v)
		if err != nil {
			return nil, err
		}
		return r.state(h, id), nil
	}
	e.defineHass("is_state", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("is_state", args, kwargs, []string{"entity_id", "state"}, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		st, err := getState(r, a[0])
		if err != nil || st == nil {
			return false, err
		}
		v, _ := st.property("state")
		if pyval.Equal(v, a[1]) {
			return true, nil
		}
		if l, ok := a[1].(*pyval.List); ok {
			return pyval.Contains(l, v)
		}
		return false, nil
	}, true, false, true)
	e.defineHass("is_state_attr", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("is_state_attr", args, kwargs, []string{"entity_id", "name", "value"}, pyval.Required, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		st, err := getState(r, a[0])
		if err != nil || st == nil {
			return false, err
		}
		attrs, _ := st.property("attributes")
		attr, ok, err := dictGet(attrs.(*pyval.Dict), a[1])
		if err != nil || !ok {
			return false, err
		}
		return pyval.Equal(attr, a[2]), nil
	}, true, false, true)
	e.defineHass("state_attr", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("state_attr", args, kwargs, []string{"entity_id", "name"}, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		st, err := getState(r, a[0])
		if err != nil || st == nil {
			return nil, err
		}
		attrs, _ := st.property("attributes")
		attr, _, err := dictGet(attrs.(*pyval.Dict), a[1])
		return attr, err
	}, true, true, false)
	e.defineHass("has_value", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("has_value", args, kwargs, []string{"entity_id"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		st, err := getState(r, a[0])
		if err != nil || st == nil {
			return false, err
		}
		v, _ := st.property("state")
		return v != "unavailable" && v != core.StateUnknown, nil
	}, true, true, true)
	// noKwargs is the error of a *args-only function given keywords.
	noKwargs := func(name string, kwargs []pyval.Kwarg) error {
		if len(kwargs) > 0 {
			return pyval.TypeError("%s() got an unexpected keyword argument '%s'", name, kwargs[0].Name)
		}
		return nil
	}
	e.defineHass("expand", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if err := noKwargs("expand", kwargs); err != nil {
			return nil, err
		}
		found, err := r.expand(h, args)
		if err != nil {
			return nil, err
		}
		return pyval.NewList(found...), nil
	}, true, true, false)
	e.defineHass("closest", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if err := noKwargs("closest", kwargs); err != nil {
			return nil, err
		}
		return r.closest(h, args)
	}, true, false, false)
	e.Filters["closest"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		if err := noKwargs("closest_filter", kwargs); err != nil {
			return nil, err
		}
		return r.closest(h, append(append([]any(nil), args...), v))
	}
	e.defineHass("distance", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		if err := noKwargs("distance", kwargs); err != nil {
			return nil, err
		}
		return r.distance(h, args)
	}, true, false, false)
}

// dictGet is d.get(key, sentinel): ok is false when key is missing.
func dictGet(d *pyval.Dict, key any) (v any, ok bool, err error) {
	if _, err := pyval.Key(key); err != nil {
		return nil, false, err
	}
	v, ok = d.Get(key)
	return v, ok, nil
}

// expand is StateExtension.expand: groups and zones replaced by their
// members, each entity once.
func (r *Renderer) expand(h *Hass, args []any) ([]any, error) {
	search := append([]any(nil), args...)
	var found []any
	seen := map[string]bool{}
	for len(search) > 0 {
		item := search[len(search)-1]
		search = search[:len(search)-1]
		var st *templateState
		switch v := item.(type) {
		case string:
			if st = r.state(h, v); st == nil {
				continue
			}
		case *templateState:
			st = v
		case *Undefined:
			continue
		default:
			if _, isIter := iterable(v); !isIter {
				continue
			}
			items, err := r.ToSlice(v) // search += entity
			if err != nil {
				return nil, err
			}
			search = append(search, items...)
			continue
		}
		id := st.st.EntityID
		if seen[id] {
			continue
		}
		domain, _ := st.property("domain")
		attr := ""
		switch {
		case domain == "group" || (h.EntityDomain != nil && h.EntityDomain(id) == "group"):
			attr = "entity_id"
		case domain == "zone":
			attr = "persons"
		}
		if attr != "" {
			attrs, _ := st.property("attributes")
			if members, _ := attrs.(*pyval.Dict).GetStr(attr); pyval.Truthy(members) {
				if err := r.Iterate(members, func(x any) bool {
					search = append(search, x)
					return true
				}); err != nil {
					return nil, err
				}
			}
			continue
		}
		r.collectEntity(id)
		seen[id] = true
		found = append(found, st)
	}
	return found, nil
}

// iterable reports whether v is an iterable other than a string, as
// isinstance(v, Iterable).
func iterable(v any) (any, bool) {
	switch v.(type) {
	case *pyval.List, pyval.Tuple, *pyval.Dict, *pyval.Set, pyval.Iterable:
		return v, true
	}
	return nil, false
}

// coordinates is get_state_coordinates.
func coordinates(st *templateState) (lat, lon float64, ok bool) {
	attrs, _ := st.property("attributes")
	d := attrs.(*pyval.Dict)
	num := func(key string) (float64, bool) {
		v, _ := d.GetStr(key)
		switch v := v.(type) {
		case float64:
			return v, true
		case int64:
			return float64(v), true
		case bool:
			if v {
				return 1, true
			}
			return 0, true
		}
		return 0, false
	}
	lat, ok1 := num("latitude")
	lon, ok2 := num("longitude")
	return lat, lon, ok1 && ok2
}

// resolveState is _resolve_state.
func (r *Renderer) resolveState(h *Hass, v any) *templateState {
	switch v := v.(type) {
	case *templateState:
		return v
	case string:
		return r.state(h, v)
	}
	return nil
}

// toFloat is util.convert(value, float): nil when it fails.
func toFloat(v any) (float64, bool) {
	f, err := pyval.PyFloat(v)
	return f, err == nil
}

// closest is StateExtension.closest.
func (r *Renderer) closest(h *Hass, args []any) (any, error) {
	var lat, lon float64
	var entities any
	switch len(args) {
	case 0:
		return nil, pyval.Errorf("IndexError", "tuple index out of range")
	case 1:
		lat, lon = h.Location()
		entities = args[0]
	case 2:
		point := r.resolveState(h, args[0])
		if point == nil {
			return nil, nil
		}
		var ok bool
		if lat, lon, ok = coordinates(point); !ok {
			return nil, nil
		}
		entities = args[1]
	default:
		la, ok1 := toFloat(args[0])
		lo, ok2 := toFloat(args[1])
		if !ok1 || !ok2 {
			return nil, nil
		}
		lat, lon = la, lo
		entities = args[2]
	}
	states, err := r.expand(h, []any{entities})
	if err != nil {
		return nil, err
	}
	var best any
	bestD := math.Inf(1)
	for _, s := range states {
		slat, slon, ok := coordinates(s.(*templateState))
		if !ok {
			continue
		}
		d, ok := Vincenty(slat, slon, lat, lon)
		if !ok {
			d = 0
		}
		if best == nil || d < bestD {
			best, bestD = s, d
		}
	}
	return best, nil
}

// distance is StateExtension.distance: from home to a point, or between
// two points, in the unit system's length unit.
func (r *Renderer) distance(h *Hass, args []any) (any, error) {
	var locs [][2]float64
	for i := 0; i < len(args); i++ {
		v := args[i]
		var point *templateState
		if s, ok := v.(string); !ok || core.ValidEntityID(s) {
			point = r.resolveState(h, v)
		}
		if point == nil {
			if i+1 >= len(args) {
				return nil, nil
			}
			lat, ok1 := toFloat(v)
			lon, ok2 := toFloat(args[i+1])
			if !ok1 || !ok2 {
				return nil, nil
			}
			i++
			locs = append(locs, [2]float64{lat, lon})
			continue
		}
		lat, lon, ok := coordinates(point)
		if !ok {
			return nil, nil
		}
		locs = append(locs, [2]float64{lat, lon})
	}
	if len(locs) == 0 {
		return nil, pyval.Errorf("IndexError", "list index out of range")
	}
	from := locs[0]
	to := [2]float64{}
	if len(locs) == 1 {
		to = from
		from[0], from[1] = h.Location()
	} else {
		to = locs[1]
	}
	km, ok := Vincenty(from[0], from[1], to[0], to[1])
	if !ok {
		return nil, nil
	}
	return h.Units().ConvertLength(km*1000, "m")
}

// Vincenty is util.location.vincenty: the distance in kilometers between
// two points on the WGS-84 spheroid, rounded to 6 decimals; ok is false
// when it does not converge.
func Vincenty(lat1, lon1, lat2, lon2 float64) (km float64, ok bool) {
	const (
		axisA       = 6378137
		flattening  = 1 / 298.257223563
		axisB       = 6356752.314245
		maxIter     = 200
		convergence = 1e-12
	)
	if lat1 == lat2 && lon1 == lon2 {
		return 0, true
	}
	rad := func(d float64) float64 { return d * math.Pi / 180 }
	u1 := math.Atan((1 - flattening) * math.Tan(rad(lat1)))
	u2 := math.Atan((1 - flattening) * math.Tan(rad(lat2)))
	l := rad(lon2 - lon1)
	lambda := l
	sinU1, cosU1 := math.Sin(u1), math.Cos(u1)
	sinU2, cosU2 := math.Sin(u2), math.Cos(u2)
	var sinSigma, cosSigma, sigma, cosSqAlpha, cos2SigmaM float64
	converged := false
	for range maxIter {
		sinLambda, cosLambda := math.Sin(lambda), math.Cos(lambda)
		sinSigma = math.Sqrt(math.Pow(cosU2*sinLambda, 2) + math.Pow(cosU1*sinU2-sinU1*cosU2*cosLambda, 2))
		if sinSigma == 0 {
			return 0, true
		}
		cosSigma = sinU1*sinU2 + cosU1*cosU2*cosLambda
		sigma = math.Atan2(sinSigma, cosSigma)
		sinAlpha := cosU1 * cosU2 * sinLambda / sinSigma
		cosSqAlpha = 1 - sinAlpha*sinAlpha
		if cosSqAlpha == 0 {
			cos2SigmaM = 0
		} else {
			cos2SigmaM = cosSigma - 2*sinU1*sinU2/cosSqAlpha
		}
		c := flattening / 16 * cosSqAlpha * (4 + flattening*(4-3*cosSqAlpha))
		prev := lambda
		lambda = l + (1-c)*flattening*sinAlpha*(sigma+c*sinSigma*(cos2SigmaM+c*cosSigma*(-1+2*cos2SigmaM*cos2SigmaM)))
		if math.Abs(lambda-prev) < convergence {
			converged = true
			break
		}
	}
	if !converged {
		return 0, false
	}
	uSq := cosSqAlpha * (axisA*axisA - axisB*axisB) / (axisB * axisB)
	a := 1 + uSq/16384*(4096+uSq*(-768+uSq*(320-175*uSq)))
	b := uSq / 1024 * (256 + uSq*(-128+uSq*(74-47*uSq)))
	deltaSigma := b * sinSigma * (cos2SigmaM + b/4*(cosSigma*(-1+2*cos2SigmaM*cos2SigmaM)-b/6*cos2SigmaM*(-3+4*sinSigma*sinSigma)*(-3+4*cos2SigmaM*cos2SigmaM)))
	s := axisB * a * (sigma - deltaSigma) / 1000
	return pyval.Round(s, 6), true
}

// Config is what a production environment reads from the core config.
type Config interface {
	Location() (lat, lon float64)
	Units() *units.System
	TimeZone() string
}

// Entities is what a production environment reads from the entity layer;
// nil when there is none.
type Entities interface {
	// EntityOptions returns the registry options of an entity, nil when
	// it is not registered.
	EntityOptions(entityID string) *pyval.Dict
	// EntityDomain returns the integration that added an entity, "" when
	// unknown.
	EntityDomain(entityID string) string
	// IntegrationEntities returns the entities an integration added, in
	// the order they were added.
	IntegrationEntities(domain string) []string
	// Registries returns the registries.
	Registries() *registry.Registries
}

// NewProductionEnv returns the environment templates render in: the hass
// clock, time zone, states, location and registries.
func NewProductionEnv(hass *core.Hass, cfg Config, ents Entities) *Env {
	h := &Hass{States: hass.States, Location: cfg.Location, Units: cfg.Units}
	if ents != nil {
		h.EntityOptions, h.EntityDomain = ents.EntityOptions, ents.EntityDomain
		h.IntegrationEntities, h.Registries = ents.IntegrationEntities, ents.Registries()
	}
	e := NewHassEnv(h)
	e.Logger = hass.Log
	e.Now = hass.Now
	e.Zone = func() *pyval.TZInfo {
		if z, err := pyval.ZoneInfo(cfg.TimeZone()); err == nil {
			return z
		}
		return pyval.UTC
	}
	return e
}
