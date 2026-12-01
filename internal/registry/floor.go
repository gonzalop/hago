package registry

import (
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/storage"
)

// FloorStorageKey is the floor registry's storage key.
const FloorStorageKey = "core.floor_registry"

const (
	floorVersion = 1
	floorMinor   = 3
)

// FloorEntry is a floor.
type FloorEntry struct {
	Aliases    []string
	FloorID    string
	Icon       *string
	Level      *int64
	Name       string
	CreatedAt  time.Time
	ModifiedAt time.Time
}

// NormalizedName is the name used for uniqueness checks.
func (e *FloorEntry) NormalizedName() string { return NormalizeName(e.Name) }

// FloorRegistry is helpers/floor_registry.py.
type FloorRegistry struct {
	r     *Registries
	store *storage.Store

	mu      sync.RWMutex
	order   []string
	floors  map[string]*FloorEntry
	byName  map[string]string
	aliases map[string]map[string]bool
}

func (fr *FloorRegistry) init() {
	fr.order = nil
	fr.floors = map[string]*FloorEntry{}
	fr.byName = map[string]string{}
	fr.aliases = map[string]map[string]bool{}
}

func (fr *FloorRegistry) index(e *FloorEntry) {
	if _, ok := fr.floors[e.FloorID]; !ok {
		fr.order = append(fr.order, e.FloorID)
	}
	fr.floors[e.FloorID] = e
	fr.byName[e.NormalizedName()] = e.FloorID
	for _, a := range e.Aliases {
		addIndex(fr.aliases, NormalizeName(a), e.FloorID)
	}
}

func (fr *FloorRegistry) unindex(id string) {
	e := fr.floors[id]
	delete(fr.byName, e.NormalizedName())
	for _, a := range e.Aliases {
		delIndex(fr.aliases, NormalizeName(a), id)
	}
}

// replace stores e in place of the entry with the same id, refusing a
// normalized name already used by another entry.
func (fr *FloorRegistry) replace(e *FloorEntry) error {
	old := fr.floors[e.FloorID]
	if n := e.NormalizedName(); n != old.NormalizedName() {
		if _, used := fr.byName[n]; used {
			return valueError("The name %s (%s) is already in use", e.Name, n)
		}
	}
	fr.unindex(e.FloorID)
	fr.index(e)
	return nil
}

func addIndex(idx map[string]map[string]bool, key, id string) {
	m := idx[key]
	if m == nil {
		m = map[string]bool{}
		idx[key] = m
	}
	m[id] = true
}

func delIndex(idx map[string]map[string]bool, key, id string) {
	if m := idx[key]; m != nil {
		delete(m, id)
		if len(m) == 0 {
			delete(idx, key)
		}
	}
}

// generateID is generate_id_from_name.
func generateID(name string, exists func(string) bool) string {
	base := slug.Slugify(name, "_")
	suggestion := base
	for tries := 2; exists(suggestion); tries++ {
		suggestion = base + "_" + itoa(tries)
	}
	return suggestion
}

func itoa(i int) string { return pyval.Repr(int64(i)) }

// Get returns a floor by id, or nil.
func (fr *FloorRegistry) Get(id string) *FloorEntry {
	fr.mu.RLock()
	defer fr.mu.RUnlock()
	if e := fr.floors[id]; e != nil {
		c := *e
		return &c
	}
	return nil
}

// GetByName returns the floor with the same normalized name, or nil.
func (fr *FloorRegistry) GetByName(name string) *FloorEntry {
	fr.mu.RLock()
	id, ok := fr.byName[NormalizeName(name)]
	fr.mu.RUnlock()
	if !ok {
		return nil
	}
	return fr.Get(id)
}

// GetByAlias returns the floors with a matching alias.
func (fr *FloorRegistry) GetByAlias(alias string) []*FloorEntry {
	fr.mu.RLock()
	defer fr.mu.RUnlock()
	ids := fr.aliases[NormalizeName(alias)]
	if len(ids) == 0 {
		return nil
	}
	var out []*FloorEntry
	for _, id := range fr.order {
		if ids[id] {
			c := *fr.floors[id]
			out = append(out, &c)
		}
	}
	return out
}

// List returns all floors in order.
func (fr *FloorRegistry) List() []*FloorEntry {
	fr.mu.RLock()
	defer fr.mu.RUnlock()
	out := make([]*FloorEntry, 0, len(fr.order))
	for _, id := range fr.order {
		c := *fr.floors[id]
		out = append(out, &c)
	}
	return out
}

// FloorCreate holds the optional arguments of Create.
type FloorCreate struct {
	Aliases []string
	Icon    *string
	Level   *int64
}

