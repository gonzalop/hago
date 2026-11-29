package configentries

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/ulid"
)

// Storage of the entries.
const (
	StorageKey     = "core.config_entries"
	storageVersion = 1
	storageMinor   = 5
	saveDelay      = time.Second
)

// Retry and reload delays.
const (
	setupRetryMaxWait      = 600 * time.Second
	setupRetryAfterMaxWait = 86400 * time.Second
	ReloadAfterUpdateDelay = 30 * time.Second
	randomMicrosecondMin   = 50000
	randomMicrosecondMax   = 500000
)

// Unique id collision issues (async_update_issues).
const (
	issueUniqueIDCollision      = "config_entry_unique_id_collision"
	uniqueIDCollisionTitleLimit = 5
)

// Integration is what a compiled-in integration provides for its entries
// (the component's async_*_entry functions and its config flow handler).
type Integration struct {
	Domain string
	// Flow is the config flow handler (HANDLERS[domain]); nil when the
	// integration has none.
	Flow *Flow
	// Setup is async_setup_entry. It returns a *core.ConfigEntryNotReady
	// to retry later, a *core.ConfigEntryError or *core.ConfigEntryAuthFailed
	// to fail.
	Setup func(ctx context.Context, e *Entry) error
	// Unload is async_unload_entry; nil when unloading is not supported.
	Unload func(ctx context.Context, e *Entry) error
	// Migrate is async_migrate_entry; nil when the integration has none.
	Migrate func(ctx context.Context, e *Entry) error
	// Remove is async_remove_entry; nil when the integration has none.
	Remove func(ctx context.Context, e *Entry) error
	// RemoveDevice is async_remove_config_entry_device; nil when the
	// integration has none (supports_remove_device).
	RemoveDevice func(ctx context.Context, e *Entry, deviceID string) (bool, error)
	// Platforms are the entity platforms the entries forward to.
	Platforms map[string]PlatformSetup
	// SingleConfigEntry is the manifest's single_config_entry.
	SingleConfigEntry bool
}

// Flow describes an integration's config flow handler.
type Flow struct {
	Version, MinorVersion int
	// New makes the handler of a config flow; its steps are the
	// async_step_* methods (user and ignore have ConfigFlow's defaults).
	New func(*ConfigFlow) flow.Handler
	// Options is async_get_options_flow; nil when there is none.
	Options func(*OptionsFlow) flow.Handler
	// SupportsOptions is async_supports_options_flow (Options != nil
	// when nil).
	SupportsOptions     func(*Entry) bool
	SupportsReconfigure bool
	SubentryTypes       []SubentryType
}

// SubentryType is a subentry flow an entry supports.
type SubentryType struct {
	Type                string
	SupportsReconfigure bool
	// New makes the subentry flow's handler.
	New func(*SubentryFlow) flow.Handler
}

// Options configure a Manager.
type Options struct {
	Log      *slog.Logger
	ReadOnly bool
	Store    storage.Options
}

// Env is what the manager needs from the rest of the instance, given to
// Attach once the registries and entities exist.
type Env struct {
	Registries *registry.Registries
	Entities   *entity.Manager
	// Component returns the entity component of a domain, setting it up if
	// needed; nil when hago has no such entity domain.
	Component func(domain string) *entity.Component
	// AddComponent records a set up integration or platform
	// (hass.config.components).
	AddComponent func(name string)
}

// Manager is ConfigEntries.
type Manager struct {
	hass  *core.Hass
	log   *slog.Logger
	store *storage.Store
	env   Env

	// setUp are the domains SetupDomain set up (async_setup_component
	// runs once per domain).
	setUp map[string]bool

	mu           sync.Mutex
	entries      map[string]*Entry
	order        []*Entry
	domainIdx    *orderedIndex[string, *Entry]
	uniqueIdx    map[string]*orderedIndex[any, *Entry]
	uniqueDomain []string // domains of uniqueIdx in insertion order
	integrations map[string]*Integration
	subs         []*func(Change, *Entry)
	fl           flows

	wg sync.WaitGroup
}

// New returns an empty manager; Load reads the store.
func New(h *core.Hass, o Options) *Manager {
	if o.Log == nil {
		o.Log = h.Log
	}
	so := o.Store
	so.ReadOnly = so.ReadOnly || o.ReadOnly
	so.Private = true
	if so.Migrate == nil {
		so.Migrate = migrateConfigEntries
	}
	m := &Manager{hass: h, log: o.Log, store: storage.New(h, storageVersion, storageMinor, StorageKey, so),
		integrations: map[string]*Integration{}}
	m.reset()
	m.initFlows()
	return m
}

