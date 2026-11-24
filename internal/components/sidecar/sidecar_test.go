package sidecar_test

import (
	"context"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/sidecar"
	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

type testHarness struct {
	hass    *core.Hass
	reg     *registry.Registries
	ent     *entity.Manager
	entries *configentries.Manager
	sc      *sidecar.Sidecar
}

func newTestHarness(t *testing.T, dir string) *testHarness {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	entries := configentries.New(h, configentries.Options{Store: storage.Options{}})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	reg.Load()
	entries.Load()
	ent := entity.NewManager(h, reg, entity.Options{})

	nativeSetups := map[string]func(*entity.Manager) *entity.Component{
		light.Domain:      light.Setup,
		sensor.Domain:     sensor.Setup,
		switchcomp.Domain: switchcomp.Setup,
	}
	ensureComp := func(domain string) *entity.Component {
		if c := ent.Component(domain); c != nil {
			return c
		}
		if fn := nativeSetups[domain]; fn != nil {
			return fn(ent)
		}
		return nil
	}
	entries.Attach(configentries.Env{
		Registries: reg,
		Entities:   ent,
		Component:  ensureComp,
	})

	sc := sidecar.Register(sidecar.Options{
		Hass:            h,
		ConfigEntries:   entries,
		Registries:      reg,
		Entities:        ent,
		EnsureComponent: ensureComp,
		ConnectTimeout:  3 * time.Second,
		NewClient: func(rawURL, token string, opts client.Options) (*client.Client, error) {
			opts.ReconnectInitialBackoff = 20 * time.Millisecond
			opts.ReconnectMaxBackoff = 50 * time.Millisecond
			opts.PingInterval = 50 * time.Millisecond
			opts.PingTimeout = 200 * time.Millisecond
			return client.New(rawURL, token, opts)
		},
	})

	t.Cleanup(func() {
		h.Stop(context.Background())
	})
	return &testHarness{hass: h, reg: reg, ent: ent, entries: entries, sc: sc}
}

func waitFor(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestMetadataAndDomainFilter(t *testing.T) {
	if !metadata.Integration(sidecar.Domain) {
		t.Fatal("metadata.Integration(sidecar) = false, want true")
	}
	typ, ok := metadata.IntegrationType(sidecar.Domain)
	if !ok || typ != "hub" {
		t.Fatalf("metadata.IntegrationType(sidecar) = %q, %v; want hub, true", typ, ok)
	}
	if _, ok := metadata.File(sidecar.Domain, "manifest.json"); !ok {
		t.Fatal("missing sidecar manifest.json in metadata")
	}
	if _, ok := metadata.File(sidecar.Domain, "strings.json"); !ok {
		t.Fatal("missing sidecar strings.json in metadata")
	}

	f := sidecar.NewDomainFilter([]string{"mqtt"}, []string{"weather", "hue"})
	cases := []struct {
		domain, platform string
		want             bool
	}{
		{"light", "sonos", true},
		{"media_player", "sonos", true},
		{"sensor", "met", true},
		{"light", "mqtt", true},   // overridden by include_domains
		{"sensor", "hue", false},  // explicitly excluded platform
		{"weather", "met", false}, // explicitly excluded entity domain
		{"sun", "sun", false},     // default core exclusion
		{"person", "", false},     // default entity domain exclusion (no reg)
		{"sensor", "esphome", false},
		{"sidecar", "sidecar", false},
		{"sensor", "", true}, // state-only non-excluded domain
	}
	for _, tc := range cases {
		if got := f.AllowEntity(tc.domain, tc.platform); got != tc.want {
			t.Errorf("AllowEntity(%q, %q) = %v, want %v", tc.domain, tc.platform, got, tc.want)
		}
	}
}

func TestConfigAndReconfigureFlow(t *testing.T) {
	fs := client.NewFakeServer("secret-token")
	t.Cleanup(fs.Close)
	fs.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnSubscribe("subscribe_events", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return nil, nil })
	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{"a": map[string]any{}}}, nil
	})

	h := newTestHarness(t, "")
	h.hass.Start()

	// 1. User flow validates invalid URL & invalid auth before succeeding.
	res, err := h.entries.InitFlow(sidecar.Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("InitFlow: %v", err)
	}
	if res.StepID != "user" {
		t.Fatalf("step = %q, want user", res.StepID)
	}

	resErr, err := h.entries.Flows().Configure(res.FlowID, pyval.DictOf(
		sidecar.ConfURL, "ftp://bad",
		sidecar.ConfToken, "secret-token",
	))
	if err != nil {
		t.Fatalf("ContinueFlow bad url: %v", err)
	}
	if b, _ := resErr.Errors.GetStr("base"); b != "invalid_url" {
		t.Fatalf("error = %v, want invalid_url", b)
	}

	resErr, err = h.entries.Flows().Configure(res.FlowID, pyval.DictOf(
		sidecar.ConfURL, fs.URL(),
		sidecar.ConfToken, "wrong-token",
	))
	if err != nil {
		t.Fatalf("ContinueFlow bad token: %v", err)
	}
	if b, _ := resErr.Errors.GetStr("base"); b != "invalid_auth" {
		t.Fatalf("error = %v, want invalid_auth", b)
	}

	resOK, err := h.entries.Flows().Configure(res.FlowID, pyval.DictOf(
		sidecar.ConfURL, fs.URL(),
		sidecar.ConfToken, "secret-token",
		sidecar.ConfVerifySSL, false,
		sidecar.ConfExcludeDomains, pyval.NewList("media_player"),
	))
	if err != nil {
		t.Fatalf("ContinueFlow valid: %v", err)
	}
	if resOK.Type != "create_entry" {
		t.Fatalf("result type = %q (%v), want create_entry", resOK.Type, resOK.Reason)
	}

	// 2. Single instance enforcement aborts a second user flow.
	res2, err := h.entries.InitFlow(sidecar.Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("InitFlow second: %v", err)
	}
	if res2.Type != "abort" || res2.Reason != "single_instance_allowed" {
		t.Fatalf("second flow = (%q, %q), want abort/single_instance_allowed", res2.Type, res2.Reason)
	}

	// 3. Reconfigure updates URL/filters cleanly.
	fs2 := client.NewFakeServer("new-token")
	t.Cleanup(fs2.Close)
	fs2.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs2.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs2.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs2.OnSubscribe("subscribe_events", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return nil, nil })
	fs2.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{"a": map[string]any{}}}, nil
	})

	entry := h.entries.Entries(sidecar.Domain, false, false)[0]
	rec, err := h.entries.InitFlow(sidecar.Domain, pyval.DictOf(
		"source", configentries.SourceReconfigure,
		"entry_id", entry.EntryID,
	), nil)
	if err != nil {
		t.Fatalf("InitFlow reconfigure: %v", err)
	}
	recDone, err := h.entries.Flows().Configure(rec.FlowID, pyval.DictOf(
		sidecar.ConfURL, fs2.URL(),
		sidecar.ConfToken, "new-token",
		sidecar.ConfVerifySSL, true,
		sidecar.ConfIncludeDomains, pyval.NewList("mqtt"),
	))
	if err != nil {
		t.Fatalf("ContinueFlow reconfigure: %v", err)
	}
	if recDone.Type != "abort" || recDone.Reason != "reconfigure_successful" {
		t.Fatalf("reconfigure result = (%q, %q), want abort/reconfigure_successful", recDone.Type, recDone.Reason)
	}
	waitFor(t, 2*time.Second, "reconfigure reload", func() bool {
		return h.sc.Runtime(entry.EntryID) != nil
	})
}

