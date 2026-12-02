// Package sun implements the Home Assistant Sun integration: the sun.sun
// entity, its diagnostic sensor and binary_sensor entities, and its single-
// entry config flow (auto-created when default_config: or sun: is configured).
package sun

import (
	"context"
	"math"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	sunmath "github.com/gonzalop/hago/internal/sun"
)

const (
	// Domain is the sun integration domain.
	Domain = "sun"

	// EntityID is the primary sun entity ID.
	EntityID = "sun.sun"

	// DefaultName is the default config entry title and entity name.
	DefaultName = "Sun"

	// StateAboveHorizon is the sun.sun state when the sun is above the horizon.
	StateAboveHorizon = "above_horizon"
	// StateBelowHorizon is the sun.sun state when the sun is below the horizon.
	StateBelowHorizon = "below_horizon"

	elevationHorizon      = -0.833
	elevationCivil        = -6.0
	elevationNautical     = -12.0
	elevationAstronomical = -18.0
	elevationSmallDay     = 10.0

	phaseNight                = "night"
	phaseAstronomicalTwilight = "astronomical_twilight"
	phaseNauticalTwilight     = "nautical_twilight"
	phaseTwilight             = "twilight"
	phaseSmallDay             = "small_day"
	phaseDay                  = "day"
)

var phaseUpdates = map[string]time.Duration{
	phaseNight:                20 * time.Minute,
	phaseAstronomicalTwilight: 8 * time.Minute,
	phaseNauticalTwilight:     4 * time.Minute,
	phaseTwilight:             2 * time.Minute,
	phaseSmallDay:             2 * time.Minute,
	phaseDay:                  4 * time.Minute,
}

// Options configures the sun integration in bootstrap.
type Options struct {
	Hass          *core.Hass
	Config        *coreconfig.Config
	ConfigEntries *configentries.Manager
	AutoCreate    bool
}

// Register wires the sun config flow, config entry setup/unload, and platforms.
func Register(o Options) {
	if o.ConfigEntries == nil {
		return
	}
	ce := o.ConfigEntries

	var mu sync.Mutex
	runtimes := map[string]*sunRuntime{}

	ce.Register(&configentries.Integration{
		Domain:            Domain,
		SingleConfigEntry: true,
		Flow: &configentries.Flow{
			Version: 1,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return flow.Steps{
					configentries.SourceImport: func(*pyval.Dict) (*flow.Result, error) {
						return cf.CreateEntry(configentries.ConfigEntryOpts{Title: DefaultName, Data: pyval.NewDict()})
					},
					configentries.SourceUser: func(userInput *pyval.Dict) (*flow.Result, error) {
						if userInput != nil {
							return cf.CreateEntry(configentries.ConfigEntryOpts{Title: DefaultName, Data: pyval.NewDict()})
						}
						return cf.ShowForm(flow.FormOpts{StepID: configentries.SourceUser}), nil
					},
				}
			},
		},
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			rt := newSunRuntime(o.Hass, o.Config, entry.EntryID)
			mu.Lock()
			runtimes[entry.EntryID] = rt
			mu.Unlock()
			rt.start()
			return ce.ForwardSetups(ctx, entry, []string{sensor.Domain, binarysensor.Domain})
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, entry, []string{sensor.Domain, binarysensor.Domain})
			mu.Lock()
			rt := runtimes[entry.EntryID]
			delete(runtimes, entry.EntryID)
			mu.Unlock()
			if rt != nil {
				rt.stop()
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
			binarysensor.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				mu.Lock()
				rt := runtimes[entry.EntryID]
				mu.Unlock()
				if rt == nil {
					return nil
				}
				return rt.setupBinarySensors(ctx, p)
			},
		},
	})

	if o.AutoCreate && len(ce.Entries(Domain, false, false)) == 0 {
		ce.CreateDiscoveryFlow(Domain, pyval.DictOf("source", configentries.SourceImport), pyval.NewDict())
	}
}

type sunRuntime struct {
	hass    *core.Hass
	cfg     *coreconfig.Config
	entryID string

	mu             sync.Mutex
	observer       sunmath.Observer
	loc            *time.Location
	phase          string
	nextDawn       time.Time
	nextDusk       time.Time
	nextMidnight   time.Time
	nextNoon       time.Time
	nextRising     time.Time
	nextSetting    time.Time
	nextChange     time.Time
	solarElevation float64
	solarAzimuth   float64
	rising         bool

	unsubConfig  func()
	eventsTimer  func()
	posTimer     func()
	sensors      []*sunSensor
	binarySensor *sunBinarySensor
	stopped      bool
}

