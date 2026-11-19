// Package counter is the counter helper: integers that automations count
// up and down, kept in the counter storage collection.
package counter

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the component's domain.
const Domain = "counter"

var optInt = schema.Any(schema.Literal(nil), schema.CoerceInt)

// storageFields is STORAGE_FIELDS.
var storageFields = []schema.Field{
	schema.F(schema.Optional("icon"), schema.Icon),
	schema.F(schema.Default("initial", int64(0)), schema.CoerceInt),
	schema.F(schema.Required("name"), schema.All(schema.String, schema.NonEmpty)),
	schema.F(schema.Default("maximum", nil), optInt),
	schema.F(schema.Default("minimum", nil), optInt),
	schema.F(schema.Default("restore", true), schema.Boolean),
	schema.F(schema.Default("step", int64(1)), schema.PositiveInt),
}

// yamlItem is the value schema of CONFIG_SCHEMA.
var yamlItem = schema.All(collection.NoneToEmpty, schema.NewDict(schema.PreventExtra, collection.YAMLFields(storageFields)...).Validate)

// Counter is a counter entity.
type Counter struct {
	entity.Base
	entity.Restore
	editable bool
	config   *pyval.Dict // guarded by the attribute lock
	state    int64       // guarded by the attribute lock
}

func newCounter(config *pyval.Dict, editable bool) collection.Entity {
	e := &Counter{editable: editable, state: get(config, "initial")}
	e.applyConfig(config)
	return e
}

// get returns an int config value; 0 for None.
func get(config *pyval.Dict, k string) int64 {
	v, _ := config.GetStr(k)
	i, _ := v.(int64)
	return i
}

func (e *Counter) applyConfig(config *pyval.Dict) {
	e.config = config
	collection.HelperAttrs(&e.Base, config, e.editable)
	attrs := pyval.DictOf("editable", e.editable, "initial", get(config, "initial"), "step", get(config, "step"))
	for _, k := range []string{"minimum", "maximum"} {
		if v, _ := config.GetStr(k); v != nil {
			_ = attrs.Set(k, v)
		}
	}
	e.Attr.ExtraStateAttributes = entity.Set(attrs)
}

// State implements entity.Entity.
func (e *Counter) State() any { return e.state }

// bound returns the config's minimum or maximum, if set.
func (e *Counter) bound(k string) (int64, bool) {
	v, _ := e.config.GetStr(k)
	i, ok := v.(int64)
	return i, ok
}

// next is compute_next_state. Call it with the attribute lock held.
func (e *Counter) next(state int64) int64 {
	if lo, ok := e.bound("minimum"); ok {
		state = max(lo, state)
	}
	if hi, ok := e.bound("maximum"); ok {
		state = min(hi, state)
	}
	return state
}

// AddedToHass restores the last value when the config says so.
func (e *Counter) AddedToHass(context.Context) error {
	var restore bool
	e.Mutate(func() { v, _ := e.config.GetStr("restore"); restore = v == true })
	last := e.LastState()
	if !restore || last == nil {
		return nil
	}
	v, err := schema.CoerceInt(last.State)
	if err != nil {
		return pyval.ValueError("invalid literal for int() with base 10: %s", pyval.Repr(last.State))
	}
	e.Mutate(func() { e.state = e.next(v.(int64)) })
	return nil
}

// set writes the state fn computes from the current one.
func (e *Counter) set(fn func(int64) int64) {
	entity.Apply(e, func() { e.state = fn(e.state) })
}

// setValue is async_set_value.
func (e *Counter) setValue(value int64) error {
	var err error
	e.Mutate(func() {
		id := e.EntityID()
		if hi, ok := e.bound("maximum"); ok && value > hi {
			err = fmt.Errorf("Value %d for %s exceeding the maximum value of %d", value, id, hi)
		} else if lo, ok := e.bound("minimum"); ok && value < lo {
			err = fmt.Errorf("Value %d for %s exceeding the minimum value of %d", value, id, lo)
		} else if step := get(e.config, "step"); step == 0 {
			err = errors.New("division by zero") // Python 3.14's ZeroDivisionError
		} else if pymod(value, step) != 0 {
			err = fmt.Errorf("Value %d for %s is not a multiple of the step size %d", value, id, step)
		}
	})
	if err != nil {
		return err
	}
	e.set(func(int64) int64 { return value })
	return nil
}

// pymod is Python's a % b for b > 0.
func pymod(a, b int64) int64 { return (a%b + b) % b }

// UpdateConfig implements collection.Entity.
func (e *Counter) UpdateConfig(config *pyval.Dict) {
	entity.Apply(e, func() {
		e.applyConfig(config)
		e.state = e.next(e.state)
	})
}

// Check is CONFIG_SCHEMA for check_config.
func Check(c *config.Config, _ *slog.Logger) (any, error) {
	return collection.ConfigSchema(Domain, yamlItem)(c.Data)
}

// Setup sets up the component (async_setup).
//
// shortcut: the counter conditions and triggers arrive with automations.
func Setup(env collection.Env) (*collection.Collection, error) {
	hooks := collection.SchemaHooks(schema.NewDict(schema.PreventExtra, storageFields...).Validate)
	comp, coll, err := collection.SetupHelper(env, collection.Helper{Domain: Domain, Minor: 1, Hooks: hooks, Fields: storageFields,
		Item: yamlItem, NoReload: true, Create: newCounter})
	if comp == nil {
		return nil, err
	}
	call := func(f func(e *Counter, c *core.ServiceCall) error) entity.ServiceFunc {
		return func(_ context.Context, en entity.Entity, c *core.ServiceCall) (any, error) {
			e, ok := en.(*Counter)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, f(e, c)
		}
	}
	comp.RegisterEntityService("increment", entity.Service{Func: call(func(e *Counter, _ *core.ServiceCall) error {
		e.set(func(s int64) int64 { return e.next(s + get(e.config, "step")) })
		return nil
	})})
	comp.RegisterEntityService("decrement", entity.Service{Func: call(func(e *Counter, _ *core.ServiceCall) error {
		e.set(func(s int64) int64 { return e.next(s - get(e.config, "step")) })
		return nil
	})})
	comp.RegisterEntityService("reset", entity.Service{Func: call(func(e *Counter, _ *core.ServiceCall) error {
		e.set(func(int64) int64 { return e.next(get(e.config, "initial")) })
		return nil
	})})
	comp.RegisterEntityService("set_value", entity.Service{
		Fields: []schema.Field{schema.F(schema.Required("value"), schema.CoerceInt)},
		Func: call(func(e *Counter, c *core.ServiceCall) error {
			v, _ := c.Data.GetStr("value")
			return e.setValue(v.(int64))
		}),
	})
	return coll, nil
}
