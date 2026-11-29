package trigger

import (
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

var zoneEventDescription = map[string]string{"enter": "entering", "leave": "leaving"}

var zoneEvent = schema.AnyLiteral("enter", "leave")

// hasLocation is location.has_location: numeric (int or float)
// latitude and longitude.
func hasLocation(st *core.State) bool {
	lat, _ := st.Attributes.GetStr("latitude")
	lon, _ := st.Attributes.GetStr("longitude")
	return isNumber(lat) && isNumber(lon)
}

// isNumber is isinstance(v, (float, int)); bool is an int.
func isNumber(v any) bool {
	switch v.(type) {
	case float64, int64, bool:
		return true
	}
	return false
}

// hasZoneInfo is _state_has_zone_info.
func hasZoneInfo(st *core.State) bool {
	if hasLocation(st) {
		return true
	}
	if st.Domain == "person" || st.Domain == "device_tracker" {
		_, ok := st.Attributes.GetStr("in_zones")
		return ok
	}
	return false
}

// zoneMatch is condition.zone(hass, zone_state, state) for a state that
// may be None (False).
//
// shortcut: a ConditionError (an in_zones of None without coordinates)
// is no match; HA's listener raises.
func zoneMatch(z, st *core.State) bool {
	if st == nil {
		return false
	}
	ok, err := condition.ZoneState(z, st)
	return err == nil && ok
}

func zoneClasses() map[string]*class {
	options := schema.NewDict(schema.PreventExtra,
		f(req("entity_id"), cv.EntityIDsOrUUIDs),
		f(req("zone"), entity.IDValidator),
		f(schema.RequiredDefault("event", "enter"), zoneEvent),
	).Validate
	validateOptions := optionsSchema(false, options)
	legacy := &class{
		topLevel: []string{"entity_id", "zone", "event"},
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			out, err := validateOptions(e, config)
			if err != nil {
				return nil, err
			}
			od := out.Value("options").(*pyval.Dict)
			if _, err := e.resolveEntityIDs(od); err != nil {
				return nil, err
			}
			return out, nil
		},
		attach: attachLegacyZone,
	}
	return map[string]*class{
		"_":                  legacy,
		"entered":            zoneEnteredLeft(true),
		"left":               zoneEnteredLeft(false),
		"occupancy_detected": zoneOccupancy(true),
		"occupancy_cleared":  zoneOccupancy(false),
	}
}

func zoneEnteredLeft(entered bool) *class {
	specs := specsOf("person", "device_tracker")
	t := &entityTrigger{
		specs:           specs,
		optionsRequired: true,
		options: func(e *Env) schema.Validator {
			return e.entityOptions(false, f(req("zone"), cv.EntityDomain("zone")))
		},
		configure: func(_ *Env, o *pyval.Dict) *entityTrigger {
			z, _ := o.GetStr("zone")
			zoneID := pyval.Str(z)
			inZone := func(st *core.State) bool {
				inZones, ok := st.Attributes.GetStr("in_zones")
				if !ok || inZones == nil || !pyval.Truthy(inZones) {
					return false
				}
				found, _ := pyval.Contains(inZones, zoneID)
				return found
			}
			return &entityTrigger{
				specs: specs,
				validState: func(st *core.State) bool {
					m := inZone(st)
					if entered {
						return m
					}
					return !m
				},
				validTransition: func(from, _ *core.State) bool {
					m := inZone(from)
					if entered {
						return !m
					}
					return m
				},
			}
		},
	}
	return t.class()
}

func zoneOccupancy(detected bool) *class {
	t := &entityTrigger{
		specs: specsOf("zone"),
		validState: func(st *core.State) bool {
			n, ok := condition.ParseIntState(st.State)
			if !ok {
				return false
			}
			if detected {
				return n.Sign() > 0
			}
			return n.Sign() == 0
		},
		validTransition: func(from, _ *core.State) bool {
			n, ok := condition.ParseIntState(from.State)
			occupied := ok && n.Sign() > 0
			if detected {
				return !occupied
			}
			return occupied
		},
	}
	opts := optionsSchema(true, schema.NewDict(schema.PreventExtra,
		f(req("zone"), cv.EntityDomain("zone")),
		f(opt("for"), cv.PositiveTimePeriod),
	).Validate)
	return &class{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			out, err := opts(e, config)
			if err != nil {
				return nil, err
			}
			od, _ := out.GetStr("options")
			z, _ := od.(*pyval.Dict).GetStr("zone")
			_ = out.Set("target", pyval.DictOf("entity_id", pyval.NewList(z)))
			return out, nil
		},
		attachTarget: t.attach,
	}
}

