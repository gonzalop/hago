package recorder

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The golden (tools/golden/recorder_cases.py) records the pinned HA's
// recorder starting and stopping on a fresh database per scenario; the
// tests run hago's recorder through the same steps and compare the same
// snapshot: schema, bookkeeping rows, database files, recorder log lines
// and notifications.

type goldenFile struct {
	DDL       []string                              `json:"ddl"`
	Scenarios map[string]map[string]json.RawMessage `json:"scenarios"`
}

// goldenStep is one HA start/stop of a scenario.
type goldenStep struct {
	Setup         *bool                      `json:"setup"`
	Notifications map[string]json.RawMessage `json:"notifications"`
	Logs          [][3]string                `json:"logs"`
	Schema        json.RawMessage            `json:"schema"`
	Rows          json.RawMessage            `json:"rows"`
	Files         []string                   `json:"files"`
}

var (
	shapeRe   = regexp.MustCompile(`\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(\.\d+)?(\+\d\d:\d\d)?`)
	digitRe   = regexp.MustCompile(`\d`)
	alignedRe = regexp.MustCompile(`^.* \d\d:\d[05]:00(\.0+)?$`)
)

// shape is recorder_cases.shape: timestamps reduced to their shape.
func shape(s string) string {
	return shapeRe.ReplaceAllStringFunc(s, func(m string) string { return digitRe.ReplaceAllString(m, "n") })
}

// captureLog keeps the WARNING and up records, as recorder_cases.Capture.
type captureLog struct {
	mu    sync.Mutex
	lines [][3]string
	dir   string
}

func (c *captureLog) snapshot() [][3]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][3]string(nil), c.lines...)
}

func (c *captureLog) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (c *captureLog) Handle(_ context.Context, r slog.Record) error {
	logger := ""
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "logger" {
			logger = a.Value.String()
		}
		return true
	})
	level := "WARNING"
	if r.Level >= slog.LevelError {
		level = "ERROR"
	}
	msg := r.Message
	if c.dir != "" {
		msg = strings.ReplaceAll(msg, c.dir, "<config>")
	}
	c.mu.Lock()
	c.lines = append(c.lines, [3]string{level, logger, shape(msg)})
	c.mu.Unlock()
	return nil
}
func (c *captureLog) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *captureLog) WithGroup(string) slog.Handler      { return c }

// backend is recorder_cases.Backend for the hago side.
type backend interface {
	url() string
	reset(t *testing.T)
	db(t *testing.T) *sql.DB
	schema(t *testing.T) any
	files(t *testing.T) []string
	d() dialect
}

type sqliteBackend struct{ dir, path string }

func (b *sqliteBackend) url() string { return "sqlite:///" + b.path }
func (b *sqliteBackend) reset(t *testing.T) {
	t.Helper()
	entries, _ := os.ReadDir(b.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), DefaultDBFile) {
			if err := os.Remove(filepath.Join(b.dir, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
}
func (b *sqliteBackend) db(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteDSN(b.path))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	return db
}
func (b *sqliteBackend) d() dialect { return &sqliteDialect{path: b.path} }
func (b *sqliteBackend) schema(t *testing.T) any {
	t.Helper()
	db := b.db(t)
	defer func() { _ = db.Close() }()
	var master [][]any
	rows, err := db.Query("SELECT type, name, tbl_name, sql FROM sqlite_master ORDER BY type, name")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var typ, name, tbl string
		var stmt sql.NullString
		if err := rows.Scan(&typ, &name, &tbl, &stmt); err != nil {
			t.Fatal(err)
		}
		var s any
		if stmt.Valid {
			s = stmt.String
		}
		master = append(master, []any{typ, name, tbl, s})
	}
	_ = rows.Close()
	pragmas := map[string]any{}
	for _, p := range []string{"journal_mode", "page_size", "auto_vacuum", "user_version", "application_id", "encoding"} {
		var v any
		if err := db.QueryRow("PRAGMA " + p).Scan(&v); err != nil {
			t.Fatal(err)
		}
		pragmas[p] = v
	}
	return map[string]any{"master": master, "pragmas": pragmas}
}
func (b *sqliteBackend) files(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(b.dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), DefaultDBFile) {
			out = append(out, shape(e.Name()))
		}
	}
	slices.Sort(out)
	return out
}

