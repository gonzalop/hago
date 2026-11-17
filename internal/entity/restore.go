package entity

import (
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

// Restore state (helpers/restore_state.py).
const (
	RestoreStorageKey     = "core.restore_state"
	RestoreStorageVersion = 1
	// StateDumpInterval is how often the states are saved.
	StateDumpInterval = 15 * time.Minute
	// StateExpiration is how long the stored state of an entity that no
	// longer exists is kept.
	StateExpiration = 7 * 24 * time.Hour
)

// Restore marks an entity as a RestoreEntity: embed it next to Base. Its
// state is saved periodically and at shutdown, and Base.LastState returns
// the state saved by the previous run.
type Restore struct{}

func (Restore) restoreEntity() {}

type restorer interface{ restoreEntity() }

// ExtraStoredData is entity specific data saved with the state
// (ExtraStoredData.as_dict).
type ExtraStoredData interface {
	AsDict() *pyval.Dict
}

// RestoredExtraData is extra data loaded from storage.
type RestoredExtraData struct{ JSON *pyval.Dict }

// AsDict implements ExtraStoredData.
func (r *RestoredExtraData) AsDict() *pyval.Dict { return r.JSON }

// ExtraRestoreStater is implemented by restore entities that save extra
// data (extra_restore_state_data). It runs under the attribute lock.
type ExtraRestoreStater interface {
	ExtraRestoreStateData() (ExtraStoredData, error)
}

// StoredState is a saved state. EntityRegistryID is "" for an entity
// without a registry entry.
type StoredState struct {
	State            *core.State
	ExtraData        ExtraStoredData
	LastSeen         time.Time
	EntityRegistryID string
}

// AsDict is StoredState.as_dict.
func (s *StoredState) AsDict() *pyval.Dict {
	var extra, regID any
	if s.ExtraData != nil {
		extra = s.ExtraData.AsDict()
	}
	if s.EntityRegistryID != "" {
		regID = s.EntityRegistryID
	}
	// HA writes the state as its cached compact JSON (json_fragment).
	var st any = s.State.AsDict()
	if b, err := s.State.JSON(); err == nil {
		st = pyval.RawJSON(b)
	}
	return pyval.DictOf("state", st, "extra_data", extra, "last_seen", core.IsoFormat(s.LastSeen), "entity_registry_id", regID)
}

// storedStateFromDict is StoredState.from_dict; hasRegID reports whether
// the item has the entity_registry_id key.
func storedStateFromDict(d *pyval.Dict, now time.Time) (s *StoredState, hasRegID bool, err error) {
	sv, _ := d.GetStr("state")
	sd, _ := sv.(*pyval.Dict)
	st, err := core.StateFromDict(sd, now)
	if err != nil || st == nil {
		return nil, false, errors.Join(err, errors.New("invalid stored state"))
	}
	s = &StoredState{State: st}
	if ev, _ := d.GetStr("extra_data"); ev != nil {
		if ed, ok := ev.(*pyval.Dict); ok && ed.Len() > 0 {
			s.ExtraData = &RestoredExtraData{JSON: ed}
		}
	}
	ls, _ := d.GetStr("last_seen")
	lss, _ := ls.(string)
	if s.LastSeen, _ = core.ParseDatetime(lss); s.LastSeen.IsZero() {
		return nil, false, fmt.Errorf("invalid last_seen %q", lss)
	}
	rv, hasRegID := d.GetStr("entity_registry_id")
	s.EntityRegistryID, _ = rv.(string)
	return s, hasRegID, nil
}

// omap is a map that iterates in insertion order, like a Python dict.
type omap[V any] struct {
	m   map[string]oval[V]
	seq uint64
}

type oval[V any] struct {
	v   V
	seq uint64
}

func (o *omap[V]) get(k string) (V, bool) {
	e, ok := o.m[k]
	return e.v, ok
}

// set replaces the value in place or appends a new key.
func (o *omap[V]) set(k string, v V) {
	if o.m == nil {
		o.m = map[string]oval[V]{}
	}
	if e, ok := o.m[k]; ok {
		o.m[k] = oval[V]{v, e.seq}
		return
	}
	o.seq++
	o.m[k] = oval[V]{v, o.seq}
}

func (o *omap[V]) del(k string) { delete(o.m, k) }

func (o *omap[V]) keys() []string {
	out := make([]string, 0, len(o.m))
	for k := range o.m {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return o.m[out[i]].seq < o.m[out[j]].seq })
	return out
}

// restoreData is RestoreStateData.
type restoreData struct {
	m     *Manager
	store *storage.Store

	mu         sync.Mutex
	byEntityID omap[*StoredState]
	byRegID    omap[*StoredState]
	entities   omap[Entity]
	loaded     bool
}

func newRestoreData(m *Manager) *restoreData {
	return &restoreData{m: m, store: storage.New(m.hass, RestoreStorageVersion, 1, RestoreStorageKey, storage.Options{})}
}

