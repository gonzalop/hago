package bootstrap

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestRestBootstrapAndCheckConfig(t *testing.T) {
	var swOn atomic.Bool
	var notified atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/coord":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"temp":23.4,"ready":true}`))
		case "/plat":
			_, _ = w.Write([]byte(`{"count":7,"open":1}`))
		case "/sw":
			if r.Method == http.MethodGet {
				if swOn.Load() {
					_, _ = w.Write([]byte("ON"))
				} else {
					_, _ = w.Write([]byte("OFF"))
				}
				return
			}
			b, _ := io.ReadAll(r.Body)
			swOn.Store(string(b) == "ON")
			w.WriteHeader(http.StatusOK)
		case "/notify":
			notified.Store(true)
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	yamlCfg := `
rest:
  - resource: "` + srv.URL + `/coord"
    scan_interval: 3600
    sensor:
      - name: "Coord Temp"
        value_template: "{{ value_json.temp }}"
    binary_sensor:
      - name: "Coord Ready"
        value_template: "{{ value_json.ready }}"
sensor:
  - platform: rest
    name: "Plat Count"
    resource: "` + srv.URL + `/plat"
    value_template: "{{ value_json.count }}"
    scan_interval: 3600
binary_sensor:
  - platform: rest
    name: "Plat Open"
    resource: "` + srv.URL + `/plat"
    value_template: "{{ value_json.open }}"
    scan_interval: 3600
switch:
  - platform: rest
    name: "Plat Switch"
    resource: "` + srv.URL + `/sw"
    scan_interval: 3600
notify:
  - platform: rest
    name: "Plat Hook"
    resource: "` + srv.URL + `/notify"
    method: POST_JSON
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	res := checkconfig.Check(dir, nil)
	if len(res.Errors) > 0 || len(res.Warnings) > 0 {
		t.Fatalf("checkconfig errors=%v warnings=%v", res.Errors, res.Warnings)
	}

	in, err := Start(Options{ConfigDir: dir, HTTP: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer in.Stop(context.Background())

	checks := map[string]string{
		"sensor.coord_temp":         "23.4",
		"binary_sensor.coord_ready": "on",
		"sensor.plat_count":         "7",
		"binary_sensor.plat_open":   "on",
		"switch.plat_switch":        "off",
	}
	for id, want := range checks {
		st := in.Hass.States.Get(id)
		if st == nil || st.State != want {
			t.Fatalf("%s = %#v, want %q", id, st, want)
		}
	}

	if _, err := in.Hass.Services.Call(context.Background(), "switch", "turn_on",
		pyval.DictOf("entity_id", "switch.plat_switch"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("switch.turn_on: %v", err)
	}
	if !swOn.Load() {
		t.Fatal("rest switch server did not turn on")
	}
	if _, err := in.Hass.Services.Call(context.Background(), "notify", "plat_hook",
		pyval.DictOf("message", "hi"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("notify.plat_hook: %v", err)
	}
	if !notified.Load() {
		t.Fatal("rest notify server did not receive request")
	}
}
