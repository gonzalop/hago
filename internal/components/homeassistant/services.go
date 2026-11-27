package homeassistant

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Options are what the core services act on.
type Options struct {
	Auth     *auth.Manager
	Entities *entity.Manager
	Config   *coreconfig.Config
	// Stop asks the process to stop, and with restart to start again
	// (the stop handler); it must not block.
	Stop func(restart bool)
	// CustomTemplates is what reload_custom_templates reloads.
	CustomTemplates *template.CustomTemplates
	// LoadYAML is async_hass_config_yaml, for reload_core_config; nil
	// makes it a no-op.
	LoadYAML func() (*config.Config, error)
	// CheckConfig is conf_util.async_check_ha_config_file: the errors
	// of configuration.yaml, "" when it is valid. nil finds none.
	CheckConfig func() string
	// Notify creates a persistent notification; nil drops it.
	Notify func(message, title, id string)
	// ReloadConfigEntry reloads a config entry by ID (configentries.Manager.Reload).
	// When nil, every entry_id is treated as unknown.
	ReloadConfigEntry func(ctx context.Context, entryID string) error
}

// RestartExitCode is RESTART_EXIT_CODE.
const RestartExitCode = 100

// SetupServices is async_setup_services.
//
// shortcut: restart ignores safe_mode. HA's startup checks
// (deprecated install methods, the legacy almond user) are about HA's
// installs, not hago's.
func SetupServices(o Options) {
	h := o.Entities.Hass()
	reg := func(service string, sch core.ServiceSchema, fn func(context.Context, *core.ServiceCall) error) {
		h.Services.Register(Domain, service, &core.Service{Schema: sch,
			Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) { return nil, fn(ctx, call) }})
	}
	admin := func(service string, sch schema.Validator, fn func(*core.ServiceCall) error) {
		o.Auth.RegisterAdminService(Domain, service, dictSchema(sch), fn)
	}

	reg("save_persistent_states", nil, func(context.Context, *core.ServiceCall) error {
		o.Entities.DumpStates()
		return nil
	})
	turn := dictSchema(schema.NewDict(schema.AllowExtra,
		schema.F(schema.Optional(entity.KeyEntityID), entity.EntityIDs),
		schema.F(schema.Optional(entity.KeyExclude), entity.ExcludeBlock)).Validate)
	for _, s := range []string{"turn_off", "turn_on", "toggle"} {
		reg(s, turn, func(ctx context.Context, call *core.ServiceCall) error { return turnService(ctx, o.Entities, call) })
	}

	checkConfig := func() string {
		if o.CheckConfig == nil {
			return ""
		}
		return o.CheckConfig()
	}
	shutdown := func(call *core.ServiceCall) error {
		if call.Service == "stop" {
			o.Stop(false)
			return nil
		}
		if errs := checkConfig(); errs != "" {
			h.Log.Error("The system cannot " + call.Service + " because the configuration is not valid: " + errs)
			if o.Notify != nil {
				o.Notify("Config error. See [the logs](/config/logs) for details.", "Config validating", Domain+".check_config")
			}
			return &core.HomeAssistantError{Msg: "The system cannot " + call.Service +
				" because the configuration is not valid: " + errs}
		}
		if call.Service == "restart" {
			o.Stop(true)
		}
		return nil
	}
	admin("stop", nil, shutdown)
	admin("restart", schema.NewDict(schema.PreventExtra,
		schema.F(schema.Default("safe_mode", false), schema.Bool)).Validate, shutdown)
	admin("check_config", nil, shutdown)
	reg("update_entity", dictSchema(schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional(entity.KeyEntityID), entity.EntityIDs)).Validate),
		func(ctx context.Context, call *core.ServiceCall) error { return updateEntity(ctx, o, call) })
	admin("reload_core_config", nil, func(*core.ServiceCall) error {
		if o.LoadYAML == nil {
			return nil
		}
		conf, err := o.LoadYAML()
		if err != nil {
			return &coreReloadFailed{err}
		}
		section, _ := conf.Data.GetStr(Domain)
		if !pyval.Truthy(section) {
			section = pyval.NewDict()
		}
		return o.Config.ProcessYAML(section)
	})
	admin("set_location", schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("latitude"), schema.Latitude),
		schema.F(schema.Required("longitude"), schema.Longitude),
		schema.F(schema.Optional("elevation"), schema.CoerceInt)).Validate,
		func(call *core.ServiceCall) error {
			lat, _ := call.Data.GetStr("latitude")
			lon, _ := call.Data.GetStr("longitude")
			kw := pyval.DictOf("latitude", lat, "longitude", lon)
			if el, ok := call.Data.GetStr("elevation"); ok && el != nil {
				_ = kw.Set("elevation", el)
			}
			return o.Config.Update(kw)
		})
	admin("reload_custom_templates", nil, func(*core.ServiceCall) error {
		if o.CustomTemplates == nil {
			return nil
		}
		return o.CustomTemplates.Load(h.ConfigDir)
	})
	admin("reload_config_entry", schema.All(
		schema.NewDict(schema.PreventExtra, append([]schema.Field{schema.F(schema.Optional("entry_id"), schema.Str)},
			entity.ServiceFields()...)...).Validate,
		schema.Msg(schema.AtLeastOneKey("entry_id", entity.KeyEntityID, entity.KeyDeviceID, entity.KeyAreaID,
			entity.KeyFloorID, entity.KeyLabelID), reloadEntryTargetMsg)),
		func(call *core.ServiceCall) error {
			return reloadConfigEntry(context.Background(), o, call)
		})
	admin("reload_all", nil, func(call *core.ServiceCall) error {
		if errs := checkConfig(); errs != "" {
			return &core.HomeAssistantError{Msg: "Cannot quick reload all YAML configurations because the configuration is not valid: " + errs}
		}
		return reloadAll(h, call)
	})
}

