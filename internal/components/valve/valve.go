// Package valve is the valve domain (homeassistant/components/valve):
// valves that open and close, optionally reporting and setting a position.
//
// shortcut: no conditions or triggers.
package valve

import (
	"context"
	"errors"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the valve domain.
const Domain = "valve"

// ScanInterval is the polling interval of valve platforms.
const ScanInterval = 15 * time.Second

// Attributes and service arguments.
const (
	AttrCurrentPosition = "current_position"
	AttrIsClosed        = "is_closed"
	AttrPosition        = "position"
)

// Features (ValveEntityFeature).
const (
	FeatureOpen        int64 = 1
	FeatureClose       int64 = 2
	FeatureSetPosition int64 = 4
	FeatureStop        int64 = 8
)

// States (ValveState).
const (
	StateOpening = "opening"
	StateClosing = "closing"
	StateClosed  = "closed"
	StateOpen    = "open"
)

// Services (ValveService).
const (
	ServiceClose       = "close_valve"
	ServiceOpen        = "open_valve"
	ServiceSetPosition = "set_valve_position"
	ServiceStop        = "stop_valve"
	ServiceToggle      = "toggle"
)

// DeviceClasses lists ValveDeviceClass.
var DeviceClasses = []string{"water", "gas"}

// DeviceClassesSchema validates a device class (DEVICE_CLASSES_SCHEMA).
var DeviceClassesSchema = schema.All(schema.Lower, schema.CoerceEnum("ValveDeviceClass", DeviceClasses...))

// StateAttributeNames are ValveEntityStateAttribute's values.
var StateAttributeNames = []string{AttrIsClosed, AttrCurrentPosition}

// Valve is a valve entity: Entity's properties, which an integration
// overrides by defining the method on its own type. Every property is read
// under the entity's attribute lock.
type Valve interface {
	entity.Entity
	// ValveEntity returns the embedded Entity.
	ValveEntity() *Entity
	// ReportsPosition fails when neither the entity nor its description
	// sets it.
	ReportsPosition() (bool, error)
	CurrentValvePosition() *int64
	IsOpening() *bool
	IsClosing() *bool
	IsClosed() *bool
}

// Valve entity methods. HA raises NotImplementedError when one is
// missing.
type (
	// Opener is async_open_valve.
	Opener interface {
		OpenValve(ctx context.Context) error
	}
	// Closer is async_close_valve.
	Closer interface {
		CloseValve(ctx context.Context) error
	}
	// PositionSetter is async_set_valve_position.
	PositionSetter interface {
		SetValvePosition(ctx context.Context, position int64) error
	}
	// Stopper is async_stop_valve.
	Stopper interface {
		StopValve(ctx context.Context) error
	}
	// Toggler overrides async_toggle.
	Toggler interface {
		ToggleValve(ctx context.Context) error
	}
	// OpenHandler overrides async_handle_open_valve (used by group.ValveGroup).
	OpenHandler interface {
		HandleOpenValve(ctx context.Context) error
	}
	// CloseHandler overrides async_handle_close_valve (used by group.ValveGroup).
	CloseHandler interface {
		HandleCloseValve(ctx context.Context) error
	}
)

// Description is ValveEntityDescription.
type Description struct {
	entity.Description
	ReportsPosition bool
}

// Entity is the base of valve entities (ValveEntity). Embed it, set the
// Attr fields (or override the Valve methods) and implement the method
// interfaces of the supported features.
type Entity struct {
	entity.Base
	// EntityDescription is the valve description; set it with
	// SetDescription.
	EntityDescription *Description

	// AttrReportsPosition nil is unset.
	AttrReportsPosition      *bool
	AttrCurrentValvePosition *int64
	AttrIsOpening            *bool
	AttrIsClosing            *bool
	AttrIsClosed             *bool

	// lastToggleClose is not __is_last_toggle_direction_open.
	lastToggleClose bool
}

var _ Valve = (*Entity)(nil)

// SetDescription sets the entity description.
func (e *Entity) SetDescription(d *Description) {
	e.EntityDescription = d
	e.Description = &d.Description
}

// ValveEntity implements Valve.
func (e *Entity) ValveEntity() *Entity { return e }

// ReportsPosition implements Valve.
func (e *Entity) ReportsPosition() (bool, error) {
	if e.AttrReportsPosition != nil {
		return *e.AttrReportsPosition, nil
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.ReportsPosition, nil
	}
	return false, errors.New("'reports_position' not set for " + e.EntityID() + ".")
}

// CurrentValvePosition implements Valve.
func (e *Entity) CurrentValvePosition() *int64 { return e.AttrCurrentValvePosition }

// IsOpening implements Valve.
func (e *Entity) IsOpening() *bool { return e.AttrIsOpening }

// IsClosing implements Valve.
func (e *Entity) IsClosing() *bool { return e.AttrIsClosing }

// IsClosed implements Valve.
func (e *Entity) IsClosed() *bool { return e.AttrIsClosed }

// self returns the entity embedding e (so that its overrides are used),
// or e itself before it is added.
func (e *Entity) self() Valve {
	if v, ok := e.Self().(Valve); ok && v.ValveEntity() == e {
		return v
	}
	return e
}

func isTrue(b *bool) bool { return b != nil && *b }

// SupportedFeatures is ValveEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

func features(v Valve) int64 {
	if sf := v.SupportedFeatures(); sf != nil {
		return *sf
	}
	return 0
}

// State is the valve state (final); it remembers the last direction for
// toggle.
func (e *Entity) State() any {
	v := e.self()
	reports, err := v.ReportsPosition()
	if err != nil {
		return &entity.StateError{Err: err}
	}
	if isTrue(v.IsOpening()) {
		e.lastToggleClose = false
		return StateOpening
	}
	if isTrue(v.IsClosing()) {
		e.lastToggleClose = true
		return StateClosing
	}
	var closed *bool
	if reports {
		if p := v.CurrentValvePosition(); p != nil {
			closed = new(*p == 0)
		}
	} else {
		closed = v.IsClosed()
	}
	switch {
	case closed == nil:
		return nil
	case *closed:
		return StateClosed
	}
	return StateOpen
}

// StateAttributes implements entity.Entity (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	v := e.self()
	reports, _ := v.ReportsPosition()
	data := pyval.NewDict()
	if !reports {
		_ = data.Set(AttrIsClosed, optBool(v.IsClosed()))
		return data
	}
	p := v.CurrentValvePosition()
	if p == nil {
		_ = data.Set(AttrIsClosed, nil)
		_ = data.Set(AttrCurrentPosition, nil)
	} else {
		_ = data.Set(AttrIsClosed, *p == 0)
		_ = data.Set(AttrCurrentPosition, *p)
	}
	return data
}

