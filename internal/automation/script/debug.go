package script

import (
	"context"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/core"
)

// RunIDAny and NodeAny are the breakpoint wildcards (RUN_ID_ANY, NODE_ANY).
const (
	RunIDAny = "*"
	NodeAny  = "*"
)

// Breakpoint is a breakpoint_list entry.
type Breakpoint struct{ Key, RunID, Node string }

// debugger is DATA_SCRIPT_BREAKPOINTS and the debug signals
// (SCRIPT_BREAKPOINT_HIT, SCRIPT_DEBUG_CONTINUE_STOP,
// SCRIPT_DEBUG_CONTINUE_ALL). Keys and run ids keep insertion order as
// HA's dicts do; nodes are sets in HA.
type debugger struct {
	mu      sync.Mutex
	bps     []*keyBreakpoints
	hitSubs map[int]func(key, runID, node string)
	waiters map[int]*waiter
	nextID  int
}

type keyBreakpoints struct {
	key  string
	runs []*runBreakpoints
}

type runBreakpoints struct {
	runID string
	nodes []string
}

type waiter struct {
	key, runID string
	resume     func(stop bool)
}

func newDebugger() *debugger {
	return &debugger{hitSubs: map[int]func(string, string, string){}, waiters: map[int]*waiter{}}
}

func (d *debugger) runLocked(key, runID string, create bool) *runBreakpoints {
	var kb *keyBreakpoints
	for _, k := range d.bps {
		if k.key == key {
			kb = k
			break
		}
	}
	if kb == nil {
		if !create {
			return nil
		}
		kb = &keyBreakpoints{key: key}
		d.bps = append(d.bps, kb)
	}
	for _, r := range kb.runs {
		if r.runID == runID {
			return r
		}
	}
	if !create {
		return nil
	}
	r := &runBreakpoints{runID: runID}
	kb.runs = append(kb.runs, r)
	return r
}

// BreakpointSet is breakpoint_set; an empty run id is any run.
func (e *Engine) BreakpointSet(key, runID, node string) {
	if runID == "" {
		runID = RunIDAny
	}
	d := e.debug
	d.mu.Lock()
	defer d.mu.Unlock()
	r := d.runLocked(key, runID, true)
	if !slices.Contains(r.nodes, node) {
		r.nodes = append(r.nodes, node)
	}
}

// BreakpointClear is breakpoint_clear.
func (e *Engine) BreakpointClear(key, runID, node string) {
	if runID == "" {
		runID = RunIDAny
	}
	d := e.debug
	d.mu.Lock()
	defer d.mu.Unlock()
	if r := d.runLocked(key, runID, false); r != nil {
		if i := slices.Index(r.nodes, node); i >= 0 {
			r.nodes = slices.Delete(r.nodes, i, i+1)
		}
	}
}

// BreakpointClearAll is breakpoint_clear_all.
func (e *Engine) BreakpointClearAll() {
	e.debug.mu.Lock()
	e.debug.bps = nil
	e.debug.mu.Unlock()
}

// BreakpointList is breakpoint_list.
func (e *Engine) BreakpointList() []Breakpoint {
	d := e.debug
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []Breakpoint
	for _, k := range d.bps {
		for _, r := range k.runs {
			for _, n := range r.nodes {
				out = append(out, Breakpoint{k.key, r.runID, n})
			}
		}
	}
	return out
}

// hasBreakpoint is trace_action's breakpoint test.
func (d *debugger) hasBreakpoint(key, runID, path string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, id := range []string{runID, RunIDAny} {
		if r := d.runLocked(key, id, false); r != nil && (slices.Contains(r.nodes, path) || slices.Contains(r.nodes, NodeAny)) {
			return true
		}
	}
	return false
}

// SubscribeBreakpoints connects to SCRIPT_BREAKPOINT_HIT; the returned
// function disconnects. Hits are delivered synchronously.
func (e *Engine) SubscribeBreakpoints(fn func(key, runID, node string)) func() {
	d := e.debug
	d.mu.Lock()
	id := d.nextID
	d.nextID++
	d.hitSubs[id] = fn
	d.mu.Unlock()
	return func() {
		d.mu.Lock()
		delete(d.hitSubs, id)
		d.mu.Unlock()
	}
}

// BreakpointSubscribers is the number of SCRIPT_BREAKPOINT_HIT listeners.
func (e *Engine) BreakpointSubscribers() int {
	e.debug.mu.Lock()
	defer e.debug.mu.Unlock()
	return len(e.debug.hitSubs)
}

// resume sends SCRIPT_DEBUG_CONTINUE_STOP for key/runID ("" key for
// SCRIPT_DEBUG_CONTINUE_ALL).
func (d *debugger) resume(key, runID string, stop bool) {
	d.mu.Lock()
	var ws []*waiter
	ids := make([]int, 0, len(d.waiters))
	for id := range d.waiters {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if w := d.waiters[id]; key == "" || (w.key == key && w.runID == runID) {
			ws = append(ws, w)
		}
	}
	d.mu.Unlock()
	for _, w := range ws {
		w.resume(stop)
	}
}

// ContinueAll is async_dispatcher_send(SCRIPT_DEBUG_CONTINUE_ALL).
func (e *Engine) ContinueAll() { e.debug.resume("", "", false) }

// DebugContinue is debug_continue.
func (e *Engine) DebugContinue(key, runID string) {
	e.BreakpointClear(key, runID, NodeAny)
	e.debug.resume(key, runID, false)
}

// DebugStep is debug_step.
func (e *Engine) DebugStep(key, runID string) {
	e.BreakpointSet(key, runID, NodeAny)
	e.debug.resume(key, runID, false)
}

// DebugStop is debug_stop.
func (e *Engine) DebugStop(key, runID string) { e.debug.resume(key, runID, true) }

// pause is trace_action's breakpoint: SCRIPT_BREAKPOINT_HIT is sent and
// the run waits for a continue or stop (or its own stop).
func (d *debugger) pause(ctx context.Context, h *core.Hass, key, runID, node string, stop *core.Future) {
	d.mu.Lock()
	subs := make([]int, 0, len(d.hitSubs))
	for id := range d.hitSubs {
		subs = append(subs, id)
	}
	slices.Sort(subs)
	fns := make([]func(string, string, string), len(subs))
	for i, id := range subs {
		fns[i] = d.hitSubs[id]
	}
	done := core.NewFuture()
	wid := d.nextID
	d.nextID++
	d.waiters[wid] = &waiter{key: key, runID: runID, resume: func(s bool) {
		if s {
			stop.Set()
		}
		done.Set()
	}}
	d.mu.Unlock()
	for _, fn := range fns {
		fn(key, runID, node)
	}
	h.Wait(ctx, stop, done)
	d.mu.Lock()
	delete(d.waiters, wid)
	d.mu.Unlock()
}
