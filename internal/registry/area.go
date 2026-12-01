package registry

import (
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// AreaStorageKey is the area registry's storage key.
const AreaStorageKey = "core.area_registry"

const (
	areaVersion = 1
	areaMinor   = 9
)

// AreaEntry is an area.
type AreaEntry struct {
	Aliases             []string
	FloorID             *string
	HumidityEntityID    *string
	Icon                *string
	ID                  string
	Labels              []string
	Name                string
	Picture             *string
	TemperatureEntityID *string
	CreatedAt           time.Time
	ModifiedAt          time.Time
}

// NormalizedName is the name used for uniqueness checks.
func (e *AreaEntry) NormalizedName() string { return NormalizeName(e.Name) }

// AreaRegistry is helpers/area_registry.py.
type AreaRegistry struct {
	r     *Registries
	store *storage.Store

	mu      sync.RWMutex
	order   []string
	areas   map[string]*AreaEntry
	byName  map[string]string
	aliases map[string]map[string]bool
	floors  map[string]map[string]bool
	labels  map[string]map[string]bool
}

func (ar *AreaRegistry) init() {
	ar.order = nil
	ar.areas = map[string]*AreaEntry{}
	ar.byName = map[string]string{}
	ar.aliases = map[string]map[string]bool{}
	ar.floors = map[string]map[string]bool{}
	ar.labels = map[string]map[string]bool{}
}

func (ar *AreaRegistry) index(e *AreaEntry) {
	if _, ok := ar.areas[e.ID]; !ok {
		ar.order = append(ar.order, e.ID)
	}
	ar.areas[e.ID] = e
	ar.byName[e.NormalizedName()] = e.ID
	if e.FloorID != nil {
		addIndex(ar.floors, *e.FloorID, e.ID)
	}
	for _, l := range e.Labels {
		addIndex(ar.labels, l, e.ID)
	}
	for _, a := range e.Aliases {
		addIndex(ar.aliases, NormalizeName(a), e.ID)
	}
}

func (ar *AreaRegistry) unindex(id string) {
	e := ar.areas[id]
	delete(ar.byName, e.NormalizedName())
	for _, a := range e.Aliases {
		delIndex(ar.aliases, NormalizeName(a), id)
	}
	for _, l := range e.Labels {
		delIndex(ar.labels, l, id)
	}
	if e.FloorID != nil {
		delIndex(ar.floors, *e.FloorID, id)
	}
}

func (ar *AreaRegistry) copies(idx map[string]bool) []*AreaEntry {
	var out []*AreaEntry
	for _, id := range ar.order {
		if idx[id] {
			c := *ar.areas[id]
			out = append(out, &c)
		}
	}
	return out
}

// Get returns an area by id, or nil.
func (ar *AreaRegistry) Get(id string) *AreaEntry {
	ar.mu.RLock()
	defer ar.mu.RUnlock()
	if e := ar.areas[id]; e != nil {
		c := *e
		return &c
	}
	return nil
}

// GetByName returns the area with the same normalized name, or nil.
func (ar *AreaRegistry) GetByName(name string) *AreaEntry {
	ar.mu.RLock()
	id, ok := ar.byName[NormalizeName(name)]
	ar.mu.RUnlock()
	if !ok {
		return nil
	}
	return ar.Get(id)
}

// GetByAlias returns the areas with a matching alias.
func (ar *AreaRegistry) GetByAlias(alias string) []*AreaEntry {
	ar.mu.RLock()
	defer ar.mu.RUnlock()
	return ar.copies(ar.aliases[NormalizeName(alias)])
}

// ForFloor is async_entries_for_floor.
func (ar *AreaRegistry) ForFloor(floorID string) []*AreaEntry {
	ar.mu.RLock()
	defer ar.mu.RUnlock()
	return ar.copies(ar.floors[floorID])
}

// ForLabel is async_entries_for_label.
func (ar *AreaRegistry) ForLabel(labelID string) []*AreaEntry {
	ar.mu.RLock()
	defer ar.mu.RUnlock()
	return ar.copies(ar.labels[labelID])
}

// List returns all areas in order.
func (ar *AreaRegistry) List() []*AreaEntry {
	ar.mu.RLock()
	defer ar.mu.RUnlock()
	out := make([]*AreaEntry, 0, len(ar.order))
	for _, id := range ar.order {
		c := *ar.areas[id]
		out = append(out, &c)
	}
	return out
}

// GetOrCreate returns the area with this name, creating it if needed.
func (ar *AreaRegistry) GetOrCreate(name string) (*AreaEntry, error) {
	if a := ar.GetByName(name); a != nil {
		return a, nil
	}
	return ar.Create(name, AreaCreate{})
}

// AreaCreate holds the optional arguments of Create.
type AreaCreate struct {
	Aliases             []string
	FloorID             *string
	HumidityEntityID    *string
	Icon                *string
	Labels              []string
	Picture             *string
	TemperatureEntityID *string
}

// validateSensor is _validate_temperature_entity/_validate_humidity_entity.
func (ar *AreaRegistry) validateSensor(entityID, deviceClass, what string) error {
	st := ar.r.Hass.States.Get(entityID)
	if st == nil {
		return valueError("Entity %s does not exist", entityID)
	}
	dc, _ := st.Attributes.GetStr("device_class")
	if st.Domain != "sensor" || dc != deviceClass {
		return valueError("Entity %s is not a %s sensor", entityID, what)
	}
	return nil
}

// Create creates an area.
func (ar *AreaRegistry) Create(name string, o AreaCreate) (*AreaEntry, error) {
	if a := ar.GetByName(name); a != nil {
		return nil, valueError("The name %s (%s) is already in use", name, a.NormalizedName())
	}
	if o.HumidityEntityID != nil {
		if err := ar.validateSensor(*o.HumidityEntityID, "humidity", "humidity"); err != nil {
			return nil, err
		}
	}
	if o.TemperatureEntityID != nil {
		if err := ar.validateSensor(*o.TemperatureEntityID, "temperature", "temperature"); err != nil {
			return nil, err
		}
	}
	now := ar.r.now()
	ar.mu.Lock()
	if id, ok := ar.byName[NormalizeName(name)]; ok {
		n := ar.areas[id].NormalizedName()
		ar.mu.Unlock()
		return nil, valueError("The name %s (%s) is already in use", name, n)
	}
	e := &AreaEntry{
		Aliases:             uniq(o.Aliases),
		FloorID:             o.FloorID,
		HumidityEntityID:    o.HumidityEntityID,
		Icon:                o.Icon,
		ID:                  generateID(name, func(s string) bool { _, ok := ar.areas[s]; return ok }),
		Labels:              uniq(o.Labels),
		Name:                name,
		Picture:             o.Picture,
		TemperatureEntityID: o.TemperatureEntityID,
		CreatedAt:           now,
		ModifiedAt:          now,
	}
	ar.index(e)
	c := *e
	ar.mu.Unlock()
	ar.scheduleSave()
	ar.r.fire(EventAreaRegistryUpdated, "action", "create", "area_id", e.ID)
	return &c, nil
}

// Delete deletes an area, clearing it from devices and entities first.
func (ar *AreaRegistry) Delete(id string) error {
	if ar.Get(id) == nil {
		return keyError(id)
	}
	ar.r.Devices.ClearAreaID(id)
	ar.r.Entities.ClearAreaID(id)
	ar.mu.Lock()
	if _, ok := ar.areas[id]; !ok {
		ar.mu.Unlock()
		return keyError(id)
	}
	ar.unindex(id)
	delete(ar.areas, id)
	ar.order = slices.DeleteFunc(ar.order, func(s string) bool { return s == id })
	ar.mu.Unlock()
	ar.r.fire(EventAreaRegistryUpdated, "action", "remove", "area_id", id)
	ar.scheduleSave()
	return nil
}

// AreaUpdate holds the arguments of Update; unset fields are unchanged.
type AreaUpdate struct {
	Aliases             Opt[[]string]
	FloorID             Opt[*string]
	HumidityEntityID    Opt[*string]
	Icon                Opt[*string]
	Labels              Opt[[]string]
	Name                Opt[string]
	Picture             Opt[*string]
	TemperatureEntityID Opt[*string]
}

// Update updates an area. Like HA it fires an update event even when
// nothing changed.
func (ar *AreaRegistry) Update(id string, u AreaUpdate) (*AreaEntry, error) {
	e, err := ar.update(id, u, true)
	if err != nil {
		return nil, err
	}
	ar.r.fire(EventAreaRegistryUpdated, "action", "update", "area_id", id)
	return e, nil
}

func (ar *AreaRegistry) update(id string, u AreaUpdate, validate bool) (*AreaEntry, error) {
	// Held throughout: validation only reads the state machine.
	ar.mu.Lock()
	defer ar.mu.Unlock()
	old := ar.areas[id]
	if old == nil {
		return nil, keyError(id)
	}
	n := *old
	changed := false
	setStr := func(o Opt[*string], dst **string) bool {
		if v, ok := o.Get(); ok && !pyval.PtrEqual(v, *dst) {
			*dst, changed = v, true
			return true
		}
		return false
	}
	if v, ok := u.Aliases.Get(); ok && !sameSet(uniq(v), old.Aliases) {
		n.Aliases, changed = uniq(v), true
	}
	setStr(u.FloorID, &n.FloorID)
	if setStr(u.HumidityEntityID, &n.HumidityEntityID) && validate && n.HumidityEntityID != nil {
		if err := ar.validateSensor(*n.HumidityEntityID, "humidity", "humidity"); err != nil {
			return nil, err
		}
	}
	setStr(u.Icon, &n.Icon)
	if v, ok := u.Labels.Get(); ok && !sameSet(uniq(v), old.Labels) {
		n.Labels, changed = uniq(v), true
	}
	setStr(u.Picture, &n.Picture)
	if setStr(u.TemperatureEntityID, &n.TemperatureEntityID) && validate && n.TemperatureEntityID != nil {
		if err := ar.validateSensor(*n.TemperatureEntityID, "temperature", "temperature"); err != nil {
			return nil, err
		}
	}
	if v, ok := u.Name.Get(); ok && v != old.Name {
		n.Name, changed = v, true
	}
	if !changed {
		c := *old
		return &c, nil
	}
	n.ModifiedAt = ar.r.now()
	if nn := n.NormalizedName(); nn != old.NormalizedName() {
		if _, used := ar.byName[nn]; used {
			return nil, valueError("The name %s (%s) is already in use", n.Name, nn)
		}
	}
	ar.unindex(id)
	ar.index(&n)
	ar.scheduleSave()
	c := n
	return &c, nil
}

// Reorder sets the area order; ids must list every area exactly once.
func (ar *AreaRegistry) Reorder(ids []string) error {
	ar.mu.Lock()
	u := uniq(ids)
	if len(u) != len(ids) || !sameSet(u, ar.order) {
		ar.mu.Unlock()
		return valueError("The area_ids list must contain all existing area IDs exactly once")
	}
	ar.order = u
	ar.mu.Unlock()
	ar.scheduleSave()
	ar.r.fire(EventAreaRegistryUpdated, "action", "reorder", "area_id", nil)
	return nil
}

func (ar *AreaRegistry) clearLabelID(labelID string) {
	ar.mu.Lock()
	var updated []string
	idx := ar.labels[labelID]
	if len(idx) > 0 {
		now := ar.r.now()
		for _, id := range ar.order {
			if !idx[id] {
				continue
			}
			old := ar.areas[id]
			if old == nil || !slices.Contains(old.Labels, labelID) {
				continue
			}
			n := *old
			n.Labels = without(old.Labels, labelID)
			n.ModifiedAt = now
			ar.unindex(id)
			ar.index(&n)
			updated = append(updated, id)
		}
	}
	ar.mu.Unlock()
	if len(updated) > 0 {
		ar.scheduleSave()
		for _, id := range updated {
			ar.r.fire(EventAreaRegistryUpdated, "action", "update", "area_id", id)
		}
	}
}

// setupListeners is _async_setup_cleanup.
func (ar *AreaRegistry) setupListeners() {
	ar.r.listen(EventFloorRegistryUpdated, func(d *pyval.Dict) {
		for _, a := range ar.ForFloor(d.Str("floor_id")) {
			_, _ = ar.Update(a.ID, AreaUpdate{FloorID: Null()})
		}
	}, "remove")
	ar.r.listen(EventLabelRegistryUpdated, func(d *pyval.Dict) {
		ar.clearLabelID(d.Str("label_id"))
	}, "remove")
	ar.r.listen(EventEntityRegistryUpdated, func(d *pyval.Dict) {
		oldID := dataNstr(d, "old_entity_id")
		if oldID == nil {
			return
		}
		newID := d.Str("entity_id")
		for _, a := range ar.List() {
			hum := pyval.PtrEqual(a.HumidityEntityID, oldID)
			temp := pyval.PtrEqual(a.TemperatureEntityID, oldID)
			if !hum && !temp {
				continue
			}
			var u AreaUpdate
			if hum {
				u.HumidityEntityID = Str(newID)
			}
			if temp {
				u.TemperatureEntityID = Str(newID)
			}
			// The renamed entity's state may not exist yet under its new id.
			if _, err := ar.update(a.ID, u, false); err == nil {
				ar.r.fire(EventAreaRegistryUpdated, "action", "update", "area_id", a.ID)
			}
		}
	}, "update")
}

func (ar *AreaRegistry) scheduleSave() { ar.r.scheduleSave(ar.store, ar.dataToSave) }

func (ar *AreaRegistry) load() error {
	data, err := ar.store.Load()
	if err != nil {
		return err
	}
	ar.mu.Lock()
	defer ar.mu.Unlock()
	ar.init()
	if data == nil {
		return nil
	}
	return ar.decode(data)
}

func (ar *AreaRegistry) decode(data any) error {
	top, err := newFields(data)
	if err != nil {
		return err
	}
	for _, item := range top.list("areas") {
		f, err := newFields(item)
		if err != nil {
			return err
		}
		e := &AreaEntry{
			Aliases:             f.strSet("aliases"),
			FloorID:             f.nstr("floor_id"),
			HumidityEntityID:    f.nstr("humidity_entity_id"),
			Icon:                f.nstr("icon"),
			ID:                  f.str("id"),
			Labels:              f.strSet("labels"),
			Name:                f.str("name"),
			Picture:             f.nstr("picture"),
			TemperatureEntityID: f.nstr("temperature_entity_id"),
			CreatedAt:           f.time("created_at"),
			ModifiedAt:          f.time("modified_at"),
		}
		if f.err != nil {
			return f.err
		}
		if _, dup := ar.areas[e.ID]; dup {
			ar.unindex(e.ID)
		}
		ar.index(e)
	}
	return top.err
}

func (ar *AreaRegistry) dataToSave() any {
	ar.mu.RLock()
	defer ar.mu.RUnlock()
	areas := &pyval.List{}
	for _, id := range ar.order {
		e := ar.areas[id]
		areas.Items = append(areas.Items, pyval.DictOf(
			"aliases", pyval.StrList(e.Aliases),
			"floor_id", pyval.Ptr(e.FloorID),
			"humidity_entity_id", pyval.Ptr(e.HumidityEntityID),
			"icon", pyval.Ptr(e.Icon),
			"id", e.ID,
			"labels", pyval.StrList(e.Labels),
			"name", e.Name,
			"picture", pyval.Ptr(e.Picture),
			"temperature_entity_id", pyval.Ptr(e.TemperatureEntityID),
			"created_at", isoTime(e.CreatedAt),
			"modified_at", isoTime(e.ModifiedAt),
		))
	}
	return pyval.DictOf("areas", areas)
}
