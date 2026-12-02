package entity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

const (
	// DefaultScanInterval is entity_component.DEFAULT_SCAN_INTERVAL.
	DefaultScanInterval = 15 * time.Second
	// MaxEnabledEntitiesPerConfigEntry is MAX_ENABLED_ENTITIES_PER_CONFIG_ENTRY.
	MaxEnabledEntitiesPerConfigEntry = 10000
	// DeviceDefaultName is DEVICE_DEFAULT_NAME.
	DeviceDefaultName    = "Unnamed Device"
	slowAddEntityMaxWait = 15 * time.Second
	slowAddMinTimeout    = 500 * time.Second
)

// entityLimitExemptDomains is ENTITY_LIMIT_EXEMPT_DOMAINS.
var entityLimitExemptDomains = map[string]bool{"hue": true, "matter": true, "mqtt": true, "zha": true, "zwave_js": true}

// PlatformData is the per-platform information entities read.
type PlatformData struct {
	Domain       string // the entity domain, e.g. light
	PlatformName string // the integration, e.g. hue

	m    *Manager
	once sync.Once
	tr   translationSet
}

func (pd *PlatformData) translations() *translationSet {
	pd.once.Do(func() { pd.tr = pd.m.loadTranslations(pd.Domain, pd.PlatformName) })
	return &pd.tr
}

// PlatformOptions configure a platform.
type PlatformOptions struct {
	ScanInterval    time.Duration // DefaultScanInterval when zero
	EntityNamespace *string
	ConfigEntry     *registry.ConfigEntry
	// ParallelUpdates is the platform's PARALLEL_UPDATES: nil or 0 means no
	// limit. (HA defaults to 1 for entities with a synchronous update; Go
	// updates are always called from their own goroutine.)
	ParallelUpdates *int
}

// Platform is an EntityPlatform: the entities of one integration in one
// entity domain (e.g. hue.light), for one config entry or YAML platform.
type Platform struct {
	m    *Manager
	hass *core.Hass
	log  *slog.Logger
	data *PlatformData
	opts PlatformOptions

	semOnce    sync.Once
	sem        chan struct{}
	inSequence bool

	mu          sync.Mutex
	entities    map[string]Entity
	pollCancel  func()
	limitWarned bool
	updating    sync.Mutex
}

// NewPlatform creates a platform and registers it with the manager
// (EntityPlatform + async_prepare). Components create their platforms with
// it; tests may use it directly.
func (m *Manager) NewPlatform(domain, platformName string, o PlatformOptions) *Platform {
	if o.ScanInterval == 0 {
		o.ScanInterval = DefaultScanInterval
	}
	p := &Platform{
		m: m, hass: m.hass, opts: o,
		log:      m.log.With("domain", domain, "platform", platformName),
		data:     &PlatformData{Domain: domain, PlatformName: platformName, m: m},
		entities: map[string]Entity{},
	}
	m.mu.Lock()
	m.platforms[platformName] = append(m.platforms[platformName], p)
	if m.domainEntities[domain] == nil {
		m.domainEntities[domain] = map[string]Entity{}
	}
	k := [2]string{domain, platformName}
	if m.domainPlatforms[k] == nil {
		m.domainPlatforms[k] = map[string]Entity{}
	}
	m.mu.Unlock()
	return p
}

// Domain is the entity domain.
func (p *Platform) Domain() string { return p.data.Domain }

// PlatformName is the integration name.
func (p *Platform) PlatformName() string { return p.data.PlatformName }

// Data returns the platform data.
func (p *Platform) Data() *PlatformData { return p.data }

// ConfigEntry returns the platform's config entry, if any.
func (p *Platform) ConfigEntry() *registry.ConfigEntry { return p.opts.ConfigEntry }

// Entities returns the platform's entities.
func (p *Platform) Entities() []Entity {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]Entity, 0, len(p.entities))
	for _, e := range p.entities {
		out = append(out, e)
	}
	return out
}

// Entity returns one of the platform's entities.
func (p *Platform) Entity(entityID string) Entity {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.entities[entityID]
}

