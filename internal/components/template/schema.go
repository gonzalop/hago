package templatecomp

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
	"github.com/gonzalop/hago/internal/template"
)

// Platforms is PLATFORMS: the entity domains a section can hold, in the
// order their entities are set up.
var Platforms = []string{"alarm_control_panel", "binary_sensor", "button", "climate", "cover", "device_tracker", "event",
	"fan", "image", "light", "lock", "media_player", "number", "select", "sensor", "switch", "update", "vacuum",
	"water_heater", "weather"}

// supported are the platforms hago implements.
var supported = map[string]bool{"binary_sensor": true, "button": true, "cover": true, "light": true, "number": true, "select": true, "sensor": true, "switch": true}

// defaultNames is DEFAULT_NAMES.
var defaultNames = func() map[string]string {
	m := map[string]string{}
	for _, p := range Platforms {
		words := strings.Split(p, "_")
		for i, w := range words {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
		m[p] = "Template " + strings.Join(words, " ")
	}
	return m
}()

// Template is a template config value (helpers.template.Template). It
// counts its renders atomically for HA's log messages.
type Template struct {
	Src     string
	renders atomic.Int64
}

// static is Template.is_static.
func (t *Template) static() bool { return !template.IsTemplateString(t.Src) }

// String is Template.__repr__.
func (t *Template) String() string {
	return fmt.Sprintf("Template<template=(%s) renders=%d>", t.Src, t.renders.Load())
}

// rendered counts an async_render_to_info, which renders twice unless
// static.
func (t *Template) renderedToInfo() {
	if t.static() {
		t.renders.Add(1)
		return
	}
	t.renders.Add(2)
}

// templateV is cv.template.
func templateV(env *template.Env) schema.Validator {
	return func(v any) (any, error) {
		switch v.(type) {
		case nil:
			return nil, schema.Errorf("template value is None")
		case *pyval.List, *pyval.Dict, *Template:
			return nil, schema.Errorf("template value should be a string")
		}
		t := &Template{Src: pyval.Str(v)}
		if !t.static() {
			if _, err := env.Compile(t.Src); err != nil {
				return nil, schema.Errorf("invalid template (" + template.AsError(err).Error() + ")")
			}
		}
		return t, nil
	}
}

// templateComplex is cv.template_complex.
func templateComplex(env *template.Env) schema.Validator {
	tv := templateV(env)
	var walk schema.Validator
	walk = func(v any) (any, error) {
		switch x := v.(type) {
		case *pyval.List:
			out := pyval.NewList()
			for i, item := range x.Items {
				nv, err := walk(item)
				if err != nil {
					return nil, schema.Prepend(err, int64(i))
				}
				out.Items = append(out.Items, nv)
			}
			return out, nil
		case *pyval.Dict:
			out := pyval.NewDict()
			for i := range x.Len() {
				k, item := x.At(i)
				nk, err := walk(k)
				if err != nil {
					return nil, err
				}
				nv, err := walk(item)
				if err != nil {
					return nil, schema.Prepend(err, k)
				}
				if err := out.Set(nk, nv); err != nil {
					return nil, schema.Errorf(err.Error())
				}
			}
			return out, nil
		case string:
			return tv(x)
		}
		return v, nil
	}
	return walk
}

// scriptVariables is a validated SCRIPT_VARIABLES_SCHEMA value
// (ScriptVariables).
type scriptVariables struct{ vars *pyval.Dict }

// scriptVariablesV is cv.SCRIPT_VARIABLES_SCHEMA.
func scriptVariablesV(env *template.Env) schema.Validator {
	return schema.All(schema.StrKeyed(templateComplex(env)), func(v any) (any, error) {
		return &scriptVariables{v.(*pyval.Dict)}, nil
	})
}

func (s *scriptVariables) cloneWithout(drop *pyval.Dict) *scriptVariables {
	if drop == nil || drop.Len() == 0 {
		return s
	}
	out := pyval.NewDict()
	for i := range s.vars.Len() {
		k, v := s.vars.At(i)
		if ks, ok := k.(string); ok {
			if _, found := drop.GetStr(ks); found {
				continue
			}
		}
		_ = out.Set(k, v)
	}
	return &scriptVariables{out}
}

func renderComplexStrict(env *template.Env, v any, vars map[string]any, limited bool) (any, error) {
	switch x := v.(type) {
	case *pyval.List:
		out := pyval.NewList()
		for _, item := range x.Items {
			nv, err := renderComplexStrict(env, item, vars, limited)
			if err != nil {
				return nil, err
			}
			out.Items = append(out.Items, nv)
		}
		return out, nil
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, item := x.At(i)
			nk, err := renderComplexStrict(env, k, vars, limited)
			if err != nil {
				return nil, err
			}
			nv, err := renderComplexStrict(env, item, vars, limited)
			if err != nil {
				return nil, err
			}
			if err := out.Set(nk, nv); err != nil {
				return nil, err
			}
		}
		return out, nil
	case *Template:
		x.renders.Add(1)
		res, _, err := env.RenderHA(x.Src, vars, template.RenderOptions{ParseResult: true, Limited: limited})
		if err != nil {
			return nil, err
		}
		return res, nil
	}
	return v, nil
}

