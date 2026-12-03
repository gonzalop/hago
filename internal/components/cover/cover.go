// Package cover is the cover domain (homeassistant/components/cover):
// entities that open and close (blinds, doors, garages, ...), with
// optional positions, tilt and speeds, and their services.
//
// shortcut: no intents or significant_change.
package cover

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the cover domain.
const Domain = "cover"

// ScanInterval is the polling interval of cover platforms.
const ScanInterval = 15 * time.Second

// Attributes and service arguments.
const (
	AttrCurrentPosition     = "current_position"
	AttrCurrentTiltPosition = "current_tilt_position"
	AttrIsClosed            = "is_closed"
	AttrPosition            = "position"
	AttrSpeed               = "speed"
	AttrTiltPosition        = "tilt_position"
	AttrSupportedSpeeds     = "supported_speeds"
	AttrOpenTiltPosition    = "open_tilt_position"
	AttrClosedTiltPositions = "closed_tilt_positions"
	AttrTiltStartAngle      = "tilt_start_angle"
	AttrTiltEndAngle        = "tilt_end_angle"
)

// Features (CoverEntityFeature).
const (
	FeatureOpen            int64 = 1
	FeatureClose           int64 = 2
	FeatureSetPosition     int64 = 4
	FeatureStop            int64 = 8
	FeatureOpenTilt        int64 = 16
	FeatureCloseTilt       int64 = 32
	FeatureStopTilt        int64 = 64
	FeatureSetTiltPosition int64 = 128
	FeatureSpeed           int64 = 256
)

// States (CoverState).
const (
	StateClosed  = "closed"
	StateClosing = "closing"
	StateOpen    = "open"
	StateOpening = "opening"
)

// States lists CoverState in definition order.
var States = []string{StateClosed, StateClosing, StateOpen, StateOpening}

// Services (CoverService).
const (
	ServiceClose           = "close_cover"
	ServiceCloseTilt       = "close_cover_tilt"
	ServiceOpen            = "open_cover"
	ServiceOpenTilt        = "open_cover_tilt"
	ServiceSetPosition     = "set_cover_position"
	ServiceSetTiltPosition = "set_cover_tilt_position"
	ServiceStop            = "stop_cover"
	ServiceStopTilt        = "stop_cover_tilt"
	ServiceToggle          = "toggle"
	ServiceToggleTilt      = "toggle_cover_tilt"
)

// DeviceClasses lists CoverDeviceClass.
var DeviceClasses = []string{"awning", "blind", "curtain", "damper", "door", "garage", "gate", "shade", "shutter", "window"}

// DeviceClassesSchema validates a device class (DEVICE_CLASSES_SCHEMA).
var DeviceClassesSchema = schema.All(schema.Lower, schema.CoerceEnum("CoverDeviceClass", DeviceClasses...))

// StateAttributeNames are CoverEntityStateAttribute's values.
var StateAttributeNames = []string{AttrIsClosed, AttrCurrentPosition, AttrCurrentTiltPosition}

// Cover is a cover entity: Entity's properties, which an integration
// overrides by defining the method on its own type. Every property is read
// under the entity's attribute lock. Positions are nil, an int64 or a
// float64 (template covers keep the float of their template).
type Cover interface {
	entity.Entity
	// CoverEntity returns the embedded Entity.
	CoverEntity() *Entity
	CurrentCoverPosition() any
	CurrentCoverTiltPosition() any
	IsOpening() *bool
	IsClosing() *bool
	IsClosed() *bool
	SupportedSpeeds() []string
	OpenTiltPosition() *int64
	ClosedTiltPositions() []int64
	TiltStartAngle() *int64
	TiltEndAngle() *int64
}

