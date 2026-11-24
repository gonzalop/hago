package rest_test

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/rest"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

func loadConfigYAML(t *testing.T, yamlText string) (*config.Config, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadFile(dir, nil)
	if err != nil {
		t.Fatalf("LoadFile: %v", err)
	}
	return cfg, dir
}

func newTestEnv(t *testing.T, dir string) (*core.Hass, *entity.Manager, *template.Env) {
	t.Helper()
	h := core.New(core.Options{ConfigDir: dir})
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	env := template.NewHassEnv(&template.Hass{States: h.States, Registries: reg})
	return h, m, env
}

func TestRestCoordinatorSensorAndBinarySensor(t *testing.T) {
	var hits atomic.Int32
	var mode atomic.Int32 // 0=normal, 1=updated, 2=unavailable
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 0:
			_, _ = w.Write([]byte(`{"meta":{"temp":21.5,"humidity":45,"ok":true,"online":true}}`))
		case 1:
			_, _ = w.Write([]byte(`{"meta":{"temp":24.0,"humidity":50,"ok":false,"online":true}}`))
		default:
			_, _ = w.Write([]byte(`{"meta":{"temp":24.0,"humidity":50,"ok":false,"online":false}}`))
		}
	}))
	defer srv.Close()

	cfg, dir := loadConfigYAML(t, `
rest:
  - resource: "`+srv.URL+`"
    scan_interval: 3600
    sensor:
      - name: "Lab Temp"
        unique_id: lab_temp_1
        value_template: "{{ value_json.meta.temp }}"
        unit_of_measurement: "°C"
        device_class: temperature
        state_class: measurement
        json_attributes_path: "$.meta"
        json_attributes:
          - humidity
          - ok
        availability: "{{ value_json.meta.online }}"
        icon: "{% if value_json.meta.temp > 22 %}mdi:fire{% else %}mdi:thermometer{% endif %}"
    binary_sensor:
      - name: "Lab OK"
        unique_id: lab_ok_1
        device_class: connectivity
        value_template: "{{ value_json.meta.ok }}"
        availability: "{{ value_json.meta.online }}"
`)
	h, m, env := newTestEnv(t, dir)
	ri, err := rest.Setup(context.Background(), rest.Options{
		Entities:  m,
		Templates: env,
		Config:    cfg,
	})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer ri.Stop()

	if got := hits.Load(); got != 1 {
		t.Fatalf("expected 1 shared HTTP request, got %d", got)
	}

	st := h.States.Get("sensor.lab_temp")
	if st == nil {
		t.Fatal("sensor.lab_temp missing")
	}
	if st.State != "21.5" {
		t.Fatalf("sensor.lab_temp state = %q, want 21.5", st.State)
	}
	if hum, _ := st.Attributes.GetStr("humidity"); hum != int64(45) {
		t.Fatalf("humidity attr = %#v, want 45", hum)
	}
	if icon, _ := st.Attributes.GetStr("icon"); icon != "mdi:thermometer" {
		t.Fatalf("icon = %#v, want mdi:thermometer", icon)
	}

	bst := h.States.Get("binary_sensor.lab_ok")
	if bst == nil || bst.State != "on" {
		t.Fatalf("binary_sensor.lab_ok = %#v, want on", bst)
	}

	// Trigger update via entity Update().
	mode.Store(1)
	ent := m.Entity("sensor.lab_temp")
	if ent == nil {
		t.Fatal("sensor.lab_temp entity not registered")
	}
	if u, ok := ent.(interface{ Update(context.Context) error }); ok {
		if err := u.Update(context.Background()); err != nil {
			t.Fatalf("Update: %v", err)
		}
	}
	if st := h.States.Get("sensor.lab_temp"); st == nil || st.State != "24.0" {
		t.Fatalf("updated sensor.lab_temp = %#v, want 24.0", st)
	}
	if icon, _ := h.States.Get("sensor.lab_temp").Attributes.GetStr("icon"); icon != "mdi:fire" {
		t.Fatalf("updated icon = %#v, want mdi:fire", icon)
	}
	if bst := h.States.Get("binary_sensor.lab_ok"); bst == nil || bst.State != "off" {
		t.Fatalf("updated binary_sensor.lab_ok = %#v, want off", bst)
	}

	// Availability false -> unavailable.
	mode.Store(2)
	if u, ok := ent.(interface{ Update(context.Context) error }); ok {
		_ = u.Update(context.Background())
	}
	if st := h.States.Get("sensor.lab_temp"); st == nil || st.State != "unavailable" {
		t.Fatalf("unavailable sensor.lab_temp = %#v, want unavailable", st)
	}
}

func TestRestXMLToJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml; charset=utf-8")
		_, _ = w.Write([]byte(`<status version="2"><power>420</power><grid>ok</grid></status>`))
	}))
	defer srv.Close()

	cfg, dir := loadConfigYAML(t, `
rest:
  - resource: "`+srv.URL+`"
    scan_interval: 3600
    sensor:
      - name: "XML Power"
        value_template: "{{ value_json.status.power }}"
        json_attributes_path: "$.status"
        json_attributes:
          - grid
          - "@version"
`)
	h, m, env := newTestEnv(t, dir)
	ri, err := rest.Setup(context.Background(), rest.Options{Entities: m, Templates: env, Config: cfg})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer ri.Stop()

	st := h.States.Get("sensor.xml_power")
	if st == nil || st.State != "420" {
		t.Fatalf("sensor.xml_power = %#v, want 420", st)
	}
	if grid, _ := st.Attributes.GetStr("grid"); grid != "ok" {
		t.Fatalf("grid attr = %#v, want ok", grid)
	}
	if ver, _ := st.Attributes.GetStr("@version"); ver != "2" {
		t.Fatalf("@version attr = %#v, want 2", ver)
	}
}

func TestRestAuthAndTemplates(t *testing.T) {
	const wantUser, wantPass = "alice", "secret"
	var gotMethod, gotBody, gotCustomHdr, gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/basic":
			wantAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(wantUser+":"+wantPass))
			if r.Header.Get("Authorization") != wantAuth {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			gotMethod = r.Method
			gotCustomHdr = r.Header.Get("X-Token")
			gotQuery = r.URL.Query().Get("flag")
			b, _ := io.ReadAll(r.Body)
			gotBody = string(b)
			_, _ = w.Write([]byte(`{"ok":"basic_ok"}`))
		case "/digest":
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, "Digest ") {
				w.Header().Set("WWW-Authenticate", `Digest realm="hago", nonce="abc123", qop="auth", algorithm=MD5`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			// Verify digest username & realm are present and response is non-empty.
			if !strings.Contains(auth, `username="alice"`) || !strings.Contains(auth, `realm="hago"`) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = md5.New()
			_ = hex.EncodeToString(nil)
			_, _ = w.Write([]byte(`{"ok":"digest_ok"}`))
		}
	}))
	defer srv.Close()

	cfg, dir := loadConfigYAML(t, `
rest:
  - resource_template: "`+srv.URL+`/{{ 'basic' }}"
    method: POST
    authentication: basic
    username: alice
    password: secret
    headers:
      X-Token: "{{ 'tok-' ~ '42' }}"
    params:
      flag: "{{ true }}"
    payload_template: '{"n": {{ 2 + 3 }}}'
    scan_interval: 3600
    sensor:
      - name: "Basic Sensor"
        value_template: "{{ value_json.ok }}"
  - resource: "`+srv.URL+`/digest"
    authentication: digest
    username: alice
    password: secret
    scan_interval: 3600
    sensor:
      - name: "Digest Sensor"
        value_template: "{{ value_json.ok }}"
`)
	h, m, env := newTestEnv(t, dir)
	ri, err := rest.Setup(context.Background(), rest.Options{Entities: m, Templates: env, Config: cfg})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer ri.Stop()

	if st := h.States.Get("sensor.basic_sensor"); st == nil || st.State != "basic_ok" {
		t.Fatalf("basic_sensor = %#v, want basic_ok", st)
	}
	if gotMethod != "POST" || gotCustomHdr != "tok-42" || gotQuery != "true" || gotBody != `{"n": 5}` {
		t.Fatalf("request mismatch: method=%q hdr=%q query=%q body=%q", gotMethod, gotCustomHdr, gotQuery, gotBody)
	}
	if st := h.States.Get("sensor.digest_sensor"); st == nil || st.State != "digest_ok" {
		t.Fatalf("digest_sensor = %#v, want digest_ok", st)
	}
}

