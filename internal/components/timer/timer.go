// Package timer is the timer helper: countdowns that automations start,
// pause and cancel, kept in the timer storage collection.
package timer

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the component's domain.
const Domain = "timer"

const (
	idle   = "idle"
	active = "active"
	paused = "paused"
)

// storageFields is STORAGE_FIELDS.
var storageFields = []schema.Field{
	schema.F(schema.Required("name"), schema.String),
	schema.F(schema.Optional("icon"), schema.Icon),
	schema.F(schema.Default("duration", int64(0)), schema.TimePeriod),
	schema.F(schema.Default("restore", false), schema.Boolean),
}

// yamlItem is the value schema of CONFIG_SCHEMA.
var yamlItem = schema.All(collection.NoneToEmpty, schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("name"), schema.String),
	schema.F(schema.Optional("icon"), schema.Icon),
	schema.F(schema.Default("duration", int64(0)), schema.All(schema.TimePeriod, func(v any) (any, error) {
		return formatDuration(v.(pyval.TimeDelta).Duration()), nil
	})),
	schema.F(schema.Default("restore", false), schema.Boolean),
).Validate)

// formatDuration is _format_timedelta: H:MM:SS, the fraction dropped.
func formatDuration(d time.Duration) string {
	total := d.Seconds()
	h := math.Floor(total / 3600)
	rem := total - h*3600
	m := math.Floor(rem / 60)
	return fmt.Sprintf("%d:%02d:%02d", int64(h), int64(m), int64(rem-m*60))
}

// period is cv.time_period as a Duration.
func period(v any) (time.Duration, error) {
	d, err := schema.TimePeriod(v)
	if err != nil {
		return 0, err
	}
	return d.(pyval.TimeDelta).Duration(), nil
}

// configured is cv.time_period_str(config["duration"]).
func configured(config *pyval.Dict) time.Duration {
	v, _ := config.GetStr("duration")
	d, err := schema.TimePeriodStr(v)
	if err != nil {
		return 0
	}
	return d.(pyval.TimeDelta).Duration()
}

func restoreOf(config *pyval.Dict) bool {
	v, _ := config.GetStr("restore")
	return v == true
}

// Timer is a timer entity. Its fields are guarded by the attribute lock.
type Timer struct {
	entity.Base
	entity.Restore
	configured     time.Duration
	running        time.Duration
	remaining      *time.Duration
	end            *time.Time
	state          string
	lastTransition *string
	restore        bool
	cancel         func() // the finish listener
	editable       bool
}

func newTimer(config *pyval.Dict, editable bool) collection.Entity {
	e := &Timer{state: idle, editable: editable}
	e.applyConfig(config)
	e.running = e.configured
	e.Attr.ForceUpdate = entity.Set(true)
	return e
}

func (e *Timer) applyConfig(config *pyval.Dict) {
	collection.HelperAttrs(&e.Base, config, e.editable)
	e.configured = configured(config)
	e.restore = restoreOf(config)
}

// State implements entity.Entity.
func (e *Timer) State() any { return e.state }

// ExtraStateAttributes implements entity.Entity.
func (e *Timer) ExtraStateAttributes() *pyval.Dict {
	var last any
	if e.lastTransition != nil {
		last = *e.lastTransition
	}
	d := pyval.DictOf("duration", formatDuration(e.running), "editable", e.editable, "last_transition", last)
	if e.end != nil {
		_ = d.Set("finishes_at", isoformat(*e.end))
	}
	if e.remaining != nil {
		_ = d.Set("remaining", formatDuration(*e.remaining))
	}
	if e.restore {
		_ = d.Set("restore", true)
	}
	return d
}

func isoformat(t time.Time) string { return pyval.FromInstant(t, pyval.UTC).IsoFormat("T") }

// now is dt_util.utcnow().replace(microsecond=0).
func (e *Timer) now() time.Time { return e.Hass().Now().UTC().Truncate(time.Second) }

// stop cancels the finish listener. Call it with the attribute lock held.
func (e *Timer) stop() {
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
}

// arm sets the finish listener for e.end. Call it with the attribute lock
// held.
func (e *Timer) arm() {
	end := *e.end
	e.cancel = e.Hass().TrackPointInUTCTime(end, func(time.Time) { e.finished(end) })
}

// reset goes idle. Call it with the attribute lock held.
func (e *Timer) reset() {
	e.state = idle
	e.end = nil
	e.remaining = nil
	e.running = e.configured
}

