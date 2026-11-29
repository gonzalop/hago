// Package inputselect is the input_select helper: a choice among options
// the user sets, kept in the input_select storage collection.
package inputselect

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/collection"
	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the component's domain.
const Domain = "input_select"

// unique is _unique: duplicate (or unhashable) options raise a
// HomeAssistantError, not a validation error.
func unique(v any) (any, error) {
	l, _ := v.(*pyval.List)
	if l == nil {
		return v, nil
	}
	for i, x := range l.Items {
		switch x.(type) {
		case *pyval.List, *pyval.Dict:
			return nil, dupError()
		}
		for _, y := range l.Items[:i] {
			if pyval.Equal(x, y) {
				return nil, dupError()
			}
		}
	}
	return v, nil
}

func dupError() error {
	return &schema.Raise{Err: &core.HomeAssistantError{Msg: "Duplicate options are not allowed"}}
}

// storageFields is STORAGE_FIELDS.
var storageFields = []schema.Field{
	schema.F(schema.Required("name"), schema.All(schema.Str, schema.NonEmpty)),
	schema.F(schema.Required("options"), schema.All(schema.EnsureList, schema.NonEmpty, unique, schema.ListOf(schema.String))),
	schema.F(schema.Optional("initial"), schema.String),
	schema.F(schema.Optional("icon"), schema.Icon),
}

func options(cfg *pyval.Dict) []string {
	v, _ := cfg.GetStr("options")
	l, _ := v.(*pyval.List)
	out := []string{}
	if l != nil {
		for _, x := range l.Items {
			out = append(out, pyval.Str(x))
		}
	}
	return out
}

// removeDuplicates is _remove_duplicates.
func removeDuplicates(opts []string) []string {
	out := []string{}
	for _, o := range opts {
		if !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	return out
}

func strList(opts []string) *pyval.List {
	l := pyval.NewList()
	for _, o := range opts {
		l.Items = append(l.Items, o)
	}
	return l
}

// validate is _cv_input_select.
func validate(v any) (any, error) {
	cfg := v.(*pyval.Dict)
	opts := options(cfg)
	if initial, ok := cfg.GetStr("initial"); ok && initial != nil && !slices.Contains(opts, pyval.Str(initial)) {
		return nil, schema.Errorf("initial state " + pyval.Str(initial) + " is not part of the options: " + strings.Join(opts, ","))
	}
	_ = cfg.Set("options", strList(removeDuplicates(opts)))
	return cfg, nil
}

// yamlItem is the value schema of CONFIG_SCHEMA: duplicate options are
// dropped with a warning.
func yamlItem(log *slog.Logger) schema.Validator {
	return schema.All(schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("name"), schema.String),
		schema.F(schema.Required("options"), schema.All(schema.EnsureList, schema.NonEmpty, schema.ListOf(schema.String))),
		schema.F(schema.Optional("initial"), schema.String),
		schema.F(schema.Optional("icon"), schema.Icon),
	).Validate, func(v any) (any, error) {
		cfg := v.(*pyval.Dict)
		if opts := options(cfg); len(removeDuplicates(opts)) != len(opts) {
			name := "<unnamed>"
			if n, _ := cfg.GetStr("name"); pyval.Truthy(n) {
				name = pyval.Str(n)
			}
			o, _ := cfg.GetStr("options")
			log.Warn("Input select '"+name+"' with options "+pyval.Repr(o)+" had duplicated options, the duplicates have been removed",
				"logger", "homeassistant.components."+Domain)
		}
		return validate(cfg)
	})
}

// Check is CONFIG_SCHEMA for check_config.
func Check(c *config.Config, log *slog.Logger) (any, error) {
	return collection.ConfigSchema(Domain, yamlItem(log))(c.Data)
}

// InputSelect is an input_select entity.
type InputSelect struct {
	selectcomp.Entity
	entity.Restore
	editable bool
}

func newInputSelect(config *pyval.Dict, editable bool) collection.Entity {
	e := &InputSelect{editable: editable}
	if initial, ok := config.GetStr("initial"); ok && initial != nil {
		s := pyval.Str(initial)
		e.AttrCurrentOption = &s
	}
	e.applyConfig(config)
	return e
}

func (e *InputSelect) applyConfig(config *pyval.Dict) {
	collection.HelperAttrs(&e.Base, config, e.editable)
	e.AttrOptions = options(config)
}

// UnrecordedAttributes implements entity.UnrecordedAttributes: unlike
// other selects, the options are recorded.
func (*InputSelect) UnrecordedAttributes() []string { return []string{"editable"} }

// AddedToHass restores the last option, or picks the first, unless the
// config sets an initial option.
func (e *InputSelect) AddedToHass(ctx context.Context) error {
	last := e.LastState()
	e.Mutate(func() {
		if e.AttrCurrentOption != nil {
			return
		}
		o := e.AttrOptions[0]
		if last != nil && slices.Contains(e.AttrOptions, last.State) {
			o = last.State
		}
		e.AttrCurrentOption = &o
	})
	return e.Entity.AddedToHass(ctx)
}

// svError is a ServiceValidationError; kv are the placeholders' keys and
// values, in HA's order.
func (e *InputSelect) svError(key string, kv ...string) error {
	ph, order := map[string]string{}, []string{}
	for i := 0; i < len(kv); i += 2 {
		ph[kv[i]] = kv[i+1]
		order = append(order, kv[i])
	}
	return &core.ServiceValidationError{TranslationDomain: Domain, TranslationKey: key, Placeholders: ph, Order: order}
}

