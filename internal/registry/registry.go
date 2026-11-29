// Package registry implements Home Assistant's area, floor, label, category,
// device, entity and repairs issue registries at the storage versions of the
// pinned HA release: loading and saving their .storage files byte-for-byte as
// HA does, the indexes HA keeps, CRUD with HA's validation and error
// messages, the *_registry_updated events and the reactions between
// registries (removing an area, floor, label, category or device).
//
// Entries are immutable values: methods return copies and updates replace
// the stored entry, like HA's frozen dataclasses/attrs classes.
//
// Locking: each registry has its own mutex, held only while reading or
// replacing its own entries; events are fired and other registries called
// with no lock held, so listeners may call back into any registry.
package registry

import (
	"fmt"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
	"golang.org/x/text/cases"
)

// Save delays, as helpers/registry.py.
const (
	SaveDelay     = 10 * time.Second
	SaveDelayLong = 180 * time.Second
)

// Registry events.
const (
	EventAreaRegistryUpdated     = "area_registry_updated"
	EventCategoryRegistryUpdated = "category_registry_updated"
	EventDeviceRegistryUpdated   = "device_registry_updated"
	EventEntityRegistryUpdated   = "entity_registry_updated"
	EventFloorRegistryUpdated    = "floor_registry_updated"
	EventLabelRegistryUpdated    = "label_registry_updated"
	EventIssueRegistryUpdated    = "repairs_issue_registry_updated"
)

// StorageVersions are the version and minor version of each registry's
// storage file, by storage key.
var StorageVersions = map[string][2]int{
	AreaStorageKey:     {areaVersion, areaMinor},
	CategoryStorageKey: {categoryVersion, categoryMinor},
	DeviceStorageKey:   {deviceVersion, deviceMinor},
	EntityStorageKey:   {entityVersion, entityMinor},
	FloorStorageKey:    {floorVersion, floorMinor},
	IssueStorageKey:    {issueVersion, issueMinor},
	LabelStorageKey:    {labelVersion, labelMinor},
}

// ConfigEntry is what the registries need to know about a config entry.
type ConfigEntry struct {
	EntryID                string
	Domain                 string
	Title                  string
	DisabledBy             *string
	PrefDisableNewEntities bool
	PrefDisablePolling     bool
	Subentries             []string
}

// ConfigEntries looks config entries up (configentries.Manager); a nil
// ConfigEntries knows none.
type ConfigEntries interface {
	Get(entryID string) *ConfigEntry
}

// Options configure New.
type Options struct {
	// ReadOnly loads the registries without ever writing (migrate-check).
	ReadOnly bool
	// ConfigEntries resolves config entries; nil means none exist.
	ConfigEntries ConfigEntries
	// HAVersion is recorded as dismissed_version when an issue is ignored.
	HAVersion string
	// Store configures the delayed-write timers of the stores (tests).
	Store storage.Options
}

// Registries holds the registries of one instance.
type Registries struct {
	Hass       *core.Hass
	Areas      *AreaRegistry
	Floors     *FloorRegistry
	Labels     *LabelRegistry
	Categories *CategoryRegistry
	Devices    *DeviceRegistry
	Entities   *EntityRegistry
	Issues     *IssueRegistry

	opts Options
}

// New creates empty registries; call Load before use.
func New(h *core.Hass, o Options) *Registries {
	r := &Registries{Hass: h, opts: o}
	so := o.Store
	so.ReadOnly = o.ReadOnly
	withMigrate := func(fn func(int, int, any) (any, error)) storage.Options {
		cp := so
		cp.Migrate = fn
		return cp
	}
	r.Areas = &AreaRegistry{r: r, store: storage.New(h, areaVersion, areaMinor, AreaStorageKey, withMigrate(migrateAreas))}
	r.Floors = &FloorRegistry{r: r, store: storage.New(h, floorVersion, floorMinor, FloorStorageKey, withMigrate(migrateFloors))}
	r.Labels = &LabelRegistry{r: r, store: storage.New(h, labelVersion, labelMinor, LabelStorageKey, withMigrate(migrateLabels))}
	r.Categories = &CategoryRegistry{r: r, store: storage.New(h, categoryVersion, categoryMinor, CategoryStorageKey, withMigrate(migrateCategories))}
	r.Devices = &DeviceRegistry{r: r, store: storage.New(h, deviceVersion, deviceMinor, DeviceStorageKey, withMigrate(r.migrateDevices))}
	r.Entities = &EntityRegistry{r: r, store: storage.New(h, entityVersion, entityMinor, EntityStorageKey, withMigrate(r.migrateEntities))}
	r.Issues = &IssueRegistry{r: r, store: storage.New(h, issueVersion, issueMinor, IssueStorageKey, withMigrate(migrateIssues))}
	r.Areas.init()
	r.Floors.init()
	r.Labels.init()
	r.Categories.init()
	r.Devices.init()
	r.Entities.init()
	r.Issues.init()
	return r
}

