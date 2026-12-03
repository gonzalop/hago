package script

import (
	"errors"
	"log/slog"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/components/blueprint"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configedit"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
)

// Validation statuses (ValidationStatus).
const (
	statusFailedBlueprint = "failed_blueprint"
	statusFailedSchema    = "failed_schema"
	statusFailedSequence  = "failed_sequence"
	statusOK              = "ok"
)

// itemConfig is ScriptConfig: a validated script and how its validation
// went.
type itemConfig struct {
	key             string
	conf            *pyval.Dict // validated (minimal when the validation failed)
	raw             *pyval.Dict // raw_config
	blueprintInputs *pyval.Dict // raw_blueprint_inputs
	status          string
	errorText       string // validation_error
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
	return script.HumanizeValidationErrors(data, script.IterValidationErrors(err)...)
}

// validator is the per-instance state of async_validate_config_item.
type validator struct {
	e   *script.Engine
	bp  *blueprint.DomainBlueprints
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
func (v *validator) item(objectID string, conf any) (*itemConfig, error) {
	var raw, rawBPInputs *pyval.Dict
	if d, ok := conf.(*pyval.Dict); ok {
		raw = d.Copy()
	}
	usesBP := false
	var bpInputs *blueprint.Inputs
	if blueprint.IsBlueprintInstanceConfig(conf) && v.bp != nil {
		usesBP = true
		var err error
		bpInputs, err = v.bp.InputsFromConfig(conf.(*pyval.Dict))
		if err != nil {
			if !v.raise {
				v.log.Error("Failed to generate script from blueprint: "+err.Error(), "logger", logger)
			}
			if v.raise {
				return nil, err
			}
			m, merr := minimalSchema(conf)
			if merr != nil {
				return nil, errDropped
			}
			return &itemConfig{key: objectID, conf: m.(*pyval.Dict), raw: raw, status: statusFailedBlueprint,
				errorText: blueprint.HumanizeError(conf, err)}, nil
		}
		rawBPInputs = bpInputs.ConfigWithInputs
		sub, err := bpInputs.Substitute()
		if err != nil {
			if !v.raise {
				v.log.Error("Blueprint '"+bpInputs.Blueprint.Name()+"' failed to generate script with inputs "+
					pyval.Repr(bpInputs.Inputs())+": "+err.Error(), "logger", logger)
			}
			if v.raise {
				return nil, &core.HomeAssistantError{Msg: err.Error()}
			}
			m, merr := minimalSchema(conf)
			if merr != nil {
				return nil, errDropped
			}
			return &itemConfig{key: objectID, conf: m.(*pyval.Dict), raw: raw, blueprintInputs: rawBPInputs,
				status: statusFailedBlueprint, errorText: err.Error()}, nil
		}
		conf = sub
		raw = sub.Copy()
	}
	logInvalid := func(err error, name, problem string, data any) {
		if v.raise {
			return
		}
		if usesBP {
			v.log.Error("Blueprint '"+bpInputs.Blueprint.Name()+"' generated invalid script with inputs "+
				pyval.Repr(bpInputs.Inputs())+": "+humanize(err, data), "logger", logger)
			return
		}
		v.log.Error(name+" "+problem+" and has been disabled: "+humanize(err, data), "logger", logger)
	}
	minimal := func(status string, err error) (*itemConfig, error) {
		m, merr := minimalSchema(conf)
		if merr != nil {
			return nil, errDropped
		}
		if usesBP {
			status = statusFailedBlueprint
		}
		return &itemConfig{key: objectID, conf: m.(*pyval.Dict), raw: raw, blueprintInputs: rawBPInputs,
			status: status, errorText: humanize(err, conf)}, nil
	}
	name := "Script with object id '" + objectID + "'"
	if d, ok := conf.(*pyval.Dict); ok {
		if alias, ok := d.GetStr("alias"); ok {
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
	out := &itemConfig{key: objectID, conf: vd, raw: raw, blueprintInputs: rawBPInputs, status: statusOK}
	rawData := conf
	if raw != nil {
		rawData = raw
	}
	seq, _ := vd.GetStr("sequence")
	checked, err := v.e.ValidateActions(seq.(*pyval.List))
	if err != nil {
		if iv, ok := errors.AsType[*schema.Invalid](err); ok {
			err = schema.Prepend(iv, "sequence")
		} else if _, ok := errors.AsType[*core.HomeAssistantError](err); !ok {
			return nil, err
		}
		if v.raise {
			return nil, err
		}
		var errs []script.ValidationError
		if d, ok := rawData.(*pyval.Dict); ok {
			if rawSeq, ok := d.GetStr("sequence"); ok {
				for _, e := range v.e.CollectBlockErrors("actions", rawSeq) {
					fullPath := make([]any, 0, 1+len(e.Path))
					fullPath = append(fullPath, "sequence")
					fullPath = append(fullPath, e.Path...)
					errs = append(errs, script.ValidationError{Err: e.Err, Path: fullPath})
				}
			}
		}
		if len(errs) == 0 {
			errs = script.IterValidationErrors(err)
		}
		errorText := script.HumanizeValidationErrors(rawData, errs...)
		if usesBP {
			v.log.Error("Blueprint '"+bpInputs.Blueprint.Name()+"' generated invalid script with inputs "+
				pyval.Repr(bpInputs.Inputs())+": "+errorText, "logger", logger)
		} else {
			v.log.Error(name+" failed to setup sequence and has been disabled: "+errorText, "logger", logger)
		}
		status := statusFailedSequence
		if usesBP {
			status = statusFailedBlueprint
		}
		out.status, out.errorText = status, errorText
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

// ValidateItem is async_validate_config_item, for the config editor: all
// errors of the script, unlogged, with paths relative to the submitted config.
func ValidateItem(e *script.Engine, bp *blueprint.DomainBlueprints, key string, conf any) error {
	submittedKeys := map[string]bool{}
	if d, ok := conf.(*pyval.Dict); ok {
		for i := range d.Len() {
			if k, _ := d.At(i); k != nil {
				if ks, ok := k.(string); ok {
					submittedKeys[ks] = true
				}
			}
		}
	}
	v := &validator{e: e, bp: bp, log: slog.New(slog.DiscardHandler), raise: true}
	_, err := v.item(key, conf)
	if err == nil {
		return nil
	}
	var iv *schema.Invalid
	if !errors.As(err, &iv) && !script.IsHomeAssistantError(err) {
		return err
	}
	failFast := script.IterValidationErrors(err)
	usesBP := blueprint.IsBlueprintInstanceConfig(conf) && bp != nil
	if usesBP {
		bpInputs, bpErr := bp.InputsFromConfig(conf.(*pyval.Dict))
		if bpErr != nil {
			return &configedit.ValidationErrors{Errors: failFast}
		}
		sub, subErr := bpInputs.Substitute()
		if subErr != nil {
			return &configedit.ValidationErrors{Errors: failFast}
		}
		conf = sub
	}
	if _, oerr := objectIDSchema(key); oerr != nil {
		return &configedit.ValidationErrors{Errors: script.IterValidationErrors(oerr)}
	}
	var errs []script.ValidationError
	if _, serr := entitySchema(e)(conf); serr != nil {
		errs = script.IterValidationErrors(serr)
	}
	if d, ok := conf.(*pyval.Dict); ok {
		if seq, ok := d.GetStr("sequence"); ok {
			type errKey struct {
				path string
				msg  string
			}
			seen := make(map[errKey]bool, len(errs))
			for _, info := range errs {
				seen[errKey{schema.RenderPath(info.Path), info.Message()}] = true
			}
			for _, info := range e.CollectBlockErrors("actions", seq) {
				fullPath := append([]any{"sequence"}, info.Path...)
				k := errKey{schema.RenderPath(fullPath), info.Message()}
				if !seen[k] {
					seen[k] = true
					errs = append(errs, script.ValidationError{Err: info.Err, Path: fullPath})
				}
			}
		}
	}
	if len(errs) == 0 {
		errs = failFast
	}
	if !usesBP {
		return &configedit.ValidationErrors{Errors: errs}
	}
	located := make([]script.ValidationError, 0, len(errs))
	for _, info := range errs {
		path := info.Path
		inSubmitted := false
		if len(path) > 0 {
			if first, ok := path[0].(string); ok && submittedKeys[first] {
				inSubmitted = true
			}
		}
		if !inSubmitted {
			path = []any{"use_blueprint"}
		}
		located = append(located, script.ValidationError{Err: info.Err, Path: path})
	}
	return &configedit.ValidationErrors{Errors: located}
}
