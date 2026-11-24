package selfupdate

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func buildTestTarGz(t *testing.T, name string, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{
		Name: name,
		Mode: 0o755,
		Size: int64(len(data)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func setupTestEnv(t *testing.T, o Options) (*core.Hass, *registry.Registries, *entity.Manager, *SelfUpdate) {
	t.Helper()
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	cfg := coreconfig.New(h, coreconfig.Options{})
	reg := registry.New(h, registry.Options{})
	m := entity.NewManager(h, reg, entity.Options{})
	o.Hass = h
	o.Entities = m
	o.Config = cfg
	su, err := Setup(o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(su.Stop)
	return h, reg, m, su
}

func TestCanSelfApplyModes(t *testing.T) {
	tmpDir := t.TempDir()
	binPath := filepath.Join(tmpDir, "hago")
	if err := os.WriteFile(binPath, []byte("old-bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	roDir := t.TempDir()
	roBin := filepath.Join(roDir, "hago")
	if err := os.WriteFile(roBin, []byte("old-bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })

	cases := []struct {
		name         string
		allowApply   bool
		inContainer  bool
		underSystemd bool
		exePath      string
		wantApply    bool
	}{
		{"notify_only_by_default", false, false, true, binPath, false},
		{"notify_only_in_container", true, true, true, binPath, false},
		{"notify_only_without_systemd", true, false, false, binPath, false},
		{"notify_only_read_only_dir", true, false, true, roBin, false},
		{"self_apply_plain_writable_systemd", true, false, true, binPath, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, reg, _, _ := setupTestEnv(t, Options{
				InstalledVersion: "v0.1.0",
				AllowApply:       tc.allowApply,
				ReleaseURL:       "http://127.0.0.1:0/unused",
				ExecPath:         func() (string, error) { return tc.exePath, nil },
				InContainer:      func() bool { return tc.inContainer },
				UnderSystemd:     func() bool { return tc.underSystemd },
			})
			st := h.States.Get(EntityID)
			if st == nil {
				t.Fatalf("missing %s state", EntityID)
			}
			sf, _ := st.Attributes.GetStr(entity.AttrSupportedFeatures)
			gotInstall := sf.(int64)&update.FeatureInstall != 0
			if gotInstall != tc.wantApply {
				t.Fatalf("FeatureInstall = %v, want %v (attrs=%v)", gotInstall, tc.wantApply, st.Attributes)
			}
			er := reg.Entities.Get(EntityID)
			if er == nil || er.EntityCategory == nil {
				t.Fatalf("missing entity registry category: %+v", er)
			}
			wantCat := "diagnostic"
			if tc.wantApply {
				wantCat = "config"
			}
			if *er.EntityCategory != wantCat {
				t.Fatalf("entity_category = %q, want %q", *er.EntityCategory, wantCat)
			}
		})
	}
}

func TestReleaseCheckNotifyOnlyAndSkip(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(githubRelease{
			TagName: "v0.2.0",
			HTMLURL: "https://github.com/gonzalop/hago/releases/tag/v0.2.0",
			Body:    "New self-management release",
		})
	}))
	defer srv.Close()

	h, _, m, su := setupTestEnv(t, Options{
		InstalledVersion: "v0.1.0",
		AllowApply:       true,
		InContainer:      func() bool { return true }, // container -> notify-only
		UnderSystemd:     func() bool { return true },
		ReleaseURL:       srv.URL,
		HTTPClient:       srv.Client(),
	})

	if err := su.CheckNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	st := h.States.Get(EntityID)
	if st == nil || st.State != entity.StateOn {
		t.Fatalf("expected update.hago state=on, got %+v", st)
	}
	if lv, _ := st.Attributes.GetStr(update.AttrLatestVersion); lv != "v0.2.0" {
		t.Fatalf("latest_version = %v, want v0.2.0", lv)
	}
	if rs, _ := st.Attributes.GetStr(update.AttrReleaseSummary); rs != "New self-management release" {
		t.Fatalf("release_summary = %v", rs)
	}

	// Install service must fail in notify-only mode.
	callOpts := core.CallOptions{Blocking: true, Context: core.NewContext("admin", "")}
	_, err := h.Services.Call(context.Background(), update.Domain, update.ServiceInstall,
		pyval.DictOf("entity_id", EntityID), callOpts)
	if err == nil {
		t.Fatal("expected install to fail in notify-only container mode")
	}

	// Skip turns entity off, clear_skipped turns it back on.
	if _, err := h.Services.Call(context.Background(), update.Domain, update.ServiceSkip,
		pyval.DictOf("entity_id", EntityID), callOpts); err != nil {
		t.Fatal(err)
	}
	if st = h.States.Get(EntityID); st.State != entity.StateOff {
		t.Fatalf("state after skip = %q, want off", st.State)
	}
	if _, err := h.Services.Call(context.Background(), update.Domain, update.ServiceClearSkipped,
		pyval.DictOf("entity_id", EntityID), callOpts); err != nil {
		t.Fatal(err)
	}
	if st = h.States.Get(EntityID); st.State != entity.StateOn {
		t.Fatalf("state after clear_skipped = %q, want on", st.State)
	}

	// Trigger check via homeassistant.update_entity path (Manager.UpdateEntity).
	m.UpdateEntity(context.Background(), EntityID)
}

func TestSelfApplyDownloadsVerifiesReplacesAndRestarts(t *testing.T) {
	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "hago")
	if err := os.WriteFile(exePath, []byte("old-hago-binary"), 0o755); err != nil {
		t.Fatal(err)
	}

	newBin := []byte("#!/bin/sh\necho new-hago-binary-v0.2.0\n")
	tarball := buildTestTarGz(t, "hago_v0.2.0_linux_amd64/hago", newBin)
	sum := sha256.Sum256(tarball)
	badChecksum := strings.Repeat("0", 64)
	useBadChecksum := &atomic.Bool{}

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release":
			_ = json.NewEncoder(w).Encode(githubRelease{
				TagName: "v0.2.0",
				HTMLURL: "https://example.invalid/v0.2.0",
				Body:    "Release body",
				Assets: []releaseAsset{
					{Name: "hago_v0.2.0_linux_amd64.tar.gz", BrowserDownloadURL: srv.URL + "/asset.tar.gz", Size: int64(len(tarball))},
					{Name: "checksums.txt", BrowserDownloadURL: srv.URL + "/checksums.txt"},
				},
			})
		case "/asset.tar.gz":
			_, _ = w.Write(tarball)
		case "/checksums.txt":
			digest := hex.EncodeToString(sum[:])
			if useBadChecksum.Load() {
				digest = badChecksum
			}
			_, _ = w.Write([]byte(digest + "  hago_v0.2.0_linux_amd64.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var backupCalled atomic.Bool
	var restartCalled atomic.Bool
	h, _, _, su := setupTestEnv(t, Options{
		InstalledVersion: "v0.1.0",
		AllowApply:       true,
		ReleaseURL:       srv.URL + "/release",
		HTTPClient:       srv.Client(),
		ExecPath:         func() (string, error) { return exePath, nil },
		InContainer:      func() bool { return false },
		UnderSystemd:     func() bool { return true },
		GOOS:             "linux",
		GOARCH:           "amd64",
		Backup: func(context.Context) error {
			backupCalled.Store(true)
			return nil
		},
		OnRestart: func() {
			restartCalled.Store(true)
		},
	})

	if err := su.CheckNow(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Bad checksum must reject replacement without touching binary or restarting.
	useBadChecksum.Store(true)
	callOpts := core.CallOptions{Blocking: true, Context: core.NewContext("admin", "")}
	_, err := h.Services.Call(context.Background(), update.Domain, update.ServiceInstall,
		pyval.DictOf("entity_id", EntityID), callOpts)
	if err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("expected checksum mismatch error, got %v", err)
	}
	gotOld, _ := os.ReadFile(exePath)
	if string(gotOld) != "old-hago-binary" || restartCalled.Load() {
		t.Fatal("binary modified or restart triggered despite checksum failure")
	}

	// Valid checksum + backup=true replaces binary atomically and triggers restart.
	useBadChecksum.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := h.Services.Call(ctx, update.Domain, update.ServiceInstall,
		pyval.DictOf("entity_id", EntityID, update.AttrBackup, true), callOpts); err != nil {
		t.Fatal(err)
	}
	if !backupCalled.Load() || !restartCalled.Load() {
		t.Fatalf("expected backup (%v) and restart (%v) to run", backupCalled.Load(), restartCalled.Load())
	}
	gotNew, err := os.ReadFile(exePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotNew, newBin) {
		t.Fatalf("replaced binary mismatch: got %q", gotNew)
	}
	st := h.States.Get(EntityID)
	if st.State != entity.StateOff {
		t.Fatalf("expected state=off after self-apply, got %q", st.State)
	}
}
