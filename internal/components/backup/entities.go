package backup

import (
	"context"
	"log/slog"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/compat"
	eventcomp "github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

const (
	serviceCreate          = "create"
	serviceCreateAutomatic = "create_automatic"

	attrBackupStage  = "backup_stage"
	attrFailedReason = "failed_reason"
)

// SetupOptions configures the full backup integration setup in bootstrap.
type SetupOptions struct {
	Hass                  *core.Hass
	ConfigDir             string
	HAVersion             string
	InstanceID            string
	Recorder              RecorderLocker
	Registries            *registry.Registries
	ConfigEntries         *configentries.Manager
	Auth                  *auth.Manager
	HTTP                  *httpapi.Server
	WS                    *wsapi.API
	IsOnboarded           func() bool
	OnRestart             func()
	Log                   *slog.Logger
	DisableScheduleJitter bool
	RegisterConfigEntry   bool
}

// Setup loads backup manager state/config, registers HTTP/onboarding/WS endpoints,
// backup services, config entry integration + sensor/event platforms, and returns
// the live *Manager.
func Setup(o SetupOptions) (*Manager, error) {
	var issues *registry.IssueRegistry
	if o.Registries != nil {
		issues = o.Registries.Issues
	}
	haVer := o.HAVersion
	if haVer == "" {
		haVer = compat.HAVersion
	}
	m := NewManager(ManagerOptions{
		Hass:                  o.Hass,
		ConfigDir:             o.ConfigDir,
		HAVersion:             haVer,
		InstanceID:            o.InstanceID,
		Recorder:              o.Recorder,
		Issues:                issues,
		Log:                   o.Log,
		OnRestart:             o.OnRestart,
		DisableScheduleJitter: o.DisableScheduleJitter,
	})
	if err := m.Load(); err != nil {
		return nil, err
	}

	if o.Hass != nil {
		o.Hass.OnFinalWrite(func(context.Context) {
			m.Stop()
		})
	}

	RegisterWebSocketCommands(m, o.WS)
	if err := RegisterHTTPViews(m, o.HTTP); err != nil {
		return nil, err
	}
	if err := RegisterOnboardingViews(m, o.HTTP, o.IsOnboarded); err != nil {
		return nil, err
	}
	if o.RegisterConfigEntry {
		registerServices(m, o.Hass, o.Auth)
		registerConfigEntry(m, o.ConfigEntries)
	}

	return m, nil
}

func registerServices(m *Manager, h *core.Hass, am *auth.Manager) {
	reg := func(service string, fn func(context.Context, *core.ServiceCall) error) {
		if am != nil {
			am.RegisterAdminService(Domain, service, nil, func(call *core.ServiceCall) error {
				return fn(context.Background(), call)
			})
			return
		}
		if h != nil {
			h.Services.Register(Domain, service, &core.Service{
				Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
					return nil, fn(ctx, call)
				},
			})
		}
	}
	reg(serviceCreate, func(ctx context.Context, _ *core.ServiceCall) error {
		_, err := m.CreateBackup(ctx, CreateBackupParams{
			AgentIDs:             []string{LocalAgentID},
			IncludeDatabase:      true,
			IncludeHomeAssistant: true,
		})
		return err
	})
	reg(serviceCreateAutomatic, func(ctx context.Context, _ *core.ServiceCall) error {
		_, err := m.CreateAutomaticBackup(ctx)
		return err
	})
}

