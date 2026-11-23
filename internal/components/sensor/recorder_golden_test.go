package sensor

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
)

// testdata/golden/recorder/statistics_<backend>.json is written by
// tools/golden/statistics_cases.py (run.sh statistics): sensor states set
// at given times, the statistics compiled for given periods (or the
// missing ones), and the statistics queries, with what HA answered.

type statsOp struct {
	Op         string            `json:"op"`
	EntityID   string            `json:"entity_id"`
	State      string            `json:"state"`
	Attributes json.RawMessage   `json:"attributes"`
	Time       float64           `json:"time"`
	Start      float64           `json:"start"`
	End        *float64          `json:"end"`
	IDs        []string          `json:"ids"`
	Period     string            `json:"period"`
	Units      map[string]string `json:"units"`
	Types      []string          `json:"types"`
	N          int               `json:"n"`
	ID         string            `json:"id"`
	Convert    bool              `json:"convert"`
	Short      bool              `json:"short"`
	Type       *string           `json:"type"`
}

type statsGolden struct {
	Cases map[string]struct {
		Config  json.RawMessage   `json:"config"`
		Ops     []statsOp         `json:"ops"`
		Now     float64           `json:"now"`
		TZ      string            `json:"tz"`
		Results []json.RawMessage `json:"results"`
		Logs    [][3]string       `json:"logs"`
	} `json:"cases"`
}

func floatTime(f float64) time.Time {
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(math.Round(frac*1e6))*1000).UTC()
}

var timeShape = regexp.MustCompile(`\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(\.\d+)?(\+\d\d:\d\d)?`)
var digit = regexp.MustCompile(`\d`)

// statsLog keeps the recorder's WARNING and up and the sensor recorder's
// INFO and up, timestamps reduced to their shape (recorder_cases.shape).
type statsLog struct {
	mu    sync.Mutex
	lines [][3]string
}

func (c *statsLog) Enabled(context.Context, slog.Level) bool { return true }
func (c *statsLog) WithAttrs([]slog.Attr) slog.Handler       { return c }
func (c *statsLog) WithGroup(string) slog.Handler            { return c }
func (c *statsLog) Handle(_ context.Context, r slog.Record) error {
	logger := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			logger = a.Value.String()
		}
		return true
	})
	keep := (r.Level >= slog.LevelWarn && strings.HasPrefix(logger, "homeassistant.components.recorder")) ||
		(r.Level >= slog.LevelInfo && logger == loggerRecorder)
	if !keep {
		return nil
	}
	level := "WARNING"
	switch {
	case r.Level >= slog.LevelError:
		level = "ERROR"
	case r.Level < slog.LevelWarn:
		level = "INFO"
	}
	msg := timeShape.ReplaceAllStringFunc(r.Message, func(s string) string { return digit.ReplaceAllString(s, "n") })
	c.mu.Lock()
	c.lines = append(c.lines, [3]string{level, logger, msg})
	c.mu.Unlock()
	return nil
}

type statsBackend interface {
	url(t *testing.T) string
	// open is a second connection to the case's database.
	open(t *testing.T) *sql.DB
}

type sqliteStats struct{ path string }

func (b *sqliteStats) url(t *testing.T) string {
	b.path = filepath.Join(t.TempDir(), recorder.DefaultDBFile)
	return "sqlite:///" + b.path
}

