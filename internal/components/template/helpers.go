package templatecomp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/number"
	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	er "github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/wsapi"
)

// helperTypes are the TEMPLATE_TYPES hago has.
//
// shortcut: HA's menu also offers alarm_control_panel, climate,
// device_tracker, event, fan, image, lock, media_player, update, vacuum,
// water_heater and weather templates.
var helperTypes = []string{binarysensor.Domain, button.Domain, cover.Domain, light.Domain, number.Domain,
	selectcomp.Domain, sensor.Domain, switchcomp.Domain}

// configDeviceClass are _CONFIG_DEVICE_CLASS_DOMAINS: a device class is
// only chosen when the entity is created.
var configDeviceClass = map[string]bool{button.Domain: true, cover.Domain: true}

// Option keys of a template entry.
const (
	confTemplateType      = "template_type"
	confAdditionalOptions = "additional_options"
)

// Helpers are the template helpers: the template config entries, their
// flows and template/start_preview.
type Helpers struct {
	m       *entity.Manager
	ce      *configentries.Manager
	ws      *wsapi.API
	env     *template.Env
	schemas *schemas
	preview sync.Once
	config  map[string]*form.Schema
	options map[string]*form.Schema
}

// SetupHelpers registers the template integration's config entries (its
// async_setup_entry and config flow). setup sets the integration up when
// a flow creates an entry before it is (HA sets it up to start the flow).
func SetupHelpers(m *entity.Manager, ce *configentries.Manager, ws *wsapi.API, env *template.Env, setup func() error) *Helpers {
	h := &Helpers{m: m, ce: ce, ws: ws, env: env, schemas: newSchemas(env),
		config: map[string]*form.Schema{}, options: map[string]*form.Schema{}}
	for _, t := range helperTypes {
		h.config[t], h.options[t] = generateSchema(t, true), generateSchema(t, false)
	}
	sf := &configentries.SchemaFlow{Class: "TemplateConfigFlowHandler", Version: 2, Config: h.configFlow(),
		Options: h.optionsFlow(), OptionsReload: true, Title: func(o *pyval.Dict) string {
			n, _ := o.GetStr("name")
			s, _ := n.(string)
			return s
		},
		SetupPreview: func() { h.preview.Do(h.registerPreview) },
		ConfigFinished: func(*pyval.Dict) {
			if err := setup(); err != nil {
				m.Hass().Log.Error("Error setting up the template integration", "error", err)
			}
		},
	}
	platforms := map[string]configentries.PlatformSetup{}
	for _, t := range helperTypes {
		platforms[t] = h.setupPlatform
	}
	ce.Register(&configentries.Integration{Domain: Domain, Flow: sf.Flow(), Platforms: platforms,
		Setup: h.setupEntry,
		Unload: func(ctx context.Context, e *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, e, []string{templateType(e.Options())})
			return nil
		},
		Migrate: h.migrateEntry,
	})
	return h
}

func templateType(o *pyval.Dict) string {
	t, _ := o.GetStr(confTemplateType)
	s, _ := t.(string)
	return s
}

func sel(typ string, kv ...any) form.Value {
	var c *pyval.Dict
	if len(kv) > 0 {
		c = pyval.DictOf(kv...)
	}
	return form.Sel(typ, c)
}

