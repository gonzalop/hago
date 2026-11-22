package entity

import (
	"maps"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// TargetStateChanged is TargetStateChangedData: States are the targeted
// entities' states as of Event (nil for none). It is only valid during
// the callback.
type TargetStateChanged struct {
	Event    *core.Event
	EntityID string
	Targeted IDSet
	States   map[string]*core.State
}

// TargetUpdateFunc is on_entities_update: the added and removed entity
// ids and the states of all targeted entities (valid during the call).
type TargetUpdateFunc func(added, removed IDSet, states map[string]*core.State)

// TrackTarget is async_track_target_selector_state_change_event: action
// gets the state changes of the entities target references directly or
// indirectly (filtered), resolved again on entity, device and area
// registry updates. Calls are serialized; action and update run without
// the tracker's lock held.
func (m *Manager) TrackTarget(target *pyval.Dict, action func(*TargetStateChanged), filter func(IDSet) IDSet,
	update TargetUpdateFunc, primaryOnly bool) (func(), error) {
	sel := NewTargetSelection(target)
	if !sel.HasAnyTarget() {
		return nil, &core.HomeAssistantError{Msg: "Target selector " + pyval.Str(target) + " does not have any selectors defined"}
	}
	if filter == nil {
		filter = func(s IDSet) IDSet { return s }
	}
	t := &targetTracker{m: m, sel: sel, action: action, filter: filter, update: update, primaryOnly: primaryOnly,
		states: map[string]*core.State{}}
	t.subscribe()
	h := m.hass
	for _, ev := range []string{registry.EventEntityRegistryUpdated, registry.EventDeviceRegistryUpdated,
		registry.EventAreaRegistryUpdated} {
		remove, err := h.Bus.Listen(ev, func(*core.Event) { t.subscribe() }, nil)
		if err != nil {
			t.unsubscribe()
			return nil, err
		}
		t.mu.Lock()
		t.regUnsubs = append(t.regUnsubs, remove)
		t.mu.Unlock()
	}
	return t.unsubscribe, nil
}

// targetTracker is TargetStateChangeTracker.
type targetTracker struct {
	m           *Manager
	sel         *TargetSelection
	action      func(*TargetStateChanged)
	filter      func(IDSet) IDSet
	update      TargetUpdateFunc
	primaryOnly bool

	// run serializes the callbacks.
	run       sync.Mutex
	mu        sync.Mutex
	tracked   IDSet
	states    map[string]*core.State
	unsub     func()
	regUnsubs []func()
	done      bool
}

func (t *targetTracker) referenced() IDSet {
	return t.filter(t.m.ExtractReferenced(t.sel, false, t.primaryOnly).All())
}

// subscribe is _apply_entities_update.
func (t *targetTracker) subscribe() {
	t.run.Lock()
	defer t.run.Unlock()
	tracked := t.referenced()
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return
	}
	previous := t.tracked
	t.tracked = tracked
	states := map[string]*core.State{}
	for id := range tracked {
		if st, ok := t.states[id]; ok {
			states[id] = st
		} else {
			states[id] = t.m.hass.States.Get(id)
		}
	}
	t.states = states
	t.mu.Unlock()
	if t.update != nil {
		added, removed := IDSet{}, IDSet{}
		for id := range tracked {
			if _, ok := previous[id]; !ok {
				added[id] = struct{}{}
			}
		}
		for id := range previous {
			if _, ok := tracked[id]; !ok {
				removed[id] = struct{}{}
			}
		}
		if len(added) > 0 || len(removed) > 0 {
			t.update(added, removed, maps.Clone(states))
		}
	}
	ids := sorted(tracked)
	unsub := t.m.hass.TrackStateChangeEvent(ids, func(ev *core.Event) {
		id, _ := ev.Data.GetStr("entity_id")
		eid, _ := id.(string)
		t.run.Lock()
		defer t.run.Unlock()
		t.mu.Lock()
		if t.done || !slices.Contains(ids, eid) || t.tracked == nil {
			t.mu.Unlock()
			return
		}
		if _, ok := t.tracked[eid]; !ok {
			t.mu.Unlock()
			return
		}
		st, _ := ev.Data.GetStr("new_state")
		ns, _ := st.(*core.State)
		t.states[eid] = ns
		data := &TargetStateChanged{Event: ev, EntityID: eid, Targeted: maps.Clone(t.tracked), States: maps.Clone(t.states)}
		t.mu.Unlock()
		t.action(data)
	})
	t.mu.Lock()
	previousUnsub := t.unsub
	t.unsub = unsub
	if t.done {
		t.unsub = nil
		t.mu.Unlock()
		unsub()
		return
	}
	t.mu.Unlock()
	if previousUnsub != nil {
		previousUnsub()
	}
}

func (t *targetTracker) unsubscribe() {
	t.mu.Lock()
	t.done = true
	regs := t.regUnsubs
	t.regUnsubs = nil
	unsub := t.unsub
	t.unsub = nil
	t.mu.Unlock()
	for _, r := range regs {
		r()
	}
	if unsub != nil {
		unsub()
	}
}

// DeviceClassOrUndefined is entity.get_device_class_or_undefined: the
// state's device_class attribute, else the registry entry's; ok is false
// for an unknown entity (Undefined).
func (m *Manager) DeviceClassOrUndefined(entityID string) (class any, ok bool) {
	if st := m.hass.States.Get(entityID); st != nil {
		v, _ := st.Attributes.GetStr("device_class")
		return v, true
	}
	e := m.reg.Entities.Get(entityID)
	if e == nil {
		return nil, false
	}
	if e.DeviceClass != nil {
		return *e.DeviceClass, true
	}
	if e.OriginalDeviceClass != nil {
		return *e.OriginalDeviceClass, true
	}
	return nil, true
}
