package coordinator

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
)

// Debouncer rate limits calls to a function (helpers/debounce.py). With
// Immediate the first call runs at once and later calls during the
// cooldown are folded into one run when it ends; otherwise every call is
// delayed by the cooldown.
type Debouncer struct {
	hass      *core.Hass
	log       *slog.Logger
	cooldown  time.Duration
	immediate bool
	ctx       context.Context
	cancel    context.CancelFunc

	// exec is the execute lock (a one-slot semaphore). It is not
	// re-entrant: fn must not call Call or Lock.
	exec chan struct{}

	mu           sync.Mutex
	fn           func(context.Context) error
	cancelTimer  func()
	timerGen     uint64
	executeAtEnd bool
	shutdown     bool
}

// NewDebouncer returns a debouncer for fn (which may be set later).
func NewDebouncer(h *core.Hass, log *slog.Logger, cooldown time.Duration, immediate bool, fn func(context.Context) error) *Debouncer {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Debouncer{hass: h, log: log, cooldown: cooldown, immediate: immediate, ctx: ctx, cancel: cancel, fn: fn, exec: make(chan struct{}, 1)}
}

// SetFunction replaces the debounced function.
func (d *Debouncer) SetFunction(fn func(context.Context) error) {
	d.mu.Lock()
	d.fn = fn
	d.mu.Unlock()
}

// Lock takes the execute lock (async_lock); call the returned function to
// release it.
func (d *Debouncer) Lock(ctx context.Context) (unlock func(), err error) {
	if len(d.exec) > 0 {
		d.log.Debug("Debouncer lock is already acquired, waiting")
	}
	select {
	case d.exec <- struct{}{}:
		return func() { <-d.exec }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (d *Debouncer) tryLock() bool {
	select {
	case d.exec <- struct{}{}:
		return true
	default:
		return false
	}
}

func (d *Debouncer) locked() bool { return len(d.exec) > 0 }

// scheduleOrCallNowLocked reports whether the function should run now;
// otherwise a run is scheduled at the end of the cooldown if needed.
func (d *Debouncer) scheduleOrCallNowLocked() bool {
	if d.shutdown {
		d.log.Debug("Debouncer call ignored as shutdown has been requested.")
		return false
	}
	if d.cancelTimer != nil {
		d.executeAtEnd = true
		return false
	}
	if !d.immediate || d.locked() {
		d.executeAtEnd = true
		d.scheduleTimerLocked()
		return false
	}
	return true
}

// ScheduleCall schedules a call without waiting for it
// (async_schedule_call).
func (d *Debouncer) ScheduleCall() {
	d.mu.Lock()
	now := d.scheduleOrCallNowLocked()
	if now {
		d.executeAtEnd = true
	}
	d.mu.Unlock()
	if now {
		d.onDebounce(true)
	}
}

// Call runs the function now, or schedules it for the end of the cooldown
// (async_call). The function's error is returned when it ran.
func (d *Debouncer) Call(ctx context.Context) error {
	d.mu.Lock()
	now := d.scheduleOrCallNowLocked()
	d.mu.Unlock()
	if !now {
		return nil
	}
	unlock, err := d.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	d.mu.Lock()
	if d.cancelTimer != nil {
		// A timer was set while waiting for the lock.
		d.mu.Unlock()
		return nil
	}
	fn := d.fn
	d.mu.Unlock()
	defer d.scheduleTimer()
	if fn == nil {
		return nil
	}
	return fn(ctx)
}

// handleTimerFinish runs a call folded into the end of the cooldown.
func (d *Debouncer) handleTimerFinish() {
	d.mu.Lock()
	d.executeAtEnd = false
	d.mu.Unlock()
	// Locked means a call is in progress; any call is good.
	if !d.tryLock() {
		return
	}
	defer func() { <-d.exec }()
	d.mu.Lock()
	if d.cancelTimer != nil {
		d.mu.Unlock()
		return
	}
	fn := d.fn
	d.mu.Unlock()
	defer d.scheduleTimer()
	if fn == nil {
		return
	}
	if err := fn(d.ctx); err != nil {
		d.log.Error("Unexpected exception from debounced function", "error", err)
	}
}

// Shutdown cancels any scheduled call and ignores later ones.
func (d *Debouncer) Shutdown() {
	d.mu.Lock()
	d.shutdown = true
	d.cancelLocked()
	d.fn = nil
	d.mu.Unlock()
	d.cancel()
}

// Cancel cancels any scheduled call (async_cancel).
func (d *Debouncer) Cancel() {
	d.mu.Lock()
	d.cancelLocked()
	d.mu.Unlock()
}

func (d *Debouncer) cancelLocked() {
	if d.cancelTimer != nil {
		d.cancelTimer()
		d.cancelTimer = nil
		d.timerGen++
	}
	d.executeAtEnd = false
}

// onDebounce runs a pending call when the cooldown ends. async is set
// when called from ScheduleCall, which must not block.
func (d *Debouncer) onDebounce(async bool) {
	d.mu.Lock()
	d.cancelTimer = nil
	pending := d.executeAtEnd
	d.executeAtEnd = false
	d.mu.Unlock()
	if !pending {
		return
	}
	if async {
		go d.handleTimerFinish()
		return
	}
	d.handleTimerFinish()
}

func (d *Debouncer) onTimer(gen uint64) {
	d.mu.Lock()
	if gen != d.timerGen {
		d.mu.Unlock()
		return
	}
	d.cancelTimer = nil
	pending := d.executeAtEnd
	d.executeAtEnd = false
	d.mu.Unlock()
	if !pending {
		return
	}
	d.handleTimerFinish()
}

func (d *Debouncer) scheduleTimer() {
	d.mu.Lock()
	d.scheduleTimerLocked()
	d.mu.Unlock()
}

func (d *Debouncer) scheduleTimerLocked() {
	if d.shutdown {
		return
	}
	if d.cancelTimer != nil {
		d.cancelTimer()
	}
	d.timerGen++
	gen := d.timerGen
	d.cancelTimer = d.hass.CallLater(d.cooldown, func(time.Time) {
		d.onTimer(gen)
	})
}
