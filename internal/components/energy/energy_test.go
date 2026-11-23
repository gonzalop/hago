package energy

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

func setupTest(t *testing.T, dir string) (*core.Hass, *Energy) {
	t.Helper()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h, reg, entity.Options{Log: h.Log})
	if err := m.LoadRestoreState(false); err != nil {
		t.Fatal(err)
	}
	sensor.Setup(m)
	h.Start()
	e, err := Setup(Options{Hass: h, Entities: m, Registry: reg.Entities, Currency: func() string { return "USD" }})
	if err != nil {
		t.Fatal(err)
	}
	return h, e
}

func set(t *testing.T, h *core.Hass, id, state string, attrs ...any) {
	t.Helper()
	if err := h.States.Set(id, state, pyval.DictOf(attrs...), core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	h.BlockTillDone()
}

// TestSensorNames checks the cost and power sensors' names (the golden's
// HA has no built translations) and the cost of a reading.
func TestSensorNames(t *testing.T) {
	h, e := setupTest(t, t.TempDir())
	set(t, h, "sensor.grid_in", "10", "unit_of_measurement", "kWh", "state_class", "total_increasing",
		"device_class", "energy", "friendly_name", "Grid in")
	set(t, h, "sensor.price", "0.5", "unit_of_measurement", "USD/kWh")
	set(t, h, "sensor.grid_power", "2", "unit_of_measurement", "kW")
	grid := pyval.DictOf("type", "grid", "stat_energy_from", "sensor.grid_in", "stat_energy_to", "sensor.grid_out",
		"entity_energy_price", "sensor.price", "number_energy_price_export", 0.1,
		"power_config", pyval.DictOf("stat_rate_inverted", "sensor.grid_power"))
	battery := pyval.DictOf("type", "battery", "stat_energy_from", "sensor.b_out", "stat_energy_to", "sensor.b_in",
		"power_config", pyval.DictOf("stat_rate_from", "sensor.b_p_out", "stat_rate_to", "sensor.b_p_in"))
	e.Manager().Update(pyval.DictOf("energy_sources", pyval.NewList(grid, battery)))
	h.BlockTillDone()
	set(t, h, "sensor.grid_in", "12", "unit_of_measurement", "kWh", "state_class", "total_increasing",
		"device_class", "energy", "friendly_name", "Grid in")
	for id, want := range map[string]string{
		"sensor.grid_in_cost":                            "Grid in cost",
		"sensor.grid_out_compensation":                   "Grid out compensation",
		"sensor.grid_power_inverted":                     "Grid power inverted",
		"sensor.energy_battery_b_p_out_b_p_in_net_power": "Battery power",
	} {
		s := h.States.Get(id)
		if s == nil {
			t.Fatalf("no state for %s", id)
		}
		if got := s.Name(); got != want {
			t.Errorf("%s: name %q, want %q", id, got, want)
		}
	}
	cost := h.States.Get("sensor.grid_in_cost")
	if cost.State != "1.0" {
		t.Errorf("cost %q, want 1.0", cost.State)
	}
	if u, _ := cost.Attributes.GetStr("unit_of_measurement"); u != "USD" {
		t.Errorf("unit %v, want USD", u)
	}
	if !e.IsConfigured() {
		t.Error("not configured")
	}
}

// TestPrefsStored checks .storage/energy and that a restart loads it.
func TestPrefsStored(t *testing.T) {
	dir := t.TempDir()
	h, e := setupTest(t, dir)
	if e.IsConfigured() {
		t.Error("configured without prefs")
	}
	e.Manager().Update(pyval.DictOf("device_consumption", pyval.NewList(pyval.DictOf("stat_consumption", "sensor.tv"))))
	if err := e.m.store.Flush(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, storage.Dir, storageKey))
	if err != nil {
		t.Fatal(err)
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	env := v.(*pyval.Dict)
	if ver, _ := env.GetStr("version"); ver != int64(1) {
		t.Errorf("version %v", ver)
	}
	if mv, _ := env.GetStr("minor_version"); mv != int64(5) {
		t.Errorf("minor_version %v", mv)
	}
	want := `{"energy_sources":[],"device_consumption":[{"stat_consumption":"sensor.tv"}],"device_consumption_water":[],"device_consumption_gas":[]}`
	data, _ := env.GetStr("data")
	if b, _ := pyval.Orjson(data); string(b) != want {
		t.Errorf("data %s, want %s", b, want)
	}
	_ = h
	_, e2 := setupTest(t, dir)
	if b, _ := pyval.Orjson(e2.Manager().Data()); string(b) != want {
		t.Errorf("reloaded %s, want %s", b, want)
	}
	if !e2.IsConfigured() {
		t.Error("not configured after reload")
	}
}

// TestCostRestore checks that a restart prices the energy used while
// stopped, from the reading saved at stop.
func TestCostRestore(t *testing.T) {
	dir := t.TempDir()
	h, e := setupTest(t, dir)
	meter := func(h *core.Hass, v string) {
		set(t, h, "sensor.grid_in", v, "unit_of_measurement", "kWh", "state_class", "total_increasing",
			"device_class", "energy")
	}
	meter(h, "10")
	set(t, h, "sensor.price", "0.5", "unit_of_measurement", "USD/kWh")
	e.Manager().Update(pyval.DictOf("energy_sources", pyval.NewList(pyval.DictOf("type", "grid",
		"stat_energy_from", "sensor.grid_in", "entity_energy_price", "sensor.price"))))
	h.BlockTillDone()
	meter(h, "12")
	if s := h.States.Get("sensor.grid_in_cost"); s == nil || s.State != "1.0" {
		t.Fatalf("cost before stop: %v", s)
	}
	h.Stop(context.Background())

	h2 := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	meter(h2, "14")
	set(t, h2, "sensor.price", "0.5", "unit_of_measurement", "USD/kWh")
	reg := registry.New(h2, registry.Options{})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h2, reg, entity.Options{Log: h2.Log})
	if err := m.LoadRestoreState(false); err != nil {
		t.Fatal(err)
	}
	sensor.Setup(m)
	h2.Start()
	if _, err := Setup(Options{Hass: h2, Entities: m, Registry: reg.Entities}); err != nil {
		t.Fatal(err)
	}
	h2.BlockTillDone()
	// From the 12 kWh priced at stop: 2 kWh more.
	if s := h2.States.Get("sensor.grid_in_cost"); s == nil || s.State != "1.0" {
		t.Fatalf("cost after restart: %v", s)
	}
}
