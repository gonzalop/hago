package mobileapp

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/collection"
	"github.com/gonzalop/hago/internal/components/deviceautomation"
	"github.com/gonzalop/hago/internal/components/devicetracker"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/person"
	"github.com/gonzalop/hago/internal/components/webhook"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Options configures the mobile_app integration.
type Options struct {
	Hass             *core.Hass
	ConfigEntries    *configentries.Manager
	Registries       *registry.Registries
	Entities         *entity.Manager
	Webhooks         *webhook.Webhooks
	HTTP             *httpapi.Server
	WS               *wsapi.API
	Persons          *collection.Collection
	Templates        *template.Env
	DeviceAutomation *deviceautomation.Env
	Config           *coreconfig.Config
	InstanceID       string
	ThemeColor       func() string
	AllowCloudPush   bool
	PushHTTPClient   *http.Client
	Log              *slog.Logger
}

type sensorUpdatable interface {
	handleUpdate()
}

type entryRuntime struct {
	m         *MobileApp
	entry     *configentries.Entry
	device    *registry.DeviceEntry
	webhookID string

	mu        sync.Mutex
	platforms map[string]*entity.Platform
	entities  map[string]map[string]sensorUpdatable
	tracker   *mobileTracker
	notifyEnt *mobileNotifyEntity
}

func newEntryRuntime(m *MobileApp, entry *configentries.Entry, dev *registry.DeviceEntry, webhookID string) *entryRuntime {
	return &entryRuntime{
		m:         m,
		entry:     entry,
		device:    dev,
		webhookID: webhookID,
		platforms: make(map[string]*entity.Platform),
		entities: map[string]map[string]sensorUpdatable{
			attrSensorTypeSensor: {},
			attrSensorTypeBinary: {},
		},
	}
}

func (rt *entryRuntime) setPlatform(domain string, p *entity.Platform) {
	rt.mu.Lock()
	rt.platforms[domain] = p
	rt.mu.Unlock()
}

func (rt *entryRuntime) platform(domain string) *entity.Platform {
	rt.mu.Lock()
	p := rt.platforms[domain]
	rt.mu.Unlock()
	return p
}

func (rt *entryRuntime) setTracker(t *mobileTracker) {
	rt.mu.Lock()
	rt.tracker = t
	rt.mu.Unlock()
}

func (rt *entryRuntime) getTracker() *mobileTracker {
	rt.mu.Lock()
	t := rt.tracker
	rt.mu.Unlock()
	return t
}

func (rt *entryRuntime) setNotifyEntity(n *mobileNotifyEntity) {
	rt.mu.Lock()
	rt.notifyEnt = n
	rt.mu.Unlock()
}

func (rt *entryRuntime) clearNotifyEntity(n *mobileNotifyEntity) {
	rt.mu.Lock()
	if rt.notifyEnt == n {
		rt.notifyEnt = nil
	}
	rt.mu.Unlock()
}

func (rt *entryRuntime) getNotifyEntity() *mobileNotifyEntity {
	rt.mu.Lock()
	n := rt.notifyEnt
	rt.mu.Unlock()
	return n
}

func (rt *entryRuntime) registerEntity(typ, uniqueID string, e sensorUpdatable) {
	rt.mu.Lock()
	if rt.entities[typ] == nil {
		rt.entities[typ] = make(map[string]sensorUpdatable)
	}
	rt.entities[typ][uniqueID] = e
	rt.mu.Unlock()
}

func (rt *entryRuntime) unregisterEntity(typ, uniqueID string, e sensorUpdatable) {
	rt.mu.Lock()
	if cur := rt.entities[typ][uniqueID]; cur == e {
		delete(rt.entities[typ], uniqueID)
	}
	rt.mu.Unlock()
}

func (rt *entryRuntime) getEntity(typ, uniqueID string) sensorUpdatable {
	rt.mu.Lock()
	e := rt.entities[typ][uniqueID]
	rt.mu.Unlock()
	return e
}

