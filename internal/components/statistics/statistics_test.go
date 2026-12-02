package statistics_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/statistics"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

func newTestEnv(t *testing.T, dir string) (*core.Hass, *entity.Manager) {
	t.Helper()
	h := core.New(core.Options{ConfigDir: dir})
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	return h, m
}

func validateStat(t *testing.T, d *pyval.Dict) *pyval.Dict {
	t.Helper()
	base, err := schema.PlatformSchemaBase.Validate(d)
	if err != nil {
		t.Fatalf("PlatformSchemaBase: %v", err)
	}
	pv, err := statistics.ValidatePlatform(base.(*pyval.Dict))
	if err != nil {
		t.Fatalf("ValidatePlatform: %v", err)
	}
	return pv
}

func TestStatisticsNumericCharacteristics(t *testing.T) {
	dir := t.TempDir()
	h, m := newTestEnv(t, dir)
	si := statistics.Setup(statistics.Options{Entities: m})
	defer si.Stop()

	specs := []struct {
		name string
		ch   string
		want string
		unit string
		dc   string
	}{
		{"Stat Mean", statistics.StatMean, "20.0", "°C", "temperature"},
		{"Stat Median", statistics.StatMedian, "20.0", "°C", "temperature"},
		{"Stat Min", statistics.StatValueMin, "10.0", "°C", "temperature"},
		{"Stat Max", statistics.StatValueMax, "30.0", "°C", "temperature"},
		{"Stat Sum", statistics.StatSum, "60.0", "°C", "temperature"},
		{"Stat Count", statistics.StatCount, "3", "", ""},
		{"Stat Change", statistics.StatChange, "20.0", "°C", "temperature"},
		{"Stat Stdev", statistics.StatStandardDeviation, "10.0", "°C", "temperature"},
		{"Stat Variance", statistics.StatVariance, "100.0", "°C²", ""},
		{"Stat DistAbs", statistics.StatDistanceAbsolute, "20.0", "°C", "temperature"},
		{"Stat SumDiff", statistics.StatSumDifferences, "20.0", "°C", "temperature"},
		{"Stat Noisiness", statistics.StatNoisiness, "10.0", "°C", "temperature"},
		{"Stat P50", statistics.StatPercentile, "20.0", "°C", "temperature"},
	}

	for _, sp := range specs {
		pv := validateStat(t, pyval.DictOf(
			"platform", "statistics",
			"name", sp.name,
			"entity_id", "sensor.src_temp",
			"state_characteristic", sp.ch,
			"sampling_size", int64(10),
			"precision", int64(1),
		))
		if err := si.AddPlatform(context.Background(), pv); err != nil {
			t.Fatalf("AddPlatform %s: %v", sp.name, err)
		}
	}

	attrs := pyval.DictOf("unit_of_measurement", "°C", "device_class", "temperature")
	for _, val := range []string{"10", "20", "30"} {
		if err := h.States.Set("sensor.src_temp", val, attrs, core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	for _, sp := range specs {
		id := "sensor." + sp.name
		// slugified entity_id:
		st := h.States.Get(entityIDFor(sp.name))
		if st == nil {
			t.Fatalf("%s (%s) missing", sp.name, id)
		}
		if st.State != sp.want {
			t.Errorf("%s state = %q, want %q", sp.name, st.State, sp.want)
		}
		if sp.unit != "" {
			if u, _ := st.Attributes.GetStr("unit_of_measurement"); u != sp.unit {
				t.Errorf("%s unit = %#v, want %q", sp.name, u, sp.unit)
			}
		}
		if sp.dc != "" {
			if dc, _ := st.Attributes.GetStr("device_class"); dc != sp.dc {
				t.Errorf("%s device_class = %#v, want %q", sp.name, dc, sp.dc)
			}
		}
		if valid, _ := st.Attributes.GetStr("source_value_valid"); valid != true {
			t.Errorf("%s source_value_valid = %#v, want true", sp.name, valid)
		}
		if ratio, _ := st.Attributes.GetStr("buffer_usage_ratio"); ratio != 0.3 {
			t.Errorf("%s buffer_usage_ratio = %#v, want 0.3", sp.name, ratio)
		}
	}
}

func entityIDFor(name string) string {
	out := make([]byte, 0, len(name))
	for i := range len(name) {
		c := name[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c == ' ' {
			c = '_'
		}
		out = append(out, c)
	}
	return "sensor." + string(out)
}

func TestStatisticsBinarySensorAndMaxAge(t *testing.T) {
	dir := t.TempDir()
	h, m := newTestEnv(t, dir)
	si := statistics.Setup(statistics.Options{Entities: m})
	defer si.Stop()

	pvOn := validateStat(t, pyval.DictOf(
		"platform", "statistics",
		"name", "Motion On Count",
		"entity_id", "binary_sensor.motion",
		"state_characteristic", statistics.StatCountBinaryOn,
		"sampling_size", int64(5),
	))
	pvMean := validateStat(t, pyval.DictOf(
		"platform", "statistics",
		"name", "Motion Mean",
		"entity_id", "binary_sensor.motion",
		"state_characteristic", statistics.StatMean,
		"sampling_size", int64(5),
		"precision", int64(0),
	))
	if err := si.AddPlatform(context.Background(), pvOn); err != nil {
		t.Fatal(err)
	}
	if err := si.AddPlatform(context.Background(), pvMean); err != nil {
		t.Fatal(err)
	}

	for _, st := range []string{"on", "off", "on", "on"} {
		_ = h.States.Set("binary_sensor.motion", st, nil, core.SetOptions{ForceUpdate: true})
	}
	if st := h.States.Get("sensor.motion_on_count"); st == nil || st.State != "3" {
		t.Fatalf("motion_on_count = %#v, want 3", st)
	}
	if st := h.States.Get("sensor.motion_mean"); st == nil || st.State != "75" {
		t.Fatalf("motion_mean = %#v, want 75", st)
	} else if u, _ := st.Attributes.GetStr("unit_of_measurement"); u != "%" {
		t.Fatalf("motion_mean unit = %#v, want %%", u)
	}

	// Test max_age expiration and keep_last_sample.
	now := time.Now().UTC()
	clock := now
	si2 := statistics.Setup(statistics.Options{
		Entities: m,
		Now:      func() time.Time { return clock },
	})
	defer si2.Stop()

	pvKeep := validateStat(t, pyval.DictOf(
		"platform", "statistics",
		"name", "Keep Last",
		"entity_id", "sensor.age_src",
		"state_characteristic", statistics.StatMean,
		"max_age", pyval.DictOf("seconds", int64(10)),
		"keep_last_sample", true,
	))
	if err := si2.AddPlatform(context.Background(), pvKeep); err != nil {
		t.Fatal(err)
	}
	_ = h.States.Set("sensor.age_src", "10", nil, core.SetOptions{})
	_ = h.States.Set("sensor.age_src", "30", nil, core.SetOptions{})
	if st := h.States.Get("sensor.keep_last"); st == nil || st.State != "20.0" {
		t.Fatalf("keep_last before expire = %#v, want 20.0", st)
	}
	// Advance clock past max_age and trigger Update; last sample (30) must be preserved.
	clock = now.Add(30 * time.Second)
	ent := m.Entity("sensor.keep_last")
	if u, ok := ent.(interface{ Update(context.Context) error }); ok {
		_ = u.Update(context.Background())
	}
	if st := h.States.Get("sensor.keep_last"); st == nil || st.State != "30.0" {
		t.Fatalf("keep_last after expire = %#v, want 30.0", st)
	}
}

func TestStatisticsReloadAndValidation(t *testing.T) {
	dir := t.TempDir()
	yaml1 := `
sensor:
  - platform: statistics
    name: "First Stat"
    entity_id: sensor.src
    state_characteristic: mean
    sampling_size: 5
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yaml1), 0o600); err != nil {
		t.Fatal(err)
	}
	h, m := newTestEnv(t, dir)
	si := statistics.Setup(statistics.Options{
		Entities: m,
		Load:     func() (*config.Config, error) { return config.LoadFile(dir, nil) },
	})
	defer si.Stop()

	pv := validateStat(t, pyval.DictOf(
		"platform", "statistics",
		"name", "First Stat",
		"entity_id", "sensor.src",
		"state_characteristic", "mean",
		"sampling_size", int64(5),
	))
	if err := si.AddPlatform(context.Background(), pv); err != nil {
		t.Fatal(err)
	}
	if h.States.Get("sensor.first_stat") == nil {
		t.Fatal("sensor.first_stat missing")
	}

	yaml2 := `
sensor:
  - platform: statistics
    name: "Second Stat"
    entity_id: sensor.src
    state_characteristic: value_max
    sampling_size: 5
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yaml2), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := h.Services.Call(context.Background(), statistics.Domain, statistics.ServiceReload, pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("statistics.reload: %v", err)
	}
	if h.States.Get("sensor.first_stat") != nil {
		t.Fatal("sensor.first_stat should be removed after reload")
	}
	if h.States.Get("sensor.second_stat") == nil {
		t.Fatal("sensor.second_stat missing after reload")
	}

	// Validation error cases.
	badCases := []*pyval.Dict{
		// Neither sampling_size nor max_age
		pyval.DictOf("platform", "statistics", "entity_id", "sensor.x", "state_characteristic", "mean"),
		// keep_last_sample without max_age
		pyval.DictOf("platform", "statistics", "entity_id", "sensor.x", "state_characteristic", "mean", "sampling_size", int64(5), "keep_last_sample", true),
		// Numeric-only characteristic on binary_sensor
		pyval.DictOf("platform", "statistics", "entity_id", "binary_sensor.x", "state_characteristic", "value_max", "sampling_size", int64(5)),
		// Binary-only characteristic on numeric sensor
		pyval.DictOf("platform", "statistics", "entity_id", "sensor.x", "state_characteristic", "count_on", "sampling_size", int64(5)),
		// Zero max_age
		pyval.DictOf("platform", "statistics", "entity_id", "sensor.x", "state_characteristic", "mean", "max_age", pyval.DictOf("seconds", int64(0))),
	}
	for i, bc := range badCases {
		if _, err := statistics.ValidatePlatform(bc); err == nil {
			t.Errorf("badCase[%d] unexpectedly passed validation", i)
		}
	}
}

func TestStatisticsEdgeInputsAndEviction(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	clk := core.NewManualClock(now)
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	si := statistics.Setup(statistics.Options{Entities: m})
	defer si.Stop()

	pv := validateStat(t, pyval.DictOf(
		"platform", "statistics",
		"name", "Evict Mean",
		"entity_id", "sensor.raw",
		"state_characteristic", statistics.StatMean,
		"sampling_size", int64(2),
	))
	if err := si.AddPlatform(context.Background(), pv); err != nil {
		t.Fatal(err)
	}

	// Non-numeric, unavailable, and unknown states must be ignored.
	for _, bad := range []string{"unavailable", "unknown", "not-a-number"} {
		h.States.Set("sensor.raw", bad, nil, core.SetOptions{})
		h.BlockTillDone()
	}
	if st := h.States.Get("sensor.evict_mean"); st == nil || st.State != "unknown" {
		t.Fatalf("after invalid inputs: got %#v, want unknown", st)
	}

	// Add 3 values with sampling_size=2; oldest (10) must be evicted, leaving [20, 30] -> mean 25.
	for _, v := range []string{"10", "20", "30"} {
		clk.Advance(time.Second)
		h.States.Set("sensor.raw", v, nil, core.SetOptions{})
		h.BlockTillDone()
	}
	if st := h.States.Get("sensor.evict_mean"); st == nil || st.State != "25.0" {
		t.Fatalf("after eviction: got %#v, want 25.0", st)
	}

	// EventStateReported (setting same value) must record another sample: [30, 30] -> mean 30.
	clk.Advance(time.Second)
	h.States.Set("sensor.raw", "30", nil, core.SetOptions{})
	h.BlockTillDone()
	if st := h.States.Get("sensor.evict_mean"); st == nil || st.State != "30.0" {
		t.Fatalf("after EventStateReported: got %#v, want 30.0", st)
	}
}

func TestStatisticsCharacteristicsCoverage(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	clk := core.NewManualClock(base)
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	si := statistics.Setup(statistics.Options{Entities: m})
	defer si.Stop()

	chars := []string{
		statistics.StatAverageLinear,
		statistics.StatAverageStep,
		statistics.StatMeanCircular,
		statistics.StatSumDifferencesNonnegative,
		statistics.StatDatetimeOldest,
		statistics.StatDatetimeNewest,
		statistics.StatDatetimeValueMin,
		statistics.StatDatetimeValueMax,
		statistics.StatChangeSecond,
		statistics.StatDistance95P,
		statistics.StatDistance99P,
	}
	for _, ch := range chars {
		pv := validateStat(t, pyval.DictOf(
			"platform", "statistics",
			"name", "S "+ch,
			"entity_id", "sensor.src",
			"state_characteristic", ch,
			"sampling_size", int64(10),
		))
		if err := si.AddPlatform(context.Background(), pv); err != nil {
			t.Fatalf("AddPlatform(%s): %v", ch, err)
		}
	}

	// Single sample: span == 0 edge case for time-weighted/rate characteristics.
	h.States.Set("sensor.src", "10", nil, core.SetOptions{})
	h.BlockTillDone()
	if st := h.States.Get("sensor.s_change_second"); st == nil || st.State != "unknown" {
		t.Fatalf("change_second with 1 sample = %#v, want unknown", st)
	}

	// Sequence with a counter reset (30 -> 5 -> 25): nonnegative diffs = (30-10) + 5 + (25-5) = 45.
	samples := []struct {
		dt  time.Duration
		val string
	}{
		{10 * time.Second, "30"},
		{10 * time.Second, "5"},
		{10 * time.Second, "25"},
	}
	for _, s := range samples {
		clk.Advance(s.dt)
		h.States.Set("sensor.src", s.val, nil, core.SetOptions{})
		h.BlockTillDone()
	}

	wantExact := map[string]string{
		"sensor.s_average_linear":              "17.5",
		"sensor.s_average_step":                "15.0",
		"sensor.s_sum_differences_nonnegative": "45.0",
		"sensor.s_change_second":               "0.5",
		"sensor.s_datetime_oldest":             "2026-06-15T12:00:00+00:00",
		"sensor.s_datetime_newest":             "2026-06-15T12:00:30+00:00",
		"sensor.s_datetime_value_min":          "2026-06-15T12:00:20+00:00",
		"sensor.s_datetime_value_max":          "2026-06-15T12:00:10+00:00",
	}
	for eid, want := range wantExact {
		st := h.States.Get(eid)
		if st == nil || st.State != want {
			t.Errorf("%s = %#v, want %q", eid, st, want)
		}
	}
	for _, eid := range []string{
		"sensor.s_mean_circular",
		"sensor.s_distance_95_percent_of_values",
		"sensor.s_distance_99_percent_of_values",
	} {
		st := h.States.Get(eid)
		if st == nil || st.State == "unknown" || st.State == "" {
			t.Errorf("%s = %#v, want computed numeric value", eid, st)
		}
	}
}

func TestConcurrentWriteStateAndReload(t *testing.T) {
	dir := t.TempDir()
	h, m := newTestEnv(t, dir)
	cfgYAML := `sensor:
  - platform: statistics
    name: Concurrent Mean
    entity_id: sensor.src
    state_characteristic: mean
    sampling_size: 10
`
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	si := statistics.Setup(statistics.Options{
		Entities: m,
		Load:     func() (*config.Config, error) { return config.Load(dir, nil) },
	})
	defer si.Stop()

	// Concurrent Reload calls must not race on in.platform / in.Components.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 5 {
				si.Reload(context.Background())
			}
		})
	}
	// Concurrent state updates + entity.WriteState must not AB-BA deadlock.
	wg.Go(func() {
		for i := range 20 {
			h.States.Set("sensor.src", strconv.Itoa(i), nil, core.SetOptions{})
		}
	})
	wg.Wait()
	h.BlockTillDone()
}
