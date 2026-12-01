package registry

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// DeviceStorageKey is the device registry's storage key.
const DeviceStorageKey = "core.device_registry"

const (
	deviceVersion = 3
	deviceMinor   = 4
)

// Device disablers (DeviceEntryDisabler).
const (
	DeviceDisabledConfigEntry = "config_entry"
	DeviceDisabledDevice      = "device"
	DeviceDisabledIntegration = "integration"
	DeviceDisabledUser        = "user"
)

// Connection types.
const (
	ConnectionBluetooth  = "bluetooth"
	ConnectionNetworkMAC = "mac"
	ConnectionUPnP       = "upnp"
	ConnectionZigbee     = "zigbee"
)

// OrphanedDeviceKeepSeconds is ORPHANED_DEVICE_KEEP_SECONDS.
const OrphanedDeviceKeepSeconds = 86400 * 30

// DeviceEntry is a device or, when ParentDeviceID is set, a child device.
// Child devices only use the fields BaseDeviceEntry and ChildDeviceEntry
// have in HA (no connections, manufacturer, via device, ...).
type DeviceEntry struct {
	AreaID                      *string
	ConfigEntryID               string
	ConfigSubentryID            *string
	ConfigurationURL            *string
	Connections                 [][2]string
	CreatedAt                   time.Time
	DisabledBy                  *string
	EntryType                   *string
	HWVersion                   *string
	ID                          string
	Identifiers                 [][2]string
	Labels                      []string
	CompositeDeviceID           *string
	CompositePrimaryConfigEntry *string
	SplitAt                     *time.Time
	Manufacturer                *string
	Model                       *string
	ModelID                     *string
	ModifiedAt                  time.Time
	NameByUser                  *string
	Name                        *string
	HasCompositeIdentifiers     bool
	SerialNumber                *string
	SWVersion                   *string
	ViaDeviceID                 *string
	ParentDeviceID              string
	// Composite is set only on the read-only composite device Resolve
	// synthesizes for a pre-migration composite device id: the config
	// entries of its split devices with their subentries, in order.
	Composite []CompositeEntry
}

// CompositeEntry is a config entry of a composite device and its
// subentries.
type CompositeEntry struct {
	ConfigEntryID string
	Subentries    []*string
}

// IsComposite reports whether e is a restored composite device.
func (e *DeviceEntry) IsComposite() bool { return e.Composite != nil }

// IsChild reports whether e is a child device.
func (e *DeviceEntry) IsChild() bool { return e.ParentDeviceID != "" }

// Disabled reports whether the device is disabled.
func (e *DeviceEntry) Disabled() bool { return e.DisabledBy != nil }

// NextNamePart is the next name part of the device.
func (e *DeviceEntry) NextNamePart() *string {
	switch {
	case e.AreaID != nil:
		return new("area")
	case e.IsChild():
		return new("parent_device")
	}
	return nil
}

// DisplayName is name_by_user or name.
func (e *DeviceEntry) DisplayName() string {
	if e.NameByUser != nil && *e.NameByUser != "" {
		return *e.NameByUser
	}
	if e.Name != nil {
		return *e.Name
	}
	return ""
}

// DeletedDeviceEntry is a removed device kept so it can be restored.
type DeletedDeviceEntry struct {
	AreaID              *string
	ConfigEntryID       *string
	ConfigSubentryID    *string
	Connections         [][2]string
	CreatedAt           time.Time
	DisabledBy          *string
	DisabledByUndefined bool
	ID                  string
	Identifiers         [][2]string
	Labels              []string
	ModifiedAt          time.Time
	NameByUser          *string
	OrphanedTimestamp   any
	Domain              *string
}

// DeviceRegistry is helpers/device_registry.py for main and child
// devices. Composite (pre-split) device ids are stored and saved but not
// resolved.
type DeviceRegistry struct {
	r     *Registries
	store *storage.Store

	mu           sync.RWMutex
	order        []string
	devices      map[string]*DeviceEntry
	childOrder   []string
	children     map[string]*DeviceEntry
	deletedOrder []string
	deleted      map[string]*DeletedDeviceEntry
	// identifier/connection -> config entry id -> device id
	idents map[[2]string]map[string]string
	conns  map[[2]string]map[string]string
	// child identifiers -> config entry id -> child id
	childIdents map[[2]string]map[string]string
	areaIdx     map[string]map[string]bool
	labelIdx    map[string]map[string]bool
	entryIdx    map[string]map[string]bool
	parentIdx   map[string]map[string]bool
}

func (dr *DeviceRegistry) init() {
	dr.order, dr.childOrder, dr.deletedOrder = nil, nil, nil
	dr.devices = map[string]*DeviceEntry{}
	dr.children = map[string]*DeviceEntry{}
	dr.deleted = map[string]*DeletedDeviceEntry{}
	dr.idents = map[[2]string]map[string]string{}
	dr.conns = map[[2]string]map[string]string{}
	dr.childIdents = map[[2]string]map[string]string{}
	dr.areaIdx = map[string]map[string]bool{}
	dr.labelIdx = map[string]map[string]bool{}
	dr.entryIdx = map[string]map[string]bool{}
	dr.parentIdx = map[string]map[string]bool{}
}

func slot(idx map[[2]string]map[string]string, k [2]string, entry, id string) {
	m := idx[k]
	if m == nil {
		m = map[string]string{}
		idx[k] = m
	}
	m[entry] = id
}

func unslot(idx map[[2]string]map[string]string, k [2]string, entry, id string) {
	if m := idx[k]; m != nil && m[entry] == id {
		delete(m, entry)
		if len(m) == 0 {
			delete(idx, k)
		}
	}
}

// put indexes e, replacing an entry with the same id.
func (dr *DeviceRegistry) put(e *DeviceEntry) {
	if e.IsChild() {
		if old := dr.children[e.ID]; old != nil {
			dr.unindex(old)
		} else {
			dr.childOrder = append(dr.childOrder, e.ID)
		}
		dr.children[e.ID] = e
		for _, i := range e.Identifiers {
			slot(dr.childIdents, i, e.ConfigEntryID, e.ID)
		}
		addIndex(dr.parentIdx, e.ParentDeviceID, e.ID)
	} else {
		if old := dr.devices[e.ID]; old != nil {
			dr.unindex(old)
		} else {
			dr.order = append(dr.order, e.ID)
		}
		dr.devices[e.ID] = e
		for _, i := range e.Identifiers {
			slot(dr.idents, i, e.ConfigEntryID, e.ID)
		}
		for _, c := range e.Connections {
			slot(dr.conns, c, e.ConfigEntryID, e.ID)
		}
	}
	addIndex(dr.entryIdx, e.ConfigEntryID, e.ID)
	if e.AreaID != nil {
		addIndex(dr.areaIdx, *e.AreaID, e.ID)
	}
	for _, l := range e.Labels {
		addIndex(dr.labelIdx, l, e.ID)
	}
}

func (dr *DeviceRegistry) unindex(e *DeviceEntry) {
	if e.IsChild() {
		for _, i := range e.Identifiers {
			unslot(dr.childIdents, i, e.ConfigEntryID, e.ID)
		}
		delIndex(dr.parentIdx, e.ParentDeviceID, e.ID)
	} else {
		for _, i := range e.Identifiers {
			unslot(dr.idents, i, e.ConfigEntryID, e.ID)
		}
		for _, c := range e.Connections {
			unslot(dr.conns, c, e.ConfigEntryID, e.ID)
		}
	}
	delIndex(dr.entryIdx, e.ConfigEntryID, e.ID)
	if e.AreaID != nil {
		delIndex(dr.areaIdx, *e.AreaID, e.ID)
	}
	for _, l := range e.Labels {
		delIndex(dr.labelIdx, l, e.ID)
	}
}

func (dr *DeviceRegistry) drop(e *DeviceEntry) {
	dr.unindex(e)
	if e.IsChild() {
		delete(dr.children, e.ID)
		dr.childOrder = slices.DeleteFunc(dr.childOrder, func(s string) bool { return s == e.ID })
	} else {
		delete(dr.devices, e.ID)
		dr.order = slices.DeleteFunc(dr.order, func(s string) bool { return s == e.ID })
	}
}

func (dr *DeviceRegistry) putDeleted(e *DeletedDeviceEntry) {
	if _, ok := dr.deleted[e.ID]; !ok {
		dr.deletedOrder = append(dr.deletedOrder, e.ID)
	}
	dr.deleted[e.ID] = e
}

func (dr *DeviceRegistry) dropDeleted(id string) {
	delete(dr.deleted, id)
	dr.deletedOrder = slices.DeleteFunc(dr.deletedOrder, func(s string) bool { return s == id })
}

// FormatMAC is format_mac.
func FormatMAC(mac string) string {
	t := mac
	if len(t) == 17 && strings.Count(t, ":") == 5 {
		return strings.ToLower(t)
	}
	if len(t) == 17 && strings.Count(t, "-") == 5 {
		t = strings.ReplaceAll(t, "-", "")
	} else if len(t) == 14 && strings.Count(t, ".") == 2 {
		t = strings.ReplaceAll(t, ".", "")
	}
	if len(t) == 12 {
		t = strings.ToLower(t)
		parts := make([]string, 0, 6)
		for i := 0; i < 12; i += 2 {
			parts = append(parts, t[i:i+2])
		}
		return strings.Join(parts, ":")
	}
	return mac
}

