// Package collection is helpers/collection: a dict storage collection
// (items in a {"items": [...]} store, with ids) and its websocket CRUD
// commands.
package collection

import (
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Change types.
const (
	Added   = "added"
	Updated = "updated"
	Removed = "removed"
)

// saveDelay is SAVE_DELAY.
const saveDelay = 10 * time.Second

// Change is one CollectionChange.
type Change struct {
	Type, ID string
	Item     *pyval.Dict
}

// ItemNotFound is raised for an unknown item id.
type ItemNotFound struct{ ID string }

func (e *ItemNotFound) Error() string { return "Item " + e.ID + " not found." }

// ValueError is a ValueError raised by a hook; websocket commands report
// it as invalid_format with its message.
type ValueError struct{ Msg string }

func (e *ValueError) Error() string { return e.Msg }

// Hooks are a collection's validation (the abstract methods of
// DictStorageCollection).
type Hooks struct {
	// Create validates create data (_process_create_data).
	Create func(data *pyval.Dict) (*pyval.Dict, error)
	// SuggestedID proposes an id for validated data.
	SuggestedID func(data *pyval.Dict) string
	// Update returns the item updated with data (_update_data).
	Update func(item, data *pyval.Dict) (*pyval.Dict, error)
	// LoadData replaces loading the store (_async_load_data); nil loads it.
	LoadData func(*storage.Store) (any, error)
	// GenerateID replaces IDManager.generate_id; taken reports ids in use.
	GenerateID func(suggestion string, taken func(string) bool) (string, error)
	// Serialize is _serialize_item: what the store keeps of an item (nil
	// keeps all of it).
	Serialize func(item *pyval.Dict) *pyval.Dict
}

// SchemaHooks are the hooks the helpers' storage collections share: create
// and update data pass v, an update replaces all but the item's id, and the
// suggested id is the name.
func SchemaHooks(v schema.Validator) Hooks {
	validate := func(d *pyval.Dict) (*pyval.Dict, error) {
		out, err := v(d)
		if err != nil {
			return nil, err
		}
		return out.(*pyval.Dict), nil
	}
	return Hooks{
		Create: validate,
		SuggestedID: func(d *pyval.Dict) string {
			name, _ := d.GetStr("name")
			return pyval.Str(name)
		},
		Update: func(item, d *pyval.Dict) (*pyval.Dict, error) {
			upd, err := validate(d)
			if err != nil {
				return nil, err
			}
			id, _ := item.GetStr("id")
			out := pyval.DictOf("id", id)
			for i := range upd.Len() {
				k, x := upd.At(i)
				_ = out.Set(k, x)
			}
			return out, nil
		},
	}
}

// IDManager tracks ids across collections that share an id space.
type IDManager struct {
	mu    sync.Mutex
	colls []*Collection
}

func (m *IDManager) hasID(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.has(id)
}

func (m *IDManager) has(id string) bool {
	for _, c := range m.colls {
		if c.has(id) {
			return true
		}
	}
	return false
}

// generate is generate_id: the slug of the suggestion, then _2, _3, ...
func (m *IDManager) generate(suggestion string) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	base := slug.Slugify(suggestion, "_")
	proposal := base
	for n := 2; m.has(proposal); n++ {
		proposal = base + "_" + strconv.Itoa(n)
	}
	return proposal
}

// Collection is a DictStorageCollection, or a YamlCollection (NewYAML).
type Collection struct {
	store *storage.Store
	hooks Hooks
	ids   *IDManager

	// opMu serializes create/update/delete, as the event loop does.
	opMu sync.Mutex

	mu        sync.Mutex
	order     []string
	items     map[string]*pyval.Dict
	listeners []*func(Change) func()
	setLs     []*func([]Change)
	counter   int // IDLessCollection's fake ids
}

// New returns an empty collection on the store; ids nil gets its own
// id space.
func New(store *storage.Store, hooks Hooks, ids *IDManager) *Collection {
	if ids == nil {
		ids = &IDManager{}
	}
	c := &Collection{store: store, hooks: hooks, ids: ids, items: map[string]*pyval.Dict{}}
	ids.mu.Lock()
	ids.colls = append(ids.colls, c)
	ids.mu.Unlock()
	return c
}

func (c *Collection) has(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.items[id]
	return ok
}

