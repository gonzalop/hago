// Package light is the light domain (homeassistant/components/light):
// toggle entities with brightness, colour modes, colour temperatures and
// effects, the turn_on/turn_off/toggle services with HA's parameter
// processing, and light profiles.
package light

import (
	"context"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Setup creates the light component, loads the light profiles and
// registers the services (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	profiles := NewProfiles(m.Hass())
	profiles.Load()

	// _preprocess_data runs preprocess_turn_on_alternatives once per call
	// in HA; it is a pure function of the data, so hago runs it per
	// entity on a copy.
	pre := func(call *core.ServiceCall) *pyval.Dict {
		data := pyval.NewDict()
		if call.Data != nil {
			data = call.Data.Copy()
		}
		PreprocessTurnOnAlternatives(profiles, data)
		return data
	}
	asLight := func(fn func(ctx context.Context, l Light, data *pyval.Dict) error) entity.ServiceFunc {
		return func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			l, ok := e.(Light)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, fn(ctx, l, pre(call))
		}
	}
	turnOff := func(ctx context.Context, l Light, data *pyval.Dict) error {
		params := ProcessTurnOffParams(profiles, l, data)
		return entity.TurnOff(ctx, l, FilterTurnOffParams(l, params))
	}
	turnOn := func(ctx context.Context, l Light, data *pyval.Dict) error {
		params, err := ProcessTurnOnParams(profiles, l, data)
		if err != nil {
			return err
		}
		if isZero(params, AttrBrightness) || isZero(params, AttrWhite) {
			return turnOff(ctx, l, data)
		}
		params, err = FilterTurnOnParams(l, params)
		if err != nil {
			return err
		}
		return entity.TurnOn(ctx, l, params)
	}
	toggle := func(ctx context.Context, l Light, data *pyval.Dict) error {
		if t, ok := l.(entity.Toggler); ok {
			return t.ToggleOnOff(ctx, data)
		}
		return Toggle(ctx, profiles, l, data)
	}

	c.RegisterEntityService(entity.ServiceTurnOn, entity.Service{Fields: TurnOnFields(), Extra: schema.PreventExtra, Func: asLight(turnOn)})
	c.RegisterEntityService(entity.ServiceTurnOff, entity.Service{Fields: TurnOffFields(), Extra: schema.PreventExtra, Func: asLight(turnOff)})
	c.RegisterEntityService(entity.ServiceToggle, entity.Service{Fields: TurnOnFields(), Extra: schema.PreventExtra, Func: asLight(toggle)})
	return c
}

// Toggle is LightEntity.async_toggle: turn the light on with the processed
// turn_on parameters, or off (also when they ask for brightness or white
// 0).
func Toggle(ctx context.Context, p *Profiles, l Light, params *pyval.Dict) error {
	var on bool
	l.EntityBase().Mutate(func() {
		o := l.IsOn()
		on = o != nil && *o
	})
	if !on {
		processed, err := ProcessTurnOnParams(p, l, params)
		if err != nil {
			return err
		}
		if !isZero(processed, AttrBrightness) && !isZero(processed, AttrWhite) {
			processed, err = FilterTurnOnParams(l, processed)
			if err != nil {
				return err
			}
			return entity.TurnOn(ctx, l, processed)
		}
	}
	off := ProcessTurnOffParams(p, l, params)
	return entity.TurnOff(ctx, l, FilterTurnOffParams(l, off))
}

func isZero(d *pyval.Dict, key string) bool {
	v, ok := d.GetStr(key)
	return ok && pyval.Equal(v, int64(0))
}

// IsOn reports whether a light is on (is_on).
func IsOn(h *core.Hass, entityID string) bool {
	return h.States.IsState(entityID, entity.StateOn)
}
