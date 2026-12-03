package automation

import (
	"errors"
	"log/slog"

	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/components/blueprint"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configedit"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Validation statuses (ValidationStatus).
const (
	statusFailedActions    = "failed_actions"
	statusFailedBlueprint  = "failed_blueprint"
	statusFailedConditions = "failed_conditions"
	statusFailedSchema     = "failed_schema"
	statusFailedTriggers   = "failed_triggers"
	statusOK               = "ok"
)

// itemConfig is AutomationConfig: a validated automation and how its
// validation went.
type itemConfig struct {
	conf            *pyval.Dict // validated (minimal when the schema failed)
	raw             *pyval.Dict // raw_config
	blueprintInputs *pyval.Dict // raw_blueprint_inputs
	status          string
	errorText       string // validation_error
}

// id is config_block.get(CONF_ID): nil when absent.
func (ic *itemConfig) id() *string {
	if v, ok := ic.conf.GetStr("id"); ok {
		if s, ok := v.(string); ok {
			return &s
		}
	}
	return nil
}

var (
	f   = schema.F
	opt = schema.Optional
	def = schema.Default
	req = schema.Required
)

// minimalSchema is _MINIMAL_PLATFORM_SCHEMA (plain keys are optional).
var minimalSchema = schema.NewDict(schema.AllowExtra,
	f(opt("id"), schema.Str),
	f(opt("alias"), schema.String),
	f(opt("description"), schema.String)).Validate

// traceConfigSchema is TRACE_CONFIG_SCHEMA.
var traceConfigSchema = schema.NewDict(schema.PreventExtra, f(def("stored_traces", int64(5)), schema.PositiveInt)).Validate

// renamed is cv.renamed: it renames the key in place.
func renamed(oldKey, newKey string) schema.Validator {
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return v, nil
		}
		if x, ok := d.GetStr(oldKey); ok {
			if _, ok := d.GetStr(newKey); ok {
				return nil, schema.Errorf("Cannot specify both '" + oldKey + "' and '" + newKey + "'. Please use '" + newKey + "' only.")
			}
			d.Delete(oldKey)
			_ = d.Set(newKey, x)
		}
		return d, nil
	}
}

// backwardCompat is _backward_compat_schema.
var backwardCompat = schema.All(renamed("trigger", "triggers"), renamed("action", "actions"), renamed("condition", "conditions"))

// automationBlueprintSchema is AUTOMATION_BLUEPRINT_SCHEMA.
var automationBlueprintSchema = schema.All(backwardCompat, blueprint.BlueprintSchema)

// validator is the per-instance state of _async_validate_config_item.
type validator struct {
	e   *script.Engine
	bp  *blueprint.DomainBlueprints
	log *slog.Logger
	// near is the "near <file>:<line> " of a loaded dict ("" for none).
	near func(any) string
}

// platformSchema is PLATFORM_SCHEMA with the instance's validators.
func (v *validator) platformSchema() schema.Validator {
	cv := v.e.V()
	fields := []schema.Field{
		f(opt("id"), schema.Str),
		f(opt("alias"), schema.String),
		f(opt("description"), schema.String),
		f(def("trace", pyval.NewDict()), traceConfigSchema),
		f(opt("initial_state"), schema.Boolean),
		f(opt("hide_entity"), schema.Boolean),
		f(req("triggers"), cv.Trigger),
		f(opt("conditions"), cv.Conditions),
		f(opt("variables"), cv.ScriptVariables),
		f(opt("trigger_variables"), cv.ScriptVariables),
		f(req("actions"), cv.Script),
	}
	return schema.All(backwardCompat, v.deprecatedHideEntity,
		schema.NewDict(schema.PreventExtra, append(fields, script.ModeFields(script.ModeSingle)...)...).Validate)
}

// deprecatedHideEntity is cv.deprecated(CONF_HIDE_ENTITY).
func (v *validator) deprecatedHideEntity(x any) (any, error) {
	d, ok := x.(*pyval.Dict)
	if !ok {
		return x, nil
	}
	if _, ok := d.GetStr("hide_entity"); ok {
		near := ""
		if v.near != nil {
			near = v.near(d)
		}
		v.log.Warn("The 'hide_entity' option "+near+"is deprecated, please remove it from your configuration", "logger", logger)
	}
	return d, nil
}

