// Package fan is the fan domain (homeassistant/components/fan): toggle
// entities with an optional speed (percentage), preset modes, oscillation
// and direction, and their services.
//
// shortcut: no intents, reproduce_state, conditions, triggers, device
// automations or significant_change.
package fan

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the fan domain.
const Domain = "fan"

// ScanInterval is the polling interval of fan platforms.
const ScanInterval = 30 * time.Second

// Attributes and service arguments.
const (
	AttrDirection      = "direction"
	AttrOscillating    = "oscillating"
	AttrPercentage     = "percentage"
	AttrPercentageStep = "percentage_step"
	AttrPresetMode     = "preset_mode"
	AttrPresetModes    = "preset_modes"
)

// Directions.
const (
	DirectionForward = "forward"
	DirectionReverse = "reverse"
)

// Features (FanEntityFeature).
const (
	FeatureSetSpeed   int64 = 1
	FeatureOscillate  int64 = 2
	FeatureDirection  int64 = 4
	FeaturePresetMode int64 = 8
	FeatureTurnOff    int64 = 16
	FeatureTurnOn     int64 = 32
)

// Services (FanService).
const (
	ServiceDecreaseSpeed = "decrease_speed"
	ServiceIncreaseSpeed = "increase_speed"
	ServiceOscillate     = "oscillate"
	ServiceSetDirection  = "set_direction"
	ServiceSetPercentage = "set_percentage"
	ServiceSetPresetMode = "set_preset_mode"
)

// StateAttributeNames are FanEntityStateAttribute's values.
var StateAttributeNames = []string{AttrDirection, AttrOscillating, AttrPercentage, AttrPercentageStep, AttrPresetMode}

// Fan is a fan entity: Entity's properties, which an integration
// overrides by defining the method on its own type. Every property is read
// under the entity's attribute lock.
type Fan interface {
	entity.ToggleEntity
	// FanEntity returns the embedded Entity.
	FanEntity() *Entity
	Percentage() *int64
	SpeedCount() int64
	CurrentDirection() *string
	Oscillating() *bool
	PresetMode() *string
	// PresetModes is nil for None.
	PresetModes() []string
}

// Fan entity methods. TurnOn (entity.TurnOner) gets the percentage and
// preset_mode keys (None when not given) from the turn_on service and no
// keys from toggle, as HA's async_turn_on arguments.
type (
	// PercentageSetter is async_set_percentage. Without it, 0 turns the
	// fan off and then fails as HA's set_percentage does.
	PercentageSetter interface {
		SetPercentage(ctx context.Context, percentage int64) error
	}
	// PresetModeSetter is async_set_preset_mode.
	PresetModeSetter interface {
		SetPresetMode(ctx context.Context, mode string) error
	}
	// DirectionSetter is async_set_direction.
	DirectionSetter interface {
		SetDirection(ctx context.Context, direction string) error
	}
	// Oscillator is async_oscillate.
	Oscillator interface {
		Oscillate(ctx context.Context, oscillating bool) error
	}
	// SpeedAdjuster overrides async_increase_speed and
	// async_decrease_speed; step is nil when not given.
	SpeedAdjuster interface {
		IncreaseSpeed(ctx context.Context, step *int64) error
		DecreaseSpeed(ctx context.Context, step *int64) error
	}
)

// Entity is the base of fan entities (FanEntity). Embed it, set the Attr
// fields (or override the Fan methods) and implement the method
// interfaces of the supported features.
//
// shortcut: AttrPercentage nil is None, while HA's FanEntity defaults
// _attr_percentage to 0; an integration that wants that sets it.
type Entity struct {
	entity.Toggle
	AttrPercentage       *int64
	AttrSpeedCount       int64 // 0 is the default, 100
	AttrCurrentDirection *string
	AttrOscillating      *bool
	AttrPresetMode       *string
	AttrPresetModes      []string
}

var _ Fan = (*Entity)(nil)

// FanEntity implements Fan.
func (e *Entity) FanEntity() *Entity { return e }

// Percentage implements Fan.
func (e *Entity) Percentage() *int64 { return e.AttrPercentage }

// SpeedCount implements Fan.
func (e *Entity) SpeedCount() int64 {
	if e.AttrSpeedCount == 0 {
		return 100
	}
	return e.AttrSpeedCount
}

// CurrentDirection implements Fan.
func (e *Entity) CurrentDirection() *string { return e.AttrCurrentDirection }

// Oscillating implements Fan.
func (e *Entity) Oscillating() *bool { return e.AttrOscillating }

// PresetMode implements Fan.
func (e *Entity) PresetMode() *string { return e.AttrPresetMode }

