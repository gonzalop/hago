package group

import (
	"context"
	"errors"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	er "github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Option keys of a helper group entry.
const (
	confGroupType   = "group_type"
	confEntities    = "entities"
	confHideMembers = "hide_members"
	confAll         = "all"
)

// helperTypes are the GROUP_TYPES hago has.
//
// shortcut: HA's menu also offers calendar and media_player groups
// (calendar group is not wired yet; media_player base platform is not ported).
var helperTypes = []string{
	binarysensor.Domain, button.Domain, cover.Domain, event.Domain, fan.Domain,
	light.Domain, lock.Domain, notify.Domain, sensor.Domain, switchcomp.Domain, valve.Domain,
}

// withAll are the types with the all option.
var withAll = map[string]bool{binarysensor.Domain: true, light.Domain: true, switchcomp.Domain: true}

// Helpers are the helper groups: the group config entries, their flows
// and group/start_preview.
type Helpers struct {
	m       *entity.Manager
	ce      *configentries.Manager
	ws      *wsapi.API
	flow    *configentries.SchemaFlow
	preview sync.Once
}

// SetupHelpers registers the group integration's config entries (its
// async_setup_entry and config flow).
func SetupHelpers(m *entity.Manager, ce *configentries.Manager, ws *wsapi.API) *Helpers {
	h := &Helpers{m: m, ce: ce, ws: ws}
	h.flow = &configentries.SchemaFlow{Class: "GroupConfigFlowHandler", Config: h.configFlow(), Options: h.optionsFlow(),
		OptionsReload: true, Title: func(o *pyval.Dict) string {
			n, _ := o.GetStr("name")
			s, _ := n.(string)
			return s
		},
		ConfigFinished: func(o *pyval.Dict) {
			if hide, _ := o.GetStr(confHideMembers); pyval.Truthy(hide) {
				h.hideMembers(o, er.EntityHiddenIntegration)
			}
		},
		OptionsFinished: func(o *pyval.Dict) {
			var by string
			if hide, _ := o.GetStr(confHideMembers); pyval.Truthy(hide) {
				by = er.EntityHiddenIntegration
			}
			h.hideMembers(o, by)
		},
		SetupPreview: func() { h.preview.Do(h.registerPreview) },
	}
	platforms := map[string]configentries.PlatformSetup{}
	for _, t := range helperTypes {
		platforms[t] = h.setupPlatform
	}
	fl := h.flow.Flow()
	fl.MinorVersion = 2
	ce.Register(&configentries.Integration{Domain: Domain, Flow: fl, Platforms: platforms,
		Setup: func(ctx context.Context, e *configentries.Entry) error {
			t := groupType(e.Options())
			if !slices.Contains(helperTypes, t) {
				return &core.ConfigEntryError{Msg: "hago does not support " + t + " groups yet"}
			}
			return ce.ForwardSetups(ctx, e, []string{t})
		},
		Unload: func(ctx context.Context, e *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, e, []string{groupType(e.Options())})
			return nil
		},
		Migrate: func(_ context.Context, e *configentries.Entry) error {
			if major, minor := e.Version(); major == 1 && minor < 2 {
				o := e.Options().Copy()
				if groupType(o) == sensor.Domain && !o.HasStr(confIgnoreNonNumeric) {
					_ = o.Set(confIgnoreNonNumeric, true)
				}
				two := 2
				_, err := ce.Update(e, configentries.Update{Options: o, MinorVersion: &two})
				return err
			}
			return nil
		},
		Remove: func(_ context.Context, e *configentries.Entry) error { h.removeEntry(e); return nil },
	})
	return h
}

func groupType(o *pyval.Dict) string {
	t, _ := o.GetStr(confGroupType)
	s, _ := t.(string)
	return s
}

func boolSel() form.Value { return form.Sel("boolean", nil) }

func entitySelConfig(domain string) *pyval.Dict {
	var d any = domain
	if domain == sensor.Domain {
		d = pyval.NewList(sensor.Domain, "number", "input_number")
	}
	return pyval.DictOf("domain", d, "multiple", true, "reorder", true)
}

func typeSel() form.Value {
	opts := pyval.NewList()
	for _, t := range sensorTypes {
		opts.Items = append(opts.Items, t)
	}
	return form.Sel("select", pyval.DictOf("options", opts, "translation_key", confType))
}

