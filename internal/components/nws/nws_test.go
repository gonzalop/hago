package nws

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/weather"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

func TestParseIconAndConvertCondition(t *testing.T) {
	tm, w := ParseIcon("https://api.weather.gov/icons/land/day/tsra_hi,40/bkn?size=medium")
	if tm != "day" {
		t.Fatalf("time = %q, want day", tm)
	}
	if got := ConvertCondition(tm, w); got != weather.ConditionLightningRainy {
		t.Fatalf("condition = %q, want %q", got, weather.ConditionLightningRainy)
	}

	tm, w = ParseIcon("https://api.weather.gov/icons/land/night/skc?size=medium")
	if got := ConvertCondition(tm, w); got != weather.ConditionClearNight {
		t.Fatalf("night clear = %q, want %q", got, weather.ConditionClearNight)
	}

	tm, w = ParseIcon("https://api.weather.gov/icons/land/day/skc?size=medium")
	if got := ConvertCondition(tm, w); got != weather.ConditionSunny {
		t.Fatalf("day clear = %q, want %q", got, weather.ConditionSunny)
	}
}

func TestParseWindSpeedMPH(t *testing.T) {
	if got, ok := ParseWindSpeedMPH("10 mph"); !ok || got != 10 {
		t.Fatalf("got (%v, %v), want (10, true)", got, ok)
	}
	if got, ok := ParseWindSpeedMPH("5 to 15 mph"); !ok || got != 10 {
		t.Fatalf("got (%v, %v), want (10, true)", got, ok)
	}
	if _, ok := ParseWindSpeedMPH("calm"); ok {
		t.Fatal("expected ok=false for calm")
	}
}

