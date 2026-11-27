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
	// preview is _is_preview.
	preview bool
	// features is async_update_supported_features (nil: nothing to do),
	// run with the attribute lock held; st is nil when the member went.
	features func(id string, st *core.State)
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
	m.initFeatures()
	b.OnRemove(m.hass.TrackStateChangeEvent(m.ids, func(ev *core.Event) {
		b.SetContext(ev.Context)
		m.eventFeatures(ev)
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
	m.preview = true
	m.initFeatures()
	calc := func(ev *core.Event) {
		m.self.EntityBase().Mutate(m.update)
		// HA updates the features after the state here.
		m.eventFeatures(ev)
		cb(entity.CalculateState(m.self))
	}
	calc(nil)
	return m.hass.TrackStateChangeEvent(m.ids, calc)
}

// initFeatures runs features for the members that have a state.
func (m *member) initFeatures() {
	if m.features == nil {
		return
	}
	m.self.EntityBase().Mutate(func() {
		for _, id := range m.ids {
			if st := m.hass.States.Get(id); st != nil {
				m.features(id, st)
			}
		}
	})
}

// eventFeatures runs features for a member's state change.
func (m *member) eventFeatures(ev *core.Event) {
	if m.features == nil || ev == nil {
		return
	}
	id, _ := ev.Data.GetStr("entity_id")
	ns, _ := ev.Data.GetStr("new_state")
	st, _ := ns.(*core.State)
	s, _ := id.(string)
	m.self.EntityBase().Mutate(func() { m.features(s, st) })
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

// mode is any() (all() with all set) of pred over xs.
func mode[T any](xs []T, all bool, pred func(T) bool) bool {
	for _, x := range xs {
		if pred(x) != all {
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

// UnrecordedAttributes implements entity.UnrecordedAttributes: the
// domain's and the group's (GroupEntity's _unrecorded_attributes).
func (g *LightGroup) UnrecordedAttributes() []string {
	return append(g.Entity.UnrecordedAttributes(), g.member.UnrecordedAttributes()...)
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (g *SensorGroup) UnrecordedAttributes() []string {
	return append(g.Entity.UnrecordedAttributes(), g.member.UnrecordedAttributes()...)
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (g *CoverGroup) UnrecordedAttributes() []string {
	return append(g.Entity.UnrecordedAttributes(), g.member.UnrecordedAttributes()...)
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (g *EventGroup) UnrecordedAttributes() []string {
	return append(g.Entity.UnrecordedAttributes(), g.member.UnrecordedAttributes()...)
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (g *FanGroup) UnrecordedAttributes() []string {
	return append(g.Entity.UnrecordedAttributes(), g.member.UnrecordedAttributes()...)
}
