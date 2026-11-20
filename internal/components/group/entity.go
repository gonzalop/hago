package group

import (
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// member is GroupEntity: a helper group entity's member tracking, embedded
// next to the domain's entity base.
type member struct {
	hass *core.Hass
	self entity.Entity
	ids  []string
	// update is async_update_group_state, run with the attribute lock held.
	update func()
}

func (m *member) init(h *core.Hass, self entity.Entity, ids []string, update func()) {
	m.hass, m.self, m.ids, m.update = h, self, ids, update
	b := self.EntityBase()
	b.Attr.ShouldPoll = entity.Set(false)
	b.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf("entity_id", strList(ids)))
}

func strList(ids []string) *pyval.List {
	l := pyval.NewList()
	for _, id := range ids {
		l.Items = append(l.Items, id)
	}
	return l
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (m *member) UnrecordedAttributes() []string { return []string{"entity_id", "group_entities"} }

// added is async_added_to_hass: follow the members, and write the state
// once the instance starts.
func (m *member) added() {
	b := m.self.EntityBase()
	b.OnRemove(m.hass.TrackStateChangeEvent(m.ids, func(ev *core.Event) {
		b.SetContext(ev.Context)
		if m.hass.State().IsRunning() { // async_defer_or_update_ha_state
			m.refresh()
		}
	}))
	b.OnRemove(atStart(m.hass, m.refresh))
}

func (m *member) refresh() {
	m.self.EntityBase().Mutate(m.update)
	entity.WriteState(m.self)
}

// atStart is helpers/start.async_at_start: fn now if the instance is
// starting or running, else at homeassistant_start.
func atStart(h *core.Hass, fn func()) (cancel func()) {
	if h.State().IsRunning() {
		fn()
		return func() {}
	}
	return h.Bus.ListenOnce(core.EventHomeAssistantStart, func(*core.Event) { fn() })
}

// Preview is async_start_preview: cb gets the state and attributes now
// and on every member change, until cancel.
func (m *member) Preview(cb func(state string, attrs *pyval.Dict)) (cancel func()) {
	calc := func() {
		m.self.EntityBase().Mutate(m.update)
		cb(entity.CalculateState(m.self))
	}
	calc()
	return m.hass.TrackStateChangeEvent(m.ids, func(*core.Event) { calc() })
}

// memberStates are the states of the members that have one.
func (m *member) memberStates() []*core.State {
	var out []*core.State
	for _, id := range m.ids {
		if st := m.hass.States.Get(id); st != nil {
			out = append(out, st)
		}
	}
	return out
}

// anyAvailable is any(state != unavailable): false without members.
func anyAvailable(states []*core.State) bool {
	for _, st := range states {
		if st.State != entity.StateUnavailable {
			return true
		}
	}
	return false
}

// onOffState is the binary sensor and switch groups' state: unknown
// unless any (all, with all set) member is known, then whether any (all)
// is on. Python's all() of nothing is true.
func onOffState(states []*core.State, all bool) *bool {
	known := func(st *core.State) bool {
		return st.State != entity.StateUnknown && st.State != entity.StateUnavailable
	}
	on := func(st *core.State) bool { return st.State == entity.StateOn }
	if !mode(states, all, known) {
		return nil
	}
	v := mode(states, all, on)
	return &v
}

func mode(states []*core.State, all bool, pred func(*core.State) bool) bool {
	for _, st := range states {
		if pred(st) != all {
			return !all
		}
	}
	return all
}

// assumedFromMembers is _update_assumed_state_from_members.
func assumedFromMembers(states []*core.State) bool {
	for _, st := range states {
		if v, _ := st.Attributes.GetStr("assumed_state"); pyval.Truthy(v) {
			return true
		}
	}
	return false
}
