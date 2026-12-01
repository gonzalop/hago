// Package flow is data_entry_flow: flow managers running flow handlers'
// steps, with forms, menus, external and progress steps, and the results
// the flow views send.
package flow

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// UnknownHandler is data_entry_flow.UnknownHandler.
type UnknownHandler struct{ Msg string }

func (e *UnknownHandler) Error() string { return e.Msg }

// Translation makes it a HomeAssistantError (FlowError) to the websocket API.
func (e *UnknownHandler) Translation() *core.Translation { return nil }

// UnknownFlow is data_entry_flow.UnknownFlow.
type UnknownFlow struct{ Msg string }

func (e *UnknownFlow) Error() string { return e.Msg }

// Translation makes it a HomeAssistantError (FlowError) to the websocket API.
func (e *UnknownFlow) Translation() *core.Translation { return nil }

// UnknownStep is data_entry_flow.UnknownStep.
type UnknownStep struct{ Msg string }

func (e *UnknownStep) Error() string { return e.Msg }

// Translation makes it a HomeAssistantError (FlowError) to the websocket API.
func (e *UnknownStep) Translation() *core.Translation { return nil }

// AbortFlow is data_entry_flow.AbortFlow: a step or a manager aborting
// the flow.
type AbortFlow struct {
	Reason            string
	Placeholders      *pyval.Dict
	TranslationDomain *string
}

func (e *AbortFlow) Error() string { return "Flow aborted: " + e.Reason }

// Translation makes it a HomeAssistantError (FlowError) to the websocket API.
func (e *AbortFlow) Translation() *core.Translation { return nil }

// InvalidData is data_entry_flow.InvalidData: the input does not match
// the step's schema.
type InvalidData struct {
	Err          error
	SchemaErrors *pyval.Dict
}

func (e *InvalidData) Error() string { return "Schema validation failed" }
func (e *InvalidData) Unwrap() error { return e.Err }

// Hooks are what a concrete flow manager provides.
type Hooks interface {
	// CreateFlow is async_create_flow: the handler for a new flow. It
	// may set f.InitStep and f.Owner; nil is "Flow was not created".
	CreateFlow(f *Flow, ctx *pyval.Dict, data *pyval.Dict) (Handler, error)
	// FinishFlow is async_finish_flow, for create_entry and abort
	// results.
	FinishFlow(f *Flow, r *Result) (*Result, error)
	// Removed is async_flow_removed, after the flow left progress.
	Removed(f *Flow)
}

// ConfigureHooks is an optional interface on Hooks called before a flow step
// is configured.
type ConfigureHooks interface {
	BeforeConfigure(f *Flow)
}

// Manager is a FlowManager.
type Manager struct {
	hass  *core.Hass
	hooks Hooks
	log   *slog.Logger
	newID func() string

	mu       sync.Mutex
	progress map[string]*Flow
	order    []*Flow
	watches  []*watch
}

// watch is a progress task whose end runs the flow's step again.
type watch struct {
	task     *Task
	finished chan struct{}
}

// Options configure a manager.
type Options struct {
	Hass  *core.Hass
	Hooks Hooks
	Log   *slog.Logger
	// NewID makes flow ids (uuid_util.random_uuid_hex when nil).
	NewID func() string
}

// NewManager returns a manager.
func NewManager(o Options) *Manager {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.NewID == nil {
		o.NewID = randomUUIDHex
	}
	return &Manager{hass: o.Hass, hooks: o.Hooks, log: o.Log, newID: o.NewID, progress: map[string]*Flow{}}
}

// Wait waits for the steps that finished progress tasks run (tasks still
// running are not waited for); for tests.
func (m *Manager) Wait() {
	for {
		m.mu.Lock()
		var w *watch
		for _, x := range m.watches {
			if x.task.Done() {
				w = x
				break
			}
		}
		m.mu.Unlock()
		if w == nil {
			return
		}
		<-w.finished
	}
}

// Init starts a flow (async_init).
func (m *Manager) Init(handler any, ctx *pyval.Dict, data *pyval.Dict) (*Result, error) {
	return m.InitWith(InitOptions{}, handler, ctx, data)
}

// InitOptions are what a concrete manager chooses for a new flow.
type InitOptions struct {
	// ID is the flow id (a new one when "").
	ID string
	// Owner is the flow's Owner before CreateFlow runs.
	Owner any
}

