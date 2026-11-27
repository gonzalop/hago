// Package statstest replays the statistics goldens
// (testdata/golden/recorder/statistics*_<backend>.json, written by
// tools/golden/statistics_cases.py): sensor states set at given times, the
// statistics compiled for given periods (or the missing ones), and the
// queries and commands, with what HA answered. It is used by the tests of
// the sensor recorder platform and the recorder's websocket API.
package statstest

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
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
)

// Op is an operation of a case.
type Op struct {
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
	Msg        json.RawMessage   `json:"msg"`
}

type golden struct {
	Cases map[string]struct {
		Config  json.RawMessage   `json:"config"`
		Ops     []Op              `json:"ops"`
		Now     float64           `json:"now"`
		TZ      string            `json:"tz"`
		Results []json.RawMessage `json:"results"`
		Logs    [][3]string       `json:"logs"`
	} `json:"cases"`
}

// FloatTime is a timestamp as a time (microseconds).
func FloatTime(f float64) time.Time {
	sec, frac := math.Modf(f)
	return time.Unix(int64(sec), int64(math.Round(frac*1e6))*1000).UTC()
}

var timeShape = regexp.MustCompile(`\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(\.\d+)?(\+\d\d:\d\d)?`)
var digit = regexp.MustCompile(`\d`)

// loggerSensorRecorder is the sensor recorder platform's logger.
const loggerSensorRecorder = "homeassistant.components.sensor.recorder"

// statsLog keeps the recorder's and energy's WARNING and up and the sensor
// recorder's INFO and up, timestamps reduced to their shape (recorder_cases.shape).
type statsLog struct {
	mu    sync.Mutex
	lines [][3]string
}

func (c *statsLog) Enabled(context.Context, slog.Level) bool { return true }
func (c *statsLog) WithAttrs(as []slog.Attr) slog.Handler {
	for _, a := range as {
		if a.Key == "logger" {
			return &withLogger{c, a.Value.String()}
		}
	}
	return c
}
func (c *statsLog) WithGroup(string) slog.Handler { return c }
func (c *statsLog) Handle(_ context.Context, r slog.Record) error {
	logger := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			logger = a.Value.String()
		}
		return true
	})
	c.add(r, logger)
	return nil
}

func (c *statsLog) add(r slog.Record, logger string) {
	keep := (r.Level >= slog.LevelWarn && (strings.HasPrefix(logger, "homeassistant.components.recorder") ||
		strings.HasPrefix(logger, "homeassistant.components.energy"))) ||
		(r.Level >= slog.LevelInfo && logger == loggerSensorRecorder)
	if !keep {
		return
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
}

// withLogger is the handler of a logger made With("logger", name).
type withLogger struct {
	c      *statsLog
	logger string
}

func (w *withLogger) Enabled(context.Context, slog.Level) bool { return true }
func (w *withLogger) WithAttrs(as []slog.Attr) slog.Handler    { return w.c.WithAttrs(as) }
func (w *withLogger) WithGroup(string) slog.Handler            { return w }
func (w *withLogger) Handle(_ context.Context, r slog.Record) error {
	logger := w.logger
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			logger = a.Value.String()
		}
		return true
	})
	w.c.add(r, logger)
	return nil
}

// Backend is the database a case runs on.
type Backend interface {
	// url is a fresh database's URL.
	url(t *testing.T) string
	// open is a second connection to the case's database.
	open(t *testing.T) *sql.DB
	// dir is the config dir HA's default database would be in.
	dir() string
}

type sqliteBackend struct{ path string }

func (b *sqliteBackend) url(t *testing.T) string {
	b.path = filepath.Join(t.TempDir(), recorder.DefaultDBFile)
	return "sqlite:///" + b.path
}