var renamedKeys = [][2]string{
	{"triggers", "trigger"},
	{"conditions", "condition"},
	{"actions", "action"},
}

func hasKeyConflict(d *pyval.Dict) bool {
	if d == nil {
		return false
	}
	for _, pair := range renamedKeys {
		_, hasNew := d.GetStr(pair[0])
		_, hasOld := d.GetStr(pair[1])
		if hasNew && hasOld {
			return true
		}
	}
	return false
}

func remapSingularPath(path []any, hasKey func(string) bool) []any {
	if len(path) == 0 {
		return path
	}
	first, ok := path[0].(string)
	if !ok {
		return path
	}
	for _, pair := range renamedKeys {
		if first == pair[0] && !hasKey(pair[0]) && hasKey(pair[1]) {
			remapped := make([]any, len(path))
			remapped[0] = pair[1]
			copy(remapped[1:], path[1:])
			return remapped
		}
	}
	return path
}

// collectBlockErrors collects errors from triggers, conditions, and actions
// blocks and merges them with baseErrors without duplicates.
func (v *validator) collectBlockErrors(conf any, baseErrors []script.ValidationError) []script.ValidationError {
	d, ok := conf.(*pyval.Dict)
	if !ok {
		return baseErrors
	}
	type errKey struct {
		path string
		msg  string
	}
	hasKey := func(k string) bool { _, ok := d.GetStr(k); return ok }
	seen := make(map[errKey]bool, len(baseErrors))
	out := make([]script.ValidationError, 0, len(baseErrors))
	for _, e := range baseErrors {
		e.Path = remapSingularPath(e.Path, hasKey)
		k := errKey{schema.RenderPath(e.Path), e.Message()}
		if !seen[k] {
			seen[k] = true
			out = append(out, e)
		}
	}
	for _, pair := range renamedKeys {
		key := pair[0]
		val, found := d.GetStr(key)
		pathKey := key
		if !found {
			val, found = d.GetStr(pair[1])
			pathKey = pair[1]
		}
		if !found {
			continue
		}
		for _, e := range v.e.CollectBlockErrors(key, val) {
			fullPath := make([]any, 0, 1+len(e.Path))
			fullPath = append(fullPath, pathKey)
			fullPath = append(fullPath, e.Path...)
			k := errKey{schema.RenderPath(fullPath), e.Message()}
			if !seen[k] {
				seen[k] = true
				out = append(out, script.ValidationError{Err: e.Err, Path: fullPath})
			}
		}
	}
	return out
}

// errDropped is a config that is left out (the raise of
// _async_validate_config_item when not raising).
var errDropped = errors.New("dropped")