// render renders s with run variables winning, returning a new dict.
func (s *scriptVariables) render(env *template.Env, run map[string]any, limited bool) (map[string]any, error) {
	out := make(map[string]any, len(run)+s.vars.Len())
	maps.Copy(out, run)
	for i := range s.vars.Len() {
		k, x := s.vars.At(i)
		key := k.(string)
		if _, ok := out[key]; ok {
			continue
		}
		nv, err := renderComplexStrict(env, x, out, limited)
		if err != nil {
			return nil, err
		}
		out[key] = nv
	}
	return out, nil
}

// simpleRender is ScriptVariables.async_simple_render: returns only the
// rendered variables defined in s, each seeing run plus earlier variables.
func (s *scriptVariables) simpleRender(env *template.Env, run map[string]any) (map[string]any, error) {
	vars := make(map[string]any, len(run)+s.vars.Len())
	maps.Copy(vars, run)
	out := make(map[string]any, s.vars.Len())
	for i := range s.vars.Len() {
		k, x := s.vars.At(i)
		key := k.(string)
		nv, err := renderComplexStrict(env, x, vars, false)
		if err != nil {
			return nil, err
		}
		out[key] = nv
		vars[key] = nv
	}
	return out, nil
}

// whitespace is cv.whitespace.
func whitespace(v any) (any, error) {
	if s, ok := v.(string); ok && strings.TrimSpace(s) == "" && strings.TrimFunc(s, isPySpace) == "" {
		return s, nil
	}
	return nil, schema.Errorf("contains non-whitespace: " + pyval.Str(v))
}

func isPySpace(r rune) bool { return strings.ContainsRune(" \t\n\r\v\f\x1c\x1d\x1e\x1f\x85 ", r) }

// positiveTimePeriod is cv.positive_time_period.
var positiveTimePeriod = schema.All(schema.TimePeriod, func(v any) (any, error) {
	if v.(pyval.TimeDelta).Duration() < 0 {
		return nil, schema.Errorf("Time period should be positive")
	}
	return v, nil
})

// entityDomain is cv.entity_domain for one domain.
func entityDomain(domain string) schema.Validator {
	return func(v any) (any, error) {
		id := v.(string)
		if d, _, _ := strings.Cut(id, "."); d != domain {
			return nil, schema.Errorf(fmt.Sprintf("Entity ID '%s' does not belong to domain '%s'", id, domain))
		}
		return id, nil
	}
}

// stringKeyed is {cv.string: value}.
func stringKeyed(value schema.Validator) schema.Validator {
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected a dictionary")
		}
		out := pyval.NewDict()
		var errs []*schema.Invalid
		for i := range d.Len() {
			k, x := d.At(i)
			sk, err := schema.String(k)
			if err != nil {
				errs = append(errs, schema.Prepend(err, k).Leaves()...)
				continue
			}
			nx, err := value(x)
			if err != nil {
				errs = append(errs, schema.Prepend(err, k).Leaves()...)
				continue
			}
			_ = out.Set(sk, nx)
		}
		if errs != nil {
			return nil, schema.Multiple(errs)
		}
		return out, nil
	}
}

// validateAttributes is validate_attributes; blocked are the
// BlockedTemplateAttributes.
func validateAttributes(breadcrumb string, blocked []string) schema.Validator {
	return func(v any) (any, error) {
		d := v.(*pyval.Dict)
		out := pyval.NewDict()
		for i := range d.Len() {
			k, x := d.At(i)
			sk, err := schema.String(k)
			if err != nil {
				return nil, err
			}
			_ = out.Set(sk, x)
		}
		var found []string
		for i := range out.Len() {
			k, _ := out.At(i)
			if slices.Contains(blocked, k.(string)) {
				found = append(found, k.(string))
			}
		}
		if len(found) > 0 {
			return nil, schema.Errorf("Unsupported attribute(s) found for " + breadcrumb + ": " + strings.Join(found, ", "))
		}
		return out, nil
	}
}

