package frontend

import (
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// themeVars is {cv.string: cv.string}.
var themeVars = schema.KeyedBy(schema.String, schema.String)

// themeSchema is {cv.string: cv.string, Optional("modes"): modes}.
func themeSchema(modes schema.Validator) schema.Validator {
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected a mapping")
		}
		out := pyval.NewDict()
		var errs []*schema.Invalid
		for i := range d.Len() {
			k, x := d.At(i)
			if k == "modes" {
				nx, err := modes(x)
				if err != nil {
					errs = append(errs, leaves(schema.Prepend(err, k))...)
					continue
				}
				_ = out.Set(k, nx)
				continue
			}
			nk, err := schema.String(k)
			if err != nil {
				e := schema.Prepend(err, k)
				e.Code = schema.CodeKey
				errs = append(errs, e)
				continue
			}
			nx, err := schema.String(x)
			if err != nil {
				errs = append(errs, leaves(schema.Prepend(err, k))...)
				continue
			}
			_ = out.Set(nk, nx)
		}
		if errs != nil {
			return nil, schema.Multiple(errs)
		}
		return out, nil
	}
}

func leaves(e *schema.Invalid) []*schema.Invalid {
	if len(e.Errors) > 0 {
		return e.Errors
	}
	return []*schema.Invalid{e}
}

func modesSchema() *schema.Dict {
	return schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("light"), themeVars), schema.F(schema.Optional("dark"), themeVars))
}

var (
	// legacyThemeSchema is LEGACY_THEME_SCHEMA.
	legacyThemeSchema = schema.Any(themeVars, themeSchema(modesSchema().Validate))
	// strictThemeSchema is THEME_SCHEMA.
	strictThemeSchema = themeSchema(schema.All(modesSchema().Validate, schema.AtLeastOneKey("light", "dark")))
)

// validateThemes is validate_themes: an invalid theme is logged and
// dropped, unless even the legacy schema rejects it.
func validateThemes(logErr func(string)) schema.Validator {
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			// HA raises AttributeError (no items()).
			return nil, schema.Errorf("expected dict")
		}
		out := pyval.NewDict()
		for i := range d.Len() {
			k, theme := d.At(i)
			name, err := schema.String(k)
			if err != nil {
				return nil, err
			}
			if _, err := legacyThemeSchema(theme); err != nil {
				return nil, err
			}
			t, err := strictThemeSchema(theme)
			if err != nil {
				logErr("Theme " + name.(string) + " is invalid: " + err.Error())
				continue
			}
			_ = out.Set(name, t)
		}
		return out, nil
	}
}

var urlList = schema.All(schema.EnsureList, schema.ListOf(schema.String))

// ConfigSchema is CONFIG_SCHEMA: it validates the frontend section of a
// configuration.yaml and returns it ({} when absent or None). logErr gets
// what HA logs at ERROR while validating.
func ConfigSchema(logErr func(string)) schema.Validator {
	section := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("development_repo"), schema.IsDir),
		schema.F(schema.Inclusive("development_pr", "development_pr"), schema.PositiveInt),
		schema.F(schema.Inclusive("github_token", "development_pr"), schema.String),
		schema.F(schema.Optional("themes"), schema.All(schema.Mapping, validateThemes(logErr))),
		schema.F(schema.Optional("extra_module_url"), urlList),
		schema.F(schema.Optional("extra_js_url_es5"), urlList),
		// No longer used.
		schema.F(schema.Optional("extra_html_url"), nil),
		schema.F(schema.Optional("extra_html_url_es5"), nil),
		schema.F(schema.Optional("javascript_version"), nil),
	)
	return func(c any) (any, error) {
		sec, _ := c.(*pyval.Dict).GetStr(Domain)
		if sec == nil {
			return pyval.NewDict(), nil
		}
		out, err := section.Validate(sec)
		if err != nil {
			return nil, schema.Prepend(err, Domain)
		}
		return out, nil
	}
}