func (b *sqliteBackend) open(t *testing.T) *sql.DB {
	db, err := sql.Open("sqlite", b.path)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func (b *sqliteBackend) dir() string { return filepath.Dir(b.path) }

// mariadbBackend uses a database per golden: the packages replaying them
// run their tests in parallel.
type mariadbBackend struct{ server, db string }

func (b mariadbBackend) cfg(t *testing.T) *mysql.Config {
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

func (b mariadbBackend) url(t *testing.T) string {
	db, err := sql.Open("mysql", b.cfg(t).FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []string{"DROP DATABASE IF EXISTS " + b.db,
		"CREATE DATABASE " + b.db + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return strings.TrimRight(b.server, "/") + "/" + b.db + "?charset=utf8mb4"
}

func (b mariadbBackend) open(t *testing.T) *sql.DB {
	cfg := b.cfg(t)
	cfg.DBName = b.db
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func (b mariadbBackend) dir() string { return "" }

// Backends are the backends to replay on: SQLite, and MariaDB when
// HAGO_MARIADB_URL names a throwaway server.
func backend(t *testing.T, name, prefix string) Backend {
	if name == "sqlite" {
		return &sqliteBackend{}
	}
	s := os.Getenv("HAGO_MARIADB_URL")
	if s == "" {
		t.Skip("HAGO_MARIADB_URL not set (a throwaway MariaDB server, mysql://root:pw@127.0.0.1:3306)")
	}
	return mariadbBackend{server: s, db: "hago_golden_" + prefix}
}

// Env is a running case.
type Env struct {
	T   *testing.T
	H   *core.Hass
	R   *recorder.Recorder
	Log *slog.Logger
	Ctx context.Context
	// Flush waits for what the recorder has queued.
	Flush func()
}

// Hooks are what a test adds to the replay.
type Hooks struct {
	// Platforms registers the recorder platforms (before Start).
	Platforms func(e *Env)
	// Ready runs once the recorder is ready.
	Ready func(e *Env)
	// Op runs an operation the replay does not know (ok false: unknown).
	Op func(e *Env, op Op) (result any, ok bool)
	// NoResult reports whether an operation the hooks run has no result.
	NoResult func(op Op) bool
	// Normalize rewrites a result (HA's and hago's) before they are
	// compared.
	Normalize func(op Op, v any) any
}

func repoRoot() string {
	_, file, _, _ := runtime.Caller(0)
	return filepath.Join(filepath.Dir(file), "..", "..", "..")
}

// noResult are the operations without a result.
func noResult(h Hooks, op Op) bool {
	switch op.Op {
	case "set", "commit", "compile", "missing", "missing_again":
		return true
	}
	return h.NoResult != nil && h.NoResult(op)
}

// Replay replays testdata/golden/recorder/<prefix>_<backend>.json.
func Replay(t *testing.T, prefix, backendName string, newHooks func(*testing.T) Hooks) {
	raw, err := os.ReadFile(filepath.Join(repoRoot(), "testdata", "golden", "recorder", prefix+"_"+backendName+".json"))
	if err != nil {
		t.Skipf("no golden: %v", err)
	}
	b := backend(t, backendName, prefix)
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	for cname, c := range g.Cases {
		t.Run(cname, func(t *testing.T) {
			cb := b
			if backendName == "sqlite" {
				t.Parallel()
				cb = &sqliteBackend{}
			}
			h := newHooks(t)
			circ := circular(t, h, c.Ops, c.Results)
			results, logs := run(t, cb, h, c.Config, c.Ops, c.Now, c.TZ)
			if len(results) != len(c.Results) {
				t.Fatalf("%d results, want %d", len(results), len(c.Results))
			}
			qi := 0
			for _, op := range c.Ops {
				if noResult(h, op) {
					continue
				}
				var want any
				if err := json.Unmarshal(c.Results[qi], &want); err != nil {
					t.Fatal(err)
				}
				// statistic_during_period of a circular statistic.
				var msg struct {
					StatisticID string `json:"statistic_id"`
				}
				_ = json.Unmarshal(op.Msg, &msg)
				got := results[qi]
				if h.Normalize != nil {
					got, want = h.Normalize(op, got), h.Normalize(op, want)
				}
				if diff := circ.diff("", got, want, circ.ids[msg.StatisticID]); diff != "" {
					what := op.Period + " " + fmt.Sprint(op.IDs) + " " + op.ID
					if len(op.Msg) > 0 {
						what = string(op.Msg)
					}
					t.Errorf("op %d %s %s: %s", qi, op.Op, what, diff)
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

func circular(t *testing.T, h Hooks, ops []Op, results []json.RawMessage) circularIDs {
	c := circularIDs{ids: map[string]bool{}, meta: map[float64]bool{}}
	qi := 0
	for _, op := range ops {
		if noResult(h, op) {
			continue
		}
		switch op.Op {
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

// ToAny is v through JSON.
func ToAny(t *testing.T, v any) any {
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
	return ToAny(t, d)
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
	return ToAny(t, map[string]any{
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

func run(t *testing.T, b Backend, h Hooks, config json.RawMessage, ops []Op, now float64, tz string) ([]any, [][3]string) {
	t.Helper()
	capture := &statsLog{}
	log := slog.New(capture)
	clock := core.NewManualClock(FloatTime(now))
	hass := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clock, Log: log})
	loc, err := time.LoadLocation(tz)
	if err != nil {
		t.Fatal(err)
	}
	hass.SetTimeZone(loc)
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
		Now: hass.Now, Bus: hass.Bus, State: hass.States.Get, TimeZone: hass.TimeZone, ConfigDir: b.dir()}))
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	env := &Env{T: t, H: hass, R: r, Log: log, Ctx: ctx}
	env.Flush = func() {
		if !r.Flush(ctx) {
			t.Fatal("flush")
		}
		hass.BlockTillDone()
	}
	if h.Platforms != nil {
		h.Platforms(env)
	}
	r.Start()
	defer r.Stop(context.Background())
	if !r.WaitReady(ctx) {
		t.Fatalf("recorder not ready: %q", capture.lines)
	}
	_ = hass.Bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)
	if h.Ready != nil {
		h.Ready(env)
	}
	db := b.open(t)
	defer func() { _ = db.Close() }()

	var mu sync.Mutex
	events := []any{}
	for _, typ := range []string{recorder.EventRecorder5MinStatisticsGenerated, recorder.EventRecorderHourlyStatisticsGenerated} {
		if _, err := hass.Bus.Listen(typ, func(e *core.Event) {
			mu.Lock()
			events = append(events, e.Type)
			mu.Unlock()
		}, nil); err != nil {
			t.Fatal(err)
		}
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
			if err := hass.States.Set(op.EntityID, op.State, attrs, core.SetOptions{Time: FloatTime(op.Time)}); err != nil {
				t.Fatal(err)
			}
		case "commit":
			env.Flush()
		case "compile":
			r.AdhocStatistics(FloatTime(op.Start))
			env.Flush()
		case "missing":
			env.Flush()
			start := FloatTime(op.Start).Format("2006-01-02 15:04:05.000000")
			for _, q := range []string{"DELETE FROM statistics_runs", "INSERT INTO statistics_runs (start) VALUES ('" + start + "')"} {
				if _, err := db.Exec(q); err != nil {
					t.Fatal(err)
				}
			}
			r.CompileMissingStatistics()
			env.Flush()
		case "missing_again":
			r.CompileMissingStatistics()
			env.Flush()
		case "tables":
			env.Flush()
			results = append(results, dumpTables(t, db))
		case "events":
			env.Flush()
			mu.Lock()
			results = append(results, ToAny(t, events))
			events = []any{}
			mu.Unlock()
		case "period":
			var end time.Time
			if op.End != nil {
				end = FloatTime(*op.End)
			}
			_, res, err := r.StatisticsDuringPeriod(ctx, FloatTime(op.Start), end, op.IDs, op.Period, op.Units,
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
			results = append(results, ToAny(t, out))
		default:
			var res any
			ok := false
			if h.Op != nil {
				res, ok = h.Op(env, op)
			}
			if !ok {
				t.Fatalf("op %q", op.Op)
			}
			if !noResult(h, op) {
				results = append(results, res)
			}
		}
	}
	env.Flush()
	capture.mu.Lock()
	defer capture.mu.Unlock()
	return results, capture.lines
}
