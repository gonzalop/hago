package nws

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/weather"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
	"github.com/gonzalop/hago/internal/units"
)

// Options configures the NWS integration in bootstrap or tests.
type Options struct {
	Hass          *core.Hass
	Config        *coreconfig.Config
	Registries    *registry.Registries
	ConfigEntries *configentries.Manager
	HTTPClient    *http.Client
	BaseURL       string
	Log           *slog.Logger
	Offline       bool
}

// Register wires the NWS config flow, migration, setup/unload, platforms, and
// entity services.
func Register(o Options) {
	if o.ConfigEntries == nil {
		return
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	ce := o.ConfigEntries

	var mu sync.Mutex
	runtimes := map[string]*nwsRuntime{}

	newClient := func(lat, lon float64, apiKey string) *Client {
		return NewClient(lat, lon, apiKey, o.HTTPClient, o.BaseURL)
	}

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow: &configentries.Flow{
			Version: 2,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return &nwsFlow{
					cf:        cf,
					o:         o,
					newClient: newClient,
				}
			},
		},
		Migrate: func(_ context.Context, e *configentries.Entry) error {
			ver, _ := e.Version()
			if ver >= 2 {
				return nil
			}
			data := e.Data().Copy()
			lat, hasLat := data.GetStr(ConfLatitude)
			lon, hasLon := data.GetStr(ConfLongitude)
			if hasLat && hasLon {
				data.Delete(ConfLatitude)
				data.Delete(ConfLongitude)
				loc := pyval.NewDict()
				_ = loc.Set(ConfLatitude, lat)
				_ = loc.Set(ConfLongitude, lon)
				_ = data.Set(ConfLocation, loc)
			}
			v := 2
			_, err := ce.Update(e, configentries.Update{Data: data, Version: &v})
			return err
		},
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			rt, err := setupRuntime(ctx, o, entry, newClient)
			if err != nil {
				return err
			}
			mu.Lock()
			runtimes[entry.EntryID] = rt
			mu.Unlock()
			if err := ce.ForwardSetups(ctx, entry, []string{sensor.Domain, weather.Domain}); err != nil {
				rt.stop()
				mu.Lock()
				delete(runtimes, entry.EntryID)
				mu.Unlock()
				return err
			}
			rt.start()
			return nil
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, entry, []string{sensor.Domain, weather.Domain})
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
			weather.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				mu.Lock()
				rt := runtimes[entry.EntryID]
				mu.Unlock()
				if rt == nil {
					return nil
				}
				p.RegisterEntityService(ServiceGetForecastsExtra, entity.Service{
					Fields: []schema.Field{
						schema.F(schema.Required("type"), schema.In(weather.ForecastHourly, weather.ForecastTwiceDaily)),
					},
					SupportsResponse: core.ResponseOnly,
					Func: func(_ context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
						nw, ok := e.(*nwsWeather)
						if !ok {
							return nil, entity.ErrNotImplemented
						}
						ftVal, _ := call.Data.GetStr("type")
						ft, _ := ftVal.(string)
						return nw.getForecastsExtra(ft), nil
					},
				})
				we := newNWSWeather(entry, rt)
				rt.setWeatherEntity(we)
				return p.AddEntities(ctx, []entity.Entity{we}, false, nil)
			},
			sensor.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				mu.Lock()
				rt := runtimes[entry.EntryID]
				mu.Unlock()
				if rt == nil {
					return nil
				}
				ents := make([]entity.Entity, 0, len(sensorSpecs))
				sensors := make([]*nwsSensor, 0, len(sensorSpecs))
				for _, spec := range sensorSpecs {
					s := newNWSSensor(o.Hass, entry, rt, spec)
					sensors = append(sensors, s)
					ents = append(ents, s)
				}
				rt.setSensorEntities(sensors)
				return p.AddEntities(ctx, ents, false, nil)
			},
		},
	})
}

func baseUniqueID(lat, lon float64) string {
	return strconv.FormatFloat(lat, 'f', -1, 64) + "_" + strconv.FormatFloat(lon, 'f', -1, 64)
}

func entryBaseUniqueID(entry *configentries.Entry) string {
	data := entry.Data()
	if s := dictStr(data, ConfLocationEntity); s != "" {
		return entry.EntryID
	}
	lat, lon := dictLocation(data)
	return baseUniqueID(lat, lon)
}

