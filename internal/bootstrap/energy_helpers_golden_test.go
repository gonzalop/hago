package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/components/derivative"
	"github.com/gonzalop/hago/internal/components/integration"
	"github.com/gonzalop/hago/internal/components/utilitymeter"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
)

type energyGoldenFile struct {
	SchemaVersion int                `json:"schema_version"`
	TZ            string             `json:"tz"`
	BaseTime      string             `json:"base_time"`
	Cases         []energyGoldenCase `json:"cases"`
}

type energyGoldenCase struct {
	Name   string            `json:"name"`
	Helper string            `json:"helper"`
	Snap   *energyGoldenSnap `json:"snap"`
	Steps  []map[string]any  `json:"steps"`
}

type energyGoldenSnap struct {
	EntityID   string         `json:"entity_id"`
	State      string         `json:"state"`
	Attributes map[string]any `json:"attributes"`
}

func decodeSnap(t *testing.T, raw any) *energyGoldenSnap {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	var snap energyGoldenSnap
	if err := json.Unmarshal(b, &snap); err != nil {
		t.Fatal(err)
	}
	return &snap
}

func assertStateSnap(t *testing.T, label string, h *core.Hass, want *energyGoldenSnap) {
	t.Helper()
	st := h.States.Get(want.EntityID)
	if st == nil {
		t.Fatalf("%s: entity %s missing, want state=%q", label, want.EntityID, want.State)
	}
	if st.State != want.State {
		t.Errorf("%s: %s state = %q, want %q", label, want.EntityID, st.State, want.State)
	}
	gotAttrs := map[string]any{}
	if st.Attributes != nil {
		for _, k := range st.Attributes.Keys() {
			ks, _ := k.(string)
			v, _ := st.Attributes.Get(k)
			gotAttrs[ks] = normalizeAttr(v)
		}
	}
	if !reflect.DeepEqual(gotAttrs, want.Attributes) {
		t.Errorf("%s: %s attributes mismatch:\n got: %#v\nwant: %#v", label, want.EntityID, gotAttrs, want.Attributes)
	}
}

func normalizeAttr(v any) any {
	switch x := v.(type) {
	case *pyval.List:
		out := make([]any, len(x.Items))
		for i, it := range x.Items {
			out[i] = normalizeAttr(it)
		}
		return out
	case int64:
		return float64(x)
	case int:
		return float64(x)
	default:
		return x
	}
}

func setClock(clk *core.ManualClock, target time.Time) {
	if d := target.Sub(clk.Now()); d > 0 {
		clk.Advance(d)
	}
}

