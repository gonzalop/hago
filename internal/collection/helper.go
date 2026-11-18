package collection

import (
	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// SetupHelper is the async_setup the input_* helpers share: a component
// whose entities follow the domain's storage collection (version 1), the
// collection's WS commands taking fields, and the reload service. The
// entity services are left to the caller.
//
// shortcut: helpers from configuration.yaml arrive with the YAML loader;
// until then reload finds none and changes nothing.
func SetupHelper(m *entity.Manager, am *auth.Manager, ws *wsapi.API, domain string, hooks Hooks,
	fields []schema.Field, create func(item *pyval.Dict) Entity) (*entity.Component, *Collection, error) {
	comp := m.NewComponent(domain, 0)
	coll := New(storage.New(m.Hass(), 1, 1, domain, storage.Options{}), hooks, nil)
	SyncEntities(coll, m, comp, create)
	if err := coll.Load(); err != nil {
		return nil, nil, err
	}
	coll.Register(ws, WS{Prefix: domain, Model: domain, CreateFields: fields, UpdateFields: fields})
	am.RegisterAdminService(domain, "reload", nil, func(*core.ServiceCall) error { return nil })
	return comp, coll, nil
}

// HelperAttrs sets the attributes a helper entity takes from its storage
// item: name, icon, unique id, no polling and editable. Call it with the
// attribute lock held once the entity is added.
func HelperAttrs(b *entity.Base, config *pyval.Dict) {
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
	b.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf("editable", true))
}