// Load reads the store and announces every item as added.
func (c *Collection) Load() error {
	var raw any
	var err error
	if c.hooks.LoadData != nil {
		raw, err = c.hooks.LoadData(c.store)
	} else {
		raw, err = c.store.Load()
	}
	if err != nil {
		return err
	}
	d, _ := raw.(*pyval.Dict)
	if d == nil || d.Len() == 0 {
		return nil
	}
	v, _ := d.GetStr("items")
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil
	}
	var changes []Change
	c.mu.Lock()
	for _, x := range l.Items {
		item, ok := x.(*pyval.Dict)
		if !ok {
			continue
		}
		idv, _ := item.GetStr("id")
		id := pyval.Str(idv)
		if _, dup := c.items[id]; !dup {
			c.order = append(c.order, id)
		}
		c.items[id] = item
		changes = append(changes, Change{Added, id, item})
	}
	c.mu.Unlock()
	c.notify(changes)
	return nil
}

// Items returns the items in insertion order.
func (c *Collection) Items() []*pyval.Dict {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*pyval.Dict, 0, len(c.order))
	for _, id := range c.order {
		out = append(out, c.items[id])
	}
	return out
}

// Item returns an item, nil if unknown.
func (c *Collection) Item(id string) *pyval.Dict {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.items[id]
}

// Create validates data, assigns an id and adds the item.
func (c *Collection) Create(data *pyval.Dict) (*pyval.Dict, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	v, err := c.hooks.Create(data)
	if err != nil {
		return nil, err
	}
	id, err := c.newID(c.hooks.SuggestedID(v))
	if err != nil {
		return nil, err
	}
	item := pyval.DictOf("id", id)
	for i := range v.Len() {
		k, val := v.At(i)
		_ = item.Set(k, val)
	}
	c.mu.Lock()
	c.order = append(c.order, id)
	c.items[id] = item
	c.mu.Unlock()
	c.scheduleSave()
	c.notify([]Change{{Added, id, item}})
	return item, nil
}

func (c *Collection) newID(suggestion string) (string, error) {
	if c.hooks.GenerateID == nil {
		return c.ids.generate(suggestion), nil
	}
	c.ids.mu.Lock()
	defer c.ids.mu.Unlock()
	return c.hooks.GenerateID(suggestion, c.ids.has)
}

// Update applies updates to an item.
func (c *Collection) Update(id string, updates *pyval.Dict) (*pyval.Dict, error) {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	cur := c.Item(id)
	if cur == nil {
		return nil, &ItemNotFound{id}
	}
	if _, ok := updates.GetStr("id"); ok {
		return nil, &ValueError{"Cannot update ID"}
	}
	updated, err := c.hooks.Update(cur, updates)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.items[id] = updated
	c.mu.Unlock()
	c.scheduleSave()
	c.notify([]Change{{Updated, id, updated}})
	return updated, nil
}

// Delete removes an item.
func (c *Collection) Delete(id string) error {
	c.opMu.Lock()
	defer c.opMu.Unlock()
	c.mu.Lock()
	item, ok := c.items[id]
	if ok {
		delete(c.items, id)
		for i, x := range c.order {
			if x == id {
				c.order = append(c.order[:i], c.order[i+1:]...)
				break
			}
		}
	}
	c.mu.Unlock()
	if !ok {
		return &ItemNotFound{id}
	}
	c.scheduleSave()
	c.notify([]Change{{Removed, id, item}})
	return nil
}

func (c *Collection) scheduleSave() {
	c.store.DelaySave(func() any {
		l := pyval.NewList()
		for _, it := range c.Items() {
			if c.hooks.Serialize != nil {
				it = c.hooks.Serialize(it)
			}
			l.Items = append(l.Items, it)
		}
		return pyval.DictOf("items", l)
	}, saveDelay)
}

// Listen calls fn for each change (async_add_listener). A function fn
// returns runs once every listener has been told: HA's listeners are
// coroutines, and what follows their first await runs after the others.
func (c *Collection) Listen(fn func(Change) func()) func() {
	p := &fn
	c.mu.Lock()
	c.listeners = append(c.listeners, p)
	c.mu.Unlock()
	return func() { c.mu.Lock(); c.listeners = without(c.listeners, p); c.mu.Unlock() }
}

// ListenSet calls fn with each change set (async_add_change_set_listener).
func (c *Collection) ListenSet(fn func([]Change)) func() {
	p := &fn
	c.mu.Lock()
	c.setLs = append(c.setLs, p)
	c.mu.Unlock()
	return func() { c.mu.Lock(); c.setLs = without(c.setLs, p); c.mu.Unlock() }
}

func without[T any](s []*T, p *T) []*T {
	for i, q := range s {
		if q == p {
			return append(s[:i:i], s[i+1:]...)
		}
	}
	return s
}

func (c *Collection) notify(changes []Change) {
	if len(changes) == 0 {
		return
	}
	c.mu.Lock()
	ls := append([]*func(Change) func(){}, c.listeners...)
	sls := append([]*func([]Change){}, c.setLs...)
	c.mu.Unlock()
	var after []func()
	for _, l := range ls {
		for _, ch := range changes {
			if f := (*l)(ch); f != nil {
				after = append(after, f)
			}
		}
	}
	for _, l := range sls {
		(*l)(changes)
	}
	for _, f := range after {
		f()
	}
}

