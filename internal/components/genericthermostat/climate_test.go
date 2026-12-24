package genericthermostat

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/registry"
)

func TestRestorePresetTempWhenTargetConfigured(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	restoreJSON := `{
		"version": 1,
		"minor_version": 1,
		"key": "core.restore_state",
		"data": [
			{
				"state": {
					"entity_id": "climate.office",
					"state": "heat",
					"attributes": {
						"preset_mode": "away",
						"temperature": 16.0
					}
				},
				"extra_data": null,
				"last_seen": "2026-12-23T00:00:00+00:00"
			}
		]
	}`
	if err := os.WriteFile(filepath.Join(dir, ".storage", "core.restore_state"), []byte(restoreJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	h := core.New(core.Options{ConfigDir: dir})
	h.Start()
	defer h.Stop(ctx)

	reg := registry.New(h, registry.Options{})
	mgr := entity.NewManager(h, reg, entity.Options{})
	if err := mgr.LoadRestoreState(false); err != nil {
		t.Fatal(err)
	}
	comp := climate.Setup(mgr)

	configured := 21.0
	th := NewThermostat(Config{
		Name:           "Office",
		HeaterEntityID: "switch.heater",
		SensorEntityID: "sensor.temp",
		TargetTemp:     &configured,
		Unit:           "°C",
		Presets:        map[string]float64{"away": 16.0},
		PresetOrder:    []string{"away"},
	})
	if err := comp.AddEntities(ctx, []entity.Entity{th}, false); err != nil {
		t.Fatal(err)
	}

	if got := th.PresetMode(); got == nil || *got != "away" {
		t.Fatalf("PresetMode = %v, want away", got)
	}
	if got := th.NativeTargetTemperature(); got == nil || *got != 16.0 {
		t.Fatalf("NativeTargetTemperature = %v, want 16.0", got)
	}
	th.mu.Lock()
	saved := th.savedTargetTemp
	th.mu.Unlock()
	if saved == nil || *saved != 21.0 {
		t.Fatalf("savedTargetTemp = %v, want 21.0", saved)
	}
}
