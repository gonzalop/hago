package templatecomp

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Light is StateLightEntity and TriggerLightEntity.
type Light struct {
	light.Entity
	entity.Restore
	common
	supportsTransition bool
	colorSetters       map[string]func(any) // by colour option
}

// lightScripts are the light's SCRIPT_FIELDS.
var lightScripts = []string{"set_effect", "set_hs", "set_level", "turn_off", "turn_on", "set_rgb", "set_rgbw",
	"set_rgbww", "set_temperature", "set_xy"}

// lightBlocked are the light's _BLOCKED_ATTRIBUTES.
var lightBlocked = []string{light.AttrMinColorTempKelvin, light.AttrMaxColorTempKelvin, light.AttrEffectList,
	light.AttrSupportedColorModes, light.AttrEffect, light.AttrColorMode, light.AttrBrightness,
	light.AttrColorTempKelvin, light.AttrHSColor, light.AttrRGBColor, light.AttrXYColor, light.AttrRGBWColor,
	light.AttrRGBWWColor}

// lightColors are the colour options with their action and colour mode.
var lightColors = []struct{ option, action, mode string }{
	{"temperature", "set_temperature", light.ColorModeColorTemp},
	{"hs", "set_hs", light.ColorModeHS},
	{"rgb", "set_rgb", light.ColorModeRGB},
	{"rgbw", "set_rgbw", light.ColorModeRGBW},
	{"rgbww", "set_rgbww", light.ColorModeRGBWW},
	{"xy", "set_xy", light.ColorModeXY},
}

func newLight(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string, coord *coordinator) *Light {
	l := &Light{}
	l.init(l, env, h, conf, light.Domain, lightBlocked, true, "state", coord)
	l.Attr.UniqueID = uid
	l.Attr.ShouldPoll = entity.Set(false)
	maxK, minK := int64(light.DefaultMaxKelvin), int64(light.DefaultMinKelvin)
	l.AttrMaxColorTempKelvin, l.AttrMinColorTempKelvin = &maxK, &minK

	l.setupStateTemplate("_attr_is_on", func(v any) any { return l.boolean("state", v) }, nil, func(v any) {
		l.AttrIsOn = optBool(v)
	})
	setLevel := func(v any) { l.AttrBrightness = optInt(v) }
	l.setupTemplate("level", "_attr_brightness", l.validator(func(v any) any {
		return l.numberIn("level", v, new(0.0), new(255.0), true)
	}), setLevel)
	l.addAssumed("level", "set_level", setLevel)

	setters := map[string]func(any){
		"temperature": func(v any) { l.AttrColorTempKelvin = optInt(v) },
		"hs":          func(v any) { l.AttrHSColor = optPair(v) },
		"rgb": func(v any) {
			l.AttrRGBColor = nil
			if c := optInts(v, 3); c != nil {
				l.AttrRGBColor = (*[3]int64)(c)
			}
		},
		"rgbw": func(v any) {
			l.AttrRGBWColor = nil
			if c := optInts(v, 4); c != nil {
				l.AttrRGBWColor = (*[4]int64)(c)
			}
		},
		"rgbww": func(v any) {
			l.AttrRGBWWColor = nil
			if c := optInts(v, 5); c != nil {
				l.AttrRGBWWColor = (*[5]int64)(c)
			}
		},
		"xy": func(v any) { l.AttrXYColor = optPair(v) },
	}
	validators := map[string]func(any) any{
		"temperature": l.validateTemperature,
		"hs":          l.twoColorList("hs", "a hue", 0, 360, "a saturation", 0, 100),
		"rgb":         l.rgbColorList("rgb", 3),
		"rgbw":        l.rgbColorList("rgbw", 4),
		"rgbww":       l.rgbColorList("rgbww", 5),
		"xy":          l.twoColorList("xy", "an x", 0, 1, "a y", 0, 1),
	}
	l.colorSetters = setters
	for _, c := range lightColors {
		attr := "_attr_" + map[string]string{"temperature": "color_temp_kelvin", "hs": "hs_color", "rgb": "rgb_color",
			"rgbw": "rgbw_color", "rgbww": "rgbww_color", "xy": "xy_color"}[c.option]
		set, mode := setters[c.option], c.mode
		l.addTemplate(c.option, attr, l.validator(validators[c.option]), func(v any) {
			set(v)
			if v != nil {
				l.AttrColorMode = &mode
			}
		}, set, true, true)
		l.addAssumed(c.option, c.action, set)
	}

	l.setupTemplate("effect_list", "_attr_effect_list", l.validator(l.effectList), func(v any) {
		s, _ := v.([]string)
		l.AttrEffectList = s
	})
	setEffect := func(v any) { l.AttrEffect = optStr(v) }
	l.setupTemplate("effect", "_attr_effect", l.validator(l.effectInList), setEffect)
	l.addAssumed("effect", "set_effect", setEffect)

	l.addTemplate("max_mireds", "_attr_max_color_temp_kelvin", l.numberV("max_mireds"), func(v any) {
		l.AttrMinColorTempKelvin = l.miredsToKelvin(v, light.DefaultMinKelvin)
	}, func(any) { l.AttrMaxColorTempKelvin = nil }, true, true)
	l.addTemplate("min_mireds", "_attr_min_color_temp_kelvin", l.numberV("min_mireds"), func(v any) {
		l.AttrMaxColorTempKelvin = l.miredsToKelvin(v, light.DefaultMaxKelvin)
	}, func(any) { l.AttrMinColorTempKelvin = nil }, true, true)
	l.addTemplate("supports_transition", "_supports_transition_template",
		l.validator(func(v any) any { return l.boolean("supports_transition", v) }),
		l.updateSupportsTransition, func(any) {}, true, true)

	l.scripts = l.addScripts(conf, lightScripts...)
	modes := []string{light.ColorModeOnOff}
	for _, a := range []struct{ action, mode string }{{"set_temperature", light.ColorModeColorTemp},
		{"set_level", light.ColorModeBrightness}, {"set_hs", light.ColorModeHS}, {"set_rgb", light.ColorModeRGB},
		{"set_rgbw", light.ColorModeRGBW}, {"set_rgbww", light.ColorModeRGBWW}, {"set_xy", light.ColorModeXY}} {
		if l.hasScript(a.action) {
			modes = append(modes, a.mode)
		}
	}
	l.AttrSupportedColorModes, _ = light.FilterSupportedColorModes(modes)
	mode := light.ColorModeUnknown
	if len(l.AttrSupportedColorModes) == 1 {
		mode = l.AttrSupportedColorModes[0]
	}
	l.AttrColorMode = &mode
	var features int64
	if l.hasScript("set_effect") {
		features |= light.FeatureEffect
	}
	l.Attr.SupportedFeatures = &features
	return l
}