func (p *Platform) parallelSem() chan struct{} {
	p.semOnce.Do(func() {
		if n := p.opts.ParallelUpdates; n != nil && *n > 0 {
			p.sem = make(chan struct{}, *n)
			p.inSequence = *n == 1
		}
	})
	return p.sem
}

// AddEntities adds entities (async_add_entities). Entities that fail to be
// added are logged and skipped, as in HA; the error is only for a bad
// subentry.
func (p *Platform) AddEntities(ctx context.Context, entities []Entity, updateBeforeAdd bool, configSubentryID *string) error {
	if configSubentryID != nil {
		ce := p.opts.ConfigEntry
		if ce == nil || !slices.Contains(ce.Subentries, *configSubentryID) {
			var id any
			if ce != nil {
				id = ce.EntryID
			}
			return &core.HomeAssistantError{Msg: fmt.Sprintf("Can't add entities to unknown subentry %s of config entry %s", *configSubentryID, pyval.Str(id))}
		}
	}
	timeout := max(slowAddEntityMaxWait*time.Duration(len(entities)), slowAddMinTimeout)
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	logErr := func(e Entity, err error) {
		if errors.Is(err, context.DeadlineExceeded) && tctx.Err() != nil && ctx.Err() == nil {
			return
		}
		p.log.Error(fmt.Sprintf("Error adding entity %s for domain %s with platform %s", noneIfEmpty(e.EntityBase().EntityID()), p.data.Domain, p.data.PlatformName), "error", err)
	}
	if updateBeforeAdd {
		var wg sync.WaitGroup
		for _, e := range entities {
			wg.Go(func() {
				if err := p.addEntity(tctx, e, true, configSubentryID); err != nil {
					logErr(e, err)
				}
			})
		}
		wg.Wait()
	} else {
		for _, e := range entities {
			if tctx.Err() != nil {
				break
			}
			if err := p.addEntity(tctx, e, false, configSubentryID); err != nil {
				logErr(e, err)
			}
		}
	}
	if tctx.Err() != nil && ctx.Err() == nil {
		p.log.Warn(fmt.Sprintf("Timed out adding entities for domain %s with platform %s after %ds", p.data.Domain, p.data.PlatformName, int(timeout/time.Second)))
	}

	if ce := p.opts.ConfigEntry; ce != nil && ce.PrefDisablePolling {
		return nil
	}
	p.mu.Lock()
	polling := p.pollCancel != nil
	p.mu.Unlock()
	if polling {
		return nil
	}
	anyPoll := false
	for _, e := range entities {
		b := e.EntityBase()
		if id := b.EntityID(); id != "" && p.Entity(id) == e && shouldPoll(e) {
			anyPoll = true
			break
		}
	}
	if anyPoll {
		p.mu.Lock()
		if p.pollCancel == nil {
			p.schedulePoll()
		}
		p.mu.Unlock()
	}
	return nil
}

func shouldPoll(e Entity) bool {
	b := e.EntityBase()
	b.attrMu.Lock()
	defer b.attrMu.Unlock()
	return e.ShouldPoll()
}

// schedulePoll runs with p.mu held.
func (p *Platform) schedulePoll() {
	p.pollCancel = p.hass.CallLater(p.opts.ScanInterval, func(time.Time) {
		p.mu.Lock()
		if p.pollCancel == nil {
			p.mu.Unlock()
			return
		}
		p.schedulePoll()
		p.mu.Unlock()
		go p.updateEntityStates(context.Background())
	})
}

// StopPolling cancels the polling timer (async_unsub_polling).
func (p *Platform) StopPolling() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pollCancel != nil {
		p.pollCancel()
		p.pollCancel = nil
	}
}

func (p *Platform) updateEntityStates(ctx context.Context) {
	if !p.updating.TryLock() {
		p.log.Warn(fmt.Sprintf("Updating %s %s took longer than the scheduled update interval %s", p.data.PlatformName, p.data.Domain, pyval.Str(timeDelta(p.opts.ScanInterval))))
		return
	}
	defer p.updating.Unlock()
	entities := p.Entities()
	if p.parallelSem(); p.inSequence || len(entities) <= 1 {
		for _, e := range entities {
			if shouldPoll(e) && e.EntityBase().Platform() != nil {
				UpdateState(ctx, e)
			}
		}
		return
	}
	var wg sync.WaitGroup
	for _, e := range entities {
		if shouldPoll(e) {
			wg.Go(func() { UpdateState(ctx, e) })
		}
	}
	wg.Wait()
}

