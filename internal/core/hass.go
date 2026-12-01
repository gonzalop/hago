package core

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// RunState is the lifecycle state of an instance (HA's CoreState).
type RunState string

// Lifecycle states, as homeassistant.core.RunState.
const (
	StateNotRunning RunState = "NOT_RUNNING"
	StateStarting   RunState = "STARTING"
	StateRunning    RunState = "RUNNING"
	StateStopping   RunState = "STOPPING"
	StateFinalWrite RunState = "FINAL_WRITE"
	StateStopped    RunState = "STOPPED"
)

// IsRunning reports whether the instance is starting or running.
func (s RunState) IsRunning() bool { return s == StateStarting || s == StateRunning }

// Hass is one instance: the bus, states and services plus lifecycle.
type Hass struct {
	ConfigDir string
	Clock     Clock
	Log       *slog.Logger
	Bus       *Bus
	States    *StateMachine
	Services  *ServiceRegistry
	// Timers schedules callbacks (SystemTimers when nil).
	Timers Timers
	// PreviousVersion is DATA_PREVIOUS_VERSION when .HA_VERSION changed at startup.
	PreviousVersion string

	mu       sync.Mutex
	tz       *time.Location
	trackMu  sync.Mutex
	keyed    map[*keyedKind]*keyedTracker
	state    RunState
	stopping bool
	sysState SystemState
	sysSubs  []*func(SystemState)
	// stopHooks run (in registration order) after homeassistant_stop and
	// before final_write; storage flushes register here.
	finalWriteHooks []func(context.Context)
	shutdownJobs    []*func(context.Context)
	startupJobs     []func(context.Context)
	tasks           tasks
}

// Options configure New.
type Options struct {
	ConfigDir string
	Clock     Clock
	Timers    Timers
	Log       *slog.Logger
}

// New returns a stopped instance.
func New(o Options) *Hass {
	if o.Clock == nil {
		o.Clock = SystemClock
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	bus := NewBus(o.Clock, o.Log)
	return &Hass{
		ConfigDir: o.ConfigDir,
		Clock:     o.Clock,
		Log:       o.Log,
		Bus:       bus,
		States:    NewStateMachine(bus, o.Clock, o.Log),
		Services:  NewServiceRegistry(bus, o.Log),
		Timers:    o.Timers,
		state:     StateNotRunning,
	}
}

// State returns the lifecycle state.
func (h *Hass) State() RunState {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.state
}

func (h *Hass) setState(s RunState) {
	h.mu.Lock()
	h.state = s
	h.mu.Unlock()
}

// Now returns the current time from the instance clock.
func (h *Hass) Now() time.Time { return h.Clock.Now() }

// OnFinalWrite registers fn to run during shutdown, after
// homeassistant_final_write has been fired.
func (h *Hass) OnFinalWrite(fn func(context.Context)) {
	h.mu.Lock()
	h.finalWriteHooks = append(h.finalWriteHooks, fn)
	h.mu.Unlock()
}

// AddShutdownJob is async_add_shutdown_job: fn runs when Stop starts,
// before homeassistant_stop.
func (h *Hass) AddShutdownJob(fn func(context.Context)) (remove func()) {
	j := &fn
	h.mu.Lock()
	h.shutdownJobs = append(h.shutdownJobs, j)
	h.mu.Unlock()
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		for i, x := range h.shutdownJobs {
			if x == j {
				h.shutdownJobs = append(h.shutdownJobs[:i:i], h.shutdownJobs[i+1:]...)
				return
			}
		}
	}
}

// AddStartupJob is async_add_startup_job: fn runs during Start, after
// homeassistant_start and before homeassistant_started.
func (h *Hass) AddStartupJob(fn func(context.Context)) {
	h.mu.Lock()
	h.startupJobs = append(h.startupJobs, fn)
	h.mu.Unlock()
}

