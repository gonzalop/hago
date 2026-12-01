package sidecar

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

const initialSyncTimeout = 15 * time.Second

type sidecarArea struct {
	AreaID string `json:"area_id"`
	Name   string `json:"name"`
}

type sidecarDevice struct {
	ID               string     `json:"id"`
	Name             *string    `json:"name"`
	NameByUser       *string    `json:"name_by_user"`
	Manufacturer     *string    `json:"manufacturer"`
	Model            *string    `json:"model"`
	ModelID          *string    `json:"model_id"`
	SWVersion        *string    `json:"sw_version"`
	HWVersion        *string    `json:"hw_version"`
	SerialNumber     *string    `json:"serial_number"`
	ConfigurationURL *string    `json:"configuration_url"`
	EntryType        *string    `json:"entry_type"`
	DisabledBy       *string    `json:"disabled_by"`
	AreaID           *string    `json:"area_id"`
	ViaDeviceID      *string    `json:"via_device_id"`
	Identifiers      [][]string `json:"identifiers"`
	Connections      [][]string `json:"connections"`
	ConfigEntries    []string   `json:"config_entries"`
}

type sidecarEntityReg struct {
	EntityID       string  `json:"entity_id"`
	UniqueID       string  `json:"unique_id"`
	Platform       string  `json:"platform"`
	ConfigEntryID  *string `json:"config_entry_id"`
	DeviceID       *string `json:"device_id"`
	AreaID         *string `json:"area_id"`
	DisabledBy     *string `json:"disabled_by"`
	HiddenBy       *string `json:"hidden_by"`
	EntityCategory *string `json:"entity_category"`
	Name           *string `json:"name"`
	OriginalName   *string `json:"original_name"`
	Icon           *string `json:"icon"`
	DeviceClass    *string `json:"device_class"`
	TranslationKey *string `json:"translation_key"`
}

type compressedEntityEvent struct {
	Add    map[string]compressedAdd  `json:"a"`
	Change map[string]compressedDiff `json:"c"`
	Remove []string                  `json:"r"`
}

type compressedAdd struct {
	State      string          `json:"s"`
	Attributes json.RawMessage `json:"a"`
}

type compressedDiff struct {
	Plus  *compressedPlus
	Minus *compressedMinus
}

func (d *compressedDiff) UnmarshalJSON(data []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	if pb, ok := m["+"]; ok && len(pb) > 0 && string(pb) != "null" {
		plus := &compressedPlus{}
		if err := json.Unmarshal(pb, plus); err != nil {
			return err
		}
		d.Plus = plus
	}
	if mb, ok := m["-"]; ok && len(mb) > 0 && string(mb) != "null" {
		minus := &compressedMinus{}
		if err := json.Unmarshal(mb, minus); err != nil {
			return err
		}
		d.Minus = minus
	}
	return nil
}

type compressedPlus struct {
	State      *string         `json:"s"`
	Attributes json.RawMessage `json:"a"`
}

type compressedMinus struct {
	Attributes []string `json:"a"`
}

type registryUpdatedEvent struct {
	Action      string `json:"action"`
	EntityID    string `json:"entity_id"`
	OldEntityID string `json:"old_entity_id"`
	DeviceID    string `json:"device_id"`
	AreaID      string `json:"area_id"`
}

// EntryRuntime manages one active sidecar config entry connection and its
// mirrored entities and registries.
type EntryRuntime struct {
	s             *Sidecar
	entry         *configentries.Entry
	client        *client.Client
	filter        *DomainFilter
	forwardEvents []string

	runCtx    context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	unsubStop func()

	syncMu sync.Mutex // serializes sync passes & WS event application

	areas            map[string]string            // sidecar area_id -> name
	sidecarDevs      map[string]*sidecarDevice    // sidecar device_id -> device
	sidecarReg       map[string]*sidecarEntityReg // sidecar entity_id -> reg entry
	platforms        map[string]*entity.Platform  // domain -> hago EntryPlatform
	entities         map[string]*proxyEntity      // sidecar entity_id -> live proxyEntity
	skippedReg       map[string]bool              // sidecar entity_id disabled in hago registry
	mirroredServices map[string]*mirroredService  // "domain.service" -> registered handle

	metaMu        sync.Mutex
	manifestCache map[string]*pyval.Dict
	transCache    map[transKey]*pyval.Dict
	iconCache     map[iconKey]any

	cfgMu           sync.RWMutex
	sidecarEntries  map[string]*pyval.Dict
	sidecarEntrySig map[string]string
	sidecarFlows    map[string]*pyval.Dict
	sidecarFlowSig  map[string]string
	flowOwners      map[string]string
	subs            []*client.Subscription

	eventReconcileMu sync.Mutex
	forwardedSubsMu  sync.Mutex
	forwardedSubs    map[string]*client.Subscription

	mapMu         sync.RWMutex
	sidecarToHago map[string]string // sidecar entity_id -> hago entity_id
	hagoToSidecar map[string]string // hago entity_id -> sidecar entity_id
	sidecarDevMap map[string]string // sidecar device_id -> hago device_id
	hagoDevMap    map[string]string // hago device_id -> sidecar device_id
}