func normalizeConnections(conns [][2]string) [][2]string {
	out := make([][2]string, 0, len(conns))
	for _, c := range conns {
		if c[0] == ConnectionNetworkMAC {
			c[1] = FormatMAC(c[1])
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}

func (dr *DeviceRegistry) lookup(idx map[[2]string]map[string]string, keys [][2]string, entry *string) string {
	for _, k := range keys {
		m := idx[k]
		if m == nil {
			continue
		}
		if entry == nil {
			for _, id := range m {
				return id
			}
		}
		if id, ok := m[*entry]; ok {
			return id
		}
	}
	return ""
}

// getEntryLocked is DeviceRegistryItems.get_entry for main devices.
func (dr *DeviceRegistry) getEntryLocked(identifiers, connections [][2]string, entry *string) *DeviceEntry {
	if id := dr.lookup(dr.idents, identifiers, entry); id != "" {
		return dr.devices[id]
	}
	if id := dr.lookup(dr.conns, normalizeConnections(connections), entry); id != "" {
		return dr.devices[id]
	}
	return nil
}

func (dr *DeviceRegistry) childByIdentifierLocked(identifiers [][2]string, entry string) *DeviceEntry {
	if id := dr.lookup(dr.childIdents, identifiers, &entry); id != "" {
		return dr.children[id]
	}
	return nil
}

func cp(e *DeviceEntry) *DeviceEntry {
	if e == nil {
		return nil
	}
	c := *e
	return &c
}

// Get returns a device or child device by id, or nil.
func (dr *DeviceRegistry) Get(id string) *DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	if e := dr.devices[id]; e != nil {
		return cp(e)
	}
	return cp(dr.children[id])
}

// Resolve is async_get: Get plus, for a pre-migration composite device id,
// a read-only composite device merged from the devices split from it
// (never stored). Get leaves composites out.
func (dr *DeviceRegistry) Resolve(id string) *DeviceEntry {
	if e := dr.Get(id); e != nil {
		return e
	}
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	var splits []*DeviceEntry
	for _, did := range dr.order {
		if d := dr.devices[did]; d.CompositeDeviceID != nil && *d.CompositeDeviceID == id {
			splits = append(splits, d)
		}
	}
	if splits == nil {
		return nil
	}
	// The split owning the composite's former primary config entry is the
	// base, so config_entry_id reports the composite's primary.
	base := splits[0]
	for _, d := range splits {
		if p := splits[0].CompositePrimaryConfigEntry; p != nil && d.ConfigEntryID == *p {
			base = d
			break
		}
	}
	c := cp(base)
	c.ID = id
	c.Identifiers, c.Connections, c.Composite = nil, nil, []CompositeEntry{}
	for _, d := range splits {
		c.Identifiers = addPairs(c.Identifiers, d.Identifiers)
		c.Connections = addPairs(c.Connections, d.Connections)
		i := slices.IndexFunc(c.Composite, func(ce CompositeEntry) bool { return ce.ConfigEntryID == d.ConfigEntryID })
		if i < 0 {
			c.Composite = append(c.Composite, CompositeEntry{ConfigEntryID: d.ConfigEntryID})
			i = len(c.Composite) - 1
		}
		if !slices.ContainsFunc(c.Composite[i].Subentries, func(s *string) bool { return pyval.PtrEqual(s, d.ConfigSubentryID) }) {
			c.Composite[i].Subentries = append(c.Composite[i].Subentries, d.ConfigSubentryID)
		}
	}
	return c
}

// ResolveDomain is device_automation.helpers._resolve_device_id: when
// deviceID is a pre-migration composite device id, resolve it to a
// split device owned by domain, else return deviceID.
func (dr *DeviceRegistry) ResolveDomain(deviceID, domain string) string {
	if dr.Get(deviceID) != nil {
		return deviceID
	}
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	for _, did := range dr.order {
		if d := dr.devices[did]; d.CompositeDeviceID != nil && *d.CompositeDeviceID == deviceID {
			if ce := dr.r.configEntry(d.ConfigEntryID); ce != nil && ce.Domain == domain {
				return d.ID
			}
		}
	}
	return deviceID
}

// SplitIDs returns the split device IDs for a pre-migration composite
// device ID, or nil when id is not a composite device ID.
func (dr *DeviceRegistry) SplitIDs(deviceID string) []string {
	if dr.Get(deviceID) != nil {
		return nil
	}
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	var ids []string
	for _, did := range dr.order {
		if d := dr.devices[did]; d.CompositeDeviceID != nil && *d.CompositeDeviceID == deviceID {
			ids = append(ids, did)
		}
	}
	return ids
}

// ForDomain is async_get_device_and_config_entry_for_domain: returns
// the device (resolving a composite device id to a split owned by
// domain when possible) and the owning config entry of domain.
func (dr *DeviceRegistry) ForDomain(deviceID, domain string) (*DeviceEntry, *ConfigEntry) {
	if d := dr.Get(deviceID); d != nil {
		if ce := dr.r.configEntry(d.ConfigEntryID); ce != nil && ce.Domain == domain {
			return d, ce
		}
		return d, nil
	}
	dr.mu.RLock()
	var splits []*DeviceEntry
	for _, did := range dr.order {
		if d := dr.devices[did]; d.CompositeDeviceID != nil && *d.CompositeDeviceID == deviceID {
			splits = append(splits, cp(d))
		}
	}
	dr.mu.RUnlock()
	for _, s := range splits {
		if ce := dr.r.configEntry(s.ConfigEntryID); ce != nil && ce.Domain == domain {
			return s, ce
		}
	}
	return dr.Resolve(deviceID), nil
}

// addPairs is set union for identifier and connection lists.
func addPairs(dst, src [][2]string) [][2]string {
	for _, p := range src {
		if !slices.Contains(dst, p) {
			dst = append(dst, p)
		}
	}
	return dst
}

// GetDeviceByIdentifier returns the main device of the config entry with
// the identifier.
func (dr *DeviceRegistry) GetDeviceByIdentifier(identifier [2]string, configEntryID string) *DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	return cp(dr.getEntryLocked([][2]string{identifier}, nil, &configEntryID))
}

// GetChildDeviceByIdentifier returns the child device of the config entry
// with the identifier.
func (dr *DeviceRegistry) GetChildDeviceByIdentifier(identifier [2]string, configEntryID string) *DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	return cp(dr.childByIdentifierLocked([][2]string{identifier}, configEntryID))
}

// GetDeviceByConnection returns the main device of the config entry with
// the connection.
func (dr *DeviceRegistry) GetDeviceByConnection(connection [2]string, configEntryID string) *DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	return cp(dr.getEntryLocked(nil, [][2]string{connection}, &configEntryID))
}

// GetDevices returns the main devices matching any identifier or
// connection, optionally only those of one config entry.
func (dr *DeviceRegistry) GetDevices(identifiers, connections [][2]string, configEntryID *string) []*DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	var ids []string
	collect := func(idx map[[2]string]map[string]string, keys [][2]string) {
		for _, k := range keys {
			for entry, id := range idx[k] {
				if (configEntryID == nil || entry == *configEntryID) && !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
	}
	collect(dr.idents, identifiers)
	collect(dr.conns, normalizeConnections(connections))
	var out []*DeviceEntry
	for _, id := range dr.order {
		if slices.Contains(ids, id) {
			out = append(out, cp(dr.devices[id]))
		}
	}
	return out
}

func (dr *DeviceRegistry) listIdx(idx map[string]bool) []*DeviceEntry {
	var out []*DeviceEntry
	for _, id := range dr.order {
		if idx[id] {
			out = append(out, cp(dr.devices[id]))
		}
	}
	for _, id := range dr.childOrder {
		if idx[id] {
			out = append(out, cp(dr.children[id]))
		}
	}
	return out
}

// List returns the main devices.
func (dr *DeviceRegistry) List() []*DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	out := make([]*DeviceEntry, 0, len(dr.order))
	for _, id := range dr.order {
		out = append(out, cp(dr.devices[id]))
	}
	return out
}

// ListChildren returns the child devices.
func (dr *DeviceRegistry) ListChildren() []*DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	out := make([]*DeviceEntry, 0, len(dr.childOrder))
	for _, id := range dr.childOrder {
		out = append(out, cp(dr.children[id]))
	}
	return out
}

// ListDeleted returns the deleted devices.
func (dr *DeviceRegistry) ListDeleted() []*DeletedDeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	out := make([]*DeletedDeviceEntry, 0, len(dr.deletedOrder))
	for _, id := range dr.deletedOrder {
		c := *dr.deleted[id]
		out = append(out, &c)
	}
	return out
}

// ForArea returns the devices and child devices with the area set on them
// (not inherited ones).
func (dr *DeviceRegistry) ForArea(areaID string) []*DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	return dr.listIdx(dr.areaIdx[areaID])
}

