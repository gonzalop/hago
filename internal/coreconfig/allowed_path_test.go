package coreconfig

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/core"
)

func TestIsAllowedPathBlocksSymlinkEscapes(t *testing.T) {
	dir := t.TempDir()
	allowed := filepath.Join(dir, "www")
	outside := filepath.Join(dir, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	// Symlinked directory pointing outside allowed dir.
	if err := os.Symlink(outside, filepath.Join(allowed, "escape")); err != nil {
		t.Fatal(err)
	}
	// Dangling symlink pointing outside allowed dir.
	if err := os.Symlink(filepath.Join(outside, "nonexistent.txt"), filepath.Join(allowed, "dangling.txt")); err != nil {
		t.Fatal(err)
	}

	h := core.New(core.Options{ConfigDir: dir})
	cfg := New(h, Options{})

	if !cfg.IsAllowedPath(filepath.Join(allowed, "newdir", "snap.jpg")) {
		t.Fatal("expected normal nested nonexistent path inside www to be allowed")
	}
	if cfg.IsAllowedPath(filepath.Join(allowed, "escape", "sub", "snap.jpg")) {
		t.Fatal("expected nonexistent path through symlinked dir escaping www to be rejected")
	}
	if cfg.IsAllowedPath(filepath.Join(allowed, "dangling.txt")) {
		t.Fatal("expected dangling symlink escaping www to be rejected")
	}
}