// generateSchema is generate_schema for the config (config) or options
// flow.
func generateSchema(domain string, config bool) *form.Schema {
	f, opt, req := form.F, schema.Optional, schema.Required
	tpl, action := sel("template"), sel("action")
	deviceClass := func() form.Value { return sel("device_class", "domain", domain) }
	var fields, additional []form.Field
	if config {
		fields = append(fields, f(req("name"), sel("text")))
	}
	switch domain {
	case binarysensor.Domain:
		fields = append(fields, f(req("state"), tpl), f(opt("device_class"), deviceClass()))
		additional = []form.Field{
			f(opt("delay_on"), sel("duration", "allow_negative", false)),
			f(opt("delay_off"), sel("duration", "allow_negative", false)),
		}
	case button.Domain:
		fields = append(fields, f(opt("press"), action))
	case cover.Domain:
		fields = append(fields,
			f(opt("state"), tpl),
			f(schema.Inclusive("open_cover", "open_or_close"), action),
			f(schema.Inclusive("close_cover", "open_or_close"), action),
			f(opt("stop_cover"), action),
			f(opt("position"), tpl),
			f(opt("set_cover_position"), action))
	case light.Domain:
		// shortcut: HA's options flow also shows a read-only deprecated
		// temperature field for existing helpers and checks _REQUIRED_OPTIONS.
		fields = append(fields,
			f(opt("state"), tpl),
			f(req("turn_on"), action),
			f(req("turn_off"), action),
			f(opt("level"), tpl),
			f(opt("set_level"), action),
			f(opt("hs"), tpl),
			f(opt("set_hs"), action),
			f(opt("temperature_kelvin"), tpl),
			f(opt("set_temperature"), action))
	case number.Domain:
		box := func() form.Value { return sel("number", "mode", "box") }
		fields = append(fields,
			f(opt("device_class"), deviceClass()),
			f(opt("state"), tpl),
			f(schema.RequiredDefault("min", number.DefaultMinValue), box()),
			f(schema.RequiredDefault("max", number.DefaultMaxValue), box()),
			f(schema.RequiredDefault("step", number.DefaultStep), box()),
			f(opt("unit_of_measurement"), sel("unit_of_measurement", "context",
				pyval.DictOf("filter_device_class", "device_class"))),
			f(req("set_value"), action))
	case selectcomp.Domain:
		fields = append(fields, f(opt("state"), tpl), f(req("options"), tpl), f(opt("select_option"), action))
	case sensor.Domain:
		fields = append(fields,
			f(req("state"), tpl),
			f(opt("device_class"), deviceClass()),
			f(opt("state_class"), sel("state_class")),
			f(opt("unit_of_measurement"), sel("unit_of_measurement", "context",
				pyval.DictOf("filter_device_class", "device_class", "filter_state_class", "state_class"))))
	case switchcomp.Domain:
		fields = append(fields, f(opt("value_template"), tpl), f(opt("turn_on"), action), f(opt("turn_off"), action))
	}
	if config && configDeviceClass[domain] {
		fields = append(fields, f(opt("device_class"), deviceClass()))
	}
	fields = append(fields,
		f(opt("device_id"), sel("device")),
		f(opt(confAdditionalOptions), form.Section(form.New(append([]form.Field{f(opt("availability"), tpl)}, additional...)...), true)))
	return form.New(fields...)
}

// validateUserInput is validate_user_input: the sensor's unit and state
// class checks (a schema error the flow does not catch, as in HA), and
// the template type added.
func validateUserInput(typ string) func(*configentries.SchemaCommon, *pyval.Dict) (*pyval.Dict, error) {
	return func(_ *configentries.SchemaCommon, in *pyval.Dict) (*pyval.Dict, error) {
		if typ == sensor.Domain {
			if err := validateUnit(in); err != nil {
				return nil, err
			}
			if err := validateStateClass(in); err != nil {
				return nil, err
			}
		}
		out := pyval.DictOf(confTemplateType, typ)
		for i := range in.Len() {
			k, v := in.At(i)
			_ = out.Set(k, v)
		}
		return out, nil
	}
}

func optString(d *pyval.Dict, key string) (string, bool) {
	v, _ := d.GetStr(key)
	s, ok := v.(string)
	return s, ok && s != ""
}

// casefoldSorted is sorted(sorted(xs), key=str.casefold), for ASCII.
func casefoldSorted(xs []string) []string {
	slices.Sort(xs)
	sort.SliceStable(xs, func(i, j int) bool { return strings.ToLower(xs[i]) < strings.ToLower(xs[j]) })
	return xs
}