func (s *Sidecar) setupEntry(ctx context.Context, entry *configentries.Entry) error {
	data := entry.Data()
	rawURL := strings.TrimSpace(data.Str(ConfURL))
	token := strings.TrimSpace(data.Str(ConfToken))
	verifySSL := data.BoolOr(ConfVerifySSL, true)
	inc := strSliceFromDict(data, ConfIncludeDomains)
	exc := strSliceFromDict(data, ConfExcludeDomains)
	fwd := strSliceFromDict(data, ConfForwardEvents)

	if rawURL == "" || token == "" {
		return &core.ConfigEntryError{Msg: "Missing sidecar URL or token"}
	}

	runCtx, cancel := context.WithCancel(context.Background())
	rt := &EntryRuntime{
		s:                s,
		entry:            entry,
		filter:           NewDomainFilter(inc, exc),
		forwardEvents:    fwd,
		runCtx:           runCtx,
		cancel:           cancel,
		done:             make(chan struct{}),
		areas:            make(map[string]string),
		sidecarDevs:      make(map[string]*sidecarDevice),
		sidecarReg:       make(map[string]*sidecarEntityReg),
		platforms:        make(map[string]*entity.Platform),
		entities:         make(map[string]*proxyEntity),
		skippedReg:       make(map[string]bool),
		mirroredServices: make(map[string]*mirroredService),
		manifestCache:    make(map[string]*pyval.Dict),
		transCache:       make(map[transKey]*pyval.Dict),
		iconCache:        make(map[iconKey]any),
		sidecarEntries:   make(map[string]*pyval.Dict),
		sidecarEntrySig:  make(map[string]string),
		sidecarFlows:     make(map[string]*pyval.Dict),
		sidecarFlowSig:   make(map[string]string),
		flowOwners:       make(map[string]string),
		sidecarToHago:    make(map[string]string),
		hagoToSidecar:    make(map[string]string),
		sidecarDevMap:    make(map[string]string),
		hagoDevMap:       make(map[string]string),
	}

	c, err := s.newClient(rawURL, token, client.Options{
		VerifySSL:      &verifySSL,
		Logger:         s.log,
		ConnectTimeout: s.o.ConnectTimeout,
		OnConnected: func(sessionCtx context.Context, _ string) {
			if err := rt.syncAndSubscribe(sessionCtx); err != nil && sessionCtx.Err() == nil {
				s.log.Warn("sidecar: reconnect sync failed", "error", err)
			}
		},
		OnDisconnected: func(err error) {
			rt.onDisconnected(err)
		},
		OnAuthFailed: func(err error) {
			s.log.Error("sidecar: authentication failed", "error", err)
		},
	})
	if err != nil {
		cancel()
		if errors.Is(err, client.ErrAuthFailed) {
			return &core.ConfigEntryAuthFailed{Msg: err.Error()}
		}
		return &core.ConfigEntryError{Msg: err.Error()}
	}
	rt.client = c

	connCtx, connCancel := context.WithTimeout(ctx, s.o.ConnectTimeout)
	err = c.Connect(connCtx)
	connCancel()
	if err != nil {
		cancel()
		_ = c.Disconnect()
		if errors.Is(err, client.ErrAuthFailed) {
			return &core.ConfigEntryAuthFailed{Msg: err.Error()}
		}
		return &core.ConfigEntryNotReady{Msg: fmt.Sprintf("Failed to connect to sidecar: %v", err)}
	}

	if err := rt.syncAndSubscribe(ctx); err != nil {
		cancel()
		_ = c.Disconnect()
		rt.syncMu.Lock()
		rt.unloadPlatforms(context.Background())
		rt.syncMu.Unlock()
		if errors.Is(err, client.ErrAuthFailed) {
			return &core.ConfigEntryAuthFailed{Msg: err.Error()}
		}
		return &core.ConfigEntryNotReady{Msg: fmt.Sprintf("Initial sync failed: %v", err)}
	}

	s.mu.Lock()
	s.entries[entry.EntryID] = rt
	s.mu.Unlock()

	if s.o.AddComponent != nil {
		s.o.AddComponent(Domain)
	}
	if s.o.Hass != nil && s.o.Hass.Bus != nil {
		rt.unsubStop = s.o.Hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) {
			_ = s.unloadEntry(context.Background(), entry)
		})
	}

	go rt.maintainConnection()
	return nil
}