func deviceInfo(entry *configentries.Entry, rt *nwsRuntime) *registry.DeviceInfo {
	uid := entryBaseUniqueID(entry)
	var name string
	if rt.locationEntityID != "" {
		name = "NWS: " + rt.locationEntityID
	} else {
		lat, lon := dictLocation(entry.Data())
		name = fmt.Sprintf("NWS: %s, %s", strconv.FormatFloat(lat, 'f', -1, 64), strconv.FormatFloat(lon, 'f', -1, 64))
	}
	return &registry.DeviceInfo{
		EntryType:    registry.Set(new("service")),
		Identifiers:  [][2]string{{Domain, uid}},
		Manufacturer: registry.Set(new("National Weather Service")),
		Name:         registry.Set(new(name)),
	}
}

// ---------------------------------------------------------------------------
// Config Flow
// ---------------------------------------------------------------------------

type nwsFlow struct {
	cf        *configentries.ConfigFlow
	o         Options
	newClient func(lat, lon float64, apiKey string) *Client
}

func (f *nwsFlow) Step(stepID string) flow.StepFunc {
	switch stepID {
	case configentries.SourceUser:
		return f.stepUser
	case "location":
		return f.stepLocation
	case "entity":
		return f.stepEntity
	case configentries.SourceReconfigure:
		return f.stepReconfigure
	default:
		return nil
	}
}

func (f *nwsFlow) stepUser(*pyval.Dict) (*flow.Result, error) {
	return f.cf.ShowMenu(flow.MenuOpts{
		StepID:  configentries.SourceUser,
		Options: []string{"location", "entity"},
	}), nil
}

func (f *nwsFlow) locationSchema(suggested *pyval.Dict) *form.Schema {
	locSel := selector.Must("location", pyval.DictOf("radius", false))
	s := form.New(
		form.Field{Key: schema.Required(ConfAPIKey), Value: form.Str, Secret: true},
		form.Field{Key: schema.Required(ConfLocation), Value: form.Selector(locSel)},
		form.Field{Key: schema.Optional(ConfStation), Value: form.Str},
	)
	if suggested != nil {
		s = s.WithSuggested(suggested)
	}
	return s
}

func (f *nwsFlow) stepLocation(userInput *pyval.Dict) (*flow.Result, error) {
	errors := pyval.NewDict()
	if userInput != nil {
		lat, lon := dictLocation(userInput)
		uid := baseUniqueID(lat, lon)
		if _, err := f.cf.SetUniqueID(&uid, true); err != nil {
			return nil, err
		}
		if err := f.cf.AbortIfUniqueIDConfigured(nil, true); err != nil {
			return nil, err
		}
		apiKey := dictStr(userInput, ConfAPIKey)
		station := dictStr(userInput, ConfStation)
		c := f.newClient(lat, lon, apiKey)
		if err := c.SetStation(context.Background(), station); err != nil {
			f.o.Log.Error("NWS could not connect", "error", err)
			_ = errors.Set("base", "cannot_connect")
		} else {
			data := userInput.Copy()
			_ = data.Set(ConfStation, c.Station)
			return f.cf.CreateEntry(configentries.ConfigEntryOpts{
				Title: c.Station,
				Data:  data,
			})
		}
	}

	suggested := userInput
	if suggested == nil && f.o.Config != nil {
		lat, lon := f.o.Config.Location()
		loc := pyval.NewDict()
		_ = loc.Set(ConfLatitude, lat)
		_ = loc.Set(ConfLongitude, lon)
		suggested = pyval.DictOf(ConfLocation, loc)
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID: "location",
		Schema: f.locationSchema(suggested),
		Errors: errors,
	}), nil
}

func (f *nwsFlow) entitySchema(suggested *pyval.Dict) *form.Schema {
	entSel := selector.Must("entity", pyval.DictOf("domain", pyval.NewList("person", "device_tracker", "zone")))
	s := form.New(
		form.Field{Key: schema.Required(ConfAPIKey), Value: form.Str, Secret: true},
		form.Field{Key: schema.Required(ConfLocationEntity), Value: form.Selector(entSel)},
	)
	if suggested != nil {
		s = s.WithSuggested(suggested)
	}
	return s
}

