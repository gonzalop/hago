package group

import (
	"context"
	"slices"

	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// The member sets of a cover group (KEY_OPEN_CLOSE, KEY_STOP,
// KEY_POSITION).
const (
	keyOpenClose = iota
	keyStop
	keyPosition
)

// CoverGroup is group/cover.py's CoverGroup.
type CoverGroup struct {
	cover.Entity
	member
	// covers and tilts are the members supporting each key's features.
	covers, tilts [3]map[string]bool
}

func newCoverGroup(h *core.Hass, uid *string, name string, ids []string) *CoverGroup {
	e := &CoverGroup{}
	for i := range 3 {
		e.covers[i], e.tilts[i] = map[string]bool{}, map[string]bool{}
	}
	e.init(h, e, ids, e.updateGroup)
	e.features = e.updateFeatures
	named(&e.Base, uid, name)
	e.AttrIsOpening, e.AttrIsClosing = new(false), new(false)
	e.AttrCurrentCoverPosition = int64(100)
	return e
}

// AddedToHass implements entity.AddedToHass.
func (e *CoverGroup) AddedToHass(context.Context) error { e.added(); return nil }

// updateFeatures is async_update_supported_features.
func (e *CoverGroup) updateFeatures(id string, st *core.State) {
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
	set(e.covers[keyOpenClose], cover.FeatureOpen|cover.FeatureClose)
	set(e.covers[keyStop], cover.FeatureStop)
	set(e.covers[keyPosition], cover.FeatureSetPosition)
	set(e.tilts[keyOpenClose], cover.FeatureOpenTilt|cover.FeatureCloseTilt)
	set(e.tilts[keyStop], cover.FeatureStopTilt)
	set(e.tilts[keyPosition], cover.FeatureSetTiltPosition)
}

// sortedIDs is a member set as a list; HA passes the set itself, in its
// iteration order.
func sortedIDs(m map[string]bool) *pyval.List {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return pyval.StrList(ids)
}

func (e *CoverGroup) forwardTo(ctx context.Context, set map[string]bool, service string, extra ...any) error {
	var ids *pyval.List
	e.Mutate(func() { ids = sortedIDs(set) })
	data := pyval.DictOf(append([]any{"entity_id", ids}, extra...)...)
	return e.call(ctx, cover.Domain, service, data)
}

// OpenCover implements cover.Opener.
func (e *CoverGroup) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	return e.forwardTo(ctx, e.covers[keyOpenClose], cover.ServiceOpen)
}

// CloseCover implements cover.Closer.
func (e *CoverGroup) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	return e.forwardTo(ctx, e.covers[keyOpenClose], cover.ServiceClose)
}

// StopCover implements cover.Stopper.
func (e *CoverGroup) StopCover(ctx context.Context, _ *pyval.Dict) error {
	return e.forwardTo(ctx, e.covers[keyStop], cover.ServiceStop)
}

// SetCoverPosition implements cover.PositionSetter.
func (e *CoverGroup) SetCoverPosition(ctx context.Context, p *pyval.Dict) error {
	pos, _ := p.GetStr(cover.AttrPosition)
	return e.forwardTo(ctx, e.covers[keyPosition], cover.ServiceSetPosition, cover.AttrPosition, pos)
}

// OpenCoverTilt implements cover.TiltOpener.
func (e *CoverGroup) OpenCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	return e.forwardTo(ctx, e.tilts[keyOpenClose], cover.ServiceOpenTilt)
}

// CloseCoverTilt implements cover.TiltCloser.
func (e *CoverGroup) CloseCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	return e.forwardTo(ctx, e.tilts[keyOpenClose], cover.ServiceCloseTilt)
}

// StopCoverTilt implements cover.TiltStopper.
func (e *CoverGroup) StopCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	return e.forwardTo(ctx, e.tilts[keyStop], cover.ServiceStopTilt)
}

// SetCoverTiltPosition implements cover.TiltPositionSetter.
func (e *CoverGroup) SetCoverTiltPosition(ctx context.Context, p *pyval.Dict) error {
	pos, _ := p.GetStr(cover.AttrTiltPosition)
	return e.forwardTo(ctx, e.tilts[keyPosition], cover.ServiceSetTiltPosition, cover.AttrTiltPosition, pos)
}

func (e *CoverGroup) updateGroup() {
	states := e.memberStates()
	valid := false
	for _, st := range states {
		if st.State != entity.StateUnknown && st.State != entity.StateUnavailable {
			valid = true
		}
	}
	e.Attr.Available = entity.Set(anyAvailable(states))
	closed, closing, opening := true, false, false
	e.Attr.AssumedState = assumedFromMembers(states)
	for _, st := range states {
		switch st.State {
		case cover.StateOpen:
			closed = false
		case cover.StateClosing:
			closing = true
		case cover.StateOpening:
			opening = true
		}
	}
	e.AttrIsClosed, e.AttrIsClosing, e.AttrIsOpening = &closed, &closing, &opening
	if !valid {
		e.AttrIsClosed = nil
	}
	of := func(set map[string]bool) []*core.State {
		var out []*core.State
		for _, id := range sortedIDs(set).Items {
			if st := e.hass.States.Get(id.(string)); st != nil {
				out = append(out, st)
			}
		}
		return out
	}
	e.AttrCurrentCoverPosition = reduceAttr(of(e.covers[keyPosition]), cover.AttrCurrentPosition, nil, meanInt)
	e.AttrCurrentCoverTiltPosition = reduceAttr(of(e.tilts[keyPosition]), cover.AttrCurrentTiltPosition, nil, meanInt)

	var sf int64
	if len(e.covers[keyOpenClose]) > 0 {
		sf |= cover.FeatureOpen | cover.FeatureClose
	}
	if len(e.covers[keyStop]) > 0 {
		sf |= cover.FeatureStop
	}
	if len(e.covers[keyPosition]) > 0 {
		sf |= cover.FeatureSetPosition
	}
	if len(e.tilts[keyOpenClose]) > 0 {
		sf |= cover.FeatureOpenTilt | cover.FeatureCloseTilt
	}
	if len(e.tilts[keyStop]) > 0 {
		sf |= cover.FeatureStopTilt
	}
	if len(e.tilts[keyPosition]) > 0 {
		sf |= cover.FeatureSetTiltPosition
	}
	e.Attr.SupportedFeatures = &sf
}