func (m *Manager) reset() {
	m.entries = map[string]*Entry{}
	m.order = nil
	m.domainIdx = newOrderedIndex[string, *Entry]()
	m.uniqueIdx = map[string]*orderedIndex[any, *Entry]{}
	m.uniqueDomain = nil
}

// Register adds an integration's entry functions. Entries of domains
// nobody registered stay not loaded.
func (m *Manager) Register(i *Integration) {
	m.mu.Lock()
	m.integrations[i.Domain] = i
	m.mu.Unlock()
}

func (m *Manager) integration(domain string) *Integration {
	return m.integrations[domain] // m.mu held, or a read of a map only written before setup
}

// Wait blocks until the goroutines the manager started (retries, reloads,
// update listeners, flows) are done; for tests.
func (m *Manager) Wait() {
	m.wg.Wait()
	for _, f := range []*flow.Manager{m.fl.config, m.fl.options, m.fl.subentries} {
		f.Wait()
	}
	m.wg.Wait()
}

func (m *Manager) goTrack(fn func()) {
	m.wg.Go(func() {
		fn()
	})
}

func (m *Manager) logger(domain string) *slog.Logger {
	return m.log.With("logger", "homeassistant.components."+domain)
}

func (m *Manager) ownLog() *slog.Logger { return m.log.With("logger", "homeassistant.config_entries") }

// Load reads core.config_entries (async_initialize, before the
// registries are used).
func (m *Manager) Load() error {
	data, err := m.store.Load()
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.reset()
	d, ok := data.(*pyval.Dict)
	if !ok {
		m.mu.Unlock()
		m.cleanupUnknownIssueEntries()
		return nil
	}
	list, _ := d.GetStr("entries")
	l, _ := list.(*pyval.List)
	if l == nil {
		m.mu.Unlock()
		m.cleanupUnknownIssueEntries()
		return nil
	}
	for _, item := range l.Items {
		raw, ok := item.(*pyval.Dict)
		if !ok {
			m.mu.Unlock()
			return fmt.Errorf("%s: an entry is not an object", StorageKey)
		}
		e, err := m.decode(raw)
		if err != nil {
			m.mu.Unlock()
			return fmt.Errorf("%s: %w", StorageKey, err)
		}
		m.addLocked(e)
	}
	m.mu.Unlock()
	m.cleanupUnknownIssueEntries()
	return nil
}

func (m *Manager) cleanupUnknownIssueEntries() {
	if m.env.Registries == nil || m.env.Registries.Issues == nil {
		return
	}
	m.env.Registries.Issues.CleanupUnknownEntries(
		func(entryID string) bool { return m.Entry(entryID) != nil },
		func(entryID, subentryID string) bool {
			m.mu.Lock()
			defer m.mu.Unlock()
			e := m.entries[entryID]
			if e == nil {
				return false
			}
			for _, s := range e.subentries {
				if s.ID == subentryID {
					return true
				}
			}
			return false
		},
	)
}

func (m *Manager) decode(d *pyval.Dict) (*Entry, error) {
	str := func(k string) string { v, _ := d.GetStr(k); s, _ := v.(string); return s }
	nstrOf := func(k string) *string {
		v, _ := d.GetStr(k)
		if s, ok := v.(string); ok {
			return &s
		}
		return nil
	}
	integer := func(k string) int { v, _ := d.GetStr(k); i, _ := v.(int64); return int(i) }
	boolean := func(k string) bool { v, _ := d.GetStr(k); b, _ := v.(bool); return b }
	dict := func(k string) *pyval.Dict {
		v, _ := d.GetStr(k)
		if x, ok := v.(*pyval.Dict); ok {
			return x
		}
		return pyval.NewDict()
	}
	when := func(k string) (time.Time, error) {
		t, ok := core.ParseDatetime(str(k))
		if !ok {
			return time.Time{}, fmt.Errorf("entry %s: invalid %s", str("entry_id"), k)
		}
		return t, nil
	}
	created, err := when("created_at")
	if err != nil {
		return nil, err
	}
	modified, err := when("modified_at")
	if err != nil {
		return nil, err
	}
	uid, _ := d.GetStr("unique_id")
	e := &Entry{m: m, EntryID: str("entry_id"), Domain: str("domain"), title: str("title"), data: dict("data"),
		options: dict("options"), uniqueID: uid, version: integer("version"), minorVersion: integer("minor_version"),
		source: str("source"), prefDisableNewEntities: boolean("pref_disable_new_entities"),
		prefDisablePolling: boolean("pref_disable_polling"), discoveryKeys: dict("discovery_keys"),
		createdAt: created, modifiedAt: modified, state: NotLoaded}
	// try_parse_enum(ConfigEntryDisabler, ...): unknown values are None.
	if db := nstrOf("disabled_by"); db != nil && *db == DisabledByUser {
		e.disabledBy = db
	}
	subs, _ := d.GetStr("subentries")
	if sl, ok := subs.(*pyval.List); ok {
		for _, s := range sl.Items {
			sd, ok := s.(*pyval.Dict)
			if !ok {
				continue
			}
			get := func(k string) string { v, _ := sd.GetStr(k); x, _ := v.(string); return x }
			sub := &Subentry{ID: get("subentry_id"), Type: get("subentry_type"), Title: get("title"), Data: pyval.NewDict()}
			if v, ok := sd.GetStr("data"); ok {
				if dd, ok := v.(*pyval.Dict); ok {
					sub.Data = dd
				}
			}
			if v, _ := sd.GetStr("unique_id"); v != nil {
				if s, ok := v.(string); ok {
					sub.UniqueID = &s
				}
			}
			if sub.ID == "" {
				sub.ID = ulid.At(m.hass.Now())
			}
			e.subentries = append(e.subentries, sub)
		}
	}
	e.refreshViewLocked()
	return e, nil
}