func timeDelta(d time.Duration) pyval.TimeDelta {
	return pyval.NewTimeDelta(0, 0, d.Microseconds())
}

// entityIDAlreadyExists is _entity_id_already_exists.
func (p *Platform) entityIDAlreadyExists(entityID string) (exists, restored bool) {
	p.mu.Lock()
	_, exists = p.entities[entityID]
	p.mu.Unlock()
	if !exists && !p.hass.States.Available(entityID) {
		if st := p.hass.States.Get(entityID); st != nil {
			if _, ok := st.Attributes.GetStr(AttrRestored); ok {
				return false, true
			}
		}
		exists = true
	}
	return exists, restored
}

func (p *Platform) getEntityDevice(e Entity, info *registry.DeviceInfo, configEntryID string, subentry *string) (*registry.DeviceEntry, error) {
	if reg, ok := e.(DeviceRegistrar); ok {
		return reg.RegisterDevice(configEntryID, subentry)
	}
	if info == nil || deviceInfoEmpty(info) {
		return e.EntityBase().DeviceEntry(), nil
	}
	i := *info
	if !i.ConfigSubentryID.IsSet() {
		i.ConfigSubentryID = registry.Set(subentry)
	}
	return p.m.reg.Devices.GetOrCreate(configEntryID, i)
}

func deviceInfoEmpty(i *registry.DeviceInfo) bool {
	return len(i.Connections) == 0 && len(i.Identifiers) == 0 &&
		!i.ConfigSubentryID.IsSet() && !i.ConfigurationURL.IsSet() && !i.DisabledBy.IsSet() &&
		!i.EntryType.IsSet() && !i.HWVersion.IsSet() && !i.Manufacturer.IsSet() &&
		!i.Model.IsSet() && !i.ModelID.IsSet() && !i.Name.IsSet() && !i.SerialNumber.IsSet() &&
		!i.SuggestedArea.IsSet() && !i.SWVersion.IsSet() && !i.ViaDeviceID.IsSet() &&
		i.Connections == nil && i.Identifiers == nil
}

func (p *Platform) checkDeviceAttach(info *registry.DeviceInfo, dev *registry.DeviceEntry, reason string) {
	if info == nil && dev == nil {
		return
	}
	p.log.Warn(fmt.Sprintf("Detected that integration '%s' attempts to attach a device to an entity %s. This will stop working in Home Assistant 2027.8.0", p.data.PlatformName, reason))
}

// props are the entity properties read while adding it, under its lock.
type props struct {
	name              Opt[*string]
	uniqueID          *string
	deviceInfo        *registry.DeviceInfo
	capabilities      *pyval.Dict
	enabledDefault    bool
	visibleDefault    bool
	entityCategory    *string
	hasEntityName     bool
	deviceClass       *string
	icon              *string
	supportedFeatures *int64
	translationKey    *string
	unitOfMeasurement *string
	suggestedObjectID *string
	initialOptions    func() *pyval.Dict
}

func (p *Platform) readProps(e Entity) props {
	b := e.EntityBase()
	b.attrMu.Lock()
	defer b.attrMu.Unlock()
	pr := props{
		name:              name(e, p.data),
		uniqueID:          e.UniqueID(),
		deviceInfo:        e.DeviceInfo(),
		capabilities:      e.CapabilityAttributes(),
		enabledDefault:    e.RegistryEnabledDefault(),
		visibleDefault:    e.RegistryVisibleDefault(),
		entityCategory:    e.EntityCategory(),
		hasEntityName:     e.HasEntityName(),
		deviceClass:       e.DeviceClass(),
		icon:              e.Icon(),
		supportedFeatures: e.SupportedFeatures(),
		translationKey:    e.TranslationKey(),
		unitOfMeasurement: e.UnitOfMeasurement(),
		suggestedObjectID: suggestedObjectID(e, p.data),
	}
	if io, ok := e.(InitialOptioner); ok {
		pr.initialOptions = func() *pyval.Dict {
			b.attrMu.Lock()
			defer b.attrMu.Unlock()
			return io.InitialEntityOptions()
		}
	}
	return pr
}

