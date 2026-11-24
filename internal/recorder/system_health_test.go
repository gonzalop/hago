package recorder

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

func TestRecorderSystemHealthInfo(t *testing.T) {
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
		t.Fatal("recorder failed to become ready")
	}

	info, err := r.SystemHealthInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	eng, _ := info.GetStr("database_engine")
	if eng != "sqlite" {
		t.Fatalf("database_engine = %v, want sqlite", eng)
	}
	ver, _ := info.GetStr("database_version")
	if pyval.Str(ver) == "" {
		t.Fatalf("expected non-empty database_version, got %v", info)
	}
	sz, _ := info.GetStr("estimated_db_size")
	if pyval.Str(sz) == "" {
		t.Fatalf("expected non-empty estimated_db_size, got %v", info)
	}
	oldest, ok := info.GetStr("oldest_recorder_run")
	if !ok {
		t.Fatalf("missing oldest_recorder_run: %v", info)
	}
	if _, ok := oldest.(time.Time); !ok {
		t.Fatalf("oldest_recorder_run type = %T, want time.Time", oldest)
	}
	cur, ok := info.GetStr("current_recorder_run")
	if !ok {
		t.Fatalf("missing current_recorder_run: %v", info)
	}
	if _, ok := cur.(time.Time); !ok {
		t.Fatalf("current_recorder_run type = %T, want time.Time", cur)
	}
}
