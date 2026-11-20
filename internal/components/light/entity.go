package light

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// EntityDescription describes light entities (LightEntityDescription).
type EntityDescription struct {
	entity.Description
}

// Light is a light entity: Entity's properties, which an integration
// overrides by defining the method on its own type. Every property is read
// under the entity's attribute lock.
type Light interface {
	entity.ToggleEntity
	// LightEntity returns the embedded Entity.
	LightEntity() *Entity
	// Brightness is 0..255 (nil: unknown).
	Brightness() *int64
	// ColorMode is the current colour mode.
	ColorMode() *string
	HSColor() *[2]float64
	XYColor() *[2]float64
	RGBColor() *[3]int64
	RGBWColor() *[4]int64
	RGBWWColor() *[5]int64
	ColorTempKelvin() *int64
	// MinColorTempKelvin is the warmest supported colour temperature.
	MinColorTempKelvin() int64
	// MaxColorTempKelvin is the coldest supported colour temperature.
	MaxColorTempKelvin() int64
	// EffectList is the supported effects (nil: None).
	EffectList() []string
	Effect() *string
	// SupportedColorModes is a set (nil: None, which is invalid).
	SupportedColorModes() []string
}

// Entity is the base of light entities (LightEntity). Embed it, set the
// Attr fields (or override the Light methods) and implement
// entity.TurnOner and entity.TurnOffer; the services pass them the
// processed parameters keyed by the Attr* argument names. Implement
// entity.Toggler to replace the light's toggle.
type Entity struct {
	entity.Toggle
	AttrBrightness      *int64
	AttrColorMode       *string
	AttrColorTempKelvin *int64
	AttrEffectList      []string
	AttrEffect          *string
	AttrHSColor         *[2]float64
	// AttrMaxColorTempKelvin and AttrMinColorTempKelvin default to
	// DefaultMaxKelvin and DefaultMinKelvin when nil.
	AttrMaxColorTempKelvin  *int64
	AttrMinColorTempKelvin  *int64
	AttrRGBColor            *[3]int64
	AttrRGBWColor           *[4]int64
	AttrRGBWWColor          *[5]int64
	AttrSupportedColorModes []string
	AttrXYColor             *[2]float64
}

var _ Light = (*Entity)(nil)

// LightEntity implements Light.
func (e *Entity) LightEntity() *Entity { return e }

// Brightness implements Light.
func (e *Entity) Brightness() *int64 { return e.AttrBrightness }

// ColorMode implements Light.
func (e *Entity) ColorMode() *string { return e.AttrColorMode }

// HSColor implements Light.
func (e *Entity) HSColor() *[2]float64 { return e.AttrHSColor }

// XYColor implements Light.
func (e *Entity) XYColor() *[2]float64 { return e.AttrXYColor }

// RGBColor implements Light.
func (e *Entity) RGBColor() *[3]int64 { return e.AttrRGBColor }

// RGBWColor implements Light.
func (e *Entity) RGBWColor() *[4]int64 { return e.AttrRGBWColor }

// RGBWWColor implements Light.
func (e *Entity) RGBWWColor() *[5]int64 { return e.AttrRGBWWColor }

// ColorTempKelvin implements Light.
func (e *Entity) ColorTempKelvin() *int64 { return e.AttrColorTempKelvin }

// MinColorTempKelvin implements Light.
func (e *Entity) MinColorTempKelvin() int64 {
	if e.AttrMinColorTempKelvin != nil {
		return *e.AttrMinColorTempKelvin
	}
	return DefaultMinKelvin
}

// MaxColorTempKelvin implements Light.
func (e *Entity) MaxColorTempKelvin() int64 {
	if e.AttrMaxColorTempKelvin != nil {
		return *e.AttrMaxColorTempKelvin
	}
	return DefaultMaxKelvin
}

// EffectList implements Light.
func (e *Entity) EffectList() []string { return e.AttrEffectList }

// Effect implements Light.
func (e *Entity) Effect() *string { return e.AttrEffect }

// SupportedColorModes implements Light.
func (e *Entity) SupportedColorModes() []string { return e.AttrSupportedColorModes }

