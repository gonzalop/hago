// Package script is helpers/script.py: running a validated action
// sequence with Home Assistant's run modes, variable scopes, error
// handling and log messages.
//
// Each run executes on the goroutine that calls Run; waits (delays,
// service calls, nested scripts) park on futures so a stop interrupts
// them, and so core.Hass.BlockTillDone can tell when runs are idle.
package script

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/slug"
)

// Run modes (SCRIPT_MODE_*).
const (
	ModeParallel = "parallel"
	ModeQueued   = "queued"
	ModeRestart  = "restart"
	ModeSingle   = "single"
)

// Defaults of make_script_schema.
const (
	DefaultMax         = 10
	DefaultMaxExceeded = "WARNING"
)

// levelCritical is logging.CRITICAL as a slog level.
const levelCritical = slog.LevelError + 4

// logSeverity is logger.LOGSEVERITY as slog levels.
var logSeverity = map[string]slog.Level{
	"CRITICAL": levelCritical, "FATAL": levelCritical, "ERROR": slog.LevelError, "WARNING": slog.LevelWarn,
	"WARN": slog.LevelWarn, "INFO": slog.LevelInfo, "DEBUG": slog.LevelDebug, "NOTSET": slog.LevelDebug - 4,
}

// Engine is what scripts of one instance share: the instance, the
// validators, the entity registry and the running top-level scripts.
type Engine struct {
	Hass *core.Hass
	CV   *cv.V
	// Entities resolves entity registry ids in targets; nil skips it.
	Entities *registry.EntityRegistry
	// Validators validate the nested trigger and device blocks of actions.
	Validators Validators
	// Cond validates and makes conditions.
	Cond *condition.Env
	// Trig validates and attaches triggers.
	Trig *trigger.Env

	mu             sync.Mutex
	config         condition.Config
	manager        *entity.Manager
	scripts        map[*Script]bool // top-level scripts: started before shutdown
	debug          *debugger
	runsDisallowed atomic.Bool
	shutdownGrace  time.Duration
}

// NewEngine returns the engine of h. Scripts started before shutdown are
// stopped on homeassistant_stop (_async_stop_scripts_at_shutdown); scripts
// started after shutdown are stopped after 60s and new runs refused.
func NewEngine(h *core.Hass, v *cv.V, entities *registry.EntityRegistry) *Engine {
	e := &Engine{
		Hass:          h,
		CV:            v,
		Entities:      entities,
		scripts:       map[*Script]bool{},
		debug:         newDebugger(),
		shutdownGrace: 60 * time.Second,
	}
	e.Cond = &condition.Env{Hass: h, Entities: e.entities, Config: e.coreConfig, Manager: e.entityManager}
	e.Trig = &trigger.Env{Hass: h, Cond: e.Cond, CV: e.validatorsCV}
	h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) {
		afterFunc := func(d time.Duration, f func()) func() bool {
			if h.Timers != nil {
				return h.Timers.AfterFunc(d, f)
			}
			return time.AfterFunc(d, f).Stop
		}
		cancelTimer := afterFunc(e.shutdownGrace, func() {
			e.runsDisallowed.Store(true)
			e.mu.Lock()
			var late []*Script
			var names []string
			for s := range e.scripts {
				if s.IsRunning() {
					late = append(late, s)
					names = append(names, s.Name)
				}
			}
			e.mu.Unlock()
			if len(late) > 0 {
				h.Log.Warn("Stopping scripts running too long after shutdown: " + strings.Join(names, ", "))
				for _, s := range late {
					h.Go(context.Background(), func(ctx context.Context) { s.Stop(ctx) })
				}
			}
		})
		h.Bus.ListenOnce(core.EventHomeAssistantClose, func(*core.Event) {
			cancelTimer()
		})
		e.mu.Lock()
		var running []*Script
		for s, before := range e.scripts {
			if before && s.IsRunning() {
				running = append(running, s)
			}
		}
		e.mu.Unlock()
		for _, s := range running {
			h.Go(context.Background(), func(ctx context.Context) { s.Stop(ctx) })
		}
	})
	return e
}