// validator adapts a tcv converter, which logs its own errors.
func (l *Light) validator(f func(any) any) schema.Validator {
	return func(v any) (any, error) { return f(v), nil }
}

func optBool(v any) *bool {
	b, ok := v.(bool)
	if !ok {
		return nil
	}
	return &b
}

func optInt(v any) *int64 {
	switch x := v.(type) {
	case int64:
		return &x
	case float64:
		i := int64(x)
		return &i
	}
	return nil
}

// truncate is int() of a colour channel.
// shortcut: HA keeps the template's float channels and truncates them
// in the state attributes only.
func truncate(f float64) int64 { return int64(f) }

// seq is the numbers of a list or tuple (nil when it is not one).
func seq(v any) []float64 {
	var items []any
	switch x := v.(type) {
	case *pyval.List:
		items = x.Items
	case pyval.Tuple:
		items = x
	default:
		return nil
	}
	out := make([]float64, len(items))
	for i, it := range items {
		f, err := schema.CoerceFloat(it)
		if err != nil {
			return nil
		}
		out[i] = f.(float64)
	}
	return out
}

// channels is the n numbers of a colour sequence, or nil.
func channels(v any, n int) []float64 {
	if s := seq(v); len(s) == n {
		return s
	}
	return nil
}

func optPair(v any) *[2]float64 {
	c := channels(v, 2)
	if c == nil {
		return nil
	}
	return &[2]float64{c[0], c[1]}
}

func optInts(v any, n int) []int64 {
	c := channels(v, n)
	if c == nil {
		return nil
	}
	out := make([]int64, n)
	for i, f := range c {
		out[i] = truncate(f)
	}
	return out
}

// isNumber is isinstance(v, (int, float)), bools included.
func isNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}

