package trigger

import (
	"errors"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Runner is TriggerActionRunner: extra is the payload the trigger adds
// after platform and description, ctx the context of the change (nil for
// none).
type Runner func(extra *pyval.Dict, description string, ctx *core.Context)

// class is a Trigger class of an integration's trigger platform
// (async_get_triggers), the legacy "_" key of sun and zone among them.
type class struct {
	// topLevel are the option keys an old-style config has at the top
	// level (move_top_level_schema_fields_to_options); nil for none.
	topLevel []string
	// validate is async_validate_config over {"options", "target"}.
	validate func(e *Env, config *pyval.Dict) (*pyval.Dict, error)
	// attach is async_attach_runner; options is never nil.
	attach func(e *Env, options *pyval.Dict, run Runner, info *Info) (func(), error)
	// attachTarget is attach for a trigger with a target.
	attachTarget func(e *Env, options, target *pyval.Dict, run Runner, info *Info) (func(), error)
}

// classes are the ported trigger platforms with Trigger classes, by
// relative key: a nil class is one hago lacks.
var classes map[string]map[string]*class

func init() {
	classes = entityClasses()
	classes["homeassistant"] = homeassistantClasses()
	classes["sun"] = sunClasses()
	classes["zone"] = zoneClasses()
}

// completeFields are models._TRIGGER_SCHEMA's fields over
// TRIGGER_BASE_SCHEMA.
func completeFields() []schema.Field {
	return []schema.Field{
		f(opt("options"), func(v any) (any, error) { return v, nil }),
		f(opt("target"), schema.All(entity.TargetFields, cv.ExcludeRequiresTarget)),
	}
}

// platform wraps the class as a platform.
func (c *class) platform() *platform {
	return &platform{newStyle: true, validate: c.validateComplete, attach: c.attachAction}
}

// validateComplete is async_validate_complete_config.
func (c *class) validateComplete(e *Env, s *schemas, config *pyval.Dict) (*pyval.Dict, error) {
	var movedKeys map[string]bool
	if _, ok := config.GetStr("options"); !ok && c.topLevel != nil {
		config = config.Copy()
		options := pyval.NewDict()
		_ = config.Set("options", options)
		movedKeys = make(map[string]bool, len(c.topLevel))
		for _, k := range c.topLevel {
			if v, ok := config.GetStr(k); ok {
				_ = options.Set(k, v)
				config.Delete(k)
				movedKeys[k] = true
			}
		}
	}
	v, err := s.complete(config)
	if err != nil {
		stripOptionsPath(err, movedKeys)
		return nil, err
	}
	out := v.(*pyval.Dict)
	specific := pyval.NewDict()
	for _, k := range []string{"options", "target"} {
		if x, ok := out.GetStr(k); ok {
			_ = specific.Set(k, x)
			out.Delete(k)
		}
	}
	sd, err := c.validate(e, specific)
	if err != nil {
		stripOptionsPath(err, movedKeys)
		return nil, err
	}
	for _, k := range []string{"options", "target"} {
		if x, ok := sd.GetStr(k); ok {
			_ = out.Set(k, x)
		}
	}
	return out, nil
}

func stripOptionsPath(err error, movedKeys map[string]bool) {
	if len(movedKeys) == 0 {
		return
	}
	var iv *schema.Invalid
	if !errors.As(err, &iv) {
		return
	}
	for _, sub := range iv.Leaves() {
		if len(sub.Path) > 1 && sub.Path[0] == "options" {
			if k, ok := sub.Path[1].(string); ok && movedKeys[k] {
				sub.Path = sub.Path[1:]
			}
		}
	}
}

// attachAction is _async_attach_trigger_cls with Trigger.async_attach_action:
// the payload is {**trigger_data, platform, description, **extra}.
func (c *class) attachAction(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	key, _ := config.GetStr("platform")
	options, _ := config.GetStr("options")
	od, _ := options.(*pyval.Dict)
	if od == nil {
		od = pyval.NewDict()
	}
	run := func(extra *pyval.Dict, description string, ctx *core.Context) {
		kv := []any{"platform", info.platformType(pyval.Str(key)), "description", description}
		if extra != nil {
			for i := range extra.Len() {
				k, x := extra.At(i)
				kv = append(kv, k, x)
			}
		}
		action(info.payload(kv...), ctx)
	}
	if c.attachTarget != nil {
		target, _ := config.GetStr("target")
		td, _ := target.(*pyval.Dict)
		if td == nil {
			td = pyval.NewDict()
		}
		return c.attachTarget(e, od, td, run, info)
	}
	return c.attach(e, od, run, info)
}

// optionsSchema is probatio.Schema({Required(options[, default=dict]):
// options}) followed by post on the result's options.
func optionsSchema(withDefault bool, options schema.Validator) func(*Env, *pyval.Dict) (*pyval.Dict, error) {
	key := req("options")
	if withDefault {
		key = schema.RequiredDefault("options", pyval.NewDict())
	}
	s := schema.NewDict(schema.PreventExtra, f(key, options)).Validate
	return func(_ *Env, config *pyval.Dict) (*pyval.Dict, error) {
		v, err := s(config)
		if err != nil {
			return nil, err
		}
		return v.(*pyval.Dict), nil
	}
}

// Platform is a legacy trigger platform an integration provides (its
// trigger.py with TRIGGER_SCHEMA and async_attach_trigger).
type Platform struct {
	// NewStyle keeps options nested under "options" (Trigger subclass).
	NewStyle bool
	// Schema is TRIGGER_SCHEMA for the validators (built once per set);
	// Extend gives TRIGGER_BASE_SCHEMA.extend.
	Schema func(v *cv.V) schema.Validator
	// Validate overrides Schema when set (for platforms whose validation
	// needs the Env, like device_automation).
	Validate func(e *Env, config *pyval.Dict) (*pyval.Dict, error)
	// Attach is async_attach_trigger. The action already renders the
	// trigger's variables.
	Attach func(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error)
}

// Register adds an integration's trigger platform; call it before
// triggers are validated.
func (e *Env) Register(domain string, p *Platform) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.extra == nil {
		e.extra = map[string]*platform{}
	}
	e.extra[domain] = &platform{
		newStyle: p.NewStyle,
		validate: func(env *Env, s *schemas, config *pyval.Dict) (*pyval.Dict, error) {
			if p.Validate != nil {
				return p.Validate(env, config)
			}
			v, err := s.extraSchema(domain, p.Schema)(config)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		attach: p.Attach,
	}
}

// Extend is TRIGGER_BASE_SCHEMA.extend(fields).
func Extend(v *cv.V, fields ...schema.Field) schema.Validator { return extend(v, fields...) }

// Payload is {"trigger": {**trigger_data, kv...}}.
func (i *Info) Payload(kv ...any) *pyval.Dict { return i.payload(kv...) }

// VariablesMap returns the variables templates render with (never nil).
func (i *Info) VariablesMap() map[string]any { return i.variables() }