const reloadEntryTargetMsg = "at least one of [<HomeAssistantServiceArgument.ENTRY_ID: 'entry_id'>, " +
	"<TargetKey.ENTITY_ID: 'entity_id'>, <TargetKey.DEVICE_ID: 'device_id'>, <TargetKey.AREA_ID: 'area_id'>, " +
	"<TargetKey.FLOOR_ID: 'floor_id'>, <TargetKey.LABEL_ID: 'label_id'>] is required"

func reloadConfigEntry(ctx context.Context, o Options, call *core.ServiceCall) error {
	h := o.Entities.Hass()
	seen := map[string]struct{}{}
	var ids []string
	add := func(id string) {
		if id == "" {
			return
		}
		if _, ok := seen[id]; ok {
			return
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	if id, ok := call.Data.GetStr("entry_id"); ok {
		if s, ok := id.(string); ok {
			add(s)
		}
	}
	sel := entity.NewTargetSelection(call.Data)
	if sel.HasAnyTarget() {
		h.Log.Warn("Reloading a config entry by target is deprecated and will stop working in Home Assistant 2027.4, please specify the config entry to reload in the 'entry_id' parameter instead")
		if reg := o.Entities.Registries(); reg != nil {
			ref := o.Entities.ExtractReferenced(sel, true, true)
			for devID := range ref.ReferencedDevices {
				if dev := reg.Devices.Get(devID); dev != nil {
					add(dev.ConfigEntryID)
				}
			}
			for entID := range ref.All() {
				if ent := reg.Entities.Get(entID); ent != nil && ent.ConfigEntryID != nil {
					add(*ent.ConfigEntryID)
				}
			}
		}
	}
	if len(ids) == 0 {
		return errors.New("There were no matching config entries to reload")
	}
	slices.Sort(ids)
	for _, id := range ids {
		if o.ReloadConfigEntry == nil {
			return &core.HomeAssistantError{Msg: id} // UnknownEntry
		}
		if err := o.ReloadConfigEntry(ctx, id); err != nil {
			return err
		}
	}
	return nil
}

// dictSchema adapts a mapping validator to a service schema; nil stays
// nil.
func dictSchema(v schema.Validator) core.ServiceSchema {
	if v == nil {
		return nil
	}
	return func(d *pyval.Dict) (*pyval.Dict, error) {
		if d == nil {
			d = pyval.NewDict()
		}
		out, err := v(d)
		if err != nil {
			return nil, err
		}
		return out.(*pyval.Dict), nil
	}
}

// turnService is _async_handle_turn_service: the call goes to each
// referenced domain's service of the same name.
func turnService(ctx context.Context, m *entity.Manager, call *core.ServiceCall) error {
	h := m.Hass()
	ref := m.ExtractReferenced(entity.NewTargetSelection(call.Data), true, false)
	all := ref.All()
	if len(all) == 0 {
		h.Log.Error("The service homeassistant." + call.Service + " cannot be called without a target")
		return nil
	}
	ids := make([]string, 0, len(all))
	for id := range all {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	var unsupported []string
	var first error
	for i := 0; i < len(ids); {
		domain, _, _ := strings.Cut(ids[i], ".")
		j := i + 1
		for j < len(ids) && strings.HasPrefix(ids[j], domain+".") {
			j++
		}
		group := ids[i:j]
		i = j
		switch {
		case domain == Domain: // This leads to endless loop.
			h.Log.Warn("Called service homeassistant." + call.Service + " with invalid entities " + strings.Join(group, ", "))
		case !h.Services.Has(domain, call.Service):
			for _, id := range group {
				if _, ok := ref.Referenced[id]; ok {
					unsupported = append(unsupported, id)
				}
			}
		default:
			data := call.Data.Copy()
			items := make([]any, len(group))
			for k, id := range group {
				items[k] = id
			}
			_ = data.Set(entity.KeyEntityID, pyval.NewList(items...))
			// asyncio.gather: every call runs, the first error is raised.
			if _, err := h.Services.Call(ctx, domain, call.Service, data,
				core.CallOptions{Blocking: true, Context: call.Context}); err != nil && first == nil {
				first = err
			}
		}
	}
	if len(unsupported) > 0 {
		h.Log.Warn("The service homeassistant." + call.Service + " does not support entities " + strings.Join(unsupported, ", "))
	}
	return first
}

// updateEntity is _async_handle_update_service.
func updateEntity(ctx context.Context, o Options, call *core.ServiceCall) error {
	v, ok := call.Data.GetStr(entity.KeyEntityID)
	if !ok { // the key is optional in HA's schema too
		return errors.New("<CommonServiceArgument.ENTITY_ID: 'entity_id'>") // KeyError
	}
	ids := v.(*pyval.List).Items
	if uid := call.Context.UserID; uid != "" {
		u := o.Auth.User(uid)
		if u == nil {
			return &core.Unauthorized{Context: call.Context, UserID: uid, Permission: auth.PolicyControl} // UnknownUser
		}
		for _, id := range ids {
			if !u.Permissions().CheckEntity(id.(string), auth.PolicyControl) {
				return &core.Unauthorized{Context: call.Context, UserID: uid, Permission: auth.PolicyControl,
					PermCategory: auth.CatEntities}
			}
		}
	}
	for _, id := range ids {
		o.Entities.UpdateEntity(ctx, id.(string))
	}
	return nil
}

// reloadAll is _async_handle_reload_all: every domain's reload service but
// notify's, then the core config, themes and custom templates.
func reloadAll(h *core.Hass, call *core.ServiceCall) error {
	type svc struct{ domain, service string }
	var calls []svc
	for _, d := range h.Services.Ordered() {
		if d.Domain != "notify" && slices.Contains(d.Names, "reload") {
			calls = append(calls, svc{d.Domain, "reload"})
		}
	}
	calls = append(calls, svc{Domain, "reload_core_config"}, svc{"frontend", "reload_themes"},
		svc{Domain, "reload_custom_templates"})
	var first error
	for _, c := range calls {
		if _, err := h.Services.Call(context.Background(), c.domain, c.service, nil,
			core.CallOptions{Blocking: true, Context: call.Context}); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// coreReloadFailed is the core_config_reload_failed HomeAssistantError.
type coreReloadFailed struct{ err error }

func (e *coreReloadFailed) Error() string {
	return "Failed to reload the Home Assistant Core configuration - " + e.err.Error()
}

func (e *coreReloadFailed) Translation() *core.Translation {
	return &core.Translation{Domain: Domain, Key: "core_config_reload_failed", Placeholders: map[string]string{"error": e.err.Error()}}
}