func newSunRuntime(h *core.Hass, cfg *coreconfig.Config, entryID string) *sunRuntime {
	return &sunRuntime{
		hass:    h,
		cfg:     cfg,
		entryID: entryID,
		loc:     time.UTC,
	}
}

func (rt *sunRuntime) start() {
	rt.updateLocation(true)
	unsub, _ := rt.hass.Bus.Listen(core.EventCoreConfigUpdate, func(*core.Event) {
		rt.updateLocation(false)
	}, nil)
	rt.mu.Lock()
	rt.unsubConfig = unsub
	rt.mu.Unlock()
}

func (rt *sunRuntime) stop() {
	rt.mu.Lock()
	rt.stopped = true
	unsub := rt.unsubConfig
	evTimer := rt.eventsTimer
	posTimer := rt.posTimer
	rt.unsubConfig = nil
	rt.eventsTimer = nil
	rt.posTimer = nil
	rt.mu.Unlock()

	if unsub != nil {
		unsub()
	}
	if evTimer != nil {
		evTimer()
	}
	if posTimer != nil {
		posTimer()
	}
	rt.hass.States.Remove(EntityID, nil)
}

func (rt *sunRuntime) currentObserver() (sunmath.Observer, *time.Location) {
	var lat, lon, elev float64
	loc := time.UTC
	if rt.cfg != nil {
		lat, lon = rt.cfg.Location()
		elev = rt.cfg.Elevation()
		if tz := rt.cfg.TimeZone(); tz != "" {
			if l, err := time.LoadLocation(tz); err == nil {
				loc = l
			}
		}
	}
	return sunmath.Observer{Latitude: lat, Longitude: lon, Elevation: elev}, loc
}

func (rt *sunRuntime) updateLocation(initial bool) {
	obs, loc := rt.currentObserver()
	rt.mu.Lock()
	if rt.stopped {
		rt.mu.Unlock()
		return
	}
	if !initial && obs == rt.observer && loc.String() == rt.loc.String() {
		rt.mu.Unlock()
		return
	}
	rt.observer = obs
	rt.loc = loc
	if rt.eventsTimer != nil {
		rt.eventsTimer()
		rt.eventsTimer = nil
	}
	rt.mu.Unlock()
	rt.updateEvents()
}

func (rt *sunRuntime) checkEvent(now time.Time, obs sunmath.Observer, loc *time.Location, event, before string, elevation *float64) time.Time {
	var nextUTC time.Time
	var err error
	if elevation != nil {
		nextUTC, err = sunmath.NextDepression(obs, event, now, loc, 0, -*elevation)
	} else {
		nextUTC, err = sunmath.Next(obs, event, now, loc, 0)
	}
	if err != nil {
		return time.Time{}
	}
	nextUTC = nextUTC.UTC()
	if nextUTC.Before(rt.nextChange) {
		rt.nextChange = nextUTC
		rt.phase = before
	}
	return nextUTC
}

func (rt *sunRuntime) updateEvents() {
	now := rt.hass.Now().UTC()
	rt.mu.Lock()
	if rt.stopped {
		rt.mu.Unlock()
		return
	}
	obs := rt.observer
	loc := rt.loc
	rt.nextChange = now.Add(400 * 24 * time.Hour)
	rt.phase = ""

	elevAstro := elevationAstronomical
	elevNaut := elevationNautical
	elevCivil := elevationCivil
	elevSmall := elevationSmallDay

	rt.checkEvent(now, obs, loc, "dawn", phaseNight, &elevAstro)
	rt.checkEvent(now, obs, loc, "dawn", phaseAstronomicalTwilight, &elevNaut)
	rt.nextDawn = rt.checkEvent(now, obs, loc, "dawn", phaseNauticalTwilight, &elevCivil)
	rt.nextRising = rt.checkEvent(now, obs, loc, "sunrise", phaseTwilight, nil)
	rt.checkEvent(now, obs, loc, "dawn", phaseSmallDay, &elevSmall)
	rt.nextNoon = rt.checkEvent(now, obs, loc, "noon", "", nil)
	rt.checkEvent(now, obs, loc, "dusk", phaseDay, &elevSmall)
	rt.nextSetting = rt.checkEvent(now, obs, loc, "sunset", phaseSmallDay, nil)
	rt.nextDusk = rt.checkEvent(now, obs, loc, "dusk", phaseTwilight, &elevCivil)
	rt.checkEvent(now, obs, loc, "dusk", phaseNauticalTwilight, &elevNaut)
	rt.checkEvent(now, obs, loc, "dusk", phaseAstronomicalTwilight, &elevAstro)
	rt.nextMidnight = rt.checkEvent(now, obs, loc, "midnight", "", nil)

	if rt.phase == "" {
		elev := sunmath.Elevation(obs, rt.nextChange)
		switch {
		case elev >= elevationSmallDay:
			rt.phase = phaseDay
		case elev >= 0:
			rt.phase = phaseSmallDay
		case elev >= elevationCivil:
			rt.phase = phaseTwilight
		case elev >= elevationNautical:
			rt.phase = phaseNauticalTwilight
		case elev >= elevationAstronomical:
			rt.phase = phaseAstronomicalTwilight
		default:
			rt.phase = phaseNight
		}
	}

	rt.rising = !rt.nextNoon.IsZero() && (rt.nextMidnight.IsZero() || rt.nextNoon.Before(rt.nextMidnight))
	if rt.posTimer != nil {
		rt.posTimer()
		rt.posTimer = nil
	}
	if rt.eventsTimer != nil {
		rt.eventsTimer()
		rt.eventsTimer = nil
	}
	nextChange := rt.nextChange
	if delay := nextChange.Sub(now); delay > 0 && delay < 400*24*time.Hour {
		rt.eventsTimer = rt.hass.TrackPointInUTCTime(nextChange, func(time.Time) {
			rt.updateEvents()
		})
	}
	rt.mu.Unlock()

	rt.updatePosition()
	rt.notifyEntities(true)
}

