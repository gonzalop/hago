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
	in, err := Start(Options{ConfigDir: t.TempDir(), Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Stop(context.Background())
	if in.Registries.Issues.Get("homeassistant", "country_not_configured") == nil {
		t.Error("no country_not_configured issue")
	}
}

// A dir hago refuses (here an older core.config minor version) keeps its
// .HA_VERSION.
func TestRefusedDirNotStamped(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, VersionFile), []byte("2025.6.0"), 0o644); err != nil {
		t.Fatal(err)
	}
	old := `{"version":1,"minor_version":3,"key":"core.config","data":{"radius":100}}`
	if err := os.WriteFile(filepath.Join(dir, storage.Dir, "core.config"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Start(Options{ConfigDir: dir, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}); err == nil {
		t.Fatal("started on an unsupported core.config")
	}
	if b, _ := os.ReadFile(filepath.Join(dir, VersionFile)); string(b) != "2025.6.0" {
		t.Errorf("%s rewritten to %q", VersionFile, b)
	}
}