// transition runs fn under the attribute lock; when fn returns an event,
// the state is written and the event fired (_fire_event_and_write_state).
func (e *Timer) transition(fn func() (event string, extra *pyval.Dict)) {
	var event string
	var extra *pyval.Dict
	e.Mutate(func() {
		event, extra = fn()
		if event != "" {
			name := event[len(Domain)+1:]
			e.lastTransition = &name
		}
	})
	if event != "" {
		e.writeAndFire(event, extra)
	}
}

func (e *Timer) writeAndFire(event string, extra *pyval.Dict) {
	entity.WriteState(e)
	data := pyval.DictOf("entity_id", e.EntityID())
	if extra != nil {
		for i := range extra.Len() {
			k, v := extra.At(i)
			_ = data.Set(k, v)
		}
	}
	_ = e.Hass().Bus.Fire(event, data, core.OriginLocal, nil)
}

// start is async_start; a zero duration resumes or restarts.
func (e *Timer) start(duration time.Duration) {
	e.transition(func() (string, *pyval.Dict) { return e.startLocked(duration), nil })
}

func (e *Timer) startLocked(duration time.Duration) string {
	e.stop()
	event := "timer.started"
	if e.state == active || e.state == paused {
		event = "timer.restarted"
	}
	e.state = active
	if duration != 0 {
		e.running = duration
		e.remaining = &duration
	} else if e.remaining == nil || *e.remaining == 0 {
		r := e.running
		e.remaining = &r
	}
	end := e.now().Add(*e.remaining)
	e.end = &end
	e.arm()
	return event
}

// change is async_change. It checks the new remaining time against the
// remaining time of the last start, as HA does.
func (e *Timer) change(duration time.Duration) error {
	var err error
	e.Mutate(func() {
		fail := func(key string) {
			err = &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: key,
				Placeholders: map[string]string{"entity_id": e.EntityID()}}
		}
		if e.cancel == nil || e.end == nil {
			fail("timer_not_running")
			return
		}
		newRemaining := e.end.Add(duration).Sub(e.now())
		if e.remaining != nil && *e.remaining != 0 && newRemaining > e.running {
			fail("change_beyond_duration")
			return
		}
		if e.remaining != nil && *e.remaining != 0 && *e.remaining+duration < 0 {
			fail("change_negative_remaining")
			return
		}
		e.stop()
		end := e.end.Add(duration)
		e.end = &end
		e.remaining = &newRemaining
		e.arm()
	})
	if err != nil {
		return err
	}
	e.writeAndFire("timer.changed", nil)
	return nil
}

// pause is async_pause.
func (e *Timer) pause() {
	e.transition(func() (string, *pyval.Dict) {
		if e.cancel == nil || e.end == nil {
			return "", nil
		}
		e.stop()
		r := e.end.Sub(e.now())
		e.remaining = &r
		e.state = paused
		e.end = nil
		return "timer.paused", nil
	})
}

// cancelTimer is async_cancel.
func (e *Timer) cancelTimer() {
	e.transition(func() (string, *pyval.Dict) {
		if e.state == idle {
			return "", nil
		}
		e.stop()
		e.reset()
		return "timer.cancelled", nil
	})
}

// finish is async_finish.
func (e *Timer) finish() {
	e.transition(func() (string, *pyval.Dict) { return e.finishLocked() })
}

func (e *Timer) finishLocked() (string, *pyval.Dict) {
	if e.state == idle {
		return "", nil
	}
	e.stop()
	end := e.now()
	if e.end != nil {
		end = *e.end
	}
	e.reset()
	return "timer.finished", pyval.DictOf("finished_at", isoformat(end))
}

// finished is _async_finished. A listener cancelled after it fired finds
// a different end and does nothing.
func (e *Timer) finished(at time.Time) {
	e.transition(func() (string, *pyval.Dict) {
		if e.state != active || e.end == nil || !e.end.Equal(at) {
			return "", nil
		}
		e.cancel = nil
		e.reset()
		return "timer.finished", pyval.DictOf("finished_at", isoformat(at))
	})
}