// validateUnit is _validate_unit.
func validateUnit(o *pyval.Dict) error {
	dc, ok := optString(o, "device_class")
	if !ok {
		return nil
	}
	units, ok := sensor.DeviceClassUnits[dc]
	if !ok {
		return nil
	}
	uv, _ := o.GetStr("unit_of_measurement")
	for _, u := range units {
		if (u == nil && uv == nil) || (u != nil && uv == *u) {
			return nil
		}
	}
	var names []string
	for _, u := range units {
		if u != nil && *u != "" {
			names = append(names, "'"+*u+"'")
		} else {
			names = append(names, "no unit of measurement")
		}
	}
	return schema.Errorf(fmt.Sprintf("'%s' is not a valid unit for device class '%s'; expected %s", pyval.Str(uv), dc, oneOf(casefoldSorted(names))))
}

// validateStateClass is _validate_state_class.
func validateStateClass(o *pyval.Dict) error {
	sc, ok := optString(o, "state_class")
	if !ok {
		return nil
	}
	dc, ok := optString(o, "device_class")
	if !ok {
		return nil
	}
	classes, ok := sensor.DeviceClassStateClasses[dc]
	if !ok || slices.Contains(classes, sc) {
		return nil
	}
	var names []string
	for _, c := range classes {
		names = append(names, "'"+c+"'")
	}
	names = casefoldSorted(names)
	expected := "no state class"
	if len(names) > 0 {
		expected = oneOf(names)
	}
	return schema.Errorf(fmt.Sprintf("'%s' is not a valid state class for device class '%s'; expected %s", sc, dc, expected))
}

func oneOf(names []string) string {
	if len(names) == 1 {
		return names[0]
	}
	return "one of " + strings.Join(names, ", ")
}

// configFlow is CONFIG_FLOW.
func (h *Helpers) configFlow() map[string]*configentries.SchemaStep {
	steps := map[string]*configentries.SchemaStep{"user": {Menu: helperTypes, MenuSort: true}}
	for _, t := range helperTypes {
		s := h.config[t]
		st := &configentries.SchemaStep{Schema: func(*configentries.SchemaCommon) *form.Schema { return s },
			Validate: validateUserInput(t)}
		if t != button.Domain {
			st.Preview = Domain
		}
		steps[t] = st
	}
	return steps
}

// optionsFlow is OPTIONS_FLOW.
func (h *Helpers) optionsFlow() map[string]*configentries.SchemaStep {
	steps := map[string]*configentries.SchemaStep{"init": {Next: templateType}}
	for _, t := range helperTypes {
		s := h.options[t]
		st := &configentries.SchemaStep{Schema: func(*configentries.SchemaCommon) *form.Schema { return s },
			Validate: validateUserInput(t)}
		if t != button.Domain {
			st.Preview = Domain
		}
		steps[t] = st
	}
	return steps
}

// setupEntry is async_setup_entry.
//
// shortcut: no async_remove_helper_devices; hago's helpers never own
// devices, and HA cleaned the stores it ran on.
func (h *Helpers) setupEntry(ctx context.Context, e *configentries.Entry) error {
	o := e.Options()
	issueID := "composite_device_id_" + e.EntryID
	issues := h.m.Registries().Issues
	devices := h.m.Registries().Devices
	if id, ok := optString(o, "device_id"); ok && devices.Get(id) == nil && devices.Resolve(id) != nil {
		// shortcut: the issue has no repair flow.
		_, _ = issues.GetOrCreate(Domain, issueID, er.IssueCreate{
			ConfigEntryID: &e.EntryID, Data: pyval.DictOf("entry_id", e.EntryID), IsFixable: true,
			Severity: er.SeverityWarning, TranslationKey: "composite_device_id",
			TranslationPlaceholders: pyval.DictOf("name", e.Title()),
		})
	} else {
		issues.Delete(Domain, issueID)
	}
	for _, k := range []string{"max", "min", "step"} {
		if v, ok := o.GetStr(k); ok {
			if s, isStr := v.(string); isStr {
				name, _ := optString(o, "name")
				return &core.ConfigEntryError{Msg: fmt.Sprintf("The '%s' number template needs to be reconfigured, %s must be a number, got '%s'", name, k, s)}
			}
		}
	}
	t := templateType(o)
	if !slices.Contains(helperTypes, t) {
		return &core.ConfigEntryError{Msg: "hago does not support template " + t + " entities yet"}
	}
	return h.ce.ForwardSetups(ctx, e, []string{t})
}