func newFakeNWSServer(t *testing.T, failObs *atomic.Bool) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("User-Agent"), "homeassistant") {
			http.Error(w, "missing user-agent", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/geo+json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/points/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{
					"observationStations": srv.URL + "/gridpoints/BOX/70,90/stations",
					"forecast":            srv.URL + "/gridpoints/BOX/70,90/forecast",
					"forecastHourly":      srv.URL + "/gridpoints/BOX/70,90/forecast/hourly",
				},
			})
		case r.URL.Path == "/gridpoints/BOX/70,90/stations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []any{
					map[string]any{"properties": map[string]any{"stationIdentifier": "KBOS"}},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/stations/") && strings.HasSuffix(r.URL.Path, "/observations"):
			if failObs != nil && failObs.Load() {
				http.Error(w, "upstream 503", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []any{
					map[string]any{
						"properties": map[string]any{
							"timestamp":          "2026-11-24T18:00:00+00:00",
							"icon":               "https://api.weather.gov/icons/land/day/sct?size=medium",
							"temperature":        map[string]any{"unitCode": "wmoUnit:degC", "value": 20.0},
							"dewpoint":           map[string]any{"unitCode": "wmoUnit:degC", "value": 10.0},
							"relativeHumidity":   map[string]any{"unitCode": "wmoUnit:percent", "value": 52.4},
							"windSpeed":          map[string]any{"unitCode": "wmoUnit:km_h-1", "value": 16.09344},
							"windDirection":      map[string]any{"unitCode": "wmoUnit:degree_(angle)", "value": 270.0},
							"barometricPressure": map[string]any{"unitCode": "wmoUnit:Pa", "value": 101325.0},
							"seaLevelPressure":   map[string]any{"unitCode": "wmoUnit:Pa", "value": 101325.0},
							"visibility":         map[string]any{"unitCode": "wmoUnit:m", "value": 16093.44},
						},
					},
				},
			})
		case r.URL.Path == "/gridpoints/BOX/70,90/forecast":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{
					"periods": []any{
						map[string]any{
							"startTime":                  "2026-11-24T18:00:00-05:00",
							"isDaytime":                  false,
							"temperature":                50.0,
							"temperatureUnit":            "F",
							"probabilityOfPrecipitation": map[string]any{"unitCode": "wmoUnit:percent", "value": 20.0},
							"relativeHumidity":           map[string]any{"unitCode": "wmoUnit:percent", "value": 60.0},
							"dewpoint":                   map[string]any{"unitCode": "wmoUnit:degC", "value": 5.0},
							"windSpeed":                  "5 to 15 mph",
							"windDirection":              "NW",
							"icon":                       "https://api.weather.gov/icons/land/night/skc?size=medium",
							"shortForecast":              "Clear",
							"detailedForecast":           "Clear overnight with a low around 50.",
						},
					},
				},
			})
		case r.URL.Path == "/gridpoints/BOX/70,90/forecast/hourly":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{
					"periods": []any{
						map[string]any{
							"startTime":                  "2026-11-24T14:00:00-05:00",
							"isDaytime":                  true,
							"temperature":                68.0,
							"temperatureUnit":            "F",
							"probabilityOfPrecipitation": map[string]any{"unitCode": "wmoUnit:percent", "value": 10.0},
							"windSpeed":                  "10 mph",
							"windDirection":              "W",
							"icon":                       "https://api.weather.gov/icons/land/day/sct?size=medium",
							"shortForecast":              "Partly Sunny",
						},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestNWSConfigFlowEntitiesAndServices(t *testing.T) {
	var failObs atomic.Bool
	srv := newFakeNWSServer(t, &failObs)

	h := core.New(core.Options{ConfigDir: t.TempDir()})
	ce := configentries.New(h, configentries.Options{})
	regs := registry.New(h, registry.Options{ConfigEntries: ce})
	em := entity.NewManager(h, regs, entity.Options{})
	weather.Setup(em)
	sensor.Setup(em)

	cfg := coreconfig.New(h, coreconfig.Options{})
	units.SetFor(h, units.USCustomary)
	ce.Attach(configentries.Env{Entities: em, Registries: regs, Component: em.Component})
	Register(Options{
		Hass:          h,
		Config:        cfg,
		Registries:    regs,
		ConfigEntries: ce,
		HTTPClient:    srv.Client(),
		BaseURL:       srv.URL,
	})

	ctx := context.Background()

	// 1. Start config flow -> menu with location/entity
	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Flow.Init: %v", err)
	}
	if res.Type != flow.Menu || res.StepID != configentries.SourceUser {
		t.Fatalf("got menu (%v, %q), want (menu, user)", res.Type, res.StepID)
	}

	// 2. Choose "location" menu option
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf("next_step_id", "location"))
	if err != nil {
		t.Fatalf("Flow.Configure menu: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "location" {
		t.Fatalf("got (%v, %q), want (form, location)", res.Type, res.StepID)
	}

	// 3. Submit location + api_key -> creates entry titled "KBOS"
	input := pyval.NewDict()
	_ = input.Set(ConfAPIKey, "user@example.com")
	_ = input.Set(ConfLocation, pyval.DictOf(ConfLatitude, 42.3601, ConfLongitude, -71.0589))
	res, err = ce.Flows().Configure(res.FlowID, input)
	if err != nil {
		t.Fatalf("Flow.Configure location: %v", err)
	}
	if res.Type != flow.CreateEntry || res.Title == nil || *res.Title != "KBOS" {
		t.Fatalf("got (%v, %v), want (create_entry, KBOS)", res.Type, res.Title)
	}
	entries := ce.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	if st, _ := entries[0].State(); st == configentries.NotLoaded {
		if _, err := ce.Setup(ctx, entries[0].EntryID); err != nil {
			t.Fatalf("ce.Setup: %v", err)
		}
	}
	h.BlockTillDone()

	// Verify weather entity state & converted US Customary attributes.
	const weatherEntityID = "weather.nws_42_3601_71_0589_kbos"
	st := h.States.Get(weatherEntityID)
	if st == nil {
		es, reason := entries[0].State()
		t.Fatalf("missing %s state; entryState=%v reason=%v states=%v", weatherEntityID, es, reason, h.States.All())
	}
	if st.State != weather.ConditionPartlyCloudy {
		t.Fatalf("state = %q, want %q", st.State, weather.ConditionPartlyCloudy)
	}
	if got, _ := st.Attributes.GetStr(weather.AttrTemperature); got != 68.0 {
		t.Fatalf("temperature = %v, want 68.0", got)
	}
	if got, _ := st.Attributes.GetStr(weather.AttrPressure); got != 29.92 {
		t.Fatalf("pressure = %v, want 29.92", got)
	}
	if got, _ := st.Attributes.GetStr(weather.AttrWindSpeed); got != 10.0 {
		t.Fatalf("wind_speed = %v, want 10.0", got)
	}
	if got, _ := st.Attributes.GetStr(weather.AttrVisibility); got != 10.0 {
		t.Fatalf("visibility = %v, want 10.0", got)
	}

	// Verify weather.get_forecasts (twice_daily)
	fcCall := pyval.DictOf("entity_id", weatherEntityID, "type", weather.ForecastTwiceDaily)
	resp, err := h.Services.Call(ctx, weather.Domain, weather.ServiceGetForecasts, fcCall, core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("weather.get_forecasts: %v", err)
	}
	entResp, _ := resp.GetStr(weatherEntityID)
	fcList, _ := entResp.(*pyval.Dict).GetStr("forecast")
	fl := fcList.(*pyval.List)
	if len(fl.Items) != 1 {
		t.Fatalf("twice_daily forecast len = %d, want 1", len(fl.Items))
	}
	first := fl.Items[0].(*pyval.Dict)
	if cond, _ := first.GetStr(weather.AttrForecastCondition); cond != weather.ConditionClearNight {
		t.Fatalf("forecast condition = %v, want clear-night", cond)
	}
	if temp, _ := first.GetStr(weather.AttrForecastTemp); temp != 50.0 {
		t.Fatalf("forecast temp = %v, want 50.0", temp)
	}

	// Verify nws.get_forecasts_extra (twice_daily)
	extraResp, err := h.Services.Call(ctx, Domain, ServiceGetForecastsExtra, fcCall, core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("nws.get_forecasts_extra: %v", err)
	}
	extraEnt, _ := extraResp.GetStr(weatherEntityID)
	extraList, _ := extraEnt.(*pyval.Dict).GetStr("forecast")
	efl := extraList.(*pyval.List)
	if len(efl.Items) != 1 {
		t.Fatalf("extra forecast len = %d, want 1", len(efl.Items))
	}
	efirst := efl.Items[0].(*pyval.Dict)
	if desc, _ := efirst.GetStr(AttrForecastDetailedDescription); desc != "Clear overnight with a low around 50." {
		t.Fatalf("detailed_description = %v", desc)
	}

	// Verify all 12 sensors are registered in entity registry (disabled by default).
	regSensors := regs.Entities.ForConfigEntry(entries[0].EntryID)
	var sensorCount int
	for _, re := range regSensors {
		if strings.HasPrefix(re.EntityID, "sensor.") {
			sensorCount++
		}
	}
	if sensorCount != 12 {
		t.Fatalf("registered sensors = %d, want 12", sensorCount)
	}

	// Unload cleanly.
	if _, err := ce.Unload(ctx, entries[0].EntryID); err != nil {
		t.Fatalf("Unload: %v", err)
	}
}

func TestClientConcurrentFetchForecastRace(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/geo+json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/points/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{
					"observationStations": "/stations",
					"forecast":            "/forecast",
					"forecastHourly":      "/forecast/hourly",
				},
			})
		case r.URL.Path == "/forecast" || r.URL.Path == "/forecast/hourly":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{
					"periods": []map[string]any{
						{"startTime": "2026-06-15T12:00:00-04:00", "isDaytime": true, "temperature": 72.0, "temperatureUnit": "F"},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	c := NewClient(40.0, -75.0, "test@example.com", srv.Client(), srv.URL)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(hourly bool) {
			defer wg.Done()
			if _, err := c.FetchForecast(context.Background(), hourly); err != nil {
				t.Errorf("FetchForecast(%v): %v", hourly, err)
			}
		}(i%2 == 0)
	}
	wg.Wait()
}

