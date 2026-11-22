// Package date is the date domain (homeassistant/components/date):
// entities holding a date that can be set.
package date

import (
	"context"
	"errors"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the date domain.
const Domain = "date"

// ScanInterval is the polling interval of date platforms.
const ScanInterval = 30 * time.Second

// AttrDate is the set_value argument.
const AttrDate = "date"

// ServiceSetValue is the set_value service.
const ServiceSetValue = "set_value"

// Valuer is native_value; Entity implements it from AttrNativeValue and
// an integration may override it.
type Valuer interface {
	// NativeValue is unset when HA's _attr_native_value is missing,
	// which fails the state write (AttributeError).
	NativeValue() entity.Opt[*pyval.Date]
}

// ValueSetter is async_set_value.
type ValueSetter interface {
	SetValue(ctx context.Context, value pyval.Date) error
}

// Entity is the base of date entities (DateEntity). Set AttrNativeValue
// (or override NativeValue) and implement ValueSetter. Its device class is
// always None.
type Entity struct {
	entity.Base
	AttrNativeValue entity.Opt[*pyval.Date]
}

// NativeValue implements Valuer.
func (e *Entity) NativeValue() entity.Opt[*pyval.Date] { return e.AttrNativeValue }

// DeviceClass is None (final).
func (e *Entity) DeviceClass() *string { return nil }

// State is the ISO date (final).
func (e *Entity) State() any {
	v := e.NativeValue
	if s, ok := e.Self().(Valuer); ok {
		v = s.NativeValue
	}
	d, set := v().Get()
	if !set {
		return &entity.StateError{Err: errors.New("AttributeError: native_value")}
	}
	if d == nil {
		return nil
	}
	return d.PyStr()
}

// AddedToHass fails the add when the state cannot be calculated, as the
// first state write raising does in HA. An integration that implements
// its own AddedToHass must call this one.
func (e *Entity) AddedToHass(context.Context) error {
	var st any
	e.Mutate(func() { st = e.State() })
	if se, ok := st.(*entity.StateError); ok {
		return se.Err
	}
	return nil
}

// Setup creates the date component and registers set_value (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(ServiceSetValue, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(AttrDate), schema.Date)},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			v, _ := call.Data.GetStr(AttrDate)
			d, ok := v.(pyval.Date)
			if dt, isDT := v.(pyval.DateTime); isDT {
				// shortcut: cv.date passes a datetime through and HA's
				// entity gets it as is; hago passes its date.
				w := dt.Wall()
				d, ok = pyval.Date{Year: w.Year(), Month: w.Month(), Day: w.Day()}, true
			}
			s, isSetter := e.(ValueSetter)
			if !ok || !isSetter {
				return nil, entity.ErrNotImplemented
			}
			return nil, s.SetValue(ctx, d)
		},
	})
	return c
}