func startEnergyHelperInstance(t *testing.T, tz string, baseTime time.Time, yamlCfg string) (*Instance, *core.ManualClock) {
	t.Helper()
	dir := t.TempDir()
	fullCfg := fmt.Sprintf("homeassistant:\n  time_zone: %s\n%s\n", tz, yamlCfg)
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(fullCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	clk := core.NewManualClock(baseTime)
	in, err := Start(Options{
		ConfigDir:  dir,
		HTTP:       true,
		HTTPListen: "127.0.0.1:0",
		Clock:      clk,
		Timers:     clk,
		Offline:    true,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { in.Stop(context.Background()) })
	return in, clk
}

func TestEnergyHelpersGolden(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "energy_helpers", "cases.json"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var gf energyGoldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatalf("unmarshal golden: %v", err)
	}
	baseTime, err := time.Parse(time.RFC3339, gf.BaseTime)
	if err != nil {
		t.Fatalf("parse base_time: %v", err)
	}

	byName := map[string]energyGoldenCase{}
	for _, c := range gf.Cases {
		byName[c.Name] = c
	}

	t.Run("integration_trapezoidal_power_kwh", func(t *testing.T) {
		c := byName["integration_trapezoidal_power_kwh"]
		in, clk := startEnergyHelperInstance(t, gf.TZ, baseTime, `
sensor:
  - platform: integration
    name: Energy Trapezoidal
    source: sensor.power
    unit_prefix: k
    unit_time: h
    round: 3
    method: trapezoidal
`)
		powerAttrs := pyval.DictOf("unit_of_measurement", "W", "device_class", "power")
		if err := in.Hass.States.Set("sensor.power", "0", powerAttrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "step 0", in.Hass, decodeSnap(t, c.Steps[0]["snap"]))

		for i, step := range c.Steps[1:] {
			atS := int64(step["at_s"].(float64))
			setClock(clk, baseTime.Add(time.Duration(atS)*time.Second))
			val := step["set"].(string)
			if err := in.Hass.States.Set("sensor.power", val, powerAttrs, core.SetOptions{}); err != nil {
				t.Fatal(err)
			}
			assertStateSnap(t, fmt.Sprintf("step %d (at_s=%d, set=%s)", i+1, atS, val), in.Hass, decodeSnap(t, step["snap"]))
		}
	})

	t.Run("integration_left_vs_right", func(t *testing.T) {
		c := byName["integration_left_vs_right"]
		in, clk := startEnergyHelperInstance(t, gf.TZ, baseTime, `
sensor:
  - platform: integration
    name: Int Left
    source: sensor.load
    unit_time: h
    round: 3
    method: left
  - platform: integration
    name: Int Right
    source: sensor.load
    unit_time: h
    round: 3
    method: right
`)
		loadAttrs := pyval.DictOf("unit_of_measurement", "W", "device_class", "power")
		if err := in.Hass.States.Set("sensor.load", "100", loadAttrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		for i, step := range c.Steps {
			atS := int64(step["at_s"].(float64))
			setClock(clk, baseTime.Add(time.Duration(atS)*time.Second))
			val := step["set"].(string)
			if err := in.Hass.States.Set("sensor.load", val, loadAttrs, core.SetOptions{}); err != nil {
				t.Fatal(err)
			}
			assertStateSnap(t, fmt.Sprintf("step %d left", i), in.Hass, decodeSnap(t, step["left"]))
			assertStateSnap(t, fmt.Sprintf("step %d right", i), in.Hass, decodeSnap(t, step["right"]))
		}
	})

	t.Run("integration_unit_cancellation", func(t *testing.T) {
		c := byName["integration_unit_cancellation"]
		in, clk := startEnergyHelperInstance(t, gf.TZ, baseTime, `
sensor:
  - platform: integration
    name: Distance Traveled
    source: sensor.speed
    unit_time: h
    round: 2
    method: trapezoidal
`)
		speedAttrs := pyval.DictOf("unit_of_measurement", "km/h")
		if err := in.Hass.States.Set("sensor.speed", "60", speedAttrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		setClock(clk, baseTime.Add(1800*time.Second))
		if err := in.Hass.States.Set("sensor.speed", "80", speedAttrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "final", in.Hass, c.Snap)
	})

	t.Run("derivative_energy_to_power_window", func(t *testing.T) {
		c := byName["derivative_energy_to_power_window"]
		in, clk := startEnergyHelperInstance(t, gf.TZ, baseTime, `
sensor:
  - platform: derivative
    name: Power From Energy
    source: sensor.energy
    unit_time: h
    time_window: "01:00:00"
    round: 2
`)
		attrs := pyval.DictOf("unit_of_measurement", "kWh", "device_class", "energy", "state_class", "total_increasing")
		if err := in.Hass.States.Set("sensor.energy", "10", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "step 0", in.Hass, decodeSnap(t, c.Steps[0]["snap"]))

		for i, step := range c.Steps[1:] {
			atS := int64(step["at_s"].(float64))
			setClock(clk, baseTime.Add(time.Duration(atS)*time.Second))
			val := step["set"].(string)
			if err := in.Hass.States.Set("sensor.energy", val, attrs, core.SetOptions{}); err != nil {
				t.Fatal(err)
			}
			assertStateSnap(t, fmt.Sprintf("step %d (at_s=%d, set=%s)", i+1, atS, val), in.Hass, decodeSnap(t, step["snap"]))
		}
	})

	t.Run("derivative_generic_unit_per_min", func(t *testing.T) {
		c := byName["derivative_generic_unit_per_min"]
		in, clk := startEnergyHelperInstance(t, gf.TZ, baseTime, `
sensor:
  - platform: derivative
    name: Temp Rate
    source: sensor.temp
    unit_time: min
    round: 3
`)
		attrs := pyval.DictOf("unit_of_measurement", "°C")
		if err := in.Hass.States.Set("sensor.temp", "20.0", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		setClock(clk, baseTime.Add(120*time.Second))
		if err := in.Hass.States.Set("sensor.temp", "23.0", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "final", in.Hass, c.Snap)
	})

	t.Run("utility_meter_single_tariff_daily", func(t *testing.T) {
		c := byName["utility_meter_single_tariff_daily"]
		in, _ := startEnergyHelperInstance(t, gf.TZ, baseTime, `
utility_meter:
  daily_energy:
    source: sensor.energy
    name: Daily Energy
    cycle: daily
`)
		attrs := pyval.DictOf("unit_of_measurement", "kWh", "device_class", "energy")
		if err := in.Hass.States.Set("sensor.energy", "100", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		// Reset to match HA where sensor.energy was already "100" before setup_component.
		// Our first set above initialized native_value=0 and last_valid_state=100; verify subsequent steps.
		if err := in.Hass.States.Set("sensor.energy", "105.5", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "set_105.5", in.Hass, decodeSnap(t, c.Steps[1]["snap"]))

		if err := in.Hass.States.Set("sensor.energy", "110.25", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "set_110.25", in.Hass, decodeSnap(t, c.Steps[2]["snap"]))

		if err := in.Hass.States.Set("sensor.energy", "108.0", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "set_108.0", in.Hass, decodeSnap(t, c.Steps[3]["snap"]))

		if _, err := in.Hass.Services.Call(context.Background(), utilitymeter.Domain, utilitymeter.ServiceCalibrate,
			pyval.DictOf("entity_id", "sensor.daily_energy", "value", "200.5"), core.CallOptions{Blocking: true}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "calibrate", in.Hass, decodeSnap(t, c.Steps[4]["snap"]))

		if _, err := in.Hass.Services.Call(context.Background(), utilitymeter.Domain, utilitymeter.ServiceReset,
			pyval.DictOf("entity_id", "sensor.daily_energy"), core.CallOptions{Blocking: true}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "reset", in.Hass, decodeSnap(t, c.Steps[5]["snap"]))
	})

	t.Run("utility_meter_multi_tariff", func(t *testing.T) {
		c := byName["utility_meter_multi_tariff"]
		in, _ := startEnergyHelperInstance(t, gf.TZ, baseTime, `
utility_meter:
  monthly_grid:
    source: sensor.grid
    name: Monthly Grid
    cycle: monthly
    offset:
      days: 2
    tariffs:
      - peak
      - offpeak
`)
		attrs := pyval.DictOf("unit_of_measurement", "kWh", "device_class", "energy")
		assertStateSnap(t, "init select", in.Hass, decodeSnap(t, c.Steps[0]["select"]))
		assertStateSnap(t, "init peak", in.Hass, decodeSnap(t, c.Steps[0]["peak"]))
		assertStateSnap(t, "init offpeak", in.Hass, decodeSnap(t, c.Steps[0]["offpeak"]))

		if err := in.Hass.States.Set("sensor.grid", "50", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := in.Hass.States.Set("sensor.grid", "55", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "set_55 peak", in.Hass, decodeSnap(t, c.Steps[1]["peak"]))
		assertStateSnap(t, "set_55 offpeak", in.Hass, decodeSnap(t, c.Steps[1]["offpeak"]))

		if _, err := in.Hass.Services.Call(context.Background(), "select", "select_option",
			pyval.DictOf("entity_id", "select.monthly_grid", "option", "offpeak"), core.CallOptions{Blocking: true}); err != nil {
			t.Fatal(err)
		}
		if err := in.Hass.States.Set("sensor.grid", "62", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "switch_offpeak select", in.Hass, decodeSnap(t, c.Steps[2]["select"]))
		assertStateSnap(t, "switch_offpeak peak", in.Hass, decodeSnap(t, c.Steps[2]["peak"]))
		assertStateSnap(t, "switch_offpeak offpeak", in.Hass, decodeSnap(t, c.Steps[2]["offpeak"]))

		if _, err := in.Hass.Services.Call(context.Background(), utilitymeter.Domain, utilitymeter.ServiceReset,
			pyval.DictOf("entity_id", "select.monthly_grid"), core.CallOptions{Blocking: true}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "reset_select peak", in.Hass, decodeSnap(t, c.Steps[3]["peak"]))
		assertStateSnap(t, "reset_select offpeak", in.Hass, decodeSnap(t, c.Steps[3]["offpeak"]))
	})

	t.Run("utility_meter_delta_net_cron_always_avail", func(t *testing.T) {
		c := byName["utility_meter_delta_net_cron_always_avail"]
		in, _ := startEnergyHelperInstance(t, gf.TZ, baseTime, `
utility_meter:
  net_meter:
    source: sensor.net_delta
    name: Net Meter
    cron: "0 0 1 * *"
    delta_values: true
    net_consumption: true
    always_available: true
`)
		attrs := pyval.DictOf("unit_of_measurement", "kWh", "device_class", "energy")
		if err := in.Hass.States.Set("sensor.net_delta", "4.5", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "delta_4.5", in.Hass, decodeSnap(t, c.Steps[0]["snap"]))

		if err := in.Hass.States.Set("sensor.net_delta", "-1.5", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "delta_-1.5", in.Hass, decodeSnap(t, c.Steps[1]["snap"]))

		if err := in.Hass.States.Set("sensor.net_delta", "unavailable", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "unavailable", in.Hass, decodeSnap(t, c.Steps[2]["snap"]))
	})

	t.Run("utility_meter_periodically_resetting_false", func(t *testing.T) {
		c := byName["utility_meter_periodically_resetting_false"]
		in, _ := startEnergyHelperInstance(t, gf.TZ, baseTime, `
utility_meter:
  non_resetting:
    source: sensor.total_src
    name: Non Resetting
    periodically_resetting: false
`)
		attrs := pyval.DictOf("unit_of_measurement", "kWh", "device_class", "energy")
		if err := in.Hass.States.Set("sensor.total_src", "10", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := in.Hass.States.Set("sensor.total_src", "12", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "set_12", in.Hass, decodeSnap(t, c.Steps[0]["snap"]))

		if err := in.Hass.States.Set("sensor.total_src", "unavailable", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "unavailable", in.Hass, decodeSnap(t, c.Steps[1]["snap"]))

		if err := in.Hass.States.Set("sensor.total_src", "17", attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
		assertStateSnap(t, "recover_17", in.Hass, decodeSnap(t, c.Steps[2]["snap"]))
	})
}

func TestEnergyHelpersConfigFlowsAndCheckConfig(t *testing.T) {
	t.Parallel()
	baseTime := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	in, clk := startEnergyHelperInstance(t, "UTC", baseTime, "")

	powerAttrs := pyval.DictOf("unit_of_measurement", "W", "device_class", "power")
	if err := in.Hass.States.Set("sensor.flow_power", "100", powerAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	energyAttrs := pyval.DictOf("unit_of_measurement", "kWh", "device_class", "energy", "state_class", "total_increasing")
	if err := in.Hass.States.Set("sensor.flow_energy", "10", energyAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}

	// 1. Integration UI config flow + options flow
	res, err := in.ConfigEntries.Flows().Init(integration.Domain, pyval.DictOf("source", "user"), nil)
	if err != nil || res.Type != flow.Form {
		t.Fatalf("integration init flow: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "UI Integral",
		"source", "sensor.flow_power",
		"method", "left",
		"unit_prefix", "k",
		"unit_time", "h",
		"round", int64(3),
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("integration configure flow: res=%+v err=%v", res, err)
	}
	setClock(clk, baseTime.Add(3600*time.Second))
	if err := in.Hass.States.Set("sensor.flow_power", "200", powerAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if st := in.Hass.States.Get("sensor.ui_integral"); st == nil || st.State != "0.100" {
		t.Fatalf("sensor.ui_integral = %#v, want 0.100", st)
	}

	// 2. Derivative UI config flow
	res, err = in.ConfigEntries.Flows().Init(derivative.Domain, pyval.DictOf("source", "user"), nil)
	if err != nil || res.Type != flow.Form {
		t.Fatalf("derivative init flow: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "UI Deriv",
		"source", "sensor.flow_energy",
		"round", int64(2),
		"time_window", pyval.DictOf("hours", int64(0), "minutes", int64(0), "seconds", int64(0)),
		"unit_time", "h",
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("derivative configure flow: res=%+v err=%v", res, err)
	}
	setClock(clk, baseTime.Add(5400*time.Second))
	if err := in.Hass.States.Set("sensor.flow_energy", "11.5", energyAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if st := in.Hass.States.Get("sensor.ui_deriv"); st == nil || st.State != "1.00" {
		t.Fatalf("sensor.ui_deriv = %#v, want 1.00", st)
	}

	// 3. Utility Meter UI config flow (duplicate tariffs rejected, then valid created)
	res, err = in.ConfigEntries.Flows().Init(utilitymeter.Domain, pyval.DictOf("source", "user"), nil)
	if err != nil || res.Type != flow.Form {
		t.Fatalf("utility_meter init flow: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "UI Meter",
		"source", "sensor.flow_energy",
		"cycle", "daily",
		"offset", int64(0),
		"tariffs", pyval.NewList("day", "day"),
		"net_consumption", false,
		"delta_values", false,
		"periodically_resetting", true,
		"always_available", false,
	))
	if err != nil || res.Type != flow.Form || res.Errors == nil || res.Errors.Str("base") != "tariffs_not_unique" {
		t.Fatalf("utility_meter duplicate tariffs: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "UI Meter",
		"source", "sensor.flow_energy",
		"cycle", "daily",
		"offset", int64(0),
		"tariffs", pyval.NewList("day", "night"),
		"net_consumption", false,
		"delta_values", false,
		"periodically_resetting", true,
		"always_available", false,
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("utility_meter configure flow: res=%+v err=%v", res, err)
	}
	if st := in.Hass.States.Get("select.ui_meter"); st == nil || st.State != "day" {
		t.Fatalf("select.ui_meter = %#v, want day", st)
	}

	// 4. checkconfig validation for YAML errors
	badDir := t.TempDir()
	badYAML := `
utility_meter:
  bad_meter:
    source: sensor.flow_energy
    cycle: daily
    cron: "0 0 * * *"
`
	if err := os.WriteFile(filepath.Join(badDir, "configuration.yaml"), []byte(badYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	chk := checkconfig.Check(badDir, nil)
	if len(chk.Warnings) == 0 {
		t.Errorf("expected checkconfig warning for utility_meter with both cycle and cron")
	}
}

func TestEnergyHelpersTimersAndOptionsFlow(t *testing.T) {
	t.Parallel()
	baseTime := time.Date(2026, 6, 15, 23, 50, 0, 0, time.UTC)
	in, clk := startEnergyHelperInstance(t, "UTC", baseTime, `
sensor:
  - platform: integration
    name: MaxSub Integral
    source: sensor.const_power
    unit_time: h
    round: 2
    max_sub_interval:
      minutes: 10
  - platform: derivative
    name: MaxSub Deriv
    source: sensor.step_energy
    unit_time: h
    time_window: "00:30:00"
    round: 2
    max_sub_interval:
      minutes: 10
utility_meter:
  hourly_meter:
    source: sensor.step_energy
    name: Hourly Meter
    cycle: hourly
`)
	powerAttrs := pyval.DictOf("unit_of_measurement", "W", "device_class", "power")
	energyAttrs := pyval.DictOf("unit_of_measurement", "kWh", "device_class", "energy", "state_class", "total_increasing")

	if err := in.Hass.States.Set("sensor.const_power", "600", powerAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := in.Hass.States.Set("sensor.step_energy", "10", energyAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}

	// Advance 10 minutes -> integration max_sub_interval fires: 600W * (10/60)h = 100.00 Wh
	// Also utility_meter hourly reset fires at 00:00:00 UTC!
	clk.Advance(5 * time.Minute)
	if err := in.Hass.States.Set("sensor.step_energy", "12", energyAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if st := in.Hass.States.Get("sensor.hourly_meter"); st == nil || st.State != "2" {
		t.Fatalf("hourly_meter before reset = %#v, want 2", st)
	}

	// Cross midnight (another 5m1s) -> hourly_meter resets to 0 with last_period="2",
	// and maxsub_integral fires at 10m -> 100.00 Wh.
	clk.Advance(5*time.Minute + time.Second)
	if st := in.Hass.States.Get("sensor.maxsub_integral"); st == nil || st.State != "100.00" {
		t.Fatalf("maxsub_integral after 10m = %#v, want 100.00", st)
	}
	if st := in.Hass.States.Get("sensor.hourly_meter"); st == nil || st.State != "0" {
		t.Fatalf("hourly_meter after scheduled reset = %#v, want 0", st)
	} else if lp, _ := st.Attributes.GetStr("last_period"); lp != "2" {
		t.Fatalf("hourly_meter last_period = %v, want 2", lp)
	}

	// Advance 30 more minutes -> derivative max_sub_interval decays window back to 0.00
	clk.Advance(30 * time.Minute)
	if st := in.Hass.States.Get("sensor.maxsub_deriv"); st == nil || st.State != "0.00" {
		t.Fatalf("maxsub_deriv after window decay = %#v, want 0.00", st)
	}
}

func TestEnergyHelpersRestoreAndReload(t *testing.T) {
	t.Parallel()
	baseTime := time.Date(2026, 6, 15, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "configuration.yaml")
	initialYAML := `
homeassistant:
  time_zone: UTC
sensor:
  - platform: integration
    name: Restore Integral
    source: sensor.r_power
    unit_prefix: k
    unit_time: h
    round: 3
    method: left
  - platform: derivative
    name: Restore Deriv
    source: sensor.r_energy
    unit_time: h
    round: 2
utility_meter:
  restore_meter:
    source: sensor.r_energy
    name: Restore Meter
    cycle: daily
    tariffs:
      - peak
      - offpeak
`
	if err := os.WriteFile(cfgPath, []byte(initialYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	clk := core.NewManualClock(baseTime)
	in, err := Start(Options{ConfigDir: dir, HTTP: true, HTTPListen: "127.0.0.1:0", Clock: clk, Timers: clk, Offline: true})
	if err != nil {
		t.Fatalf("Start 1: %v", err)
	}

	powerAttrs := pyval.DictOf("unit_of_measurement", "W", "device_class", "power")
	energyAttrs := pyval.DictOf("unit_of_measurement", "kWh", "device_class", "energy", "state_class", "total_increasing")

	if err := in.Hass.States.Set("sensor.r_power", "1000", powerAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := in.Hass.States.Set("sensor.r_energy", "10", energyAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(3600 * time.Second)
	if err := in.Hass.States.Set("sensor.r_power", "2000", powerAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := in.Hass.States.Set("sensor.r_energy", "13", energyAttrs, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}

	// Switch tariff to offpeak and calibrate via uppercase/all targeting.
	if _, err := in.Hass.Services.Call(context.Background(), "select", "select_option",
		pyval.DictOf("entity_id", "select.restore_meter", "option", "offpeak"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Hass.Services.Call(context.Background(), utilitymeter.Domain, utilitymeter.ServiceCalibrate,
		pyval.DictOf("entity_id", "SENSOR.RESTORE_METER_OFFPEAK", "value", "42.5"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	if st := in.Hass.States.Get("sensor.restore_meter_offpeak"); st == nil || st.State != "42.5" {
		t.Fatalf("offpeak after uppercase calibrate = %#v, want 42.5", st)
	}

	// Stop persists .storage/core.restore_state.
	in.Stop(context.Background())

	// Second boot on same config dir must restore integral, derivative, tariff select, and meter totals.
	clk2 := core.NewManualClock(baseTime.Add(3700 * time.Second))
	in2, err := Start(Options{ConfigDir: dir, HTTP: true, HTTPListen: "127.0.0.1:0", Clock: clk2, Timers: clk2, Offline: true})
	if err != nil {
		t.Fatalf("Start 2: %v", err)
	}
	defer in2.Stop(context.Background())

	if st := in2.Hass.States.Get("sensor.restore_integral"); st == nil || st.State != "1.000" {
		t.Fatalf("restored sensor.restore_integral = %#v, want 1.000", st)
	}
	if st := in2.Hass.States.Get("select.restore_meter"); st == nil || st.State != "offpeak" {
		t.Fatalf("restored select.restore_meter = %#v, want offpeak", st)
	}
	if st := in2.Hass.States.Get("sensor.restore_meter_peak"); st == nil || st.State != "3" {
		t.Fatalf("restored sensor.restore_meter_peak = %#v, want 3", st)
	}
	if st := in2.Hass.States.Get("sensor.restore_meter_offpeak"); st == nil || st.State != "42.5" {
		t.Fatalf("restored sensor.restore_meter_offpeak = %#v, want 42.5", st)
	}

	// Calibrate with entity_id: "all" hits all utility_meter sensors.
	if _, err := in2.Hass.Services.Call(context.Background(), utilitymeter.Domain, utilitymeter.ServiceCalibrate,
		pyval.DictOf("entity_id", "all", "value", "7"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	if st := in2.Hass.States.Get("sensor.restore_meter_peak"); st == nil || st.State != "7" {
		t.Fatalf("peak after calibrate all = %#v, want 7", st)
	}
	if st := in2.Hass.States.Get("sensor.restore_meter_offpeak"); st == nil || st.State != "7" {
		t.Fatalf("offpeak after calibrate all = %#v, want 7", st)
	}

	// derivative.reload replaces YAML derivative sensors.
	updatedYAML := `
homeassistant:
  time_zone: UTC
sensor:
  - platform: derivative
    name: Reloaded Deriv
    source: sensor.r_energy
    unit_time: h
    round: 2
`
	if err := os.WriteFile(cfgPath, []byte(updatedYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := in2.Hass.Services.Call(context.Background(), derivative.Domain, derivative.ServiceReload,
		pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("derivative.reload: %v", err)
	}
	if st := in2.Hass.States.Get("sensor.restore_deriv"); st != nil {
		t.Fatalf("expected sensor.restore_deriv to be removed on reload, got %#v", st)
	}
	if st := in2.Hass.States.Get("sensor.reloaded_deriv"); st == nil {
		t.Fatalf("expected sensor.reloaded_deriv after reload")
	}
}