func (p *Platform) addEntity(ctx context.Context, e Entity, updateBeforeAdd bool, subentry *string) error {
	b := e.EntityBase()
	b.mu.Lock()
	if b.pstate != notAdded {
		id := b.entityID
		b.mu.Unlock()
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Entity '%s' cannot be added a second time to an entity platform", noneIfEmpty(id))}
	}
	b.platform = p
	b.sem = p.parallelSem()
	b.pstate = adding
	b.mu.Unlock()

	restored, ok, err := p.addEntityImpl(ctx, e, updateBeforeAdd, subentry)
	if err != nil {
		b.abortAdd()
		return err
	}
	if !ok {
		return nil
	}
	id := b.EntityID()
	p.mu.Lock()
	if _, exists := p.entities[id]; exists {
		p.mu.Unlock()
		b.abortAdd()
		return nil
	}
	p.entities[id] = e
	p.mu.Unlock()
	p.m.mu.Lock()
	p.m.seq++
	seq := p.m.seq
	p.m.domainEntities[p.data.Domain][id] = e
	p.m.domainPlatforms[[2]string{p.data.Domain, p.data.PlatformName}][id] = e
	p.m.mu.Unlock()
	b.mu.Lock()
	b.seq = seq
	b.mu.Unlock()
	if !restored {
		_ = p.hass.States.Reserve(id)
	}
	b.OnRemove(func() {
		cur := b.EntityID()
		p.mu.Lock()
		delete(p.entities, cur)
		p.mu.Unlock()
		p.m.mu.Lock()
		delete(p.m.domainEntities[p.data.Domain], cur)
		delete(p.m.domainPlatforms[[2]string{p.data.Domain, p.data.PlatformName}], cur)
		p.m.mu.Unlock()
	})

	if err := b.finishAdd(ctx, e); err != nil {
		b.internalWillRemove()
		if !restored {
			p.hass.States.Remove(id, nil)
		}
		b.abortAdd()
		return err
	}
	return nil
}

func noneIfEmpty(s string) string {
	if s == "" {
		return "None"
	}
	return s
}

