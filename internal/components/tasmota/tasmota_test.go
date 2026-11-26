package tasmota

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type tasmotaEnv struct {
	h       *core.Hass
	mq      *mqtt.MQTT
	fake    *mqtt.FakeBroker
	reg     *registry.Registries
	entries *configentries.Manager
	em      *entity.Manager
}

func setupTasmotaTest(t *testing.T) *tasmotaEnv {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgEntriesJSON := `{
		"version": 1,
		"minor_version": 5,
		"key": "core.config_entries",
		"data": {
			"entries": [
				{
					"entry_id": "mqtt_entry_1",
					"version": 2,
					"minor_version": 1,
					"domain": "mqtt",
					"title": "MQTT",
					"data": {"broker": "127.0.0.1", "port": 1883},
					"options": {},
					"pref_disable_new_entities": false,
					"pref_disable_polling": false,
					"source": "user",
					"unique_id": null,
					"disabled_by": null,
					"created_at": "2026-01-01T00:00:00Z",
					"modified_at": "2026-01-01T00:00:00Z",
					"discovery_keys": {},
					"subentries": []
				}
			]
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, ".storage", "core.config_entries"), []byte(cfgEntriesJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("homeassistant:\n  name: Test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	h := core.New(core.Options{ConfigDir: dir})
	entries := configentries.New(h, configentries.Options{})
	if err := entries.Load(); err != nil {
		t.Fatalf("entries.Load: %v", err)
	}
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	em := entity.NewManager(h, reg, entity.Options{})
	for _, setup := range []func(*entity.Manager) *entity.Component{
		binarysensor.Setup,
		cover.Setup,
		fan.Setup,
		light.Setup,
		sensor.Setup,
		switchcomp.Setup,
	} {
		setup(em)
	}
	entries.Attach(configentries.Env{
		Registries: reg,
		Component:  em.Component,
	})
	am, err := auth.New(h, auth.Options{Lookup: auth.RegistryLookup(reg)})
	if err != nil {
		t.Fatalf("auth.New: %v", err)
	}
	yamlCfg, err := config.Load(dir, h.Log)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}

	fake := &mqtt.FakeBroker{}
	mq := mqtt.Register(mqtt.Options{
		Entities:      em,
		Auth:          am,
		ConfigEntries: entries,
		Issues:        reg.Issues,
		Config:        yamlCfg,
		Load:          func() (*config.Config, error) { return config.Load(dir, h.Log) },
		Fake:          fake,
	})
	if !mq.Setup() {
		t.Fatal("mqtt.Setup failed")
	}

	Register(Options{
		Hass:          h,
		MQTT:          mq,
		Registries:    reg,
		ConfigEntries: entries,
	})

	entries.SetupAll(context.Background())
	h.Start()
	t.Cleanup(func() { h.Stop(context.Background()) })
	entries.Wait()
	mq.Settle()

	return &tasmotaEnv{
		h:       h,
		mq:      mq,
		fake:    fake,
		reg:     reg,
		entries: entries,
		em:      em,
	}
}

func addTasmotaEntry(t *testing.T, env *tasmotaEnv) *configentries.Entry {
	t.Helper()
	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	good := pyval.NewDict()
	_ = good.Set(ConfDiscoveryPrefix, DefaultPrefix)
	res, err = env.entries.Flows().Configure(res.FlowID, good)
	if err != nil {
		t.Fatalf("Configure: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("expected create_entry, got %s", res.Type)
	}
	env.entries.Wait()
	ents := env.entries.Entries(Domain, false, false)
	if len(ents) != 1 {
		t.Fatalf("expected 1 tasmota entry, got %d", len(ents))
	}
	return ents[0]
}

func TestConfigFlow(t *testing.T) {
	env := setupTasmotaTest(t)

	res, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("Init: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "config" {
		t.Fatalf("expected config form, got type=%s step=%s", res.Type, res.StepID)
	}

	// Invalid prefix with wildcard should return form error.
	bad := pyval.NewDict()
	_ = bad.Set(ConfDiscoveryPrefix, "bad/+/prefix")
	res, err = env.entries.Flows().Configure(res.FlowID, bad)
	if err != nil {
		t.Fatalf("Configure invalid: %v", err)
	}
	if res.Type != flow.Form {
		t.Fatalf("expected form error, got %s", res.Type)
	}
	if got, _ := res.Errors.GetStr("base"); got != "invalid_discovery_topic" {
		t.Fatalf("expected invalid_discovery_topic, got %v", got)
	}

	// Valid prefix creates entry.
	good := pyval.NewDict()
	_ = good.Set(ConfDiscoveryPrefix, "tasmota/discovery/#")
	res, err = env.entries.Flows().Configure(res.FlowID, good)
	if err != nil {
		t.Fatalf("Configure valid: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("expected create_entry, got %s", res.Type)
	}

	// Second user flow aborts with single_instance_allowed.
	res2, err := env.entries.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("second Init: %v", err)
	}
	if res2.Type != flow.Abort || res2.Reason != "single_instance_allowed" {
		t.Fatalf("expected single_instance_allowed abort, got type=%s reason=%s", res2.Type, res2.Reason)
	}
}

func TestWaterMeterPulseCounterAndStatusSensors(t *testing.T) {
	env := setupTasmotaTest(t)
	entry := addTasmotaEntry(t, env)

	mac := "AABBCCDDEEFF"
	cfgJSON := `{
		"ip": "192.168.1.50",
		"dn": "Water Meter",
		"fn": ["Water Meter", null],
		"hn": "tasmota-water-1234",
		"mac": "AABBCCDDEEFF",
		"md": "ESP32-S3",
		"ofln": "Offline",
		"onln": "Online",
		"state": ["OFF", "ON", "TOGGLE", "HOLD"],
		"sw": "14.2.0",
		"t": "water_meter",
		"ft": "%prefix%/%topic%/",
		"tp": ["cmnd", "stat", "tele"],
		"rl": [0, 0, 0, 0],
		"swc": [-1, -1, -1, -1],
		"ver": 1
	}`
	sensorsJSON := `{
		"sn": {
			"Time": "2026-11-24T12:00:00",
			"COUNTER": {"C1": 42},
			"ESP32": {"Temperature": 38.5},
			"TempUnit": "C"
		},
		"ver": 1
	}`

	env.fake.Fire("tasmota/discovery/"+mac+"/config", []byte(cfgJSON), 0, true)
	env.fake.Fire("tasmota/discovery/"+mac+"/sensors", []byte(sensorsJSON), 0, true)

	// Device registered with normalized MAC.
	dev := env.reg.Devices.GetDeviceByConnection([2]string{"mac", "aa:bb:cc:dd:ee:ff"}, entry.EntryID)
	if dev == nil {
		t.Fatal("expected device registered for aa:bb:cc:dd:ee:ff")
	}
	if dev.Model == nil || *dev.Model != "ESP32-S3" {
		t.Fatalf("unexpected device model: %v", dev.Model)
	}

	// Verify pulse counter and ESP32 temperature sensors exist with exact hatasmota unique IDs.
	c1ID := env.reg.Entities.GetEntityID(sensor.Domain, Domain, mac+"_sensor_sensor_COUNTER_C1")
	if c1ID == "" {
		t.Fatal("missing COUNTER.C1 entity in registry")
	}
	tempID := env.reg.Entities.GetEntityID(sensor.Domain, Domain, mac+"_sensor_sensor_ESP32_Temperature")
	if tempID == "" {
		t.Fatal("missing ESP32.Temperature entity in registry")
	}

	// Before LWT Online, state is unavailable.
	st := env.h.States.Get(c1ID)
	if st == nil || st.State != "unavailable" {
		t.Fatalf("expected unavailable before LWT, got %+v", st)
	}

	// Bring device online via LWT.
	env.fake.Fire("tele/water_meter/LWT", []byte("Online"), 0, true)
	st = env.h.States.Get(c1ID)
	if st == nil || st.State != "unknown" {
		t.Fatalf("expected unknown after LWT before telemetry, got %+v", st)
	}

	// Publish telemetry SENSOR payload.
	env.fake.Fire("tele/water_meter/SENSOR", []byte(`{"Time":"2026-11-24T12:01:00","COUNTER":{"C1":105},"ESP32":{"Temperature":39.2}}`), 0, false)
	st = env.h.States.Get(c1ID)
	if st == nil || st.State != "105" {
		t.Fatalf("expected COUNTER.C1=105, got %+v", st)
	}
	if sc, _ := st.Attributes.GetStr("state_class"); sc != "measurement" {
		t.Fatalf("expected state_class=measurement for numeric counter, got %v", sc)
	}

	stTemp := env.h.States.Get(tempID)
	if stTemp == nil || stTemp.State != "39.2" {
		t.Fatalf("expected ESP32.Temperature=39.2, got %+v", stTemp)
	}
	if uom, _ := stTemp.Attributes.GetStr("unit_of_measurement"); uom != "°C" {
		t.Fatalf("expected °C unit, got %v", uom)
	}

	// Diagnostic status sensor (MQTT Connect Count) updates from tele/STATE.
	mqttCntID := env.reg.Entities.GetEntityID(sensor.Domain, Domain, mac+"_status_sensor_status_sensor_status_mqtt_count")
	if mqttCntID == "" {
		t.Fatal("missing status_mqtt_count entity")
	}
	env.fake.Fire("tele/water_meter/STATE", []byte(`{"MqttCount":7,"Wifi":{"LinkCount":2}}`), 0, false)
	if stCnt := env.h.States.Get(mqttCntID); stCnt == nil || stCnt.State != "7" {
		t.Fatalf("expected status_mqtt_count=7, got %+v", stCnt)
	}

	// LWT Offline marks unavailable (live LWT publish arrives with retain=false).
	env.fake.Fire("tele/water_meter/LWT", []byte("Offline"), 0, false)
	if st := env.h.States.Get(c1ID); st == nil || st.State != "unavailable" {
		t.Fatalf("expected unavailable after LWT Offline, got %+v", st)
	}

	// Empty config payload removes device and entities.
	env.fake.Fire("tasmota/discovery/"+mac+"/config", nil, 0, false)
	if env.reg.Devices.GetDeviceByConnection([2]string{"mac", "aa:bb:cc:dd:ee:ff"}, entry.EntryID) != nil {
		t.Fatal("expected device removed on empty config payload")
	}
	if env.h.States.Get(c1ID) != nil {
		t.Fatal("expected sensor state removed on empty config payload")
	}
}

func TestSwitchLightBinarySensorFanCover(t *testing.T) {
	env := setupTasmotaTest(t)
	ctx := context.Background()
	entry := addTasmotaEntry(t, env)

	mac := "00000049A3BC"
	cfgJSON := `{
		"ip": "192.168.15.10",
		"dn": "Multi",
		"fn": ["Plug", "Bulb", null, null],
		"if": 1,
		"mac": "00000049A3BC",
		"md": "Generic",
		"ofln": "Offline",
		"onln": "Online",
		"state": ["OFF", "ON", "TOGGLE", "HOLD"],
		"sw": "14.2.0",
		"t": "tasmota_multi",
		"ft": "%topic%/%prefix%/",
		"tp": ["cmnd", "stat", "tele"],
		"rl": [1, 2, 3, 3],
		"swc": [1, -1],
		"lt_st": 5,
		"ver": 1
	}`

	env.fake.Fire("tasmota/discovery/"+mac+"/config", []byte(cfgJSON), 0, true)
	env.fake.Fire("tasmota_multi/tele/LWT", []byte("Online"), 0, true)

	swID := env.reg.Entities.GetEntityID(switchcomp.Domain, Domain, mac+"_relay_relay_1")
	ltID := env.reg.Entities.GetEntityID(light.Domain, Domain, mac+"_light_light_2")
	bsID := env.reg.Entities.GetEntityID(binarysensor.Domain, Domain, mac+"_binary_sensor_switch_1")
	fanID := env.reg.Entities.GetEntityID(fan.Domain, Domain, mac+"_fan_fan_1")
	covID := env.reg.Entities.GetEntityID(cover.Domain, Domain, mac+"_shutter_shutter_1")
	if swID == "" || ltID == "" || bsID == "" || fanID == "" || covID == "" {
		t.Fatalf("missing expected entities: sw=%q lt=%q bs=%q fan=%q cov=%q", swID, ltID, bsID, fanID, covID)
	}

	// Switch, Light, Fan state updates.
	env.fake.Fire("tasmota_multi/tele/STATE", []byte(`{"POWER1":"ON","POWER2":"ON","Dimmer":50,"CT":250,"FanSpeed":2}`), 0, false)
	if st := env.h.States.Get(swID); st == nil || st.State != "on" {
		t.Fatalf("expected switch on, got %+v", st)
	}
	if st := env.h.States.Get(ltID); st == nil || st.State != "on" {
		t.Fatalf("expected light on, got %+v", st)
	}
	if st := env.h.States.Get(fanID); st == nil || st.State != "on" {
		t.Fatalf("expected fan on, got %+v", st)
	}

	// Binary sensor + Cover state updates.
	env.fake.Fire("tasmota_multi/stat/RESULT", []byte(`{"Switch1":{"Action":"ON"},"Shutter1":{"Position":75,"Direction":0}}`), 0, false)
	if st := env.h.States.Get(bsID); st == nil || st.State != "on" {
		t.Fatalf("expected binary_sensor on, got %+v", st)
	}
	if st := env.h.States.Get(covID); st == nil || st.State != "open" {
		t.Fatalf("expected cover open, got %+v", st)
	}

	// Clear prior published messages, then invoke commands.
	env.fake.Take()

	callData := pyval.NewDict()
	_ = callData.Set("entity_id", swID)
	if _, err := env.h.Services.Call(ctx, switchcomp.Domain, "turn_off", callData, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("switch.turn_off: %v", err)
	}
	covData := pyval.NewDict()
	_ = covData.Set("entity_id", covID)
	_ = covData.Set("position", int64(50))
	if _, err := env.h.Services.Call(ctx, cover.Domain, "set_cover_position", covData, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("cover.set_cover_position: %v", err)
	}

	msgs := env.fake.Take()
	if len(msgs) != 2 {
		t.Fatalf("expected 2 published commands, got %d: %+v", len(msgs), msgs)
	}
	if msgs[0].Topic != "tasmota_multi/cmnd/POWER1" || string(msgs[0].Payload) != "OFF" {
		t.Fatalf("unexpected switch publish: %+v", msgs[0])
	}
	if msgs[1].Topic != "tasmota_multi/cmnd/ShutterPosition1" || string(msgs[1].Payload) != "50" {
		t.Fatalf("unexpected cover publish: %+v", msgs[1])
	}

	// Clean unload.
	if _, err := env.entries.Unload(ctx, entry.EntryID); err != nil {
		t.Fatalf("Unload: %v", err)
	}
}

func TestTasmotaLastRestartTimeTimestamp(t *testing.T) {
	env := setupTasmotaTest(t)
	cfg := &tasmotaConfig{
		MAC:        "AABBCCDDEEFF",
		Topic:      "tasmota_ts",
		FullTopic:  "%topic%/%prefix%/",
		Prefix:     []string{"cmnd", "stat", "tele"},
		Online:     "Online",
		Offline:    "Offline",
		DeviceName: "Water Meter",
	}
	spec := tasmotaSensorSpec{
		uniqueID:      "AABBCCDDEEFF_sensor_last_restart_time",
		name:          "Last restart time",
		deviceClass:   "timestamp",
		path:          []string{"UptimeSec"},
		isRestartTime: true,
	}
	s := newTasmotaSensor(env.mq, cfg, spec)
	plat := env.em.NewPlatform(sensor.Domain, Domain, entity.PlatformOptions{})
	if err := plat.AddEntities(context.Background(), []entity.Entity{s}, false, nil); err != nil {
		t.Fatalf("AddEntities: %v", err)
	}
	env.fake.Fire("tasmota_ts/tele/LWT", []byte("Online"), 0, false)

	s.handlePayload([]byte(`{"UptimeSec":3600}`), []string{"UptimeSec"})

	dt, ok := s.NativeValue().(pyval.DateTime)
	if !ok {
		t.Fatalf("NativeValue() = %T (%v), want pyval.DateTime", s.NativeValue(), s.NativeValue())
	}
	if dt.Naive() {
		t.Fatalf("NativeValue() returned naive DateTime: %v", dt)
	}
	st := env.h.States.Get(s.EntityID())
	if st == nil || !strings.HasSuffix(st.State, "+00:00") {
		t.Fatalf("state = %+v, want UTC ISO8601 timestamp ending in +00:00", st)
	}
}