func (b *sqliteStats) open(t *testing.T) *sql.DB {
	db, err := sql.Open("sqlite", b.path)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

type mariadbStats struct{ server string }

const mariadbStatsDB = "hago_golden_statistics"

func (b mariadbStats) cfg(t *testing.T) *mysql.Config {
	u, err := url.Parse(b.server)
	if err != nil {
		t.Fatal(err)
	}
	cfg := mysql.NewConfig()
	cfg.User = u.User.Username()
	cfg.Passwd, _ = u.User.Password()
	cfg.Net, cfg.Addr = "tcp", u.Host
	return cfg
}

func (b mariadbStats) url(t *testing.T) string {
	db, err := sql.Open("mysql", b.cfg(t).FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []string{"DROP DATABASE IF EXISTS " + mariadbStatsDB,
		"CREATE DATABASE " + mariadbStatsDB + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return strings.TrimRight(b.server, "/") + "/" + mariadbStatsDB + "?charset=utf8mb4"
}

func (b mariadbStats) open(t *testing.T) *sql.DB {
	cfg := b.cfg(t)
	cfg.DBName = mariadbStatsDB
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestGoldenStatisticsSQLite(t *testing.T) { replayStats(t, &sqliteStats{}, "sqlite") }

func TestGoldenStatisticsMariaDB(t *testing.T) {
	s := os.Getenv("HAGO_MARIADB_URL")
	if s == "" {
		t.Skip("HAGO_MARIADB_URL not set (a throwaway MariaDB server, mysql://root:pw@127.0.0.1:3306)")
	}
	replayStats(t, mariadbStats{server: s}, "mariadb")
}

func replayStats(t *testing.T, b statsBackend, name string) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "golden", "recorder", "statistics_"+name+".json"))
	if err != nil {
		t.Skipf("no golden: %v", err)
	}
	var g statsGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	for cname, c := range g.Cases {
		t.Run(cname, func(t *testing.T) {
			circ := circular(t, c.Ops, c.Results)
			results, logs := runStatsCase(t, b, c.Config, c.Ops, c.Now, c.TZ)
			if len(results) != len(c.Results) {
				t.Fatalf("%d results, want %d", len(results), len(c.Results))
			}
			qi := 0
			for _, op := range c.Ops {
				switch op.Op {
				case "set", "commit", "compile", "missing", "missing_again":
					continue
				}
				var want any
				if err := json.Unmarshal(c.Results[qi], &want); err != nil {
					t.Fatal(err)
				}
				if diff := circ.diff("", results[qi], want, false); diff != "" {
					t.Errorf("op %d %s %s %v %s: %s", qi, op.Op, op.Period, op.IDs, op.ID, diff)
				}
				qi++
			}
			if !reflect.DeepEqual(logs, c.Logs) {
				gl, _ := json.MarshalIndent(logs, "", " ")
				wl, _ := json.MarshalIndent(c.Logs, "", " ")
				t.Errorf("logs:\n got %s\nwant %s", gl, wl)
			}
		})
	}
}

// circularIDs are the statistics with a circular mean, by statistic id
// and metadata id (from the golden's tables): their means are sums of
// sines and cosines, whose last bits differ between Go's math and the C
// library HA and SQLite use (between glibc and musl too).
type circularIDs struct {
	ids  map[string]bool
	meta map[float64]bool
}

func circular(t *testing.T, ops []statsOp, results []json.RawMessage) circularIDs {
	c := circularIDs{ids: map[string]bool{}, meta: map[float64]bool{}}
	qi := 0
	for _, op := range ops {
		switch op.Op {
		case "set", "commit", "compile", "missing", "missing_again":
			continue
		case "tables":
			var tables struct {
				Meta [][]any `json:"statistics_meta"`
			}
			if err := json.Unmarshal(results[qi], &tables); err != nil {
				t.Fatal(err)
			}
			for _, m := range tables.Meta {
				if m[8] == float64(recorder.MeanCircular) {
					c.ids[m[1].(string)] = true
					c.meta[m[0].(float64)] = true
				}
			}
		}
		qi++
	}
	return c
}

// ulps is the distance between two floats in units in the last place.
func ulps(a, b float64) uint64 {
	x, y := int64(math.Float64bits(a)), int64(math.Float64bits(b))
	if (x < 0) != (y < 0) {
		return math.MaxUint64
	}
	if x > y {
		return uint64(x - y)
	}
	return uint64(y - x)
}

// diff is where got and want differ ("" when equal); loose allows a few
// ulps (under a circular statistic).
func (c circularIDs) diff(path string, got, want any, loose bool) string {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			return fmt.Sprintf("%s: got %v, want %v", path, got, want)
		}
		for k := range w {
			if _, ok := g[k]; !ok {
				return fmt.Sprintf("%s: missing %s", path, k)
			}
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				return fmt.Sprintf("%s: extra %s = %v", path, k, g[k])
			}
			if d := c.diff(path+"."+k, g[k], w[k], loose || c.ids[k]); d != "" {
				return d
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			gb, _ := json.Marshal(got)
			wb, _ := json.Marshal(want)
			return fmt.Sprintf("%s: got %s, want %s", path, gb, wb)
		}
		// A statistics row: [id, metadata_id, …].
		row := len(w) == 10 && (strings.HasSuffix(path, "]")) && c.meta[asFloat(w[1])]
		for i := range w {
			if d := c.diff(fmt.Sprintf("%s[%d]", path, i), g[i], w[i], loose || row); d != "" {
				return d
			}
		}
	case float64:
		if g, ok := got.(float64); ok && (g == w || loose && ulps(g, w) <= 16) {
			return ""
		}
		return fmt.Sprintf("%s: got %v, want %v", path, got, want)
	default:
		if !reflect.DeepEqual(got, want) {
			return fmt.Sprintf("%s: got %v, want %v", path, got, want)
		}
	}
	return ""
}

