// Command sqlitebench is a spike that exercises a Home Assistant recorder-like
// workload (schema version 53) through database/sql, so the same code can be
// benchmarked against several SQLite drivers selected by build tag.
package main

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"hash/fnv"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed schema_v53.sql
var schemaSQL string

const (
	schemaVersion = 53
	// Synthetic history written by "fill": 500 entities at 0.1 Hz each.
	fillRowInterval = 0.02
	eventEvery      = 50
)

// Per-connection pragmas, the same ones Home Assistant sets (recorder/util.py
// setup_connection_for_dialect) plus busy_timeout.
var connPragmas = []string{
	"PRAGMA busy_timeout = 5000",
	"PRAGMA cache_size = -16384",
	"PRAGMA synchronous = NORMAL",
	"PRAGMA foreign_keys = ON",
}

const (
	sqlInsState = `INSERT INTO states (state, last_changed_ts, last_reported_ts, last_updated_ts,
		old_state_id, attributes_id, origin_idx, context_id_bin, metadata_id)
		VALUES (?, NULL, NULL, ?, ?, ?, 0, ?, ?)`
	sqlSelAttr  = `SELECT attributes_id FROM state_attributes WHERE hash = ? AND shared_attrs = ?`
	sqlInsAttr  = `INSERT INTO state_attributes (hash, shared_attrs) VALUES (?, ?)`
	sqlInsEvent = `INSERT INTO events (origin_idx, time_fired_ts, data_id, context_id_bin, event_type_id)
		VALUES (0, ?, ?, ?, ?)`
	// History of one entity over a period (history_during_period, with attributes).
	sqlHistory = `SELECT s.state, s.last_updated_ts, s.last_changed_ts, sa.shared_attrs
		FROM states s LEFT JOIN state_attributes sa ON s.attributes_id = sa.attributes_id
		WHERE s.metadata_id = ? AND s.last_updated_ts > ? AND s.last_updated_ts < ?
		ORDER BY s.last_updated_ts`
	// Last state before a point in time for a set of entities (the shape of
	// HA's _get_start_time_state_for_entities_stmt_dependent_sub_query).
	sqlLastBefore = `SELECT s.metadata_id, s.state, s.last_updated_ts, sa.shared_attrs
		FROM states_meta m
		JOIN states s ON s.state_id = (
			SELECT state_id FROM states
			WHERE metadata_id = m.metadata_id AND last_updated_ts < ?
			ORDER BY last_updated_ts DESC LIMIT 1)
		LEFT JOIN state_attributes sa ON s.attributes_id = sa.attributes_id
		WHERE m.metadata_id IN (%s)`
	lastBeforeEntities = 100
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: sqlitebench fill|run|open|info [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "fill":
		err = cmdFill(os.Args[2:])
	case "run":
		err = cmdRun(os.Args[2:])
	case "open":
		err = cmdOpen(os.Args[2:])
	case "info":
		err = cmdInfo()
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func emit(v map[string]any) {
	v["driver"] = driverLabel
	b, _ := json.Marshal(v)
	fmt.Println(string(b))
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func percentile(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return 0
	}
	slices.Sort(d)
	return d[min(len(d)-1, int(float64(len(d))*p))]
}

// openConn returns a dedicated connection with the per-connection pragmas applied.
func openConn(ctx context.Context, db *sql.DB, readOnly bool) (*sql.Conn, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	pragmas := connPragmas
	if readOnly {
		pragmas = append(slices.Clone(pragmas), "PRAGMA query_only = ON")
	}
	for _, p := range pragmas {
		if _, err := conn.ExecContext(ctx, p); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	}
	return conn, nil
}

type writer struct {
	conn *sql.Conn
	rng  *rand.Rand

	insState, selAttr, insAttr, insEvent *sql.Stmt

	metaIDs   []int64 // states_meta ids, cached like HA's StatesMetaManager
	lastState []int64 // previous state_id per entity (old_state_id chain)
	attrID    []int64 // current attributes_id per entity (attributes cache hit)
	attrSeq   []int64

	eventTypeID, eventDataID int64
	newAttrFraction          float64
	rows                     int64
}

func openWriter(ctx context.Context, path string, entities int, newAttr float64) (*writer, *sql.DB, error) {
	db, err := sql.Open(driverName, "file:"+path)
	if err != nil {
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	conn, err := openConn(ctx, db, false)
	if err != nil {
		return nil, nil, err
	}
	var mode string
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&mode); err != nil {
		return nil, nil, fmt.Errorf("journal_mode: %w", err)
	}
	if !strings.EqualFold(mode, "wal") {
		return nil, nil, fmt.Errorf("journal_mode is %q, want wal", mode)
	}
	w := &writer{
		conn:            conn,
		rng:             rand.New(rand.NewPCG(1, uint64(time.Now().UnixNano()))),
		newAttrFraction: newAttr,
	}
	if err := w.initSchema(ctx, entities); err != nil {
		return nil, nil, err
	}
	for _, s := range []struct {
		dst **sql.Stmt
		q   string
	}{{&w.insState, sqlInsState}, {&w.selAttr, sqlSelAttr}, {&w.insAttr, sqlInsAttr}, {&w.insEvent, sqlInsEvent}} {
		if *s.dst, err = conn.PrepareContext(ctx, s.q); err != nil {
			return nil, nil, err
		}
	}
	return w, db, nil
}

func (w *writer) exec(ctx context.Context, q string, args ...any) error {
	_, err := w.conn.ExecContext(ctx, q, args...)
	return err
}

func (w *writer) initSchema(ctx context.Context, entities int) error {
	var n int
	err := w.conn.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name = 'states_meta'").Scan(&n)
	if err != nil {
		return err
	}
	if n == 0 {
		if err := w.exec(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		for stmt := range strings.SplitSeq(schemaSQL, ";\n") {
			if strings.TrimSpace(stmt) == "" {
				continue
			}
			if err := w.exec(ctx, stmt); err != nil {
				return fmt.Errorf("schema: %w", err)
			}
		}
		now := time.Now().UTC().Format("2006-01-02 15:04:05.000000")
		if err := w.exec(ctx, "INSERT INTO schema_changes (schema_version, changed) VALUES (?, ?)", schemaVersion, now); err != nil {
			return err
		}
		if err := w.exec(ctx, "INSERT INTO recorder_runs (start, closed_incorrect, created) VALUES (?, 0, ?)", now, now); err != nil {
			return err
		}
		for i := range entities {
			if err := w.exec(ctx, "INSERT INTO states_meta (entity_id) VALUES (?)", fmt.Sprintf("sensor.bench_%04d_temperature", i)); err != nil {
				return err
			}
		}
		if err := w.exec(ctx, "INSERT INTO event_types (event_type) VALUES ('call_service')"); err != nil {
			return err
		}
		if err := w.exec(ctx, "INSERT INTO event_data (hash, shared_data) VALUES (1, ?)",
			`{"domain":"light","service":"turn_on","service_data":{"entity_id":"light.kitchen"}}`); err != nil {
			return err
		}
		if err := w.exec(ctx, "COMMIT"); err != nil {
			return err
		}
	}
	rows, err := w.conn.QueryContext(ctx, "SELECT metadata_id FROM states_meta ORDER BY metadata_id")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		w.metaIDs = append(w.metaIDs, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	w.lastState = make([]int64, len(w.metaIDs))
	w.attrID = make([]int64, len(w.metaIDs))
	w.attrSeq = make([]int64, len(w.metaIDs))
	if err := w.conn.QueryRowContext(ctx, "SELECT event_type_id FROM event_types LIMIT 1").Scan(&w.eventTypeID); err != nil {
		return err
	}
	return w.conn.QueryRowContext(ctx, "SELECT data_id FROM event_data LIMIT 1").Scan(&w.eventDataID)
}

func (w *writer) contextID() []byte {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint64(b, w.rng.Uint64())
	binary.LittleEndian.PutUint64(b[8:], w.rng.Uint64())
	return b
}

// writeState records one state change the way HA's recorder does: resolve the
// (deduplicated) attributes row, then insert the state row chained to the
// entity's previous state.
func (w *writer) writeState(ctx context.Context, ts float64) error {
	e := w.rng.IntN(len(w.metaIDs))
	if w.attrID[e] == 0 || w.rng.Float64() < w.newAttrFraction {
		w.attrSeq[e]++
		attrs := fmt.Sprintf(`{"state_class":"measurement","unit_of_measurement":"°C","device_class":"temperature",`+
			`"friendly_name":"Bench sensor %d temperature","battery_level":%d,"seq":"%d-%d"}`,
			e, w.rng.IntN(100), w.rng.Uint32(), w.attrSeq[e])
		h := fnv.New32a()
		h.Write([]byte(attrs))
		hash := int64(h.Sum32())
		var id int64
		err := w.selAttr.QueryRowContext(ctx, hash, attrs).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			var res sql.Result
			if res, err = w.insAttr.ExecContext(ctx, hash, attrs); err == nil {
				id, err = res.LastInsertId()
			}
		}
		if err != nil {
			return fmt.Errorf("state_attributes: %w", err)
		}
		w.attrID[e] = id
	}
	var old any
	if w.lastState[e] != 0 {
		old = w.lastState[e]
	}
	state := strconv.FormatFloat(18+w.rng.Float64()*8, 'f', 2, 64)
	res, err := w.insState.ExecContext(ctx, state, ts, old, w.attrID[e], w.contextID(), w.metaIDs[e])
	if err != nil {
		return fmt.Errorf("states: %w", err)
	}
	if w.lastState[e], err = res.LastInsertId(); err != nil {
		return err
	}
	w.rows++
	if w.rows%eventEvery == 0 {
		if _, err := w.insEvent.ExecContext(ctx, ts, w.eventDataID, w.contextID(), w.eventTypeID); err != nil {
			return fmt.Errorf("events: %w", err)
		}
	}
	return nil
}

func (w *writer) maxTS(ctx context.Context) (float64, error) {
	var ts sql.NullFloat64
	err := w.conn.QueryRowContext(ctx, "SELECT max(last_updated_ts) FROM states").Scan(&ts)
	if !ts.Valid {
		return float64(time.Now().Unix()), err
	}
	return ts.Float64, err
}

func sqliteVersion(ctx context.Context, conn *sql.Conn) string {
	var v string
	_ = conn.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&v)
	return v
}

func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// cmdFill bulk-loads synthetic history until the database file reaches -size.
func cmdFill(args []string) error {
	fs := flag.NewFlagSet("fill", flag.ExitOnError)
	path := fs.String("db", "", "database path")
	sizeMiB := fs.Int64("size", 1024, "target database size in MiB")
	entities := fs.Int("entities", 500, "number of entities")
	newAttr := fs.Float64("new-attrs", 0.2, "fraction of writes needing a new state_attributes row")
	batch := fs.Int("batch", 25000, "state rows per transaction")
	fs.Parse(args)

	ctx := context.Background()
	w, db, err := openWriter(ctx, *path, *entities, *newAttr)
	if err != nil {
		return err
	}
	defer db.Close()
	ts, err := w.maxTS(ctx)
	if err != nil {
		return err
	}
	start := time.Now()
	for fileSize(*path) < *sizeMiB<<20 {
		if err := w.exec(ctx, "BEGIN IMMEDIATE"); err != nil {
			return err
		}
		for range *batch {
			ts += fillRowInterval
			if err := w.writeState(ctx, ts); err != nil {
				return err
			}
		}
		if err := w.exec(ctx, "COMMIT"); err != nil {
			return err
		}
	}
	elapsed := time.Since(start)
	if err := w.exec(ctx, "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		return err
	}
	emit(map[string]any{
		"cmd": "fill", "sqlite": sqliteVersion(ctx, w.conn), "rows": w.rows,
		"seconds": elapsed.Seconds(), "rows_per_s": float64(w.rows) / elapsed.Seconds(),
		"size_mib": fileSize(*path) >> 20, "history_hours": float64(w.rows) * fillRowInterval / 3600,
	})
	return nil
}

type readStats struct {
	mu       sync.Mutex
	history  []time.Duration
	last     []time.Duration
	histRows int64
	lastRows int64
	errs     int64
}

// reader alternates the two history queries on its own read-only connection.
func reader(ctx context.Context, db *sql.DB, seed uint64, metaIDs []int64, now func() float64, think time.Duration, st *readStats) error {
	conn, err := openConn(ctx, db, true)
	if err != nil {
		return err
	}
	defer conn.Close()
	hist, err := conn.PrepareContext(ctx, sqlHistory)
	if err != nil {
		return err
	}
	n := min(lastBeforeEntities, len(metaIDs))
	last, err := conn.PrepareContext(ctx, fmt.Sprintf(sqlLastBefore, strings.TrimSuffix(strings.Repeat("?,", n), ",")))
	if err != nil {
		return err
	}
	rng := rand.New(rand.NewPCG(2, seed))
	var (
		state, attrs sql.NullString
		upd, chg     sql.NullFloat64
		mid          int64
	)
	run := func(stmt *sql.Stmt, dst *[]time.Duration, count *int64, args []any, scan ...any) {
		t0 := time.Now()
		rows, err := stmt.QueryContext(ctx, args...)
		var got int64
		if err == nil {
			for rows.Next() {
				if err = rows.Scan(scan...); err != nil {
					break
				}
				got++
			}
			if err == nil {
				err = rows.Err()
			}
			rows.Close()
		}
		if ctx.Err() != nil {
			return
		}
		st.mu.Lock()
		defer st.mu.Unlock()
		if err != nil {
			st.errs++
			return
		}
		*dst = append(*dst, time.Since(t0))
		*count += got
	}
	args := make([]any, n+1)
	for ctx.Err() == nil {
		t := now()
		run(hist, &st.history, &st.histRows, []any{metaIDs[rng.IntN(len(metaIDs))], t - 86400, t}, &state, &upd, &chg, &attrs)
		time.Sleep(think)
		args[0] = t - rng.Float64()*86400
		for i, p := range rng.Perm(len(metaIDs))[:n] {
			args[i+1] = metaIDs[p]
		}
		run(last, &st.last, &st.lastRows, args, &mid, &state, &upd, &attrs)
		time.Sleep(think)
	}
	return nil
}

// cmdRun runs the single-writer workload for -duration with concurrent readers.
func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	path := fs.String("db", "", "database path")
	entities := fs.Int("entities", 500, "number of entities (new database only)")
	newAttr := fs.Float64("new-attrs", 0.2, "fraction of writes needing a new state_attributes row")
	rate := fs.Float64("rate", 500, "state rows per second; 0 means as fast as possible")
	commit := fs.Duration("commit", 5*time.Second, "commit interval")
	duration := fs.Duration("duration", 60*time.Second, "run time")
	readers := fs.Int("readers", 4, "concurrent reader connections")
	think := fs.Duration("think", 20*time.Millisecond, "reader pause between queries")
	fs.Parse(args)

	ctx := context.Background()
	w, db, err := openWriter(ctx, *path, *entities, *newAttr)
	if err != nil {
		return err
	}
	defer db.Close()
	baseTS, err := w.maxTS(ctx)
	if err != nil {
		return err
	}
	start := time.Now()
	now := func() float64 { return baseTS + time.Since(start).Seconds() }

	rdb, err := sql.Open(driverName, "file:"+*path)
	if err != nil {
		return err
	}
	defer rdb.Close()
	rdb.SetMaxOpenConns(*readers)
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg         sync.WaitGroup
		st         readStats
		readerFail atomic.Value
	)
	for i := range *readers {
		wg.Go(func() {
			if err := reader(rctx, rdb, uint64(i), w.metaIDs, now, *think, &st); err != nil && rctx.Err() == nil {
				readerFail.Store(err)
			}
		})
	}

	var (
		commits   []time.Duration
		busy      time.Duration
		maxWAL    int64
		maxBatch  int64
		batchRows int64
	)
	if err := w.exec(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	lastCommit := start
	for {
		elapsed := time.Since(start)
		if time.Since(lastCommit) >= *commit || elapsed >= *duration {
			maxWAL = max(maxWAL, fileSize(*path+"-wal"))
			t0 := time.Now()
			if err := w.exec(ctx, "COMMIT"); err != nil {
				return err
			}
			d := time.Since(t0)
			commits = append(commits, d)
			busy += d
			maxBatch = max(maxBatch, batchRows)
			batchRows = 0
			if elapsed >= *duration {
				break
			}
			if err := w.exec(ctx, "BEGIN IMMEDIATE"); err != nil {
				return err
			}
			lastCommit = time.Now()
		}
		due := int64(1000)
		if *rate > 0 {
			due = int64(elapsed.Seconds()**rate) - w.rows
		}
		if due <= 0 {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		t0 := time.Now()
		for range due {
			if err := w.writeState(ctx, now()); err != nil {
				return err
			}
		}
		busy += time.Since(t0)
		batchRows += due
	}
	elapsed := time.Since(start)
	cancel()
	wg.Wait()
	if err, ok := readerFail.Load().(error); ok {
		return fmt.Errorf("reader: %w", err)
	}
	insertBusy := busy
	for _, c := range commits {
		insertBusy -= c
	}
	emit(map[string]any{
		"cmd": "run", "sqlite": sqliteVersion(ctx, w.conn), "rate": *rate, "commit_s": commit.Seconds(),
		"seconds": elapsed.Seconds(), "rows": w.rows, "rows_per_s": float64(w.rows) / elapsed.Seconds(),
		"us_per_row":     float64(insertBusy.Microseconds()) / float64(w.rows),
		"writer_busy":    busy.Seconds() / elapsed.Seconds(),
		"max_batch_rows": maxBatch, "max_wal_mib": float64(maxWAL) / (1 << 20),
		"commits": len(commits), "commit_p50_ms": ms(percentile(commits, 0.50)),
		"commit_p99_ms": ms(percentile(commits, 0.99)), "commit_max_ms": ms(slices.Max(commits)),
		"readers": *readers, "read_errors": st.errs,
		"hist_n": len(st.history), "hist_rows_avg": st.histRows / int64(max(1, len(st.history))),
		"hist_p50_ms": ms(percentile(st.history, 0.50)), "hist_p99_ms": ms(percentile(st.history, 0.99)),
		"last_n": len(st.last), "last_rows_avg": st.lastRows / int64(max(1, len(st.last))),
		"last_p50_ms": ms(percentile(st.last, 0.50)), "last_p99_ms": ms(percentile(st.last, 0.99)),
	})
	return nil
}

// cmdOpen measures the time from sql.Open to the first answered queries, the
// way the recorder would start: pragmas, schema version check, newest state.
func cmdOpen(args []string) error {
	fs := flag.NewFlagSet("open", flag.ExitOnError)
	path := fs.String("db", "", "database path")
	cold := fs.Bool("evict", false, "drop the database from the page cache first")
	fs.Parse(args)
	if *cold {
		if err := evict(*path); err != nil {
			return fmt.Errorf("evict: %w", err)
		}
	}
	ctx := context.Background()
	t0 := time.Now()
	db, err := sql.Open(driverName, "file:"+*path)
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := openConn(ctx, db, false)
	if err != nil {
		return err
	}
	var (
		mode    string
		version int
		maxID   int64
	)
	if err := conn.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&mode); err != nil {
		return err
	}
	tConn := time.Since(t0)
	if err := conn.QueryRowContext(ctx, "SELECT schema_version FROM schema_changes ORDER BY change_id DESC LIMIT 1").Scan(&version); err != nil {
		return err
	}
	if err := conn.QueryRowContext(ctx, "SELECT max(state_id) FROM states").Scan(&maxID); err != nil {
		return err
	}
	tReady := time.Since(t0)
	emit(map[string]any{
		"cmd": "open", "sqlite": sqliteVersion(ctx, conn), "evicted": *cold, "size_mib": fileSize(*path) >> 20,
		"connect_ms": ms(tConn), "ready_ms": ms(tReady), "schema_version": version, "max_state_id": maxID,
	})
	return nil
}

// cmdInfo reports the bundled SQLite version and the features HA relies on.
func cmdInfo() error {
	ctx := context.Background()
	db, err := sql.Open(driverName, "file::memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	out := map[string]any{"cmd": "info", "sqlite": sqliteVersion(ctx, conn)}
	var opts []string
	rows, err := conn.QueryContext(ctx, "PRAGMA compile_options")
	if err != nil {
		return err
	}
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return err
		}
		opts = append(opts, o)
	}
	rows.Close()
	out["compile_options"] = opts
	for name, q := range map[string]string{
		"dbstat":    "SELECT count(*) FROM dbstat",
		"json":      `SELECT json_extract('{"a":1}', '$.a')`,
		"returning": "CREATE TEMP TABLE t (a); INSERT INTO t VALUES (1) RETURNING a",
		"math":      "SELECT floor(1.5)",
		"fts5":      "CREATE VIRTUAL TABLE temp.f USING fts5(a)",
	} {
		_, err := conn.ExecContext(ctx, q)
		out[name] = err == nil
	}
	emit(out)
	return nil
}