// Cover entity methods; params is the service data without the target
// fields. The optional ones do nothing when missing.
type (
	// Opener is async_open_cover (required: HA raises NotImplementedError).
	Opener interface {
		OpenCover(ctx context.Context, params *pyval.Dict) error
	}
	// Closer is async_close_cover (required).
	Closer interface {
		CloseCover(ctx context.Context, params *pyval.Dict) error
	}
	// PositionSetter is async_set_cover_position.
	PositionSetter interface {
		SetCoverPosition(ctx context.Context, params *pyval.Dict) error
	}
	// Stopper is async_stop_cover.
	Stopper interface {
		StopCover(ctx context.Context, params *pyval.Dict) error
	}
	// TiltOpener is async_open_cover_tilt.
	TiltOpener interface {
		OpenCoverTilt(ctx context.Context, params *pyval.Dict) error
	}
	// TiltCloser is async_close_cover_tilt.
	TiltCloser interface {
		CloseCoverTilt(ctx context.Context, params *pyval.Dict) error
	}
	// TiltPositionSetter is async_set_cover_tilt_position.
	TiltPositionSetter interface {
		SetCoverTiltPosition(ctx context.Context, params *pyval.Dict) error
	}
	// TiltStopper is async_stop_cover_tilt.
	TiltStopper interface {
		StopCoverTilt(ctx context.Context, params *pyval.Dict) error
	}
	// TiltToggler overrides async_toggle_tilt.
	TiltToggler interface {
		ToggleCoverTilt(ctx context.Context, params *pyval.Dict) error
	}
)

// Entity is the base of cover entities (CoverEntity). Embed it, set the
// Attr fields (or override the Cover methods) and implement the method
// interfaces of the supported features.
type Entity struct {
	entity.Base
	AttrCurrentCoverPosition     any
	AttrCurrentCoverTiltPosition any
	AttrIsOpening                *bool
	AttrIsClosing                *bool
	AttrIsClosed                 *bool
	AttrSupportedSpeeds          []string
	AttrOpenTiltPosition         *int64
	AttrClosedTiltPositions      []int64
	AttrTiltStartAngle           *int64
	AttrTiltEndAngle             *int64

	// lastToggleClose is not _cover_is_last_toggle_direction_open.
	lastToggleClose bool
}

var _ Cover = (*Entity)(nil)

// CoverEntity implements Cover.
func (e *Entity) CoverEntity() *Entity { return e }

// CurrentCoverPosition implements Cover.
func (e *Entity) CurrentCoverPosition() any { return e.AttrCurrentCoverPosition }

// CurrentCoverTiltPosition implements Cover.
func (e *Entity) CurrentCoverTiltPosition() any { return e.AttrCurrentCoverTiltPosition }

// IsOpening implements Cover.
func (e *Entity) IsOpening() *bool { return e.AttrIsOpening }

// IsClosing implements Cover.
func (e *Entity) IsClosing() *bool { return e.AttrIsClosing }

// IsClosed implements Cover.
func (e *Entity) IsClosed() *bool { return e.AttrIsClosed }

// SupportedSpeeds implements Cover.
func (e *Entity) SupportedSpeeds() []string { return e.AttrSupportedSpeeds }

// OpenTiltPosition implements Cover.
func (e *Entity) OpenTiltPosition() *int64 { return e.AttrOpenTiltPosition }

// ClosedTiltPositions implements Cover.
func (e *Entity) ClosedTiltPositions() []int64 { return e.AttrClosedTiltPositions }

// TiltStartAngle implements Cover.
func (e *Entity) TiltStartAngle() *int64 { return e.AttrTiltStartAngle }

// TiltEndAngle implements Cover.
func (e *Entity) TiltEndAngle() *int64 { return e.AttrTiltEndAngle }

// self returns the entity embedding e (so that its overrides are used),
// or e itself before it is added.
func (e *Entity) self() Cover {
	if c, ok := e.Self().(Cover); ok && c.CoverEntity() == e {
		return c
	}
	return e
}

