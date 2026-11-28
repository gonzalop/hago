// Package recorderws is the recorder's websocket API
// (recorder/websocket_api.py and basic_websocket_api.py): the recorder's
// status and the statistics commands of the frontend's developer tools,
// energy dashboard and statistic cards.
package recorderws

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

const logger = "homeassistant.components.recorder.websocket_api"

// clearTimeout is CLEAR_STATISTICS_TIME_OUT and
// UPDATE_STATISTICS_METADATA_TIME_OUT.
const clearTimeout = 10 * time.Second

// Options are what the API is set up with.
type Options struct {
	Hass     *core.Hass
	Recorder *recorder.Recorder
	WS       *wsapi.API
	Log      *slog.Logger
}

type api struct {
	h     *core.Hass
	r     *recorder.Recorder
	log   *slog.Logger
	usage *dbUsageCache
}

// Setup registers the commands (both async_setup).
func Setup(o Options) {
	if o.Log == nil {
		o.Log = o.Hass.Log
	}
	a := &api{h: o.Hass, r: o.Recorder, log: o.Log.With("logger", logger), usage: &dbUsageCache{}}
	reg := func(typ string, admin, async bool, h wsapi.Handler, fields ...schema.Field) {
		o.WS.Register(&wsapi.Command{Type: typ, Fields: fields, Admin: admin, Async: async, Handler: h})
	}
	reg("recorder/info", false, true, a.info)
	reg("recorder/database_usage", true, true, a.databaseUsage,
		schema.F(schema.Default("refresh", false), schema.Bool))
	reg("recorder/entity_options/get", true, false, a.getEntityOptions,
		schema.F(schema.Required("entity_id"), strictEntityID))
	reg("recorder/adjust_sum_statistics", true, true, a.adjustSumStatistics,
		schema.F(schema.Required("statistic_id"), schema.Str),
		schema.F(schema.Required("start_time"), schema.Str),
		schema.F(schema.Required("adjustment"), schema.Any(schema.Int, schema.Float)),
		schema.F(schema.Required("adjustment_unit_of_measurement"), strOrNone))
	reg("recorder/change_statistics_unit", true, true, a.changeStatisticsUnit,
		schema.F(schema.Required("statistic_id"), schema.Str),
		schema.F(schema.Required("new_unit_of_measurement"), strOrNone),
		schema.F(schema.Required("old_unit_of_measurement"), strOrNone))
	reg("recorder/clear_statistics", true, true, a.clearStatistics,
		schema.F(schema.Required("statistic_ids"), schema.ListOf(schema.Str)),
		schema.F(schema.Inclusive("start_time", "time_range").WithMsg(timeRangeMsg), schema.Datetime),
		schema.F(schema.Inclusive("end_time", "time_range").WithMsg(timeRangeMsg), schema.Datetime))
	reg("recorder/statistic_during_period", false, true, a.statisticDuringPeriod, append([]schema.Field{
		schema.F(schema.Required("statistic_id"), schema.Str),
		schema.F(schema.Optional("types"), schema.ListOf(schema.AnyLiteral("max", "mean", "min", "change"))),
		schema.F(schema.Optional("units"), unitSchema)}, periodFields...)...)
	reg("recorder/statistics_during_period", false, true, a.statisticsDuringPeriod,
		schema.F(schema.Required("start_time"), schema.Str),
		schema.F(schema.Optional("end_time"), schema.Str),
		schema.F(schema.Required("statistic_ids"), schema.All(schema.ListOf(schema.Str), schema.NonEmpty)),
		schema.F(schema.Required("period"), schema.AnyLiteral("5minute", "hour", "day", "week", "month", "year")),
		schema.F(schema.Optional("units"), unitSchema),
		schema.F(schema.Optional("types"), schema.ListOf(
			schema.AnyLiteral("change", "last_reset", "max", "mean", "min", "state", "sum"))))
	reg("recorder/get_statistics_metadata", false, true, a.getStatisticsMetadata,
		schema.F(schema.Optional("statistic_ids"), schema.ListOf(schema.Str)))
	reg("recorder/list_statistic_ids", false, true, a.listStatisticIDs,
		schema.F(schema.Optional("statistic_type"), schema.AnyLiteral("sum", "mean")))
	reg("recorder/import_statistics", true, false, a.importStatistics,
		schema.F(schema.Required("metadata"), importMetaSchema),
		schema.F(schema.Required("stats"), schema.ListOf(importStatSchema)))
	reg("recorder/update_statistics_issues", false, true, a.updateStatisticsIssues)
	reg("recorder/update_statistics_metadata", true, true, a.updateStatisticsMetadata,
		schema.F(schema.Required("statistic_id"), schema.Str),
		schema.F(schema.Optional("unit_class"), strOrNone),
		schema.F(schema.Required("unit_of_measurement"), strOrNone))
	reg("recorder/validate_statistics", false, true, a.validateStatistics)
}