func TestMirroringLifecycleAndDiffs(t *testing.T) {
	fs := client.NewFakeServer("tok")
	t.Cleanup(fs.Close)

	var mu sync.Mutex
	areas := []map[string]any{
		{"area_id": "area_living", "name": "Living Room"},
		{"area_id": "area_patio", "name": "Patio"},
	}
	devices := []map[string]any{
		{
			"id": "dev_hue", "name": "Hue Bridge", "manufacturer": "Signify",
			"model": "BSB002", "area_id": "area_living",
		},
		{
			"id": "dev_bulb", "name": "Floor Lamp", "manufacturer": "Signify",
			"model": "LCT015", "via_device_id": "dev_hue", "area_id": "area_living",
		},
		{
			"id": "dev_mqtt", "name": "MQTT Plug", "manufacturer": "Tasmota",
		},
	}
	regEntries := []map[string]any{
		{
			"entity_id": "light.kitchen", "unique_id": "hue-1", "platform": "hue",
			"device_id": "dev_bulb", "original_name": "Hue Kitchen",
		},
		{
			"entity_id": "sensor.patio_temp", "unique_id": "hue-2", "platform": "hue",
			"area_id": "area_patio", "original_name": "Patio Temp",
		},
		{
			"entity_id": "weather.forecast_home", "unique_id": "met-1", "platform": "met",
			"original_name": "Forecast Home",
		},
		{
			"entity_id": "light.mqtt_desk", "unique_id": "mq-1", "platform": "mqtt",
			"device_id": "dev_mqtt", "original_name": "MQTT Desk",
		},
	}
	initStates := map[string]any{
		"light.kitchen": map[string]any{
			"s": "on",
			"a": map[string]any{
				"friendly_name":      "Hue Kitchen",
				"brightness":         200,
				"supported_features": 40,
			},
		},
		"sensor.patio_temp": map[string]any{
			"s": "21.5",
			"a": map[string]any{
				"friendly_name":       "Patio Temp",
				"unit_of_measurement": "°C",
				"device_class":        "temperature",
				"state_class":         "measurement",
			},
		},
		"weather.forecast_home": map[string]any{
			"s": "sunny",
			"a": map[string]any{
				"friendly_name": "Forecast Home",
				"temperature":   22,
			},
		},
		"light.mqtt_desk": map[string]any{
			"s": "off",
			"a": map[string]any{"friendly_name": "MQTT Desk"},
		},
		"sun.sun": map[string]any{
			"s": "above_horizon",
			"a": map[string]any{"friendly_name": "Sun"},
		},
		"sensor.custom_state": map[string]any{
			"s": "active",
			"a": map[string]any{"friendly_name": "Custom State"},
		},
	}

	fs.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		defer mu.Unlock()
		return areas, nil
	})
	fs.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		defer mu.Unlock()
		return devices, nil
	})
	fs.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		defer mu.Unlock()
		return regEntries, nil
	})
	fs.OnSubscribe("subscribe_events", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return nil, nil })
	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		mu.Lock()
		defer mu.Unlock()
		return []any{map[string]any{"a": initStates}}, nil
	})

	h := newTestHarness(t, "")
	// Pre-populate hago with "Living Room" area (different ID) and native light.kitchen.
	hagoLiving, err := h.reg.Areas.Create("Living Room", registry.AreaCreate{})
	if err != nil {
		t.Fatalf("Areas.Create: %v", err)
	}
	if err := h.hass.States.Set("light.kitchen", "off", pyval.DictOf("friendly_name", "Native Kitchen"), core.SetOptions{}); err != nil {
		t.Fatalf("States.Set native: %v", err)
	}
	h.hass.Start()

	uid := sidecar.Domain
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain:       sidecar.Domain,
		Title:        sidecar.Title,
		UniqueID:     &uid,
		Source:       configentries.SourceUser,
		Version:      sidecar.ConfigFlowVersion,
		MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data:         pyval.DictOf(sidecar.ConfURL, fs.URL(), sidecar.ConfToken, "tok"),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	rt := h.sc.Runtime(entry.EntryID)
	if rt == nil {
		st, reason := entry.State()
		t.Fatalf("Runtime nil after setup (state=%v reason=%v)", st, pyval.Str(reason))
	}

	// Native light.kitchen untouched; sidecar light got non-destructive light.kitchen_2.
	if st := h.hass.States.Get("light.kitchen"); st == nil || st.State != "off" {
		t.Fatalf("native light.kitchen = %+v, want off", st)
	}
	stLight := h.hass.States.Get("light.kitchen_2")
	if stLight == nil || stLight.State != "on" {
		t.Fatalf("proxied light.kitchen_2 = %+v, want on", stLight)
	}
	if br, _ := stLight.Attributes.GetStr("brightness"); br != int64(200) {
		t.Fatalf("brightness = %#v (%T), want int64(200)", br, br)
	}
	if got := rt.HagoEntityID("light.kitchen"); got != "light.kitchen_2" {
		t.Fatalf("HagoEntityID(light.kitchen) = %q, want light.kitchen_2", got)
	}
	if sid, ok := rt.SidecarEntityID("light.kitchen_2"); !ok || sid != "light.kitchen" {
		t.Fatalf("SidecarEntityID(light.kitchen_2) = (%q, %v), want (light.kitchen, true)", sid, ok)
	}

	// Non-native domain (weather) and state-only allowed entity (sensor.custom_state) mirrored.
	if stW := h.hass.States.Get("weather.forecast_home"); stW == nil || stW.State != "sunny" {
		t.Fatalf("weather.forecast_home = %+v, want sunny", stW)
	}
	if stC := h.hass.States.Get("sensor.custom_state"); stC == nil || stC.State != "active" {
		t.Fatalf("sensor.custom_state = %+v, want active", stC)
	}

	// Excluded domains/platforms NOT mirrored (including mqtt device).
	if h.hass.States.Get("light.mqtt_desk") != nil {
		t.Fatal("light.mqtt_desk should be excluded by default")
	}
	if h.hass.States.Get("sun.sun") != nil {
		t.Fatal("sun.sun should be excluded by default")
	}
	if h.reg.Devices.GetDeviceByIdentifier([2]string{sidecar.Domain, "dev_mqtt"}, entry.EntryID) != nil {
		t.Fatal("dev_mqtt should not be mirrored when all its entities are excluded")
	}

	// Devices, via_device_id, and area matching (existing Living Room area reused without duplicating).
	devHue := h.reg.Devices.GetDeviceByIdentifier([2]string{sidecar.Domain, "dev_hue"}, entry.EntryID)
	devBulb := h.reg.Devices.GetDeviceByIdentifier([2]string{sidecar.Domain, "dev_bulb"}, entry.EntryID)
	if devHue == nil || devBulb == nil {
		t.Fatalf("missing mirrored devices: hue=%v bulb=%v", devHue, devBulb)
	}
	if devBulb.ViaDeviceID == nil || *devBulb.ViaDeviceID != devHue.ID {
		t.Fatalf("dev_bulb ViaDeviceID = %v, want %q", devBulb.ViaDeviceID, devHue.ID)
	}
	if devHue.AreaID == nil || *devHue.AreaID != hagoLiving.ID {
		t.Fatalf("dev_hue AreaID = %v, want %q (name-matched Living Room)", devHue.AreaID, hagoLiving.ID)
	}

	// Namespaced unique_id stored in EntityRegistry.
	regTemp := h.reg.Entities.Get("sensor.patio_temp")
	if regTemp == nil || regTemp.UniqueID != "sidecar:hue:hue-2" {
		t.Fatalf("sensor.patio_temp reg = %+v, want unique_id sidecar:hue:hue-2", regTemp)
	}
	if regTemp.AreaID == nil || h.reg.Areas.Get(*regTemp.AreaID).Name != "Patio" {
		t.Fatalf("sensor.patio_temp AreaID = %v, want Patio area", regTemp.AreaID)
	}

	// Apply compressed diff: update brightness + remove state_class + set temp unavailable.
	fs.EmitEvent("subscribe_entities", map[string]any{
		"c": map[string]any{
			"light.kitchen": map[string]any{
				"+": map[string]any{
					"s": "on",
					"a": map[string]any{"brightness": 128},
				},
			},
			"sensor.patio_temp": map[string]any{
				"+": map[string]any{"s": "23.0"},
				"-": map[string]any{"a": []string{"state_class"}},
			},
		},
	})
	waitFor(t, 2*time.Second, "compressed diff", func() bool {
		st1 := h.hass.States.Get("light.kitchen_2")
		st2 := h.hass.States.Get("sensor.patio_temp")
		if st1 == nil || st2 == nil {
			return false
		}
		br, _ := st1.Attributes.GetStr("brightness")
		_, hasSC := st2.Attributes.GetStr("state_class")
		return br == int64(128) && st2.State == "23.0" && !hasSC
	})

	// User customizes area on dev_bulb and renames light.kitchen_2 -> light.hue_lamp in hago.
	customArea, _ := h.reg.Areas.Create("My Studio", registry.AreaCreate{})
	if _, err := h.reg.Devices.UpdateDevice(devBulb.ID, registry.DeviceUpdate{AreaID: registry.Str(customArea.ID)}); err != nil {
		t.Fatalf("UpdateDevice area: %v", err)
	}
	if _, err := h.reg.Entities.UpdateEntity("light.kitchen_2", registry.EntityUpdate{NewEntityID: registry.Set("light.hue_lamp")}); err != nil {
		t.Fatalf("UpdateEntity rename: %v", err)
	}
	waitFor(t, 2*time.Second, "rename map update", func() bool {
		return rt.HagoEntityID("light.kitchen") == "light.hue_lamp"
	})

	// Sidecar device update must NOT clobber hago custom area.
	mu.Lock()
	devices[1]["name"] = "Renamed Bulb"
	mu.Unlock()
	fs.EmitEvent("subscribe_events", map[string]any{"action": "update", "device_id": "dev_bulb"})
	time.Sleep(50 * time.Millisecond)
	if d := h.reg.Devices.Get(devBulb.ID); d == nil || d.AreaID == nil || *d.AreaID != customArea.ID {
		t.Fatalf("dev_bulb AreaID after sidecar update = %v, want preserved %q", d.AreaID, customArea.ID)
	}

	// Disconnect marks entities unavailable without deleting registry entries.
	fs.SetRejectWS(true)
	fs.DropConnections()
	waitFor(t, 2*time.Second, "disconnect unavailable", func() bool {
		st := h.hass.States.Get("light.hue_lamp")
		return st != nil && st.State == "unavailable"
	})
	if h.reg.Entities.Get("light.hue_lamp") == nil {
		t.Fatal("entity registry entry should remain across disconnect")
	}

	// While down: delete weather.forecast_home, add switch.patio_fan on sidecar, then verify reconnect sync + orphan prune.
	mu.Lock()
	regEntries = append(regEntries[:2], regEntries[3]) // drop weather.forecast_home
	regEntries = append(regEntries, map[string]any{
		"entity_id": "switch.patio_fan", "unique_id": "hue-sw-1", "platform": "hue",
		"device_id": "dev_bulb", "original_name": "Patio Fan",
	})
	delete(initStates, "weather.forecast_home")
	initStates["switch.patio_fan"] = map[string]any{
		"s": "off",
		"a": map[string]any{"friendly_name": "Patio Fan"},
	}
	mu.Unlock()
	fs.SetRejectWS(false)

	waitFor(t, 2*time.Second, "reconnect sync + orphan prune", func() bool {
		stLight := h.hass.States.Get("light.hue_lamp")
		stSw := h.hass.States.Get("switch.patio_fan")
		return stLight != nil && stLight.State == "on" &&
			stSw != nil && stSw.State == "off" &&
			h.reg.Entities.Get("weather.forecast_home") == nil &&
			h.hass.States.Get("weather.forecast_home") == nil
	})
}

func TestConfigLoadedYAMLSchema(t *testing.T) {
	if sidecar.HasConfig(nil) {
		t.Fatal("HasConfig(nil) = true, want false")
	}
	// Verify sidecar section validation preserves optional fields and defaults verify_ssl.
	v, err := sidecar.ConfigSchema(pyval.DictOf("sidecar", pyval.DictOf(
		sidecar.ConfURL, "http://127.0.0.1:8123",
		sidecar.ConfToken, "abc123",
	)))
	if err != nil {
		t.Fatalf("ConfigSchema: %v", err)
	}
	d := v.(*pyval.Dict)
	if vs, _ := d.GetStr(sidecar.ConfVerifySSL); vs != true {
		t.Fatalf("verify_ssl default = %v, want true", vs)
	}
}
