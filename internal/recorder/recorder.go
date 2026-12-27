// Package recorder is HA's recorder: it keeps history in a SQLite or
// MariaDB/MySQL database with the pinned release's schema (version 53),
// so that the database can be shared with Home Assistant.
//
// Like HA's recorder thread, one goroutine owns the database: it connects
// (retrying), creates or checks the schema, records the run in
// recorder_runs, writes the events and states the bus listener queues
// (writer.go), compiles the statistics (statistics.go), and closes the run
// at shutdown.
package recorder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entityfilter"
)

// Domain is the integration domain.
const Domain = "recorder"

// DefaultDBFile is DEFAULT_DB_FILE.
const DefaultDBFile = "home-assistant_v2.db"

const (
	loggerCore           = "homeassistant.components.recorder.core"
	loggerUtil           = "homeassistant.components.recorder.util"
	loggerPurge          = "homeassistant.components.recorder.purge"
	loggerRepack         = "homeassistant.components.recorder.repack"
	loggerMigration      = "homeassistant.components.recorder.migration"
	loggerDBSchema       = "homeassistant.components.recorder.db_schema"
	loggerEntityRegistry = "homeassistant.components.recorder.entity_registry"
	loggerStatisticsMeta = "homeassistant.components.recorder.table_managers.statistics_meta"
	loggerInit           = "homeassistant.components.recorder"
)

// Options configure a Recorder (the recorder YAML section, see Config).
type Options struct {
	// ConfigDir holds the default database.
	ConfigDir string
	// URL is db_url; "" is the default SQLite file in ConfigDir.
	URL string
	// CommitInterval is commit_interval in seconds (0: commit every
	// event, with synchronous=FULL on SQLite).
	CommitInterval int
	// MaxRetries and RetryWait are db_max_retries and db_retry_wait.
	MaxRetries int
	RetryWait  time.Duration
	Log        *slog.Logger
	// Now replaces the clock (tests).
	Now func() time.Time
	// Notify creates a persistent notification with a random id.
	Notify func(message, title string)
	// Bus is the bus whose events are recorded (nil: none).
	Bus *core.Bus
	// EntityFilter is the include/exclude filter (nil: every entity).
	EntityFilter func(entityID string) bool
	// FilterConfig is the include/exclude lists EntityFilter is made of
	// (the logbook merges them with its own).
	FilterConfig entityfilter.Config
	// ExcludeEventTypes is exclude.event_types.
	ExcludeEventTypes []string
	// EntityCount is the number of states; the caches grow with it.
	EntityCount func() int
	// AutoPurge, AutoRepack and KeepDays are auto_purge, auto_repack and
	// purge_keep_days.
	AutoPurge, AutoRepack bool
	KeepDays              int
	// Nightly runs fn every day at 04:12 local time until cancel
	// (async_track_time_change); nil: never.
	Nightly func(fn func(now time.Time)) (cancel func())
	// FiveMinute runs fn at 10 s past every fifth minute (UTC) until
	// cancel (async_track_utc_time_change); nil: never, and no
	// statistics are compiled.
	FiveMinute func(fn func(now time.Time)) (cancel func())
	// State returns the current state of an entity (nil: none); the
	// statistics are shown in the unit of their state.
	State func(entityID string) *core.State
	// TimeZone is the instance's time zone (nil: UTC), for the daily and
	// longer statistics periods.
	TimeZone func() *time.Location
}

