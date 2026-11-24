package recorder

import (
	"context"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestLockUnlockDatabaseForBackup(t *testing.T) {
	dir := t.TempDir()
	bus := core.NewBus(nil, nil)
	r := New(Options{
		ConfigDir:      dir,
		CommitInterval: 1,
		Bus:            bus,
	})
	r.Start()
	defer r.Stop(context.Background())

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatal("recorder failed to become ready")
	}
	_ = bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)

	_ = bus.Fire(core.EventStateChanged, pyval.DictOf(
		"entity_id", "sensor.before",
		"new_state", &core.State{
			EntityID: "sensor.before",
			State:    "1",
		},
	), core.OriginLocal, nil)
	if !r.Flush(ctx) {
		t.Fatal("flush failed")
	}

	if err := r.LockDatabase(ctx); err != nil {
		t.Fatalf("LockDatabase: %v", err)
	}
	// Second lock while held should fail cleanly.
	if err := r.LockDatabase(ctx); err == nil {
		t.Fatal("expected error locking already locked database")
	}

	// Queue an event while locked — it must NOT be committed while lock is held.
	_ = bus.Fire(core.EventStateChanged, pyval.DictOf(
		"entity_id", "sensor.during",
		"new_state", &core.State{
			EntityID: "sensor.during",
			State:    "2",
		},
	), core.OriginLocal, nil)

	// Copy the checkpointed SQLite DB + WAL (matching backup copy) and open it
	// independently to verify consistency and that sensor.before is checkpointed
	// without sensor.during.
	copyDir := t.TempDir()
	for _, name := range []string{DefaultDBFile, DefaultDBFile + "-wal"} {
		src, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			if name == DefaultDBFile+"-wal" && os.IsNotExist(err) {
				continue
			}
			t.Fatal(err)
		}
		dst, err := os.Create(filepath.Join(copyDir, name))
		if err != nil {
			_ = src.Close()
			t.Fatal(err)
		}
		_, err = io.Copy(dst, src)
		_ = src.Close()
		_ = dst.Close()
		if err != nil {
			t.Fatal(err)
		}
	}

	snapDB, err := sql.Open("sqlite", sqliteDSN(filepath.Join(copyDir, DefaultDBFile)))
	if err != nil {
		t.Fatal(err)
	}
	var integrity string
	if err := snapDB.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		_ = snapDB.Close()
		t.Fatalf("integrity_check = %q err=%v", integrity, err)
	}
	var count int
	if err := snapDB.QueryRow("SELECT COUNT(*) FROM states_meta WHERE entity_id = 'sensor.before'").Scan(&count); err != nil || count != 1 {
		_ = snapDB.Close()
		t.Fatalf("snapshot missing sensor.before: count=%d err=%v", count, err)
	}
	if err := snapDB.QueryRow("SELECT COUNT(*) FROM states_meta WHERE entity_id = 'sensor.during'").Scan(&count); err != nil || count != 0 {
		_ = snapDB.Close()
		t.Fatalf("snapshot wrote while locked: count=%d err=%v", count, err)
	}
	_ = snapDB.Close()

	if !r.UnlockDatabase() {
		t.Fatal("UnlockDatabase returned false")
	}
	if r.UnlockDatabase() {
		t.Fatal("second UnlockDatabase should return false")
	}

	if !r.Flush(ctx) {
		t.Fatal("flush after unlock failed")
	}
	var afterCount int
	if err := r.db.QueryRow("SELECT COUNT(*) FROM states_meta WHERE entity_id = 'sensor.during'").Scan(&afterCount); err != nil || afterCount != 1 {
		t.Fatalf("sensor.during not written after unlock: count=%d err=%v", afterCount, err)
	}
}
