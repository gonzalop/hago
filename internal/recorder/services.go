package recorder

import (
	"context"
	"math"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/entityfilter"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// isTrue is probatio.IsTrue.
func isTrue(v any) (any, error) {
	if !pyval.Truthy(v) {
		return nil, schema.Errorf("value was not true")
	}
	return v, nil
}

// emptySchema is SERVICE_ENABLE_SCHEMA and SERVICE_DISABLE_SCHEMA.
var emptySchema = schema.NewDict(schema.PreventExtra).Validate

// purgeSchema is SERVICE_PURGE_SCHEMA.
var purgeSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("keep_days"), schema.PositiveInt),
	schema.F(schema.Default("repack", false), schema.Boolean),
	schema.F(schema.Default("apply_filter", false), schema.Boolean)).Validate

// purgeEntitiesSchema is SERVICE_PURGE_ENTITIES_SCHEMA.
var purgeEntitiesSchema = schema.All(
	schema.NewDict(schema.PreventExtra,
		schema.F(schema.Default("entity_id", pyval.NewList()), entity.EntityIDs),
		schema.F(schema.Default("domains", pyval.NewList()), strList),
		schema.F(schema.Default("entity_globs", pyval.NewList()), strList),
		schema.F(schema.Default("keep_days", int64(0)), schema.PositiveInt)).Validate,
	anyMsg(schema.Any(
		schema.NewDict(schema.AllowExtra, schema.F(schema.Required("entity_id"), isTrue)).Validate,
		schema.NewDict(schema.AllowExtra, schema.F(schema.Required("domains"), isTrue)).Validate,
		schema.NewDict(schema.AllowExtra, schema.F(schema.Required("entity_globs"), isTrue)).Validate,
	), "At least one of entity_id, domains, or entity_globs must have a value"),
)

// anyMsg is probatio.Any's msg=: the error is the message alone.
func anyMsg(f schema.Validator, msg string) schema.Validator {
	return func(v any) (any, error) {
		out, err := f(v)
		if err != nil {
			return nil, schema.Errorf(msg)
		}
		return out, nil
	}
}

func serviceSchema(v schema.Validator) core.ServiceSchema {
	return func(d *pyval.Dict) (*pyval.Dict, error) {
		if d == nil {
			d = pyval.NewDict()
		}
		out, err := v(d)
		if err != nil {
			return nil, err
		}
		return out.(*pyval.Dict), nil
	}
}

func strs(d *pyval.Dict, k string) []string {
	v, _ := d.GetStr(k)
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

// getStatisticsSchema is SERVICE_GET_STATISTICS_SCHEMA.
var getStatisticsSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("start_time"), schema.Datetime),
	schema.F(schema.Optional("end_time"), schema.Datetime),
	schema.F(schema.Required("statistic_ids"), strList),
	schema.F(schema.Required("period"), schema.InStr("5minute", "hour", "day", "week", "month", "year")),
	schema.F(schema.Required("types"), schema.All(schema.EnsureList, schema.ListOf(
		schema.InStr("change", "last_reset", "max", "mean", "min", "state", "sum")))),
	schema.F(schema.Optional("units"), strMap),
).Validate

func strMap(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, schema.Errorf("expected a dictionary")
	}
	out := pyval.NewDict()
	for i := range d.Len() {
		k, val := d.At(i)
		ks, err := schema.String(k)
		if err != nil {
			return nil, err
		}
		vs, err := schema.String(val)
		if err != nil {
			return nil, err
		}
		_ = out.Set(ks, vs)
	}
	return out, nil
}