func (f *nwsFlow) validateEntityInput(userInput *pyval.Dict, errors *pyval.Dict) (*pyval.Dict, error) {
	entityID := dictStr(userInput, ConfLocationEntity)
	var regEntry *registry.EntityEntry
	if f.o.Registries != nil && f.o.Registries.Entities != nil {
		regEntry = f.o.Registries.Entities.Get(entityID)
	}
	if regEntry == nil {
		_ = errors.Set("base", "entity_not_found")
		return nil, nil
	}
	if regEntry.DisabledBy != nil {
		_ = errors.Set("base", "entity_disabled")
		return nil, nil
	}
	lat, lon, ok := stateCoordinates(f.o.Hass, entityID)
	if !ok {
		_ = errors.Set("base", "entity_no_coordinates")
		return nil, nil
	}
	if err := f.cf.AbortEntriesMatch(pyval.DictOf(ConfLocationEntity, regEntry.ID)); err != nil {
		return nil, err
	}
	apiKey := dictStr(userInput, ConfAPIKey)
	c := f.newClient(lat, lon, apiKey)
	if err := c.SetStation(context.Background(), ""); err != nil {
		f.o.Log.Error("NWS could not connect", "error", err)
		_ = errors.Set("base", "cannot_connect")
		return nil, nil
	}
	data := pyval.NewDict()
	_ = data.Set(ConfAPIKey, apiKey)
	_ = data.Set(ConfLocationEntity, regEntry.ID)
	return data, nil
}

func (f *nwsFlow) stepEntity(userInput *pyval.Dict) (*flow.Result, error) {
	errors := pyval.NewDict()
	if userInput != nil {
		data, err := f.validateEntityInput(userInput, errors)
		if err != nil {
			return nil, err
		}
		if data != nil {
			return f.cf.CreateEntry(configentries.ConfigEntryOpts{
				Title: dictStr(userInput, ConfLocationEntity),
				Data:  data,
			})
		}
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID: "entity",
		Schema: f.entitySchema(userInput),
		Errors: errors,
	}), nil
}

func (f *nwsFlow) stepReconfigure(userInput *pyval.Dict) (*flow.Result, error) {
	entry, err := f.cf.ReconfigureEntry()
	if err != nil {
		return nil, err
	}
	entryData := entry.Data()
	if locRegID := dictStr(entryData, ConfLocationEntity); locRegID != "" {
		errors := pyval.NewDict()
		if userInput != nil {
			data, err := f.validateEntityInput(userInput, errors)
			if err != nil {
				return nil, err
			}
			if data != nil {
				return f.cf.UpdateReloadAndAbort(entry, configentries.EntryChanges{DataUpdates: data}, false)
			}
		}
		var suggested *pyval.Dict
		if f.o.Registries != nil && f.o.Registries.Entities != nil {
			if re := f.o.Registries.Entities.Get(locRegID); re != nil {
				suggested = pyval.DictOf(ConfLocationEntity, re.EntityID)
			}
		}
		return f.cf.ShowForm(flow.FormOpts{
			StepID: configentries.SourceReconfigure,
			Schema: f.entitySchema(suggested),
			Errors: errors,
		}), nil
	}

	errors := pyval.NewDict()
	if userInput != nil {
		lat, lon := dictLocation(entryData)
		apiKey := dictStr(userInput, ConfAPIKey)
		station := dictStr(userInput, ConfStation)
		c := f.newClient(lat, lon, apiKey)
		if err := c.SetStation(context.Background(), station); err != nil {
			f.o.Log.Error("NWS reconfigure failed", "error", err)
			_ = errors.Set("base", "cannot_connect")
		} else {
			updates := pyval.NewDict()
			_ = updates.Set(ConfAPIKey, apiKey)
			_ = updates.Set(ConfStation, c.Station)
			return f.cf.UpdateReloadAndAbort(entry, configentries.EntryChanges{DataUpdates: updates}, false)
		}
	}
	suggested := userInput
	if suggested == nil {
		suggested = pyval.DictOf(ConfStation, dictStr(entryData, ConfStation))
	}
	s := form.New(
		form.Field{Key: schema.Required(ConfAPIKey), Value: form.Str, Secret: true},
		form.Field{Key: schema.Optional(ConfStation), Value: form.Str},
	).WithSuggested(suggested)
	return f.cf.ShowForm(flow.FormOpts{
		StepID: configentries.SourceReconfigure,
		Schema: s,
		Errors: errors,
	}), nil
}

// ---------------------------------------------------------------------------
// Runtime & Polling Coordinator
// ---------------------------------------------------------------------------

