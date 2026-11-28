// Package inputtext is the input_text helper: texts the user sets, kept
// in the input_text storage collection.
package inputtext

import (
	"context"
	"fmt"
	"log/slog"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/components/text"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the component's domain.
const Domain = "input_text"

// storageFields is STORAGE_FIELDS.
var storageFields = []schema.Field{
	schema.F(schema.Required("name"), schema.All(schema.Str, schema.NonEmpty)),
	schema.F(schema.Default("min", int64(0)), schema.All(schema.CoerceInt,
		schema.Range(schema.RangeOpts{Min: int64(0), Max: int64(text.MaxLengthState)}))),
	schema.F(schema.Default("max", int64(100)), schema.All(schema.CoerceInt,
		schema.Range(schema.RangeOpts{Min: int64(1), Max: int64(text.MaxLengthState)}))),
	schema.F(schema.Default("initial", ""), schema.String),
	schema.F(schema.Optional("icon"), schema.Icon),
	schema.F(schema.Optional("unit_of_measurement"), schema.String),
	schema.F(schema.Optional("pattern"), schema.String),
	schema.F(schema.Default("mode", text.ModeText), schema.In(text.ModeText, text.ModePassword)),
}

func integer(d *pyval.Dict, k string) int64 {
	v, _ := d.GetStr(k)
	i, _ := v.(int64)
	return i
}

func optStr(d *pyval.Dict, k string) *string {
	if v, ok := d.GetStr(k); ok && v != nil {
		s := pyval.Str(v)
		return &s
	}
	return nil
}

// validate is _cv_input_text.
func validate(v any) (any, error) {
	cfg := v.(*pyval.Dict)
	minimum, maximum := integer(cfg, "min"), integer(cfg, "max")
	if minimum > maximum {
		return nil, schema.Errorf(fmt.Sprintf("Max len (%d) is not greater than min len (%d)", minimum, maximum))
	}
	if s := optStr(cfg, "initial"); s != nil {
		if n := int64(utf8.RuneCountInString(*s)); n < minimum || n > maximum {
			return nil, schema.Errorf(fmt.Sprintf("Initial value %s length not in range %d-%d", *s, minimum, maximum))
		}
	}
	return cfg, nil
}

// yamlItem is the value schema of CONFIG_SCHEMA.
var yamlItem = schema.All(func(v any) (any, error) { // lambda value: value or {}
	if !pyval.Truthy(v) {
		return pyval.NewDict(), nil
	}
	return v, nil
}, schema.NewDict(schema.PreventExtra, collection.YAMLFields(storageFields)...).Validate, validate)

// InputText is an input_text entity.
type InputText struct {
	text.Entity
	entity.Restore
	editable bool
}

func newInputText(config *pyval.Dict, editable bool) collection.Entity {
	e := &InputText{editable: editable}
	e.AttrNativeValue = entity.Set(optStr(config, "initial"))
	e.applyConfig(config)
	return e
}

// applyConfig is _update_config_attributes.
func (e *InputText) applyConfig(config *pyval.Dict) {
	collection.HelperAttrs(&e.Base, config, e.editable)
	mode, _ := config.GetStr("mode")
	e.AttrMode = entity.Set(pyval.Str(mode))
	e.AttrNativeMin = entity.Set(integer(config, "min"))
	e.AttrNativeMax = entity.Set(integer(config, "max"))
	e.AttrPattern = entity.Set(optStr(config, "pattern"))
	e.Attr.UnitOfMeasurement = entity.Set(optStr(config, "unit_of_measurement"))
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *InputText) UnrecordedAttributes() []string {
	return append(e.Entity.UnrecordedAttributes(), "editable")
}

// isValid is _is_valid. Call it with the attribute lock held.
func (e *InputText) isValid(value string) bool {
	if n := int64(utf8.RuneCountInString(value)); n < e.NativeMin() || n > e.NativeMax() {
		return false
	}
	pat := e.Pattern()
	if pat == nil {
		return true
	}
	re, err := pyre.Compile(*pat, 0)
	return err == nil && re.MatchString(value)
}

func (e *InputText) warn(msg string) {
	if h := e.Hass(); h != nil {
		h.Log.Warn(msg, "logger", "homeassistant.components."+Domain)
	}
}

// validInitial is _valid_initial. Call it with the attribute lock held.
func (e *InputText) validInitial(initial *string) *string {
	if initial == nil || e.isValid(*initial) {
		return initial
	}
	e.warn("Ignoring invalid initial value of " + e.EntityID() + ": " + *initial)
	return nil
}

// AddedToHass uses the initial value when valid, else restores the last
// valid value.
func (e *InputText) AddedToHass(ctx context.Context) error {
	last := e.LastState()
	e.Mutate(func() {
		v, _ := e.AttrNativeValue.Get()
		v = e.validInitial(v)
		if v == nil && last != nil && e.isValid(last.State) {
			s := last.State
			v = &s
		}
		e.AttrNativeValue = entity.Set(v)
	})
	return e.Entity.AddedToHass(ctx)
}

// SetValue implements text.ValueSetter: an invalid value is logged and
// ignored.
func (e *InputText) SetValue(_ context.Context, value string) error {
	var msg string
	e.Mutate(func() {
		lo, hi := e.NativeMin(), e.NativeMax()
		if n := int64(utf8.RuneCountInString(value)); n < lo || n > hi {
			msg = fmt.Sprintf("Invalid value: %s (length range %d - %d)", value, lo, hi)
		} else if pat := e.Pattern(); pat != nil {
			if re, err := pyre.Compile(*pat, 0); err != nil || !re.MatchString(value) {
				msg = fmt.Sprintf("Invalid value: %s (does not match pattern %s)", value, *pat)
			}
		}
	})
	if msg != "" {
		e.warn(msg)
		return nil
	}
	entity.Apply(e, func() { e.AttrNativeValue = entity.Set(&value) })
	return nil
}

// UpdateConfig implements collection.Entity.
func (e *InputText) UpdateConfig(config *pyval.Dict) {
	entity.Apply(e, func() {
		e.applyConfig(config)
		if v, _ := e.AttrNativeValue.Get(); v != nil && !e.isValid(*v) {
			e.AttrNativeValue = entity.Set(e.validInitial(optStr(config, "initial")))
		}
	})
}

// Check is CONFIG_SCHEMA for check_config.
func Check(c *config.Config, _ *slog.Logger) (any, error) {
	return collection.ConfigSchema(Domain, yamlItem)(c.Data)
}

// Setup sets up the component (async_setup).
func Setup(env collection.Env) (*collection.Collection, error) {
	hooks := collection.SchemaHooks(schema.All(schema.NewDict(schema.PreventExtra, storageFields...).Validate, validate))
	comp, coll, err := collection.SetupHelper(env, collection.Helper{Domain: Domain, Minor: 1, Hooks: hooks, Fields: storageFields,
		Item: yamlItem, Create: newInputText})
	if comp == nil {
		return nil, err
	}
	comp.RegisterEntityService(text.ServiceSetValue, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(text.AttrValue), schema.String)},
		Func: func(ctx context.Context, en entity.Entity, call *core.ServiceCall) (any, error) {
			e, ok := en.(*InputText)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			v, _ := call.Data.GetStr(text.AttrValue)
			s, _ := v.(string)
			return nil, e.SetValue(ctx, s)
		},
	})
	return coll, nil
}
