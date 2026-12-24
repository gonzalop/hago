package integration

import (
	"context"
	"math/big"
	"testing"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/registry"
)

func TestNoIntegrationWhileStopping(t *testing.T) {
	ctx := context.Background()
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	h.Start()

	reg := registry.New(h, registry.Options{})
	mgr := entity.NewManager(h, reg, entity.Options{})
	comp := sensor.Setup(mgr)

	s := NewSensor(SensorConfig{
		Name:         "Energy Integral",
		SourceEntity: "sensor.power",
		UnitTime:     "h",
		UnitPrefix:   "none",
	})
	if err := comp.AddEntities(ctx, []entity.Entity{s}, false); err != nil {
		t.Fatal(err)
	}

	s.mu.Lock()
	s.state = big.NewRat(10, 1)
	s.mu.Unlock()

	ran := false
	h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) {
		ran = true
		s.mu.Lock()
		s.updateIntegralLocked(big.NewRat(3600, 1))
		s.mu.Unlock()
	})

	h.Stop(ctx)

	if !ran {
		t.Fatal("expected stop listener to run")
	}
	s.mu.Lock()
	got := s.state.RatString()
	s.mu.Unlock()
	if got != "10" {
		t.Fatalf("state changed while stopping: got %s, want 10", got)
	}
}