// State is the cover state (final); it remembers the last direction for
// toggle.
func (e *Entity) State() any {
	c := e.self()
	if pyval.Deref(c.IsOpening(), false) {
		e.lastToggleClose = false
		return StateOpening
	}
	if pyval.Deref(c.IsClosing(), false) {
		e.lastToggleClose = true
		return StateClosing
	}
	closed := c.IsClosed()
	if closed == nil {
		return nil
	}
	if *closed {
		e.lastToggleClose = false
		return StateClosed
	}
	return StateOpen
}

// StateAttributes implements entity.Entity (final).
func (e *Entity) StateAttributes() *pyval.Dict {
	c := e.self()
	data := pyval.NewDict()
	var closed any
	if b := c.IsClosed(); b != nil {
		closed = *b
	}
	_ = data.Set(AttrIsClosed, closed)
	if p := c.CurrentCoverPosition(); p != nil {
		_ = data.Set(AttrCurrentPosition, p)
	}
	if p := c.CurrentCoverTiltPosition(); p != nil {
		_ = data.Set(AttrCurrentTiltPosition, p)
	}
	return data
}

// SupportedFeatures is Attr.SupportedFeatures, or the features the
// properties imply.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	c := e.self()
	f := FeatureOpen | FeatureClose | FeatureStop
	if len(c.SupportedSpeeds()) > 0 {
		f |= FeatureSpeed
	}
	if c.CurrentCoverPosition() != nil {
		f |= FeatureSetPosition
	}
	if c.CurrentCoverTiltPosition() != nil {
		f |= FeatureOpenTilt | FeatureCloseTilt | FeatureStopTilt | FeatureSetTiltPosition
	}
	return &f
}

// tiltAngles returns the start and end angles if both are set and valid.
//
// shortcut: invalid tilt angles/positions are ignored rather than raising ValueError.
func (e *Entity) tiltAngles() (int64, int64, bool) {
	c := e.self()
	start, end := c.TiltStartAngle(), c.TiltEndAngle()
	if start == nil || end == nil {
		return 0, 0, false
	}
	if *start < -90 || *start > 90 || *end < -90 || *end > 90 || *start == *end {
		return 0, 0, false
	}
	return *start, *end, true
}

func (e *Entity) resolvedOpenTiltPosition() int64 {
	if pos := e.self().OpenTiltPosition(); pos != nil && *pos >= 0 && *pos <= 100 {
		return *pos
	}
	start, end, ok := e.tiltAngles()
	if !ok {
		return 100
	}
	p := int64(math.RoundToEven(float64(-start*100) / float64(end-start)))
	return min(max(p, 0), 100)
}

func absInt64(x int64) int64 {
	if x < 0 {
		return -x
	}
	return x
}

func (e *Entity) resolvedClosedTiltPositions() []int64 {
	openPos := e.resolvedOpenTiltPosition()
	if closed := e.self().ClosedTiltPositions(); closed != nil {
		positions := slices.Clone(closed)
		slices.Sort(positions)
		return positions
	}
	if start, end, ok := e.tiltAngles(); ok {
		absStart, absEnd := absInt64(start), absInt64(end)
		flattest := max(absStart, absEnd)
		var positions []int64
		if absStart == flattest {
			positions = append(positions, 0)
		}
		if absEnd == flattest {
			positions = append(positions, 100)
		}
		return positions
	}
	if openPos == 0 {
		return []int64{100}
	}
	return []int64{0}
}