// configSchema is basic_group_config_schema, with all for the types
// that have it.
func helperConfigSchema(domain string) *form.Schema {
	fields := []form.Field{
		form.F(schema.Required("name"), form.Sel("text", nil)),
		form.F(schema.Required(confEntities), form.Sel("entity", entitySelConfig(domain))),
		form.F(schema.RequiredDefault(confHideMembers, false), boolSel()),
	}
	if withAll[domain] {
		fields = append(fields, form.F(schema.RequiredDefault(confAll, false), boolSel()))
	}
	if domain == sensor.Domain {
		fields = append(fields, form.F(schema.Required(confType), typeSel()))
	}
	return form.New(fields...)
}

// optionsSchema is basic_group_options_schema (and the all extension):
// without a flow, the entity selector keeps the entry's own entities.
func optionsSchema(domain string, of *configentries.OptionsFlow) *form.Schema {
	ents := form.Sel("entity", entitySelConfig(domain))
	if of != nil {
		ents = configentries.EntitySelectorWithoutOwnEntities(of, entitySelConfig(domain))
	}
	fields := []form.Field{
		form.F(schema.Required(confEntities), ents),
		form.F(schema.RequiredDefault(confHideMembers, false), boolSel()),
	}
	if withAll[domain] {
		fields = append(fields, form.F(schema.RequiredDefault(confAll, false), boolSel()))
	}
	if domain == sensor.Domain {
		fields = append(fields, form.F(schema.Default(confIgnoreNonNumeric, false), boolSel()),
			form.F(schema.Required(confType), typeSel()))
	}
	return form.New(fields...)
}

// configFlow is CONFIG_FLOW.
func (h *Helpers) configFlow() map[string]*configentries.SchemaStep {
	steps := map[string]*configentries.SchemaStep{"user": {Menu: helperTypes}}
	for _, t := range helperTypes {
		s := helperConfigSchema(t)
		steps[t] = &configentries.SchemaStep{Schema: func(*configentries.SchemaCommon) *form.Schema { return s },
			Preview: Domain, Validate: func(_ *configentries.SchemaCommon, in *pyval.Dict) (*pyval.Dict, error) {
				out := pyval.DictOf(confGroupType, t)
				for i := range in.Len() {
					k, v := in.At(i)
					_ = out.Set(k, v)
				}
				return out, nil
			}}
	}
	return steps
}

// optionsFlow is OPTIONS_FLOW.
func (h *Helpers) optionsFlow() map[string]*configentries.SchemaStep {
	steps := map[string]*configentries.SchemaStep{"init": {Next: groupType}}
	for _, t := range helperTypes {
		steps[t] = &configentries.SchemaStep{Preview: Domain, Schema: func(c *configentries.SchemaCommon) *form.Schema {
			return optionsSchema(t, c.OptionsFlow)
		}}
	}
	return steps
}

// hideMembers is _async_hide_members.
func (h *Helpers) hideMembers(o *pyval.Dict, by string) {
	reg := h.m.Registries().Entities
	ents, _ := o.GetStr(confEntities)
	for _, id := range pyval.Strings(ents) {
		e := reg.Get(id)
		if e == nil {
			continue
		}
		var hidden *string
		if by != "" {
			hidden = &by
		}
		_, _ = reg.UpdateEntity(e.EntityID, er.EntityUpdate{HiddenBy: er.Set(hidden)})
	}
}

// removeEntry is async_remove_entry: unhide the members it hid.
func (h *Helpers) removeEntry(e *configentries.Entry) {
	o := e.Options()
	if hide, _ := o.GetStr(confHideMembers); !pyval.Truthy(hide) {
		return
	}
	reg := h.m.Registries().Entities
	ents, _ := o.GetStr(confEntities)
	for _, id := range pyval.Strings(ents) {
		ent := reg.Get(id)
		if ent == nil || ent.HiddenBy == nil || *ent.HiddenBy != er.EntityHiddenIntegration {
			continue
		}
		_, _ = reg.UpdateEntity(ent.EntityID, er.EntityUpdate{HiddenBy: er.Set[*string](nil)})
	}
}

// validateEntityIDs is entity_registry.async_validate_entity_ids.
func validateEntityIDs(reg *er.EntityRegistry, ids []string) ([]string, error) {
	out := make([]string, len(ids))
	for i, id := range ids {
		if core.ValidEntityID(id) {
			out[i] = id
			continue
		}
		e := reg.Get(id)
		if e == nil {
			return nil, schema.Errorf("Unknown entity registry entry " + id)
		}
		out[i] = e.EntityID
	}
	return out, nil
}