// Start moves to STARTING, fires homeassistant_start, runs the startup
// jobs, then moves to RUNNING and fires homeassistant_started.
//
// shortcut: HA first waits (up to 15 s) for the tasks the start event
// made, and runs the startup jobs as concurrent tasks; here they run in
// order without a timeout.
func (h *Hass) Start() {
	h.setState(StateStarting)
	_ = h.Bus.Fire(EventHomeAssistantStart, nil, OriginLocal, nil)
	h.mu.Lock()
	jobs := h.startupJobs
	h.startupJobs = nil
	h.mu.Unlock()
	for _, fn := range jobs {
		fn(context.Background())
	}
	h.setState(StateRunning)
	_ = h.Bus.Fire(EventHomeAssistantStarted, nil, OriginLocal, nil)
}

// Stage timeouts of Stop (vars so tests can shorten them).
var (
	// stopJobsTimeout is STOPPING_STAGE_SHUTDOWN_TIMEOUT.
	stopJobsTimeout = 20 * time.Second
	// finalWriteReserve is the part of Stop's deadline the shutdown jobs
	// leave for the final write.
	finalWriteReserve = 10 * time.Second
)

// Stop runs the shutdown stages: shutdown jobs, homeassistant_stop, final
// write (events then hooks), homeassistant_close, STOPPED.
//
// The shutdown jobs get stopJobsTimeout, cut so that finalWriteReserve of
// ctx's deadline is left; jobs still running then are abandoned, as HA
// does. The later stages share what is left of ctx.
//
// shortcut: HA's later stage timeouts (100 s stop, 60 s final write, 30 s
// close) are not applied: hago's whole stop fits in the caller's deadline
// (30 s), and homeassistant_stop listeners run without a timeout.
func (h *Hass) Stop(ctx context.Context) {
	h.mu.Lock()
	if h.stopping || h.state == StateStopping || h.state == StateStopped || h.state == StateFinalWrite {
		h.mu.Unlock()
		return
	}
	h.stopping = true
	jobs := make([]func(context.Context), 0, len(h.shutdownJobs))
	for _, j := range h.shutdownJobs {
		jobs = append(jobs, *j)
	}
	h.mu.Unlock()
	h.runShutdownJobs(ctx, jobs)
	h.setState(StateStopping)
	_ = h.Bus.Fire(EventHomeAssistantStop, nil, OriginLocal, nil)
	h.setState(StateFinalWrite)
	// Fire only queues when another goroutine is dispatching; wait until
	// final_write (and so every event queued before it, as in HA's loop)
	// has reached its listeners before the hooks run, or the recorder
	// unsubscribes with state changes still on the bus.
	written := make(chan struct{})
	rm := h.Bus.ListenOnce(EventHomeAssistantFinalWrite, func(*Event) { close(written) })
	_ = h.Bus.Fire(EventHomeAssistantFinalWrite, nil, OriginLocal, nil)
	select {
	case <-written:
	case <-ctx.Done():
	}
	rm()
	h.mu.Lock()
	hooks := append([]func(context.Context){}, h.finalWriteHooks...)
	h.mu.Unlock()
	for _, fn := range hooks {
		fn(ctx)
	}
	h.setState(StateNotRunning)
	_ = h.Bus.Fire(EventHomeAssistantClose, nil, OriginLocal, nil)
	h.setState(StateStopped)
}

// runShutdownJobs is stage 1 of async_stop: the jobs run in order on their
// own goroutine, waited for until the stage's timeout.
func (h *Hass) runShutdownJobs(ctx context.Context, jobs []func(context.Context)) {
	if len(jobs) == 0 {
		return
	}
	budget := stopJobsTimeout
	if d, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(d)-finalWriteReserve)
	}
	jctx, cancel := context.WithTimeout(ctx, max(budget, 0))
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, fn := range jobs {
			fn(jctx)
		}
	}()
	select {
	case <-done:
	case <-jctx.Done():
		h.Log.Warn("Timed out waiting for shutdown jobs to complete, the shutdown will continue",
			"logger", "homeassistant.core")
	}
}