// addLocked is ConfigEntryItems.__setitem__ (and _index_entry).
func (m *Manager) addLocked(e *Entry) {
	if _, dup := m.entries[e.EntryID]; dup {
		m.logger(e.Domain).Error("An entry with the id " + e.EntryID + " already exists")
		m.unindexLocked(m.entries[e.EntryID])
		m.order = slices.DeleteFunc(m.order, func(x *Entry) bool { return x.EntryID == e.EntryID })
	}
	m.checkUniqueIDLocked(e)
	m.entries[e.EntryID] = e
	m.order = append(m.order, e)
	m.indexLocked(e)
}

func (m *Manager) checkUniqueIDLocked(e *Entry) {
	if e.uniqueID == nil {
		return
	}
	if _, ok := e.uniqueID.(string); ok {
		return
	}
	m.logger(e.Domain).Error(fmt.Sprintf("Config entry '%s' from integration %s has an invalid unique_id '%s' of type %s when a string is expected, please %s",
		e.title, e.Domain, pyval.Str(e.uniqueID), pyval.TypeName(e.uniqueID), reportIssue(e.Domain)))
}

func uidKey(v any) any {
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Repr(v)
}

func (m *Manager) indexLocked(e *Entry) {
	m.domainIdx.add(e.Domain, e)
	if e.uniqueID == nil {
		return
	}
	idx := m.uniqueIdx[e.Domain]
	if idx == nil {
		idx = newOrderedIndex[any, *Entry]()
		m.uniqueIdx[e.Domain] = idx
		m.uniqueDomain = append(m.uniqueDomain, e.Domain)
	}
	idx.add(uidKey(e.uniqueID), e)
}

func (m *Manager) unindexLocked(e *Entry) {
	m.domainIdx.remove(e.Domain, e)
	if e.uniqueID == nil {
		return
	}
	if idx := m.uniqueIdx[e.Domain]; idx != nil {
		idx.remove(uidKey(e.uniqueID), e)
		if idx.empty() {
			delete(m.uniqueIdx, e.Domain)
			m.uniqueDomain = slices.DeleteFunc(m.uniqueDomain, func(d string) bool { return d == e.Domain })
		}
	}
}

func (m *Manager) deleteLocked(e *Entry) {
	m.unindexLocked(e)
	delete(m.entries, e.EntryID)
	m.order = slices.DeleteFunc(m.order, func(x *Entry) bool { return x == e })
}

// Attach connects the manager to the registries and entities: unique id
// collision issues, the disabled-entity reload handler, the device
// registry cleanup and shutdown.
func (m *Manager) Attach(env Env) {
	m.env = env
	m.UpdateIssues()
	m.setupDisabledHandler()
	m.setupDeviceCleanup()
	m.hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { m.shutdown() })
}

func (m *Manager) shutdown() {
	m.mu.Lock()
	entries := slices.Clone(m.order)
	m.mu.Unlock()
	for _, e := range entries {
		e.cancelRetrySetup()
	}
}

// Get is registry.ConfigEntries: the registry view of an entry, or nil.
func (m *Manager) Get(entryID string) *registry.ConfigEntry {
	if e := m.Entry(entryID); e != nil {
		return e.View()
	}
	return nil
}

// Entry returns an entry, or nil.
func (m *Manager) Entry(entryID string) *Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.entries[entryID]
}

