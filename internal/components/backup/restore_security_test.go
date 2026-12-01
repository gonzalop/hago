package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/securetar"
)

type tarEntry struct {
	name     string
	typeflag byte
	body     string
	linkname string
}

func buildTestBackupArchive(t *testing.T, entries []tarEntry) string {
	t.Helper()

	var innerBuf bytes.Buffer
	gz := gzip.NewWriter(&innerBuf)
	itw := tar.NewWriter(gz)
	for _, e := range entries {
		hdr := &tar.Header{
			Name:     e.name,
			Typeflag: e.typeflag,
			Mode:     0o644,
			Linkname: e.linkname,
		}
		if e.typeflag == tar.TypeDir {
			hdr.Mode = 0o755
		}
		if e.typeflag == tar.TypeReg {
			hdr.Size = int64(len(e.body))
		}
		if err := itw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if e.typeflag == tar.TypeReg && len(e.body) > 0 {
			if _, err := itw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := itw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	meta := ArchiveMeta{
		Slug:       "testbackup",
		Name:       "Test Backup",
		Type:       "full",
		Protected:  false,
		Compressed: true,
		HomeAssistant: &HomeAssistantMeta{
			Version: "2026.1.0",
		},
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}

	archivePath := filepath.Join(t.TempDir(), "test.tar")
	f, err := os.Create(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	if err := tw.WriteHeader(&tar.Header{
		Name:     "backup.json",
		Typeflag: tar.TypeReg,
		Mode:     0o644,
		Size:     int64(len(metaJSON)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(metaJSON); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{
		Name:     "homeassistant.tar.gz",
		Typeflag: tar.TypeReg,
		Mode:     0o644,
		Size:     int64(innerBuf.Len()),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(innerBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return archivePath
}

func TestRestoreRejectsSymlinkTarSlip(t *testing.T) {
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "pwned.txt")

	cases := []struct {
		name    string
		entries []tarEntry
	}{
		{
			name: "absolute symlink followed by file write",
			entries: []tarEntry{
				{name: "data/escape", typeflag: tar.TypeSymlink, linkname: outsideDir},
				{name: "data/escape/pwned.txt", typeflag: tar.TypeReg, body: "bad"},
			},
		},
		{
			name: "relative symlink escaping archive root",
			entries: []tarEntry{
				{name: "data/escape", typeflag: tar.TypeSymlink, linkname: "../../../tmp"},
			},
		},
		{
			name: "relative symlink escaping data dir",
			entries: []tarEntry{
				{name: "data/escape", typeflag: tar.TypeSymlink, linkname: "../outside"},
			},
		},
		{
			name: "symlink chain escaping data dir via symlink ancestor",
			entries: []tarEntry{
				{name: "data/a/b/up", typeflag: tar.TypeSymlink, linkname: "../.."},
				{name: "data/a/b/up/esc", typeflag: tar.TypeSymlink, linkname: "../../.."},
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archivePath := buildTestBackupArchive(t, tc.entries)

			if _, err := ValidateBackupForRestore(archivePath, "", "2026.1.0", true, false); err == nil {
				t.Fatalf("ValidateBackupForRestore succeeded; want error")
			}

			destDir := filepath.Join(t.TempDir(), "stage")
			meta := &ArchiveMeta{Compressed: true}
			if err := extractInnerArchiveToDir(archivePath, "homeassistant.tar.gz", meta, "", destDir); err == nil {
				t.Fatalf("extractInnerArchiveToDir succeeded; want error")
			}

			if _, err := os.Stat(outsideFile); !os.IsNotExist(err) {
				t.Fatalf("outside file %s was created!", outsideFile)
			}
		})
	}
}

func TestRestoreAllowsSafeRelativeSymlinkWithinData(t *testing.T) {
	archivePath := buildTestBackupArchive(t, []tarEntry{
		{name: "data/configuration.yaml", typeflag: tar.TypeReg, body: "homeassistant: {}\n"},
		{name: "data/sub/link.yaml", typeflag: tar.TypeSymlink, linkname: "../configuration.yaml"},
	})

	if _, err := ValidateBackupForRestore(archivePath, "", "2026.1.0", true, false); err != nil {
		t.Fatalf("ValidateBackupForRestore failed for safe symlink: %v", err)
	}

	destDir := filepath.Join(t.TempDir(), "stage")
	meta := &ArchiveMeta{Compressed: true}
	if err := extractInnerArchiveToDir(archivePath, "homeassistant.tar.gz", meta, "", destDir); err != nil {
		t.Fatalf("extractInnerArchiveToDir failed for safe symlink: %v", err)
	}

	got, err := os.Readlink(filepath.Join(destDir, "data", "sub", "link.yaml"))
	if err != nil {
		t.Fatalf("Readlink failed: %v", err)
	}
	if got != "../configuration.yaml" {
		t.Fatalf("symlink target = %q, want %q", got, "../configuration.yaml")
	}
}

func TestRestoreRejectsDecompressionBomb(t *testing.T) {
	origMaxBytes := securetar.MaxInnerTarBytes
	securetar.MaxInnerTarBytes = 64 << 10 // 64 KiB
	t.Cleanup(func() { securetar.MaxInnerTarBytes = origMaxBytes })

	// Highly compressible payload well over 64 KiB uncompressed.
	bombBody := strings.Repeat("A", 256<<10)
	archivePath := buildTestBackupArchive(t, []tarEntry{
		{name: "data/bomb.txt", typeflag: tar.TypeReg, body: bombBody},
	})

	if _, err := ValidateBackupForRestore(archivePath, "", "2026.1.0", true, false); !errors.Is(err, securetar.ErrArchiveTooLarge) {
		t.Fatalf("ValidateBackupForRestore err = %v, want %v", err, securetar.ErrArchiveTooLarge)
	}

	destDir := filepath.Join(t.TempDir(), "stage")
	meta := &ArchiveMeta{Compressed: true}
	if err := extractInnerArchiveToDir(archivePath, "homeassistant.tar.gz", meta, "", destDir); !errors.Is(err, securetar.ErrArchiveTooLarge) {
		t.Fatalf("extractInnerArchiveToDir err = %v, want %v", err, securetar.ErrArchiveTooLarge)
	}

	// Also verify ValidateInnerTar enforces the same cap.
	var innerBuf bytes.Buffer
	gz := gzip.NewWriter(&innerBuf)
	itw := tar.NewWriter(gz)
	if err := itw.WriteHeader(&tar.Header{Name: "data/bomb.txt", Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(bombBody))}); err != nil {
		t.Fatal(err)
	}
	if _, err := itw.Write([]byte(bombBody)); err != nil {
		t.Fatal(err)
	}
	_ = itw.Close()
	_ = gz.Close()
	if err := securetar.ValidateInnerTar(bytes.NewReader(innerBuf.Bytes()), int64(innerBuf.Len()), false, true, nil, false); !errors.Is(err, securetar.ErrArchiveTooLarge) {
		t.Fatalf("ValidateInnerTar err = %v, want %v", err, securetar.ErrArchiveTooLarge)
	}
}

func TestRestoreRejectsExcessiveEntries(t *testing.T) {
	origMaxEntries := securetar.MaxInnerTarEntries
	securetar.MaxInnerTarEntries = 5
	t.Cleanup(func() { securetar.MaxInnerTarEntries = origMaxEntries })

	entries := make([]tarEntry, 0, 8)
	for i := range 8 {
		entries = append(entries, tarEntry{
			name:     fmt.Sprintf("data/f%d.txt", i),
			typeflag: tar.TypeReg,
			body:     "ok",
		})
	}
	archivePath := buildTestBackupArchive(t, entries)

	if _, err := ValidateBackupForRestore(archivePath, "", "2026.1.0", true, false); !errors.Is(err, securetar.ErrArchiveTooLarge) {
		t.Fatalf("ValidateBackupForRestore err = %v, want %v", err, securetar.ErrArchiveTooLarge)
	}

	destDir := filepath.Join(t.TempDir(), "stage")
	meta := &ArchiveMeta{Compressed: true}
	if err := extractInnerArchiveToDir(archivePath, "homeassistant.tar.gz", meta, "", destDir); !errors.Is(err, securetar.ErrArchiveTooLarge) {
		t.Fatalf("extractInnerArchiveToDir err = %v, want %v", err, securetar.ErrArchiveTooLarge)
	}
}

func TestReadBackupJSONRejectsTraversalSlug(t *testing.T) {
	meta := ArchiveMeta{
		Slug: "../escape",
		Name: "Evil",
		Date: "2026-01-01T00:00:00Z",
	}
	metaJSON, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	if err := tw.WriteHeader(&tar.Header{
		Name: "backup.json",
		Mode: 0o644,
		Size: int64(len(metaJSON)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(metaJSON); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadBackupJSON(&buf); !errors.Is(err, ErrInvalidBackupFilename) {
		t.Fatalf("ReadBackupJSON err = %v, want %v", err, ErrInvalidBackupFilename)
	}
}

type captureRemoteAgent struct {
	id         string
	lastBackup AgentBackup
	lastBytes  []byte
}

func (a *captureRemoteAgent) Domain() string   { return "remote" }
func (a *captureRemoteAgent) Name() string     { return "Remote" }
func (a *captureRemoteAgent) UniqueID() string { return "remote" }
func (a *captureRemoteAgent) AgentID() string  { return a.id }
func (a *captureRemoteAgent) ListBackups(context.Context) ([]AgentBackup, error) {
	return nil, nil
}
func (a *captureRemoteAgent) GetBackup(context.Context, string) (AgentBackup, error) {
	return AgentBackup{}, ErrBackupNotFound
}
func (a *captureRemoteAgent) DownloadBackup(context.Context, string) (io.ReadCloser, error) {
	return nil, ErrBackupNotFound
}
func (a *captureRemoteAgent) UploadBackup(ctx context.Context, backup AgentBackup, openStream func(context.Context) (io.ReadCloser, error), _ ProgressCallback) error {
	rc, err := openStream(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		return err
	}
	a.lastBackup = backup
	a.lastBytes = b
	return nil
}
func (a *captureRemoteAgent) DeleteBackup(context.Context, string) error { return nil }

func TestCreateBackupPerAgentProtection(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("homeassistant:\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	h := core.New(core.Options{ConfigDir: dir})
	defer h.Stop(context.Background())

	nowFixed := time.Date(2026, 11, 23, 20, 15, 30, 0, time.UTC)
	m := NewManager(ManagerOptions{
		Hass:      h,
		ConfigDir: dir,
		HAVersion: "2026.10.2",
		Now:       func() time.Time { return nowFixed },
	})
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	remote := &captureRemoteAgent{id: "remote.s3"}
	m.RegisterAgent(remote)
	m.UpdateConfig(func(d *ConfigData) {
		d.Agents[LocalAgentID] = AgentConfig{Protected: false}
		d.Agents[remote.id] = AgentConfig{Protected: true}
	})

	cases := []struct {
		name           string
		withAuto       bool
		wantLocalProt  bool
		wantRemoteProt bool
	}{
		{
			name:           "manual backup with password protects all agents",
			withAuto:       false,
			wantLocalProt:  true,
			wantRemoteProt: true,
		},
		{
			name:           "automatic backup respects per-agent protection",
			withAuto:       true,
			wantLocalProt:  false,
			wantRemoteProt: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			remote.lastBackup = AgentBackup{}
			remote.lastBytes = nil

			mb, err := m.CreateBackup(context.Background(), CreateBackupParams{
				Name:                  tc.name,
				AgentIDs:              []string{LocalAgentID, remote.id},
				IncludeHomeAssistant:  true,
				Password:              "super-secret-pw",
				WithAutomaticSettings: tc.withAuto,
			})
			if err != nil {
				t.Fatalf("CreateBackup: %v", err)
			}
			if got := mb.Agents[LocalAgentID].Protected; got != tc.wantLocalProt {
				t.Fatalf("local agent protected = %v, want %v", got, tc.wantLocalProt)
			}
			if got := mb.Agents[remote.id].Protected; got != tc.wantRemoteProt {
				t.Fatalf("remote agent protected = %v, want %v", got, tc.wantRemoteProt)
			}
			if remote.lastBackup.Protected != tc.wantRemoteProt {
				t.Fatalf("uploaded remote backup.Protected = %v, want %v", remote.lastBackup.Protected, tc.wantRemoteProt)
			}
			meta, err := ReadBackupJSON(bytes.NewReader(remote.lastBytes))
			if err != nil {
				t.Fatalf("ReadBackupJSON(remote): %v", err)
			}
			if meta.Protected != tc.wantRemoteProt {
				t.Fatalf("remote backup.json protected = %v, want %v", meta.Protected, tc.wantRemoteProt)
			}
			localRC, err := m.Agents()[LocalAgentID].DownloadBackup(context.Background(), mb.BackupID)
			if err != nil {
				t.Fatalf("DownloadBackup(local): %v", err)
			}
			localMeta, err := ReadBackupJSON(localRC)
			_ = localRC.Close()
			if err != nil {
				t.Fatalf("ReadBackupJSON(local): %v", err)
			}
			if localMeta.Protected != tc.wantLocalProt {
				t.Fatalf("local backup.json protected = %v, want %v", localMeta.Protected, tc.wantLocalProt)
			}
		})
	}
}
