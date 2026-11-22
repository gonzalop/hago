package blueprint

import (
	"strconv"
	"strings"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
)

// Blueprint config keys.
const (
	BlueprintFolder = "blueprints"

	ConfBlueprint     = "blueprint"
	ConfUseBlueprint  = "use_blueprint"
	ConfInput         = "input"
	ConfSourceURL     = "source_url"
	ConfHomeAssistant = "homeassistant"
	ConfMinVersion    = "min_version"
	ConfAuthor        = "author"
	ConfCollapsed     = "collapsed"
	ConfVisible       = "visible"
)

// VersionValidator is blueprint.schemas.version_validator.
func VersionValidator(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, schema.Errorf("Version needs to be a string")
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return nil, schema.Errorf("Version needs to be formatted as {major}.{minor}.{patch}")
	}
	for _, p := range parts {
		if !isPyIntStr(p) {
			return nil, schema.Errorf("Major, minor and patch version needs to be an integer")
		}
	}
	return s, nil
}

func isPyIntStr(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	_, err := strconv.ParseInt(s, 10, 64)
	return err == nil
}

// UniqueInputValidator validates that input keys are unique across top-level
// inputs and sectioned inputs.
func UniqueInputValidator(v any) (any, error) {
	inputs, ok := v.(*pyval.Dict)
	if !ok {
		return v, nil
	}
	all := make(map[string]bool, inputs.Len())
	for i := range inputs.Len() {
		k, val := inputs.At(i)
		key := pyval.Str(k)
		if d, ok := val.(*pyval.Dict); ok {
			if subRaw, hasSub := d.GetStr(ConfInput); hasSub {
				if sub, ok := subRaw.(*pyval.Dict); ok {
					for j := range sub.Len() {
						sk, _ := sub.At(j)
						skey := pyval.Str(sk)
						if all[skey] {
							return nil, schema.Errorf("Duplicate use of input key " + skey + " in blueprint.")
						}
						all[skey] = true
					}
					continue
				}
			}
		}
		if all[key] {
			return nil, schema.Errorf("Duplicate use of input key " + key + " in blueprint.")
		}
		all[key] = true
	}
	return inputs, nil
}

// ValidateYAMLSuffix requires a string ending in ".yaml".
func ValidateYAMLSuffix(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, schema.Errorf("Expected a string")
	}
	if !strings.HasSuffix(s, ".yaml") {
		return nil, schema.Errorf("Path needs to end in .yaml")
	}
	return s, nil
}

// IsBlueprintConfig reports whether config is a mapping containing "blueprint".
func IsBlueprintConfig(config any) bool {
	d, ok := config.(*pyval.Dict)
	if !ok || d == nil {
		return false
	}
	_, ok = d.GetStr(ConfBlueprint)
	return ok
}

// IsBlueprintInstanceConfig reports whether config is a mapping containing
// "use_blueprint".
func IsBlueprintInstanceConfig(config any) bool {
	d, ok := config.(*pyval.Dict)
	if !ok || d == nil {
		return false
	}
	_, ok = d.GetStr(ConfUseBlueprint)
	return ok
}

var (
	// BlueprintInputSchema is BLUEPRINT_INPUT_SCHEMA.
	BlueprintInputSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("name"), schema.Str),
		schema.F(schema.Optional("description"), schema.Str),
		schema.F(schema.Optional("default"), acv.MatchAll),
		schema.F(schema.Optional("selector"), selector.Validate),
		schema.F(schema.Optional(ConfVisible), VisibleSchema),
	).Validate

	// BlueprintInputSectionSchema is BLUEPRINT_INPUT_SECTION_SCHEMA.
	BlueprintInputSectionSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("name"), schema.Str),
		schema.F(schema.Optional("icon"), schema.Str),
		schema.F(schema.Optional("description"), schema.Str),
		schema.F(schema.Optional(ConfCollapsed), schema.Bool),
		schema.F(schema.Optional(ConfVisible), VisibleSchema),
		schema.F(schema.RequiredDefault(ConfInput, pyval.NewDict()),
			schema.KeyedBy(schema.Str, schema.Any(schema.Literal(nil), BlueprintInputSchema))),
	).Validate

	// BlueprintSchema is BLUEPRINT_SCHEMA.
	BlueprintSchema = schema.NewDict(schema.AllowExtra,
		schema.F(schema.Required(ConfBlueprint), schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("name"), schema.Str),
			schema.F(schema.Optional("description"), schema.Str),
			schema.F(schema.Required("domain"), schema.Str),
			schema.F(schema.Optional(ConfSourceURL), schema.URL),
			schema.F(schema.Optional(ConfAuthor), schema.Str),
			schema.F(schema.Optional(ConfHomeAssistant), schema.NewDict(schema.PreventExtra,
				schema.F(schema.Optional(ConfMinVersion), VersionValidator),
			).Validate),
			schema.F(schema.Default(ConfInput, pyval.NewDict()), schema.All(
				schema.KeyedBy(schema.Str, schema.Any(schema.Literal(nil), BlueprintInputSchema, BlueprintInputSectionSchema)),
				UniqueInputValidator,
			)),
		).Validate),
	).Validate

	// BlueprintInstanceFields is BLUEPRINT_INSTANCE_FIELDS.
	BlueprintInstanceFields = schema.NewDict(schema.AllowExtra,
		schema.F(schema.Required(ConfUseBlueprint), schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("path"), schema.All(schema.Path, ValidateYAMLSuffix)),
			schema.F(schema.RequiredDefault(ConfInput, pyval.NewDict()), schema.KeyedBy(schema.Str, acv.MatchAll)),
		).Validate),
	).Validate
)
