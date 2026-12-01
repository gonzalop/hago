package script

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// run is _ScriptRun (and _QueuedScriptRun when queued).
type run struct {
	s             *Script
	vars          *Variables
	hctx          *core.Context
	logExceptions bool
	step          int
	action        *pyval.Dict

	mu      sync.Mutex
	started bool
	stop    *core.Future
	stopped *core.Future

	conversationResponse any
	queued               bool
	lockAcquired         bool
}

func (r *run) isStarted() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.started
}

func (r *run) setConversationResp(v any) {
	r.mu.Lock()
	r.conversationResponse = v
	r.mu.Unlock()
}

func (r *run) getConversationResp() any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.conversationResponse
}

// changed is _ScriptRun._changed.
func (r *run) changed() {
	if !r.stop.Done() {
		r.s.changed()
	}
}

func (r *run) log(level slog.Level, format string, args ...any) { r.s.log(level, format, args...) }

// stepLog is _step_log.
func (r *run) stepLog(def string, timeout *float64) {
	a := aliasOr(r.action, def)
	r.s.setLastAction(&a)
	t := ""
	if timeout != nil {
		t = " (timeout: " + pyval.Str(secondsDelta(*timeout)) + ")"
	}
	r.log(slog.LevelDebug, "Executing step %s%s", a, t)
}

func secondsDelta(sec float64) pyval.TimeDelta {
	us := int64(sec*1e6 + 0.5)
	if sec < 0 {
		us = int64(sec*1e6 - 0.5)
	}
	return pyval.NewTimeDelta(0, 0, us)
}

// execute is _ScriptRun.async_run (with _QueuedScriptRun's lock).
func (r *run) execute(ctx context.Context) (*Result, error) {
	h := r.s.e.Hass
	if r.queued {
		if !r.s.queue.acquire(ctx, h, r.stop) {
			r.finish()
			return nil, ErrCancelled
		}
		r.lockAcquired = true
	}
	r.mu.Lock()
	r.started = true
	r.mu.Unlock()
	defer r.finish()
	level := slog.LevelDebug
	if r.s.topLevel {
		level = slog.LevelInfo
	}
	r.log(level, "Running %s", r.s.runningDescription)
	var response any
	finished := true
	for i, a := range r.s.Sequence {
		r.step, r.action = i, a
		if r.stop.Done() {
			trace.SetExecution(ctx, "cancelled", nil)
			finished = false
			break
		}
		if err := r.runStep(ctx, false); err != nil {
			finished = false
			var stop *stopScript
			switch {
			case errors.As(err, new(*abortScript)):
				trace.SetExecution(ctx, "aborted", nil)
				if !r.s.topLevel {
					return nil, err
				}
			case errors.As(err, new(conditionFail)):
				trace.SetExecution(ctx, "aborted", nil)
			case errors.As(err, &stop):
				trace.SetExecution(ctx, "finished", stop.response)
				if !r.s.topLevel {
					return nil, err
				}
				response = stop.response
				if stop.conversationResponse != Undefined {
					r.setConversationResp(stop.conversationResponse)
				}
			default:
				if !errors.Is(err, ErrCancelled) {
					trace.SetExecution(ctx, "error", nil)
				}
				return nil, err
			}
			break
		}
	}
	if finished {
		trace.SetExecution(ctx, "finished", nil)
	}
	return &Result{ConversationResponse: r.getConversationResp(), ServiceResponse: response, Variables: r.vars.Local()}, nil
}

// finish is _finish.
func (r *run) finish() {
	if r.lockAcquired {
		r.s.queue.release()
		r.lockAcquired = false
	}
	s := r.s
	s.mu.Lock()
	for i, x := range s.runs {
		if x == r {
			s.runs = append(s.runs[:i:i], s.runs[i+1:]...)
			break
		}
	}
	if len(s.runs) == 0 {
		s.lastAction = nil
	}
	s.mu.Unlock()
	r.changed()
	r.stopped.Set()
}

// actionTraceNodeMaxLen is ACTION_TRACE_NODE_MAX_LEN.
const actionTraceNodeMaxLen = 20

