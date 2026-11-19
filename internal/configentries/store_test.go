package configentries

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/storage"
)

// TestStoreRoundTrip loads a core.config_entries written by the pinned
// Home Assistant and saves it again: the file must not change.
// HAGO_CONFIG_ENTRIES names another file to check (a real install's).
func TestStoreRoundTrip(t *testing.T) {
	src := "../../testdata/golden/storage/pinned/.storage/" + StorageKey
	if p := os.Getenv("HAGO_CONFIG_ENTRIES"); p != "" {
		src = p
	}
	want, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, storage.Dir, StorageKey)
	if err := os.WriteFile(path, want, 0o600); err != nil {
		t.Fatal(err)
	}
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})
	m := New(h, Options{Store: storage.Options{AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } }}})
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	if len(m.EntryIDs()) == 0 {
		t.Fatal("no entries loaded")
	}
	m.scheduleSave()
	if err := m.Flush(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		i := 0
		for i < len(got) && i < len(want) && got[i] == want[i] {
			i++
		}
		lo := max(0, i-200)
		t.Fatalf("saved file differs at byte %d:\n got …%s\nwant …%s", i, got[lo:min(len(got), i+200)], want[lo:min(len(want), i+200)])
	}
}