var shared sync.Map // *core.Hass -> *Engine

// Shared returns the engine of h, made on first use (without an entity
// registry until SetEntities).
func Shared(h *core.Hass) *Engine {
	if e, ok := shared.Load(h); ok {
		return e.(*Engine)
	}
	e, _ := shared.LoadOrStore(h, NewEngine(h, nil, nil))
	return e.(*Engine)
}

// SetEntities sets the entity registry targets resolve ids with.
func (e *Engine) SetEntities(r *registry.EntityRegistry) {
	e.mu.Lock()
	e.Entities = r
	e.mu.Unlock()
}

// SetManager sets the entity manager triggers and conditions resolve
// targets with.
func (e *Engine) SetManager(m *entity.Manager) {
	e.mu.Lock()
	e.manager = m
	e.mu.Unlock()
}

func (e *Engine) entityManager() *entity.Manager {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.manager
}

// SetCV sets the validators trigger blocks compile templates with.
func (e *Engine) SetCV(v *cv.V) {
	e.mu.Lock()
	e.CV = v
	e.mu.Unlock()
}

func (e *Engine) validatorsCV() *cv.V {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.CV
}

// SetConfig sets the core config conditions read the location and time
// zone from.
func (e *Engine) SetConfig(c condition.Config) {
	e.mu.Lock()
	e.config = c
	e.mu.Unlock()
}

func (e *Engine) coreConfig() condition.Config {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.config
}

func (e *Engine) entities() *registry.EntityRegistry {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.Entities
}

// Options are the keyword arguments of Script.
type Options struct {
	// Logger is the logger name; default homeassistant.helpers.script.<slug(name)>.
	Logger string
	// RunningDescription is used in "Running <description>"; default "<domain> script".
	RunningDescription string
	// ChangeListener runs when the script's state changes.
	ChangeListener func()
	// NoLogExceptions is log_exceptions=False.
	NoLogExceptions bool
	// Mode is the run mode (single when empty); Max is max_runs (DefaultMax
	// when 0); MaxExceeded is a LOGSEVERITY name or SILENT.
	Mode        string
	Max         int
	MaxExceeded string
	// Variables are the script's variables, rendered at each top-level run.
	Variables *cv.ScriptVariables

	notTopLevel bool
	disabled    bool
}

// Script is a script: a validated sequence and its runs.
type Script struct {
	e        *Engine
	Sequence []*pyval.Dict
	Name     string
	Domain   string
	uniqueID string

	runningDescription string
	logger             string
	logExceptions      bool
	mode               string
	maxRuns            int
	maxExceeded        string
	topLevel           bool
	enabled            bool
	variables          *cv.ScriptVariables

	mu             sync.Mutex
	changeListener func()
	runs           []*run
	lastAction     *string
	lastTriggered  time.Time
	unloaded       bool
	queue          queueLock
	steps          map[int]*stepData                 // the prepared nested scripts of steps
	conditions     map[*pyval.Dict]condition.Checker // _condition_cache
}

var scriptIDs struct {
	sync.Mutex
	n int
}

// New is Script(hass, sequence, name, domain, ...). sequence must be
// validated (cv.SCRIPT_SCHEMA plus Engine.ValidateActions).
func (e *Engine) New(sequence *pyval.List, name, domain string, o Options) *Script {
	scriptIDs.Lock()
	scriptIDs.n++
	n := scriptIDs.n
	scriptIDs.Unlock()
	s := &Script{
		e: e, Name: name, Domain: domain, uniqueID: fmt.Sprintf("%s.%s-%d", domain, name, n),
		runningDescription: o.RunningDescription, logger: o.Logger, logExceptions: !o.NoLogExceptions,
		mode: o.Mode, maxRuns: o.Max, maxExceeded: o.MaxExceeded, topLevel: !o.notTopLevel,
		enabled: !o.disabled, variables: o.Variables, changeListener: o.ChangeListener,
		steps: map[int]*stepData{},
	}
	if sequence != nil {
		for _, a := range sequence.Items {
			s.Sequence = append(s.Sequence, a.(*pyval.Dict))
		}
	}
	if s.runningDescription == "" {
		s.runningDescription = domain + " script"
	}
	if s.logger == "" {
		s.logger = "homeassistant.helpers.script." + slug.Slugify(name, "_")
	}
	if s.mode == "" {
		s.mode = ModeSingle
	}
	if s.maxRuns == 0 {
		s.maxRuns = DefaultMax
	}
	if s.maxExceeded == "" {
		s.maxExceeded = DefaultMaxExceeded
	}
	if s.topLevel {
		e.mu.Lock()
		e.scripts[s] = e.Hass.State() != core.StateStopping
		e.mu.Unlock()
	}
	return s
}

