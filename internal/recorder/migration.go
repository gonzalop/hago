package recorder

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// MinSupportedSchemaVersion is the oldest recorder DB schema version hago
// migrates automatically (HA Core 2025.1 / LIVE_MIGRATION_MIN_SCHEMA_VERSION).
const MinSupportedSchemaVersion = 48

// MigrationInProgress reports whether a schema migration is currently running.
func (r *Recorder) MigrationInProgress() bool { return r.migrationInProgress.Load() }

// MigrationIsLive reports whether an active migration is running live.
func (r *Recorder) MigrationIsLive() bool { return r.migrationIsLive.Load() }

// schemaStep upgrades the database from targetVersion-1 to targetVersion.
type schemaStep func(ctx context.Context, db *sql.DB, d dialect) error

var schemaMigrators = map[int]schemaStep{
	49: migrateSchema49,
	50: migrateSchema50,
	51: migrateSchema51,
	52: migrateSchema52,
	53: migrateSchema53,
}

// migrateSchema runs every schema step from current+1 through SchemaVersion,
// stamping schema_changes after each step as HA's migrate_schema does.
func (r *Recorder) migrateSchema(current int) error {
	r.migrationInProgress.Store(true)
	r.migrationIsLive.Store(false)
	defer r.migrationInProgress.Store(false)

	r.log.Warn(fmt.Sprintf("Database is about to upgrade from schema version: %d to: %d", current, SchemaVersion),
		"logger", loggerMigration)

	for next := current + 1; next <= SchemaVersion; next++ {
		step, ok := schemaMigrators[next]
		if !ok {
			return fmt.Errorf("missing schema migrator for version %d", next)
		}
		r.log.Info(fmt.Sprintf("Upgrading recorder db schema to version %d", next), "logger", loggerMigration)
		if err := step(r.ctx, r.db, r.d); err != nil {
			return fmt.Errorf("upgrading schema to version %d: %w", next, err)
		}
		if _, err := r.db.ExecContext(r.ctx,
			"INSERT INTO schema_changes (schema_version, changed) VALUES (?, ?)",
			next, r.d.timeValue(r.now()),
		); err != nil {
			return fmt.Errorf("recording schema version %d: %w", next, err)
		}
		r.log.Info(fmt.Sprintf("Upgrade to version %d done", next), "logger", loggerMigration)
	}
	return nil
}

// tableColumns returns the set of existing column names (lowercased) for table.
func tableColumns(ctx context.Context, db *sql.DB, d dialect, table string) (map[string]bool, error) {
	cols := map[string]bool{}
	switch d.name() {
	case "sqlite":
		rows, err := db.QueryContext(ctx, "PRAGMA table_info("+table+")")
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var cid int
			var name, typ string
			var notNull int
			var dflt sql.NullString
			var pk int
			if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
				return nil, err
			}
			cols[strings.ToLower(name)] = true
		}
		return cols, rows.Err()
	default:
		rows, err := db.QueryContext(ctx,
			"SELECT column_name FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = ?",
			table)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				return nil, err
			}
			cols[strings.ToLower(name)] = true
		}
		return cols, rows.Err()
	}
}