func asFloat(v any) float64 {
	f, _ := v.(float64)
	return f
}

// toAny is v through JSON.
func toAny(t *testing.T, v any) any {
	t.Helper()
	var b []byte
	var err error
	if d, ok := v.(*pyval.Dict); ok {
		b, err = pyval.Orjson(d)
	} else {
		b, err = json.Marshal(v)
	}
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func rowsResult(t *testing.T, res map[string][]recorder.StatisticsRow) any {
	d := pyval.NewDict()
	for id, rows := range res {
		l := pyval.NewList()
		for i := range rows {
			l.Items = append(l.Items, rows[i].Dict())
		}
		_ = d.Set(id, l)
	}
	return toAny(t, d)
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func dumpTables(t *testing.T, db *sql.DB) any {
	t.Helper()
	query := func(q string, conv func([]any) []any) []any {
		rows, err := db.Query(q)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		cols, _ := rows.Columns()
		out := []any{}
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for i, v := range vals {
				if b, ok := v.([]byte); ok {
					vals[i] = string(b)
				}
			}
			if conv != nil {
				vals = conv(vals)
			}
			out = append(out, vals)
		}
		return out
	}
	num := func(v any) any {
		switch x := v.(type) {
		case string:
			var f float64
			if _, err := fmt.Sscan(x, &f); err == nil {
				return f
			}
		case int64:
			return float64(x)
		}
		return v
	}
	nums := func(vals []any) []any {
		for i := range vals {
			vals[i] = num(vals[i])
		}
		return vals
	}
	cols := "id, metadata_id, start_ts, mean, mean_weight, min, max, last_reset_ts, state, sum"
	return toAny(t, map[string]any{
		"statistics_meta": query("SELECT id, statistic_id, source, unit_of_measurement, unit_class, has_mean, has_sum, "+
			"name, mean_type FROM statistics_meta ORDER BY id", func(v []any) []any {
			for _, i := range []int{0, 5, 6, 8} {
				v[i] = num(v[i])
			}
			return v
		}),
		"statistics_short_term": query("SELECT "+cols+" FROM statistics_short_term ORDER BY id", nums),
		"statistics":            query("SELECT "+cols+" FROM statistics ORDER BY id", nums),
		"statistics_runs": query("SELECT run_id, start FROM statistics_runs ORDER BY run_id", func(v []any) []any {
			var tm time.Time
			switch x := v[1].(type) {
			case time.Time:
				tm = x
			case string:
				var err error
				if tm, err = time.Parse("2006-01-02 15:04:05.999999", x); err != nil {
					t.Fatal(err)
				}
			}
			return []any{num(v[0]), float64(tm.UnixMicro()) / 1e6}
		}),
	})
}

func runStatsCase(t *testing.T, b statsBackend, config json.RawMessage, ops []statsOp, now float64, tz string) ([]any, [][3]string) {
	t.Helper()
	capture := &statsLog{}
	log := slog.New(capture)
	clock := core.NewManualClock(floatTime(now))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clock, Log: log})
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	h.SetTimeZone(loc)
	conf := pyval.NewDict()
	if len(config) > 0 {
		v, err := pyval.FromJSON(config)
		if err != nil {
			t.Fatal(err)
		}
		conf = v.(*pyval.Dict)
	}
	_ = conf.Set("db_url", b.url(t))
	sec, err := recorder.ConfigSchema(func(string) {}, func(any) string { return "" })(pyval.DictOf(recorder.Domain, conf))
	if err != nil {
		t.Fatal(err)
	}
	r := recorder.New(recorder.OptionsFromConfig(sec.(*pyval.Dict), recorder.Options{RetryWait: time.Second, Log: log,
		Now: h.Now, Bus: h.Bus, State: h.States.Get, TimeZone: h.TimeZone}))
	r.RegisterPlatform(Domain, NewRecorderPlatform(h, r, log, nil))
	r.Start()
	defer r.Stop(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if !r.WaitReady(ctx) {
		t.Fatalf("recorder not ready: %q", capture.lines)
	}
	_ = h.Bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)
	db := b.open(t)
	defer func() { _ = db.Close() }()

	var mu sync.Mutex
	events := []any{}
	for _, typ := range []string{recorder.EventRecorder5MinStatisticsGenerated, recorder.EventRecorderHourlyStatisticsGenerated} {
		if _, err := h.Bus.Listen(typ, func(e *core.Event) {
			mu.Lock()
			events = append(events, e.Type)
			mu.Unlock()
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	flush := func() {
		if !r.Flush(ctx) {
			t.Fatal("flush")
		}
		h.BlockTillDone()
	}
	var results []any
	for _, op := range ops {
		switch op.Op {
		case "set":
			var attrs *pyval.Dict
			if len(op.Attributes) > 0 {
				v, err := pyval.FromJSON(op.Attributes)
				if err != nil {
					t.Fatal(err)
				}
				attrs, _ = v.(*pyval.Dict)
			}
			if err := h.States.Set(op.EntityID, op.State, attrs, core.SetOptions{Time: floatTime(op.Time)}); err != nil {
				t.Fatal(err)
			}
		case "commit":
			flush()
		case "compile":
			r.AdhocStatistics(floatTime(op.Start))
			flush()
		case "missing":
			flush()
			start := floatTime(op.Start).Format("2006-01-02 15:04:05.000000")
			for _, q := range []string{"DELETE FROM statistics_runs", "INSERT INTO statistics_runs (start) VALUES ('" + start + "')"} {
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			r.CompileMissingStatistics()
			flush()
		case "missing_again":
			r.CompileMissingStatistics()
			flush()
		case "tables":
			flush()
			results = append(results, dumpTables(t, db))
		case "events":
			flush()
			mu.Lock()
			results = append(results, toAny(t, events))
			events = []any{}
			mu.Unlock()
		case "period":
			var end time.Time
			if op.End != nil {
				end = floatTime(*op.End)
			}
			_, res, err := r.StatisticsDuringPeriod(ctx, floatTime(op.Start), end, op.IDs, op.Period, op.Units,
				recorder.ParseTypes(op.Types))
			if err != nil {
				t.Fatal(err)
			}
			results = append(results, rowsResult(t, res))
		case "last":
			res, err := r.LastStatistics(ctx, op.N, op.ID, op.Convert, op.Short, recorder.ParseTypes(op.Types))
			if err != nil {
				t.Fatal(err)
			}
			results = append(results, rowsResult(t, res))
		case "latest":
			res, err := r.LatestShortTermStatistics(ctx, op.IDs, recorder.ParseTypes(op.Types))
			if err != nil {
				t.Fatal(err)
			}
			results = append(results, rowsResult(t, res))
		case "meta":
			typ := ""
			if op.Type != nil {
				typ = *op.Type
			}
			res, err := r.Metadata(ctx, op.IDs, typ, nil)
			if err != nil {
				t.Fatal(err)
			}
			out := map[string]any{}
			for id, m := range res {
				out[id] = []any{m.ID, map[string]any{"has_mean": m.Meta.MeanType == recorder.MeanArithmetic,
					"mean_type": int(m.Meta.MeanType), "has_sum": m.Meta.HasSum, "name": strOrNil(m.Meta.Name),
					"source": m.Meta.Source, "statistic_id": m.Meta.StatisticID, "unit_of_measurement": strOrNil(m.Meta.Unit),
					"unit_class": strOrNil(m.Meta.UnitClass)}}
			}
			results = append(results, toAny(t, out))
		default:
			t.Fatalf("op %q", op.Op)
		}
	}
	flush()
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return results, capture.lines
}
