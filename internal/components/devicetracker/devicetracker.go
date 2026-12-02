// Package devicetracker is the device_tracker domain
// (homeassistant/components/device_tracker): trackers located by their
// position (TrackerEntity) or by their connection to an endpoint
// associated with a zone (BaseScannerEntity, ScannerEntity).
//
// shortcut: no legacy device trackers: no known_devices.yaml, no see
// action, no legacy platforms or legacy discovery.
// shortcut: ScannerEntity sets no default device info and sends no
// connected-device signal (no dhcp discovery).
// shortcut: no warnings for integrations overriding the deprecated
// battery_level or setting location_name (hago has in-tree ones only).
package devicetracker

import (
	"context"
	"sort"
	"time"

	"github.com/gonzalop/hago/internal/components/zone"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// Domain is the device_tracker domain.
const Domain = "device_tracker"

// ScanInterval is the polling interval of device tracker platforms.
const ScanInterval = 12 * time.Second

// Source types (SourceType).
const (
	SourceGPS         = "gps"
	SourceRouter      = "router"
	SourceBluetooth   = "bluetooth"
	SourceBluetoothLE = "bluetooth_le"
)

// SourceTypes lists SourceType.
var SourceTypes = []string{SourceGPS, SourceRouter, SourceBluetooth, SourceBluetoothLE}

// Tracking types (TrackingType).
const (
	TrackingConnection = "connection"
	TrackingPosition   = "position"
)

// Attributes.
const (
	AttrTrackingType = "tracking_type"
	AttrSourceType   = "source_type"
	AttrInZones      = "in_zones"
	AttrLatitude     = "latitude"
	AttrLongitude    = "longitude"
	AttrGPSAccuracy  = "gps_accuracy"
	AttrBatteryLevel = "battery_level"
	AttrIP           = "ip"
	AttrMAC          = "mac"
	AttrHostName     = "host_name"
)

// States.
const (
	StateHome    = "home"
	StateNotHome = "not_home"
)

// ConfAssociatedZone is the scanner's registry option.
const ConfAssociatedZone = "associated_zone"

const categoryDiagnostic = "diagnostic"

// Setup creates the device_tracker component (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	return m.NewComponent(Domain, ScanInterval)
}

// common is BaseTrackerEntity.
type common struct {
	entity.Base
	// AttrSourceType "" is the class default (none for BaseScannerEntity,
	// whose source_type then raises NotImplementedError).
	AttrSourceType string
	// AttrBatteryLevel is the deprecated battery_level (nil: none).
	AttrBatteryLevel any
}

// EntityCategory is diagnostic unless the entity sets one.
func (c *common) EntityCategory() *string {
	if v, ok := c.Attr.EntityCategory.Get(); ok {
		return v
	}
	d := categoryDiagnostic
	return &d
}

// BatteryLevel is the deprecated battery level.
func (c *common) BatteryLevel() any { return c.AttrBatteryLevel }

// commonAttributes is BaseTrackerEntity.state_attributes.
func commonAttributes(attrs *pyval.Dict, source string, battery any) {
	_ = attrs.Set(AttrSourceType, source)
	if battery != nil {
		_ = attrs.Set(AttrBatteryLevel, battery)
	}
}

func capabilities(e *entity.Base, tracking string) *pyval.Dict {
	if c := e.Attr.CapabilityAttributes; c != nil {
		return c
	}
	return pyval.DictOf(AttrTrackingType, tracking)
}

func num(v any) float64 {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case float64:
		return x
	case bool:
		if x {
			return 1
		}
	}
	return 0
}

// Tracker is a TrackerEntity: TrackerEntity's properties, which an
// integration overrides by defining the method on its own type. Every
// property is read under the entity's attribute lock.
type Tracker interface {
	entity.Entity
	// TrackerBase returns the embedded TrackerEntity.
	TrackerBase() *TrackerEntity
	SourceType() string
	BatteryLevel() any
	// InZones nil is unset; it takes precedence over the coordinates.
	InZones() []string
	// Latitude and Longitude are nil, int64 or float64.
	Latitude() any
	Longitude() any
	// LocationAccuracy is in meters.
	LocationAccuracy() any
	// LocationName is deprecated; it is the state when set.
	LocationName() *string
}

// TrackerEntity is the base of trackers located by position. Embed it and
// set the Attr fields (or override the Tracker methods).
type TrackerEntity struct {
	common
	AttrInZones          []string
	AttrLatitude         any
	AttrLongitude        any
	AttrLocationAccuracy any // nil is 0
	AttrLocationName     *string

	activeZone *core.State
	inZones    []string // nil is None
}