// SupportedFeatures implements entity.Entity: LightEntityFeature(0) by
// default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string {
	return []string{
		AttrSupportedColorModes, AttrEffectList, AttrMinColorTempKelvin, AttrMaxColorTempKelvin,
		AttrBrightness, AttrColorMode, AttrColorTempKelvin, AttrEffect, AttrHSColor,
		AttrRGBColor, AttrRGBWColor, AttrRGBWWColor, AttrXYColor,
	}
}

// self returns the entity embedding e (so that its overrides are used),
// or e itself before it is added.
func (e *Entity) self() Light {
	if l, ok := e.Self().(Light); ok && l.LightEntity() == e {
		return l
	}
	return e
}

func (e *Entity) logError(err error) {
	log := slog.Default()
	if h := e.Hass(); h != nil && h.Log != nil {
		log = h.Log
	}
	log.Error(err.Error(), "entity_id", e.EntityID())
}

func features(l Light) int64 {
	if sf := l.SupportedFeatures(); sf != nil {
		return *sf
	}
	return 0
}

// CapabilityAttributes implements entity.Entity. Invalid supported colour
// modes, which make HA raise, are logged.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	l := e.self()
	data := pyval.NewDict()
	modes, err := internalSupportedColorModes(l)
	if err != nil {
		e.logError(err)
	}
	if slices.Contains(modes, ColorModeColorTemp) {
		_ = data.Set(AttrMinColorTempKelvin, l.MinColorTempKelvin())
		_ = data.Set(AttrMaxColorTempKelvin, l.MaxColorTempKelvin())
	}
	if features(l)&FeatureEffect != 0 {
		_ = data.Set(AttrEffectList, strList(l.EffectList()))
	}
	sorted := slices.Clone(modes)
	slices.Sort(sorted)
	items := make([]any, len(sorted))
	for i, m := range sorted {
		items[i] = m
	}
	_ = data.Set(AttrSupportedColorModes, pyval.NewList(items...))
	return data
}

// StateAttributes implements entity.Entity (LightEntity.state_attributes).
// A colour mode HA rejects is logged.
func (e *Entity) StateAttributes() *pyval.Dict {
	l := e.self()
	data := pyval.NewDict()
	modes, _ := internalSupportedColorModes(l)

	on := l.IsOn()
	isOn := on != nil && *on
	var mode *string
	if isOn {
		mode = l.ColorMode()
		if mode == nil {
			e.logError(errorf(l, "does not report a color mode"))
		}
	}
	var effect *string
	if features(l)&FeatureEffect != 0 {
		if isOn {
			effect = l.Effect()
		}
		_ = data.Set(AttrEffect, optStr(effect))
	}
	if err := validateColorMode(l, mode, modes, effect); err != nil {
		e.logError(err)
	}
	_ = data.Set(AttrColorMode, optStr(mode))

	if BrightnessSupported(modes) {
		if mode != nil && slices.Contains(ColorModesBrightness, *mode) {
			_ = data.Set(AttrBrightness, optInt(l.Brightness()))
		} else {
			_ = data.Set(AttrBrightness, nil)
		}
	}
	if ColorTempSupported(modes) {
		if mode != nil && *mode == ColorModeColorTemp {
			_ = data.Set(AttrColorTempKelvin, optInt(l.ColorTempKelvin()))
		} else {
			_ = data.Set(AttrColorTempKelvin, nil)
		}
	}
	if ColorSupported(modes) || ColorTempSupported(modes) {
		_ = data.Set(AttrHSColor, nil)
		_ = data.Set(AttrRGBColor, nil)
		_ = data.Set(AttrXYColor, nil)
		if slices.Contains(modes, ColorModeRGBW) {
			_ = data.Set(AttrRGBWColor, nil)
		}
		if slices.Contains(modes, ColorModeRGBWW) {
			_ = data.Set(AttrRGBWWColor, nil)
		}
		if mode != nil && *mode != "" {
			conv, err := convertColor(l, *mode)
			if err != nil {
				e.logError(err)
			}
			for i := range conv.Len() {
				k, v := conv.At(i)
				_ = data.Set(k, v)
			}
		}
	}
	return data
}

