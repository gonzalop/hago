package recorder

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// TestWALBound checks that SQLite WAL growth past walLimit triggers
// PRAGMA wal_checkpoint(TRUNCATE) after a commit (decision D8).
func TestWALBound(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, DefaultDBFile)
	capture := &captureLog{}
	bus := core.NewBus(nil, slog.New(capture))
	states := core.NewStateMachine(bus, nil, slog.New(capture))

	r := New(Options{
		ConfigDir:      dir,
		CommitInterval: 5,
		Log:            slog.New(capture),
		Bus:            bus,
	})
	const limit = 32 * 1024
	r.walLimit = limit
	r.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	defer r.Stop(ctx)
	if !r.WaitReady(ctx) {
		t.Fatalf("recorder did not become ready: %v", capture.lines)
	}
	_ = bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)

	// Push more than limit bytes of unique attributes across commits.
	var sawTruncated bool
	for round := range 20 {
		for i := range 25 {
			id := fmt.Sprintf("sensor.wal_%d", i)
			attrs := pyval.DictOf("payload", fmt.Sprintf("%0200d-%d-%d", round, i, round*25+i))
			if err := states.Set(id, strconv.Itoa(round), attrs, core.SetOptions{}); err != nil {
				t.Fatal(err)
			}
		}
		if !r.Flush(ctx) {
			t.Fatal("flush failed")
		}
		fi, err := os.Stat(dbPath + "-wal")
		if err == nil && fi.Size() < limit {
			sawTruncated = true
		}
	}
	if !sawTruncated {
		fi, _ := os.Stat(dbPath + "-wal")
		t.Fatalf("WAL was never truncated below %d bytes (final=%v)", limit, fi)
	}
	r.Stop(ctx)
	if lines := capture.snapshot(); len(lines) != 0 {
		t.Errorf("unexpected logs: %v", lines)
	}
}

