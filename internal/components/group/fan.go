package group

import (
	"context"
	"math"

	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

var fanSupportedFlags = []int64{
	fan.FeatureSetSpeed,
	fan.FeatureDirection,
	fan.FeatureOscillate,
	fan.FeatureTurnOff,
	fan.FeatureTurnOn,
}

// FanGroup is group/fan.py's FanGroup.
type FanGroup struct {
	fan.Entity
	member
	fans map[int64]map[string]bool
	isOn *bool
}

func newFanGroup(h *core.Hass, uid *string, name string, ids []string) *FanGroup {
	e := &FanGroup{
		fans: make(map[int64]map[string]bool, len(fanSupportedFlags)),
		isOn: new(false),
	}
	for _, flag := range fanSupportedFlags {
		e.fans[flag] = map[string]bool{}
	}
	e.init(h, e, ids, e.updateGroup)
	e.features = e.updateFeatures
	named(&e.Base, uid, name)
	e.AttrSpeedCount = 100
	return e
}

// IsOn implements entity.ToggleEntity, overriding fan.Entity.IsOn.
func (e *FanGroup) IsOn() *bool { return e.isOn }

// AddedToHass implements entity.AddedToHass.
func (e *FanGroup) AddedToHass(context.Context) error { e.added(); return nil }

func (e *FanGroup) updateFeatures(id string, st *core.State) {
	if st == nil {
		for _, set := range e.fans {
			delete(set, id)
		}
		return
	}
	v, _ := st.Attributes.GetStr("supported_features")
	f, _ := v.(int64)
	for _, flag := range fanSupportedFlags {
		if f&flag != 0 {
			e.fans[flag][id] = true
		} else {
			delete(e.fans[flag], id)
		}
	}
}

func (e *FanGroup) callSupported(ctx context.Context, service string, flag int64, extra ...any) error {
	var ids *pyval.List
	e.Mutate(func() { ids = sortedIDs(e.fans[flag]) })
	data := pyval.DictOf(append([]any{"entity_id", ids}, extra...)...)
	return e.call(ctx, fan.Domain, service, data)
}

// SetPercentage implements fan.PercentageSetter.
func (e *FanGroup) SetPercentage(ctx context.Context, percentage int64) error {
	if percentage == 0 {
		if err := e.TurnOff(ctx, nil); err != nil {
			return err
		}
	}
	return e.callSupported(ctx, fan.ServiceSetPercentage, fan.FeatureSetSpeed, fan.AttrPercentage, percentage)
}

// Oscillate implements fan.Oscillator.
func (e *FanGroup) Oscillate(ctx context.Context, oscillating bool) error {
	return e.callSupported(ctx, fan.ServiceOscillate, fan.FeatureOscillate, fan.AttrOscillating, oscillating)
}

// SetDirection implements fan.DirectionSetter.
func (e *FanGroup) SetDirection(ctx context.Context, direction string) error {
	return e.callSupported(ctx, fan.ServiceSetDirection, fan.FeatureDirection, fan.AttrDirection, direction)
}

// TurnOn implements entity.TurnOner.
func (e *FanGroup) TurnOn(ctx context.Context, params *pyval.Dict) error {
	if params != nil {
		if v, ok := params.GetStr(fan.AttrPercentage); ok && v != nil {
			if pct, ok := toFloat(v); ok {
				return e.SetPercentage(ctx, int64(pct))
			}
		}
	}
	return e.callSupported(ctx, entity.ServiceTurnOn, fan.FeatureTurnOn)
}

// TurnOff implements entity.TurnOffer.
func (e *FanGroup) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	return e.callSupported(ctx, entity.ServiceTurnOff, fan.FeatureTurnOff)
}

func (e *FanGroup) statesByFlag(flag int64) []*core.State {
	var out []*core.State
	for _, id := range sortedIDs(e.fans[flag]).Items {
		if st := e.hass.States.Get(id.(string)); st != nil {
			out = append(out, st)
		}
	}
	return out
}

func (e *FanGroup) updateGroup() {
	states := e.memberStates()
	e.Attr.AssumedState = assumedFromMembers(states)
	e.Attr.Available = entity.Set(anyAvailable(states))

	valid := false
	anyOn := false
	for _, st := range states {
		if st.State != entity.StateUnknown && st.State != entity.StateUnavailable {
			valid = true
		}
		if st.State == entity.StateOn {
			anyOn = true
		}
	}
	if !valid {
		e.isOn = nil
	} else {
		e.isOn = &anyOn
	}

	pctStates := e.statesByFlag(fan.FeatureSetSpeed)
	if v := reduceAttr(pctStates, fan.AttrPercentage, nil, meanInt); v != nil {
		if f, ok := toFloat(v); ok {
			p := int64(f)
			e.AttrPercentage = &p
		} else {
			e.AttrPercentage = nil
		}
	} else {
		e.AttrPercentage = nil
	}

	e.AttrSpeedCount = 100
	if len(pctStates) > 0 {
		if rawStep, _ := pctStates[0].Attributes.GetStr(fan.AttrPercentageStep); rawStep != nil {
			if step, ok := toFloat(rawStep); ok && step != 0 && attributeEqual(pctStates, fan.AttrPercentageStep) {
				if sc := int64(math.RoundToEven(100 / step)); sc != 0 {
					e.AttrSpeedCount = sc
				}
			}
		}
	}

	if v := mostFrequentAttr(e.statesByFlag(fan.FeatureOscillate), fan.AttrOscillating); v != nil {
		if b, ok := v.(bool); ok {
			e.AttrOscillating = &b
		} else {
			e.AttrOscillating = nil
		}
	} else {
		e.AttrOscillating = nil
	}

	if v := mostFrequentAttr(e.statesByFlag(fan.FeatureDirection), fan.AttrDirection); v != nil {
		if s, ok := v.(string); ok {
			e.AttrCurrentDirection = &s
		} else {
			e.AttrCurrentDirection = nil
		}
	} else {
		e.AttrCurrentDirection = nil
	}

	var sf int64
	for _, flag := range fanSupportedFlags {
		if len(e.fans[flag]) > 0 {
			sf |= flag
		}
	}
	e.Attr.SupportedFeatures = &sf
}
