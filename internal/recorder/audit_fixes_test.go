package recorder

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestRecorderStartupRaces(t *testing.T) {
	dir := t.TempDir()
	r := New(Options{ConfigDir: dir})
	r.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.Stop(ctx)
	})

	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = r.SystemHealthInfo(context.Background())
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_ = r.DialectName()
		}
	}()
	go func() {
		defer wg.Done()
		for range 20 {
			_, _ = r.DatabaseUsage(context.Background())
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatal("recorder did not become ready")
	}
	wg.Wait()
}

func TestLockDatabaseCancelConcurrentUnlockNoPanic(t *testing.T) {
	dir := t.TempDir()
	r := New(Options{ConfigDir: dir})
	r.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.Stop(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatal("recorder did not become ready")
	}

	for range 20 {
		lctx, lcancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = r.LockDatabase(lctx)
		}()
		go func() {
			defer wg.Done()
			lcancel()
			r.UnlockDatabase()
		}()
		wg.Wait()
		r.UnlockDatabase()
	}
}

func TestUnserializableStateDoesNotCorruptPendingState(t *testing.T) {
	dir := t.TempDir()
	r := New(Options{ConfigDir: dir})
	r.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.Stop(ctx)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatal("recorder did not become ready")
	}

	now := time.Now().UTC()
	badAttrs := pyval.NewDict()
	_ = badAttrs.Set("bad", make(chan int))
	badState := &core.State{
		EntityID:    "sensor.bad",
		State:       "1",
		Attributes:  badAttrs,
		LastChanged: now,
		LastUpdated: now,
	}
	goodState := &core.State{
		EntityID:    "sensor.bad",
		State:       "2",
		Attributes:  pyval.DictOf("ok", true),
		LastChanged: now.Add(time.Second),
		LastUpdated: now.Add(time.Second),
	}

	r.q.put(&core.Event{
		Type:      core.EventStateChanged,
		Data:      pyval.DictOf("entity_id", "sensor.bad", "new_state", badState),
		TimeFired: now,
	})
	r.q.put(&core.Event{
		Type:      core.EventStateChanged,
		Data:      pyval.DictOf("entity_id", "sensor.bad", "old_state", badState, "new_state", goodState),
		TimeFired: now.Add(time.Second),
	})
	if !r.Flush(ctx) {
		t.Fatal("Flush timed out")
	}

	var count int
	if err := r.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM states WHERE metadata_id IS NULL OR attributes_id IS NULL").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("found %d states with NULL metadata_id or attributes_id", count)
	}
}
