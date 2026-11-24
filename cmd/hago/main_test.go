package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/migratecheck"
	"github.com/gonzalop/hago/internal/storage"
)

// TestDemoCheck runs the demo twice on one config dir (the second run
// restores state) and checks that every file it wrote reads back unchanged.
// tools/golden/interop.sh does the same against a real Home Assistant.
func TestDemoCheck(t *testing.T) {
	dir := t.TempDir()
	for range 2 {
		if err := runDemo(dir); err != nil {
			t.Fatal(err)
		}
	}
	for _, k := range checkedKeys {
		switch k {
		case "core.device_registry": // the demo has no config entry, hence no devices
			continue
		case "auth", "auth_provider.homeassistant": // nor users (no onboarding)
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, storage.Dir, k)); err != nil {
			t.Errorf("demo did not write %s: %v", k, err)
		}
	}
	if err := runCheck(dir); err != nil {
		t.Fatal(err)
	}
}

func TestRunMigrateCheckCLI(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("homeassistant:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if code := runMigrateCheck([]string{"-json", dir}, &out); code != 0 {
		t.Fatalf("runMigrateCheck(-json) = %d, want 0", code)
	}
	var rep migratecheck.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, out.String())
	}
	if rep.Summary.Status != "ready" {
		t.Fatalf("summary status = %q, want ready", rep.Summary.Status)
	}

	out.Reset()
	if code := runMigrateCheck([]string{dir}, &out); code != 0 {
		t.Fatalf("runMigrateCheck(text) = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "Summary: READY") {
		t.Fatalf("missing READY summary in:\n%s", out.String())
	}
}