type nwsRuntime struct {
	o                Options
	entry            *configentries.Entry
	newClient        func(lat, lon float64, apiKey string) *Client
	locationEntityID string

	mu                 sync.RWMutex
	client             *Client
	lat, lon           float64
	obs                *Observation
	obsLastSuccess     time.Time
	obsAvailable       bool
	fcTwice            []ForecastPeriod
	fcTwiceLastSuccess time.Time
	fcHourly           []ForecastPeriod
	fcHourlyLastSucc   time.Time

	weatherEnt *nwsWeather
	sensorEnts []*nwsSensor

	cancel      context.CancelFunc
	unsubEvents []func()
	wg          sync.WaitGroup
}

func setupRuntime(ctx context.Context, o Options, entry *configentries.Entry, newClient func(lat, lon float64, apiKey string) *Client) (*nwsRuntime, error) {
	entryData := entry.Data()
	apiKey := dictStr(entryData, ConfAPIKey)
	var (
		lat, lon         float64
		station          string
		locationEntityID string
	)
	if locRegID := dictStr(entryData, ConfLocationEntity); locRegID != "" {
		if o.Registries == nil || o.Registries.Entities == nil {
			return nil, &core.ConfigEntryError{Msg: "entity registry unavailable"}
		}
		re := o.Registries.Entities.Get(locRegID)
		if re == nil {
			return nil, &core.ConfigEntryError{Msg: "location entity not found"}
		}
		if re.DisabledBy != nil {
			return nil, &core.ConfigEntryError{Msg: "location entity is disabled"}
		}
		locationEntityID = re.EntityID
		var ok bool
		lat, lon, ok = stateCoordinates(o.Hass, locationEntityID)
		if !ok {
			return nil, &core.ConfigEntryNotReady{Msg: fmt.Sprintf("location entity %s has no coordinates", locationEntityID)}
		}
	} else {
		lat, lon = dictLocation(entryData)
		station = dictStr(entryData, ConfStation)
	}

	c := newClient(lat, lon, apiKey)
	if !o.Offline {
		if err := c.SetStation(ctx, station); err != nil {
			return nil, &core.ConfigEntryNotReady{Msg: fmt.Sprintf("nws station setup failed: %v", err)}
		}
	} else {
		c.Station = station
	}

	rt := &nwsRuntime{
		o:                o,
		entry:            entry,
		newClient:        newClient,
		locationEntityID: locationEntityID,
		client:           c,
		lat:              lat,
		lon:              lon,
	}
	if !o.Offline {
		rt.refreshAll(ctx)
	}
	return rt, nil
}

func (rt *nwsRuntime) setWeatherEntity(w *nwsWeather) {
	rt.mu.Lock()
	rt.weatherEnt = w
	rt.mu.Unlock()
}

func (rt *nwsRuntime) setSensorEntities(s []*nwsSensor) {
	rt.mu.Lock()
	rt.sensorEnts = s
	rt.mu.Unlock()
}

func (rt *nwsRuntime) start() {
	if rt.o.Offline {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	rt.cancel = cancel

	if rt.locationEntityID != "" && rt.o.Hass != nil {
		unsub := rt.o.Hass.TrackStateChangeEvent([]string{rt.locationEntityID}, func(ev *core.Event) {
			ns, _ := ev.Data.GetStr("new_state")
			st, ok := ns.(*core.State)
			if !ok || st == nil {
				return
			}
			lat, lon, ok := coordsFromState(st)
			if !ok {
				return
			}
			rt.mu.RLock()
			prevLat, prevLon := rt.lat, rt.lon
			rt.mu.RUnlock()
			if distanceMeters(prevLat, prevLon, lat, lon) <= locationChangeThreshold {
				return
			}
			rt.o.Hass.Go(ctx, func(ctx context.Context) {
				rt.relocate(ctx, lat, lon)
			})
		})
		rt.unsubEvents = append(rt.unsubEvents, unsub)

		if rt.o.Hass.Bus != nil && rt.o.ConfigEntries != nil {
			locID := rt.locationEntityID
			entryID := rt.entry.EntryID
			if regUnsub, err := rt.o.Hass.Bus.Listen(registry.EventEntityRegistryUpdated, func(ev *core.Event) {
				action, _ := ev.Data.GetStr("action")
				eid, _ := ev.Data.GetStr("entity_id")
				oldEID, _ := ev.Data.GetStr("old_entity_id")
				if eid != locID && oldEID != locID {
					return
				}
				switch action {
				case "remove":
					_ = rt.o.ConfigEntries.ScheduleReload(entryID)
				case "update":
					if oldEID == locID {
						_ = rt.o.ConfigEntries.ScheduleReload(entryID)
						return
					}
					if changes, ok := ev.Data.GetStr("changes"); ok {
						if cd, ok := changes.(*pyval.Dict); ok {
							if _, hasDisabled := cd.GetStr("disabled_by"); hasDisabled {
								_ = rt.o.ConfigEntries.ScheduleReload(entryID)
							}
						}
					}
				}
			}, nil); err == nil {
				rt.unsubEvents = append(rt.unsubEvents, regUnsub)
			}
		}
	}

	rt.wg.Go(func() {
		const retryInterval = time.Minute
		delay := defaultScanInterval
		for {
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
				if rt.refreshAll(ctx) {
					delay = defaultScanInterval
				} else {
					delay = retryInterval
				}
			}
		}
	})
}