// Load loads every registry from storage and sets up the listeners HA's
// registries install when they load. The device registry is loaded before
// the entity registry, as HA requires.
func (r *Registries) Load() error {
	loaders := []struct {
		key  string
		load func() error
	}{
		{FloorStorageKey, r.Floors.load},
		{LabelStorageKey, r.Labels.load},
		{CategoryStorageKey, r.Categories.load},
		{AreaStorageKey, r.Areas.load},
		{DeviceStorageKey, r.Devices.load},
		{EntityStorageKey, r.Entities.load},
		{IssueStorageKey, r.Issues.load},
	}
	for _, l := range loaders {
		if err := l.load(); err != nil {
			return fmt.Errorf("loading %s: %w", l.key, err)
		}
	}
	r.Areas.setupListeners()
	r.Devices.setupListeners()
	r.Entities.setupListeners()
	return nil
}

// SaveAll schedules a save of every registry (written by Flush or at final
// write), whether or not it changed.
func (r *Registries) SaveAll() {
	r.Areas.store.DelaySave(r.Areas.dataToSave, SaveDelay)
	r.Floors.store.DelaySave(r.Floors.dataToSave, SaveDelay)
	r.Labels.store.DelaySave(r.Labels.dataToSave, SaveDelay)
	r.Categories.store.DelaySave(r.Categories.dataToSave, SaveDelay)
	r.Devices.store.DelaySave(r.Devices.dataToSave, SaveDelay)
	r.Entities.store.DelaySave(r.Entities.dataToSave, SaveDelay)
	r.Issues.store.DelaySave(r.Issues.dataToSave, SaveDelay)
}

// Flush writes every registry with a pending save now.
func (r *Registries) Flush() error {
	for _, s := range []*storage.Store{r.Areas.store, r.Floors.store, r.Labels.store, r.Categories.store, r.Devices.store, r.Entities.store, r.Issues.store} {
		if err := s.Flush(); err != nil {
			return err
		}
	}
	return nil
}

func (r *Registries) configEntry(id string) *ConfigEntry {
	if r.opts.ConfigEntries == nil {
		return nil
	}
	return r.opts.ConfigEntries.Get(id)
}

func (r *Registries) now() time.Time { return r.Hass.Clock.Now() }

// scheduleSave is BaseRegistry.async_schedule_save.
func (r *Registries) scheduleSave(s *storage.Store, fn func() any) {
	delay := SaveDelayLong
	if r.Hass.State() == core.StateRunning {
		delay = SaveDelay
	}
	s.DelaySave(fn, delay)
}

func (r *Registries) fire(typ string, kv ...any) {
	_ = r.Hass.Bus.Fire(typ, pyval.DictOf(kv...), core.OriginLocal, nil)
}

// listen subscribes fn to typ for events whose action is one of actions.
func (r *Registries) listen(typ string, fn func(*pyval.Dict), actions ...string) {
	filter := func(d *pyval.Dict) bool {
		if len(actions) == 0 {
			return true
		}
		a, _ := d.GetStr("action")
		for _, want := range actions {
			if a == want {
				return true
			}
		}
		return false
	}
	_, _ = r.Hass.Bus.Listen(typ, func(e *core.Event) { fn(e.Data) }, filter)
}

func dataStr(d *pyval.Dict, key string) string {
	v, _ := d.GetStr(key)
	s, _ := v.(string)
	return s
}

func dataNstr(d *pyval.Dict, key string) *string {
	v, _ := d.GetStr(key)
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

// casefold is str.casefold (a Caser is not safe for concurrent use).
func casefold(s string) string { return cases.Fold().String(s) }

// NormalizeName is normalize_name: case folded, spaces removed.
func NormalizeName(name string) string {
	f := casefold(name)
	out := make([]rune, 0, len(f))
	for _, c := range f {
		if c != ' ' {
			out = append(out, c)
		}
	}
	return string(out)
}

// Error is a Python exception raised by HA's registry code. Error returns
// the message only, as str(exception) does.
type Error struct {
	// Kind is the exception class: ValueError, KeyError, TypeError or
	// HomeAssistantError.
	Kind string
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func valueError(format string, args ...any) error {
	return &Error{Kind: "ValueError", Msg: fmt.Sprintf(format, args...)}
}

func haError(format string, args ...any) error {
	return &Error{Kind: "HomeAssistantError", Msg: fmt.Sprintf(format, args...)}
}

// keyError is a missing-key KeyError; str() of a KeyError is the repr of
// the key.
func keyError(key string) error {
	return &Error{Kind: "KeyError", Msg: pyval.Repr(key)}
}
