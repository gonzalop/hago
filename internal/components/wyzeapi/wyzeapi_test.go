package wyzeapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/siren"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wyze"
)

type fakeWyzeServer struct {
	srv *httptest.Server

	mu            sync.Mutex
	quickrunCalls []map[string]any
	lockActions   []string
	fanModes      []string
	bulbCalls     int
	thermoCalls   int
	garageCalls   int
	hmsCalls      int
}

func newFakeWyzeServer(t *testing.T) *fakeWyzeServer {
	t.Helper()
	f := &fakeWyzeServer{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/user/login":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token":  "tok-login",
				"refresh_token": "ref-login",
			})
		case "/app/user/refresh_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"access_token":  "tok-refreshed",
					"refresh_token": "ref-refreshed",
				},
			})
		case "/app/v2/platform/get_user_profile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"data": map[string]any{"notification": true},
			})
		case "/app/v2/home_page/get_object_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"device_list": []map[string]any{
						{
							"product_type":  "Light",
							"product_model": "WLPA19",
							"mac":           "BULB1",
							"nickname":      "Fireplace left",
							"device_params": map[string]any{"ip": "10.0.0.10"},
						},
						{
							"product_type":  "Plug",
							"product_model": "WLPP1",
							"mac":           "PLUG1",
							"nickname":      "Tuner",
							"device_params": map[string]any{"ip": "10.0.0.11"},
						},
						{
							"product_type":  "Common",
							"product_model": "LD_SS1",
							"mac":           "WALL1",
							"nickname":      "TV room",
						},
						{
							"product_type":  "Camera",
							"product_model": "WYZE_CAKP2JFUS",
							"mac":           "CAM1",
							"nickname":      "Garage cam",
							"device_params": map[string]any{"dongle_product_model": "HL_CFL"},
						},
						{
							"product_type":  "Camera",
							"product_model": "WVOD1",
							"mac":           "CAMBAT1",
							"nickname":      "Outdoor Cam 1",
							"device_params": map[string]any{"electricity": "88"},
						},
						{
							"product_type":  "Lock",
							"product_model": "YD.LO1",
							"mac":           "YD.LO1.LOCK1",
							"nickname":      "Front Door lock",
						},
						{
							"product_type":  "Common",
							"product_model": "CO_AP1",
							"mac":           "AP1",
							"nickname":      "Air Purifier",
						},
						{
							"product_type":  "Common",
							"product_model": "BS_WK1",
							"mac":           "IRR1",
							"nickname":      "Sprinkler",
						},
						{
							"product_type":  "Camera",
							"product_model": "WYZE_CAKP2JFUS",
							"mac":           "GARAGECAM1",
							"nickname":      "Garage Cam",
							"device_params": map[string]any{"dongle_product_model": "HL_CGDC"},
						},
						{
							"product_type":  "Thermostat",
							"product_model": "CO_EA1",
							"mac":           "THERMO1",
							"nickname":      "Hallway Thermostat",
						},
						{
							"product_type":  "MotionSensor",
							"product_model": "PIR3U",
							"mac":           "MOTION1",
							"nickname":      "Entry Motion",
							"device_params": map[string]any{"motion_state": 1},
						},
						{
							"product_type":  "ContactSensor",
							"product_model": "DWS3U",
							"mac":           "CONTACT1",
							"nickname":      "Back Door",
							"device_params": map[string]any{"open_close_state": 0},
						},
						{
							"product_type":  "LeakSensor",
							"product_model": "WS3U",
							"mac":           "LEAK1",
							"nickname":      "Basement Leak",
							"device_params": map[string]any{"ws_detect_state": 1},
						},
					},
				},
			})
		case "/app/v2/device/get_property_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"property_list": []map[string]any{
						{"pid": "P3", "value": "1"},
						{"pid": "P5", "value": "1"},
						{"pid": "P1501", "value": "80"},
						{"pid": "P1502", "value": "3500"},
						{"pid": "P1049", "value": "0"},
						{"pid": "P1056", "value": "1"},
						{"pid": "P1", "value": "1"},
						{"pid": "P1047", "value": "1"},
					},
				},
			})
		case "/app/v2/device/get_event_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{"event_list": []any{}},
			})
		case "/app/v2/auto/run_action":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["action_key"] == "garage_door_trigger" {
				f.mu.Lock()
				f.garageCalls++
				f.mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "1"})
		case "/platform/v2/membership/get_plan_binding_list_by_user":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"message": "ok",
				"data": []map[string]any{
					{"deviceList": []map[string]any{{"device_id": "hms-999"}}},
				},
			})
		case "/api/v1/monitoring/v1/profile/state-status":
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "home"})
		case "/api/v1/reme-alarm", "/api/v1/monitoring/v1/profile/active":
			f.mu.Lock()
			f.hmsCalls++
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"message": "ok"})
		case "/app/v2/device_list/set_property_list":
			f.mu.Lock()
			f.bulbCalls++
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "1"})
		case "//plugin/sirius/get_iot_prop", "/plugin/sirius/get_iot_prop":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{
					"props": map[string]any{
						"iot_state":         "connected",
						"switch-power":      true,
						"switch-iot":        false,
						"single_press_type": 1,
					},
				},
			})
		case "/openapi/lock/v1/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ErrNo": 0,
				"device": map[string]any{
					"onoff_line":       1,
					"door_open_status": 0,
					"power":            90,
					"keypad":           map[string]any{"power": 80},
					"locker_status":    map[string]any{"hardlock": 1},
				},
			})
		case "/openapi/lock/v1/control":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.lockActions = append(f.lockActions, body["action"].(string))
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"ErrNo": 0})
		case "/plugin/earth/get_iot_prop":
			if r.URL.Query().Get("did") == "THERMO1" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 1,
					"data": map[string]any{
						"props": map[string]any{
							"temp_unit":        "F",
							"cool_sp":          "74",
							"heat_sp":          "66",
							"fan_mode":         "auto",
							"mode_sys":         "heat",
							"current_scenario": "home",
							"temperature":      "68.5",
							"humidity":         "42",
							"iot_state":        "connected",
							"working_state":    "heating",
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{
					"props": map[string]any{
						"iot_state": "connected",
						"fan_mode":  "auto",
					},
				},
			})
		case "/plugin/earth/set_iot_prop_by_topic":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["did"] == "THERMO1" {
				f.mu.Lock()
				f.thermoCalls++
				f.mu.Unlock()
			} else if props, ok := body["props"].(map[string]any); ok {
				if m, ok := props["fan_mode"].(string); ok {
					f.mu.Lock()
					f.fanModes = append(f.fanModes, m)
					f.mu.Unlock()
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1})
		case "/plugin/earth/get_air_prop":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{"settings": map[string]any{"aqi": 15}},
			})
		case "/plugin/earth/query_air_history":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": []map[string]any{{"max_aqi": 22, "avg": 14}},
			})
		case "/plugin/irrigation/get_iot_prop":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{
					"props": map[string]any{
						"iot_state": "connected",
						"RSSI":      -58,
						"IP":        "10.0.0.20",
						"ssid":      "YardNet",
						"sn":        "IRR-SN1",
					},
				},
			})
		case "/plugin/irrigation/zone":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{
					"zones": []map[string]any{
						{"zone_number": 1, "name": "Front Yard", "enabled": true, "zone_id": "z1", "smart_duration": 600},
						{"zone_number": 2, "name": "Disabled Zone", "enabled": false, "zone_id": "z2", "smart_duration": 300},
					},
				},
			})
		case "/plugin/irrigation/quickrun":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.mu.Lock()
			f.quickrunCalls = append(f.quickrunCalls, body)
			f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "1"})
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func setupWyzeTestEnv(t *testing.T, srv *fakeWyzeServer) (*core.Hass, *configentries.Manager, *registry.Registries) {
	t.Helper()
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	ce := configentries.New(h, configentries.Options{})
	if err := ce.Load(); err != nil {
		t.Fatalf("ce.Load: %v", err)
	}
	reg := registry.New(h, registry.Options{ConfigEntries: ce})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	em := entity.NewManager(h, reg, entity.Options{})
	switchcomp.Setup(em)
	light.Setup(em)
	camera.Setup(em)
	siren.Setup(em)
	lock.Setup(em)
	fan.Setup(em)
	button.Setup(em)
	number.Setup(em)
	sensor.Setup(em)
	climate.Setup(em)
	cover.Setup(em)
	alarmcontrolpanel.Setup(em)
	binarysensor.Setup(em)

	ce.Attach(configentries.Env{
		Registries: reg,
		Component:  em.Component,
	})
	Register(Options{
		Hass:             h,
		ConfigEntries:    ce,
		PollInterval:     50 * time.Millisecond,
		LockPollInterval: 50 * time.Millisecond,
		NewAuth: func(email, password, keyID, apiKey string) (*wyze.AuthLib, error) {
			return wyze.NewAuthLib(
				wyze.WithHTTPClient(srv.srv.Client()),
				wyze.WithBaseURLs(srv.srv.URL, srv.srv.URL),
				wyze.WithCredentials(email, password, keyID, apiKey),
			)
		},
		NewClient: func(_ context.Context, _ *configentries.Entry, tokenCB wyze.TokenCallback) (*wyze.Client, error) {
			auth, err := wyze.NewAuthLib(
				wyze.WithHTTPClient(srv.srv.Client()),
				wyze.WithBaseURLs(srv.srv.URL, srv.srv.URL),
				wyze.WithToken(wyze.NewToken("tok-init", "ref-init", float64(time.Now().Add(time.Hour).Unix()))),
				wyze.WithTokenCallback(tokenCB),
			)
			if err != nil {
				return nil, err
			}
			cli := wyze.NewClient(auth)
			cli.SetAllBaseURLs(srv.srv.URL)
			return cli, nil
		},
	})
	h.Start()
	t.Cleanup(func() { h.Stop(context.Background()) })
	return h, ce, reg
}

