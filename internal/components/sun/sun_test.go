package sun_test

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/bootstrap"
	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/sensor"
	suncomp "github.com/gonzalop/hago/internal/components/sun"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func TestSunIntegrationBootstrap(t *testing.T) {
	dir := t.TempDir()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	cfg := fmt.Sprintf("sun:\nhttp:\n  server_host: 127.0.0.1\n  server_port: %d\n", port)
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	res := checkconfig.Check(dir, nil)
	if len(res.Errors) > 0 || len(res.Warnings) > 0 {
		t.Fatalf("checkconfig errors=%v warnings=%v", res.Errors, res.Warnings)
	}

	in, err := bootstrap.Start(bootstrap.Options{
		ConfigDir: dir,
		Log:       slog.New(slog.DiscardHandler),
		HTTP:      true,
		Offline:   true,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer in.Stop(context.Background())

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(in.ConfigEntries.Entries(suncomp.Domain, false, false)) == 1 &&
			in.Hass.States.Get(suncomp.EntityID) != nil &&
			in.Hass.States.Get("sensor.sun_next_rising") != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(in.ConfigEntries.Entries(suncomp.Domain, false, false)) != 1 {
		t.Fatalf("expected 1 sun config entry, got %d", len(in.ConfigEntries.Entries(suncomp.Domain, false, false)))
	}
	st := in.Hass.States.Get(suncomp.EntityID)
	if st == nil || (st.State != suncomp.StateAboveHorizon && st.State != suncomp.StateBelowHorizon) {
		t.Fatalf("sun.sun state = %#v", st)
	}
	for _, attr := range []string{"next_dawn", "next_dusk", "next_midnight", "next_noon", "next_rising", "next_setting", "elevation", "azimuth", "rising"} {
		if _, ok := st.Attributes.GetStr(attr); !ok {
			t.Errorf("sun.sun missing attribute %q", attr)
		}
	}
	if sr := in.Hass.States.Get("sensor.sun_next_rising"); sr == nil || sr.State == "unknown" {
		t.Fatalf("sensor.sun_next_rising = %#v", sr)
	}
	if !in.Config.Components().Has(suncomp.Domain) {
		t.Fatal("sun missing from Config.Components()")
	}
}

func TestSunLocationUpdatePolarAndUnload(t *testing.T) {
	dir := t.TempDir()
	clk := core.NewManualClock(time.Date(2026, 6, 21, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Log: slog.New(slog.DiscardHandler)})
	cfg := coreconfig.New(h, coreconfig.Options{})
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	sensor.Setup(m)
	binarysensor.Setup(m)
	ce := configentries.New(h, configentries.Options{})
	ce.Attach(configentries.Env{Entities: m, Registries: reg})
	suncomp.Register(suncomp.Options{
		Hass:          h,
		Config:        cfg,
		ConfigEntries: ce,
	})

	entry, err := ce.Add(context.Background(), configentries.NewEntry{
		Domain:  suncomp.Domain,
		Title:   suncomp.DefaultName,
		Version: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if st := h.States.Get(suncomp.EntityID); st == nil {
		t.Fatal("expected sun.sun state after setup")
	}

	// Move to high Arctic in summer (midnight sun: polar checkEvent fallback).
	if err := cfg.Update(pyval.DictOf("latitude", 85.0, "longitude", 0.0)); err != nil {
		t.Fatal(err)
	}
	h.BlockTillDone()
	st := h.States.Get(suncomp.EntityID)
	if st == nil || st.State != suncomp.StateAboveHorizon {
		t.Fatalf("polar summer state = %#v, want above_horizon", st)
	}

	// Advance clock to fire scheduled timers, then unload cleanly.
	clk.Advance(10 * time.Minute)
	h.BlockTillDone()
	if _, err := ce.Unload(context.Background(), entry.EntryID); err != nil {
		t.Fatalf("Unload: %v", err)
	}
	// Advancing clock after unload should not panic or update state.
	clk.Advance(30 * time.Minute)
	h.BlockTillDone()
}
