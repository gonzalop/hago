package flow

import (
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
)

// ResultType is FlowResultType.
type ResultType string

// Result types.
const (
	Form             ResultType = "form"
	CreateEntry      ResultType = "create_entry"
	Abort            ResultType = "abort"
	ExternalStep     ResultType = "external"
	ExternalStepDone ResultType = "external_done"
	ShowProgress     ResultType = "progress"
	ShowProgressDone ResultType = "progress_done"
	Menu             ResultType = "menu"
)

// NotComplete reports a result that keeps the flow in progress
// (FLOW_NOT_COMPLETE_STEPS).
func (t ResultType) NotComplete() bool { return t != CreateEntry && t != Abort }

// stepIDOptional are STEP_ID_OPTIONAL_STEPS: the manager fills in the
// running step.
func (t ResultType) stepIDOptional() bool {
	return t == ExternalStep || t == Form || t == Menu || t == ShowProgress
}

// Result is a FlowResult. Which fields a type uses follows the
// FlowHandler helper that builds it.
type Result struct {
	Type    ResultType
	FlowID  string
	Handler any
	StepID  string

	// Schema is a form's or a menu's data_schema (nil: none).
	Schema       *form.Schema
	Errors       *pyval.Dict
	Placeholders *pyval.Dict // description_placeholders
	LastStep     *bool
	Preview      *string

	Data        *pyval.Dict
	Title       *string
	Description *string
	Context     *pyval.Dict

	Reason            string
	TranslationDomain *string

	URL            string
	ProgressAction string

	// MenuOptions are a menu's step ids (*pyval.List) or step ids to
	// labels (*pyval.Dict).
	MenuOptions any
	Sort        bool

	// Extra are a manager's keys (ConfigFlowResult's version, options,
	// result, …), sent after the base ones.
	Extra *pyval.Dict
	// Value is what the manager made of a finished flow (a config entry).
	Value any

	task *Task
	// bare is an abort a manager builds itself: no placeholders key.
	bare bool
}

// BareAbort is an abort result a manager builds without the flow
// handler (ConfigFlowResult(type=ABORT, ...)): only the reason and the
// translation domain.
func BareAbort(flowID string, handler any, reason string, translationDomain *string) *Result {
	return &Result{Type: Abort, FlowID: flowID, Handler: handler, Reason: reason, TranslationDomain: translationDomain, bare: true}
}

// SetExtra sets an extra key, keeping the order keys were first set.
func (r *Result) SetExtra(k string, v any) {
	if r.Extra == nil {
		r.Extra = pyval.NewDict()
	}
	_ = r.Extra.Set(k, v)
}

// ExtraValue returns an extra key.
func (r *Result) ExtraValue(k string) (any, bool) {
	if r.Extra == nil {
		return nil, false
	}
	return r.Extra.GetStr(k)
}

func (r *Result) copy() *Result {
	c := *r
	if r.Extra != nil {
		c.Extra = r.Extra.Copy()
	}
	return &c
}

func orNone[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

func dictOrNone(d *pyval.Dict) any {
	if d == nil {
		return nil
	}
	return d
}

// HandlerPy is a handler key as Python has it: a string, a (entry_id,
// subentry_type) tuple, or what a Py method returns.
func HandlerPy(h any) any {
	switch k := h.(type) {
	case [2]string:
		return pyval.Tuple{k[0], k[1]}
	case interface{ Py() any }:
		return k.Py()
	}
	return h
}

// JSON is the result as the flow views send it
// (_BaseFlowManagerView._prepare_result_json): a create_entry result
// without its data and context, a schema serialized.
func (r *Result) JSON() *pyval.Dict {
	d := pyval.DictOf("type", string(r.Type), "flow_id", r.FlowID, "handler", HandlerPy(r.Handler))
	set := func(k string, v any) { _ = d.Set(k, v) }
	schema := func() any {
		if r.Schema == nil {
			return pyval.NewList()
		}
		return r.Schema.Serialize()
	}
	switch r.Type {
	case Form:
		set("data_schema", schema())
		set("errors", dictOrNone(r.Errors))
		set("description_placeholders", dictOrNone(r.Placeholders))
		set("last_step", orNone(r.LastStep))
		set("preview", orNone(r.Preview))
		set("step_id", r.StepID)
	case CreateEntry:
		set("description", orNone(r.Description))
		set("description_placeholders", dictOrNone(r.Placeholders))
		if r.Title != nil {
			set("title", *r.Title)
		}
	case Abort:
		set("reason", r.Reason)
		if !r.bare {
			set("description_placeholders", dictOrNone(r.Placeholders))
		}
		if r.TranslationDomain != nil {
			set("translation_domain", *r.TranslationDomain)
		}
	case ExternalStep:
		set("url", r.URL)
		set("description_placeholders", dictOrNone(r.Placeholders))
		set("step_id", r.StepID)
	case ShowProgress:
		set("progress_action", r.ProgressAction)
		set("description_placeholders", dictOrNone(r.Placeholders))
		set("step_id", r.StepID)
	case Menu:
		set("data_schema", schema())
		set("menu_options", r.MenuOptions)
		set("description_placeholders", dictOrNone(r.Placeholders))
		if r.Sort {
			set("sort", true)
		}
		set("step_id", r.StepID)
	default: // external_done, progress_done
		set("step_id", r.StepID)
	}
	if r.Extra != nil {
		for i := range r.Extra.Len() {
			k, v := r.Extra.At(i)
			_ = d.Set(k, v)
		}
	}
	return d
}

// Info is a flow in progress as async_progress lists it.
type Info struct {
	FlowID  string
	Handler any
	Context *pyval.Dict
	// StepID is the current step; nil before the first step finished.
	StepID *string
}

// Py is the partial FlowResult.
func (i Info) Py() *pyval.Dict {
	d := pyval.DictOf("flow_id", i.FlowID, "handler", HandlerPy(i.Handler), "context", i.Context)
	if i.StepID != nil {
		_ = d.Set("step_id", *i.StepID)
	}
	return d
}

// Source is the context's source.
func (i Info) Source() string {
	s, _ := i.Context.GetStr("source")
	str, _ := s.(string)
	return str
}