func waitForState(t *testing.T, h *core.Hass, entityID, want string) *core.State {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := h.States.Get(entityID); st != nil && st.State == want {
			return st
		}
		time.Sleep(15 * time.Millisecond)
	}
	st := h.States.Get(entityID)
	got := "<nil>"
	if st != nil {
		got = st.State
	}
	t.Fatalf("entity %s: got state %q, want %q", entityID, got, want)
	return nil
}

func TestWyzeAPISetupPlatformsAndServices(t *testing.T) {
	srv := newFakeWyzeServer(t)
	h, ce, reg := setupWyzeTestEnv(t, srv)

	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Flows.Init: %v", err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfUsername, "user@example.com",
		ConfPassword, "secret",
		ConfKeyID, "key-1",
		ConfAPIKey, "api-1",
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("Flows.Configure: res=%+v err=%v", res, err)
	}
	entries := ce.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	entry := entries[0]
	ce.Wait()
	t.Cleanup(func() { _, _ = ce.Unload(context.Background(), entry.EntryID) })

	// Verify exact ha-wyzeapi unique_ids across all 9 platforms.
	wantUniqueIDs := []struct {
		domain string
		uid    string
	}{
		{"switch", WyzeNotificationToggle},
		{"switch", "PLUG1-switch"},
		{"switch", "WALL1-switch"},
		{"switch", "CAM1-switch"},
		{"switch", "CAM1-notification_switch"},
		{"switch", "CAM1-motion_switch"},
		{"light", "BULB1"},
		{"light", "CAM1-floodlight"},
		{"camera", "CAM1"},
		{"siren", "CAM1-siren"},
		{"lock", "YD.LO1.LOCK1"},
		{"fan", "AP1-fan"},
		{"button", "Start IRR1-zone-1"},
		{"button", "Stop All IRR1"},
		{"number", "IRR1-zone-1-quickrun-duration"},
		{"sensor", "Front Door lock.lock_battery"},
		{"sensor", "Front Door lock.keypad_battery"},
		{"sensor", "Outdoor Cam 1.battery"},
		{"sensor", "AP1-aqi"},
		{"sensor", "AP1-hourly-max-aqi"},
		{"sensor", "IRR1-rssi"},
		{"sensor", "IRR1-ip"},
		{"sensor", "IRR1-ssid"},
	}

	entityByUID := map[string]string{}
	for _, want := range wantUniqueIDs {
		eid := reg.Entities.GetEntityID(want.domain, Domain, want.uid)
		if eid == "" {
			t.Errorf("missing registered entity domain=%s unique_id=%q", want.domain, want.uid)
			continue
		}
		entityByUID[want.domain+":"+want.uid] = eid
	}

	// Wait for initial poll to populate states.
	waitForState(t, h, entityByUID["light:BULB1"], "on")
	waitForState(t, h, entityByUID["lock:YD.LO1.LOCK1"], "locked")
	waitForState(t, h, entityByUID["fan:AP1-fan"], "on")
	waitForState(t, h, entityByUID["sensor:AP1-aqi"], "15")
	waitForState(t, h, entityByUID["sensor:AP1-hourly-max-aqi"], "22")
	waitForState(t, h, entityByUID["sensor:Front Door lock.lock_battery"], "90")
	waitForState(t, h, entityByUID["sensor:Outdoor Cam 1.battery"], "88")
	waitForState(t, h, entityByUID["switch:"+WyzeNotificationToggle], "on")

	// Test lock unlock service.
	ctx := context.Background()
	if _, err := h.Services.Call(ctx, "lock", "unlock", pyval.DictOf("entity_id", entityByUID["lock:YD.LO1.LOCK1"]), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("lock.unlock: %v", err)
	}
	srv.mu.Lock()
	if len(srv.lockActions) != 1 || srv.lockActions[0] != "remoteUnlock" {
		t.Fatalf("lock actions = %v, want [remoteUnlock]", srv.lockActions)
	}
	srv.mu.Unlock()

	// Test fan.set_percentage -> "max" (75%).
	if _, err := h.Services.Call(ctx, "fan", "set_percentage", pyval.DictOf("entity_id", entityByUID["fan:AP1-fan"], "percentage", int64(75)), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("fan.set_percentage: %v", err)
	}
	srv.mu.Lock()
	if len(srv.fanModes) != 1 || srv.fanModes[0] != "max" {
		t.Fatalf("fanModes = %v, want [max]", srv.fanModes)
	}
	srv.mu.Unlock()

	// Test irrigation number.set_value (15 min) + button.press -> 900s quickrun.
	if _, err := h.Services.Call(ctx, "number", "set_value", pyval.DictOf("entity_id", entityByUID["number:IRR1-zone-1-quickrun-duration"], "value", 15.0), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("number.set_value: %v", err)
	}
	if _, err := h.Services.Call(ctx, "button", "press", pyval.DictOf("entity_id", entityByUID["button:Start IRR1-zone-1"]), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("button.press: %v", err)
	}
	srv.mu.Lock()
	if len(srv.quickrunCalls) != 1 {
		t.Fatalf("quickrunCalls = %d, want 1", len(srv.quickrunCalls))
	}
	runs, _ := srv.quickrunCalls[0]["zone_runs"].([]any)
	if len(runs) != 1 {
		t.Fatalf("zone_runs = %v, want 1 item", runs)
	}
	run0, _ := runs[0].(map[string]any)
	if got := run0["duration"]; got != float64(900) {
		t.Fatalf("duration = %v, want 900", got)
	}
	srv.mu.Unlock()

	// Unload cleanly.
	if _, err := ce.Unload(ctx, entry.EntryID); err != nil {
		t.Fatalf("ce.Unload: %v", err)
	}
}

