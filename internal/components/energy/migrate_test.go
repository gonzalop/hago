package energy

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

func TestEnergyStorageMinorMigration(t *testing.T) {
	dir := t.TempDir()
	storageDir := filepath.Join(dir, storage.Dir)
	if err := os.MkdirAll(storageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Write a v1.1 .storage/energy file with legacy grid flow_from/flow_to/power,
	// cost_adjustment_day, and missing device_consumption_water / device_consumption_gas.
	legacy := `{
  "version": 1,
  "minor_version": 1,
  "key": "energy",
  "data": {
    "energy_sources": [
      {
        "type": "grid",
        "flow_from": [
          {
            "stat_energy_from": "sensor.grid_import",
            "stat_cost": "sensor.grid_cost",
            "entity_energy_price": "sensor.tariff",
            "number_energy_price": null
          }
        ],
        "flow_to": [
          {
            "stat_energy_to": "sensor.grid_export",
            "stat_compensation": null,
            "entity_energy_price": null,
            "number_energy_price": 0.12
          }
        ],
        "power": [
          {
            "stat_rate": "sensor.grid_power"
          }
        ],
        "cost_adjustment_day": 0.0
      },
      {
        "type": "solar",
        "stat_energy_from": "sensor.solar_gen",
        "cost_adjustment_day": 1.0
      }
    ],
    "device_consumption": []
  }
}`
	path := filepath.Join(storageDir, storageKey)
	if err := os.WriteFile(path, []byte(legacy), 0o644); err != nil {
		t.Fatal(err)
	}

	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	m, err := newManager(h, nil)
	if err != nil {
		t.Fatalf("newManager failed on v1.1 storage: %v", err)
	}
	data := m.Data()
	if data == nil {
		t.Fatal("expected migrated data, got nil")
	}
	if !data.HasStr("device_consumption_water") {
		t.Error("missing device_consumption_water after migration")
	}
	if !data.HasStr("device_consumption_gas") {
		t.Error("missing device_consumption_gas after migration")
	}
	srcs := list(data.Value("energy_sources"))
	if srcs == nil || len(srcs.Items) != 2 {
		t.Fatalf("energy_sources = %v, want 2 items", srcs)
	}
	grid := dict(srcs.Items[0])
	if grid.HasStr("flow_from") || grid.HasStr("flow_to") || grid.HasStr("cost_adjustment_day") {
		t.Errorf("grid still has legacy fields: %v", grid)
	}
	if got, _ := grid.StrOK("stat_energy_from"); got != "sensor.grid_import" {
		t.Errorf("stat_energy_from = %q, want sensor.grid_import", got)
	}
	if got, _ := grid.StrOK("stat_energy_to"); got != "sensor.grid_export" {
		t.Errorf("stat_energy_to = %q, want sensor.grid_export", got)
	}
	if got := grid.Value("number_energy_price_export"); got != 0.12 {
		t.Errorf("number_energy_price_export = %v, want 0.12", got)
	}
	if got, _ := grid.StrOK("stat_rate"); got != "sensor.grid_power" {
		t.Errorf("stat_rate = %q, want sensor.grid_power", got)
	}
	solar := dict(srcs.Items[1])
	if solar.HasStr("cost_adjustment_day") {
		t.Errorf("solar still has cost_adjustment_day: %v", solar)
	}

	// Verify the file on disk was rewritten at the current minor_version (5).
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	env := v.(*pyval.Dict)
	if mv, _ := env.GetStr("minor_version"); mv != int64(storageMinorVersion) {
		t.Errorf("persisted minor_version = %v, want %d", mv, storageMinorVersion)
	}
}