func registerConfigEntry(m *Manager, ce *configentries.Manager) {
	if ce == nil {
		return
	}
	var mu sync.Mutex
	runtimes := map[string]*entryRuntime{}

	ce.Register(&configentries.Integration{
		Domain:            Domain,
		SingleConfigEntry: true,
		Flow: &configentries.Flow{
			Version: 1,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return flow.Steps{configentries.SourceSystem: func(*pyval.Dict) (*flow.Result, error) {
					return cf.CreateEntry(configentries.ConfigEntryOpts{Title: "Backup", Data: pyval.NewDict()})
				}}
			},
		},
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			rt := newEntryRuntime(m)
			mu.Lock()
			runtimes[entry.EntryID] = rt
			mu.Unlock()
			if err := ce.ForwardSetups(ctx, entry, []string{sensor.Domain, eventcomp.Domain}); err != nil {
				mu.Lock()
				delete(runtimes, entry.EntryID)
				mu.Unlock()
				rt.close()
				return err
			}
			return nil
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			ok := ce.UnloadPlatforms(ctx, entry, []string{sensor.Domain, eventcomp.Domain})
			mu.Lock()
			rt := runtimes[entry.EntryID]
			delete(runtimes, entry.EntryID)
			mu.Unlock()
			if rt != nil {
				rt.close()
			}
			if !ok {
				return ErrBackupManager
			}
			return nil
		},
		Platforms: map[string]configentries.PlatformSetup{
			sensor.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				mu.Lock()
				rt := runtimes[entry.EntryID]
				mu.Unlock()
				if rt == nil {
					return nil
				}
				return rt.setupSensors(ctx, p)
			},
			eventcomp.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				mu.Lock()
				rt := runtimes[entry.EntryID]
				mu.Unlock()
				if rt == nil {
					return nil
				}
				return rt.setupEvents(ctx, p)
			},
		},
	})
	ce.CreateDiscoveryFlow(Domain, pyval.DictOf("source", configentries.SourceSystem), pyval.NewDict())
}

func backupDeviceInfo(haVersion string) *registry.DeviceInfo {
	return &registry.DeviceInfo{
		Identifiers:  [][2]string{{Domain, "backup_manager"}},
		Manufacturer: registry.Set(new("Home Assistant")),
		Model:        registry.Set(new("Home Assistant Backup")),
		SWVersion:    registry.Set(new(haVersion)),
		Name:         registry.Set(new("Backup")),
		EntryType:    registry.Set(new("service")),
	}
}

type entryRuntime struct {
	m          *Manager
	mu         sync.Mutex
	sensors    []*backupSensor
	eventEnt   *automaticBackupEventEntity
	unsubState func()
	unsubPlat  func()
}

func newEntryRuntime(m *Manager) *entryRuntime {
	rt := &entryRuntime{m: m}
	rt.unsubState = m.SubscribeEvents(func(ev ManagerEvent) {
		if ev.ManagerState == StateCreateBackup && ev.AgentID == nil && ev.State != nil {
			rt.mu.Lock()
			evEnt := rt.eventEnt
			rt.mu.Unlock()
			if evEnt != nil {
				evEnt.handleCreateEvent(ev)
			}
		}
		rt.refreshSensors()
	})
	rt.unsubPlat = m.SubscribePlatformEvents(func() {
		rt.refreshSensors()
	})
	return rt
}

func (rt *entryRuntime) close() {
	if rt.unsubState != nil {
		rt.unsubState()
	}
	if rt.unsubPlat != nil {
		rt.unsubPlat()
	}
}

func (rt *entryRuntime) refreshSensors() {
	rt.mu.Lock()
	list := append([]*backupSensor(nil), rt.sensors...)
	rt.mu.Unlock()
	for _, s := range list {
		s.refresh()
	}
}

func (rt *entryRuntime) setupSensors(ctx context.Context, p *entity.Platform) error {
	specs := []backupSensorSpec{
		{
			key:            "backup_manager_state",
			translationKey: "backup_manager_state",
			deviceClass:    sensor.DeviceClassEnum,
			options: []string{
				string(StateIdle), string(StateCreateBackup), string(StateBlocked),
				string(StateReceiveBackup), string(StateRestoreBackup),
			},
			valueFn: func(m *Manager) any { return string(m.State()) },
		},
		{
			key:            "next_scheduled_automatic_backup",
			translationKey: "next_scheduled_automatic_backup",
			deviceClass:    sensor.DeviceClassTimestamp,
			valueFn: func(m *Manager) any {
				nextStr, _ := m.NextAutomaticBackup()
				return timestampOrNil(nextStr)
			},
		},
		{
			key:            "last_successful_automatic_backup",
			translationKey: "last_successful_automatic_backup",
			deviceClass:    sensor.DeviceClassTimestamp,
			valueFn: func(m *Manager) any {
				return timestampOrNil(m.Config.Data().LastCompletedAutomaticBackup)
			},
		},
		{
			key:            "last_attempted_automatic_backup",
			translationKey: "last_attempted_automatic_backup",
			deviceClass:    sensor.DeviceClassTimestamp,
			valueFn: func(m *Manager) any {
				return timestampOrNil(m.Config.Data().LastAttemptedAutomaticBackup)
			},
		},
		{
			key:            "last_successful_automatic_backup_size",
			translationKey: "last_successful_automatic_backup_size",
			deviceClass:    sensor.DeviceClassDataSize,
			stateClass:     sensor.StateClassMeasurement,
			nativeUnit:     "B",
			suggestedUnit:  "MiB",
			precision:      new(0),
			valueFn: func(m *Manager) any {
				sz := m.Config.Data().LastCompletedAutomaticBackupSize
				if sz == nil {
					return nil
				}
				return *sz
			},
		},
	}

	ents := make([]entity.Entity, 0, len(specs))
	sensors := make([]*backupSensor, 0, len(specs))
	for _, sp := range specs {
		s := newBackupSensor(rt.m, sp)
		ents = append(ents, s)
		sensors = append(sensors, s)
	}
	if err := p.AddEntities(ctx, ents, false, nil); err != nil {
		return err
	}
	rt.mu.Lock()
	rt.sensors = append(rt.sensors, sensors...)
	rt.mu.Unlock()
	return nil
}