func TestNWSPollFailureRetentionAndExpiry(t *testing.T) {
	var failObs atomic.Bool
	srv := newFakeNWSServer(t, &failObs)

	h := core.New(core.Options{ConfigDir: t.TempDir()})
	ce := configentries.New(h, configentries.Options{})
	regs := registry.New(h, registry.Options{ConfigEntries: ce})
	opts := Options{
		Hass:          h,
		Registries:    regs,
		ConfigEntries: ce,
		HTTPClient:    srv.Client(),
		BaseURL:       srv.URL,
		Log:           h.Log,
	}
	ctx := context.Background()
	entryData := pyval.DictOf(ConfAPIKey, "user@example.com", ConfLatitude, 42.3601, ConfLongitude, -71.0589, ConfStation, "KBOS")
	entry, err := ce.Add(ctx, configentries.NewEntry{Domain: Domain, Title: "KBOS", Data: entryData})
	if err != nil {
		t.Fatalf("ce.Add: %v", err)
	}
	newClient := func(lat, lon float64, apiKey string) *Client {
		return NewClient(lat, lon, apiKey, srv.Client(), srv.URL)
	}
	rt, err := setupRuntime(ctx, opts, entry, newClient)
	if err != nil {
		t.Fatalf("setupRuntime: %v", err)
	}
	obs, avail := rt.observation()
	if !avail || obs == nil {
		t.Fatalf("initial obs = (%v, %v), want available", obs, avail)
	}

	// Failure within observationValidTime retains stale observation.
	failObs.Store(true)
	if ok := rt.refreshAll(ctx); ok {
		t.Fatal("refreshAll should return false when observations fail")
	}
	obs, avail = rt.observation()
	if !avail || obs == nil {
		t.Fatalf("stale obs within valid window = (%v, %v), want retained", obs, avail)
	}

	// Backdate obsLastSuccess past observationValidTime -> obsAvailable becomes false.
	rt.mu.Lock()
	rt.obsLastSuccess = time.Now().Add(-observationValidTime - time.Minute)
	rt.mu.Unlock()
	if ok := rt.refreshAll(ctx); ok {
		t.Fatal("refreshAll should still return false while failing")
	}
	if _, avail := rt.observation(); avail {
		t.Fatal("obsAvailable should be false after observationValidTime expiry")
	}

	// Recovery restores obsAvailable.
	failObs.Store(false)
	if ok := rt.refreshAll(ctx); !ok {
		t.Fatal("refreshAll should succeed after recovery")
	}
	if _, avail := rt.observation(); !avail {
		t.Fatal("obsAvailable should be true after recovery")
	}
}