// PresetModes implements Fan.
func (e *Entity) PresetModes() []string { return e.AttrPresetModes }

// IsOn is FanEntity.is_on: a percentage above 0 or a preset mode.
func (e *Entity) IsOn() *bool {
	f := e.self()
	p := f.Percentage()
	on := (p != nil && *p > 0) || f.PresetMode() != nil
	return &on
}

// self returns the entity embedding e (so that its overrides are used),
// or e itself before it is added.
func (e *Entity) self() Fan {
	if f, ok := e.Self().(Fan); ok && f.FanEntity() == e {
		return f
	}
	return e
}

func features(f Fan) int64 {
	if sf := f.SupportedFeatures(); sf != nil {
		return *sf
	}
	return 0
}

// SupportedFeatures is FanEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

func strList(items []string) any {
	if items == nil {
		return nil
	}
	l := pyval.NewList()
	for _, s := range items {
		l.Items = append(l.Items, s)
	}
	return l
}

func optAny[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// CapabilityAttributes implements entity.Entity.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	f := e.self()
	if features(f)&(FeatureSetSpeed|FeaturePresetMode) == 0 {
		return pyval.NewDict()
	}
	return pyval.DictOf(AttrPresetModes, strList(f.PresetModes()))
}

// StateAttributes implements entity.Entity (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	f := e.self()
	sf := features(f)
	data := pyval.NewDict()
	if sf&FeatureDirection != 0 {
		_ = data.Set(AttrDirection, optAny(f.CurrentDirection()))
	}
	if sf&FeatureOscillate != 0 {
		_ = data.Set(AttrOscillating, optAny(f.Oscillating()))
	}
	speed := sf&FeatureSetSpeed != 0
	if speed {
		_ = data.Set(AttrPercentage, optAny(f.Percentage()))
		_ = data.Set(AttrPercentageStep, 100/float64(f.SpeedCount()))
	}
	if speed || sf&FeaturePresetMode != 0 {
		_ = data.Set(AttrPresetMode, optAny(f.PresetMode()))
	}
	return data
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return []string{AttrPresetModes} }

// SetPercentage calls the entity's SetPercentage (async_set_percentage).
func SetPercentage(ctx context.Context, f Fan, pct int64) error {
	if s, ok := f.(PercentageSetter); ok {
		return s.SetPercentage(ctx, pct)
	}
	if pct == 0 {
		if err := entity.TurnOff(ctx, f, pyval.NewDict()); err != nil {
			return err
		}
	}
	return entity.ErrNotImplemented
}

// adjustSpeed is _async_adjust_speed.
func adjustSpeed(ctx context.Context, f Fan, modifier int64, step *int64) error {
	var cur, count int64
	f.EntityBase().Mutate(func() {
		if p := f.Percentage(); p != nil {
			cur = *p
		}
		count = f.SpeedCount()
	})
	var pct int64
	if step != nil {
		pct = cur + *step*modifier
	} else {
		r := [2]float64{1, float64(count)}
		idx := math.Ceil(color.ScaleToRangedValue([2]float64{1, 100}, r, float64(cur)))
		pct = int64(color.ScaleRangedValueToIntRange(r, [2]float64{1, 100}, idx+float64(modifier)))
	}
	return SetPercentage(ctx, f, max(0, min(100, pct)))
}

// validPresetMode is _valid_preset_mode_or_raise.
func validPresetMode(f Fan, mode string) error {
	var modes []string
	f.EntityBase().Mutate(func() { modes = f.PresetModes() })
	if slices.Contains(modes, mode) {
		return nil
	}
	return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "not_valid_preset_mode",
		Placeholders: map[string]string{"preset_mode": mode, "preset_modes": strings.Join(modes, ", ")},
		Order:        []string{"preset_mode", "preset_modes"}}
}

// SetPresetMode is async_handle_set_preset_mode_service: the mode is
// validated, then the entity's SetPresetMode is called.
func SetPresetMode(ctx context.Context, f Fan, mode string) error {
	if err := validPresetMode(f, mode); err != nil {
		return err
	}
	if s, ok := f.(PresetModeSetter); ok {
		return s.SetPresetMode(ctx, mode)
	}
	return entity.ErrNotImplemented
}

// TurnOn is async_handle_turn_on_service: params holds percentage and
// preset_mode (either may be None).
func TurnOn(ctx context.Context, f Fan, params *pyval.Dict) error {
	if m, _ := params.GetStr(AttrPresetMode); m != nil {
		if err := validPresetMode(f, pyval.Str(m)); err != nil {
			return err
		}
	}
	return entity.TurnOn(ctx, f, params)
}

