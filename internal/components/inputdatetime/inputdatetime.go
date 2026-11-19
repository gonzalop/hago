// Package inputdatetime is the input_datetime helper: a date, a time or
// both that the user sets, kept in the input_datetime storage collection.
package inputdatetime

import (
	"context"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the component's domain.
const Domain = "input_datetime"

// storageFields is STORAGE_FIELDS.
var storageFields = []schema.Field{
	schema.F(schema.Required("name"), schema.All(schema.Str, schema.NonEmpty)),
	schema.F(schema.Default("has_date", false), schema.Boolean),
	schema.F(schema.Default("has_time", false), schema.Boolean),
	schema.F(schema.Optional("icon"), schema.Icon),
	schema.F(schema.Optional("initial"), schema.String),
}

func flag(cfg *pyval.Dict, k string) bool {
	v, _ := cfg.GetStr(k)
	return v == true
}

// hasDateOrTime is has_date_or_time.
func hasDateOrTime(v any) (any, error) {
	cfg := v.(*pyval.Dict)
	if flag(cfg, "has_date") || flag(cfg, "has_time") {
		return cfg, nil
	}
	return nil, schema.Errorf("Entity needs at least a date or a time")
}

// validInitial is valid_initial.
func validInitial(v any) (any, error) {
	cfg := v.(*pyval.Dict)
	if initial, _ := cfg.GetStr("initial"); pyval.Truthy(initial) {
		if _, err := parseInitial(cfg, pyval.Date{Year: 2000, Month: 1, Day: 1}); err != nil {
			return nil, err
		}
	}
	return cfg, nil
}

// yamlItem is the value schema of CONFIG_SCHEMA.
var yamlItem = schema.All(schema.NewDict(schema.PreventExtra, collection.YAMLFields(storageFields)...).Validate,
	hasDateOrTime, validInitial)

// combine is datetime.combine(d, t, tz).
func combine(d pyval.Date, t pyval.Time, tz *pyval.TZInfo) pyval.DateTime {
	return pyval.NewDateTime(time.Date(d.Year, d.Month, d.Day, t.Hour, t.Minute, t.Second, t.Micro*1000, time.UTC), tz)
}

func dateOf(dt pyval.DateTime) pyval.Date {
	w := dt.Wall()
	return pyval.Date{Year: w.Year(), Month: w.Month(), Day: w.Day()}
}

func timeOf(dt pyval.DateTime) pyval.Time {
	w := dt.Wall()
	return pyval.Time{Hour: w.Hour(), Minute: w.Minute(), Second: w.Second(), Micro: w.Nanosecond() / 1000}
}

// parseInitial is parse_initial_datetime; today is the local date.
func parseInitial(cfg *pyval.Dict, today pyval.Date) (pyval.DateTime, error) {
	v, _ := cfg.GetStr("initial")
	initial := pyval.Str(v)
	hasDate, hasTime := flag(cfg, "has_date"), flag(cfg, "has_time")
	switch {
	case hasDate && hasTime:
		if dt, ok := dtutil.ParseDatetime(initial); ok {
			return dt, nil
		}
		return pyval.DateTime{}, schema.Errorf("Initial value '" + initial + "' can't be parsed as a datetime")
	case hasDate:
		if d, ok := dtutil.ParseDate(initial); ok {
			return combine(d, pyval.Time{}, nil), nil
		}
		return pyval.DateTime{}, schema.Errorf("Initial value '" + initial + "' can't be parsed as a date")
	}
	if t, ok := dtutil.ParseTime(initial); ok {
		return combine(today, t, nil), nil
	}
	return pyval.DateTime{}, schema.Errorf("Initial value '" + initial + "' can't be parsed as a time")
}

// InputDatetime is an input_datetime entity.
type InputDatetime struct {
	entity.Base
	entity.Restore
	h        *core.Hass
	editable bool
	config   *pyval.Dict     // guarded by the attribute lock
	cur      *pyval.DateTime // guarded by the attribute lock
}

// newInputDatetime is InputDatetime.__init__ and from_storage.
//
// shortcut: HA raises for an initial value it cannot parse, after the
// storage collection (whose schema does not check it) has kept the item,
// and so creates no entity; here the entity starts without the value.
func newInputDatetime(h *core.Hass, config *pyval.Dict, editable bool) collection.Entity {
	e := &InputDatetime{h: h, editable: editable}
	e.applyConfig(config)
	if v, _ := config.GetStr("initial"); !pyval.Truthy(v) {
		return e
	}
	tz := e.zone()
	dt, err := parseInitial(config, dateOf(pyval.FromInstant(h.Now(), tz)))
	if err != nil {
		return e
	}
	if dt.Naive() {
		dt = pyval.NewDateTime(dt.Wall(), tz)
	} else {
		dt = pyval.FromInstant(dt.Instant(), tz)
	}
	e.cur = &dt
	return e
}

func (e *InputDatetime) zone() *pyval.TZInfo { return dtutil.Zone(e.h.TimeZone()) }

func (e *InputDatetime) applyConfig(config *pyval.Dict) {
	e.config = config
	collection.HelperAttrs(&e.Base, config, e.editable)
}

func (e *InputDatetime) hasDate() bool { return flag(e.config, "has_date") }
func (e *InputDatetime) hasTime() bool { return flag(e.config, "has_time") }

// State implements entity.Entity.
func (e *InputDatetime) State() any {
	if e.cur == nil {
		return nil
	}
	w := e.cur.Wall()
	switch {
	case e.hasDate() && e.hasTime():
		return w.Format(time.DateTime)
	case e.hasDate():
		return w.Format(time.DateOnly)
	}
	return w.Format(time.TimeOnly)
}

// CapabilityAttributes implements entity.Entity.
func (e *InputDatetime) CapabilityAttributes() *pyval.Dict {
	return pyval.DictOf("has_date", e.hasDate(), "has_time", e.hasTime())
}

// ExtraStateAttributes implements entity.Entity.
func (e *InputDatetime) ExtraStateAttributes() *pyval.Dict {
	attrs := pyval.DictOf("editable", e.editable)
	if e.cur == nil {
		return attrs
	}
	w := e.cur.Wall()
	if e.hasDate() {
		_ = attrs.Set("year", int64(w.Year()))
		_ = attrs.Set("month", int64(w.Month()))
		_ = attrs.Set("day", int64(w.Day()))
	}
	if e.hasTime() {
		_ = attrs.Set("hour", int64(w.Hour()))
		_ = attrs.Set("minute", int64(w.Minute()))
		_ = attrs.Set("second", int64(w.Second()))
	}
	var ts any
	switch {
	case !e.hasDate():
		ts = int64(w.Hour()*3600 + w.Minute()*60 + w.Second())
	case !e.hasTime():
		ts = timestamp(combine(dateOf(*e.cur), pyval.Time{}, e.zone()))
	default:
		ts = timestamp(*e.cur)
	}
	_ = attrs.Set("timestamp", ts)
	return attrs
}

// timestamp is datetime.timestamp(): naive datetimes are in the system's
// local time.
func timestamp(dt pyval.DateTime) float64 {
	t := dt.Instant()
	if dt.Naive() {
		w := dt.Wall()
		t = time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), time.Local)
	}
	return float64(t.Unix()) + float64(t.Nanosecond()/1000)/1e6
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (*InputDatetime) UnrecordedAttributes() []string {
	return []string{"editable", "has_date", "has_time"}
}

