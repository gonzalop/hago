package sidecar_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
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
	svcCases := []struct {
		domain string
		want   bool
	}{
		{"sonos", true},
		{"media_player", true},
		{"mqtt", true},
		{"hue", false},
		{"weather", false},
		{"homeassistant", false},
		{"recorder", false},
		{"sidecar", false},
	}
	for _, tc := range svcCases {
		if got := f.AllowServiceDomain(tc.domain); got != tc.want {
			t.Errorf("AllowServiceDomain(%q) = %v, want %v", tc.domain, got, tc.want)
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
	waitFor(t, 2*time.Second, "dev_bulb renamed", func() bool {
		d := h.reg.Devices.Get(devBulb.ID)
		return d != nil && d.Name != nil && *d.Name == "Renamed Bulb"
	})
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

type nativeTestLight struct {
	light.Entity
	mu         sync.Mutex
	on         bool
	brightness int64
}

func (l *nativeTestLight) TurnOn(_ context.Context, params *pyval.Dict) error {
	l.mu.Lock()
	l.on = true
	l.AttrIsOn = new(true)
	if params != nil {
		if b, ok := params.GetStr(light.AttrBrightness); ok {
			if bi, ok := b.(int64); ok {
				l.brightness = bi
				l.AttrBrightness = new(bi)
			}
		}
	}
	l.mu.Unlock()
	return nil
}

func (l *nativeTestLight) TurnOff(context.Context) error {
	l.mu.Lock()
	l.on = false
	l.AttrIsOn = new(false)
	l.mu.Unlock()
	return nil
}

func TestServiceForwardingAndDynamicDescriptions(t *testing.T) {
	h := newTestHarness(t, "")
	fs := client.NewFakeServer("svc-token")
	t.Cleanup(fs.Close)

	var (
		mu              sync.Mutex
		servicesPayload = map[string]any{
			"light": map[string]any{
				"turn_on": map[string]any{
					"name":   "Turn on",
					"fields": map[string]any{"brightness": map[string]any{}},
				},
			},
			"homeassistant": map[string]any{
				"restart": map[string]any{"name": "Restart", "fields": map[string]any{}},
			},
			"weather": map[string]any{
				"get_forecasts": map[string]any{
					"name":        "Get forecasts",
					"description": "Get weather forecasts.",
					"fields":      map[string]any{"type": map[string]any{"required": true}},
					"target":      map[string]any{"entity": []any{map[string]any{"domain": []string{"weather"}}}},
					"response":    map[string]any{"optional": false},
				},
			},
			"hue": map[string]any{
				"activate_scene": map[string]any{
					"name":   "Activate scene",
					"fields": map[string]any{"scene": map[string]any{}},
					"target": map[string]any{"device": []any{map[string]any{}}},
				},
			},
			"sonos": map[string]any{
				"snapshot": map[string]any{
					"name":   "Snapshot",
					"fields": map[string]any{},
				},
			},
		}
		sidecarCalls []map[string]any
	)

	fs.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{{"area_id": "sc_living", "name": "Living Room"}}, nil
	})
	fs.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{{
			"id": "sc_dev_hue", "name": "Hue Hub", "manufacturer": "Signify", "area_id": "sc_living",
		}}, nil
	})
	fs.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{
			{"entity_id": "light.sidecar_bulb", "unique_id": "hue-1", "platform": "hue", "device_id": "sc_dev_hue", "original_name": "Bulb"},
			{"entity_id": "weather.sidecar_home", "unique_id": "met-1", "platform": "met", "device_id": "sc_dev_hue", "original_name": "Home"},
			{"entity_id": "sensor.sidecar_temp", "unique_id": "met-2", "platform": "met", "device_id": "sc_dev_hue", "original_name": "Temp"},
		}, nil
	})
	fs.OnSubscribe("subscribe_events", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return nil, nil
	})
	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{
			"a": map[string]any{
				"light.sidecar_bulb":   map[string]any{"s": "off", "a": map[string]any{"friendly_name": "Bulb"}},
				"weather.sidecar_home": map[string]any{"s": "sunny", "a": map[string]any{"friendly_name": "Home"}},
				"sensor.sidecar_temp":  map[string]any{"s": "21", "a": map[string]any{"friendly_name": "Temp"}},
			},
		}}, nil
	})
	fs.OnWS("get_services", func(_ map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		defer mu.Unlock()
		out := make(map[string]any, len(servicesPayload))
		maps.Copy(out, servicesPayload)
		return out, nil
	})
	fs.OnWS("call_service", func(args map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		sidecarCalls = append(sidecarCalls, args)
		mu.Unlock()
		dom, _ := args["domain"].(string)
		svc, _ := args["service"].(string)
		if dom == "sonos" && svc == "snapshot" {
			return nil, &client.FakeWSError{
				Code:                    "service_validation_error",
				Message:                 "bad sonos target",
				TranslationDomain:       "sonos",
				TranslationKey:          "invalid_target",
				TranslationPlaceholders: map[string]any{"room": "study"},
			}
		}
		if dom == "weather" && svc == "get_forecasts" {
			return map[string]any{
				"context": map[string]any{"id": "ctx-sc"},
				"response": map[string]any{
					"weather.sidecar_home": map[string]any{
						"forecast": []any{map[string]any{"condition": "sunny"}},
					},
				},
			}, nil
		}
		return map[string]any{"context": map[string]any{"id": "ctx-sc"}}, nil
	})

	// Add a native light entity and an explicit Living Room area before sidecar setup.
	lightComp := light.Setup(h.ent)
	nativeBulb := &nativeTestLight{
		AttrSupportedColorModes: []string{light.ColorModeBrightness},
	}
	nativeBulb.Attr.Name = entity.Str("Native Lamp")
	nativeBulb.Attr.UniqueID = new("native-lamp-1")
	if err := lightComp.AddEntities(context.Background(), []entity.Entity{nativeBulb}, false); err != nil {
		t.Fatal(err)
	}
	livingArea, err := h.reg.Areas.Create("Living Room", registry.AreaCreate{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.reg.Entities.UpdateEntity(nativeBulb.EntityID(), registry.EntityUpdate{AreaID: registry.Str(livingArea.ID)}); err != nil {
		t.Fatal(err)
	}

	uid := sidecar.Domain
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain:       sidecar.Domain,
		Title:        sidecar.Title,
		Source:       configentries.SourceUser,
		UniqueID:     &uid,
		Version:      sidecar.ConfigFlowVersion,
		MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(
			sidecar.ConfURL, fs.URL(),
			sidecar.ConfToken, "svc-token",
			sidecar.ConfVerifySSL, false,
		),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	rt := h.sc.Runtime(entry.EntryID)
	if rt == nil {
		t.Fatal("Runtime is nil")
	}

	// Rename mirrored entities and put weather in its own custom floor+area in hago.
	if _, err := h.reg.Entities.UpdateEntity("light.sidecar_bulb", registry.EntityUpdate{NewEntityID: registry.Set("light.ceiling_bulb")}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reg.Entities.UpdateEntity("weather.sidecar_home", registry.EntityUpdate{NewEntityID: registry.Set("weather.backyard")}); err != nil {
		t.Fatal(err)
	}
	patioArea, err := h.reg.Areas.Create("Patio", registry.AreaCreate{})
	if err != nil {
		t.Fatal(err)
	}
	groundFloor, err := h.reg.Floors.Create("Ground", registry.FloorCreate{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.reg.Areas.Update(patioArea.ID, registry.AreaUpdate{FloorID: registry.Str(groundFloor.FloorID)}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reg.Entities.UpdateEntity("weather.backyard", registry.EntityUpdate{AreaID: registry.Str(patioArea.ID)}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.reg.Entities.UpdateEntity("sensor.sidecar_temp", registry.EntityUpdate{AreaID: registry.Str(patioArea.ID)}); err != nil {
		t.Fatal(err)
	}

	// 1. Domain filtering & native service preservation.
	if h.hass.Services.Has("homeassistant", "restart") {
		t.Fatal("filtered service homeassistant.restart should not be mirrored")
	}
	for _, want := range [][2]string{{"weather", "get_forecasts"}, {"hue", "activate_scene"}, {"sonos", "snapshot"}} {
		if !h.hass.Services.Has(want[0], want[1]) {
			t.Fatalf("missing mirrored service %s.%s", want[0], want[1])
		}
	}
	if got := h.hass.Services.SupportsResponseOf("weather", "get_forecasts"); got != core.ResponseOnly {
		t.Fatalf("weather.get_forecasts SupportsResponse = %q, want only", got)
	}
	desc := wsapi.ServiceDescriptions(h.hass)
	wDescs, _ := desc.GetStr("weather")
	gfDesc, _ := wDescs.(*pyval.Dict).GetStr("get_forecasts")
	if _, hasTarget := gfDesc.(*pyval.Dict).GetStr("target"); !hasTarget {
		t.Fatalf("weather.get_forecasts description missing target: %v", gfDesc)
	}

	// 2. Mixed native + sidecar light.turn_on by area_id splits targets and remaps sidecar ID.
	if _, err := h.hass.Services.Call(
		context.Background(),
		"light",
		"turn_on",
		pyval.DictOf("area_id", livingArea.ID, "brightness", int64(200)),
		core.CallOptions{Blocking: true},
	); err != nil {
		t.Fatalf("mixed light.turn_on failed: %v", err)
	}
	nativeBulb.mu.Lock()
	nOn, nBri := nativeBulb.on, nativeBulb.brightness
	nativeBulb.mu.Unlock()
	if !nOn || nBri != 200 {
		t.Fatalf("native bulb not updated: on=%v bri=%d", nOn, nBri)
	}
	mu.Lock()
	if len(sidecarCalls) != 1 {
		mu.Unlock()
		t.Fatalf("sidecarCalls len = %d, want 1", len(sidecarCalls))
	}
	c0 := sidecarCalls[0]
	mu.Unlock()
	t0, _ := c0["target"].(map[string]any)
	ids0, _ := t0["entity_id"].([]any)
	if len(ids0) != 1 || ids0[0] != "light.sidecar_bulb" {
		t.Fatalf("sidecar light.turn_on target = %#v, want [light.sidecar_bulb]", t0)
	}
	sd0, _ := c0["service_data"].(map[string]any)
	if sd0["brightness"] != float64(200) {
		t.Fatalf("sidecar light.turn_on service_data = %#v", sd0)
	}
	if _, leaked := sd0["area_id"]; leaked {
		t.Fatalf("hago area_id leaked into sidecar service_data: %#v", sd0)
	}

	// 3. Non-native domain service with floor_id expansion + return_response + key remapping.
	wResp, err := h.hass.Services.Call(
		context.Background(),
		"weather",
		"get_forecasts",
		pyval.DictOf("floor_id", groundFloor.FloorID, "type", "daily"),
		core.CallOptions{Blocking: true, ReturnResponse: true},
	)
	if err != nil {
		t.Fatalf("weather.get_forecasts failed: %v", err)
	}
	mu.Lock()
	c1 := sidecarCalls[len(sidecarCalls)-1]
	mu.Unlock()
	t1, _ := c1["target"].(map[string]any)
	ids1, _ := t1["entity_id"].([]any)
	if !slices.Equal(anyToStrings(ids1), []string{"weather.sidecar_home"}) {
		t.Fatalf("weather floor expansion sent %#v, want [weather.sidecar_home]", ids1)
	}
	if _, ok := wResp.GetStr("weather.backyard"); !ok {
		t.Fatalf("weather response missing remapped key weather.backyard: %v", wResp)
	}

	// 4. Device target remapping on integration service.
	hagoDevID, ok := rt.HagoDeviceID("sc_dev_hue")
	if !ok {
		t.Fatal("missing HagoDeviceID for sc_dev_hue")
	}
	if _, err := h.hass.Services.Call(
		context.Background(),
		"hue",
		"activate_scene",
		pyval.DictOf("device_id", hagoDevID, "scene", "relax"),
		core.CallOptions{Blocking: true},
	); err != nil {
		t.Fatalf("hue.activate_scene failed: %v", err)
	}
	mu.Lock()
	c2 := sidecarCalls[len(sidecarCalls)-1]
	mu.Unlock()
	t2, _ := c2["target"].(map[string]any)
	if devIDs := anyToStrings(t2["device_id"].([]any)); !slices.Equal(devIDs, []string{"sc_dev_hue"}) {
		t.Fatalf("hue device_id target = %v, want [sc_dev_hue]", devIDs)
	}

	// 5. Dynamic service_registered & service_removed (and refusal to remove native light.turn_on).
	mu.Lock()
	servicesPayload["sonos"] = map[string]any{
		"snapshot": map[string]any{"name": "Snapshot", "fields": map[string]any{}},
		"join":     map[string]any{"name": "Join", "fields": map[string]any{}},
	}
	mu.Unlock()
	fs.EmitEvent("subscribe_events", map[string]any{
		"event_type": core.EventServiceRegistered,
		"data":       map[string]any{"domain": "sonos", "service": "join"},
	})
	waitFor(t, 2*time.Second, "sonos.join registered", func() bool {
		return h.hass.Services.Has("sonos", "join")
	})

	fs.EmitEvent("subscribe_events", map[string]any{
		"event_type": core.EventServiceRemoved,
		"data":       map[string]any{"domain": "sonos", "service": "join"},
	})
	waitFor(t, 2*time.Second, "sonos.join removed", func() bool {
		return !h.hass.Services.Has("sonos", "join")
	})
	fs.EmitEvent("subscribe_events", map[string]any{
		"event_type": core.EventServiceRemoved,
		"data":       map[string]any{"domain": "light", "service": "turn_on"},
	})
	// Emit a sentinel service_registered event on the same WS stream to synchronize.
	mu.Lock()
	servicesPayload["sonos"].(map[string]any)["sentinel"] = map[string]any{"name": "Sentinel", "fields": map[string]any{}}
	mu.Unlock()
	fs.EmitEvent("subscribe_events", map[string]any{
		"event_type": core.EventServiceRegistered,
		"data":       map[string]any{"domain": "sonos", "service": "sentinel"},
	})
	waitFor(t, 2*time.Second, "sonos.sentinel registered", func() bool {
		return h.hass.Services.Has("sonos", "sentinel")
	})
	if !h.hass.Services.Has("light", "turn_on") {
		t.Fatal("native light.turn_on should never be removed by sidecar service_removed")
	}

	// 6. Error propagation (service_validation_error translation + disconnect).
	_, err = h.hass.Services.Call(context.Background(), "sonos", "snapshot", nil, core.CallOptions{Blocking: true})
	var sv *core.ServiceValidationError
	if !errors.As(err, &sv) || sv.TranslationDomain != "sonos" || sv.TranslationKey != "invalid_target" {
		t.Fatalf("err = %T %v, want ServiceValidationError(sonos.invalid_target)", err, err)
	}

	// 7. Unload cleans up mirrored services while keeping native services.
	if ok, err := h.entries.Unload(context.Background(), entry.EntryID); !ok || err != nil {
		t.Fatalf("Unload = %v, %v", ok, err)
	}
	if h.hass.Services.Has("weather", "get_forecasts") || h.hass.Services.Has("hue", "activate_scene") {
		t.Fatal("mirrored services still registered after sidecar unload")
	}
	if !h.hass.Services.Has("light", "turn_on") {
		t.Fatal("native light.turn_on removed during sidecar unload")
	}
	_ = json.RawMessage(nil)
}

func setupFakeSidecarRuntime(t *testing.T, h *testHarness, fs *client.FakeServer, token string) *configentries.Entry {
	t.Helper()
	fs.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("get_services", func(_ map[string]any) (any, *client.FakeWSError) { return map[string]any{}, nil })
	fs.OnSubscribe("subscribe_events", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return nil, nil })
	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{"a": map[string]any{}}}, nil
	})
	uid := "fake_sidecar_uid"
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain:       sidecar.Domain,
		Title:        "Fake Sidecar",
		UniqueID:     &uid,
		Version:      sidecar.ConfigFlowVersion,
		MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(
			sidecar.ConfURL, fs.URL(),
			sidecar.ConfToken, token,
			sidecar.ConfVerifySSL, false,
		),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	return entry
}

func TestMetadataCachingAndProxyFallback(t *testing.T) {
	fs := client.NewFakeServer("test-token")
	t.Cleanup(fs.Close)

	var mu sync.Mutex
	var manifestHits, transHits, iconHits int
	fs.OnWS("manifest/get", func(args map[string]any) (any, *client.FakeWSError) {
		integ, _ := args["integration"].(string)
		mu.Lock()
		manifestHits++
		mu.Unlock()
		if integ == "custom_widget" {
			return map[string]any{
				"domain":           "custom_widget",
				"name":             "Custom Widget",
				"integration_type": "device",
				"is_built_in":      false,
			}, nil
		}
		return nil, &client.FakeWSError{Code: "not_found", Message: "Integration not found"}
	})
	fs.OnWS("frontend/get_translations", func(args map[string]any) (any, *client.FakeWSError) {
		lang, _ := args["language"].(string)
		cat, _ := args["category"].(string)
		integs, _ := args["integration"].([]any)
		mu.Lock()
		transHits++
		mu.Unlock()
		res := map[string]any{}
		for _, v := range integs {
			d, _ := v.(string)
			if d == "custom_widget" && cat == "config" {
				res["component.custom_widget.config.step.user.title"] = "Connect Widget (" + lang + ")"
			}
			if d == "custom_widget" && cat == "title" {
				res["component.custom_widget.title"] = "Custom Widget"
			}
		}
		return map[string]any{"resources": res}, nil
	})
	fs.OnWS("frontend/get_icons", func(args map[string]any) (any, *client.FakeWSError) {
		cat, _ := args["category"].(string)
		integs, _ := args["integration"].([]any)
		mu.Lock()
		iconHits++
		mu.Unlock()
		res := map[string]any{}
		for _, v := range integs {
			d, _ := v.(string)
			if d == "custom_widget" && cat == "services" {
				res["custom_widget"] = map[string]any{"beep": map[string]any{"service": "mdi:bell"}}
			}
		}
		return map[string]any{"resources": res}, nil
	})

	h := newTestHarness(t, "")
	setupFakeSidecarRuntime(t, h, fs, "test-token")

	ctx := context.Background()
	// 1. Manifest lookup + hit cache + negative cache.
	mf, ok, err := h.sc.Manifest(ctx, "custom_widget")
	if err != nil || !ok || mf == nil {
		t.Fatalf("Manifest(custom_widget) = (%v, %v, %v)", mf, ok, err)
	}
	if name, _ := mf.GetStr("name"); name != "Custom Widget" {
		t.Fatalf("manifest name = %v", name)
	}
	if _, ok2, err2 := h.sc.Manifest(ctx, "custom_widget"); err2 != nil || !ok2 {
		t.Fatalf("cached Manifest(custom_widget) = (%v, %v)", ok2, err2)
	}
	if _, ok3, err3 := h.sc.Manifest(ctx, "missing_custom"); err3 != nil || ok3 {
		t.Fatalf("Manifest(missing_custom) = (%v, %v)", ok3, err3)
	}
	if _, ok4, err4 := h.sc.Manifest(ctx, "missing_custom"); err4 != nil || ok4 {
		t.Fatalf("cached negative Manifest(missing_custom) = (%v, %v)", ok4, err4)
	}
	mu.Lock()
	if manifestHits != 2 {
		mu.Unlock()
		t.Fatalf("manifestHits = %d, want 2 (hit + negative cached)", manifestHits)
	}
	mu.Unlock()

	// 2. Translations lookup + batching + cache.
	tr1, err := h.sc.Translations(ctx, "en", "config", []string{"custom_widget", "custom_other"})
	if err != nil {
		t.Fatalf("Translations #1: %v", err)
	}
	if v, _ := tr1.GetStr("component.custom_widget.config.step.user.title"); v != "Connect Widget (en)" {
		t.Fatalf("tr1 = %v", tr1)
	}
	tr2, err := h.sc.Translations(ctx, "en", "config", []string{"custom_widget", "custom_other"})
	if err != nil {
		t.Fatalf("Translations #2: %v", err)
	}
	if v, _ := tr2.GetStr("component.custom_widget.config.step.user.title"); v != "Connect Widget (en)" {
		t.Fatalf("tr2 = %v", tr2)
	}
	mu.Lock()
	if transHits != 1 {
		mu.Unlock()
		t.Fatalf("transHits = %d, want 1 (cached)", transHits)
	}
	mu.Unlock()

	// 3. Icons lookup + cache (including missing domain custom_other).
	ic1, err := h.sc.Icons(ctx, "services", []string{"custom_widget", "custom_other"})
	if err != nil {
		t.Fatalf("Icons #1: %v", err)
	}
	if _, ok := ic1.GetStr("custom_widget"); !ok {
		t.Fatalf("ic1 missing custom_widget: %v", ic1)
	}
	ic2, err := h.sc.Icons(ctx, "services", []string{"custom_widget", "custom_other"})
	if err != nil {
		t.Fatalf("Icons #2: %v", err)
	}
	if _, ok := ic2.GetStr("custom_widget"); !ok {
		t.Fatalf("ic2 missing custom_widget: %v", ic2)
	}
	mu.Lock()
	if iconHits != 1 {
		mu.Unlock()
		t.Fatalf("iconHits = %d, want 1 (cached)", iconHits)
	}
	mu.Unlock()
}

func TestConfigEntriesAndFlowProxying(t *testing.T) {
	fs := client.NewFakeServer("test-token")
	t.Cleanup(fs.Close)

	hueEntry := map[string]any{
		"entry_id":             "sc_entry_hue",
		"domain":               "hue",
		"title":                "Philips Hue",
		"source":               "user",
		"state":                "loaded",
		"supports_options":     true,
		"supports_unload":      true,
		"supports_reconfigure": true,
		"disabled_by":          nil,
		"num_subentries":       float64(1),
	}
	sunEntry := map[string]any{
		"entry_id": "sc_entry_sun",
		"domain":   "sun",
		"title":    "Sun",
		"source":   "import",
		"state":    "loaded",
	}
	discFlow := map[string]any{
		"flow_id":     "disc_sonos_1",
		"handler":     "sonos",
		"type":        "form",
		"step_id":     "confirm",
		"data_schema": []any{},
		"context":     map[string]any{"source": "zeroconf", "unique_id": "sonos_uid_1"},
	}

	fs.OnWS("config_entries/get", func(_ map[string]any) (any, *client.FakeWSError) {
		return []any{hueEntry, sunEntry}, nil
	})
	fs.OnWS("config_entries/flow/progress", func(_ map[string]any) (any, *client.FakeWSError) {
		return []any{discFlow}, nil
	})
	fs.OnSubscribe("config_entries/subscribe", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return nil, nil
	})
	fs.OnSubscribe("config_entries/flow/subscribe", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return nil, nil
	})
	fs.OnHTTP("GET", "/api/config/config_entries/flow_handlers", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("type") == "helper" {
			_ = json.NewEncoder(w).Encode([]string{"sun"})
			return
		}
		_ = json.NewEncoder(w).Encode([]string{"hue", "sonos", "sun", "mqtt"})
	})
	fs.OnHTTP("POST", "/api/config/config_entries/flow", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"flow_id": "flow_hue_new",
			"handler": body["handler"],
			"type":    "form",
			"step_id": "link",
		})
	})
	fs.OnHTTP("POST", "/api/config/config_entries/flow/flow_hue_new", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"flow_id": "flow_hue_new",
			"handler": "hue",
			"type":    "create_entry",
			"title":   "Second Bridge",
			"result": map[string]any{
				"entry_id": "sc_entry_hue2",
				"domain":   "hue",
				"title":    "Second Bridge",
				"source":   "user",
				"state":    "loaded",
			},
		})
	})

	var gotEvents []string
	var evMu sync.Mutex
	h := newTestHarness(t, "")
	unsubEntries := h.sc.SubscribeEntries(context.Background(), nil, func(ch configentries.Change, entry *pyval.Dict) {
		evMu.Lock()
		gotEvents = append(gotEvents, "entry:"+string(ch)+":"+strOrEmpty(entry, "entry_id"))
		evMu.Unlock()
	})
	defer unsubEntries()
	unsubFlows := h.sc.SubscribeFlows(func(ch, flowID string, _ *pyval.Dict) {
		evMu.Lock()
		gotEvents = append(gotEvents, "flow:"+ch+":"+flowID)
		evMu.Unlock()
	})
	defer unsubFlows()

	entry := setupFakeSidecarRuntime(t, h, fs, "test-token")

	ctx := context.Background()
	// Verify sun is filtered out while hue is mirrored.
	entries, err := h.sc.MatchingEntries(ctx, nil, "")
	if err != nil {
		t.Fatalf("MatchingEntries: %v", err)
	}
	if len(entries.Items) != 1 {
		t.Fatalf("MatchingEntries = %d, want 1 (hue only): %v", len(entries.Items), entries)
	}
	if !h.sc.HasEntry("sc_entry_hue") || h.sc.HasEntry("sc_entry_sun") {
		t.Fatalf("HasEntry mismatch: hue=%v sun=%v", h.sc.HasEntry("sc_entry_hue"), h.sc.HasEntry("sc_entry_sun"))
	}

	// FlowHandlers filters out sun/mqtt.
	handlers := h.sc.FlowDomains(ctx, "")
	if !slices.Equal(handlers, []string{"hue", "sonos"}) {
		t.Fatalf("FlowDomains = %v, want [hue sonos]", handlers)
	}

	// Flow init + step upserts sc_entry_hue2 immediately on create_entry.
	st, _, err := h.sc.InitFlow(ctx, "flow", pyval.DictOf("handler", "hue"))
	if err != nil || st != http.StatusOK || !h.sc.HasFlow("flow_hue_new") {
		t.Fatalf("InitFlow = (%d, %v), HasFlow=%v", st, err, h.sc.HasFlow("flow_hue_new"))
	}
	st2, _, err := h.sc.StepFlow(ctx, "flow", "flow_hue_new", http.MethodPost, pyval.NewDict())
	if err != nil || st2 != http.StatusOK || h.sc.HasFlow("flow_hue_new") || !h.sc.HasEntry("sc_entry_hue2") {
		t.Fatalf("StepFlow = (%d, %v), HasFlow=%v HasEntry2=%v", st2, err, h.sc.HasFlow("flow_hue_new"), h.sc.HasEntry("sc_entry_hue2"))
	}

	// Live discovery flow removal on unload.
	if pf := h.sc.ProgressFlows(ctx); len(pf) != 1 {
		t.Fatalf("ProgressFlows = %d, want 1", len(pf))
	}
	if ok, err := h.entries.Unload(ctx, entry.EntryID); !ok || err != nil {
		t.Fatalf("Unload = %v, %v", ok, err)
	}
	if h.sc.HasEntry("sc_entry_hue") || len(h.sc.ProgressFlows(ctx)) != 0 {
		t.Fatal("expected virtual entries and flows cleared on unload")
	}
	evMu.Lock()
	hasRemoved := slices.Contains(gotEvents, "entry:removed:sc_entry_hue") && slices.Contains(gotEvents, "flow:removed:disc_sonos_1")
	evMu.Unlock()
	if !hasRemoved {
		t.Fatalf("missing unload removal events in %v", gotEvents)
	}
}