// ForLabel is async_entries_for_label.
func (dr *DeviceRegistry) ForLabel(labelID string) []*DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	return dr.listIdx(dr.labelIdx[labelID])
}

// ForConfigEntry returns the devices and child devices of a config entry.
func (dr *DeviceRegistry) ForConfigEntry(configEntryID string) []*DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	return dr.listIdx(dr.entryIdx[configEntryID])
}

// Children returns the child devices of a device.
func (dr *DeviceRegistry) Children(parentID string) []*DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	return dr.childrenLocked(parentID)
}

func (dr *DeviceRegistry) childrenLocked(parentID string) []*DeviceEntry {
	m := dr.parentIdx[parentID]
	if len(m) == 0 {
		return nil
	}
	var out []*DeviceEntry
	for _, id := range dr.childOrder {
		if m[id] {
			out = append(out, dr.children[id])
		}
	}
	return out
}

// EntriesForArea is async_entries_for_area: the devices whose effective
// area is areaID, child devices inheriting it from their parent included.
func (dr *DeviceRegistry) EntriesForArea(areaID string) []*DeviceEntry {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	out := dr.listIdx(dr.areaIdx[areaID])
	for _, d := range out {
		if d.IsChild() {
			continue
		}
		for _, c := range dr.childrenLocked(d.ID) {
			if c.AreaID == nil {
				out = append(out, cp(c))
			}
		}
	}
	return out
}

// EffectiveAreaID is async_get_effective_area_id: a child device without an
// area inherits its parent's.
func (dr *DeviceRegistry) EffectiveAreaID(e *DeviceEntry) *string {
	if e.AreaID != nil || !e.IsChild() {
		return e.AreaID
	}
	if p := dr.Get(e.ParentDeviceID); p != nil {
		return p.AreaID
	}
	return nil
}

// DictRepr is DeviceEntry.dict_repr / ChildDeviceEntry.dict_repr.
func (e *DeviceEntry) DictRepr() *pyval.Dict {
	if e.IsChild() {
		return pyval.DictOf(
			"area_id", pyval.Ptr(e.AreaID),
			"config_entry_id", e.ConfigEntryID,
			"config_subentry_id", pyval.Ptr(e.ConfigSubentryID),
			"created_at", core.Timestamp(e.CreatedAt),
			"disabled_by", pyval.Ptr(e.DisabledBy),
			"id", e.ID,
			"identifiers", pairList(e.Identifiers),
			"labels", pyval.StrList(e.Labels),
			"modified_at", core.Timestamp(e.ModifiedAt),
			"name_by_user", pyval.Ptr(e.NameByUser),
			"name", pyval.Ptr(e.Name),
			"next_name_part", pyval.Ptr(e.NextNamePart()),
			"parent_device_id", e.ParentDeviceID,
		)
	}
	return pyval.DictOf(
		"area_id", pyval.Ptr(e.AreaID),
		"configuration_url", pyval.Ptr(e.ConfigurationURL),
		"config_entries", pyval.NewList(e.ConfigEntryID),
		"config_entries_subentries", pyval.DictOf(e.ConfigEntryID, pyval.NewList(pyval.Ptr(e.ConfigSubentryID))),
		"config_entry_id", e.ConfigEntryID,
		"config_subentry_id", pyval.Ptr(e.ConfigSubentryID),
		"connections", pairList(e.Connections),
		"created_at", core.Timestamp(e.CreatedAt),
		"disabled_by", pyval.Ptr(e.DisabledBy),
		"entry_type", pyval.Ptr(e.EntryType),
		"hw_version", pyval.Ptr(e.HWVersion),
		"id", e.ID,
		"identifiers", pairList(e.Identifiers),
		"labels", pyval.StrList(e.Labels),
		"manufacturer", pyval.Ptr(e.Manufacturer),
		"model", pyval.Ptr(e.Model),
		"model_id", pyval.Ptr(e.ModelID),
		"modified_at", core.Timestamp(e.ModifiedAt),
		"name_by_user", pyval.Ptr(e.NameByUser),
		"name", pyval.Ptr(e.Name),
		"next_name_part", pyval.Ptr(e.NextNamePart()),
		"parent_device_id", nil,
		"primary_config_entry", e.ConfigEntryID,
		"serial_number", pyval.Ptr(e.SerialNumber),
		"sw_version", pyval.Ptr(e.SWVersion),
		"via_device_id", pyval.Ptr(e.ViaDeviceID),
	)
}

func ntimeValue(t *time.Time) any {
	if t == nil {
		return nil
	}
	return isoTime(*t)
}

// storageFragment is as_storage_fragment.
func (e *DeviceEntry) storageFragment() pyval.RawJSON {
	if e.IsChild() {
		return rawJSON(pyval.DictOf(
			"area_id", pyval.Ptr(e.AreaID),
			"config_entry_id", e.ConfigEntryID,
			"config_subentry_id", pyval.Ptr(e.ConfigSubentryID),
			"created_at", isoTime(e.CreatedAt),
			"disabled_by", pyval.Ptr(e.DisabledBy),
			"id", e.ID,
			"identifiers", pairList(e.Identifiers),
			"labels", pyval.StrList(e.Labels),
			"modified_at", isoTime(e.ModifiedAt),
			"name_by_user", pyval.Ptr(e.NameByUser),
			"name", pyval.Ptr(e.Name),
			"parent_device_id", e.ParentDeviceID,
		))
	}
	return rawJSON(pyval.DictOf(
		"area_id", pyval.Ptr(e.AreaID),
		"config_entry_id", e.ConfigEntryID,
		"config_subentry_id", pyval.Ptr(e.ConfigSubentryID),
		"configuration_url", pyval.Ptr(e.ConfigurationURL),
		"connections", pairList(e.Connections),
		"created_at", isoTime(e.CreatedAt),
		"disabled_by", pyval.Ptr(e.DisabledBy),
		"entry_type", pyval.Ptr(e.EntryType),
		"hw_version", pyval.Ptr(e.HWVersion),
		"id", e.ID,
		"identifiers", pairList(e.Identifiers),
		"labels", pyval.StrList(e.Labels),
		"composite_device_id", pyval.Ptr(e.CompositeDeviceID),
		"composite_primary_config_entry", pyval.Ptr(e.CompositePrimaryConfigEntry),
		"split_at", ntimeValue(e.SplitAt),
		"manufacturer", pyval.Ptr(e.Manufacturer),
		"model", pyval.Ptr(e.Model),
		"model_id", pyval.Ptr(e.ModelID),
		"modified_at", isoTime(e.ModifiedAt),
		"name_by_user", pyval.Ptr(e.NameByUser),
		"name", pyval.Ptr(e.Name),
		"has_composite_identifiers", e.HasCompositeIdentifiers,
		"primary_config_entry", e.ConfigEntryID,
		"serial_number", pyval.Ptr(e.SerialNumber),
		"sw_version", pyval.Ptr(e.SWVersion),
		"via_device_id", pyval.Ptr(e.ViaDeviceID),
	))
}

func (e *DeletedDeviceEntry) storageFragment() pyval.RawJSON {
	return rawJSON(pyval.DictOf(
		"area_id", pyval.Ptr(e.AreaID),
		"config_entry_id", pyval.Ptr(e.ConfigEntryID),
		"config_subentry_id", pyval.Ptr(e.ConfigSubentryID),
		"connections", pairList(e.Connections),
		"created_at", isoTime(e.CreatedAt),
		"disabled_by", pyval.Ptr(e.DisabledBy),
		"disabled_by_undefined", e.DisabledByUndefined,
		"identifiers", pairList(e.Identifiers),
		"id", e.ID,
		"labels", pyval.StrList(e.Labels),
		"modified_at", isoTime(e.ModifiedAt),
		"name_by_user", pyval.Ptr(e.NameByUser),
		"orphaned_timestamp", e.OrphanedTimestamp,
		"domain", pyval.Ptr(e.Domain),
	))
}

// evt is an event fired once the registry lock is released.
type evt struct {
	typ  string
	data *pyval.Dict
}

func (r *Registries) fireAll(evs []evt) {
	for _, e := range evs {
		_ = r.Hass.Bus.Fire(e.typ, e.data, core.OriginLocal, nil)
	}
}

// pyRepr renders identifier/connection sets like Python's repr of a set of
// tuples, for error messages.
func pyRepr(pairs [][2]string) string {
	if len(pairs) == 0 {
		return "set()"
	}
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = pyval.Repr(pyval.Tuple{p[0], p[1]})
	}
	return "{" + strings.Join(parts, ", ") + "}"
}

func (e *DeviceEntry) shortRepr() string {
	kind := "DeviceEntry"
	if e.IsChild() {
		kind = "ChildDeviceEntry"
	}
	return fmt.Sprintf("%s(config_entry_id=%s, id=%s, identifiers=%s)", kind, pyval.Repr(e.ConfigEntryID), pyval.Repr(e.ID), pyRepr(e.Identifiers))
}

