// Package tag is the tag integration: NFC and QR tags kept in the tag
// storage collection, each with an entity whose state is the last scan.
package tag

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"

	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "tag"

const lastScanned = "last_scanned"

var (
	nameField = schema.F(schema.Optional("name"), schema.All(schema.Str, schema.NonEmpty))
	// updateFields is UPDATE_FIELDS.
	updateFields = []schema.Field{
		nameField,
		schema.F(schema.Optional("description"), schema.String),
		schema.F(schema.Optional(lastScanned), schema.Datetime),
		schema.F(schema.Optional("device_id"), schema.String),
	}
	// createFields is CREATE_FIELDS.
	createFields = append([]schema.Field{schema.F(schema.Optional("tag_id"), schema.String)}, updateFields...)
)

// uuid4 is str(uuid.uuid4()).
func uuid4() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// isoScanned makes last_scanned JSON serializable (datetime.isoformat()).
func isoScanned(d *pyval.Dict) {
	if v, ok := d.GetStr(lastScanned); ok {
		if dt, ok := v.(pyval.DateTime); ok {
			_ = d.Set(lastScanned, dt.IsoFormat("T"))
		}
	}
}

type tags struct {
	m    *entity.Manager
	reg  *registry.EntityRegistry
	comp *entity.Component
	coll *collection.Collection

	mu       sync.Mutex
	handlers map[string]*Entity // entity_update_handlers
}

// createEntry is _create_entry.
func (t *tags) createEntry(tagID, name string) (*registry.EntityEntry, error) {
	base := tagID
	if name != "" {
		base = slug.Slugify(name, "_")
	}
	original := "Tag " + tagID
	e, err := t.reg.GetOrCreate(Domain, Domain, tagID, registry.EntityCreate{
		ObjectIDBase: registry.Set(&base),
		OriginalName: registry.Set(&original),
	})
	if err != nil || name == "" {
		return e, err
	}
	return t.reg.UpdateEntity(e.EntityID, registry.EntityUpdate{Name: registry.Set(&name)})
}

func entryName(e *registry.EntityEntry) string {
	if e.Name != nil && *e.Name != "" {
		return *e.Name
	}
	if e.OriginalName != nil {
		return *e.OriginalName
	}
	return ""
}

var createSchema = schema.NewDict(schema.PreventExtra, createFields...).Validate
var updateSchema = schema.NewDict(schema.PreventExtra, updateFields...).Validate

// create is TagStorageCollection._process_create_data.
func (t *tags) create(data *pyval.Dict) (*pyval.Dict, error) {
	v, err := createSchema(data)
	if err != nil {
		return nil, err
	}
	d := v.(*pyval.Dict)
	id, ok := d.GetStr("tag_id")
	if !ok {
		return nil, errors.New("'tag_id'") // KeyError
	}
	if !pyval.Truthy(id) {
		id = uuid4()
	}
	d.Delete("tag_id")
	_ = d.Set("id", id)
	isoScanned(d)
	if _, err := t.createEntry(pyval.Str(id), d.Str("name")); err != nil {
		return nil, err
	}
	return d, nil
}

