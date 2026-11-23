package recorder

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// SchemaVersion is db_schema.SCHEMA_VERSION of the pinned release.
const SchemaVersion = 53

// The DDL the pinned release executes on a new database (Base.metadata
// .create_all), per dialect, as tools/golden/run.sh recorder captured it.
var (
	//go:embed schema_sqlite.sql
	schemaSQLite string
	//go:embed schema_mysql.sql
	schemaMySQL string
)

// tableDDL is one table's CREATE TABLE and the CREATE INDEX statements
// create_all issues after it.
type tableDDL struct {
	name  string
	stmts []string
}

var createRe = regexp.MustCompile(`^CREATE (?:UNIQUE )?(TABLE|INDEX) (\S+)`)

// parseDDL splits a schema_*.sql file into tables, in creation order.
func parseDDL(src string) []tableDDL {
	var lines []string
	for l := range strings.SplitSeq(src, "\n") {
		if !strings.HasPrefix(l, "--") {
			lines = append(lines, l)
		}
	}
	var out []tableDDL
	for stmt := range strings.SplitSeq(strings.Join(lines, "\n"), ";\n") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		m := createRe.FindStringSubmatch(stmt)
		switch {
		case m == nil:
			panic("recorder: unexpected DDL statement: " + stmt)
		case m[1] == "TABLE":
			out = append(out, tableDDL{name: m[2], stmts: []string{stmt}})
		default:
			out[len(out)-1].stmts = append(out[len(out)-1].stmts, stmt)
		}
	}
	return out
}

// createAll is Base.metadata.create_all: the missing tables are created
// with their indexes.
func createAll(ctx context.Context, db *sql.DB, d dialect) error {
	have, err := d.tables(ctx, db)
	if err != nil {
		return err
	}
	for _, t := range d.ddl() {
		if have[t.name] {
			continue
		}
		for _, stmt := range t.stmts {
			if _, err := db.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("creating %s: %w", t.name, err)
			}
		}
	}
	return nil
}

// statisticsStartTime is statistics.get_start_time: the start of the
// 5-minute period before the current one.
func statisticsStartTime(now time.Time) time.Time {
	now = now.UTC()
	period := now.Truncate(5 * time.Minute)
	return period.Add(-5 * time.Minute)
}

// initializeDatabase is migration.initialize_database: a database without
// a schema_changes row is stamped, as new (version 53 and a statistics
// run) when events has a time_fired index, else as version 0.
func initializeDatabase(ctx context.Context, db *sql.DB, d dialect, now time.Time) error {
	if v, err := currentSchemaVersion(ctx, db); err != nil || v != nil {
		return err
	}
	isNew, err := d.eventsHasTimeFiredIndex(ctx, db)
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	version := 0
	if isNew {
		if _, err := tx.ExecContext(ctx, "INSERT INTO statistics_runs (start) VALUES (?)",
			d.timeValue(statisticsStartTime(now))); err != nil {
			return err
		}
		version = SchemaVersion
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_changes (schema_version, changed) VALUES (?, ?)",
		version, d.timeValue(now)); err != nil {
		return err
	}
	return tx.Commit()
}

func schemaVersion(ctx context.Context, db *sql.DB, order string) (*int, error) {
	var v sql.NullInt64
	err := db.QueryRowContext(ctx, "SELECT schema_version FROM schema_changes ORDER BY change_id "+order+" LIMIT 1").Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	n := int(v.Int64)
	return &n, nil
}

// currentSchemaVersion is _get_current_schema_version: the newest row's.
func currentSchemaVersion(ctx context.Context, db *sql.DB) (*int, error) {
	return schemaVersion(ctx, db, "DESC")
}

// initialSchemaVersion is _get_initial_schema_version: the version the
// database was created with.
func initialSchemaVersion(ctx context.Context, db *sql.DB) (*int, error) {
	return schemaVersion(ctx, db, "ASC")
}

// dataMigrator is the part of a data migrator (migration.BaseMigration)
// that tells, from the versions and migration_changes, whether it is done.
type dataMigrator struct {
	id         string
	version    int
	maxInitial int
}

// dataMigrators are NON_LIVE_DATA_MIGRATORS and LIVE_DATA_MIGRATORS.
var dataMigrators = []dataMigrator{
	{"state_context_id_as_binary", 2, 35},
	{"event_context_id_as_binary", 2, 35},
	{"event_type_id_migration", 1, 36},
	{"entity_id_migration", 1, 37},
	{"entity_id_post_migration", 1, 37},
	{"event_id_post_migration", 2, 43},
}

// pendingDataMigrations lists the data migrations a database at the
// current schema still needs: those that apply to its initial version and
// that migration_changes does not record as done.
//
// shortcut: BaseMigration.needs_migrate also looks at the index the
// migration drops and, when neither tells, at the data; here a migration
// not recorded as done is pending.
func pendingDataMigrations(ctx context.Context, db *sql.DB, initial int) ([]string, error) {
	done := map[string]int{}
	rows, err := db.QueryContext(ctx, "SELECT migration_id, version FROM migration_changes")
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		var v int
		if err := rows.Scan(&id, &v); err != nil {
			return nil, err
		}
		done[id] = v
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []string
	for _, m := range dataMigrators {
		if initial > m.maxInitial {
			continue
		}
		if v, ok := done[m.id]; !ok || v < m.version {
			out = append(out, m.id)
		}
	}
	return out, nil
}