// Setup creates the fan component and registers the services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	f, opt, req := schema.F, schema.Optional, schema.Required
	percent := schema.All(schema.CoerceInt, schema.Percentage)
	asFan := func(fn func(ctx context.Context, f Fan, params *pyval.Dict) error) entity.ServiceFunc {
		return func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			fe, ok := e.(Fan)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			params := call.Data
			if params == nil {
				params = pyval.NewDict()
			}
			return nil, fn(ctx, fe, params)
		}
	}
	reg := func(name string, fields []schema.Field, fn entity.ServiceFunc, features ...int64) {
		c.RegisterEntityService(name, entity.Service{Fields: fields, RequiredFeatures: features, Func: fn})
	}
	optInt := func(p *pyval.Dict, key string) *int64 {
		if v, ok := p.GetStr(key); ok && v != nil {
			n := v.(int64)
			return &n
		}
		return nil
	}
	reg(entity.ServiceTurnOn, []schema.Field{f(opt(AttrPercentage), percent), f(opt(AttrPresetMode), schema.String)},
		asFan(func(ctx context.Context, fe Fan, p *pyval.Dict) error {
			pct, _ := p.GetStr(AttrPercentage)
			mode, _ := p.GetStr(AttrPresetMode)
			return TurnOn(ctx, fe, pyval.DictOf(AttrPercentage, pct, AttrPresetMode, mode))
		}), FeatureTurnOn)
	reg(entity.ServiceTurnOff, nil, asFan(func(ctx context.Context, fe Fan, p *pyval.Dict) error {
		return entity.TurnOff(ctx, fe, p)
	}), FeatureTurnOff)
	reg(entity.ServiceToggle, nil, asFan(func(ctx context.Context, fe Fan, p *pyval.Dict) error {
		return entity.DoToggle(ctx, fe, p)
	}), FeatureTurnOff, FeatureTurnOn)
	step := []schema.Field{f(opt(AttrPercentageStep), percent)}
	reg(ServiceIncreaseSpeed, step, asFan(func(ctx context.Context, fe Fan, p *pyval.Dict) error {
		if a, ok := fe.(SpeedAdjuster); ok {
			return a.IncreaseSpeed(ctx, optInt(p, AttrPercentageStep))
		}
		return adjustSpeed(ctx, fe, 1, optInt(p, AttrPercentageStep))
	}), FeatureSetSpeed)
	reg(ServiceDecreaseSpeed, step, asFan(func(ctx context.Context, fe Fan, p *pyval.Dict) error {
		if a, ok := fe.(SpeedAdjuster); ok {
			return a.DecreaseSpeed(ctx, optInt(p, AttrPercentageStep))
		}
		return adjustSpeed(ctx, fe, -1, optInt(p, AttrPercentageStep))
	}), FeatureSetSpeed)
	reg(ServiceOscillate, []schema.Field{f(req(AttrOscillating), schema.Boolean)},
		asFan(func(ctx context.Context, fe Fan, p *pyval.Dict) error {
			if o, ok := fe.(Oscillator); ok {
				return o.Oscillate(ctx, must(p.GetStr(AttrOscillating)).(bool))
			}
			return entity.ErrNotImplemented
		}), FeatureOscillate)
	reg(ServiceSetDirection, []schema.Field{f(opt(AttrDirection), schema.String)},
		asFan(func(ctx context.Context, fe Fan, p *pyval.Dict) error {
			d, ok := p.GetStr(AttrDirection)
			if !ok {
				// shortcut: HA calls async_set_direction() and fails with
				// a TypeError naming the entity's class.
				return fmt.Errorf("async_set_direction() missing 1 required positional argument: 'direction'")
			}
			if s, ok := fe.(DirectionSetter); ok {
				return s.SetDirection(ctx, pyval.Str(d))
			}
			return entity.ErrNotImplemented
		}), FeatureDirection)
	reg(ServiceSetPercentage, []schema.Field{f(req(AttrPercentage), percent)},
		asFan(func(ctx context.Context, fe Fan, p *pyval.Dict) error {
			return SetPercentage(ctx, fe, *optInt(p, AttrPercentage))
		}), FeatureSetSpeed)
	reg(ServiceSetPresetMode, []schema.Field{f(req(AttrPresetMode), schema.String)},
		asFan(func(ctx context.Context, fe Fan, p *pyval.Dict) error {
			return SetPresetMode(ctx, fe, pyval.Str(must(p.GetStr(AttrPresetMode))))
		}), FeatureSetSpeed, FeaturePresetMode)
	return c
}

func must(v any, _ bool) any { return v }

// IsOn reports whether a fan is on (is_on).
func IsOn(h *core.Hass, entityID string) bool {
	return h.States.IsState(entityID, entity.StateOn)
}