// SetChangeListener replaces the change listener.
func (s *Script) SetChangeListener(f func()) {
	s.mu.Lock()
	s.changeListener = f
	s.mu.Unlock()
}

// IsRunning is is_running.
func (s *Script) IsRunning() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runs) > 0
}

// Runs is runs: the number of current runs.
func (s *Script) Runs() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.runs)
}

// SupportsMax is supports_max.
func (s *Script) SupportsMax() bool { return s.mode == ModeParallel || s.mode == ModeQueued }

// Mode returns the run mode.
func (s *Script) Mode() string { return s.mode }

// Max returns the maximum number of runs.
func (s *Script) Max() int { return s.maxRuns }

// LastAction is last_action (nil for None).
func (s *Script) LastAction() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastAction
}

// LastTriggered is last_triggered (zero for None).
func (s *Script) LastTriggered() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastTriggered
}

func (s *Script) setLastAction(a *string) {
	s.mu.Lock()
	s.lastAction = a
	s.mu.Unlock()
}

func (s *Script) changed() {
	s.mu.Lock()
	f := s.changeListener
	s.mu.Unlock()
	if f != nil {
		f()
	}
}

// log is Script._log: "<name>: <msg>" on the script's logger.
func (s *Script) log(level slog.Level, format string, args ...any) {
	msg := s.Name + ": " + format
	if len(args) > 0 {
		msg = s.Name + ": " + fmt.Sprintf(format, args...)
	}
	s.mu.Lock()
	logger := s.logger
	s.mu.Unlock()
	s.e.Hass.Log.Log(context.Background(), level, msg, "logger", logger)
}

// Result is ScriptRunResult.
type Result struct {
	// ConversationResponse is Undefined when no action set it.
	ConversationResponse any
	ServiceResponse      any
	Variables            *pyval.Dict
}

// Undefined is the Undefined marker of a conversation response.
var Undefined = undefined{}

type undefined struct{}

type stackKey struct{}

func stackOf(ctx context.Context) []string {
	st, _ := ctx.Value(stackKey{}).([]string)
	return st
}

// RuntimeError is a RuntimeError raised by Run.
type RuntimeError struct{ Msg string }

func (e *RuntimeError) Error() string { return e.Msg }

// Run is Script.async_run: it returns when the run ends; nil when the run
// mode refused it. vars are the run variables. startedAction, if set, is
// called once the run is accepted. Cancelling ctx stops the run.
func (s *Script) Run(ctx context.Context, vars *pyval.Dict, hctx *core.Context, startedAction func()) (*Result, error) {
	return s.run(ctx, vars, nil, hctx, startedAction)
}