// LoadRestoreState loads the states saved by the previous run and sets up
// saving them (restore_state.async_load). With loadEmpty nothing is read
// and nothing is ever written.
func (m *Manager) LoadRestoreState(loadEmpty bool) error {
	r := m.restore
	r.mu.Lock()
	if r.loaded {
		r.mu.Unlock()
		return nil
	}
	r.loaded = true
	r.mu.Unlock()
	var items []any
	if loadEmpty {
		r.store.MakeReadOnly()
	} else {
		data, err := r.store.Load()
		var unsupported *storage.UnsupportedVersionError
		switch {
		case errors.As(err, &unsupported):
			return err
		case err != nil:
			m.log.Error("Error loading last states", "error", err)
		default:
			if l, ok := data.(*pyval.List); ok {
				items = l.Items
			}
		}
	}
	r.loadStoredStates(items)
	atStart(m.hass, r.setupDump)
	_, _ = m.hass.Bus.Listen(registry.EventEntityRegistryUpdated, r.entryCreated, func(d *pyval.Dict) bool {
		return str(d, "action") == "create"
	})
	return nil
}

// atStart runs fn now if the instance is running, else at
// homeassistant_start (start.async_at_start).
func atStart(h *core.Hass, fn func()) {
	if h.State().IsRunning() {
		fn()
		return
	}
	h.Bus.ListenOnce(core.EventHomeAssistantStart, func(*core.Event) { fn() })
}

func (r *restoreData) loadStoredStates(items []any) {
	now := r.m.hass.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.byEntityID, r.byRegID = omap[*StoredState]{}, omap[*StoredState]{}
	for _, it := range items {
		d, ok := it.(*pyval.Dict)
		if !ok {
			continue
		}
		sv, _ := d.GetStr("state")
		sd, _ := sv.(*pyval.Dict)
		if sd == nil || !core.ValidEntityID(str(sd, "entity_id")) {
			continue
		}
		s, hasRegID, err := storedStateFromDict(d, now)
		if err != nil {
			r.m.log.Warn("Ignoring stored state", "entity_id", str(sd, "entity_id"), "error", err)
			continue
		}
		id := s.State.EntityID
		if !hasRegID {
			if e := r.m.reg.Entities.Get(id); e != nil {
				s.EntityRegistryID = e.ID
			}
		}
		if s.EntityRegistryID != "" {
			r.byRegID.set(s.EntityRegistryID, s)
		} else {
			r.byEntityID.set(id, s)
		}
	}
}

// entryCreated indexes a state stored by entity id by the registry entry
// created for it (_async_entity_registry_entry_created).
func (r *restoreData) entryCreated(ev *core.Event) {
	id := str(ev.Data, "entity_id")
	entry := r.m.reg.Entities.Get(id)
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.byEntityID.get(id)
	if !ok || entry == nil {
		return
	}
	if _, ok := r.byRegID.get(entry.ID); ok {
		return
	}
	r.byEntityID.del(id)
	s.EntityRegistryID = entry.ID
	r.byRegID.set(entry.ID, s)
}

// storedState is async_get_stored_state.
func (r *restoreData) storedState(entityID string) *StoredState {
	entry := r.m.reg.Entities.Get(entityID)
	r.mu.Lock()
	defer r.mu.Unlock()
	if entry == nil {
		if s, ok := r.byEntityID.get(entityID); ok {
			c := *s
			return &c
		}
		return nil
	}
	s, _ := r.byRegID.get(entry.ID)
	if s != nil && s.State.EntityID != entityID {
		// The entity id was changed after the state was stored.
		old := s.State
		st, err := core.NewState(entityID, old.State, old.Attributes, old.LastChanged, old.LastReported(), old.LastUpdated, old.Context, r.m.hass.Now())
		if err == nil {
			s.State = st
		}
	}
	if s == nil {
		return nil
	}
	c := *s
	return &c
}

func extraRestoreData(e Entity) (ExtraStoredData, error) {
	x, ok := e.(ExtraRestoreStater)
	if !ok {
		return nil, nil
	}
	b := e.EntityBase()
	b.attrMu.Lock()
	defer b.attrMu.Unlock()
	return x.ExtraRestoreStateData()
}

func registryID(e Entity) string {
	if entry := e.EntityBase().RegistryEntry(); entry != nil {
		return entry.ID
	}
	return ""
}