// MobileApp implements Home Assistant's mobile_app integration.
type MobileApp struct {
	o   Options
	log *slog.Logger

	// NotifyReload and NotifyServiceForWebhook are wired by Stage 9b when the notify platform lands.
	NotifyReload            func()
	NotifyServiceForWebhook func(webhookID string) string

	regMu sync.Mutex

	mu                 sync.Mutex
	store              *storage.Store
	entries            map[string]*entryRuntime
	deletedIDs         []string
	liveActivityTokens map[string]any
	pendingUpdates     map[string]map[string]*pyval.Dict

	pushMu       sync.Mutex
	pushChannels map[string]*pushChannel

	notifyMu          sync.Mutex
	registeredTargets map[string]string
}

// Setup registers the mobile_app integration, HTTP registration view, logbook describers,
// device actions, and config entry lifecycle hooks.
func Setup(o Options) (*MobileApp, error) {
	log := o.Log
	if log == nil {
		if o.Hass != nil && o.Hass.Log != nil {
			log = o.Hass.Log
		} else {
			log = slog.Default()
		}
	}
	log = log.With("logger", "homeassistant.components."+Domain)

	m := &MobileApp{
		o:                  o,
		log:                log,
		entries:            make(map[string]*entryRuntime),
		liveActivityTokens: make(map[string]any),
		pendingUpdates: map[string]map[string]*pyval.Dict{
			attrSensorTypeSensor: make(map[string]*pyval.Dict),
			attrSensorTypeBinary: make(map[string]*pyval.Dict),
		},
		pushChannels:      make(map[string]*pushChannel),
		registeredTargets: make(map[string]string),
	}
	m.NotifyReload = m.reloadNotifyServices
	m.NotifyServiceForWebhook = m.serviceForWebhook

	if o.Hass != nil {
		m.store = storage.New(o.Hass, storageVersion, storageMinorVersion, storageKey, storage.Options{
			Private: true,
			Migrate: func(oldMajor, oldMinor int, oldData any) (any, error) {
				if d, ok := oldData.(*pyval.Dict); ok && oldMajor == 1 && oldMinor < 2 {
					if _, present := d.GetStr(dataLiveActivityTokens); !present {
						_ = d.Set(dataLiveActivityTokens, pyval.NewDict())
					}
				}
				return oldData, nil
			},
		})
		raw, err := m.store.Load()
		if err != nil {
			return nil, err
		}
		if d, ok := raw.(*pyval.Dict); ok && d != nil {
			if l, ok := d.GetStr(dataDeletedIDs); ok {
				if pl, ok := l.(*pyval.List); ok {
					for _, it := range pl.Items {
						if s, ok := it.(string); ok && s != "" {
							m.deletedIDs = append(m.deletedIDs, s)
						}
					}
				}
			}
			if lat, ok := d.GetStr(dataLiveActivityTokens); ok {
				if pd, ok := lat.(*pyval.Dict); ok {
					for i := range pd.Len() {
						k, v := pd.At(i)
						m.liveActivityTokens[pyval.Str(k)] = v
					}
				}
			}
		}
	}

	if o.Webhooks != nil {
		for _, deletedID := range m.deletedIDs {
			_ = o.Webhooks.Register(Domain, "Deleted Webhook", deletedID, m.handleWebhook, false, nil)
		}
	}

	if o.ConfigEntries != nil {
		o.ConfigEntries.Register(&configentries.Integration{
			Domain: Domain,
			Flow: &configentries.Flow{
				Version: 1,
				New: func(cf *configentries.ConfigFlow) flow.Handler {
					return newConfigFlow(m, cf)
				},
			},
			Setup:  m.setupEntry,
			Unload: m.unloadEntry,
			Remove: m.removeEntry,
			Platforms: map[string]configentries.PlatformSetup{
				attrSensorTypeBinary: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
					return m.setupSensorPlatform(ctx, entry, p, attrSensorTypeBinary)
				},
				devicetracker.Domain: m.setupDeviceTrackerPlatform,
				notify.Domain:        m.setupNotifyPlatform,
				attrSensorTypeSensor: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
					return m.setupSensorPlatform(ctx, entry, p, attrSensorTypeSensor)
				},
			},
		})
	}

	if err := m.registerHTTPViews(o.HTTP); err != nil {
		return nil, err
	}
	m.registerWSCommands(o.WS)
	registerLogbook(o.Hass)
	m.registerDeviceActions(o.DeviceAutomation)

	if o.Hass != nil && o.ConfigEntries != nil {
		if _, err := o.Hass.Bus.Listen(auth.EventUserRemoved, func(ev *core.Event) {
			if ev.Data == nil {
				return
			}
			uid, ok := ev.Data.GetStr("user_id")
			if !ok {
				return
			}
			userID := pyval.Str(uid)
			for _, e := range o.ConfigEntries.Entries(Domain, false, false) {
				if strField(e.Data(), confUserID) == userID {
					_, _ = o.ConfigEntries.Remove(context.Background(), e.EntryID)
				}
			}
		}, nil); err != nil {
			return nil, err
		}
	}

	return m, nil
}