// DeviceInfo holds the arguments of GetOrCreate (async_get_or_create).
type DeviceInfo struct {
	ConfigSubentryID Opt[*string]
	ConfigurationURL Opt[*string]
	Connections      [][2]string
	// DisabledBy disables the device if it gets created.
	DisabledBy    Opt[*string]
	EntryType     Opt[*string]
	HWVersion     Opt[*string]
	Identifiers   [][2]string
	Manufacturer  Opt[*string]
	Model         Opt[*string]
	ModelID       Opt[*string]
	Name          Opt[*string]
	SerialNumber  Opt[*string]
	SuggestedArea Opt[*string]
	SWVersion     Opt[*string]
	ViaDeviceID   Opt[*string]
}

// ChildDeviceInfo holds the arguments of GetOrCreateChild.
type ChildDeviceInfo struct {
	ConfigSubentryID Opt[*string]
	DisabledBy       Opt[*string]
	Identifiers      [][2]string
	Name             Opt[*string]
	ParentDeviceID   string
	SuggestedArea    Opt[*string]
}

func validateConfigurationURL(o Opt[*string]) error {
	v, ok := o.Get()
	if !ok || v == nil {
		return nil
	}
	u, err := url.Parse(*v)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "homeassistant") || u.Host == "" {
		return valueError("invalid configuration_url '%s'", *v)
	}
	return nil
}

func deviceInfoError(domain, msg string) error {
	return haError("Invalid device info for '%s' config entry: %s", domain, msg)
}

func sortedRepr(pairs [][2]string) string {
	s := slices.Clone(pairs)
	slices.SortFunc(s, func(a, b [2]string) int {
		if c := strings.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return strings.Compare(a[1], b[1])
	})
	parts := make([]string, len(s))
	for i, p := range s {
		parts[i] = pyval.Repr(pyval.Tuple{p[0], p[1]})
	}
	return "[" + strings.Join(parts, ", ") + "]"
}

// GetOrCreate returns the device of the config entry matching the
// identifiers or connections, creating (or restoring a deleted) one if
// needed, and updates it from info.
func (dr *DeviceRegistry) GetOrCreate(configEntryID string, info DeviceInfo) (*DeviceEntry, error) {
	if v, _ := info.DisabledBy.Get(); v != nil && *v == DeviceDisabledDevice {
		return nil, haError("disabled_by=DeviceEntryDisabler.DEVICE is only valid for a child device")
	}
	entry := dr.r.configEntry(configEntryID)
	if entry == nil {
		return nil, haError("Can't link device to unknown config entry %s", configEntryID)
	}
	if v, ok := info.ConfigSubentryID.Get(); ok && v != nil && !slices.Contains(entry.Subentries, *v) {
		return nil, haError("Config entry %s has no subentry %s", configEntryID, *v)
	}
	if err := validateConfigurationURL(info.ConfigurationURL); err != nil {
		return nil, err
	}
	if len(info.Identifiers) == 0 && len(info.Connections) == 0 {
		return nil, deviceInfoError(entry.Domain, "device info must include at least one of identifiers or connections")
	}
	identifiers := pairUnion(nil, info.Identifiers)
	connections := normalizeConnections(info.Connections)

	// A suggested area is only used for a brand new device; create it
	// before taking the lock (area creation fires an event).
	var suggestedAreaID *string
	if sa, _ := info.SuggestedArea.Get(); sa != nil && *sa != "" {
		dr.mu.RLock()
		existing := dr.getEntryLocked(identifiers, connections, &configEntryID) != nil ||
			dr.deletedMatchLocked(identifiers, connections, configEntryID, entry.Domain) != nil
		dr.mu.RUnlock()
		if !existing {
			a, err := dr.r.Areas.GetOrCreate(*sa)
			if err != nil {
				return nil, err
			}
			suggestedAreaID = &a.ID
		}
	}

	now := dr.r.now()
	dr.mu.Lock()
	if c := dr.childByIdentifierLocked(identifiers, configEntryID); c != nil {
		dr.mu.Unlock()
		return nil, deviceInfoError(entry.Domain, fmt.Sprintf("identifiers %s overlap with those of child device %s with identifiers %s", sortedRepr(identifiers), c.ID, sortedRepr(c.Identifiers)))
	}
	device := dr.getEntryLocked(identifiers, connections, &configEntryID)
	u := DeviceUpdate{
		ConfigurationURL: info.ConfigurationURL,
		EntryType:        info.EntryType,
		HWVersion:        info.HWVersion,
		Manufacturer:     info.Manufacturer,
		Model:            info.Model,
		ModelID:          info.ModelID,
		Name:             info.Name,
		SerialNumber:     info.SerialNumber,
		SWVersion:        info.SWVersion,
		ViaDeviceID:      info.ViaDeviceID,
	}
	if via, _ := info.ViaDeviceID.Get(); via != nil && dr.devices[*via] == nil {
		dr.mu.Unlock()
		if dr.Get(*via) != nil {
			return nil, deviceInfoError(entry.Domain, fmt.Sprintf("via_device_id %s is a child device, which can't be a via device", *via))
		}
		return nil, deviceInfoError(entry.Domain, fmt.Sprintf("via_device_id %s is not a registered device id", *via))
	}
	isNew := false
	var placeholder *DeviceEntry
	if device == nil {
		isNew = true
		sub := (*string)(nil)
		if v, ok := info.ConfigSubentryID.Get(); ok {
			sub = v
		}
		if del := dr.deletedMatchLocked(identifiers, connections, configEntryID, entry.Domain); del != nil {
			dr.dropDeleted(del.ID)
			disabled, _ := info.DisabledBy.Get()
			device = del.toDeviceEntry(entry, sub, disabled, now)
		} else {
			device = &DeviceEntry{AreaID: suggestedAreaID, ConfigEntryID: configEntryID, ConfigSubentryID: sub, CreatedAt: now, ModifiedAt: now, ID: randomHex()}
			u.DisabledBy = info.DisabledBy
		}
		placeholder = device
		dr.put(device)
		if n, _ := u.Name.Get(); n == nil || *n == "" {
			u.Name = Str(entry.Title)
		}
	} else if v, ok := info.ConfigSubentryID.Get(); ok && !pyval.PtrEqual(v, device.ConfigSubentryID) {
		dr.r.Hass.Log.Warn("Moving an existing device to a different config subentry through async_get_or_create is deprecated", "device_id", device.ID)
	}
	saveDeleted := dr.purgeCollidingDeletedLocked(device, identifiers, connections)
	if device.HasCompositeIdentifiers {
		u.NewConnections, u.NewIdentifiers = Set(connections), Set(identifiers)
		u.hasCompositeIdentifiers = Set(false)
	} else {
		if len(connections) > 0 {
			u.MergeConnections = Set(connections)
		}
		if len(identifiers) > 0 {
			u.MergeIdentifiers = Set(identifiers)
		}
	}
	u.NewConfigSubentryID = info.ConfigSubentryID
	u.isNew = isNew
	var evs []evt
	res, err := dr.updateLocked(device.ID, u, &evs)
	if err != nil && placeholder != nil {
		dr.drop(placeholder)
	}
	dr.mu.Unlock()
	if saveDeleted || len(evs) > 0 {
		dr.scheduleSave()
	}
	dr.r.fireAll(evs)
	if err != nil {
		return nil, err
	}
	return cp(res), nil
}

// GetOrCreateChild returns the child device of the config entry matching
// identifiers, creating (or restoring a deleted) one if needed, and updates it.
func (dr *DeviceRegistry) GetOrCreateChild(configEntryID string, info ChildDeviceInfo) (*DeviceEntry, error) {
	entry := dr.r.configEntry(configEntryID)
	if entry == nil {
		return nil, haError("Can't link device to unknown config entry %s", configEntryID)
	}
	if v, ok := info.ConfigSubentryID.Get(); ok && v != nil && !slices.Contains(entry.Subentries, *v) {
		return nil, haError("Config entry %s has no subentry %s", configEntryID, *v)
	}
	if len(info.Identifiers) == 0 {
		return nil, deviceInfoError(entry.Domain, "child device info must include at least one identifier")
	}
	identifiers := pairUnion(nil, info.Identifiers)

	var suggestedAreaID *string
	if sa, _ := info.SuggestedArea.Get(); sa != nil && *sa != "" {
		dr.mu.RLock()
		existing := dr.childByIdentifierLocked(identifiers, configEntryID) != nil ||
			dr.deletedMatchLocked(identifiers, nil, configEntryID, entry.Domain) != nil
		dr.mu.RUnlock()
		if !existing {
			a, err := dr.r.Areas.GetOrCreate(*sa)
			if err != nil {
				return nil, err
			}
			suggestedAreaID = &a.ID
		}
	}

	now := dr.r.now()
	dr.mu.Lock()
	if dr.devices[info.ParentDeviceID] == nil {
		dr.mu.Unlock()
		return nil, deviceInfoError(entry.Domain, fmt.Sprintf("parent_device_id %s is not a registered main device", info.ParentDeviceID))
	}
	if d := dr.getEntryLocked(identifiers, nil, &configEntryID); d != nil {
		dr.mu.Unlock()
		return nil, deviceInfoError(entry.Domain, fmt.Sprintf("identifiers %s overlap with those of device %s", sortedRepr(identifiers), d.ID))
	}
	device := dr.childByIdentifierLocked(identifiers, configEntryID)
	u := ChildDeviceUpdate{
		Name:           info.Name,
		NewIdentifiers: Set(identifiers),
	}
	var placeholder *DeviceEntry
	if device == nil {
		sub := (*string)(nil)
		if v, ok := info.ConfigSubentryID.Get(); ok {
			sub = v
		}
		if del := dr.deletedMatchLocked(identifiers, nil, configEntryID, entry.Domain); del != nil {
			dr.dropDeleted(del.ID)
			disabled, _ := info.DisabledBy.Get()
			device = del.toDeviceEntry(entry, sub, disabled, now)
			device.ParentDeviceID = info.ParentDeviceID
		} else {
			device = &DeviceEntry{
				AreaID:           suggestedAreaID,
				ConfigEntryID:    configEntryID,
				ConfigSubentryID: sub,
				ParentDeviceID:   info.ParentDeviceID,
				CreatedAt:        now,
				ModifiedAt:       now,
				ID:               randomHex(),
			}
			u.DisabledBy = info.DisabledBy
		}
		placeholder = device
		dr.put(device)
		if n, _ := u.Name.Get(); n == nil || *n == "" {
			u.Name = Str(entry.Title)
		}
	}
	saveDeleted := dr.purgeCollidingDeletedLocked(device, identifiers, nil)
	var evs []evt
	res, err := dr.updateChildLocked(device.ID, u, &evs)
	if err != nil && placeholder != nil {
		dr.drop(placeholder)
	}
	dr.mu.Unlock()
	if saveDeleted || len(evs) > 0 {
		dr.scheduleSave()
	}
	dr.r.fireAll(evs)
	if err != nil {
		return nil, err
	}
	return cp(res), nil
}