// UnknownEntryError is UnknownEntry.
type UnknownEntryError struct{ EntryID string }

func (e *UnknownEntryError) Error() string { return e.EntryID }

// UnknownSubentryError is UnknownSubEntry.
type UnknownSubentryError struct{ SubentryID string }

func (e *UnknownSubentryError) Error() string { return e.SubentryID }

// OperationNotAllowedError is OperationNotAllowed.
type OperationNotAllowedError struct{ Msg string }

func (e *OperationNotAllowedError) Error() string { return e.Msg }

func (m *Manager) known(entryID string) (*Entry, error) {
	if e := m.Entry(entryID); e != nil {
		return e, nil
	}
	return nil, &UnknownEntryError{entryID}
}

// EntryIDs returns the ids of all entries.
func (m *Manager) EntryIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.order))
	for i, e := range m.order {
		out[i] = e.EntryID
	}
	return out
}

// Entries returns the entries of a domain ("" for all), as async_entries.
func (m *Manager) Entries(domain string, includeIgnore, includeDisabled bool) []*Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	src := m.order
	if domain != "" {
		src = m.domainIdx.get(domain)
	}
	var out []*Entry
	for _, e := range src {
		if (includeIgnore || e.source != SourceIgnore) && (includeDisabled || e.disabledBy == nil) {
			out = append(out, e)
		}
	}
	return out
}

// Domains returns the domains with entries (async_domains), in entry
// order.
func (m *Manager) Domains(includeIgnore, includeDisabled bool) []string {
	var out []string
	for _, e := range m.Entries("", includeIgnore, includeDisabled) {
		if !slices.Contains(out, e.Domain) {
			out = append(out, e.Domain)
		}
	}
	return out
}

// EntryForUniqueID is async_entry_for_domain_unique_id.
func (m *Manager) EntryForUniqueID(domain, uniqueID string) *Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	if idx := m.uniqueIdx[domain]; idx != nil {
		if l := idx.get(uniqueID); len(l) > 0 {
			return l[0]
		}
	}
	return nil
}

// Subscribe adds a listener for SIGNAL_CONFIG_ENTRY_CHANGED; it runs in
// the goroutine making the change. The returned function removes it.
func (m *Manager) Subscribe(fn func(Change, *Entry)) (remove func()) {
	p := &fn
	m.mu.Lock()
	m.subs = append(m.subs, p)
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		m.subs = deleteFunc(m.subs, p)
		m.mu.Unlock()
	}
}

func (m *Manager) dispatch(c Change, e *Entry) {
	m.mu.Lock()
	subs := slices.Clone(m.subs)
	m.mu.Unlock()
	for _, fn := range subs {
		(*fn)(c, e)
	}
}

func (m *Manager) scheduleSave() {
	m.store.DelaySave(m.dataToSave, saveDelay)
}

func (m *Manager) dataToSave() any {
	m.mu.Lock()
	defer m.mu.Unlock()
	l := pyval.NewList()
	for _, e := range m.order {
		// as_storage_fragment: a compact fragment with sorted keys.
		s, err := pyval.JSONDumps(e.asDictLocked(), pyval.JSONOptions{Orjson: true, SortKeys: true, Indent: -1})
		if err != nil {
			// Entries hold only JSON values (decoded from JSON or given by
			// integrations as such).
			panic(err)
		}
		l.Items = append(l.Items, pyval.RawJSON(s))
	}
	return pyval.DictOf("entries", l)
}

// Flush writes a pending save now.
func (m *Manager) Flush() error { return m.store.Flush() }

// NewEntry describes an entry to Add.
type NewEntry struct {
	EntryID               string // generated when empty
	Domain, Title, Source string
	Data, Options         *pyval.Dict
	DiscoveryKeys         *pyval.Dict
	UniqueID              *string
	Version, MinorVersion int
	DisabledBy            *string
	Subentries            []Subentry
}

