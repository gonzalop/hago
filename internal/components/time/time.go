// Package timecomp is the time domain (homeassistant/components/time):
// entities holding a time of day that can be set.
package timecomp

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the time domain.
const Domain = "time"

// ScanInterval is the polling interval of time platforms.
const ScanInterval = 30 * time.Second

// AttrTime is the set_value argument.
const AttrTime = "time"

// ServiceSetValue is the set_value service.
const ServiceSetValue = "set_value"

// Valuer is native_value; Entity implements it from AttrNativeValue and
// an integration may override it.
type Valuer interface {
	NativeValue() *pyval.Time
}

// ValueSetter is async_set_value.
type ValueSetter interface {
	SetValue(ctx context.Context, value pyval.Time) error
}

// Entity is the base of time entities (TimeEntity). Set AttrNativeValue
// (or override NativeValue) and implement ValueSetter. Its device class is
// always None.
type Entity struct {
	entity.Base
	AttrNativeValue *pyval.Time
}

// NativeValue implements Valuer.
func (e *Entity) NativeValue() *pyval.Time { return e.AttrNativeValue }

// DeviceClass is None (final).
func (e *Entity) DeviceClass() *string { return nil }

// State is the ISO time (final).
func (e *Entity) State() any {
	v := e.NativeValue
	if s, ok := e.Self().(Valuer); ok {
		v = s.NativeValue
	}
	if t := v(); t != nil {
		return t.PyStr()
	}
	return nil
}

// Setup creates the time component and registers set_value (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(ServiceSetValue, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(AttrTime), schema.Time)},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			v, _ := call.Data.GetStr(AttrTime)
			t, ok := v.(pyval.Time)
			s, isSetter := e.(ValueSetter)
			if !ok || !isSetter {
				return nil, entity.ErrNotImplemented
			}
			return nil, s.SetValue(ctx, t)
		},
	})
	return c
}