// SelectOption implements selectcomp.OptionSelecter.
func (e *InputSelect) SelectOption(_ context.Context, option string) error {
	var opts []string
	e.Mutate(func() { opts = e.AttrOptions })
	if !slices.Contains(opts, option) {
		return e.svError("invalid_option", "entity_id", e.EntityID(), "option", option, "options", strings.Join(opts, ", "))
	}
	entity.Apply(e, func() { e.AttrCurrentOption = &option })
	return nil
}

// setOptions is async_set_options.
func (e *InputSelect) setOptions(opts []string) error {
	var dups []string
	for i, o := range opts {
		if slices.Contains(opts[:i], o) && !slices.Contains(dups, o) {
			dups = append(dups, o)
		}
	}
	if len(dups) > 0 {
		return e.svError("duplicate_options", "entity_id", e.EntityID(), "duplicates", strings.Join(dups, ", "))
	}
	var warn string
	entity.Apply(e, func() {
		e.AttrOptions = opts
		if cur := e.AttrCurrentOption; cur == nil || !slices.Contains(opts, *cur) {
			c := "None"
			if cur != nil {
				c = *cur
			}
			warn = "Current option: " + c + " no longer valid (possible options: " + strings.Join(opts, ", ") + ")"
			e.AttrCurrentOption = &opts[0]
		}
	})
	if warn != "" {
		if h := e.Hass(); h != nil {
			h.Log.Warn(warn, "logger", "homeassistant.components."+Domain+".entity")
		}
	}
	return nil
}

// UpdateConfig implements collection.Entity.
func (e *InputSelect) UpdateConfig(config *pyval.Dict) {
	entity.Apply(e, func() { e.applyConfig(config) })
}

// Setup sets up the component (async_setup).
func Setup(env collection.Env) (*collection.Collection, error) {
	hooks := collection.SchemaHooks(schema.All(schema.NewDict(schema.PreventExtra, storageFields...).Validate, validate))
	migrate := func(oldMajor, oldMinor int, oldData any) (any, error) {
		if oldMajor == 1 && oldMinor < 2 {
			if d, ok := oldData.(*pyval.Dict); ok {
				if itemsRaw, ok := d.GetStr("items"); ok {
					if items, ok := itemsRaw.(*pyval.List); ok {
						for _, it := range items.Items {
							item, ok := it.(*pyval.Dict)
							if !ok {
								continue
							}
							optsRaw, ok := item.GetStr("options")
							if !ok {
								continue
							}
							opts, ok := optsRaw.(*pyval.List)
							if !ok {
								continue
							}
							seen := map[string]bool{}
							dedup := make([]any, 0, len(opts.Items))
							for _, o := range opts.Items {
								s := pyval.Str(o)
								if !seen[s] {
									seen[s] = true
									dedup = append(dedup, o)
								}
							}
							_ = item.Set("options", pyval.NewList(dedup...))
						}
					}
				}
			}
		}
		return oldData, nil
	}
	comp, coll, err := collection.SetupHelper(env, collection.Helper{Domain: Domain, Minor: 2, Migrate: migrate, Hooks: hooks, Fields: storageFields,
		Item: yamlItem(env.Entities.Hass().Log), Create: newInputSelect})
	if comp == nil {
		return nil, err
	}
	call := func(f func(ctx context.Context, e *InputSelect, call *core.ServiceCall) error) entity.ServiceFunc {
		return func(ctx context.Context, en entity.Entity, c *core.ServiceCall) (any, error) {
			e, ok := en.(*InputSelect)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, f(ctx, e, c)
		}
	}
	cycleField := []schema.Field{schema.F(schema.Default(selectcomp.AttrCycle, true), schema.Bool)}
	cycle := func(c *core.ServiceCall) bool {
		v, _ := c.Data.GetStr(selectcomp.AttrCycle)
		return v == true
	}
	comp.RegisterEntityService(selectcomp.ServiceSelectFirst, entity.Service{
		Func: call(func(ctx context.Context, e *InputSelect, _ *core.ServiceCall) error { return selectcomp.First(ctx, e) }),
	})
	comp.RegisterEntityService(selectcomp.ServiceSelectLast, entity.Service{
		Func: call(func(ctx context.Context, e *InputSelect, _ *core.ServiceCall) error { return selectcomp.Last(ctx, e) }),
	})
	comp.RegisterEntityService(selectcomp.ServiceSelectNext, entity.Service{
		Fields: cycleField,
		Func: call(func(ctx context.Context, e *InputSelect, c *core.ServiceCall) error {
			return selectcomp.Next(ctx, e, cycle(c))
		}),
	})
	comp.RegisterEntityService(selectcomp.ServiceSelectOption, entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(selectcomp.AttrOption), schema.String)},
		Func: call(func(ctx context.Context, e *InputSelect, c *core.ServiceCall) error {
			v, _ := c.Data.GetStr(selectcomp.AttrOption)
			return e.SelectOption(ctx, pyval.Str(v))
		}),
	})
	comp.RegisterEntityService(selectcomp.ServiceSelectPrevious, entity.Service{
		Fields: cycleField,
		Func: call(func(ctx context.Context, e *InputSelect, c *core.ServiceCall) error {
			return selectcomp.Previous(ctx, e, cycle(c))
		}),
	})
	comp.RegisterEntityService("set_options", entity.Service{
		Fields: []schema.Field{schema.F(schema.Required(selectcomp.AttrOptions),
			schema.All(schema.EnsureList, schema.NonEmpty, schema.ListOf(schema.String)))},
		Func: call(func(_ context.Context, e *InputSelect, c *core.ServiceCall) error {
			v, _ := c.Data.GetStr(selectcomp.AttrOptions)
			return e.setOptions(options(pyval.DictOf("options", v)))
		}),
	})
	return coll, nil
}
