package flow

import (
	"context"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// StepFunc runs a step (async_step_<id>) with the validated user input,
// the init data on the first step, or nil to show the step. An *AbortFlow
// error aborts the flow.
type StepFunc func(input *pyval.Dict) (*Result, error)

// Handler is a flow handler's steps. Step returns nil for a step it does
// not have (a missing async_step_<id>).
type Handler interface {
	Step(id string) StepFunc
}

// Steps is a Handler from a fixed step table.
type Steps map[string]StepFunc

// Step returns the step.
func (s Steps) Step(id string) StepFunc { return s[id] }

// PreviewSetter is a handler with async_setup_preview, called when a step
// result has a preview. HA calls it once per handler domain and manager;
// SetupPreview must be idempotent.
type PreviewSetter interface{ SetupPreview() }

// Remover is a handler told it was removed (async_remove).
type Remover interface{ Remove() }

// Flow is a flow in progress: the FlowHandler state the manager sets and
// the result helpers.
type Flow struct {
	m        *Manager
	ID       string
	Handler  any
	InitStep string
	InitData *pyval.Dict
	// Owner is the manager's own handle (a config flow's helpers).
	Owner any

	impl         Handler
	previewSetup bool
	stepMu       sync.Mutex
	// guarded by m.mu
	ctx  *pyval.Dict
	cur  *Result
	task *Task
}

// Manager is the flow's manager.
func (f *Flow) Manager() *Manager { return f.m }

// Context returns a copy of the flow context.
func (f *Flow) Context() *pyval.Dict {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	return f.ctx.Copy()
}

// ContextValue returns a context key.
func (f *Flow) ContextValue(k string) (any, bool) {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	return f.ctx.GetStr(k)
}

// SetContext sets a context key.
func (f *Flow) SetContext(k string, v any) {
	f.m.mu.Lock()
	_ = f.ctx.Set(k, v)
	f.m.mu.Unlock()
}

// Source is the context's source ("" when unset).
func (f *Flow) Source() string {
	v, _ := f.ContextValue("source")
	s, _ := v.(string)
	return s
}

// Current is the current step (cur_step), nil before the first one.
func (f *Flow) Current() *Result {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	return f.cur
}

// FormOpts are async_show_form's arguments.
type FormOpts struct {
	StepID       string
	Schema       *form.Schema
	Errors       *pyval.Dict
	Placeholders *pyval.Dict
	LastStep     *bool
	Preview      *string
}

// ShowForm is async_show_form.
func (f *Flow) ShowForm(o FormOpts) *Result {
	return &Result{Type: Form, FlowID: f.ID, Handler: f.Handler, StepID: o.StepID, Schema: o.Schema,
		Errors: o.Errors, Placeholders: o.Placeholders, LastStep: o.LastStep, Preview: o.Preview}
}

// EntryOpts are async_create_entry's arguments.
type EntryOpts struct {
	Title        *string
	Data         *pyval.Dict
	Description  *string
	Placeholders *pyval.Dict
}

// CreateEntry is async_create_entry.
func (f *Flow) CreateEntry(o EntryOpts) *Result {
	return &Result{Type: CreateEntry, FlowID: f.ID, Handler: f.Handler, Data: o.Data, Description: o.Description,
		Placeholders: o.Placeholders, Context: f.Context(), Title: o.Title}
}

// Abort is async_abort; translationDomain may be nil.
func (f *Flow) Abort(reason string, placeholders *pyval.Dict, translationDomain *string) *Result {
	return &Result{Type: Abort, FlowID: f.ID, Handler: f.Handler, Reason: reason, Placeholders: placeholders,
		TranslationDomain: translationDomain}
}

// ExternalStep is async_external_step.
func (f *Flow) ExternalStep(stepID, url string, placeholders *pyval.Dict) *Result {
	return &Result{Type: ExternalStep, FlowID: f.ID, Handler: f.Handler, StepID: stepID, URL: url, Placeholders: placeholders}
}

// ExternalStepDone is async_external_step_done.
func (f *Flow) ExternalStepDone(nextStepID string) *Result {
	return &Result{Type: ExternalStepDone, FlowID: f.ID, Handler: f.Handler, StepID: nextStepID}
}

// ShowProgress is async_show_progress; when task finishes the step runs
// again without input.
//
// shortcut: a progress step needs its task (HA's deprecated task-less
// progress is not ported).
func (f *Flow) ShowProgress(stepID, action string, placeholders *pyval.Dict, task *Task) *Result {
	return &Result{Type: ShowProgress, FlowID: f.ID, Handler: f.Handler, StepID: stepID, ProgressAction: action,
		Placeholders: placeholders, task: task}
}

// ShowProgressDone is async_show_progress_done.
func (f *Flow) ShowProgressDone(nextStepID string) *Result {
	return &Result{Type: ShowProgressDone, FlowID: f.ID, Handler: f.Handler, StepID: nextStepID}
}

// MenuOpts are async_show_menu's arguments: Options are step ids, or
// Labels maps step ids to labels.
type MenuOpts struct {
	StepID       string
	Options      []string
	Labels       *pyval.Dict
	Sort         bool
	Placeholders *pyval.Dict
}

// ShowMenu is async_show_menu: the data schema takes next_step_id.
func (f *Flow) ShowMenu(o MenuOpts) *Result {
	var opts any
	var value form.Value
	if o.Labels != nil {
		opts = o.Labels
		pairs := make([][2]any, o.Labels.Len())
		for i := range o.Labels.Len() {
			k, v := o.Labels.At(i)
			pairs[i] = [2]any{k, v}
		}
		value = form.InLabelled(pairs...)
	} else {
		l := pyval.NewList()
		vals := make([]any, len(o.Options))
		for i, s := range o.Options {
			l.Items = append(l.Items, s)
			vals[i] = s
		}
		opts = l
		value = form.In(vals...)
	}
	s := form.New(form.Field{Key: schema.Optional("next_step_id"), Value: value, Plain: true})
	return &Result{Type: Menu, FlowID: f.ID, Handler: f.Handler, StepID: o.StepID, Schema: s, MenuOptions: opts,
		Placeholders: o.Placeholders, Sort: o.Sort}
}

// UpdateProgress is async_update_progress (progress in [0, 1]).
func (f *Flow) UpdateProgress(progress float64) {
	f.m.fire(EventProgressUpdate, pyval.DictOf("handler", HandlerPy(f.Handler), "flow_id", f.ID, "progress", progress))
}

// NotifyChanged is async_notify_flow_changed: the frontend reloads the
// flow.
func (f *Flow) NotifyChanged() {
	f.m.fire(EventProgressed, pyval.DictOf("handler", HandlerPy(f.Handler), "flow_id", f.ID, "refresh", true))
}

// Task is a progress task.
type Task struct {
	done   chan struct{}
	cancel context.CancelFunc
	err    error
}

// Go starts a progress task; ctx is cancelled when the flow moves past
// the progress step or is removed.
func (f *Flow) Go(fn func(ctx context.Context) error) *Task {
	ctx, cancel := context.WithCancel(context.Background())
	t := &Task{done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(t.done)
		defer cancel()
		t.err = fn(ctx)
	}()
	return t
}

// Done reports whether the task finished.
func (t *Task) Done() bool {
	select {
	case <-t.done:
		return true
	default:
		return false
	}
}

// Err is the task's error once done.
func (t *Task) Err() error {
	<-t.done
	return t.err
}

// Events fired for flows.
const (
	EventProgressed     = "data_entry_flow_progressed"
	EventProgressUpdate = "data_entry_flow_progress_update"
)

func (m *Manager) fire(typ string, data *pyval.Dict) {
	if m.hass != nil {
		_ = m.hass.Bus.Fire(typ, data, core.OriginLocal, nil)
	}
}
