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

// TrackResult is TrackTemplateResult: a new result of a tracked template.
// Result and Last are rendered values or *Error; Last is nil on the first
// result. Listeners is Tracker.Listeners at the time of the result.
type TrackResult struct {
	Last, Result any
	Listeners    *pyval.Dict
}

// Tracker is TrackTemplateResultInfo for one template
// (async_track_template_result): it re-renders the template when a state
// its last render read changes, once a minute when it read the clock, and
// on Refresh, and calls the action when the result changes.
// shortcut: one template per tracker and no super template; template
// entities (stage 3.5) will need several.
type Tracker struct {
	hass   *core.Hass
	env    *Env
	src    string
	vars   map[string]any
	opts   RenderOptions
	action func(*core.Event, TrackResult)

	mu      sync.Mutex
	removed bool
	info    *RenderInfo
	last    any
	hasLast bool
	// lastTriggered and rateTimer are KeyedRateLimit.
	lastTriggered time.Time
	rateTimer     func()
	// all, entities and domains are the TrackStates the state_changed
	// listener matches.
	all        bool
	entities   map[string]bool
	domains    map[string]bool
	timeCancel func()
	unlisten   func()
}

// Track starts tracking src. The first render only sets up the listeners
// (an error is logged through o.Log, or the hass log); the first result
// reaches the action on Refresh. The action runs with the tracker locked:
// it must not call the tracker.
func (e *Env) Track(h *core.Hass, src string, vars map[string]any, o RenderOptions, action func(*core.Event, TrackResult)) *Tracker {
	o.ParseResult = true
	t := &Tracker{hass: h, env: e, src: src, vars: vars, opts: o, action: action}
	t.mu.Lock()
	t.info, _ = e.RenderToInfo(src, vars, o)
	if err := t.info.Err; err != nil {
		if o.Log != nil {
			o.Log(slog.LevelError, err.Error())
		} else {
			h.Log.Error("Error while processing template: "+src, "err", err)
		}
	}
	t.setTrackStates(false)
	t.updateTimeListener()
	t.mu.Unlock()
	t.unlisten, _ = h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) { t.refresh(ev, false) }, t.wants)
	return t
}

// Refresh re-renders the template (async_refresh).
func (t *Tracker) Refresh() { t.refresh(nil, false) }

// Remove stops tracking (async_remove).
func (t *Tracker) Remove() {
	t.mu.Lock()
	t.removed = true
	t.cancelRateTimer()
	if t.timeCancel != nil {
		t.timeCancel()
		t.timeCancel = nil
	}
	unlisten := t.unlisten
	t.mu.Unlock()
	if unlisten != nil {
		unlisten()
	}
}

// listeners is TrackTemplateResultInfo.listeners.
func (t *Tracker) listeners() *pyval.Dict {
	list := func(m map[string]bool) *pyval.List {
		l := pyval.NewList()
		for _, k := range slices.Sorted(maps.Keys(m)) {
			l.Items = append(l.Items, k)
		}
		return l
	}
	return pyval.DictOf("all", t.all, "entities", list(t.entities), "domains", list(t.domains), "time", t.timeCancel != nil)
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

// refresh is _refresh; replayed is set when a rate-limited event is
// replayed.
func (t *Tracker) refresh(ev *core.Event, replayed bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.removed {
		return
	}
	now := t.hass.Now()
	if ev != nil && !replayed {
		now = ev.TimeFired
	}
	rendered, changed := t.renderIfReady(ev, now)
	if !rendered {
		return
	}
	t.updateTimeListener()
	t.setTrackStates(t.rateTimer != nil)
	if !changed {
		return
	}
	last := t.last
	t.last, t.hasLast = t.result(), true
	t.action(ev, TrackResult{Last: last, Result: t.last, Listeners: t.listeners()})
}

func (t *Tracker) result() any {
	if t.info.Err != nil {
		return t.info.Err
	}
	return t.info.Result
}

// renderIfReady is _render_template_if_ready: rendered is false when the
// event does not concern the template; a rate-limited event defers the
// render and reports rendered only when it started the timer.
func (t *Tracker) renderIfReady(ev *core.Event, now time.Time) (rendered, changed bool) {
	if ev != nil {
		if !t.triggersRerender(ev) {
			return false, false
		}
		hadTimer := t.rateTimer != nil
		if t.rateLimited(ev, now) {
			return !hadTimer, false
		}
	}
	t.cancelRateTimer()
	t.lastTriggered = now
	t.info, _ = t.env.RenderToInfo(t.src, t.vars, t.opts)
	if !t.hasLast {
		return true, true
	}
	res := t.result()
	_, lastErr := t.last.(*Error)
	if _, isErr := res.(*Error); isErr || lastErr {
		return true, !(isErr && lastErr)
	}
	return true, !pyval.Equal(res, t.last)
}

// triggersRerender is _event_triggers_rerender.
func (t *Tracker) triggersRerender(ev *core.Event) bool {
	id := entityIDOf(ev.Data)
	if t.info.Filter(id) {
		return true
	}
	newState, _ := ev.Data.GetStr("new_state")
	oldState, _ := ev.Data.GetStr("old_state")
	if newState != nil && oldState != nil {
		return false
	}
	return t.info.FilterLifecycle(id)
}

// rateLimited is KeyedRateLimit.async_schedule_action with
// _rate_limit_for_event: it reports whether the render must wait, and
// schedules the replay of ev when no timer is pending.
func (t *Tracker) rateLimited(ev *core.Event, now time.Time) bool {
	rate := t.info.RateLimit
	if t.info.Entities[entityIDOf(ev.Data)] {
		rate = 0 // entities the template names are never rate limited
	}
	if rate == 0 || t.lastTriggered.IsZero() {
		return false
	}
	next := t.lastTriggered.Add(rate)
	if !next.After(now) {
		t.cancelRateTimer()
		return false
	}
	if t.rateTimer == nil {
		t.rateTimer = t.hass.CallLater(next.Sub(now), func(time.Time) { t.refresh(ev, true) })
	}
	return true
}

func (t *Tracker) cancelRateTimer() {
	if t.rateTimer != nil {
		t.rateTimer()
		t.rateTimer = nil
	}
}

// setTrackStates is _render_infos_to_track_states; suppress drops the
// domains and all states while rate limited
// (_suppress_domain_all_in_render_info).
func (t *Tracker) setTrackStates(suppress bool) {
	i := t.info
	if !suppress && (i.AllStates || i.AllStatesLifecycle) {
		t.all, t.entities, t.domains = true, nil, nil
		return
	}
	t.all, t.entities, t.domains = false, i.Entities, map[string]bool{}
	if !suppress {
		maps.Copy(t.domains, i.Domains)
		maps.Copy(t.domains, i.DomainsLifecycle)
	}
}

// updateTimeListener is _setup_time_listener: templates that read the
// clock re-render at the start of every minute.
func (t *Tracker) updateTimeListener() {
	if !t.info.HasTime {
		if t.timeCancel != nil {
			t.timeCancel()
			t.timeCancel = nil
		}
		return
	}
	if t.timeCancel == nil {
		t.timeCancel, _ = t.hass.TrackTimeChange(nil, nil, 0, false, func(time.Time) { t.refresh(nil, false) })
	}
}