const timeRangeMsg = "start_time and end_time must be provided together"

var strOrNone = schema.Any(schema.Str, schema.Literal(nil))

var number = schema.Any(schema.Int, schema.Float)

// unitSchema is UNIT_SCHEMA: a unit by unit class.
//
// shortcut: an invalid unit's error lists the units by their string
// repr; HA lists its unit enum members (<UnitOfTemperature.KELVIN: 'K'>).
var unitSchema = func() schema.Validator {
	var fs []schema.Field
	for _, c := range recorder.UnitClassConverters() {
		members := make([]any, len(c.ValidUnits))
		for i, u := range c.ValidUnits {
			if u != nil {
				members[i] = *u
			}
		}
		fs = append(fs, schema.F(schema.Optional(c.UnitClass), schema.In(members...)))
	}
	return schema.NewDict(schema.PreventExtra, fs...).Validate
}()

var importMetaSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("has_mean"), schema.Bool),
	schema.F(schema.Optional("mean_type"), schema.In(int64(recorder.MeanNone), int64(recorder.MeanArithmetic),
		int64(recorder.MeanCircular))),
	schema.F(schema.Required("has_sum"), schema.Bool),
	schema.F(schema.Required("name"), strOrNone),
	schema.F(schema.Required("source"), schema.Str),
	schema.F(schema.Required("statistic_id"), schema.Str),
	schema.F(schema.Optional("unit_class"), strOrNone),
	schema.F(schema.Required("unit_of_measurement"), strOrNone),
).Validate

var importStatSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("start"), schema.Datetime),
	schema.F(schema.Optional("mean"), number),
	schema.F(schema.Optional("min"), number),
	schema.F(schema.Optional("max"), number),
	schema.F(schema.Optional("last_reset"), schema.Any(schema.Datetime, schema.Literal(nil))),
	schema.F(schema.Optional("state"), number),
	schema.F(schema.Optional("sum"), number),
).Validate

func strPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func strList(v any) []string {
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil
	}
	out := make([]string, 0, len(l.Items))
	for _, x := range l.Items {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

func numPtr(d *pyval.Dict, key string) *float64 {
	v, ok := d.GetStr(key)
	if !ok {
		return nil
	}
	switch x := v.(type) {
	case int64:
		f := float64(x)
		return &f
	case float64:
		return &x
	case bool:
		f := 0.0
		if x {
			f = 1
		}
		return &f
	}
	return nil
}

func unitsOf(v any) map[string]string {
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return nil
	}
	out := map[string]string{}
	for i := range d.Len() {
		k, x := d.At(i)
		ks, _ := k.(string)
		if s, ok := x.(string); ok {
			out[ks] = s
		}
	}
	return out
}

// asUTC is dt_util.as_utc: a naive datetime is in the instance's zone.
func (a *api) asUTC(dt pyval.DateTime) time.Time {
	if dt.Naive() {
		w := dt.Wall()
		return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(),
			a.h.TimeZone()).UTC()
	}
	return dt.Instant().UTC()
}

// parseTime is dt_util.parse_datetime followed by as_utc (ok false: not
// a datetime).
func (a *api) parseTime(s string) (time.Time, bool, error) {
	dt, ok, err := dtutil.ParseDatetimeErr(s)
	if err != nil || !ok {
		return time.Time{}, false, err
	}
	return a.asUTC(dt), true, nil
}

func (a *api) info(c *wsapi.Conn, m *wsapi.Msg) error {
	a.r.WaitReady(context.Background())
	c.SendResult(m.ID, a.r.Info())
	return nil
}

const (
	dbUsageCacheTime       = time.Hour
	dbUsageRefreshInterval = time.Minute
)

type dbUsagePending struct {
	done chan struct{}
	res  *pyval.Dict
	err  error
}

