package lovelace

import (
	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

var (
	resourceType = schema.In("js", "css", "module", "html")

	resourceCreateFields = []schema.Field{
		schema.F(schema.Required(resourceTypeWS), resourceType),
		schema.F(schema.Required("url"), schema.String),
	}
	resourceUpdateFields = []schema.Field{
		schema.F(schema.Optional(resourceTypeWS), resourceType),
		schema.F(schema.Optional("url"), schema.String),
	}
	resourceCreateSchema = schema.NewDict(schema.PreventExtra, resourceCreateFields...)
	resourceUpdateSchema = schema.NewDict(schema.PreventExtra, resourceUpdateFields...)
	// resourceSchema is RESOURCE_SCHEMA (stored and YAML resources).
	resourceSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("type"), resourceType), schema.F(schema.Required("url"), schema.String))
)

// setupResources is ResourceStorageCollection with its websocket commands.
func (l *Lovelace) setupResources(ws *wsapi.API) {
	l.resources = collection.New(storage.New(l.hass, 1, 1, "lovelace_resources", storage.Options{}), collection.Hooks{
		Create: func(d *pyval.Dict) (*pyval.Dict, error) {
			v, err := resourceCreateSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			return renameType(v.(*pyval.Dict)), nil
		},
		SuggestedID: func(*pyval.Dict) string { return auth.NewID() },
		Update: func(item, d *pyval.Dict) (*pyval.Dict, error) {
			v, err := resourceUpdateSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			out := item.Copy()
			upd := renameType(v.(*pyval.Dict))
			for i := range upd.Len() {
				k, val := upd.At(i)
				_ = out.Set(k, val)
			}
			return out, nil
		},
		LoadData: l.loadResources,
	}, nil)
	list := func() *wsapi.Command {
		return &wsapi.Command{Async: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if err := l.ensureResources(); err != nil {
				return err
			}
			out := pyval.NewList()
			for _, it := range l.resources.Items() {
				out.Items = append(out.Items, it)
			}
			c.SendResult(m.ID, out)
			return nil
		}}
	}
	l.resources.Register(ws, collection.WS{Prefix: "lovelace/resources", Model: "resource",
		CreateFields: resourceCreateFields, UpdateFields: resourceUpdateFields, List: list(),
		Before: l.ensureResources})
	alias := list()
	alias.Type = "lovelace/resources"
	ws.Register(alias)
}

// registerYAMLResources registers the resource list commands of
// resource_mode yaml.
func (l *Lovelace) registerYAMLResources(ws *wsapi.API) {
	for _, t := range []string{"lovelace/resources", "lovelace/resources/list"} {
		ws.Register(&wsapi.Command{Type: t, Async: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			l.resMu.Lock()
			res := l.yamlRes
			l.resMu.Unlock()
			c.SendResult(m.ID, res)
			return nil
		}})
	}
}

// renameType moves res_type to type.
func renameType(d *pyval.Dict) *pyval.Dict {
	d = d.Copy()
	if v, ok := d.GetStr(resourceTypeWS); ok {
		d.Delete(resourceTypeWS)
		_ = d.Set("type", v)
	}
	return d
}

// ensureResources loads the collection on first use (_async_ensure_loaded).
func (l *Lovelace) ensureResources() error {
	l.resMu.Lock()
	defer l.resMu.Unlock()
	if l.resLoaded {
		return nil
	}
	if err := l.resources.Load(); err != nil {
		return err
	}
	l.resLoaded = true
	return nil
}

// loadResources is _async_load_data: the store, or else resources moved
// out of the default dashboard's config.
func (l *Lovelace) loadResources(s *storage.Store) (any, error) {
	v, err := s.Load()
	if err != nil || v != nil {
		return v, err
	}
	c, err := l.def.config(false)
	if err != nil {
		return nil, nil
	}
	conf, _ := c.(*pyval.Dict)
	if conf == nil {
		return nil, nil
	}
	res, ok := conf.GetStr("resources")
	if !ok {
		return nil, nil
	}
	if _, err := schema.ListOf(resourceSchema.Validate)(res); err != nil {
		l.log.Warn("Resource import failed. Data invalid: " + err.Error())
		return nil, nil
	}
	rawItems := res.(*pyval.List)
	items := &pyval.List{Items: make([]any, len(rawItems.Items))}
	for i, it := range rawItems.Items {
		d := it.(*pyval.Dict).Copy()
		_ = d.Set("id", auth.NewID())
		items.Items[i] = d
	}
	conf = conf.Copy()
	conf.Delete("resources")
	data := pyval.DictOf("items", items)
	if err := s.Save(data); err != nil {
		return nil, err
	}
	return data, l.def.save(conf)
}
