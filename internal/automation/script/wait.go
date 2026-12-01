package script

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// timeoutMsg is _TIMEOUT_MSG.
const timeoutMsg = "Timeout reached, abort script."

var errTimeout = errors.New("TimeoutError")

// timeoutSeconds is _get_timeout_seconds_from_action; nil without one.
func (r *run) timeoutSeconds() (*float64, error) {
	if _, ok := r.action.GetStr("timeout"); !ok {
		return nil, nil
	}
	d, err := r.posTimePeriod("timeout")
	if err != nil {
		return nil, err
	}
	s := d.TotalSeconds()
	return &s, nil
}

// handleTimeout is _async_handle_timeout.
func (r *run) handleTimeout(ctx context.Context, wait *pyval.Dict) error {
	r.vars.SetIn(wait, "remaining", 0.0)
	if c, ok := r.action.GetStr("continue_on_timeout"); ok && !pyval.Truthy(c) {
		r.log(slog.LevelInfo, timeoutMsg)
		trace.SetResult(ctx, "wait", wait, "timeout", true)
		return &abortScript{cause: errTimeout}
	}
	return nil
}

// waitTemplate is _async_step_wait_template.
func (r *run) waitTemplate(ctx context.Context) error {
	timeout, err := r.timeoutSeconds()
	if err != nil {
		return err
	}
	r.stepLog("wait template", timeout)
	var remaining any
	if timeout != nil {
		remaining = *timeout
	}
	wait := pyval.DictOf("remaining", remaining, "completed", false)
	r.vars.AssignParallelProtected("wait", wait)
	trace.SetResult(ctx, "wait", wait)
	v, _ := r.action.GetStr("wait_template")
	tpl := v.(*cv.Template)
	ok, err := condition.Template(tpl, r.vars.Map())
	if err != nil {
		return err
	}
	if ok {
		r.vars.SetIn(wait, "completed", true)
		r.changed()
		return nil
	}
	if timeout != nil && *timeout == 0 {
		r.changed()
		return r.handleTimeout(ctx, wait)
	}
	h := r.s.e.Hass
	futures := []*core.Future{r.stop}
	var timedOut *core.Future
	var deadline time.Time
	if timeout != nil {
		timedOut = core.NewFuture()
		dur := time.Duration(*timeout * float64(time.Second))
		deadline = h.Now().Add(dur)
		cancel := h.CallLater(dur, func(time.Time) { timedOut.Set() })
		defer cancel()
		futures = append(futures, timedOut)
	}
	done := core.NewFuture()
	futures = append(futures, done)
	// async_track_template: the action runs when the result turns true.
	tracker := tpl.Env().TrackTemplates(h, []template.TrackTemplate{{Src: tpl.Src, VarsFunc: r.vars.Map}}, false, template.RenderOptions{}, func(_ *core.Event, rs []template.TrackResult) {
		res := rs[0]
		if _, isErr := res.Result.(*template.Error); isErr {
			h.Log.Error("Error while processing template: "+tpl.Src, "err", res.Result, "logger", "homeassistant.helpers.event")
			return
		}
		if _, lastErr := res.Last.(*template.Error); (!lastErr && template.ResultAsBoolean(res.Last)) || !template.ResultAsBoolean(res.Result) {
			return
		}
		var rem any
		if timedOut != nil {
			rem = deadline.Sub(h.Now()).Seconds()
		}
		r.vars.SetIn(wait, "remaining", rem)
		r.vars.SetIn(wait, "completed", true)
		done.Set()
	})
	defer tracker.Remove()
	r.changed()
	h.Wait(ctx, futures...)
	if timedOut != nil && timedOut.Done() && !done.Done() && !r.stop.Done() {
		return r.handleTimeout(ctx, wait)
	}
	return nil
}

// waitForTrigger is _async_step_wait_for_trigger.
func (r *run) waitForTrigger(ctx context.Context) error {
	timeout, err := r.timeoutSeconds()
	if err != nil {
		return err
	}
	r.stepLog("wait for trigger", timeout)
	variables := r.vars.Map()
	var remaining any
	if timeout != nil {
		remaining = *timeout
	}
	wait := pyval.DictOf("remaining", remaining, "completed", false, "trigger", nil)
	r.vars.AssignParallelProtected("wait", wait)
	trace.SetResult(ctx, "wait", wait)
	if timeout != nil && *timeout == 0 {
		r.changed()
		return r.handleTimeout(ctx, wait)
	}
	h := r.s.e.Hass
	futures := []*core.Future{r.stop}
	var timedOut *core.Future
	var deadline time.Time
	if timeout != nil {
		timedOut = core.NewFuture()
		dur := time.Duration(*timeout * float64(time.Second))
		deadline = h.Now().Add(dur)
		cancel := h.CallLater(dur, func(time.Time) { timedOut.Set() })
		defer cancel()
		futures = append(futures, timedOut)
	}
	done := core.NewFuture()
	futures = append(futures, done)
	triggers, _ := r.action.GetStr("wait_for_trigger")
	remove, err := r.s.e.Trig.Initialize(triggers.(*pyval.List), func(vars *pyval.Dict, _ *core.Context) {
		var rem any
		if timedOut != nil {
			rem = deadline.Sub(h.Now()).Seconds()
		}
		trig, _ := vars.GetStr("trigger")
		r.vars.SetIn(wait, "remaining", rem)
		r.vars.SetIn(wait, "completed", true)
		r.vars.SetIn(wait, "trigger", trig)
		done.Set()
	}, r.s.Domain, r.s.Name, func(level slog.Level, msg string) { r.log(level, "%s", msg) }, variables)
	if err != nil {
		return err
	}
	if remove == nil {
		return nil
	}
	defer remove()
	r.changed()
	h.Wait(ctx, futures...)
	if timedOut != nil && timedOut.Done() && !done.Done() && !r.stop.Done() {
		return r.handleTimeout(ctx, wait)
	}
	return nil
}