// update is TagStorageCollection._update_data.
func (t *tags) update(item, data *pyval.Dict) (*pyval.Dict, error) {
	v, err := updateSchema(data)
	if err != nil {
		return nil, err
	}
	out := item.Copy()
	upd := v.(*pyval.Dict)
	for i := range upd.Len() {
		k, x := upd.At(i)
		_ = out.Set(k, x)
	}
	isoScanned(out)
	tagID := item.Str("id")
	if name := out.Str("name"); name != "" {
		eid := t.reg.GetEntityID(Domain, Domain, tagID)
		if eid == "" {
			return nil, &collection.ItemNotFound{ID: tagID}
		}
		if _, err := t.reg.UpdateEntity(eid, registry.EntityUpdate{Name: registry.Set(&name)}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// list is TagDictStorageCollectionWebsocket.ws_list_item: the names come
// from the entity registry.
func (t *tags) list(conn *wsapi.Conn, m *wsapi.Msg) error {
	l := pyval.NewList()
	for _, it := range t.coll.Items() {
		it = it.Copy()
		it.Delete("migrated")
		if eid := t.reg.GetEntityID(Domain, Domain, it.Str("id")); eid != "" {
			if e := t.reg.Get(eid); e != nil {
				_ = it.Set("name", entryName(e))
			}
		}
		l.Items = append(l.Items, it)
	}
	conn.SendResult(m.ID, l)
	return nil
}

// changed is tag_change_listener.
func (t *tags) changed(ch collection.Change) func() {
	ctx := context.Background()
	switch ch.Type {
	case collection.Added:
		entry, err := t.createEntry(ch.ID, "")
		if err == nil {
			err = t.comp.AddEntities(ctx, []entity.Entity{t.newEntity(entryName(entry), ch.Item)}, false)
		}
		if err != nil {
			t.m.Hass().Log.Error("Error adding tag entity", "err", err)
		}
	case collection.Updated:
		t.mu.Lock()
		e := t.handlers[ch.ID]
		t.mu.Unlock()
		if e != nil {
			e.handle(optStr(ch.Item, "device_id"), optStr(ch.Item, lastScanned))
		}
	case collection.Removed:
		if eid := t.reg.GetEntityID(Domain, Domain, ch.ID); eid != "" {
			t.reg.Remove(eid)
		}
	}
	return nil
}

func optStr(d *pyval.Dict, k string) *string {
	if v, ok := d.GetStr(k); ok && v != nil {
		s := pyval.Str(v)
		return &s
	}
	return nil
}

// Entity is a TagEntity.
type Entity struct {
	entity.Base
	t        *tags
	tagID    string
	deviceID *string // guarded by the attribute lock
	scanned  *string // guarded by the attribute lock
}

func (t *tags) newEntity(name string, item *pyval.Dict) *Entity {
	e := &Entity{t: t, tagID: item.Str("id"), deviceID: optStr(item, "device_id"), scanned: optStr(item, lastScanned)}
	e.Attr.Name = entity.Set(&name)
	e.Attr.UniqueID = &e.tagID
	e.Attr.ShouldPoll = entity.Set(false)
	return e
}

// handle is async_handle_event.
func (e *Entity) handle(deviceID, scanned *string) {
	entity.Apply(e, func() { e.deviceID, e.scanned = deviceID, scanned })
}

// State implements entity.Entity: the last scan, to the millisecond.
func (e *Entity) State() any {
	if e.scanned == nil || *e.scanned == "" {
		return nil
	}
	dt, ok := dtutil.ParseDatetime(*e.scanned)
	if !ok {
		return nil
	}
	return isoMillis(dt)
}

// isoMillis is isoformat(timespec="milliseconds").
func isoMillis(dt pyval.DateTime) string {
	iso := dt.IsoFormat("T")
	head, rest := iso[:19], iso[19:]
	if len(rest) > 0 && rest[0] == '.' {
		rest = rest[7:]
	}
	return fmt.Sprintf("%s.%03d%s", head, dt.Wall().Nanosecond()/1_000_000, rest)
}

// ExtraStateAttributes implements entity.Entity.
func (e *Entity) ExtraStateAttributes() *pyval.Dict {
	var dev any
	if e.deviceID != nil {
		dev = *e.deviceID
	}
	return pyval.DictOf("tag_id", e.tagID, "last_scanned_by_device_id", dev)
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (*Entity) UnrecordedAttributes() []string { return []string{"tag_id"} }

// AddedToHass registers the entity for its tag's updates.
func (e *Entity) AddedToHass(context.Context) error {
	e.t.mu.Lock()
	e.t.handlers[e.tagID] = e
	e.t.mu.Unlock()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (e *Entity) WillRemoveFromHass(context.Context) {
	e.t.mu.Lock()
	delete(e.t.handlers, e.tagID)
	e.t.mu.Unlock()
}

// EventTagScanned is fired when a tag is scanned.
const EventTagScanned = "tag_scanned"

var tagInstances sync.Map // *core.Hass -> *tags

// ScanTag records a tag scan (async_scan_tag), updating the tag's last_scanned
// timestamp and firing EventTagScanned.
func ScanTag(h *core.Hass, tagID, deviceID string) error {
	now := h.Clock.Now().UTC().Format("2006-01-02T15:04:05.000000+00:00")
	var tagName any
	var t *tags
	if v, ok := tagInstances.Load(h); ok {
		t = v.(*tags)
		if eid := t.reg.GetEntityID(Domain, Domain, tagID); eid != "" {
			if ent := t.reg.Get(eid); ent != nil {
				if ent.Name != nil && *ent.Name != "" {
					tagName = *ent.Name
				} else if ent.OriginalName != nil && *ent.OriginalName != "" {
					tagName = *ent.OriginalName
				}
			}
		}
	}
	data := pyval.DictOf("tag_id", tagID, "name", tagName)
	if deviceID != "" {
		_ = data.Set("device_id", deviceID)
	}
	if err := h.Bus.Fire(EventTagScanned, data, core.OriginLocal, nil); err != nil {
		return err
	}
	if t != nil {
		upd := pyval.DictOf(lastScanned, now)
		if deviceID != "" {
			_ = upd.Set("device_id", deviceID)
		}
		if t.coll.Item(tagID) != nil {
			if _, err := t.coll.Update(tagID, upd); err != nil {
				return err
			}
		} else {
			create := upd.Copy()
			_ = create.Set("tag_id", tagID)
			if _, err := t.coll.Create(create); err != nil {
				if t.coll.Item(tagID) != nil {
					if _, uerr := t.coll.Update(tagID, upd); uerr != nil {
						return uerr
					}
				} else {
					return err
				}
			}
		}
	}
	return nil
}

// Setup sets up the component (async_setup).
func Setup(m *entity.Manager, ws *wsapi.API) error {
	t := &tags{m: m, reg: m.Registries().Entities, comp: m.NewComponent(Domain, 0), handlers: map[string]*Entity{}}
	tagInstances.Store(m.Hass(), t)
	hooks := collection.Hooks{
		Create:      t.create,
		SuggestedID: func(d *pyval.Dict) string { return d.Str("id") },
		Update:      t.update,
		GenerateID: func(s string, taken func(string) bool) (string, error) {
			if taken(s) {
				return "", &core.HomeAssistantError{Msg: "Tag with ID " + s + " already exists."}
			}
			return s, nil
		},
		Serialize: func(item *pyval.Dict) *pyval.Dict {
			out := item.Copy()
			out.Delete("name")
			return out
		},
	}
	t.coll = collection.New(storage.New(m.Hass(), 1, 3, Domain, storage.Options{
		Migrate: func(oldMajor, oldMinor int, oldData any) (any, error) {
			if oldMajor > 1 {
				return nil, &storage.UnsupportedVersionError{Key: Domain, Found: oldMajor, Max: 1}
			}
			d, ok := oldData.(*pyval.Dict)
			if !ok {
				return oldData, nil
			}
			itemsRaw, _ := d.GetStr("items")
			items, ok := itemsRaw.(*pyval.List)
			if !ok {
				return d, nil
			}
			if oldMajor == 1 && oldMinor < 2 {
				for _, it := range items.Items {
					if td, ok := it.(*pyval.Dict); ok {
						_, _ = t.createEntry(td.Str("id"), td.Str("name"))
					}
				}
			}
			if oldMajor == 1 && oldMinor < 3 {
				for _, it := range items.Items {
					if td, ok := it.(*pyval.Dict); ok {
						td.Delete("tag_id")
					}
				}
			}
			return d, nil
		},
	}), hooks, nil)
	if err := t.coll.Load(); err != nil {
		return err
	}
	t.coll.Register(ws, collection.WS{Prefix: Domain, Model: Domain, CreateFields: createFields, UpdateFields: updateFields,
		List: &wsapi.Command{Handler: t.list}})
	t.coll.Listen(t.changed)
	var entities []entity.Entity
	for _, item := range t.coll.Items() {
		id := item.Str("id")
		var entry *registry.EntityEntry
		if eid := t.reg.GetEntityID(Domain, Domain, id); eid != "" {
			entry = t.reg.Get(eid)
		} else {
			var err error
			if entry, err = t.createEntry(id, ""); err != nil {
				return err
			}
		}
		entities = append(entities, t.newEntity(entryName(entry), item))
	}
	return t.comp.AddEntities(context.Background(), entities, false)
}