// runStep is _async_step.
func (r *run) runStep(ctx context.Context, logExceptions bool) (err error) {
	continueOnError := false
	if v, ok := r.action.GetStr("continue_on_error"); ok {
		continueOnError = pyval.Truthy(v)
	}
	ctx, el := r.traceAction(trace.WithPath(ctx, strconv.Itoa(r.step)))
	defer func() { traceActionExit(el, err) }()
	if r.stop.Done() {
		return nil
	}
	action := cv.DetermineAction(r.action)
	if e, ok := r.action.GetStr("enabled"); ok {
		enabled := e
		if t, isTpl := e.(*cv.Template); isTpl {
			out, err := t.Render(r.vars.Map())
			if err != nil {
				if herr := r.handleException(el, err, continueOnError, r.logExceptions || logExceptions); herr != nil {
					return herr
				}
			} else {
				enabled = out
			}
		}
		if !pyval.Truthy(enabled) {
			r.log(slog.LevelDebug, "Skipped disabled step %s", aliasOr(r.action, action))
			trace.SetResult(ctx, "enabled", false)
			return nil
		}
	}
	err = r.dispatch(ctx, action)
	if err != nil {
		err = r.handleException(el, err, continueOnError, r.logExceptions || logExceptions)
	}
	if el != nil {
		el.UpdateVariables(ctx, r.vars.NonParallel())
	}
	return err
}

// traceAction is trace_action's enter: the step's element, pushed on the
// returned context, and its breakpoint.
func (r *run) traceAction(ctx context.Context) (context.Context, *trace.Element) {
	if trace.Current(ctx) == nil {
		return ctx, nil
	}
	path := trace.Path(ctx)
	el := trace.NewElement(ctx, r.vars.NonParallel(), path)
	trace.Append(ctx, el, actionTraceNodeMaxLen)
	ctx = trace.Push(ctx, el)
	if id := trace.GetID(ctx); id != nil && r.s.e.debug.hasBreakpoint(id.Key, id.RunID, path) {
		r.s.e.debug.pause(ctx, r.s.e.Hass, id.Key, id.RunID, path, r.stop)
	}
	return ctx, el
}

// traceActionExit is trace_action's exit: the error the step raised.
func traceActionExit(el *trace.Element, err error) {
	if el == nil || err == nil {
		return
	}
	switch x := err.(type) {
	case *abortScript:
		if x.cause != nil {
			el.SetError(x.cause)
		} else {
			el.SetError(x)
		}
	case conditionFail:
		el.SetError(nil)
	case *stopScript:
	default:
		if !errors.Is(err, ErrCancelled) {
			el.SetError(err)
		}
	}
}

func (r *run) dispatch(ctx context.Context, action string) error {
	switch action {
	case cv.ActionCallService:
		return r.callService(ctx)
	case cv.ActionCondition:
		return r.condition(ctx)
	case cv.ActionChoose:
		return r.choose(ctx)
	case cv.ActionIf:
		return r.ifStep(ctx)
	case cv.ActionParallel:
		return r.parallel(ctx)
	case cv.ActionRepeat:
		return r.repeat(ctx)
	case cv.ActionWaitTemplate:
		return r.waitTemplate(ctx)
	case cv.ActionWaitForTrigger:
		return r.waitForTrigger(ctx)
	case cv.ActionDelay:
		return r.delay(ctx)
	case cv.ActionDevice:
		return r.deviceAction(ctx)
	case cv.ActionEvent:
		return r.event(ctx)
	case cv.ActionScene:
		return r.scene(ctx)
	case cv.ActionSequence:
		return r.sequence(ctx)
	case cv.ActionSetConversationResponse:
		return r.setConversationResponse(ctx)
	case cv.ActionStop:
		return r.stopAction(ctx)
	case cv.ActionVariables:
		return r.variables()
	}
	return &core.HomeAssistantError{Msg: "hago does not run " + action + " actions yet"}
}

