// Package schedule is the schedule helper: weekly time ranges that turn
// an entity on and off, kept in the schedule storage collection.
package schedule

import (
	"context"
	"log/slog"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
)

// Domain is the component's domain.
const Domain = "schedule"

// weekdays is WEEKDAY_TO_CONF: Monday is 0.
var weekdays = []string{"monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday"}

// schemaDays is the order the schemas iterate CONF_ALL_DAYS, a set: its
// order under PYTHONHASHSEED=0, which the goldens use. It is where
// defaulted days land in a created item.
var schemaDays = []string{"sunday", "friday", "wednesday", "thursday", "saturday", "monday", "tuesday"}

// timeMax is datetime.time.max, which "24:00" stands for.
var timeMax = pyval.Time{Hour: 23, Minute: 59, Second: 59, Micro: 999999}

func before(a, b pyval.Time) bool { c, _ := a.PyCompare(b); return c < 0 }

// customValue is probatio.Any(bool, str, int, float).
func customValue(v any) (any, error) {
	switch v.(type) {
	case bool, string, int64, *big.Int, float64:
		return v, nil
	}
	return nil, schema.Errorf("expected bool or str or int or float")
}

// customData is CUSTOM_DATA_SCHEMA.
var customData = schema.All(func(v any) (any, error) {
	if _, ok := v.(*pyval.Dict); !ok {
		return nil, schema.Errorf("expected a mapping")
	}
	return v, nil
}, schema.StrKeyed(customValue))

// deserializeTime is deserialize_to_time: "24:00" is time.max.
func deserializeTime(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return schema.Time(v)
	}
	parts := strings.Split(s, ":")
	if len(parts) < 2 {
		return schema.Time(v)
	}
	var hm [2]int64
	for i := range hm {
		n, err := schema.CoerceInt(parts[i])
		if err != nil {
			return nil, schema.Errorf("not a valid value: invalid literal for int() with base 10: " + pyval.Repr(parts[i]))
		}
		hm[i] = n.(int64)
	}
	if hm[0] == 24 && hm[1] == 0 {
		return timeMax, nil
	}
	return schema.Time(v)
}

// timeRange is TIME_RANGE_SCHEMA.
var timeRange = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("from"), schema.Time),
	schema.F(schema.Required("to"), deserializeTime),
	schema.F(schema.Optional("data"), customData)).Validate

// storageTimeRange is STORAGE_TIME_RANGE_SCHEMA.
var storageTimeRange = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("from"), schema.CoerceStr),
	schema.F(schema.Required("to"), func(v any) (any, error) { // serialize_to_time
		if t, ok := v.(pyval.Time); ok && t == timeMax {
			return "24:00:00", nil
		}
		return pyval.Str(v), nil
	}),
	schema.F(schema.Optional("data"), customData)).Validate

func rangeTime(r any, k string) pyval.Time {
	v, _ := r.(*pyval.Dict).GetStr(k)
	t, _ := v.(pyval.Time)
	return t
}

// validSchedule is valid_schedule: the ranges sorted by start, each
// ending after it starts and none overlapping.
func validSchedule(v any) (any, error) {
	items := append([]any{}, v.(*pyval.List).Items...)
	sort.SliceStable(items, func(i, j int) bool { return before(rangeTime(items[i], "from"), rangeTime(items[j], "from")) })
	var prev *pyval.Time
	for _, r := range items {
		from, to := rangeTime(r, "from"), rangeTime(r, "to")
		if !before(from, to) {
			return nil, schema.Errorf("Invalid time range, from " + pyval.Str(from) + " is after " + pyval.Str(to))
		}
		if prev != nil && before(from, *prev) {
			return nil, schema.Errorf("Overlapping times found in schedule")
		}
		prev = &to
	}
	return pyval.NewList(items...), nil
}

func dayFields(storage bool) []schema.Field {
	fs := make([]schema.Field, len(schemaDays))
	for i, day := range schemaDays {
		vs := []schema.Validator{schema.EnsureList, schema.ListOf(timeRange), validSchedule}
		if storage {
			vs = append(vs, schema.ListOf(storageTimeRange))
		}
		fs[i] = schema.F(schema.Default(day, pyval.NewList()), schema.All(vs...))
	}
	return fs
}

// baseFields is BASE_SCHEMA.
var baseFields = []schema.Field{
	schema.F(schema.Required("name"), schema.All(schema.Str, schema.NonEmpty)),
	schema.F(schema.Optional("icon"), schema.Icon),
}

// storageFields is BASE_SCHEMA | STORAGE_SCHEDULE_SCHEMA.
var storageFields = append(append([]schema.Field{}, baseFields...), dayFields(true)...)

