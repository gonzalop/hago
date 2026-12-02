// Package entityfilter is helpers/entityfilter: include/exclude filters
// over entity ids, domains and globs.
package entityfilter

import (
	"regexp"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Filter is EntityFilter.
type Filter struct {
	includeE, excludeE map[string]bool
	includeD, excludeD map[string]bool
	includeG, excludeG *regexp.Regexp
}

// Config is the six include/exclude lists.
type Config struct {
	IncludeDomains, IncludeGlobs, IncludeEntities []string
	ExcludeDomains, ExcludeGlobs, ExcludeEntities []string
}

// New builds a filter.
func New(c Config) *Filter {
	return &Filter{
		includeE: set(c.IncludeEntities), excludeE: set(c.ExcludeEntities),
		includeD: set(c.IncludeDomains), excludeD: set(c.ExcludeDomains),
		includeG: globs(c.IncludeGlobs), excludeG: globs(c.ExcludeGlobs),
	}
}

// Empty is empty_filter: nothing configured, everything passes.
func (f *Filter) Empty() bool {
	return len(f.includeE)+len(f.excludeE)+len(f.includeD)+len(f.excludeD) == 0 &&
		f.includeG == nil && f.excludeG == nil
}

// Match is the filter function (_generate_filter_from_sets_and_pattern_lists).
func (f *Filter) Match(entityID string) bool {
	domain, _, _ := strings.Cut(entityID, ".")
	haveInclude := len(f.includeE) > 0 || len(f.includeD) > 0 || f.includeG != nil
	haveExclude := len(f.excludeE) > 0 || len(f.excludeD) > 0 || f.excludeG != nil
	inG := func(re *regexp.Regexp) bool { return re != nil && re.MatchString(entityID) }
	switch {
	case !haveInclude && !haveExclude:
		return true
	case haveInclude && !haveExclude:
		return f.includeE[entityID] || f.includeD[domain] || inG(f.includeG)
	case !haveInclude:
		return !(f.excludeE[entityID] || f.excludeD[domain] || inG(f.excludeG))
	case len(f.includeD) > 0 || f.includeG != nil:
		return f.includeE[entityID] || (!f.excludeE[entityID] &&
			(inG(f.includeG) || (f.includeD[domain] && !inG(f.excludeG))))
	case len(f.excludeD) > 0 || f.excludeG != nil:
		if f.excludeD[domain] || inG(f.excludeG) {
			return f.includeE[entityID]
		}
		return f.includeE[entityID] || !f.excludeE[entityID]
	}
	return f.includeE[entityID]
}

func set(xs []string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// globs is _convert_globs_to_pattern: fnmatch globs joined into one
// pattern matched at the start of the id.
func globs(gs []string) *regexp.Regexp {
	if len(gs) == 0 {
		return nil
	}
	parts := make([]string, len(gs))
	for i, g := range gs {
		parts[i] = Translate(g)
	}
	if re, err := regexp.Compile(`^(?:` + strings.Join(parts, "|") + `)`); err == nil {
		return re
	}
	valid := parts[:0]
	for _, p := range parts {
		if _, err := regexp.Compile(p); err == nil {
			valid = append(valid, p)
		}
	}
	if len(valid) == 0 {
		return nil
	}
	re, err := regexp.Compile(`^(?:` + strings.Join(valid, "|") + `)`)
	if err != nil {
		return nil
	}
	return re
}

// Translate is fnmatch.translate: the whole name must match.
func Translate(pat string) string {
	var b strings.Builder
	b.WriteString("(?s:")
	rs := []rune(pat)
	for i := 0; i < len(rs); i++ {
		switch c := rs[i]; c {
		case '*':
			for i+1 < len(rs) && rs[i+1] == '*' {
				i++
			}
			b.WriteString(".*")
		case '?':
			b.WriteByte('.')
		case '[':
			start := i
			j := i + 1
			if j < len(rs) && rs[j] == '!' {
				j++
			}
			if j < len(rs) && rs[j] == ']' {
				j++
			}
			for j < len(rs) && rs[j] != ']' {
				j++
			}
			if j >= len(rs) {
				b.WriteString(`\[`)
				continue
			}
			class := string(rs[i+1 : j])
			i = j
			class = strings.ReplaceAll(class, `\`, `\\`)
			switch {
			case class == "":
				b.WriteString(`[^\x00-\x{10FFFF}]`) // never matches, like (?!)
			case class == "!":
				b.WriteByte('.')
			default:
				if class[0] == '!' {
					class = "^" + class[1:]
				} else if class[0] == '^' {
					class = `\` + class
				}
				expr := "[" + class + "]"
				if _, err := regexp.Compile(expr); err != nil {
					b.WriteString(regexp.QuoteMeta(string(rs[start : j+1])))
				} else {
					b.WriteString(expr)
				}
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString(`)\z`)
	return b.String()
}

var strList = schema.All(schema.EnsureList, schema.ListOf(schema.String))

// InnerFields are INCLUDE_EXCLUDE_FILTER_SCHEMA_INNER's keys.
var InnerFields = []schema.Field{
	schema.F(schema.Default("domains", pyval.NewList()), strList),
	schema.F(schema.Default("entity_globs", pyval.NewList()), strList),
	schema.F(schema.Default("entities", pyval.NewList()), entity.EntityIDs),
}

// innerSchema is INCLUDE_EXCLUDE_FILTER_SCHEMA_INNER.
var innerSchema = schema.NewDict(schema.PreventExtra, InnerFields...).Validate

// IncludeExcludeFields are INCLUDE_EXCLUDE_BASE_FILTER_SCHEMA's keys.
var IncludeExcludeFields = []schema.Field{
	schema.F(schema.Default("include", pyval.NewDict()), innerSchema),
	schema.F(schema.Default("exclude", pyval.NewDict()), innerSchema),
}

// FromIncludeExclude is convert_include_exclude_filter over a validated
// mapping with "include" and "exclude".
func FromIncludeExclude(d *pyval.Dict) *Filter { return New(ConfigFromIncludeExclude(d)) }

// ConfigFromIncludeExclude is extract_include_exclude_filter_conf: the
// lists of a validated mapping with "include" and "exclude".
func ConfigFromIncludeExclude(d *pyval.Dict) Config {
	part := func(side, key string) []string {
		s, _ := d.GetStr(side)
		sd, _ := s.(*pyval.Dict)
		if sd == nil {
			return nil
		}
		v, _ := sd.GetStr(key)
		return pyval.Strings(v)
	}
	return Config{
		IncludeDomains: part("include", "domains"), IncludeGlobs: part("include", "entity_globs"),
		IncludeEntities: part("include", "entities"),
		ExcludeDomains:  part("exclude", "domains"), ExcludeGlobs: part("exclude", "entity_globs"),
		ExcludeEntities: part("exclude", "entities"),
	}
}

// Merge is merge_include_exclude_filters: each list of a with b's added.
func Merge(a, b Config) Config {
	add := func(x, y []string) []string {
		out := append([]string(nil), x...)
		for _, v := range y {
			if !slices.Contains(out, v) {
				out = append(out, v)
			}
		}
		return out
	}
	return Config{
		IncludeDomains: add(a.IncludeDomains, b.IncludeDomains), IncludeGlobs: add(a.IncludeGlobs, b.IncludeGlobs),
		IncludeEntities: add(a.IncludeEntities, b.IncludeEntities),
		ExcludeDomains:  add(a.ExcludeDomains, b.ExcludeDomains), ExcludeGlobs: add(a.ExcludeGlobs, b.ExcludeGlobs),
		ExcludeEntities: add(a.ExcludeEntities, b.ExcludeEntities),
	}
}
