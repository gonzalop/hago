// Package configentries is Home Assistant's config entries
// (homeassistant/config_entries.py without the flows): the
// core.config_entries store, the entry state machine, setup with retries,
// migration, unload, reload, removal and the platforms an entry forwards
// to.
package configentries

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// State is a ConfigEntryState.
type State string

// The entry states.
const (
	Loaded           State = "loaded"
	SetupError       State = "setup_error"
	MigrationError   State = "migration_error"
	SetupRetry       State = "setup_retry"
	NotLoaded        State = "not_loaded"
	FailedUnload     State = "failed_unload"
	SetupInProgress  State = "setup_in_progress"
	UnloadInProgress State = "unload_in_progress"
)

// Recoverable reports whether unload and reload are allowed in the state.
func (s State) Recoverable() bool {
	switch s {
	case MigrationError, FailedUnload, SetupInProgress, UnloadInProgress:
		return false
	}
	return true
}

// enumName is str() of the ConfigEntryState member, as HA's messages show
// it.
func (s State) enumName() string {
	names := map[State]string{
		Loaded: "LOADED", SetupError: "SETUP_ERROR", MigrationError: "MIGRATION_ERROR", SetupRetry: "SETUP_RETRY",
		NotLoaded: "NOT_LOADED", FailedUnload: "FAILED_UNLOAD", SetupInProgress: "SETUP_IN_PROGRESS",
		UnloadInProgress: "UNLOAD_IN_PROGRESS",
	}
	return "ConfigEntryState." + names[s]
}

// Sources of entries.
const (
	SourceUser   = "user"
	SourceIgnore = "ignore"
	SourceSystem = "system"
	SourceImport = "import"
)

// DisabledByUser is the only ConfigEntryDisabler.
const DisabledByUser = "user"

// Change is a ConfigEntryChange.
type Change string

// The changes dispatched to Subscribe listeners.
const (
	Added   Change = "added"
	Removed Change = "removed"
	Updated Change = "updated"
)

// Subentry is a ConfigSubentry.
type Subentry struct {
	ID       string
	Type     string
	Title    string
	UniqueID *string
	Data     *pyval.Dict
}

func (s *Subentry) asDict() *pyval.Dict {
	return pyval.DictOf("data", s.Data.Copy(), "subentry_id", s.ID, "subentry_type", s.Type, "title", s.Title,
		"unique_id", nstr(s.UniqueID))
}

// Entry is a ConfigEntry. Its fields are read through methods; they change
// only through the Manager.
type Entry struct {
	m *Manager

	// EntryID and Domain never change.
	EntryID string
	Domain  string

	// Guarded by m.mu.
	title                  string
	data, options          *pyval.Dict
	uniqueID               any // a string, or nil; HA tolerates other hashables
	version, minorVersion  int
	source                 string
	disabledBy             *string
	prefDisableNewEntities bool
	prefDisablePolling     bool
	discoveryKeys          *pyval.Dict
	subentries             []*Subentry
	createdAt, modifiedAt  time.Time

	state                                State
	reason                               *string
	errDomain, errKey                    *string
	errPlaceholders                      *pyval.Dict
	supportsUnload, supportsRemoveDevice *bool
	tries                                int
	cancelRetry                          func()
	onUnload                             []func()
	onStateChange                        []*func()
	updateListeners                      []*func(context.Context, *Entry)
	view                                 *registry.ConfigEntry
	setupLock                            sync.Mutex
	// reauthMu is _reauth_lock; reauthBusy counts reauth starts that
	// hold or wait for it (its locked()).
	reauthMu   sync.Mutex
	reauthBusy atomic.Int32
	inSetup    bool // the setup lock is held by a setup (forwarding is allowed)
}

// Title is the entry title.
func (e *Entry) Title() string { e.m.mu.Lock(); defer e.m.mu.Unlock(); return e.title }

