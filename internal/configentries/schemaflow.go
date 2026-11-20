package configentries

import (
	"errors"

	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/selector"
)

// SchemaFlowError is a validation error of a schema flow step; the form
// is shown again with it as the base error.
type SchemaFlowError struct{ Msg string }

func (e *SchemaFlowError) Error() string { return e.Msg }

// SchemaStep is a step of a schema flow (helpers/schema_config_entry_flow):
// a menu (SchemaFlowMenuStep) when Menu is set, else a form
// (SchemaFlowFormStep).
//
// shortcut: no suggested_values or description_placeholders callbacks;
// no ported flow sets them (suggested values are the options).
type SchemaStep struct {
	Menu     []string
	MenuSort bool
	// Schema returns the form's schema; nil is a step without a form.
	Schema func(c *SchemaCommon) *form.Schema
	// Validate is validate_user_input: it returns the input to keep, or
	// a *SchemaFlowError.
	Validate func(c *SchemaCommon, input *pyval.Dict) (*pyval.Dict, error)
	// Next is a callable next_step: the next step id from the options,
	// "" to finish. NextStep is a fixed one ("" finishes: the last step).
	Next     func(options *pyval.Dict) string
	NextStep string
	Preview  string
}

// SchemaFlow is SchemaConfigFlowHandler: an integration's config and
// options flows from step tables, the options being the union of the
// steps' input.
type SchemaFlow struct {
	// Class names the config flow handler (UnknownStep messages).
	Class string
	// Version is VERSION (1 when 0); MINOR_VERSION is 1.
	Version int
	Config  map[string]*SchemaStep
	Options map[string]*SchemaStep
	// OptionsReload is options_flow_reloads.
	OptionsReload bool
	// Title is async_config_entry_title.
	Title func(options *pyval.Dict) string
	// ConfigFinished and OptionsFinished are async_config_flow_finished
	// and async_options_flow_finished.
	ConfigFinished, OptionsFinished func(options *pyval.Dict)
	// SetupPreview is async_setup_preview; it must be idempotent.
	SetupPreview func()
}

// Flow is the integration's Flow.
func (s *SchemaFlow) Flow() *Flow {
	fl := &Flow{Version: max(s.Version, 1), MinorVersion: 1, New: func(cf *ConfigFlow) flow.Handler {
		c := &SchemaCommon{steps: s.Config, Options: pyval.NewDict(), Config: cf, f: cf.Flow}
		c.create = func(options *pyval.Dict) (*flow.Result, error) {
			if s.ConfigFinished != nil {
				s.ConfigFinished(options)
			}
			return cf.CreateEntry(ConfigEntryOpts{Title: s.Title(options), Data: pyval.NewDict(), Options: options})
		}
		return &schemaHandler{c: c, class: s.Class, preview: s.SetupPreview}
	}}
	if s.Options != nil {
		fl.Options = func(of *OptionsFlow) flow.Handler {
			of.AutomaticReload = s.OptionsReload
			e, _ := of.Entry()
			// Options are replaced key by key, never mutated in place,
			// so a shallow copy is HA's deepcopy.
			c := &SchemaCommon{steps: s.Options, Options: e.Options(), OptionsFlow: of, f: of.Flow}
			c.create = func(options *pyval.Dict) (*flow.Result, error) {
				if s.OptionsFinished != nil {
					s.OptionsFinished(options)
				}
				return of.CreateEntry(flow.EntryOpts{Data: options}), nil
			}
			class := "SchemaOptionsFlowHandler"
			if s.OptionsReload {
				class = "SchemaOptionsFlowHandlerWithReload"
			}
			return &schemaHandler{c: c, class: class, preview: s.SetupPreview}
		}
	}
	return fl
}

// SchemaCommon is SchemaCommonFlowHandler: the flow's options so far.
type SchemaCommon struct {
	steps map[string]*SchemaStep
	// Options are the options so far: the entry's for an options flow.
	Options *pyval.Dict
	// Config or OptionsFlow is the parent handler.
	Config      *ConfigFlow
	OptionsFlow *OptionsFlow
	f           *flow.Flow
	create      func(options *pyval.Dict) (*flow.Result, error)
}

type schemaHandler struct {
	c       *SchemaCommon
	class   string
	preview func()
}

func (h *schemaHandler) ClassName() string { return h.class }