// convertColor is _light_internal_convert_color: the colour in every
// representation, from the one of the colour mode.
func convertColor(l Light, mode string) (*pyval.Dict, error) {
	data := pyval.NewDict()
	set := func(hs [2]float64, rgb [3]int, xy [2]float64) {
		_ = data.Set(AttrHSColor, floatTuple(hs[:]...))
		_ = data.Set(AttrRGBColor, intTuple(rgb[:]...))
		_ = data.Set(AttrXYColor, floatTuple(xy[:]...))
	}
	switch mode {
	case ColorModeHS:
		if hs := l.HSColor(); hs != nil {
			set([2]float64{pyval.Round(hs[0], 3), pyval.Round(hs[1], 3)}, color.HSToRGB(hs[0], hs[1]), color.HSToXY(hs[0], hs[1]))
		}
	case ColorModeXY:
		if xy := l.XYColor(); xy != nil {
			set(color.XYToHS(xy[0], xy[1]), color.XYToRGB(xy[0], xy[1]), [2]float64{pyval.Round(xy[0], 6), pyval.Round(xy[1], 6)})
		}
	case ColorModeRGB:
		if c := colorOf(l, 3); c != nil {
			r, g, b := c[0], c[1], c[2]
			set(color.RGBToHS(r, g, b), [3]int{int(r), int(g), int(b)}, color.RGBToXY(r, g, b))
		}
	case ColorModeRGBW:
		if c := colorOf(l, 4); c != nil {
			rgb := color.RGBWToRGB(c[0], c[1], c[2], c[3])
			r, g, b := float64(rgb[0]), float64(rgb[1]), float64(rgb[2])
			_ = data.Set(AttrHSColor, pair(color.RGBToHS(r, g, b)))
			_ = data.Set(AttrRGBColor, intTuple(rgb[:]...))
			_ = data.Set(AttrRGBWColor, truncTuple(c))
			_ = data.Set(AttrXYColor, pair(color.RGBToXY(r, g, b)))
		}
	case ColorModeRGBWW:
		if c := colorOf(l, 5); c != nil {
			rgb, err := color.RGBWWToRGB(c[0], c[1], c[2], c[3], c[4],
				float64(l.MinColorTempKelvin()), float64(l.MaxColorTempKelvin()))
			if err != nil {
				return data, err
			}
			r, g, b := float64(rgb[0]), float64(rgb[1]), float64(rgb[2])
			_ = data.Set(AttrHSColor, pair(color.RGBToHS(r, g, b)))
			_ = data.Set(AttrRGBColor, intTuple(rgb[:]...))
			_ = data.Set(AttrRGBWWColor, truncTuple(c))
			_ = data.Set(AttrXYColor, pair(color.RGBToXY(r, g, b)))
		}
	case ColorModeColorTemp:
		if k := l.ColorTempKelvin(); k != nil && *k != 0 {
			hs := color.TemperatureToHS(float64(*k))
			set([2]float64{pyval.Round(hs[0], 3), pyval.Round(hs[1], 3)}, color.HSToRGB(hs[0], hs[1]), color.HSToXY(hs[0], hs[1]))
		}
	}
	return data, nil
}

// typeRepr renders the light's type as Python's type(self) does.
func typeRepr(l Light) string {
	return fmt.Sprintf("<class '%s'>", strings.TrimPrefix(fmt.Sprintf("%T", l), "*"))
}

func errorf(l Light, format string, args ...any) error {
	return &core.HomeAssistantError{Msg: fmt.Sprintf("%s (%s) ", l.EntityBase().EntityID(), typeRepr(l)) + fmt.Sprintf(format, args...)}
}

// modeRepr is the repr of a ColorMode member (or of a plain string).
func modeRepr(m string) string {
	if name, ok := ColorModeNames[m]; ok {
		return fmt.Sprintf("<ColorMode.%s: %s>", name, pyval.Repr(m))
	}
	return pyval.Repr(m)
}