// stringToList is _string_to_list; ok is false on a ValueError.
func stringToList(s string) (*pyval.List, bool) {
	for _, ch := range "()[] " {
		s = strings.ReplaceAll(s, string(ch), "")
	}
	out := pyval.NewList()
	for part := range strings.SplitSeq(s, ",") {
		f, err := pyval.ParseFloat(part)
		if err != nil {
			return nil, false
		}
		out.Items = append(out.Items, f)
	}
	return out, true
}

// colorItems is the result of a colour template as a sequence, a string
// converted first.
func colorItems(res any) (any, []any) {
	if s, ok := res.(string); ok {
		if l, ok := stringToList(s); ok {
			res = l
		}
	}
	switch x := res.(type) {
	case *pyval.List:
		return res, x.Items
	case pyval.Tuple:
		return res, x
	}
	return res, nil
}

// twoColorList is two_color_list.
func (l *Light) twoColorList(option, one string, min1, max1 int, two string, min2, max2 int) func(any) any {
	rng := fmt.Sprintf("(%d-%d, %d-%d)", min1, max1, min2, max2)
	return func(res any) any {
		if res == nil {
			return nil
		}
		res, items := colorItems(res)
		if len(items) == 2 {
			a, ok1 := isNumber(items[0])
			b, ok2 := isNumber(items[1])
			if ok1 && ok2 {
				if a < float64(min1) || a > float64(max1) || b < float64(min2) || b > float64(max2) {
					l.logResultError(option, res, fmt.Sprintf("expected %s value between %d and %d and %s value between %d and %d: %s",
						one, min1, max1, two, min2, max2, rng))
					return nil
				}
				return pyval.NewList(items...)
			}
		}
		l.logResultError(option, res, "expected a list of numbers: "+rng)
		return nil
	}
}

// rgbColorList is rgb_color_list.
func (l *Light) rgbColorList(option string, n int) func(any) any {
	example := "[" + strings.Repeat("0-255, ", n-1) + "0-255]"
	msg := fmt.Sprintf("expected a list of %d numbers between 0 and 255: %s", n, example)
	return func(res any) any {
		if res == nil {
			return nil
		}
		res, items := colorItems(res)
		if len(items) == n && !slices.ContainsFunc(items, func(v any) bool {
			f, ok := isNumber(v)
			return !ok || f < 0 || f > 255
		}) {
			return pyval.NewList(items...)
		}
		l.logResultError(option, res, msg)
		return nil
	}
}

// validateTemperature is _validate_temperature: mireds in, Kelvin out.
func (l *Light) validateTemperature(res any) any {
	if res == nil {
		return nil
	}
	maxMireds, minMireds := 500, 153 // DEFAULT_MAX_MIREDS, DEFAULT_MIN_MIREDS
	if k := l.AttrMinColorTempKelvin; k != nil {
		maxMireds, _ = color.KelvinToMired(float64(*k))
	}
	if k := l.AttrMaxColorTempKelvin; k != nil {
		minMireds, _ = color.KelvinToMired(float64(*k))
	}
	if f, ok := isNumber(res); ok && float64(minMireds) <= f && f <= float64(maxMireds) {
		k, _ := color.MiredToKelvin(f)
		return int64(k)
	}
	l.logResultError("temperature", res, fmt.Sprintf("expected a number between %d and %d", minMireds, maxMireds))
	return nil
}

