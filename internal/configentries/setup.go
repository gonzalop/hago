package configentries

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// SetupDomain sets up the enabled, not ignored entries of a domain, one
// after the other (the config entry part of async_setup_component).
func (m *Manager) SetupDomain(ctx context.Context, domain string) {
	m.mu.Lock()
	if m.setUp == nil {
		m.setUp = map[string]bool{}
	}
	m.setUp[domain] = true
	m.mu.Unlock()
	for _, e := range m.Entries(domain, false, false) {
		m.setupLocking(ctx, e)
	}
}

// SkipDomain records a domain whose component failed to set up: its
// entries stay not loaded, and SetupAll leaves them.
func (m *Manager) SkipDomain(domain string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.setUp == nil {
		m.setUp = map[string]bool{}
	}
	m.setUp[domain] = true
}

// SetupAll sets up the entries of every registered domain not set up
// yet, in entry order; the domains hago has no integration for are
// reported once each.
func (m *Manager) SetupAll(ctx context.Context) {
	for _, d := range m.Domains(false, false) {
		m.mu.Lock()
		integ, done := m.integration(d), m.setUp[d]
		m.mu.Unlock()
		if done {
			continue
		}
		if integ == nil {
			m.log.Warn("hago does not support the " + d + " integration yet; its config entries are not set up")
			continue
		}
		m.SetupDomain(ctx, d)
	}
}

// setupLocking is async_setup_locked.
func (m *Manager) setupLocking(ctx context.Context, e *Entry) {
	e.setupLock.Lock()
	defer e.setupLock.Unlock()
	if st, _ := e.State(); st == Loaded {
		return
	}
	_ = m.setupEntry(ctx, e)
}

// Setup sets up an entry (ConfigEntries.async_setup) and reports whether
// it loaded.
func (m *Manager) Setup(ctx context.Context, entryID string) (bool, error) {
	e, err := m.known(entryID)
	if err != nil {
		return false, err
	}
	e.setupLock.Lock()
	defer e.setupLock.Unlock()
	return m.setupUnlocked(ctx, e)
}

// setupUnlocked is async_setup with _lock=False: the caller holds the
// setup lock.
func (m *Manager) setupUnlocked(ctx context.Context, e *Entry) (bool, error) {
	if st, _ := e.State(); st != NotLoaded {
		return false, &OperationNotAllowedError{fmt.Sprintf("The config entry '%s' (%s) with entry_id '%s' cannot be set up because it is in state %s, but needs to be in the %s state",
			e.Title(), e.Domain, e.EntryID, st.enumName(), NotLoaded.enumName())}
	}
	m.mu.Lock()
	integ := m.integration(e.Domain)
	m.mu.Unlock()
	if integ == nil {
		// async_setup_component of an integration that does not exist.
		return false, nil
	}
	if err := m.setupEntry(ctx, e); err != nil {
		return false, err
	}
	st, _ := e.State()
	return st == Loaded, nil
}

// setupEntry is ConfigEntry.async_setup; the caller holds the setup lock.
func (m *Manager) setupEntry(ctx context.Context, e *Entry) error {
	m.mu.Lock()
	integ := m.integration(e.Domain)
	skip := e.source == SourceIgnore || e.disabledBy != nil
	st := e.state
	m.mu.Unlock()
	if skip || integ == nil {
		return nil
	}
	if st == Loaded || st == SetupInProgress {
		return &OperationNotAllowedError{fmt.Sprintf("The config entry %s (%s) with entry_id %s cannot be set up because it is already loaded in the %s state",
			e.Title(), e.Domain, e.EntryID, st.enumName())}
	}
	m.setState(e, SetupInProgress, nil, nil)
	m.mu.Lock()
	if e.supportsUnload == nil {
		e.supportsUnload = new(integ.Unload != nil)
	}
	if e.supportsRemoveDevice == nil {
		e.supportsRemoveDevice = new(integ.RemoveDevice != nil)
	}
	m.mu.Unlock()

	ok, err := m.migrate(ctx, e, integ)
	var reason setupReason
	if err != nil {
		var retry bool
		if reason, retry = m.handleSetupError(e, err, true); retry {
			return nil
		}
		ok = false
	}
	if !ok {
		m.setState(e, MigrationError, reason.reason, reason.translation)
		return nil
	}

	m.mu.Lock()
	e.inSetup = true
	m.mu.Unlock()
	err = integ.Setup(ctx, e)
	m.mu.Lock()
	e.inSetup = false
	m.mu.Unlock()
	if err != nil {
		var retry bool
		reason, retry = m.handleSetupError(e, err, false)
		// HA's finally: the on-unload functions run for a retry too.
		m.processOnUnload(e)
		if retry {
			return nil
		}
	}
	e.cancelRetrySetup()
	if err == nil {
		if m.env.AddComponent != nil {
			m.env.AddComponent(e.Domain)
		}
		m.setState(e, Loaded, nil, nil)
	} else {
		m.setState(e, SetupError, reason.reason, reason.translation)
	}
	return nil
}