func (rt *nwsRuntime) stop() {
	for _, fn := range rt.unsubEvents {
		fn()
	}
	rt.unsubEvents = nil
	if rt.cancel != nil {
		rt.cancel()
	}
	rt.wg.Wait()
}

func (rt *nwsRuntime) relocate(ctx context.Context, lat, lon float64) {
	entryData := rt.entry.Data()
	apiKey := dictStr(entryData, ConfAPIKey)
	station := dictStr(entryData, ConfStation)
	c := rt.newClient(lat, lon, apiKey)
	if err := c.SetStation(ctx, station); err != nil {
		rt.o.Log.Warn("NWS relocation failed; keeping previous station", "error", err)
		return
	}
	rt.mu.Lock()
	rt.client = c
	rt.lat = lat
	rt.lon = lon
	rt.obsLastSuccess = time.Time{}
	rt.fcTwiceLastSuccess = time.Time{}
	rt.fcHourlyLastSucc = time.Time{}
	rt.mu.Unlock()
	rt.refreshAll(ctx)
}

func (rt *nwsRuntime) refreshAll(ctx context.Context) bool {
	now := time.Now()
	rt.mu.RLock()
	c := rt.client
	rt.mu.RUnlock()

	obs, obsErr := c.FetchObservation(ctx, now)
	fcTwice, twiceErr := c.FetchForecast(ctx, false)
	fcHourly, hourlyErr := c.FetchForecast(ctx, true)

	rt.mu.Lock()
	if obsErr == nil {
		rt.obs = obs
		rt.obsLastSuccess = now
		rt.obsAvailable = true
	} else {
		rt.o.Log.Debug("NWS observation update failed", "station", c.Station, "error", obsErr)
		if rt.obsLastSuccess.IsZero() || now.Sub(rt.obsLastSuccess) > observationValidTime {
			rt.obsAvailable = false
		}
	}
	if twiceErr == nil {
		rt.fcTwice = fcTwice
		rt.fcTwiceLastSuccess = now
	} else if rt.fcTwiceLastSuccess.IsZero() || now.Sub(rt.fcTwiceLastSuccess) > forecastValidTime {
		rt.fcTwice = nil
	}
	if hourlyErr == nil {
		rt.fcHourly = fcHourly
		rt.fcHourlyLastSucc = now
	} else if rt.fcHourlyLastSucc.IsZero() || now.Sub(rt.fcHourlyLastSucc) > forecastValidTime {
		rt.fcHourly = nil
	}
	we := rt.weatherEnt
	sensors := rt.sensorEnts
	rt.mu.Unlock()

	if we != nil {
		entity.WriteState(we)
		we.NotifyForecastListeners(ctx, weather.ForecastTwiceDaily, weather.ForecastHourly)
	}
	for _, s := range sensors {
		entity.WriteState(s)
	}
	return obsErr == nil && twiceErr == nil && hourlyErr == nil
}

func (rt *nwsRuntime) station() string {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if rt.client == nil {
		return ""
	}
	return rt.client.Station
}

func (rt *nwsRuntime) observation() (*Observation, bool) {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	return rt.obs, rt.obsAvailable
}

func (rt *nwsRuntime) forecasts(hourly bool) []ForecastPeriod {
	rt.mu.RLock()
	defer rt.mu.RUnlock()
	if hourly {
		return rt.fcHourly
	}
	return rt.fcTwice
}

// ---------------------------------------------------------------------------
// Weather Entity
// ---------------------------------------------------------------------------

type nwsWeather struct {
	weather.Entity
	rt *nwsRuntime
}