// storedStates is async_get_stored_states: the states of the restore
// entities, then the unexpired stored states of entities not in this run.
func (r *restoreData) storedStates() []*StoredState {
	now := r.m.hass.Now()
	current := map[string]*core.State{}
	for _, s := range r.m.hass.States.All() {
		if v, ok := s.Attributes.GetStr(AttrRestored); ok && pyval.Truthy(v) {
			continue
		}
		current[s.EntityID] = s
	}
	r.mu.Lock()
	type ent struct {
		id string
		e  Entity
	}
	var ents []ent
	for _, id := range r.entities.keys() {
		e, _ := r.entities.get(id)
		ents = append(ents, ent{id, e})
	}
	r.mu.Unlock()

	var out []*StoredState
	currentRegIDs := map[string]bool{}
	for _, x := range ents {
		st, ok := current[x.id]
		if !ok {
			continue
		}
		regID := registryID(x.e)
		if regID != "" {
			currentRegIDs[regID] = true
		}
		extra, err := extraRestoreData(x.e)
		if err != nil {
			r.m.log.Error("Error getting extra restore state data for "+x.id, "error", err)
			continue
		}
		out = append(out, &StoredState{State: st, ExtraData: extra, LastSeen: now, EntityRegistryID: regID})
	}
	expiration := now.Add(-StateExpiration)
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range r.byRegID.keys() {
		s, _ := r.byRegID.get(k)
		if currentRegIDs[k] || s.LastSeen.Before(expiration) {
			continue
		}
		out = append(out, s)
	}
	for _, k := range r.byEntityID.keys() {
		s, _ := r.byEntityID.get(k)
		if _, ok := current[k]; ok || s.LastSeen.Before(expiration) {
			continue
		}
		out = append(out, s)
	}
	return out
}

// DumpStates saves the current states now (async_dump_states).
func (m *Manager) DumpStates() {
	r := m.restore
	states := r.storedStates()
	items := pyval.NewList()
	for _, s := range states {
		items.Items = append(items.Items, s.AsDict())
	}
	if err := r.store.Save(items); err != nil {
		m.log.Error("Error saving current states", "error", err)
	}
}

// setupDump dumps the states now, every StateDumpInterval and at stop
// (async_setup_dump).
func (r *restoreData) setupDump() {
	r.m.DumpStates()
	cancel := r.m.hass.TrackTimeInterval(StateDumpInterval, func(time.Time) { r.m.DumpStates() })
	r.m.hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) {
		cancel()
		r.m.DumpStates()
	})
}

// entityAdded is async_restore_entity_added.
func (r *restoreData) entityAdded(id string, e Entity) {
	r.mu.Lock()
	r.entities.set(id, e)
	r.mu.Unlock()
}

// entityRemoved is async_restore_entity_removed: the last state is kept
// so that the entity can restore it if re-added while running. The state
// goes through JSON to match what is loaded from storage.
func (r *restoreData) entityRemoved(id string, st *core.State, extra ExtraStoredData, regID string) {
	var stored *StoredState
	if st != nil {
		if b, err := st.JSON(); err == nil {
			if v, err := pyval.FromJSON(b); err == nil {
				d, _ := v.(*pyval.Dict)
				st, _ = core.StateFromDict(d, r.m.hass.Now())
			}
		}
	}
	if st != nil {
		stored = &StoredState{State: st, ExtraData: extra, LastSeen: r.m.hass.Now(), EntityRegistryID: regID}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if stored != nil {
		if regID == "" {
			r.byEntityID.set(id, stored)
		} else {
			r.byRegID.set(regID, stored)
		}
	}
	r.entities.del(id)
}

// entityMoved is async_restore_entity_moved.
func (r *restoreData) entityMoved(e Entity, oldID, newID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.entities.get(oldID); ok && cur == e {
		r.entities.del(oldID)
		r.entities.set(newID, e)
	}
}

// restoreAdded registers a restore entity once added
// (RestoreEntity.async_internal_added_to_hass).
func (b *Base) restoreAdded(e Entity) {
	if _, ok := e.(restorer); !ok {
		return
	}
	b.mu.Lock()
	p, id := b.platform, b.entityID
	b.restoreRegID = ""
	if b.registryEntry != nil {
		b.restoreRegID = b.registryEntry.ID
	}
	b.mu.Unlock()
	p.m.restore.entityAdded(id, e)
}

// restoreWillRemove saves the state of a restore entity being removed
// (RestoreEntity.async_internal_will_remove_from_hass).
func (b *Base) restoreWillRemove(e Entity) {
	if _, ok := e.(restorer); !ok {
		return
	}
	b.mu.Lock()
	p, id, regID := b.platform, b.entityID, b.restoreRegID
	b.mu.Unlock()
	if p == nil {
		return
	}
	var st *core.State
	extra, err := extraRestoreData(e)
	if err != nil {
		p.m.log.Error("Error getting extra restore state data for "+id, "error", err)
		extra = nil
	} else {
		st = p.hass.States.Get(id)
	}
	p.m.restore.entityRemoved(id, st, extra, regID)
}

func (b *Base) storedState() *StoredState {
	b.mu.Lock()
	p, id := b.platform, b.entityID
	b.mu.Unlock()
	if p == nil || id == "" {
		if p != nil {
			p.m.log.Warn("Cannot get last state. Entity not added to hass")
		}
		return nil
	}
	return p.m.restore.storedState(id)
}

// LastState returns the entity's state saved by the previous run
// (async_get_last_state), or nil.
func (b *Base) LastState() *core.State {
	if s := b.storedState(); s != nil {
		return s.State
	}
	return nil
}

// LastExtraData returns the entity's extra data saved by the previous run
// (async_get_last_extra_data), or nil.
func (b *Base) LastExtraData() ExtraStoredData {
	if s := b.storedState(); s != nil {
		return s.ExtraData
	}
	return nil
}