// setupPlatform is the async_setup_entry of the entry's group type.
func (h *Helpers) setupPlatform(ctx context.Context, e *configentries.Entry, p *entity.Platform) error {
	o := e.Options()
	ents, _ := o.GetStr(confEntities)
	ids, err := validateEntityIDs(h.m.Registries().Entities, pyval.Strings(ents))
	if err != nil {
		return err
	}
	uid := e.EntryID
	return p.AddEntities(ctx, []entity.Entity{h.newEntity(groupType(o), &uid, e.Title(), ids, o)}, false, nil)
}

// newEntity is the group entity of a type, from its options.
func (h *Helpers) newEntity(typ string, uid *string, name string, ids []string, o *pyval.Dict) previewEntity {
	hass := h.m.Hass()
	all, _ := o.GetStr(confAll)
	isAll := all == true
	switch typ {
	case binarysensor.Domain:
		return newBinarySensorGroup(hass, uid, name, nil, ids, isAll)
	case button.Domain:
		return newButtonGroup(hass, uid, name, ids)
	case cover.Domain:
		return newCoverGroup(hass, uid, name, ids)
	case event.Domain:
		return newEventGroup(hass, uid, name, ids)
	case fan.Domain:
		return newFanGroup(hass, uid, name, ids)
	case light.Domain:
		return newLightGroup(hass, uid, name, ids, isAll)
	case lock.Domain:
		return newLockGroup(hass, uid, name, ids)
	case notify.Domain:
		return newNotifyGroup(hass, uid, name, ids)
	case sensor.Domain:
		ignore := false
		if v, ok := o.GetStr(confIgnoreNonNumeric); ok {
			ignore = pyval.Truthy(v)
		}
		t, _ := o.GetStr(confType)
		st, _ := t.(string)
		return newSensorGroup(hass, h.m.Registries().Issues, uid, name, ids, ignore, st)
	case valve.Domain:
		return newValveGroup(hass, uid, name, ids)
	default:
		return newSwitchGroup(hass, uid, name, ids, isAll)
	}
}

// registerPreview is async_setup_preview: group/start_preview.
func (h *Helpers) registerPreview() {
	h.ws.Register(&wsapi.Command{Type: "group/start_preview", Fields: []schema.Field{
		schema.F(schema.Required("flow_id"), schema.Str),
		schema.F(schema.Required("flow_type"), schema.In("config_flow", "options_flow")),
		schema.F(schema.Required("user_input"), schema.Mapping),
	}, Handler: h.startPreview})
}

// startPreview is ws_start_preview.
func (h *Helpers) startPreview(c *wsapi.Conn, msg *wsapi.Msg) error {
	input := msg.Get("user_input")
	var typ, name string
	var validated *pyval.Dict
	var entry *er.EntityEntry
	if msg.Str("flow_type") == "config_flow" {
		st, err := h.ce.Flows().Get(msg.Str("flow_id"))
		if err != nil {
			return err
		}
		if st.StepID == nil || !slices.Contains(helperTypes, *st.StepID) {
			// CONFIG_FLOW[step_id].schema fails: no step or the menu.
			return errors.New("KeyError: no group form step")
		}
		typ = *st.StepID
		v, err := helperConfigSchema(typ).Validate(input)
		if err != nil {
			return err
		}
		validated = v
		n, _ := v.GetStr("name")
		name, _ = n.(string)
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
		typ = groupType(o)
		n, _ := o.GetStr("name")
		name, _ = n.(string)
		if validated, err = optionsSchema(typ, nil).Validate(input); err != nil {
			return err
		}
		if ents := h.m.Registries().Entities.ForConfigEntry(e.EntryID); len(ents) > 0 {
			entry = ents[0]
		}
	}
	if !slices.Contains(helperTypes, typ) {
		return errors.New("KeyError: " + pyval.Repr(typ))
	}
	ents, _ := validated.GetStr(confEntities)
	pe := h.newEntity(typ, nil, name, pyval.Strings(ents), validated)
	pe.EntityBase().SetPreview(pe, entry, h.m.Registries().Entities)
	c.SendResult(msg.ID, nil)
	c.Subscribe(msg.ID, pe.Preview(func(state string, attrs *pyval.Dict) {
		c.SendEvent(msg.ID, pyval.DictOf("attributes", attrs, "state", state))
	}))
	return nil
}