// miredsToKelvin is _update_max_mireds and _update_min_mireds.
// shortcut: inf and 0, which raise out of HA's callback, are treated
// like nan.
func (l *Light) miredsToKelvin(v any, def int64) *int64 {
	f, ok := v.(float64)
	if !ok {
		return &def
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || int64(f) == 0 {
		l.log.Error("Template must supply an integer temperature within the range for this light, or 'None'")
		return &def
	}
	k, _ := color.MiredToKelvin(float64(int64(f)))
	k64 := int64(k)
	return &k64
}

// effectList is tcv.list_of_strings(none_on_empty=True).
func (l *Light) effectList(res any) any {
	if res == nil {
		return nil
	}
	lst, ok := res.(*pyval.List)
	if !ok {
		l.logResultError("effect_list", res, "expected a list of strings")
		return nil
	}
	if len(lst.Items) == 0 {
		return nil
	}
	out := make([]string, len(lst.Items))
	for i, v := range lst.Items {
		out[i] = pyval.Str(v)
	}
	return out
}

// effectInList is tcv.item_in_list against the effect list, stringified.
func (l *Light) effectInList(res any) any {
	if res == nil {
		return nil
	}
	if len(l.AttrEffectList) == 0 {
		l.logResultError("_attr_effect", res, "effect_list is empty")
		return nil
	}
	s := pyval.Str(res)
	if !slices.Contains(l.AttrEffectList, s) {
		l.logResultError("_attr_effect", s, "expected one of "+strings.Join(l.AttrEffectList, ", "))
		return nil
	}
	return s
}

// updateSupportsTransition is _update_supports_transition.
func (l *Light) updateSupportsTransition(v any) {
	if v == nil {
		l.supportsTransition = false
		return
	}
	f := *l.Attr.SupportedFeatures &^ light.FeatureTransition
	l.supportsTransition = v == true
	if l.supportsTransition {
		f |= light.FeatureTransition
	}
	l.Attr.SupportedFeatures = &f
}

// pyInt is int(v) of a number.
func pyInt(v any) any {
	if f, ok := v.(float64); ok {
		return int64(f)
	}
	return v
}

// pyFloat is float(v) of a number.
func pyFloat(v any) any {
	if i, ok := v.(int64); ok {
		return float64(i)
	}
	return v
}

func items(v any) []any {
	switch x := v.(type) {
	case pyval.Tuple:
		return x
	case *pyval.List:
		return x.Items
	}
	return nil
}

// registeredScript is get_registered_script: the action and its run
// variables.
func (l *Light) registeredScript(params *pyval.Dict) (string, *pyval.Dict) {
	if params == nil {
		params = pyval.NewDict()
	}
	has := func(k string) bool { _, ok := params.GetStr(k); return ok }
	get := func(k string) any { v, _ := params.GetStr(k); return v }
	vars := pyval.NewDict()
	if has(light.AttrBrightness) {
		b := get(light.AttrBrightness)
		_ = vars.Set("brightness", b)
		f, _ := pyval.AsFloat(b)
		_ = vars.Set("brightness_pct", int64(math.RoundToEven(f/255*100)))
	}
	if has(light.AttrTransition) && l.supportsTransition {
		_ = vars.Set("transition", get(light.AttrTransition))
	}
	for _, c := range []struct{ attr, script string }{
		{light.AttrColorTempKelvin, "set_temperature"}, {light.AttrEffect, "set_effect"},
		{light.AttrHSColor, "set_hs"}, {light.AttrRGBWWColor, "set_rgbww"}, {light.AttrRGBWColor, "set_rgbw"},
		{light.AttrRGBColor, "set_rgb"}, {light.AttrXYColor, "set_xy"}, {light.AttrBrightness, "set_level"},
	} {
		if !has(c.attr) || !l.hasScript(c.script) {
			continue
		}
		if c.script == "set_effect" {
			effect, _ := params.GetStr(light.AttrEffect)
			var list []string
			l.Mutate(func() { list = slices.Clone(l.AttrEffectList) })
			// shortcut: HA asserts the effect list is set.
			if list != nil && !slices.Contains(list, pyval.Str(effect)) {
				l.log.Error(fmt.Sprintf("Received invalid effect: %s for entity %s. Expected one of: %s",
					pyval.Str(effect), l.EntityID(), pyval.Repr(strList(list))))
			}
		}
		v := get(c.attr)
		ch := items(v)
		set := func(kv ...any) {
			for i := 0; i < len(kv); i += 2 {
				_ = vars.Set(kv[i], kv[i+1])
			}
		}
		switch c.script {
		case "set_temperature":
			set(light.AttrColorTempKelvin, v)
			f, _ := pyval.AsFloat(v)
			m, _ := color.KelvinToMired(f)
			set("color_temp", int64(m))
		case "set_effect":
			set("effect", v)
		case "set_hs":
			set("hs", v, "h", pyInt(ch[0]), "s", pyInt(ch[1]))
		case "set_rgbww":
			set("rgbww", v, "rgb", pyval.Tuple{pyInt(ch[0]), pyInt(ch[1]), pyInt(ch[2])},
				"r", pyInt(ch[0]), "g", pyInt(ch[1]), "b", pyInt(ch[2]), "cw", pyInt(ch[3]), "ww", pyInt(ch[4]))
		case "set_rgbw":
			set("rgbw", v, "rgb", pyval.Tuple{pyInt(ch[0]), pyInt(ch[1]), pyInt(ch[2])},
				"r", pyInt(ch[0]), "g", pyInt(ch[1]), "b", pyInt(ch[2]), "w", pyInt(ch[3]))
		case "set_rgb":
			set("rgb", v, "r", pyInt(ch[0]), "g", pyInt(ch[1]), "b", pyInt(ch[2]))
		case "set_xy":
			set("xy", v, "x", pyFloat(ch[0]), "y", pyFloat(ch[1]))
		}
		return c.script, vars
	}
	return "turn_on", vars
}

func strList(l []string) *pyval.List {
	out := pyval.NewList()
	for _, s := range l {
		out.Items = append(out.Items, s)
	}
	return out
}

// TurnOn implements entity.TurnOner (async_turn_on).
func (l *Light) TurnOn(ctx context.Context, params *pyval.Dict) error {
	key, vars := l.registeredScript(params)
	if err := l.runScript(ctx, key, vars); err != nil {
		return err
	}
	var set bool
	l.Mutate(func() { set = l.setOptimistic(params) })
	if set {
		entity.WriteState(l)
	}
	return nil
}

// TurnOff implements entity.TurnOffer (async_turn_off).
func (l *Light) TurnOff(ctx context.Context, params *pyval.Dict) error {
	var vars *pyval.Dict
	if params != nil && l.supportsTransition {
		if t, ok := params.GetStr(light.AttrTransition); ok {
			vars = pyval.DictOf("transition", t)
		}
	}
	if err := l.runScript(ctx, "turn_off", vars); err != nil {
		return err
	}
	var assumed bool
	l.Mutate(func() { assumed = l.assumedState })
	if assumed {
		off := false
		entity.Apply(l, func() { l.AttrIsOn = &off })
	}
	return nil
}

// setOptimistic is set_optimistic_attributes.
func (l *Light) setOptimistic(params *pyval.Dict) bool {
	set := false
	on := true
	if l.assumedState {
		l.AttrIsOn, set = &on, true
	}
	if v, ok := params.GetStr(light.AttrBrightness); ok && l.updateAssumed("level", v) {
		set = true
	}
	for _, c := range []struct{ option, attr, mode string }{
		{"temperature", light.AttrColorTempKelvin, light.ColorModeColorTemp}, {"hs", light.AttrHSColor, light.ColorModeHS},
		{"rgb", light.AttrRGBColor, light.ColorModeRGB}, {"rgbw", light.AttrRGBWColor, light.ColorModeRGBW},
		{"rgbww", light.AttrRGBWWColor, light.ColorModeRGBWW}, {"xy", light.AttrXYColor, light.ColorModeXY},
	} {
		if v, ok := params.GetStr(c.attr); ok && l.updateAssumedColor(c.option, v, c.mode) {
			set = true
		}
	}
	if v, ok := params.GetStr(light.AttrEffect); ok && l.AttrEffectList != nil &&
		slices.Contains(l.AttrEffectList, pyval.Str(v)) && l.updateAssumed("effect", v) {
		set = true
	}
	if set && !l.assumedState {
		l.AttrIsOn = &on
	}
	return set
}

// updateAssumedColor is _update_assumed_color.
func (l *Light) updateAssumedColor(option string, v any, mode string) bool {
	if !l.updateAssumed(option, v) {
		return false
	}
	l.AttrColorMode = &mode
	for _, c := range lightColors {
		if c.option == option {
			continue
		}
		if set, ok := l.assumed[c.option]; ok {
			set(nil)
		}
	}
	return true
}

// lightExtraData is LightExtraStoredData.
type lightExtraData struct{ d *pyval.Dict }

// AsDict implements entity.ExtraStoredData.
func (x *lightExtraData) AsDict() *pyval.Dict { return x.d }

func arr[E float64 | int64](v []E) any {
	if v == nil {
		return nil
	}
	out := pyval.NewList()
	for _, x := range v {
		out.Items = append(out.Items, x)
	}
	return out
}

func optPtr[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (l *Light) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	slice := func(p any) any {
		switch a := p.(type) {
		case *[2]float64:
			if a != nil {
				return arr(a[:])
			}
		case *[3]int64:
			if a != nil {
				return arr(a[:])
			}
		case *[4]int64:
			if a != nil {
				return arr(a[:])
			}
		case *[5]int64:
			if a != nil {
				return arr(a[:])
			}
		}
		return nil
	}
	var effects, modes any
	if l.AttrEffectList != nil {
		effects = strList(l.AttrEffectList)
	}
	if len(l.AttrSupportedColorModes) > 0 {
		modes = strList(l.AttrSupportedColorModes)
	}
	return &lightExtraData{pyval.DictOf(
		"is_on", optPtr(l.AttrIsOn),
		"brightness", optPtr(l.AttrBrightness),
		"color_mode", optPtr(l.AttrColorMode),
		"color_temp_kelvin", optPtr(l.AttrColorTempKelvin),
		"effect_list", effects,
		"effect", optPtr(l.AttrEffect),
		"hs_color", slice(l.AttrHSColor),
		"max_color_temp_kelvin", optPtr(l.AttrMaxColorTempKelvin),
		"min_color_temp_kelvin", optPtr(l.AttrMinColorTempKelvin),
		"rgb_color", slice(l.AttrRGBColor),
		"rgbw_color", slice(l.AttrRGBWColor),
		"rgbww_color", slice(l.AttrRGBWWColor),
		"supported_color_modes", modes,
		"xy_color", slice(l.AttrXYColor),
	)}, nil
}

var lightExtraKeys = []string{"is_on", "brightness", "color_mode", "color_temp_kelvin", "effect_list", "effect",
	"hs_color", "max_color_temp_kelvin", "min_color_temp_kelvin", "rgb_color", "rgbw_color", "rgbww_color",
	"supported_color_modes", "xy_color"}

func validColorMode(v any) bool {
	s, ok := v.(string)
	_, known := light.ColorModeNames[s]
	return ok && known
}

func (l *Light) restoredSet() bool                      { return l.AttrIsOn != nil }
func (l *Light) restoreLastStateState(*core.State) bool { return true }

// extraFromDict is LightExtraStoredData.from_dict.
func (l *Light) extraFromDict(d *pyval.Dict) any {
	for _, k := range lightExtraKeys {
		if _, ok := d.GetStr(k); !ok {
			return nil
		}
	}
	if m, _ := d.GetStr("color_mode"); pyval.Truthy(m) && !validColorMode(m) {
		return nil
	}
	if m, _ := d.GetStr("supported_color_modes"); pyval.Truthy(m) {
		lst, ok := m.(*pyval.List)
		if !ok || slices.ContainsFunc(lst.Items, func(v any) bool { return !validColorMode(v) }) {
			return nil
		}
	}
	return &lightExtraData{d}
}

// restoreExtraData is restore_extra_data.
func (l *Light) restoreExtraData(extra any) {
	d := extra.(*lightExtraData).d
	get := func(k string) any { v, _ := d.GetStr(k); return v }
	l.AttrIsOn = optBool(get("is_on"))
	l.AttrBrightness = optInt(get("brightness"))
	l.AttrColorMode = nil
	if m := get("color_mode"); pyval.Truthy(m) {
		l.AttrColorMode = optStr(m)
	}
	l.AttrColorTempKelvin = optInt(get("color_temp_kelvin"))
	l.AttrEffectList = nil
	if lst, ok := get("effect_list").(*pyval.List); ok {
		l.AttrEffectList = []string{}
		for _, v := range lst.Items {
			l.AttrEffectList = append(l.AttrEffectList, pyval.Str(v))
		}
	}
	l.AttrEffect = optStr(get("effect"))
	l.colorSetters["hs"](get("hs_color"))
	l.AttrMaxColorTempKelvin = optInt(get("max_color_temp_kelvin"))
	l.AttrMinColorTempKelvin = optInt(get("min_color_temp_kelvin"))
	l.colorSetters["rgb"](get("rgb_color"))
	l.colorSetters["rgbw"](get("rgbw_color"))
	l.colorSetters["rgbww"](get("rgbww_color"))
	l.AttrSupportedColorModes = nil
	if m := get("supported_color_modes"); pyval.Truthy(m) {
		for _, v := range m.(*pyval.List).Items {
			l.AttrSupportedColorModes = append(l.AttrSupportedColorModes, v.(string))
		}
	}
	l.colorSetters["xy"](get("xy_color"))
}

// AddedToHass implements entity.AddedToHass.
func (l *Light) AddedToHass(context.Context) error {
	l.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (l *Light) EntityIDChanged(string) { l.entityIDChanged() }