type setupReason struct {
	reason      *string
	translation *core.Translation
}

// handleSetupError is __async_handle_config_entry_setup_error. retry
// reports a scheduled retry (the state is already set).
func (m *Manager) handleSetupError(e *Entry, err error, migration bool) (setupReason, bool) {
	log := m.logger(e.Domain)
	title := e.Title()
	var ce *core.ConfigEntryError
	var af *core.ConfigEntryAuthFailed
	var nr *core.ConfigEntryNotReady
	switch {
	case errors.As(err, &ce):
		reason := errMsg(ce)
		format := "Error setting up entry %s for %s: %s"
		if migration {
			format = "Error migrating entry %s for %s: %s"
		}
		log.Error(fmt.Sprintf(format, title, e.Domain, reason))
		var tr *core.Translation
		if ce.Translation.Key != "" {
			tr = &ce.Translation
		}
		return setupReason{reason: &reason, translation: tr}, false
	case errors.As(err, &af):
		msg := af.Error()
		authMsg, reason := "could not authenticate", "could not authenticate"
		if msg != "" {
			authMsg, reason = authMsg+": "+msg, msg
		}
		log.Warn(fmt.Sprintf("Config entry '%s' for %s integration %s", title, e.Domain, authMsg))
		if !migration {
			// Reauth flows assume post-migration config entry state.
			e.StartReauthIfAvailable(nil, nil)
		}
		var tr *core.Translation
		if af.Translation.Key != "" {
			tr = &af.Translation
		}
		return setupReason{reason: &reason, translation: tr}, false
	case errors.As(err, &nr):
		reason := errMsg(nr)
		var tr *core.Translation
		if nr.Translation.Key != "" {
			tr = &nr.Translation
		}
		var shown *string
		if reason != "" {
			shown = &reason
		}
		m.setState(e, SetupRetry, shown, tr)
		m.mu.Lock()
		tries := e.tries
		e.tries++
		m.mu.Unlock()
		wait := min(time.Duration(1<<min(tries, 30))*5*time.Second, setupRetryMaxWait)
		if nr.RetryAfter != nil {
			wait = max(wait, min(*nr.RetryAfter, setupRetryAfterMaxWait))
		}
		wait += time.Duration(randomMicrosecondMin+rand.IntN(randomMicrosecondMax-randomMicrosecondMin+1)) * time.Microsecond
		ready := "ready yet"
		if reason != "" {
			ready = "ready yet: " + reason
		}
		format := "Config entry '%s' for %s integration not %s; Retrying in %d seconds"
		if migration {
			format = "Config entry migration '%s' for %s integration not %s; Retrying in %d seconds"
		}
		log.Info(fmt.Sprintf(format, title, e.Domain, ready, int(wait.Seconds())))
		m.scheduleRetry(e, wait)
		return setupReason{reason: shown, translation: tr}, true
	default:
		format := "Error setting up entry %s for %s"
		if migration {
			format = "Error migrating entry %s for %s"
		}
		log.Error(fmt.Sprintf(format, title, e.Domain), "error", err)
		return setupReason{}, false
	}
}

func (m *Manager) scheduleRetry(e *Entry, wait time.Duration) {
	again := func() {
		m.mu.Lock()
		e.cancelRetry = nil
		m.mu.Unlock()
		if s := m.hass.State(); s == core.StateStopping || s == core.StateFinalWrite || s == core.StateStopped {
			return
		}
		m.goTrack(func() { m.setupLocking(context.Background(), e) })
	}
	var cancel func()
	if m.hass.State() == core.StateRunning {
		cancel = m.hass.CallLater(wait, func(time.Time) { again() })
	} else {
		cancel = m.hass.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) { again() })
	}
	m.mu.Lock()
	e.cancelRetry = cancel
	m.mu.Unlock()
}

// cancelRetrySetup is async_cancel_retry_setup.
func (e *Entry) cancelRetrySetup() {
	e.m.mu.Lock()
	c := e.cancelRetry
	e.cancelRetry = nil
	e.m.mu.Unlock()
	if c != nil {
		c()
	}
}

