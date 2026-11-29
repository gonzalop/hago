package collection

import (
	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Env is what the helpers take from the instance.
type Env struct {
	Entities *entity.Manager
	Auth     *auth.Manager
	WS       *wsapi.API
	// YAML is configuration.yaml; Load reads it again, for reload.
	YAML *config.Config
	Load func() (*config.Config, error)
}

// Helper describes one of the helpers SetupHelper sets up.
type Helper struct {
	Domain string
	// Minor is the minor version of the version 1 store.
	Minor int
	// Migrate upgrades older storage versions when present.
	Migrate func(oldMajor, oldMinor int, oldData any) (any, error)
	Hooks   Hooks
	Fields  []schema.Field
	// Item validates the value of one entry of the domain's
	// configuration.yaml section.
	Item schema.Validator
	// NoReload is true for the helpers without a reload service.
	NoReload bool
	// Create makes the entity of an item; editable is false for the
	// items from configuration.yaml.
	Create func(item *pyval.Dict, editable bool) Entity
}

// ConfigSchema is a helper's CONFIG_SCHEMA: the domain's section, if
// any, maps slugs to items validated by item. It returns the section.
func ConfigSchema(domain string, item schema.Validator) schema.Validator {
	keyed := schema.SlugKeys(item)
	return func(c any) (any, error) {
		sec, ok := c.(*pyval.Dict).GetStr(domain)
		if !ok {
			return pyval.NewDict(), nil
		}
		out, err := keyed(sec)
		if err != nil {
			return nil, schema.Prepend(err, domain)
		}
		return out, nil
	}
}

// yamlItems is [{CONF_ID: id_, **(conf or {})} for id_, conf in
// section.items()].
func yamlItems(section any) []*pyval.Dict {
	sec := section.(*pyval.Dict)
	out := make([]*pyval.Dict, 0, sec.Len())
	for i := range sec.Len() {
		id, conf := sec.At(i)
		item := pyval.DictOf("id", id)
		if d, ok := conf.(*pyval.Dict); ok {
			for j := range d.Len() {
				k, v := d.At(j)
				_ = item.Set(k, v)
			}
		}
		out = append(out, item)
	}
	return out
}

// SetupHelper is the async_setup the helpers share: a component whose
// entities follow the domain's YAML collection, from configuration.yaml,
// and its storage collection, version 1.Minor; the storage collection's WS
// commands and the reload service. The entity services are left to the
// caller. It returns nils, having logged why, when the domain's section
// is invalid: the helper is not set up.
func SetupHelper(env Env, h Helper) (*entity.Component, *Collection, error) {
	m := env.Entities
	hass := m.Hass()
	sch := ConfigSchema(h.Domain, h.Item)
	conf, ok := env.YAML.ProcessSetup(hass.Log, h.Domain, sch)
	if !ok {
		return nil, nil, nil
	}
	log := hass.Log.With("logger", "homeassistant.components."+h.Domain+".yaml_collection")
	comp := m.NewComponent(h.Domain, 0)
	ids := &IDManager{}
	yaml := NewYAML(ids)
	SyncEntities(yaml, m, comp, func(item *pyval.Dict) Entity {
		e := h.Create(item, false)
		id, _ := item.GetStr("id")
		e.EntityBase().SetEntityID(h.Domain + "." + pyval.Str(id))
		return e
	})
	coll := New(storage.New(hass, 1, h.Minor, h.Domain, storage.Options{Migrate: h.Migrate}), h.Hooks, ids)
	SyncEntities(coll, m, comp, func(item *pyval.Dict) Entity { return h.Create(item, true) })
	yaml.LoadYAML(log, yamlItems(conf))
	if err := coll.Load(); err != nil {
		return nil, nil, err
	}
	coll.Register(env.WS, WS{Prefix: h.Domain, Model: h.Domain, CreateFields: h.Fields, UpdateFields: h.Fields})
	if !h.NoReload {
		// _async_reload_service.
		env.Auth.RegisterAdminService(h.Domain, "reload", nil, func(*core.ServiceCall) error {
			c, err := env.Load()
			if err != nil {
				return config.LoadError(err)
			}
			conf, err := c.ProcessReload(hass.Log, h.Domain, sch)
			if err != nil {
				return err
			}
			yaml.LoadYAML(log, yamlItems(conf))
			return nil
		})
	}
	return comp, coll, nil
}

// HelperAttrs sets the attributes a helper entity takes from its item:
// name, icon, unique id, no polling and editable. Call it with the
// attribute lock held once the entity is added.
func HelperAttrs(b *entity.Base, config *pyval.Dict, editable bool) {
	opt := func(k string) *string {
		if v, ok := config.GetStr(k); ok && v != nil {
			s := pyval.Str(v)
			return &s
		}
		return nil
	}
	b.Attr.Name = entity.Set(opt("name"))
	b.Attr.Icon = entity.Set(opt("icon"))
	b.Attr.UniqueID = opt("id")
	b.Attr.ShouldPoll = entity.Set(false)
	b.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf("editable", editable))
}

// YAMLFields are a helper's storage fields for its configuration.yaml
// items, whose name is an optional cv.string.
func YAMLFields(fields []schema.Field) []schema.Field {
	out := append([]schema.Field{}, fields...)
	for i, f := range out {
		if f.Key.Name == "name" {
			out[i] = schema.F(schema.Optional("name"), schema.String)
		}
	}
	return out
}

// NoneToEmpty is _none_to_empty_dict: None is {}.
func NoneToEmpty(v any) (any, error) {
	if v == nil {
		return pyval.NewDict(), nil
	}
	return v, nil
}