func (s *Sidecar) unloadEntry(ctx context.Context, entry *configentries.Entry) error {
	s.mu.Lock()
	rt := s.entries[entry.EntryID]
	delete(s.entries, entry.EntryID)
	s.mu.Unlock()

	if rt == nil {
		return nil
	}
	rt.stop(ctx)
	return nil
}

func (rt *EntryRuntime) maintainConnection() {
	defer close(rt.done)
	waitErr := rt.client.Wait(rt.runCtx)
	rt.onDisconnected(waitErr)
	if rt.runCtx.Err() != nil || errors.Is(waitErr, client.ErrAuthFailed) {
		return
	}
	_ = rt.client.Run(rt.runCtx)
}

func (rt *EntryRuntime) stop(ctx context.Context) {
	if rt.unsubStop != nil {
		rt.unsubStop()
		rt.unsubStop = nil
	}
	rt.cancel()
	if rt.client != nil {
		_ = rt.client.Disconnect()
	}
	<-rt.done
	rt.syncMu.Lock()
	rt.unsubscribeLocked(ctx)
	rt.unloadPlatforms(ctx)
	rt.syncMu.Unlock()
}

func (rt *EntryRuntime) unloadPlatforms(ctx context.Context) {
	rt.clearConfigEntriesAndFlows()
	rt.clearMetadataCache()
	rt.removeAllMirroredServicesLocked()
	ev := rt.entry.View()
	for domain := range rt.platforms {
		if c := rt.s.o.Entities.Component(domain); c != nil {
			c.UnloadEntry(ctx, ev)
		}
	}
	rt.platforms = make(map[string]*entity.Platform)
	rt.entities = make(map[string]*proxyEntity)
}

func (rt *EntryRuntime) unsubscribeLocked(ctx context.Context) {
	for _, sub := range rt.subs {
		_ = sub.Unsubscribe(ctx)
	}
	rt.subs = nil
	rt.clearForwardedEventSubs(ctx)
}

func (rt *EntryRuntime) onDisconnected(_ error) {
	rt.syncMu.Lock()
	defer rt.syncMu.Unlock()
	for _, pe := range rt.entities {
		pe.setDisconnected()
	}
}

// HagoEntityID maps a sidecar entity_id to its hago entity_id (or returns
// sidecarID unchanged if no remapping exists).
func (rt *EntryRuntime) HagoEntityID(sidecarID string) string {
	rt.mapMu.RLock()
	defer rt.mapMu.RUnlock()
	if id, ok := rt.sidecarToHago[sidecarID]; ok {
		return id
	}
	return sidecarID
}

// SidecarEntityID maps a hago entity_id back to its sidecar entity_id.
func (rt *EntryRuntime) SidecarEntityID(hagoID string) (string, bool) {
	rt.mapMu.RLock()
	defer rt.mapMu.RUnlock()
	id, ok := rt.hagoToSidecar[hagoID]
	return id, ok
}

// HagoDeviceID maps a sidecar device ID to its hago device ID.
func (rt *EntryRuntime) HagoDeviceID(sidecarDevID string) (string, bool) {
	rt.mapMu.RLock()
	defer rt.mapMu.RUnlock()
	id, ok := rt.sidecarDevMap[sidecarDevID]
	return id, ok
}

// SidecarDeviceID maps a hago device ID back to its sidecar device ID.
func (rt *EntryRuntime) SidecarDeviceID(hagoDevID string) (string, bool) {
	rt.mapMu.RLock()
	defer rt.mapMu.RUnlock()
	id, ok := rt.hagoDevMap[hagoDevID]
	return id, ok
}

func (rt *EntryRuntime) onHagoEntityRenamed(sidecarID, oldHagoID, newHagoID string) {
	rt.mapMu.Lock()
	defer rt.mapMu.Unlock()
	if oldHagoID != "" {
		delete(rt.hagoToSidecar, oldHagoID)
	}
	if newHagoID != "" {
		rt.sidecarToHago[sidecarID] = newHagoID
		rt.hagoToSidecar[newHagoID] = sidecarID
	}
}