func newNWSWeather(entry *configentries.Entry, rt *nwsRuntime) *nwsWeather {
	w := &nwsWeather{rt: rt}
	uid := entryBaseUniqueID(entry) + "_" + modeDayNight
	attr := Attribution
	sf := weather.FeatureForecastHourly | weather.FeatureForecastTwiceDaily
	w.Attr.UniqueID = &uid
	w.Attr.Attribution = &attr
	w.Attr.SupportedFeatures = &sf
	w.Attr.DeviceInfo = deviceInfo(entry, rt)
	w.Fields.NativeTemperatureUnit = units.TemperatureCelsius
	w.Fields.NativePressureUnit = units.PressurePa
	w.Fields.NativeWindSpeedUnit = units.SpeedKilometersPerHour
	w.Fields.NativeVisibilityUnit = units.LengthMeters
	return w
}

func (w *nwsWeather) ShouldPoll() bool { return false }

func (w *nwsWeather) Name() entity.Opt[*string] {
	s := w.rt.station()
	return entity.Set(&s)
}

func (w *nwsWeather) Available() bool {
	_, ok := w.rt.observation()
	return ok
}

func (w *nwsWeather) Condition() *string {
	obs, ok := w.rt.observation()
	if !ok || obs == nil || len(obs.IconWeather) == 0 {
		return nil
	}
	c := ConvertCondition(obs.IconTime, obs.IconWeather)
	if c == "" {
		return nil
	}
	return &c
}

func (w *nwsWeather) NativeTemperature() *float64 {
	if obs, ok := w.rt.observation(); ok && obs != nil {
		return obs.Temperature
	}
	return nil
}

func (w *nwsWeather) NativePressure() *float64 {
	if obs, ok := w.rt.observation(); ok && obs != nil {
		return obs.SeaLevelPressure
	}
	return nil
}

func (w *nwsWeather) Humidity() *float64 {
	if obs, ok := w.rt.observation(); ok && obs != nil {
		return obs.RelativeHumidity
	}
	return nil
}

func (w *nwsWeather) NativeWindSpeed() *float64 {
	if obs, ok := w.rt.observation(); ok && obs != nil {
		return obs.WindSpeed
	}
	return nil
}

func (w *nwsWeather) WindBearing() any {
	if obs, ok := w.rt.observation(); ok && obs != nil && obs.WindDirection != nil {
		return int64(math.Round(*obs.WindDirection))
	}
	return nil
}

func (w *nwsWeather) NativeVisibility() *float64 {
	if obs, ok := w.rt.observation(); ok && obs != nil {
		return obs.Visibility
	}
	return nil
}

func (w *nwsWeather) buildForecast(periods []ForecastPeriod, isDayNight bool) []weather.Forecast {
	if len(periods) == 0 {
		return []weather.Forecast{}
	}
	out := make([]weather.Forecast, 0, len(periods))
	for _, p := range periods {
		f := weather.Forecast{
			Datetime:                 p.StartTime,
			NativeTemp:               p.TemperatureC,
			NativeDewPoint:           p.DewpointC,
			Humidity:                 p.RelativeHumidity,
			PrecipitationProbability: p.PrecipitationProbability,
			NativeWindSpeed:          p.WindSpeedKMH,
		}
		if isDayNight {
			d := p.IsDaytime
			f.IsDaytime = &d
		}
		if p.WindBearing != nil {
			f.WindBearing = *p.WindBearing
		}
		if p.IconTime != "" && len(p.IconWeather) > 0 {
			if c := ConvertCondition(p.IconTime, p.IconWeather); c != "" {
				f.Condition = &c
			}
		}
		out = append(out, f)
	}
	return out
}

func (w *nwsWeather) ForecastHourly(context.Context) ([]weather.Forecast, error) {
	return w.buildForecast(w.rt.forecasts(true), false), nil
}

func (w *nwsWeather) ForecastTwiceDaily(context.Context) ([]weather.Forecast, error) {
	return w.buildForecast(w.rt.forecasts(false), true), nil
}

func (w *nwsWeather) getForecastsExtra(forecastType string) *pyval.Dict {
	hourly := forecastType == weather.ForecastHourly
	periods := w.rt.forecasts(hourly)
	items := make([]any, 0, len(periods))
	for _, p := range periods {
		d := pyval.NewDict()
		_ = d.Set(weather.AttrForecastTime, p.StartTime)
		if !hourly {
			_ = d.Set(weather.AttrForecastIsDaytime, p.IsDaytime)
			_ = d.Set(AttrForecastDetailedDescription, p.DetailedForecast)
		}
		_ = d.Set(AttrForecastShortDescription, p.ShortForecast)
		items = append(items, d)
	}
	res := pyval.NewDict()
	_ = res.Set("forecast", pyval.NewList(items...))
	return res
}