// addEntityImpl is _async_add_entity_impl. ok is false when the entity was
// rejected (and already aborted).
func (p *Platform) addEntityImpl(ctx context.Context, e Entity, updateBeforeAdd bool, subentry *string) (restored, ok bool, err error) {
	b := e.EntityBase()
	b.mu.Lock()
	b.self = e
	b.mu.Unlock()
	if pa, isPA := e.(PreparingToAdd); isPA {
		if err := pa.PrepareToAddToHass(ctx); err != nil {
			return false, false, err
		}
	}
	reject := func() (bool, bool, error) {
		b.abortAdd()
		return false, false, nil
	}
	if updateBeforeAdd {
		if err := DeviceUpdate(ctx, e, false); err != nil {
			p.log.Error(fmt.Sprintf("%s: Error on device update!", p.data.PlatformName), "error", err)
			return reject()
		}
	}
	pr := p.readProps(e)
	entityName, _ := pr.name.Get()
	domain := p.data.Domain
	platformName := p.data.PlatformName
	er := p.m.reg.Entities

	b.mu.Lock()
	if !b.suggestedSet {
		b.suggestedSet = true
		if b.entityID != "" {
			id := b.entityID
			if !core.ValidEntityID(id) {
				if pr.uniqueID == nil {
					b.mu.Unlock()
					return false, false, &core.HomeAssistantError{Msg: "Invalid entity ID: " + id}
				}
				p.log.Warn(fmt.Sprintf("Detected that integration '%s' sets an invalid entity ID: '%s'. In most cases, entities should not set entity_id, but if they do, it should be a valid entity ID. This will stop working in Home Assistant 2027.2.0", platformName, id))
			}
			d, obj, valid := splitEntityID(id)
			if !valid {
				b.mu.Unlock()
				return false, false, &core.HomeAssistantError{Msg: "Invalid entity ID: " + id}
			}
			b.suggestedObjectID = &obj
			if d != domain {
				p.log.Warn(fmt.Sprintf("Detected that integration '%s' sets an entity ID with wrong domain: '%s'. Expected domain is '%s'. This will stop working in Home Assistant 2027.5.0", platformName, id, domain))
			}
		}
	}
	internalSuggested := b.suggestedObjectID
	presetID := b.entityID
	b.mu.Unlock()

	if pr.uniqueID != nil {
		uid := *pr.uniqueID
		registered := er.GetEntityID(domain, platformName, uid)
		if registered != "" {
			if exists, _ := p.entityIDAlreadyExists(registered); exists {
				b.mu.Lock()
				b.registryEntry = nil
				b.mu.Unlock()
				msg := fmt.Sprintf("Platform %s does not generate unique IDs. ", platformName)
				if presetID != "" {
					msg += fmt.Sprintf("ID %s is already used by %s - ignoring %s", uid, registered, presetID)
				} else {
					msg += fmt.Sprintf("ID %s already exists - ignoring %s", uid, registered)
				}
				p.log.Error(msg)
				return reject()
			}
		}
		var device *registry.DeviceEntry
		if ce := p.opts.ConfigEntry; ce != nil {
			d, err := p.getEntityDevice(e, pr.deviceInfo, ce.EntryID, subentry)
			if err != nil {
				p.log.Error(fmt.Sprintf("%s: Not adding entity, error adding device: %s", platformName, err))
				return reject()
			}
			device = d
		} else {
			p.checkDeviceAttach(pr.deviceInfo, b.DeviceEntry(), "without a config entry")
		}
		b.SetDeviceEntry(device)

		suggested, base := deriveObjectIDs(internalSuggested, pr, p, nil)

		var disabledBy Opt[*string]
		if !pr.enabledDefault {
			disabledBy = Str(registry.EntityDisabledIntegration)
		}
		var hiddenBy *string
		if !pr.visibleDefault {
			hiddenBy = new(registry.EntityHiddenIntegration)
		}
		if ce := p.opts.ConfigEntry; !disabledBy.IsSet() && registered == "" && ce != nil &&
			!entityLimitExemptDomains[ce.Domain] && p.enabledCount(ce.EntryID) >= MaxEnabledEntitiesPerConfigEntry {
			p.mu.Lock()
			warn := !p.limitWarned
			p.limitWarned = true
			p.mu.Unlock()
			if warn {
				p.log.Warn(fmt.Sprintf("Reached the maximum of %d enabled entities for config entry %s; not adding more entities for integration %s until existing entities are removed or disabled", MaxEnabledEntitiesPerConfigEntry, ce.EntryID, platformName))
			}
			return reject()
		}
		var ceID *string
		if ce := p.opts.ConfigEntry; ce != nil {
			ceID = &ce.EntryID
		}
		var devID *string
		if device != nil {
			devID = &device.ID
		}
		entry, err := er.GetOrCreate(domain, platformName, uid, registry.EntityCreate{
			Capabilities:        registry.Set(pr.capabilities),
			ConfigEntryID:       registry.Set(ceID),
			ConfigSubentryID:    registry.Set(subentry),
			DeviceID:            registry.Set(devID),
			DisabledBy:          disabledBy,
			EntityCategory:      registry.Set(pr.entityCategory),
			GetInitialOptions:   pr.initialOptions,
			HasEntityName:       registry.Set(pr.hasEntityName),
			HiddenBy:            hiddenBy,
			ObjectIDBase:        registry.Set(base),
			OriginalDeviceClass: registry.Set(pr.deviceClass),
			OriginalIcon:        registry.Set(pr.icon),
			OriginalName:        registry.Set(entityName),
			SuggestedObjectID:   registry.Set(suggested),
			SupportedFeatures:   registry.Set(pr.supportedFeatures),
			TranslationKey:      registry.Set(pr.translationKey),
			UnitOfMeasurement:   registry.Set(pr.unitOfMeasurement),
		})
		if err != nil {
			n := presetID
			if entityName != nil && *entityName != "" {
				n = *entityName
			}
			p.log.Error(fmt.Sprintf("%s: Not adding entity %s, entity registry error: %s", platformName, noneIfEmpty(n), err))
			return reject()
		}
		b.mu.Lock()
		b.registryEntry = entry
		b.entityID = entry.EntityID
		b.mu.Unlock()
	} else {
		p.checkDeviceAttach(pr.deviceInfo, b.DeviceEntry(), "without a unique ID")
		b.SetDeviceEntry(nil)
		if presetID == "" || er.IsRegistered(presetID) {
			fallback := DeviceDefaultName
			s, base := deriveObjectIDs(internalSuggested, pr, p, &fallback)
			obj := s
			if obj == nil {
				obj = base
			}
			id, err := er.GetAvailableEntityID(domain, *obj, "", nil)
			if err != nil {
				return false, false, err
			}
			b.SetEntityID(id)
		}
	}

	id := b.EntityID()
	exists, restored := p.entityIDAlreadyExists(id)
	if exists {
		p.log.Error("Entity id already exists - ignoring: " + id)
		return reject()
	}
	if entry := b.RegistryEntry(); entry != nil && entry.Disabled() {
		n := fmt.Sprintf("\"%s %s\"", platformName, *pr.uniqueID)
		if entityName != nil && *entityName != "" {
			n = *entityName
		}
		if entry.Name != nil && *entry.Name != "" {
			n = *entry.Name
		}
		p.log.Debug(fmt.Sprintf("Not adding entity %s because it's disabled", n))
		return reject()
	}
	return restored, true, nil
}

