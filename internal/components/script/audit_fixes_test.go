package script

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/template"
)

func TestScriptTurnOnSingleModeNoDeadlock(t *testing.T) {
	dir := t.TempDir()
	yamlCfg := `
script:
  slow_single:
    mode: single
    sequence:
      - delay: "00:00:10"
`
	if err := os.WriteFile(filepath.Join(dir, config.YAMLFile), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	log := slog.New(slog.DiscardHandler)
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk, Log: log})
	noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h, reg, entity.Options{Log: log})
	engine := script.Shared(h)
	engine.SetCV(acv.New(template.NewProductionEnv(h, testConfig{}, m)))
	engine.SetEntities(reg.Entities)

	cfg, err := config.LoadFile(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Setup(context.Background(), Options{Entities: m, Config: cfg}); err != nil {
		t.Fatal(err)
	}

	// First turn_on starts the 10s delay.
	if _, err := h.Services.Call(context.Background(), Domain, "turn_on",
		pyval.DictOf("entity_id", "script.slow_single"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("first turn_on: %v", err)
	}

	// Second turn_on while already running in single mode exits immediately without
	// firing changeListener; must return promptly instead of deadlocking.
	done := make(chan error, 1)
	go func() {
		_, err := h.Services.Call(context.Background(), Domain, "turn_on",
			pyval.DictOf("entity_id", "script.slow_single"), core.CallOptions{Blocking: true})
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("second turn_on: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second script.turn_on deadlocked in startRun")
	}

	// Stop the running script so goroutines exit cleanly.
	_, _ = h.Services.Call(context.Background(), Domain, "turn_off",
		pyval.DictOf("entity_id", "script.slow_single"), core.CallOptions{Blocking: true})
	h.BlockTillDone()
}