// bookkeeping is Backend.bookkeeping.
func bookkeeping(t *testing.T, b backend) map[string]any {
	t.Helper()
	db := b.db(t)
	defer func() { _ = db.Close() }()
	d := b.d()
	cast := "TEXT"
	if d.name() == "mysql" {
		cast = "CHAR"
	}
	tables := []struct {
		name, order string
		cols        []string
	}{
		{"schema_changes", "change_id", []string{"change_id", "schema_version", "changed"}},
		{"statistics_runs", "run_id", []string{"run_id", "start"}},
		{"recorder_runs", "run_id", []string{"run_id", "start", "end", "closed_incorrect", "created"}},
		{"migration_changes", "migration_id", []string{"migration_id", "version"}},
	}
	isTime := map[string]bool{"changed": true, "start": true, "end": true, "created": true}
	out := map[string]any{}
	for _, tb := range tables {
		var sel []string
		for _, c := range tb.cols {
			if isTime[c] {
				sel = append(sel, "CAST("+d.quote(c)+" AS "+cast+")")
			} else {
				sel = append(sel, d.quote(c))
			}
		}
		rows, err := db.Query("SELECT " + strings.Join(sel, ", ") + " FROM " + tb.name + " ORDER BY " + tb.order)
		if err != nil {
			t.Fatal(err)
		}
		list := []any{}
		for rows.Next() {
			vals := make([]any, len(tb.cols))
			ptrs := make([]any, len(vals))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			row := map[string]any{}
			for i, c := range tb.cols {
				v := vals[i]
				if bs, ok := v.([]byte); ok {
					v = string(bs)
				}
				if s, ok := v.(string); ok && isTime[c] {
					row[c+"_aligned"] = alignedRe.MatchString(s)
					v = shape(s)
				}
				row[c] = v
			}
			list = append(list, row)
		}
		_ = rows.Close()
		out[tb.name] = list
	}
	// A run ended at startup ends where the next one starts.
	rows, err := db.Query(fmt.Sprintf("SELECT CAST(start AS %s), CAST(%s AS %s) FROM recorder_runs ORDER BY run_id", cast, d.quote("end"), cast))
	if err != nil {
		t.Fatal(err)
	}
	var runs [][2]sql.NullString
	for rows.Next() {
		var r [2]sql.NullString
		if err := rows.Scan(&r[0], &r[1]); err != nil {
			t.Fatal(err)
		}
		runs = append(runs, r)
	}
	_ = rows.Close()
	for i, row := range out["recorder_runs"].([]any) {
		var rel any
		if i+1 < len(runs) && runs[i][1].Valid {
			end, next := runs[i][1].String, runs[i+1][0].String
			switch {
			case end == next:
				rel = "eq"
			case end < next:
				rel = "lt"
			default:
				rel = "gt"
			}
		}
		row.(map[string]any)["end_vs_next_start"] = rel
	}
	return out
}

// runHago is run_ha for hago: start, wait until ready, stop.
func runHago(t *testing.T, b backend, capture *captureLog) map[string]any {
	t.Helper()
	notes := map[string]any{}
	var mu sync.Mutex
	r := New(Options{ConfigDir: filepath.Dir(b.url()), URL: b.url(), CommitInterval: 5, MaxRetries: 10, RetryWait: 3 * time.Second,
		Log: slog.New(capture), Notify: func(message, title string) {
			mu.Lock()
			notes["<random>"] = map[string]any{"title": title, "message": message}
			mu.Unlock()
		}})
	r.Start()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ok := r.WaitReady(ctx)
	r.Stop(ctx)
	return map[string]any{"setup": ok, "notifications": notes}
}