// Create creates a floor.
func (fr *FloorRegistry) Create(name string, o FloorCreate) (*FloorEntry, error) {
	now := fr.r.now()
	fr.mu.Lock()
	if id, ok := fr.byName[NormalizeName(name)]; ok {
		n := fr.floors[id].NormalizedName()
		fr.mu.Unlock()
		return nil, valueError("The name %s (%s) is already in use", name, n)
	}
	e := &FloorEntry{
		Aliases:    uniq(o.Aliases),
		FloorID:    generateID(name, func(s string) bool { _, ok := fr.floors[s]; return ok }),
		Icon:       o.Icon,
		Level:      o.Level,
		Name:       name,
		CreatedAt:  now,
		ModifiedAt: now,
	}
	fr.index(e)
	c := *e
	fr.mu.Unlock()
	fr.scheduleSave()
	fr.r.fire(EventFloorRegistryUpdated, "action", "create", "floor_id", e.FloorID)
	return &c, nil
}

// Delete deletes a floor; areas on it lose their floor (via the event).
func (fr *FloorRegistry) Delete(id string) error {
	fr.mu.Lock()
	if _, ok := fr.floors[id]; !ok {
		fr.mu.Unlock()
		return keyError(id)
	}
	fr.unindex(id)
	delete(fr.floors, id)
	fr.order = slices.DeleteFunc(fr.order, func(s string) bool { return s == id })
	fr.mu.Unlock()
	fr.r.fire(EventFloorRegistryUpdated, "action", "remove", "floor_id", id)
	fr.scheduleSave()
	return nil
}

// FloorUpdate holds the arguments of Update; unset fields are unchanged.
type FloorUpdate struct {
	Aliases Opt[[]string]
	Icon    Opt[*string]
	Level   Opt[*int64]
	Name    Opt[string]
}

// Update updates a floor.
func (fr *FloorRegistry) Update(id string, u FloorUpdate) (*FloorEntry, error) {
	now := fr.r.now()
	fr.mu.Lock()
	old, ok := fr.floors[id]
	if !ok {
		fr.mu.Unlock()
		return nil, keyError(id)
	}
	n := *old
	changed := false
	if v, ok := u.Aliases.Get(); ok && !sameSet(v, old.Aliases) {
		n.Aliases, changed = uniq(v), true
	}
	if v, ok := u.Icon.Get(); ok && !pyval.PtrEqual(v, old.Icon) {
		n.Icon, changed = v, true
	}
	if v, ok := u.Level.Get(); ok && !intEq(v, old.Level) {
		n.Level, changed = v, true
	}
	if v, ok := u.Name.Get(); ok && v != old.Name {
		n.Name, changed = v, true
	}
	if !changed {
		fr.mu.Unlock()
		c := *old
		return &c, nil
	}
	n.ModifiedAt = now
	if err := fr.replace(&n); err != nil {
		fr.mu.Unlock()
		return nil, err
	}
	fr.mu.Unlock()
	fr.scheduleSave()
	fr.r.fire(EventFloorRegistryUpdated, "action", "update", "floor_id", id)
	c := n
	return &c, nil
}

func intEq(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// Reorder sets the floor order; ids must list every floor exactly once.
func (fr *FloorRegistry) Reorder(ids []string) error {
	fr.mu.Lock()
	u := uniq(ids)
	if len(u) != len(ids) || !sameSet(u, fr.order) {
		fr.mu.Unlock()
		return valueError("The floor_ids list must contain all existing floor IDs exactly once")
	}
	fr.order = u
	fr.mu.Unlock()
	fr.scheduleSave()
	fr.r.fire(EventFloorRegistryUpdated, "action", "reorder")
	return nil
}

func (fr *FloorRegistry) scheduleSave() { fr.r.scheduleSave(fr.store, fr.dataToSave) }

func (fr *FloorRegistry) load() error {
	data, err := fr.store.Load()
	if err != nil {
		return err
	}
	fr.mu.Lock()
	defer fr.mu.Unlock()
	fr.init()
	if data == nil {
		return nil
	}
	return fr.decode(data)
}

func (fr *FloorRegistry) decode(data any) error {
	top, err := newFields(data)
	if err != nil {
		return err
	}
	for _, item := range top.list("floors") {
		f, err := newFields(item)
		if err != nil {
			return err
		}
		e := &FloorEntry{
			Aliases:    f.strSet("aliases"),
			Icon:       f.nstr("icon"),
			FloorID:    f.str("floor_id"),
			Name:       f.str("name"),
			Level:      f.nint("level"),
			CreatedAt:  f.time("created_at"),
			ModifiedAt: f.time("modified_at"),
		}
		if f.err != nil {
			return f.err
		}
		if _, dup := fr.floors[e.FloorID]; dup {
			fr.unindex(e.FloorID)
		}
		fr.index(e)
	}
	return top.err
}

func (fr *FloorRegistry) dataToSave() any {
	fr.mu.RLock()
	defer fr.mu.RUnlock()
	floors := &pyval.List{}
	for _, id := range fr.order {
		e := fr.floors[id]
		var level any
		if e.Level != nil {
			level = *e.Level
		}
		floors.Items = append(floors.Items, pyval.DictOf(
			"aliases", pyval.StrList(e.Aliases),
			"floor_id", e.FloorID,
			"icon", pyval.Ptr(e.Icon),
			"level", level,
			"name", e.Name,
			"created_at", isoTime(e.CreatedAt),
			"modified_at", isoTime(e.ModifiedAt),
		))
	}
	return pyval.DictOf("floors", floors)
}
