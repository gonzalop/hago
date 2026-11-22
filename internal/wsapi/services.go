package wsapi

import (
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
	"github.com/gonzalop/hago/internal/slug"
)

// serviceSchema is service.py's _SERVICE_SCHEMA: the selectors' configs
// get their defaults and filters' enum names their values.
var serviceSchema = func() schema.Validator {
	opt, f := schema.Optional, schema.F
	field := schema.NewDict(schema.AllowExtra,
		f(opt("selector"), selector.Validate),
		f(opt("filter"), schema.NewDict(schema.PreventExtra,
			f(opt("attribute"), schema.StrKeyed(schema.ListOf(schema.All(schema.Str, selector.EnumValue("attribute option"))))),
			f(opt("supported_features"), schema.ListOf(schema.All(schema.Str, selector.EnumValue("supported feature"))))).Validate),
	).Validate
	section := schema.NewDict(schema.AllowExtra, f(schema.Required("fields"), schema.StrKeyed(field))).Validate
	return schema.NewDict(schema.AllowExtra,
		f(opt("target"), selector.Target),
		f(opt("fields"), schema.StrKeyed(schema.Any(section, field))),
	).Validate
}()

// loadServices is _SERVICES_SCHEMA over a services.yaml: keys starting
// with a dot (YAML anchors) are dropped, the others are slugs.
func loadServices(yml *pyval.Dict) (*pyval.Dict, error) {
	out := pyval.NewDict()
	for i := range yml.Len() {
		k, v := yml.At(i)
		name, _ := k.(string)
		if strings.HasPrefix(name, ".") {
			continue
		}
		if name == "" || slug.Slugify(name, "_") != name {
			return nil, schema.Errorf("invalid slug " + pyval.Str(k))
		}
		if v != nil {
			var err error
			if v, err = serviceSchema(v); err != nil {
				return nil, err
			}
		}
		_ = out.Set(name, v)
	}
	return out, nil
}

var platformDescSchema = func() schema.Validator {
	opt, f := schema.Optional, schema.F
	field := schema.NewDict(schema.AllowExtra, f(opt("selector"), selector.Validate)).Validate
	return schema.NewDict(schema.AllowExtra,
		f(opt("target"), selector.Target),
		f(opt("fields"), schema.StrKeyed(field)),
	).Validate
}()

func isUnderscoreSlug(s string) bool {
	if s == "" {
		return false
	}
	if rest, ok := strings.CutPrefix(s, "_"); ok {
		return rest == "" || slug.Slugify(rest, "_") == rest
	}
	return slug.Slugify(s, "_") == s
}

// loadDescriptions is _TRIGGERS_DESCRIPTION_SCHEMA / _CONDITIONS_DESCRIPTION_SCHEMA:
// keys starting with a dot are dropped; the others are underscore slugs.
func loadDescriptions(yml *pyval.Dict) (*pyval.Dict, error) {
	out := pyval.NewDict()
	for i := range yml.Len() {
		k, v := yml.At(i)
		name, _ := k.(string)
		if strings.HasPrefix(name, ".") {
			continue
		}
		if !isUnderscoreSlug(name) {
			return nil, schema.Errorf("invalid slug " + pyval.Str(k))
		}
		if v != nil {
			var err error
			if v, err = platformDescSchema(v); err != nil {
				return nil, err
			}
		}
		_ = out.Set(name, v)
	}
	return out, nil
}
