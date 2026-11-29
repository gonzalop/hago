package registry

import (
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// LabelStorageKey is the label registry's storage key.
const LabelStorageKey = "core.label_registry"

const (
	labelVersion = 1
	labelMinor   = 2
)

// LabelEntry is a label.
type LabelEntry struct {
	Color       *string
	Description *string
	Icon        *string
	LabelID     string
	Name        string
	CreatedAt   time.Time
	ModifiedAt  time.Time
}

// NormalizedName is the name used for uniqueness checks.
func (e *LabelEntry) NormalizedName() string { return NormalizeName(e.Name) }

// LabelRegistry is helpers/label_registry.py.
type LabelRegistry struct {
	r     *Registries
	store *storage.Store

	mu     sync.RWMutex
	order  []string
	labels map[string]*LabelEntry
	byName map[string]string
}

func (lr *LabelRegistry) init() {
	lr.order = nil
	lr.labels = map[string]*LabelEntry{}
	lr.byName = map[string]string{}
}

func (lr *LabelRegistry) index(e *LabelEntry) {
	if _, ok := lr.labels[e.LabelID]; !ok {
		lr.order = append(lr.order, e.LabelID)
	}
	lr.labels[e.LabelID] = e
	lr.byName[e.NormalizedName()] = e.LabelID
}

// Get returns a label by id, or nil.
func (lr *LabelRegistry) Get(id string) *LabelEntry {
	lr.mu.RLock()
	defer lr.mu.RUnlock()
	if e := lr.labels[id]; e != nil {
		c := *e
		return &c
	}
	return nil
}

// GetByName returns the label with the same normalized name, or nil.
func (lr *LabelRegistry) GetByName(name string) *LabelEntry {
	lr.mu.RLock()
	id, ok := lr.byName[NormalizeName(name)]
	lr.mu.RUnlock()
	if !ok {
		return nil
	}
	return lr.Get(id)
}

// List returns all labels.
func (lr *LabelRegistry) List() []*LabelEntry {
	lr.mu.RLock()
	defer lr.mu.RUnlock()
	out := make([]*LabelEntry, 0, len(lr.order))
	for _, id := range lr.order {
		c := *lr.labels[id]
		out = append(out, &c)
	}
	return out
}

// MissingIDs is async_get_missing_label_ids.
func (lr *LabelRegistry) MissingIDs(ids []string) []string {
	lr.mu.RLock()
	defer lr.mu.RUnlock()
	var out []string
	for _, id := range uniq(ids) {
		if lr.labels[id] == nil {
			out = append(out, id)
		}
	}
	return out
}

// LabelCreate holds the optional arguments of Create.
type LabelCreate struct {
	Color       *string
	Icon        *string
	Description *string
}

// Create creates a label.
func (lr *LabelRegistry) Create(name string, o LabelCreate) (*LabelEntry, error) {
	now := lr.r.now()
	lr.mu.Lock()
	if id, ok := lr.byName[NormalizeName(name)]; ok {
		n := lr.labels[id].NormalizedName()
		lr.mu.Unlock()
		return nil, valueError("The name %s (%s) is already in use", name, n)
	}
	e := &LabelEntry{
		Color:       o.Color,
		Description: o.Description,
		Icon:        o.Icon,
		LabelID:     generateID(name, func(s string) bool { _, ok := lr.labels[s]; return ok }),
		Name:        name,
		CreatedAt:   now,
		ModifiedAt:  now,
	}
	lr.index(e)
	c := *e
	lr.mu.Unlock()
	lr.scheduleSave()
	lr.r.fire(EventLabelRegistryUpdated, "action", "create", "label_id", e.LabelID)
	return &c, nil
}

// Delete deletes a label; areas, devices and entities lose it (via the
// event).
func (lr *LabelRegistry) Delete(id string) error {
	lr.mu.Lock()
	e, ok := lr.labels[id]
	if !ok {
		lr.mu.Unlock()
		return keyError(id)
	}
	delete(lr.byName, e.NormalizedName())
	delete(lr.labels, id)
	lr.order = slices.DeleteFunc(lr.order, func(s string) bool { return s == id })
	lr.mu.Unlock()
	lr.r.fire(EventLabelRegistryUpdated, "action", "remove", "label_id", id)
	lr.scheduleSave()
	return nil
}

// LabelUpdate holds the arguments of Update; unset fields are unchanged.
type LabelUpdate struct {
	Color       Opt[*string]
	Description Opt[*string]
	Icon        Opt[*string]
	Name        Opt[string]
}

// Update updates a label.
func (lr *LabelRegistry) Update(id string, u LabelUpdate) (*LabelEntry, error) {
	now := lr.r.now()
	lr.mu.Lock()
	old, ok := lr.labels[id]
	if !ok {
		lr.mu.Unlock()
		return nil, keyError(id)
	}
	n := *old
	changed := false
	for _, f := range []struct {
		o   Opt[*string]
		dst **string
	}{{u.Color, &n.Color}, {u.Description, &n.Description}, {u.Icon, &n.Icon}} {
		if v, ok := f.o.Get(); ok && !pyval.PtrEqual(v, *f.dst) {
			*f.dst, changed = v, true
		}
	}
	if v, ok := u.Name.Get(); ok && v != old.Name {
		n.Name, changed = v, true
	}
	if !changed {
		lr.mu.Unlock()
		c := *old
		return &c, nil
	}
	n.ModifiedAt = now
	if nn := n.NormalizedName(); nn != old.NormalizedName() {
		if _, used := lr.byName[nn]; used {
			lr.mu.Unlock()
			return nil, valueError("The name %s (%s) is already in use", n.Name, nn)
		}
	}
	delete(lr.byName, old.NormalizedName())
	lr.index(&n)
	c := n
	lr.mu.Unlock()
	lr.scheduleSave()
	lr.r.fire(EventLabelRegistryUpdated, "action", "update", "label_id", id)
	return &c, nil
}

func (lr *LabelRegistry) scheduleSave() { lr.r.scheduleSave(lr.store, lr.dataToSave) }

func (lr *LabelRegistry) load() error {
	data, err := lr.store.Load()
	if err != nil {
		return err
	}
	lr.mu.Lock()
	defer lr.mu.Unlock()
	lr.init()
	if data == nil {
		return nil
	}
	return lr.decode(data)
}

func (lr *LabelRegistry) decode(data any) error {
	top, err := newFields(data)
	if err != nil {
		return err
	}
	for _, item := range top.list("labels") {
		f, err := newFields(item)
		if err != nil {
			return err
		}
		e := &LabelEntry{
			Color:       f.nstr("color"),
			Description: f.nstr("description"),
			Icon:        f.nstr("icon"),
			LabelID:     f.str("label_id"),
			Name:        f.str("name"),
			CreatedAt:   f.time("created_at"),
			ModifiedAt:  f.time("modified_at"),
		}
		if f.err != nil {
			return f.err
		}
		if old := lr.labels[e.LabelID]; old != nil {
			delete(lr.byName, old.NormalizedName())
		}
		lr.index(e)
	}
	return top.err
}

func (lr *LabelRegistry) dataToSave() any {
	lr.mu.RLock()
	defer lr.mu.RUnlock()
	labels := &pyval.List{}
	for _, id := range lr.order {
		e := lr.labels[id]
		labels.Items = append(labels.Items, pyval.DictOf(
			"color", pyval.Ptr(e.Color),
			"description", pyval.Ptr(e.Description),
			"icon", pyval.Ptr(e.Icon),
			"label_id", e.LabelID,
			"name", e.Name,
			"created_at", isoTime(e.CreatedAt),
			"modified_at", isoTime(e.ModifiedAt),
		))
	}
	return pyval.DictOf("labels", labels)
}