// Add adds an entry and sets it up (async_add).
func (m *Manager) Add(ctx context.Context, n NewEntry) (*Entry, error) {
	now := m.hass.Now()
	var dk *pyval.Dict
	if n.DiscoveryKeys != nil {
		dk = n.DiscoveryKeys.Copy()
	} else {
		dk = pyval.NewDict()
	}
	e := &Entry{m: m, EntryID: n.EntryID, Domain: n.Domain, title: n.Title, data: n.Data, options: n.Options,
		version: n.Version, minorVersion: n.MinorVersion, source: n.Source, disabledBy: n.DisabledBy,
		discoveryKeys: dk, createdAt: now, modifiedAt: now, state: NotLoaded}
	if e.EntryID == "" {
		e.EntryID = ulid.At(now)
	}
	if n.UniqueID != nil {
		e.uniqueID = *n.UniqueID
	}
	if e.data == nil {
		e.data = pyval.NewDict()
	}
	if e.options == nil {
		e.options = pyval.NewDict()
	}
	for _, s := range n.Subentries {
		if s.ID == "" {
			s.ID = ulid.At(now)
		}
		if s.Data == nil {
			s.Data = pyval.NewDict()
		}
		e.subentries = append(e.subentries, &s)
	}
	m.mu.Lock()
	if _, dup := m.entries[e.EntryID]; dup {
		m.mu.Unlock()
		return nil, &core.HomeAssistantError{Msg: "An entry with the id " + e.EntryID + " already exists."}
	}
	e.refreshViewLocked()
	m.addLocked(e)
	m.mu.Unlock()
	m.UpdateIssues()
	m.dispatch(Added, e)
	if e.source != SourceIgnore {
		if _, err := m.Setup(ctx, e.EntryID); err != nil {
			m.scheduleSave()
			return e, err
		}
	}
	m.scheduleSave()
	return e, nil
}

// Remove removes, unloads and cleans up after an entry (async_remove).
// requireRestart is true when the entry could not be unloaded.
func (m *Manager) Remove(ctx context.Context, entryID string) (requireRestart bool, err error) {
	e := m.Entry(entryID)
	restart, err := m.removeKeepingRegistries(ctx, entryID)
	if err != nil {
		return false, err
	}
	m.cleanUp(e)
	return restart, nil
}

// removeKeepingRegistries is _async_remove: Remove without the device,
// entity and issue clean up.
func (m *Manager) removeKeepingRegistries(ctx context.Context, entryID string) (requireRestart bool, err error) {
	e, err := m.known(entryID)
	if err != nil {
		return false, err
	}
	e.setupLock.Lock()
	st, _ := e.State()
	var ok bool
	if !st.Recoverable() {
		ok = st != FailedUnload
	} else if ok, err = m.unloadLocked(ctx, e); err != nil {
		e.setupLock.Unlock()
		return false, err
	}
	m.mu.Lock()
	m.deleteLocked(e)
	m.mu.Unlock()
	m.removeEntry(ctx, e)
	m.UpdateIssues()
	m.scheduleSave()
	e.setupLock.Unlock()
	return !ok, nil
}

// removeEntry is ConfigEntry.async_remove.
func (m *Manager) removeEntry(ctx context.Context, e *Entry) {
	m.mu.Lock()
	old := e.modifiedAt
	e.modifiedAt = m.hass.Now()
	source := e.source
	integ := m.integration(e.Domain)
	m.mu.Unlock()
	if source == SourceIgnore || integ == nil || integ.Remove == nil {
		return
	}
	if err := integ.Remove(ctx, e); err != nil {
		m.logger(e.Domain).Error(fmt.Sprintf("Error calling entry remove callback %s for %s", e.Title(), e.Domain), "error", err)
		m.mu.Lock()
		e.modifiedAt = old
		m.mu.Unlock()
	}
}

// cleanUp is _async_clean_up.
func (m *Manager) cleanUp(e *Entry) {
	if r := m.env.Registries; r != nil {
		domain := e.Domain
		r.Devices.ClearConfigEntry(e.EntryID, &domain)
		r.Entities.ClearConfigEntry(e.EntryID)
		r.Issues.ClearConfigEntry(e.EntryID)
	}
	// A reauth flow of a removed entry has nothing to fix.
	m.abortReauthFlows(e.Domain, e.EntryID)
	m.dispatch(Removed, e)
}

// SetDisabledBy disables (DisabledByUser) or enables (nil) an entry and
// reloads it (async_set_disabled_by).
func (m *Manager) SetDisabledBy(ctx context.Context, entryID string, disabledBy *string) (bool, error) {
	e, err := m.known(entryID)
	if err != nil {
		return false, err
	}
	m.mu.Lock()
	if strPtrEq(e.disabledBy, disabledBy) {
		m.mu.Unlock()
		return true, nil
	}
	e.disabledBy = disabledBy
	e.refreshViewLocked()
	view := e.view
	m.mu.Unlock()
	m.scheduleSave()
	m.dispatch(Updated, e)
	r := m.env.Registries
	if r != nil {
		r.Issues.ConfigEntryDisabledByChanged(entryID)
		if disabledBy == nil {
			r.Devices.ConfigEntryDisabledByChanged(view)
			r.Entities.ConfigEntryDisabledByChanged(view)
		}
	}
	ok, err := m.Reload(ctx, entryID)
	if r != nil && disabledBy != nil {
		r.Devices.ConfigEntryDisabledByChanged(view)
		r.Entities.ConfigEntryDisabledByChanged(view)
	}
	return ok, err
}