func (rt *sunRuntime) updatePosition() {
	now := rt.hass.Now().UTC()
	rt.mu.Lock()
	if rt.stopped {
		rt.mu.Unlock()
		return
	}
	obs := rt.observer
	rt.solarAzimuth = math.Round(sunmath.Azimuth(obs, now)*100) / 100
	rt.solarElevation = math.Round(sunmath.Elevation(obs, now)*100) / 100

	state := StateBelowHorizon
	if rt.solarElevation > elevationHorizon {
		state = StateAboveHorizon
	}
	attrs := pyval.DictOf(
		"next_dawn", formatISO(rt.nextDawn),
		"next_dusk", formatISO(rt.nextDusk),
		"next_midnight", formatISO(rt.nextMidnight),
		"next_noon", formatISO(rt.nextNoon),
		"next_rising", formatISO(rt.nextRising),
		"next_setting", formatISO(rt.nextSetting),
		"elevation", rt.solarElevation,
		"azimuth", rt.solarAzimuth,
		"rising", rt.rising,
		"friendly_name", DefaultName,
	)

	delta := phaseUpdates[rt.phase]
	if delta == 0 {
		delta = 4 * time.Minute
	}
	if rt.posTimer != nil {
		rt.posTimer()
		rt.posTimer = nil
	}
	if !now.Add(delta + delta/4).After(rt.nextChange) {
		rt.posTimer = rt.hass.TrackPointInUTCTime(now.Add(delta), func(time.Time) {
			rt.updatePosition()
			rt.notifyEntities(false)
		})
	}
	rt.mu.Unlock()

	_ = rt.hass.States.Set(EntityID, state, attrs, core.SetOptions{})
}

func (rt *sunRuntime) notifyEntities(eventsChanged bool) {
	rt.mu.Lock()
	if rt.stopped {
		rt.mu.Unlock()
		return
	}
	sensors := append([]*sunSensor(nil), rt.sensors...)
	bs := rt.binarySensor
	rt.mu.Unlock()

	for _, s := range sensors {
		if eventsChanged || s.desc.onPosition {
			entity.WriteState(s)
		}
	}
	if eventsChanged && bs != nil {
		entity.WriteState(bs)
	}
}