func (p *Platform) enabledCount(configEntryID string) int {
	n := 0
	for _, e := range p.m.reg.Entities.ForConfigEntry(configEntryID) {
		if !e.Disabled() {
			n++
		}
	}
	return n
}

// deriveObjectIDs is _async_derive_object_ids.
func deriveObjectIDs(internalSuggested *string, pr props, p *Platform, fallback *string) (suggested, base *string) {
	isBase := true
	var obj *string
	if internalSuggested != nil {
		isBase = false
		obj = internalSuggested
	} else {
		obj = pr.suggestedObjectID
	}
	if (obj == nil || *obj == "") && fallback != nil {
		obj = fallback
	}
	if ns := p.opts.EntityNamespace; ns != nil {
		isBase = false
		if pr.uniqueID != nil && (obj == nil || *obj == "") {
			obj = new(p.data.PlatformName + "_" + *pr.uniqueID)
		}
		s := *ns + " " + pyval.Str(pyval.Ptr(obj))
		obj = &s
	}
	if isBase {
		return nil, obj
	}
	return obj, nil
}

func (b *Base) abortAdd() {
	b.mu.Lock()
	b.pstate = removed
	b.mu.Unlock()
	b.callOnRemove()
	b.mu.Lock()
	b.platform = nil
	b.sem = nil
	b.mu.Unlock()
}

// finishAdd is add_to_platform_finish.
func (b *Base) finishAdd(ctx context.Context, e Entity) error {
	b.internalAddedToHass()
	b.restoreAdded(e)
	if a, ok := e.(AddedToHass); ok {
		if err := a.AddedToHass(ctx); err != nil {
			return err
		}
	}
	b.mu.Lock()
	b.pstate = added
	b.mu.Unlock()
	// A state property raising fails the add (add_to_platform_finish).
	return WriteStateErr(e)
}

func (b *Base) internalAddedToHass() {
	b.mu.Lock()
	p, id, entry := b.platform, b.entityID, b.registryEntry
	b.mu.Unlock()
	src := Source{Domain: p.data.PlatformName}
	if ce := p.opts.ConfigEntry; ce != nil {
		src.ConfigEntry = ce.EntryID
	}
	p.m.mu.Lock()
	p.m.sourceSeq++
	src.added = p.m.sourceSeq
	p.m.sources[id] = src
	p.m.mu.Unlock()
	if entry != nil {
		b.subscribeRegistryUpdates()
		b.subscribeDeviceUpdates()
	}
}

func (b *Base) internalWillRemove() {
	b.mu.Lock()
	p, id := b.platform, b.entityID
	b.mu.Unlock()
	if p != nil {
		p.m.mu.Lock()
		delete(p.m.sources, id)
		p.m.mu.Unlock()
	}
}

