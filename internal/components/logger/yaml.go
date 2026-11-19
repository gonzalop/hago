package logger

import (
	"errors"
	"sort"
	"strings"

	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// levelCritical is logging.CRITICAL.
const levelCritical = 50

// renamedLoggers is RENAMED_LOGGERS.
var renamedLoggers = map[string]string{"httpx": "httpx2", "httpcore": "httpcore2"}

// isRegex is cv.is_regex. The pattern string is kept; Setup compiles it.
func isRegex(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, schema.Errorf("value " + pyval.Str(v) + " is of the wrong type for a regular expression")
	}
	if _, err := pyre.Compile(s, 0); err != nil {
		if _, ok := errors.AsType[*pyre.Error](err); ok {
			return nil, schema.Errorf("value " + s + " is not a valid regular expression")
		}
	}
	return s, nil
}

var sectionSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional("default"), validLevel),
	schema.F(schema.Optional("logs"), schema.KeyedBy(schema.String, validLevel)),
	schema.F(schema.Optional("filters"), schema.KeyedBy(schema.String, schema.ListOf(isRegex))),
)

// ConfigSchema is CONFIG_SCHEMA: the validated logger section, {} when
// absent.
func ConfigSchema(c any) (any, error) {
	sec, ok := c.(*pyval.Dict).GetStr(Domain)
	if !ok {
		return pyval.NewDict(), nil
	}
	out, err := sectionSchema.Validate(sec)
	if err != nil {
		return nil, schema.Prepend(err, Domain)
	}
	return out, nil
}

func section(conf *pyval.Dict, key string) *pyval.Dict {
	v, _ := conf.GetStr(key)
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return pyval.NewDict()
	}
	return d
}

// renamedLogger is _renamed_logger.
func renamedLogger(name string) (string, bool) {
	for old, n := range renamedLoggers {
		if name == old || strings.HasPrefix(name, old+".") {
			return n + strings.TrimPrefix(name, old), true
		}
	}
	return "", false
}

// checkRenamedLoggers is _async_check_renamed_loggers.
func checkRenamedLoggers(conf *pyval.Dict, issues *registry.IssueRegistry) {
	renames := map[string]string{}
	for _, k := range []string{"logs", "filters"} {
		d := section(conf, k)
		for i := range d.Len() {
			name, _ := d.At(i)
			if n, ok := renamedLogger(name.(string)); ok {
				renames[name.(string)] = n
			}
		}
	}
	if len(renames) == 0 || issues == nil {
		return
	}
	olds := make([]string, 0, len(renames))
	for o := range renames {
		olds = append(olds, o)
	}
	sort.Strings(olds)
	lines := make([]string, len(olds))
	for i, o := range olds {
		lines[i] = "- `" + o + "` → `" + renames[o] + "`"
	}
	_, _ = issues.GetOrCreate(Domain, "renamed_loggers", registry.IssueCreate{
		Severity: registry.SeverityWarning, TranslationKey: "renamed_loggers",
		TranslationPlaceholders: pyval.DictOf("loggers", strings.Join(lines, "\n")),
	})
}

// filters compiles the filters option.
func filters(conf *pyval.Dict) map[string][]*pyre.Regexp {
	out := map[string][]*pyre.Regexp{}
	d := section(conf, "filters")
	for i := range d.Len() {
		name, v := d.At(i)
		for _, p := range v.(*pyval.List).Items {
			// shortcut: a pattern pyre cannot compile (see pyre's
			// unsupported syntax) filters nothing.
			if re, err := pyre.Compile(p.(string), 0); err == nil {
				out[name.(string)] = append(out[name.(string)], re)
			}
		}
	}
	return out
}

// chattiest is _chattiest_log_level.
func chattiest(a, b int64) int64 {
	switch {
	case a == 0:
		return b
	case b == 0:
		return a
	}
	return min(a, b)
}
