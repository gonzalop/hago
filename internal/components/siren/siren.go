// Package siren is the siren domain (homeassistant/components/siren):
// sirens and chimes, toggle entities whose turn_on takes a tone, a
// duration and a volume level.
//
// shortcut: no conditions or triggers.
package siren

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the siren domain.
const Domain = "siren"

// ScanInterval is the polling interval of siren platforms.
const ScanInterval = 60 * time.Second

// Attributes and service arguments.
const (
	AttrAvailableTones = "available_tones"
	AttrDuration       = "duration"
	AttrTone           = "tone"
	AttrVolumeLevel    = "volume_level"
)

// Features (SirenEntityFeature).
const (
	FeatureTurnOn    int64 = 1
	FeatureTurnOff   int64 = 2
	FeatureTones     int64 = 4
	FeatureVolumeSet int64 = 8
	FeatureDuration  int64 = 16
)

var unrecorded = []string{AttrAvailableTones}

// Siren is a siren entity: Entity's properties, which an integration
// overrides by defining the method on its own type.
type Siren interface {
	entity.ToggleEntity
	// SirenEntity returns the embedded Entity.
	SirenEntity() *Entity
	// AvailableTones is a *pyval.List of tones, a *pyval.Dict of int
	// tones to names, or nil.
	AvailableTones() any
}

// Description is SirenEntityDescription.
type Description struct {
	entity.Description
	AvailableTones any
}

// Entity is the base of siren entities (SirenEntity). Embed it, set the
// Attr fields (or override the Siren methods) and implement
// entity.TurnOner and entity.TurnOffer.
type Entity struct {
	entity.Toggle
	// AttrAvailableTones is _attr_available_tones; unset falls back to
	// the description.
	AttrAvailableTones entity.Opt[any]
	// EntityDescription is the siren description; set it with
	// SetDescription.
	EntityDescription *Description
}

var _ Siren = (*Entity)(nil)

// SirenEntity implements Siren.
func (e *Entity) SirenEntity() *Entity { return e }

// SetDescription sets the entity description.
func (e *Entity) SetDescription(d *Description) {
	e.EntityDescription = d
	e.Description = &d.Description
}

// AvailableTones implements Siren.
func (e *Entity) AvailableTones() any {
	if v, ok := e.AttrAvailableTones.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.AvailableTones
	}
	return nil
}

func (e *Entity) self() Siren {
	if s, ok := e.Self().(Siren); ok && s.SirenEntity() == e {
		return s
	}
	return e
}

// SupportedFeatures is SirenEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

func (e *Entity) features() int64 {
	if sf := e.self().SupportedFeatures(); sf != nil {
		return *sf
	}
	return 0
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return unrecorded }

// CapabilityAttributes lists the available tones with TONES (final).
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	if tones := e.self().AvailableTones(); e.features()&FeatureTones != 0 && tones != nil {
		return pyval.DictOf(AttrAvailableTones, tones)
	}
	return nil
}

// ProcessTurnOnParams is process_turn_on_params: params without the
// arguments the entity does not support, the tone checked against the
// available tones and a tone name replaced by its key. Call it with the
// entity's attribute lock held.
func ProcessTurnOnParams(s Siren, params *pyval.Dict) (*pyval.Dict, error) {
	e := s.SirenEntity()
	f := e.features()
	if f&FeatureTones == 0 {
		params.Delete(AttrTone)
	} else if tone, _ := params.GetStr(AttrTone); tone != nil {
		tones := s.AvailableTones()
		dict, isDict := tones.(*pyval.Dict)
		var key any
		var isValue bool
		if isDict {
			for i := range dict.Len() {
				if k, v := dict.At(i); pyval.Equal(v, tone) {
					key, isValue = k, true
					break
				}
			}
		}
		in := false
		if tones != nil {
			in, _ = pyval.Contains(tones, tone)
		}
		if !pyval.Truthy(tones) || (!in && !isValue) {
			return nil, &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: "invalid_tone",
				Placeholders: map[string]string{"entity_id": e.EntityID(), "tone": pyval.Str(tone)},
				Order:        []string{"entity_id", "tone"}}
		}
		if isValue {
			_ = params.Set(AttrTone, key)
		}
	}
	if f&FeatureDuration == 0 {
		params.Delete(AttrDuration)
	}
	if f&FeatureVolumeSet == 0 {
		params.Delete(AttrVolumeLevel)
	}
	return params, nil
}

// TurnOnFields is TURN_ON_SCHEMA.
var TurnOnFields = []schema.Field{
	schema.F(schema.Optional(AttrTone), schema.Any(schema.CoerceInt, schema.String)),
	schema.F(schema.Optional(AttrDuration), schema.PositiveInt),
	schema.F(schema.Optional(AttrVolumeLevel), schema.SmallFloat),
}

// Setup creates the siren component and registers the services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(entity.ServiceTurnOn, entity.Service{Fields: TurnOnFields,
		RequiredFeatures: []int64{FeatureTurnOn},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			s, ok := e.(Siren)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			params := pyval.NewDict()
			if call.Data != nil {
				params = call.Data.Copy()
			}
			var err error
			s.EntityBase().Mutate(func() { params, err = ProcessTurnOnParams(s, params) })
			if err != nil {
				return nil, err
			}
			return nil, entity.TurnOn(ctx, e, params)
		}})
	toggle := func(fn func(context.Context, entity.ToggleEntity, *pyval.Dict) error) entity.ServiceFunc {
		return func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			t, ok := e.(entity.ToggleEntity)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, fn(ctx, t, call.Data)
		}
	}
	c.RegisterEntityService(entity.ServiceTurnOff, entity.Service{RequiredFeatures: []int64{FeatureTurnOff},
		Func: toggle(func(ctx context.Context, e entity.ToggleEntity, p *pyval.Dict) error {
			return entity.TurnOff(ctx, e, p)
		})})
	c.RegisterEntityService(entity.ServiceToggle, entity.Service{RequiredFeatures: []int64{FeatureTurnOn | FeatureTurnOff},
		Func: toggle(entity.DoToggle)})
	return c
}
