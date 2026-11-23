package recorder

import (
	"slices"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entityfilter"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// validDBURL is validate_db_url.
func validDBURL(v any) (any, error) {
	s, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	if err := ValidateURL(s.(string)); err != nil {
		return nil, schema.Errorf(err.Error())
	}
	return s, nil
}

var strList = schema.All(schema.EnsureList, schema.ListOf(schema.String))

// excludeSchema is EXCLUDE_SCHEMA.
var excludeSchema = schema.NewDict(schema.PreventExtra, append(entityfilter.InnerFields[:len(entityfilter.InnerFields):len(entityfilter.InnerFields)],
	schema.F(schema.Optional("event_types"), strList))...).Validate

var sectionSchema = schema.NewDict(schema.PreventExtra,
	entityfilter.IncludeExcludeFields[0],
	schema.F(schema.Default("exclude", pyval.NewDict()), excludeSchema),
	schema.F(schema.Default("auto_purge", true), schema.Boolean),
	schema.F(schema.Default("auto_repack", true), schema.Boolean),
	schema.F(schema.Default("purge_keep_days", int64(10)), schema.All(schema.CoerceInt, schema.Range(schema.RangeOpts{Min: int64(1)}))),
	schema.F(schema.Default("purge_interval", int64(1)), schema.PositiveInt),
	schema.F(schema.Optional("db_url"), validDBURL),
	schema.F(schema.Default("commit_interval", int64(5)), schema.PositiveInt),
	schema.F(schema.Default("db_max_retries", int64(10)), schema.PositiveInt),
	schema.F(schema.Default("db_retry_wait", int64(3)), schema.PositiveInt),
	schema.F(schema.Default("db_integrity_check", true), schema.Boolean),
)

// ConfigSchema is CONFIG_SCHEMA over the whole configuration: the
// validated recorder section ({} validated when absent or null). logWarn
// gets cv.deprecated's warnings; near locates a mapping.
func ConfigSchema(logWarn func(string), near func(any) string) schema.Validator {
	return func(c any) (any, error) {
		sec, _ := c.(*pyval.Dict).GetStr(Domain)
		if sec == nil {
			sec = pyval.NewDict()
		}
		if d, ok := sec.(*pyval.Dict); ok {
			for _, k := range []string{"purge_interval", "db_integrity_check"} {
				if _, ok := d.GetStr(k); ok {
					logWarn("The '" + k + "' option " + near(d) + "is deprecated, please remove it from your configuration")
				}
			}
		}
		out, err := sectionSchema.Validate(sec)
		if err != nil {
			return nil, schema.Prepend(err, Domain)
		}
		return out, nil
	}
}

// OptionsFromConfig fills the Options a validated section sets (o.Log
// gets async_setup's error about excluding state_changed).
func OptionsFromConfig(sec *pyval.Dict, o Options) Options {
	num := func(k string) int {
		v, _ := sec.GetStr(k)
		n, _ := v.(int64)
		return int(n)
	}
	if v, ok := sec.GetStr("db_url"); ok {
		o.URL, _ = v.(string)
	}
	o.CommitInterval = num("commit_interval")
	o.KeepDays = num("purge_keep_days")
	b := func(k string) bool {
		v, _ := sec.GetStr(k)
		x, _ := v.(bool)
		return x
	}
	o.AutoPurge, o.AutoRepack = b("auto_purge"), b("auto_repack")
	o.MaxRetries = num("db_max_retries")
	o.RetryWait = time.Duration(num("db_retry_wait")) * time.Second
	o.FilterConfig = entityfilter.ConfigFromIncludeExclude(sec)
	if f := entityfilter.New(o.FilterConfig); !f.Empty() {
		o.EntityFilter = f.Match
	}
	o.ExcludeEventTypes = nil
	ex, _ := sec.GetStr("exclude")
	exd, _ := ex.(*pyval.Dict)
	var types any
	if exd != nil {
		types, _ = exd.GetStr("event_types")
	}
	l, _ := types.(*pyval.List)
	if l != nil {
		for _, t := range l.Items {
			s, _ := t.(string)
			if s == core.EventStateChanged {
				if o.Log != nil {
					o.Log.Error("State change events cannot be excluded, use a filter instead", "logger", loggerInit)
				}
				continue
			}
			if !slices.Contains(o.ExcludeEventTypes, s) {
				o.ExcludeEventTypes = append(o.ExcludeEventTypes, s)
			}
		}
	}
	return o
}