// migrateEntry is async_migrate_entry.
func (h *Helpers) migrateEntry(_ context.Context, e *configentries.Entry) error {
	v, minor := e.Version()
	if v != 1 {
		return nil
	}
	if minor < 2 {
		two := 2
		if _, err := h.ce.Update(e, configentries.Update{MinorVersion: &two}); err != nil {
			return err
		}
	}
	o := e.Options().Copy()
	if v, ok := o.GetStr("advanced_options"); ok {
		o.Delete("advanced_options")
		_ = o.Set(confAdditionalOptions, v)
	}
	two, one := 2, 1
	_, err := h.ce.Update(e, configentries.Update{Options: o, Version: &two, MinorVersion: &one})
	return err
}

// entryConfig is the entity config of an entry's options or a preview's
// input (async_setup_template_entry and async_setup_template_preview):
// the additional options merged in, value_template as state for the
// platforms that rename it, validated with the entry schema.
func (h *Helpers) entryConfig(typ string, o *pyval.Dict) (*pyval.Dict, error) {
	o = o.Copy()
	o.Delete(confTemplateType)
	if v, _ := o.GetStr(confAdditionalOptions); v != nil {
		o.Delete(confAdditionalOptions)
		if d, ok := v.(*pyval.Dict); ok {
			for i := range d.Len() {
				k, x := d.At(i)
				_ = o.Set(k, x)
			}
		}
	}
	switch typ {
	case cover.Domain, light.Domain, switchcomp.Domain:
		if v, ok := o.GetStr("value_template"); ok {
			o.Delete("value_template")
			_ = o.Set("state", v)
		}
	}
	v, err := h.schemas.entry[typ](o)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// setupPlatform is the async_setup_entry of the entry's platform.
func (h *Helpers) setupPlatform(ctx context.Context, e *configentries.Entry, p *entity.Platform) error {
	typ := templateType(e.Options())
	conf, err := h.entryConfig(typ, e.Options())
	if err != nil {
		return err
	}
	if !validateActionsAndConditions(h.m.Hass(), typ, conf) {
		return nil
	}
	uid := e.EntryID
	ent := newEntity(h.env, h.m.Hass(), typ, conf, &uid, nil)
	h.linkDevice(ent, conf)
	return p.AddEntities(ctx, []entity.Entity{ent}, false, nil)
}

// linkDevice sets the entity's device from device_id: a main or child
// device, never a composite one.
func (h *Helpers) linkDevice(ent entity.Entity, conf *pyval.Dict) {
	if id, ok := optString(conf, "device_id"); ok {
		if d := h.m.Registries().Devices.Get(id); d != nil {
			ent.EntityBase().SetDeviceEntry(d)
		}
	}
}

// newEntity is the state-based or trigger-based entity of a platform.
func newEntity(env *template.Env, h *core.Hass, typ string, conf *pyval.Dict, uid *string, coord *coordinator) entity.Entity {
	switch typ {
	case sensor.Domain:
		return newSensor(env, h, conf, uid, coord)
	case binarysensor.Domain:
		return newBinarySensor(env, h, conf, uid, coord)
	case switchcomp.Domain:
		return newSwitch(env, h, conf, uid, coord)
	case button.Domain:
		return newButton(env, h, conf, uid)
	case light.Domain:
		return newLight(env, h, conf, uid, coord)
	case cover.Domain:
		return newCover(env, h, conf, uid, coord)
	case number.Domain:
		return newNumber(env, h, conf, uid, coord)
	case selectcomp.Domain:
		return newSelect(env, h, conf, uid, coord)
	}
	return nil
}

// previewer is a template entity as template/start_preview uses it.
type previewer interface {
	entity.Entity
	StartPreview(cb func(state string, attrs, listeners *pyval.Dict, err string)) (cancel func())
}

// registerPreview is async_setup_preview: template/start_preview.
func (h *Helpers) registerPreview() {
	h.ws.Register(&wsapi.Command{Type: "template/start_preview", Fields: []schema.Field{
		schema.F(schema.Required("flow_id"), schema.Str),
		schema.F(schema.Required("flow_type"), schema.In("config_flow", "options_flow")),
		schema.F(schema.Required("user_input"), schema.Mapping),
	}, Handler: h.startPreview})
}

// previewErrors is ws_start_preview's _validate: each given field's
// validator error.
func previewErrors(s *form.Schema, typ string, in *pyval.Dict) *pyval.Dict {
	errs := pyval.NewDict()
	msg := func(err error) string {
		if iv, ok := errors.AsType[*schema.Invalid](err); ok {
			return iv.Msg
		}
		return err.Error()
	}
	for _, f := range s.Fields {
		v, ok := in.GetStr(f.Key.Name)
		if !ok {
			continue
		}
		if _, err := f.Value.Validate(v); err != nil {
			_ = errs.Set(f.Key.Name, msg(err))
		}
	}
	if typ == sensor.Domain {
		if err := validateUnit(in); err != nil {
			_ = errs.Set("unit_of_measurement", msg(err))
		}
		if err := validateStateClass(in); err != nil {
			_ = errs.Set("state_class", msg(err))
		}
	}
	return errs
}

// startPreview is ws_start_preview.
func (h *Helpers) startPreview(c *wsapi.Conn, msg *wsapi.Msg) error {
	input, _ := msg.Get("user_input").(*pyval.Dict)
	var typ string
	var name any
	var s *form.Schema
	var entry *er.EntityEntry
	if msg.Str("flow_type") == "config_flow" {
		st, err := h.ce.Flows().Get(msg.Str("flow_id"))
		if err != nil {
			return err
		}
		if st.StepID == nil || !slices.Contains(helperTypes, *st.StepID) {
			// CONFIG_FLOW[step_id].schema fails: no step or the menu.
			return errors.New("KeyError: no template form step")
		}
		typ, s = *st.StepID, h.config[*st.StepID]
		n, ok := input.GetStr("name")
		if !ok {
			return errors.New("KeyError: 'name'")
		}
		name = n
	} else {
		st, err := h.ce.OptionsFlows().Get(msg.Str("flow_id"))
		if err != nil {
			return err
		}
		e := h.ce.Entry(st.Handler.(string))
		if e == nil {
			return &core.HomeAssistantError{}
		}
		o := e.Options()
		typ = templateType(o)
		if s = h.options[typ]; s == nil {
			return errors.New("KeyError: " + pyval.Repr(typ))
		}
		name, _ = o.GetStr("name")
		if ents := h.m.Registries().Entities.ForConfigEntry(e.EntryID); len(ents) > 0 {
			entry = ents[0]
		}
	}
	if errs := previewErrors(s, typ, input); errs.Len() > 0 {
		c.Send(pyval.DictOf("id", msg.ID, "type", "result", "success", false,
			"error", pyval.DictOf("code", "invalid_user_input", "message", errs)))
		return nil
	}
	in := input.Copy()
	_ = in.Set("name", name)
	conf, err := h.entryConfig(typ, in)
	if err != nil {
		return err
	}
	pe, ok := newEntity(h.env, h.m.Hass(), typ, conf, nil, nil).(previewer)
	if !ok {
		return errors.New("KeyError: " + pyval.Repr(typ))
	}
	pe.EntityBase().SetPreview(pe, entry, h.m.Registries().Entities)
	c.SendResult(msg.ID, nil)
	c.Subscribe(msg.ID, pe.StartPreview(func(state string, attrs, listeners *pyval.Dict, err string) {
		if err != "" {
			c.SendEvent(msg.ID, pyval.DictOf("error", err))
			return
		}
		c.SendEvent(msg.ID, pyval.DictOf("attributes", attrs, "domain", typ, "listeners", listeners, "state", state))
	}))
	return nil
}