// anyValue accepts any value: platforms hago validates no further.
// shortcut: platforms hago lacks are not validated.
func anyValue(v any) (any, error) { return v, nil }

// schemas are the template integration's validators, bound to the
// environment cv.template compiles with.
type schemas struct {
	section schema.Validator
	// entry are the <PLATFORM>_CONFIG_ENTRY_SCHEMAs.
	entry map[string]schema.Validator
}

func newSchemas(env *template.Env) *schemas {
	f, opt, req := schema.F, schema.Optional, schema.Required
	tpl := templateV(env)
	cvv := cv.New(env)
	act := cvv.Script // cv.SCRIPT_SCHEMA
	common := func(domain string, blocked []string) []schema.Field {
		def := defaultNames[domain]
		return []schema.Field{
			f(opt("availability"), tpl),
			f(opt("default_entity_id"), schema.All(entity.ID, entityDomain(domain))),
			f(opt("icon"), tpl),
			f(schema.Default("name", def), tpl),
			f(opt("picture"), tpl),
			f(opt("unique_id"), schema.String),
			f(opt("variables"), scriptVariablesV(env)),
			f(opt("conditions"), cvv.Conditions),
			f(opt("attributes"), schema.Any(schema.All(stringKeyed(tpl), validateAttributes(def, blocked)), tpl)),
		}
	}
	// TEMPLATE_ENTITY_COMMON_CONFIG_ENTRY_SCHEMA.
	entryCommon := []schema.Field{
		f(req("name"), tpl),
		f(opt("device_id"), deviceID),
		f(opt("availability"), tpl),
	}
	optimistic := []schema.Field{f(opt("optimistic"), schema.Boolean)}
	dict := func(groups ...[]schema.Field) schema.Validator {
		return schema.NewDict(schema.PreventExtra, slices.Concat(groups...)...).Validate
	}
	delay := schema.Any(positiveTimePeriod, tpl)
	// The <PLATFORM>_COMMON_SCHEMAs.
	sensorCommon := []schema.Field{
		f(req("state"), tpl),
		f(opt("device_class"), sensor.DeviceClassesSchema),
		f(opt("state_class"), sensor.StateClassesSchema),
		f(opt("unit_of_measurement"), schema.String),
	}
	binaryCommon := []schema.Field{
		f(opt("auto_off"), delay),
		f(opt("delay_off"), delay),
		f(opt("delay_on"), delay),
		f(opt("device_class"), binarysensor.DeviceClassesSchema),
		f(req("state"), tpl),
		f(opt("unit_of_measurement"), schema.String),
	}
	switchCommon := []schema.Field{
		f(opt("state"), tpl),
		f(opt("turn_off"), act),
		f(opt("turn_on"), act),
	}
	numberCommon := []schema.Field{
		f(opt("device_class"), number.DeviceClassesSchema),
		f(schema.Default("max", number.DefaultMaxValue), tpl),
		f(schema.Default("min", number.DefaultMinValue), tpl),
		f(req("set_value"), act),
		f(opt("state"), tpl),
		f(schema.Default("step", number.DefaultStep), tpl),
		f(opt("unit_of_measurement"), schema.String),
	}
	selectCommon := []schema.Field{
		f(req("options"), tpl),
		f(opt("select_option"), act),
		f(opt("state"), tpl),
	}
	lightCommon := []schema.Field{f(req("turn_off"), act), f(req("turn_on"), act)}
	for _, k := range []string{"set_effect", "set_hs", "set_level", "set_rgb", "set_rgbw", "set_rgbww", "set_temperature", "set_xy"} {
		lightCommon = append(lightCommon, f(opt(k), act))
	}
	// shortcut: temperature_kelvin is accepted in schemas (config flow)
	// but template.Light only evaluates temperature (mireds) at runtime.
	for _, k := range []string{"effect_list", "effect", "hs", "level", "max_mireds", "min_mireds", "rgb", "rgbw", "rgbww",
		"state", "supports_transition", "temperature", "temperature_kelvin", "xy"} {
		lightCommon = append(lightCommon, f(opt(k), tpl))
	}
	lightGroup := inclusiveGroup("effect", "effect", "effect_list", "set_effect")
	coverCommon := []schema.Field{
		f(schema.Inclusive("close_cover", "open_or_close"), act),
		f(schema.Inclusive("open_cover", "open_or_close"), act),
		f(opt("device_class"), cover.DeviceClassesSchema),
		f(opt("position"), tpl),
		f(opt("state"), tpl),
		f(opt("tilt"), tpl),
		f(opt("set_cover_position"), act),
		f(opt("stop_cover"), act),
		f(opt("set_cover_tilt_position"), act),
	}
	coverOne := schema.AtLeastOneKey("open_cover", "set_cover_position")
	platform := map[string]schema.Validator{
		"sensor":        schema.All(dict([]schema.Field{f(opt("last_reset"), tpl)}, sensorCommon, common("sensor", nil)), validateLastReset),
		"binary_sensor": dict(binaryCommon, common("binary_sensor", nil)),
		"switch":        dict(switchCommon, optimistic, common("switch", []string{"device_class"})),
		"button": dict([]schema.Field{
			f(req("press"), act),
			f(opt("device_class"), button.DeviceClassesSchema),
		}, common("button", []string{"device_class"})),
		"number": dict(numberCommon, optimistic, common("number", numberBlocked)),
		"select": dict(selectCommon, optimistic, common("select", []string{"options"})),
		"light":  schema.All(dict(lightCommon, optimistic, common("light", lightBlocked)), lightGroup),
		"cover": schema.All(dict([]schema.Field{
			f(opt("supported_speeds"), schema.All(schema.EnsureList, schema.ListOf(schema.String))),
			f(opt("tilt_optimistic"), schema.Boolean),
		}, coverCommon, optimistic, common("cover", coverBlocked)), coverOne),
	}
	entry := map[string]schema.Validator{
		"sensor":        dict(sensorCommon, entryCommon),
		"binary_sensor": dict(binaryCommon, entryCommon),
		"switch":        dict(switchCommon, entryCommon),
		"button": dict([]schema.Field{
			f(opt("press"), act),
			f(opt("device_class"), button.DeviceClassesSchema),
		}, entryCommon),
		"number": dict(numberCommon, entryCommon),
		"select": dict(selectCommon, entryCommon),
		"light":  schema.All(dict(lightCommon, entryCommon), lightGroup),
		"cover":  schema.All(dict(coverCommon, entryCommon), coverOne),
	}
	sectionFields := []schema.Field{
		f(opt("actions"), act),
		f(opt("conditions"), cvv.Conditions),
		f(opt("triggers"), cvv.Trigger),
		f(opt("trigger_variables"), scriptVariablesV(env)),
		f(opt("unique_id"), schema.String),
		f(opt("variables"), scriptVariablesV(env)),
	}
	for _, p := range Platforms {
		v := anyValue // shortcut: platforms hago lacks are not validated
		if s, ok := platform[p]; ok {
			v = schema.All(schema.EnsureList, schema.ListOf(s))
		}
		sectionFields = append(sectionFields, f(opt(p), v))
	}
	return &schemas{entry: entry, section: schema.All(backwardCompat, schema.NewDict(schema.PreventExtra, sectionFields...).Validate,
		noTriggerOrActionFor("button"), autoOffHasTrigger, conditionsHaveTrigger, triggerVariablesHaveTrigger)}
}