func canon(t *testing.T, v any) string {
	t.Helper()
	if raw, ok := v.(json.RawMessage); ok {
		var x any
		if err := json.Unmarshal(raw, &x); err != nil {
			t.Fatal(err)
		}
		v = x
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	// Round-trip so that Go and golden values (int64 vs float64) agree.
	var x any
	_ = json.Unmarshal(b, &x)
	b, _ = json.MarshalIndent(x, "", " ")
	return string(b)
}

// compareStep compares one hago step with HA's. The setup log line and
// the invalid_config notification are bootstrap's (see the bootstrap
// tests); here only the recorder's own are compared.
func compareStep(t *testing.T, step string, b backend, capture *captureLog, res map[string]any, raw json.RawMessage) {
	t.Helper()
	var want goldenStep
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if want.Setup != nil && res["setup"] != *want.Setup {
		t.Errorf("%s: setup = %v, want %v", step, res["setup"], *want.Setup)
	}
	wantNotes := map[string]json.RawMessage{}
	for k, v := range want.Notifications {
		if k != "invalid_config" {
			wantNotes[k] = v
		}
	}
	if got, w := canon(t, res["notifications"]), canon(t, wantNotes); got != w {
		t.Errorf("%s: notifications:\n got %s\nwant %s", step, got, w)
	}
	var wantLogs [][3]string
	for _, l := range want.Logs {
		if l[1] != "homeassistant.setup" {
			wantLogs = append(wantLogs, l)
		}
	}
	if !slices.Equal(capture.lines, wantLogs) {
		t.Errorf("%s: logs:\n got %q\nwant %q", step, capture.lines, wantLogs)
	}
	if got, w := canon(t, b.schema(t)), canon(t, want.Schema); got != w {
		t.Errorf("%s: schema:\n got %s\nwant %s", step, got, w)
	}
	if got, w := canon(t, bookkeeping(t, b)), canon(t, want.Rows); got != w {
		t.Errorf("%s: rows:\n got %s\nwant %s", step, got, w)
	}
	if got, w := b.files(t), want.Files; !slices.Equal(got, w) && !(len(got) == 0 && len(w) == 0) {
		t.Errorf("%s: files: got %q, want %q", step, got, w)
	}
}

func execSQL(t *testing.T, b backend, q string) {
	t.Helper()
	db := b.db(t)
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(q); err != nil {
		t.Fatal(err)
	}
}

// waitPeriod is recorder_cases.wait_period: crossing a 5-minute boundary
// between two starts adds statistics_runs rows in HA.
func waitPeriod() {
	now := time.Now()
	if s := now.Unix() % 300; s > 285 {
		time.Sleep(time.Duration(301-s) * time.Second)
	}
}

func replay(t *testing.T, b backend, g *goldenFile, names []string) {
	for _, name := range names {
		sc, ok := g.Scenarios[name]
		if !ok {
			t.Errorf("scenario %s not in the golden", name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			waitPeriod()
			b.reset(t)
			dir := ""
			if sb, ok := b.(*sqliteBackend); ok {
				dir = sb.dir
			}
			run := func(step string) {
				t.Helper()
				capture := &captureLog{dir: dir}
				res := runHago(t, b, capture)
				compareStep(t, step, b, capture, res, sc[step])
			}
			end := b.d().quote("end")
			switch name {
			case "fresh":
				run("first")
			case "reopen":
				run("first")
				run("second")
			case "unclean":
				run("first")
				execSQL(t, b, "UPDATE recorder_runs SET "+end+" = NULL")
				run("second")
			case "stale":
				run("first")
				old := sqlTime(time.Now().Add(-time.Hour))
				execSQL(t, b, "UPDATE recorder_runs SET "+end+" = '"+old+"', start = '"+old+"'")
				run("second")
			case "newer":
				run("first")
				execSQL(t, b, "INSERT INTO schema_changes (schema_version, changed) VALUES (54, '2030-01-01 00:00:00.000000')")
				run("second")
			case "older":
				run("first")
				execSQL(t, b, "UPDATE schema_changes SET schema_version = 52")
				// Both HA and hago migrate schema 52 -> 53.
				capture := &captureLog{dir: dir}
				res := runHago(t, b, capture)
				if res["setup"] != true {
					t.Errorf("older: hago failed to migrate schema 52 database: logs=%q", capture.lines)
				}
				// Verify schema_changes now ends at 53.
				bk := bookkeeping(t, b)
				scRows, _ := bk["schema_changes"].([]any)
				if len(scRows) != 2 {
					t.Errorf("older: expected 2 schema_changes rows (52, 53), got %v", scRows)
				} else if v := scRows[1].(map[string]any)["schema_version"]; v != int64(SchemaVersion) {
					t.Errorf("older: latest schema_version = %v, want %d", v, SchemaVersion)
				}
			case "corrupt":
				sb := b.(*sqliteBackend)
				if err := os.WriteFile(sb.path, []byte(strings.Repeat("this is not a sqlite database ", 200)), 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(sb.path+"-wal", []byte("not a wal either"), 0o644); err != nil {
					t.Fatal(err)
				}
				run("first")
			case "empty":
				sb := b.(*sqliteBackend)
				if err := os.WriteFile(sb.path, nil, 0o644); err != nil {
					t.Fatal(err)
				}
				run("first")
			default:
				t.Fatalf("unknown scenario %s", name)
			}
		})
	}
}

func loadGolden(t *testing.T, name string) *goldenFile {
	t.Helper()
	b, err := os.ReadFile("../../testdata/golden/recorder/" + name + ".json")
	if os.IsNotExist(err) {
		t.Skip("no golden " + name)
	}
	if err != nil {
		t.Fatal(err)
	}
	var g goldenFile
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	return &g
}

// checkDDL checks that the embedded schema is what HA executed.
func checkDDL(t *testing.T, g *goldenFile, d dialect) {
	t.Helper()
	var got []string
	for _, tb := range d.ddl() {
		got = append(got, tb.stmts...)
	}
	if !slices.Equal(got, g.DDL) {
		t.Errorf("embedded DDL differs from the golden's:\n got %q\nwant %q", got, g.DDL)
	}
}

func TestGoldenSQLite(t *testing.T) {
	g := loadGolden(t, "sqlite")
	checkDDL(t, g, &sqliteDialect{})
	dir := t.TempDir()
	b := &sqliteBackend{dir: dir, path: filepath.Join(dir, DefaultDBFile)}
	replay(t, b, g, []string{"fresh", "reopen", "unclean", "stale", "newer", "older", "corrupt", "empty"})
}
