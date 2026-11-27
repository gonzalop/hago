package bootstrap

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/go-sql-driver/mysql"
	_ "modernc.org/sqlite"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
)

type stage6Backend struct {
	name  string
	dbURL string
	open  func(t *testing.T) *sql.DB
	quote func(col string) string
}

func stage6Backends(t *testing.T) []stage6Backend {
	t.Helper()
	out := []stage6Backend{{
		name:  "sqlite",
		quote: func(col string) string { return `"` + col + `"` },
		open: func(t *testing.T) *sql.DB {
			t.Helper()
			// Populated per subtest via dbPath from dir.
			return nil
		},
	}}
	if s := os.Getenv("HAGO_MARIADB_URL"); s != "" {
		const dbName = "hago_exitcheck_stage6"
		u, err := url.Parse(s)
		if err != nil {
			t.Fatalf("HAGO_MARIADB_URL=%q: %v", s, err)
		}
		cfg := mysql.NewConfig()
		cfg.User = u.User.Username()
		cfg.Passwd, _ = u.User.Password()
		cfg.Net, cfg.Addr = "tcp", u.Host
		out = append(out, stage6Backend{
			name:  "mariadb",
			dbURL: strings.TrimRight(s, "/") + "/" + dbName + "?charset=utf8mb4",
			quote: func(col string) string { return "`" + col + "`" },
			open: func(t *testing.T) *sql.DB {
				t.Helper()
				c := *cfg
				c.DBName = dbName
				db, err := sql.Open("mysql", c.FormatDSN())
				if err != nil {
					t.Fatal(err)
				}
				return db
			},
		})
	}
	return out
}