// deviceID is selector.DeviceSelector() as a validator: a device id.
var deviceID = selector.Must("device", nil).Validate

// inclusiveGroup is tcv.inclusive_group.
// shortcut: several missing options are listed sorted; HA uses set order.
func inclusiveGroup(name, optional string, required ...string) schema.Validator {
	return func(v any) (any, error) {
		d := v.(*pyval.Dict)
		var common, missing []string
		for _, k := range append([]string{optional}, required...) {
			if _, ok := d.GetStr(k); ok {
				common = append(common, k)
			} else if k != optional {
				missing = append(missing, k)
			}
		}
		if len(common) == 0 || len(missing) == 0 {
			return v, nil
		}
		slices.Sort(missing)
		return nil, schema.Errorf(fmt.Sprintf("Some required option(s) are missing from inclusive group '%s', expected missing options: %s.",
			name, strings.Join(missing, ", ")))
	}
}

// validateLastReset is validate_last_reset.
func validateLastReset(v any) (any, error) {
	d := v.(*pyval.Dict)
	lr, _ := d.GetStr("last_reset")
	sc, _ := d.GetStr("state_class")
	if lr != nil && sc != "total" {
		return nil, schema.Errorf("last_reset is only valid for template sensors with state_class 'total'")
	}
	return v, nil
}

