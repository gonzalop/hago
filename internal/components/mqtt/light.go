package mqtt

// This file is HA's components/mqtt/light/__init__.py and schema.py, with
// what the three light schemas share.

import (
	"context"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// lightSchemaField is MQTT_LIGHT_SCHEMA_SCHEMA.
func lightSchemaField() schema.Field {
	return f(def("schema", "basic"), schema.All(schema.Lower, schema.Msg(
		schema.Any(schema.Literal("basic"), schema.Literal("json"), schema.Literal("template")),
		"expected 'basic' or 'json' or 'template'")))
}

// lightBlocked is MQTT_LIGHT_ATTRIBUTES_BLOCKED.
var lightBlocked = []string{
	light.AttrEffectList, light.AttrMaxColorTempKelvin, light.AttrMinColorTempKelvin, light.AttrSupportedColorModes,
	light.AttrBrightness, light.AttrColorMode, light.AttrColorTempKelvin, light.AttrEffect, light.AttrHSColor,
	light.AttrRGBColor, light.AttrRGBWColor, light.AttrRGBWWColor, light.AttrXYColor,
}

// lightCommonFields are the fields the three schemas share after
// MQTT_RW_SCHEMA.
func lightCommonFields() []schema.Field {
	return []schema.Field{
		f(def("color_temp_kelvin", false), schema.Boolean),
		f(optional("effect_list"), schema.All(schema.EnsureList, schema.ListOf(str))),
		f(optional("max_mireds"), schema.PositiveInt),
		f(optional("min_mireds"), schema.PositiveInt),
		f(optional("max_kelvin"), schema.PositiveInt),
		f(optional("min_kelvin"), schema.PositiveInt),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
	}
}

// scaleField is a brightness_scale or white_scale field.
func scaleField(key string) schema.Field {
	return f(def(key, int64(255)), schema.All(schema.CoerceInt, schema.Range(schema.RangeOpts{Min: int64(1)})))
}

// light is the platform's PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA:
// the schema key picks the branch.
func (s *schemas) light() (yaml, discovery schema.Validator) {
	s.lightDiscovery = map[string]schema.Validator{}
	branches := map[string][2]schema.Validator{}
	for name, fn := range map[string]func() []schema.Field{
		"basic": s.lightBasicFields, "json": s.lightJSONFields, "template": s.lightTemplateFields,
	} {
		fields := append(append(fn(), entityCommonFields(s.env, s.log)...), lightSchemaField())
		y, d := platformSchemas(fields)
		branches[name] = [2]schema.Validator{y, d}
		s.lightDiscovery[name] = d
	}
	pre := schema.NewDict(schema.AllowExtra, lightSchemaField()).Validate
	route := func(i int) schema.Validator {
		return func(v any) (any, error) {
			out, err := branches[pyval.Str(must(v.(*pyval.Dict).GetStr("schema")))][i](v)
			if err != nil {
				return nil, err
			}
			return out, validModes(out.(*pyval.Dict))
		}
	}
	return schema.All(pre, route(0)), schema.All(pre, route(1))
}

func newLight(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	var pe interface {
		platformEntity
		base() *lightBase
	}
	name := pyval.Str(must(conf.GetStr("schema")))
	switch name {
	case "json":
		pe = &mqttLightJSON{}
	case "template":
		pe = &mqttLightTemplate{}
	default:
		pe = &mqttLight{}
	}
	b := pe.base()
	b.discovery = m.schemas.lightDiscovery[name]
	defaults := map[string]string{"basic": "MQTT LightEntity", "json": "MQTT JSON Light", "template": "MQTT Template Light"}
	b.init(pe, m, light.Domain, defaults[name], conf, entry, disc, lightBlocked)
	return pe
}

// lightBase is what the three light classes share.
type lightBase struct {
	light.Entity
	entity.Restore
	mqttEntity

	discovery schema.Validator
	ctKelvin  bool
}

func (l *lightBase) base() *lightBase { return l }

// discoverySchema is config_schema(): a discovery update is validated
// with the entity's own schema.
func (l *lightBase) discoverySchema() schema.Validator { return l.discovery }

// setupCommon is the start of the classes' _setup_from_config.
func (l *lightBase) setupCommon(conf *pyval.Dict) {
	l.ctKelvin = conf.BoolOr("color_temp_kelvin", false)
	l.AttrMinColorTempKelvin = new(int64(light.DefaultMinKelvin))
	if m := getInt(conf, "max_mireds", 0); m != 0 {
		k, _ := color.MiredToKelvin(float64(m))
		l.AttrMinColorTempKelvin = new(int64(k))
	} else if v, ok := conf.GetStr("min_kelvin"); ok {
		l.AttrMinColorTempKelvin = new(v.(int64))
	}
	l.AttrMaxColorTempKelvin = new(int64(light.DefaultMaxKelvin))
	if m := getInt(conf, "min_mireds", 0); m != 0 {
		k, _ := color.MiredToKelvin(float64(m))
		l.AttrMaxColorTempKelvin = new(int64(k))
	} else if v, ok := conf.GetStr("max_kelvin"); ok {
		l.AttrMaxColorTempKelvin = new(v.(int64))
	}
	l.AttrEffectList = nil
	if v, ok := conf.GetStr("effect_list"); ok {
		for _, it := range v.(*pyval.List).Items {
			l.AttrEffectList = append(l.AttrEffectList, pyval.Str(it))
		}
	}
}

// toDeviceTemp is the color_temp sent to the device: Kelvin, or mireds.
func toDeviceTemp(kelvin int64, ctKelvin bool) int64 {
	if ctKelvin {
		return kelvin
	}
	m, _ := color.KelvinToMired(float64(kelvin))
	return int64(m)
}

// fromDeviceTemp is the color_temp received from the device in Kelvin.
func (l *lightBase) fromDeviceTemp(v int64) (int64, error) {
	if l.ctKelvin {
		return v, nil
	}
	k, err := color.MiredToKelvin(float64(v))
	if err != nil {
		return 0, pyval.Errorf("ZeroDivisionError", "division by zero")
	}
	return int64(k), nil
}

// supports is _supports_color_mode.
func (l *lightBase) supports(mode string) bool {
	return slices.Contains(l.AttrSupportedColorModes, mode)
}

// writeIf runs fn under the attribute lock and writes the state when it
// returns true.
func (l *lightBase) writeIf(fn func() bool) {
	var ok bool
	l.Mutate(func() { ok = fn() })
	if ok {
		entity.WriteState(l.mqttEntity.pe)
	}
}

// Available implements entity.Entity.
func (l *lightBase) Available() bool { return l.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (l *lightBase) PrepareToAddToHass(context.Context) error {
	l.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (l *lightBase) AddedToHass(context.Context) error {
	l.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (l *lightBase) WillRemoveFromHass(context.Context) { l.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (l *lightBase) RemovedFromRegistry(ctx context.Context) { l.removedFromRegistry(ctx) }

// uniqueModes is probatio.Unique() for supported_color_modes.
func uniqueModes(v any) (any, error) {
	items := v.(*pyval.List).Items
	seen := map[string]bool{}
	var dups []string
	for _, it := range items {
		s := pyval.Str(it)
		if seen[s] && !slices.Contains(dups, s) {
			dups = append(dups, s)
		}
		seen[s] = true
	}
	if len(dups) > 0 {
		sort.Strings(dups)
		parts := make([]string, len(dups))
		for i, d := range dups {
			parts[i] = pyval.Repr(d)
		}
		return nil, schema.Errorf("contains duplicate items: [" + strings.Join(parts, ", ") + "]")
	}
	return v, nil
}

// raisedError is an exception other than probatio.Invalid raised while
// validating a config: it is not reported as an invalid config.
type raisedError struct{ error }

// validModes is valid_supported_color_modes on the supported_color_modes
// of a JSON light config. It raises probatio.Error, which escapes the
// schema; hago checks it after the schema.
//
// shortcut: a YAML item is reported as an invalid item; HA's platform
// setup raises.
func validModes(conf *pyval.Dict) error {
	v, ok := conf.GetStr("supported_color_modes")
	if !ok {
		return nil
	}
	var modes []string
	for _, it := range v.(*pyval.List).Items {
		modes = append(modes, pyval.Str(it))
	}
	if _, err := light.ValidSupportedColorModes(modes); err != nil {
		return &raisedError{err}
	}
	return nil
}

// pyInt is int(v) for the values a payload or JSON gives.
func pyInt(v any) (int64, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case float64:
		if math.IsNaN(x) {
			return 0, pyval.ValueError("cannot convert float NaN to integer")
		}
		if math.IsInf(x, 0) {
			return 0, pyval.Errorf("OverflowError", "cannot convert float infinity to integer")
		}
		return int64(x), nil
	case string, pyval.Bytes:
		s, isStr := x.(string)
		if !isStr {
			s = string(x.(pyval.Bytes))
		}
		if i, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
			return i, nil
		}
		return 0, pyval.ValueError("invalid literal for int() with base 10: %s", pyval.Repr(x))
	}
	return 0, pyval.TypeError("int() argument must be a string, a bytes-like object or a real number, not '%s'", pyval.TypeName(v))
}

// splitInts is tuple(int(val) for val in str(payload).split(",")).
func splitInts(p any) ([]int64, error) {
	var out []int64
	for s := range strings.SplitSeq(pyval.Str(pyPayload(p)), ",") {
		i, err := pyInt(s)
		if err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	return out, nil
}

// splitFloats is tuple(float(val) for val in str(payload).split(",", 2)).
func splitFloats(p any) ([]float64, error) {
	var out []float64
	for _, s := range strings.SplitN(pyval.Str(pyPayload(p)), ",", 3) {
		x, err := pyval.PyFloat(s)
		if err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, nil
}

// paramInts is an RGB(W)(W) service parameter.
func paramInts(params *pyval.Dict, key string) ([]int64, bool) {
	v, ok := params.GetStr(key)
	if !ok {
		return nil, false
	}
	items, _ := pyval.ToSlice(v)
	out := make([]int64, len(items))
	for i, it := range items {
		out[i], _ = pyInt(it)
	}
	return out, len(out) > 0
}

// paramFloats is an hs_color or xy_color service parameter.
func paramFloats(params *pyval.Dict, key string) ([]float64, bool) {
	v, ok := params.GetStr(key)
	if !ok {
		return nil, false
	}
	items, _ := pyval.ToSlice(v)
	out := make([]float64, len(items))
	for i, it := range items {
		out[i], _ = pyval.PyFloat(it)
	}
	return out, len(out) > 0
}

func paramInt(params *pyval.Dict, key string) (int64, bool) {
	v, ok := params.GetStr(key)
	if !ok {
		return 0, false
	}
	i, _ := pyInt(v)
	return i, true
}

// Restored attributes: a stored list is converted when it has the
// colour's length, else nil.

func restoredFloats2(v any) *[2]float64 {
	items, err := pyval.ToSlice(v)
	if err != nil || len(items) != 2 {
		return nil
	}
	var out [2]float64
	for i, it := range items {
		if out[i], err = pyval.PyFloat(it); err != nil {
			return nil
		}
	}
	return &out
}

func restoredInts(v any, n int) []int64 {
	items, err := pyval.ToSlice(v)
	if err != nil || len(items) != n {
		return nil
	}
	out := make([]int64, n)
	for i, it := range items {
		if out[i], err = pyInt(it); err != nil {
			return nil
		}
	}
	return out
}

func rgb3(c []int64) *[3]int64 {
	if len(c) != 3 {
		return nil
	}
	return &[3]int64{c[0], c[1], c[2]}
}

func rgb4(c []int64) *[4]int64 {
	if len(c) != 4 {
		return nil
	}
	return &[4]int64{c[0], c[1], c[2], c[3]}
}

func rgb5(c []int64) *[5]int64 {
	if len(c) != 5 {
		return nil
	}
	return &[5]int64{c[0], c[1], c[2], c[3], c[4]}
}

func pair2(c []float64) *[2]float64 {
	if len(c) != 2 {
		return nil
	}
	return &[2]float64{c[0], c[1]}
}

func restoredInt(v any) *int64 {
	i, err := pyInt(v)
	if err != nil || v == nil {
		return nil
	}
	return &i
}

func restoredStr(v any) *string {
	if v == nil {
		return nil
	}
	s := pyval.Str(v)
	return &s
}

func joinInts(c []int64) string {
	parts := make([]string, len(c))
	for i, x := range c {
		parts[i] = strconv.FormatInt(x, 10)
	}
	return strings.Join(parts, ",")
}

// lightTrack snapshots the light attributes a subscription tracks.
type lightStateKey struct {
	hasIsOn, isOn bool
	hasBright     bool
	bright        int64
	hasColorMode  bool
	colorMode     string
	hasColorTemp  bool
	colorTemp     int64
	hasEffect     bool
	effect        string
	hasHS         bool
	hs            [2]float64
	hasRGB        bool
	rgb           [3]int64
	hasRGBW       bool
	rgbw          [4]int64
	hasRGBWW      bool
	rgbww         [5]int64
	hasXY         bool
	xy            [2]float64
}

func (l *lightBase) lightTrack() any {
	var k lightStateKey
	if l.AttrIsOn != nil {
		k.hasIsOn, k.isOn = true, *l.AttrIsOn
	}
	if l.AttrBrightness != nil {
		k.hasBright, k.bright = true, *l.AttrBrightness
	}
	if l.AttrColorMode != nil {
		k.hasColorMode, k.colorMode = true, *l.AttrColorMode
	}
	if l.AttrColorTempKelvin != nil {
		k.hasColorTemp, k.colorTemp = true, *l.AttrColorTempKelvin
	}
	if l.AttrEffect != nil {
		k.hasEffect, k.effect = true, *l.AttrEffect
	}
	if l.AttrHSColor != nil {
		k.hasHS, k.hs = true, *l.AttrHSColor
	}
	if l.AttrRGBColor != nil {
		k.hasRGB, k.rgb = true, *l.AttrRGBColor
	}
	if l.AttrRGBWColor != nil {
		k.hasRGBW, k.rgbw = true, *l.AttrRGBWColor
	}
	if l.AttrRGBWWColor != nil {
		k.hasRGBWW, k.rgbww = true, *l.AttrRGBWWColor
	}
	if l.AttrXYColor != nil {
		k.hasXY, k.xy = true, *l.AttrXYColor
	}
	return k
}
