package bootstrap

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/filter"
	"github.com/gonzalop/hago/internal/components/minmax"
	"github.com/gonzalop/hago/internal/components/threshold"
	"github.com/gonzalop/hago/internal/components/tod"
	"github.com/gonzalop/hago/internal/components/trend"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
)

type sensorHelperSnap struct {
	EntityID   string         `json:"entity_id"`
	State      string         `json:"state"`
	Attributes map[string]any `json:"attributes"`
}

type sensorHelperMultiStep struct {
	AtS   int                          `json:"at_s"`
	Val   string                       `json:"val,omitempty"`
	Attrs map[string]any               `json:"attrs,omitempty"`
	Snaps map[string]*sensorHelperSnap `json:"snaps"`
}

type sensorHelperCase struct {
	Name  string                  `json:"name"`
	Steps []sensorHelperMultiStep `json:"steps"`
}

type sensorHelperTodCase struct {
	Name      string                       `json:"name"`
	StartTime string                       `json:"start_time"`
	Snaps     map[string]*sensorHelperSnap `json:"snaps"`
}

type sensorHelpersGolden struct {
	SchemaVersion int    `json:"schema_version"`
	TZ            string `json:"tz"`
	BaseTime      string `json:"base_time"`
	Location      struct {
		Latitude  float64 `json:"latitude"`
		Longitude float64 `json:"longitude"`
		Elevation int     `json:"elevation"`
	} `json:"location"`
	MinMax    []sensorHelperCase    `json:"min_max"`
	Threshold []sensorHelperCase    `json:"threshold"`
	Trend     []sensorHelperCase    `json:"trend"`
	Filter    []sensorHelperCase    `json:"filter"`
	Tod       []sensorHelperTodCase `json:"tod"`
}

func loadSensorHelpersGolden(t *testing.T) sensorHelpersGolden {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "sensor_helpers", "cases.json"))
	if err != nil {
		t.Fatalf("read sensor_helpers golden: %v", err)
	}
	var g sensorHelpersGolden
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatalf("parse sensor_helpers golden: %v", err)
	}
	return g
}

func startSensorHelperInstance(t *testing.T, dir string, yamlCfg string, baseTime time.Time) (*Instance, *core.ManualClock) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatalf("write configuration.yaml: %v", err)
	}
	clk := core.NewManualClock(baseTime)
	in, err := Start(Options{
		ConfigDir:  dir,
		HTTP:       true,
		HTTPListen: "127.0.0.1:0",
		Offline:    true,
		Clock:      clk,
		Timers:     clk,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { in.Stop(context.Background()) })
	return in, clk
}

func compareSensorHelperSnap(t *testing.T, label string, h *core.Hass, entityID string, want *sensorHelperSnap) {
	t.Helper()
	st := h.States.Get(entityID)
	if want == nil {
		if st != nil {
			t.Fatalf("%s (%s): got state %q, want nil", label, entityID, st.State)
		}
		return
	}
	if st == nil {
		t.Fatalf("%s (%s): got nil state, want %q", label, entityID, want.State)
	}
	if st.State != want.State {
		gf, gerr := strconv.ParseFloat(st.State, 64)
		wf, werr := strconv.ParseFloat(want.State, 64)
		if gerr != nil || werr != nil || math.Abs(gf-wf) > 1e-9 {
			t.Errorf("%s (%s): state got %q, want %q", label, entityID, st.State, want.State)
		}
	}
	gotAttrs := map[string]any{}
	if st.Attributes != nil {
		for _, k := range st.Attributes.Keys() {
			ks, _ := k.(string)
			v, _ := st.Attributes.Get(k)
			gotAttrs[ks] = normalizeAttr(v)
		}
	}
	for k, wv := range want.Attributes {
		gv, ok := gotAttrs[k]
		if !ok {
			t.Errorf("%s (%s): missing attribute %q (want %#v)", label, entityID, k, wv)
			continue
		}
		if !sensorHelperAttrEqual(k, gv, wv) {
			t.Errorf("%s (%s): attr %q got %#v, want %#v", label, entityID, k, gv, wv)
		}
	}
	for k, gv := range gotAttrs {
		if _, ok := want.Attributes[k]; !ok {
			t.Errorf("%s (%s): unexpected attribute %q = %#v", label, entityID, k, gv)
		}
	}
}

