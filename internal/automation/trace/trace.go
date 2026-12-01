// Package trace is helpers/trace: the step-level trace of a script or
// automation run.
//
// HA keeps the trace in context variables; here it travels in a
// context.Context. The trace, the stop reason and the trace id are
// shared by every goroutine of a run (as asyncio tasks share the objects
// their copied context holds). The config path and the element stack are
// immutable values of the context. The last variables snapshot
// (variables_cv) is a cell that Fork copies where HA starts a task, so
// what a nested run sets does not leak back to its caller.
//
// shortcut: template variable warnings are logged but not recorded as the
// element's template_errors (nor is suppress_template_error_logging
// ported). Values the trace shares with a running script (the wait dict)
// are read without the run's variables lock when a trace is serialized.
package trace

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
)

// Element is TraceElement. Its methods are no-ops on a nil element.
type Element struct {
	mu           sync.Mutex
	path         string
	timestamp    time.Time
	childKey     string
	childRunID   string
	err          error
	result       *pyval.Dict
	vars         *pyval.Dict
	last         *pyval.Dict
	reuseByChild bool
}

// Path is the element's path.
func (e *Element) Path() string { return e.path }

// SetChildID is set_child_id: the trace of a nested script run.
func (e *Element) SetChildID(key, runID string) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.childKey, e.childRunID = key, runID
	e.mu.Unlock()
}

// SetError is set_error; nil clears it.
func (e *Element) SetError(err error) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.err = err
	e.mu.Unlock()
}

// SetResult is set_result: kv are key, value pairs.
func (e *Element) SetResult(kv ...any) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.result = pyval.DictOf(kv...)
	e.mu.Unlock()
}

// UpdateResult is update_result.
func (e *Element) UpdateResult(kv ...any) {
	if e == nil {
		return
	}
	e.mu.Lock()
	if e.result == nil {
		e.result = pyval.NewDict()
	} else {
		e.result = e.result.Copy()
	}
	for i := 0; i+1 < len(kv); i += 2 {
		_ = e.result.Set(kv[i], kv[i+1])
	}
	e.mu.Unlock()
}

// SetReuseByChild marks the element for the condition evaluated by the
// step (reuse_by_child).
func (e *Element) SetReuseByChild() {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.reuseByChild = true
	e.mu.Unlock()
}

// takeReuse clears reuse_by_child and reports whether it was set.
func (e *Element) takeReuse() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	r := e.reuseByChild
	e.reuseByChild = false
	return r
}

// UpdateVariables is update_variables: the variables changed since the
// previous element, compared by value (the values are shared, as in HA).
func (e *Element) UpdateVariables(ctx context.Context, variables *pyval.Dict) {
	if e == nil {
		return
	}
	var snapshot *pyval.Dict
	if variables != nil {
		snapshot = variables.Copy()
	} else {
		snapshot = pyval.NewDict()
	}
	if st := from(ctx); st != nil {
		st.vars.set(snapshot)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	last := e.last
	changed := pyval.NewDict()
	for i := range snapshot.Len() {
		k, v := snapshot.At(i)
		if last != nil {
			if old, ok := last.Get(k); ok && pyval.Equal(old, v) {
				continue
			}
		}
		_ = changed.Set(k, v)
	}
	e.vars = changed
}

// finish is TraceElement.finish.
func (e *Element) finish() {
	e.mu.Lock()
	e.last = nil
	e.mu.Unlock()
}

// ErrorText is str(ex) or the class name of an exception without a
// message.
func ErrorText(err error) string {
	if s := err.Error(); s != "" {
		return s
	}
	if c, ok := err.(interface{ PyClass() string }); ok {
		return c.PyClass()
	}
	return "Exception"
}

// AsDict is as_dict.
func (e *Element) AsDict() *pyval.Dict {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := pyval.DictOf("path", e.path, "timestamp", pyval.FromInstant(e.timestamp, dtutil.Zone(time.UTC)))
	if e.childKey != "" {
		domain, item, _ := strings.Cut(e.childKey, ".")
		_ = out.Set("child_id", pyval.DictOf("domain", domain, "item_id", item, "run_id", e.childRunID))
	}
	if e.vars != nil && e.vars.Len() > 0 {
		_ = out.Set("changed_variables", e.vars)
	}
	if e.err != nil {
		_ = out.Set("error", ErrorText(e.err))
	}
	if e.result != nil {
		_ = out.Set("result", e.result)
	}
	return out
}

// Trace is the trace of a run: elements by path, in first-append order.
type Trace struct {
	mu    sync.Mutex
	paths []string
	elems map[string][]*Element
}

func newTrace() *Trace { return &Trace{elems: map[string][]*Element{}} }

// append is trace_append_element: with maxlen > 0 the oldest element of
// the path goes when it has that many.
func (t *Trace) append(e *Element, maxlen int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	list, ok := t.elems[e.path]
	if !ok {
		t.paths = append(t.paths, e.path)
	}
	if maxlen > 0 && len(list) >= maxlen {
		copy(list, list[len(list)-maxlen+1:])
		clear(list[maxlen:])
		list = list[:maxlen]
		list[maxlen-1] = e
		t.elems[e.path] = list
		return
	}
	t.elems[e.path] = append(list, e)
}

// LastPath is the path appended first last (list(trace)[-1]); "" when
// empty.
func (t *Trace) LastPath() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.paths) == 0 {
		return ""
	}
	return t.paths[len(t.paths)-1]
}