// yamlItem is the value schema of CONFIG_SCHEMA: BASE_SCHEMA |
// SCHEDULE_SCHEMA.
var yamlItem = schema.NewDict(schema.PreventExtra, append(append([]schema.Field{}, baseFields...), dayFields(false)...)...).Validate

// entitySchema is ENTITY_SCHEMA.
var entitySchema = schema.NewDict(schema.PreventExtra,
	append(append([]schema.Field{schema.F(schema.Required("id"), schema.String)}, baseFields...), dayFields(false)...)...).Validate

// storageSchema is STORAGE_SCHEMA.
var storageSchema = schema.NewDict(schema.PreventExtra,
	append([]schema.Field{schema.F(schema.Required("id"), schema.String)}, storageFields...)...).Validate

// Schedule is a schedule entity.
type Schedule struct {
	entity.Base
	config     *pyval.Dict // ENTITY_SCHEMA output; guarded by the attribute lock
	state      string      // guarded by the attribute lock
	attrs      *pyval.Dict // guarded by the attribute lock
	unrecorded []string    // guarded by the attribute lock
	cancel     func()      // guarded by the attribute lock
	removed    bool        // guarded by the attribute lock
}

func newSchedule(item *pyval.Dict, editable bool) collection.Entity {
	e := &Schedule{state: "off"}
	e.Attr.HasEntityName = entity.Set(true)
	e.Attr.CapabilityAttributes = pyval.DictOf("editable", editable)
	e.applyConfig(item)
	return e
}

// applyConfig validates the item for the entity. Call it with the
// attribute lock held.
func (e *Schedule) applyConfig(item *pyval.Dict) {
	collection.HelperAttrs(&e.Base, item, false) // the extra attributes are replaced
	e.Attr.ExtraStateAttributes = entity.Opt[*pyval.Dict]{}
	if v, err := entitySchema(item); err == nil {
		e.config = v.(*pyval.Dict)
	} else {
		e.config = pyval.NewDict()
	}
	e.unrecorded = []string{"editable", "next_event"}
	for _, ranges := range e.ranges() {
		for _, r := range ranges {
			if d, ok := r.GetStr("data"); ok {
				for i := range d.(*pyval.Dict).Len() {
					k, _ := d.(*pyval.Dict).At(i)
					e.unrecorded = append(e.unrecorded, k.(string))
				}
			}
		}
	}
}

// ranges returns each weekday's time ranges, Monday first.
func (e *Schedule) ranges() [7][]*pyval.Dict {
	var out [7][]*pyval.Dict
	for i, day := range weekdays {
		v, _ := e.config.GetStr(day)
		if l, ok := v.(*pyval.List); ok {
			for _, r := range l.Items {
				out[i] = append(out[i], r.(*pyval.Dict))
			}
		}
	}
	return out
}

// State implements entity.Entity.
func (e *Schedule) State() any { return e.state }

// ExtraStateAttributes implements entity.Entity.
func (e *Schedule) ExtraStateAttributes() *pyval.Dict { return e.attrs }

// UnrecordedAttributes implements entity.UnrecordedAttributes: editable,
// next_event and every custom data key.
func (e *Schedule) UnrecordedAttributes() []string { return e.unrecorded }

// AddedToHass computes the state and arms the next update.
func (e *Schedule) AddedToHass(context.Context) error {
	e.OnRemove(func() {
		e.Mutate(func() {
			e.removed = true
			e.stop()
		})
	})
	e.update()
	return nil
}

func (e *Schedule) stop() {
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
}

// update is _update: the state now and the next time it may change.
func (e *Schedule) update() {
	h := e.Hass()
	var updated bool
	e.Mutate(func() {
		if e.removed || h == nil {
			return
		}
		e.stop()
		now := pyval.FromInstant(h.Now(), dtutil.Zone(h.TimeZone()))
		next := e.compute(now)
		if next != nil {
			at := next.Instant()
			e.cancel = h.TrackPointInUTCTime(at, func(time.Time) { e.update() })
		}
		updated = true
	})
	if updated {
		entity.WriteState(e)
	}
}

