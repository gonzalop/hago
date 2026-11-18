package auth

import (
	"errors"
	"sync"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Flow result types (data_entry_flow.FlowResultType) used by login flows.
const (
	ResultForm        = "form"
	ResultCreateEntry = "create_entry"
	ResultAbort       = "abort"
)

// Flow errors.
var (
	ErrUnknownHandler = errors.New("unknown handler")
	ErrUnknownFlow    = errors.New("unknown flow")
	ErrUnknownStep    = errors.New("unknown step")
)

// FormField is one field of a form's data schema.
type FormField struct {
	Name     string
	Required bool
	// Select lists (value, label) options; nil is a string field.
	Select [][2]any
}

// FormSchema is a form's data schema: a mapping schema without extra keys.
type FormSchema []FormField

// Py is probatio.to_field_list(schema).
func (s FormSchema) Py() *pyval.List {
	out := &pyval.List{}
	for _, f := range s {
		var d *pyval.Dict
		if f.Select != nil {
			opts := &pyval.List{}
			for _, o := range f.Select {
				opts.Items = append(opts.Items, pyval.Tuple{o[0], o[1]})
			}
			d = pyval.DictOf("type", "select", "options", opts)
		} else {
			d = pyval.DictOf("type", "string")
		}
		_ = d.Set("name", f.Name)
		_ = d.Set("required", f.Required)
		out.Items = append(out.Items, d)
	}
	return out
}

// Validate is calling the schema on user input.
func (s FormSchema) Validate(in *pyval.Dict) (*pyval.Dict, error) {
	var fs []schema.Field
	for _, f := range s {
		k := schema.Optional(f.Name)
		if f.Required {
			k = schema.Required(f.Name)
		}
		v := schema.Validator(schema.Str)
		if f.Select != nil {
			vals := make([]any, len(f.Select))
			for i, o := range f.Select {
				vals[i] = o[0]
			}
			v = schema.In(vals...)
		}
		fs = append(fs, schema.F(k, v))
	}
	out, err := schema.NewDict(schema.PreventExtra, fs...).Validate(in)
	if err != nil {
		return nil, err
	}
	d, _ := out.(*pyval.Dict)
	return d, nil
}

// FlowResult is AuthFlowResult.
type FlowResult struct {
	Type    string
	FlowID  string
	Handler ProviderKey

	// form
	StepID     string
	DataSchema FormSchema
	Errors     *pyval.Dict

	DescriptionPlaceholders *pyval.Dict
	// abort
	Reason string

	// create_entry: the flow's data, or the credentials themselves.
	Data        *pyval.Dict
	Credentials *Credentials
	Context     *FlowContext
	// Result is the credentials of a finished flow.
	Result *Credentials
}

// Py is the result as HA's flow result dict, without the create_entry
// data, context and result (what the login views send back).
func (r *FlowResult) Py() *pyval.Dict {
	d := pyval.DictOf("type", r.Type, "flow_id", r.FlowID, "handler", r.Handler.Py())
	switch r.Type {
	case ResultForm:
		var ds any = &pyval.List{}
		if r.DataSchema != nil {
			ds = r.DataSchema.Py()
		}
		var errs any
		if r.Errors != nil {
			errs = r.Errors
		}
		_ = d.Set("data_schema", ds)
		_ = d.Set("errors", errs)
		_ = d.Set("description_placeholders", dictOrNone(r.DescriptionPlaceholders))
		_ = d.Set("last_step", nil)
		_ = d.Set("preview", nil)
		_ = d.Set("step_id", r.StepID)
	case ResultAbort:
		_ = d.Set("reason", r.Reason)
		_ = d.Set("description_placeholders", dictOrNone(r.DescriptionPlaceholders))
	case ResultCreateEntry:
		_ = d.Set("description", nil)
		_ = d.Set("description_placeholders", dictOrNone(r.DescriptionPlaceholders))
	}
	return d
}

func dictOrNone(d *pyval.Dict) any {
	if d == nil {
		return nil
	}
	return d
}

// LoginFlow is a provider's login flow handler.
type LoginFlow interface {
	// Step runs step stepID with input (nil when showing the step);
	// ErrUnknownStep for a step the flow does not have.
	Step(f *Flow, stepID string, input *pyval.Dict) (*FlowResult, error)
}

// Flow is one login flow in progress.
type Flow struct {
	ID      string
	Handler ProviderKey
	Context *FlowContext

	impl LoginFlow
	cur  *FlowResult
}

// ShowForm is async_show_form.
func (f *Flow) ShowForm(stepID string, s FormSchema, errs *pyval.Dict, placeholders *pyval.Dict) *FlowResult {
	return &FlowResult{Type: ResultForm, FlowID: f.ID, Handler: f.Handler, StepID: stepID, DataSchema: s, Errors: errs, DescriptionPlaceholders: placeholders}
}

// CreateEntry is async_create_entry with dict data.
func (f *Flow) CreateEntry(data *pyval.Dict) *FlowResult {
	return &FlowResult{Type: ResultCreateEntry, FlowID: f.ID, Handler: f.Handler, Data: data, Context: f.Context}
}

// CreateEntryCredentials finishes the flow with credentials as its data.
func (f *Flow) CreateEntryCredentials(c *Credentials) *FlowResult {
	return &FlowResult{Type: ResultCreateEntry, FlowID: f.ID, Handler: f.Handler, Credentials: c, Context: f.Context}
}

// Abort is async_abort.
func (f *Flow) Abort(reason string) *FlowResult {
	return &FlowResult{Type: ResultAbort, FlowID: f.ID, Handler: f.Handler, Reason: reason}
}

// FlowManager is AuthManagerFlowManager.
type FlowManager struct {
	m *Manager

	mu       sync.Mutex
	progress map[string]*Flow
}

// Init starts a login flow with provider key (async_init).
func (fm *FlowManager) Init(key ProviderKey, ctx *FlowContext) (*FlowResult, error) {
	if ctx == nil {
		ctx = &FlowContext{}
	}
	p := fm.m.Provider(key)
	if p == nil || !p.CanStartLogin(ctx) {
		return nil, ErrUnknownHandler
	}
	impl, err := p.LoginFlow(ctx)
	if err != nil {
		return nil, err
	}
	f := &Flow{ID: NewID(), Handler: key, Context: ctx, impl: impl}
	fm.mu.Lock()
	fm.progress[f.ID] = f
	fm.mu.Unlock()
	return fm.handleStep(f, "init", nil)
}

// Get returns a flow in progress (async_get); its Context is what the
// login views check.
func (fm *FlowManager) Get(id string) (*Flow, error) {
	fm.mu.Lock()
	defer fm.mu.Unlock()
	f := fm.progress[id]
	if f == nil || f.cur == nil {
		return nil, ErrUnknownFlow
	}
	return f, nil
}

// InvalidData is data_entry_flow.InvalidData: the input does not match the
// step's schema.
type InvalidData struct{ Err error }

func (e *InvalidData) Error() string { return "Schema validation failed: " + e.Err.Error() }
func (e *InvalidData) Unwrap() error { return e.Err }

// Configure continues a flow with user input (async_configure).
func (fm *FlowManager) Configure(id string, input *pyval.Dict) (*FlowResult, error) {
	fm.mu.Lock()
	f := fm.progress[id]
	var cur *FlowResult
	if f != nil {
		cur = f.cur
	}
	fm.mu.Unlock()
	if cur == nil {
		return nil, ErrUnknownFlow
	}
	if cur.DataSchema != nil && input != nil {
		v, err := cur.DataSchema.Validate(input)
		if err != nil {
			return nil, &InvalidData{Err: err}
		}
		input = v
	}
	return fm.handleStep(f, cur.StepID, input)
}

// Abort removes a flow (async_abort).
func (fm *FlowManager) Abort(id string) error {
	fm.mu.Lock()
	defer fm.mu.Unlock()
	if fm.progress[id] == nil {
		return ErrUnknownFlow
	}
	delete(fm.progress, id)
	return nil
}

func (fm *FlowManager) remove(id string) {
	fm.mu.Lock()
	delete(fm.progress, id)
	fm.mu.Unlock()
}

func (fm *FlowManager) inProgress(id string) bool {
	fm.mu.Lock()
	defer fm.mu.Unlock()
	return fm.progress[id] != nil
}

// handleStep is _async_handle_step.
func (fm *FlowManager) handleStep(f *Flow, stepID string, input *pyval.Dict) (*FlowResult, error) {
	res, err := f.impl.Step(f, stepID, input)
	if errors.Is(err, ErrUnknownStep) {
		fm.remove(f.ID)
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	if !fm.inProgress(f.ID) {
		if res.Type != ResultAbort {
			return nil, ErrUnknownFlow
		}
		return res, nil
	}
	if res.Type == ResultForm {
		fm.mu.Lock()
		f.cur = res
		fm.mu.Unlock()
		return res, nil
	}
	if res.Type == ResultCreateEntry {
		if res.Credentials != nil {
			res.Result = res.Credentials
		} else {
			p := fm.m.Provider(res.Handler)
			if p == nil {
				fm.remove(f.ID)
				return nil, errors.New("Unknown auth provider " + res.Handler.String())
			}
			c, err := p.GetOrCreateCredentials(res.Data)
			if err != nil {
				fm.remove(f.ID)
				return nil, err
			}
			res.Result = c
		}
	}
	fm.remove(f.ID)
	return res, nil
}