// TestSoak exercises 500 entities writing concurrently with active
// readers on SQLite (or HAGO_RECORDER_SOAK_URL) and verifies the writer
// queue and SQLite WAL stay bounded.
//
// In default unit runs it drives 500 entities for a short burst; set
// HAGO_RECORDER_SOAK=1h (and optionally HAGO_RECORDER_SOAK_URL) for the
// full 1-hour 500-entity 1 Hz Raspberry Pi soak measurement.
func TestSoak(t *testing.T) {
	const numEntities = 500
	soakDur := time.Duration(0)
	if raw := os.Getenv("HAGO_RECORDER_SOAK"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil {
			t.Fatalf("HAGO_RECORDER_SOAK=%q: %v", raw, err)
		}
		soakDur = d
	}

	dir := t.TempDir()
	dbURL := os.Getenv("HAGO_RECORDER_SOAK_URL")
	capture := &captureLog{}
	bus := core.NewBus(nil, slog.New(capture))
	states := core.NewStateMachine(bus, nil, slog.New(capture))

	r := New(Options{
		ConfigDir:      dir,
		URL:            dbURL,
		CommitInterval: 1,
		MaxRetries:     10,
		RetryWait:      3 * time.Second,
		Log:            slog.New(capture),
		Bus:            bus,
		EntityCount:    func() int { return states.Count() },
	})
	if soakDur == 0 {
		r.walLimit = 512 * 1024
	}
	r.Start()
	ctx, cancel := context.WithTimeout(context.Background(), soakDur+2*time.Minute)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatalf("recorder did not become ready: %v", capture.lines)
	}
	_ = bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)

	// Concurrent readers simulating history/UI polling while writes run.
	readStop := make(chan struct{})
	var readErrors atomic.Int64
	var readCount atomic.Int64
	var readers sync.WaitGroup
	for g := range 2 {
		readers.Add(1)
		go func(worker int) {
			defer readers.Done()
			for {
				select {
				case <-readStop:
					return
				default:
				}
				id := fmt.Sprintf("sensor.soak_%03d", (int(readCount.Load())+worker*17)%numEntities)
				_, err := r.StateChangesDuringPeriod(ctx, time.Now().Add(-time.Hour), time.Time{}, id, false, true, 50, true)
				if err != nil && ctx.Err() == nil {
					readErrors.Add(1)
				}
				readCount.Add(1)
				time.Sleep(10 * time.Millisecond)
			}
		}(g)
	}

	var maxQueue int
	trackQueue := func() {
		if q := r.QueueLen(); q > maxQueue {
			maxQueue = q
		}
	}

	var written int
	if soakDur == 0 {
		// Fast default soak: 5 rounds x 500 entities = 2,500 state writes.
		for round := range 5 {
			for i := range numEntities {
				id := fmt.Sprintf("sensor.soak_%03d", i)
				attrs := pyval.DictOf("unit_of_measurement", "W", "friendly_name", id)
				if err := states.Set(id, strconv.Itoa(round*1000+i), attrs, core.SetOptions{}); err != nil {
					t.Fatal(err)
				}
				written++
			}
			trackQueue()
			if !r.Flush(ctx) {
				t.Fatal("flush failed during short soak")
			}
		}
	} else {
		// Full 1 Hz soak across 500 entities for soakDur.
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		reportEvery := min(max(soakDur/12, 10*time.Second), 5*time.Minute)
		report := time.NewTicker(reportEvery)
		defer report.Stop()
		deadline := time.Now().Add(soakDur)
		for round := 0; time.Now().Before(deadline); round++ {
			select {
			case <-tick.C:
				for i := range numEntities {
					id := fmt.Sprintf("sensor.soak_%03d", i)
					attrs := pyval.DictOf("unit_of_measurement", "W", "friendly_name", id)
					if err := states.Set(id, strconv.Itoa(round*1000+i), attrs, core.SetOptions{}); err != nil {
						t.Fatal(err)
					}
					written++
				}
				trackQueue()
			case <-report.C:
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				var walBytes int64
				if fi, err := os.Stat(filepath.Join(dir, DefaultDBFile+"-wal")); err == nil {
					walBytes = fi.Size()
				}
				t.Logf("soak progress: written=%d reads=%d q=%d maxQ=%d wal=%d heapMB=%.1f",
					written, readCount.Load(), r.QueueLen(), maxQueue, walBytes, float64(ms.HeapAlloc)/(1024*1024))
			}
		}
		if !r.Flush(ctx) {
			t.Fatal("final flush failed")
		}
	}

	close(readStop)
	readers.Wait()
	if err := readErrors.Load(); err != 0 {
		t.Fatalf("concurrent reader errors: %d", err)
	}
	if q := r.QueueLen(); q != 0 {
		t.Errorf("queue after flush = %d, want 0", q)
	}
	if maxQueue >= maxQueueBacklog {
		t.Errorf("maxQueue = %d exceeded backlog limit %d", maxQueue, maxQueueBacklog)
	}

	// Verify sample entities survived and match expected state count.
	for _, id := range []string{"sensor.soak_000", "sensor.soak_250", "sensor.soak_499"} {
		res, err := r.StateChangesDuringPeriod(ctx, time.Now().Add(-2*time.Hour), time.Time{}, id, false, false, 0, false)
		if err != nil {
			t.Fatalf("read %s: %v", id, err)
		}
		if len(res[id]) == 0 {
			t.Errorf("%s: got 0 recorded states", id)
		}
	}

	if dbURL == "" {
		if fi, err := os.Stat(filepath.Join(dir, DefaultDBFile+"-wal")); err == nil {
			limit := int64(defaultWALLimit)
			if soakDur == 0 {
				limit = 512 * 1024
			}
			// Allow one in-flight commit's margin above the checkpoint threshold.
			if fi.Size() > limit*4 {
				t.Errorf("WAL size %d grew well past limit %d", fi.Size(), limit)
			}
		}
	}

	r.Stop(ctx)
	if len(capture.lines) != 0 {
		t.Errorf("unexpected recorder logs: %v", capture.lines)
	}
}
