package group

import (
	"context"

	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// ValveGroup is group/valve.py's ValveGroup.
type ValveGroup struct {
	valve.Entity
	member
	// valves are the members supporting each key's features.
	valves [3]map[string]bool
}

func newValveGroup(h *core.Hass, uid *string, name string, ids []string) *ValveGroup {
	e := &ValveGroup{}
	for i := range 3 {
		e.valves[i] = map[string]bool{}
	}
	e.init(h, e, ids, e.updateGroup)
	e.features = e.updateFeatures
	named(&e.Base, uid, name)
	e.AttrIsOpening, e.AttrIsClosing = new(false), new(false)
	e.AttrReportsPosition = new(false)
	return e
}

// AddedToHass implements entity.AddedToHass.
func (e *ValveGroup) AddedToHass(context.Context) error { e.added(); return nil }

func (e *ValveGroup) updateFeatures(id string, st *core.State) {
	var f int64
	if st != nil {
		v, _ := st.Attributes.GetStr("supported_features")
		f, _ = v.(int64)
	}
	set := func(m map[string]bool, mask int64) {
		if st != nil && f&mask != 0 {
			m[id] = true
		} else {
			delete(m, id)
		}
	}
	set(e.valves[keyOpenClose], valve.FeatureOpen|valve.FeatureClose)
	set(e.valves[keyStop], valve.FeatureStop)
	set(e.valves[keyPosition], valve.FeatureSetPosition)
}

func (e *ValveGroup) forwardTo(ctx context.Context, set map[string]bool, service string, extra ...any) error {
	var ids *pyval.List
	e.Mutate(func() { ids = sortedIDs(set) })
	data := pyval.DictOf(append([]any{"entity_id", ids}, extra...)...)
	return e.call(ctx, valve.Domain, service, data)
}

// OpenValve implements valve.Opener.
func (e *ValveGroup) OpenValve(ctx context.Context) error {
	return e.forwardTo(ctx, e.valves[keyOpenClose], valve.ServiceOpen)
}

// HandleOpenValve implements valve.OpenHandler: forward open_valve to members
// instead of calling set_valve_position(100) on only positional members.
func (e *ValveGroup) HandleOpenValve(ctx context.Context) error {
	return e.OpenValve(ctx)
}

// CloseValve implements valve.Closer.
func (e *ValveGroup) CloseValve(ctx context.Context) error {
	return e.forwardTo(ctx, e.valves[keyOpenClose], valve.ServiceClose)
}

// HandleCloseValve implements valve.CloseHandler: forward close_valve to
// members instead of calling set_valve_position(0) on only positional members.
func (e *ValveGroup) HandleCloseValve(ctx context.Context) error {
	return e.CloseValve(ctx)
}

// SetValvePosition implements valve.PositionSetter.
func (e *ValveGroup) SetValvePosition(ctx context.Context, position int64) error {
	return e.forwardTo(ctx, e.valves[keyPosition], valve.ServiceSetPosition, valve.AttrPosition, position)
}

// StopValve implements valve.Stopper.
func (e *ValveGroup) StopValve(ctx context.Context) error {
	return e.forwardTo(ctx, e.valves[keyStop], valve.ServiceStop)
}

func (e *ValveGroup) updateGroup() {
	states := e.memberStates()
	e.Attr.Available = entity.Set(anyAvailable(states))

	closed, closing, opening, reportsPos := true, false, false, false
	valid := false
	e.Attr.AssumedState = assumedFromMembers(states)
	for _, st := range states {
		if v, _ := st.Attributes.GetStr(valve.AttrCurrentPosition); v != nil {
			reportsPos = true
		}
		if st.State != entity.StateUnknown && st.State != entity.StateUnavailable {
			valid = true
		}
		switch st.State {
		case valve.StateOpen:
			closed = false
		case valve.StateClosing:
			closing = true
		case valve.StateOpening:
			opening = true
		}
	}
	e.AttrIsClosed, e.AttrIsClosing, e.AttrIsOpening = &closed, &closing, &opening
	e.AttrReportsPosition = &reportsPos
	if !valid {
		e.AttrIsClosed = nil
	}

	if v := reduceAttr(states, valve.AttrCurrentPosition, nil, meanInt); v != nil {
		if f, ok := toFloat(v); ok {
			p := int64(f)
			e.AttrCurrentValvePosition = &p
		} else {
			e.AttrCurrentValvePosition = nil
		}
	} else {
		e.AttrCurrentValvePosition = nil
	}

	var sf int64
	if len(e.valves[keyOpenClose]) > 0 {
		sf |= valve.FeatureOpen | valve.FeatureClose
	}
	if len(e.valves[keyStop]) > 0 {
		sf |= valve.FeatureStop
	}
	if len(e.valves[keyPosition]) > 0 {
		sf |= valve.FeatureSetPosition
	}
	e.Attr.SupportedFeatures = &sf
}