// AddedToHass restores the last value unless the config sets an initial
// one; without either it is today at midnight.
func (e *InputDatetime) AddedToHass(context.Context) error {
	var set bool
	e.Mutate(func() { set = e.cur != nil })
	if set {
		return nil
	}
	tz := e.zone()
	today := dateOf(pyval.FromInstant(e.h.Now(), tz))
	def := combine(today, pyval.Time{}, nil)
	last := e.LastState()
	e.Mutate(func() {
		if last == nil {
			e.cur = &def // naive, as in HA
			return
		}
		cur := def
		switch {
		case e.hasDate() && e.hasTime():
			if dt, ok := dtutil.ParseDatetime(last.State); ok {
				cur = dt
			}
		case e.hasDate():
			if d, ok := dtutil.ParseDate(last.State); ok {
				cur = combine(d, pyval.Time{}, nil)
			}
		default:
			if t, ok := dtutil.ParseTime(last.State); ok {
				cur = combine(today, t, nil)
			}
		}
		cur = pyval.NewDateTime(cur.Wall(), tz)
		e.cur = &cur
	})
	return nil
}

// setDatetime is async_set_datetime.
func (e *InputDatetime) setDatetime(data *pyval.Dict) error {
	tz := e.zone()
	var date *pyval.Date
	var tm *pyval.Time
	if v, ok := data.GetStr("date"); ok {
		date = asDate(v)
	}
	if v, ok := data.GetStr("time"); ok {
		t := v.(pyval.Time)
		tm = &t
	}
	var dt *pyval.DateTime
	if v, ok := data.GetStr("datetime"); ok {
		d := v.(pyval.DateTime)
		dt = &d
	}
	if v, ok := data.GetStr("timestamp"); ok {
		d := fromTimestamp(v.(float64), tz)
		dt = &d
	}
	if dt != nil {
		d, t := dateOf(*dt), timeOf(*dt)
		date, tm = &d, &t
	}
	var err error
	entity.Apply(e, func() {
		if !e.hasDate() {
			date = nil
		}
		if !e.hasTime() {
			tm = nil
		}
		if date == nil && tm == nil {
			err = schema.Errorf("Nothing to set")
			return
		}
		if date == nil {
			d := dateOf(*e.cur)
			date = &d
		}
		if tm == nil {
			t := timeOf(*e.cur)
			tm = &t
		}
		cur := combine(*date, *tm, tz)
		e.cur = &cur
	})
	return err
}