func resetStage6MariaDB(t *testing.T, serverURL, dbName string) {
	t.Helper()
	u, err := url.Parse(serverURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg := mysql.NewConfig()
	cfg.User = u.User.Username()
	cfg.Passwd, _ = u.User.Password()
	cfg.Net, cfg.Addr = "tcp", u.Host
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	for _, q := range []string{
		"DROP DATABASE IF EXISTS " + dbName,
		"CREATE DATABASE " + dbName + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func seedMonthsOldStage6(t *testing.T, b stage6Backend) (string, string, time.Time) {
	t.Helper()
	dir := t.TempDir()
	sd := filepath.Join(dir, ".storage")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, k := range wsStorageKeys {
		raw, err := os.ReadFile(filepath.Join(pinnedDir, ".storage", k))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, k), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	httpStore := fmt.Sprintf(`{"version":3,"minor_version":1,"key":"http","data":{"stable":{"server_port":%d,`+
		`"server_host":["127.0.0.1"],"cors_allowed_origins":["https://cast.home-assistant.io"],`+
		`"login_attempts_threshold":-1,"ip_ban_enabled":true,"ssl_profile":"intermediate_v6",`+
		`"use_x_frame_options":true,"created_at":null,"error":null,"error_message":null},`+
		`"pending":null,"yaml_migration_done":true}}`, port)
	if err := os.WriteFile(filepath.Join(sd, "http"), []byte(httpStore), 0o600); err != nil {
		t.Fatal(err)
	}

	energyStore := `{
  "version": 1,
  "minor_version": 5,
  "key": "energy",
  "data": {
    "energy_sources": [
      {
        "type": "grid",
        "stat_energy_from": "sensor.grid_import",
        "stat_energy_to": "sensor.grid_export",
        "stat_cost": null,
        "entity_energy_price": null,
        "number_energy_price": 0.25,
        "stat_compensation": null,
        "entity_energy_price_export": null,
        "number_energy_price_export": 0.08,
        "power_config": {
          "stat_rate": "sensor.home_power"
        }
      },
      {
        "type": "solar",
        "stat_energy_from": "sensor.solar_energy",
        "config_entry_solar_forecast": null
      },
      {
        "type": "gas",
        "stat_energy_from": "sensor.gas_meter",
        "stat_cost": null,
        "entity_energy_price": null,
        "number_energy_price": 1.10
      },
      {
        "type": "water",
        "stat_energy_from": "sensor.water_meter",
        "stat_cost": null,
        "entity_energy_price": null,
        "number_energy_price": 2.50
      }
    ],
    "device_consumption": [
      {
        "stat_consumption": "sensor.grid_import",
        "name": "Main Panel"
      }
    ],
    "device_consumption_water": [],
    "device_consumption_gas": []
  }
}`
	if err := os.WriteFile(filepath.Join(sd, "energy"), []byte(energyStore), 0o600); err != nil {
		t.Fatal(err)
	}

	yaml := "default_config:\nautomation: []\nscript: []\n"
	recURL := b.dbURL
	if b.name == "mariadb" {
		resetStage6MariaDB(t, os.Getenv("HAGO_MARIADB_URL"), "hago_exitcheck_stage6")
		yaml += "recorder:\n  db_url: " + recURL + "\n"
	} else {
		recURL = recorder.DefaultURL(dir)
	}
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create schema-53 tables cleanly via recorder.New, then populate 90 days of history.
	initRec := recorder.New(recorder.Options{ConfigDir: dir, URL: recURL, Log: slog.New(slog.DiscardHandler)})
	initRec.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !initRec.WaitReady(ctx) {
		t.Fatal("initial recorder failed to create schema")
	}
	initRec.Stop(ctx)

	var db *sql.DB
	if b.name == "sqlite" {
		var err error
		db, err = sql.Open("sqlite", filepath.Join(dir, recorder.DefaultDBFile))
		if err != nil {
			t.Fatal(err)
		}
	} else {
		db = b.open(t)
	}
	defer func() { _ = db.Close() }()

	now := time.Now().UTC().Truncate(time.Second)
	populateMonthsOldDB(t, db, b.quote, now)
	return dir, fmt.Sprintf("http://127.0.0.1:%d", port), now
}

func populateMonthsOldDB(t *testing.T, db *sql.DB, quote func(string) string, now time.Time) {
	t.Helper()
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()

	fmtDT := func(tm time.Time) string { return tm.UTC().Format("2006-01-02 15:04:05.000000") }
	toTS := func(tm time.Time) float64 { return float64(tm.UTC().UnixMicro()) / 1e6 }
	ctxBin := func(n int) []byte {
		b := make([]byte, 16)
		b[0] = 0x01
		b[1] = 0x90
		b[14] = byte(n >> 8)
		b[15] = byte(n)
		return b
	}
	hashJSON := func(s string) int64 {
		h := fnv.New32a()
		_, _ = h.Write([]byte(s))
		return int64(h.Sum32())
	}
	insertID := func(q string, args ...any) int64 {
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}

	// Historical clean recorder runs over the past 3 months.
	for _, daysAgo := range []int{90, 60, 30} {
		rs := now.Add(-time.Duration(daysAgo) * 24 * time.Hour)
		re := rs.Add(29 * 24 * time.Hour)
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO recorder_runs (start, "+quote("end")+", closed_incorrect, created) VALUES (?, ?, 0, ?)",
			fmtDT(rs), fmtDT(re), fmtDT(rs)); err != nil {
			t.Fatal(err)
		}
	}

	// Entities & attributes.
	type entitySpec struct {
		id    string
		attrs string
	}
	specs := []entitySpec{
		{"sensor.grid_import", `{"device_class":"energy","friendly_name":"Grid Import","state_class":"total_increasing","unit_of_measurement":"kWh"}`},
		{"sensor.grid_export", `{"device_class":"energy","friendly_name":"Grid Export","state_class":"total_increasing","unit_of_measurement":"kWh"}`},
		{"sensor.solar_energy", `{"device_class":"energy","friendly_name":"Solar Energy","state_class":"total_increasing","unit_of_measurement":"kWh"}`},
		{"sensor.gas_meter", `{"device_class":"gas","friendly_name":"Gas Meter","state_class":"total_increasing","unit_of_measurement":"m³"}`},
		{"sensor.water_meter", `{"device_class":"water","friendly_name":"Water Meter","state_class":"total_increasing","unit_of_measurement":"m³"}`},
		{"sensor.home_power", `{"device_class":"power","friendly_name":"Home Power","state_class":"measurement","unit_of_measurement":"W"}`},
		{"sensor.living_room_temperature", `{"device_class":"temperature","friendly_name":"Living Room Temperature","state_class":"measurement","unit_of_measurement":"°C"}`},
		{"sensor.co2_intensity", `{"friendly_name":"CO2 Intensity","state_class":"measurement","unit_of_measurement":"gCO2eq/kWh"}`},
		{"light.living_room", `{"friendly_name":"Living Room Light"}`},
		{"switch.desk", `{"friendly_name":"Desk Switch"}`},
		{"automation.night_lights", `{"friendly_name":"Night Lights"}`},
	}
	metaID := map[string]int64{}
	attrID := map[string]int64{}
	for _, sp := range specs {
		metaID[sp.id] = insertID("INSERT INTO states_meta (entity_id) VALUES (?)", sp.id)
		attrID[sp.id] = insertID("INSERT INTO state_attributes (hash, shared_attrs) VALUES (?, ?)", hashJSON(sp.attrs), sp.attrs)
	}

	// 90 days of daily states + last 48 hours of hourly states for history graphs.
	prevState := map[string]sql.NullInt64{}
	addState := func(entity, val string, tm time.Time, seq int) int64 {
		ts := toTS(tm)
		id := insertID("INSERT INTO states (state, last_changed_ts, last_reported_ts, last_updated_ts, old_state_id, attributes_id, origin_idx, context_id_bin, metadata_id) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?)",
			val, ts, ts, ts, prevState[entity], attrID[entity], ctxBin(seq), metaID[entity])
		prevState[entity] = sql.NullInt64{Int64: id, Valid: true}
		return id
	}

	seq := 1
	for d := 90; d >= 2; d-- {
		tm := now.Add(-time.Duration(d) * 24 * time.Hour)
		addState("sensor.grid_import", fmt.Sprintf("%.2f", float64(90-d)*12.5), tm, seq)
		addState("sensor.grid_export", fmt.Sprintf("%.2f", float64(90-d)*3.2), tm, seq+1)
		addState("sensor.solar_energy", fmt.Sprintf("%.2f", float64(90-d)*9.4), tm, seq+2)
		addState("sensor.gas_meter", fmt.Sprintf("%.2f", float64(90-d)*1.8), tm, seq+3)
		addState("sensor.water_meter", fmt.Sprintf("%.2f", float64(90-d)*0.35), tm, seq+4)
		addState("sensor.home_power", fmt.Sprintf("%.0f", 450.0+float64((d%7)*80)), tm, seq+5)
		addState("sensor.living_room_temperature", fmt.Sprintf("%.1f", 20.5+float64(d%4)*0.4), tm, seq+6)
		seq += 10
	}
	for h := 48; h >= 1; h-- {
		tm := now.Add(-time.Duration(h) * time.Hour)
		addState("sensor.grid_import", fmt.Sprintf("%.2f", 1100.0+float64(48-h)*0.5), tm, seq)
		addState("sensor.grid_export", fmt.Sprintf("%.2f", 280.0+float64(48-h)*0.15), tm, seq+1)
		addState("sensor.solar_energy", fmt.Sprintf("%.2f", 820.0+float64(48-h)*0.4), tm, seq+2)
		addState("sensor.gas_meter", fmt.Sprintf("%.2f", 160.0+float64(48-h)*0.08), tm, seq+3)
		addState("sensor.water_meter", fmt.Sprintf("%.2f", 31.0+float64(48-h)*0.02), tm, seq+4)
		addState("sensor.home_power", fmt.Sprintf("%.0f", 500.0+float64((48-h)%12)*45), tm, seq+5)
		addState("sensor.living_room_temperature", fmt.Sprintf("%.1f", 21.0+float64((48-h)%6)*0.2), tm, seq+6)
		addState("sensor.co2_intensity", fmt.Sprintf("%.0f", 220.0+float64((48-h)%8)*15), tm, seq+7)
		if h%2 == 0 {
			addState("light.living_room", "on", tm, seq+8)
			addState("switch.desk", "off", tm, seq+9)
		} else {
			addState("light.living_room", "off", tm, seq+8)
			addState("switch.desk", "on", tm, seq+9)
		}
		seq += 20
	}

	// Events for logbook (automation_triggered + attributed state_changed).
	autoTrigType := insertID("INSERT INTO event_types (event_type) VALUES (?)", "automation_triggered")
	autoData := `{"name":"Night Lights","entity_id":"automation.night_lights"}`
	autoDataID := insertID("INSERT INTO event_data (hash, shared_data) VALUES (?, ?)", hashJSON(autoData), autoData)
	for h := 24; h >= 2; h -= 4 {
		tm := now.Add(-time.Duration(h) * time.Hour)
		cBin := ctxBin(50000 + h)
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO events (origin_idx, time_fired_ts, data_id, context_id_bin, event_type_id) VALUES (0, ?, ?, ?, ?)",
			toTS(tm), autoDataID, cBin, autoTrigType); err != nil {
			t.Fatal(err)
		}
		ts := toTS(tm.Add(time.Second))
		id := insertID("INSERT INTO states (state, last_changed_ts, last_reported_ts, last_updated_ts, old_state_id, attributes_id, origin_idx, context_id_bin, context_parent_id_bin, metadata_id) VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?, ?)",
			"on", ts, ts, ts, prevState["light.living_room"], attrID["light.living_room"], ctxBin(60000+h), cBin, metaID["light.living_room"])
		prevState["light.living_room"] = sql.NullInt64{Int64: id, Valid: true}
	}

	// Statistics metadata + 90 days (2,160 hours) of hourly statistics + recent 5-min statistics.
	type statSpec struct {
		id       string
		unit     string
		uclass   any
		hasMean  int
		hasSum   int
		meanType int
		base     float64
		step     float64
	}
	statsSpecs := []statSpec{
		{"sensor.grid_import", "kWh", "energy", 0, 1, 0, 0, 0.52},
		{"sensor.grid_export", "kWh", "energy", 0, 1, 0, 0, 0.14},
		{"sensor.solar_energy", "kWh", "energy", 0, 1, 0, 0, 0.40},
		{"sensor.gas_meter", "m³", "gas", 0, 1, 0, 0, 0.08},
		{"sensor.water_meter", "m³", "water", 0, 1, 0, 0, 0.015},
		{"sensor.home_power", "W", "power", 1, 0, 1, 520, 0},
		{"sensor.living_room_temperature", "°C", "temperature", 1, 0, 1, 21.2, 0},
		{"sensor.co2_intensity", "gCO2eq/kWh", nil, 1, 0, 1, 240, 0},
	}
	statMetaID := map[string]int64{}
	for _, s := range statsSpecs {
		statMetaID[s.id] = insertID(
			"INSERT INTO statistics_meta (statistic_id, source, unit_of_measurement, unit_class, has_mean, has_sum, name, mean_type) VALUES (?, 'recorder', ?, ?, ?, ?, NULL, ?)",
			s.id, s.unit, s.uclass, s.hasMean, s.hasSum, s.meanType)
	}

	endHour := now.Truncate(time.Hour)
	const hours90d = 90 * 24
	startHour := endHour.Add(-time.Duration(hours90d) * time.Hour)
	createdTS := toTS(now)

	hourStmt, err := tx.PrepareContext(ctx,
		"INSERT INTO statistics (created_ts, metadata_id, start_ts, mean, mean_weight, min, max, state, sum) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hourStmt.Close() }()

	for i := range hours90d {
		hStart := startHour.Add(time.Duration(i) * time.Hour)
		sTS := toTS(hStart)
		for _, sp := range statsSpecs {
			if sp.hasSum == 1 {
				val := sp.base + float64(i+1)*sp.step
				if _, err := hourStmt.ExecContext(ctx, createdTS, statMetaID[sp.id], sTS, nil, nil, nil, nil, val, val); err != nil {
					t.Fatal(err)
				}
			} else {
				mean := sp.base + float64(i%24)*0.5
				if _, err := hourStmt.ExecContext(ctx, createdTS, statMetaID[sp.id], sTS, mean, 3600.0, mean-2.0, mean+2.0, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	// Short-term 5-minute statistics for the last 6 hours.
	end5m := now.Truncate(5 * time.Minute)
	start5m := end5m.Add(-6 * time.Hour)
	stStmt, err := tx.PrepareContext(ctx,
		"INSERT INTO statistics_short_term (created_ts, metadata_id, start_ts, mean, mean_weight, min, max, state, sum) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stStmt.Close() }()

	const slots6h = 6 * 12
	for i := range slots6h {
		pStart := start5m.Add(time.Duration(i) * 5 * time.Minute)
		sTS := toTS(pStart)
		for _, sp := range statsSpecs {
			if sp.hasSum == 1 {
				val := float64(hours90d)*sp.step + float64(i+1)*(sp.step/12.0)
				if _, err := stStmt.ExecContext(ctx, createdTS, statMetaID[sp.id], sTS, nil, nil, nil, nil, val, val); err != nil {
					t.Fatal(err)
				}
			} else {
				mean := sp.base + float64(i%12)*0.25
				if _, err := stStmt.ExecContext(ctx, createdTS, statMetaID[sp.id], sTS, mean, 300.0, mean-1.0, mean+1.0, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
		}
	}

	if _, err := tx.ExecContext(ctx, "INSERT INTO statistics_runs (start) VALUES (?)", fmtDT(end5m.Add(-5*time.Minute))); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func seedLiveEnergySources(t *testing.T, in *Instance) {
	t.Helper()
	set := func(id, val string, attrs ...any) {
		t.Helper()
		if err := in.Hass.States.Set(id, val, pyval.DictOf(attrs...), core.SetOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	set("sensor.grid_import", "1125.0", "device_class", "energy", "state_class", "total_increasing", "unit_of_measurement", "kWh", "friendly_name", "Grid Import")
	set("sensor.grid_export", "288.0", "device_class", "energy", "state_class", "total_increasing", "unit_of_measurement", "kWh", "friendly_name", "Grid Export")
	set("sensor.solar_energy", "840.0", "device_class", "energy", "state_class", "total_increasing", "unit_of_measurement", "kWh", "friendly_name", "Solar Energy")
	set("sensor.gas_meter", "164.0", "device_class", "gas", "state_class", "total_increasing", "unit_of_measurement", "m³", "friendly_name", "Gas Meter")
	set("sensor.water_meter", "32.0", "device_class", "water", "state_class", "total_increasing", "unit_of_measurement", "m³", "friendly_name", "Water Meter")
	set("sensor.home_power", "620", "device_class", "power", "state_class", "measurement", "unit_of_measurement", "W", "friendly_name", "Home Power")
	set("sensor.living_room_temperature", "21.5", "device_class", "temperature", "state_class", "measurement", "unit_of_measurement", "°C", "friendly_name", "Living Room Temperature")
	set("sensor.co2_intensity", "245", "state_class", "measurement", "unit_of_measurement", "gCO2eq/kWh", "friendly_name", "CO2 Intensity")
	set("light.living_room", "on", "friendly_name", "Living Room Light")
	in.Hass.BlockTillDone()
}

// TestStage6ExitCheck exercises the integrated Stage 6 stack (recorder,
// history, logbook, statistics, energy) on a months-old (90-day)
// schema-53 database on both SQLite and MariaDB (when HAGO_MARIADB_URL is set).
func TestStage6ExitCheck(t *testing.T) {
	if os.Getenv("HAGO_MARIADB_URL") == "" {
		t.Parallel()
	}
	for _, b := range stage6Backends(t) {
		t.Run(b.name, func(t *testing.T) {
			dir, base, now := seedMonthsOldStage6(t, b)
			logs := &exitLogs{}
			in, err := Start(Options{ConfigDir: dir, HTTP: true, Recorder: true, Log: slog.New(logs)})
			if err != nil {
				t.Fatal(err)
			}
			stopped := false
			defer func() {
				if !stopped {
					in.Stop(context.Background())
				}
			}()
			if in.Recorder == nil {
				t.Fatalf("recorder nil; logs=%q", logs.take(dir))
			}
			for _, comp := range []string{"recorder", "history", "logbook", "energy", "sensor.energy"} {
				if !in.Config.Components().Has(comp) {
					t.Errorf("component %q not loaded", comp)
				}
			}
			seedLiveEnergySources(t, in)
			if !in.Recorder.Flush(context.Background()) {
				t.Fatal("recorder flush failed")
			}

			token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
			ws := dialStage5WS(t, base, token)

			// 1. Recorder info & statistics over 90 days.
			info := ws.call(t, "recorder/info", nil).(map[string]any)
			if info["recording"] != true || info["thread_running"] != true {
				t.Errorf("recorder/info = %v", info)
			}
			statIDs := ws.call(t, "recorder/list_statistic_ids", nil).([]any)
			if len(statIDs) < 8 {
				t.Errorf("list_statistic_ids len = %d, want >= 8", len(statIDs))
			}
			meta := ws.call(t, "recorder/get_statistics_metadata", map[string]any{
				"statistic_ids": []string{"sensor.grid_import", "sensor.home_power"},
			}).([]any)
			if len(meta) != 2 {
				t.Errorf("get_statistics_metadata len = %d, want 2", len(meta))
			}
			stats90d := ws.call(t, "recorder/statistics_during_period", map[string]any{
				"start_time":    now.Add(-90 * 24 * time.Hour).Format(time.RFC3339),
				"end_time":      now.Format(time.RFC3339),
				"statistic_ids": []string{"sensor.grid_import", "sensor.home_power"},
				"period":        "month",
			}).(map[string]any)
			if rows, _ := stats90d["sensor.grid_import"].([]any); len(rows) < 3 {
				t.Errorf("90d monthly statistics rows = %d, want >= 3", len(rows))
			}
			singlePeriod := ws.call(t, "recorder/statistic_during_period", map[string]any{
				"statistic_id": "sensor.grid_import",
				"fixed_period": map[string]any{
					"start_time": now.Add(-30 * 24 * time.Hour).Format(time.RFC3339),
					"end_time":   now.Format(time.RFC3339),
				},
				"types": []string{"change"},
			}).(map[string]any)
			if ch, ok := singlePeriod["change"].(float64); !ok || ch <= 0 {
				t.Errorf("statistic_during_period = %v", singlePeriod)
			}
			_ = ws.call(t, "recorder/validate_statistics", nil)
			_ = ws.call(t, "recorder/update_statistics_issues", nil)

			// 2. History WS + REST across old and recent ranges, plus live stream.
			histWS := ws.call(t, "history/history_during_period", map[string]any{
				"start_time": now.Add(-7 * 24 * time.Hour).Format(time.RFC3339),
				"end_time":   now.Format(time.RFC3339),
				"entity_ids": []string{"sensor.grid_import", "sensor.living_room_temperature"},
			}).(map[string]any)
			if rows, _ := histWS["sensor.grid_import"].([]any); len(rows) < 40 {
				t.Errorf("history/history_during_period rows = %d, want >= 40", len(rows))
			}
			req, _ := http.NewRequest("GET", base+"/api/history/period/"+now.Add(-24*time.Hour).Format(time.RFC3339)+
				"?filter_entity_id=sensor.grid_import", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var restHist [][]map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&restHist)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 || len(restHist) != 1 || len(restHist[0]) < 20 {
				t.Errorf("REST history status=%d groups=%d", resp.StatusCode, len(restHist))
			}

			// 3. Logbook WS + REST.
			lbWS := ws.call(t, "logbook/get_events", map[string]any{
				"start_time": now.Add(-24 * time.Hour).Format(time.RFC3339),
				"end_time":   now.Format(time.RFC3339),
				"entity_ids": []string{"light.living_room"},
			}).([]any)
			if len(lbWS) < 3 {
				t.Errorf("logbook/get_events len = %d, want >= 3", len(lbWS))
			}
			req, _ = http.NewRequest("GET", base+"/api/logbook/"+now.Add(-24*time.Hour).Format(time.RFC3339)+
				"?entity=light.living_room", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err = http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			var restLB []map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&restLB)
			_ = resp.Body.Close()
			if resp.StatusCode != 200 || len(restLB) < 3 {
				t.Errorf("REST logbook status=%d entries=%d", resp.StatusCode, len(restLB))
			}

			// 4. Energy WS + live cost sensor update.
			prefs := ws.call(t, "energy/get_prefs", nil).(map[string]any)
			if src, _ := prefs["energy_sources"].([]any); len(src) != 4 {
				t.Errorf("energy_sources len = %d, want 4", len(src))
			}
			eInfo := ws.call(t, "energy/info", nil).(map[string]any)
			if cs, _ := eInfo["cost_sensors"].(map[string]any); cs["sensor.grid_import"] != "sensor.grid_import_cost" {
				t.Errorf("energy/info cost_sensors = %v", cs)
			}
			val := ws.call(t, "energy/validate", nil).(map[string]any)
			for _, k := range []string{"energy_sources", "device_consumption", "device_consumption_water", "device_consumption_gas"} {
				arr, _ := val[k].([]any)
				for _, entry := range arr {
					if issues, _ := entry.([]any); len(issues) != 0 {
						t.Errorf("energy/validate %s has issues: %v", k, entry)
					}
				}
			}
			fossil := ws.call(t, "energy/fossil_energy_consumption", map[string]any{
				"start_time":           now.Add(-48 * time.Hour).Format(time.RFC3339),
				"end_time":             now.Format(time.RFC3339),
				"energy_statistic_ids": []string{"sensor.grid_import"},
				"co2_statistic_id":     "sensor.co2_intensity",
				"period":               "day",
			}).(map[string]any)
			if len(fossil) == 0 {
				t.Errorf("fossil_energy_consumption empty")
			}

			// 5. Live history/stream + logbook/event_stream + cost sensor update.
			streamWS := dialStage5WS(t, base, token)
			histSubID := 1
			streamWS.send(t, map[string]any{
				"id":         histSubID,
				"type":       "history/stream",
				"start_time": now.Add(-time.Hour).Format(time.RFC3339),
				"entity_ids": []string{"light.living_room"},
			})
			for {
				m := streamWS.read(t)
				if rid, _ := m["id"].(float64); int(rid) == histSubID && m["type"] == "result" {
					if m["success"] != true {
						t.Fatalf("history/stream subscribe failed: %v", m)
					}
					break
				}
			}
			if err := in.Hass.States.Set("light.living_room", "off",
				pyval.DictOf("friendly_name", "Living Room Light"), core.SetOptions{}); err != nil {
				t.Fatal(err)
			}
			gotLiveHist := false
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				m := streamWS.read(t)
				if rid, _ := m["id"].(float64); int(rid) == histSubID && m["type"] == "event" {
					ev, _ := m["event"].(map[string]any)
					states, _ := ev["states"].(map[string]any)
					if list, _ := states["light.living_room"].([]any); len(list) > 0 {
						gotLiveHist = true
						break
					}
				}
			}
			if !gotLiveHist {
				t.Errorf("history/stream did not deliver live state update")
			}

			// Trigger a live energy reading change -> cost sensor updates and persists.
			if err := in.Hass.States.Set("sensor.grid_import", "1129.0",
				pyval.DictOf("device_class", "energy", "state_class", "total_increasing", "unit_of_measurement", "kWh", "friendly_name", "Grid Import"),
				core.SetOptions{}); err != nil {
				t.Fatal(err)
			}
			waitState(t, in, "sensor.grid_import_cost", "1.0")
			if !in.Recorder.Flush(context.Background()) {
				t.Fatal("flush after cost update failed")
			}

			in.Stop(context.Background())
			stopped = true
			for _, l := range logs.take(dir) {
				t.Errorf("unexpected log on first run: %s", l)
			}
			var verifyDB *sql.DB
			if b.name == "sqlite" {
				verifyDB, err = sql.Open("sqlite", filepath.Join(dir, recorder.DefaultDBFile))
				if err != nil {
					t.Fatal(err)
				}
			} else {
				verifyDB = b.open(t)
			}
			var openRuns, badRuns int
			if err := verifyDB.QueryRow("SELECT COUNT(*) FROM recorder_runs WHERE " + b.quote("end") + " IS NULL").Scan(&openRuns); err != nil {
				t.Fatal(err)
			}
			if err := verifyDB.QueryRow("SELECT COUNT(*) FROM recorder_runs WHERE closed_incorrect != 0").Scan(&badRuns); err != nil {
				t.Fatal(err)
			}
			_ = verifyDB.Close()
			if openRuns != 0 || badRuns != 0 {
				t.Errorf("recorder_runs after stop: open=%d bad=%d", openRuns, badRuns)
			}

			// Reopen cleanly on the same DB.
			logs = &exitLogs{}
			in2, err := Start(Options{ConfigDir: dir, HTTP: true, Recorder: true, Log: slog.New(logs)})
			if err != nil {
				t.Fatal(err)
			}
			defer in2.Stop(context.Background())
			if in2.Recorder == nil {
				t.Fatalf("reopen recorder nil; logs=%q", logs.take(dir))
			}
			for _, l := range logs.take(dir) {
				t.Errorf("unexpected log on reopen: %s", l)
			}
		})
	}
}

// TestStage6ExitCheckBrowser drives the stock embedded frontend's history,
// logbook and energy views in headless Chrome against a months-old (90-day)
// schema-53 database on both SQLite and MariaDB (when HAGO_MARIADB_URL is set).
func TestStage6ExitCheckBrowser(t *testing.T) {
	if os.Getenv("HAGO_MARIADB_URL") == "" {
		t.Parallel()
	}
	chromeBin := findChromeBinary()
	if chromeBin == "" {
		t.Skip("no headless Chrome binary found")
	}
	for _, b := range stage6Backends(t) {
		t.Run(b.name, func(t *testing.T) {
			dir, base, _ := seedMonthsOldStage6(t, b)
			in, err := Start(Options{ConfigDir: dir, HTTP: true, Recorder: true, Log: slog.New(slog.DiscardHandler)})
			if err != nil {
				t.Fatal(err)
			}
			defer in.Stop(context.Background())
			if in.Recorder == nil {
				t.Fatal("recorder nil")
			}
			seedLiveEnergySources(t, in)
			_ = in.Recorder.Flush(context.Background())

			token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")

			l, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			cdpPort := l.Addr().(*net.TCPAddr).Port
			_ = l.Close()
			profile := t.TempDir()
			cmd := exec.Command(chromeBin, "--headless=new", "--no-sandbox", "--no-first-run",
				fmt.Sprintf("--remote-debugging-port=%d", cdpPort),
				"--user-data-dir="+profile, "--lang=en-US", "--window-size=1280,900", "about:blank")
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				_ = cmd.Wait()
			}()

			wsURL := waitStage5ChromeCDP(t, cdpPort)
			ctx := context.Background()
			cdp, _, err := websocket.Dial(ctx, wsURL, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer cdp.CloseNow()
			cdp.SetReadLimit(-1)

			knownUnknownWS := map[string]bool{
				"search/related": true, // search not implemented yet (browserMissing)
			}
			var pageExceptions []string
			var wsErrors []string
			sentWS := map[int64]string{}
			handleCDPEvent := func(msg map[string]any) {
				p, _ := msg["params"].(map[string]any)
				switch msg["method"] {
				case "Runtime.exceptionThrown":
					pageExceptions = append(pageExceptions, fmt.Sprint(p["exceptionDetails"]))
				case "Network.webSocketFrameSent", "Network.webSocketFrameReceived":
					resp, _ := p["response"].(map[string]any)
					raw, _ := resp["payloadData"].(string)
					var frames []map[string]any
					if strings.HasPrefix(raw, "[") {
						_ = json.Unmarshal([]byte(raw), &frames)
					} else if strings.HasPrefix(raw, "{") {
						var single map[string]any
						if json.Unmarshal([]byte(raw), &single) == nil {
							frames = []map[string]any{single}
						}
					}
					for _, f := range frames {
						id, ok := f["id"].(float64)
						if !ok {
							continue
						}
						if msg["method"] == "Network.webSocketFrameSent" {
							sentWS[int64(id)] = fmt.Sprint(f["type"])
						} else if f["type"] == "result" && f["success"] == false {
							cmdType := sentWS[int64(id)]
							errObj, _ := f["error"].(map[string]any)
							if errObj["code"] == "unknown_command" && knownUnknownWS[cmdType] {
								continue
							}
							wsErrors = append(wsErrors, fmt.Sprintf("%s -> %v", cmdType, f["error"]))
						}
					}
				}
			}
			nextID := 0
			cdpCall := func(method string, params map[string]any) map[string]any {
				t.Helper()
				nextID++
				id := nextID
				req := map[string]any{"id": id, "method": method, "params": params}
				b, _ := json.Marshal(req)
				if err := cdp.Write(ctx, websocket.MessageText, b); err != nil {
					t.Fatal(err)
				}
				for {
					_, rb, err := cdp.Read(ctx)
					if err != nil {
						t.Fatal(err)
					}
					var msg map[string]any
					if err := json.Unmarshal(rb, &msg); err != nil {
						continue
					}
					if _, isEvent := msg["method"].(string); isEvent {
						handleCDPEvent(msg)
					}
					if rid, ok := msg["id"].(float64); ok && int(rid) == id {
						res, _ := msg["result"].(map[string]any)
						return res
					}
				}
			}
			eval := func(expr string) any {
				res := cdpCall("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
				r, _ := res["result"].(map[string]any)
				return r["value"]
			}

			tokJSON, _ := json.Marshal(map[string]any{
				"access_token": token,
				"token_type":   "Bearer",
				"expires_in":   1800,
				"hassUrl":      base,
				"clientId":     base + "/",
				"expires":      time.Now().UnixMilli() + 1800*1000,
			})
			cdpCall("Page.enable", nil)
			cdpCall("Runtime.enable", nil)
			cdpCall("Network.enable", nil)
			cdpCall("Page.navigate", map[string]any{"url": base + "/"})
			time.Sleep(300 * time.Millisecond)
			eval(fmt.Sprintf("localStorage.setItem('hassTokens', %s)", strconv.Quote(string(tokJSON))))

			for _, view := range []struct {
				path string
				tag  string
			}{
				{"/history", "ha-panel-history"},
				{"/logbook", "ha-panel-logbook"},
				{"/energy", "ha-panel-energy"},
				{"/config/energy", "ha-config-energy"},
			} {
				cdpCall("Page.navigate", map[string]any{"url": base + view.path})
				deadline := time.Now().Add(10 * time.Second)
				mounted := false
				for time.Now().Before(deadline) {
					ok, _ := eval(fmt.Sprintf(`(() => {
						const ha = document.querySelector('home-assistant');
						if (!ha || !ha.hass?.states?.['sensor.grid_import']) return false;
						const findTag = (root, tag) => {
							if (!root) return false;
							if (root.querySelector?.(tag)) return true;
							for (const el of root.querySelectorAll?.('*') || []) {
								if (el.shadowRoot && findTag(el.shadowRoot, tag)) return true;
							}
							return false;
						};
						return findTag(ha.shadowRoot, %q);
					})()`, view.tag)).(bool)
					if ok {
						mounted = true
						break
					}
					time.Sleep(150 * time.Millisecond)
				}
				if !mounted {
					t.Errorf("%s did not mount %s", view.path, view.tag)
				}
				time.Sleep(800 * time.Millisecond)
				_ = eval("1")
			}
			if len(wsErrors) > 0 {
				t.Errorf("unexpected Chrome WS errors: %v", wsErrors)
			}
			if len(pageExceptions) > 0 {
				t.Fatalf("unexpected Chrome page exceptions: %v", pageExceptions)
			}
		})
	}
}