// WS configures the websocket commands of a collection
// (StorageCollectionWebsocket).
type WS struct {
	Prefix, Model string
	CreateFields  []schema.Field
	UpdateFields  []schema.Field
	// AdminOnly also restricts list and subscribe to admins.
	AdminOnly bool
	// List replaces the list handler (it may be async).
	List *wsapi.Command
	// Before runs before create, update and delete (a lazy load).
	Before func() error
}

// Register adds <prefix>/list, create, subscribe, update and delete.
func (c *Collection) Register(api *wsapi.API, o WS) {
	idKey := o.Model + "_id"
	before := func() error {
		if o.Before == nil {
			return nil
		}
		return o.Before()
	}
	list := o.List
	if list == nil {
		list = &wsapi.Command{Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			conn.SendResult(m.ID, itemsList(c.Items()))
			return nil
		}}
	}
	list.Type, list.Admin = o.Prefix+"/list", o.AdminOnly
	api.Register(list)
	api.Register(&wsapi.Command{Type: o.Prefix + "/create", Admin: true, Async: true, Fields: o.CreateFields,
		Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			if err := before(); err != nil {
				return err
			}
			data := payload(m, "id", "type")
			item, err := c.Create(data)
			if err != nil {
				return crudError(conn, m.ID, data, err)
			}
			conn.SendResult(m.ID, item)
			return nil
		}})
	api.Register(&wsapi.Command{Type: o.Prefix + "/subscribe", Admin: o.AdminOnly,
		Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			event := func(changes []Change) *pyval.List {
				l := pyval.NewList()
				for _, ch := range changes {
					l.Items = append(l.Items, pyval.DictOf("change_type", ch.Type, idKey, ch.ID, "item", ch.Item))
				}
				return l
			}
			conn.Subscribe(m.ID, c.ListenSet(func(changes []Change) { conn.SendEvent(m.ID, event(changes)) }))
			conn.SendResult(m.ID, nil)
			var all []Change
			for _, it := range c.Items() {
				idv, _ := it.GetStr("id")
				all = append(all, Change{Added, pyval.Str(idv), it})
			}
			conn.SendEvent(m.ID, event(all))
			return nil
		}})
	api.Register(&wsapi.Command{Type: o.Prefix + "/update", Admin: true, Async: true,
		Fields: append(append([]schema.Field{}, o.UpdateFields...), schema.F(schema.Required(idKey), schema.Str)),
		Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			if err := before(); err != nil {
				return err
			}
			data := payload(m, "id", "type", idKey)
			item, err := c.Update(m.Str(idKey), data)
			if _, ok := errors.AsType[*ItemNotFound](err); ok {
				conn.SendError(m.ID, wsapi.ErrNotFound, "Unable to find "+idKey+" "+m.Str(idKey))
				return nil
			}
			if err != nil {
				return crudError(conn, m.ID, data, err)
			}
			conn.SendResult(m.ID, item)
			return nil
		}})
	api.Register(&wsapi.Command{Type: o.Prefix + "/delete", Admin: true, Async: true,
		Fields: []schema.Field{schema.F(schema.Required(idKey), schema.Str)},
		Handler: func(conn *wsapi.Conn, m *wsapi.Msg) error {
			if err := before(); err != nil {
				return err
			}
			err := c.Delete(m.Str(idKey))
			if _, ok := errors.AsType[*ItemNotFound](err); ok {
				conn.SendError(m.ID, wsapi.ErrNotFound, "Unable to find "+idKey+" "+m.Str(idKey))
			} else if err != nil {
				return err
			}
			// HA sends the result even after the not-found error.
			conn.SendResult(m.ID, nil)
			return nil
		}})
}

func itemsList(items []*pyval.Dict) *pyval.List {
	l := pyval.NewList()
	for _, it := range items {
		l.Items = append(l.Items, it)
	}
	return l
}

// payload is dict(msg) without the given keys.
func payload(m *wsapi.Msg, drop ...string) *pyval.Dict {
	d := m.Data.Copy()
	for _, k := range drop {
		d.Delete(k)
	}
	return d
}

// crudError reports validation errors as invalid_format; anything else
// goes to the default error handling.
func crudError(conn *wsapi.Conn, id int64, data *pyval.Dict, err error) error {
	var iv *schema.Invalid
	var ve *ValueError
	switch {
	case errors.As(err, &iv):
		conn.SendError(id, wsapi.ErrInvalidFormat, wsapi.Humanize(data, iv))
	case errors.As(err, &ve):
		conn.SendError(id, wsapi.ErrInvalidFormat, ve.Msg)
	default:
		return err
	}
	return nil
}