// deletedMatchLocked finds a deleted device of the config entry (or an
// orphan of the same integration) to restore.
func (dr *DeviceRegistry) deletedMatchLocked(identifiers, connections [][2]string, configEntryID, domain string) *DeletedDeviceEntry {
	match := func(owned bool) *DeletedDeviceEntry {
		for _, id := range dr.deletedOrder {
			d := dr.deleted[id]
			if owned {
				if d.ConfigEntryID == nil || *d.ConfigEntryID != configEntryID {
					continue
				}
			} else if d.ConfigEntryID != nil || d.Domain == nil || *d.Domain != domain {
				continue
			}
			for _, i := range identifiers {
				if slices.Contains(d.Identifiers, i) {
					return d
				}
			}
			for _, c := range connections {
				if slices.Contains(d.Connections, c) {
					return d
				}
			}
		}
		return nil
	}
	if d := match(true); d != nil {
		return d
	}
	return match(false)
}

// purgeCollidingDeletedLocked is _async_purge_colliding_deleted_devices.
func (dr *DeviceRegistry) purgeCollidingDeletedLocked(e *DeviceEntry, identifiers, connections [][2]string) bool {
	if !e.HasCompositeIdentifiers {
		identifiers = pairUnion(e.Identifiers, identifiers)
		connections = pairUnion(e.Connections, connections)
	}
	return dr.dropCollidingDeletedLocked(identifiers, connections, e.ConfigEntryID)
}

func (dr *DeviceRegistry) dropCollidingDeletedLocked(identifiers, connections [][2]string, configEntryID string) bool {
	purged := false
	for _, id := range slices.Clone(dr.deletedOrder) {
		d := dr.deleted[id]
		if d.ConfigEntryID == nil || *d.ConfigEntryID != configEntryID {
			continue
		}
		hit := false
		for _, i := range identifiers {
			hit = hit || slices.Contains(d.Identifiers, i)
		}
		for _, c := range connections {
			hit = hit || slices.Contains(d.Connections, c)
		}
		if hit {
			dr.dropDeleted(id)
			purged = true
		}
	}
	return purged
}

// toDeviceEntry restores a deleted device (DeletedDeviceEntry.to_device_entry).
// Identifiers and connections are merged in by the caller's update.
func (e *DeletedDeviceEntry) toDeviceEntry(entry *ConfigEntry, sub, disabled *string, now time.Time) *DeviceEntry {
	if !e.DisabledByUndefined {
		disabled = e.DisabledBy
		if disabled != nil && *disabled == DeviceDisabledDevice {
			disabled = nil
		}
		if entry.DisabledBy != nil {
			if disabled == nil {
				disabled = new(DeviceDisabledConfigEntry)
			}
		} else if disabled != nil && *disabled == DeviceDisabledConfigEntry {
			disabled = nil
		}
	}
	return &DeviceEntry{
		AreaID:           e.AreaID,
		ConfigEntryID:    entry.EntryID,
		ConfigSubentryID: sub,
		CreatedAt:        e.CreatedAt,
		DisabledBy:       disabled,
		ID:               e.ID,
		Labels:           slices.Clone(e.Labels),
		ModifiedAt:       now,
		NameByUser:       e.NameByUser,
	}
}

// DeviceUpdate holds the arguments of UpdateDevice; unset fields are
// unchanged.
type DeviceUpdate struct {
	AreaID              Opt[*string]
	ConfigurationURL    Opt[*string]
	DisabledBy          Opt[*string]
	EntryType           Opt[*string]
	HWVersion           Opt[*string]
	Labels              Opt[[]string]
	Manufacturer        Opt[*string]
	MergeConnections    Opt[[][2]string]
	MergeIdentifiers    Opt[[][2]string]
	Model               Opt[*string]
	ModelID             Opt[*string]
	NameByUser          Opt[*string]
	Name                Opt[*string]
	NewConfigEntryID    Opt[string]
	NewConfigSubentryID Opt[*string]
	NewConnections      Opt[[][2]string]
	NewIdentifiers      Opt[[][2]string]
	SerialNumber        Opt[*string]
	SWVersion           Opt[*string]
	ViaDeviceID         Opt[*string]

	hasCompositeIdentifiers Opt[bool]
	isNew                   bool
}

// UpdateDevice updates a main device (async_update_device).
func (dr *DeviceRegistry) UpdateDevice(id string, u DeviceUpdate) (*DeviceEntry, error) {
	if v, _ := u.DisabledBy.Get(); v != nil && *v == DeviceDisabledDevice {
		return nil, haError("disabled_by=DeviceEntryDisabler.DEVICE is only valid for a child device")
	}
	if err := validateConfigurationURL(u.ConfigurationURL); err != nil {
		return nil, err
	}
	u.isNew, u.hasCompositeIdentifiers = false, Opt[bool]{}
	dr.mu.Lock()
	if dr.devices[id] == nil && dr.children[id] != nil {
		dr.mu.Unlock()
		return nil, haError("Device %s is a child device; use async_update_child_device", id)
	}
	var evs []evt
	res, err := dr.updateLocked(id, u, &evs)
	dr.mu.Unlock()
	if len(evs) > 0 {
		dr.scheduleSave()
	}
	dr.r.fireAll(evs)
	if err != nil {
		return nil, err
	}
	return cp(res), nil
}