func (rt *EntryRuntime) syncAndSubscribe(ctx context.Context) error {
	syncCtx, cancel := context.WithTimeout(ctx, initialSyncTimeout)
	defer cancel()

	// Fetch areas, devices, and entity registry snapshots before acquiring syncMu.
	var areas []sidecarArea
	if raw, err := rt.client.Call(syncCtx, "config/area_registry/list", nil); err != nil {
		return fmt.Errorf("area_registry/list: %w", err)
	} else if err := json.Unmarshal(raw, &areas); err != nil {
		return fmt.Errorf("decode area_registry/list: %w", err)
	}

	var devs []sidecarDevice
	if raw, err := rt.client.Call(syncCtx, "config/device_registry/list", nil); err != nil {
		return fmt.Errorf("device_registry/list: %w", err)
	} else if err := json.Unmarshal(raw, &devs); err != nil {
		return fmt.Errorf("decode device_registry/list: %w", err)
	}

	var regs []sidecarEntityReg
	if raw, err := rt.client.Call(syncCtx, "config/entity_registry/list", nil); err != nil {
		return fmt.Errorf("entity_registry/list: %w", err)
	} else if err := json.Unmarshal(raw, &regs); err != nil {
		return fmt.Errorf("decode entity_registry/list: %w", err)
	}

	rt.syncMu.Lock()
	rt.unsubscribeLocked(syncCtx)

	rt.areas = make(map[string]string, len(areas))
	for _, a := range areas {
		rt.areas[a.AreaID] = a.Name
	}

	rt.sidecarDevs = make(map[string]*sidecarDevice, len(devs))
	for i := range devs {
		d := devs[i]
		rt.sidecarDevs[d.ID] = &d
	}

	rt.sidecarReg = make(map[string]*sidecarEntityReg, len(regs))
	allowedDevIDs := make(map[string]bool)
	seenRegistrySidecarIDs := make(map[string]bool)
	for i := range regs {
		r := regs[i]
		rt.sidecarReg[r.EntityID] = &r
		dom, _, _ := strings.Cut(r.EntityID, ".")
		if rt.filter.AllowEntity(dom, r.Platform) {
			seenRegistrySidecarIDs[r.EntityID] = true
			if r.DeviceID != nil && *r.DeviceID != "" {
				rt.collectDeviceAncestorsLocked(*r.DeviceID, allowedDevIDs)
			}
		}
	}

	rt.syncAllowedDevicesLocked(allowedDevIDs)
	for sidecarID := range seenRegistrySidecarIDs {
		r := rt.sidecarReg[sidecarID]
		if r.DisabledBy != nil {
			rt.removeRuntimeEntityLocked(syncCtx, sidecarID)
			continue
		}
		rt.ensureProxyEntityLocked(syncCtx, sidecarID, r)
	}

	// Subscribe to registry update events, service changes, and entity state diffs.
	for _, evType := range []string{"area_registry_updated", "device_registry_updated", "entity_registry_updated"} {
		et := evType
		sub, err := rt.client.Subscribe(syncCtx, "subscribe_events", map[string]any{"event_type": et}, func(raw json.RawMessage) {
			rt.handleRegistryEvent(et, raw)
		})
		if err != nil {
			rt.syncMu.Unlock()
			return fmt.Errorf("subscribe %s: %w", et, err)
		}
		rt.subs = append(rt.subs, sub)
	}
	for _, evType := range []string{core.EventServiceRegistered, core.EventServiceRemoved} {
		et := evType
		sub, err := rt.client.Subscribe(syncCtx, "subscribe_events", map[string]any{"event_type": et}, func(raw json.RawMessage) {
			rt.handleServiceEvent(et, raw)
		})
		if err != nil {
			rt.syncMu.Unlock()
			return fmt.Errorf("subscribe %s: %w", et, err)
		}
		rt.subs = append(rt.subs, sub)
	}

	initialCh := make(chan struct{})
	var initialOnce sync.Once
	var snapshotIDs map[string]bool

	entSub, err := rt.client.Subscribe(syncCtx, "subscribe_entities", nil, func(raw json.RawMessage) {
		var ev compressedEntityEvent
		if err := json.Unmarshal(raw, &ev); err != nil {
			rt.s.log.Warn("sidecar: decode subscribe_entities event", "error", err)
			return
		}
		isInitial := false
		initialOnce.Do(func() {
			isInitial = true
			snapshotIDs = make(map[string]bool, len(ev.Add))
			for id := range ev.Add {
				snapshotIDs[id] = true
			}
		})
		rt.handleEntityDiff(&ev)
		if isInitial {
			close(initialCh)
		}
	})
	if err != nil {
		rt.syncMu.Unlock()
		return fmt.Errorf("subscribe_entities: %w", err)
	}
	rt.subs = append(rt.subs, entSub)
	rt.syncMu.Unlock()

	select {
	case <-initialCh:
	case <-syncCtx.Done():
		return syncCtx.Err()
	}

	// Prune entities and devices that vanished on the sidecar while disconnected.
	rt.syncMu.Lock()
	rt.pruneOrphansLocked(syncCtx, seenRegistrySidecarIDs, snapshotIDs)
	rt.syncMu.Unlock()

	// Sync non-native and integration-specific services after entity domains
	// (which initialize native entity services first) are populated.
	if err := rt.syncServices(syncCtx); err != nil {
		return err
	}
	rt.clearMetadataCache()
	if err := rt.syncConfigEntriesAndFlows(syncCtx); err != nil {
		return err
	}
	if err := rt.reconcileForwardedEvents(syncCtx); err != nil {
		return err
	}
	return nil
}