type dbUsageCache struct {
	mu      sync.Mutex
	usage   *pyval.Dict
	genAt   time.Time
	pending *dbUsagePending
	expire  *time.Timer
}

func (c *dbUsageCache) get() any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.usage == nil {
		return nil
	}
	return c.usage
}

func (c *dbUsageCache) refresh(r *recorder.Recorder) (*pyval.Dict, error) {
	c.mu.Lock()
	if c.pending == nil {
		if c.usage != nil && time.Since(c.genAt) < dbUsageRefreshInterval {
			res := c.usage
			c.mu.Unlock()
			return res, nil
		}
		p := &dbUsagePending{done: make(chan struct{})}
		c.pending = p
		go func() {
			u, err := r.DatabaseUsage(context.Background())
			var d *pyval.Dict
			if err == nil {
				d = u.ToDict()
			}
			c.mu.Lock()
			c.pending = nil
			if err == nil {
				c.usage = d
				c.genAt = u.GeneratedAt
				if c.expire != nil {
					c.expire.Stop()
				}
				c.expire = time.AfterFunc(dbUsageCacheTime, func() {
					c.mu.Lock()
					c.usage = nil
					c.expire = nil
					c.mu.Unlock()
				})
			}
			p.res, p.err = d, err
			close(p.done)
			c.mu.Unlock()
		}()
	}
	p := c.pending
	c.mu.Unlock()
	<-p.done
	return p.res, p.err
}

func (a *api) databaseUsage(c *wsapi.Conn, m *wsapi.Msg) error {
	refresh, _ := m.Get("refresh").(bool)
	if !refresh {
		c.SendResult(m.ID, a.usage.get())
		return nil
	}
	if !a.r.WaitReady(context.Background()) {
		c.SendError(m.ID, "recorder_not_ready", "The recorder database is not available")
		return nil
	}
	res, err := a.usage.refresh(a.r)
	if err != nil {
		return err
	}
	c.SendResult(m.ID, res)
	return nil
}

func strictEntityID(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, &schema.Invalid{Msg: "expected a string"}
	}
	if !core.ValidEntityID(s) {
		return nil, &schema.Invalid{Msg: "Entity ID " + s + " is an invalid entity ID"}
	}
	return s, nil
}

func (a *api) getEntityOptions(c *wsapi.Conn, m *wsapi.Msg) error {
	entityID := m.Str("entity_id")
	var disabledBy any
	if !a.r.IsEntityRecorded(entityID) {
		disabledBy = "user"
	}
	out := pyval.NewDict()
	_ = out.Set("recording_disabled_by", disabledBy)
	c.SendResult(m.ID, out)
	return nil
}

func (a *api) statisticDuringPeriod(c *wsapi.Conn, m *wsapi.Msg) error {
	start, end := a.resolvePeriod(m)
	res, err := a.r.StatisticDuringPeriod(context.Background(), start, end, m.Str("statistic_id"),
		recorder.ParseTypes(strList(m.Get("types"))), unitsOf(m.Get("units")))
	if err != nil {
		return err
	}
	c.SendResult(m.ID, res)
	return nil
}

func (a *api) statisticsDuringPeriod(c *wsapi.Conn, m *wsapi.Msg) error {
	start, ok, err := a.parseTime(m.Str("start_time"))
	if err != nil {
		return err
	}
	if !ok {
		c.SendError(m.ID, "invalid_start_time", "Invalid start_time")
		return nil
	}
	var end time.Time
	if s := m.Str("end_time"); s != "" {
		if end, ok, err = a.parseTime(s); err != nil {
			return err
		} else if !ok {
			c.SendError(m.ID, "invalid_end_time", "Invalid end_time")
			return nil
		}
	}
	names := []string{"change", "last_reset", "max", "mean", "min", "state", "sum"}
	if m.Has("types") {
		names = strList(m.Get("types"))
	}
	types := recorder.ParseTypes(names)
	order, res, err := a.r.StatisticsDuringPeriod(context.Background(), start, end, strList(m.Get("statistic_ids")),
		m.Str("period"), unitsOf(m.Get("units")), types)
	if err != nil {
		return err
	}
	out := pyval.NewDict()
	for _, id := range order {
		l := pyval.NewList()
		for i := range res[id] {
			d := res[id][i].Dict()
			for _, k := range []string{"start", "end"} {
				v, _ := d.GetStr(k)
				_ = d.Set(k, int64(v.(float64)*1000))
			}
			if types&recorder.TypeLastReset != 0 {
				if v, _ := d.GetStr("last_reset"); v != nil {
					_ = d.Set("last_reset", int64(v.(float64)*1000))
				}
			}
			l.Items = append(l.Items, d)
		}
		_ = out.Set(id, l)
	}
	c.SendResult(m.ID, out)
	return nil
}