// updateLocked is _async_update_device.
func (dr *DeviceRegistry) updateLocked(id string, u DeviceUpdate, evs *[]evt) (*DeviceEntry, error) {
	old := dr.devices[id]
	if old == nil {
		return nil, keyError(id)
	}
	newEntryID, moveEntry := u.NewConfigEntryID.Get()
	if moveEntry && dr.r.configEntry(newEntryID) == nil {
		return nil, haError("Can't move device to unknown config entry %s", newEntryID)
	}
	if u.MergeConnections.IsSet() && u.NewConnections.IsSet() {
		return nil, haError("Cannot define both merge_connections and new_connections")
	}
	if u.MergeIdentifiers.IsSet() && u.NewIdentifiers.IsSet() {
		return nil, haError("Cannot define both merge_identifiers and new_identifiers")
	}
	hasIdentifiers := len(old.Identifiers) > 0
	if v, ok := u.NewIdentifiers.Get(); ok {
		hasIdentifiers = len(v) > 0
	} else if v, ok := u.MergeIdentifiers.Get(); ok {
		hasIdentifiers = hasIdentifiers || len(v) > 0
	}
	hasConnections := len(old.Connections) > 0
	if v, ok := u.NewConnections.Get(); ok {
		hasConnections = len(v) > 0
	} else if v, ok := u.MergeConnections.Get(); ok {
		hasConnections = hasConnections || len(v) > 0
	}
	if !hasIdentifiers && !hasConnections {
		return nil, haError("A device must have at least one of identifiers or connections")
	}
	if via, _ := u.ViaDeviceID.Get(); via != nil {
		if dr.devices[*via] == nil {
			if dr.children[*via] != nil {
				return nil, haError("via_device_id %s is a child device, which can't be a via device", *via)
			}
			return nil, haError("Can't link device to unknown via device %s", *via)
		}
		if *via == id {
			return nil, haError("A device can not be its own via device")
		}
	}

	n := *old
	changes := pyval.NewDict()
	targetEntry := old.ConfigEntryID
	targetSub, subSet := (*string)(nil), false
	if moveEntry {
		targetEntry, subSet = newEntryID, true
		if v, ok := u.NewConfigSubentryID.Get(); ok {
			targetSub = v
		}
	} else if v, ok := u.NewConfigSubentryID.Get(); ok {
		targetSub, subSet = v, true
	}
	if subSet && targetSub != nil {
		ce := dr.r.configEntry(targetEntry)
		if ce == nil || !slices.Contains(ce.Subentries, *targetSub) {
			return nil, haError("Config entry %s has no subentry %s", targetEntry, *targetSub)
		}
	}
	if targetEntry != old.ConfigEntryID {
		n.ConfigEntryID = targetEntry
		_ = changes.Set("config_entry_id", old.ConfigEntryID)
	}
	if subSet && !pyval.PtrEqual(targetSub, old.ConfigSubentryID) {
		n.ConfigSubentryID = targetSub
		_ = changes.Set("config_subentry_id", pyval.Ptr(old.ConfigSubentryID))
	}
	isMove := targetEntry != old.ConfigEntryID
	if (isMove || changes.Len() > 0) && len(dr.childrenLocked(id)) > 0 {
		return nil, haError("Can't move device %s: it has child devices", id)
	}

	var addedIdentifiers, addedConnections [][2]string
	if v, ok := u.MergeConnections.Get(); ok {
		norm, err := dr.validateConnectionsLocked(id, targetEntry, v)
		if err != nil {
			return nil, err
		}
		if !pairSubset(norm, old.Connections) {
			addedConnections = norm
			n.Connections = pairUnion(old.Connections, norm)
			_ = changes.Set("connections", pairList(old.Connections))
		}
	}
	if v, ok := u.MergeIdentifiers.Get(); ok {
		v = pairUnion(nil, v)
		if err := dr.validateIdentifiersLocked(id, targetEntry, v); err != nil {
			return nil, err
		}
		if !pairSubset(v, old.Identifiers) {
			addedIdentifiers = v
			n.Identifiers = pairUnion(old.Identifiers, v)
			_ = changes.Set("identifiers", pairList(old.Identifiers))
		}
	}
	if v, ok := u.NewConnections.Get(); ok {
		norm, err := dr.validateConnectionsLocked(id, targetEntry, v)
		if err != nil {
			return nil, err
		}
		addedConnections, n.Connections = norm, norm
		_ = changes.Set("connections", pairList(old.Connections))
	}
	if v, ok := u.NewIdentifiers.Get(); ok {
		v = pairUnion(nil, v)
		if err := dr.validateIdentifiersLocked(id, targetEntry, v); err != nil {
			return nil, err
		}
		addedIdentifiers, n.Identifiers = v, v
		_ = changes.Set("identifiers", pairList(old.Identifiers))
	}
	if isMove {
		if !u.NewIdentifiers.IsSet() {
			if err := dr.validateIdentifiersLocked(id, targetEntry, old.Identifiers); err != nil {
				return nil, err
			}
		}
		if !u.NewConnections.IsSet() {
			if _, err := dr.validateConnectionsLocked(id, targetEntry, old.Connections); err != nil {
				return nil, err
			}
		}
	}

	disabledBy := u.DisabledBy
	if disabledBy.IsSet() || isMove || u.isNew {
		if owning := dr.r.configEntry(targetEntry); owning != nil {
			v, _ := disabledBy.Get()
			if disabledBy.IsSet() && v == nil && owning.DisabledBy != nil {
				dr.r.Hass.Log.Warn("Ignoring disabled_by=None on a device of a disabled config entry", "device_id", id)
				disabledBy = Opt[*string]{}
			} else if v != nil && *v == DeviceDisabledConfigEntry && owning.DisabledBy == nil {
				dr.r.Hass.Log.Warn("Ignoring disabled_by=config_entry on a device of an enabled config entry", "device_id", id)
				disabledBy = Opt[*string]{}
			}
			if (isMove || u.isNew) && !disabledBy.IsSet() {
				if owning.DisabledBy != nil {
					if old.DisabledBy == nil {
						disabledBy = Str(DeviceDisabledConfigEntry)
					}
				} else if old.DisabledBy != nil && *old.DisabledBy == DeviceDisabledConfigEntry {
					disabledBy = Null()
				}
			}
		}
	}

	for _, f := range []struct {
		key string
		o   Opt[*string]
		dst **string
	}{
		{"area_id", u.AreaID, &n.AreaID},
		{"configuration_url", u.ConfigurationURL, &n.ConfigurationURL},
		{"disabled_by", disabledBy, &n.DisabledBy},
		{"entry_type", u.EntryType, &n.EntryType},
		{"hw_version", u.HWVersion, &n.HWVersion},
	} {
		if v, ok := f.o.Get(); ok && !pyval.PtrEqual(v, *f.dst) {
			_ = changes.Set(f.key, pyval.Ptr(*f.dst))
			*f.dst = v
		}
	}
	if v, ok := u.Labels.Get(); ok && !sameSet(uniq(v), old.Labels) {
		_ = changes.Set("labels", pyval.StrList(old.Labels))
		n.Labels = uniq(v)
	}
	for _, f := range []struct {
		key string
		o   Opt[*string]
		dst **string
	}{
		{"manufacturer", u.Manufacturer, &n.Manufacturer},
		{"model", u.Model, &n.Model},
		{"model_id", u.ModelID, &n.ModelID},
		{"name", u.Name, &n.Name},
		{"name_by_user", u.NameByUser, &n.NameByUser},
	} {
		if v, ok := f.o.Get(); ok && !pyval.PtrEqual(v, *f.dst) {
			_ = changes.Set(f.key, pyval.Ptr(*f.dst))
			*f.dst = v
		}
	}
	if v, ok := u.hasCompositeIdentifiers.Get(); ok && v != old.HasCompositeIdentifiers {
		_ = changes.Set("has_composite_identifiers", old.HasCompositeIdentifiers)
		n.HasCompositeIdentifiers = v
	}
	for _, f := range []struct {
		key string
		o   Opt[*string]
		dst **string
	}{
		{"serial_number", u.SerialNumber, &n.SerialNumber},
		{"sw_version", u.SWVersion, &n.SWVersion},
		{"via_device_id", u.ViaDeviceID, &n.ViaDeviceID},
	} {
		if v, ok := f.o.Get(); ok && !pyval.PtrEqual(v, *f.dst) {
			_ = changes.Set(f.key, pyval.Ptr(*f.dst))
			*f.dst = v
		}
	}

	if changes.Len() == 0 && !u.isNew {
		return old, nil
	}
	n.ModifiedAt = dr.r.now()
	dr.put(&n)

	matchIdentifiers, matchConnections := addedIdentifiers, addedConnections
	if isMove {
		matchIdentifiers, matchConnections = n.Identifiers, n.Connections
	}
	dr.dropCollidingDeletedLocked(matchIdentifiers, matchConnections, targetEntry)

	if u.isNew {
		*evs = append(*evs, evt{EventDeviceRegistryUpdated, pyval.DictOf("action", "create", "device_id", n.ID)})
	} else {
		*evs = append(*evs, evt{EventDeviceRegistryUpdated, pyval.DictOf("action", "update", "device_id", n.ID, "changes", changes)})
	}

	// Disabling a parent disables its children; enabling it enables the
	// children it disabled. CONFIG_ENTRY transitions are left to the config
	// entry handling.
	if _, ok := changes.GetStr("disabled_by"); ok {
		for _, child := range dr.childrenLocked(id) {
			switch {
			case n.DisabledBy == nil && child.DisabledBy != nil && *child.DisabledBy == DeviceDisabledDevice:
				_, _ = dr.updateChildLocked(child.ID, ChildDeviceUpdate{DisabledBy: Null()}, evs)
			case n.DisabledBy != nil && *n.DisabledBy != DeviceDisabledConfigEntry && child.DisabledBy == nil:
				_, _ = dr.updateChildLocked(child.ID, ChildDeviceUpdate{DisabledBy: Str(DeviceDisabledDevice)}, evs)
			}
		}
	}
	return &n, nil
}

func (dr *DeviceRegistry) validateConnectionsLocked(id, configEntryID string, conns [][2]string) ([][2]string, error) {
	norm := normalizeConnections(conns)
	for _, c := range norm {
		if other := dr.getEntryLocked(nil, [][2]string{c}, &configEntryID); other != nil && other.ID != id {
			return nil, haError("Connections %s already registered with %s", pyRepr(norm), other.shortRepr())
		}
	}
	return norm, nil
}

func (dr *DeviceRegistry) validateIdentifiersLocked(id, configEntryID string, identifiers [][2]string) error {
	for _, i := range identifiers {
		if other := dr.getEntryLocked([][2]string{i}, nil, &configEntryID); other != nil && other.ID != id {
			return haError("Identifiers %s already registered with %s", pyRepr(identifiers), other.shortRepr())
		}
		if child := dr.childByIdentifierLocked([][2]string{i}, configEntryID); child != nil {
			return haError("Identifiers %s already registered with %s", pyRepr(identifiers), child.shortRepr())
		}
	}
	return nil
}

// ChildDeviceUpdate holds the arguments of UpdateChildDevice.
type ChildDeviceUpdate struct {
	AreaID         Opt[*string]
	DisabledBy     Opt[*string]
	Labels         Opt[[]string]
	NameByUser     Opt[*string]
	Name           Opt[*string]
	NewIdentifiers Opt[[][2]string]
}

