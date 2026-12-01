// Package coordinator is helpers/update_coordinator.py and
// helpers/debounce.py: a DataUpdateCoordinator fetches data for many
// entities with one poll, and CoordinatorEntity binds an entity to it.
package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net"
	"reflect"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// Request refresh debouncer defaults.
const (
	RequestRefreshDefaultCooldown  = 10 * time.Second
	RequestRefreshDefaultImmediate = true

	randomMicrosecondMin = 50_000
	randomMicrosecondMax = 500_000
)

// ErrNotImplemented is returned by a refresh of a coordinator without an
// update function.
var ErrNotImplemented = errors.New("Update method not implemented")

// UpdateFailed is returned by an update function that failed
// (UpdateFailed / UpdateFailedUnreachable).
type UpdateFailed struct {
	Msg         string
	Translation core.Translation
	// RetryAfter schedules the next refresh after this delay instead of
	// the update interval.
	RetryAfter *time.Duration
	// Unreachable logs the failure at info level (UpdateFailedUnreachable).
	Unreachable bool
	Err         error
}

func (e *UpdateFailed) Error() string {
	if e.Msg == "" && e.Err != nil {
		return e.Err.Error()
	}
	return e.Msg
}

func (e *UpdateFailed) Unwrap() error { return e.Err }

// Options configure a Coordinator.
type Options[T any] struct {
	Name string
	Log  *slog.Logger
	// ConfigEntry is the coordinator's config entry, nil for none.
	ConfigEntry *registry.ConfigEntry
	// UpdateInterval is the polling interval; zero disables polling.
	UpdateInterval time.Duration
	// Update fetches the data (update_method / _async_update_data).
	Update func(ctx context.Context) (T, error)
	// Setup runs once before the first refresh (setup_method).
	Setup func(ctx context.Context) error
	// Debouncer debounces RequestRefresh; its function is replaced.
	Debouncer *Debouncer
	// SkipUnchanged notifies listeners only when the data or the success
	// state changed (always_update=False). Equal compares the data and
	// defaults to reflect.DeepEqual.
	SkipUnchanged bool
	Equal         func(a, b T) bool
}

type listener struct {
	id  uint64
	fn  func()
	ctx any
}

// Coordinator is a DataUpdateCoordinator (TimestampDataUpdateCoordinator:
// it also records the time of the last successful update).
type Coordinator[T any] struct {
	hass        *core.Hass
	log         *slog.Logger
	name        string
	entry       *registry.ConfigEntry
	update      func(context.Context) (T, error)
	setup       func(context.Context) error
	debounced   *Debouncer
	skip        bool
	equal       func(a, b T) bool
	microsecond time.Duration

	// ctx is cancelled at shutdown; scheduled and debounced refreshes run
	// under it.
	ctx    context.Context
	cancel context.CancelFunc

	mu              sync.Mutex
	interval        time.Duration
	data            T
	hasData         bool
	lastSuccess     bool
	lastErr         error
	lastSuccessTime time.Time
	listeners       []listener
	lastListenerID  uint64
	unsubRefresh    func()
	refreshGen      uint64
	unsubShutdown   func()
	retryAfter      *time.Duration
	shutdown        bool
}

// New returns a coordinator.
func New[T any](h *core.Hass, o Options[T]) *Coordinator[T] {
	if o.Log == nil {
		o.Log = h.Log
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Equal == nil {
		o.Equal = func(a, b T) bool { return reflect.DeepEqual(a, b) }
	}
	c := &Coordinator[T]{
		hass: h, log: o.Log, name: o.Name, entry: o.ConfigEntry,
		update: o.Update, setup: o.Setup, skip: o.SkipUnchanged, equal: o.Equal,
		microsecond: time.Duration(rand.IntN(randomMicrosecondMax-randomMicrosecondMin+1)+randomMicrosecondMin) * time.Microsecond,
		interval:    o.UpdateInterval,
		lastSuccess: true,
	}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	c.debounced = o.Debouncer
	if c.debounced == nil {
		c.debounced = NewDebouncer(h, o.Log, RequestRefreshDefaultCooldown, RequestRefreshDefaultImmediate, nil)
	}
	c.debounced.SetFunction(func(ctx context.Context) error { return c.refresh(ctx, true, false, false, false) })
	return c
}

// Name is the coordinator's name.
func (c *Coordinator[T]) Name() string { return c.name }

// Data returns the data and whether a refresh has succeeded yet
// (data / data_or_none).
func (c *Coordinator[T]) Data() (T, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data, c.hasData
}

// LastUpdateSuccess reports whether the last update succeeded.
func (c *Coordinator[T]) LastUpdateSuccess() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSuccess
}

