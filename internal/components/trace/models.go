package trace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	htrace "github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
)

// Trace is BaseTrace: a stored run trace.
type Trace interface {
	Key() string
	RunID() string
	ContextID() string
	NotTriggered() bool
	ShortDict() *pyval.Dict
	ExtendedDict() *pyval.Dict
}

// AsDict is BaseTrace.as_dict: what is saved.
func AsDict(t Trace) *pyval.Dict {
	return pyval.DictOf("extended_dict", t.ExtendedDict(), "short_dict", t.ShortDict())
}

// ActionTrace is ActionTrace (with AutomationTrace's trigger).
type ActionTrace struct {
	key, runID string
	config     *pyval.Dict
	blueprint  *pyval.Dict
	hctx       *core.Context
	now        func() time.Time
	start      time.Time
	automation bool
	notTrig    bool

	mu        sync.Mutex
	trace     *htrace.Trace
	err       error
	stopped   bool
	execution *string
	finish    time.Time
	trigger   any
	short     *pyval.Dict
	ext       *pyval.Dict
}

// NewActionTrace is ActionTrace.__init__: the run id is new, the trace is
// linked from the step that started it (when itemID is set and ctx has a
// trace id) and the returned context has the trace's id. A nil itemID is
// None.
func NewActionTrace(ctx context.Context, h *core.Hass, domain string, itemID *string, config, blueprintInputs *pyval.Dict,
	hctx *core.Context) (context.Context, *ActionTrace) {
	var b [16]byte
	_, _ = rand.Read(b[:])
	item := "None"
	if itemID != nil {
		item = *itemID
	}
	t := &ActionTrace{key: domain + "." + item, runID: hex.EncodeToString(b[:]), config: config, blueprint: blueprintInputs,
		hctx: hctx, now: h.Now, start: h.Now(), automation: domain == "automation"}
	if itemID != nil && *itemID != "" && htrace.GetID(ctx) != nil {
		htrace.SetChildID(ctx, t.key, t.runID)
	}
	return htrace.SetID(ctx, htrace.ID{Key: t.key, RunID: t.runID}, h.Now), t
}

// SetNotTriggered marks an automation trace of a trigger that did not
// fire.
func (t *ActionTrace) SetNotTriggered() { t.notTrig = true }

// Key implements Trace.
func (t *ActionTrace) Key() string { return t.key }

// RunID implements Trace.
func (t *ActionTrace) RunID() string { return t.runID }

// ContextID implements Trace.
func (t *ActionTrace) ContextID() string { return t.hctx.ID }

// NotTriggered implements Trace.
func (t *ActionTrace) NotTriggered() bool { return t.notTrig }

// Begin is set_trace(trace_get()): the run's trace starts empty on the
// returned context.
func (t *ActionTrace) Begin(ctx context.Context) context.Context {
	ctx, tr := htrace.Clear(ctx, t.now)
	t.mu.Lock()
	t.trace = tr
	t.mu.Unlock()
	return ctx
}

// SetError is set_error.
func (t *ActionTrace) SetError(err error) {
	t.mu.Lock()
	t.err = err
	t.mu.Unlock()
}

// SetTriggerDescription is AutomationTrace.set_trigger_description (nil
// for None).
func (t *ActionTrace) SetTriggerDescription(d any) {
	t.mu.Lock()
	t.trigger = d
	t.mu.Unlock()
}

// Finished is finished: ctx gives the stop reason.
func (t *ActionTrace) Finished(ctx context.Context) {
	t.mu.Lock()
	t.finish = t.now()
	t.stopped = true
	t.execution = htrace.Stop(ctx).Execution()
	tr := t.trace
	t.mu.Unlock()
	if tr != nil {
		tr.Finish()
	}
}

func utc(tm time.Time) any {
	if tm.IsZero() {
		return nil
	}
	return pyval.FromInstant(tm, dtutil.Zone(time.UTC))
}

// ShortDict is as_short_dict.
func (t *ActionTrace) ShortDict() *pyval.Dict {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.shortDictLocked()
}