func strOrEmpty(d *pyval.Dict, k string) string {
	if d == nil {
		return ""
	}
	v, _ := d.GetStr(k)
	s, _ := v.(string)
	return s
}

func anyToStrings(in []any) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestEventForwardingAndRewriting(t *testing.T) {
	h := newTestHarness(t, "")
	// Pre-populate a conflicting native entity so sidecar's entity gets renamed on hago.
	_, _ = h.reg.Entities.GetOrCreate("light", "test", "native-1", registry.EntityCreate{SuggestedObjectID: registry.Str("sidecar_lamp")})

	fs := client.NewFakeServer("ev-token")
	t.Cleanup(fs.Close)

	var subMu sync.Mutex
	subbed := make(map[string]int)

	fs.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{{"id": "sc_dev_hue", "name": "Hue Switch"}}, nil
	})
	fs.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{
			{"entity_id": "light.sidecar_lamp", "unique_id": "hue-1", "platform": "hue", "device_id": "sc_dev_hue"},
		}, nil
	})
	fs.OnWS("get_services", func(_ map[string]any) (any, *client.FakeWSError) { return map[string]any{}, nil })
	fs.OnSubscribe("subscribe_events", func(_ int64, args map[string]any) ([]any, *client.FakeWSError) {
		if et, _ := args["event_type"].(string); et != "" {
			subMu.Lock()
			subbed[et]++
			subMu.Unlock()
		}
		return nil, nil
	})
	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{
			"a": map[string]any{
				"light.sidecar_lamp": map[string]any{"s": "on", "a": map[string]any{}},
			},
		}}, nil
	})

	uid := "ev_uid"
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain: sidecar.Domain, Title: "Events Sidecar", UniqueID: &uid,
		Version: sidecar.ConfigFlowVersion, MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(
			sidecar.ConfURL, fs.URL(),
			sidecar.ConfToken, "ev-token",
			sidecar.ConfVerifySSL, false,
			sidecar.ConfForwardEvents, pyval.NewList("custom_forwarded"),
		),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	t.Cleanup(func() { _, _ = h.entries.Unload(context.Background(), entry.EntryID) })

	waitFor(t, 2*time.Second, "hue_event and custom_forwarded subscribed", func() bool {
		subMu.Lock()
		defer subMu.Unlock()
		return subbed["hue_event"] > 0 && subbed["custom_forwarded"] > 0
	})

	// Core/native events must never be subscribed via dynamic triggers.
	unsubCore := h.sc.AcquireEventTrigger(core.EventStateChanged)
	unsubMobile := h.sc.AcquireEventTrigger("mobile_app_notification_action")
	unsubDyn1 := h.sc.AcquireEventTrigger("shelly.click")
	unsubDyn2 := h.sc.AcquireEventTrigger("shelly.click")

	waitFor(t, 2*time.Second, "shelly.click subscribed", func() bool {
		subMu.Lock()
		defer subMu.Unlock()
		return subbed["shelly.click"] == 1
	})
	subMu.Lock()
	if subbed[core.EventStateChanged] != 0 || subbed["mobile_app_notification_action"] != 0 {
		subMu.Unlock()
		t.Fatalf("unexpected core/native event subscription: %v", subbed)
	}
	subMu.Unlock()

	rt := h.sc.ActiveRuntime()
	hagoDevID, ok := rt.HagoDeviceID("sc_dev_hue")
	if !ok {
		t.Fatal("missing mapped hago device id")
	}
	hagoEntID := rt.HagoEntityID("light.sidecar_lamp")
	if hagoEntID == "light.sidecar_lamp" {
		t.Fatalf("expected renamed hago entity id due to native collision, got %s", hagoEntID)
	}

	gotEv := make(chan *core.Event, 4)
	unsubBus, _ := h.hass.Bus.Listen("hue_event", func(ev *core.Event) { gotEv <- ev }, nil)
	defer unsubBus()
	unsubDynBus, _ := h.hass.Bus.Listen("shelly.click", func(ev *core.Event) { gotEv <- ev }, nil)
	defer unsubDynBus()

	fs.EmitEvent("subscribe_events", map[string]any{
		"event_type": "hue_event",
		"origin":     "LOCAL",
		"time_fired": "2026-11-24T01:02:03+00:00",
		"context":    map[string]any{"id": "ctx-hue-1", "parent_id": "p-1"},
		"data": map[string]any{
			"device_id": "sc_dev_hue",
			"entity_id": "light.sidecar_lamp",
			"nested":    map[string]any{"device_id": "sc_dev_hue"},
			"type":      "initial_press",
		},
	})

	select {
	case ev := <-gotEv:
		if ev.Origin != core.OriginRemote {
			t.Fatalf("Origin = %s, want REMOTE", ev.Origin)
		}
		if ev.Context == nil || ev.Context.ID != "ctx-hue-1" || ev.Context.ParentID != "p-1" {
			t.Fatalf("unexpected context: %+v", ev.Context)
		}
		if got := strOrEmpty(ev.Data, "device_id"); got != hagoDevID {
			t.Fatalf("device_id = %q, want %q", got, hagoDevID)
		}
		if got := strOrEmpty(ev.Data, "entity_id"); got != hagoEntID {
			t.Fatalf("entity_id = %q, want %q", got, hagoEntID)
		}
		nv, _ := ev.Data.GetStr("nested")
		if got := strOrEmpty(nv.(*pyval.Dict), "device_id"); got != hagoDevID {
			t.Fatalf("nested device_id = %q, want %q", got, hagoDevID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for forwarded hue_event")
	}

	unsubCore()
	unsubMobile()
	unsubDyn1()
	unsubDyn2()
}

type fakeHTTPUser struct{}

func (fakeHTTPUser) UserID() string  { return "u1" }
func (fakeHTTPUser) IsActive() bool  { return true }
func (fakeHTTPUser) IsAdmin() bool   { return true }
func (fakeHTTPUser) LocalOnly() bool { return false }

type fakeHTTPAuth struct{ tok string }

func (a fakeHTTPAuth) ValidateAccessToken(tok string) (string, httpapi.User, bool) {
	if tok == a.tok {
		return "rt1", fakeHTTPUser{}, true
	}
	return "", nil, false
}
func (a fakeHTTPAuth) RefreshTokenUser(string) (httpapi.User, bool) { return nil, false }
func (a fakeHTTPAuth) LogAccessTokenUsage(string, string)           {}

func TestDeviceAutomationAndHTTPProxyUnit(t *testing.T) {
	h := newTestHarness(t, "")
	_, _ = h.reg.Entities.GetOrCreate("camera", "test", "native-cam", registry.EntityCreate{SuggestedObjectID: registry.Str("porch")})

	fs := client.NewFakeServer("da-token")
	t.Cleanup(fs.Close)

	var seenLock sync.Mutex
	var capReq, valReq, execReq map[string]any
	var httpReqPaths []string

	fs.OnWS("config/area_registry/list", func(_ map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/device_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{{"id": "sc_dev_da", "name": "Hue Remote"}}, nil
	})
	fs.OnWS("config/entity_registry/list", func(_ map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{
			{"entity_id": "camera.porch", "unique_id": "cam-1", "platform": "generic", "device_id": "sc_dev_da"},
			{"entity_id": "sensor.hidden_diag", "unique_id": "diag-1", "platform": "hue", "device_id": "sc_dev_da", "disabled_by": "user"},
			{"entity_id": "media_player.den", "unique_id": "mp-1", "platform": "sonos", "device_id": "sc_dev_da"},
		}, nil
	})
	fs.OnWS("get_services", func(_ map[string]any) (any, *client.FakeWSError) { return map[string]any{}, nil })
	fs.OnSubscribe("subscribe_events", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) { return nil, nil })
	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{
			"a": map[string]any{
				"camera.porch":     map[string]any{"s": "idle", "a": map[string]any{"access_token": "cam-signed-tok", "entity_picture": "/api/camera_proxy/camera.porch?token=cam-signed-tok"}},
				"media_player.den": map[string]any{"s": "playing", "a": map[string]any{"access_token": "mp-signed-tok"}},
			},
		}}, nil
	})

	fs.OnWS("device_automation/action/list", func(args map[string]any) (any, *client.FakeWSError) {
		return []map[string]any{
			{"device_id": args["device_id"], "domain": "hue", "entity_id": "camera.porch", "type": "notify_cam"},
			{"device_id": args["device_id"], "domain": "hue", "entity_id": "sensor.hidden_diag", "type": "disabled_act"},
		}, nil
	})
	fs.OnWS("device_automation/action/capabilities", func(args map[string]any) (any, *client.FakeWSError) {
		seenLock.Lock()
		capReq, _ = args["action"].(map[string]any)
		seenLock.Unlock()
		return map[string]any{"extra_fields": []any{map[string]any{"name": "effect", "type": "string"}}}, nil
	})
	fs.OnWS("validate_config", func(args map[string]any) (any, *client.FakeWSError) {
		seenLock.Lock()
		if seq, _ := args["actions"].([]any); len(seq) > 0 {
			valReq, _ = seq[0].(map[string]any)
		}
		seenLock.Unlock()
		if valReq != nil && valReq["type"] == "bad" {
			return map[string]any{"actions": map[string]any{"valid": false, "error": "bad action type"}}, nil
		}
		return map[string]any{"actions": map[string]any{"valid": true}}, nil
	})
	fs.OnWS("execute_script", func(args map[string]any) (any, *client.FakeWSError) {
		seenLock.Lock()
		execReq = args
		seenLock.Unlock()
		return map[string]any{"context": map[string]any{"id": "ctx-exec"}}, nil
	})
	fs.OnHTTP(http.MethodGet, "/api/camera_proxy/camera.porch", func(w http.ResponseWriter, r *http.Request) {
		seenLock.Lock()
		httpReqPaths = append(httpReqPaths, r.URL.RequestURI())
		seenLock.Unlock()
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("SC-JPEG-" + r.URL.Query().Get("width")))
	})
	fs.OnHTTP(http.MethodGet, "/api/media_player_proxy/media_player.den", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte("SC-MP-ART"))
	})
	fs.OnHTTP(http.MethodHead, "/api/media_player_proxy/media_player.den", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		w.Header().Set("Content-Length", "9")
		w.WriteHeader(http.StatusOK)
	})

	uid := "da_uid"
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain: sidecar.Domain, Title: "DA Sidecar", UniqueID: &uid,
		Version: sidecar.ConfigFlowVersion, MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(sidecar.ConfURL, fs.URL(), sidecar.ConfToken, "da-token", sidecar.ConfVerifySSL, false),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	t.Cleanup(func() { _, _ = h.entries.Unload(context.Background(), entry.EntryID) })

	rt := h.sc.ActiveRuntime()
	hagoDevID, ok := rt.HagoDeviceID("sc_dev_da")
	if !ok {
		t.Fatal("missing hagoDevID")
	}
	hagoCamID := rt.HagoEntityID("camera.porch")
	if hagoCamID == "camera.porch" {
		t.Fatalf("expected renamed camera entity, got %s", hagoCamID)
	}
	if st := h.hass.States.Get(hagoCamID); st == nil || !strings.Contains(strOrEmpty(st.Attributes, entity.AttrEntityPicture), hagoCamID) {
		t.Fatalf("expected rewritten entity_picture for renamed camera, got %v", st)
	}

	if !h.sc.CanProxyDevice(hagoDevID) {
		t.Fatal("CanProxyDevice = false")
	}
	items, handled, err := h.sc.ListDeviceAutomations(context.Background(), "action", hagoDevID)
	if !handled || err != nil || len(items.Items) != 1 {
		t.Fatalf("ListDeviceAutomations = (%v, %v, %v), want 1 non-disabled item", items, handled, err)
	}
	first := items.Items[0].(*pyval.Dict)
	if strOrEmpty(first, "device_id") != hagoDevID || strOrEmpty(first, "entity_id") != hagoCamID {
		t.Fatalf("unexpected rewritten list item: %v", first)
	}

	caps, handled, err := h.sc.DeviceAutomationCapabilities(context.Background(), "action", first)
	if !handled || err != nil || caps == nil {
		t.Fatalf("DeviceAutomationCapabilities = (%v, %v, %v)", caps, handled, err)
	}
	seenLock.Lock()
	if capReq["device_id"] != "sc_dev_da" || capReq["entity_id"] != "camera.porch" {
		seenLock.Unlock()
		t.Fatalf("outbound capabilities did not rewrite back to sidecar IDs: %v", capReq)
	}
	seenLock.Unlock()

	if _, _, err := h.sc.ValidateDeviceAction(context.Background(), pyval.DictOf("device_id", hagoDevID, "domain", "hue", "type", "bad")); err == nil {
		t.Fatal("expected ValidateDeviceAction error on invalid action")
	}
	if _, handled, err := h.sc.ValidateDeviceAction(context.Background(), first); !handled || err != nil {
		t.Fatalf("ValidateDeviceAction valid = (%v, %v)", handled, err)
	}
	if handled, err := h.sc.CallDeviceAction(context.Background(), first, map[string]any{"x": "y"}, nil); !handled || err != nil {
		t.Fatalf("CallDeviceAction = (%v, %v)", handled, err)
	}
	seenLock.Lock()
	seq, _ := execReq["sequence"].([]any)
	act, _ := seq[0].(map[string]any)
	if act["device_id"] != "sc_dev_da" || act["entity_id"] != "camera.porch" || execReq["variables"].(map[string]any)["x"] != "y" {
		seenLock.Unlock()
		t.Fatalf("unexpected execute_script payload: %v", execReq)
	}
	seenLock.Unlock()

	// HTTP proxy via httpapi.Server (testing media_player_proxy + camera_proxy fallback).
	srv := httpapi.NewServer(h.hass, &httpapi.ServerConfig{}, httpapi.Options{Auth: fakeHTTPAuth{tok: "hago-tok"}})
	h.sc.RegisterHTTP(srv)
	_ = srv.RegisterView(&httpapi.View{
		URL: "/api/camera_proxy/{entity_id}", Name: "test:cam", NoAuth: true,
		Methods: map[string]httpapi.HandlerFunc{
			http.MethodGet: func(w http.ResponseWriter, r *http.Request) error {
				handled, err := h.sc.ServeHTTPProxy(w, r)
				if handled || err != nil {
					return err
				}
				return &httpapi.StatusError{Code: http.StatusNotFound}
			},
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/camera_proxy/"+hagoCamID+"?width=320&token=cam-signed-tok", nil)
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "SC-JPEG-320" {
		t.Fatalf("camera proxy = (%d, %q)", rec.Code, rec.Body.String())
	}

	reqBad := httptest.NewRequest(http.MethodGet, "/api/camera_proxy/"+hagoCamID+"?token=wrong", nil)
	recBad := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recBad, reqBad)
	if recBad.Code != http.StatusForbidden {
		t.Fatalf("bad query token status = %d, want 403", recBad.Code)
	}

	reqMP := httptest.NewRequest(http.MethodHead, "/api/media_player_proxy/media_player.den", nil)
	reqMP.Header.Set("Authorization", "Bearer hago-tok")
	recMP := httptest.NewRecorder()
	srv.Handler().ServeHTTP(recMP, reqMP)
	if recMP.Code != http.StatusOK || recMP.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("media_player HEAD = (%d, %v)", recMP.Code, recMP.Header())
	}
}
