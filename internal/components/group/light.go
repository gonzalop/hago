package group

import (
	"context"
	"slices"

	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// supportGroupLight is SUPPORT_GROUP_LIGHT.
const supportGroupLight = light.FeatureEffect | light.FeatureFlash | light.FeatureTransition

// forwardedLight is FORWARDED_ATTRIBUTES, the turn_on arguments passed to
// the members.
var forwardedLight = []string{
	light.AttrBrightness, light.AttrColorTempKelvin, light.AttrEffect, light.AttrFlash, light.AttrHSColor,
	light.AttrRGBColor, light.AttrRGBWColor, light.AttrRGBWWColor, light.AttrTransition, light.AttrWhite,
	light.AttrXYColor,
}

// LightGroup is group/light.py's LightGroup.
type LightGroup struct {
	light.Entity
	member
	all bool
	// The members' mean colours (light.FloatColors).
	rgb, rgbw, rgbww []float64
}

var _ light.FloatColors = (*LightGroup)(nil)

func newLightGroup(h *core.Hass, uid *string, name string, ids []string, all bool) *LightGroup {
	e := &LightGroup{all: all}
	e.init(h, e, ids, e.updateGroup)
	named(&e.Base, uid, name)
	e.Attr.TranslationKey = entity.Set(new("light"))
	e.AttrColorMode = new(light.ColorModeUnknown)
	e.AttrSupportedColorModes = []string{light.ColorModeOnOff}
	return e
}

// FloatRGBColor implements light.FloatColors.
func (e *LightGroup) FloatRGBColor() []float64 { return e.rgb }

// FloatRGBWColor implements light.FloatColors.
func (e *LightGroup) FloatRGBWColor() []float64 { return e.rgbw }

// FloatRGBWWColor implements light.FloatColors.
func (e *LightGroup) FloatRGBWWColor() []float64 { return e.rgbww }

// AddedToHass implements entity.AddedToHass.
func (e *LightGroup) AddedToHass(context.Context) error { e.added(); return nil }

// TurnOn implements entity.TurnOner.
func (e *LightGroup) TurnOn(ctx context.Context, params *pyval.Dict) error {
	data := pyval.NewDict()
	for i := range params.Len() {
		k, v := params.At(i)
		if s, _ := k.(string); slices.Contains(forwardedLight, s) {
			_ = data.Set(k, v)
		}
	}
	_ = data.Set("entity_id", pyval.StrList(e.ids))
	return e.call(ctx, light.Domain, entity.ServiceTurnOn, data)
}

// TurnOff implements entity.TurnOffer.
func (e *LightGroup) TurnOff(ctx context.Context, params *pyval.Dict) error {
	data := pyval.DictOf("entity_id", pyval.StrList(e.ids))
	if t, ok := params.GetStr(light.AttrTransition); ok {
		_ = data.Set(light.AttrTransition, t)
	}
	return e.call(ctx, light.Domain, entity.ServiceTurnOff, data)
}

func (e *LightGroup) updateGroup() {
	states := e.memberStates()
	e.Attr.AssumedState = assumedFromMembers(states)
	var on []*core.State
	for _, st := range states {
		if st.State == entity.StateOn {
			on = append(on, st)
		}
	}
	e.AttrIsOn = onOffState(states, e.all)
	e.Attr.Available = entity.Set(anyAvailable(states))

	e.AttrBrightness = optInt(reduceAttr(on, light.AttrBrightness, nil, meanInt))
	e.AttrHSColor = optPair(reduceAttr(on, light.AttrHSColor, nil, meanCircle))
	e.rgb = optFloats(reduceAttr(on, light.AttrRGBColor, nil, meanTuple))
	e.rgbw = optFloats(reduceAttr(on, light.AttrRGBWColor, nil, meanTuple))
	e.rgbww = optFloats(reduceAttr(on, light.AttrRGBWWColor, nil, meanTuple))
	e.AttrXYColor = optPair(reduceAttr(on, light.AttrXYColor, nil, meanTuple))
	e.AttrColorTempKelvin = optInt(reduceAttr(on, light.AttrColorTempKelvin, nil, meanInt))
	e.AttrMinColorTempKelvin = optInt(reduceAttr(states, light.AttrMinColorTempKelvin, int64(2000), reduceMin))
	e.AttrMaxColorTempKelvin = optInt(reduceAttr(states, light.AttrMaxColorTempKelvin, int64(6500), reduceMax))

	e.AttrEffectList = nil
	if lists := findAttrs(states, light.AttrEffectList); len(lists) > 0 {
		var all []string
		for _, l := range lists {
			for _, x := range seq(l) {
				if s, ok := x.(string); ok && !slices.Contains(all, s) {
					all = append(all, s)
				}
			}
		}
		slices.Sort(all)
		for _, name := range []string{"None", light.EffectOff} {
			if i := slices.Index(all, name); i >= 0 {
				all = slices.Insert(slices.Delete(all, i, i+1), 0, name)
			}
		}
		e.AttrEffectList = all
	}
	e.AttrEffect = nil
	if eff, ok := newCounter(findAttrs(on, light.AttrEffect)).mostCommon(); ok {
		e.AttrEffect = &eff
	}

	modes := []string{light.ColorModeOnOff}
	if all := findAttrs(states, light.AttrSupportedColorModes); len(all) > 0 {
		var union []string
		for _, l := range all {
			for _, x := range seq(l) {
				if s, ok := x.(string); ok && !slices.Contains(union, s) {
					union = append(union, s)
				}
			}
		}
		// shortcut: HA raises when the union is invalid; hago keeps it.
		if f, err := light.FilterSupportedColorModes(union); err == nil {
			union = f
		}
		modes = union
	}
	slices.Sort(modes)
	e.AttrSupportedColorModes = modes

	e.AttrColorMode = new(light.ColorModeUnknown)
	if all := findAttrs(on, light.AttrColorMode); len(all) > 0 {
		c := newCounter(all)
		for mode, n := range map[string]int{light.ColorModeOnOff: -1, light.ColorModeBrightness: 0} {
			if !c.has(mode) {
				continue
			}
			if slices.Contains(modes, mode) {
				c.counts[mode] = n
			} else {
				c.pop(mode)
			}
		}
		if m, ok := c.mostCommon(); ok {
			e.AttrColorMode = &m
		} else if len(modes) > 0 {
			// shortcut: next(iter(set)) in HA, the first in sorted order here.
			e.AttrColorMode = &modes[0]
		}
	}

	var sf int64
	for _, v := range findAttrs(states, "supported_features") {
		if n, ok := v.(int64); ok {
			sf |= n
		}
	}
	sf &= supportGroupLight
	e.Attr.SupportedFeatures = &sf
}

func optInt(v any) *int64 {
	switch x := v.(type) {
	case int64:
		return &x
	case float64:
		n := int64(x)
		return &n
	}
	return nil
}

func optFloats(v any) []float64 {
	s := seq(v)
	if s == nil {
		return nil
	}
	out := make([]float64, len(s))
	for i, x := range s {
		out[i], _ = toFloat(x)
	}
	return out
}

func optPair(v any) *[2]float64 {
	f := optFloats(v)
	if len(f) < 2 {
		return nil
	}
	return &[2]float64{f[0], f[1]}
}

// call calls a service on the members' behalf, blocking, in the entity's
// context.
func (m *member) call(ctx context.Context, domain, service string, data *pyval.Dict) error {
	_, err := m.hass.Services.Call(ctx, domain, service, data,
		core.CallOptions{Blocking: true, Context: m.self.EntityBase().Context()})
	return err
}