// compute sets the state and attributes for now and returns the next
// event. Call it with the attribute lock held.
func (e *Schedule) compute(now pyval.DateTime) *pyval.DateTime {
	wall := now.Wall()
	clock := pyval.Time{Hour: wall.Hour(), Minute: wall.Minute(), Second: wall.Second(), Micro: wall.Nanosecond() / 1000}
	weekday := (int(wall.Weekday()) + 6) % 7
	days := e.ranges()
	e.state = "off"
	var data *pyval.Dict
	for _, r := range days[weekday] {
		from, to := rangeTime(r, "from"), rangeTime(r, "to")
		if before(clock, from) {
			continue
		}
		if before(clock, to) || to == timeMax {
			e.state = "on"
			if d, ok := r.GetStr("data"); ok {
				data = d.(*pyval.Dict)
			}
			break
		}
	}
	var next *pyval.DateTime
	for day := 0; day < 8 && next == nil; day++ {
		var times []pyval.Time
		for _, r := range days[(weekday+day)%7] {
			times = append(times, rangeTime(r, "from"), rangeTime(r, "to"))
		}
		sort.SliceStable(times, func(i, j int) bool { return before(times[i], times[j]) })
		for _, t := range times {
			var cand pyval.DateTime
			if t == timeMax { // midnight of the following day
				cand = pyval.NewDateTime(time.Date(wall.Year(), wall.Month(), wall.Day()+day+1, 0, 0, 0, 0, time.UTC), now.TZ)
			} else {
				cand = pyval.NewDateTime(time.Date(wall.Year(), wall.Month(), wall.Day()+day, t.Hour, t.Minute, t.Second, t.Micro*1000, time.UTC), now.TZ)
				cand.Fold = now.Fold
			}
			// Same tzinfo: Python compares the wall clocks.
			if cand.Wall().After(wall) {
				next = &cand
				break
			}
		}
	}
	var nextAttr any
	if next != nil {
		nextAttr = *next
	}
	e.attrs = pyval.DictOf("next_event", nextAttr)
	if data != nil && data.Len() > 0 {
		for i := range data.Len() {
			k, v := data.At(i)
			_ = e.attrs.Set(k, v)
		}
	}
	return next
}

// UpdateConfig implements collection.Entity.
func (e *Schedule) UpdateConfig(item *pyval.Dict) {
	e.Mutate(func() {
		e.applyConfig(item)
		e.stop()
	})
	e.update()
}

// getSchedule is get_schedule.
func (e *Schedule) getSchedule() *pyval.Dict {
	out := pyval.NewDict()
	e.Mutate(func() {
		for _, day := range weekdays {
			v, _ := e.config.GetStr(day)
			_ = out.Set(day, v)
		}
	})
	return out
}

// loadData is _async_load_data: stored items pass STORAGE_SCHEMA.
func loadData(s *storage.Store) (any, error) {
	raw, err := s.Load()
	d, ok := raw.(*pyval.Dict)
	if !ok || err != nil {
		return raw, err
	}
	items, _ := d.GetStr("items")
	l, ok := items.(*pyval.List)
	if !ok {
		return raw, nil
	}
	for i, x := range l.Items {
		v, err := storageSchema(x)
		if err != nil {
			return nil, err
		}
		l.Items[i] = v
	}
	return raw, nil
}

// Check is CONFIG_SCHEMA for check_config.
func Check(c *config.Config, _ *slog.Logger) (any, error) {
	return collection.ConfigSchema(Domain, yamlItem)(c.Data)
}

// Setup sets up the component (async_setup).
func Setup(env collection.Env) (*collection.Collection, error) {
	validate := schema.NewDict(schema.PreventExtra, storageFields...).Validate
	hooks := collection.SchemaHooks(validate)
	// _process_create_data and _update_data validate but keep the data
	// as given (the websocket schema already transformed it).
	hooks.Create = func(d *pyval.Dict) (*pyval.Dict, error) {
		if _, err := validate(d); err != nil {
			return nil, err
		}
		return d, nil
	}
	hooks.Update = func(item, d *pyval.Dict) (*pyval.Dict, error) {
		if _, err := validate(d); err != nil {
			return nil, err
		}
		id, _ := item.GetStr("id")
		out := pyval.DictOf("id", id)
		for i := range d.Len() {
			k, x := d.At(i)
			_ = out.Set(k, x)
		}
		return out, nil
	}
	hooks.LoadData = loadData
	comp, coll, err := collection.SetupHelper(env, collection.Helper{Domain: Domain, Minor: 1, Hooks: hooks, Fields: storageFields,
		Item: yamlItem, Create: newSchedule})
	if comp == nil {
		return nil, err
	}
	comp.RegisterEntityService("get_schedule", entity.Service{
		SupportsResponse: core.ResponseOnly,
		Func: func(_ context.Context, en entity.Entity, _ *core.ServiceCall) (any, error) {
			e, ok := en.(*Schedule)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return e.getSchedule(), nil
		},
	})
	return coll, nil
}