func (s *Script) run(ctx context.Context, runVars *pyval.Dict, scope *Variables, hctx *core.Context, startedAction func()) (*Result, error) {
	s.mu.Lock()
	unloaded := s.unloaded
	s.mu.Unlock()
	if unloaded {
		return nil, &RuntimeError{fmt.Sprintf("Cannot run script '%s' after it has been unloaded", s.Name)}
	}
	if s.e.runsDisallowed.Load() {
		s.log(slog.LevelInfo, "Home Assistant is shutting down, starting script blocked")
		return nil, nil
	}
	if hctx == nil {
		s.log(slog.LevelWarn, "Running script requires passing in a context")
		hctx = core.NewContext("", "")
	}
	if s.IsRunning() {
		if s.mode == ModeSingle {
			if s.maxExceeded != "SILENT" {
				s.log(logSeverity[s.maxExceeded], "Already running")
			}
			trace.SetExecution(ctx, "failed_single", nil)
			return nil, nil
		}
		if s.mode != ModeRestart && s.Runs() >= s.maxRuns {
			if s.maxExceeded != "SILENT" {
				s.log(logSeverity[s.maxExceeded], "Maximum number of runs exceeded")
			}
			trace.SetExecution(ctx, "failed_max_runs", nil)
			return nil, nil
		}
	}
	var variables *Variables
	if s.topLevel {
		if s.variables != nil {
			rendered, err := s.variables.Render(runVars, false)
			if err != nil {
				s.log(slog.LevelError, "Error rendering variables: %s", err)
				return nil, err
			}
			runVars = rendered
		}
		variables = NewVariables(runVars)
		variables.Set("context", hctx)
	} else {
		variables = scope
	}
	stack := stackOf(ctx)
	if (s.mode == ModeRestart || s.mode == ModeQueued) && slices.Contains(stack, s.uniqueID) {
		trace.SetExecution(ctx, "disallowed_recursion_detected", nil)
		lines := make([]string, len(stack))
		for i, id := range stack {
			lines[i] = "- " + strings.SplitN(id, "-", 2)[0]
		}
		s.log(slog.LevelWarn, "Disallowed recursion detected, %s tried to start %s.%s which is already running in the current execution path; Traceback (most recent call last):\n%s",
			strings.SplitN(stack[len(stack)-1], "-", 2)[0], s.Domain, s.Name, strings.Join(lines, "\n"))
		return nil, nil
	}
	r := &run{s: s, vars: variables, hctx: hctx, logExceptions: s.logExceptions, step: -1,
		stop: core.NewFuture(), stopped: core.NewFuture(), conversationResponse: Undefined, queued: s.mode == ModeQueued}
	s.mu.Lock()
	if s.unloaded {
		s.mu.Unlock()
		return nil, &RuntimeError{fmt.Sprintf("Cannot run script '%s' after it has been unloaded", s.Name)}
	}
	existing := len(s.runs) > 0
	if existing {
		if s.mode == ModeSingle {
			s.mu.Unlock()
			if s.maxExceeded != "SILENT" {
				s.log(logSeverity[s.maxExceeded], "Already running")
			}
			trace.SetExecution(ctx, "failed_single", nil)
			return nil, nil
		}
		if s.mode != ModeRestart && len(s.runs) >= s.maxRuns {
			s.mu.Unlock()
			if s.maxExceeded != "SILENT" {
				s.log(logSeverity[s.maxExceeded], "Maximum number of runs exceeded")
			}
			trace.SetExecution(ctx, "failed_max_runs", nil)
			return nil, nil
		}
	}
	s.runs = append(s.runs, r)
	s.mu.Unlock()
	if s.mode == ModeRestart && existing {
		s.log(slog.LevelInfo, "Restarting")
		s.stop(ctx, true, r)
	}
	if startedAction != nil {
		startedAction()
	}
	s.mu.Lock()
	s.lastTriggered = s.e.Hass.Now()
	s.mu.Unlock()
	s.changed()
	if sc, ok := ctx.Value(scopeKey{}).(*cancelScope); ok {
		sc.add(r.stop)
	}
	stopOnCancel := context.AfterFunc(ctx, func() { r.stop.Set() })
	defer stopOnCancel()
	// create_eager_task(run.async_run()) copies the context.
	runCtx := trace.Fork(context.WithValue(ctx, stackKey{}, append(slices.Clone(stack), s.uniqueID)))
	res, err := r.execute(runCtx)
	if ctx.Err() != nil {
		s.changed()
		return nil, ErrCancelled
	}
	return res, err
}

// Stop is async_stop: it stops every run and waits for them to end.
func (s *Script) Stop(ctx context.Context) { s.stop(ctx, true, nil) }