// UpdateChildDevice updates a child device (async_update_child_device).
func (dr *DeviceRegistry) UpdateChildDevice(id string, u ChildDeviceUpdate) (*DeviceEntry, error) {
	dr.mu.Lock()
	if dr.children[id] == nil && dr.devices[id] != nil {
		dr.mu.Unlock()
		return nil, haError("Device %s is a main device; use async_update_device", id)
	}
	var evs []evt
	res, err := dr.updateChildLocked(id, u, &evs)
	dr.mu.Unlock()
	if len(evs) > 0 {
		dr.scheduleSave()
	}
	dr.r.fireAll(evs)
	if err != nil {
		return nil, err
	}
	return cp(res), nil
}

// updateChildLocked is _async_update_child_device.
func (dr *DeviceRegistry) updateChildLocked(id string, u ChildDeviceUpdate, evs *[]evt) (*DeviceEntry, error) {
	old := dr.children[id]
	if old == nil {
		return nil, keyError(id)
	}
	n := *old
	changes := pyval.NewDict()
	var added [][2]string
	if v, ok := u.NewIdentifiers.Get(); ok {
		if len(v) == 0 {
			return nil, haError("A child device must have at least one identifier")
		}
		v = pairUnion(nil, v)
		for _, i := range v {
			if c := dr.childByIdentifierLocked([][2]string{i}, old.ConfigEntryID); c != nil && c.ID != id {
				return nil, haError("Identifiers %s already registered with %s", pyRepr(v), c.shortRepr())
			}
			if d := dr.getEntryLocked([][2]string{i}, nil, &old.ConfigEntryID); d != nil {
				return nil, haError("Identifiers %s already registered with %s", pyRepr(v), d.shortRepr())
			}
		}
		added, n.Identifiers = v, v
		_ = changes.Set("identifiers", pairList(old.Identifiers))
	}
	disabledBy := u.DisabledBy
	if disabledBy.IsSet() {
		parent := dr.devices[old.ParentDeviceID]
		v, _ := disabledBy.Get()
		if owning := dr.r.configEntry(old.ConfigEntryID); owning != nil {
			if v == nil && owning.DisabledBy != nil {
				disabledBy, v = Opt[*string]{}, nil
			} else if v != nil && *v == DeviceDisabledConfigEntry && owning.DisabledBy == nil {
				disabledBy, v = Opt[*string]{}, nil
			}
		}
		if v != nil && *v == DeviceDisabledDevice && parent != nil && !parent.Disabled() {
			disabledBy = Opt[*string]{}
		}
		if parent != nil && parent.Disabled() && disabledBy.IsSet() && v == nil {
			disabledBy = Str(DeviceDisabledDevice)
		}
	}
	for _, f := range []struct {
		key string
		o   Opt[*string]
		dst **string
	}{
		{"area_id", u.AreaID, &n.AreaID},
		{"disabled_by", disabledBy, &n.DisabledBy},
	} {
		if v, ok := f.o.Get(); ok && !pyval.PtrEqual(v, *f.dst) {
			_ = changes.Set(f.key, pyval.Ptr(*f.dst))
			*f.dst = v
		}
	}
	if v, ok := u.Labels.Get(); ok && !sameSet(uniq(v), old.Labels) {
		_ = changes.Set("labels", pyval.StrList(old.Labels))
		n.Labels = uniq(v)
	}
	for _, f := range []struct {
		key string
		o   Opt[*string]
		dst **string
	}{
		{"name", u.Name, &n.Name},
		{"name_by_user", u.NameByUser, &n.NameByUser},
	} {
		if v, ok := f.o.Get(); ok && !pyval.PtrEqual(v, *f.dst) {
			_ = changes.Set(f.key, pyval.Ptr(*f.dst))
			*f.dst = v
		}
	}
	if changes.Len() == 0 {
		return old, nil
	}
	n.ModifiedAt = dr.r.now()
	dr.put(&n)
	dr.dropCollidingDeletedLocked(added, nil, old.ConfigEntryID)
	*evs = append(*evs, evt{EventDeviceRegistryUpdated, pyval.DictOf("action", "update", "device_id", id, "changes", changes)})
	return &n, nil
}

// RemoveDevice removes a device (with its child devices) or a child
// device, keeping a deleted-device tombstone. Entities of the device are
// removed or detached by the entity registry when it sees the event.
func (dr *DeviceRegistry) RemoveDevice(id string) error {
	dr.mu.Lock()
	var evs []evt
	err := dr.removeLocked(id, &evs)
	dr.mu.Unlock()
	if err == nil {
		dr.scheduleSave()
	}
	dr.r.fireAll(evs)
	return err
}

func (dr *DeviceRegistry) tombstone(e *DeviceEntry) *DeletedDeviceEntry {
	var domain *string
	if ce := dr.r.configEntry(e.ConfigEntryID); ce != nil {
		domain = &ce.Domain
	}
	entryID := e.ConfigEntryID
	return &DeletedDeviceEntry{
		AreaID:           e.AreaID,
		ConfigEntryID:    &entryID,
		ConfigSubentryID: e.ConfigSubentryID,
		Connections:      slices.Clone(e.Connections),
		CreatedAt:        e.CreatedAt,
		DisabledBy:       e.DisabledBy,
		ID:               e.ID,
		Identifiers:      slices.Clone(e.Identifiers),
		Labels:           slices.Clone(e.Labels),
		ModifiedAt:       dr.r.now(),
		NameByUser:       e.NameByUser,
		Domain:           domain,
	}
}

func (dr *DeviceRegistry) removeLocked(id string, evs *[]evt) error {
	if child := dr.children[id]; child != nil {
		dr.drop(child)
		dr.putDeleted(dr.tombstone(child))
		*evs = append(*evs, evt{EventDeviceRegistryUpdated, pyval.DictOf("action", "remove", "device_id", id, "device", child.DictRepr())})
		return nil
	}
	device := dr.devices[id]
	if device == nil {
		return keyError(id)
	}
	for _, child := range dr.childrenLocked(id) {
		_ = dr.removeLocked(child.ID, evs)
	}
	dr.drop(device)
	dr.putDeleted(dr.tombstone(device))
	for _, otherID := range slices.Clone(dr.order) {
		if other := dr.devices[otherID]; pyval.PtrEqual(other.ViaDeviceID, &id) {
			_, _ = dr.updateLocked(otherID, DeviceUpdate{ViaDeviceID: Null()}, evs)
		}
	}
	*evs = append(*evs, evt{EventDeviceRegistryUpdated, pyval.DictOf("action", "remove", "device_id", id, "device", device.DictRepr())})
	return nil
}

// ClearAreaID removes an area from devices, child devices and deleted
// devices.
func (dr *DeviceRegistry) ClearAreaID(areaID string) {
	dr.mu.Lock()
	var evs []evt
	for _, e := range dr.listIdx(dr.areaIdx[areaID]) {
		if e.IsChild() {
			_, _ = dr.updateChildLocked(e.ID, ChildDeviceUpdate{AreaID: Null()}, &evs)
		} else {
			_, _ = dr.updateLocked(e.ID, DeviceUpdate{AreaID: Null()}, &evs)
		}
	}
	changed := len(evs) > 0
	for _, id := range dr.deletedOrder {
		if d := dr.deleted[id]; pyval.PtrEqual(d.AreaID, &areaID) {
			c := *d
			c.AreaID = nil
			dr.deleted[id] = &c
			changed = true
		}
	}
	dr.mu.Unlock()
	if changed {
		dr.scheduleSave()
	}
	dr.r.fireAll(evs)
}

// ClearLabelID removes a label from devices, child devices and deleted
// devices.
func (dr *DeviceRegistry) ClearLabelID(labelID string) {
	dr.mu.Lock()
	var evs []evt
	for _, e := range dr.listIdx(dr.labelIdx[labelID]) {
		labels := Set(without(e.Labels, labelID))
		if e.IsChild() {
			_, _ = dr.updateChildLocked(e.ID, ChildDeviceUpdate{Labels: labels}, &evs)
		} else {
			_, _ = dr.updateLocked(e.ID, DeviceUpdate{Labels: labels}, &evs)
		}
	}
	changed := len(evs) > 0
	for _, id := range dr.deletedOrder {
		if d := dr.deleted[id]; slices.Contains(d.Labels, labelID) {
			c := *d
			c.Labels = without(d.Labels, labelID)
			dr.deleted[id] = &c
			changed = true
		}
	}
	dr.mu.Unlock()
	if changed {
		dr.scheduleSave()
	}
	dr.r.fireAll(evs)
}