// CapabilityAttributes implements entity.Entity.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	c := e.self()
	data := pyval.NewDict()
	if speeds := c.SupportedSpeeds(); len(speeds) > 0 {
		l := pyval.NewList()
		for _, s := range speeds {
			l.Items = append(l.Items, s)
		}
		_ = data.Set(AttrSupportedSpeeds, l)
	}
	if features(c)&FeatureSetTiltPosition != 0 {
		_ = data.Set(AttrOpenTiltPosition, e.resolvedOpenTiltPosition())
		closed := pyval.NewList()
		for _, p := range e.resolvedClosedTiltPositions() {
			closed.Items = append(closed.Items, p)
		}
		_ = data.Set(AttrClosedTiltPositions, closed)
		if start, end, ok := e.tiltAngles(); ok {
			_ = data.Set(AttrTiltStartAngle, start)
			_ = data.Set(AttrTiltEndAngle, end)
		}
	}
	if data.Len() == 0 {
		return nil
	}
	return data
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string {
	return []string{
		AttrSupportedSpeeds,
		AttrOpenTiltPosition,
		AttrClosedTiltPositions,
		AttrTiltStartAngle,
		AttrTiltEndAngle,
	}
}

func features(c Cover) int64 {
	if sf := c.SupportedFeatures(); sf != nil {
		return *sf
	}
	return 0
}

// toggleFunc is _get_toggle_function: "stop", "open" or "close". The
// attribute lock is held.
func toggleFunc(c Cover) string {
	opening, closing := pyval.Deref(c.IsOpening(), false), pyval.Deref(c.IsClosing(), false)
	switch {
	case features(c)&FeatureStop != 0 && (closing || opening):
		return "stop"
	case pyval.Deref(c.IsClosed(), false) || closing:
		return "open"
	case pyval.Equal(c.CurrentCoverPosition(), int64(100)) || opening:
		return "close"
	case c.CoverEntity().lastToggleClose:
		return "open"
	}
	return "close"
}

// withoutUnsupportedSpeed is _without_unsupported_speed.
func withoutUnsupportedSpeed(c Cover, params *pyval.Dict) *pyval.Dict {
	speed, ok := params.GetStr(AttrSpeed)
	if !ok || speed == nil {
		return params
	}
	var speeds []string
	c.EntityBase().Mutate(func() { speeds = c.SupportedSpeeds() })
	if s, isStr := speed.(string); isStr && slices.Contains(speeds, s) {
		return params
	}
	out := params.Copy()
	out.Delete(AttrSpeed)
	return out
}

// Open calls the entity's OpenCover.
func Open(ctx context.Context, e entity.Entity, params *pyval.Dict) error {
	if o, ok := e.(Opener); ok {
		return o.OpenCover(ctx, params)
	}
	return entity.ErrNotImplemented
}

// Close calls the entity's CloseCover.
func Close(ctx context.Context, e entity.Entity, params *pyval.Dict) error {
	if o, ok := e.(Closer); ok {
		return o.CloseCover(ctx, params)
	}
	return entity.ErrNotImplemented
}

// Stop calls the entity's StopCover, if any.
func Stop(ctx context.Context, e entity.Entity, params *pyval.Dict) error {
	if o, ok := e.(Stopper); ok {
		return o.StopCover(ctx, params)
	}
	return nil
}

// Toggle is async_toggle.
func Toggle(ctx context.Context, c Cover, params *pyval.Dict) error {
	var fn string
	c.EntityBase().Mutate(func() { fn = toggleFunc(c) })
	switch fn {
	case "stop":
		return Stop(ctx, c, params)
	case "open":
		return Open(ctx, c, params)
	}
	return Close(ctx, c, params)
}

// ToggleTilt is async_toggle_tilt.
func ToggleTilt(ctx context.Context, c Cover, params *pyval.Dict) error {
	if t, ok := c.(TiltToggler); ok {
		return t.ToggleCoverTilt(ctx, params)
	}
	var closed bool
	c.EntityBase().Mutate(func() {
		pos := c.CurrentCoverTiltPosition()
		for _, cp := range c.CoverEntity().resolvedClosedTiltPositions() {
			if pyval.Equal(pos, cp) {
				closed = true
				break
			}
		}
	})
	if closed {
		if o, ok := c.(TiltOpener); ok {
			return o.OpenCoverTilt(ctx, params)
		}
		return nil
	}
	if o, ok := c.(TiltCloser); ok {
		return o.CloseCoverTilt(ctx, params)
	}
	return nil
}

