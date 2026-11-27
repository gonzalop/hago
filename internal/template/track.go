package template

import (
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// TrackTemplate is TrackTemplate: a template and the variables it renders
// with. VarsFunc, when set, supplies fresh variables before every render
// instead of Vars. OnRender, when set, runs before every render (a template
// entity counts renders for its log messages); Repr, when set, names the
// template in error logs.
type TrackTemplate struct {
	Src      string
	Vars     map[string]any
	VarsFunc func() map[string]any
	OnRender func()
	Repr     func() string
}

// TrackResult is TrackTemplateResult: a new result of the tracked
// template Index. Result and Last are rendered values or *Error; Last is
// nil on the first result. Listeners is Tracker.Listeners at the time of
// the result.
type TrackResult struct {
	Index        int
	Last, Result any
	Listeners    *pyval.Dict
}

// delivery is one call of the action.
type delivery struct {
	ev      *core.Event
	updates []TrackResult
}

// Tracker is TrackTemplateResultInfo (async_track_template_result): it
// re-renders a template when a state its last render read changes, once a
// minute when it read the clock, and on Refresh, and calls the action with
// the templates whose result changed. With a super template, the first
// template gates the others: they render only while it renders true.
//
// The action runs without the tracker lock, one call at a time and in
// order; a refresh caused by the action (a state it writes) is delivered
// after the action returns.
type Tracker struct {
	hass   *core.Hass
	env    *Env
	tts    []TrackTemplate
	super  bool
	opts   RenderOptions
	action func(*core.Event, []TrackResult)

	mu      sync.Mutex
	removed bool
	info    []*RenderInfo // nil until the template renders
	last    []any
	hasLast []bool
	// lastTriggered and rateTimer are KeyedRateLimit.
	lastTriggered []time.Time
	rateTimer     []func()
	timeCancel    []func()
	// all, entities and domains are the TrackStates the state_changed
	// listener matches.
	all        bool
	entities   map[string]bool
	domains    map[string]bool
	unlisten   func()
	pending    []delivery
	delivering bool
}

// Track tracks one template; see TrackTemplates.
func (e *Env) Track(h *core.Hass, src string, vars map[string]any, o RenderOptions, action func(*core.Event, TrackResult)) *Tracker {
	return e.TrackTemplates(h, []TrackTemplate{{Src: src, Vars: vars}}, false, o, func(ev *core.Event, rs []TrackResult) {
		action(ev, rs[0])
	})
}

// TrackTemplates starts tracking tts (async_track_template_result). The
// first render only sets up the listeners (an error is logged through
// o.Log, or the hass log); the first results reach the action on Refresh.
func (e *Env) TrackTemplates(h *core.Hass, tts []TrackTemplate, super bool, o RenderOptions, action func(*core.Event, []TrackResult)) *Tracker {
	o.ParseResult = true
	n := len(tts)
	t := &Tracker{hass: h, env: e, tts: tts, super: super && n > 0, opts: o, action: action,
		info: make([]*RenderInfo, n), last: make([]any, n), hasLast: make([]bool, n),
		lastTriggered: make([]time.Time, n), rateTimer: make([]func(), n), timeCancel: make([]func(), n)}
	t.mu.Lock()
	block := false
	if t.super {
		t.render(0)
		if res := t.result(0); res != nil && !superTrue(res) {
			block = true
		}
	}
	for i := range tts {
		if block || (t.super && i == 0) {
			continue
		}
		t.render(i)
		if err := t.info[i].Err; err != nil {
			if o.Log != nil {
				o.Log(slog.LevelError, err.Error())
			} else {
				name := tts[i].Src
				if tts[i].Repr != nil {
					name = tts[i].Repr()
				}
				h.Log.Error("Error while processing template: "+name, "err", err)
			}
		}
	}
	t.setTrackStates()
	for i := range tts {
		t.setupTimeListener(i)
	}
	t.mu.Unlock()
	t.unlisten, _ = h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) { t.refresh(ev, nil, false) }, t.wants)
	return t
}

func (t *Tracker) render(i int) {
	if f := t.tts[i].OnRender; f != nil {
		f()
	}
	vars := t.tts[i].Vars
	if f := t.tts[i].VarsFunc; f != nil {
		vars = f()
	}
	t.info[i], _ = t.env.RenderToInfo(t.tts[i].Src, vars, t.opts)
}