func (b *Base) subscribeRegistryUpdates() {
	b.mu.Lock()
	if b.pstate == removed || b.removing != nil {
		b.mu.Unlock()
		return
	}
	p, id, old := b.platform, b.entityID, b.unsubRegistry
	b.unsubRegistry = nil
	b.mu.Unlock()
	if old != nil {
		old()
	}
	unsub := p.m.track(p.m.regTrack, id, b)
	b.mu.Lock()
	if b.pstate == removed || b.removing != nil {
		b.mu.Unlock()
		unsub()
		return
	}
	prev := b.unsubRegistry
	b.unsubRegistry = unsub
	b.mu.Unlock()
	if prev != nil {
		prev()
	}
	if prev == nil && old == nil {
		b.OnRemove(func() {
			b.mu.Lock()
			u := b.unsubRegistry
			b.unsubRegistry = nil
			b.mu.Unlock()
			if u != nil {
				u()
			}
		})
	}
}

func (b *Base) subscribeDeviceUpdates() {
	b.mu.Lock()
	if b.pstate == removed || b.removing != nil {
		b.mu.Unlock()
		return
	}
	p, entry, old := b.platform, b.registryEntry, b.unsubDevice
	b.unsubDevice = nil
	b.mu.Unlock()
	if old != nil {
		old()
	}
	if entry == nil || entry.DeviceID == nil {
		return
	}
	unsub := p.m.track(p.m.devTrack, *entry.DeviceID, b)
	b.mu.Lock()
	if b.pstate == removed || b.removing != nil {
		b.mu.Unlock()
		unsub()
		return
	}
	prev := b.unsubDevice
	b.unsubDevice = unsub
	b.mu.Unlock()
	if prev != nil {
		prev()
	}
	if prev == nil && old == nil {
		b.OnRemove(func() {
			b.mu.Lock()
			u := b.unsubDevice
			b.unsubDevice = nil
			b.mu.Unlock()
			if u != nil {
				u()
			}
		})
	}
}

// Remove removes the entity from Home Assistant (async_remove). Unless
// force is set, an entity whose enabled registry entry remains gets the
// "restored" unavailable state; otherwise its state is removed.
func Remove(ctx context.Context, e Entity, force bool) {
	b := e.EntityBase()
	b.mu.Lock()
	if ch := b.removing; ch != nil {
		b.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
		}
		return
	}
	ch := make(chan struct{})
	b.removing = ch
	b.pstate = removed
	b.mu.Unlock()
	defer close(ch)

	b.callOnRemove()
	b.restoreWillRemove(e)
	b.internalWillRemove()
	if w, ok := e.(WillRemoveFromHass); ok {
		w.WillRemoveFromHass(ctx)
	}
	b.mu.Lock()
	p, entry, gone, id, c := b.platform, b.registryEntry, b.removedFromRegistry, b.entityID, b.ctx
	b.mu.Unlock()
	if p == nil {
		return
	}
	if !force && entry != nil && !entry.Disabled() && !gone {
		p.m.WriteUnavailableState(entry)
	} else {
		p.hass.States.Remove(id, c)
	}
}

