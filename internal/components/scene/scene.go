// Package scene is the scene domain (homeassistant/components/scene):
// stateless entities that can be activated. The state is the time of the
// last activation, restored across restarts.
//
// shortcut: no homeassistant scene platform (YAML scenes, scenes.yaml, the
// apply/create/delete/reload services and reproduce_state wait for stage
// 5), no BaseScene without the activation record, and no scene triggers.
package scene

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the scene domain.
const Domain = "scene"

// ScanInterval is the polling interval of scene platforms.
const ScanInterval = 30 * time.Second

// AttrTransition is the turn_on transition argument.
const AttrTransition = "transition"

// Activator is async_activate: activate the scene with the turn_on
// arguments (transition).
type Activator interface {
	Activate(ctx context.Context, params *pyval.Dict) error
}

// Entity is the base of scene entities (Scene), a restore entity whose
// state is the ISO timestamp of the last activation. Implement Activator.
// Scenes do not poll unless Attr.ShouldPoll is set.
type Entity struct {
	entity.Base
	entity.Restore

	lastActivated *string // __last_activated
}

// ShouldPoll is false unless Attr.ShouldPoll is set (_attr_should_poll).
func (e *Entity) ShouldPoll() bool {
	v, ok := e.Attr.ShouldPoll.Get()
	return ok && v
}

// State is the ISO timestamp of the last activation, or nil (final).
func (e *Entity) State() any {
	if e.lastActivated == nil {
		return nil
	}
	return *e.lastActivated
}

// AddedToHass restores the last activation (async_internal_added_to_hass).
// An integration that implements its own AddedToHass must call this one.
func (e *Entity) AddedToHass(context.Context) error {
	if st := e.LastState(); st != nil && st.State != entity.StateUnavailable {
		s := st.State
		e.Mutate(func() { e.lastActivated = &s })
	}
	return nil
}

func (e *Entity) scene() *Entity { return e }

// Activate records the activation time, writes the state and activates
// the scene (Scene._async_activate). e is the entity as added.
func Activate(ctx context.Context, e entity.Entity, params *pyval.Dict) error {
	s, ok := e.(interface{ scene() *Entity })
	if !ok {
		return entity.ErrNotImplemented
	}
	b := s.scene()
	now := core.IsoFormat(b.Hass().Now().UTC())
	entity.Apply(e, func() { b.lastActivated = &now })
	if a, ok := e.(Activator); ok {
		return a.Activate(ctx, params)
	}
	return entity.ErrNotImplemented
}

// Setup creates the scene component and registers turn_on (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(entity.ServiceTurnOn, entity.Service{
		Fields: []schema.Field{schema.F(schema.Optional(AttrTransition),
			schema.All(schema.CoerceFloat, schema.Clamp(int64(0), int64(6553))))},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			return nil, Activate(ctx, e, call.Data)
		},
	})
	return c
}