// InitWith is Init with options.
func (m *Manager) InitWith(o InitOptions, handler any, ctx *pyval.Dict, data *pyval.Dict) (*Result, error) {
	if ctx == nil {
		ctx = pyval.NewDict()
	}
	id := o.ID
	if id == "" {
		id = m.newID()
	}
	f := &Flow{m: m, ID: id, Handler: handler, InitStep: "init", InitData: data, Owner: o.Owner, ctx: ctx}
	impl, err := m.hooks.CreateFlow(f, ctx, data)
	if err != nil {
		return nil, err
	}
	if impl == nil {
		return nil, &UnknownFlow{"Flow was not created"}
	}
	f.impl = impl
	f.stepMu.Lock()
	defer f.stepMu.Unlock()
	m.mu.Lock()
	m.progress[id] = f
	m.order = append(m.order, f)
	m.mu.Unlock()
	return m.handleStep(f, f.InitStep, data)
}

// Configure continues a flow (async_configure); input nil shows the
// current step again.
func (m *Manager) Configure(id string, input *pyval.Dict) (*Result, error) {
	for {
		r, err := m.configure(id, input)
		if err != nil || r.Type != ShowProgressDone {
			return r, err
		}
	}
}

func (m *Manager) configure(id string, input *pyval.Dict) (*Result, error) {
	f := m.flow(id)
	if f == nil {
		return nil, &UnknownFlow{}
	}
	f.stepMu.Lock()
	defer f.stepMu.Unlock()
	cur := f.Current()
	if m.flow(id) == nil {
		return nil, &UnknownFlow{}
	}
	if cur == nil {
		return nil, errors.New("flow " + id + " has no current step")
	}
	if ch, ok := m.hooks.(ConfigureHooks); ok {
		ch.BeforeConfigure(f)
	}
	if cur.Schema != nil && input != nil {
		v, err := cur.Schema.Validate(input)
		if err != nil {
			return nil, &InvalidData{Err: err, SchemaErrors: cur.Schema.Errors(err)}
		}
		input = v
	}
	var r *Result
	var err error
	if cur.Type == Menu && input != nil && input.Len() > 0 {
		next, _ := input.GetStr("next_step_id")
		s, _ := next.(string)
		r, err = m.handleStep(f, s, nil)
	} else {
		r, err = m.handleStep(f, cur.StepID, input)
	}
	if err != nil {
		return nil, err
	}
	if cur.Type == ExternalStep && r.Type != ExternalStep && r.Type != ExternalStepDone {
		return nil, errors.New("External step can only transition to external step or external step done.")
	}
	if cur.Type == ShowProgress && r.Type != ShowProgress && r.Type != ShowProgressDone {
		return nil, errors.New("Show progress can only transition to show progress or show progress done.")
	}
	if cur.Type == ExternalStep || cur.Type == ShowProgress {
		if cur.StepID != r.StepID || (r.Type == ShowProgress &&
			(cur.ProgressAction != r.ProgressAction || !pyval.Equal(cur.Placeholders.OrNone(), r.Placeholders.OrNone()))) {
			f.NotifyChanged()
		}
	}
	return r, nil
}

// Abort removes a flow (async_abort).
func (m *Manager) Abort(id string) error { return m.remove(id) }

func (m *Manager) flow(id string) *Flow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.progress[id]
}

// Flow returns a flow in progress, nil when unknown.
func (m *Manager) Flow(id string) *Flow { return m.flow(id) }

func (m *Manager) remove(id string) error {
	m.mu.Lock()
	f := m.progress[id]
	if f == nil {
		m.mu.Unlock()
		return &UnknownFlow{}
	}
	delete(m.progress, id)
	for i, o := range m.order {
		if o == f {
			m.order = append(m.order[:i:i], m.order[i+1:]...)
			break
		}
	}
	task := f.task
	f.task = nil
	m.mu.Unlock()
	m.hooks.Removed(f)
	if task != nil {
		task.cancel()
	}
	if r, ok := f.impl.(Remover); ok {
		r.Remove()
	}
	return nil
}

func (m *Manager) abortResult(f *Flow, err *AbortFlow) *Result {
	return &Result{Type: Abort, FlowID: f.ID, Handler: f.Handler, Reason: err.Reason, Placeholders: err.Placeholders,
		TranslationDomain: err.TranslationDomain}
}

// ClassName is a handler's class name in UnknownStep messages: its
// ClassName method, else its Go type name.
func ClassName(h Handler) string {
	if n, ok := h.(interface{ ClassName() string }); ok {
		return n.ClassName()
	}
	s := strings.TrimPrefix(fmt.Sprintf("%T", h), "*")
	if i := strings.LastIndexByte(s, '.'); i >= 0 {
		s = s[i+1:]
	}
	return s
}

func (m *Manager) checkStep(f *Flow, stepID string) error {
	if f.impl.Step(stepID) != nil {
		return nil
	}
	_ = m.remove(f.ID)
	return &UnknownStep{"Handler " + ClassName(f.impl) + " doesn't support step " + stepID}
}