func (a *api) listStatisticIDs(c *wsapi.Conn, m *wsapi.Msg) error {
	res, err := a.r.ListStatisticIDs(context.Background(), nil, m.Str("statistic_type"))
	if err != nil {
		return err
	}
	c.SendResult(m.ID, res)
	return nil
}

func (a *api) getStatisticsMetadata(c *wsapi.Conn, m *wsapi.Msg) error {
	ids := strList(m.Get("statistic_ids"))
	if len(ids) == 0 {
		ids = nil
	}
	res, err := a.r.ListStatisticIDs(context.Background(), ids, "")
	if err != nil {
		return err
	}
	c.SendResult(m.ID, res)
	return nil
}

func (a *api) validateStatistics(c *wsapi.Conn, m *wsapi.Msg) error {
	res, err := a.r.ValidateStatistics(context.Background())
	if err != nil {
		return err
	}
	c.SendResult(m.ID, res)
	return nil
}

func (a *api) updateStatisticsIssues(c *wsapi.Conn, m *wsapi.Msg) error {
	if err := a.r.UpdateStatisticsIssues(context.Background()); err != nil {
		return err
	}
	c.SendResult(m.ID, nil)
	return nil
}

// wait waits for a job's done (CLEAR_STATISTICS_TIME_OUT), sending the
// result or the timeout error.
func wait(c *wsapi.Conn, id int64, done chan struct{}, what string) {
	select {
	case <-done:
		c.SendResult(id, nil)
	case <-time.After(clearTimeout):
		c.SendError(id, wsapi.ErrTimeout, what+" timed out")
	}
}

func (a *api) clearStatistics(c *wsapi.Conn, m *wsapi.Msg) error {
	var start, end *time.Time
	if m.Has("start_time") {
		s := a.asUTC(m.Get("start_time").(pyval.DateTime))
		e := a.asUTC(m.Get("end_time").(pyval.DateTime))
		if !s.Before(e) {
			c.SendError(m.ID, "invalid_time_range", "start_time must be before end_time")
			return nil
		}
		start, end = &s, &e
	}
	done := make(chan struct{})
	a.r.ClearStatistics(strList(m.Get("statistic_ids")), start, end, func() { close(done) })
	wait(c, m.ID, done, "clear_statistics")
	return nil
}

func (a *api) updateStatisticsMetadata(c *wsapi.Conn, m *wsapi.Msg) error {
	if !m.Has("unit_class") {
		a.log.Warn("WS command recorder/update_statistics_metadata called without specifying unit_class in metadata, " +
			"this is deprecated and will stop working in HA Core 2026.11")
	}
	done := make(chan struct{})
	if err := a.r.UpdateStatisticsMetadata(m.Str("statistic_id"), strPtr(m.Get("unit_class")), m.Has("unit_class"),
		strPtr(m.Get("unit_of_measurement")), func() { close(done) }); err != nil {
		return err
	}
	wait(c, m.ID, done, "update_statistics_metadata")
	return nil
}

func (a *api) changeStatisticsUnit(c *wsapi.Conn, m *wsapi.Msg) error {
	if err := a.r.ChangeStatisticsUnit(context.Background(), m.Str("statistic_id"),
		strPtr(m.Get("new_unit_of_measurement")), strPtr(m.Get("old_unit_of_measurement"))); err != nil {
		return err
	}
	c.SendResult(m.ID, nil)
	return nil
}