// Empty reports whether nothing was appended.
func (t *Trace) Empty() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.paths) == 0
}

// AsDict is the trace as as_extended_dict sends it: path to the
// elements' as_dict.
func (t *Trace) AsDict() *pyval.Dict {
	t.mu.Lock()
	paths := append([]string(nil), t.paths...)
	elems := make([][]*Element, len(paths))
	for i, p := range paths {
		elems[i] = append([]*Element(nil), t.elems[p]...)
	}
	t.mu.Unlock()
	out := pyval.NewDict()
	for i, p := range paths {
		l := pyval.NewList()
		for _, e := range elems[i] {
			l.Items = append(l.Items, e.AsDict())
		}
		_ = out.Set(p, l)
	}
	return out
}

func (t *Trace) finish() {
	t.mu.Lock()
	var all []*Element
	for _, l := range t.elems {
		all = append(all, l...)
	}
	t.mu.Unlock()
	for _, e := range all {
		e.finish()
	}
}

// ID is a trace id: the trace's key (domain.item_id) and run id.
type ID struct{ Key, RunID string }

// StopReason is why the run ended (script_execution) and its response.
type StopReason struct {
	mu        sync.Mutex
	execution *string
	response  any
}

// Execution returns the reason; nil when unset.
func (s *StopReason) Execution() *string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.execution
}

// cell holds variables_cv.
type cell struct {
	mu sync.Mutex
	v  *pyval.Dict
}

func (c *cell) get() *pyval.Dict {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.v
}

func (c *cell) set(v *pyval.Dict) {
	c.mu.Lock()
	c.v = v
	c.mu.Unlock()
}

// frame is one level of the element stack (trace_stack_cv).
type frame struct {
	el *Element
	up *frame
}

// state is what the context carries.
type state struct {
	trace *Trace
	path  []string
	stack *frame
	vars  *cell
	id    *ID
	stop  *StopReason
	now   func() time.Time
}

type key struct{}

func from(ctx context.Context) *state {
	st, _ := ctx.Value(key{}).(*state)
	return st
}

func with(ctx context.Context, st *state) context.Context { return context.WithValue(ctx, key{}, st) }

// Clear is trace_get(clear=True): a fresh trace for the run, keeping the
// trace id. now is the clock of the timestamps.
func Clear(ctx context.Context, now func() time.Time) (context.Context, *Trace) {
	var id *ID
	if st := from(ctx); st != nil {
		id = st.id
	}
	t := newTrace()
	return with(ctx, &state{trace: t, vars: &cell{}, id: id, stop: &StopReason{}, now: now}), t
}

// Current is trace_get(clear=False): nil without a trace.
func Current(ctx context.Context) *Trace {
	if st := from(ctx); st != nil {
		return st.trace
	}
	return nil
}

// SetID is trace_id_set. A context without a trace gets an empty one.
func SetID(ctx context.Context, id ID, now func() time.Time) context.Context {
	st := from(ctx)
	if st == nil {
		st = &state{trace: newTrace(), vars: &cell{}, now: now}
	} else {
		c := *st
		st = &c
	}
	st.id = &id
	return with(ctx, st)
}