// ClearConfigEntry removes the devices of a removed config entry and
// orphans its deleted devices (async_clear_config_entry). domain is the
// integration of the entry, if known.
func (dr *DeviceRegistry) ClearConfigEntry(configEntryID string, domain *string) {
	if domain == nil {
		if ce := dr.r.configEntry(configEntryID); ce != nil {
			domain = &ce.Domain
		}
	}
	now := core.Timestamp(dr.r.now())
	dr.mu.Lock()
	var evs []evt
	for _, e := range dr.listIdx(dr.entryIdx[configEntryID]) {
		if dr.devices[e.ID] != nil || dr.children[e.ID] != nil {
			_ = dr.removeLocked(e.ID, &evs)
		}
	}
	changed := len(evs) > 0
	for _, id := range slices.Clone(dr.order) {
		if d := dr.devices[id]; pyval.PtrEqual(d.CompositePrimaryConfigEntry, &configEntryID) {
			c := *d
			c.CompositePrimaryConfigEntry = nil
			dr.devices[id] = &c
			changed = true
		}
	}
	for _, id := range slices.Clone(dr.deletedOrder) {
		d := dr.deleted[id]
		if d == nil || !pyval.PtrEqual(d.ConfigEntryID, &configEntryID) {
			continue
		}
		dr.orphanDeletedLocked(id, domain, now)
		changed = true
	}
	dr.mu.Unlock()
	if changed {
		dr.scheduleSave()
	}
	dr.r.fireAll(evs)
}

// orphanDeletedLocked is _async_orphan_deleted_device: older orphans of
// the same domain sharing an identifier or connection are dropped.
func (dr *DeviceRegistry) orphanDeletedLocked(id string, domain *string, now float64) {
	d := dr.deleted[id]
	if domain != nil {
		for _, oid := range slices.Clone(dr.deletedOrder) {
			o := dr.deleted[oid]
			if o == nil || oid == id || o.ConfigEntryID != nil || !pyval.PtrEqual(o.Domain, domain) {
				continue
			}
			if pairsOverlap(o.Identifiers, d.Identifiers) || pairsOverlap(o.Connections, d.Connections) {
				dr.dropDeleted(oid)
			}
		}
	}
	c := *d
	c.ConfigEntryID, c.ConfigSubentryID, c.OrphanedTimestamp, c.Domain = nil, nil, now, domain
	dr.deleted[id] = &c
}

func pairsOverlap(a, b [][2]string) bool {
	for _, p := range a {
		if slices.Contains(b, p) {
			return true
		}
	}
	return false
}

// PurgeExpiredOrphaned drops orphaned deleted devices older than
// OrphanedDeviceKeepSeconds.
func (dr *DeviceRegistry) PurgeExpiredOrphaned() {
	now := core.Timestamp(dr.r.now())
	purged := false
	dr.mu.Lock()
	for _, id := range slices.Clone(dr.deletedOrder) {
		if ts, ok := pyval.AsFloat(dr.deleted[id].OrphanedTimestamp); ok && ts+OrphanedDeviceKeepSeconds < now {
			dr.dropDeleted(id)
			purged = true
		}
	}
	dr.mu.Unlock()
	if purged {
		dr.scheduleSave()
	}
}

func (dr *DeviceRegistry) setupListeners() {
	dr.r.listen(EventLabelRegistryUpdated, func(d *pyval.Dict) {
		dr.ClearLabelID(d.Str("label_id"))
	}, "remove")
	// The debounced cleanup of devices without config entry or entities
	// (async_cleanup) is configentries' setupDeviceCleanup.
}

func (dr *DeviceRegistry) scheduleSave() { dr.r.scheduleSave(dr.store, dr.dataToSave) }

func (dr *DeviceRegistry) load() error {
	data, err := dr.store.Load()
	if err != nil {
		return err
	}
	dr.mu.Lock()
	defer dr.mu.Unlock()
	dr.init()
	if data == nil {
		return nil
	}
	dropped, err := dr.decode(data)
	if err != nil {
		return err
	}
	if dropped {
		dr.scheduleSave()
	}
	return nil
}

// decode loads a stored payload; dropped reports entries HA drops on load
// (and then saves without).
func (dr *DeviceRegistry) decode(data any) (dropped bool, err error) {
	top, err := newFields(data)
	if err != nil {
		return false, err
	}
	for _, item := range top.list("devices") {
		f, err := newFields(item)
		if err != nil {
			return false, err
		}
		e := &DeviceEntry{
			AreaID:                      f.nstr("area_id"),
			ConfigEntryID:               f.str("config_entry_id"),
			ConfigSubentryID:            f.nstr("config_subentry_id"),
			ConfigurationURL:            f.nstr("configuration_url"),
			Connections:                 f.pairs("connections"),
			CreatedAt:                   f.time("created_at"),
			DisabledBy:                  emptyNil(f.nstr("disabled_by")),
			EntryType:                   emptyNil(f.nstr("entry_type")),
			HWVersion:                   f.nstr("hw_version"),
			ID:                          f.str("id"),
			Identifiers:                 f.pairs("identifiers"),
			Labels:                      f.strSet("labels"),
			CompositeDeviceID:           f.nstr("composite_device_id"),
			CompositePrimaryConfigEntry: f.nstr("composite_primary_config_entry"),
			SplitAt:                     f.ntime("split_at"),
			Manufacturer:                f.nstr("manufacturer"),
			Model:                       f.nstr("model"),
			ModelID:                     f.nstr("model_id"),
			ModifiedAt:                  f.time("modified_at"),
			NameByUser:                  f.nstr("name_by_user"),
			Name:                        f.nstr("name"),
			HasCompositeIdentifiers:     f.boolean("has_composite_identifiers"),
			SerialNumber:                f.nstr("serial_number"),
			SWVersion:                   f.nstr("sw_version"),
			ViaDeviceID:                 f.nstr("via_device_id"),
		}
		if f.err != nil {
			return false, f.err
		}
		dr.put(e)
	}
	for _, item := range top.list("child_devices") {
		f, err := newFields(item)
		if err != nil {
			return false, err
		}
		e := &DeviceEntry{
			AreaID:           f.nstr("area_id"),
			ConfigEntryID:    f.str("config_entry_id"),
			ConfigSubentryID: f.nstr("config_subentry_id"),
			CreatedAt:        f.time("created_at"),
			DisabledBy:       emptyNil(f.nstr("disabled_by")),
			ID:               f.str("id"),
			Identifiers:      f.pairs("identifiers"),
			Labels:           f.strSet("labels"),
			ModifiedAt:       f.time("modified_at"),
			NameByUser:       f.nstr("name_by_user"),
			Name:             f.nstr("name"),
			ParentDeviceID:   f.str("parent_device_id"),
		}
		if f.err != nil {
			return false, f.err
		}
		if dr.devices[e.ParentDeviceID] == nil {
			dr.r.Hass.Log.Error("Dropping child device: its parent device is not in the device registry", "device_id", e.ID, "parent_device_id", e.ParentDeviceID)
			dropped = true
			continue
		}
		dr.put(e)
	}
	for _, item := range top.list("deleted_devices") {
		f, err := newFields(item)
		if err != nil {
			return false, err
		}
		e := &DeletedDeviceEntry{
			AreaID:              f.nstr("area_id"),
			ConfigEntryID:       f.nstr("config_entry_id"),
			ConfigSubentryID:    f.nstr("config_subentry_id"),
			Connections:         f.pairs("connections"),
			CreatedAt:           f.time("created_at"),
			DisabledBy:          f.nstr("disabled_by"),
			DisabledByUndefined: f.boolean("disabled_by_undefined"),
			Identifiers:         f.pairs("identifiers"),
			ID:                  f.str("id"),
			Labels:              f.strSet("labels"),
			ModifiedAt:          f.time("modified_at"),
			NameByUser:          f.nstr("name_by_user"),
			Domain:              f.nstr("domain"),
		}
		e.OrphanedTimestamp, _ = f.raw("orphaned_timestamp")
		if f.err != nil {
			return false, f.err
		}
		if e.DisabledByUndefined {
			e.DisabledBy = nil
		} else if e.DisabledBy != nil && !validDeviceDisabler(*e.DisabledBy) {
			e.DisabledBy = nil
		}
		if len(e.Identifiers) == 0 && len(e.Connections) == 0 {
			dropped = true
			continue
		}
		dr.putDeleted(e)
	}
	return dropped, top.err
}

func validDeviceDisabler(s string) bool {
	switch s {
	case DeviceDisabledConfigEntry, DeviceDisabledDevice, DeviceDisabledIntegration, DeviceDisabledUser:
		return true
	}
	return false
}

// emptyNil maps "" to None, as HA's `Enum(x) if x else None` does.
func emptyNil(s *string) *string {
	if s != nil && *s == "" {
		return nil
	}
	return s
}

func (dr *DeviceRegistry) dataToSave() any {
	dr.mu.RLock()
	defer dr.mu.RUnlock()
	devices := &pyval.List{Items: make([]any, 0, len(dr.order))}
	for _, id := range dr.order {
		devices.Items = append(devices.Items, dr.devices[id].storageFragment())
	}
	children := &pyval.List{Items: make([]any, 0, len(dr.childOrder))}
	for _, id := range dr.childOrder {
		children.Items = append(children.Items, dr.children[id].storageFragment())
	}
	deleted := &pyval.List{Items: make([]any, 0, len(dr.deletedOrder))}
	for _, id := range dr.deletedOrder {
		deleted.Items = append(deleted.Items, dr.deleted[id].storageFragment())
	}
	return pyval.DictOf("devices", devices, "child_devices", children, "deleted_devices", deleted)
}