func (a *api) adjustSumStatistics(c *wsapi.Conn, m *wsapi.Msg) error {
	start, ok, err := a.parseTime(m.Str("start_time"))
	if err != nil {
		return err
	}
	if !ok {
		c.SendError(m.ID, "invalid_start_time", "Invalid start time")
		return nil
	}
	id := m.Str("statistic_id")
	metas, err := a.r.ListStatisticIDs(context.Background(), []string{id}, "")
	if err != nil {
		return err
	}
	if len(metas.Items) == 0 {
		c.SendError(m.ID, "unknown_statistic_id", "Unknown statistic ID")
		return nil
	}
	meta := metas.Items[0].(*pyval.Dict)
	uc, _ := meta.GetStr("unit_class")
	su, _ := meta.GetStr("statistics_unit_of_measurement")
	unitClass, statUnit := strPtr(uc), strPtr(su)
	adjUnit := strPtr(m.Get("adjustment_unit_of_measurement"))
	if !validUnits(unitClass, statUnit, adjUnit) {
		c.SendError(m.ID, "invalid_units", "Can't convert "+pyStr(statUnit)+" to "+pyStr(adjUnit))
		return nil
	}
	a.r.AdjustSumStatistics(id, start, *numPtr(m.Data, "adjustment"), adjUnit)
	c.SendResult(m.ID, nil)
	return nil
}

// validUnits is ws_adjust_sum_statistics' valid_units.
func validUnits(unitClass, statUnit, adjUnit *string) bool {
	if eq(statUnit, adjUnit) {
		return true
	}
	conv := recorder.UnitClassConverter(unitClass)
	return conv != nil && conv.IsValid(statUnit) && conv.IsValid(adjUnit)
}

func eq(a, b *string) bool { return a == b || (a != nil && b != nil && *a == *b) }

func pyStr(s *string) string {
	if s == nil {
		return "None"
	}
	return *s
}

func (a *api) importStatistics(c *wsapi.Conn, m *wsapi.Msg) error {
	md := m.Get("metadata").(*pyval.Dict)
	has := func(k string) bool { _, ok := md.GetStr(k); return ok }
	if !has("mean_type") {
		a.log.Warn("WS command recorder/import_statistics called without specifying mean_type in metadata, this is " +
			"deprecated and will stop working in HA Core 2026.11")
	}
	if !has("unit_class") {
		a.log.Warn("WS command recorder/import_statistics called without specifying unit_class in metadata, this is " +
			"deprecated and will stop working in HA Core 2026.11")
	}
	get := func(k string) any { v, _ := md.GetStr(k); return v }
	meta := recorder.StatisticMetaData{Name: strPtr(get("name")), Source: getStr(md, "source"),
		StatisticID: getStr(md, "statistic_id"), UnitClass: strPtr(get("unit_class")), Unit: strPtr(get("unit_of_measurement"))}
	meta.HasSum, _ = get("has_sum").(bool)
	if mt, ok := get("mean_type").(int64); ok {
		meta.MeanType = recorder.MeanType(mt)
		if hm, ok := get("has_mean").(bool); ok {
			meta.HasMean = &hm
		}
	} else if hm, _ := get("has_mean").(bool); hm {
		meta.MeanType = recorder.MeanArithmetic
	}
	var stats []recorder.StatisticData
	var naive []recorder.ImportNaive
	l, _ := m.Get("stats").(*pyval.List)
	for _, x := range l.Items {
		d := x.(*pyval.Dict)
		sd, _ := d.GetStr("start")
		start := sd.(pyval.DateTime)
		s := recorder.StatisticData{Start: a.wall(start), Mean: numPtr(d, "mean"), Min: numPtr(d, "min"),
			Max: numPtr(d, "max"), State: numPtr(d, "state"), Sum: numPtr(d, "sum")}
		n := recorder.ImportNaive{Start: start.Naive()}
		if lr, _ := d.GetStr("last_reset"); lr != nil {
			dt := lr.(pyval.DateTime)
			t := a.wall(dt)
			s.LastReset = &t
			n.LastReset = dt.Naive()
		}
		stats = append(stats, s)
		naive = append(naive, n)
	}
	if err := a.r.ImportStatistics(meta, has("unit_class"), stats, naive); err != nil {
		return err
	}
	c.SendResult(m.ID, nil)
	return nil
}

// wall is an aware datetime in its own offset (the import checks its
// minutes there).
func (a *api) wall(dt pyval.DateTime) time.Time {
	if dt.Naive() {
		return dt.Wall()
	}
	return dt.Instant().In(time.FixedZone("", dt.UTCOffset()))
}

// getStr is a str value of a dict.
func getStr(d *pyval.Dict, k string) string {
	v, _ := d.GetStr(k)
	s, _ := v.(string)
	return s
}