// LastException is the error of the last failed update or setup.
func (c *Coordinator[T]) LastException() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastErr
}

// LastUpdateSuccessTime is the time of the last successful update (zero
// before the first).
func (c *Coordinator[T]) LastUpdateSuccessTime() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastSuccessTime
}

// UpdateInterval is the polling interval (zero: no polling).
func (c *Coordinator[T]) UpdateInterval() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.interval
}

// SetUpdateInterval changes the polling interval; it applies from the
// next scheduling.
func (c *Coordinator[T]) SetUpdateInterval(d time.Duration) {
	c.mu.Lock()
	c.interval = d
	c.mu.Unlock()
}

// RegisterShutdown shuts the coordinator down when Home Assistant stops;
// only for coordinators without a config entry.
func (c *Coordinator[T]) RegisterShutdown() error {
	if c.entry != nil {
		return errors.New("This should only be used outside of config entries.")
	}
	unsub := c.hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) {
		c.mu.Lock()
		c.unsubShutdown = nil
		c.mu.Unlock()
		c.Shutdown()
	})
	c.mu.Lock()
	c.unsubShutdown = unsub
	c.mu.Unlock()
	return nil
}

// AddListener registers fn to be called after data updates; the first
// listener starts polling (async_add_listener). It returns the remover.
func (c *Coordinator[T]) AddListener(fn func(), context any) (remove func()) {
	c.mu.Lock()
	first := len(c.listeners) == 0
	c.lastListenerID++
	id := c.lastListenerID
	c.listeners = append(c.listeners, listener{id, fn, context})
	if first {
		c.scheduleRefreshLocked()
	}
	c.mu.Unlock()
	var once sync.Once
	return func() { once.Do(func() { c.removeListener(id) }) }
}

func (c *Coordinator[T]) removeListener(id uint64) {
	c.mu.Lock()
	c.listeners = slices.DeleteFunc(c.listeners, func(l listener) bool { return l.id == id })
	last := len(c.listeners) == 0
	if last {
		c.unsubRefreshLocked()
	}
	c.mu.Unlock()
	if last {
		c.debounced.Cancel()
	}
}

// Contexts returns the non-nil contexts of the listeners.
func (c *Coordinator[T]) Contexts() []any {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []any
	for _, l := range c.listeners {
		if l.ctx != nil {
			out = append(out, l.ctx)
		}
	}
	return out
}

// UpdateListeners calls every listener (async_update_listeners).
func (c *Coordinator[T]) UpdateListeners() {
	c.mu.Lock()
	ls := slices.Clone(c.listeners)
	c.mu.Unlock()
	for _, l := range ls {
		func() {
			defer func() {
				if r := recover(); r != nil {
					c.log.Error(fmt.Sprintf("Unexpected error updating listener %d for %s", l.id, c.name), "panic", r)
				}
			}()
			l.fn()
		}()
	}
}

// Shutdown cancels any scheduled refresh and ignores new ones.
func (c *Coordinator[T]) Shutdown() {
	c.mu.Lock()
	c.shutdown = true
	c.unsubRefreshLocked()
	u := c.unsubShutdown
	c.unsubShutdown = nil
	c.mu.Unlock()
	if u != nil {
		u()
	}
	c.debounced.Shutdown()
	c.cancel()
}

func (c *Coordinator[T]) unsubRefreshLocked() {
	if c.unsubRefresh != nil {
		c.unsubRefresh()
		c.unsubRefresh = nil
		c.refreshGen++
	}
}

func stopping(h *core.Hass) bool {
	s := h.State()
	return s == core.StateStopping || s == core.StateFinalWrite
}

// scheduleRefreshLocked schedules the next refresh at a whole second plus
// the coordinator's random microsecond offset plus the interval (or the
// UpdateFailed retry delay).
func (c *Coordinator[T]) scheduleRefreshLocked() {
	if c.shutdown || c.interval == 0 {
		return
	}
	if c.entry != nil && c.entry.PrefDisablePolling {
		return
	}
	// The debouncer is not cancelled: with an interval shorter than its
	// cooldown it would never run.
	c.unsubRefreshLocked()
	d := c.interval
	if c.retryAfter != nil {
		d = *c.retryAfter
		c.retryAfter = nil
	}
	next := c.hass.Now().Truncate(time.Second).Add(c.microsecond + d)
	c.refreshGen++
	gen := c.refreshGen
	c.unsubRefresh = c.hass.TrackPointInUTCTime(next, func(time.Time) { c.handleRefreshInterval(gen) })
}