// SetupServices is async_setup_services: register is
// async_register_admin_service with supports_response.
func (r *Recorder) SetupServices(register func(service string, sch core.ServiceSchema, resp core.SupportsResponse, fn func(context.Context, *core.ServiceCall) (*pyval.Dict, error))) {
	noResp := func(fn func(*core.ServiceCall) error) func(context.Context, *core.ServiceCall) (*pyval.Dict, error) {
		return func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			return nil, fn(call)
		}
	}
	register("purge", serviceSchema(purgeSchema), core.ResponseNone, noResp(func(call *core.ServiceCall) error {
		days := r.o.KeepDays
		if v, ok := call.Data.GetStr("keep_days"); ok {
			n, _ := v.(int64)
			days = int(n)
		}
		repack, _ := call.Data.GetStr("repack")
		apply, _ := call.Data.GetStr("apply_filter")
		rp, _ := repack.(bool)
		af, _ := apply.(bool)
		r.q.put(purgeTask{before: r.now().AddDate(0, 0, -days), repack: rp, applyFilter: af})
		return nil
	}))
	register("purge_entities", serviceSchema(purgeEntitiesSchema), core.ResponseNone, noResp(func(call *core.ServiceCall) error {
		// async_extract_entity_ids(expand_group=False): the schema takes
		// no other target, so these are the ids given.
		f := entityfilter.New(entityfilter.Config{IncludeDomains: strs(call.Data, "domains"),
			IncludeEntities: strs(call.Data, "entity_id"), IncludeGlobs: strs(call.Data, "entity_globs")})
		v, _ := call.Data.GetStr("keep_days")
		days, _ := v.(int64)
		r.q.put(purgeEntitiesTask{filter: f.Match, before: r.now().AddDate(0, 0, -int(days))})
		return nil
	}))
	register("enable", serviceSchema(emptySchema), core.ResponseNone, noResp(func(*core.ServiceCall) error {
		r.disabled.Store(false)
		return nil
	}))
	register("disable", serviceSchema(emptySchema), core.ResponseNone, noResp(func(*core.ServiceCall) error {
		r.disabled.Store(true)
		return nil
	}))
	register("get_statistics", serviceSchema(getStatisticsSchema), core.ResponseOnly, r.handleGetStatistics)
}

func (r *Recorder) asUTC(dt pyval.DateTime) time.Time {
	if dt.Naive() {
		loc := time.UTC
		if r.o.TimeZone != nil {
			if l := r.o.TimeZone(); l != nil {
				loc = l
			}
		}
		w := dt.Wall()
		return time.Date(w.Year(), w.Month(), w.Day(), w.Hour(), w.Minute(), w.Second(), w.Nanosecond(), loc).UTC()
	}
	return dt.Instant().UTC()
}

func utcISO(ts float64) string {
	return core.IsoFormat(time.UnixMicro(int64(math.Round(ts * 1e6))).UTC())
}

func (r *Recorder) handleGetStatistics(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	rawStart, _ := call.Data.GetStr("start_time")
	start := r.asUTC(rawStart.(pyval.DateTime))
	var end time.Time
	if rawEnd, ok := call.Data.GetStr("end_time"); ok && rawEnd != nil {
		end = r.asUTC(rawEnd.(pyval.DateTime))
	}
	statIDs := strs(call.Data, "statistic_ids")
	types := ParseTypes(strs(call.Data, "types"))
	periodV, _ := call.Data.GetStr("period")
	period, _ := periodV.(string)
	var units map[string]string
	if rawUnits, ok := call.Data.GetStr("units"); ok {
		if ud, ok := rawUnits.(*pyval.Dict); ok {
			units = make(map[string]string, ud.Len())
			for i := range ud.Len() {
				k, v := ud.At(i)
				if ks, ok := k.(string); ok {
					if vs, ok := v.(string); ok {
						units[ks] = vs
					}
				}
			}
		}
	}
	order, res, err := r.StatisticsDuringPeriod(ctx, start, end, statIDs, period, units, types)
	if err != nil {
		return nil, err
	}
	formatted := pyval.NewDict()
	for _, id := range order {
		rows := pyval.NewList()
		for i := range res[id] {
			row := &res[id][i]
			d := pyval.DictOf("start", utcISO(row.Start), "end", utcISO(row.End))
			if v, ok := row.Get("last_reset"); ok && v != nil {
				_ = d.Set("last_reset", utcISO(*v))
			}
			for _, k := range []string{"state", "sum", "min", "max", "mean", "change"} {
				if v, ok := row.Get(k); ok && v != nil {
					_ = d.Set(k, *v)
				}
			}
			rows.Items = append(rows.Items, d)
		}
		_ = formatted.Set(id, rows)
	}
	return pyval.DictOf("statistics", formatted), nil
}
