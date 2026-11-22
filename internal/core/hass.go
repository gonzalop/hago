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

// Stop runs the shutdown stages: homeassistant_stop, final write (events
// then hooks), homeassistant_close, STOPPED.
func (h *Hass) Stop(ctx context.Context) {
	if s := h.State(); s == StateStopping || s == StateStopped || s == StateFinalWrite {
		return
	}
	h.mu.Lock()
	jobs := make([]func(context.Context), 0, len(h.shutdownJobs))
	for _, j := range h.shutdownJobs {
		jobs = append(jobs, *j)
	}
	h.mu.Unlock()
	// shortcut: shutdown jobs run in order without the 30 s stage timeout.
	for _, fn := range jobs {
		fn(ctx)
	}
	h.setState(StateStopping)
	_ = h.Bus.Fire(EventHomeAssistantStop, nil, OriginLocal, nil)
	h.setState(StateFinalWrite)
	_ = h.Bus.Fire(EventHomeAssistantFinalWrite, nil, OriginLocal, nil)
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
