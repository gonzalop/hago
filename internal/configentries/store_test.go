package configentries

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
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

func TestMigrateConfigEntriesV1ToV1_5(t *testing.T) {
	raw := pyval.DictOf("entries", pyval.NewList(
		pyval.DictOf(
			"entry_id", "e1",
			"version", int64(1),
			"domain", "demo",
			"title", "Demo",
			"data", pyval.NewDict(),
			"source", "user",
			"system_options", pyval.DictOf("disable_new_entities", true),
		),
	))
	got, err := migrateConfigEntries(1, 1, raw)
	if err != nil {
		t.Fatalf("migrateConfigEntries: %v", err)
	}
	d, ok := got.(*pyval.Dict)
	if !ok {
		t.Fatalf("migrated data is %T, want *pyval.Dict", got)
	}
	entries := d.Value("entries").(*pyval.List)
	entry := entries.Items[0].(*pyval.Dict)
	if _, ok := entry.Value("subentries").(*pyval.List); !ok {
		t.Fatalf("subentries is %T, want *pyval.List", entry.Value("subentries"))
	}
	if entry.Value("pref_disable_new_entities") != true {
		t.Fatalf("pref_disable_new_entities = %v, want true", entry.Value("pref_disable_new_entities"))
	}
	if _, ok := entry.Value("discovery_keys").(*pyval.Dict); !ok {
		t.Fatalf("discovery_keys is %T, want *pyval.Dict", entry.Value("discovery_keys"))
	}
	if entry.Str("created_at") == "" || entry.Str("modified_at") == "" {
		t.Fatalf("expected created_at/modified_at timestamps")
	}
}