func strPtrEq(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// Update are the fields async_update_entry changes; unset fields are kept.
type Update struct {
	Data, Options          *pyval.Dict
	Title                  *string
	UniqueID               *any // a pointer to the new unique id (a string or nil)
	Version, MinorVersion  *int
	PrefDisableNewEntities *bool
	PrefDisablePolling     *bool
	DiscoveryKeys          *pyval.Dict
	subentries             *[]*Subentry
}

// Update updates an entry (async_update_entry). It reports whether
// anything changed; when it did, the update listeners run.
func (m *Manager) Update(e *Entry, u Update) (bool, error) {
	m.mu.Lock()
	if m.entries[e.EntryID] != e {
		m.mu.Unlock()
		return false, &UnknownEntryError{e.EntryID}
	}
	changed, issues := false, false
	var removedSubs []string
	if u.UniqueID != nil && !pyval.Equal(e.uniqueID, *u.UniqueID) {
		newID := *u.UniqueID
		if s, ok := newID.(string); ok {
			if idx := m.uniqueIdx[e.Domain]; idx != nil && len(idx.get(s)) > 0 {
				m.logger(e.Domain).Error(fmt.Sprintf("Unique id of config entry '%s' from integration %s changed to '%s' which is already in use, please %s",
					e.title, e.Domain, s, reportIssue(e.Domain)))
			}
		}
		m.unindexLocked(e)
		e.uniqueID = newID
		m.checkUniqueIDLocked(e)
		m.indexLocked(e)
		changed, issues = true, true
	}
	if u.DiscoveryKeys != nil && !pyval.Equal(e.discoveryKeys, u.DiscoveryKeys) {
		e.discoveryKeys, changed = u.DiscoveryKeys, true
	}
	if u.MinorVersion != nil && *u.MinorVersion != e.minorVersion {
		e.minorVersion, changed = *u.MinorVersion, true
	}
	if u.PrefDisableNewEntities != nil && *u.PrefDisableNewEntities != e.prefDisableNewEntities {
		e.prefDisableNewEntities, changed = *u.PrefDisableNewEntities, true
	}
	if u.PrefDisablePolling != nil && *u.PrefDisablePolling != e.prefDisablePolling {
		e.prefDisablePolling, changed = *u.PrefDisablePolling, true
	}
	if u.Title != nil && *u.Title != e.title {
		e.title, changed = *u.Title, true
	}
	if u.Version != nil && *u.Version != e.version {
		e.version, changed = *u.Version, true
	}
	if u.Data != nil && !pyval.Equal(e.data, u.Data) {
		e.data, changed = u.Data, true
	}
	if u.Options != nil && !pyval.Equal(e.options, u.Options) {
		e.options, changed = u.Options, true
	}
	if u.subentries != nil && !subentriesEqual(e.subentries, *u.subentries) {
		for _, s := range e.subentries {
			if !slices.ContainsFunc(*u.subentries, func(n *Subentry) bool { return n.ID == s.ID }) {
				removedSubs = append(removedSubs, s.ID)
			}
		}
		e.subentries, changed = *u.subentries, true
	}
	if !changed {
		m.mu.Unlock()
		return false, nil
	}
	e.modifiedAt = m.hass.Now()
	e.refreshViewLocked()
	m.mu.Unlock()
	if issues {
		m.UpdateIssues()
	}
	if r := m.env.Registries; r != nil {
		domain := e.Domain
		for _, id := range removedSubs {
			r.Devices.ClearConfigSubentry(e.EntryID, id, &domain)
			r.Entities.ClearConfigSubentry(e.EntryID, id)
			r.Issues.ClearConfigSubentry(e.EntryID, id)
		}
	}
	m.saveAndNotify(e)
	return true, nil
}

func subentriesEqual(a, b []*Subentry) bool {
	return slices.EqualFunc(a, b, func(x, y *Subentry) bool {
		return x.ID == y.ID && x.Type == y.Type && x.Title == y.Title && strPtrEq(x.UniqueID, y.UniqueID) && pyval.Equal(x.Data, y.Data)
	})
}

func (m *Manager) saveAndNotify(e *Entry) {
	m.mu.Lock()
	listeners := slices.Clone(e.updateListeners)
	m.mu.Unlock()
	for _, fn := range listeners {
		m.goTrack(func() { (*fn)(context.Background(), e) })
	}
	m.scheduleSave()
	m.dispatch(Updated, e)
}

// RemoveSubentry removes a subentry (async_remove_subentry).
func (m *Manager) RemoveSubentry(e *Entry, subentryID string) (bool, error) {
	m.mu.Lock()
	subs := slices.Clone(e.subentries)
	m.mu.Unlock()
	i := slices.IndexFunc(subs, func(s *Subentry) bool { return s.ID == subentryID })
	if i < 0 {
		return false, &UnknownSubentryError{subentryID}
	}
	subs = slices.Delete(subs, i, i+1)
	return m.Update(e, Update{subentries: &subs})
}

// SubentryUpdate are the fields UpdateSubentry changes.
type SubentryUpdate struct {
	Data     *pyval.Dict
	Title    *string
	UniqueID **string
}

// UpdateSubentry updates a subentry (async_update_subentry).
func (m *Manager) UpdateSubentry(e *Entry, subentryID string, u SubentryUpdate) (bool, error) {
	m.mu.Lock()
	if m.entries[e.EntryID] != e {
		m.mu.Unlock()
		return false, &UnknownEntryError{e.EntryID}
	}
	i := slices.IndexFunc(e.subentries, func(s *Subentry) bool { return s.ID == subentryID })
	if i < 0 {
		m.mu.Unlock()
		return false, &UnknownSubentryError{subentryID}
	}
	s := *e.subentries[i]
	changed := false
	if u.UniqueID != nil && !strPtrEq(s.UniqueID, *u.UniqueID) {
		if id := *u.UniqueID; id != nil {
			for _, o := range e.subentries {
				if o.UniqueID != nil && *o.UniqueID == *id {
					m.mu.Unlock()
					return false, &flow.AbortFlow{Reason: "already_configured"}
				}
			}
		}
		s.UniqueID, changed = *u.UniqueID, true
	}
	if u.Title != nil && *u.Title != s.Title {
		s.Title, changed = *u.Title, true
	}
	if u.Data != nil && !pyval.Equal(s.Data, u.Data) {
		s.Data, changed = u.Data, true
	}
	if !changed {
		m.mu.Unlock()
		return false, nil
	}
	subs := slices.Clone(e.subentries)
	subs[i] = &s
	e.subentries = subs
	e.modifiedAt = m.hass.Now()
	e.refreshViewLocked()
	m.mu.Unlock()
	m.saveAndNotify(e)
	return true, nil
}

// UpdateIssues is async_update_issues: one repair issue per domain whose
// entries share a unique id.
func (m *Manager) UpdateIssues() {
	r := m.env.Registries
	if r == nil {
		return
	}
	type issue struct {
		id     string
		create registry.IssueCreate
	}
	var issues []issue
	m.mu.Lock()
	for _, domain := range m.uniqueDomain {
		idx := m.uniqueIdx[domain]
		for _, uid := range idx.keys {
			var entries []*Entry
			for _, e := range idx.get(uid) {
				if e.source != SourceIgnore {
					entries = append(entries, e)
				}
			}
			if len(entries) < 2 {
				continue
			}
			uidStr := pyval.Str(entries[0].uniqueID)
			titles := make([]string, len(entries))
			for i, e := range entries {
				titles[i] = "'" + e.title + "'"
			}
			ph := pyval.DictOf("domain", domain, "configure_url", "/config/integrations/integration/"+domain, "unique_id", uidStr)
			key := "config_entry_unique_id_collision"
			if len(titles) <= uniqueIDCollisionTitleLimit {
				_ = ph.Set("titles", strings.Join(titles, ", "))
			} else {
				key = "config_entry_unique_id_collision_many"
				_ = ph.Set("number_of_entries", fmt.Sprint(len(titles)))
				_ = ph.Set("titles", strings.Join(titles[:uniqueIDCollisionTitleLimit], ", "))
				_ = ph.Set("title_limit", fmt.Sprint(uniqueIDCollisionTitleLimit))
			}
			d := domain
			issues = append(issues, issue{issueUniqueIDCollision + "_" + domain + "_" + uidStr, registry.IssueCreate{
				BreaksInHAVersion: new("2025.11.0"),
				Data:              pyval.DictOf("issue_type", issueUniqueIDCollision, "unique_id", entries[0].uniqueID),
				IssueDomain:       &d, Severity: registry.SeverityError, TranslationKey: key, TranslationPlaceholders: ph,
			}})
			break // one issue per domain
		}
	}
	m.mu.Unlock()
	// async_refresh_issues: the collision issues not created again go.
	kept := map[string]bool{}
	for _, is := range issues {
		if _, err := r.Issues.GetOrCreate(homeAssistantDomain, is.id, is.create); err != nil {
			m.ownLog().Error("Creating issue "+is.id, "error", err)
		}
		kept[is.id] = true
	}
	for _, e := range r.Issues.List() {
		if e.Domain == homeAssistantDomain && strings.HasPrefix(e.IssueID, issueUniqueIDCollision+"_") && !kept[e.IssueID] {
			r.Issues.Delete(e.Domain, e.IssueID)
		}
	}
}

// reportIssue is async_suggest_report_issue for a built-in integration.
func reportIssue(domain string) string {
	return "create a bug report at https://github.com/home-assistant/core/issues?q=is%3Aopen+is%3Aissue+label%3A%22integration%3A+" + domain + "%22"
}

// errMsg is str() of an HA exception: "None" when raised without a
// message.
func errMsg(err error) string {
	if s := err.Error(); s != "" {
		return s
	}
	return "None"
}

const homeAssistantDomain = "homeassistant"

// RemoveConfigEntryDevice asks the entry's integration whether it lets
// the device go (the integration part of _async_remove_device); the
// caller removes the device.
func (m *Manager) RemoveConfigEntryDevice(ctx context.Context, entryID, deviceID string) error {
	e := m.Entry(entryID)
	if e == nil {
		return &core.HomeAssistantError{Msg: "Unknown config entry"}
	}
	m.mu.Lock()
	supported := e.supportsRemoveDevice != nil && *e.supportsRemoveDevice
	integ := m.integration(e.Domain)
	m.mu.Unlock()
	if !supported {
		return &core.HomeAssistantError{Msg: "Config entry does not support device removal"}
	}
	if integ == nil || integ.RemoveDevice == nil {
		return &core.HomeAssistantError{Msg: "Integration not found"}
	}
	ok, err := integ.RemoveDevice(ctx, e, deviceID)
	if err != nil {
		return err
	}
	if !ok {
		return &core.HomeAssistantError{Msg: "Failed to remove device entry, rejected by integration"}
	}
	return nil
}

// migrateConfigEntries is ConfigEntryStore._async_migrate_func (1.1 → 1.5).
func migrateConfigEntries(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > 1 {
		return nil, &storage.UnsupportedVersionError{Key: StorageKey, Found: oldMajor, Max: storageVersion}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	rawEntries, _ := d.GetStr("entries")
	entries, ok := rawEntries.(*pyval.List)
	if !ok {
		return d, nil
	}
	if oldMajor == 1 {
		if oldMinor < 2 {
			for _, item := range entries.Items {
				entry, ok := item.(*pyval.Dict)
				if !ok {
					continue
				}
				prefDisableNew, hasPref := entry.GetStr("pref_disable_new_entities")
				if !hasPref || prefDisableNew == nil {
					if sysRaw, ok := entry.GetStr("system_options"); ok {
						if sysOpts, ok := sysRaw.(*pyval.Dict); ok {
							if v, ok := sysOpts.GetStr("disable_new_entities"); ok {
								prefDisableNew = v
							}
						}
					}
				}
				if _, present := entry.GetStr("disabled_by"); !present {
					_ = entry.Set("disabled_by", nil)
				}
				if _, present := entry.GetStr("minor_version"); !present {
					_ = entry.Set("minor_version", int64(1))
				}
				if _, present := entry.GetStr("options"); !present {
					_ = entry.Set("options", pyval.NewDict())
				}
				if _, present := entry.GetStr("pref_disable_new_entities"); !present {
					_ = entry.Set("pref_disable_new_entities", prefDisableNew)
				}
				if _, present := entry.GetStr("pref_disable_polling"); !present {
					_ = entry.Set("pref_disable_polling", nil)
				}
				if _, present := entry.GetStr("unique_id"); !present {
					_ = entry.Set("unique_id", nil)
				}
			}
		}
		if oldMinor < 3 {
			const epochISO = "1970-01-01T00:00:00+00:00"
			for _, item := range entries.Items {
				entry, ok := item.(*pyval.Dict)
				if !ok {
					continue
				}
				_ = entry.Set("created_at", epochISO)
				_ = entry.Set("modified_at", epochISO)
			}
		}
		if oldMinor < 4 {
			for _, item := range entries.Items {
				entry, ok := item.(*pyval.Dict)
				if !ok {
					continue
				}
				_ = entry.Set("discovery_keys", pyval.NewDict())
			}
		}
		if oldMinor < 5 {
			for _, item := range entries.Items {
				entry, ok := item.(*pyval.Dict)
				if !ok {
					continue
				}
				if _, present := entry.GetStr("subentries"); !present {
					_ = entry.Set("subentries", pyval.NewDict())
				}
			}
		}
	}
	return d, nil
}
