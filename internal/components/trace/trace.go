// Package trace is the trace integration: the stored traces of script and
// automation runs (five per item by default, kept across restarts in
// .storage/trace.saved_traces) and the trace/* websocket commands,
// including the debugger's breakpoints.
package trace

import (
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the integration's domain.
const Domain = "trace"

// DefaultStoredTraces is DEFAULT_STORED_TRACES.
const DefaultStoredTraces = 5

const (
	storageKey     = "trace.saved_traces"
	storageVersion = 1
	logger         = "homeassistant.components.trace"
)

// domains is TRACE_DOMAINS.
var domains = []any{"automation", "script"}

// limited is a LimitedSizeDict of traces by run id.
type limited struct {
	limit int // 0 is no limit
	ids   []string
	m     map[string]Trace
}

func newLimited(limit int) *limited { return &limited{limit: limit, m: map[string]Trace{}} }

func (l *limited) set(t Trace) {
	if _, ok := l.m[t.RunID()]; !ok {
		l.ids = append(l.ids, t.RunID())
	}
	l.m[t.RunID()] = t
	for l.limit > 0 && len(l.ids) > l.limit {
		delete(l.m, l.ids[0])
		l.ids = l.ids[1:]
	}
}

// setFirst is __setitem__ then move_to_end(last=False).
func (l *limited) setFirst(t Trace) {
	l.set(t)
	if i := slices.Index(l.ids, t.RunID()); i > 0 {
		l.ids = append([]string{t.RunID()}, slices.Delete(l.ids, i, i+1)...)
	}
}

func (l *limited) values() []Trace {
	out := make([]Trace, len(l.ids))
	for i, id := range l.ids {
		out[i] = l.m[id]
	}
	return out
}

// buckets is TraceBuckets.
type buckets struct{ runs, notTriggered *limited }

func (b *buckets) bucket(notTriggered bool) *limited {
	if notTriggered {
		return b.notTriggered
	}
	return b.runs
}

func (b *buckets) all() []Trace { return append(b.runs.values(), b.notTriggered.values()...) }

// Traces is the set-up integration (hass.data[DATA_TRACE]).
type Traces struct {
	h      *core.Hass
	engine *script.Engine
	store  *storage.Store

	mu          sync.Mutex
	keys        []string
	data        map[string]*buckets
	restoreOnce sync.Once
}

var shared sync.Map // *core.Hass -> *Traces

// Get returns the integration set up on h; nil before Setup.
func Get(h *core.Hass) *Traces {
	if t, ok := shared.Load(h); ok {
		return t.(*Traces)
	}
	return nil
}

// Setup is async_setup: the websocket commands, and the traces are saved
// on homeassistant_stop. Setting up twice returns the first instance.
func Setup(h *core.Hass, ws *wsapi.API) *Traces {
	t := &Traces{h: h, engine: script.Shared(h), store: storage.New(h, storageVersion, 0, storageKey, storage.Options{}),
		data: map[string]*buckets{}}
	if prev, loaded := shared.LoadOrStore(h, t); loaded {
		return prev.(*Traces)
	}
	if ws != nil {
		t.registerCommands(ws)
	}
	h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) {
		t.restore()
		h.Log.Debug("Storing traces", "logger", logger)
		if err := t.store.Save(t.saveData()); err != nil {
			h.Log.Error("Error storing traces", "err", err, "logger", logger)
		}
	})
	return t
}

func (t *Traces) saveData() any {
	t.mu.Lock()
	out := pyval.NewDict()
	var all [][]Trace
	for _, k := range t.keys {
		all = append(all, t.data[k].all())
	}
	keys := slices.Clone(t.keys)
	t.mu.Unlock()
	for i, k := range keys {
		l := pyval.NewList()
		for _, tr := range all[i] {
			l.Items = append(l.Items, AsDict(tr))
		}
		_ = out.Set(k, l)
	}
	v, err := Plain(out)
	if err != nil {
		return pyval.NewDict()
	}
	return v
}

func (t *Traces) bucketsLocked(key string, limit int) *buckets {
	b, ok := t.data[key]
	if !ok {
		b = &buckets{runs: newLimited(limit), notTriggered: newLimited(limit)}
		t.data[key] = b
		t.keys = append(t.keys, key)
	}
	return b
}