func asDate(v any) *pyval.Date {
	switch x := v.(type) {
	case pyval.Date:
		return &x
	case pyval.DateTime:
		d := dateOf(x)
		return &d
	}
	return nil
}

// fromTimestamp is dt_util.as_local(dt_util.utc_from_timestamp(ts)).
func fromTimestamp(ts float64, tz *pyval.TZInfo) pyval.DateTime {
	sec := math.Floor(ts)
	us := math.RoundToEven((ts - sec) * 1e6)
	return pyval.FromInstant(time.Unix(int64(sec), int64(us)*1000).UTC(), tz)
}

// UpdateConfig implements collection.Entity.
func (e *InputDatetime) UpdateConfig(config *pyval.Dict) {
	entity.Apply(e, func() { e.applyConfig(config) })
}

// validateSetAttrs is _validate_set_datetime_attrs.
func validateSetAttrs(data *pyval.Dict) (*pyval.Dict, error) {
	n := 0
	if _, ok := data.GetStr("date"); ok {
		n++
	} else if _, ok := data.GetStr("time"); ok {
		n++
	}
	for _, k := range []string{"datetime", "timestamp"} {
		if _, ok := data.GetStr(k); ok {
			n++
		}
	}
	if n > 1 {
		keys := make([]string, 0, data.Len())
		for i := range data.Len() {
			k, _ := data.At(i)
			keys = append(keys, pyval.Str(k))
		}
		return nil, schema.Errorf("Cannot use together: " + strings.Join(keys, ", "))
	}
	return data, nil
}

var atLeastOne = schema.AtLeastOneKey("date", "time", "datetime", "timestamp")

// Check is CONFIG_SCHEMA for check_config.
func Check(c *config.Config, _ *slog.Logger) (any, error) {
	return collection.ConfigSchema(Domain, yamlItem)(c.Data)
}

// Setup sets up the component (async_setup).
func Setup(env collection.Env) (*collection.Collection, error) {
	h := env.Entities.Hass()
	hooks := collection.SchemaHooks(schema.All(schema.NewDict(schema.PreventExtra, storageFields...).Validate, hasDateOrTime))
	comp, coll, err := collection.SetupHelper(env, collection.Helper{Domain: Domain, Minor: 1, Hooks: hooks, Fields: storageFields,
		Item: yamlItem, Create: func(item *pyval.Dict, editable bool) collection.Entity {
			return newInputDatetime(h, item, editable)
		}})
	if comp == nil {
		return nil, err
	}
	comp.RegisterEntityService("set_datetime", entity.Service{
		Fields: []schema.Field{
			schema.F(schema.Optional("date"), schema.Date),
			schema.F(schema.Optional("time"), schema.Time),
			schema.F(schema.Optional("datetime"), schema.Datetime),
			schema.F(schema.Optional("timestamp"), schema.CoerceFloat),
		},
		Validate: func(d *pyval.Dict) (*pyval.Dict, error) {
			if _, err := atLeastOne(d); err != nil {
				return nil, err
			}
			return validateSetAttrs(d)
		},
		Func: func(_ context.Context, en entity.Entity, call *core.ServiceCall) (any, error) {
			e, ok := en.(*InputDatetime)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, e.setDatetime(call.Data)
		},
	})
	return coll, nil
}