// superTrue is _super_template_as_boolean.
func superTrue(res any) bool {
	if _, ok := res.(*Error); ok {
		return true
	}
	return ResultAsBoolean(res)
}

// Refresh re-renders the templates (async_refresh).
func (t *Tracker) Refresh() { t.refresh(nil, nil, false) }

// Remove stops tracking (async_remove).
func (t *Tracker) Remove() {
	t.mu.Lock()
	t.removed = true
	for i := range t.tts {
		t.cancelRateTimer(i)
		if t.timeCancel[i] != nil {
			t.timeCancel[i]()
			t.timeCancel[i] = nil
		}
	}
	unlisten := t.unlisten
	t.mu.Unlock()
	if unlisten != nil {
		unlisten()
	}
}

// Listeners is TrackTemplateResultInfo.listeners.
func (t *Tracker) Listeners() *pyval.Dict {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.listeners()
}

func (t *Tracker) listeners() *pyval.Dict {
	list := func(m map[string]bool) *pyval.List {
		l := pyval.NewList()
		for _, k := range slices.Sorted(maps.Keys(m)) {
			l.Items = append(l.Items, k)
		}
		return l
	}
	hasTime := slices.ContainsFunc(t.timeCancel, func(f func()) bool { return f != nil })
	return pyval.DictOf("all", t.all, "entities", list(t.entities), "domains", list(t.domains), "time", hasTime)
}

// wants is the state_changed filter: the union of HA's all, entities and
// domains listeners.
func (t *Tracker) wants(d *pyval.Dict) bool {
	id := entityIDOf(d)
	domain, _, _ := strings.Cut(id, ".")
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.removed && (t.all || t.entities[id] || t.domains[domain])
}

func entityIDOf(d *pyval.Dict) string {
	v, _ := d.GetStr("entity_id")
	s, _ := v.(string)
	return strings.ToLower(s)
}

// refresh is _refresh: only is the templates to consider (nil for all);
// replayed is set when a rate-limited event is replayed.
func (t *Tracker) refresh(ev *core.Event, only []int, replayed bool) {
	t.mu.Lock()
	if t.removed {
		t.mu.Unlock()
		return
	}
	now := t.hass.Now()
	if ev != nil && !replayed {
		now = ev.TimeFired
	}
	var updates []TrackResult
	infoChanged := false
	apply := func(i int, rendered bool, res *TrackResult) {
		if !rendered {
			return
		}
		infoChanged = true
		t.setupTimeListener(i)
		if res != nil {
			updates = append(updates, *res)
		}
	}
	block := false
	if t.super {
		rendered, res := t.renderIfReady(0, ev, now)
		apply(0, rendered, res)
		superResult := t.last[0]
		if !t.hasLast[0] {
			superResult = nil
		}
		if res != nil {
			superResult = res.Result
		}
		if superResult != nil && !superTrue(superResult) {
			block = true
		}
		if res != nil && !superTrue(res.Last) && superTrue(res.Result) {
			// Super template changed from not True to True: re-render
			// every template.
			ev, only = nil, nil
		}
	}
	if !block {
		for i := range t.tts {
			if (t.super && i == 0) || (only != nil && !slices.Contains(only, i)) {
				continue
			}
			rendered, res := t.renderIfReady(i, ev, now)
			apply(i, rendered, res)
		}
	}
	if infoChanged {
		t.setTrackStates()
	}
	if len(updates) == 0 {
		t.mu.Unlock()
		return
	}
	listeners := t.listeners()
	for j := range updates {
		u := &updates[j]
		t.last[u.Index], t.hasLast[u.Index] = u.Result, true
		u.Listeners = listeners
	}
	t.pending = append(t.pending, delivery{ev, updates})
	if t.delivering {
		t.mu.Unlock()
		return
	}
	t.deliver()
}

// deliver calls the action with the pending results, in order, until
// there are none; mu is held on entry and released on return. A refresh
// the action causes queues its results for this loop.
func (t *Tracker) deliver() {
	t.delivering = true
	done := false
	defer func() {
		if !done { // the action panicked
			t.mu.Lock()
			t.delivering, t.pending = false, nil
			t.mu.Unlock()
		}
	}()
	for len(t.pending) > 0 && !t.removed {
		d := t.pending[0]
		t.pending = t.pending[1:]
		t.mu.Unlock()
		t.action(d.ev, d.updates)
		t.mu.Lock()
	}
	t.delivering, t.pending, done = false, nil, true
	t.mu.Unlock()
}