// registryUpdated is _async_registry_updated + _async_process_registry_update_or_remove.
func (b *Base) registryUpdated(ev *core.Event) {
	action := ev.Data.Str("action")
	isRemove := action == "remove"
	b.mu.Lock()
	b.removedFromRegistry = isRemove
	p := b.platform
	b.mu.Unlock()
	if p == nil || (action != "update" && !isRemove) {
		return
	}
	e := p.Entity(b.EntityID())
	if e == nil || e.EntityBase() != b {
		return
	}
	ctx := context.Background()
	if isRemove {
		if r, ok := e.(RemovedFromRegistry); ok {
			r.RemovedFromRegistry(ctx)
		}
		b.mu.Lock()
		b.registryEntry = nil
		b.mu.Unlock()
		Remove(ctx, e, false)
		return
	}
	if changed(ev.Data, "name") || changed(ev.Data, "has_entity_name") || changed(ev.Data, "device_id") {
		b.mu.Lock()
		b.friendlyCache = nil
		b.mu.Unlock()
	}
	entry := p.m.reg.Entities.Get(ev.Data.Str("entity_id"))
	if entry == nil {
		return
	}
	b.mu.Lock()
	old := b.registryEntry
	b.registryEntry = entry
	b.mu.Unlock()
	if changed(ev.Data, "device_id") {
		b.subscribeDeviceUpdates()
	}
	var dev *registry.DeviceEntry
	if entry.DeviceID != nil {
		dev = p.m.reg.Devices.Get(*entry.DeviceID)
	}
	b.SetDeviceEntry(dev)
	if entry.Disabled() {
		Remove(ctx, e, false)
		return
	}
	if old == nil || entry.EntityID == old.EntityID {
		if r, ok := e.(RegistryEntryUpdated); ok {
			r.RegistryEntryUpdated()
		}
		WriteState(e)
		return
	}
	oldID := old.EntityID
	p.hass.States.Remove(oldID, ev.Context)
	b.SetEntityID(entry.EntityID)
	p.moveEntity(oldID, entry.EntityID)
	p.m.restore.entityMoved(e, oldID, entry.EntityID)
	b.subscribeRegistryUpdates()
	if r, ok := e.(RegistryEntryUpdated); ok {
		r.RegistryEntryUpdated()
	}
	if c, ok := e.(IDChanged); ok {
		p.m.safe(fmt.Sprintf("entity_id change of %s from %s", entry.EntityID, oldID), func() { c.EntityIDChanged(oldID) })
	}
	if p.hass.States.Get(entry.EntityID) == nil {
		WriteState(e)
	}
}

// moveEntity is async_move_entity plus the entity_sources move.
func (p *Platform) moveEntity(oldID, newID string) {
	p.mu.Lock()
	if e, ok := p.entities[oldID]; ok {
		delete(p.entities, oldID)
		p.entities[newID] = e
	}
	p.mu.Unlock()
	m := p.m
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.sources[oldID]; ok {
		delete(m.sources, oldID)
		m.sourceSeq++
		s.added = m.sourceSeq // pop and insert: the moved entry goes last
		m.sources[newID] = s
	}
	for _, idx := range []map[string]Entity{m.domainEntities[p.data.Domain], m.domainPlatforms[[2]string{p.data.Domain, p.data.PlatformName}]} {
		if e, ok := idx[oldID]; ok {
			delete(idx, oldID)
			idx[newID] = e
		}
	}
}

// deviceRegistryUpdated is _async_device_registry_updated.
func (b *Base) deviceRegistryUpdated(ev *core.Event) {
	if ev.Data.Str("action") != "update" {
		return
	}
	if !changed(ev.Data, "name") && !changed(ev.Data, "name_by_user") {
		return
	}
	b.mu.Lock()
	p := b.platform
	b.friendlyCache = nil
	b.mu.Unlock()
	if p == nil {
		return
	}
	b.SetDeviceEntry(p.m.reg.Devices.Get(ev.Data.Str("device_id")))
	if e := p.Entity(b.EntityID()); e != nil && e.EntityBase() == b {
		WriteState(e)
	}
}

// RemoveEntity removes one of the platform's entities (async_remove_entity).
func (p *Platform) RemoveEntity(ctx context.Context, entityID string) {
	e := p.Entity(entityID)
	if e == nil {
		return
	}
	Remove(ctx, e, false)
	p.mu.Lock()
	polling := p.pollCancel != nil
	p.mu.Unlock()
	if polling && !slices.ContainsFunc(p.Entities(), shouldPoll) {
		p.StopPolling()
	}
}

// Reset removes all entities and stops polling (async_reset).
func (p *Platform) Reset(ctx context.Context) {
	p.mu.Lock()
	p.limitWarned = false
	p.mu.Unlock()
	entities := p.Entities()
	for _, e := range entities {
		Remove(ctx, e, false)
	}
	p.StopPolling()
}

// Destroy resets the platform and unregisters it (async_destroy).
func (p *Platform) Destroy(ctx context.Context) {
	p.Reset(ctx)
	m := p.m
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.platforms[p.data.PlatformName]
	if i := slices.Index(l, p); i >= 0 {
		m.platforms[p.data.PlatformName] = slices.Delete(slices.Clone(l), i, i+1)
	}
}

// Manager returns the manager the platform belongs to (entities reach the
// registries and the instance through it).
func (p *Platform) Manager() *Manager { return p.m }