// backwardCompat is _backward_compat_schema: cv.renamed for trigger,
// action and condition. Like cv.renamed it changes the dict in place.
func backwardCompat(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return v, nil
	}
	for _, r := range [][2]string{{"trigger", "triggers"}, {"action", "actions"}, {"condition", "conditions"}} {
		old, ok := d.GetStr(r[0])
		if !ok {
			continue
		}
		if _, ok := d.GetStr(r[1]); ok {
			return nil, schema.Errorf(fmt.Sprintf("Cannot specify both '%s' and '%s'. Please use '%s' only.", r[0], r[1], r[1]))
		}
		d.Delete(r[0])
		_ = d.Set(r[1], old)
	}
	return v, nil
}

// identifier is entity_config_identifier.
func identifier(platform string, conf *pyval.Dict) string {
	def := defaultNames[platform]
	if n, _ := conf.GetStr("name"); n != nil {
		if t, ok := n.(*Template); ok && t.Src != def {
			return "name: " + t.Src
		}
	}
	if id, _ := conf.GetStr("default_entity_id"); pyval.Truthy(id) {
		return "default_entity_id: " + pyval.Str(id)
	}
	if id, _ := conf.GetStr("unique_id"); pyval.Truthy(id) {
		return "unique_id: " + pyval.Str(id)
	}
	return "name: " + def
}

// requiresTrigger is _identify_entity_config_requires_trigger.
func requiresTrigger(platform, option string, conf *pyval.Dict) error {
	if _, ok := conf.GetStr(option); !ok {
		return nil
	}
	return schema.Errorf(fmt.Sprintf("The %s option for template %s: %s requires a trigger, remove the %s option or rewrite configuration to use a trigger",
		option, strings.ReplaceAll(platform, "_", " "), identifier(platform, conf), option))
}

func entityConfigs(d *pyval.Dict, platform string) []*pyval.Dict {
	v, _ := d.GetStr(platform)
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]*pyval.Dict, 0, len(l.Items))
	for _, x := range l.Items {
		if c, ok := x.(*pyval.Dict); ok {
			out = append(out, c)
		}
	}
	return out
}

// autoOffHasTrigger is validate_binary_sensor_auto_off_has_trigger.
func autoOffHasTrigger(v any) (any, error) {
	d := v.(*pyval.Dict)
	if _, ok := d.GetStr("triggers"); !ok {
		for _, c := range entityConfigs(d, "binary_sensor") {
			if err := requiresTrigger("binary_sensor", "auto_off", c); err != nil {
				return nil, err
			}
		}
	}
	return v, nil
}

// conditionsHaveTrigger is
// validate_entity_config_with_conditions_has_trigger.
func conditionsHaveTrigger(v any) (any, error) {
	d := v.(*pyval.Dict)
	if _, ok := d.GetStr("triggers"); !ok {
		for _, p := range Platforms {
			for _, c := range entityConfigs(d, p) {
				if err := requiresTrigger(p, "conditions", c); err != nil {
					return nil, err
				}
			}
		}
	}
	return v, nil
}

// triggerVariablesHaveTrigger is validate_trigger_variables_has_trigger.
func triggerVariablesHaveTrigger(v any) (any, error) {
	d := v.(*pyval.Dict)
	_, tv := d.GetStr("trigger_variables")
	_, tr := d.GetStr("triggers")
	if tv && !tr {
		return nil, schema.Errorf("The trigger_variables option requires a trigger, remove the trigger_variables option or rewrite configuration to use a trigger")
	}
	return v, nil
}

// noTriggerOrActionFor is ensure_domains_do_not_have_trigger_or_action.
func noTriggerOrActionFor(domains ...string) schema.Validator {
	return func(v any) (any, error) {
		d := v.(*pyval.Dict)
		for _, dom := range domains {
			if _, ok := d.GetStr(dom); !ok {
				continue
			}
			var found []string
			for _, k := range []string{"triggers", "trigger_variables", "actions"} {
				if _, ok := d.GetStr(k); ok {
					found = append(found, k)
				}
			}
			if len(found) > 0 {
				return nil, schema.Errorf(fmt.Sprintf("Unsupported option(s) found for domain %s, please remove (%s) from your configuration", dom, strings.Join(found, ", ")))
			}
		}
		return v, nil
	}
}