// Recorder is the recorder instance (core.Recorder).
type Recorder struct {
	o   Options
	log *slog.Logger
	url string
	d   dialect
	db  *sql.DB
	// sqlitePath is the database file when it is a SQLite file.
	sqlitePath string
	// walLimit is the WAL byte threshold before wal_checkpoint(TRUNCATE);
	// 0 defaults to defaultWALLimit (64 MiB).
	walLimit int64

	// recordingStart is RecorderRunsManager.recording_start.
	recordingStart time.Time
	runID          int64

	q           *taskQueue
	w           *writer
	plat        platforms
	unlisten    []func()
	listenMu    sync.Mutex
	hassStarted chan struct{}
	startedOnce sync.Once
	stopping    chan struct{}
	stopOnce    sync.Once
	// disabled is the negation of Recorder.enabled (set_enable).
	disabled atomic.Bool
	// migrationInProgress / migrationIsLive track active schema migration state.
	migrationInProgress atomic.Bool
	migrationIsLive     atomic.Bool
	// dbMu guards db for the readers outside the recorder goroutine (the
	// history queries); the recorder goroutine is the only writer.
	dbMu sync.RWMutex
	// lockMu guards lockTask for backup database write locking.
	lockMu   sync.Mutex
	lockTask *databaseLockTask
	// oldest is StatesManager.oldest_ts (nil: none).
	oldestMu sync.Mutex
	oldest   *float64

	ctx    context.Context
	cancel context.CancelFunc
	ready  chan struct{}
	ok     bool
	done   chan struct{}
	once   sync.Once
}

// New returns a stopped recorder.
func New(o Options) *Recorder {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.MaxRetries == 0 {
		o.MaxRetries = 10
	}
	r := &Recorder{o: o, log: o.Log, url: o.URL, ready: make(chan struct{}), done: make(chan struct{}),
		q: newTaskQueue(), hassStarted: make(chan struct{}), stopping: make(chan struct{})}
	if r.url == "" {
		r.url = DefaultURL(o.ConfigDir)
	}
	r.recordingStart = r.now()
	r.ctx, r.cancel = context.WithCancel(context.Background())
	return r
}

// DefaultURL is get_default_url.
func DefaultURL(configDir string) string {
	p, err := filepath.Abs(filepath.Join(configDir, DefaultDBFile))
	if err != nil {
		p = filepath.Join(configDir, DefaultDBFile)
	}
	return "sqlite:///" + p
}

func (r *Recorder) now() time.Time { return r.o.Now().UTC().Truncate(time.Microsecond) }

// DialectName is the database's SQLAlchemy dialect ("sqlite", "mysql"),
// "" before the connection is set up.
func (r *Recorder) DialectName() string {
	r.dbMu.RLock()
	d := r.d
	r.dbMu.RUnlock()
	if d == nil {
		return ""
	}
	return d.name()
}

// Start starts listening to the bus (async_initialize) and the recorder
// goroutine.
func (r *Recorder) Start() {
	r.listen()
	go r.run()
}

// WaitReady waits for the database to be ready (async_db_ready): false
// when the recorder could not start.
func (r *Recorder) WaitReady(ctx context.Context) bool {
	select {
	case <-r.ready:
		return r.ok
	case <-ctx.Done():
		return false
	}
}

// Stop records what is queued, ends the run and closes the database
// (_async_shutdown at EVENT_HOMEASSISTANT_FINAL_WRITE).
func (r *Recorder) Stop(ctx context.Context) {
	r.stopListeners()
	r.q.put(stopTask{})
	r.stopOnce.Do(func() { close(r.stopping) })
	select {
	case <-r.done:
	case <-ctx.Done():
		r.cancel()
	}
}

// AdhocStatistics is async_adhoc_statistics: the statistics of the
// 5-minute period from start are compiled (no events fired).
func (r *Recorder) AdhocStatistics(start time.Time) {
	r.q.put(statisticsTask{start: start})
}

// CompileMissingStatistics queues CompileMissingStatisticsTask (as the
// recorder does at start).
func (r *Recorder) CompileMissingStatistics() {
	r.q.put(compileMissingTask{})
}

// FilterConfig is the configured include/exclude lists.
func (r *Recorder) FilterConfig() entityfilter.Config { return r.o.FilterConfig }

// QueueLen returns the number of items waiting in the recorder queue.
func (r *Recorder) QueueLen() int { return r.q.len() }

// Flush waits until what is queued is committed (async_block_till_done):
// false when the recorder is not recording or ctx ends first.
func (r *Recorder) Flush(ctx context.Context) bool {
	done := make(chan struct{})
	r.q.put(syncTask{done: done})
	select {
	case <-done:
		return true
	case <-r.done:
	case <-ctx.Done():
	}
	return false
}