// Data returns a copy of the entry data.
func (e *Entry) Data() *pyval.Dict { e.m.mu.Lock(); defer e.m.mu.Unlock(); return e.data.Copy() }

// Options returns a copy of the entry options.
func (e *Entry) Options() *pyval.Dict { e.m.mu.Lock(); defer e.m.mu.Unlock(); return e.options.Copy() }

// DiscoveryKeys returns a copy of the entry's discovery keys.
func (e *Entry) DiscoveryKeys() *pyval.Dict {
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	return e.discoveryKeys.Copy()
}

// UniqueID is the entry's unique id (a string or nil).
func (e *Entry) UniqueID() any { e.m.mu.Lock(); defer e.m.mu.Unlock(); return e.uniqueID }

// Source is the entry source.
func (e *Entry) Source() string { e.m.mu.Lock(); defer e.m.mu.Unlock(); return e.source }

// Version returns the entry's version and minor version.
func (e *Entry) Version() (int, int) {
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	return e.version, e.minorVersion
}

// DisabledBy is what disabled the entry, or nil.
func (e *Entry) DisabledBy() *string { e.m.mu.Lock(); defer e.m.mu.Unlock(); return e.disabledBy }

// State returns the entry state and its reason.
func (e *Entry) State() (State, *string) {
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	return e.state, e.reason
}

// Subentries returns the entry's subentries.
func (e *Entry) Subentries() []Subentry {
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	out := make([]Subentry, len(e.subentries))
	for i, s := range e.subentries {
		out[i] = *s
		out[i].Data = s.Data.Copy()
	}
	return out
}

// View is what the registries know of the entry. It is a snapshot: a new
// one is made whenever the entry changes.
func (e *Entry) View() *registry.ConfigEntry { e.m.mu.Lock(); defer e.m.mu.Unlock(); return e.view }

// OnUnload adds fn to the functions run when the entry unloads
// (async_on_unload); they run last added first.
func (e *Entry) OnUnload(fn func()) {
	e.m.mu.Lock()
	e.onUnload = append(e.onUnload, fn)
	e.m.mu.Unlock()
}

// OnStateChange adds fn to the functions run when the entry state changes;
// the returned function removes it.
func (e *Entry) OnStateChange(fn func()) (remove func()) {
	p := &fn
	e.m.mu.Lock()
	e.onStateChange = append(e.onStateChange, p)
	e.m.mu.Unlock()
	return func() {
		e.m.mu.Lock()
		e.onStateChange = deleteFunc(e.onStateChange, p)
		e.m.mu.Unlock()
	}
}

// AddUpdateListener adds fn to the listeners run (each in its own
// goroutine) when the entry is updated; the returned function removes it.
func (e *Entry) AddUpdateListener(fn func(context.Context, *Entry)) (remove func()) {
	p := &fn
	e.m.mu.Lock()
	e.updateListeners = append(e.updateListeners, p)
	e.m.mu.Unlock()
	return func() {
		e.m.mu.Lock()
		e.updateListeners = deleteFunc(e.updateListeners, p)
		e.m.mu.Unlock()
	}
}

func deleteFunc[T any](s []*T, p *T) []*T {
	for i, x := range s {
		if x == p {
			return append(s[:i:i], s[i+1:]...)
		}
	}
	return s
}

// refreshViewLocked makes a new registry view of the entry.
func (e *Entry) refreshViewLocked() {
	subs := make([]string, len(e.subentries))
	for i, s := range e.subentries {
		subs[i] = s.ID
	}
	e.view = &registry.ConfigEntry{EntryID: e.EntryID, Domain: e.Domain, Title: e.title, DisabledBy: e.disabledBy,
		PrefDisableNewEntities: e.prefDisableNewEntities, PrefDisablePolling: e.prefDisablePolling, Subentries: subs}
}