func (m *MobileApp) setupEntry(ctx context.Context, entry *configentries.Entry) error {
	reg := entry.Data()
	webhookID := strField(reg, confWebhook)
	deviceName := strField(reg, attrDeviceName)

	var dev *registry.DeviceEntry
	if m.o.Registries != nil && m.o.Registries.Devices != nil {
		if info := deviceInfoFromRegistration(reg); info != nil {
			var err error
			dev, err = m.o.Registries.Devices.GetOrCreate(entry.EntryID, *info)
			if err != nil {
				return err
			}
		}
	}

	rt := newEntryRuntime(m, entry, dev, webhookID)
	m.mu.Lock()
	m.entries[webhookID] = rt
	m.mu.Unlock()

	if m.o.Webhooks != nil {
		_ = m.o.Webhooks.Register(Domain, "Mobile App: "+deviceName, webhookID, m.handleWebhook, false, nil)
	}

	if m.o.ConfigEntries != nil {
		if err := m.o.ConfigEntries.ForwardSetups(ctx, entry, []string{
			attrSensorTypeBinary,
			devicetracker.Domain,
			notify.Domain,
			attrSensorTypeSensor,
		}); err != nil {
			if m.o.Webhooks != nil {
				m.o.Webhooks.Unregister(webhookID)
			}
			m.mu.Lock()
			delete(m.entries, webhookID)
			m.mu.Unlock()
			return err
		}
	}

	if m.NotifyReload != nil {
		m.NotifyReload()
	}
	return nil
}

func (m *MobileApp) unloadEntry(ctx context.Context, entry *configentries.Entry) error {
	if m.o.ConfigEntries != nil {
		_ = m.o.ConfigEntries.UnloadPlatforms(ctx, entry, []string{
			attrSensorTypeBinary,
			devicetracker.Domain,
			notify.Domain,
			attrSensorTypeSensor,
		})
	}
	webhookID := strField(entry.Data(), confWebhook)
	m.mu.Lock()
	for whID, rt := range m.entries {
		if rt.entry != nil && rt.entry.EntryID == entry.EntryID {
			webhookID = whID
			break
		}
	}
	delete(m.entries, webhookID)
	m.mu.Unlock()
	if ch := m.pushChannelForWebhook(webhookID); ch != nil {
		ch.teardown()
	}
	if m.o.Webhooks != nil && webhookID != "" {
		m.o.Webhooks.Unregister(webhookID)
	}
	if m.NotifyReload != nil {
		m.NotifyReload()
	}
	return nil
}

func (m *MobileApp) removeEntry(_ context.Context, entry *configentries.Entry) error {
	m.retireWebhook(strField(entry.Data(), confWebhook))
	return nil
}

func (m *MobileApp) retireWebhook(webhookID string) {
	if webhookID == "" {
		return
	}
	m.mu.Lock()
	if !slices.Contains(m.deletedIDs, webhookID) {
		m.deletedIDs = append(m.deletedIDs, webhookID)
	}
	delete(m.liveActivityTokens, webhookID)
	data := m.savableStateLocked()
	m.mu.Unlock()

	if m.store != nil {
		_ = m.store.Save(data)
	}
	if m.o.Webhooks != nil {
		_ = m.o.Webhooks.Register(Domain, "Deleted Webhook", webhookID, m.handleWebhook, false, nil)
	}
}

