package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