func (c *Coordinator[T]) handleRefreshInterval(gen uint64) {
	c.mu.Lock()
	if c.shutdown || gen != c.refreshGen {
		c.mu.Unlock()
		return
	}
	c.unsubRefresh = nil
	c.mu.Unlock()
	unlock, err := c.debounced.Lock(c.ctx)
	if err != nil {
		return
	}
	defer unlock()
	_ = c.refresh(c.ctx, true, false, true, false)
}

// RequestRefresh asks for a refresh, debounced (async_request_refresh).
func (c *Coordinator[T]) RequestRefresh(ctx context.Context) error {
	return c.debounced.Call(ctx)
}

// Refresh refreshes the data now and logs errors (async_refresh). It
// returns an error only without an update function or when ctx ends.
func (c *Coordinator[T]) Refresh(ctx context.Context) error {
	unlock, err := c.debounced.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	return c.refresh(ctx, true, false, false, false)
}

// ConfigEntryFirstRefresh runs the setup and the first refresh of a
// config entry's coordinator (async_config_entry_first_refresh): a failure
// returns *core.ConfigEntryNotReady (setup is retried), an auth failure
// *core.ConfigEntryAuthFailed and a permanent one *core.ConfigEntryError.
func (c *Coordinator[T]) ConfigEntryFirstRefresh(ctx context.Context) error {
	unlock, err := c.debounced.Lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	if c.entry == nil {
		return &core.ConfigEntryError{Msg: "Detected code that uses `async_config_entry_first_refresh`, which is only supported for coordinators with a config entry"}
	}
	ok, err := c.wrapSetup(ctx)
	if err != nil {
		return err
	}
	if ok {
		if err := c.refresh(ctx, false, true, false, true); err != nil {
			return err
		}
		if c.LastUpdateSuccess() {
			return nil
		}
	}
	cause := c.LastException()
	nr := &core.ConfigEntryNotReady{Err: cause}
	var uf *UpdateFailed
	var cnr *core.ConfigEntryNotReady
	switch {
	case errors.As(cause, &uf):
		nr.Translation, nr.RetryAfter = uf.Translation, uf.RetryAfter
	case errors.As(cause, &cnr):
		nr.Translation, nr.RetryAfter = cnr.Translation, cnr.RetryAfter
	}
	return nr
}

