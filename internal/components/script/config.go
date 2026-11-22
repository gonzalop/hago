package script

import (
	"errors"
	"log/slog"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Validation statuses (ValidationStatus).
const (
	statusFailedSchema   = "failed_schema"
	statusFailedSequence = "failed_sequence"
	statusOK             = "ok"
)

// itemConfig is ScriptConfig: a validated script and how its validation
// went.
type itemConfig struct {
	key       string
	conf      *pyval.Dict // validated (minimal when the validation failed)
	raw       *pyval.Dict // raw_config
	status    string
	errorText string // validation_error
}

var (
	f   = schema.F
	opt = schema.Optional
	def = schema.Default
)

// minimalSchema is _MINIMAL_SCRIPT_ENTITY_SCHEMA (a plain key is optional).
var minimalSchema = schema.NewDict(schema.AllowExtra,
	f(opt("alias"), schema.String),
	f(opt("description"), schema.String)).Validate

// objectIDSchema is _SCRIPT_OBJECT_ID_SCHEMA.
var objectIDSchema = schema.All(schema.Slug, schema.Msg(schema.NotIn("reload", "toggle", "turn_off", "turn_on"),
	"A script's object_id must not be one of reload, toggle, turn_off, turn_on"))

// fieldSchema is the value schema of CONF_FIELDS.
var fieldSchema = schema.NewDict(schema.PreventExtra,
	f(def("advanced", false), schema.Boolean),
	f(opt("default"), acv.MatchAll),
	f(opt("description"), schema.String),
	f(opt("example"), schema.String),
	f(opt("name"), schema.String),
	f(def("required", false), schema.Boolean),
	f(opt("selector"), selector.Validate)).Validate

// traceConfigSchema is TRACE_CONFIG_SCHEMA.
var traceConfigSchema = schema.NewDict(schema.PreventExtra, f(def("stored_traces", int64(5)), schema.PositiveInt)).Validate

// entitySchema is SCRIPT_ENTITY_SCHEMA with the instance's validators.
func entitySchema(e *script.Engine) schema.Validator {
	v := e.V()
	fields := []schema.Field{
		f(opt("alias"), schema.String),
		f(def("trace", pyval.NewDict()), traceConfigSchema),
		f(opt("icon"), schema.Icon),
		f(schema.Required("sequence"), v.Script),
		f(def("description", ""), schema.String),
		f(opt("variables"), v.ScriptVariables),
		f(def("fields", pyval.NewDict()), schema.KeyedBy(schema.String, fieldSchema)),
	}
	return schema.NewDict(schema.PreventExtra, append(fields, script.ModeFields(script.ModeSingle)...)...).Validate
}

func humanize(err error, data any) string {
	if iv, ok := errors.AsType[*schema.Invalid](err); ok {
		return wsapi.Humanize(data, iv)
	}
	return err.Error()
}

// validator is the per-instance state of async_validate_config_item.
type validator struct {
	e   *script.Engine
	log *slog.Logger
	// raise returns the first error (raise_on_errors, the config editor)
	// without logging it (warn_on_errors=False).
	raise bool
}

// errDropped is the raise of _async_validate_config_item: the script is
// left out.
var errDropped = errors.New("dropped")

// item is _async_validate_config_item: raise_on_errors=False and
// warn_on_errors=True, or the reverse with v.raise.
//
// shortcut: no blueprints (use_blueprint configs validate as plain
// scripts) until 5l.
func (v *validator) item(objectID string, conf any) (*itemConfig, error) {
	raw, _ := conf.(*pyval.Dict)
	logInvalid := func(err error, name, problem string, data any) {
		if v.raise {
			return
		}
		v.log.Error(name+" "+problem+" and has been disabled: "+humanize(err, data), "logger", logger)
	}
	minimal := func(status string, err error) (*itemConfig, error) {
		m, merr := minimalSchema(conf)
		if merr != nil {
			return nil, errDropped
		}
		return &itemConfig{key: objectID, conf: m.(*pyval.Dict), raw: raw, status: status, errorText: humanize(err, conf)}, nil
	}
	name := "Script with object id '" + objectID + "'"
	if raw != nil {
		if alias, ok := raw.GetStr("alias"); ok {
			name = "Script with alias '" + pyval.Str(alias) + "'"
		}
	}
	if _, err := objectIDSchema(objectID); err != nil {
		logInvalid(err, name, "has invalid object id", objectID)
		if v.raise {
			return nil, err
		}
		return nil, errDropped
	}
	validated, err := entitySchema(v.e)(conf)
	if err != nil {
		logInvalid(err, name, "could not be validated", conf)
		if v.raise {
			return nil, err
		}
		return minimal(statusFailedSchema, err)
	}
	vd := validated.(*pyval.Dict)
	out := &itemConfig{key: objectID, conf: vd, raw: raw, status: statusOK}
	seq, _ := vd.GetStr("sequence")
	checked, err := v.e.ValidateActions(seq.(*pyval.List))
	if err != nil {
		if iv, ok := errors.AsType[*schema.Invalid](err); ok {
			err = schema.Prepend(iv, "sequence")
		} else if _, ok := errors.AsType[*core.HomeAssistantError](err); !ok {
			return nil, err
		}
		logInvalid(err, name, "failed to setup sequence", vd)
		if v.raise {
			return nil, err
		}
		out.status, out.errorText = statusFailedSequence, humanize(err, vd)
		return out, nil
	}
	_ = vd.Set("sequence", checked)
	return out, nil
}

// validateConfig is async_validate_config: the scripts of every script
// section, by object id.
func (v *validator) validateConfig(c *config.Config) []*itemConfig {
	var out []*itemConfig
	seen := map[string]bool{}
	for _, it := range c.PerPlatform(Domain) {
		section, ok := it.Config.(*pyval.Dict)
		if !ok {
			// shortcut: HA fails on .items() of a section that is not a
			// mapping; it is skipped here.
			continue
		}
		for i := range section.Len() {
			k, conf := section.At(i)
			objectID := pyval.Str(k)
			if seen[objectID] {
				v.log.Warn("Duplicate script detected with name: '"+objectID+"'", "logger", logger)
				continue
			}
			ic, err := v.item(objectID, conf)
			if err != nil {
				continue
			}
			seen[objectID] = true
			out = append(out, ic)
		}
	}
	return out
}

// ValidateItem is async_validate_config_item, for the config editor: the
// first error of the script, unlogged.
func ValidateItem(e *script.Engine, key string, conf any) error {
	_, err := (&validator{e: e, log: slog.New(slog.DiscardHandler), raise: true}).item(key, conf)
	return err
}