// attachLegacyZone is LegacyZoneTrigger.async_attach_runner.
func attachLegacyZone(e *Env, o *pyval.Dict, run Runner, _ *Info) (func(), error) {
	h := e.Hass
	ids := pyval.Strings(o.Value("entity_id"))
	zoneID := pyval.Str(o.Value("zone"))
	event := pyval.Str(o.Value("event"))
	return h.TrackStateChangeEvent(ids, func(ev *core.Event) {
		from, to := stateOf(ev.Data, "old_state"), stateOf(ev.Data, "new_state")
		if (from != nil && !hasZoneInfo(from)) || (to != nil && !hasZoneInfo(to)) {
			return
		}
		z := h.States.Get(zoneID)
		if z == nil {
			h.Log.Warn("Non-existing zone '"+zoneID+"' in a zone trigger", "logger", "homeassistant.components.zone.trigger")
			return
		}
		fromMatch, toMatch := zoneMatch(z, from), zoneMatch(z, to)
		if (event == "enter" && !fromMatch && toMatch) || (event == "leave" && fromMatch && !toMatch) {
			id := pyval.Str(ev.Data.Value("entity_id"))
			name, _ := z.Attributes.GetStr("friendly_name")
			var hctx *core.Context
			if to != nil {
				hctx = to.Context
			}
			run(pyval.DictOf("entity_id", id, "from_state", stateValue(from), "to_state", stateValue(to), "zone", z,
				"event", event), id+" "+zoneEventDescription[event]+" "+pyval.Str(name), hctx)
		}
	}), nil
}

// legacyPlatforms are the ported legacy platforms of integrations that
// need nothing but the instance.
var legacyPlatforms map[string]*platform

func init() {
	legacyPlatforms = map[string]*platform{
		"geo_location": {validate: extraValidate("geo_location", geoLocationSchema), attach: attachGeoLocation},
		"tag":          {validate: extraValidate("tag", tagSchema), attach: attachTag},
	}
}

func extraValidate(domain string, build func(*cv.V) schema.Validator) func(*Env, *schemas, *pyval.Dict) (*pyval.Dict, error) {
	return func(_ *Env, s *schemas, config *pyval.Dict) (*pyval.Dict, error) {
		v, err := s.extraSchema(domain, build)(config)
		if err != nil {
			return nil, err
		}
		return v.(*pyval.Dict), nil
	}
}

func geoLocationSchema(v *cv.V) schema.Validator {
	return extend(v,
		f(req("platform"), schema.Literal("geo_location")),
		f(req("source"), schema.String),
		f(req("zone"), cv.EntityDomain("zone")),
		f(schema.RequiredDefault("event", "enter"), zoneEvent))
}

// attachGeoLocation is geo_location's async_attach_trigger.
func attachGeoLocation(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	h := e.Hass
	source := strings.ToLower(pyval.Str(config.Value("source")))
	zoneID := pyval.Str(config.Value("zone"))
	event := pyval.Str(config.Value("event"))
	sourceMatch := func(st *core.State) bool {
		if st == nil {
			return false
		}
		s, _ := st.Attributes.GetStr("source")
		return s == source
	}
	return h.TrackDomainStates([]string{"geo_location"}, func(ev *core.Event) {
		from, to := stateOf(ev.Data, "old_state"), stateOf(ev.Data, "new_state")
		if !sourceMatch(from) && !sourceMatch(to) {
			return
		}
		z := h.States.Get(zoneID)
		if z == nil {
			h.Log.Warn("Unable to execute automation "+info.Name+": Zone "+zoneID+" not found",
				"logger", "homeassistant.components.geo_location.trigger")
			return
		}
		fromMatch, toMatch := zoneMatch(z, from), zoneMatch(z, to)
		if (event == "enter" && !fromMatch && toMatch) || (event == "leave" && fromMatch && !toMatch) {
			action(info.payload("platform", "geo_location", "source", source, "entity_id", ev.Data.Value("entity_id"),
				"from_state", stateValue(from), "to_state", stateValue(to), "zone", z, "event", event,
				"description", "geo_location - "+source), ev.Context)
		}
	}), nil
}

func tagSchema(v *cv.V) schema.Validator {
	ids := schema.All(schema.EnsureList, schema.ListOf(schema.String))
	return extend(v,
		f(req("platform"), schema.Literal("tag")),
		f(req("tag_id"), ids),
		f(opt("device_id"), ids))
}

// attachTag is tag's async_attach_trigger.
//
// shortcut: pre-migration composite device ids are not expanded to the
// devices they were split into.
func attachTag(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	tagIDs := pyval.Strings(config.Value("tag_id"))
	dv, hasDevices := config.GetStr("device_id")
	deviceIDs := pyval.Strings(dv)
	return e.Hass.Bus.Listen("tag_scanned", func(ev *core.Event) {
		tid, _ := ev.Data.GetStr("tag_id")
		s, ok := tid.(string)
		if !ok || !slices.Contains(tagIDs, s) {
			return
		}
		if hasDevices {
			did, _ := ev.Data.GetStr("device_id")
			d, ok := did.(string)
			if !ok || !slices.Contains(deviceIDs, d) {
				return
			}
		}
		action(info.payload("platform", "tag", "event", ev, "description", "Tag scanned"), ev.Context)
	}, nil)
}