var _ Tracker = (*TrackerEntity)(nil)

// TrackerBase implements Tracker.
func (e *TrackerEntity) TrackerBase() *TrackerEntity { return e }

// SourceType implements Tracker (gps by default).
func (e *TrackerEntity) SourceType() string {
	if e.AttrSourceType != "" {
		return e.AttrSourceType
	}
	return SourceGPS
}

// InZones implements Tracker.
func (e *TrackerEntity) InZones() []string { return e.AttrInZones }

// Latitude implements Tracker.
func (e *TrackerEntity) Latitude() any { return e.AttrLatitude }

// Longitude implements Tracker.
func (e *TrackerEntity) Longitude() any { return e.AttrLongitude }

// LocationAccuracy implements Tracker.
func (e *TrackerEntity) LocationAccuracy() any {
	if e.AttrLocationAccuracy == nil {
		return int64(0)
	}
	return e.AttrLocationAccuracy
}

// LocationName implements Tracker.
func (e *TrackerEntity) LocationName() *string { return e.AttrLocationName }

func (e *TrackerEntity) self() Tracker {
	if t, ok := e.Self().(Tracker); ok && t.TrackerBase() == e {
		return t
	}
	return e
}

// ShouldPoll is false: locations are pushed.
func (e *TrackerEntity) ShouldPoll() bool { return false }

// ForceUpdate writes every update when the entity does not poll.
func (e *TrackerEntity) ForceUpdate() bool { return !e.self().ShouldPoll() }

// CapabilityAttributes is the position tracking type.
func (e *TrackerEntity) CapabilityAttributes() *pyval.Dict {
	return capabilities(&e.Base, TrackingPosition)
}

// BeforeCalculateState is _async_update_zones.
func (e *TrackerEntity) BeforeCalculateState() {
	t, h := e.self(), e.Hass()
	if h == nil {
		return
	}
	if ids := t.InZones(); ids != nil {
		states := []*core.State{}
		for _, id := range ids {
			if s := h.States.Get(id); s != nil {
				states = append(states, s)
			}
		}
		sort.SliceStable(states, func(i, j int) bool {
			ri, _ := states[i].Attributes.GetStr("radius")
			rj, _ := states[j].Attributes.GetStr("radius")
			return num(ri) < num(rj)
		})
		e.activeZone = nil
		for _, s := range states {
			if p, _ := s.Attributes.GetStr("passive"); !pyval.Truthy(p) {
				e.activeZone = s
				break
			}
		}
		e.inZones = make([]string, len(states))
		for i, s := range states {
			e.inZones[i] = s.EntityID
		}
		return
	}
	lat, lon := t.Latitude(), t.Longitude()
	if t.Available() && lat != nil && lon != nil {
		e.activeZone, e.inZones = zone.InZones(h, num(lat), num(lon), num(t.LocationAccuracy()))
		return
	}
	e.activeZone, e.inZones = nil, nil
}

// State is the location name, else the active zone's name (home,
// not_home), else unknown.
func (e *TrackerEntity) State() any {
	t := e.self()
	if n := t.LocationName(); n != nil {
		return *n
	}
	if (t.Latitude() != nil && t.Longitude() != nil) || e.inZones != nil {
		switch {
		case e.activeZone == nil:
			return StateNotHome
		case e.activeZone.EntityID == zone.HomeEntityID:
			return StateHome
		default:
			return e.activeZone.Name()
		}
	}
	return nil
}

// StateAttributes are in_zones, the source type, the battery level and the
// coordinates (final).
func (e *TrackerEntity) StateAttributes() *pyval.Dict {
	t := e.self()
	attrs := pyval.DictOf(AttrInZones, pyval.StrList(e.inZones))
	commonAttributes(attrs, t.SourceType(), t.BatteryLevel())
	if lat, lon := t.Latitude(), t.Longitude(); lat != nil && lon != nil {
		_ = attrs.Set(AttrLatitude, lat)
		_ = attrs.Set(AttrLongitude, lon)
		_ = attrs.Set(AttrGPSAccuracy, t.LocationAccuracy())
	}
	return attrs
}

// Scanner is a BaseScannerEntity: a tracker that is connected or not to an
// endpoint associated with a zone (home unless the registry option
// associated_zone names another).
type Scanner interface {
	entity.Entity
	// ScannerBase returns the embedded BaseScannerEntity.
	ScannerBase() *BaseScannerEntity
	SourceType() string
	BatteryLevel() any
	// IsConnected nil is unknown.
	IsConnected() *bool
}