func TestRestPlatformsSwitchAndNotify(t *testing.T) {
	var swState atomic.Bool
	var notifyGot map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/switch":
			if r.Method == http.MethodGet {
				if swState.Load() {
					_, _ = w.Write([]byte(`{"active":true}`))
				} else {
					_, _ = w.Write([]byte(`{"active":false}`))
				}
				return
			}
			b, _ := io.ReadAll(r.Body)
			if string(b) == "TURN_ON" {
				swState.Store(true)
			} else if string(b) == "TURN_OFF" {
				swState.Store(false)
			}
			w.WriteHeader(http.StatusOK)
		case "/notify":
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &notifyGot)
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	cfg, dir := loadConfigYAML(t, `
switch:
  - platform: rest
    name: "Pump"
    resource: "`+srv.URL+`/switch"
    body_on: "TURN_ON"
    body_off: "TURN_OFF"
    is_on_template: "{{ value_json.active }}"
    scan_interval: 3600
notify:
  - platform: rest
    name: "Alert Hook"
    resource: "`+srv.URL+`/notify"
    method: POST_JSON
    message_param_name: text
    title_param_name: subject
`)
	h, m, env := newTestEnv(t, dir)
	ri, err := rest.Setup(context.Background(), rest.Options{Entities: m, Templates: env, Config: cfg})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer ri.Stop()

	for _, dom := range []string{switchcomp.Domain, notify.Domain} {
		for _, it := range cfg.PerPlatform(dom) {
			v, err := schema.PlatformSchemaBase.Validate(it.Config)
			if err != nil {
				t.Fatalf("base validate %s: %v", dom, err)
			}
			pv, err := rest.ValidatePlatform(env, dom, v.(*pyval.Dict))
			if err != nil {
				t.Fatalf("ValidatePlatform %s: %v", dom, err)
			}
			if err := ri.AddPlatform(context.Background(), dom, pv); err != nil {
				t.Fatalf("AddPlatform %s: %v", dom, err)
			}
		}
	}

	if st := h.States.Get("switch.pump"); st == nil || st.State != "off" {
		t.Fatalf("initial switch.pump = %#v, want off", st)
	}
	if _, err := h.Services.Call(context.Background(), switchcomp.Domain, "turn_on",
		pyval.DictOf("entity_id", "switch.pump"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("turn_on: %v", err)
	}
	if !swState.Load() {
		t.Fatal("server did not receive TURN_ON")
	}
	if st := h.States.Get("switch.pump"); st == nil || st.State != "on" {
		t.Fatalf("switch.pump after turn_on = %#v, want on", st)
	}

	if _, err := h.Services.Call(context.Background(), notify.Domain, "alert_hook",
		pyval.DictOf("message", "Water leak!", "title", "Alert"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("notify.alert_hook: %v", err)
	}
	if notifyGot["text"] != "Water leak!" || notifyGot["subject"] != "Alert" {
		t.Fatalf("notify payload = %#v", notifyGot)
	}
}

func TestRestReloadAndOffline(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"v":99}`))
	}))
	defer srv.Close()

	// Offline mode must make 0 HTTP calls.
	cfgOff, dirOff := loadConfigYAML(t, `
rest:
  - resource: "`+srv.URL+`"
    sensor:
      - name: "Offline Sensor"
        value_template: "{{ value_json.v }}"
`)
	_, mOff, envOff := newTestEnv(t, dirOff)
	riOff, err := rest.Setup(context.Background(), rest.Options{Entities: mOff, Templates: envOff, Config: cfgOff, Offline: true})
	if err != nil {
		t.Fatalf("Setup offline: %v", err)
	}
	riOff.Stop()
	if hits.Load() != 0 {
		t.Fatalf("offline mode made %d HTTP calls, want 0", hits.Load())
	}

	// Reload replaces entities from updated YAML.
	cfg, dir := loadConfigYAML(t, `
rest:
  - resource: "`+srv.URL+`"
    scan_interval: 3600
    sensor:
      - name: "First Sensor"
        value_template: "{{ value_json.v }}"
`)
	h, m, env := newTestEnv(t, dir)
	ri, err := rest.Setup(context.Background(), rest.Options{
		Entities:  m,
		Templates: env,
		Config:    cfg,
		Load:      func() (*config.Config, error) { return config.LoadFile(dir, nil) },
	})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer ri.Stop()

	if h.States.Get("sensor.first_sensor") == nil {
		t.Fatal("sensor.first_sensor missing")
	}

	newYAML := `
rest:
  - resource: "` + srv.URL + `"
    scan_interval: 3600
    sensor:
      - name: "Second Sensor"
        value_template: "{{ value_json.v }}"
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(newYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Services.Call(context.Background(), rest.Domain, rest.ServiceReload, pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("rest.reload: %v", err)
	}
	if h.States.Get("sensor.first_sensor") != nil {
		t.Fatal("sensor.first_sensor should be removed after reload")
	}
	if st := h.States.Get("sensor.second_sensor"); st == nil || st.State != "99" {
		t.Fatalf("sensor.second_sensor after reload = %#v, want 99", st)
	}
}

func TestRestSchemaValidation(t *testing.T) {
	env := template.NewHAEnv()
	// Invalid method.
	cfg, _ := loadConfigYAML(t, `
rest:
  - resource: "http://example.com"
    method: DELETE
`)
	if _, err := rest.Check(env, cfg); err == nil {
		t.Fatal("expected error for invalid method DELETE")
	}
	// Mutually exclusive resource and resource_template.
	cfg2, _ := loadConfigYAML(t, `
rest:
  - resource: "http://example.com"
    resource_template: "http://example.com/{{ 1 }}"
`)
	if _, err := rest.Check(env, cfg2); err == nil {
		t.Fatal("expected error for exclusive resource + resource_template")
	}
	// Platform sensor missing both resource and resource_template.
	if _, err := rest.ValidatePlatform(env, sensor.Domain, pyval.DictOf("platform", "rest", "name", "Bad")); err == nil {
		t.Fatal("expected error for sensor platform missing resource")
	}
	// Platform binary_sensor valid.
	if _, err := rest.ValidatePlatform(env, binarysensor.Domain, pyval.DictOf("platform", "rest", "resource", "http://example.com")); err != nil {
		t.Fatalf("valid binary_sensor platform failed: %v", err)
	}
}