func (rt *EntryRuntime) collectDeviceAncestorsLocked(devID string, out map[string]bool) {
	for devID != "" && !out[devID] {
		out[devID] = true
		d := rt.sidecarDevs[devID]
		if d == nil || d.ViaDeviceID == nil {
			break
		}
		devID = *d.ViaDeviceID
	}
}

func (rt *EntryRuntime) syncAllowedDevicesLocked(allowed map[string]bool) {
	// Two passes: parents before children when via_device_id is set.
	pending := make([]string, 0, len(allowed))
	for id := range allowed {
		if rt.sidecarDevs[id] != nil {
			pending = append(pending, id)
		}
	}
	for pass := range 2 {
		var next []string
		for _, id := range pending {
			d := rt.sidecarDevs[id]
			if d.ViaDeviceID != nil && *d.ViaDeviceID != "" && pass == 0 {
				if _, parentDone := rt.HagoDeviceID(*d.ViaDeviceID); !parentDone && allowed[*d.ViaDeviceID] {
					next = append(next, id)
					continue
				}
			}
			rt.ensureDeviceLocked(d)
		}
		pending = next
	}
}

func (rt *EntryRuntime) ensureDeviceLocked(d *sidecarDevice) *registry.DeviceEntry {
	if d == nil {
		return nil
	}
	dr := rt.s.o.Registries.Devices
	info := rt.deviceInfoFromSidecar(d, false)
	existing := dr.GetDeviceByIdentifier([2]string{Domain, d.ID}, rt.entry.EntryID)
	if existing == nil {
		// Pass SuggestedArea only when creating a new device so hago user areas are never clobbered.
		info = rt.deviceInfoFromSidecar(d, true)
	}
	dev, err := dr.GetOrCreate(rt.entry.EntryID, info)
	if err != nil {
		rt.s.log.Warn("sidecar: failed to sync device", "sidecar_device_id", d.ID, "error", err)
		return nil
	}
	rt.mapMu.Lock()
	rt.sidecarDevMap[d.ID] = dev.ID
	rt.hagoDevMap[dev.ID] = d.ID
	rt.mapMu.Unlock()
	return dev
}

func (rt *EntryRuntime) deviceInfoFromSidecar(d *sidecarDevice, includeArea bool) registry.DeviceInfo {
	info := registry.DeviceInfo{
		Identifiers: [][2]string{{Domain, d.ID}},
	}
	name := d.NameByUser
	if name == nil || *name == "" {
		name = d.Name
	}
	if name != nil && *name != "" {
		info.Name = registry.Str(*name)
	}
	if d.Manufacturer != nil {
		info.Manufacturer = registry.Str(*d.Manufacturer)
	}
	if d.Model != nil {
		info.Model = registry.Str(*d.Model)
	}
	if d.ModelID != nil {
		info.ModelID = registry.Str(*d.ModelID)
	}
	if d.SWVersion != nil {
		info.SWVersion = registry.Str(*d.SWVersion)
	}
	if d.HWVersion != nil {
		info.HWVersion = registry.Str(*d.HWVersion)
	}
	if d.SerialNumber != nil {
		info.SerialNumber = registry.Str(*d.SerialNumber)
	}
	if d.ConfigurationURL != nil {
		info.ConfigurationURL = registry.Str(*d.ConfigurationURL)
	}
	if d.EntryType != nil {
		info.EntryType = registry.Str(*d.EntryType)
	}
	if d.ViaDeviceID != nil && *d.ViaDeviceID != "" {
		if parentHagoID, ok := rt.HagoDeviceID(*d.ViaDeviceID); ok {
			info.ViaDeviceID = registry.Str(parentHagoID)
		}
	}
	if includeArea && d.AreaID != nil && *d.AreaID != "" {
		if areaName := rt.areas[*d.AreaID]; areaName != "" {
			if existing := rt.s.o.Registries.Areas.GetByName(areaName); existing != nil {
				info.SuggestedArea = registry.Str(existing.Name)
			} else {
				info.SuggestedArea = registry.Str(areaName)
			}
		}
	}
	return info
}

func (rt *EntryRuntime) platformForDomainLocked(domain string) (*entity.Platform, error) {
	if p, ok := rt.platforms[domain]; ok {
		return p, nil
	}
	comp := rt.s.ensureComponent(domain)
	p, err := comp.EntryPlatform(rt.entry.View(), 0, nil)
	if err != nil {
		return nil, err
	}
	rt.platforms[domain] = p
	return p, nil
}

