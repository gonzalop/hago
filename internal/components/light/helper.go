package light

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// FilterSupportedColorModes drops the onoff and brightness modes when
// other modes are present (filter_supported_color_modes).
func FilterSupportedColorModes(modes []string) ([]string, error) {
	modes = dedupe(modes)
	if len(modes) == 0 || slices.Contains(modes, ColorModeUnknown) ||
		(slices.Contains(modes, ColorModeWhite) && !ColorSupported(modes)) {
		return nil, &core.HomeAssistantError{}
	}
	if slices.Contains(modes, ColorModeOnOff) && len(modes) > 1 {
		modes = slices.DeleteFunc(modes, func(m string) bool { return m == ColorModeOnOff })
	}
	if slices.Contains(modes, ColorModeBrightness) && len(modes) > 1 {
		modes = slices.DeleteFunc(modes, func(m string) bool { return m == ColorModeBrightness })
	}
	return modes, nil
}

// ValidSupportedColorModes validates a set of supported colour modes
// (valid_supported_color_modes).
func ValidSupportedColorModes(modes []string) ([]string, error) {
	modes = dedupe(modes)
	if len(modes) == 0 || slices.Contains(modes, ColorModeUnknown) ||
		(slices.Contains(modes, ColorModeBrightness) && len(modes) > 1) ||
		(slices.Contains(modes, ColorModeOnOff) && len(modes) > 1) ||
		(slices.Contains(modes, ColorModeWhite) && !ColorSupported(modes)) {
		s := slices.Clone(modes)
		slices.Sort(s)
		parts := make([]string, len(s))
		for i, m := range s {
			parts[i] = modeRepr(m)
		}
		return nil, fmt.Errorf("Invalid supported_color_modes [%s]", strings.Join(parts, ", "))
	}
	return modes, nil
}

func anyIn(modes, set []string) bool {
	for _, m := range modes {
		if slices.Contains(set, m) {
			return true
		}
	}
	return false
}

// BrightnessSupported reports whether the modes include brightness
// (brightness_supported).
func BrightnessSupported(modes []string) bool { return anyIn(modes, ColorModesBrightness) }

// ColorSupported reports whether the modes include colour (color_supported).
func ColorSupported(modes []string) bool { return anyIn(modes, ColorModesColor) }

// ColorTempSupported reports whether the modes include colour temperature
// (color_temp_supported).
func ColorTempSupported(modes []string) bool { return slices.Contains(modes, ColorModeColorTemp) }

// GetSupportedColorModes returns a light's supported colour modes from
// its state, else from its registry capabilities (get_supported_color_modes).
// ok is false when they are unknown (None).
func GetSupportedColorModes(h *core.Hass, er *registry.EntityRegistry, entityID string) (modes []string, ok bool, err error) {
	if st := h.States.Get(entityID); st != nil {
		return strModes(st.Attributes)
	}
	entry := er.Get(entityID)
	if entry == nil {
		return nil, false, &core.HomeAssistantError{Msg: "Unknown entity " + entityID}
	}
	if entry.Capabilities == nil || entry.Capabilities.Len() == 0 {
		return nil, false, nil
	}
	return strModes(entry.Capabilities)
}

func strModes(d *pyval.Dict) ([]string, bool, error) {
	if d == nil {
		return nil, false, nil
	}
	v, ok := d.GetStr(AttrSupportedColorModes)
	if !ok || v == nil {
		return nil, false, nil
	}
	items, err := pyval.ToSlice(v)
	if err != nil {
		return nil, false, err
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, pyval.Str(it))
	}
	return out, true, nil
}

// lightState is what the parameter processing reads from a light, taken
// under its attribute lock.
type lightState struct {
	id         string
	on         bool
	brightness *int64
	features   int64
	modes      []string
	modesErr   error
	minK, maxK int64
}

func readState(l Light) *lightState {
	s := &lightState{id: l.EntityBase().EntityID()}
	l.EntityBase().Mutate(func() {
		on := l.IsOn()
		s.on = on != nil && *on
		s.brightness = l.Brightness()
		s.features = features(l)
		s.modes, s.modesErr = internalSupportedColorModes(l)
		s.minK, s.maxK = l.MinColorTempKelvin(), l.MaxColorTempKelvin()
	})
	return s
}

func pop(d *pyval.Dict, key string) (any, bool) {
	v, ok := d.GetStr(key)
	if ok {
		d.Delete(key)
	}
	return v, ok
}

func has(d *pyval.Dict, key string) bool {
	_, ok := d.GetStr(key)
	return ok
}

func setDefault(d *pyval.Dict, key string, v any) {
	if !has(d, key) {
		_ = d.Set(key, v)
	}
}

