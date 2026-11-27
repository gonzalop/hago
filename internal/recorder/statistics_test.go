package recorder

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

type stubStatsPlatform struct {
	mu          sync.Mutex
	results     func(start time.Time) []StatisticResult
	issuesCalls int
	seenMeta    map[string]bool
}

func (p *stubStatsPlatform) CompileStatistics(s *Session, start, _ time.Time) (*PlatformCompiledStatistics, error) {
	p.mu.Lock()
	fn := p.results
	p.mu.Unlock()
	if fn == nil {
		return &PlatformCompiledStatistics{}, nil
	}
	stats := fn(start)
	ids := make([]string, 0, len(stats))
	for _, st := range stats {
		ids = append(ids, st.Meta.StatisticID)
	}
	cur, err := s.Metadata(ids)
	if err != nil {
		return nil, err
	}
	return &PlatformCompiledStatistics{Stats: stats, CurrentMetadata: cur}, nil
}

func (p *stubStatsPlatform) ValidateStatistics(context.Context) (*pyval.Dict, error) {
	return pyval.NewDict(), nil
}

func (p *stubStatsPlatform) UpdateStatisticsIssues(s *Session) error {
	meta, err := s.MetadataBySource(Domain)
	if err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.issuesCalls++
	if p.seenMeta == nil {
		p.seenMeta = map[string]bool{}
	}
	for id := range meta {
		p.seenMeta[id] = true
	}
	return nil
}

func startRunningRecorder(t *testing.T, bus *core.Bus) (*Recorder, *captureLog) {
	t.Helper()
	capture := &captureLog{}
	path := filepath.Join(t.TempDir(), DefaultDBFile)
	r := New(Options{
		URL: "sqlite:///" + path,
		Bus: bus,
		Log: slog.New(capture),
	})
	r.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatalf("recorder not ready; logs=%q", capture.lines)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer stopCancel()
		r.Stop(stopCtx)
	})
	return r, capture
}

func TestPeriodicStatisticsIssuesRefresh(t *testing.T) {
	r, _ := startRunningRecorder(t, nil)
	mean := 21.5
	plat := &stubStatsPlatform{
		results: func(start time.Time) []StatisticResult {
			return []StatisticResult{{
				Meta: StatisticMetaData{
					StatisticID: "sensor.temp",
					Source:      Domain,
					MeanType:    MeanArithmetic,
				},
				Stat: StatisticData{Start: start, Mean: &mean},
			}}
		},
	}
	r.RegisterPlatform("sensor", plat)

	base := time.Date(2030, 1, 1, 10, 0, 0, 0, time.UTC)

	// Minute 45: should compile without refreshing issues.
	if !r.compileStatistics(base.Add(45*time.Minute), false) {
		t.Fatal("compile at minute 45 failed")
	}
	if plat.issuesCalls != 0 {
		t.Fatalf("issuesCalls at minute 45 = %d, want 0", plat.issuesCalls)
	}

	// Minute 50: should refresh issues inside the same session and see metadata.
	if !r.compileStatistics(base.Add(50*time.Minute), false) {
		t.Fatal("compile at minute 50 failed")
	}
	if plat.issuesCalls != 1 {
		t.Fatalf("issuesCalls at minute 50 = %d, want 1", plat.issuesCalls)
	}
	if !plat.seenMeta["sensor.temp"] {
		t.Fatalf("minute 50 issue refresh did not see sensor.temp metadata: %v", plat.seenMeta)
	}

	// Minute 55: should compile hourly stats without refreshing issues again.
	if !r.compileStatistics(base.Add(55*time.Minute), false) {
		t.Fatal("compile at minute 55 failed")
	}
	if plat.issuesCalls != 1 {
		t.Fatalf("issuesCalls at minute 55 = %d, want 1", plat.issuesCalls)
	}

	// Direct UpdateStatisticsIssues call (WS path) also works via Session.
	if err := r.UpdateStatisticsIssues(context.Background()); err != nil {
		t.Fatalf("UpdateStatisticsIssues: %v", err)
	}
	if plat.issuesCalls != 2 {
		t.Fatalf("issuesCalls after direct call = %d, want 2", plat.issuesCalls)
	}
}

func TestDuplicateStatisticsRowFiltered(t *testing.T) {
	bus := core.NewBus(nil, nil)
	var fired int
	_, _ = bus.Listen(EventRecorder5MinStatisticsGenerated, func(_ *core.Event) { fired++ }, nil)

	r, capture := startRunningRecorder(t, bus)
	mean := 10.0
	plat := &stubStatsPlatform{
		results: func(start time.Time) []StatisticResult {
			res := StatisticResult{
				Meta: StatisticMetaData{
					StatisticID: "sensor.dup",
					Source:      Domain,
					MeanType:    MeanArithmetic,
				},
				Stat: StatisticData{Start: start, Mean: &mean},
			}
			// Two identical rows for the same (metadata_id, start_ts) violate
			// ix_statistics_short_term_statistic_id_start_ts.
			return []StatisticResult{res, res}
		},
	}
	r.RegisterPlatform("sensor", plat)

	period := time.Date(2030, 1, 1, 11, 5, 0, 0, time.UTC)
	if !r.compileStatistics(period, true) {
		t.Fatal("compileStatistics returned false (retry) on duplicate row; want true")
	}
	if fired != 0 {
		t.Fatalf("5-min statistics event fired %d times on rolled-back duplicate; want 0", fired)
	}

	var gotWarn, gotErr bool
	for _, l := range capture.lines {
		if l[0] == "WARNING" && strings.Contains(l[2], "Blocked attempt to insert duplicated statistic rows") {
			gotWarn = true
		}
		if l[0] == "ERROR" {
			gotErr = true
			t.Errorf("unexpected error log: %q", l)
		}
	}
	if !gotWarn {
		t.Fatalf("missing duplicate-row warning in logs: %q", capture.lines)
	}
	if gotErr {
		t.Fatal("duplicate row should warn, not log an error")
	}

	// Verify MySQL error 1062 detection without needing a live MySQL server.
	rMySQL := &Recorder{d: &mysqlDialect{}}
	if !rMySQL.isUniqueConstraintError(&mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}) {
		t.Fatal("MySQL 1062 not recognized as unique constraint error")
	}
	if rMySQL.isUniqueConstraintError(&mysql.MySQLError{Number: 1205, Message: "Lock wait timeout"}) {
		t.Fatal("MySQL 1205 wrongly recognized as unique constraint error")
	}
}