// GetID is trace_id_get: nil without one.
func GetID(ctx context.Context) *ID {
	if st := from(ctx); st != nil {
		return st.id
	}
	return nil
}

// WithPath is trace_path: the context deeper in the config tree.
func WithPath(ctx context.Context, parts ...string) context.Context {
	st := from(ctx)
	if st == nil {
		return ctx
	}
	c := *st
	c.path = append(append(make([]string, 0, len(st.path)+len(parts)), st.path...), parts...)
	return with(ctx, &c)
}

// Path is trace_path_get.
func Path(ctx context.Context) string {
	if st := from(ctx); st != nil {
		return strings.Join(st.path, "/")
	}
	return ""
}

// Fork copies the last variables snapshot, as starting an asyncio task
// copies the context.
func Fork(ctx context.Context) context.Context {
	st := from(ctx)
	if st == nil {
		return ctx
	}
	c := *st
	c.vars = &cell{v: st.vars.get()}
	return with(ctx, &c)
}

// Carry returns dst with src's trace state (forked), for work HA starts
// as a new task from src.
func Carry(dst, src context.Context) context.Context {
	if st := from(src); st != nil {
		return Fork(with(dst, st))
	}
	return dst
}

// NewElement is TraceElement(variables, path): its changed variables are
// those that differ from the previous element's. nil without a trace.
func NewElement(ctx context.Context, variables *pyval.Dict, path string) *Element {
	st := from(ctx)
	if st == nil {
		return nil
	}
	e := &Element{path: path, timestamp: st.now(), last: st.vars.get()}
	e.UpdateVariables(ctx, variables)
	return e
}

// Append is trace_append_element (maxlen 0 for none).
func Append(ctx context.Context, e *Element, maxlen int) {
	if st := from(ctx); st != nil && e != nil {
		st.trace.append(e, maxlen)
	}
}

// Push is trace_stack_push.
func Push(ctx context.Context, e *Element) context.Context {
	st := from(ctx)
	if st == nil || e == nil {
		return ctx
	}
	c := *st
	c.stack = &frame{el: e, up: st.stack}
	return with(ctx, &c)
}

// Top is trace_stack_top: nil when empty.
func Top(ctx context.Context) *Element {
	if st := from(ctx); st != nil && st.stack != nil {
		return st.stack.el
	}
	return nil
}

// SetResult is trace_set_result on the top element.
func SetResult(ctx context.Context, kv ...any) { Top(ctx).SetResult(kv...) }

// UpdateResult is trace_update_result on the top element.
func UpdateResult(ctx context.Context, kv ...any) { Top(ctx).UpdateResult(kv...) }

// SetChildID is trace_set_child_id on the top element.
func SetChildID(ctx context.Context, key, runID string) { Top(ctx).SetChildID(key, runID) }

// SetExecution is script_execution_set.
func SetExecution(ctx context.Context, reason string, response any) {
	st := from(ctx)
	if st == nil || st.stop == nil {
		return
	}
	st.stop.mu.Lock()
	st.stop.execution = &reason
	st.stop.response = response
	st.stop.mu.Unlock()
}

// Stop is the run's stop reason; nil without a trace.
func Stop(ctx context.Context) *StopReason {
	if st := from(ctx); st != nil {
		return st.stop
	}
	return nil
}

// Condition is trace_condition: the element a condition check records
// its result on, pushed on the returned context. The element of a
// condition step is reused (reuse_by_child) instead of making a new one.
// Call done with the check's error when it ends.
func Condition(ctx context.Context, variables *pyval.Dict) (context.Context, *Element) {
	if top := Top(ctx); top.takeReuse() {
		return ctx, top
	}
	e := NewElement(ctx, variables, Path(ctx))
	if e == nil {
		return ctx, nil
	}
	Append(ctx, e, 0)
	return Push(ctx, e), e
}

// ConditionDone is trace_condition's exit: an error is recorded.
func ConditionDone(e *Element, err error) {
	if err != nil {
		e.SetError(err)
	}
}

// Finish is ActionTrace.finished on the trace's elements.
func (t *Trace) Finish() { t.finish() }