// Setup creates the cover component and registers the services
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	f, opt, req := schema.F, schema.Optional, schema.Required
	speed := f(opt(AttrSpeed), schema.String)
	percent := schema.All(schema.CoerceInt, schema.Percentage)
	asCover := func(fn func(ctx context.Context, c Cover, params *pyval.Dict) error) entity.ServiceFunc {
		return func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			c, ok := e.(Cover)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			params := call.Data
			if params == nil {
				params = pyval.NewDict()
			}
			return nil, fn(ctx, c, params)
		}
	}
	optional := func(call func(e entity.Entity) func(context.Context, *pyval.Dict) error) entity.ServiceFunc {
		return asCover(func(ctx context.Context, c Cover, params *pyval.Dict) error {
			if fn := call(c); fn != nil {
				return fn(ctx, params)
			}
			return nil
		})
	}
	reg := func(name string, fields []schema.Field, feature int64, fn entity.ServiceFunc) {
		c.RegisterEntityService(name, entity.Service{Fields: fields, RequiredFeatures: []int64{feature}, Func: fn})
	}
	reg(ServiceOpen, []schema.Field{speed}, FeatureOpen, asCover(func(ctx context.Context, c Cover, p *pyval.Dict) error {
		return Open(ctx, c, withoutUnsupportedSpeed(c, p))
	}))
	reg(ServiceClose, []schema.Field{speed}, FeatureClose, asCover(func(ctx context.Context, c Cover, p *pyval.Dict) error {
		return Close(ctx, c, withoutUnsupportedSpeed(c, p))
	}))
	reg(ServiceSetPosition, []schema.Field{f(req(AttrPosition), percent), speed}, FeatureSetPosition,
		asCover(func(ctx context.Context, c Cover, p *pyval.Dict) error {
			if o, ok := c.(PositionSetter); ok {
				return o.SetCoverPosition(ctx, withoutUnsupportedSpeed(c, p))
			}
			return nil
		}))
	reg(ServiceStop, nil, FeatureStop, asCover(func(ctx context.Context, c Cover, p *pyval.Dict) error {
		return Stop(ctx, c, p)
	}))
	reg(ServiceToggle, nil, FeatureOpen|FeatureClose, asCover(Toggle))
	reg(ServiceOpenTilt, nil, FeatureOpenTilt, optional(func(e entity.Entity) func(context.Context, *pyval.Dict) error {
		if o, ok := e.(TiltOpener); ok {
			return o.OpenCoverTilt
		}
		return nil
	}))
	reg(ServiceCloseTilt, nil, FeatureCloseTilt, optional(func(e entity.Entity) func(context.Context, *pyval.Dict) error {
		if o, ok := e.(TiltCloser); ok {
			return o.CloseCoverTilt
		}
		return nil
	}))
	reg(ServiceStopTilt, nil, FeatureStopTilt, optional(func(e entity.Entity) func(context.Context, *pyval.Dict) error {
		if o, ok := e.(TiltStopper); ok {
			return o.StopCoverTilt
		}
		return nil
	}))
	reg(ServiceSetTiltPosition, []schema.Field{f(req(AttrTiltPosition), percent)}, FeatureSetTiltPosition,
		optional(func(e entity.Entity) func(context.Context, *pyval.Dict) error {
			if o, ok := e.(TiltPositionSetter); ok {
				return o.SetCoverTiltPosition
			}
			return nil
		}))
	reg(ServiceToggleTilt, nil, FeatureOpenTilt|FeatureCloseTilt, asCover(ToggleTilt))
	return c
}

// IsClosed reports whether a cover is closed (is_closed).
func IsClosed(h *core.Hass, entityID string) bool {
	return h.States.IsState(entityID, StateClosed)
}
