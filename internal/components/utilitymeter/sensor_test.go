package utilitymeter

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func TestTariffAttributeUpdateKeepsLastValidState(t *testing.T) {
	ctx := context.Background()
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	h.Start()
	defer h.Stop(ctx)

	reg := registry.New(h, registry.Options{})
	mgr := entity.NewManager(h, reg, entity.Options{})
	comp := sensor.Setup(mgr)

	h.States.Set("select.meter", "peak", pyval.DictOf("options", []any{"peak", "offpeak"}), core.SetOptions{})
	h.States.Set("sensor.energy", "10", nil, core.SetOptions{})

	s := NewSensor(SensorConfig{
		Name:         "Meter Peak",
		SourceEntity: "sensor.energy",
		TariffEntity: "select.meter",
		Tariff:       "peak",
		HasTariff:    true,
	})
	if err := comp.AddEntities(ctx, []entity.Entity{s}, false); err != nil {
		t.Fatal(err)
	}
	h.BlockTillDone()

	// Advance source 10 -> 12 (meter records +2).
	h.States.Set("sensor.energy", "12", nil, core.SetOptions{})
	h.BlockTillDone()

	// Attribute-only update on tariff selector (state stays "peak") must NOT reset lastValidState.
	h.States.Set("select.meter", "peak", pyval.DictOf("options", []any{"peak", "offpeak"}, "friendly_name", "Updated"), core.SetOptions{})
	h.BlockTillDone()

	// Advance source 12 -> 15 (meter must record +3, total 5).
	h.States.Set("sensor.energy", "15", nil, core.SetOptions{})
	h.BlockTillDone()

	st := h.States.Get(s.EntityID())
	if st == nil || st.State != "5" {
		t.Fatalf("meter state = %v, want 5", st)
	}
}