func (t *Tracker) result(i int) any {
	if t.info[i].Err != nil {
		return t.info[i].Err
	}
	return t.info[i].Result
}

// renderIfReady is _render_template_if_ready: rendered is false when the
// event does not concern the template; a rate-limited event defers the
// render and reports rendered only when it started the timer. res is set
// when the result changed.
func (t *Tracker) renderIfReady(i int, ev *core.Event, now time.Time) (rendered bool, res *TrackResult) {
	if ev != nil {
		if t.info[i] == nil || !triggersRerender(t.info[i], ev) {
			return false, nil
		}
		hadTimer := t.rateTimer[i] != nil
		if t.rateLimited(i, ev, now) {
			return !hadTimer, nil
		}
	}
	t.cancelRateTimer(i)
	t.lastTriggered[i] = now
	t.render(i)
	r := t.result(i)
	if t.hasLast[i] {
		_, lastErr := t.last[i].(*Error)
		_, isErr := r.(*Error)
		if (isErr && lastErr) || (!isErr && !lastErr && pyval.Equal(r, t.last[i])) {
			return true, nil
		}
	}
	return true, &TrackResult{Index: i, Last: t.last[i], Result: r}
}

// triggersRerender is _event_triggers_rerender.
func triggersRerender(info *RenderInfo, ev *core.Event) bool {
	id := entityIDOf(ev.Data)
	if info.Filter(id) {
		return true
	}
	newState, _ := ev.Data.GetStr("new_state")
	oldState, _ := ev.Data.GetStr("old_state")
	if newState != nil && oldState != nil {
		return false
	}
	return info.FilterLifecycle(id)
}

// rateLimited is KeyedRateLimit.async_schedule_action with
// _rate_limit_for_event: it reports whether the render must wait, and
// schedules the replay of ev when no timer is pending.
func (t *Tracker) rateLimited(i int, ev *core.Event, now time.Time) bool {
	rate := t.info[i].RateLimit
	if t.info[i].Entities[entityIDOf(ev.Data)] {
		rate = 0 // entities the template names are never rate limited
	}
	if rate == 0 || t.lastTriggered[i].IsZero() {
		return false
	}
	next := t.lastTriggered[i].Add(rate)
	if !next.After(now) {
		t.cancelRateTimer(i)
		return false
	}
	if t.rateTimer[i] == nil {
		t.rateTimer[i] = t.hass.CallLater(next.Sub(now), func(time.Time) { t.refresh(ev, []int{i}, true) })
	}
	return true
}

func (t *Tracker) cancelRateTimer(i int) {
	if t.rateTimer[i] != nil {
		t.rateTimer[i]()
		t.rateTimer[i] = nil
	}
}

// setTrackStates is _render_infos_to_track_states; the domains and all
// states of a rate-limited template are dropped
// (_suppress_domain_all_in_render_info).
func (t *Tracker) setTrackStates() {
	t.all, t.entities, t.domains = false, map[string]bool{}, map[string]bool{}
	for i, info := range t.info {
		if info == nil {
			continue
		}
		suppress := t.rateTimer[i] != nil
		if !suppress && (info.AllStates || info.AllStatesLifecycle) {
			t.all, t.entities, t.domains = true, nil, nil
			return
		}
		maps.Copy(t.entities, info.Entities)
		if !suppress {
			maps.Copy(t.domains, info.Domains)
			maps.Copy(t.domains, info.DomainsLifecycle)
		}
	}
}

// setupTimeListener is _setup_time_listener: templates that read the
// clock re-render at the start of every minute.
func (t *Tracker) setupTimeListener(i int) {
	if t.info[i] == nil || !t.info[i].HasTime {
		if t.timeCancel[i] != nil {
			t.timeCancel[i]()
			t.timeCancel[i] = nil
		}
		return
	}
	if t.timeCancel[i] == nil {
		only := []int{i}
		for j, tt := range t.tts {
			if j != i && tt.Src == t.tts[i].Src {
				only = append(only, j)
			}
		}
		t.timeCancel[i], _ = t.hass.TrackTimeChange(nil, nil, 0, false, func(time.Time) { t.refresh(nil, only, false) })
	}
}
