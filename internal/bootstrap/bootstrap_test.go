package bootstrap

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/units"
)

func TestStartStop(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "config")
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// The pinned core.config sets the zone and the units at load.
	pinned, err := os.ReadFile("../../testdata/golden/storage/pinned/.storage/core.config")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, VersionFile), []byte("2026.11.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, storage.Dir, "core.config"), pinned, 0o600); err != nil {
		t.Fatal(err)
	}

	var setupRan bool
	in, err := Start(Options{ConfigDir: dir, Log: log, Setup: func(in *Instance) error {
		setupRan = in.Hass.State() == core.StateNotRunning
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !setupRan {
		t.Error("Setup did not run before start")
	}
	if in.Hass.State() != core.StateRunning {
		t.Errorf("state %s", in.Hass.State())
	}
	if got := in.Hass.TimeZone().String(); got != "Europe/Amsterdam" {
		t.Errorf("zone %s", got)
	}
	if units.For(in.Hass) != units.Metric {
		t.Error("units not metric")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, VersionFile)); string(b) != compat.HAVersion {
		t.Errorf("%s = %q", VersionFile, b)
	}
	id := in.InstanceID
	in.Stop(context.Background())
	if in.Hass.State() != core.StateStopped {
		t.Errorf("state %s", in.Hass.State())
	}

	// Second start: same instance id; the pinned file names a country, so
	// no country issue.
	in, err = Start(Options{ConfigDir: dir, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Stop(context.Background())
	if in.InstanceID != id {
		t.Errorf("instance id changed: %s -> %s", id, in.InstanceID)
	}
	if in.Registries.Issues.Get("homeassistant", "country_not_configured") != nil {
		t.Error("country issue raised with a country set")
	}
}

func TestCountryIssueOnFreshDir(t *testing.T) {
	t.Parallel()
	in, err := Start(Options{ConfigDir: t.TempDir(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Stop(context.Background())
	if in.Registries.Issues.Get("homeassistant", "country_not_configured") == nil {
		t.Error("no country_not_configured issue")
	}
}

// A dir hago refuses (here an unsupported newer core.config major version)
// keeps its .HA_VERSION.
func TestRefusedDirNotStamped(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, VersionFile), []byte("2025.6.0"), 0o644); err != nil {
		t.Fatal(err)
	}
	newer := `{"version":2,"minor_version":1,"key":"core.config","data":{"radius":100}}`
	if err := os.WriteFile(filepath.Join(dir, storage.Dir, "core.config"), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(Options{ConfigDir: dir, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}); err == nil {
		t.Fatal("started on an unsupported core.config")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, VersionFile)); string(b) != "2025.6.0" {
		t.Errorf("%s rewritten to %q", VersionFile, b)
	}
}

// Helpers from configuration.yaml are set up at start (the WS golden
// cannot show counter's, which has no reload service); a helper whose
// section is invalid is not set up.
func TestYAMLHelpers(t *testing.T) {
	t.Parallel()
	d, _ := httpInstance(t, nil, "counter:\n  y_count:\n    initial: 5\n    step: 2\n  y_plain:\n"+
		"input_number:\n  bad:\n    min: 5\n    max: 1\n")
	in := d.in
	for id, want := range map[string]string{"counter.y_count": "5", "counter.y_plain": "0"} {
		s := in.Hass.States.Get(id)
		if s == nil || s.State != want {
			t.Fatalf("%s = %v, want %s", id, s, want)
		}
		if v, _ := s.Attributes.GetStr("editable"); v != false {
			t.Errorf("%s editable = %v", id, v)
		}
	}
	if e := in.Registries.Entities.Get("counter.y_count"); e == nil || e.UniqueID != "y_count" {
		t.Errorf("registry entry %+v", e)
	}
	if in.Hass.Services.Has("counter", "reload") {
		t.Error("counter has a reload service")
	}
	if in.Hass.Services.Has("input_number", "set_value") || !in.Hass.Services.Has("input_boolean", "reload") {
		t.Error("input_number set up with an invalid section, or input_boolean not set up")
	}
}