// Store is async_store_trace: the trace is kept, stored many per item.
func (t *Traces) Store(tr *ActionTrace, stored int) {
	if t == nil || tr.Key() == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.bucketsLocked(tr.Key(), stored)
	b.runs.limit, b.notTriggered.limit = stored, stored
	b.bucket(tr.NotTriggered()).set(tr)
}

// restore is async_restore_traces: the saved traces load once, on first
// use; the newest go first and the item's limit is kept.
func (t *Traces) restore() {
	t.restoreOnce.Do(func() {
		data, err := t.store.Load()
		if err != nil {
			t.h.Log.Error("Error loading traces", "err", err, "logger", logger)
			data = nil
		}
		saved, _ := data.(*pyval.Dict)
		if saved == nil {
			return
		}
		t.mu.Lock()
		defer t.mu.Unlock()
		for i := range saved.Len() {
			k, v := saved.At(i)
			key := pyval.Str(k)
			l, _ := v.(*pyval.List)
			if l == nil {
				continue
			}
			for _, item := range slices.Backward(l.Items) {
				rt, err := restore(item)
				if err != nil {
					t.h.Log.Error("Failed to restore trace", "err", err, "logger", logger)
					continue
				}
				if b, ok := t.data[key]; ok {
					bk := b.bucket(rt.NotTriggered())
					if bk.limit > 0 && len(bk.ids) >= bk.limit {
						continue
					}
				}
				t.bucketsLocked(rt.Key(), 0).bucket(rt.NotTriggered()).setFirst(rt)
			}
		}
	})
}

// Get is async_get_trace: nil when there is none.
func (t *Traces) Get(key, runID string) *pyval.Dict {
	t.restore()
	t.mu.Lock()
	b, ok := t.data[key]
	var tr Trace
	if ok {
		if tr = b.runs.m[runID]; tr == nil {
			tr = b.notTriggered.m[runID]
		}
	}
	t.mu.Unlock()
	if tr == nil {
		return nil
	}
	return tr.ExtendedDict()
}

func traceID(runID, key string) *pyval.Dict {
	domain, item, _ := strings.Cut(key, ".")
	return pyval.DictOf("run_id", runID, "domain", domain, "item_id", item)
}

// Contexts is async_list_contexts: context id to trace id, for key or
// for every item when key is "".
func (t *Traces) Contexts(key string) *pyval.Dict {
	t.restore()
	t.mu.Lock()
	keys := t.keys
	if key != "" {
		keys = []string{key}
	}
	type kt struct {
		key string
		ts  []Trace
	}
	var all []kt
	for _, k := range keys {
		if b, ok := t.data[k]; ok {
			all = append(all, kt{k, b.all()})
		}
	}
	t.mu.Unlock()
	out := pyval.NewDict()
	for _, x := range all {
		for _, tr := range x.ts {
			_ = out.Set(tr.ContextID(), traceID(tr.RunID(), x.key))
		}
	}
	return out
}

// List is async_list_traces: the short dicts of a domain's traces, or of
// key's when key is not "".
func (t *Traces) List(domain, key string) *pyval.List {
	t.restore()
	t.mu.Lock()
	var ts []Trace
	if key == "" {
		for _, k := range t.keys {
			if d, _, _ := strings.Cut(k, "."); d == domain {
				ts = append(ts, t.data[k].all()...)
			}
		}
	} else if b, ok := t.data[key]; ok {
		ts = b.all()
	}
	t.mu.Unlock()
	out := pyval.NewList()
	for _, tr := range ts {
		out.Items = append(out.Items, tr.ShortDict())
	}
	return out
}

// Plain converts v as ExtendedJSONEncoder serializes it: datetimes become
// strings, timedeltas, dates and times dicts with their __type, objects
// their as_dict, anything else its repr.
func Plain(v any) (any, error) {
	s, err := pyval.JSONDumps(v, pyval.JSONOptions{Indent: -1, Default: extendedDefault})
	if err != nil {
		return nil, err
	}
	return pyval.FromJSON([]byte(s))
}

// extendedDefault is ExtendedJSONEncoder.default.
func extendedDefault(v any) (any, error) {
	switch x := v.(type) {
	case pyval.TimeDelta:
		return pyval.DictOf("__type", "<class 'datetime.timedelta'>", "total_seconds", x.TotalSeconds()), nil
	case pyval.DateTime:
		return x.IsoFormat("T"), nil
	case pyval.Date:
		return pyval.DictOf("__type", "<class 'datetime.date'>", "isoformat", x.PyStr()), nil
	case pyval.Time:
		return pyval.DictOf("__type", "<class 'datetime.time'>", "isoformat", x.PyStr()), nil
	case *pyval.Set:
		l := pyval.NewList()
		l.Items = x.Items()
		return l, nil
	}
	return pyval.DictOf("__type", "<class '"+pyval.QualName(v)+"'>", "repr", pyval.Repr(v)), nil
}