func floats(v any) []float64 {
	items, _ := pyval.ToSlice(v)
	out := make([]float64, len(items))
	for i, it := range items {
		out[i], _ = pyval.AsFloat(it)
	}
	return out
}

func roundInt(x float64) int64 { return int64(math.RoundToEven(x)) }

func toInt(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case bool:
		if x {
			return 1
		}
		return 0
	}
	f, _ := pyval.AsFloat(v)
	return int64(f)
}

// PreprocessTurnOnAlternatives applies a named profile, converts a colour
// name to RGB and brightness_pct to brightness, in place
// (preprocess_turn_on_alternatives). It does nothing while a brightness
// step is pending.
func PreprocessTurnOnAlternatives(p *Profiles, params *pyval.Dict) {
	if has(params, AttrBrightnessStep) || has(params, AttrBrightnessStepPct) {
		return
	}
	if name, ok := pop(params, AttrProfile); ok && p != nil {
		p.ApplyProfile(pyval.Str(name), params)
	}
	if name, ok := pop(params, AttrColorName); ok && name != nil {
		rgb, err := color.NameToRGB(pyval.Str(name))
		if err != nil {
			p.logger().Warn(fmt.Sprintf("Got unknown color %s, falling back to white", pyval.Str(name)))
			rgb = [3]int{255, 255, 255}
		}
		_ = params.Set(AttrRGBColor, intTuple(rgb[:]...))
	}
	if pct, ok := pop(params, AttrBrightnessPct); ok && pct != nil {
		f, _ := pyval.AsFloat(pct)
		_ = params.Set(AttrBrightness, roundInt(255*f/100))
	}
}

// FilterTurnOffParams keeps the transition and flash parameters the light
// supports (filter_turn_off_params).
func FilterTurnOffParams(l Light, params *pyval.Dict) *pyval.Dict {
	if params.Len() == 0 {
		return params
	}
	var sf int64
	l.EntityBase().Mutate(func() { sf = features(l) })
	if sf&FeatureFlash == 0 {
		params.Delete(AttrFlash)
	}
	if sf&FeatureTransition == 0 {
		params.Delete(AttrTransition)
	}
	out := pyval.NewDict()
	for i := range params.Len() {
		k, v := params.At(i)
		if k == AttrTransition || k == AttrFlash {
			_ = out.Set(k, v)
		}
	}
	return out
}

// ProcessTurnOffParams applies the light's default profile transition
// (process_turn_off_params).
func ProcessTurnOffParams(p *Profiles, l Light, params *pyval.Dict) *pyval.Dict {
	params = params.Copy()
	if !has(params, AttrTransition) && p != nil {
		p.ApplyDefault(l.EntityBase().EntityID(), true, params)
	}
	return params
}

// FilterTurnOnParams drops the parameters the light does not support
// (filter_turn_on_params). params is changed in place and returned.
func FilterTurnOnParams(l Light, params *pyval.Dict) (*pyval.Dict, error) {
	s := readState(l)
	return filterTurnOn(s, params)
}

func filterTurnOn(s *lightState, params *pyval.Dict) (*pyval.Dict, error) {
	if s.features&FeatureEffect == 0 {
		params.Delete(AttrEffect)
	}
	if s.features&FeatureFlash == 0 {
		params.Delete(AttrFlash)
	}
	if s.features&FeatureTransition == 0 {
		params.Delete(AttrTransition)
	}
	if s.modesErr != nil {
		return nil, s.modesErr
	}
	modes := s.modes
	if !BrightnessSupported(modes) {
		params.Delete(AttrBrightness)
	}
	for _, mk := range [][2]string{
		{ColorModeColorTemp, AttrColorTempKelvin},
		{ColorModeHS, AttrHSColor},
		{ColorModeRGB, AttrRGBColor},
		{ColorModeRGBW, AttrRGBWColor},
		{ColorModeRGBWW, AttrRGBWWColor},
		{ColorModeWhite, AttrWhite},
		{ColorModeXY, AttrXYColor},
	} {
		if !slices.Contains(modes, mk[0]) {
			params.Delete(mk[1])
		}
	}
	return params, nil
}

// xyToTemperatureKelvin is _color_xy_to_temperature_kelvin.
func xyToTemperatureKelvin(s *lightState, xy []float64) (int64, error) {
	ct, err := color.XYToTemperature(xy[0], xy[1])
	k := int64(ct)
	if err != nil {
		var ce *color.Error
		if !errors.As(err, &ce) || ce.Kind != "ZeroDivisionError" {
			return 0, err
		}
		k = s.maxK
	}
	return max(s.minK, min(s.maxK, k)), nil
}