const dbLockQueueCheckInterval = 1 * time.Second

// LockDatabase flushes pending writes, checkpoints the SQLite WAL, and holds
// a SQLite write lock (BEGIN IMMEDIATE) until UnlockDatabase is called. Non-SQLite
// dialects are no-ops returning nil.
func (r *Recorder) LockDatabase(ctx context.Context) error {
	if !r.WaitReady(ctx) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("recorder database not ready")
	}
	if r.DialectName() != "sqlite" {
		return nil
	}

	r.lockMu.Lock()
	if r.lockTask != nil {
		r.lockMu.Unlock()
		return errors.New("database already locked")
	}
	task := &databaseLockTask{
		locked:        make(chan error, 1),
		unlock:        make(chan struct{}),
		queueOverflow: &atomic.Bool{},
	}
	r.lockTask = task
	r.lockMu.Unlock()

	r.q.put(*task)

	select {
	case err := <-task.locked:
		if err != nil {
			r.lockMu.Lock()
			if r.lockTask == task {
				r.lockTask = nil
			}
			r.lockMu.Unlock()
		}
		return err
	case <-r.done:
		r.lockMu.Lock()
		if r.lockTask == task {
			r.lockTask = nil
		}
		r.lockMu.Unlock()
		return errors.New("recorder stopped while locking database")
	case <-ctx.Done():
		r.lockMu.Lock()
		if r.lockTask == task {
			r.lockTask = nil
			close(task.unlock)
		}
		r.lockMu.Unlock()
		return fmt.Errorf("could not lock database: %w", ctx.Err())
	}
}

// UnlockDatabase releases the backup write lock held by LockDatabase. It
// reports whether the lock remained intact throughout without queue overflow.
func (r *Recorder) UnlockDatabase() bool {
	if r.DialectName() != "sqlite" {
		return true
	}
	r.lockMu.Lock()
	task := r.lockTask
	r.lockTask = nil
	r.lockMu.Unlock()
	if task == nil {
		return false
	}
	close(task.unlock)
	return !task.queueOverflow.Load()
}

func (r *Recorder) setReady(ok bool) {
	r.once.Do(func() {
		r.dbMu.Lock()
		r.ok = ok
		r.dbMu.Unlock()
		close(r.ready)
	})
}

// run is Recorder.run and _run.
func (r *Recorder) run() {
	defer close(r.done)
	started := false
	defer func() { r.shutdown(started) }()
	if !r.setupRecorder() {
		r.log.Error("Recorder setup failed, recorder shutting down", "logger", loggerCore)
		return
	}
	if !r.validateSchema() {
		return
	}
	if err := r.setupRun(); err != nil {
		r.log.Error("Recorder._run threw unexpected exception, recorder shutting down", "logger", loggerCore, "error", err)
		return
	}
	started = true
	r.w = newWriter(r)
	r.setReady(true)
	// _wait_startup_or_shutdown: the queue waits for Home Assistant to
	// have started; a stop before that drops it.
	select {
	case <-r.hassStarted:
	case <-r.stopping:
		return
	}
	// _schedule_compile_missing_statistics: catch up with missed
	// statistics.
	r.q.put(compileMissingTask{})
	r.loop()
}

// setupRecorder is _setup_recorder: connect, retrying db_max_retries
// times db_retry_wait apart.
func (r *Recorder) setupRecorder() bool {
	for tries := 1; tries <= r.o.MaxRetries; tries++ {
		err := r.setupConnection()
		if err == nil {
			if err := initializeDatabase(r.ctx, r.db, r.d, r.now()); err != nil {
				r.log.Error("Error when initialise database", "logger", loggerMigration, "error", err)
				return false
			}
			return true
		}
		if v, ok := errors.AsType[errVersion](err); ok {
			err = r.unsupportedVersion(v.server, v.engine, v.minimum)
		}
		if errors.Is(err, errUnsupported) {
			break
		}
		r.log.Error(fmt.Sprintf("Error during connection setup: (retrying in %d seconds)", int(r.o.RetryWait/time.Second)),
			"logger", loggerCore, "error", err)
		if tries < r.o.MaxRetries {
			r.closeConnection()
			select {
			case <-time.After(r.o.RetryWait):
			case <-r.stopping:
				return false
			}
		}
	}
	return false
}

