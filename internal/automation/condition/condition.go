// Package condition is helpers/condition: validating condition configs
// (async_validate_condition_config) and turning them into checkers
// (async_from_config), with the built-in conditions and the classic sun
// and zone platform conditions.
//
// Configs are the pyval values cv.CONDITION_SCHEMA validated.
package condition

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// Config is what conditions read from the core config.
type Config interface {
	Location() (lat, lon float64)
	Elevation() float64
	TimeZone() string
}

// Env is what conditions of one instance share.
type Env struct {
	Hass *core.Hass
	// Config returns the core config; nil (or a nil result) is UTC at 0, 0.
	Config func() Config
	// Entities returns the entity registry entity ids resolve with; nil
	// or a nil result resolves none.
	Entities func() *registry.EntityRegistry
	// Manager returns the entity manager targets resolve with (nil for
	// none).
	Manager func() *entity.Manager

	mu    sync.Mutex
	extra map[string]*CustomPlatform
}

// CustomPlatform is an external condition platform registered on Env.
type CustomPlatform struct {
	Validate func(e *Env, config *pyval.Dict) (*pyval.Dict, error)
	From     func(e *Env, config *pyval.Dict) (Checker, error)
}

// Register registers an external condition platform (e.g. device_automation).
func (e *Env) Register(domain string, p *CustomPlatform) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.extra == nil {
		e.extra = map[string]*CustomPlatform{}
	}
	e.extra[domain] = p
}