// ProcessTurnOnParams processes turn_on parameters for a light: brightness
// steps, the default profile and the conversion of the requested colour
// to a colour mode the light supports (process_turn_on_params). params is
// not changed.
func ProcessTurnOnParams(p *Profiles, l Light, params *pyval.Dict) (*pyval.Dict, error) {
	return processTurnOn(p, readState(l), params)
}

func processTurnOn(p *Profiles, s *lightState, params *pyval.Dict) (*pyval.Dict, error) {
	params = params.Copy()

	if params.Len() > 0 && (has(params, AttrBrightnessStep) || has(params, AttrBrightnessStepPct)) {
		var b int64
		if s.on && s.brightness != nil && *s.brightness != 0 {
			b = *s.brightness
		}
		if step, ok := pop(params, AttrBrightnessStep); ok {
			b += toInt(step)
		} else {
			stepPct, _ := pop(params, AttrBrightnessStepPct)
			f, _ := pyval.AsFloat(stepPct)
			pct := roundInt(float64(b) / 255 * 100)
			b = roundInt((float64(pct) + f) / 100 * 255)
		}
		_ = params.Set(AttrBrightness, max(0, min(255, b)))
		PreprocessTurnOnAlternatives(p, params)
	}

	if params.Len() == 0 || !s.on || !has(params, AttrTransition) {
		if p != nil {
			p.ApplyDefault(s.id, s.on, params)
		}
	}

	if s.modesErr != nil {
		return nil, s.modesErr
	}
	modes := s.modes
	supported := func(m string) bool { return slices.Contains(modes, m) }
	minK, maxK := float64(s.minK), float64(s.maxK)

	// Emulate a colour temperature the light does not support.
	if has(params, AttrColorTempKelvin) {
		if !supported(ColorModeColorTemp) && supported(ColorModeRGBWW) {
			ct, _ := pop(params, AttrColorTempKelvin)
			bv, ok := params.GetStr(AttrBrightness)
			if !ok {
				if s.brightness != nil && *s.brightness != 0 {
					bv = *s.brightness
				} else {
					bv = int64(255)
				}
			}
			ctf, _ := pyval.AsFloat(ct)
			bf, _ := pyval.AsFloat(bv)
			rgbww, err := color.TemperatureToRGBWW(ctf, bf, minK, maxK)
			if err != nil {
				return nil, err
			}
			_ = params.Set(AttrRGBWWColor, intTuple(rgbww[:]...))
		} else if !supported(ColorModeColorTemp) {
			ct, _ := pop(params, AttrColorTempKelvin)
			if ColorSupported(modes) {
				ctf, _ := pyval.AsFloat(ct)
				hs := color.TemperatureToHS(ctf)
				_ = params.Set(AttrHSColor, floatTuple(hs[:]...))
			}
		}
	}

	// Convert a colour to the colour space the light supports.
	var err error
	switch {
	case has(params, AttrHSColor) && !supported(ColorModeHS):
		v, _ := pop(params, AttrHSColor)
		hs := floats(v)
		err = fromRGB(s, params, modes, func() [3]int { return color.HSToRGB(hs[0], hs[1]) }, ColorModeHS,
			func() [2]float64 { return color.HSToXY(hs[0], hs[1]) })
	case has(params, AttrRGBColor) && !supported(ColorModeRGB):
		v, _ := pop(params, AttrRGBColor)
		c := floats(v)
		err = fromRGB(s, params, modes, func() [3]int { return [3]int{int(c[0]), int(c[1]), int(c[2])} }, ColorModeRGB, nil)
	case has(params, AttrXYColor) && !supported(ColorModeXY):
		v, _ := pop(params, AttrXYColor)
		xy := floats(v)
		err = fromXY(s, params, modes, xy)
	case has(params, AttrRGBWColor) && !supported(ColorModeRGBW):
		v, _ := pop(params, AttrRGBWColor)
		c := floats(v)
		rgb := color.RGBWToRGB(c[0], c[1], c[2], c[3])
		err = fromRGB(s, params, modes, func() [3]int { return rgb }, ColorModeRGBW, nil)
	case has(params, AttrRGBWWColor) && !supported(ColorModeRGBWW):
		v, _ := pop(params, AttrRGBWWColor)
		c := floats(v)
		rgb, cerr := color.RGBWWToRGB(c[0], c[1], c[2], c[3], c[4], minK, maxK)
		if cerr != nil {
			return nil, cerr
		}
		err = fromRGB(s, params, modes, func() [3]int { return rgb }, ColorModeRGBWW, nil)
	}
	if err != nil {
		return nil, err
	}

	// white: True means the light's brightness.
	if w, ok := params.GetStr(AttrWhite); ok {
		if b, isBool := w.(bool); isBool && b {
			_ = params.Set(AttrWhite, pyval.Ptr(s.brightness))
		}
	}
	// If both white and brightness are given, brightness wins.
	if w, ok := params.GetStr(AttrWhite); ok && supported(ColorModeWhite) {
		if b, ok := pop(params, AttrBrightness); ok {
			w = b
		}
		_ = params.Set(AttrWhite, w)
	}
	return params, nil
}

