package registry

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/storage"
)

// EntityStorageKey is the entity registry's storage key.
const EntityStorageKey = "core.entity_registry"

const (
	entityVersion = 1
	entityMinor   = 24
)

// Limits from homeassistant.const.
const (
	MaxLengthStateDomain   = 64
	MaxLengthStateEntityID = 255
)

// OrphanedEntityKeepSeconds is ORPHANED_ENTITY_KEEP_SECONDS.
const OrphanedEntityKeepSeconds = 3600 * 24 * 30

// Entity disablers (RegistryEntryDisabler) and hiders.
const (
	EntityDisabledConfigEntry = "config_entry"
	EntityDisabledDevice      = "device"
	EntityDisabledHass        = "hass"
	EntityDisabledIntegration = "integration"
	EntityDisabledUser        = "user"

	EntityHiddenIntegration = "integration"
	EntityHiddenUser        = "user"
)

// Entity name parts (EntityNamePart).
const (
	NamePartArea         = "area"
	NamePartDevice       = "device"
	NamePartEntity       = "entity"
	NamePartFloor        = "floor"
	NamePartParentDevice = "parent_device"
)

var defaultEntityIDParts = []string{NamePartArea, NamePartParentDevice, NamePartDevice, NamePartEntity}

// EntityEntry is an entity registry entry. In Aliases a nil element is
// COMPUTED_NAME (the computed full entity name).
type EntityEntry struct {
	EntityID               string
	UniqueID               string
	Platform               string
	PreviousUniqueID       *string
	Aliases                []*string
	AreaID                 *string
	Categories             *pyval.Dict
	Capabilities           *pyval.Dict
	ConfigEntryID          *string
	ConfigSubentryID       *string
	CreatedAt              time.Time
	DeviceClass            *string
	DeviceID               *string
	DisabledBy             *string
	EntityCategory         *string
	HasEntityName          bool
	HiddenBy               *string
	Icon                   *string
	ID                     string
	Labels                 []string
	ModifiedAt             time.Time
	Name                   *string
	ObjectIDBase           *string
	Options                *pyval.Dict
	OriginalDeviceClass    *string
	OriginalIcon           *string
	OriginalName           *string
	SuggestedObjectID      *string
	SupportedFeatures      int64
	TranslationKey         *string
	UnitOfMeasurement      *string
	CompatAliases          []string
	CompatName             *string
	OriginalNameUnprefixed *string
}

// Domain is the entity id's domain.
func (e *EntityEntry) Domain() string {
	d, _, _ := strings.Cut(e.EntityID, ".")
	return d
}

// Disabled reports whether the entity is disabled.
func (e *EntityEntry) Disabled() bool { return e.DisabledBy != nil }

// Hidden reports whether the entity is hidden.
func (e *EntityEntry) Hidden() bool { return e.HiddenBy != nil }

// EntityName is the entity's own name, without the device name prefix.
func (e *EntityEntry) EntityName() string {
	switch {
	case e.Name != nil:
		return *e.Name
	case e.OriginalNameUnprefixed != nil:
		return *e.OriginalNameUnprefixed
	case e.OriginalName != nil:
		return *e.OriginalName
	}
	return ""
}

// NextNamePart is the next name part of the entity.
func (e *EntityEntry) NextNamePart() *string { return entityNextNamePart(e.AreaID, e.DeviceID) }

func entityNextNamePart(areaID, deviceID *string) *string {
	switch {
	case areaID != nil:
		return new("area")
	case deviceID != nil:
		return new("device")
	}
	return nil
}

// DeletedEntityEntry is a removed entity kept so that re-adding it restores
// its id and user customizations.
type DeletedEntityEntry struct {
	EntityID            string
	UniqueID            string
	Platform            string
	Aliases             []*string
	AreaID              *string
	Categories          *pyval.Dict
	ConfigEntryID       *string
	ConfigSubentryID    *string
	CreatedAt           time.Time
	DeviceClass         *string
	DisabledBy          *string
	DisabledByUndefined bool
	HiddenBy            *string
	HiddenByUndefined   bool
	Icon                *string
	ID                  string
	Labels              []string
	ModifiedAt          time.Time
	Name                *string
	Options             *pyval.Dict
	OptionsUndefined    bool
	OrphanedTimestamp   any
	CompatAliases       []string
}

// Domain is the entity id's domain.
func (e *DeletedEntityEntry) Domain() string {
	d, _, _ := strings.Cut(e.EntityID, ".")
	return d
}

type entityKey [3]string // domain, platform, unique_id

// EntityRegistry is helpers/entity_registry.py.
type EntityRegistry struct {
	r     *Registries
	store *storage.Store

	// wmu serializes mutations; it is never held while events are fired.
	wmu sync.Mutex
	// mu guards the maps for readers.
	mu           sync.RWMutex
	order        []string
	entities     map[string]*EntityEntry
	byID         map[string]string
	byKey        map[entityKey]string
	entryIdx     map[string]map[string]bool
	deviceIdx    map[string]map[string]bool
	areaIdx      map[string]map[string]bool
	labelIdx     map[string]map[string]bool
	deletedOrder []entityKey
	deleted      map[entityKey]*DeletedEntityEntry
	idParts      []string
}

func (er *EntityRegistry) init() {
	er.order = nil
	er.entities = map[string]*EntityEntry{}
	er.byID = map[string]string{}
	er.byKey = map[entityKey]string{}
	er.entryIdx = map[string]map[string]bool{}
	er.deviceIdx = map[string]map[string]bool{}
	er.areaIdx = map[string]map[string]bool{}
	er.labelIdx = map[string]map[string]bool{}
	er.deletedOrder = nil
	er.deleted = map[entityKey]*DeletedEntityEntry{}
	er.idParts = nil
}

func (e *EntityEntry) key() entityKey { return entityKey{e.Domain(), e.Platform, e.UniqueID} }

// put stores e (under mu), replacing the entry previously stored under
// oldEntityID ("" for a new entry). A renamed entry keeps its position.
func (er *EntityRegistry) put(oldEntityID string, e *EntityEntry) {
	if old := er.entities[oldEntityID]; oldEntityID != "" && old != nil {
		er.unindex(old)
		delete(er.entities, oldEntityID)
		if oldEntityID != e.EntityID {
			i := slices.Index(er.order, oldEntityID)
			er.order[i] = e.EntityID
		}
	} else if old := er.entities[e.EntityID]; old != nil {
		er.unindex(old)
	} else {
		er.order = append(er.order, e.EntityID)
	}
	er.entities[e.EntityID] = e
	er.byID[e.ID] = e.EntityID
	er.byKey[e.key()] = e.EntityID
	if e.ConfigEntryID != nil {
		addIndex(er.entryIdx, *e.ConfigEntryID, e.EntityID)
	}
	if e.DeviceID != nil {
		addIndex(er.deviceIdx, *e.DeviceID, e.EntityID)
	}
	if e.AreaID != nil {
		addIndex(er.areaIdx, *e.AreaID, e.EntityID)
	}
	for _, l := range e.Labels {
		addIndex(er.labelIdx, l, e.EntityID)
	}
}

func (er *EntityRegistry) unindex(e *EntityEntry) {
	delete(er.byID, e.ID)
	delete(er.byKey, e.key())
	if e.ConfigEntryID != nil {
		delIndex(er.entryIdx, *e.ConfigEntryID, e.EntityID)
	}
	if e.DeviceID != nil {
		delIndex(er.deviceIdx, *e.DeviceID, e.EntityID)
	}
	if e.AreaID != nil {
		delIndex(er.areaIdx, *e.AreaID, e.EntityID)
	}
	for _, l := range e.Labels {
		delIndex(er.labelIdx, l, e.EntityID)
	}
}

func (er *EntityRegistry) pop(entityID string) *EntityEntry {
	e := er.entities[entityID]
	er.unindex(e)
	delete(er.entities, entityID)
	er.order = slices.DeleteFunc(er.order, func(s string) bool { return s == entityID })
	return e
}

func (er *EntityRegistry) putDeleted(e *DeletedEntityEntry) {
	k := entityKey{e.Domain(), e.Platform, e.UniqueID}
	if _, ok := er.deleted[k]; !ok {
		er.deletedOrder = append(er.deletedOrder, k)
	}
	er.deleted[k] = e
}

func (er *EntityRegistry) popDeleted(k entityKey) *DeletedEntityEntry {
	e := er.deleted[k]
	if e != nil {
		delete(er.deleted, k)
		er.deletedOrder = slices.DeleteFunc(er.deletedOrder, func(x entityKey) bool { return x == k })
	}
	return e
}

func ecp(e *EntityEntry) *EntityEntry {
	if e == nil {
		return nil
	}
	c := *e
	return &c
}

// Get returns the entry for an entity id or registry id, or nil.
func (er *EntityRegistry) Get(entityIDOrUUID string) *EntityEntry {
	er.mu.RLock()
	defer er.mu.RUnlock()
	if e := er.entities[entityIDOrUUID]; e != nil {
		return ecp(e)
	}
	return ecp(er.entities[er.byID[entityIDOrUUID]])
}

// IsRegistered reports whether entityID is registered.
func (er *EntityRegistry) IsRegistered(entityID string) bool {
	er.mu.RLock()
	defer er.mu.RUnlock()
	return er.entities[entityID] != nil
}

