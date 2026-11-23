package recorder

import (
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

// SetupServices is async_setup_services: register is
// async_register_admin_service.
//
// shortcut: get_statistics comes with the statistics (stage 6g).
func (r *Recorder) SetupServices(register func(service string, sch core.ServiceSchema, fn func(*core.ServiceCall) error)) {
	register("purge", serviceSchema(purgeSchema), func(call *core.ServiceCall) error {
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
	})
	register("purge_entities", serviceSchema(purgeEntitiesSchema), func(call *core.ServiceCall) error {
		// async_extract_entity_ids(expand_group=False): the schema takes
		// no other target, so these are the ids given.
		f := entityfilter.New(entityfilter.Config{IncludeDomains: strs(call.Data, "domains"),
			IncludeEntities: strs(call.Data, "entity_id"), IncludeGlobs: strs(call.Data, "entity_globs")})
		v, _ := call.Data.GetStr("keep_days")
		days, _ := v.(int64)
		r.q.put(purgeEntitiesTask{filter: f.Match, before: r.now().AddDate(0, 0, -int(days))})
		return nil
	})
	register("enable", serviceSchema(emptySchema), func(*core.ServiceCall) error {
		r.disabled.Store(false)
		return nil
	})
	register("disable", serviceSchema(emptySchema), func(*core.ServiceCall) error {
		r.disabled.Store(true)
		return nil
	})
}