// item is _async_validate_config_item: with raise set (the config editor)
// the first error is returned, with warn set errors are logged.
func (v *validator) item(conf any, raise, warn bool) (*itemConfig, error) {
	var raw, rawBPInputs *pyval.Dict
	if d, ok := conf.(*pyval.Dict); ok {
		raw = d.Copy()
	}
	usesBP := false
	var bpInputs *blueprint.Inputs
	if blueprint.IsBlueprintInstanceConfig(conf) && v.bp != nil {
		usesBP = true
		compatConf := conf.(*pyval.Dict).Copy()
		compatVal, _ := backwardCompat(compatConf)
		compatDict, _ := compatVal.(*pyval.Dict)
		var err error
		bpInputs, err = v.bp.InputsFromConfig(compatDict)
		if err != nil {
			if warn {
				v.log.Error("Failed to generate automation from blueprint: "+err.Error(), "logger", logger)
			}
			if raise {
				return nil, err
			}
			m, merr := minimalSchema(conf)
			if merr != nil {
				return nil, errDropped
			}
			return &itemConfig{conf: m.(*pyval.Dict), raw: raw, status: statusFailedBlueprint, errorText: blueprint.HumanizeError(conf, err)}, nil
		}
		rawBPInputs = bpInputs.ConfigWithInputs
		sub, err := bpInputs.Substitute()
		if err != nil {
			if warn {
				v.log.Error("Blueprint '"+bpInputs.Blueprint.Name()+"' failed to generate automation with inputs "+
					pyval.Repr(bpInputs.Inputs())+": "+err.Error(), "logger", logger)
			}
			if raise {
				return nil, &core.HomeAssistantError{Msg: err.Error()}
			}
			m, merr := minimalSchema(conf)
			if merr != nil {
				return nil, errDropped
			}
			return &itemConfig{conf: m.(*pyval.Dict), raw: raw, blueprintInputs: rawBPInputs,
				status: statusFailedBlueprint, errorText: err.Error()}, nil
		}
		conf = sub
		raw = sub.Copy()
	}
	rawData := conf
	if raw != nil {
		rawData = raw
	}
	logInvalidErrs := func(errs []script.ValidationError, name, problem string) string {
		text := script.HumanizeValidationErrors(rawData, errs...)
		if !warn {
			return text
		}
		if usesBP {
			v.log.Error("Blueprint '"+bpInputs.Blueprint.Name()+"' generated invalid automation with inputs "+
				pyval.Repr(bpInputs.Inputs())+": "+text, "logger", logger)
			return text
		}
		v.log.Error(name+" "+problem+" and has been disabled: "+text, "logger", logger)
		return text
	}
	name := "Unnamed automation"
	if d, ok := conf.(*pyval.Dict); ok {
		if alias, ok := d.GetStr("alias"); ok {
			name = "Automation with alias '" + pyval.Str(alias) + "'"
		} else if id, ok := d.GetStr("id"); ok {
			name = "Automation with ID '" + pyval.Str(id) + "'"
		}
	}
	validated, err := v.platformSchema()(conf)
	if err != nil {
		if raise {
			return nil, err
		}
		errs := script.IterValidationErrors(err)
		if !hasKeyConflict(raw) {
			errs = v.collectBlockErrors(rawData, errs)
		}
		errorText := logInvalidErrs(errs, name, "could not be validated")
		m, merr := minimalSchema(conf)
		if merr != nil {
			return nil, errDropped
		}
		status := statusFailedSchema
		if usesBP {
			status = statusFailedBlueprint
		}
		return &itemConfig{conf: m.(*pyval.Dict), raw: raw, blueprintInputs: rawBPInputs,
			status: status, errorText: errorText}, nil
	}
	vd := validated.(*pyval.Dict)
	out := &itemConfig{conf: vd, raw: raw, blueprintInputs: rawBPInputs, status: statusOK}
	// fail handles an error of a later stage: Invalid gets the key
	// prepended, other HomeAssistantErrors are kept; anything else drops
	// the automation.
	fail := func(err error, key, problem, status string) (*itemConfig, error) {
		if iv, ok := errors.AsType[*schema.Invalid](err); ok {
			err = schema.Prepend(iv, key)
		} else if !isHomeAssistantError(err) {
			return nil, err
		}
		if raise {
			return nil, err
		}
		errs := v.collectBlockErrors(rawData, nil)
		if len(errs) == 0 {
			errs = script.IterValidationErrors(err)
			if raw != nil {
				hasKey := func(k string) bool { _, ok := raw.GetStr(k); return ok }
				for i := range errs {
					errs[i].Path = remapSingularPath(errs[i].Path, hasKey)
				}
			}
		}
		errorText := logInvalidErrs(errs, name, problem)
		if usesBP {
			status = statusFailedBlueprint
		}
		out.status, out.errorText = status, errorText
		return out, nil
	}
	triggers, _ := vd.GetStr("triggers")
	vt, err := v.e.Trig.ValidateList(triggers.(*pyval.List))
	if err != nil {
		return fail(err, "triggers", "failed to setup triggers", statusFailedTriggers)
	}
	_ = vd.Set("triggers", vt)
	if conds, ok := vd.GetStr("conditions"); ok {
		vc, err := v.e.Cond.ValidateList(conds.(*pyval.List))
		if err != nil {
			return fail(err, "conditions", "failed to setup conditions", statusFailedConditions)
		}
		_ = vd.Set("conditions", vc)
	}
	actions, _ := vd.GetStr("actions")
	va, err := v.e.ValidateActions(actions.(*pyval.List))
	if err != nil {
		return fail(err, "actions", "failed to setup actions", statusFailedActions)
	}
	_ = vd.Set("actions", va)
	return out, nil
}

