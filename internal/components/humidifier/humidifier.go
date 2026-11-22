// Package humidifier is the humidifier domain (homeassistant/components/humidifier):
// humidifiers and dehumidifiers, toggle entities with a target humidity,
// optional current humidity, action and modes.
//
// shortcut: no conditions, triggers, device_automation, intents, llm,
// reproduce_state or significant_change; AttrAvailableModes and AttrMode
// default to nil (None) instead of raising AttributeError when MODES is set
// without setting them.
package humidifier

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the humidifier domain.
const Domain = "humidifier"

// ScanInterval is the polling interval of humidifier platforms.
const ScanInterval = 60 * time.Second

// Modes (MODE_*).
const (
	ModeNormal  = "normal"
	ModeEco     = "eco"
	ModeAway    = "away"
	ModeBoost   = "boost"
	ModeComfort = "comfort"
	ModeHome    = "home"
	ModeSleep   = "sleep"
	ModeAuto    = "auto"
	ModeBaby    = "baby"
)

// Actions (HumidifierAction).
const (
	ActionHumidifying = "humidifying"
	ActionDrying      = "drying"
	ActionIdle        = "idle"
	ActionOff         = "off"
)

// Device classes (HumidifierDeviceClass).
const (
	DeviceClassHumidifier   = "humidifier"
	DeviceClassDehumidifier = "dehumidifier"
)

// DeviceClassesSchema validates a device class (DEVICE_CLASSES_SCHEMA).
var DeviceClassesSchema = schema.All(
	schema.Lower,
	schema.CoerceEnum("HumidifierDeviceClass", DeviceClassHumidifier, DeviceClassDehumidifier),
)

// Attributes and service arguments.
const (
	AttrAction             = "action"
	AttrAvailableModes     = "available_modes"
	AttrCurrentHumidity    = "current_humidity"
	AttrHumidity           = "humidity"
	AttrMaxHumidity        = "max_humidity"
	AttrMinHumidity        = "min_humidity"
	AttrMode               = "mode"
	AttrTargetHumidityStep = "target_humidity_step"
)

// Defaults.
const (
	DefaultMinHumidity = 0
	DefaultMaxHumidity = 100
)

// Features (HumidifierEntityFeature).
const (
	FeatureModes int64 = 1
)

// Services.
const (
	ServiceSetMode     = "set_mode"
	ServiceSetHumidity = "set_humidity"
)

var unrecorded = []string{
	AttrMinHumidity,
	AttrMaxHumidity,
	AttrAvailableModes,
	AttrTargetHumidityStep,
}

// Humidifier is a humidifier entity: Entity's properties, which an
// integration overrides by defining the method on its own type.
type Humidifier interface {
	entity.ToggleEntity
	HumidifierEntity() *Entity
	Action() *string
	CurrentHumidity() any
	TargetHumidity() any
	Mode() *string
	AvailableModes() []string
	TargetHumidityStep() any
	MinHumidity() any
	MaxHumidity() any
}

// Action interfaces implemented by humidifier integrations.
type (
	// HumiditySetter handles set_humidity (async_set_humidity).
	HumiditySetter interface {
		SetHumidity(ctx context.Context, humidity int64) error
	}
	// ModeSetter handles set_mode (async_set_mode).
	ModeSetter interface {
		SetMode(ctx context.Context, mode string) error
	}
)

// Entity is the base of humidifier entities (HumidifierEntity). Embed
// it, set the Attr fields (or override the Humidifier methods) and
// implement entity.TurnOner, entity.TurnOffer, HumiditySetter and
// ModeSetter as supported.
type Entity struct {
	entity.Toggle
	AttrAction             *string
	AttrAvailableModes     []string
	AttrCurrentHumidity    any
	AttrMaxHumidity        any // nil is DefaultMaxHumidity (int64(100))
	AttrMinHumidity        any // nil is DefaultMinHumidity (int64(0))
	AttrMode               *string
	AttrTargetHumidity     any
	AttrTargetHumidityStep any
}

var _ Humidifier = (*Entity)(nil)

// HumidifierEntity implements Humidifier.
func (e *Entity) HumidifierEntity() *Entity { return e }

// Action implements Humidifier.
func (e *Entity) Action() *string { return e.AttrAction }

// AvailableModes implements Humidifier.
func (e *Entity) AvailableModes() []string { return e.AttrAvailableModes }

// CurrentHumidity implements Humidifier.
func (e *Entity) CurrentHumidity() any { return e.AttrCurrentHumidity }

// TargetHumidity implements Humidifier.
func (e *Entity) TargetHumidity() any { return e.AttrTargetHumidity }