// BaseScannerEntity is the base of trackers that connect. Embed it, set
// the Attr fields (or override the Scanner methods); an entity overriding
// AddedToHass, WillRemoveFromHass, RegistryEntryUpdated or EntityIDChanged
// calls the embedded one.
type BaseScannerEntity struct {
	common
	AttrIsConnected *bool

	zoneID    string // "" is zone.home
	unsubZone func()
	removed   bool
}

var _ Scanner = (*BaseScannerEntity)(nil)

// ScannerBase implements Scanner.
func (e *BaseScannerEntity) ScannerBase() *BaseScannerEntity { return e }

// SourceType implements Scanner ("" when unset).
func (e *BaseScannerEntity) SourceType() string { return e.AttrSourceType }

// IsConnected implements Scanner.
func (e *BaseScannerEntity) IsConnected() *bool { return e.AttrIsConnected }

func (e *BaseScannerEntity) self() Scanner {
	if s, ok := e.Self().(Scanner); ok && s.ScannerBase() == e {
		return s
	}
	return e
}

// associatedZone runs under the attribute lock.
func (e *BaseScannerEntity) associatedZone() string {
	if e.zoneID == "" {
		return zone.HomeEntityID
	}
	return e.zoneID
}

// CapabilityAttributes is the connection tracking type.
func (e *BaseScannerEntity) CapabilityAttributes() *pyval.Dict {
	return capabilities(&e.Base, TrackingConnection)
}

// State is not_home when disconnected, else the associated zone's name
// (home), unknown when the zone is gone.
func (e *BaseScannerEntity) State() any {
	s := e.self()
	if s.SourceType() == "" {
		// state_attributes raises for the missing source_type.
		return &entity.StateError{Err: entity.ErrNotImplemented}
	}
	c := s.IsConnected()
	if c == nil {
		return nil
	}
	if !*c {
		return StateNotHome
	}
	z := e.associatedZone()
	if z == zone.HomeEntityID {
		return StateHome
	}
	if st := e.Hass().States.Get(z); st != nil {
		return st.Name()
	}
	return nil
}

// StateAttributes are in_zones (the associated zone and the zones
// enclosing it while connected), the source type and the battery level
// (final).
func (e *BaseScannerEntity) StateAttributes() *pyval.Dict {
	s := e.self()
	attrs := pyval.DictOf(AttrInZones, pyval.NewList())
	commonAttributes(attrs, s.SourceType(), s.BatteryLevel())
	if c := s.IsConnected(); c == nil || !*c {
		return attrs
	}
	h, z := e.Hass(), e.associatedZone()
	if z != zone.HomeEntityID && h.States.Get(z) == nil {
		return attrs
	}
	_ = attrs.Set(AttrInZones, pyval.StrList(append([]string{z}, zone.EnclosingZones(h, z)...)))
	return attrs
}

// AddedToHass reads the associated zone option.
func (e *BaseScannerEntity) AddedToHass(context.Context) error {
	if e.RegistryEntry() != nil {
		e.readOptions()
	}
	return nil
}

// WillRemoveFromHass stops tracking the associated zone and clears its
// issue.
func (e *BaseScannerEntity) WillRemoveFromHass(context.Context) {
	if e.RegistryEntry() == nil {
		return
	}
	var unsub func()
	e.Mutate(func() {
		e.removed = true
		unsub, e.unsubZone = e.unsubZone, nil
	})
	if unsub != nil {
		unsub()
	}
	e.clearIssue()
}

// RegistryEntryUpdated reads the associated zone option again.
func (e *BaseScannerEntity) RegistryEntryUpdated() { e.readOptions() }

// EntityIDChanged refreshes the entity id an open issue shows.
func (e *BaseScannerEntity) EntityIDChanged(string) {
	if ir := e.issues(); ir != nil && ir.Get(Domain, e.issueID()) != nil {
		e.createIssue()
	}
}

// readOptions is _async_read_entity_options.
func (e *BaseScannerEntity) readOptions() {
	entry := e.RegistryEntry()
	if entry == nil {
		return
	}
	next := zone.HomeEntityID
	if entry.Options != nil {
		if o, _ := entry.Options.GetStr(Domain); pyval.Truthy(o) {
			if d, ok := o.(*pyval.Dict); ok {
				if z, _ := d.GetStr(ConfAssociatedZone); pyval.Truthy(z) {
					next = pyval.Str(z)
				}
			}
		}
	}
	var unsub func()
	var changed bool
	e.Mutate(func() {
		if e.removed || next == e.associatedZone() {
			return
		}
		unsub, e.unsubZone = e.unsubZone, nil
		e.zoneID = next
		changed = true
	})
	if !changed {
		return
	}
	if unsub != nil {
		unsub()
	}
	e.clearIssue()
	if next == zone.HomeEntityID {
		return
	}
	h := e.Hass()
	unsub = h.TrackStateChangeEvent([]string{next}, e.zoneChanged)
	var stale func()
	var kept bool
	e.Mutate(func() {
		if e.removed || e.zoneID != next {
			stale = unsub
			return
		}
		stale, e.unsubZone = e.unsubZone, unsub
		kept = true
	})
	if stale != nil {
		stale()
	}
	if !kept {
		return
	}
	if h.States.Get(next) == nil {
		e.createIssue()
	}
}