func (r *run) deviceAction(ctx context.Context) error {
	r.stepLog("device automation", nil)
	fn := r.s.e.Validators.RunDevice
	if fn == nil {
		return &core.HomeAssistantError{Msg: "hago does not run device actions yet"}
	}
	return r.long(ctx, func(ctx context.Context) error {
		return fn(ctx, r.action, r.vars.Map(), r.hctx)
	})
}

// handleException is _handle_exception: nil when the run continues, the
// error marked on the step's trace element.
func (r *run) handleException(el *trace.Element, err error, continueOnError, logExceptions bool) error {
	if errors.Is(err, ErrCancelled) {
		return err
	}
	if !isHalt(err) && logExceptions {
		r.logException(err)
	}
	if !continueOnError {
		return err
	}
	if _, ok := err.(*stopScript); ok {
		return err
	}
	if isConfigurationError(err) || !isHomeAssistantError(err) {
		return err
	}
	el.SetError(err)
	return nil
}

// logException is _log_exception.
func (r *run) logException(err error) {
	desc, level := "Error", slog.LevelError
	switch err.(type) {
	case *schema.Invalid:
		desc = "Invalid data"
	case *template.Error:
		desc = "Error rendering template"
	case *core.Unauthorized:
		desc = "Unauthorized"
	case *core.ServiceNotFound:
		desc = "Service not found"
	default:
		if !isHomeAssistantError(err) {
			desc = "Unexpected error"
		}
	}
	r.log(level, "Error executing script. %s for %s at pos %d: %s", desc, cv.DetermineAction(r.action), r.step+1, err)
}

// long is _async_run_long_action: fn runs on its own goroutine and a stop
// interrupts the wait with ErrCancelled.
func (r *run) long(ctx context.Context, fn func(ctx context.Context) error) error {
	h := r.s.e.Hass
	done := core.NewFuture()
	var err error
	sc := &cancelScope{}
	lctx, cancel := context.WithCancel(context.WithValue(ctx, scopeKey{}, sc))
	defer cancel()
	h.Go(lctx, func(ctx context.Context) {
		err = fn(ctx)
		done.Set()
	})
	if h.Wait(ctx, r.stop, done) == 0 && !done.Done() {
		// long_task.cancel(): the runs started by fn stop now, before
		// any timer can wake them.
		sc.cancel()
		return ErrCancelled
	}
	return err
}

type scopeKey struct{}

// cancelScope collects the stop futures of the script runs started under
// a long action, so cancelling it stops them synchronously.
type cancelScope struct {
	mu        sync.Mutex
	stops     []*core.Future
	cancelled bool
}

// add registers stop; it is set at once when the scope is cancelled.
func (c *cancelScope) add(stop *core.Future) {
	c.mu.Lock()
	cancelled := c.cancelled
	if !cancelled {
		c.stops = append(c.stops, stop)
	}
	c.mu.Unlock()
	if cancelled {
		stop.Set()
	}
}

func (c *cancelScope) cancel() {
	c.mu.Lock()
	c.cancelled = true
	stops := c.stops
	c.stops = nil
	c.mu.Unlock()
	for _, s := range stops {
		s.Set()
	}
}

// runScript is _async_run_script.
func (r *run) runScript(ctx context.Context, sub *Script, parallel bool) error {
	if !sub.enabled {
		r.log(slog.LevelInfo, "Skipping disabled script: %s", sub.Name)
		trace.SetResult(ctx, "enabled", false)
		return nil
	}
	var res *Result
	err := r.long(ctx, func(ctx context.Context) error {
		var err error
		res, err = sub.run(ctx, nil, r.vars.EnterScope(parallel), r.hctx, nil)
		return err
	})
	if err != nil {
		return err
	}
	if res != nil && res.ConversationResponse != Undefined {
		r.setConversationResp(res.ConversationResponse)
	}
	return nil
}