func (h *schemaHandler) SetupPreview() {
	if h.preview != nil {
		h.preview()
	}
}

func (h *schemaHandler) Step(id string) flow.StepFunc {
	st := h.c.steps[id]
	if st == nil {
		return nil
	}
	return func(input *pyval.Dict) (*flow.Result, error) {
		if st.Menu != nil {
			return h.c.showMenu(id, st), nil
		}
		return h.c.formStep(id, st, input)
	}
}

func (c *SchemaCommon) schema(st *SchemaStep) *form.Schema {
	if st.Schema == nil {
		return nil
	}
	return st.Schema(c)
}

// formStep is _async_form_step.
func (c *SchemaCommon) formStep(id string, st *SchemaStep, input *pyval.Dict) (*flow.Result, error) {
	if input != nil && st.Validate != nil {
		v, err := st.Validate(c, input)
		if sfe, ok := errors.AsType[*SchemaFlowError](err); ok {
			return c.showStep(id, sfe, input)
		}
		if err != nil {
			return nil, err
		}
		input = v
	}
	if input != nil {
		updateOptions(c.Options, input, c.schema(st))
	}
	if input != nil || st.Schema == nil {
		return c.nextOrCreate(st)
	}
	return c.showStep(id, nil, nil)
}

// updateOptions is _update_and_remove_omitted_optional_keys.
func updateOptions(values, input *pyval.Dict, s *form.Schema) {
	for i := range input.Len() {
		k, v := input.At(i)
		_ = values.Set(k, v)
	}
	if s == nil {
		return
	}
	for _, f := range s.Fields {
		if !f.Key.IsOptional() || f.Value.ReadOnly() {
			continue
		}
		if _, ok := input.GetStr(f.Key.Name); !ok {
			values.Delete(f.Key.Name)
		}
	}
}

// nextOrCreate is _show_next_step_or_create_entry.
func (c *SchemaCommon) nextOrCreate(st *SchemaStep) (*flow.Result, error) {
	next := st.NextStep
	if st.Next != nil {
		next = st.Next(c.Options)
	}
	if next == "" {
		return c.create(c.Options)
	}
	return c.showStep(next, nil, nil)
}

func (c *SchemaCommon) showMenu(id string, st *SchemaStep) *flow.Result {
	return c.f.ShowMenu(flow.MenuOpts{StepID: id, Options: st.Menu, Sort: st.MenuSort})
}

// showStep is _show_next_step.
func (c *SchemaCommon) showStep(id string, sfe *SchemaFlowError, input *pyval.Dict) (*flow.Result, error) {
	st := c.steps[id]
	if st == nil {
		// HA's KeyError on an unknown next step.
		return nil, errors.New("KeyError: " + pyval.Repr(id))
	}
	if st.Menu != nil {
		return c.showMenu(id, st), nil
	}
	s := c.schema(st)
	if s == nil {
		return c.nextOrCreate(st)
	}
	suggested := c.Options
	if input != nil && input.Len() > 0 {
		suggested = suggested.Copy()
		updateOptions(suggested, input, s)
	}
	if len(s.Fields) > 0 {
		s = s.WithSuggested(suggested)
	}
	o := flow.FormOpts{StepID: id, Schema: s}
	if sfe != nil {
		o.Errors = pyval.DictOf("base", sfe.Msg)
	}
	if st.Next == nil {
		last := st.NextStep == ""
		o.LastStep = &last
	}
	if st.Preview != "" {
		o.Preview = &st.Preview
	}
	if c.Config != nil {
		return c.Config.ShowForm(o), nil
	}
	return c.f.ShowForm(o), nil
}

// EntitySelectorWithoutOwnEntities is entity_selector_without_own_entities:
// an entity selector with config that excludes the entities of the
// options flow's entry.
func EntitySelectorWithoutOwnEntities(of *OptionsFlow, config *pyval.Dict) form.Value {
	e, _ := of.Entry()
	ids := pyval.NewList()
	if e != nil {
		for _, ent := range of.m.env.Registries.Entities.ForConfigEntry(e.EntryID) {
			ids.Items = append(ids.Items, ent.EntityID)
		}
	}
	c := config.Copy()
	_ = c.Set("exclude_entities", ids)
	return form.Selector(selector.Must("entity", c))
}