// migrate is ConfigEntry.async_migrate.
func (m *Manager) migrate(ctx context.Context, e *Entry, integ *Integration) (bool, error) {
	log := m.logger(e.Domain)
	if integ.Flow == nil {
		log.Error(fmt.Sprintf("Flow handler not found for entry %s for %s", e.Title(), e.Domain))
		return false, nil
	}
	v, minor := e.Version()
	sameMajor := v == integ.Flow.Version
	if sameMajor && minor == integ.Flow.MinorVersion {
		return true, nil
	}
	if v > integ.Flow.Version {
		log.Error(fmt.Sprintf("Config entry %s for %s has version %d which is higher than the current version %d",
			e.Title(), e.Domain, v, integ.Flow.Version))
		return false, nil
	}
	if integ.Migrate == nil {
		if sameMajor {
			return true, nil
		}
		log.Error(fmt.Sprintf("Migration handler not found for entry %s for %s", e.Title(), e.Domain))
		return false, nil
	}
	if err := integ.Migrate(ctx, e); err != nil {
		return false, err
	}
	m.scheduleSave()
	return true, nil
}

// setState is _async_set_state.
func (m *Manager) setState(e *Entry, s State, reason *string, tr *core.Translation) {
	m.mu.Lock()
	if s != SetupRetry && s != SetupInProgress {
		e.tries = 0
	}
	e.state, e.reason = s, reason
	e.errDomain, e.errKey, e.errPlaceholders = nil, nil, nil
	if tr != nil {
		if tr.Domain != "" {
			e.errDomain = new(tr.Domain)
		}
		e.errKey = new(tr.Key)
		if tr.Placeholders != nil {
			e.errPlaceholders = placeholders(tr)
		}
	}
	listeners := slices.Clone(e.onStateChange)
	m.mu.Unlock()
	m.dispatch(Updated, e)
	for _, fn := range listeners {
		func() {
			defer func() {
				if r := recover(); r != nil {
					m.logger(e.Domain).Error(fmt.Sprintf("Error calling on_state_change callback for %s (%s)", e.Title(), e.Domain), "panic", r)
				}
			}()
			(*fn)()
		}()
	}
}

func placeholders(tr *core.Translation) *pyval.Dict {
	d := pyval.NewDict()
	for _, k := range tr.Order {
		if v, ok := tr.Placeholders[k]; ok {
			_ = d.Set(k, v)
		}
	}
	var rest []string
	for k := range tr.Placeholders {
		if !slices.Contains(tr.Order, k) {
			rest = append(rest, k)
		}
	}
	slices.Sort(rest)
	for _, k := range rest {
		_ = d.Set(k, tr.Placeholders[k])
	}
	return d
}

// processOnUnload runs the on-unload functions, last added first.
func (m *Manager) processOnUnload(e *Entry) {
	for {
		m.mu.Lock()
		if len(e.onUnload) == 0 {
			m.mu.Unlock()
			return
		}
		fn := e.onUnload[len(e.onUnload)-1]
		e.onUnload = e.onUnload[:len(e.onUnload)-1]
		m.mu.Unlock()
		fn()
	}
}

// Unload unloads an entry (ConfigEntries.async_unload).
func (m *Manager) Unload(ctx context.Context, entryID string) (bool, error) {
	e, err := m.known(entryID)
	if err != nil {
		return false, err
	}
	e.setupLock.Lock()
	defer e.setupLock.Unlock()
	return m.unloadLocked(ctx, e)
}

// unloadLocked is async_unload with _lock=False.
func (m *Manager) unloadLocked(ctx context.Context, e *Entry) (bool, error) {
	if st, _ := e.State(); !st.Recoverable() {
		return false, &OperationNotAllowedError{fmt.Sprintf("The config entry '%s' (%s) with entry_id '%s' cannot be unloaded because it is in the non recoverable state %s",
			e.Title(), e.Domain, e.EntryID, st.enumName())}
	}
	return m.unloadEntry(ctx, e), nil
}

// unloadEntry is ConfigEntry.async_unload for the entry's own
// integration; the caller holds the setup lock.
func (m *Manager) unloadEntry(ctx context.Context, e *Entry) bool {
	m.mu.Lock()
	source, st := e.source, e.state
	integ := m.integration(e.Domain)
	m.mu.Unlock()
	if source == SourceIgnore {
		m.setState(e, NotLoaded, nil, nil)
		return true
	}
	if st == NotLoaded {
		return true
	}
	if integ == nil {
		m.setState(e, NotLoaded, nil, nil)
		return true
	}
	if !st.Recoverable() {
		return false
	}
	if st != Loaded {
		e.cancelRetrySetup()
		m.setState(e, NotLoaded, nil, nil)
		return true
	}
	if integ.Unload == nil {
		m.setState(e, FailedUnload, new("Unload not supported"), nil)
		return false
	}
	m.setState(e, UnloadInProgress, nil, nil)
	if err := integ.Unload(ctx, e); err != nil {
		m.logger(e.Domain).Error(fmt.Sprintf("Error unloading entry %s for %s", e.Title(), e.Domain), "error", err)
		reason := err.Error()
		if reason == "" {
			reason = "Unknown error"
		}
		var tr *core.Translation
		var te *core.TranslatedError
		if errors.As(err, &te) && te.Tr.Key != "" {
			tr = &te.Tr
		}
		m.setState(e, FailedUnload, &reason, tr)
		return false
	}
	m.processOnUnload(e)
	m.setState(e, NotLoaded, nil, nil)
	return true
}