// isHomeAssistantError reports whether err is a HomeAssistantError (or a
// subclass).
func isHomeAssistantError(err error) bool { return script.IsHomeAssistantError(err) }

// validateConfig is async_validate_config: the automations of every
// automation section, in order, without the ones that were dropped.
func (v *validator) validateConfig(c *config.Config) []*itemConfig {
	var out []*itemConfig
	for _, it := range c.PerPlatform(Domain) {
		ic, err := v.item(it.Config, false, true)
		if err != nil {
			continue
		}
		out = append(out, ic)
	}
	return out
}

// ValidateItem is async_validate_config_item, for the config editor: all
// errors of conf, unlogged, with paths relative to the submitted config.
func ValidateItem(e *script.Engine, bp *blueprint.DomainBlueprints, conf any) error {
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
	v := &validator{e: e, bp: bp, log: slog.New(slog.DiscardHandler)}
	_, err := v.item(conf, true, false)
	if err == nil {
		return nil
	}
	var iv *schema.Invalid
	if !errors.As(err, &iv) && !isHomeAssistantError(err) {
		return err
	}
	failFast := script.IterValidationErrors(err)
	for _, pair := range renamedKeys {
		if submittedKeys[pair[0]] && submittedKeys[pair[1]] {
			return &configedit.ValidationErrors{Errors: failFast}
		}
	}
	usesBP := blueprint.IsBlueprintInstanceConfig(conf) && bp != nil
	if usesBP {
		compatConf := conf.(*pyval.Dict).Copy()
		compatVal, _ := backwardCompat(compatConf)
		compatDict, _ := compatVal.(*pyval.Dict)
		bpInputs, bpErr := bp.InputsFromConfig(compatDict)
		if bpErr != nil {
			return &configedit.ValidationErrors{Errors: failFast}
		}
		sub, subErr := bpInputs.Substitute()
		if subErr != nil {
			return &configedit.ValidationErrors{Errors: failFast}
		}
		conf = sub
	}
	var errs []script.ValidationError
	if _, serr := v.platformSchema()(conf); serr != nil {
		errs = script.IterValidationErrors(serr)
	}
	errs = v.collectBlockErrors(conf, errs)
	if len(errs) == 0 {
		errs = failFast
	}
	hasSubmitted := func(k string) bool { return submittedKeys[k] }
	located := make([]script.ValidationError, 0, len(errs))
	for _, info := range errs {
		path := remapSingularPath(info.Path, hasSubmitted)
		if usesBP {
			inSubmitted := false
			if len(path) > 0 {
				if first, ok := path[0].(string); ok && submittedKeys[first] {
					inSubmitted = true
				}
			}
			if !inSubmitted {
				path = []any{"use_blueprint"}
			}
		}
		located = append(located, script.ValidationError{Err: info.Err, Path: path})
	}
	return &configedit.ValidationErrors{Errors: located}
}

// Check validates the automation sections of cfg for check_config,
// returning the validated list and logging invalid items to log.
func Check(e *script.Engine, cfg *config.Config, log *slog.Logger) *pyval.List {
	var bp *blueprint.DomainBlueprints
	if cfg != nil && cfg.Dir != "" {
		bp = blueprint.NewDomainBlueprints(blueprint.DomainBlueprintsOptions{
			ConfigDir: cfg.Dir,
			Domain:    Domain,
			Logger:    log,
			Schema:    automationBlueprintSchema,
		})
	}
	var near func(any) string
	if cfg != nil {
		near = cfg.Near
	}
	items := (&validator{e: e, bp: bp, log: log, near: near}).validateConfig(cfg)
	out := pyval.NewList()
	for _, ic := range items {
		out.Items = append(out.Items, ic.conf)
	}
	return out
}