// ---------------------------------------------------------------------------
// Sensor Entities (12 sensors matching HA's nws/sensor.py)
// ---------------------------------------------------------------------------

type sensorSpec struct {
	key        string
	name       string
	deviceCls  string
	stateCls   string
	icon       string
	metricUnit string
	usUnit     string
	extract    func(*Observation) any
}

var sensorSpecs = []sensorSpec{
	{
		key: "dewpoint", name: "Dew Point",
		deviceCls: sensor.DeviceClassTemperature, stateCls: sensor.StateClassMeasurement,
		metricUnit: units.TemperatureCelsius, usUnit: units.TemperatureCelsius,
		extract: func(o *Observation) any { return optFloat(o.Dewpoint) },
	},
	{
		key: "temperature", name: "Temperature",
		deviceCls: sensor.DeviceClassTemperature, stateCls: sensor.StateClassMeasurement,
		metricUnit: units.TemperatureCelsius, usUnit: units.TemperatureCelsius,
		extract: func(o *Observation) any { return optFloat(o.Temperature) },
	},
	{
		key: "windChill", name: "Wind Chill",
		deviceCls: sensor.DeviceClassTemperature, stateCls: sensor.StateClassMeasurement,
		metricUnit: units.TemperatureCelsius, usUnit: units.TemperatureCelsius,
		extract: func(o *Observation) any { return optFloat(o.WindChill) },
	},
	{
		key: "heatIndex", name: "Heat Index",
		deviceCls: sensor.DeviceClassTemperature, stateCls: sensor.StateClassMeasurement,
		metricUnit: units.TemperatureCelsius, usUnit: units.TemperatureCelsius,
		extract: func(o *Observation) any { return optFloat(o.HeatIndex) },
	},
	{
		key: "relativeHumidity", name: "Relative Humidity",
		deviceCls: sensor.DeviceClassHumidity, stateCls: sensor.StateClassMeasurement,
		metricUnit: units.Percentage, usUnit: units.Percentage,
		extract: func(o *Observation) any { return optFloat(o.RelativeHumidity) },
	},
	{
		key: "windSpeed", name: "Wind Speed",
		deviceCls: sensor.DeviceClassWindSpeed, stateCls: sensor.StateClassMeasurement,
		metricUnit: units.SpeedKilometersPerHour, usUnit: units.SpeedMilesPerHour,
		extract: func(o *Observation) any { return optFloat(o.WindSpeed) },
	},
	{
		key: "windGust", name: "Wind Gust",
		deviceCls: sensor.DeviceClassWindSpeed, stateCls: sensor.StateClassMeasurement,
		metricUnit: units.SpeedKilometersPerHour, usUnit: units.SpeedMilesPerHour,
		extract: func(o *Observation) any { return optFloat(o.WindGust) },
	},
	{
		key: "windDirection", name: "Wind Direction",
		deviceCls: sensor.DeviceClassWindDirection, stateCls: sensor.StateClassMeasurementAngle,
		icon:       "mdi:compass-rose",
		metricUnit: units.Degree, usUnit: units.Degree,
		extract: func(o *Observation) any { return optFloat(o.WindDirection) },
	},
	{
		key: "barometricPressure", name: "Barometric Pressure",
		deviceCls: sensor.DeviceClassAtmosphericPressure, stateCls: sensor.StateClassMeasurement,
		metricUnit: units.PressurePa, usUnit: units.PressureInhg,
		extract: func(o *Observation) any { return optFloat(o.BarometricPressure) },
	},
	{
		key: "seaLevelPressure", name: "Sea Level Pressure",
		deviceCls: sensor.DeviceClassAtmosphericPressure, stateCls: sensor.StateClassMeasurement,
		metricUnit: units.PressurePa, usUnit: units.PressureInhg,
		extract: func(o *Observation) any { return optFloat(o.SeaLevelPressure) },
	},
	{
		key: "visibility", name: "Visibility",
		stateCls:   sensor.StateClassMeasurement,
		icon:       "mdi:eye",
		metricUnit: units.LengthMeters, usUnit: units.LengthMiles,
		extract: func(o *Observation) any { return optFloat(o.Visibility) },
	},
	{
		key: "timestamp", name: "Latest Observation Time",
		deviceCls: sensor.DeviceClassTimestamp,
		extract: func(o *Observation) any {
			if o.Timestamp == "" {
				return nil
			}
			t, ok := dtutil.ParseDatetime(o.Timestamp)
			if !ok {
				return nil
			}
			return t
		},
	},
}

func optFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

type nwsSensor struct {
	sensor.Entity
	rt         *nwsRuntime
	spec       sensorSpec
	nativeUnit string
}

func newNWSSensor(h *core.Hass, entry *configentries.Entry, rt *nwsRuntime, spec sensorSpec) *nwsSensor {
	s := &nwsSensor{rt: rt, spec: spec}
	uid := entryBaseUniqueID(entry) + "_" + spec.key
	attr := Attribution
	s.Attr.UniqueID = &uid
	s.Attr.Attribution = &attr
	s.Attr.RegistryEnabledDefault = entity.Set(false)
	s.Attr.DeviceInfo = deviceInfo(entry, rt)
	if spec.deviceCls != "" {
		dc := spec.deviceCls
		s.Attr.DeviceClass = entity.Set(&dc)
	}
	if spec.icon != "" {
		ic := spec.icon
		s.Attr.Icon = entity.Set(&ic)
	}
	if spec.stateCls != "" {
		sc := spec.stateCls
		s.AttrStateClass = entity.Set(&sc)
	}
	u := spec.metricUnit
	if h != nil && units.For(h).Name == units.SystemUSCustomary && spec.usUnit != "" {
		u = spec.usUnit
	}
	s.nativeUnit = u
	if u != "" {
		s.AttrNativeUnitOfMeasurement = entity.Set(&u)
	}
	return s
}

func (s *nwsSensor) ShouldPoll() bool { return false }

func (s *nwsSensor) Name() entity.Opt[*string] {
	n := s.rt.station() + " " + s.spec.name
	return entity.Set(&n)
}

func (s *nwsSensor) Available() bool {
	_, ok := s.rt.observation()
	return ok
}

func (s *nwsSensor) NativeValue() any {
	obs, ok := s.rt.observation()
	if !ok || obs == nil {
		return nil
	}
	raw := s.spec.extract(obs)
	if raw == nil {
		return nil
	}
	f, isFloat := raw.(float64)
	if !isFloat {
		return raw
	}
	switch s.nativeUnit {
	case units.SpeedMilesPerHour:
		from, to := units.SpeedKilometersPerHour, units.SpeedMilesPerHour
		if v, err := units.Speed.Convert(f, &from, &to); err == nil {
			return math.Round(v)
		}
	case units.LengthMiles:
		from, to := units.LengthMeters, units.LengthMiles
		if v, err := units.Distance.Convert(f, &from, &to); err == nil {
			return math.Round(v)
		}
	case units.PressureInhg:
		from, to := units.PressurePa, units.PressureInhg
		if v, err := units.Pressure.Convert(f, &from, &to); err == nil {
			return math.Round(v*100) / 100
		}
	case units.TemperatureCelsius:
		return math.Round(f*10) / 10
	case units.Percentage:
		return math.Round(f)
	}
	return f
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func dictStr(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, _ := d.GetStr(key)
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func dictFloat(d *pyval.Dict, key string) (float64, bool) {
	if d == nil {
		return 0, false
	}
	v, ok := d.GetStr(key)
	if !ok {
		return 0, false
	}
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	default:
		return 0, false
	}
}

func dictLocation(d *pyval.Dict) (float64, float64) {
	if d == nil {
		return 0, 0
	}
	if raw, ok := d.GetStr(ConfLocation); ok {
		if loc, ok := raw.(*pyval.Dict); ok {
			lat, _ := dictFloat(loc, ConfLatitude)
			lon, _ := dictFloat(loc, ConfLongitude)
			return lat, lon
		}
	}
	lat, _ := dictFloat(d, ConfLatitude)
	lon, _ := dictFloat(d, ConfLongitude)
	return lat, lon
}

func stateCoordinates(h *core.Hass, entityID string) (float64, float64, bool) {
	if h == nil {
		return 0, 0, false
	}
	return coordsFromState(h.States.Get(entityID))
}

func coordsFromState(st *core.State) (float64, float64, bool) {
	if st == nil || st.Attributes == nil {
		return 0, 0, false
	}
	lat, ok1 := dictFloat(st.Attributes, ConfLatitude)
	lon, ok2 := dictFloat(st.Attributes, ConfLongitude)
	return lat, lon, ok1 && ok2
}