func (rt *EntryRuntime) syncEntityDeviceLocked(hagoID string, reg *sidecarEntityReg) {
	if hagoID == "" || reg == nil {
		return
	}
	er := rt.s.o.Registries.Entities
	cur := er.Get(hagoID)
	if cur == nil {
		return
	}
	if reg.DeviceID != nil && *reg.DeviceID != "" {
		if hagoDevID, ok := rt.HagoDeviceID(*reg.DeviceID); ok {
			if cur.DeviceID == nil || *cur.DeviceID != hagoDevID {
				_, _ = er.UpdateEntity(hagoID, registry.EntityUpdate{
					DeviceID: registry.Str(hagoDevID),
				})
			}
		}
		return
	}
	if cur.DeviceID != nil {
		_, _ = er.UpdateEntity(hagoID, registry.EntityUpdate{
			DeviceID: registry.Null(),
		})
	}
}

func (rt *EntryRuntime) ensureProxyEntityLocked(ctx context.Context, sidecarID string, reg *sidecarEntityReg) *proxyEntity {
	if pe, ok := rt.entities[sidecarID]; ok {
		if reg != nil {
			pe.updateFromReg(reg)
			rt.syncEntityDeviceLocked(pe.EntityID(), reg)
		}
		return pe
	}
	if rt.skippedReg[sidecarID] {
		return nil
	}
	domain, _, ok := strings.Cut(sidecarID, ".")
	if !ok || domain == "" {
		return nil
	}
	p, err := rt.platformForDomainLocked(domain)
	if err != nil {
		rt.s.log.Warn("sidecar: failed to create platform", "domain", domain, "error", err)
		return nil
	}

	var dev *registry.DeviceEntry
	if reg != nil && reg.DeviceID != nil && *reg.DeviceID != "" {
		if sd := rt.sidecarDevs[*reg.DeviceID]; sd != nil {
			dev = rt.ensureDeviceLocked(sd)
		}
	}
	uid := sidecarUniqueID(sidecarID, reg)
	er := rt.s.o.Registries.Entities
	existed := er.GetEntityID(domain, Domain, uid) != ""

	pe := newProxyEntity(rt, sidecarID, domain, uid, dev, nil, reg)
	if err := p.AddEntities(ctx, []entity.Entity{pe}, false, nil); err != nil {
		rt.s.log.Warn("sidecar: failed to add proxy entity", "entity_id", sidecarID, "error", err)
		return nil
	}
	if !pe.Added() {
		// Disabled in hago's entity registry; do not retry adding on state events.
		rt.skippedReg[sidecarID] = true
		if id := er.GetEntityID(domain, Domain, uid); id != "" {
			rt.onHagoEntityRenamed(sidecarID, "", id)
		}
		return nil
	}

	hagoID := pe.EntityID()
	rt.entities[sidecarID] = pe
	rt.onHagoEntityRenamed(sidecarID, "", hagoID)
	rt.syncEntityDeviceLocked(hagoID, reg)

	// Name-matched area fallback for newly registered entity without clobbering hago areas.
	if !existed && reg != nil && reg.AreaID != nil && *reg.AreaID != "" {
		if entEntry := er.Get(hagoID); entEntry != nil && entEntry.AreaID == nil {
			if areaName := rt.areas[*reg.AreaID]; areaName != "" {
				if area, err := rt.s.o.Registries.Areas.GetOrCreate(areaName); err == nil {
					_, _ = er.UpdateEntity(hagoID, registry.EntityUpdate{
						AreaID: registry.Str(area.ID),
					})
				}
			}
		}
	}
	return pe
}

func (rt *EntryRuntime) removeRuntimeEntityLocked(ctx context.Context, sidecarID string) {
	delete(rt.skippedReg, sidecarID)
	pe, ok := rt.entities[sidecarID]
	if !ok {
		return
	}
	delete(rt.entities, sidecarID)
	hagoID := pe.EntityID()
	if p := rt.platforms[pe.domain]; p != nil && hagoID != "" {
		p.RemoveEntity(ctx, hagoID)
	}
}