// setRepr renders a set of colour modes as Python's set repr. Python's
// order depends on string hashing; hago lists the modes sorted.
func setRepr(modes []string) string {
	if len(modes) == 0 {
		return "set()"
	}
	s := slices.Clone(modes)
	slices.Sort(s)
	parts := make([]string, len(s))
	for i, m := range s {
		parts[i] = modeRepr(m)
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

// internalSupportedColorModes is _light_internal_supported_color_modes:
// the validated supported colour modes, deduplicated.
func internalSupportedColorModes(l Light) ([]string, error) {
	raw := l.SupportedColorModes()
	if raw == nil {
		return nil, errorf(l, "does not set supported color modes")
	}
	modes := dedupe(raw)
	if _, err := ValidSupportedColorModes(modes); err != nil {
		return modes, errorf(l, "sets invalid supported color modes %s", setRepr(modes))
	}
	return modes, nil
}

// validateColorMode is LightEntity.__validate_color_mode.
func validateColorMode(l Light, mode *string, modes []string, effect *string) error {
	if mode == nil || *mode == ColorModeUnknown {
		return nil
	}
	if effect == nil || *effect == "" || *effect == EffectOff {
		if slices.Contains(modes, *mode) {
			return nil
		}
		return errorf(l, "set to unsupported color mode %s, expected one of %s", *mode, setRepr(modes))
	}
	effectModes := dedupe(append(slices.Clone(modes), ColorModeOnOff))
	if BrightnessSupported(effectModes) {
		effectModes = dedupe(append(effectModes, ColorModeBrightness))
	}
	if slices.Contains(effectModes, *mode) {
		return nil
	}
	return errorf(l, "set to unsupported color mode %s when rendering an effect, expected one of %s", *mode, setRepr(effectModes))
}

func dedupe(modes []string) []string {
	out := make([]string, 0, len(modes))
	for _, m := range modes {
		if !slices.Contains(out, m) {
			out = append(out, m)
		}
	}
	return out
}

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func optInt(i *int64) any {
	if i == nil {
		return nil
	}
	return *i
}

func strList(l []string) any {
	if l == nil {
		return nil
	}
	items := make([]any, len(l))
	for i, s := range l {
		items[i] = s
	}
	return pyval.NewList(items...)
}

func floatTuple(v ...float64) pyval.Tuple {
	t := make(pyval.Tuple, len(v))
	for i, x := range v {
		t[i] = x
	}
	return t
}

func intTuple(v ...int) pyval.Tuple {
	t := make(pyval.Tuple, len(v))
	for i, x := range v {
		t[i] = int64(x)
	}
	return t
}

// truncTuple is tuple(int(x) for x in v).
func truncTuple(v []float64) pyval.Tuple {
	t := make(pyval.Tuple, len(v))
	for i, x := range v {
		t[i] = int64(x)
	}
	return t
}

// FloatColors is a Light whose RGB, RGBW and RGBWW colours have
// fractional components (a light group's means): the state attributes
// convert those instead of the integer ones.
type FloatColors interface {
	FloatRGBColor() []float64
	FloatRGBWColor() []float64
	FloatRGBWWColor() []float64
}

// colorOf is the light's RGB (n 3), RGBW (4) or RGBWW (5) colour, nil
// when unset.
func colorOf(l Light, n int) []float64 {
	if f, ok := l.(FloatColors); ok {
		return [][]float64{f.FloatRGBColor(), f.FloatRGBWColor(), f.FloatRGBWWColor()}[n-3]
	}
	var c []int64
	switch n {
	case 3:
		if p := l.RGBColor(); p != nil {
			c = p[:]
		}
	case 4:
		if p := l.RGBWColor(); p != nil {
			c = p[:]
		}
	default:
		if p := l.RGBWWColor(); p != nil {
			c = p[:]
		}
	}
	if c == nil {
		return nil
	}
	out := make([]float64, len(c))
	for i, x := range c {
		out[i] = float64(x)
	}
	return out
}

func pair(v [2]float64) pyval.Tuple { return pyval.Tuple{v[0], v[1]} }

// Validate returns the error HA raises while computing the light's
// capability and state attributes (unset or invalid supported colour
// modes, a missing or unsupported colour mode, a failing colour
// conversion), or nil. hago logs these errors instead when writing the
// state. Call it with the attribute lock held, or before the light is
// added.
func Validate(l Light) error {
	modes, err := internalSupportedColorModes(l)
	if err != nil {
		return err
	}
	on := l.IsOn()
	if on == nil || !*on {
		return nil
	}
	mode := l.ColorMode()
	if mode == nil {
		return errorf(l, "does not report a color mode")
	}
	var effect *string
	if features(l)&FeatureEffect != 0 {
		effect = l.Effect()
	}
	if err := validateColorMode(l, mode, modes, effect); err != nil {
		return err
	}
	if ColorSupported(modes) || ColorTempSupported(modes) {
		_, err = convertColor(l, *mode)
	}
	return err
}