func TestWyzeAPIConfigAndOptionsFlow(t *testing.T) {
	srv := newFakeWyzeServer(t)
	_, ce, _ := setupWyzeTestEnv(t, srv)

	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init config flow: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "user" {
		t.Fatalf("got result %+v, want user form", res)
	}

	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfUsername, "user@example.com",
		ConfPassword, "secret",
		ConfKeyID, "key-1",
		ConfAPIKey, "api-1",
	))
	if err != nil {
		t.Fatalf("Configure user step: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("got result %+v, want create_entry", res)
	}
	entries := ce.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	entry := entries[0]
	ce.Wait()
	t.Cleanup(func() { _, _ = ce.Unload(context.Background(), entry.EntryID) })

	// Options flow.
	optRes, err := ce.OptionsFlows().Init(entry.EntryID, nil, nil)
	if err != nil {
		t.Fatalf("Init options flow: %v", err)
	}
	if optRes.Type != flow.Form || optRes.StepID != "init" {
		t.Fatalf("got options result %+v, want init form", optRes)
	}
	optRes, err = ce.OptionsFlows().Configure(optRes.FlowID, pyval.DictOf(ConfBulbLocalControl, false))
	if err != nil {
		t.Fatalf("Configure options flow: %v", err)
	}
	if optRes.Type != flow.CreateEntry {
		t.Fatalf("got options result %+v, want create_entry", optRes)
	}
}

