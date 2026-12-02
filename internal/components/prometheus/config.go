// Package prometheus implements Home Assistant's prometheus integration
// (homeassistant/components/prometheus): exposes entity states, areas, and
// floors as Prometheus metrics on /api/prometheus.
package prometheus

import (
	"regexp"
	"strings"

	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/entityfilter"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	// Domain is the prometheus integration domain.
	Domain = "prometheus"
	// APIEndpoint is the HTTP path for Prometheus scraping.
	APIEndpoint = "/api/prometheus"
	// DefaultNamespace is the default Prometheus metric namespace prefix.
	DefaultNamespace = "homeassistant"

	confFilter                = "filter"
	confRequiresAuth          = "requires_auth"
	confNamespace             = "namespace"
	confComponentConfig       = "component_config"
	confComponentConfigGlob   = "component_config_glob"
	confComponentConfigDomain = "component_config_domain"
	confDefaultMetric         = "default_metric"
	confOverrideMetric        = "override_metric"
)

var (
	strListSchema = schema.All(schema.EnsureList, schema.ListOf(schema.String))

	// filterSchema mirrors entityfilter.FILTER_SCHEMA (flat include_*/exclude_* keys).
	filterSchema = schema.All(
		nilToEmptyDict,
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Default("exclude_domains", pyval.NewList()), strListSchema),
			schema.F(schema.Default("exclude_entity_globs", pyval.NewList()), strListSchema),
			schema.F(schema.Default("exclude_entities", pyval.NewList()), entity.EntityIDs),
			schema.F(schema.Default("include_domains", pyval.NewList()), strListSchema),
			schema.F(schema.Default("include_entity_globs", pyval.NewList()), strListSchema),
			schema.F(schema.Default("include_entities", pyval.NewList()), entity.EntityIDs),
		).Validate,
	)

	componentConfigEntrySchema = schema.All(
		nilToEmptyDict,
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Optional(confOverrideMetric), schema.String),
		).Validate,
	)

	sectionSchema = schema.All(
		nilToEmptyDict,
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Default(confFilter, pyval.NewDict()), filterSchema),
			schema.F(schema.Default(confNamespace, DefaultNamespace), schema.String),
			schema.F(schema.Default(confRequiresAuth, true), schema.Boolean),
			schema.F(schema.Optional(confDefaultMetric), schema.String),
			schema.F(schema.Optional(confOverrideMetric), schema.String),
			schema.F(schema.Default(confComponentConfig, pyval.NewDict()), schema.KeyedBy(entity.IDValidator, componentConfigEntrySchema)),
			schema.F(schema.Default(confComponentConfigGlob, pyval.NewDict()), schema.KeyedBy(schema.String, componentConfigEntrySchema)),
			schema.F(schema.Default(confComponentConfigDomain, pyval.NewDict()), schema.KeyedBy(schema.String, componentConfigEntrySchema)),
		).Validate,
	)

	// ConfigSchema mirrors prometheus's CONFIG_SCHEMA.
	ConfigSchema = schema.NewDict(schema.AllowExtra,
		schema.F(schema.Optional(Domain), sectionSchema),
	)
)

func nilToEmptyDict(v any) (any, error) {
	if v == nil {
		return pyval.NewDict(), nil
	}
	return v, nil
}

// Check validates the prometheus: section for internal/checkconfig.
func Check(c *config.Config) (any, error) {
	if c == nil || c.Data == nil {
		return nil, nil
	}
	v, err := ConfigSchema.Validate(c.Data)
	if err != nil {
		return nil, err
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return nil, nil
	}
	sec, _ := d.GetStr(Domain)
	return sec, nil
}

// HasConfig reports whether configuration.yaml contains a prometheus: section.
func HasConfig(cfg *config.Config) bool {
	return cfg != nil && cfg.Data.HasStr(Domain)
}

// Config is the parsed prometheus: configuration.
type Config struct {
	Filter         *entityfilter.Filter
	Namespace      string
	RequiresAuth   bool
	DefaultMetric  string
	OverrideMetric string
	overrides      overrideLookup
}

