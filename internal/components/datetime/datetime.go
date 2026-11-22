// Package datetime is the datetime domain
// (homeassistant/components/datetime): entities holding an aware date and
// time that can be set.
package datetime

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the datetime domain.
const Domain = "datetime"

// ScanInterval is the polling interval of datetime platforms.
const ScanInterval = 30 * time.Second

// AttrDatetime is the set_value argument.
const AttrDatetime = "datetime"

// ServiceSetValue is the set_value service.
const ServiceSetValue = "set_value"

// Valuer is native_value; Entity implements it from AttrNativeValue and
// an integration may override it.
type Valuer interface {
	// NativeValue is unset when HA's _attr_native_value is missing,
	// which fails the state write (AttributeError).
	NativeValue() entity.Opt[*pyval.DateTime]
}

// ValueSetter is async_set_value; the value is aware.
type ValueSetter interface {
	SetValue(ctx context.Context, value pyval.DateTime) error
}

// Entity is the base of datetime entities (DateTimeEntity). Set
// AttrNativeValue (or override NativeValue) and implement ValueSetter.
// Its device class is always None.
type Entity struct {
	entity.Base
	AttrNativeValue entity.Opt[*pyval.DateTime]
}

// NativeValue implements Valuer.
func (e *Entity) NativeValue() entity.Opt[*pyval.DateTime] { return e.AttrNativeValue }

// DeviceClass is None (final).
func (e *Entity) DeviceClass() *string { return nil }

// State is the value in UTC, ISO to the second (final). A naive value
// fails the state write.
func (e *Entity) State() any {
	v := e.NativeValue
	if s, ok := e.Self().(Valuer); ok {
		v = s.NativeValue
	}
	dt, set := v().Get()
	if !set {
		return &entity.StateError{Err: errors.New("AttributeError: native_value")}
	}
	if dt == nil {
		return nil
	}
	if dt.Naive() {
		return &entity.StateError{Err: pyval.Errorf("ValueError", "%s", fmt.Sprintf(
			"Invalid datetime: %s provides state '%s', which is missing timezone information", e.EntityID(), dt.PyStr()))}
	}
	return IsoSeconds(dt.AsTimezone(pyval.UTC))
}

// IsoSeconds is isoformat(timespec="seconds").
func IsoSeconds(dt pyval.DateTime) string {
	w := dt.Wall()
	return pyval.NewDateTime(w.Truncate(time.Second), dt.TZ).IsoFormat("T")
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

// Setup creates the datetime component and registers set_value
// (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(ServiceSetValue, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(AttrDatetime), schema.Datetime)},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			v, _ := call.Data.GetStr(AttrDatetime)
			dt, ok := v.(pyval.DateTime)
			s, isSetter := e.(ValueSetter)
			if !ok || !isSetter {
				return nil, entity.ErrNotImplemented
			}
			if dt.Naive() {
				dt = pyval.NewDateTime(dt.Wall(), dtutil.Zone(m.Hass().TimeZone()))
			}
			return nil, s.SetValue(ctx, dt)
		},
	})
	return c
}
