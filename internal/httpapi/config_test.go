package httpapi

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

func newHass(t *testing.T) (*core.Hass, *core.ManualClock) {
	t.Helper()
	clock := core.NewManualClock(time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clock, Timers: clock,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	return h, clock
}

func copyPinned(t *testing.T, h *core.Hass) string {
	t.Helper()
	b, err := os.ReadFile("../../testdata/golden/storage/pinned/.storage/http")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.ConfigDir, storage.Dir, ConfigStorageKey)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The pinned file (stable on 8123, a pending config on another port)
// activates the pending slot, starts its trial, and is written back
// unchanged.
func TestConfigStorePinned(t *testing.T) {
	h, clock := newHass(t)
	path := copyPinned(t, h)
	want, _ := os.ReadFile(path)
	s, err := LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	conf := s.LoadConfig(nil, false, nil)
	if s.ActiveType() != ActivePending {
		t.Fatalf("active %s", s.ActiveType())
	}
	sc, err := ParseServerConfig(conf)
	if err != nil {
		t.Fatal(err)
	}
	if sc.ServerPort == ServerPort || sc.ServerPort < 1024 || len(sc.ServerHost) != 1 || sc.ServerHost[0] != "127.0.0.1" ||
		sc.SSLProfile != SSLIntermediateV6 || !sc.IPBanEnabled || sc.LoginAttemptsThreshold != -1 ||
		len(sc.CORSOrigins) != 1 || !sc.UseXFrameOptions {
		t.Errorf("parsed %+v", sc)
	}
	if got := s.RevertDeadline(); !got.Equal(clock.Now().Add(AutoRevertDelay)) {
		t.Errorf("revert deadline %v", got)
	}
	if err := s.persist(); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(path); string(got) != string(want) {
		t.Errorf("rewritten\n%s\nwant\n%s", got, want)
	}

	// Not promoted in time: marked and restart requested.
	restarted := false
	s.Restart = func() { restarted = true }
	clock.Advance(AutoRevertDelay)
	if !restarted {
		t.Fatal("no restart after the trial")
	}
	if e, _ := s.Pending().GetStr(keyError); e != ErrorNotPromoted {
		t.Errorf("pending error %v", e)
	}
	// Next start uses stable.
	s2, err := LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	if s2.LoadConfig(nil, false, nil); s2.ActiveType() != ActiveStable {
		t.Errorf("after revert: active %s", s2.ActiveType())
	}
}

func TestConfigStoreFallbackAndPromote(t *testing.T) {
	h, _ := newHass(t)
	copyPinned(t, h)
	s, err := LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	s.Activate()
	conf, err := s.Fallback(errors.New("address already in use"))
	if err != nil {
		t.Fatal(err)
	}
	if p, _ := conf.GetStr(ConfServerPort); p != int64(8123) || s.ActiveType() != ActiveStable {
		t.Errorf("fallback to %v (%s)", p, s.ActiveType())
	}
	if !s.RevertDeadline().IsZero() {
		t.Error("revert still scheduled")
	}
	pending := s.Pending()
	if e, _ := pending.GetStr(keyError); e != ErrorApplyFailed {
		t.Errorf("pending error %v", e)
	}
	if m, _ := pending.GetStr(keyErrorMessage); m != "address already in use" {
		t.Errorf("pending message %v", m)
	}
	// Stable failing too is fatal, with HA's message; stable's error is
	// never persisted.
	_, err = s.Fallback(errors.New("boom"))
	if err == nil || err.Error() != "Failed to create HTTP server at port 8123: boom" {
		t.Fatalf("got %v", err)
	}
	if err := s.Promote(); err == nil || err.Error() != "Cannot promote pending HTTP config with error: apply_failed" {
		t.Fatalf("promote: %v", err)
	}
	// A new pending config, then promoted.
	next := s.Stable()
	_ = next.Set(ConfServerPort, int64(8124))
	if err := s.SetPending(next); err != nil {
		t.Fatal(err)
	}
	if err := s.Promote(); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Stable().GetStr(ConfServerPort); p != int64(8124) || s.Pending() != nil {
		t.Errorf("after promote: stable port %v pending %v", p, s.Pending())
	}
	if e, _ := s.Stable().GetStr(keyError); e != nil {
		t.Errorf("stable error %v", e)
	}
	// Setting stable again as pending clears nothing and stores nothing.
	if err := s.SetPending(s.Stable()); err != nil || s.Pending() != nil {
		t.Errorf("same as stable became pending: %v", err)
	}
	if err := s.Promote(); err == nil || err.Error() != "No pending HTTP config to promote" {
		t.Errorf("promote nothing: %v", err)
	}
}

// Without a file the default config is used and nothing is written (the
// YAML migration is left to a YAML-aware start).
func TestConfigStoreDefault(t *testing.T) {
	h, _ := newHass(t)
	t.Setenv(envSetupPort, "")
	s, err := LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := ParseServerConfig(s.Activate())
	if err != nil {
		t.Fatal(err)
	}
	if sc.ServerPort != ServerPort || sc.ServerHost != nil || sc.SSLProfile != DefaultSSLProfile {
		t.Errorf("default %+v", sc)
	}
	if _, err := os.Stat(filepath.Join(h.ConfigDir, storage.Dir, ConfigStorageKey)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("default config persisted: %v", err)
	}
	t.Setenv(envSetupPort, "8300")
	s, _ = LoadConfigStore(h)
	if p, _ := s.Default().GetStr(ConfServerPort); p != int64(8300) {
		t.Errorf("SETUP_PORT ignored: %v", p)
	}
}

func TestParseNetwork(t *testing.T) {
	for in, want := range map[string]string{"10.0.0.0/8": "10.0.0.0/8", "1.2.3.4": "1.2.3.4/32", "::1": "::1/128"} {
		if p, err := ParseNetwork(in); err != nil || p.String() != want {
			t.Errorf("%s: %v %v", in, p, err)
		}
	}
	for _, in := range []string{"10.0.0.1/8", "nope"} {
		if _, err := ParseNetwork(in); err == nil {
			t.Errorf("%s accepted", in)
		}
	}
	if _, err := ParseServerConfig(pyval.DictOf(ConfServerPort, int64(0))); err == nil {
		t.Error("port 0 accepted")
	}
}

func TestConfigStoreMigrationV1AndV2(t *testing.T) {
	writeRaw := func(t *testing.T, h *core.Hass, body string) {
		t.Helper()
		path := filepath.Join(h.ConfigDir, storage.Dir, ConfigStorageKey)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("v1 valid resets intermediate ssl_profile without cert", func(t *testing.T) {
		h, _ := newHass(t)
		writeRaw(t, h, `{"version":1,"minor_version":1,"key":"http","data":{"server_port":8124,"ssl_profile":"intermediate"}}`)
		s, err := LoadConfigStore(h)
		if err != nil {
			t.Fatal(err)
		}
		conf := s.LoadConfig(nil, false, nil)
		sc, err := ParseServerConfig(conf)
		if err != nil {
			t.Fatal(err)
		}
		if sc.ServerPort != 8124 || sc.SSLProfile != DefaultSSLProfile {
			t.Fatalf("migrated v1 = port:%d ssl:%s, want 8124/%s", sc.ServerPort, sc.SSLProfile, DefaultSSLProfile)
		}
		if _, ok := s.Stable().GetStr(keyCreatedAt); !ok {
			t.Fatal("missing created_at metadata after v1->v3 migration")
		}
	})

	t.Run("v1 invalid falls back to defaults", func(t *testing.T) {
		h, _ := newHass(t)
		writeRaw(t, h, `{"version":1,"minor_version":1,"key":"http","data":{"server_port":"not_an_int"}}`)
		s, err := LoadConfigStore(h)
		if err != nil {
			t.Fatal(err)
		}
		sc, err := ParseServerConfig(s.LoadConfig(nil, false, nil))
		if err != nil {
			t.Fatal(err)
		}
		if sc.ServerPort != ServerPort {
			t.Fatalf("invalid v1 fallback port = %d, want %d", sc.ServerPort, ServerPort)
		}
	})

	t.Run("v2.1 adds metadata and migrates ssl_profile", func(t *testing.T) {
		h, _ := newHass(t)
		writeRaw(t, h, `{"version":2,"minor_version":1,"key":"http","data":{"stable":{"server_port":8125,"ssl_certificate":"/tmp/c.pem","ssl_profile":"modern"},"pending":null,"yaml_migration_done":true}}`)
		s, err := LoadConfigStore(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := s.Stable().GetStr(keyCreatedAt); !ok {
			t.Fatal("missing created_at metadata after v2.1 migration")
		}
		if prof, _ := s.Stable().GetStr(ConfSSLProfile); prof != SSLModernV4 {
			t.Fatalf("v2.1 ssl_profile = %v, want %s", prof, SSLModernV4)
		}
	})

	t.Run("v2.2 preserves metadata and migrates ssl_profile", func(t *testing.T) {
		h, _ := newHass(t)
		writeRaw(t, h, `{"version":2,"minor_version":2,"key":"http","data":{"stable":{"server_port":8126,"ssl_certificate":"/tmp/c.pem","ssl_profile":"intermediate","created_at":"2026-01-01T00:00:00+00:00","error":null,"error_message":null},"pending":null,"yaml_migration_done":true}}`)
		s, err := LoadConfigStore(h)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := s.Stable().GetStr(keyCreatedAt); got != "2026-01-01T00:00:00+00:00" {
			t.Fatalf("v2.2 created_at overwritten: %v", got)
		}
		if prof, _ := s.Stable().GetStr(ConfSSLProfile); prof != SSLIntermediateV4 {
			t.Fatalf("v2.2 ssl_profile = %v, want %s", prof, SSLIntermediateV4)
		}
	})
}
