package recorder

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the "sqlite" database/sql driver
)

// maxRestartTime is MAX_RESTART_TIME.
const maxRestartTime = 10 * time.Minute

// sqlitePostfixes are SQLITE3_POSTFIXES.
var sqlitePostfixes = []string{"", "-wal", "-shm"}

// tablesToCheck are TABLES_TO_CHECK.
var tablesToCheck = []string{"states", "events", "recorder_runs", "schema_changes"}

type sqliteDialect struct {
	path string
	// synchronous is NORMAL, or FULL with a commit interval of 0.
	synchronous string
}

func (d *sqliteDialect) name() string { return "sqlite" }

// dsn is the file: URI of the database with the given driver parameters.
func sqliteDSN(path string, params ...string) string {
	u := (&url.URL{Path: path}).EscapedPath()
	if len(params) == 0 {
		return "file:" + u
	}
	return "file:" + u + "?" + strings.Join(params, "&")
}

func (d *sqliteDialect) open() (*sql.DB, error) {
	// pysqlite waits 5 s for a lock (sqlite3.connect's timeout);
	// journal_size_limit caps the WAL file after checkpoints (decision D8).
	return sql.Open("sqlite", sqliteDSN(d.path, "_pragma=busy_timeout(5000)", "_pragma=cache_size(-16384)",
		"_pragma=synchronous("+d.synchronous+")", "_pragma=foreign_keys(ON)", "_pragma=journal_size_limit(67108864)"))
}

func (d *sqliteDialect) firstConnection(ctx context.Context, db *sql.DB) error {
	// WAL is persistent: once is enough.
	if _, err := db.ExecContext(ctx, "PRAGMA journal_mode=WAL"); err != nil {
		return err
	}
	var v string
	if err := db.QueryRowContext(ctx, "SELECT sqlite_version()").Scan(&v); err != nil {
		return err
	}
	if versionLess(parseVersion(v), minSQLite) {
		return errVersion{v, "SQLite", minSQLite}
	}
	return nil
}

func (d *sqliteDialect) tables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	return queryNames(ctx, db, "SELECT name FROM sqlite_master WHERE type = 'table'")
}

func (d *sqliteDialect) eventsHasTimeFiredIndex(ctx context.Context, db *sql.DB) (bool, error) {
	names, err := queryNames(ctx, db, "SELECT name FROM pragma_index_list('events') WHERE origin = 'c'")
	if err != nil {
		return false, err
	}
	for n := range names {
		rows, err := db.QueryContext(ctx, "SELECT name FROM pragma_index_info(?) ORDER BY seqno", n)
		if err != nil {
			return false, err
		}
		var cols []string
		for rows.Next() {
			var c sql.NullString
			if err := rows.Scan(&c); err != nil {
				_ = rows.Close()
				return false, err
			}
			cols = append(cols, c.String)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return false, err
		}
		if slices.Equal(cols, []string{"time_fired"}) || slices.Equal(cols, []string{"time_fired_ts"}) {
			return true, nil
		}
	}
	return false, nil
}

func (d *sqliteDialect) ddl() []tableDDL { return sqliteDDL }

var sqliteDDL = parseDDL(schemaSQLite)

func (d *sqliteDialect) timeValue(t time.Time) any { return sqlTime(t) }

func (d *sqliteDialect) quote(col string) string { return `"` + col + `"` }

func queryNames(ctx context.Context, db *sql.DB, q string, args ...any) (map[string]bool, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out[n] = true
	}
	return out, rows.Err()
}

// validateOrMoveAway is validate_or_move_away_sqlite_database: a database
// file that fails the quick check is renamed so that a new one is made.
func (r *Recorder) validateOrMoveAway(path string) error {
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return nil
	}
	if err := r.validateSQLite(path); err != nil {
		r.log.Error(fmt.Sprintf("The database at %s is corrupt or malformed", path), "logger", loggerUtil, "error", err)
		return r.moveAway(path)
	}
	return nil
}

// validateSQLite is validate_sqlite_database and run_checks_on_open_db:
// an error is a sqlite3.DatabaseError.
func (r *Recorder) validateSQLite(path string) error {
	db, err := sql.Open("sqlite", sqliteDSN(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	// basic_sanity_check
	for _, t := range tablesToCheck {
		q := "SELECT * FROM " + t
		if t != "recorder_runs" && t != "schema_changes" {
			q += " LIMIT 1"
		}
		rows, err := db.QueryContext(ctx, q)
		if err != nil {
			return err
		}
		for rows.Next() {
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return err
		}
	}
	// last_run_was_recently_clean
	var end any
	err = db.QueryRowContext(ctx, `SELECT "end" FROM recorder_runs ORDER BY start DESC LIMIT 1`).Scan(&end)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	clean := false
	if t, ok := parseSQLTime(end); ok && !t.Add(maxRestartTime).Before(r.now()) {
		clean = true
	}
	if !clean {
		r.log.Warn(fmt.Sprintf("The system could not validate that the sqlite3 database at %s was shutdown cleanly", path),
			"logger", loggerUtil)
	}
	return nil
}

// moveAway is move_away_broken_database.
func (r *Recorder) moveAway(path string) error {
	postfix := ".corrupt." + pyISOFormat(r.now())
	r.log.Error(fmt.Sprintf("The system will rename the corrupt database file %s to %s in order to allow startup to proceed",
		path, path+postfix), "logger", loggerUtil)
	for _, p := range sqlitePostfixes {
		f := path + p
		if _, err := os.Lstat(f); err != nil {
			continue
		}
		if err := os.Rename(f, f+postfix); err != nil {
			return err
		}
	}
	return nil
}

// pyISOFormat is datetime.isoformat() of an aware UTC datetime.
func pyISOFormat(t time.Time) string {
	t = t.UTC().Truncate(time.Microsecond)
	if t.Nanosecond() == 0 {
		return t.Format("2006-01-02T15:04:05") + "+00:00"
	}
	return t.Format("2006-01-02T15:04:05.000000") + "+00:00"
}

// boundWAL checkpoints and truncates the SQLite WAL once it reaches the
// configured threshold (decision D8).
func (r *Recorder) boundWAL() {
	if r.sqlitePath == "" || r.db == nil {
		return
	}
	limit := r.walLimit
	if limit <= 0 {
		limit = defaultWALLimit
	}
	fi, err := os.Stat(r.sqlitePath + "-wal")
	if err != nil || fi.Size() < limit {
		return
	}
	var busy, logPages, checkpointed int
	_ = r.db.QueryRowContext(r.ctx, "PRAGMA wal_checkpoint(TRUNCATE);").Scan(&busy, &logPages, &checkpointed)
}