func sensorHelperAttrEqual(key string, got, want any) bool {
	if reflect.DeepEqual(got, want) {
		return true
	}
	gf, gok := got.(float64)
	wf, wok := want.(float64)
	if gok && wok {
		if math.Abs(gf-wf) <= 1e-9 {
			return true
		}
		if key == "gradient" && math.Abs(gf-wf) <= 1e-6 {
			return true
		}
	}
	if key == "after" || key == "before" || key == "next_update" {
		gs, gok := got.(string)
		ws, wok := want.(string)
		if gok && wok {
			gt, gerr := time.Parse(time.RFC3339Nano, gs)
			wt, werr := time.Parse(time.RFC3339Nano, ws)
			if gerr == nil && werr == nil {
				diff := gt.Sub(wt)
				if diff < 0 {
					diff = -diff
				}
				if diff <= 2*time.Second {
					return true
				}
			}
		}
	}
	return false
}

func baseHeaderYAML(g sensorHelpersGolden) string {
	return "homeassistant:\n" +
		"  time_zone: " + g.TZ + "\n" +
		"  latitude: " + strconv.FormatFloat(g.Location.Latitude, 'f', -1, 64) + "\n" +
		"  longitude: " + strconv.FormatFloat(g.Location.Longitude, 'f', -1, 64) + "\n" +
		"  elevation: " + strconv.Itoa(g.Location.Elevation) + "\n"
}

