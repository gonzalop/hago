package configentries

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

func TestEntityRegistryUpdatedNilChangesDoesNotPanic(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	m := New(h, Options{Store: storage.Options{}})
	reg := registry.New(h, registry.Options{ConfigEntries: m})
	m.env.Registries = reg
	h.Start()
	m.setupDeviceCleanup()

	// Must not panic when action=="update" has missing or non-dict "changes".
	_ = h.Bus.Fire(registry.EventEntityRegistryUpdated, pyval.DictOf("action", "update"), core.OriginLocal, nil)
	_ = h.Bus.Fire(registry.EventEntityRegistryUpdated, pyval.DictOf("action", "update", "changes", "bad"), core.OriginLocal, nil)
}

func TestConcurrentAddAndRemoveSubentryAtomic(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	m := New(h, Options{Store: storage.Options{}})
	m.Load()
	e, err := m.Add(context.Background(), NewEntry{Domain: "demo", Title: "Demo", Data: pyval.NewDict()})
	if err != nil {
		t.Fatal(err)
	}

	const n = 20
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func(i int) {
			defer wg.Done()
			uid := fmt.Sprintf("u-%d", i)
			if _, err := m.AddSubentry(e, Subentry{Type: "item", Title: uid, UniqueID: &uid, Data: pyval.NewDict()}); err != nil {
				t.Errorf("AddSubentry(%d): %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if got := len(e.Subentries()); got != n {
		t.Fatalf("len(Subentries) = %d, want %d (lost update)", got, n)
	}

	// Concurrently remove half of them.
	subs := e.Subentries()
	wg.Add(n / 2)
	for i := range n / 2 {
		go func(id string) {
			defer wg.Done()
			if _, err := m.RemoveSubentry(e, id); err != nil {
				t.Errorf("RemoveSubentry(%s): %v", id, err)
			}
		}(subs[i].ID)
	}
	wg.Wait()
	if got := len(e.Subentries()); got != n/2 {
		t.Fatalf("len(Subentries) after remove = %d, want %d", got, n/2)
	}
}