// GetEntityID returns the entity id registered for (domain, platform,
// unique_id), or "".
func (er *EntityRegistry) GetEntityID(domain, platform, uniqueID string) string {
	er.mu.RLock()
	defer er.mu.RUnlock()
	return er.byKey[entityKey{domain, platform, uniqueID}]
}

func (er *EntityRegistry) listIdxLocked(idx map[string]bool) []*EntityEntry {
	if len(idx) == 0 {
		return nil
	}
	if len(idx) == 1 {
		for id := range idx {
			if e := er.entities[id]; e != nil {
				return []*EntityEntry{ecp(e)}
			}
		}
		return nil
	}
	out := make([]*EntityEntry, 0, len(idx))
	for _, id := range er.order {
		if idx[id] {
			out = append(out, ecp(er.entities[id]))
		}
	}
	return out
}

// List returns all entries.
func (er *EntityRegistry) List() []*EntityEntry {
	er.mu.RLock()
	defer er.mu.RUnlock()
	out := make([]*EntityEntry, 0, len(er.order))
	for _, id := range er.order {
		out = append(out, ecp(er.entities[id]))
	}
	return out
}

// ListDeleted returns the deleted entities.
func (er *EntityRegistry) ListDeleted() []*DeletedEntityEntry {
	er.mu.RLock()
	defer er.mu.RUnlock()
	out := make([]*DeletedEntityEntry, 0, len(er.deletedOrder))
	for _, k := range er.deletedOrder {
		c := *er.deleted[k]
		out = append(out, &c)
	}
	return out
}

// GetDeleted returns a copy of the deleted entity for (domain, platform,
// uniqueID), or nil if none exists.
func (er *EntityRegistry) GetDeleted(domain, platform, uniqueID string) *DeletedEntityEntry {
	er.mu.RLock()
	defer er.mu.RUnlock()
	d := er.deleted[entityKey{domain, platform, uniqueID}]
	if d == nil {
		return nil
	}
	c := *d
	return &c
}

// ForDevice is async_entries_for_device.
func (er *EntityRegistry) ForDevice(deviceID string, includeDisabled bool) []*EntityEntry {
	er.mu.RLock()
	out := er.listIdxLocked(er.deviceIdx[deviceID])
	er.mu.RUnlock()
	return slices.DeleteFunc(out, func(e *EntityEntry) bool { return e.Disabled() && !includeDisabled })
}

// ForArea is async_entries_for_area.
func (er *EntityRegistry) ForArea(areaID string) []*EntityEntry {
	er.mu.RLock()
	defer er.mu.RUnlock()
	return er.listIdxLocked(er.areaIdx[areaID])
}

// ForLabel is async_entries_for_label.
func (er *EntityRegistry) ForLabel(labelID string) []*EntityEntry {
	er.mu.RLock()
	defer er.mu.RUnlock()
	return er.listIdxLocked(er.labelIdx[labelID])
}

// ForConfigEntry is async_entries_for_config_entry.
func (er *EntityRegistry) ForConfigEntry(configEntryID string) []*EntityEntry {
	er.mu.RLock()
	defer er.mu.RUnlock()
	return er.listIdxLocked(er.entryIdx[configEntryID])
}

// ForCategory is async_entries_for_category.
func (er *EntityRegistry) ForCategory(scope, categoryID string) []*EntityEntry {
	return slices.DeleteFunc(er.List(), func(e *EntityEntry) bool {
		v, _ := e.Categories.GetStr(scope)
		s, _ := v.(string)
		return s == "" || s != categoryID
	})
}

// EntityIDParts returns the entity_id_parts setting (nil: the default).
func (er *EntityRegistry) EntityIDParts() []string {
	er.mu.RLock()
	defer er.mu.RUnlock()
	return slices.Clone(er.idParts)
}

// entityIDAvailable is _entity_id_available; must hold wmu.
func (er *EntityRegistry) entityIDAvailable(entityID string) bool {
	return er.entities[entityID] == nil && er.r.Hass.States.Available(entityID)
}

// GetAvailableEntityID is async_get_available_entity_id: domain.slug, with
// _2, _3, ... appended while the id is registered, in the state machine,
// reserved there, or in reserved. currentEntityID is treated as free.
func (er *EntityRegistry) GetAvailableEntityID(domain, suggestedObjectID string, currentEntityID string, reserved []string) (string, error) {
	er.wmu.Lock()
	defer er.wmu.Unlock()
	return er.availableEntityID(domain, suggestedObjectID, currentEntityID, reserved)
}

func (er *EntityRegistry) availableEntityID(domain, suggestedObjectID, currentEntityID string, reserved []string) (string, error) {
	preferred := domain + "." + slug.Slugify(suggestedObjectID, "_")
	if utf8.RuneCountInString(domain) > MaxLengthStateDomain {
		return "", valueError("Value %s for property domain has a maximum length of %d characters", domain, MaxLengthStateDomain)
	}
	test := strings.TrimRight(truncate(preferred, MaxLengthStateEntityID), "_")
	for tries := 1; (!er.entityIDAvailable(test) && test != currentEntityID) || slices.Contains(reserved, test); {
		tries++
		suffix := itoa(tries)
		test = truncate(preferred, MaxLengthStateEntityID-len(suffix)-1) + "_" + suffix
	}
	return test, nil
}

// truncate is s[:n] by code points.
func truncate(s string, n int) string {
	if n < 0 {
		n = 0
	}
	i := 0
	for pos := range s {
		if i == n {
			return s[:pos]
		}
		i++
	}
	return s
}

// GenerateEntityID is the deprecated async_generate_entity_id.
func (er *EntityRegistry) GenerateEntityID(domain, suggestedObjectID string, currentEntityID string, reserved []string) (string, error) {
	return er.GetAvailableEntityID(domain, suggestedObjectID, currentEntityID, reserved)
}

// fullNameArgs are the arguments of _async_get_full_entity_name.
type fullNameArgs struct {
	areaID, deviceID       *string
	fallback               string
	hasEntityName          bool
	name                   *string
	nextNamePart           *string
	originalName           *string
	originalNameUnprefixed Opt[*string]
	overriddenName         *string
	parts                  []string
	useNextNamePart        bool
}