// ParseConfig validates and extracts prometheus configuration from a full YAML config dict.
func ParseConfig(root *pyval.Dict) (*Config, error) {
	if root == nil {
		return parseSection(nil), nil
	}
	v, err := ConfigSchema.Validate(root)
	if err != nil {
		return nil, err
	}
	d, _ := v.(*pyval.Dict)
	sec, _ := d.DictOK(Domain)
	return parseSection(sec), nil
}

func parseSection(sec *pyval.Dict) *Config {
	cfg := &Config{
		Namespace:    DefaultNamespace,
		RequiresAuth: true,
	}
	if sec == nil {
		cfg.Filter = entityfilter.New(entityfilter.Config{})
		return cfg
	}

	if s, ok := sec.StrOK(confNamespace); ok {
		cfg.Namespace = s
	}
	if v, ok := sec.GetStr(confRequiresAuth); ok {
		if b, ok := v.(bool); ok {
			cfg.RequiresAuth = b
		}
	}
	cfg.DefaultMetric = sec.Str(confDefaultMetric)
	cfg.OverrideMetric = sec.Str(confOverrideMetric)

	var fcfg entityfilter.Config
	if fd, ok := sec.DictOK(confFilter); ok {
		getList := func(k string) []string {
			v, _ := fd.GetStr(k)
			return pyval.Strings(v)
		}
		fcfg = entityfilter.Config{
			IncludeDomains:  getList("include_domains"),
			IncludeGlobs:    getList("include_entity_globs"),
			IncludeEntities: getList("include_entities"),
			ExcludeDomains:  getList("exclude_domains"),
			ExcludeGlobs:    getList("exclude_entity_globs"),
			ExcludeEntities: getList("exclude_entities"),
		}
	}
	cfg.Filter = entityfilter.New(fcfg)
	cfg.overrides = overrideLookup{
		exact:  parseOverrideMap(sec, confComponentConfig),
		domain: parseOverrideMap(sec, confComponentConfigDomain),
		globs:  parseOverrideGlobs(sec, confComponentConfigGlob),
	}
	return cfg
}

type globOverride struct {
	re     *regexp.Regexp
	metric string
}

// overrideLookup resolves per-entity override_metric with EntityValues precedence:
// domain -> glob (in config order) -> exact entity_id.
type overrideLookup struct {
	exact  map[string]string
	domain map[string]string
	globs  []globOverride
}

func (o *overrideLookup) get(entityID string) string {
	var res string
	if dom, _, ok := strings.Cut(entityID, "."); ok {
		if m := o.domain[dom]; m != "" {
			res = m
		}
	}
	for _, g := range o.globs {
		if g.re.MatchString(entityID) {
			res = g.metric
		}
	}
	if m := o.exact[entityID]; m != "" {
		res = m
	}
	return res
}

func parseOverrideMap(sec *pyval.Dict, key string) map[string]string {
	d, ok := sec.DictOK(key)
	if !ok {
		return nil
	}
	var out map[string]string
	for i := range d.Len() {
		rk, rv := d.At(i)
		k, ok := rk.(string)
		if !ok {
			continue
		}
		entry, _ := rv.(*pyval.Dict)
		if m := entry.Str(confOverrideMetric); m != "" {
			if out == nil {
				out = make(map[string]string, d.Len())
			}
			out[k] = m
		}
	}
	return out
}

func parseOverrideGlobs(sec *pyval.Dict, key string) []globOverride {
	d, ok := sec.DictOK(key)
	if !ok {
		return nil
	}
	out := make([]globOverride, 0, d.Len())
	for i := range d.Len() {
		rk, rv := d.At(i)
		pat, ok := rk.(string)
		if !ok {
			continue
		}
		entry, _ := rv.(*pyval.Dict)
		m := entry.Str(confOverrideMetric)
		if m == "" {
			continue
		}
		re, err := regexp.Compile(entityfilter.Translate(pat))
		if err != nil {
			continue
		}
		out = append(out, globOverride{re: re, metric: m})
	}
	return out
}