func TestNWSEntityFlowReconfigureAndRelocate(t *testing.T) {
	var failAll atomic.Bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failAll.Load() {
			http.Error(w, "upstream down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/geo+json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/points/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{
					"observationStations": srv.URL + "/gridpoints/BOX/71,90/stations",
					"forecast":            srv.URL + "/gridpoints/BOX/71,90/forecast",
					"forecastHourly":      srv.URL + "/gridpoints/BOX/71,90/forecast/hourly",
				},
			})
		case r.URL.Path == "/gridpoints/BOX/71,90/stations":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{"properties": map[string]any{"stationIdentifier": "KBOS"}},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/stations/"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"features": []map[string]any{
					{"properties": map[string]any{
						"timestamp":   "2026-06-15T12:00:00+00:00",
						"temperature": map[string]any{"value": 20.0, "unitCode": "wmoUnit:degC"},
					}},
				},
			})
		case r.URL.Path == "/gridpoints/BOX/71,90/forecast" || r.URL.Path == "/gridpoints/BOX/71,90/forecast/hourly":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"properties": map[string]any{
					"periods": []map[string]any{
						{"startTime": "2026-06-15T12:00:00-04:00", "isDaytime": true, "temperature": 70.0, "temperatureUnit": "F"},
					},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	h := core.New(core.Options{ConfigDir: t.TempDir()})
	ce := configentries.New(h, configentries.Options{})
	regs := registry.New(h, registry.Options{ConfigEntries: ce})
	em := entity.NewManager(h, regs, entity.Options{})
	weather.Setup(em)
	sensor.Setup(em)
	cfg := coreconfig.New(h, coreconfig.Options{})
	units.SetFor(h, units.USCustomary)
	ce.Attach(configentries.Env{Entities: em, Registries: regs, Component: em.Component})
	Register(Options{
		Hass:          h,
		Config:        cfg,
		Registries:    regs,
		ConfigEntries: ce,
		HTTPClient:    srv.Client(),
		BaseURL:       srv.URL,
	})

	ctx := context.Background()
	locEnt, err := regs.Entities.GetOrCreate("device_tracker", "test", "phone", registry.EntityCreate{
		SuggestedObjectID: registry.Str("phone"),
	})
	if err != nil {
		t.Fatalf("GetOrCreate: %v", err)
	}

	// 1. Start entity flow: missing entity -> entity_not_found; no coords -> entity_no_coordinates.
	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf("next_step_id", "entity"))
	if err != nil || res.StepID != "entity" {
		t.Fatalf("menu->entity: (%v, %v)", res, err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(ConfAPIKey, "u@example.com", ConfLocationEntity, "device_tracker.missing"))
	if err != nil || res.Type != flow.Form {
		t.Fatalf("missing entity: (%v, %v)", res, err)
	}
	if e, _ := res.Errors.GetStr("base"); e != "entity_not_found" {
		t.Fatalf("error = %v, want entity_not_found", e)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(ConfAPIKey, "u@example.com", ConfLocationEntity, locEnt.EntityID))
	if err != nil || res.Type != flow.Form {
		t.Fatalf("no coords: (%v, %v)", res, err)
	}
	if e, _ := res.Errors.GetStr("base"); e != "entity_no_coordinates" {
		t.Fatalf("error = %v, want entity_no_coordinates", e)
	}

	// Set coordinates and submit valid entity flow.
	_ = h.States.Set(locEnt.EntityID, "home", pyval.DictOf("latitude", 42.3601, "longitude", -71.0589), core.SetOptions{})
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(ConfAPIKey, "u@example.com", ConfLocationEntity, locEnt.EntityID))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("create entity entry: (%v, %v)", res, err)
	}
	entries := ce.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("entries = %d, want 1", len(entries))
	}
	if st, _ := entries[0].State(); st == configentries.NotLoaded {
		if _, err := ce.Setup(ctx, entries[0].EntryID); err != nil {
			t.Fatalf("ce.Setup: %v", err)
		}
	}
	h.BlockTillDone()

	// 2. Relocate: move >500m away (success) and while failing (keeps previous station).
	_ = h.States.Set(locEnt.EntityID, "not_home", pyval.DictOf("latitude", 42.4000, "longitude", -71.1000), core.SetOptions{})
	h.BlockTillDone()

	failAll.Store(true)
	_ = h.States.Set(locEnt.EntityID, "not_home", pyval.DictOf("latitude", 42.5000, "longitude", -71.2000), core.SetOptions{})
	h.BlockTillDone()
	failAll.Store(false)

	// 3. Reconfigure flow for entity-tracked entry (show form + submit).
	recCtx := pyval.DictOf("source", configentries.SourceReconfigure, "entry_id", entries[0].EntryID)
	rec, err := ce.Flows().Init(Domain, recCtx, nil)
	if err != nil || rec.Type != flow.Form || rec.StepID != configentries.SourceReconfigure {
		t.Fatalf("reconfigure init: (%v, %v)", rec, err)
	}

	// 4. Entity registry disabled_by update triggers ScheduleReload cleanly.
	_ = h.Bus.Fire(registry.EventEntityRegistryUpdated, pyval.DictOf(
		"action", "update",
		"entity_id", locEnt.EntityID,
		"changes", pyval.DictOf("disabled_by", nil),
	), core.OriginLocal, nil)
	h.BlockTillDone()

	if _, err := ce.Unload(ctx, entries[0].EntryID); err != nil {
		t.Fatalf("Unload: %v", err)
	}
}