func (rt *EntryRuntime) handleEntityDiff(ev *compressedEntityEvent) {
	rt.syncMu.Lock()
	defer rt.syncMu.Unlock()
	if rt.runCtx.Err() != nil {
		return
	}

	for sidecarID, add := range ev.Add {
		reg := rt.sidecarReg[sidecarID]
		platform := ""
		if reg != nil {
			if reg.DisabledBy != nil {
				continue
			}
			platform = reg.Platform
		}
		domain, _, _ := strings.Cut(sidecarID, ".")
		if !rt.filter.AllowEntity(domain, platform) {
			continue
		}
		attrsDict := decodeAttrDict(add.Attributes)
		pe := rt.entities[sidecarID]
		if pe == nil {
			if rt.skippedReg[sidecarID] {
				continue
			}
			pe = rt.ensureProxyEntityLocked(rt.runCtx, sidecarID, reg)
			if pe == nil {
				continue
			}
		}
		st := add.State
		pe.applySnapshotOrDiff(&st, attrsDict, nil, nil, true, true)
	}

	for sidecarID, diff := range ev.Change {
		pe := rt.entities[sidecarID]
		if pe == nil {
			continue
		}
		var state *string
		var addAttrs *pyval.Dict
		var remAttrs []string
		if diff.Plus != nil {
			state = diff.Plus.State
			if len(diff.Plus.Attributes) > 0 {
				addAttrs = decodeAttrDict(diff.Plus.Attributes)
			}
		}
		if diff.Minus != nil {
			remAttrs = diff.Minus.Attributes
		}
		pe.applySnapshotOrDiff(state, nil, addAttrs, remAttrs, true, true)
	}

	for _, sidecarID := range ev.Remove {
		pe := rt.entities[sidecarID]
		if pe == nil {
			continue
		}
		if _, inReg := rt.sidecarReg[sidecarID]; inReg {
			pe.setDisconnected()
			continue
		}
		rt.removeRuntimeEntityLocked(rt.runCtx, sidecarID)
		hagoID := rt.HagoEntityID(sidecarID)
		rt.s.o.Registries.Entities.Remove(hagoID)
		rt.mapMu.Lock()
		delete(rt.sidecarToHago, sidecarID)
		delete(rt.hagoToSidecar, hagoID)
		rt.mapMu.Unlock()
	}
}

func (rt *EntryRuntime) handleRegistryEvent(evType string, raw json.RawMessage) {
	if rt.runCtx.Err() != nil {
		return
	}
	payload, ok := unwrapSubscribedEvent(evType, raw)
	if !ok {
		return
	}
	var ev registryUpdatedEvent
	if err := json.Unmarshal(payload, &ev); err != nil {
		return
	}
	switch evType {
	case "area_registry_updated":
		rt.refreshAreas()
	case "device_registry_updated":
		rt.handleDeviceRegistryEvent(&ev)
	case "entity_registry_updated":
		rt.handleEntityRegistryEvent(&ev)
	}
}

func (rt *EntryRuntime) refreshAreas() {
	raw, err := rt.client.Call(rt.runCtx, "config/area_registry/list", nil)
	if err != nil {
		return
	}
	var areas []sidecarArea
	if err := json.Unmarshal(raw, &areas); err != nil {
		return
	}
	rt.syncMu.Lock()
	defer rt.syncMu.Unlock()
	rt.areas = make(map[string]string, len(areas))
	for _, a := range areas {
		rt.areas[a.AreaID] = a.Name
	}
}

func (rt *EntryRuntime) handleDeviceRegistryEvent(ev *registryUpdatedEvent) {
	if ev.Action == "remove" {
		rt.syncMu.Lock()
		defer rt.syncMu.Unlock()
		delete(rt.sidecarDevs, ev.DeviceID)
		if hagoDevID, ok := rt.HagoDeviceID(ev.DeviceID); ok {
			rt.s.o.Registries.Devices.RemoveDevice(hagoDevID)
			rt.mapMu.Lock()
			delete(rt.sidecarDevMap, ev.DeviceID)
			delete(rt.hagoDevMap, hagoDevID)
			rt.mapMu.Unlock()
		}
		return
	}
	raw, err := rt.client.Call(rt.runCtx, "config/device_registry/list", nil)
	if err != nil {
		return
	}
	var devs []sidecarDevice
	if err := json.Unmarshal(raw, &devs); err != nil {
		return
	}
	rt.syncMu.Lock()
	defer rt.syncMu.Unlock()
	rt.sidecarDevs = make(map[string]*sidecarDevice, len(devs))
	for i := range devs {
		d := devs[i]
		rt.sidecarDevs[d.ID] = &d
	}
	if _, alreadyMirrored := rt.HagoDeviceID(ev.DeviceID); alreadyMirrored {
		if sd := rt.sidecarDevs[ev.DeviceID]; sd != nil {
			rt.ensureDeviceLocked(sd)
		}
	}
}