func (e *Env) lookupExtra(k string) *CustomPlatform {
	domain, _, _ := strings.Cut(k, ".")
	if alias, ok := platformAliases[domain]; ok {
		if alias == "" {
			return nil
		}
		domain = alias
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.extra[domain]
}

func (e *Env) config() Config {
	if e.Config == nil {
		return nil
	}
	return e.Config()
}

func (e *Env) location() *time.Location {
	if c := e.config(); c != nil {
		if loc, err := coreconfig.LoadTimeZone(c.TimeZone()); err == nil {
			return loc
		}
	}
	return time.UTC
}

func (e *Env) now() time.Time { return e.Hass.Now() }

// Result is a condition result: Python's True, False or None (a disabled
// condition).
type Result int8

// The results: False, True and None.
const (
	False Result = iota
	True
	None
)

func boolResult(b bool) Result {
	if b {
		return True
	}
	return False
}

// PyRepr is the Python repr of r.
func (r Result) PyRepr() string { return [...]string{"False", "True", "None"}[r] }

// PyValue is r as a Python value: True, False or None.
func (r Result) PyValue() any {
	switch r {
	case True:
		return true
	case False:
		return false
	}
	return nil
}

// Checker is ConditionChecker. Check returns an Error when the condition
// cannot be evaluated. ctx carries the run's trace.
type Checker interface {
	Check(ctx context.Context, vars map[string]any) (Result, error)
}

// CheckerFunc is a Checker made from a function (LegacyConditionChecker).
type CheckerFunc func(ctx context.Context, vars map[string]any) (Result, error)

// Check implements Checker.
func (f CheckerFunc) Check(ctx context.Context, vars map[string]any) (Result, error) {
	return f(ctx, vars)
}

func disabled(context.Context, map[string]any) (Result, error) { return None, nil }

// traced is ConditionChecker.async_check: the check records its trace
// element (trace_condition) and result.
type traced struct{ c Checker }

func (t traced) Check(ctx context.Context, vars map[string]any) (Result, error) {
	ctx, el := trace.Condition(ctx, Snapshot(ctx, vars))
	r, err := t.c.Check(ctx, vars)
	if err != nil {
		el.SetError(err)
		return r, err
	}
	el.UpdateResult("result", r.PyValue())
	return r, nil
}

// Snapshot is vars as the dict a trace element compares; nil when ctx has
// no trace.
// shortcut: the keys are sorted (the map has no order); HA's follow the
// run variables' ChainMap.
func Snapshot(ctx context.Context, vars map[string]any) *pyval.Dict {
	if trace.Current(ctx) == nil {
		return nil
	}
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	d := pyval.NewDict()
	for _, k := range keys {
		_ = d.Set(k, vars[k])
	}
	return d
}

// entityStep is the per-entity trace of state and numeric_state
// (trace_path(["entity_id", index]) and trace_condition).
func entityStep(ctx context.Context, vars map[string]any, i int, test func(context.Context) (bool, error)) (bool, error) {
	ctx = trace.WithPath(ctx, "entity_id", strconv.Itoa(i))
	ctx, el := trace.Condition(ctx, Snapshot(ctx, vars))
	ok, err := test(ctx)
	trace.ConditionDone(el, err)
	return ok, err
}

// baseFields is models.CONDITION_BASE_SCHEMA.
var baseFields = []schema.Field{
	schema.F(schema.Optional("alias"), schema.String),
	schema.F(schema.Remove("note"), schema.Str),
	schema.F(schema.Optional("enabled"), schema.Any(schema.Boolean, isTemplate)),
	schema.F(schema.Required("condition"), schema.Str),
}

// isTemplate accepts the templates cv.template already made.
func isTemplate(v any) (any, error) {
	if _, ok := v.(*cv.Template); ok {
		return v, nil
	}
	return nil, schema.Errorf("template value should be a string")
}

var baseSchema = schema.NewDict(schema.PreventExtra, baseFields...).Validate

// platformAliases is _PLATFORM_ALIASES: "" for built-in conditions.
var platformAliases = map[string]string{
	"and": "", "device": "device_automation", "not": "", "numeric_state": "", "or": "", "state": "",
	"template": "", "time": "", "trigger": "",
}

// lookup is _async_get_condition_platform plus the condition class: nil
// conditions for a built-in key.
func lookup(key string) (*platformCondition, error) {
	domain, _, _ := strings.Cut(key, ".")
	if alias, ok := platformAliases[domain]; ok {
		if alias == "" {
			return nil, nil
		}
		domain = alias
	}
	if !metadata.Integration(domain) {
		return nil, &core.HomeAssistantError{Msg: `Invalid condition "` + key + `" specified`}
	}
	conds, ok := platforms[domain]
	if !ok {
		if !metadata.HasConditions(domain) {
			return nil, &core.HomeAssistantError{Msg: "Integration '" + domain + "' does not provide condition support"}
		}
		// shortcut: the entity condition platforms of integrations hago lacks.
		return nil, &core.HomeAssistantError{Msg: "hago does not support " + domain + " conditions yet"}
	}
	rel := relativeKey(domain, key)
	c, ok := conds[rel]
	if !ok {
		return nil, schema.Errorf("Invalid condition '" + key + "' specified")
	}
	if c == nil {
		// shortcut: the entity condition platforms of integrations hago
		// lacks (media_player, calendar, todo, air_quality, ...).
		return nil, &core.HomeAssistantError{Msg: "hago does not support the " + key + " condition yet"}
	}
	return c, nil
}

// relativeKey is get_relative_description_key.
func relativeKey(domain, key string) string {
	platform, sub, ok := strings.Cut(key, ".")
	if platform != domain {
		return "_" + key
	}
	if !ok {
		return "_"
	}
	return sub
}

// ValidateList is async_validate_conditions_config.
func (e *Env) ValidateList(conds *pyval.List) (*pyval.List, error) {
	out := pyval.NewList()
	for i, c := range conds.Items {
		v, err := e.Validate(c.(*pyval.Dict))
		if err != nil {
			if _, ok := err.(*schema.Invalid); ok {
				return nil, schema.Prepend(err, int64(i))
			}
			return nil, err
		}
		out.Items = append(out.Items, v)
	}
	return out, nil
}

// Validate is async_validate_condition_config on a config
// cv.CONDITION_SCHEMA validated. The config is not modified.
func (e *Env) Validate(config *pyval.Dict) (*pyval.Dict, error) {
	key, _ := config.GetStr("condition")
	k, _ := key.(string)
	switch k {
	case "and", "not", "or":
		children, _ := config.GetStr("conditions")
		l, _ := children.(*pyval.List)
		if l == nil {
			l = pyval.NewList()
		}
		v, err := e.ValidateList(l)
		if err != nil {
			if _, ok := err.(*schema.Invalid); ok {
				return nil, schema.Prepend(err, "conditions")
			}
			return nil, err
		}
		out := config.Copy()
		_ = out.Set("conditions", v)
		return out, nil
	}
	if cp := e.lookupExtra(k); cp != nil {
		return cp.Validate(e, config)
	}
	p, err := lookup(k)
	if err != nil {
		return nil, err
	}
	if p != nil {
		return p.validate(e, config)
	}
	config = moveOptionsToTopLevel(config)
	if k == "numeric_state" || k == "state" {
		ids, _ := config.GetStr("entity_id")
		v, err := cv.EntityIDsOrUUIDs(ids)
		if err != nil {
			return nil, err
		}
		v, err = ValidateEntityIDs(e.entities(), v.(*pyval.List))
		if err != nil {
			return nil, err
		}
		config = config.Copy()
		_ = config.Set("entity_id", v)
	}
	return config, nil
}

func (e *Env) entities() *registry.EntityRegistry {
	if e.Entities == nil {
		return nil
	}
	return e.Entities()
}

// ValidateEntityIDs is entity_registry.async_validate_entity_ids: registry
// ids become entity ids.
func ValidateEntityIDs(reg *registry.EntityRegistry, ids *pyval.List) (*pyval.List, error) {
	out := pyval.NewList()
	for _, x := range ids.Items {
		id := x.(string)
		if !core.ValidEntityID(id) {
			var ent string
			if reg != nil {
				if entry := reg.Get(id); entry != nil {
					ent = entry.EntityID
				}
			}
			if ent == "" {
				return nil, schema.Errorf("Unknown entity registry entry " + id)
			}
			id = ent
		}
		out.Items = append(out.Items, id)
	}
	return out, nil
}

// moveOptionsToTopLevel is move_options_fields_to_top_level with
// CONDITION_BASE_SCHEMA.
func moveOptionsToTopLevel(config *pyval.Dict) *pyval.Dict {
	options, ok := config.GetStr("options")
	od, isDict := options.(*pyval.Dict)
	if !ok || !isDict {
		return config
	}
	rest := config.Copy()
	rest.Delete("options")
	v, err := baseSchema(rest)
	if err != nil {
		return config
	}
	out := v.(*pyval.Dict)
	for i := range od.Len() {
		k, x := od.At(i)
		_ = out.Set(k, x)
	}
	return out
}

// FromConfig is async_from_config on a validated config.
func (e *Env) FromConfig(config *pyval.Dict) (Checker, error) {
	c, err := e.fromConfig(config)
	if err != nil {
		return nil, err
	}
	return traced{c}, nil
}

func (e *Env) fromConfig(config *pyval.Dict) (Checker, error) {
	if en, ok := config.GetStr("enabled"); ok {
		if t, isTpl := en.(*cv.Template); isTpl {
			out, err := t.RenderLimited(nil)
			if err != nil {
				return nil, &core.HomeAssistantError{Msg: "Error rendering condition enabled template: " + err.Error()}
			}
			en = out
		}
		if !pyval.Truthy(en) {
			return CheckerFunc(disabled), nil
		}
	}
	key, _ := config.GetStr("condition")
	k, _ := key.(string)
	if cp := e.lookupExtra(k); cp != nil {
		return cp.From(e, config)
	}
	p, err := lookup(k)
	if err != nil {
		return nil, err
	}
	if p != nil {
		options, _ := config.GetStr("options")
		od, _ := options.(*pyval.Dict)
		if p.makeTarget != nil {
			target, _ := config.GetStr("target")
			td, _ := target.(*pyval.Dict)
			if td == nil {
				td = pyval.NewDict()
			}
			if od == nil {
				od = pyval.NewDict()
			}
			return p.makeTarget(e, od, td)
		}
		return p.make(e, od), nil
	}
	switch k {
	case "and", "or", "not":
		children, _ := config.GetStr("conditions")
		var checks []Checker
		if l, ok := children.(*pyval.List); ok {
			for _, c := range l.Items {
				ch, err := e.FromConfig(c.(*pyval.Dict))
				if err != nil {
					for _, built := range checks {
						Unload(built)
					}
					return nil, err
				}
				checks = append(checks, ch)
			}
		}
		return compound(k, checks), nil
	case "numeric_state":
		return e.numericStateFromConfig(config), nil
	case "state":
		return e.stateFromConfig(config), nil
	case "template":
		t, _ := config.GetStr("value_template")
		tpl := t.(*cv.Template)
		return CheckerFunc(func(ctx context.Context, vars map[string]any) (Result, error) {
			ok, err := templateTraced(ctx, tpl, vars)
			return boolResult(ok), err
		}), nil
	case "time":
		before, _ := config.GetStr("before")
		after, _ := config.GetStr("after")
		weekday, hasWeekday := config.GetStr("weekday")
		if !hasWeekday {
			weekday = nil
		}
		return CheckerFunc(func(ctx context.Context, _ map[string]any) (Result, error) {
			ok, err := e.Time(ctx, before, after, weekday)
			return boolResult(ok), err
		}), nil
	case "trigger":
		ids, _ := config.GetStr("id")
		return CheckerFunc(func(_ context.Context, vars map[string]any) (Result, error) {
			trig, ok := vars["trigger"].(*pyval.Dict)
			if !ok {
				return False, nil
			}
			id, _ := trig.GetStr("id")
			in, _ := pyval.Contains(ids, id)
			return boolResult(in), nil
		}), nil
	}
	return nil, &core.HomeAssistantError{Msg: `Invalid condition "` + k + `" specified`}
}

// Unloader is a checker holding resources until unloaded (async_unload).
type Unloader interface{ Unload() }

// Unload is ConditionChecker.async_unload: it releases what c holds.
func Unload(c Checker) {
	if u, ok := c.(Unloader); ok {
		u.Unload()
	}
}

// Unload implements Unloader.
func (t traced) Unload() { Unload(t.c) }

// group is a checker of child checkers, unloaded with it.
type group struct {
	CheckerFunc
	children []Checker
}

// Unload implements Unloader.
func (g *group) Unload() {
	for _, c := range g.children {
		Unload(c)
	}
}

// compound is the and/or/not condition checkers.
func compound(typ string, checks []Checker) Checker {
	return &group{children: checks, CheckerFunc: func(ctx context.Context, vars map[string]any) (Result, error) {
		var errs []Error
		for i, c := range checks {
			r, err := c.Check(trace.WithPath(ctx, "conditions", strconv.Itoa(i)), vars)
			if err != nil {
				ce, ok := err.(Error)
				if !ok {
					return False, err
				}
				errs = append(errs, &Index{Type: typ, Index: i, Total: len(checks), Err: ce})
				continue
			}
			switch {
			case typ == "and" && r == False:
				return False, nil
			case typ == "or" && r == True:
				return True, nil
			case typ == "not" && r == True:
				return False, nil
			}
		}
		if errs != nil {
			return False, &Container{Type: typ, Errors: errs}
		}
		return boolResult(typ != "or"), nil
	}}
}

// ConditionsChecker is the ConditionsChecker of automations: the AND of a
// list of conditions that logs condition errors instead of raising them.
type ConditionsChecker struct {
	checks []Checker
	// Log gets the warnings (on the checker's logger).
	log  func(msg string)
	name string
}

// ConditionsFromConfig is async_conditions_from_config: the checkers of
// validated configs; log gets the warnings.
func (e *Env) ConditionsFromConfig(configs *pyval.List, log func(msg string), name string) (*ConditionsChecker, error) {
	c := &ConditionsChecker{log: log, name: name}
	for _, x := range configs.Items {
		ch, err := e.FromConfig(x.(*pyval.Dict))
		if err != nil {
			c.Unload()
			return nil, err
		}
		c.checks = append(c.checks, ch)
	}
	return c, nil
}

// Unload is async_unload of the conditions.
func (c *ConditionsChecker) Unload() {
	for _, ch := range c.checks {
		Unload(ch)
	}
}

// Check is async_check: false at the first false condition; condition
// errors are logged and make it false. Other errors are returned.
func (c *ConditionsChecker) Check(ctx context.Context, vars map[string]any) (bool, error) {
	var errs []Error
	for i, ch := range c.checks {
		r, err := ch.Check(trace.WithPath(ctx, "condition", strconv.Itoa(i)), vars)
		if err != nil {
			ce, ok := err.(Error)
			if !ok {
				return false, err
			}
			errs = append(errs, &Index{Type: "condition", Index: i, Total: len(c.checks), Err: ce})
			continue
		}
		if r == False {
			return false, nil
		}
	}
	if errs != nil {
		c.log("Error evaluating condition in '" + c.name + "':\n" + (&Container{Type: "condition", Errors: errs}).Error())
		return false, nil
	}
	return true, nil
}