func (m *MobileApp) savableStateLocked() *pyval.Dict {
	deleted := pyval.NewList()
	for _, id := range m.deletedIDs {
		deleted.Items = append(deleted.Items, id)
	}
	tokens := pyval.NewDict()
	for k, v := range m.liveActivityTokens {
		_ = tokens.Set(k, v)
	}
	return pyval.DictOf(
		dataDeletedIDs, deleted,
		dataLiveActivityTokens, tokens,
	)
}

func (m *MobileApp) setupDeviceTrackerPlatform(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
	rt := m.runtimeForEntry(entry)
	if rt == nil {
		return nil
	}
	rt.setPlatform(devicetracker.Domain, p)
	return p.AddEntities(ctx, []entity.Entity{newMobileTracker(rt, entry)}, false, nil)
}

func (m *MobileApp) setupSensorPlatform(ctx context.Context, entry *configentries.Entry, p *entity.Platform, typ string) error {
	rt := m.runtimeForEntry(entry)
	if rt == nil {
		return nil
	}
	rt.setPlatform(typ, p)
	if m.o.Registries == nil || m.o.Registries.Entities == nil {
		return nil
	}
	var ents []entity.Entity
	for _, regEnt := range m.o.Registries.Entities.ForConfigEntry(entry.EntryID) {
		if regEnt.Domain() != typ || regEnt.Disabled() {
			continue
		}
		cfg := configFromRegistryEntry(regEnt)
		if typ == attrSensorTypeSensor {
			ents = append(ents, newMobileSensor(m, rt, entry, cfg))
		} else {
			ents = append(ents, newMobileBinarySensor(m, rt, entry, cfg))
		}
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

func (m *MobileApp) moveSensors(entry *configentries.Entry, fromWebhookID, toWebhookID string) {
	fromPrefix := fromWebhookID + "_"
	toPrefix := toWebhookID + "_"
	if m.o.Registries != nil && m.o.Registries.Entities != nil {
		er := m.o.Registries.Entities
		for _, regEnt := range er.ForConfigEntry(entry.EntryID) {
			if after, ok := strings.CutPrefix(regEnt.UniqueID, fromPrefix); ok {
				newUID := toPrefix + after
				_, _ = er.UpdateEntity(regEnt.EntityID, registry.EntityUpdate{NewUniqueID: registry.Set(newUID)})
			}
		}
	}
	m.mu.Lock()
	for _, pending := range m.pendingUpdates {
		for uid, upd := range pending {
			if strings.HasPrefix(uid, fromPrefix) {
				delete(pending, uid)
				_ = upd.Set(confWebhook, toWebhookID)
				pending[toPrefix+strings.TrimPrefix(uid, fromPrefix)] = upd
			}
		}
	}
	m.mu.Unlock()
}

func (m *MobileApp) updateRegistration(ctx context.Context, entry *configentries.Entry, newReg *pyval.Dict) bool {
	if st, _ := entry.State(); st == configentries.FailedUnload {
		return false
	}
	oldReg := entry.Data()
	oldTitle := entry.Title()
	oldDisabledBy := entry.DisabledBy()
	oldWebhookID := strField(oldReg, confWebhook)
	newWebhookID := strField(newReg, confWebhook)
	newTitle := strField(newReg, attrDeviceName)

	m.moveSensors(entry, oldWebhookID, newWebhookID)
	_, _ = m.o.ConfigEntries.Update(entry, configentries.Update{
		Title: &newTitle,
		Data:  newReg,
	})

	var reloaded bool
	var err error
	if oldDisabledBy != nil {
		reloaded, err = m.o.ConfigEntries.SetDisabledBy(ctx, entry.EntryID, nil)
	} else {
		reloaded, err = m.o.ConfigEntries.Reload(ctx, entry.EntryID)
	}

	st, _ := entry.State()
	if err != nil || !reloaded || st != configentries.Loaded {
		m.moveSensors(entry, newWebhookID, oldWebhookID)
		_, _ = m.o.ConfigEntries.Update(entry, configentries.Update{
			Title: &oldTitle,
			Data:  oldReg,
		})
		if oldDisabledBy != nil {
			_, _ = m.o.ConfigEntries.SetDisabledBy(ctx, entry.EntryID, oldDisabledBy)
		} else if entry.DisabledBy() == nil {
			_, _ = m.o.ConfigEntries.Reload(ctx, entry.EntryID)
		}
		return false
	}

	m.retireWebhook(oldWebhookID)

	if m.o.Registries != nil && m.o.Registries.Entities != nil && m.o.Persons != nil {
		if devtID := m.o.Registries.Entities.GetEntityID(devicetracker.Domain, Domain, strField(newReg, attrDeviceID)); devtID != "" {
			_ = person.AddUserDeviceTracker(m.o.Persons, strField(newReg, confUserID), devtID)
		}
	}
	return true
}

func (m *MobileApp) updateSensorEntity(rt *entryRuntime, entityType, uniqueStoreKey string, data *pyval.Dict) {
	m.mu.Lock()
	if m.pendingUpdates[entityType] == nil {
		m.pendingUpdates[entityType] = make(map[string]*pyval.Dict)
	}
	m.pendingUpdates[entityType][uniqueStoreKey] = data.Copy()
	m.mu.Unlock()

	if ent := rt.getEntity(entityType, uniqueStoreKey); ent != nil {
		ent.handleUpdate()
	}
}

func (m *MobileApp) popPendingUpdate(entityType, uniqueStoreKey string) *pyval.Dict {
	m.mu.Lock()
	defer m.mu.Unlock()
	byType := m.pendingUpdates[entityType]
	if byType == nil {
		return nil
	}
	upd := byType[uniqueStoreKey]
	delete(byType, uniqueStoreKey)
	return upd
}

func (m *MobileApp) isDeletedWebhook(webhookID string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Contains(m.deletedIDs, webhookID)
}

func (m *MobileApp) runtimeForWebhook(webhookID string) *entryRuntime {
	m.mu.Lock()
	rt := m.entries[webhookID]
	m.mu.Unlock()
	return rt
}

func (m *MobileApp) runtimeForEntry(entry *configentries.Entry) *entryRuntime {
	return m.runtimeForWebhook(strField(entry.Data(), confWebhook))
}

func (m *MobileApp) webhookIDForDeviceID(deviceID string) string {
	if deviceID == "" {
		return ""
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for whID, rt := range m.entries {
		if rt.device != nil && rt.device.ID == deviceID {
			return whID
		}
	}
	return ""
}

func (m *MobileApp) supportsPush(webhookID string) bool {
	rt := m.runtimeForWebhook(webhookID)
	if rt == nil {
		return false
	}
	return appDataSupportsPush(dictField(rt.entry.Data(), attrAppData))
}

func genSensorUniqueID(webhookID, sensorUniqueID string) string {
	return webhookID + "_" + sensorUniqueID
}

func extractSensorUniqueID(webhookID, uniqueID string) string {
	if len(uniqueID) <= len(webhookID)+1 {
		return uniqueID
	}
	return uniqueID[len(webhookID)+1:]
}

func registrationContext(reg *pyval.Dict) *core.Context {
	return core.NewContext(strField(reg, confUserID), "")
}

func safeRegistration(reg *pyval.Dict) *pyval.Dict {
	appData, _ := reg.GetStr(attrAppData)
	osVer, _ := reg.GetStr(attrOSVersion)
	return pyval.DictOf(
		attrAppData, appData,
		attrAppID, strField(reg, attrAppID),
		attrAppName, strField(reg, attrAppName),
		attrAppVersion, strField(reg, attrAppVersion),
		attrDeviceName, strField(reg, attrDeviceName),
		attrManufacturer, strField(reg, attrManufacturer),
		attrModel, strField(reg, attrModel),
		attrOSVersion, osVer,
		attrSupportsEncryption, reg.BoolOr(attrSupportsEncryption, false),
	)
}

func strField(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	return pyval.Str(v)
}

func optStrField(d *pyval.Dict, key string) *string {
	if d == nil {
		return nil
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	s := pyval.Str(v)
	return &s
}

func optStrVal(v any) *string {
	if v == nil {
		return nil
	}
	s := pyval.Str(v)
	return &s
}
