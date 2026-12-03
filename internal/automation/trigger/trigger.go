// Package trigger is helpers/trigger: validating trigger configs
// (async_validate_trigger_config) and attaching them to an action
// (async_initialize_triggers), with the classic homeassistant platforms
// (homeassistant, event, state, numeric_state, time, time_pattern) and the
// template platform.
//
// Configs are the pyval values cv.TRIGGER_SCHEMA validated.
package trigger

import (
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Env is what triggers of one instance share.
type Env struct {
	Hass *core.Hass
	// Cond evaluates numeric_state thresholds and resolves entity
	// registry ids.
	Cond *condition.Env
	// CV returns the validators templates compile with.
	CV func() *cv.V
	// OnEventListen is called when an event trigger attaches to a specific
	// event type and returns an optional cleanup callback run on detach.
	OnEventListen func(eventType string) func()

	mu      sync.Mutex
	schemas map[*cv.V]*schemas
	extra   map[string]*platform
}

// Action is the trigger action: vars are the run variables
// ({"trigger": ...}), ctx the context of what fired it (nil for none).
// It runs on the goroutine that noticed the change and must not block.
type Action func(vars *pyval.Dict, ctx *core.Context)

// LogFunc is log_cb.
type LogFunc func(level slog.Level, msg string)

// Info is TriggerInfo.
type Info struct {
	Domain, Name string
	// Variables are the variables templates render with (nil for none).
	Variables map[string]any
	// Data is trigger_data: id, idx and alias.
	Data *pyval.Dict
	// PlatformType overrides the trigger payload's "platform" key when
	// non-empty (device triggers delegating to state/numeric_state/zone).
	PlatformType string
}

func (i *Info) platformType(def string) string {
	if i != nil && i.PlatformType != "" {
		return i.PlatformType
	}
	return def
}

// payload is {"trigger": {**trigger_data, kv...}}.
func (i *Info) payload(kv ...any) *pyval.Dict {
	t := i.Data.Copy()
	for j := 0; j < len(kv); j += 2 {
		_ = t.Set(kv[j], kv[j+1])
	}
	return pyval.DictOf("trigger", t)
}

func (i *Info) variables() map[string]any {
	if i.Variables == nil {
		return map[string]any{}
	}
	return i.Variables
}

// platform is a trigger platform module, or a Trigger class (newStyle).
type platform struct {
	newStyle bool
	validate func(e *Env, s *schemas, config *pyval.Dict) (*pyval.Dict, error)
	attach   func(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error)
}

// platformAliases is _PLATFORM_ALIASES.
var platformAliases = map[string]string{
	"device": "device_automation", "event": "homeassistant", "numeric_state": "homeassistant",
	"state": "homeassistant", "time_pattern": "homeassistant", "time": "homeassistant",
}

// lookup is _async_get_trigger_platform plus _async_is_legacy_trigger.
func (e *Env) lookup(key string) (*platform, error) {
	parts := strings.Split(key, ".")
	domain := parts[0]
	if len(parts) == 1 {
		if alias, ok := platformAliases[domain]; ok {
			domain = alias
		}
	}
	if !metadata.Integration(domain) {
		return nil, schema.Errorf("Invalid trigger '" + key + "' specified")
	}
	if !metadata.HasTriggers(domain) {
		return nil, schema.Errorf("Integration '" + domain + "' does not provide trigger support")
	}
	if domain == "homeassistant" && !strings.Contains(key, ".") {
		return homeassistantPlatforms[parts[0]], nil
	}
	if domain == "template" {
		if !strings.Contains(key, ".") {
			return templatePlatform, nil
		}
		return nil, schema.Errorf("Invalid trigger '" + key + "' specified")
	}
	if cls, ok := classes[domain]; ok {
		c, known := cls[relativeKey(domain, key)]
		if !known {
			return nil, schema.Errorf("Invalid trigger '" + key + "' specified")
		}
		if c == nil {
			// shortcut: the entity trigger platforms of integrations hago
			// lacks (media_player, todo, air_quality, ...).
			return nil, &core.HomeAssistantError{Msg: "hago does not support the " + key + " trigger yet"}
		}
		return c.platform(), nil
	}
	if p, ok := legacyPlatforms[domain]; ok {
		return p, nil
	}
	e.mu.Lock()
	p, ok := e.extra[key]
	if !ok {
		p, ok = e.extra[domain]
	}
	e.mu.Unlock()
	if ok {
		return p, nil
	}
	// shortcut: conversation (no such integration yet) and
	// other integrations hago lacks.
	return nil, &core.HomeAssistantError{Msg: "hago does not support " + domain + " triggers yet"}
}

// relativeKey is get_relative_description_key.
func relativeKey(domain, key string) string {
	p, sub, ok := strings.Cut(key, ".")
	if p != domain {
		return "_" + key
	}
	if !ok {
		return "_"
	}
	return sub
}

func (e *Env) v() *cv.V {
	if e.CV == nil {
		return nil
	}
	return e.CV()
}

// ValidateList is async_validate_trigger_config.
func (e *Env) ValidateList(triggers *pyval.List) (*pyval.List, error) {
	out := pyval.NewList()
	for i, t := range triggers.Items {
		v, err := e.Validate(t)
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

// Validate is _async_validate_trigger.
func (e *Env) Validate(x any) (*pyval.Dict, error) {
	config, _ := x.(*pyval.Dict)
	key, _ := config.GetStr("platform")
	k, _ := key.(string)
	p, err := e.lookup(k)
	if err != nil {
		return nil, err
	}
	v := e.v()
	if v == nil {
		return nil, &core.HomeAssistantError{Msg: "triggers cannot be validated without template validators"}
	}
	s := e.schemasFor(v)
	if !p.newStyle {
		orig := config
		config = s.moveOptionsToTopLevel(config)
		out, err := p.validate(e, s, config)
		if err != nil && config != orig {
			prependOptionsPath(err, orig)
		}
		return out, err
	}
	return p.validate(e, s, config)
}

func prependOptionsPath(err error, orig *pyval.Dict) {
	var iv *schema.Invalid
	if !errors.As(err, &iv) {
		return
	}
	opts, _ := orig.GetStr("options")
	od, _ := opts.(*pyval.Dict)
	for _, sub := range iv.Leaves() {
		if len(sub.Path) > 0 {
			k, isStr := sub.Path[0].(string)
			inOpts := false
			if isStr && od != nil {
				_, inOpts = od.GetStr(k)
			}
			inOrig := false
			if isStr {
				_, inOrig = orig.GetStr(k)
			}
			if inOpts || !inOrig {
				sub.Path = append([]any{"options"}, sub.Path...)
			}
		}
	}
}

// AttachConfig validates config and attaches it to action using info.
func (e *Env) AttachConfig(config *pyval.Dict, action Action, info *Info) (func(), error) {
	v, err := e.Validate(config)
	if err != nil {
		return nil, err
	}
	key, _ := v.GetStr("platform")
	p, err := e.lookup(key.(string))
	if err != nil {
		return nil, err
	}
	return p.attach(e, v, action, info)
}

// Initialize is async_initialize_triggers: nil when no trigger attached.
func (e *Env) Initialize(configs *pyval.List, action Action, domain, name string, log LogFunc, variables map[string]any) (func(), error) {
	var removes []func()
	for idx, c := range configs.Items {
		conf := c.(*pyval.Dict)
		if en, ok := conf.GetStr("enabled"); ok {
			if t, isTpl := en.(*cv.Template); isTpl {
				out, err := t.RenderLimited(variables)
				if err != nil {
					log(slog.LevelError, "Error rendering enabled template: "+err.Error())
					continue
				}
				en = out
			}
			if !pyval.Truthy(en) {
				continue
			}
		}
		key, _ := conf.GetStr("platform")
		p, err := e.lookup(key.(string))
		if err != nil {
			return nil, err
		}
		id, ok := conf.GetStr("id")
		if !ok {
			id = strconv.Itoa(idx)
		}
		alias, _ := conf.GetStr("alias")
		info := &Info{Domain: domain, Name: name, Variables: variables,
			Data: pyval.DictOf("id", id, "idx", strconv.Itoa(idx), "alias", alias)}
		remove, err := p.attach(e, conf, e.withVariables(conf, action), info)
		switch {
		case err == nil:
			removes = append(removes, remove)
		case isHomeAssistantError(err):
			log(slog.LevelError, "Got error '"+err.Error()+"' when setting up triggers for")
		default:
			// shortcut: HA logs the traceback too.
			log(slog.LevelError, "Error setting up trigger")
		}
	}
	if len(removes) == 0 {
		return nil, nil
	}
	log(slog.LevelInfo, "Initialized trigger")
	return func() {
		for _, r := range removes {
			r()
		}
	}, nil
}

func isHomeAssistantError(err error) bool {
	switch err.(type) {
	case *core.HomeAssistantError, *core.InvalidDeviceAutomationConfig, *core.ServiceNotFound, *core.Unauthorized, *template.Error:
		return true
	}
	return false
}

// withVariables is _trigger_action_wrapper.
func (e *Env) withVariables(conf *pyval.Dict, action Action) Action {
	v, ok := conf.GetStr("variables")
	sv, isVars := v.(*cv.ScriptVariables)
	if !ok || !isVars {
		return action
	}
	return func(vars *pyval.Dict, ctx *core.Context) {
		out, err := sv.Render(vars, false)
		if err != nil {
			// shortcut: HA's callback raises and the dispatcher logs the
			// traceback; the action does not run either way.
			e.Hass.Log.Error("Error rendering trigger variables: "+err.Error(), "logger", "homeassistant.helpers.event")
			return
		}
		action(out, ctx)
	}
}

func stateOf(d *pyval.Dict, key string) *core.State {
	v, _ := d.GetStr(key)
	st, _ := v.(*core.State)
	return st
}

// stateValue is a State, nil for none (the payload's from_state/to_state).
func stateValue(st *core.State) any {
	if st == nil {
		return nil
	}
	return st
}
