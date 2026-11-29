package recorder

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestSchemaMigrationV48ToV53(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "home-assistant_v2.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}

	// Create schema 53 tables first, then reshape statistics* tables to look like schema 48
	// (no mean_type / unit_class on statistics_meta, no mean_weight on statistics*).
	d := &sqliteDialect{path: dbPath}
	if err := createAll(context.Background(), db, d); err != nil {
		t.Fatal(err)
	}
	v48Stmts := []string{
		`DROP TABLE statistics_meta`,
		`CREATE TABLE statistics_meta (
			id INTEGER NOT NULL,
			statistic_id VARCHAR(255),
			source VARCHAR(32),
			unit_of_measurement VARCHAR(255),
			has_mean BOOLEAN,
			has_sum BOOLEAN,
			name VARCHAR(255),
			PRIMARY KEY (id)
		)`,
		`CREATE UNIQUE INDEX ix_statistics_meta_statistic_id ON statistics_meta (statistic_id)`,
		`DROP TABLE statistics`,
		`CREATE TABLE statistics (
			id INTEGER NOT NULL,
			created_ts FLOAT,
			metadata_id INTEGER,
			start_ts FLOAT,
			mean FLOAT,
			min FLOAT,
			max FLOAT,
			last_reset_ts FLOAT,
			state FLOAT,
			sum FLOAT,
			PRIMARY KEY (id)
		)`,
		`DROP TABLE statistics_short_term`,
		`CREATE TABLE statistics_short_term (
			id INTEGER NOT NULL,
			created_ts FLOAT,
			metadata_id INTEGER,
			start_ts FLOAT,
			mean FLOAT,
			min FLOAT,
			max FLOAT,
			last_reset_ts FLOAT,
			state FLOAT,
			sum FLOAT,
			PRIMARY KEY (id)
		)`,
		`INSERT INTO schema_changes (schema_version, changed) VALUES (48, '2025-01-15 00:00:00.000000')`,
		`INSERT INTO statistics_meta (statistic_id, source, unit_of_measurement, has_mean, has_sum, name) VALUES
			('sensor.temp', 'recorder', '°C', 1, 0, NULL),
			('sensor.energy', 'recorder', 'kWh', 0, 1, NULL),
			('sensor.custom', 'recorder', 'widgets', 1, 0, NULL)`,
	}
	for _, stmt := range v48Stmts {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("setup %s: %v", stmt, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	r := New(Options{
		ConfigDir: dir,
		URL:       "sqlite:///" + dbPath,
		Now:       func() time.Time { return time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC) },
	})
	r.Start()
	if !r.WaitReady(context.Background()) {
		t.Fatal("Start on v48 DB failed")
	}
	defer r.Stop(context.Background())

	// Verify schema_changes stamped 48..53.
	checkDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = checkDB.Close() }()

	rows, err := checkDB.Query("SELECT schema_version FROM schema_changes ORDER BY change_id")
	if err != nil {
		t.Fatal(err)
	}
	var versions []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, v)
	}
	_ = rows.Close()
	wantVersions := []int{48, 49, 50, 51, 52, 53}
	if len(versions) != len(wantVersions) {
		t.Fatalf("schema_changes = %v, want %v", versions, wantVersions)
	}
	for i := range wantVersions {
		if versions[i] != wantVersions[i] {
			t.Fatalf("schema_changes = %v, want %v", versions, wantVersions)
		}
	}

	// Verify statistics_meta migration results: mean_type, has_mean=NULL, unit_class.
	type metaRow struct {
		meanType  int
		hasMean   sql.NullBool
		unitClass sql.NullString
	}
	got := map[string]metaRow{}
	mrows, err := checkDB.Query("SELECT statistic_id, mean_type, has_mean, unit_class FROM statistics_meta")
	if err != nil {
		t.Fatal(err)
	}
	for mrows.Next() {
		var id string
		var mr metaRow
		if err := mrows.Scan(&id, &mr.meanType, &mr.hasMean, &mr.unitClass); err != nil {
			t.Fatal(err)
		}
		got[id] = mr
	}
	_ = mrows.Close()

	if m := got["sensor.temp"]; m.meanType != 1 || m.hasMean.Valid || !m.unitClass.Valid || m.unitClass.String != "temperature" {
		t.Errorf("sensor.temp = %+v, want meanType=1 hasMean=NULL unitClass=temperature", m)
	}
	if m := got["sensor.energy"]; m.meanType != 0 || m.hasMean.Valid || !m.unitClass.Valid || m.unitClass.String != "energy" {
		t.Errorf("sensor.energy = %+v, want meanType=0 hasMean=NULL unitClass=energy", m)
	}
	if m := got["sensor.custom"]; m.meanType != 1 || m.hasMean.Valid || m.unitClass.Valid {
		t.Errorf("sensor.custom = %+v, want meanType=1 hasMean=NULL unitClass=NULL", m)
	}

	// Verify mean_weight added to statistics and statistics_short_term.
	for _, tbl := range []string{"statistics", "statistics_short_term"} {
		cols, err := tableColumns(context.Background(), checkDB, d, tbl)
		if err != nil {
			t.Fatal(err)
		}
		if !cols["mean_weight"] {
			t.Errorf("%s missing mean_weight column", tbl)
		}
	}
}

func TestSchemaOlderThanMinRefused(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "home-assistant_v2.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	d := &sqliteDialect{path: dbPath}
	if err := createAll(context.Background(), db, d); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO schema_changes (schema_version, changed) VALUES (47, '2024-09-01 00:00:00.000000')`); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	capture := &captureLog{dir: dir}
	r := New(Options{
		ConfigDir: dir,
		URL:       "sqlite:///" + dbPath,
		Log:       slog.New(capture),
	})
	r.Start()
	if r.WaitReady(context.Background()) {
		r.Stop(context.Background())
		t.Fatal("expected Start to fail on schema 47")
	}
	r.Stop(context.Background())
	found := false
	for _, l := range capture.lines {
		if strings.Contains(l[2], "is older than 48") {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("expected log mentioning 'is older than 48', got %q", capture.lines)
	}
}