// fromRGB converts a colour given (or converted) as RGB to the first mode
// the light supports, in HA's order for the source mode. hsToXY, when
// set, converts HS input to xy directly as HA does for it.
func fromRGB(s *lightState, params *pyval.Dict, modes []string, rgbOf func() [3]int, source string, hsToXY func() [2]float64) error {
	supported := func(m string) bool { return slices.Contains(modes, m) }
	minK, maxK := float64(s.minK), float64(s.maxK)
	rgb := rgbOf()
	r, g, b := float64(rgb[0]), float64(rgb[1]), float64(rgb[2])
	xy := func() [2]float64 {
		if hsToXY != nil {
			return hsToXY()
		}
		return color.RGBToXY(r, g, b)
	}
	// Candidate order per source (HA's elif chains).
	var order []string
	switch source {
	case ColorModeHS:
		order = []string{ColorModeRGB, ColorModeRGBW, ColorModeRGBWW, ColorModeXY, ColorModeColorTemp}
	case ColorModeRGB:
		order = []string{ColorModeRGBW, ColorModeRGBWW, ColorModeHS, ColorModeXY, ColorModeColorTemp}
	case ColorModeRGBW:
		order = []string{ColorModeRGB, ColorModeRGBWW, ColorModeHS, ColorModeXY, ColorModeColorTemp}
	case ColorModeRGBWW:
		order = []string{ColorModeRGB, ColorModeRGBW, ColorModeHS, ColorModeXY, ColorModeColorTemp}
	}
	for _, m := range order {
		if !supported(m) {
			continue
		}
		switch m {
		case ColorModeRGB:
			_ = params.Set(AttrRGBColor, intTuple(rgb[:]...))
		case ColorModeRGBW:
			w := color.RGBToRGBW(r, g, b)
			_ = params.Set(AttrRGBWColor, intTuple(w[:]...))
		case ColorModeRGBWW:
			ww, err := color.RGBToRGBWW(r, g, b, minK, maxK)
			if err != nil {
				return err
			}
			_ = params.Set(AttrRGBWWColor, intTuple(ww[:]...))
		case ColorModeHS:
			hs := color.RGBToHS(r, g, b)
			_ = params.Set(AttrHSColor, floatTuple(hs[:]...))
		case ColorModeXY:
			v := xy()
			_ = params.Set(AttrXYColor, floatTuple(v[:]...))
		case ColorModeColorTemp:
			v := xy()
			k, err := xyToTemperatureKelvin(s, v[:])
			if err != nil {
				return err
			}
			_ = params.Set(AttrColorTempKelvin, k)
		}
		return nil
	}
	return nil
}

// fromXY converts an xy colour to the first mode the light supports.
func fromXY(s *lightState, params *pyval.Dict, modes []string, xy []float64) error {
	supported := func(m string) bool { return slices.Contains(modes, m) }
	switch {
	case supported(ColorModeHS):
		hs := color.XYToHS(xy[0], xy[1])
		_ = params.Set(AttrHSColor, floatTuple(hs[:]...))
	case supported(ColorModeRGB):
		rgb := color.XYToRGB(xy[0], xy[1])
		_ = params.Set(AttrRGBColor, intTuple(rgb[:]...))
	case supported(ColorModeRGBW):
		rgb := color.XYToRGB(xy[0], xy[1])
		w := color.RGBToRGBW(float64(rgb[0]), float64(rgb[1]), float64(rgb[2]))
		_ = params.Set(AttrRGBWColor, intTuple(w[:]...))
	case supported(ColorModeRGBWW):
		rgb := color.XYToRGB(xy[0], xy[1])
		ww, err := color.RGBToRGBWW(float64(rgb[0]), float64(rgb[1]), float64(rgb[2]), float64(s.minK), float64(s.maxK))
		if err != nil {
			return err
		}
		_ = params.Set(AttrRGBWWColor, intTuple(ww[:]...))
	case supported(ColorModeColorTemp):
		k, err := xyToTemperatureKelvin(s, xy)
		if err != nil {
			return err
		}
		_ = params.Set(AttrColorTempKelvin, k)
	}
	return nil
}
