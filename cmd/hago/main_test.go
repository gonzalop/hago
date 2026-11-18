package main

import (
	"os"
	"path/filepath"
	"testing"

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
