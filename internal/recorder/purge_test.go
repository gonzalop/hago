package recorder

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// TestPurgeRunsAndStatistics covers what the writer goldens cannot set
// up: old recorder_runs (ended ones go, the open and current ones stay),
// statistics_runs (the newest is always kept) and short-term statistics.
func TestPurgeRunsAndStatistics(t *testing.T) {
	dir := t.TempDir()
	b := &sqliteBackend{dir: dir, path: filepath.Join(dir, DefaultDBFile)}
	capture := &captureLog{}
	now := time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)
	clock := core.NewManualClock(now)
	bus := core.NewBus(clock, nil)
	h := &writerHarness{t: t, b: b, o: writerOptions(t, b, nil, capture), clock: clock, bus: bus,
		states: core.NewStateMachine(bus, clock, nil), capture: capture}
	h.start()
	defer h.stop()
	old, recent := now.AddDate(0, 0, -20), now.AddDate(0, 0, -1)
	tv := h.r.d.timeValue
	db := b.db(t)
	defer func() { _ = db.Close() }()
	end := h.r.d.quote("end")
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{"DELETE FROM statistics_runs", nil},
		{"INSERT INTO recorder_runs (start, " + end + ", closed_incorrect, created) VALUES (?, ?, 0, ?)", []any{tv(old), tv(old), tv(old)}},
		{"INSERT INTO recorder_runs (start, " + end + ", closed_incorrect, created) VALUES (?, ?, 0, ?)", []any{tv(old), tv(recent), tv(old)}},
		{"INSERT INTO statistics_runs (start) VALUES (?)", []any{tv(old)}},
		{"INSERT INTO statistics_runs (start) VALUES (?)", []any{tv(old.Add(time.Hour))}},
		{"INSERT INTO statistics_short_term (start_ts) VALUES (?)", []any{ts(old)}},
		{"INSERT INTO statistics_short_term (start_ts) VALUES (?)", []any{ts(recent)}},
	} {
		if _, err := db.Exec(q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.svc.Call(context.Background(), Domain, "purge", pyval.DictOf("keep_days", int64(10)),
		core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		h.flush()
	}
	for q, want := range map[string]int{
		// The run of this start and the one that ended recently.
		"SELECT COUNT(*) FROM recorder_runs":                                                            2,
		"SELECT COUNT(*) FROM recorder_runs WHERE " + end + " IS NULL":                                  1,
		"SELECT COUNT(*) FROM statistics_runs":                                                          1,
		"SELECT COUNT(*) FROM statistics_runs WHERE run_id = (SELECT MAX(run_id) FROM statistics_runs)": 1,
		"SELECT COUNT(*) FROM statistics_short_term":                                                    1,
	} {
		var n int
		if err := db.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
	var start any
	if err := db.QueryRow("SELECT start FROM statistics_runs").Scan(&start); err != nil {
		t.Fatal(err)
	}
	if got, ok := parseSQLTime(start); !ok || !got.Equal(old.Add(time.Hour)) {
		t.Errorf("kept statistics run %v, want the newest", start)
	}
	if len(capture.lines) != 0 {
		t.Errorf("logs %q", capture.lines)
	}
}

func TestIsSecondSunday(t *testing.T) {
	for d, want := range map[string]bool{"2026-11-08": true, "2026-11-01": false, "2026-11-15": false,
		"2026-03-08": true, "2026-03-14": false, "2026-02-08": true, "2026-08-09": true} {
		day, _ := time.Parse("2006-01-02", d)
		if got := isSecondSunday(day); got != want {
			t.Errorf("%s: %v, want %v", d, got, want)
		}
	}
}