// Mode implements Humidifier.
func (e *Entity) Mode() *string { return e.AttrMode }

// TargetHumidityStep implements Humidifier.
func (e *Entity) TargetHumidityStep() any { return e.AttrTargetHumidityStep }

// MinHumidity implements Humidifier (default int64(DefaultMinHumidity)).
func (e *Entity) MinHumidity() any {
	if e.AttrMinHumidity != nil {
		return e.AttrMinHumidity
	}
	return int64(DefaultMinHumidity)
}

// MaxHumidity implements Humidifier (default int64(DefaultMaxHumidity)).
func (e *Entity) MaxHumidity() any {
	if e.AttrMaxHumidity != nil {
		return e.AttrMaxHumidity
	}
	return int64(DefaultMaxHumidity)
}

// SupportedFeatures is HumidifierEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

func (e *Entity) self() Humidifier {
	if h, ok := e.Self().(Humidifier); ok && h.HumidifierEntity() == e {
		return h
	}
	return e
}

func features(h Humidifier) int64 {
	if sf := h.SupportedFeatures(); sf != nil {
		return *sf
	}
	return 0
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return unrecorded }

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func optList(items []string) any {
	if items == nil {
		return nil
	}
	l := pyval.NewList()
	for _, s := range items {
		l.Items = append(l.Items, s)
	}
	return l
}

// CapabilityAttributes returns min/max humidity and optional step/modes.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	h := e.self()
	d := pyval.DictOf(
		AttrMinHumidity, h.MinHumidity(),
		AttrMaxHumidity, h.MaxHumidity(),
	)
	if step := h.TargetHumidityStep(); step != nil {
		_ = d.Set(AttrTargetHumidityStep, step)
	}
	if features(h)&FeatureModes != 0 {
		_ = d.Set(AttrAvailableModes, optList(h.AvailableModes()))
	}
	return d
}

// StateAttributes returns action, current_humidity, humidity and mode.
func (e *Entity) StateAttributes() *pyval.Dict {
	h := e.self()
	d := pyval.NewDict()
	if a := h.Action(); a != nil {
		act := ActionOff
		if on := h.IsOn(); on != nil && *on {
			act = *a
		}
		_ = d.Set(AttrAction, act)
	}
	if ch := h.CurrentHumidity(); ch != nil {
		_ = d.Set(AttrCurrentHumidity, ch)
	}
	if th := h.TargetHumidity(); th != nil {
		_ = d.Set(AttrHumidity, th)
	}
	if features(h)&FeatureModes != 0 {
		_ = d.Set(AttrMode, optStr(h.Mode()))
	}
	return d
}

func toFloat(v any) float64 {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case float64:
		return x
	}
	f, _ := pyval.PyFloat(v)
	return f
}

func setHumidity(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
	h, ok := e.(Humidifier)
	if !ok {
		return nil, entity.ErrNotImplemented
	}
	v, _ := call.Data.GetStr(AttrHumidity)
	humidity := v.(int64)
	var minV, maxV any
	h.EntityBase().Mutate(func() {
		minV, maxV = h.MinHumidity(), h.MaxHumidity()
	})
	if float64(humidity) < toFloat(minV) || float64(humidity) > toFloat(maxV) {
		return nil, &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "humidity_out_of_range",
			Placeholders: map[string]string{
				"humidity":     pyval.Str(humidity),
				"min_humidity": pyval.Str(minV),
				"max_humidity": pyval.Str(maxV),
			},
			Order: []string{"humidity", "min_humidity", "max_humidity"},
		}
	}
	s, ok := e.(HumiditySetter)
	if !ok {
		return nil, entity.ErrNotImplemented
	}
	return nil, s.SetHumidity(ctx, humidity)
}

func setMode(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
	m, ok := e.(ModeSetter)
	if !ok {
		return nil, entity.ErrNotImplemented
	}
	v, _ := call.Data.GetStr(AttrMode)
	return nil, m.SetMode(ctx, pyval.Str(v))
}

// Setup creates the humidifier component and registers its services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	entity.ToggleServices(c)
	c.RegisterEntityService(ServiceSetMode, entity.Service{
		Fields:           []schema.Field{schema.F(schema.Required(AttrMode), schema.String)},
		RequiredFeatures: []int64{FeatureModes},
		Func:             setMode,
	})
	c.RegisterEntityService(ServiceSetHumidity, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(AttrHumidity), schema.All(schema.CoerceInt, schema.Percentage))},
		Func:   setHumidity,
	})
	return c
}

// IsOn reports whether a humidifier is on (is_on).
func IsOn(h *core.Hass, entityID string) bool {
	return h.States.IsState(entityID, entity.StateOn)
}
