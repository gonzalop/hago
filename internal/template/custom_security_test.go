package template

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCustomTemplatesLoadBlocksSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	secretPath := filepath.Join(outside, "secret.jinja")
	if err := os.WriteFile(secretPath, []byte("top-secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfgDir := t.TempDir()
	ctDir := filepath.Join(cfgDir, "custom_templates")
	if err := os.MkdirAll(ctDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ctDir, "good.jinja"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretPath, filepath.Join(ctDir, "escape.jinja")); err != nil {
		t.Fatal(err)
	}

	var ct CustomTemplates
	if err := ct.Load(cfgDir); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if src, ok := ct.Get("good.jinja"); !ok || src != "ok" {
		t.Fatalf("good.jinja = (%q, %v), want (\"ok\", true)", src, ok)
	}
	if src, ok := ct.Get("escape.jinja"); ok {
		t.Fatalf("escape.jinja should have been skipped, got %q", src)
	}
}