// addColumnIfMissing adds colDef ("name TYPE ...") to table if column name is absent.
func addColumnIfMissing(ctx context.Context, db *sql.DB, d dialect, table, colName, colDef string) error {
	cols, err := tableColumns(ctx, db, d, table)
	if err != nil {
		return err
	}
	if cols[strings.ToLower(colName)] {
		return nil
	}
	_, err = db.ExecContext(ctx, fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s", table, colDef))
	return err
}

// migrateSchema49 adds statistics_meta.mean_type and statistics*.mean_weight
// and backfills mean_type = 1 (ARITHMETIC) where has_mean is true.
func migrateSchema49(ctx context.Context, db *sql.DB, d dialect) error {
	smallInt := "SMALLINT"
	doubleType := "FLOAT"
	if d.name() == "mysql" {
		doubleType = "DOUBLE PRECISION"
	}
	if err := addColumnIfMissing(ctx, db, d, "statistics_meta", "mean_type",
		fmt.Sprintf("mean_type %s NOT NULL DEFAULT 0", smallInt)); err != nil {
		return err
	}
	for _, tbl := range []string{"statistics", "statistics_short_term"} {
		if err := addColumnIfMissing(ctx, db, d, tbl, "mean_weight",
			fmt.Sprintf("mean_weight %s", doubleType)); err != nil {
			return err
		}
	}
	_, err := db.ExecContext(ctx, "UPDATE statistics_meta SET mean_type = 1 WHERE has_mean = 1")
	return err
}

// migrateSchema50 clears deprecated statistics_meta.has_mean.
func migrateSchema50(ctx context.Context, db *sql.DB, _ dialect) error {
	_, err := db.ExecContext(ctx, "UPDATE statistics_meta SET has_mean = NULL")
	return err
}

// migrateSchema51 is a no-op (superseded by schema 52 in HA Core).
func migrateSchema51(_ context.Context, _ *sql.DB, _ dialect) error {
	return nil
}

// migrateSchema52 adds statistics_meta.unit_class and backfills it from
// primaryUnitConverters (using case-sensitive BINARY matching on MySQL/MariaDB).
func migrateSchema52(ctx context.Context, db *sql.DB, d dialect) error {
	if err := addColumnIfMissing(ctx, db, d, "statistics_meta", "unit_class", "unit_class VARCHAR(255)"); err != nil {
		return err
	}
	for _, conv := range primaryUnitConverters {
		var valid []string
		for _, u := range conv.ValidUnits {
			if u != nil {
				valid = append(valid, *u)
			}
		}
		if len(valid) == 0 {
			continue
		}
		placeholders := strings.Repeat("?,", len(valid)-1) + "?"
		if d.name() == "mysql" {
			args := make([]any, 0, len(valid)*2)
			for _, u := range valid {
				args = append(args, u)
			}
			for _, u := range valid {
				args = append(args, []byte(u))
			}
			if _, err := db.ExecContext(ctx,
				fmt.Sprintf("UPDATE statistics_meta SET unit_class = NULL WHERE unit_of_measurement IN (%s) AND CAST(unit_of_measurement AS BINARY) NOT IN (%s)",
					placeholders, placeholders),
				args...,
			); err != nil {
				return err
			}
			setArgs := make([]any, 0, len(valid)+1)
			setArgs = append(setArgs, conv.UnitClass)
			for _, u := range valid {
				setArgs = append(setArgs, []byte(u))
			}
			if _, err := db.ExecContext(ctx,
				fmt.Sprintf("UPDATE statistics_meta SET unit_class = ? WHERE CAST(unit_of_measurement AS BINARY) IN (%s) AND unit_class IS NULL",
					placeholders),
				setArgs...,
			); err != nil {
				return err
			}
		} else {
			args := make([]any, 0, len(valid)+1)
			args = append(args, conv.UnitClass)
			for _, u := range valid {
				args = append(args, u)
			}
			if _, err := db.ExecContext(ctx,
				fmt.Sprintf("UPDATE statistics_meta SET unit_class = ? WHERE unit_of_measurement IN (%s) AND unit_class IS NULL",
					placeholders),
				args...,
			); err != nil {
				return err
			}
		}
	}
	return nil
}

// migrateSchema53 converts MariaDB/MySQL tables to utf8mb4 / utf8mb4_unicode_ci
// (best-effort, matching HA's _correct_table_character_set_and_collation).
func migrateSchema53(ctx context.Context, db *sql.DB, d dialect) error {
	if d.name() != "mysql" {
		return nil
	}
	tables := []string{
		"events",
		"event_data",
		"states",
		"state_attributes",
		"statistics",
		"statistics_meta",
		"statistics_short_term",
	}
	for _, tbl := range tables {
		_, _ = db.ExecContext(ctx,
			fmt.Sprintf("ALTER TABLE %s CONVERT TO CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci, LOCK=EXCLUSIVE", tbl))
	}
	return nil
}