func (t *ActionTrace) shortDictLocked() *pyval.Dict {
	if t.short != nil {
		return t.short
	}
	var last any
	if t.trace != nil && !t.trace.Empty() {
		last = t.trace.LastPath()
	}
	domain, item, _ := strings.Cut(t.key, ".")
	var exec any
	if t.execution != nil {
		exec = *t.execution
	}
	out := pyval.DictOf("last_step", last, "run_id", t.runID, "state", map[bool]string{true: "stopped", false: "running"}[t.stopped],
		"script_execution", exec, "timestamp", pyval.DictOf("start", utc(t.start), "finish", utc(t.finish)),
		"domain", domain, "item_id", item)
	if t.notTrig {
		_ = out.Set("not_triggered", true)
	}
	if t.err != nil {
		_ = out.Set("error", t.err.Error())
	}
	if t.automation {
		_ = out.Set("trigger", t.trigger)
	}
	if t.stopped {
		t.short = out
	}
	return out
}

// ExtendedDict is as_extended_dict.
func (t *ActionTrace) ExtendedDict() *pyval.Dict {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ext != nil {
		return t.ext
	}
	out := t.shortDictLocked().Copy()
	traces := pyval.NewDict()
	if t.trace != nil {
		traces = t.trace.AsDict()
	}
	var config, bp any
	if t.config != nil {
		config = t.config
	}
	if t.blueprint != nil {
		bp = t.blueprint
	}
	_ = out.Set("trace", traces)
	_ = out.Set("config", config)
	_ = out.Set("blueprint_inputs", bp)
	_ = out.Set("context", t.hctx)
	if t.stopped {
		t.ext = out
	}
	return out
}

// restoredTrace is RestoredTrace.
type restoredTrace struct {
	key, runID, contextID string
	notTrig               bool
	ext, short            *pyval.Dict
}

func (t *restoredTrace) Key() string               { return t.key }
func (t *restoredTrace) RunID() string             { return t.runID }
func (t *restoredTrace) ContextID() string         { return t.contextID }
func (t *restoredTrace) NotTriggered() bool        { return t.notTrig }
func (t *restoredTrace) ShortDict() *pyval.Dict    { return t.short }
func (t *restoredTrace) ExtendedDict() *pyval.Dict { return t.ext }

// errBadTrace is the KeyError/TypeError of a malformed stored trace.
type errBadTrace struct{ what string }

func (e errBadTrace) Error() string { return e.what }

// restore is RestoredTrace.__init__.
func restore(data any) (*restoredTrace, error) {
	d, _ := data.(*pyval.Dict)
	dict := func(m *pyval.Dict, k string) (*pyval.Dict, error) {
		if m == nil {
			return nil, errBadTrace{"'" + k + "'"}
		}
		v, ok := m.GetStr(k)
		x, isDict := v.(*pyval.Dict)
		if !ok || !isDict {
			return nil, errBadTrace{"'" + k + "'"}
		}
		return x, nil
	}
	str := func(m *pyval.Dict, k string) (string, error) {
		v, ok := m.GetStr(k)
		if !ok {
			return "", errBadTrace{"'" + k + "'"}
		}
		return pyval.Str(v), nil
	}
	ext, err := dict(d, "extended_dict")
	if err != nil {
		return nil, err
	}
	short, err := dict(d, "short_dict")
	if err != nil {
		return nil, err
	}
	c, err := dict(ext, "context")
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"user_id", "parent_id"} {
		if _, err := str(c, k); err != nil {
			return nil, err
		}
	}
	cid, err := str(c, "id")
	if err != nil {
		return nil, err
	}
	domain, err := str(ext, "domain")
	if err != nil {
		return nil, err
	}
	item, err := str(ext, "item_id")
	if err != nil {
		return nil, err
	}
	runID, err := str(ext, "run_id")
	if err != nil {
		return nil, err
	}
	nt, _ := short.GetStr("not_triggered")
	return &restoredTrace{key: domain + "." + item, runID: runID, contextID: cid, notTrig: pyval.Truthy(nt), ext: ext, short: short}, nil
}