// StopNoUpdate is async_stop(update_state=False).
func (s *Script) StopNoUpdate(ctx context.Context) { s.stop(ctx, false, nil) }

func (s *Script) stop(ctx context.Context, updateState bool, spare *run) {
	s.mu.Lock()
	var runs []*run
	for _, r := range s.runs {
		if r != spare {
			runs = append(runs, r)
		}
	}
	s.mu.Unlock()
	if len(runs) == 0 {
		return
	}
	for _, r := range runs {
		r.stop.Set()
	}
	for _, r := range runs {
		if r.isStarted() {
			s.e.Hass.Wait(ctx, r.stopped)
		}
	}
	if updateState {
		s.changed()
	}
}

// Unload is async_unload: new runs are refused and running ones stopped.
func (s *Script) Unload(ctx context.Context) {
	s.mu.Lock()
	if s.unloaded {
		s.mu.Unlock()
		return
	}
	s.unloaded = true
	s.mu.Unlock()
	s.Stop(ctx)
	s.unload()
}

func (s *Script) unload() {
	s.mu.Lock()
	s.unloaded = true
	steps := s.steps
	s.steps = map[int]*stepData{}
	conds := s.conditions
	s.conditions = nil
	s.mu.Unlock()
	for _, c := range conds {
		condition.Unload(c)
	}
	if s.topLevel {
		s.e.mu.Lock()
		delete(s.e.scripts, s)
		s.e.mu.Unlock()
	}
	for _, d := range steps {
		for _, l := range d.conds {
			for _, c := range l {
				condition.Unload(c)
			}
		}
		for _, sub := range d.scripts {
			if sub != nil {
				sub.unload()
			}
		}
	}
}

// subScript makes a nested script (script_mode parallel, not top level).
func (s *Script) subScript(seq any, name string, enabled bool) *Script {
	l, _ := seq.(*pyval.List)
	s.mu.Lock()
	logger := s.logger
	s.mu.Unlock()
	sub := s.e.New(l, name, s.Domain, Options{
		Logger: logger, RunningDescription: s.runningDescription, Mode: ModeParallel, Max: s.maxRuns,
		notTopLevel: true, disabled: !enabled,
	})
	sub.changeListener = func() {
		if sub.IsRunning() {
			s.setLastAction(sub.LastAction())
			s.changed()
		}
	}
	return sub
}

func aliasOr(action *pyval.Dict, def string) string {
	if a, ok := action.GetStr("alias"); ok {
		return pyval.Str(a)
	}
	return def
}

// queueLock is the queued mode's asyncio.Lock: FIFO, and a waiter that
// is stopped leaves the queue.
type queueLock struct {
	mu      sync.Mutex
	held    bool
	waiters []*core.Future
}

// acquire takes the lock; false when stop completed first.
func (q *queueLock) acquire(ctx context.Context, h *core.Hass, stop *core.Future) bool {
	q.mu.Lock()
	if !q.held {
		q.held = true
		q.mu.Unlock()
		return true
	}
	f := core.NewFuture()
	q.waiters = append(q.waiters, f)
	q.mu.Unlock()
	if h.Wait(ctx, f, stop) == 0 {
		if !stop.Done() {
			return true
		}
		// Script.stop sets the runs' stops one by one: the lock can
		// arrive between them. In HA the stop wins (the interrupt
		// cancels the acquire), so pass the lock on.
		q.release()
		return false
	}
	q.mu.Lock()
	if i := slices.Index(q.waiters, f); i >= 0 {
		q.waiters = slices.Delete(q.waiters, i, i+1)
		q.mu.Unlock()
		return false
	}
	q.mu.Unlock()
	// The lock was handed over as the stop came: pass it on.
	q.release()
	return false
}

func (q *queueLock) release() {
	q.mu.Lock()
	if len(q.waiters) == 0 {
		q.held = false
		q.mu.Unlock()
		return
	}
	next := q.waiters[0]
	q.waiters = q.waiters[1:]
	q.mu.Unlock()
	next.Set()
}