func optBool(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}

// SetPosition calls the entity's SetValvePosition.
func SetPosition(ctx context.Context, v Valve, position int64) error {
	if s, ok := v.(PositionSetter); ok {
		return s.SetValvePosition(ctx, position)
	}
	return entity.ErrNotImplemented
}

func hasSetPosition(v Valve) bool {
	var sf int64
	v.EntityBase().Mutate(func() { sf = features(v) })
	return sf&FeatureSetPosition != 0
}

// Open is async_handle_open_valve: position 100 with SET_POSITION.
func Open(ctx context.Context, v Valve) error {
	if h, ok := v.(OpenHandler); ok {
		return h.HandleOpenValve(ctx)
	}
	if hasSetPosition(v) {
		return SetPosition(ctx, v, 100)
	}
	if o, ok := v.(Opener); ok {
		return o.OpenValve(ctx)
	}
	return entity.ErrNotImplemented
}

// Close is async_handle_close_valve: position 0 with SET_POSITION.
func Close(ctx context.Context, v Valve) error {
	if h, ok := v.(CloseHandler); ok {
		return h.HandleCloseValve(ctx)
	}
	if hasSetPosition(v) {
		return SetPosition(ctx, v, 0)
	}
	if c, ok := v.(Closer); ok {
		return c.CloseValve(ctx)
	}
	return entity.ErrNotImplemented
}

// Stop calls the entity's StopValve.
func Stop(ctx context.Context, v Valve) error {
	if s, ok := v.(Stopper); ok {
		return s.StopValve(ctx)
	}
	return entity.ErrNotImplemented
}

// toggleFunc is async_toggle's choice: stop, open or close.
func toggleFunc(v Valve) string {
	if features(v)&FeatureStop != 0 && (isTrue(v.IsClosing()) || isTrue(v.IsOpening())) {
		return "stop"
	}
	if isTrue(v.IsClosed()) || v.ValveEntity().lastToggleClose {
		return "open"
	}
	return "close"
}

// Toggle is async_toggle.
func Toggle(ctx context.Context, v Valve) error {
	if t, ok := v.(Toggler); ok {
		return t.ToggleValve(ctx)
	}
	var fn string
	v.EntityBase().Mutate(func() { fn = toggleFunc(v) })
	switch fn {
	case "stop":
		return Stop(ctx, v)
	case "open":
		return Open(ctx, v)
	}
	return Close(ctx, v)
}

// Setup creates the valve component and registers the services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	asValve := func(fn func(ctx context.Context, v Valve, params *pyval.Dict) error) entity.ServiceFunc {
		return func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			v, ok := e.(Valve)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, fn(ctx, v, call.Data)
		}
	}
	simple := func(fn func(ctx context.Context, v Valve) error) entity.ServiceFunc {
		return asValve(func(ctx context.Context, v Valve, _ *pyval.Dict) error { return fn(ctx, v) })
	}
	reg := func(name string, fields []schema.Field, feature int64, fn entity.ServiceFunc) {
		c.RegisterEntityService(name, entity.Service{Fields: fields, RequiredFeatures: []int64{feature}, Func: fn})
	}
	reg(ServiceOpen, nil, FeatureOpen, simple(Open))
	reg(ServiceClose, nil, FeatureClose, simple(Close))
	reg(ServiceSetPosition, []schema.Field{schema.F(schema.Required(AttrPosition),
		schema.All(schema.CoerceInt, schema.Percentage))}, FeatureSetPosition,
		asValve(func(ctx context.Context, v Valve, p *pyval.Dict) error {
			pos, _ := p.GetStr(AttrPosition)
			return SetPosition(ctx, v, pos.(int64))
		}))
	reg(ServiceStop, nil, FeatureStop, simple(Stop))
	reg(ServiceToggle, nil, FeatureOpen|FeatureClose, simple(Toggle))
	return c
}
