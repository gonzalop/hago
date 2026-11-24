package bootstrap

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestStatisticsAndMQTTCheckConfigBootstrap(t *testing.T) {
	dir := t.TempDir()
	yamlCfg := `
recorder:
  commit_interval: 0
mqtt:
  sensor:
    - name: "MQTT Temp"
      state_topic: "home/temp"
sensor:
  - platform: statistics
    name: "Avg Temp"
    entity_id: sensor.src_temp
    state_characteristic: mean
    sampling_size: 10
    max_age:
      minutes: 30
    precision: 1
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	res := checkconfig.Check(dir, nil)
	if len(res.Errors) > 0 || len(res.Warnings) > 0 {
		t.Fatalf("checkconfig errors=%v warnings=%v", res.Errors, res.Warnings)
	}

	in, err := Start(Options{ConfigDir: dir, HTTP: true, Recorder: true, Offline: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	attrs := pyval.DictOf("unit_of_measurement", "°C", "device_class", "temperature")
	for _, v := range []string{"10", "20", "30"} {
		if err := in.Hass.States.Set("sensor.src_temp", v, attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if st := in.Hass.States.Get("sensor.avg_temp"); st == nil || st.State != "20.0" {
		in.Stop(context.Background())
		t.Fatalf("sensor.avg_temp = %#v, want 20.0", st)
	}
	// Flush recorder and restart to verify history preload.
	in.Stop(context.Background())

	in2, err := Start(Options{ConfigDir: dir, HTTP: true, Recorder: true, Offline: true})
	if err != nil {
		t.Fatalf("Start 2: %v", err)
	}
	defer in2.Stop(context.Background())

	if st := in2.Hass.States.Get("sensor.avg_temp"); st == nil || st.State != "20.0" {
		t.Fatalf("sensor.avg_temp after restart = %#v, want 20.0", st)
	}
}
