package registry

import (
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/ulid"
)

// CategoryStorageKey is the category registry's storage key.
const CategoryStorageKey = "core.category_registry"

const (
	categoryVersion = 1
	categoryMinor   = 2
)

// CategoryEntry is a category within a scope.
type CategoryEntry struct {
	CategoryID string
	CreatedAt  time.Time
	Icon       *string
	ModifiedAt time.Time
	Name       string
}

type categoryScope struct {
	name  string
	order []string
	byID  map[string]*CategoryEntry
}

// CategoryRegistry is helpers/category_registry.py.
type CategoryRegistry struct {
	r     *Registries
	store *storage.Store

	mu     sync.RWMutex
	scopes []*categoryScope
}

func (cr *CategoryRegistry) init() { cr.scopes = nil }

func (cr *CategoryRegistry) scope(name string, create bool) *categoryScope {
	for _, s := range cr.scopes {
		if s.name == name {
			return s
		}
	}
	if !create {
		return nil
	}
	s := &categoryScope{name: name, byID: map[string]*CategoryEntry{}}
	cr.scopes = append(cr.scopes, s)
	return s
}

func (s *categoryScope) put(e *CategoryEntry) {
	if _, ok := s.byID[e.CategoryID]; !ok {
		s.order = append(s.order, e.CategoryID)
	}
	s.byID[e.CategoryID] = e
}

// Get returns a category, or nil.
func (cr *CategoryRegistry) Get(scope, id string) *CategoryEntry {
	cr.mu.RLock()
	defer cr.mu.RUnlock()
	if s := cr.scope(scope, false); s != nil {
		if e := s.byID[id]; e != nil {
			c := *e
			return &c
		}
	}
	return nil
}

// List returns the categories of a scope.
func (cr *CategoryRegistry) List(scope string) []*CategoryEntry {
	cr.mu.RLock()
	defer cr.mu.RUnlock()
	s := cr.scope(scope, false)
	if s == nil {
		return nil
	}
	out := make([]*CategoryEntry, 0, len(s.order))
	for _, id := range s.order {
		c := *s.byID[id]
		out = append(out, &c)
	}
	return out
}

func (cr *CategoryRegistry) ensureNameAvailable(scope, name, id string) error {
	s := cr.scope(scope, false)
	if s == nil {
		return nil
	}
	for _, cid := range s.order {
		e := s.byID[cid]
		if casefold(e.Name) == casefold(name) && e.CategoryID != id {
			return valueError("The name '%s' is already in use", name)
		}
	}
	return nil
}

// Create creates a category in scope.
func (cr *CategoryRegistry) Create(scope, name string, icon *string) (*CategoryEntry, error) {
	now := cr.r.now()
	cr.mu.Lock()
	if err := cr.ensureNameAvailable(scope, name, ""); err != nil {
		cr.mu.Unlock()
		return nil, err
	}
	e := &CategoryEntry{CategoryID: ulid.At(now), CreatedAt: now, Icon: icon, ModifiedAt: now, Name: name}
	cr.scope(scope, true).put(e)
	c := *e
	cr.mu.Unlock()
	cr.scheduleSave()
	cr.r.fire(EventCategoryRegistryUpdated, "action", "create", "scope", scope, "category_id", e.CategoryID)
	return &c, nil
}

// Delete deletes a category; entities lose it (via the event).
func (cr *CategoryRegistry) Delete(scope, id string) error {
	cr.mu.Lock()
	s := cr.scope(scope, false)
	if s == nil {
		cr.mu.Unlock()
		return keyError(scope)
	}
	if _, ok := s.byID[id]; !ok {
		cr.mu.Unlock()
		return keyError(id)
	}
	delete(s.byID, id)
	s.order = slices.DeleteFunc(s.order, func(x string) bool { return x == id })
	cr.mu.Unlock()
	cr.r.fire(EventCategoryRegistryUpdated, "action", "remove", "scope", scope, "category_id", id)
	cr.scheduleSave()
	return nil
}

// CategoryUpdate holds the arguments of Update; unset fields are unchanged.
type CategoryUpdate struct {
	Icon Opt[*string]
	Name Opt[string]
}

// Update updates a category.
func (cr *CategoryRegistry) Update(scope, id string, u CategoryUpdate) (*CategoryEntry, error) {
	now := cr.r.now()
	cr.mu.Lock()
	s := cr.scope(scope, false)
	if s == nil {
		cr.mu.Unlock()
		return nil, keyError(scope)
	}
	old, ok := s.byID[id]
	if !ok {
		cr.mu.Unlock()
		return nil, keyError(id)
	}
	n := *old
	changed := false
	if v, ok := u.Icon.Get(); ok && !pyval.PtrEqual(v, old.Icon) {
		n.Icon, changed = v, true
	}
	if v, ok := u.Name.Get(); ok && v != old.Name {
		if err := cr.ensureNameAvailable(scope, v, id); err != nil {
			cr.mu.Unlock()
			return nil, err
		}
		n.Name, changed = v, true
	}
	if !changed {
		cr.mu.Unlock()
		return &n, nil
	}
	n.ModifiedAt = now
	s.put(&n)
	c := n
	cr.mu.Unlock()
	cr.scheduleSave()
	cr.r.fire(EventCategoryRegistryUpdated, "action", "update", "scope", scope, "category_id", id)
	return &c, nil
}

func (cr *CategoryRegistry) scheduleSave() { cr.r.scheduleSave(cr.store, cr.dataToSave) }

func (cr *CategoryRegistry) load() error {
	data, err := cr.store.Load()
	if err != nil {
		return err
	}
	cr.mu.Lock()
	defer cr.mu.Unlock()
	cr.init()
	if data == nil {
		return nil
	}
	return cr.decode(data)
}

func (cr *CategoryRegistry) decode(data any) error {
	top, err := newFields(data)
	if err != nil {
		return err
	}
	scopes := top.dict("categories")
	if top.err != nil {
		return top.err
	}
	for i := range scopes.Len() {
		k, v := scopes.At(i)
		name, _ := k.(string)
		l, ok := v.(*pyval.List)
		if !ok {
			return valueError("categories.%s: expected a list", name)
		}
		s := cr.scope(name, true)
		for _, item := range l.Items {
			f, err := newFields(item)
			if err != nil {
				return err
			}
			e := &CategoryEntry{
				CategoryID: f.str("category_id"),
				CreatedAt:  f.time("created_at"),
				Icon:       f.nstr("icon"),
				ModifiedAt: f.time("modified_at"),
				Name:       f.str("name"),
			}
			if f.err != nil {
				return f.err
			}
			s.put(e)
		}
	}
	return nil
}

func (cr *CategoryRegistry) dataToSave() any {
	cr.mu.RLock()
	defer cr.mu.RUnlock()
	scopes := pyval.NewDict()
	for _, s := range cr.scopes {
		l := &pyval.List{}
		for _, id := range s.order {
			e := s.byID[id]
			l.Items = append(l.Items, pyval.DictOf(
				"category_id", e.CategoryID,
				"created_at", isoTime(e.CreatedAt),
				"icon", pyval.Ptr(e.Icon),
				"modified_at", isoTime(e.ModifiedAt),
				"name", e.Name,
			))
		}
		_ = scopes.Set(s.name, l)
	}
	return pyval.DictOf("categories", scopes)
}