func TestWyzeAPIPhase3PlatformsAndServices(t *testing.T) {
	srv := newFakeWyzeServer(t)
	h, ce, reg := setupWyzeTestEnv(t, srv)

	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Flows.Init: %v", err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		ConfUsername, "user@example.com",
		ConfPassword, "secret",
		ConfKeyID, "key-1",
		ConfAPIKey, "api-1",
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("Configure: res=%+v err=%v", res, err)
	}
	ce.Wait()
	entries := ce.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	t.Cleanup(func() { _, _ = ce.Unload(context.Background(), entries[0].EntryID) })

	findByUID := func(platform, uid string) string {
		t.Helper()
		eid := reg.Entities.GetEntityID(platform, Domain, uid)
		if eid == "" {
			t.Fatalf("entity not found: platform=%s unique_id=%s", platform, uid)
		}
		return eid
	}

	// Verify unique IDs and initial states for Phase 3 platforms.
	thermoID := findByUID(climate.Domain, "THERMO1")
	coverID := findByUID(cover.Domain, "GARAGECAM1_GarageDoor")
	alarmID := findByUID(alarmcontrolpanel.Domain, "hms-999")
	motionID := findByUID(binarysensor.Domain, "MOTION1-motion")
	contactID := findByUID(binarysensor.Domain, "CONTACT1-motion")
	leakID := findByUID(binarysensor.Domain, "LEAK1-motion")

	waitForState(t, h, thermoID, climate.HVACHeat)
	waitForState(t, h, coverID, "open")
	waitForState(t, h, alarmID, alarmcontrolpanel.StateArmedHome)
	waitForState(t, h, motionID, "on")
	waitForState(t, h, contactID, "off")
	waitForState(t, h, leakID, "on")

	// Climate services (Hass test instance uses °C, entity converts to native °F).
	ctx := context.Background()
	if _, err := h.Services.Call(ctx, climate.Domain, climate.ServiceSetTemperature, pyval.DictOf(
		"entity_id", thermoID,
		climate.AttrTemperature, float64(21),
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("climate.set_temperature: %v", err)
	}
	if _, err := h.Services.Call(ctx, climate.Domain, climate.ServiceSetHVACMode, pyval.DictOf(
		"entity_id", thermoID,
		climate.AttrHVACMode, climate.HVACAuto,
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("climate.set_hvac_mode: %v", err)
	}
	if _, err := h.Services.Call(ctx, climate.Domain, climate.ServiceSetFanMode, pyval.DictOf(
		"entity_id", thermoID,
		climate.AttrFanMode, climateFanOn,
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("climate.set_fan_mode: %v", err)
	}
	if _, err := h.Services.Call(ctx, climate.Domain, climate.ServiceSetPresetMode, pyval.DictOf(
		"entity_id", thermoID,
		climate.AttrPresetMode, climatePresetAway,
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("climate.set_preset_mode: %v", err)
	}

	// Cover services.
	if _, err := h.Services.Call(ctx, cover.Domain, "open_cover", pyval.DictOf(
		"entity_id", coverID,
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("cover.open_cover: %v", err)
	}
	if _, err := h.Services.Call(ctx, cover.Domain, "close_cover", pyval.DictOf(
		"entity_id", coverID,
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("cover.close_cover: %v", err)
	}

	// Alarm control panel services.
	if _, err := h.Services.Call(ctx, alarmcontrolpanel.Domain, alarmcontrolpanel.ServiceAlarmArmAway, pyval.DictOf(
		"entity_id", alarmID,
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("alarm_arm_away: %v", err)
	}
	if _, err := h.Services.Call(ctx, alarmcontrolpanel.Domain, alarmcontrolpanel.ServiceAlarmDisarm, pyval.DictOf(
		"entity_id", alarmID,
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("alarm_disarm: %v", err)
	}

	srv.mu.Lock()
	thermoCalls, garageCalls, hmsCalls := srv.thermoCalls, srv.garageCalls, srv.hmsCalls
	srv.mu.Unlock()
	if thermoCalls != 4 {
		t.Fatalf("thermoCalls = %d, want 4", thermoCalls)
	}
	if garageCalls != 2 {
		t.Fatalf("garageCalls = %d, want 2", garageCalls)
	}
	if hmsCalls != 3 { // arm_away (1) + disarm (disable_reme + active = 2)
		t.Fatalf("hmsCalls = %d, want 3", hmsCalls)
	}
}