// zoneChanged is _async_associated_zone_state_changed.
func (e *BaseScannerEntity) zoneChanged(ev *core.Event) {
	if s, _ := ev.Data.GetStr("new_state"); s == nil {
		e.createIssue()
	} else {
		e.clearIssue()
	}
	entity.WriteState(e.self())
}

func (e *BaseScannerEntity) issues() *registry.IssueRegistry {
	p := e.Platform()
	if p == nil {
		return nil
	}
	return p.Manager().Registries().Issues
}

func (e *BaseScannerEntity) issueID() string {
	id := ""
	if entry := e.RegistryEntry(); entry != nil {
		id = entry.ID
	}
	return "associated_zone_missing_" + id
}

func (e *BaseScannerEntity) createIssue() {
	ir := e.issues()
	if ir == nil {
		return
	}
	var z string
	e.Mutate(func() { z = e.associatedZone() })
	_, _ = ir.GetOrCreate(Domain, e.issueID(), registry.IssueCreate{
		Severity:                "warning",
		TranslationKey:          "associated_zone_missing",
		TranslationPlaceholders: pyval.DictOf("entity_id", e.EntityID(), "zone", z),
	})
}

func (e *BaseScannerEntity) clearIssue() {
	if ir := e.issues(); ir != nil {
		ir.Delete(Domain, e.issueID())
	}
}

// NetScanner is a ScannerEntity: a scanner on a network, identified by its
// MAC address.
type NetScanner interface {
	Scanner
	// NetScannerBase returns the embedded ScannerEntity.
	NetScannerBase() *ScannerEntity
	IPAddress() *string
	MACAddress() *string
	Hostname() *string
}

// ScannerEntity is the base of trackers found on a scanned network; its
// unique id is the MAC address and it is disabled by default.
type ScannerEntity struct {
	BaseScannerEntity
	AttrIPAddress  *string
	AttrMACAddress *string
	AttrHostname   *string
}

var _ NetScanner = (*ScannerEntity)(nil)

// NetScannerBase implements NetScanner.
func (e *ScannerEntity) NetScannerBase() *ScannerEntity { return e }

// SourceType implements Scanner (router by default).
func (e *ScannerEntity) SourceType() string {
	if e.AttrSourceType != "" {
		return e.AttrSourceType
	}
	return SourceRouter
}

// IPAddress implements NetScanner.
func (e *ScannerEntity) IPAddress() *string { return e.AttrIPAddress }

// MACAddress implements NetScanner.
func (e *ScannerEntity) MACAddress() *string { return e.AttrMACAddress }

// Hostname implements NetScanner.
func (e *ScannerEntity) Hostname() *string { return e.AttrHostname }

func (e *ScannerEntity) netSelf() NetScanner {
	if s, ok := e.Self().(NetScanner); ok && s.NetScannerBase() == e {
		return s
	}
	return e
}

// UniqueID is the MAC address.
func (e *ScannerEntity) UniqueID() *string { return e.netSelf().MACAddress() }

// RegistryEnabledDefault is false unless the entity sets it: most scanned
// clients are not worth tracking.
func (e *ScannerEntity) RegistryEnabledDefault() bool {
	if v, ok := e.Attr.RegistryEnabledDefault.Get(); ok {
		return v
	}
	return false
}

// StateAttributes adds the IP address, MAC address and host name (final).
func (e *ScannerEntity) StateAttributes() *pyval.Dict {
	attrs := e.BaseScannerEntity.StateAttributes()
	s := e.netSelf()
	if ip := s.IPAddress(); ip != nil && *ip != "" {
		_ = attrs.Set(AttrIP, *ip)
	}
	if mac := s.MACAddress(); mac != nil {
		_ = attrs.Set(AttrMAC, *mac)
	}
	if host := s.Hostname(); host != nil {
		_ = attrs.Set(AttrHostName, *host)
	}
	return attrs
}