func TestSensorHelpersGoldenMinMax(t *testing.T) {
	t.Parallel()
	g := loadSensorHelpersGolden(t)
	baseTime, err := time.Parse(time.RFC3339, g.BaseTime)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("min_max_all_types", func(t *testing.T) {
		yamlCfg := baseHeaderYAML(g) + `
sensor:
  - platform: min_max
    name: Temp min
    type: min
    round_digits: 2
    entity_ids: [sensor.t1, sensor.t2, sensor.t3]
  - platform: min_max
    name: Temp max
    type: max
    round_digits: 2
    entity_ids: [sensor.t1, sensor.t2, sensor.t3]
  - platform: min_max
    name: Temp mean
    type: mean
    round_digits: 2
    entity_ids: [sensor.t1, sensor.t2, sensor.t3]
  - platform: min_max
    name: Temp median
    type: median
    round_digits: 2
    entity_ids: [sensor.t1, sensor.t2, sensor.t3]
  - platform: min_max
    name: Temp last
    type: last
    round_digits: 2
    entity_ids: [sensor.t1, sensor.t2, sensor.t3]
  - platform: min_max
    name: Temp range
    type: range
    round_digits: 2
    entity_ids: [sensor.t1, sensor.t2, sensor.t3]
  - platform: min_max
    name: Temp sum
    type: sum
    round_digits: 2
    entity_ids: [sensor.t1, sensor.t2, sensor.t3]
`
		in, clk := startSensorHelperInstance(t, t.TempDir(), yamlCfg, baseTime)
		attrs := pyval.DictOf("unit_of_measurement", "°C", "device_class", "temperature")
		in.Hass.States.Set("sensor.t1", "10.0", attrs, core.SetOptions{})
		in.Hass.States.Set("sensor.t2", "20.0", attrs, core.SetOptions{})
		in.Hass.States.Set("sensor.t3", "25.5", attrs, core.SetOptions{})

		if _, err := in.Hass.Services.Call(context.Background(), minmax.Domain, "reload", pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
			t.Fatalf("min_max.reload: %v", err)
		}
		c := g.MinMax[0]
		for eid, want := range c.Steps[0].Snaps {
			compareSensorHelperSnap(t, "step0", in.Hass, eid, want)
		}

		clk.Advance(60 * time.Second)
		in.Hass.States.Set("sensor.t2", "unavailable", attrs, core.SetOptions{})
		for eid, want := range c.Steps[1].Snaps {
			compareSensorHelperSnap(t, "step1", in.Hass, eid, want)
		}

		clk.Advance(60 * time.Second)
		in.Hass.States.Set("sensor.t2", "15.25", attrs, core.SetOptions{})
		for eid, want := range c.Steps[2].Snaps {
			compareSensorHelperSnap(t, "step2", in.Hass, eid, want)
		}
	})

	t.Run("min_max_unit_mismatch", func(t *testing.T) {
		yamlCfg := baseHeaderYAML(g) + `
sensor:
  - platform: min_max
    name: Bad Units
    type: mean
    entity_ids: [sensor.u1, sensor.u2]
`
		in, _ := startSensorHelperInstance(t, t.TempDir(), yamlCfg, baseTime)
		in.Hass.States.Set("sensor.u1", "10", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
		in.Hass.States.Set("sensor.u2", "50", pyval.DictOf("unit_of_measurement", "°F"), core.SetOptions{})
		for eid, want := range g.MinMax[1].Steps[0].Snaps {
			compareSensorHelperSnap(t, "mismatch", in.Hass, eid, want)
		}
	})
}

func TestSensorHelpersGoldenThreshold(t *testing.T) {
	t.Parallel()
	g := loadSensorHelpersGolden(t)
	baseTime, err := time.Parse(time.RFC3339, g.BaseTime)
	if err != nil {
		t.Fatal(err)
	}

	yamlCfg := baseHeaderYAML(g) + `
binary_sensor:
  - platform: threshold
    name: High Temp
    entity_id: sensor.temp
    upper: 20.0
    hysteresis: 1.5
  - platform: threshold
    name: Low Temp
    entity_id: sensor.temp
    lower: 10.0
    hysteresis: 2.0
  - platform: threshold
    name: Comfort Range
    entity_id: sensor.temp
    lower: 10.0
    upper: 20.0
    hysteresis: 1.0
`
	in, clk := startSensorHelperInstance(t, t.TempDir(), yamlCfg, baseTime)
	c := g.Threshold[0]
	var prevS int
	for i, step := range c.Steps {
		if step.AtS > prevS {
			clk.Advance(time.Duration(step.AtS-prevS) * time.Second)
			prevS = step.AtS
		}
		in.Hass.States.Set("sensor.temp", step.Val, nil, core.SetOptions{})
		for eid, want := range step.Snaps {
			compareSensorHelperSnap(t, "step"+strconv.Itoa(i), in.Hass, eid, want)
		}
	}
}

func TestSensorHelpersGoldenTrend(t *testing.T) {
	t.Parallel()
	g := loadSensorHelpersGolden(t)
	baseTime, err := time.Parse(time.RFC3339, g.BaseTime)
	if err != nil {
		t.Fatal(err)
	}

	yamlCfg := baseHeaderYAML(g) + `
binary_sensor:
  - platform: trend
    sensors:
      temp_rising:
        entity_id: sensor.t
        friendly_name: Temp Rising
        max_samples: 4
        min_samples: 2
        min_gradient: 0.05
        sample_duration: 120
      temp_falling:
        entity_id: sensor.t
        friendly_name: Temp Falling
        max_samples: 3
        min_samples: 2
        min_gradient: -0.05
      temp_not_rising:
        entity_id: sensor.t
        friendly_name: Temp Not Rising
        max_samples: 3
        min_samples: 2
        min_gradient: 0.05
        invert: true
      attr_rising:
        entity_id: sensor.t
        attribute: level
        friendly_name: Attr Rising
        max_samples: 3
        min_samples: 2
        min_gradient: 0.1
`
	in, clk := startSensorHelperInstance(t, t.TempDir(), yamlCfg, baseTime)
	c := g.Trend[0]

	for eid, want := range c.Steps[0].Snaps {
		compareSensorHelperSnap(t, "step0", in.Hass, eid, want)
	}

	prevS := 0
	for i := 1; i < len(c.Steps); i++ {
		step := c.Steps[i]
		if step.AtS > prevS {
			clk.Advance(time.Duration(step.AtS-prevS) * time.Second)
			prevS = step.AtS
		}
		attrs := pyval.NewDict()
		for k, v := range step.Attrs {
			attrs.Set(k, v)
		}
		in.Hass.States.Set("sensor.t", step.Val, attrs, core.SetOptions{})
		for eid, want := range step.Snaps {
			compareSensorHelperSnap(t, "step"+strconv.Itoa(i), in.Hass, eid, want)
		}
	}
}

func TestSensorHelpersGoldenFilter(t *testing.T) {
	t.Parallel()
	g := loadSensorHelpersGolden(t)
	baseTime, err := time.Parse(time.RFC3339, g.BaseTime)
	if err != nil {
		t.Fatal(err)
	}

	yamlCfg := baseHeaderYAML(g) + `
sensor:
  - platform: filter
    name: Chained Filter
    entity_id: sensor.raw
    filters:
      - filter: outlier
        window_size: 4
        radius: 2.0
      - filter: lowpass
        time_constant: 2
        precision: 2
      - filter: range
        lower_bound: 0.0
        upper_bound: 25.0
  - platform: filter
    name: Time SMA Filter
    entity_id: sensor.raw
    filters:
      - filter: time_simple_moving_average
        window_size: "00:01:00"
        precision: 2
  - platform: filter
    name: Throttle Filter
    entity_id: sensor.raw
    filters:
      - filter: throttle
        window_size: 3
  - platform: filter
    name: Time Throttle Filter
    entity_id: sensor.raw
    filters:
      - filter: time_throttle
        window_size: "00:00:30"
`
	in, clk := startSensorHelperInstance(t, t.TempDir(), yamlCfg, baseTime)
	c := g.Filter[0]

	for eid, want := range c.Steps[0].Snaps {
		compareSensorHelperSnap(t, "step0", in.Hass, eid, want)
	}

	prevS := 0
	for i := 1; i < len(c.Steps); i++ {
		step := c.Steps[i]
		if step.AtS > prevS {
			clk.Advance(time.Duration(step.AtS-prevS) * time.Second)
			prevS = step.AtS
		}
		attrs := pyval.NewDict()
		for k, v := range step.Attrs {
			attrs.Set(k, v)
		}
		in.Hass.States.Set("sensor.raw", step.Val, attrs, core.SetOptions{})
		for eid, want := range step.Snaps {
			compareSensorHelperSnap(t, "step"+strconv.Itoa(i), in.Hass, eid, want)
		}
	}
}

func TestSensorHelpersGoldenTod(t *testing.T) {
	t.Parallel()
	g := loadSensorHelpersGolden(t)

	yamlCfg := baseHeaderYAML(g) + `
binary_sensor:
  - platform: tod
    name: Work Hours
    after: "08:00"
    before: "17:00"
  - platform: tod
    name: Night Wrap
    after: "22:00"
    before: "06:00"
  - platform: tod
    name: Daylight Offset
    after: sunrise
    after_offset: "00:30:00"
    before: sunset
    before_offset: "-00:15:00"
`
	for _, tc := range g.Tod {
		t.Run(tc.Name, func(t *testing.T) {
			startDT, err := time.Parse(time.RFC3339, tc.StartTime)
			if err != nil {
				t.Fatal(err)
			}
			in, _ := startSensorHelperInstance(t, t.TempDir(), yamlCfg, startDT)
			for eid, want := range tc.Snaps {
				compareSensorHelperSnap(t, tc.Name, in.Hass, eid, want)
			}
		})
	}

	t.Run("tod_scheduled_transitions", func(t *testing.T) {
		startDT := time.Date(2026, 6, 15, 14, 59, 0, 0, time.UTC) // 07:59 PDT
		in, clk := startSensorHelperInstance(t, t.TempDir(), yamlCfg, startDT)
		if got := in.Hass.States.Get("binary_sensor.work_hours").State; got != "off" {
			t.Fatalf("at 07:59 PDT: got %q, want off", got)
		}
		clk.Advance(time.Minute) // 08:00 PDT
		if got := in.Hass.States.Get("binary_sensor.work_hours").State; got != "on" {
			t.Fatalf("at 08:00 PDT: got %q, want on", got)
		}
		clk.Advance(9 * time.Hour) // 17:00 PDT
		if got := in.Hass.States.Get("binary_sensor.work_hours").State; got != "off" {
			t.Fatalf("at 17:00 PDT: got %q, want off", got)
		}
	})
}

func TestSensorHelpersConfigFlows(t *testing.T) {
	t.Parallel()
	baseTime := time.Date(2026, 6, 15, 19, 0, 0, 0, time.UTC) // 12:00 PDT
	yamlCfg := "homeassistant:\n  time_zone: America/Los_Angeles\n"
	in, clk := startSensorHelperInstance(t, t.TempDir(), yamlCfg, baseTime)
	in.Hass.States.Set("sensor.s1", "10", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	in.Hass.States.Set("sensor.s2", "30", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})

	// 1. min_max config flow
	res, err := in.ConfigEntries.Flows().Init(minmax.Domain, pyval.DictOf("source", "user"), nil)
	if err != nil || res.Type != flow.Form {
		t.Fatalf("min_max init: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "Avg Temp",
		"entity_ids", pyval.StrList([]string{"sensor.s1", "sensor.s2"}),
		"type", "mean",
		"round_digits", int64(1),
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("min_max configure: res=%+v err=%v", res, err)
	}
	if st := in.Hass.States.Get("sensor.avg_temp"); st == nil || st.State != "20.0" {
		t.Fatalf("min_max entity state: %+v", st)
	}

	// 2. threshold config flow (error on missing lower/upper, then success)
	res, err = in.ConfigEntries.Flows().Init(threshold.Domain, pyval.DictOf("source", "user"), nil)
	if err != nil || res.Type != flow.Form {
		t.Fatalf("threshold init: res=%+v err=%v", res, err)
	}
	resErr, err := in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "Hot",
		"entity_id", "sensor.s2",
		"hysteresis", 0.0,
	))
	if err != nil || resErr.Type != flow.Form || resErr.Errors.Str("base") != "need_lower_upper" {
		t.Fatalf("threshold missing bounds: res=%+v err=%v", resErr, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "Hot",
		"entity_id", "sensor.s2",
		"upper", 25.0,
		"hysteresis", 0.0,
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("threshold configure: res=%+v err=%v", res, err)
	}
	if st := in.Hass.States.Get("binary_sensor.hot"); st == nil || st.State != "on" {
		t.Fatalf("threshold entity state: %+v", st)
	}

	// 3. trend config flow (2 steps: user -> settings)
	res, err = in.ConfigEntries.Flows().Init(trend.Domain, pyval.DictOf("source", "user"), nil)
	if err != nil || res.Type != flow.Form || res.StepID != "user" {
		t.Fatalf("trend init: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "Rising",
		"entity_id", "sensor.s1",
	))
	if err != nil || res.Type != flow.Form || res.StepID != "settings" {
		t.Fatalf("trend step 1: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf("invert", false))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("trend step 2: res=%+v err=%v", res, err)
	}
	clk.Advance(10 * time.Second)
	in.Hass.States.Set("sensor.s1", "12", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	clk.Advance(10 * time.Second)
	in.Hass.States.Set("sensor.s1", "15", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	if st := in.Hass.States.Get("binary_sensor.rising"); st == nil || st.State != "on" {
		t.Fatalf("trend entity state: %+v", st)
	}

	// 4. filter config flow (2 steps: user -> range)
	res, err = in.ConfigEntries.Flows().Init(filter.Domain, pyval.DictOf("source", "user"), nil)
	if err != nil || res.Type != flow.Form {
		t.Fatalf("filter init: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "Clamped",
		"entity_id", "sensor.s2",
		"filter", "range",
	))
	if err != nil || res.Type != flow.Form || res.StepID != "range" {
		t.Fatalf("filter step 1: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"lower_bound", 0.0,
		"upper_bound", 20.0,
		"precision", int64(1),
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("filter step 2: res=%+v err=%v", res, err)
	}
	if st := in.Hass.States.Get("sensor.clamped"); st == nil || st.State != "20.0" {
		t.Fatalf("filter entity state: %+v", st)
	}

	// 5. tod config flow
	res, err = in.ConfigEntries.Flows().Init(tod.Domain, pyval.DictOf("source", "user"), nil)
	if err != nil || res.Type != flow.Form {
		t.Fatalf("tod init: res=%+v err=%v", res, err)
	}
	res, err = in.ConfigEntries.Flows().Configure(res.FlowID, pyval.DictOf(
		"name", "Lunchtime",
		"after_time", "11:00:00",
		"before_time", "13:00:00",
	))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("tod configure: res=%+v err=%v", res, err)
	}
	if st := in.Hass.States.Get("binary_sensor.lunchtime"); st == nil || st.State != "on" {
		t.Fatalf("tod entity state: %+v", st)
	}

	// 6. Options flows: threshold (error on empty bounds, then raise upper to 35 -> off)
	threshEntries := in.ConfigEntries.Entries(threshold.Domain, false, false)
	if len(threshEntries) != 1 {
		t.Fatalf("expected 1 threshold entry, got %d", len(threshEntries))
	}
	optRes, err := in.ConfigEntries.OptionsFlows().Init(threshEntries[0].EntryID, pyval.DictOf("source", "user"), nil)
	if err != nil || optRes.Type != flow.Form || optRes.StepID != "init" {
		t.Fatalf("threshold options init: res=%+v err=%v", optRes, err)
	}
	optErr, err := in.ConfigEntries.OptionsFlows().Configure(optRes.FlowID, pyval.DictOf(
		"entity_id", "sensor.s2",
		"hysteresis", 0.0,
	))
	if err != nil || optErr.Type != flow.Form || optErr.Errors.Str("base") != "need_lower_upper" {
		t.Fatalf("threshold options missing bounds: res=%+v err=%v", optErr, err)
	}
	optRes, err = in.ConfigEntries.OptionsFlows().Configure(optRes.FlowID, pyval.DictOf(
		"entity_id", "sensor.s2",
		"upper", 35.0,
		"hysteresis", 0.0,
	))
	if err != nil || optRes.Type != flow.CreateEntry {
		t.Fatalf("threshold options configure: res=%+v err=%v", optRes, err)
	}
	in.ConfigEntries.Wait()
	if st := in.Hass.States.Get("binary_sensor.hot"); st == nil || st.State != "off" {
		t.Fatalf("threshold after options reload: got %+v, want off", st)
	}

	// 7. Options flow: filter (init with nil schema -> dynamic "range" step -> reload with upper_bound 25)
	filterEntries := in.ConfigEntries.Entries(filter.Domain, false, false)
	if len(filterEntries) != 1 {
		t.Fatalf("expected 1 filter entry, got %d", len(filterEntries))
	}
	optRes, err = in.ConfigEntries.OptionsFlows().Init(filterEntries[0].EntryID, pyval.DictOf("source", "user"), nil)
	if err != nil || optRes.Type != flow.Form || optRes.StepID != "range" {
		t.Fatalf("filter options init: res=%+v err=%v", optRes, err)
	}
	optRes, err = in.ConfigEntries.OptionsFlows().Configure(optRes.FlowID, pyval.DictOf(
		"lower_bound", 0.0,
		"upper_bound", 25.0,
		"precision", int64(1),
	))
	if err != nil || optRes.Type != flow.CreateEntry {
		t.Fatalf("filter options configure: res=%+v err=%v", optRes, err)
	}
	in.ConfigEntries.Wait()
	if st := in.Hass.States.Get("sensor.clamped"); st == nil || st.State != "25.0" {
		t.Fatalf("filter after options reload: got %+v, want 25.0", st)
	}

	// 8. Validate lowpass rejects time_constant: 0
	badLowpass := pyval.DictOf(
		"platform", "filter",
		"entity_id", "sensor.s1",
		"filters", pyval.NewList(pyval.DictOf("filter", "lowpass", "time_constant", int64(0))),
	)
	if _, err := filter.ValidatePlatform(badLowpass); err == nil {
		t.Fatalf("expected error for lowpass time_constant=0, got nil")
	}
}

func TestSensorHelpersRestoreAndReload(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	baseTime := time.Date(2026, 6, 15, 15, 0, 0, 0, time.UTC)
	yamlCfg := `
homeassistant:
  time_zone: America/Los_Angeles
binary_sensor:
  - platform: trend
    sensors:
      rising_check:
        entity_id: sensor.src
        friendly_name: Rising Check
sensor:
  - platform: filter
    name: Filter Check
    entity_id: sensor.src
    filters:
      - filter: range
        upper_bound: 50
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	clk1 := core.NewManualClock(baseTime)
	in1, err := Start(Options{
		ConfigDir:  dir,
		HTTP:       true,
		HTTPListen: "127.0.0.1:0",
		Offline:    true,
		Clock:      clk1,
		Timers:     clk1,
	})
	if err != nil {
		t.Fatal(err)
	}
	in1.Hass.States.Set("sensor.src", "10", nil, core.SetOptions{})
	clk1.Advance(10 * time.Second)
	in1.Hass.States.Set("sensor.src", "20", nil, core.SetOptions{})
	if got := in1.Hass.States.Get("binary_sensor.rising_check").State; got != "on" {
		t.Fatalf("before restart: got %q, want on", got)
	}
	if got := in1.Hass.States.Get("sensor.filter_check").State; got != "20.0" {
		t.Fatalf("filter before reload: got %q, want 20.0", got)
	}

	if _, err := in1.Hass.Services.Call(context.Background(), trend.Domain, "reload", pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("trend.reload: %v", err)
	}
	if _, err := in1.Hass.Services.Call(context.Background(), filter.Domain, "reload", pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("filter.reload: %v", err)
	}
	in1.Hass.States.Set("sensor.src", "30", nil, core.SetOptions{})
	clk1.Advance(10 * time.Second)
	in1.Hass.States.Set("sensor.src", "40", nil, core.SetOptions{})
	in1.Stop(context.Background())

	clk2 := core.NewManualClock(baseTime.Add(time.Minute))
	in2, err := Start(Options{
		ConfigDir:  dir,
		HTTP:       true,
		HTTPListen: "127.0.0.1:0",
		Offline:    true,
		Clock:      clk2,
		Timers:     clk2,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer in2.Stop(context.Background())
	if st := in2.Hass.States.Get("binary_sensor.rising_check"); st == nil || st.State != "on" {
		t.Fatalf("after restart: got %+v, want state on", st)
	}
}