// setupConnection is _setup_connection: the SQLite sanity check, the pool
// with the dialect's connection setup, and create_all.
func (r *Recorder) setupConnection() error {
	if r.d == nil {
		d, path, err := r.newDialect()
		if err != nil {
			return err
		}
		r.dbMu.Lock()
		r.d, r.sqlitePath = d, path
		r.dbMu.Unlock()
	}
	if r.sqlitePath != "" {
		if err := r.validateOrMoveAway(r.sqlitePath); err != nil {
			return err
		}
	}
	db, err := r.d.open()
	if err != nil {
		return err
	}
	if err := r.d.firstConnection(r.ctx, db); err != nil {
		_ = db.Close()
		return err
	}
	if err := createAll(r.ctx, db, r.d); err != nil {
		_ = db.Close()
		return err
	}
	r.dbMu.Lock()
	r.db = db
	r.dbMu.Unlock()
	return nil
}

// newDialect picks the dialect for the URL (create_engine and
// setup_connection_for_dialect's dialect switch).
func (r *Recorder) newDialect() (dialect, string, error) {
	u, err := ParseURL(r.url)
	if err != nil {
		return nil, "", err
	}
	switch u.Backend() {
	case "sqlite":
		if u.Driver() != "pysqlite" || !u.isFileSQLite() {
			// shortcut: only file databases through the default driver
			// (no pysqlcipher, no in-memory databases).
			return nil, "", r.unsupportedDialect(u.Drivername)
		}
		sync := "NORMAL"
		if r.o.CommitInterval == 0 {
			sync = "FULL"
		}
		return &sqliteDialect{path: *u.Database, synchronous: sync}, *u.Database, nil
	case "mysql", "mariadb":
		return newMySQL(u), "", nil
	case "postgresql":
		// shortcut: PostgreSQL is not supported yet.
		r.log.Error("hago does not support PostgreSQL yet; use SQLite or MariaDB", "logger", loggerCore)
		return nil, "", errUnsupported
	}
	return nil, "", r.unsupportedDialect(u.Backend())
}

func (r *Recorder) closeConnection() {
	r.dbMu.Lock()
	defer r.dbMu.Unlock()
	if r.db != nil {
		_ = r.db.Close()
		r.db = nil
	}
}

// validateSchema is the schema part of _run (migration.validate_db_schema):
// hago migrates schema versions 48..SchemaVersion automatically and requires
// legacy data migrations to be finished; anything else is left alone.
func (r *Recorder) validateSchema() bool {
	current, err := currentSchemaVersion(r.ctx, r.db)
	var initial *int
	if err == nil {
		initial, err = initialSchemaVersion(r.ctx, r.db)
	}
	if err != nil || current == nil || initial == nil {
		if err != nil {
			r.log.Error("Error when determining DB schema version", "logger", loggerMigration, "error", err)
		}
		r.log.Error("Failed to validate schema, recorder shutting down", "logger", loggerCore)
		return false
	}
	switch {
	case *current > SchemaVersion:
		r.log.Error(fmt.Sprintf("The database schema version %d is newer than %d which is the maximum database schema "+
			"version supported by the installed version of Home Assistant Core, either upgrade Home Assistant Core "+
			"or restore the database from a backup compatible with this version", *current, SchemaVersion), "logger", loggerCore)
		return false
	case *current < MinSupportedSchemaVersion:
		// shortcut: schema migration from pre-2025.1 recorder DB versions (< 48) is not implemented.
		r.log.Error(fmt.Sprintf("The database schema version %d is older than %d, the minimum version hago supports: start "+
			"Home Assistant %s once to upgrade the database, then start hago again", *current, MinSupportedSchemaVersion,
			compat.HAVersion), "logger", loggerCore)
		return false
	case *current < SchemaVersion:
		if err := r.migrateSchema(*current); err != nil {
			r.log.Error("Error during database schema migration, recorder shutting down", "logger", loggerCore, "error", err)
			return false
		}
	}
	r.findSchemaErrors()
	pending, err := pendingDataMigrations(r.ctx, r.db, *initial)
	if err != nil {
		r.log.Error("Failed to validate schema, recorder shutting down", "logger", loggerCore, "error", err)
		return false
	}
	if len(pending) > 0 {
		// shortcut: running pending recorder data migrations is not implemented yet; will be added in a future session.
		r.log.Error(fmt.Sprintf("The database has unfinished data migrations (%s): start Home Assistant %s and "+
			"let it finish them, then start hago again", strings.Join(pending, ", "), compat.HAVersion), "logger", loggerCore)
		return false
	}
	return true
}