// AddedToHass restores the last state when the config says so: a timer
// that was active resumes, or finishes if its end has passed.
func (e *Timer) AddedToHass(context.Context) error {
	var restore bool
	e.Mutate(func() { restore = e.restore })
	last := e.LastState()
	if !restore || last == nil {
		return nil
	}
	attr := func(k string) (any, error) {
		v, ok := last.Attributes.GetStr(k)
		if !ok {
			return nil, pyval.Errorf("KeyError", "%s", pyval.Repr(k))
		}
		return v, nil
	}
	var err error
	var event string
	var extra *pyval.Dict
	e.Mutate(func() {
		e.state = last.State
		e.lastTransition = nil
		if v, _ := last.Attributes.GetStr("last_transition"); v != nil {
			s := pyval.Str(v)
			e.lastTransition = &s
		}
		if e.state == idle {
			return
		}
		var v any
		if v, err = attr("duration"); err != nil {
			return
		}
		if e.running, err = period(v); err != nil {
			return
		}
		if e.state == paused {
			if v, err = attr("remaining"); err != nil {
				return
			}
			var r time.Duration
			if r, err = period(v); err == nil {
				e.remaining = &r
			}
			return
		}
		if v, err = attr("finishes_at"); err != nil {
			return
		}
		if v, err = schema.Datetime(v); err != nil {
			return
		}
		end := v.(pyval.DateTime).Instant()
		if r := end.Sub(e.now()); r > 0 {
			e.remaining = &r
			e.state = paused
			event = e.startLocked(0)
		} else {
			e.end = &end
			event, extra = e.finishLocked()
		}
		name := event[len(Domain)+1:]
		e.lastTransition = &name
	})
	if err != nil || event == "" {
		return err
	}
	e.writeAndFire(event, extra)
	return nil
}

// WillRemoveFromHass cancels the finish listener.
func (e *Timer) WillRemoveFromHass(context.Context) { e.Mutate(e.stop) }

// UpdateConfig implements collection.Entity.
func (e *Timer) UpdateConfig(config *pyval.Dict) {
	entity.Apply(e, func() {
		e.applyConfig(config)
		if e.state == idle {
			e.running = e.configured
		}
	})
}

// formatHook makes the duration JSON serializable.
//
// shortcut: HA formats an update's duration only when the update names
// it, leaving a timedelta that then fails to serialize; the UI always
// sends it, so here it is always formatted.
func formatHook(d *pyval.Dict) *pyval.Dict {
	if v, ok := d.GetStr("duration"); ok {
		if td, ok := v.(pyval.TimeDelta); ok {
			_ = d.Set("duration", formatDuration(td.Duration()))
		}
	}
	return d
}

// Check is CONFIG_SCHEMA for check_config.
func Check(c *config.Config, _ *slog.Logger) (any, error) {
	return collection.ConfigSchema(Domain, yamlItem)(c.Data)
}

// Setup sets up the component (async_setup).
//
// shortcut: the timer conditions and triggers and reproduce_state arrive
// with automations and scenes.
func Setup(env collection.Env) (*collection.Collection, error) {
	hooks := collection.SchemaHooks(schema.NewDict(schema.PreventExtra, storageFields...).Validate)
	create, update := hooks.Create, hooks.Update
	hooks.Create = func(d *pyval.Dict) (*pyval.Dict, error) {
		out, err := create(d)
		if err != nil {
			return nil, err
		}
		return formatHook(out), nil
	}
	hooks.Update = func(item, d *pyval.Dict) (*pyval.Dict, error) {
		out, err := update(item, d)
		if err != nil {
			return nil, err
		}
		return formatHook(out), nil
	}
	comp, coll, err := collection.SetupHelper(env, collection.Helper{Domain: Domain, Minor: 1, Hooks: hooks, Fields: storageFields,
		Item: yamlItem, Create: newTimer})
	if comp == nil {
		return nil, err
	}
	call := func(f func(e *Timer, d time.Duration) error) entity.ServiceFunc {
		return func(_ context.Context, en entity.Entity, c *core.ServiceCall) (any, error) {
			e, ok := en.(*Timer)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			var d time.Duration
			if v, ok := c.Data.GetStr("duration"); ok {
				d = v.(pyval.TimeDelta).Duration()
			}
			return nil, f(e, d)
		}
	}
	durationField := []schema.Field{schema.F(schema.Default("duration", int64(0)), schema.TimePeriod)}
	comp.RegisterEntityService("start", entity.Service{Fields: durationField,
		Func: call(func(e *Timer, d time.Duration) error { e.start(d); return nil })})
	comp.RegisterEntityService("pause", entity.Service{Func: call(func(e *Timer, _ time.Duration) error { e.pause(); return nil })})
	comp.RegisterEntityService("cancel", entity.Service{Func: call(func(e *Timer, _ time.Duration) error { e.cancelTimer(); return nil })})
	comp.RegisterEntityService("finish", entity.Service{Func: call(func(e *Timer, _ time.Duration) error { e.finish(); return nil })})
	comp.RegisterEntityService("change", entity.Service{Fields: durationField, Func: call((*Timer).change)})
	return coll, nil
}