func (rt *EntryRuntime) handleEntityRegistryEvent(ev *registryUpdatedEvent) {
	if ev.Action == "remove" {
		rt.syncMu.Lock()
		defer rt.syncMu.Unlock()
		delete(rt.sidecarReg, ev.EntityID)
		rt.removeRuntimeEntityLocked(rt.runCtx, ev.EntityID)
		hagoID := rt.HagoEntityID(ev.EntityID)
		rt.s.o.Registries.Entities.Remove(hagoID)
		rt.mapMu.Lock()
		delete(rt.sidecarToHago, ev.EntityID)
		delete(rt.hagoToSidecar, hagoID)
		rt.mapMu.Unlock()
		return
	}

	raw, err := rt.client.Call(rt.runCtx, "config/entity_registry/list", nil)
	if err != nil {
		return
	}
	var regs []sidecarEntityReg
	if err := json.Unmarshal(raw, &regs); err != nil {
		return
	}

	rt.syncMu.Lock()
	defer rt.syncMu.Unlock()

	if ev.OldEntityID != "" && ev.OldEntityID != ev.EntityID {
		delete(rt.sidecarReg, ev.OldEntityID)
		if pe, ok := rt.entities[ev.OldEntityID]; ok {
			delete(rt.entities, ev.OldEntityID)
			pe.setSidecarID(ev.EntityID)
			rt.entities[ev.EntityID] = pe
			rt.mapMu.Lock()
			hagoID := rt.sidecarToHago[ev.OldEntityID]
			delete(rt.sidecarToHago, ev.OldEntityID)
			if hagoID != "" {
				rt.sidecarToHago[ev.EntityID] = hagoID
				rt.hagoToSidecar[hagoID] = ev.EntityID
			}
			rt.mapMu.Unlock()
		}
	}

	rt.sidecarReg = make(map[string]*sidecarEntityReg, len(regs))
	for i := range regs {
		r := regs[i]
		rt.sidecarReg[r.EntityID] = &r
	}
	reg := rt.sidecarReg[ev.EntityID]
	if reg == nil {
		return
	}
	domain, _, _ := strings.Cut(reg.EntityID, ".")
	if !rt.filter.AllowEntity(domain, reg.Platform) || reg.DisabledBy != nil {
		rt.removeRuntimeEntityLocked(rt.runCtx, reg.EntityID)
		return
	}
	if reg.DeviceID != nil && *reg.DeviceID != "" {
		allowed := map[string]bool{}
		rt.collectDeviceAncestorsLocked(*reg.DeviceID, allowed)
		rt.syncAllowedDevicesLocked(allowed)
	}
	pe := rt.ensureProxyEntityLocked(rt.runCtx, reg.EntityID, reg)
	if pe != nil && reg.DeviceID != nil {
		if hagoDevID, ok := rt.HagoDeviceID(*reg.DeviceID); ok {
			_, _ = rt.s.o.Registries.Entities.UpdateEntity(pe.EntityID(), registry.EntityUpdate{
				DeviceID: registry.Str(hagoDevID),
			})
		}
	}
	go rt.reconcileForwardedEvents(rt.runCtx)
}

func (rt *EntryRuntime) pruneOrphansLocked(ctx context.Context, regSidecarIDs, snapshotIDs map[string]bool) {
	liveUniqueIDs := make(map[string]bool)
	liveDeviceIDs := make(map[string]bool)

	for id := range regSidecarIDs {
		r := rt.sidecarReg[id]
		if r == nil || r.DisabledBy != nil {
			continue
		}
		dom, _, _ := strings.Cut(id, ".")
		if rt.filter.AllowEntity(dom, r.Platform) {
			liveUniqueIDs[sidecarUniqueID(id, r)] = true
			if r.DeviceID != nil && *r.DeviceID != "" {
				rt.collectDeviceAncestorsLocked(*r.DeviceID, liveDeviceIDs)
			}
		}
	}
	for id := range snapshotIDs {
		r := rt.sidecarReg[id]
		if r != nil {
			continue
		}
		dom, _, _ := strings.Cut(id, ".")
		if rt.filter.AllowEntity(dom, "") {
			liveUniqueIDs[sidecarUniqueID(id, nil)] = true
		}
	}

	er := rt.s.o.Registries.Entities
	for _, e := range er.ForConfigEntry(rt.entry.EntryID) {
		if !liveUniqueIDs[e.UniqueID] {
			if sidecarID, ok := rt.SidecarEntityID(e.EntityID); ok {
				rt.removeRuntimeEntityLocked(ctx, sidecarID)
				rt.mapMu.Lock()
				delete(rt.sidecarToHago, sidecarID)
				delete(rt.hagoToSidecar, e.EntityID)
				rt.mapMu.Unlock()
			}
			er.Remove(e.EntityID)
		}
	}

	dr := rt.s.o.Registries.Devices
	for _, d := range dr.ForConfigEntry(rt.entry.EntryID) {
		sidecarDevID := ""
		for _, ident := range d.Identifiers {
			if len(ident) == 2 && ident[0] == Domain {
				sidecarDevID = ident[1]
				break
			}
		}
		if sidecarDevID != "" && !liveDeviceIDs[sidecarDevID] {
			rt.mapMu.Lock()
			delete(rt.sidecarDevMap, sidecarDevID)
			delete(rt.hagoDevMap, d.ID)
			rt.mapMu.Unlock()
			dr.RemoveDevice(d.ID)
		}
	}
}

func decodeAttrDict(raw json.RawMessage) *pyval.Dict {
	if len(raw) == 0 {
		return nil
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		return nil
	}
	d, _ := v.(*pyval.Dict)
	return d
}