// handleStep is _async_handle_step; the caller holds f.stepMu.
func (m *Manager) handleStep(f *Flow, stepID string, input *pyval.Dict) (*Result, error) {
	if err := m.checkStep(f, stepID); err != nil {
		return nil, err
	}
	r, err := f.impl.Step(stepID)(input)
	if af, ok := errors.AsType[*AbortFlow](err); ok {
		r, err = m.abortResult(f, af), nil
	}
	if err != nil {
		return nil, err
	}
	if m.flow(f.ID) == nil {
		if r.Type != Abort {
			return nil, &UnknownFlow{}
		}
		return r, nil
	}
	if ps, ok := f.impl.(PreviewSetter); ok && r.Preview != nil && !f.previewSetup {
		f.previewSetup = true
		ps.SetupPreview()
	}
	task := r.task
	r.task = nil
	m.mu.Lock()
	var cancel *Task
	if r.Type == ShowProgress {
		if task != nil && task != f.task {
			cancel, f.task = f.task, task
			w := &watch{task: task, finished: make(chan struct{})}
			m.watches = append(m.watches, w)
			go func() {
				<-task.done
				_, err := m.configure(f.ID, nil)
				if _, unknown := errors.AsType[*UnknownFlow](err); err != nil && !unknown {
					m.log.Error("Error running progress step of flow "+f.ID, "error", err)
				}
				m.mu.Lock()
				m.watches = slices.DeleteFunc(m.watches, func(x *watch) bool { return x == w })
				m.mu.Unlock()
				close(w.finished)
			}()
		}
	} else {
		cancel, f.task = f.task, nil
	}
	m.mu.Unlock()
	if cancel != nil {
		cancel.cancel()
	}
	if r.Type.stepIDOptional() && r.StepID == "" {
		r.StepID = stepID
	}
	if r.Type.NotComplete() {
		if err := m.checkStep(f, r.StepID); err != nil {
			return nil, err
		}
		m.setCur(f, r)
		return r, nil
	}
	fin, err := m.hooks.FinishFlow(f, r.copy())
	if af, ok := errors.AsType[*AbortFlow](err); ok {
		fin, err = m.abortResult(f, af), nil
	}
	if err != nil {
		return nil, err
	}
	if fin.Type == Form {
		m.setCur(f, fin)
		return fin, nil
	}
	_ = m.remove(f.ID)
	return fin, nil
}

func (m *Manager) setCur(f *Flow, r *Result) {
	m.mu.Lock()
	f.cur = r
	m.mu.Unlock()
}

func (m *Manager) infos(flows []*Flow, includeUninitialized bool) []Info {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Info
	for _, f := range flows {
		if f.cur == nil && !includeUninitialized {
			continue
		}
		i := Info{FlowID: f.ID, Handler: f.Handler, Context: f.ctx.Copy()}
		if f.cur != nil {
			i.StepID = &f.cur.StepID
		}
		out = append(out, i)
	}
	return out
}

// Get is async_get: a flow in progress (UnknownFlow before its first
// step finished).
func (m *Manager) Get(id string) (Info, error) {
	f := m.flow(id)
	if f == nil {
		return Info{}, &UnknownFlow{}
	}
	is := m.infos([]*Flow{f}, false)
	if len(is) == 0 {
		return Info{}, &UnknownFlow{}
	}
	return is[0], nil
}

func (m *Manager) snapshot() []*Flow {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]*Flow(nil), m.order...)
}

// Progress is async_progress, in start order.
func (m *Manager) Progress(includeUninitialized bool) []Info {
	return m.infos(m.snapshot(), includeUninitialized)
}

// ProgressByHandler is async_progress_by_handler: the handler's flows
// whose context has every item of match (nil: any).
func (m *Manager) ProgressByHandler(handler any, includeUninitialized bool, match *pyval.Dict) []Info {
	var flows []*Flow
	for _, f := range m.snapshot() {
		if f.Handler != handler {
			continue
		}
		if match != nil && !contextMatches(f, match) {
			continue
		}
		flows = append(flows, f)
	}
	return m.infos(flows, includeUninitialized)
}

func contextMatches(f *Flow, match *pyval.Dict) bool {
	f.m.mu.Lock()
	defer f.m.mu.Unlock()
	for i := range match.Len() {
		k, v := match.At(i)
		got, ok := f.ctx.Get(k)
		if !ok || !pyval.Equal(got, v) {
			return false
		}
	}
	return true
}

// randomUUIDHex is uuid_util.random_uuid_hex: 128 random bits as 32 hex
// digits.
func randomUUIDHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