func formatISO(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func sunDeviceInfo(entryID string) *registry.DeviceInfo {
	return &registry.DeviceInfo{
		Identifiers: [][2]string{{Domain, entryID}},
		Name:        registry.Set(new(DefaultName)),
		EntryType:   registry.Set(new("service")),
	}
}

type sunSensorDesc struct {
	key            string
	name           string
	deviceClass    string
	stateClass     string
	unit           string
	enabledDefault bool
	onPosition     bool
	valueFn        func(*sunRuntime) any
}

var sunSensorDescs = []sunSensorDesc{
	{
		key:            "next_dawn",
		name:           "Next dawn",
		deviceClass:    sensor.DeviceClassTimestamp,
		enabledDefault: true,
		valueFn:        func(rt *sunRuntime) any { return pyTimeOrNil(rt.nextDawn) },
	},
	{
		key:            "next_dusk",
		name:           "Next dusk",
		deviceClass:    sensor.DeviceClassTimestamp,
		enabledDefault: true,
		valueFn:        func(rt *sunRuntime) any { return pyTimeOrNil(rt.nextDusk) },
	},
	{
		key:            "next_midnight",
		name:           "Next midnight",
		deviceClass:    sensor.DeviceClassTimestamp,
		enabledDefault: true,
		valueFn:        func(rt *sunRuntime) any { return pyTimeOrNil(rt.nextMidnight) },
	},
	{
		key:            "next_noon",
		name:           "Next noon",
		deviceClass:    sensor.DeviceClassTimestamp,
		enabledDefault: true,
		valueFn:        func(rt *sunRuntime) any { return pyTimeOrNil(rt.nextNoon) },
	},
	{
		key:            "next_rising",
		name:           "Next rising",
		deviceClass:    sensor.DeviceClassTimestamp,
		enabledDefault: true,
		valueFn:        func(rt *sunRuntime) any { return pyTimeOrNil(rt.nextRising) },
	},
	{
		key:            "next_setting",
		name:           "Next setting",
		deviceClass:    sensor.DeviceClassTimestamp,
		enabledDefault: true,
		valueFn:        func(rt *sunRuntime) any { return pyTimeOrNil(rt.nextSetting) },
	},
	{
		key:            "solar_elevation",
		name:           "Solar elevation",
		stateClass:     sensor.StateClassMeasurement,
		unit:           "°",
		enabledDefault: false,
		onPosition:     true,
		valueFn:        func(rt *sunRuntime) any { return rt.solarElevation },
	},
	{
		key:            "solar_azimuth",
		name:           "Solar azimuth",
		stateClass:     sensor.StateClassMeasurement,
		unit:           "°",
		enabledDefault: false,
		onPosition:     true,
		valueFn:        func(rt *sunRuntime) any { return rt.solarAzimuth },
	},
}

func pyTimeOrNil(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return pyval.NewDateTime(t.UTC(), pyval.UTC)
}

type sunSensor struct {
	sensor.Entity
	rt   *sunRuntime
	desc sunSensorDesc
}

func (s *sunSensor) NativeValue() any {
	s.rt.mu.Lock()
	defer s.rt.mu.Unlock()
	return s.desc.valueFn(s.rt)
}

func (rt *sunRuntime) setupSensors(ctx context.Context, p *entity.Platform) error {
	dev := sunDeviceInfo(rt.entryID)
	cat := "diagnostic"
	ents := make([]entity.Entity, 0, len(sunSensorDescs))
	list := make([]*sunSensor, 0, len(sunSensorDescs))
	for _, desc := range sunSensorDescs {
		s := &sunSensor{rt: rt, desc: desc}
		s.SetEntityID("sensor.sun_" + desc.key)
		s.Attr.UniqueID = new(rt.entryID + "-" + desc.key)
		s.Attr.HasEntityName = entity.Set(true)
		s.Attr.TranslationKey = entity.Set(new(desc.key))
		s.Attr.Name = entity.Set(new(desc.name))
		s.Attr.ShouldPoll = entity.Set(false)
		s.Attr.EntityCategory = entity.Set(&cat)
		s.Attr.RegistryEnabledDefault = entity.Set(desc.enabledDefault)
		s.Attr.DeviceInfo = dev
		if desc.deviceClass != "" {
			s.Attr.DeviceClass = entity.Set(new(desc.deviceClass))
		}
		if desc.stateClass != "" {
			s.AttrStateClass = entity.Set(new(desc.stateClass))
		}
		if desc.unit != "" {
			s.AttrNativeUnitOfMeasurement = entity.Set(new(desc.unit))
		}
		ents = append(ents, s)
		list = append(list, s)
	}
	rt.mu.Lock()
	rt.sensors = list
	rt.mu.Unlock()
	return p.AddEntities(ctx, ents, false, nil)
}

type sunBinarySensor struct {
	binarysensor.Entity
	rt *sunRuntime
}

func (b *sunBinarySensor) IsOn() *bool {
	b.rt.mu.Lock()
	v := b.rt.rising
	b.rt.mu.Unlock()
	return &v
}

func (rt *sunRuntime) setupBinarySensors(ctx context.Context, p *entity.Platform) error {
	cat := "diagnostic"
	bs := &sunBinarySensor{rt: rt}
	bs.SetEntityID("binary_sensor.sun_solar_rising")
	bs.Attr.UniqueID = new(rt.entryID + "-solar_rising")
	bs.Attr.HasEntityName = entity.Set(true)
	bs.Attr.TranslationKey = entity.Set(new("solar_rising"))
	bs.Attr.Name = entity.Set(new("Solar rising"))
	bs.Attr.ShouldPoll = entity.Set(false)
	bs.Attr.EntityCategory = entity.Set(&cat)
	bs.Attr.RegistryEnabledDefault = entity.Set(false)
	bs.Attr.DeviceInfo = sunDeviceInfo(rt.entryID)
	rt.mu.Lock()
	rt.binarySensor = bs
	rt.mu.Unlock()
	return p.AddEntities(ctx, []entity.Entity{bs}, false, nil)
}