func (r *run) stopAction(ctx context.Context) error {
	stop, _ := r.action.GetStr("stop")
	isErr, ok := r.action.GetStr("error")
	if !ok {
		isErr = false
	}
	trace.SetResult(ctx, "stop", stop, "error", isErr)
	msg := pyval.Str(stop)
	if pyval.Truthy(isErr) {
		r.log(slog.LevelInfo, "Error script sequence: %s", msg)
		return &abortScript{msg: msg}
	}
	r.log(slog.LevelInfo, "Stop script sequence: %s", msg)
	var response any
	if rv, ok := r.action.GetStr("response_variable"); ok {
		v, found := r.vars.Get(rv.(string))
		if !found {
			return &abortScript{msg: fmt.Sprintf("Response variable '%s' is not defined", rv), cause: keyError{rv}}
		}
		response = v
	}
	return &stopScript{msg: msg, response: response, conversationResponse: r.getConversationResp()}
}

func (r *run) variables() error {
	r.stepLog("assigning variables", nil)
	v, _ := r.action.GetStr("variables")
	out, err := v.(*cv.ScriptVariables).SimpleRender(r.vars.Map())
	if err != nil {
		return err
	}
	r.vars.Update(out)
	return nil
}

func (r *run) setConversationResponse(ctx context.Context) error {
	r.stepLog("setting conversation response", nil)
	v, _ := r.action.GetStr("set_conversation_response")
	var resp any
	if t, ok := v.(*cv.Template); ok {
		out, err := t.RenderString(r.vars.Map())
		if err != nil {
			return err
		}
		resp = out
	}
	r.setConversationResp(resp)
	trace.SetResult(ctx, "conversation_response", resp)
	return nil
}

func (r *run) event(ctx context.Context) error {
	name, _ := r.action.GetStr("event")
	r.stepLog(aliasOr(r.action, pyval.Str(name)), nil)
	data := pyval.NewDict()
	for _, key := range []string{"event_data", "event_data_template"} {
		conf, ok := r.action.GetStr(key)
		if !ok {
			continue
		}
		out, err := cv.RenderComplex(conf, r.vars.Map(), false)
		if err != nil {
			r.log(slog.LevelError, "Error rendering event data template: %s", err)
			continue
		}
		if d, ok := out.(*pyval.Dict); ok {
			for i := range d.Len() {
				k, x := d.At(i)
				_ = data.Set(k, x)
			}
		}
	}
	trace.SetResult(ctx, "event", name, "event_data", data)
	return r.s.e.Hass.Bus.Fire(pyval.Str(name), data, core.OriginLocal, r.hctx)
}

func (r *run) scene(ctx context.Context) error {
	r.stepLog("activate scene", nil)
	sc, _ := r.action.GetStr("scene")
	trace.SetResult(ctx, "scene", sc)
	_, err := r.s.e.Hass.Services.Call(ctx, "scene", "turn_on", pyval.DictOf("entity_id", sc),
		core.CallOptions{Blocking: true, Context: r.hctx})
	return err
}

// posTimePeriod is _get_pos_time_period_template.
func (r *run) posTimePeriod(key string) (pyval.TimeDelta, error) {
	conf, _ := r.action.GetStr(key)
	out, err := cv.RenderComplex(conf, r.vars.Map(), false)
	if err == nil {
		out, err = cv.PositiveTimePeriod(out)
	}
	if err != nil {
		r.log(slog.LevelError, "Error rendering %s %s template: %s", r.s.Name, key, err)
		return pyval.TimeDelta{}, &abortScript{cause: err}
	}
	return out.(pyval.TimeDelta), nil
}

func (r *run) delay(ctx context.Context) error {
	d, err := r.posTimePeriod("delay")
	if err != nil {
		return err
	}
	r.stepLog("delay "+pyval.Str(d), nil)
	r.changed()
	dur := d.Duration()
	delay := d.TotalSeconds()
	if dur <= 0 {
		trace.SetResult(ctx, "delay", delay, "done", true)
		return nil
	}
	trace.SetResult(ctx, "delay", delay, "done", false)
	h := r.s.e.Hass
	timeout := core.NewFuture()
	cancel := h.CallLater(dur, func(time.Time) { timeout.Set() })
	defer cancel()
	h.Wait(ctx, r.stop, timeout)
	if timeout.Done() {
		trace.SetResult(ctx, "delay", delay, "done", true)
	}
	return nil
}