func (t *Traces) registerCommands(ws *wsapi.API) {
	domainField := schema.F(schema.Required("domain"), schema.In(domains...))
	item := schema.F(schema.Required("item_id"), schema.Str)
	run := schema.F(schema.Required("run_id"), schema.Str)
	keyOf := func(m *wsapi.Msg) string { return m.Str("domain") + "." + m.Str("item_id") }
	ws.Register(&wsapi.Command{Type: "trace/get", Admin: true, Fields: []schema.Field{domainField, item, run},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			tr := t.Get(keyOf(m), m.Str("run_id"))
			if tr == nil {
				c.SendError(m.ID, wsapi.ErrNotFound, "The trace could not be found")
				return nil
			}
			s, err := pyval.JSONDumps(wsapi.ResultMessage(m.ID, tr), pyval.JSONOptions{Indent: -1, EnsureASCII: true, Default: extendedDefault})
			if err != nil {
				return err
			}
			c.Send([]byte(s))
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "trace/list", Admin: true,
		Fields: []schema.Field{domainField, schema.F(schema.Optional("item_id"), schema.Str)},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			key := ""
			if m.Has("item_id") {
				key = keyOf(m)
			}
			c.SendResult(m.ID, t.List(m.Str("domain"), key))
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "trace/contexts", Admin: true,
		Fields: []schema.Field{schema.F(schema.Inclusive("domain", "id"), schema.In(domains...)),
			schema.F(schema.Inclusive("item_id", "id"), schema.Str)},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			key := ""
			if m.Has("item_id") {
				key = keyOf(m)
			}
			c.SendResult(m.ID, t.Contexts(key))
			return nil
		}})
	node := schema.F(schema.Required("node"), schema.Str)
	optRun := schema.F(schema.Optional("run_id"), schema.Str)
	ws.Register(&wsapi.Command{Type: "trace/debug/breakpoint/set", Admin: true, Fields: []schema.Field{domainField, item, node, optRun},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if t.engine.BreakpointSubscribers() == 0 {
				return &core.HomeAssistantError{Msg: "No breakpoint subscription"}
			}
			t.engine.BreakpointSet(keyOf(m), m.Str("run_id"), m.Str("node"))
			c.SendResult(m.ID, nil)
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "trace/debug/breakpoint/clear", Admin: true, Fields: []schema.Field{domainField, item, node, optRun},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			t.engine.BreakpointClear(keyOf(m), m.Str("run_id"), m.Str("node"))
			c.SendResult(m.ID, nil)
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "trace/debug/breakpoint/list", Admin: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			out := pyval.NewList()
			for _, b := range t.engine.BreakpointList() {
				d, item, _ := strings.Cut(b.Key, ".")
				out.Items = append(out.Items, pyval.DictOf("run_id", b.RunID, "node", b.Node, "domain", d, "item_id", item))
			}
			c.SendResult(m.ID, out)
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "trace/debug/breakpoint/subscribe", Admin: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			id := m.ID
			remove := t.engine.SubscribeBreakpoints(func(key, runID, node string) {
				d, item, _ := strings.Cut(key, ".")
				c.SendEvent(id, pyval.DictOf("domain", d, "item_id", item, "run_id", runID, "node", node))
			})
			c.Subscribe(id, func() {
				remove()
				if t.engine.BreakpointSubscribers() == 0 {
					t.engine.BreakpointClearAll()
					t.engine.ContinueAll()
				}
			})
			c.SendResult(id, nil)
			return nil
		}})
	debug := func(typ string, fn func(key, runID string)) {
		ws.Register(&wsapi.Command{Type: typ, Admin: true, Fields: []schema.Field{domainField, item, run},
			Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
				fn(keyOf(m), m.Str("run_id"))
				c.SendResult(m.ID, nil)
				return nil
			}})
	}
	debug("trace/debug/continue", t.engine.DebugContinue)
	debug("trace/debug/step", t.engine.DebugStep)
	debug("trace/debug/stop", t.engine.DebugStop)
}