// fullName is _async_get_full_entity_name. It reads the device, area and
// floor registries.
func (er *EntityRegistry) fullName(a fullNameArgs) string {
	if a.name == nil && a.overriddenName != nil {
		if *a.overriddenName == "" {
			return a.fallback
		}
		return *a.overriddenName
	}
	var rawDeviceName *string
	var deviceName, parentName string
	if a.deviceID != nil {
		if dev := er.r.Devices.Get(*a.deviceID); dev != nil {
			raw := dev.DisplayName()
			if dev.NameByUser == nil || *dev.NameByUser == "" {
				rawDeviceName = dev.Name
			} else {
				rawDeviceName = &raw
			}
			if !a.useNextNamePart || (a.nextNamePart != nil && *a.nextNamePart == NamePartDevice) {
				deviceName = raw
				if slices.Contains(a.parts, NamePartParentDevice) && dev.IsChild() &&
					(!a.useNextNamePart || *dev.NextNamePart() == NamePartParentDevice) {
					if p := er.r.Devices.Get(dev.ParentDeviceID); p != nil && !p.IsChild() {
						parentName = p.DisplayName()
					}
				}
			}
			if a.areaID == nil {
				a.areaID = er.r.Devices.EffectiveAreaID(dev)
			}
		}
	}
	var areaName, floorName string
	if (slices.Contains(a.parts, NamePartArea) || slices.Contains(a.parts, NamePartFloor)) && a.areaID != nil {
		if area := er.r.Areas.Get(*a.areaID); area != nil {
			areaName = area.Name
			if slices.Contains(a.parts, NamePartFloor) && area.FloorID != nil {
				if f := er.r.Floors.Get(*area.FloorID); f != nil {
					floorName = f.Name
				}
			}
		}
	}
	entityName := a.name
	if entityName == nil {
		unprefixed, ok := a.originalNameUnprefixed.Get()
		if !ok && !a.hasEntityName {
			unprefixed = stripPrefix(a.originalName, rawDeviceName)
		}
		entityName = a.originalName
		if unprefixed != nil {
			entityName = unprefixed
		}
	}
	names := map[string]string{
		NamePartArea:         areaName,
		NamePartDevice:       deviceName,
		NamePartFloor:        floorName,
		NamePartParentDevice: parentName,
	}
	if entityName != nil {
		names[NamePartEntity] = *entityName
	}
	var out []string
	for _, p := range a.parts {
		if n := names[p]; n != "" {
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return a.fallback
	}
	return strings.Join(out, " ")
}

// FullEntityName is async_get_full_entity_name.
func (er *EntityRegistry) FullEntityName(e *EntityEntry) string {
	return er.fullName(fullNameArgs{
		areaID: e.AreaID, deviceID: e.DeviceID, hasEntityName: e.HasEntityName,
		name: e.Name, nextNamePart: e.NextNamePart(), originalName: e.OriginalName,
		originalNameUnprefixed: Set(e.OriginalNameUnprefixed),
		parts:                  []string{NamePartParentDevice, NamePartDevice, NamePartEntity},
		useNextNamePart:        true,
	})
}

// LegacyFriendlyName is async_get_legacy_friendly_name.
func (er *EntityRegistry) LegacyFriendlyName(e *EntityEntry) string {
	return er.LegacyFriendlyNameFor(e, Opt[*string]{})
}

// LegacyFriendlyNameFor is async_get_legacy_friendly_name with the
// original_name argument: the entity's current name, which may not have
// reached the registry yet.
func (er *EntityRegistry) LegacyFriendlyNameFor(e *EntityEntry, originalName Opt[*string]) string {
	if e.CompatName != nil {
		return *e.CompatName
	}
	orig := e.OriginalName
	var unprefixed Opt[*string]
	if v, ok := originalName.Get(); !ok || pyval.PtrEqual(v, e.OriginalName) {
		unprefixed = Set(e.OriginalNameUnprefixed)
	} else {
		orig = v
	}
	return er.fullName(fullNameArgs{
		areaID: e.AreaID, deviceID: e.DeviceID, hasEntityName: e.HasEntityName,
		name: e.Name, nextNamePart: e.NextNamePart(), originalName: orig,
		originalNameUnprefixed: unprefixed,
		parts:                  []string{NamePartDevice, NamePartEntity},
	})
}

// Aliases is async_get_entity_aliases.
func (er *EntityRegistry) Aliases(e *EntityEntry, allowEmpty bool) []string {
	aliases := e.Aliases
	if len(aliases) == 0 {
		if allowEmpty {
			return []string{}
		}
		aliases = []*string{nil}
	}
	out := make([]string, 0, len(aliases))
	for _, a := range aliases {
		if a == nil {
			out = append(out, strings.TrimSpace(er.FullEntityName(e)))
		} else {
			out = append(out, strings.TrimSpace(*a))
		}
	}
	return out
}

// stripPrefix is _async_strip_prefix_from_entity_name.
func stripPrefix(entityName, prefix *string) *string {
	if entityName == nil || *entityName == "" || prefix == nil || *prefix == "" {
		return nil
	}
	prefixLower := casefold(*prefix)
	prefixLen := utf8.RuneCountInString(prefixLower)
	name := []rune(*entityName)
	cand := name[:min(prefixLen, len(name))]
	trueLen := len(cand)
	candFold := casefold(string(cand))
	if !strings.HasPrefix(candFold, prefixLower) {
		return nil
	}
	diff := utf8.RuneCountInString(candFold) - prefixLen
	for diff > 0 {
		trueLen--
		diff -= utf8.RuneCountInString(casefold(string(name[trueLen])))
	}
	if diff < 0 {
		return nil
	}
	rest := string(name[trueLen:])
	newName := strings.TrimLeft(rest, " -:")
	if newName == "" {
		return new("")
	}
	if len(newName) == len(rest) {
		return nil
	}
	first, _, _ := strings.Cut(newName, " ")
	if !isLower(first) {
		return &newName
	}
	r, size := utf8.DecodeRuneInString(newName)
	return new(strings.ToUpper(string(r)) + newName[size:])
}

// isLower is str.islower.
func isLower(s string) bool {
	cased := false
	for _, r := range s {
		if unicode.IsUpper(r) || unicode.IsTitle(r) {
			return false
		}
		if unicode.IsLower(r) {
			cased = true
		}
	}
	return cased
}

// unprefixOriginalName is _unprefix_original_name.
func (er *EntityRegistry) unprefixOriginalName(originalName *string, hasEntityName bool, deviceID *string) *string {
	if hasEntityName || deviceID == nil {
		return nil
	}
	dev := er.r.Devices.Get(*deviceID)
	if dev == nil {
		return nil
	}
	name := dev.DisplayName()
	if (dev.NameByUser == nil || *dev.NameByUser == "") && dev.Name == nil {
		return nil
	}
	return stripPrefix(originalName, &name)
}

// derivedDisabledBy is _derived_disabled_by.
func derivedDisabledBy(entry *ConfigEntry, dev *DeviceEntry) *string {
	if entry != nil && entry.DisabledBy != nil {
		return new(EntityDisabledConfigEntry)
	}
	if dev != nil && dev.Disabled() {
		return new(EntityDisabledDevice)
	}
	return nil
}

func isDerivedDisabledBy(v *string) bool {
	return v == nil || *v == EntityDisabledConfigEntry || *v == EntityDisabledDevice
}

func (er *EntityRegistry) configEntry(id *string) *ConfigEntry {
	if id == nil {
		return nil
	}
	return er.r.configEntry(*id)
}

func (er *EntityRegistry) device(id *string) *DeviceEntry {
	if id == nil {
		return nil
	}
	return er.r.Devices.Get(*id)
}

// validateItem is _validate_item.
func (er *EntityRegistry) validateItem(configEntryID, configSubentryID, deviceID, disabledBy, entityCategory, hiddenBy Opt[*string], oldConfigSubentryID *string) error {
	ce, ceSet := configEntryID.Get()
	if ceSet && ce != nil && *ce != "" && er.r.configEntry(*ce) == nil {
		return valueError("Can't link entity to unknown config entry %s", *ce)
	}
	if ceSet && ce != nil && *ce != "" && oldConfigSubentryID != nil && *oldConfigSubentryID != "" && !configSubentryID.IsSet() {
		return valueError("Can't change config entry without changing subentry")
	}
	if sub, ok := configSubentryID.Get(); ceSet && ce != nil && *ce != "" && ok && sub != nil && *sub != "" {
		entry := er.r.configEntry(*ce)
		if entry == nil || !slices.Contains(entry.Subentries, *sub) {
			return valueError("Config entry %s has no subentry %s", *ce, *sub)
		}
	}
	if d, ok := deviceID.Get(); ok && d != nil && *d != "" && er.r.Devices.Get(*d) == nil {
		return valueError("Device %s does not exist", *d)
	}
	if v, ok := disabledBy.Get(); ok && v != nil && *v != "" {
		switch *v {
		case EntityDisabledConfigEntry, EntityDisabledDevice, EntityDisabledHass, EntityDisabledIntegration, EntityDisabledUser:
		default:
			return valueError("disabled_by must be a RegistryEntryDisabler value, got %s", *v)
		}
	}
	if v, ok := entityCategory.Get(); ok && v != nil && *v != "" && *v != "config" && *v != "diagnostic" {
		return valueError("entity_category must be a valid EntityCategory instance, got %s", *v)
	}
	if v, ok := hiddenBy.Get(); ok && v != nil && *v != "" && *v != EntityHiddenIntegration && *v != EntityHiddenUser {
		return valueError("hidden_by must be a RegistryEntryHider value, got %s", *v)
	}
	return nil
}

// generateEntityID is _async_generate_entity_id; must hold wmu.
func (er *EntityRegistry) generateEntityID(areaID *string, currentEntityID string, deviceID *string, domain string, hasEntityName bool, name, objectIDBase *string, platform string, reserved []string, suggestedObjectID *string, uniqueID string) (string, error) {
	parts := er.EntityIDParts()
	if parts == nil {
		parts = defaultEntityIDParts
	}
	objectID := er.fullName(fullNameArgs{
		areaID:          areaID,
		deviceID:        deviceID,
		fallback:        platform + "_" + uniqueID,
		hasEntityName:   hasEntityName,
		name:            name,
		nextNamePart:    entityNextNamePart(areaID, deviceID),
		originalName:    objectIDBase,
		overriddenName:  suggestedObjectID,
		parts:           parts,
		useNextNamePart: true,
	})
	return er.availableEntityID(domain, objectID, currentEntityID, reserved)
}

// RegenerateEntityID is async_regenerate_entity_id: the entity id the entry
// would get now (pass AreaID/Name to preview unsaved changes).
func (er *EntityRegistry) RegenerateEntityID(e *EntityEntry, areaID, name Opt[*string], reserved []string) (string, error) {
	a, ok := areaID.Get()
	if !ok {
		a = e.AreaID
	}
	n, ok := name.Get()
	if !ok {
		n = e.Name
	}
	er.wmu.Lock()
	defer er.wmu.Unlock()
	return er.generateEntityID(a, e.EntityID, e.DeviceID, e.Domain(), e.HasEntityName, n, e.ObjectIDBase, e.Platform, reserved, e.SuggestedObjectID, e.UniqueID)
}

// EntityCreate holds the optional arguments of GetOrCreate.
type EntityCreate struct {
	// ObjectIDBase and SuggestedObjectID drive entity id generation if the
	// entity gets created; SuggestedObjectID has priority.
	ObjectIDBase      Opt[*string]
	SuggestedObjectID Opt[*string]
	// DisabledBy and HiddenBy only apply if the entity gets created.
	DisabledBy        Opt[*string]
	HiddenBy          *string
	GetInitialOptions func() *pyval.Dict

	Capabilities        Opt[*pyval.Dict]
	ConfigEntryID       Opt[*string]
	ConfigSubentryID    Opt[*string]
	DeviceID            Opt[*string]
	EntityCategory      Opt[*string]
	HasEntityName       Opt[bool]
	OriginalDeviceClass Opt[*string]
	OriginalIcon        Opt[*string]
	OriginalName        Opt[*string]
	SupportedFeatures   Opt[*int64]
	TranslationKey      Opt[*string]
	UnitOfMeasurement   Opt[*string]
}

// GetOrCreate returns the entity registered for (domain, platform,
// uniqueID), updating it, or creates it (restoring a deleted entity's id
// and customizations when there is one).
func (er *EntityRegistry) GetOrCreate(domain, platform, uniqueID string, o EntityCreate) (*EntityEntry, error) {
	var supported Opt[int64]
	if v, ok := o.SupportedFeatures.Get(); ok {
		if v == nil {
			supported = Set[int64](0)
		} else {
			supported = Set(*v)
		}
	}
	er.wmu.Lock()
	if entityID := er.entityIDLocked(domain, platform, uniqueID); entityID != "" {
		res, evs, err := er.updateLocked(entityID, entityUpdate{
			Capabilities:        o.Capabilities,
			ConfigEntryID:       o.ConfigEntryID,
			ConfigSubentryID:    o.ConfigSubentryID,
			DeviceID:            o.DeviceID,
			EntityCategory:      o.EntityCategory,
			HasEntityName:       o.HasEntityName,
			ObjectIDBase:        o.ObjectIDBase,
			OriginalDeviceClass: o.OriginalDeviceClass,
			OriginalIcon:        o.OriginalIcon,
			OriginalName:        o.OriginalName,
			SuggestedObjectID:   o.SuggestedObjectID,
			SupportedFeatures:   supported,
			TranslationKey:      o.TranslationKey,
			UnitOfMeasurement:   o.UnitOfMeasurement,
		})
		er.wmu.Unlock()
		er.finish(evs)
		return res, err
	}
	hidden := Opt[*string]{}
	if o.HiddenBy != nil {
		hidden = Set(o.HiddenBy)
	}
	if err := er.validateItem(o.ConfigEntryID, o.ConfigSubentryID, o.DeviceID, o.DisabledBy, o.EntityCategory, hidden, nil); err != nil {
		er.wmu.Unlock()
		return nil, err
	}
	now := er.r.now()
	e := &EntityEntry{
		Platform:  platform,
		UniqueID:  uniqueID,
		CreatedAt: now,
		Aliases:   []*string{nil},
		HiddenBy:  o.HiddenBy,
	}
	disabledBy := o.DisabledBy
	var options *pyval.Dict
	var entityID string
	k := entityKey{domain, platform, uniqueID}
	er.mu.Lock()
	deleted := er.popDeleted(k)
	er.mu.Unlock()
	if deleted != nil {
		e.Aliases = slices.Clone(deleted.Aliases)
		e.AreaID = deleted.AreaID
		e.Categories = dictCopy(deleted.Categories)
		e.CompatAliases = slices.Clone(deleted.CompatAliases)
		e.CreatedAt = deleted.CreatedAt
		e.DeviceClass = deleted.DeviceClass
		if !deleted.DisabledByUndefined {
			disabledBy = Set(deleted.DisabledBy)
		}
		if er.entityIDAvailable(deleted.EntityID) {
			entityID = deleted.EntityID
		}
		e.ID = deleted.ID
		if !deleted.HiddenByUndefined {
			e.HiddenBy = deleted.HiddenBy
		}
		e.Icon = deleted.Icon
		e.Labels = slices.Clone(deleted.Labels)
		e.Name = deleted.Name
		if !deleted.OptionsUndefined {
			options = dictCopy(deleted.Options)
		} else if o.GetInitialOptions != nil {
			options = o.GetInitialOptions()
		}
	} else if o.GetInitialOptions != nil {
		options = o.GetInitialOptions()
	}
	if e.Categories == nil {
		e.Categories = pyval.NewDict()
	}
	if options == nil {
		options = pyval.NewDict()
	}
	e.Options = dictCopy(options)
	e.DeviceID, _ = o.DeviceID.Get()
	e.HasEntityName, _ = o.HasEntityName.Get()
	e.ObjectIDBase, _ = o.ObjectIDBase.Get()
	e.SuggestedObjectID, _ = o.SuggestedObjectID.Get()
	if entityID == "" {
		var err error
		entityID, err = er.generateEntityID(e.AreaID, "", e.DeviceID, domain, e.HasEntityName, e.Name, e.ObjectIDBase, platform, nil, e.SuggestedObjectID, uniqueID)
		if err != nil {
			if deleted != nil {
				er.mu.Lock()
				er.putDeleted(deleted)
				er.mu.Unlock()
			}
			er.wmu.Unlock()
			return nil, err
		}
	}
	e.EntityID = entityID
	e.OriginalName, _ = o.OriginalName.Get()
	e.OriginalNameUnprefixed = er.unprefixOriginalName(e.OriginalName, e.HasEntityName, e.DeviceID)
	e.ConfigEntryID, _ = o.ConfigEntryID.Get()
	ce := er.configEntry(e.ConfigEntryID)
	if !disabledBy.IsSet() {
		disabledBy = Null()
		if ce != nil && ce.PrefDisableNewEntities {
			disabledBy = Str(EntityDisabledIntegration)
		}
	}
	e.DisabledBy, _ = disabledBy.Get()
	if isDerivedDisabledBy(e.DisabledBy) {
		e.DisabledBy = derivedDisabledBy(ce, er.device(e.DeviceID))
	}
	e.Capabilities, _ = o.Capabilities.Get()
	e.Capabilities = dictCopy(e.Capabilities)
	e.ConfigSubentryID, _ = o.ConfigSubentryID.Get()
	e.EntityCategory, _ = o.EntityCategory.Get()
	e.OriginalDeviceClass, _ = o.OriginalDeviceClass.Get()
	e.OriginalIcon, _ = o.OriginalIcon.Get()
	e.SupportedFeatures, _ = supported.Get()
	e.TranslationKey, _ = o.TranslationKey.Get()
	e.UnitOfMeasurement, _ = o.UnitOfMeasurement.Get()
	e.ModifiedAt = now
	if e.ID == "" {
		e.ID = randomHex()
	}
	er.mu.Lock()
	er.put("", e)
	er.mu.Unlock()
	er.wmu.Unlock()
	er.r.Hass.Log.Info("Registered new entity", "domain", domain, "platform", platform, "entity_id", entityID)
	er.finish([]func(){er.fireEvent(pyval.DictOf("action", "create", "entity_id", entityID))})
	return ecp(e), nil
}

func (er *EntityRegistry) entityIDLocked(domain, platform, uniqueID string) string {
	er.mu.RLock()
	defer er.mu.RUnlock()
	return er.byKey[entityKey{domain, platform, uniqueID}]
}

// finish schedules a save and runs the deferred actions (calls into other
// registries, then event firing); call with no lock held.
func (er *EntityRegistry) finish(actions []func()) {
	if len(actions) == 0 {
		return
	}
	er.scheduleSave()
	for _, a := range actions {
		a()
	}
}

func (er *EntityRegistry) fireEvent(data *pyval.Dict) func() {
	return func() { _ = er.r.Hass.Bus.Fire(EventEntityRegistryUpdated, data, core.OriginLocal, nil) }
}

// randomHex is uuid_util.random_uuid_hex.
func randomHex() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ownAreaIssueID is _own_area_without_own_name_issue_id.
func ownAreaIssueID(e *EntityEntry) string { return "entity_own_area_without_own_name_" + e.ID }

// Remove removes an entity, keeping a deleted-entity tombstone. Removing an
// unknown entity is not an error.
func (er *EntityRegistry) Remove(entityID string) {
	er.wmu.Lock()
	er.mu.Lock()
	if er.entities[entityID] == nil {
		er.mu.Unlock()
		er.wmu.Unlock()
		return
	}
	e := er.pop(entityID)
	var orphaned any
	if e.ConfigEntryID == nil || *e.ConfigEntryID == "" {
		orphaned = core.Timestamp(er.r.now())
	}
	er.putDeleted(&DeletedEntityEntry{
		Aliases:           e.Aliases,
		AreaID:            e.AreaID,
		Categories:        e.Categories,
		CompatAliases:     e.CompatAliases,
		ConfigEntryID:     e.ConfigEntryID,
		ConfigSubentryID:  e.ConfigSubentryID,
		CreatedAt:         e.CreatedAt,
		DeviceClass:       e.DeviceClass,
		DisabledBy:        e.DisabledBy,
		EntityID:          entityID,
		HiddenBy:          e.HiddenBy,
		Icon:              e.Icon,
		ID:                e.ID,
		Labels:            e.Labels,
		ModifiedAt:        er.r.now(),
		Name:              e.Name,
		Options:           e.Options,
		OrphanedTimestamp: orphaned,
		Platform:          e.Platform,
		UniqueID:          e.UniqueID,
	})
	er.mu.Unlock()
	er.wmu.Unlock()
	er.r.Issues.Delete(haDomain, ownAreaIssueID(e))
	er.finish([]func(){er.fireEvent(pyval.DictOf("action", "remove", "entity_id", entityID))})
}

const haDomain = "homeassistant"

// EntityUpdate holds the arguments of UpdateEntity; unset fields are
// unchanged. A derived DisabledBy (None, config_entry, device) is derived
// again from the config entry and device.
type EntityUpdate struct {
	Aliases             Opt[[]*string]
	AreaID              Opt[*string]
	Categories          Opt[*pyval.Dict]
	Capabilities        Opt[*pyval.Dict]
	ConfigEntryID       Opt[*string]
	ConfigSubentryID    Opt[*string]
	DeviceClass         Opt[*string]
	DeviceID            Opt[*string]
	DisabledBy          Opt[*string]
	EntityCategory      Opt[*string]
	HiddenBy            Opt[*string]
	Icon                Opt[*string]
	HasEntityName       Opt[bool]
	Labels              Opt[[]string]
	Name                Opt[*string]
	NewEntityID         Opt[string]
	NewUniqueID         Opt[string]
	OriginalDeviceClass Opt[*string]
	OriginalIcon        Opt[*string]
	OriginalName        Opt[*string]
	SupportedFeatures   Opt[int64]
	TranslationKey      Opt[*string]
	UnitOfMeasurement   Opt[*string]
}

// entityUpdate is EntityUpdate plus the private arguments of
// _async_update_entity.
type entityUpdate struct {
	Aliases                Opt[[]*string]
	AreaID                 Opt[*string]
	Categories             Opt[*pyval.Dict]
	Capabilities           Opt[*pyval.Dict]
	CompatName             Opt[*string]
	ConfigEntryID          Opt[*string]
	ConfigSubentryID       Opt[*string]
	DeviceClass            Opt[*string]
	DeviceID               Opt[*string]
	DisabledBy             Opt[*string]
	EntityCategory         Opt[*string]
	HiddenBy               Opt[*string]
	Icon                   Opt[*string]
	HasEntityName          Opt[bool]
	Labels                 Opt[[]string]
	Name                   Opt[*string]
	NewEntityID            Opt[string]
	NewUniqueID            Opt[string]
	ObjectIDBase           Opt[*string]
	Options                Opt[*pyval.Dict]
	OriginalDeviceClass    Opt[*string]
	OriginalIcon           Opt[*string]
	OriginalName           Opt[*string]
	OriginalNameUnprefixed Opt[*string]
	Platform               Opt[string]
	SuggestedObjectID      Opt[*string]
	SupportedFeatures      Opt[int64]
	TranslationKey         Opt[*string]
	UnitOfMeasurement      Opt[*string]
}

// UpdateEntity updates an entity (async_update_entity).
func (er *EntityRegistry) UpdateEntity(entityID string, u EntityUpdate) (*EntityEntry, error) {
	disabled := u.DisabledBy
	if v, ok := disabled.Get(); ok && isDerivedDisabledBy(v) {
		disabled = Null()
	}
	return er.update(entityID, entityUpdate{
		Aliases:             u.Aliases,
		AreaID:              u.AreaID,
		Categories:          u.Categories,
		Capabilities:        u.Capabilities,
		ConfigEntryID:       u.ConfigEntryID,
		ConfigSubentryID:    u.ConfigSubentryID,
		DeviceClass:         u.DeviceClass,
		DeviceID:            u.DeviceID,
		DisabledBy:          disabled,
		EntityCategory:      u.EntityCategory,
		HiddenBy:            u.HiddenBy,
		Icon:                u.Icon,
		HasEntityName:       u.HasEntityName,
		Labels:              u.Labels,
		Name:                u.Name,
		NewEntityID:         u.NewEntityID,
		NewUniqueID:         u.NewUniqueID,
		OriginalDeviceClass: u.OriginalDeviceClass,
		OriginalIcon:        u.OriginalIcon,
		OriginalName:        u.OriginalName,
		SupportedFeatures:   u.SupportedFeatures,
		TranslationKey:      u.TranslationKey,
		UnitOfMeasurement:   u.UnitOfMeasurement,
	})
}

// UpdateEntityOptions sets (or with nil removes) the options of a domain.
func (er *EntityRegistry) UpdateEntityOptions(entityID, domain string, options *pyval.Dict) (*EntityEntry, error) {
	er.wmu.Lock()
	er.mu.RLock()
	old := er.entities[entityID]
	er.mu.RUnlock()
	if old == nil || old.EntityID != entityID {
		er.wmu.Unlock()
		return nil, keyError(entityID)
	}
	n := pyval.NewDict()
	for i := range old.Options.Len() {
		k, v := old.Options.At(i)
		if k != domain {
			_ = n.Set(k, v)
		}
	}
	if options != nil {
		_ = n.Set(domain, dictCopy(options))
	}
	res, evs, err := er.updateLocked(entityID, entityUpdate{Options: Set(n)})
	er.wmu.Unlock()
	er.finish(evs)
	return res, err
}

// UpdateEntityPlatform moves an entity to another integration
// (async_update_entity_platform). Loaded entities must not be migrated;
// the caller checks that.
func (er *EntityRegistry) UpdateEntityPlatform(entityID, newPlatform string, newConfigEntryID, newConfigSubentryID Opt[*string], newUniqueID Opt[string], newDeviceID Opt[*string]) (*EntityEntry, error) {
	old := er.Get(entityID)
	if old == nil || old.EntityID != entityID {
		return nil, keyError(entityID)
	}
	if !newConfigEntryID.IsSet() && old.ConfigEntryID != nil {
		return nil, valueError("new_config_entry_id required because %s is already linked to a config entry", entityID)
	}
	return er.update(entityID, entityUpdate{
		NewUniqueID:      newUniqueID,
		ConfigEntryID:    newConfigEntryID,
		ConfigSubentryID: newConfigSubentryID,
		DeviceID:         newDeviceID,
		Platform:         Set(newPlatform),
	})
}

// UpdateSettings sets entity_id_parts (nil restores the default).
func (er *EntityRegistry) UpdateSettings(entityIDParts []string) {
	er.mu.Lock()
	if slices.Equal(er.idParts, entityIDParts) && (er.idParts == nil) == (entityIDParts == nil) {
		er.mu.Unlock()
		return
	}
	er.idParts = slices.Clone(entityIDParts)
	er.mu.Unlock()
	er.scheduleSave()
}

func (er *EntityRegistry) update(entityID string, u entityUpdate) (*EntityEntry, error) {
	er.wmu.Lock()
	res, evs, err := er.updateLocked(entityID, u)
	er.wmu.Unlock()
	er.finish(evs)
	return res, err
}

func aliasesEqual(a, b []*string) bool {
	return slices.EqualFunc(a, b, pyval.PtrEqual)
}

func aliasList(a []*string) *pyval.List {
	l := &pyval.List{Items: make([]any, len(a))}
	for i, s := range a {
		l.Items[i] = pyval.Ptr(s)
	}
	return l
}

// updateLocked is _async_update_entity; must hold wmu. It returns the
// events to fire once wmu is released.
func (er *EntityRegistry) updateLocked(entityID string, u entityUpdate) (*EntityEntry, []func(), error) {
	er.mu.RLock()
	old := er.entities[entityID]
	er.mu.RUnlock()
	if old == nil {
		return nil, nil, keyError(entityID)
	}
	if v, ok := u.DisabledBy.Get(); (ok && v == nil) ||
		(!ok && (u.ConfigEntryID.IsSet() || u.DeviceID.IsSet()) && isDerivedDisabledBy(old.DisabledBy)) {
		ceID := old.ConfigEntryID
		if v, ok := u.ConfigEntryID.Get(); ok {
			ceID = v
		}
		devID := old.DeviceID
		if v, ok := u.DeviceID.Get(); ok {
			devID = v
		}
		u.DisabledBy = Set(derivedDisabledBy(er.configEntry(ceID), er.device(devID)))
	}

	n := *old
	newValues := map[string]bool{}
	changes := pyval.NewDict()
	setStr := func(key string, o Opt[*string], dst **string) {
		if v, ok := o.Get(); ok && !pyval.PtrEqual(v, *dst) {
			_ = changes.Set(key, pyval.Ptr(*dst))
			*dst, newValues[key] = v, true
		}
	}
	if v, ok := u.Aliases.Get(); ok && !aliasesEqual(v, old.Aliases) {
		_ = changes.Set("aliases", aliasList(old.Aliases))
		n.Aliases, newValues["aliases"] = slices.Clone(v), true
	}
	setStr("area_id", u.AreaID, &n.AreaID)
	if v, ok := u.Categories.Get(); ok && !jsonEqual(v.OrNone(), old.Categories.OrNone()) {
		_ = changes.Set("categories", old.Categories)
		n.Categories, newValues["categories"] = dictCopy(v), true
	}
	if v, ok := u.Capabilities.Get(); ok && !jsonEqual(v.OrNone(), old.Capabilities.OrNone()) {
		_ = changes.Set("capabilities", old.Capabilities.OrNone())
		n.Capabilities, newValues["capabilities"] = dictCopy(v), true
	}
	setStr("compat_name", u.CompatName, &n.CompatName)
	setStr("config_entry_id", u.ConfigEntryID, &n.ConfigEntryID)
	setStr("config_subentry_id", u.ConfigSubentryID, &n.ConfigSubentryID)
	setStr("device_class", u.DeviceClass, &n.DeviceClass)
	setStr("device_id", u.DeviceID, &n.DeviceID)
	setStr("disabled_by", u.DisabledBy, &n.DisabledBy)
	setStr("entity_category", u.EntityCategory, &n.EntityCategory)
	setStr("hidden_by", u.HiddenBy, &n.HiddenBy)
	setStr("icon", u.Icon, &n.Icon)
	if v, ok := u.HasEntityName.Get(); ok && v != old.HasEntityName {
		_ = changes.Set("has_entity_name", old.HasEntityName)
		n.HasEntityName, newValues["has_entity_name"] = v, true
	}
	if v, ok := u.Labels.Get(); ok && !sameSet(uniq(v), old.Labels) {
		_ = changes.Set("labels", pyval.StrList(old.Labels))
		n.Labels, newValues["labels"] = uniq(v), true
	}
	setStr("name", u.Name, &n.Name)
	setStr("object_id_base", u.ObjectIDBase, &n.ObjectIDBase)
	if v, ok := u.Options.Get(); ok && !jsonEqual(v.OrNone(), old.Options.OrNone()) {
		_ = changes.Set("options", old.Options)
		n.Options, newValues["options"] = dictCopy(v), true
	}
	setStr("original_device_class", u.OriginalDeviceClass, &n.OriginalDeviceClass)
	setStr("original_icon", u.OriginalIcon, &n.OriginalIcon)
	setStr("original_name", u.OriginalName, &n.OriginalName)
	setStr("original_name_unprefixed", u.OriginalNameUnprefixed, &n.OriginalNameUnprefixed)
	if v, ok := u.Platform.Get(); ok && v != old.Platform {
		_ = changes.Set("platform", old.Platform)
		n.Platform, newValues["platform"] = v, true
	}
	setStr("suggested_object_id", u.SuggestedObjectID, &n.SuggestedObjectID)
	if v, ok := u.SupportedFeatures.Get(); ok && v != old.SupportedFeatures {
		_ = changes.Set("supported_features", old.SupportedFeatures)
		n.SupportedFeatures, newValues["supported_features"] = v, true
	}
	setStr("translation_key", u.TranslationKey, &n.TranslationKey)
	setStr("unit_of_measurement", u.UnitOfMeasurement, &n.UnitOfMeasurement)

	if len(newValues) > 0 || u.NewUniqueID.IsSet() {
		if err := er.validateItem(u.ConfigEntryID, u.ConfigSubentryID, u.DeviceID, u.DisabledBy, u.EntityCategory, u.HiddenBy, old.ConfigSubentryID); err != nil {
			return nil, nil, err
		}
	}
	if v, ok := u.NewEntityID.Get(); ok && v != old.EntityID {
		if !er.entityIDAvailable(v) {
			return nil, nil, valueError("Entity with this ID is already registered")
		}
		if !core.ValidEntityID(v) {
			return nil, nil, valueError("Invalid entity ID")
		}
		if d, _, _ := strings.Cut(v, "."); d != old.Domain() {
			return nil, nil, valueError("New entity ID should be same domain")
		}
		_ = changes.Set("entity_id", old.EntityID)
		n.EntityID, newValues["entity_id"] = v, true
	}
	if v, ok := u.NewUniqueID.Get(); ok {
		if conflict := er.entityIDLocked(old.Domain(), old.Platform, v); conflict != "" {
			return nil, nil, valueError("Unique id '%s' is already in use by '%s'", v, conflict)
		}
		_ = changes.Set("unique_id", old.UniqueID)
		prev := old.UniqueID
		n.UniqueID, n.PreviousUniqueID = v, &prev
		newValues["unique_id"] = true
	}
	if len(newValues) == 0 {
		return ecp(old), nil, nil
	}
	n.ModifiedAt = er.r.now()
	if !u.OriginalNameUnprefixed.IsSet() && (u.OriginalName.IsSet() || u.DeviceID.IsSet() || u.HasEntityName.IsSet()) {
		n.OriginalNameUnprefixed = er.unprefixOriginalName(n.OriginalName, n.HasEntityName, n.DeviceID)
	}
	if !u.CompatName.IsSet() && old.CompatName != nil && (newValues["device_id"] || newValues["has_entity_name"] || newValues["name"]) {
		n.CompatName = nil
	}
	// An entity without a name of its own is the main entity of its device,
	// so its own area belongs on the device instead.
	var childDevice *DeviceEntry
	var childArea *string
	if n.AreaID != nil && n.DeviceID != nil && n.EntityName() == "" {
		if newValues["device_id"] {
			if dev := er.r.Devices.Get(*n.DeviceID); dev != nil && dev.IsChild() && (dev.AreaID == nil || pyval.PtrEqual(dev.AreaID, n.AreaID)) {
				childDevice = dev
			}
		}
		if childDevice != nil {
			childArea = n.AreaID
			n.AreaID = nil
			changes.Delete("area_id")
			delete(newValues, "area_id")
			if old.AreaID != nil {
				_ = changes.Set("area_id", *old.AreaID)
				newValues["area_id"] = true
			}
		} else if newValues["area_id"] || newValues["name"] {
			return nil, nil, valueError("An entity without a name of its own cannot have an area of its own, set the area on its device instead")
		}
	}
	er.mu.Lock()
	er.put(old.EntityID, &n)
	er.mu.Unlock()
	changes.Delete("compat_name")
	changes.Delete("original_name_unprefixed")
	data := pyval.DictOf("action", "update", "entity_id", n.EntityID, "changes", changes)
	if n.EntityID != old.EntityID {
		_ = data.Set("old_entity_id", old.EntityID)
	}
	var actions []func()
	if childDevice != nil {
		// Before the entity event, so listeners never see the entity
		// without an area. Run once wmu is released: the device event's
		// listeners call back into this registry.
		id := childDevice.ID
		actions = append(actions, func() {
			_, _ = er.r.Devices.UpdateChildDevice(id, ChildDeviceUpdate{AreaID: Set(childArea)})
		})
	}
	return ecp(&n), append(actions, er.fireEvent(data)), nil
}

// ClearAreaID removes an area from entities and deleted entities.
func (er *EntityRegistry) ClearAreaID(areaID string) {
	for _, e := range er.ForArea(areaID) {
		_, _ = er.UpdateEntity(e.EntityID, EntityUpdate{AreaID: Null()})
	}
	er.editDeleted(func(d *DeletedEntityEntry) bool {
		if !pyval.PtrEqual(d.AreaID, &areaID) {
			return false
		}
		d.AreaID = nil
		return true
	})
}

// ClearLabelID removes a label from entities and deleted entities.
func (er *EntityRegistry) ClearLabelID(labelID string) {
	for _, e := range er.ForLabel(labelID) {
		er.wmu.Lock()
		er.mu.RLock()
		old := er.entities[e.EntityID]
		er.mu.RUnlock()
		var evs []func()
		if old != nil && slices.Contains(old.Labels, labelID) {
			_, evs, _ = er.updateLocked(e.EntityID, entityUpdate{Labels: Set(without(old.Labels, labelID))})
		}
		er.wmu.Unlock()
		er.finish(evs)
	}
	er.editDeleted(func(d *DeletedEntityEntry) bool {
		if !slices.Contains(d.Labels, labelID) {
			return false
		}
		d.Labels = without(d.Labels, labelID)
		return true
	})
}

func withoutCategory(cats *pyval.Dict, scope, categoryID string) (*pyval.Dict, bool) {
	if cats == nil {
		return nil, false
	}
	v, _ := cats.GetStr(scope)
	if s, _ := v.(string); s == "" || s != categoryID {
		return nil, false
	}
	n := cats.Copy()
	n.Delete(scope)
	return n, true
}

// ClearCategoryID removes a category from entities and deleted entities.
func (er *EntityRegistry) ClearCategoryID(scope, categoryID string) {
	for _, e := range er.List() {
		if _, ok := withoutCategory(e.Categories, scope, categoryID); !ok {
			continue
		}
		er.wmu.Lock()
		er.mu.RLock()
		old := er.entities[e.EntityID]
		er.mu.RUnlock()
		var evs []func()
		if old != nil {
			if cats, ok := withoutCategory(old.Categories, scope, categoryID); ok {
				_, evs, _ = er.updateLocked(e.EntityID, entityUpdate{Categories: Set(cats)})
			}
		}
		er.wmu.Unlock()
		er.finish(evs)
	}
	er.editDeleted(func(d *DeletedEntityEntry) bool {
		cats, ok := withoutCategory(d.Categories, scope, categoryID)
		if ok {
			d.Categories = cats
		}
		return ok
	})
}

// ClearConfigEntry removes the entities of a removed config entry and
// orphans its deleted entities.
func (er *EntityRegistry) ClearConfigEntry(configEntryID string) {
	for _, e := range er.ForConfigEntry(configEntryID) {
		er.Remove(e.EntityID)
	}
	now := core.Timestamp(er.r.now())
	er.editDeleted(func(d *DeletedEntityEntry) bool {
		if !pyval.PtrEqual(d.ConfigEntryID, &configEntryID) {
			return false
		}
		d.OrphanedTimestamp, d.ConfigEntryID = now, nil
		return true
	})
}

// PurgeExpiredOrphaned drops orphaned deleted entities older than
// OrphanedEntityKeepSeconds.
func (er *EntityRegistry) PurgeExpiredOrphaned() {
	now := core.Timestamp(er.r.now())
	er.wmu.Lock()
	er.mu.Lock()
	purged := false
	for _, k := range slices.Clone(er.deletedOrder) {
		if ts, ok := pyval.AsFloat(er.deleted[k].OrphanedTimestamp); ok && er.deleted[k].OrphanedTimestamp != nil && ts+OrphanedEntityKeepSeconds < now {
			er.popDeleted(k)
			purged = true
		}
	}
	er.mu.Unlock()
	er.wmu.Unlock()
	if purged {
		er.scheduleSave()
	}
}

// editDeleted applies fn to copies of the deleted entities and stores the
// ones it changed.
func (er *EntityRegistry) editDeleted(fn func(*DeletedEntityEntry) bool) {
	er.wmu.Lock()
	er.mu.Lock()
	changed := false
	for _, k := range er.deletedOrder {
		c := *er.deleted[k]
		if fn(&c) {
			er.deleted[k] = &c
			changed = true
		}
	}
	er.mu.Unlock()
	er.wmu.Unlock()
	if changed {
		er.scheduleSave()
	}
}

// deviceModified is async_device_modified.
func (er *EntityRegistry) deviceModified(d *pyval.Dict) {
	action := d.Str("action")
	deviceID := d.Str("device_id")
	if action == "remove" {
		removed, _ := d.GetStr("device")
		rd, _ := removed.(*pyval.Dict)
		var entryID, subID *string
		if rd != nil {
			entryID, subID = dataNstr(rd, "config_entry_id"), dataNstr(rd, "config_subentry_id")
		}
		for _, e := range er.ForDevice(deviceID, true) {
			if pyval.PtrEqual(e.ConfigEntryID, entryID) && pyval.PtrEqual(e.ConfigSubentryID, subID) {
				er.Remove(e.EntityID)
			} else if er.IsRegistered(e.EntityID) {
				_, _ = er.UpdateEntity(e.EntityID, EntityUpdate{DeviceID: Null()})
			}
		}
		return
	}
	if action != "update" {
		return
	}
	dev := er.r.Devices.Get(deviceID)
	if dev == nil {
		return
	}
	cv, _ := d.GetStr("changes")
	changes, _ := cv.(*pyval.Dict)
	if changes == nil {
		changes = pyval.NewDict()
	}
	if v, ok := changes.GetStr("config_entry_id"); ok {
		oldEntry, _ := v.(string)
		for _, e := range er.ForDevice(deviceID, true) {
			if pyval.PtrEqual(e.ConfigEntryID, &oldEntry) && oldEntry != dev.ConfigEntryID {
				er.Remove(e.EntityID)
			}
		}
	}
	if v, ok := changes.GetStr("config_subentry_id"); ok {
		oldSub, isStr := v.(string)
		for _, e := range er.ForDevice(deviceID, true) {
			subMatches := (isStr && pyval.PtrEqual(e.ConfigSubentryID, &oldSub)) || (!isStr && e.ConfigSubentryID == nil)
			if pyval.PtrEqual(e.ConfigEntryID, &dev.ConfigEntryID) && subMatches && !pyval.PtrEqual(e.ConfigSubentryID, dev.ConfigSubentryID) {
				er.Remove(e.EntityID)
			}
		}
	}
	_, byUser := changes.GetStr("name_by_user")
	if _, byName := changes.GetStr("name"); byUser || byName {
		devName := dev.DisplayName()
		for _, e := range er.ForDevice(deviceID, true) {
			u := entityUpdate{}
			if !e.HasEntityName {
				// When a user renames a device, pin the previously stripped
				// original name so the new device name is not prefixed twice.
				if byUser && e.Name == nil {
					u.Name = Set(e.OriginalNameUnprefixed)
				}
				var prefix *string
				if devName != "" {
					prefix = &devName
				}
				u.OriginalNameUnprefixed = Set(stripPrefix(e.OriginalName, prefix))
			}
			if e.CompatName != nil {
				u.CompatName = Null()
			}
			_, _ = er.update(e.EntityID, u)
		}
	}
	if _, ok := changes.GetStr("disabled_by"); !ok {
		return
	}
	for _, e := range er.ForDevice(deviceID, true) {
		if !isDerivedDisabledBy(e.DisabledBy) {
			continue
		}
		disabled := derivedDisabledBy(er.configEntry(e.ConfigEntryID), dev)
		if pyval.PtrEqual(disabled, e.DisabledBy) {
			continue
		}
		_, _ = er.update(e.EntityID, entityUpdate{DisabledBy: Set(disabled)})
	}
}

// setupListeners installs the listeners HA's entity registry sets up on
// load: device changes, label/category removal and the "own area without
// own name" repair issue.
func (er *EntityRegistry) setupListeners() {
	er.r.listen(EventDeviceRegistryUpdated, er.deviceModified)
	er.r.listen(EventLabelRegistryUpdated, func(d *pyval.Dict) {
		er.ClearLabelID(d.Str("label_id"))
	}, "remove")
	er.r.listen(EventCategoryRegistryUpdated, func(d *pyval.Dict) {
		er.ClearCategoryID(d.Str("scope"), d.Str("category_id"))
	}, "remove")
	issueFields := []string{"area_id", "device_id", "entity_id", "has_entity_name", "name", "original_name"}
	_, _ = er.r.Hass.Bus.Listen(EventEntityRegistryUpdated, func(ev *core.Event) {
		if e := er.Get(ev.Data.Str("entity_id")); e != nil {
			er.syncOwnAreaIssue(e)
		}
	}, func(d *pyval.Dict) bool {
		switch d.Str("action") {
		case "create":
			return true
		case "update":
			cv, _ := d.GetStr("changes")
			changes, _ := cv.(*pyval.Dict)
			for _, f := range issueFields {
				if changes != nil {
					if _, ok := changes.GetStr(f); ok {
						return true
					}
				}
			}
		}
		return false
	})
	if !er.r.Hass.State().IsRunning() {
		_, _ = er.r.Hass.Bus.Listen(core.EventHomeAssistantStart, func(*core.Event) {
			for _, e := range er.List() {
				if hasOwnAreaWithoutOwnName(e) {
					er.syncOwnAreaIssue(e)
				}
			}
		}, nil)
	}
	// TODO(stage 1.4): restore-state sync (write_unavailable_state at start,
	// sync_restored_state) belongs to the entity model.
	const cleanupInterval = 24 * time.Hour
	er.r.Hass.TrackTimeInterval(cleanupInterval, func(time.Time) {
		er.PurgeExpiredOrphaned()
	})
}

func hasOwnAreaWithoutOwnName(e *EntityEntry) bool {
	return e.AreaID != nil && e.DeviceID != nil && e.EntityName() == ""
}

func (er *EntityRegistry) syncOwnAreaIssue(e *EntityEntry) {
	if !hasOwnAreaWithoutOwnName(e) {
		er.r.Issues.Delete(haDomain, ownAreaIssueID(e))
		return
	}
	devID := ""
	if e.DeviceID != nil {
		devID = *e.DeviceID
	}
	_, _ = er.r.Issues.GetOrCreate(haDomain, ownAreaIssueID(e), IssueCreate{
		Severity:       SeverityWarning,
		TranslationKey: "entity_own_area_without_own_name",
		TranslationPlaceholders: pyval.DictOf(
			"entity_id", e.EntityID,
			"entity_settings_url", "/config/devices/device/"+devID+"?more-info-entity-id="+e.EntityID+"&more-info-view=settings",
		),
	})
}

func (er *EntityRegistry) scheduleSave() { er.r.scheduleSave(er.store, er.dataToSave) }

func (er *EntityRegistry) load() error {
	data, err := er.store.Load()
	if err != nil {
		return err
	}
	er.wmu.Lock()
	defer er.wmu.Unlock()
	er.mu.Lock()
	er.init()
	if data == nil {
		er.mu.Unlock()
		return nil
	}
	err = er.decode(data)
	er.mu.Unlock()
	if err != nil {
		return err
	}
	// A stored derived disabled_by can be stale; derive it again.
	changed := false
	now := er.r.now()
	for _, id := range slices.Clone(er.order) {
		e := er.entities[id]
		if !isDerivedDisabledBy(e.DisabledBy) {
			continue
		}
		d := derivedDisabledBy(er.configEntry(e.ConfigEntryID), er.device(e.DeviceID))
		if pyval.PtrEqual(d, e.DisabledBy) {
			continue
		}
		c := *e
		c.DisabledBy, c.ModifiedAt = d, now
		er.mu.Lock()
		er.put(id, &c)
		er.mu.Unlock()
		changed = true
	}
	if changed {
		er.scheduleSave()
	}
	return nil
}

func validEnum(v *string, values ...string) *string {
	if v == nil || *v == "" || !slices.Contains(values, *v) {
		return nil
	}
	return v
}

// decode loads a stored payload; must hold mu.
func (er *EntityRegistry) decode(data any) error {
	top, err := newFields(data)
	if err != nil {
		return err
	}
	for _, item := range top.list("entities") {
		f, err := newFields(item)
		if err != nil {
			return err
		}
		entityID := f.str("entity_id")
		platform := f.str("platform")
		uid, _ := f.raw("unique_id")
		uniqueID, ok := uid.(string)
		if f.err != nil {
			return f.err
		}
		if !ok {
			// HA accepts hashable non-string unique ids from old stores; hago
			// keeps entries keyed by string ids only.
			er.r.Hass.Log.Error("Entity registry entry could not be loaded: non-string unique_id", "entity_id", entityID, "platform", platform)
			continue
		}
		e := &EntityEntry{
			Aliases:             f.nstrs("aliases_v2"),
			AreaID:              f.nstr("area_id"),
			Categories:          f.dict("categories"),
			Capabilities:        f.ndict("capabilities"),
			CompatAliases:       f.strs("aliases"),
			CompatName:          f.nstr("compat_name"),
			ConfigEntryID:       f.nstr("config_entry_id"),
			ConfigSubentryID:    f.nstr("config_subentry_id"),
			CreatedAt:           f.time("created_at"),
			DeviceClass:         f.nstr("device_class"),
			DeviceID:            f.nstr("device_id"),
			DisabledBy:          emptyNil(f.nstr("disabled_by")),
			EntityCategory:      emptyNil(f.nstr("entity_category")),
			EntityID:            entityID,
			HiddenBy:            emptyNil(f.nstr("hidden_by")),
			Icon:                f.nstr("icon"),
			ID:                  f.str("id"),
			HasEntityName:       f.boolean("has_entity_name"),
			Labels:              f.strSet("labels"),
			ModifiedAt:          f.time("modified_at"),
			Name:                f.nstr("name"),
			ObjectIDBase:        f.optNstr("object_id_base"),
			Options:             f.dict("options"),
			OriginalDeviceClass: f.nstr("original_device_class"),
			OriginalIcon:        f.nstr("original_icon"),
			OriginalName:        f.nstr("original_name"),
			Platform:            platform,
			SuggestedObjectID:   f.nstr("suggested_object_id"),
			SupportedFeatures:   f.integer("supported_features"),
			TranslationKey:      f.nstr("translation_key"),
			UniqueID:            uniqueID,
			PreviousUniqueID:    f.nstr("previous_unique_id"),
			UnitOfMeasurement:   f.nstr("unit_of_measurement"),
		}
		if f.err != nil {
			return f.err
		}
		if _, _, err := core.SplitEntityID(entityID); err != nil {
			er.r.Hass.Log.Error("Entity registry entry could not be loaded", "entity_id", entityID, "error", err)
			continue
		}
		// TODO: the device may be a pre-split composite device id
		// (_split_device_id); hago keeps the stored id.
		e.OriginalNameUnprefixed = er.unprefixOriginalName(e.OriginalName, e.HasEntityName, e.DeviceID)
		if old := er.entities[entityID]; old != nil {
			er.put(entityID, e)
		} else {
			er.put("", e)
		}
	}
	for _, item := range top.list("deleted_entities") {
		f, err := newFields(item)
		if err != nil {
			return err
		}
		uid, _ := f.raw("unique_id")
		uniqueID, ok := uid.(string)
		e := &DeletedEntityEntry{
			Aliases:             f.nstrs("aliases_v2"),
			AreaID:              f.nstr("area_id"),
			Categories:          f.dict("categories"),
			CompatAliases:       f.strs("aliases"),
			ConfigEntryID:       f.nstr("config_entry_id"),
			ConfigSubentryID:    f.nstr("config_subentry_id"),
			CreatedAt:           f.time("created_at"),
			DeviceClass:         f.nstr("device_class"),
			DisabledBy:          f.nstr("disabled_by"),
			DisabledByUndefined: f.boolean("disabled_by_undefined"),
			EntityID:            f.str("entity_id"),
			HiddenBy:            f.nstr("hidden_by"),
			HiddenByUndefined:   f.boolean("hidden_by_undefined"),
			Icon:                f.nstr("icon"),
			ID:                  f.str("id"),
			Labels:              f.strSet("labels"),
			ModifiedAt:          f.time("modified_at"),
			Name:                f.nstr("name"),
			Options:             f.dict("options"),
			OptionsUndefined:    f.boolean("options_undefined"),
			Platform:            f.str("platform"),
			UniqueID:            uniqueID,
		}
		e.OrphanedTimestamp, _ = f.raw("orphaned_timestamp")
		if f.err != nil {
			return f.err
		}
		if _, _, err := core.SplitEntityID(e.EntityID); err != nil || !ok {
			continue
		}
		if e.DisabledByUndefined {
			e.DisabledBy = nil
		} else {
			e.DisabledBy = validEnum(e.DisabledBy, EntityDisabledConfigEntry, EntityDisabledDevice, EntityDisabledHass, EntityDisabledIntegration, EntityDisabledUser)
		}
		if e.HiddenByUndefined {
			e.HiddenBy = nil
		} else {
			e.HiddenBy = validEnum(e.HiddenBy, EntityHiddenIntegration, EntityHiddenUser)
		}
		if e.OptionsUndefined {
			e.Options = pyval.NewDict()
		}
		er.putDeleted(e)
	}
	if !top.has("settings") {
		return top.err
	}
	settings := top.dict("settings")
	if top.err != nil {
		return top.err
	}
	sf := &fields{d: settings}
	if v, ok := sf.raw("entity_id_parts"); ok && v != nil {
		er.idParts = sf.strs("entity_id_parts")
	}
	if sf.err != nil {
		return sf.err
	}
	return top.err
}

func (e *EntityEntry) storageFragment() pyval.RawJSON {
	return rawJSON(pyval.DictOf(
		"aliases", pyval.StrList(e.CompatAliases),
		"aliases_v2", aliasList(e.Aliases),
		"area_id", pyval.Ptr(e.AreaID),
		"categories", e.Categories,
		"capabilities", e.Capabilities.OrNone(),
		"compat_name", pyval.Ptr(e.CompatName),
		"config_entry_id", pyval.Ptr(e.ConfigEntryID),
		"config_subentry_id", pyval.Ptr(e.ConfigSubentryID),
		"created_at", isoTime(e.CreatedAt),
		"device_class", pyval.Ptr(e.DeviceClass),
		"device_id", pyval.Ptr(e.DeviceID),
		"disabled_by", pyval.Ptr(e.DisabledBy),
		"entity_category", pyval.Ptr(e.EntityCategory),
		"entity_id", e.EntityID,
		"hidden_by", pyval.Ptr(e.HiddenBy),
		"icon", pyval.Ptr(e.Icon),
		"id", e.ID,
		"has_entity_name", e.HasEntityName,
		"labels", pyval.StrList(e.Labels),
		"modified_at", isoTime(e.ModifiedAt),
		"name", pyval.Ptr(e.Name),
		"object_id_base", pyval.Ptr(e.ObjectIDBase),
		"options", e.Options,
		"original_device_class", pyval.Ptr(e.OriginalDeviceClass),
		"original_icon", pyval.Ptr(e.OriginalIcon),
		"original_name", pyval.Ptr(e.OriginalName),
		"platform", e.Platform,
		"suggested_object_id", pyval.Ptr(e.SuggestedObjectID),
		"supported_features", e.SupportedFeatures,
		"translation_key", pyval.Ptr(e.TranslationKey),
		"unique_id", e.UniqueID,
		"previous_unique_id", pyval.Ptr(e.PreviousUniqueID),
		"unit_of_measurement", pyval.Ptr(e.UnitOfMeasurement),
	))
}

func (e *DeletedEntityEntry) storageFragment() pyval.RawJSON {
	options := e.Options
	if e.OptionsUndefined || options == nil {
		options = pyval.NewDict()
	}
	return rawJSON(pyval.DictOf(
		"aliases", pyval.StrList(e.CompatAliases),
		"aliases_v2", aliasList(e.Aliases),
		"area_id", pyval.Ptr(e.AreaID),
		"categories", e.Categories,
		"config_entry_id", pyval.Ptr(e.ConfigEntryID),
		"config_subentry_id", pyval.Ptr(e.ConfigSubentryID),
		"created_at", isoTime(e.CreatedAt),
		"device_class", pyval.Ptr(e.DeviceClass),
		"disabled_by", pyval.Ptr(e.DisabledBy),
		"disabled_by_undefined", e.DisabledByUndefined,
		"entity_id", e.EntityID,
		"hidden_by", pyval.Ptr(e.HiddenBy),
		"hidden_by_undefined", e.HiddenByUndefined,
		"icon", pyval.Ptr(e.Icon),
		"id", e.ID,
		"labels", pyval.StrList(e.Labels),
		"modified_at", isoTime(e.ModifiedAt),
		"name", pyval.Ptr(e.Name),
		"options", options,
		"options_undefined", e.OptionsUndefined,
		"orphaned_timestamp", e.OrphanedTimestamp,
		"platform", e.Platform,
		"unique_id", e.UniqueID,
	))
}

func (er *EntityRegistry) dataToSave() any {
	er.mu.RLock()
	defer er.mu.RUnlock()
	entities := &pyval.List{Items: make([]any, 0, len(er.order))}
	for _, id := range er.order {
		entities.Items = append(entities.Items, er.entities[id].storageFragment())
	}
	deleted := &pyval.List{Items: make([]any, 0, len(er.deletedOrder))}
	for _, k := range er.deletedOrder {
		deleted.Items = append(deleted.Items, er.deleted[k].storageFragment())
	}
	var parts any
	if er.idParts != nil {
		parts = pyval.StrList(er.idParts)
	}
	return pyval.DictOf("entities", entities, "deleted_entities", deleted, "settings", pyval.DictOf("entity_id_parts", parts))
}