// wrapSetup is __wrap_async_setup: it reports whether setup succeeded and
// returns the errors that abort the first refresh.
func (c *Coordinator[T]) wrapSetup(ctx context.Context) (bool, error) {
	if c.setup == nil {
		return true, nil
	}
	err := c.setup(ctx)
	if err == nil {
		return true, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastErr = err
	c.lastSuccess = false
	var ce *core.ConfigEntryError
	var af *core.ConfigEntryAuthFailed
	var uf *UpdateFailed
	var nr *core.ConfigEntryNotReady
	switch {
	case errors.As(err, &ce), errors.As(err, &af):
		return false, err
	case errors.As(err, &uf), errors.As(err, &nr), isTimeout(err), isNetError(err):
	default:
		c.log.Error(fmt.Sprintf("Unexpected error fetching %s data", c.name), "error", err)
	}
	return false, nil
}

func isTimeout(err error) bool {
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func isNetError(err error) bool {
	var ne net.Error
	return errors.As(err, &ne)
}

// refresh is _async_refresh.
func (c *Coordinator[T]) refresh(ctx context.Context, logFailures, raiseOnAuthFailed, scheduled, raiseOnEntryError bool) error {
	c.mu.Lock()
	c.unsubRefreshLocked()
	c.mu.Unlock()
	c.debounced.Cancel()

	c.mu.Lock()
	if c.shutdown || (scheduled && stopping(c.hass)) {
		c.mu.Unlock()
		return nil
	}
	start := time.Now()
	prevSuccess, prevData, prevHas := c.lastSuccess, c.data, c.hasData
	update := c.update
	c.mu.Unlock()

	var data T
	err := ErrNotImplemented
	if update != nil {
		data, err = update(ctx)
	}

	c.mu.Lock()
	authFailed := false
	var raise error
	// fail records a failure, logging it once (on the transition from
	// success) when log failures are on.
	fail := func(level slog.Level, msg string) {
		if c.lastSuccess {
			if logFailures && msg != "" {
				c.log.Log(ctx, level, msg)
			}
			c.lastSuccess = false
		}
	}
	if err == nil {
		c.data, c.hasData = data, true
		if !c.lastSuccess {
			c.lastSuccess = true
			c.log.Info(fmt.Sprintf("Fetching %s data recovered", c.name))
		}
	} else {
		c.lastErr = err
		var uf *UpdateFailed
		var nr *core.ConfigEntryNotReady
		var ce *core.ConfigEntryError
		var af *core.ConfigEntryAuthFailed
		switch {
		case errors.Is(err, ErrNotImplemented):
			c.lastSuccess = false
			raise = err
		case errors.As(err, &uf):
			if uf.RetryAfter != nil && !raiseOnEntryError {
				c.retryAfter = uf.RetryAfter
				c.log.Debug(fmt.Sprintf("Retry after triggered. Scheduling next update in %v second(s)", uf.RetryAfter.Seconds()))
			}
			if uf.Unreachable {
				fail(slog.LevelInfo, fmt.Sprintf("%s is unavailable: %s", c.name, err))
			} else {
				fail(slog.LevelError, fmt.Sprintf("Error fetching %s data: %s", c.name, err))
			}
		case errors.As(err, &af):
			authFailed = true
			fail(slog.LevelError, fmt.Sprintf("Authentication failed while fetching %s data: %s", c.name, err))
			if raiseOnAuthFailed {
				raise = err
			}
			// shortcut: no reauth flow is started here (HA:
			// config_entry.async_start_reauth); no integration uses the
			// coordinator yet, and setup's ConfigEntryAuthFailed starts one.
		case errors.As(err, &ce):
			fail(slog.LevelError, fmt.Sprintf("Config entry setup failed while fetching %s data: %s", c.name, err))
			if raiseOnEntryError {
				raise = err
			}
		case errors.As(err, &nr):
			fail(slog.LevelError, fmt.Sprintf("Error fetching %s data: %s", c.name, err))
		case errors.Is(err, context.Canceled):
			c.lastSuccess = false
			if ctx.Err() != nil {
				raise = err
			}
		case isTimeout(err):
			fail(slog.LevelError, fmt.Sprintf("Timeout fetching %s data", c.name))
		case isNetError(err):
			fail(slog.LevelError, fmt.Sprintf("Error requesting %s data: %s", c.name, err))
		default:
			c.lastSuccess = false
			c.log.Error(fmt.Sprintf("Unexpected error fetching %s data", c.name), "error", err)
		}
	}
	c.log.Debug(fmt.Sprintf("Finished fetching %s data in %.3f seconds (success: %s)", c.name, time.Since(start).Seconds(), pyval.Str(c.lastSuccess)))
	if !authFailed && len(c.listeners) > 0 && !stopping(c.hass) {
		c.scheduleRefreshLocked()
	}
	if raise != nil {
		c.mu.Unlock()
		return raise
	}
	if c.lastSuccess {
		c.lastSuccessTime = c.hass.Now()
	}
	success, newData, newHas := c.lastSuccess, c.data, c.hasData
	c.mu.Unlock()

	if !success && !prevSuccess {
		return nil
	}
	if !c.skip || success != prevSuccess || prevHas != newHas || !c.equal(prevData, newData) {
		c.UpdateListeners()
	}
	return nil
}

// SetUpdateError records an error and notifies the listeners once
// (async_set_update_error).
func (c *Coordinator[T]) SetUpdateError(err error) {
	c.mu.Lock()
	c.lastErr = err
	notify := c.lastSuccess
	if notify {
		c.log.Error(fmt.Sprintf("Error requesting %s data: %s", c.name, err))
		c.lastSuccess = false
	}
	c.mu.Unlock()
	if notify {
		c.UpdateListeners()
	}
}

// SetUpdatedData sets the data (pushed by the device), notifies the
// listeners and restarts the polling interval (async_set_updated_data).
func (c *Coordinator[T]) SetUpdatedData(data T) {
	c.mu.Lock()
	c.unsubRefreshLocked()
	c.mu.Unlock()
	c.debounced.Cancel()
	c.mu.Lock()
	c.data, c.hasData, c.lastSuccess = data, true, true
	c.log.Debug(fmt.Sprintf("Manually updated %s data", c.name))
	if len(c.listeners) > 0 {
		c.scheduleRefreshLocked()
	}
	c.mu.Unlock()
	c.UpdateListeners()
}
