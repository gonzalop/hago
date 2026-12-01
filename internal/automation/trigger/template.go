package trigger

import (
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// attachTemplate is the template platform's async_attach_trigger.
func attachTemplate(e *Env, config *pyval.Dict, action Action, info *Info) (func(), error) {
	h := e.Hass
	tpl := config.Value("value_template").(*cv.Template)
	timeDelta := config.Value("for")
	vars := info.variables()
	var mu sync.Mutex
	var delayCancel func()
	var delayGen uint64
	closed := false
	armed := false
	if out, err := tpl.Render(vars); err != nil {
		h.Log.Warn("Error initializing 'template' trigger for '"+info.Name+"': "+err.Error(), "logger", loggerTemplate)
	} else if !template.ResultAsBoolean(out) {
		armed = true
	}
	listener := func(ev *core.Event, res template.TrackResult) {
		if err, ok := res.Result.(*template.Error); ok {
			h.Log.Warn("Error evaluating 'template' trigger for '"+info.Name+"': "+err.Error(), "logger", loggerTemplate)
			return
		}
		mu.Lock()
		if delayCancel != nil {
			delayCancel()
			delayCancel = nil
			delayGen++
		}
		if closed {
			mu.Unlock()
			return
		}
		if !template.ResultAsBoolean(res.Result) {
			armed = true
			mu.Unlock()
			return
		}
		if !armed {
			mu.Unlock()
			return
		}
		armed = false
		mu.Unlock()
		var entityID, from, to any
		var ctx *core.Context
		description := "time change or manual update via template"
		if ev != nil {
			entityID = ev.Data.Value("entity_id")
			from = stateValue(stateOf(ev.Data, "old_state"))
			if st := stateOf(ev.Data, "new_state"); st != nil {
				to, ctx = st, st.Context
			}
			if entityID != nil {
				description = pyval.Str(entityID) + " via template"
			}
		}
		forValue := timeDelta
		callAction := func() {
			t := pyval.DictOf("platform", "template", "entity_id", entityID, "from_state", from, "to_state", to)
			for i := range info.Data.Len() {
				k, v := info.Data.At(i)
				_ = t.Set(k, v)
			}
			_ = t.Set("for", forValue)
			_ = t.Set("description", description)
			action(pyval.DictOf("trigger", t), ctx)
		}
		if !pyval.Truthy(timeDelta) {
			callAction()
			return
		}
		pv := withTrigger(vars, pyval.DictOf("platform", "template", "entity_id", entityID, "from_state", from, "to_state", to))
		p, err := renderPeriod(timeDelta, pv)
		if err != nil {
			h.Log.Error("Error rendering '"+info.Name+"' for template: "+err.Error(), "logger", loggerTemplate)
			return
		}
		forValue = p
		mu.Lock()
		if closed {
			mu.Unlock()
			return
		}
		if delayCancel != nil {
			delayCancel()
		}
		delayGen++
		gen := delayGen
		delayCancel = h.CallLater(p.Duration(), func(time.Time) {
			mu.Lock()
			if closed || gen != delayGen {
				mu.Unlock()
				return
			}
			delayCancel = nil
			mu.Unlock()
			callAction()
		})
		mu.Unlock()
	}
	tracker := tpl.Env().Track(h, tpl.Src, vars, template.RenderOptions{}, listener)
	return func() {
		tracker.Remove()
		mu.Lock()
		closed = true
		delayGen++
		cancel := delayCancel
		delayCancel = nil
		mu.Unlock()
		if cancel != nil {
			cancel()
		}
	}, nil
}

// trackSameState is async_track_same_state: action runs after period
// unless check reports a change of one of entityIDs first.
func trackSameState(h *core.Hass, period pyval.TimeDelta, action func(), check func(id string, from, to *core.State) bool, entityIDs []string) func() {
	var mu sync.Mutex
	var removeTimer, removeListen func()
	done := false
	clearAll := func() {
		mu.Lock()
		done = true
		t, l := removeTimer, removeListen
		removeTimer, removeListen = nil, nil
		mu.Unlock()
		if l != nil {
			l()
		}
		if t != nil {
			t()
		}
	}
	mu.Lock()
	defer mu.Unlock()
	removeTimer = h.CallLater(period.Duration(), func(time.Time) {
		mu.Lock()
		if done {
			mu.Unlock()
			return
		}
		done = true
		removeTimer = nil
		l := removeListen
		removeListen = nil
		mu.Unlock()
		if l != nil {
			l()
		}
		action()
	})
	removeListen = h.TrackStateChangeEvent(entityIDs, func(ev *core.Event) {
		if !check(pyval.Str(ev.Data.Value("entity_id")), stateOf(ev.Data, "old_state"), stateOf(ev.Data, "new_state")) {
			clearAll()
		}
	})
	return clearAll
}