func (rt *entryRuntime) setupEvents(ctx context.Context, p *entity.Platform) error {
	evEnt := newAutomaticBackupEventEntity(rt.m)
	if err := p.AddEntities(ctx, []entity.Entity{evEnt}, false, nil); err != nil {
		return err
	}
	rt.mu.Lock()
	rt.eventEnt = evEnt
	rt.mu.Unlock()
	return nil
}

func timestampOrNil(raw *string) any {
	if raw == nil || *raw == "" {
		return nil
	}
	if dt, ok := dtutil.ParseDatetime(*raw); ok {
		return dt
	}
	return nil
}

type backupSensorSpec struct {
	key            string
	translationKey string
	deviceClass    string
	stateClass     string
	options        []string
	nativeUnit     string
	suggestedUnit  string
	precision      *int
	valueFn        func(*Manager) any
}

type backupSensor struct {
	sensor.Entity
	m    *Manager
	spec backupSensorSpec
}

func newBackupSensor(m *Manager, spec backupSensorSpec) *backupSensor {
	s := &backupSensor{m: m, spec: spec}
	s.Attr.HasEntityName = entity.Set(true)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.DeviceInfo = backupDeviceInfo(m.haVersion)
	desc := &sensor.Description{
		Key:            spec.key,
		TranslationKey: new(spec.translationKey),
		DeviceClass:    new(spec.deviceClass),
	}
	if len(spec.options) > 0 {
		desc.Options = spec.options
	}
	if spec.stateClass != "" {
		sc := spec.stateClass
		desc.StateClass = &sc
	}
	if spec.nativeUnit != "" {
		u := spec.nativeUnit
		desc.NativeUnitOfMeasurement = &u
	}
	if spec.suggestedUnit != "" {
		u := spec.suggestedUnit
		desc.SuggestedUnitOfMeasurement = &u
	}
	if spec.precision != nil {
		p := *spec.precision
		desc.SuggestedDisplayPrecision = &p
	}
	s.SetDescription(desc)
	s.Attr.UniqueID = new(spec.key)
	s.AttrNativeValue = spec.valueFn(m)
	return s
}

func (s *backupSensor) refresh() {
	s.Mutate(func() {
		s.AttrNativeValue = s.spec.valueFn(s.m)
	})
	entity.WriteState(s)
}

type automaticBackupEventEntity struct {
	eventcomp.Entity
	m *Manager
}

func newAutomaticBackupEventEntity(m *Manager) *automaticBackupEventEntity {
	e := &automaticBackupEventEntity{m: m}
	e.Attr.HasEntityName = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	e.Attr.DeviceInfo = backupDeviceInfo(m.haVersion)
	e.Attr.UniqueID = new("automatic_backup_event")
	e.Attr.TranslationKey = entity.Set(new("automatic_backup_event"))
	e.AttrEventTypes = []string{
		string(CreateStateCompleted),
		string(CreateStateFailed),
		string(CreateStateInProgress),
	}
	return e
}

func (e *automaticBackupEventEntity) handleCreateEvent(ev ManagerEvent) {
	if ev.State == nil {
		return
	}
	attrs := pyval.DictOf(
		attrBackupStage, pyval.Ptr(ev.Stage),
		attrFailedReason, pyval.Ptr(ev.Reason),
	)
	e.Mutate(func() {
		_ = e.TriggerEvent(*ev.State, attrs)
	})
	entity.WriteState(e)
}