// setupRun is _setup_run: unfinished runs are closed as ended
// incorrectly at this start, and the new run is recorded.
func (r *Recorder) setupRun() error {
	tx, err := r.db.BeginTx(r.ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	end := r.d.quote("end")
	rows, err := tx.QueryContext(r.ctx, "SELECT run_id, start FROM recorder_runs WHERE "+end+" IS NULL ORDER BY run_id")
	if err != nil {
		return err
	}
	type run struct {
		id    int64
		start any
	}
	var open []run
	for rows.Next() {
		var x run
		if err := rows.Scan(&x.id, &x.start); err != nil {
			_ = rows.Close()
			return err
		}
		open = append(open, x)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	start := r.d.timeValue(r.recordingStart)
	for _, x := range open {
		if _, err := tx.ExecContext(r.ctx, "UPDATE recorder_runs SET closed_incorrect = 1, "+end+" = ? WHERE run_id = ?",
			start, x.id); err != nil {
			return err
		}
		r.log.Warn(fmt.Sprintf("Ended unfinished session (id=%d from %s)", x.id, pyDatetimeStr(x.start)), "logger", loggerUtil)
	}
	res, err := tx.ExecContext(r.ctx, "INSERT INTO recorder_runs (start, "+end+", closed_incorrect, created) VALUES (?, NULL, 0, ?)",
		start, r.d.timeValue(r.now()))
	if err != nil {
		return err
	}
	if r.runID, err = res.LastInsertId(); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return r.loadOldest()
}

// shutdown is _shutdown: the run is ended (_end_session) and the
// connection closed; a recorder that never got going reports it.
func (r *Recorder) shutdown(started bool) {
	if !started {
		r.setReady(false)
		if r.o.Notify != nil {
			r.o.Notify("The recorder could not start, check [the logs](/config/logs)", "Recorder")
		}
	}
	r.stopListeners()
	if r.w != nil && r.runID != 0 && r.db != nil {
		// _end_session: the run ends with the last commit.
		r.w.s.endRun, r.w.s.dirty = true, true
		r.w.commit()
	}
	if r.runID != 0 && r.db != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_, err := r.db.ExecContext(ctx, "UPDATE recorder_runs SET "+r.d.quote("end")+" = ? WHERE run_id = ?",
			r.d.timeValue(r.now()), r.runID)
		cancel()
		if err != nil {
			r.log.Error("Error saving the event session during shutdown", "logger", loggerCore, "error", err)
		}
		r.runID = 0
	}
	r.closeConnection()
	r.cancel()
}

// pyDatetimeStr is str() of the naive datetime a DATETIME column reads
// back as.
func pyDatetimeStr(v any) string {
	t, ok := parseSQLTime(v)
	if !ok {
		return fmt.Sprint(v)
	}
	if t.Nanosecond() == 0 {
		return t.Format("2006-01-02 15:04:05")
	}
	return t.Format("2006-01-02 15:04:05.000000")
}

// errVersion is a database server older than HA supports.
type errVersion struct {
	server, engine string
	minimum        []int
}

func (e errVersion) Error() string { return e.engine + " " + e.server + " is not supported" }