// asDictLocked is ConfigEntry.as_dict, the stored form, with sorted keys
// (cached_json_fragment_sorted).
func (e *Entry) asDictLocked() *pyval.Dict {
	subs := pyval.NewList()
	for _, s := range e.subentries {
		subs.Items = append(subs.Items, s.asDict())
	}
	return pyval.DictOf(
		"created_at", core.IsoFormat(e.createdAt),
		"data", e.data.Copy(),
		"disabled_by", nstr(e.disabledBy),
		"discovery_keys", e.discoveryKeys.Copy(),
		"domain", e.Domain,
		"entry_id", e.EntryID,
		"minor_version", int64(e.minorVersion),
		"modified_at", core.IsoFormat(e.modifiedAt),
		"options", e.options.Copy(),
		"pref_disable_new_entities", e.prefDisableNewEntities,
		"pref_disable_polling", e.prefDisablePolling,
		"source", e.source,
		"subentries", subs,
		"title", e.title,
		"unique_id", e.uniqueID,
		"version", int64(e.version),
	)
}

// jsonLocked is ConfigEntry.as_json_fragment, what the API sends.
func (e *Entry) jsonLocked() *pyval.Dict {
	integ := e.m.integration(e.Domain)
	subTypes := pyval.NewDict()
	supportsOptions, supportsReconfigure := false, false
	if integ != nil && integ.Flow != nil {
		if integ.Flow.SupportsOptions != nil {
			supportsOptions = integ.Flow.SupportsOptions(e)
		} else {
			supportsOptions = integ.Flow.Options != nil
		}
		// hasattr(handler, "async_step_reconfigure"); constructors only
		// keep their handle, so a throwaway one tells.
		supportsReconfigure = integ.Flow.SupportsReconfigure ||
			(integ.Flow.New != nil && integ.Flow.New(&ConfigFlow{m: e.m}).Step(SourceReconfigure) != nil)
		for _, t := range integ.Flow.SubentryTypes {
			r := t.SupportsReconfigure || (t.New != nil && t.New(&SubentryFlow{m: e.m}).Step(SourceReconfigure) != nil)
			_ = subTypes.Set(t.Type, pyval.DictOf("supports_reconfigure", r))
		}
	}
	return pyval.DictOf(
		"created_at", core.Timestamp(e.createdAt),
		"entry_id", e.EntryID,
		"domain", e.Domain,
		"modified_at", core.Timestamp(e.modifiedAt),
		"title", e.title,
		"source", e.source,
		"state", string(e.state),
		"supports_options", supportsOptions,
		"supports_remove_device", e.supportsRemoveDevice != nil && *e.supportsRemoveDevice,
		"supports_unload", e.supportsUnload != nil && *e.supportsUnload,
		"supports_reconfigure", supportsReconfigure,
		"supported_subentry_types", subTypes,
		"pref_disable_new_entities", e.prefDisableNewEntities,
		"pref_disable_polling", e.prefDisablePolling,
		"disabled_by", nstr(e.disabledBy),
		"reason", nstr(e.reason),
		"error_reason_translation_domain", nstr(e.errDomain),
		"error_reason_translation_key", nstr(e.errKey),
		"error_reason_translation_placeholders", dictOrNone(e.errPlaceholders),
		"num_subentries", int64(len(e.subentries)),
	)
}

// SupportsUnload reports whether the entry's integration supports unloading.
func (e *Entry) SupportsUnload() bool {
	e.m.mu.Lock()
	defer e.m.mu.Unlock()
	return e.supportsUnload != nil && *e.supportsUnload
}

// JSON is the entry as the API sends it (as_json_fragment).
func (e *Entry) JSON() *pyval.Dict { e.m.mu.Lock(); defer e.m.mu.Unlock(); return e.jsonLocked() }

func nstr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func dictOrNone(d *pyval.Dict) any {
	if d == nil {
		return nil
	}
	return d.Copy()
}

// PlatformSetup is an integration's async_setup_entry of one entity
// platform: it adds the entry's entities to p.
type PlatformSetup func(ctx context.Context, e *Entry, p *entity.Platform) error
