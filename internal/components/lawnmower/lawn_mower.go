// Package lawnmower is the lawn_mower domain (homeassistant/components/lawn_mower):
// robotic lawn mowers with an activity state and start_mowing, pause, dock
// and stop services.
//
// shortcut: no conditions, triggers, intents or llm.
package lawnmower

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
)

// Domain is the lawn_mower domain.
const Domain = "lawn_mower"

// ScanInterval is the polling interval of lawn_mower platforms.
const ScanInterval = 60 * time.Second

// Activities (LawnMowerActivity).
const (
	ActivityError     = "error"
	ActivityPaused    = "paused"
	ActivityMowing    = "mowing"
	ActivityDocked    = "docked"
	ActivityReturning = "returning"
	ActivityIdle      = "idle"
)

// Features (LawnMowerEntityFeature).
const (
	FeatureStartMowing int64 = 1
	FeaturePause       int64 = 2
	FeatureDock        int64 = 4
	FeatureStop        int64 = 8
)

// Services (LawnMowerService).
const (
	ServiceStartMowing = "start_mowing"
	ServicePause       = "pause"
	ServiceDock        = "dock"
	ServiceStop        = "stop"
)

// LawnMower is a lawn mower entity: Entity's Activity property, which an
// integration overrides by defining the method on its own type.
type LawnMower interface {
	entity.Entity
	LawnMowerEntity() *Entity
	Activity() *string
}

// Action interfaces implemented by lawn mower integrations.
type (
	// StartMower handles start_mowing (async_start_mowing).
	StartMower interface {
		StartMowing(ctx context.Context) error
	}
	// Pauser handles pause (async_pause).
	Pauser interface {
		Pause(ctx context.Context) error
	}
	// Docker handles dock (async_dock).
	Docker interface {
		Dock(ctx context.Context) error
	}
	// Stopper handles stop (async_stop).
	Stopper interface {
		Stop(ctx context.Context) error
	}
)

// Entity is the base of lawn mower entities (LawnMowerEntity). Embed it,
// set AttrActivity (or override Activity), and implement StartMower,
// Pauser, Docker and Stopper as supported.
type Entity struct {
	entity.Base
	AttrActivity *string
}

var _ LawnMower = (*Entity)(nil)

// LawnMowerEntity implements LawnMower.
func (e *Entity) LawnMowerEntity() *Entity { return e }

// Activity implements LawnMower.
func (e *Entity) Activity() *string { return e.AttrActivity }

// SupportedFeatures is LawnMowerEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

func (e *Entity) self() LawnMower {
	if l, ok := e.Self().(LawnMower); ok && l.LawnMowerEntity() == e {
		return l
	}
	return e
}

// State is the current lawn mower activity.
func (e *Entity) State() any {
	if a := e.self().Activity(); a != nil {
		return *a
	}
	return nil
}

func startMowing(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
	if m, ok := e.(StartMower); ok {
		return nil, m.StartMowing(ctx)
	}
	return nil, entity.ErrNotImplemented
}

func pause(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
	if m, ok := e.(Pauser); ok {
		return nil, m.Pause(ctx)
	}
	return nil, entity.ErrNotImplemented
}

func dock(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
	if m, ok := e.(Docker); ok {
		return nil, m.Dock(ctx)
	}
	return nil, entity.ErrNotImplemented
}

func stop(ctx context.Context, e entity.Entity, _ *core.ServiceCall) (any, error) {
	if m, ok := e.(Stopper); ok {
		return nil, m.Stop(ctx)
	}
	return nil, entity.ErrNotImplemented
}

// Setup registers the lawn_mower component and its entity services.
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	reg := func(name string, feature int64, fn entity.ServiceFunc) {
		c.RegisterEntityService(name, entity.Service{
			RequiredFeatures: []int64{feature},
			Func:             fn,
		})
	}
	reg(ServiceStartMowing, FeatureStartMowing, startMowing)
	reg(ServicePause, FeaturePause, pause)
	reg(ServiceDock, FeatureDock, dock)
	reg(ServiceStop, FeatureStop, stop)
	return c
}