// Reload unloads and sets up an entry again (async_reload); an entry that
// was not loaded is just set up.
func (m *Manager) Reload(ctx context.Context, entryID string) (bool, error) {
	e, err := m.known(entryID)
	if err != nil {
		return false, err
	}
	e.cancelRetrySetup()
	// Abort any reauth flow in progress, but keep its issue so a reauth
	// the setup below starts updates it instead of losing its ignore.
	m.abortReauthFlows(e.Domain, entryID)
	defer e.deleteStaleReauthIssue()
	m.mu.Lock()
	integ := m.integration(e.Domain)
	m.mu.Unlock()
	if integ == nil {
		return false, nil
	}
	e.setupLock.Lock()
	defer e.setupLock.Unlock()
	ok, err := m.unloadLocked(ctx, e)
	if err != nil || !ok || e.DisabledBy() != nil {
		return ok, err
	}
	return m.setupUnlocked(ctx, e)
}

// ScheduleReload reloads an entry in the background
// (async_schedule_reload).
func (m *Manager) ScheduleReload(entryID string) error {
	e, err := m.known(entryID)
	if err != nil {
		return err
	}
	e.cancelRetrySetup()
	m.goTrack(func() { _, _ = m.Reload(context.Background(), entryID) })
	return nil
}

// ForwardSetups sets up the entry's entity platforms
// (async_forward_entry_setups). From the integration's Setup it runs
// directly; otherwise the entry must be loaded.
func (m *Manager) ForwardSetups(ctx context.Context, e *Entry, domains []string) error {
	m.mu.Lock()
	inSetup := e.inSetup
	m.mu.Unlock()
	if inSetup {
		m.forwardLocked(ctx, e, domains)
		return nil
	}
	e.setupLock.Lock()
	defer e.setupLock.Unlock()
	if st, _ := e.State(); st != Loaded {
		list := pyval.NewList()
		for _, d := range domains {
			list.Items = append(list.Items, d)
		}
		return &OperationNotAllowedError{fmt.Sprintf("The config entry '%s' (%s) with entry_id '%s' cannot forward setup for %s because it is in state %s, but needs to be in the %s state",
			e.Title(), e.Domain, e.EntryID, pyval.Repr(list), st.enumName(), Loaded.enumName())}
	}
	m.forwardLocked(ctx, e, domains)
	return nil
}

func (m *Manager) forwardLocked(ctx context.Context, e *Entry, domains []string) {
	m.mu.Lock()
	integ := m.integration(e.Domain)
	m.mu.Unlock()
	for _, d := range domains {
		comp := m.env.Component
		if comp == nil {
			continue
		}
		c := comp(d)
		if c == nil {
			continue
		}
		setup := integ.Platforms[d]
		if setup == nil {
			m.ownLog().Error(fmt.Sprintf("Unable to prepare setup for platform '%s.%s': Platform not found.", e.Domain, d))
			continue
		}
		p, err := c.EntryPlatform(e.View(), 0, nil)
		if err != nil {
			m.logger(d).Error(fmt.Sprintf("Error setting up entry %s for %s", e.Title(), d), "error", err)
			continue
		}
		// shortcut: PlatformNotReady retries and the slow setup warning of
		// EntityPlatform._async_setup_platform are not done.
		if err := setup(ctx, e, p); err != nil {
			m.logger(e.Domain).Error(fmt.Sprintf("Error while setting up %s platform for %s: %s", e.Domain, d, err.Error()))
			continue
		}
		if m.env.AddComponent != nil {
			m.env.AddComponent(e.Domain + "." + d)
		}
	}
}

// UnloadPlatforms unloads the entry's entity platforms
// (async_unload_platforms).
func (m *Manager) UnloadPlatforms(ctx context.Context, e *Entry, domains []string) bool {
	for _, d := range domains {
		if m.env.Entities == nil {
			continue
		}
		if c := m.env.Entities.Component(d); c != nil {
			c.UnloadEntry(ctx, e.View())
		}
	}
	return true
}
