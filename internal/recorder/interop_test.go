package recorder

import (
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// TestInterop is the cross-open check: hago and the pinned HA take turns
// on one database, starting from either side; each start must be silent
// (no migration, no warning) and add one cleanly ended run, a state and
// an event whose shared rows the other side reuses. It runs real
// HA through tools/golden/recorder_cases.py open, so it needs run.sh's
// venv: HAGO_RECORDER_INTEROP=1 enables it (tools/golden/run.sh
// recorder-interop), on MariaDB too when HAGO_MARIADB_URL is set.
func TestInterop(t *testing.T) {
	if os.Getenv("HAGO_RECORDER_INTEROP") == "" {
		t.Skip("HAGO_RECORDER_INTEROP not set (tools/golden/run.sh recorder-interop)")
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	backends := map[string]func(t *testing.T) (backend, string){
		"sqlite": func(t *testing.T) (backend, string) {
			dir := t.TempDir()
			return &sqliteBackend{dir: dir, path: filepath.Join(dir, DefaultDBFile)}, dir
		},
	}
	if s := os.Getenv("HAGO_MARIADB_URL"); s != "" {
		backends["mariadb"] = func(*testing.T) (backend, string) { return &mariadbBackend{server: s}, s }
	}
	for name, mk := range backends {
		for _, first := range []string{"hago", "ha"} {
			t.Run(name+"/"+first+"_first", func(t *testing.T) {
				b, target := mk(t)
				b.reset(t)
				order := []string{"hago", "ha", "hago", "ha"}
				if first == "ha" {
					order = []string{"ha", "hago", "ha", "hago"}
				}
				for i, who := range order {
					var logs [][3]string
					var setup bool
					if who == "hago" {
						capture := &captureLog{}
						setup = hagoWrites(t, b, capture, i+1)
						logs = capture.lines
					} else {
						out := filepath.Join(t.TempDir(), "open.json")
						haOpen(t, repo, target, out)
						raw, err := os.ReadFile(out)
						if err != nil {
							t.Fatal(err)
						}
						var step goldenStep
						if err := json.Unmarshal(raw, &step); err != nil {
							t.Fatal(err)
						}
						logs, setup = step.Logs, step.Setup != nil && *step.Setup
					}
					if !setup || len(logs) != 0 {
						t.Fatalf("start %d (%s): setup=%v logs %q", i+1, who, setup, logs)
					}
					rows := bookkeeping(t, b)
					runs := rows["recorder_runs"].([]any)
					if len(runs) != i+1 {
						t.Fatalf("start %d (%s): %d runs", i+1, who, len(runs))
					}
					for _, r := range runs {
						if r := r.(map[string]any); r["closed_incorrect"] != int64(0) || r["end"] == nil {
							t.Errorf("start %d (%s): run %v", i+1, who, r)
						}
					}
					if sc := rows["schema_changes"].([]any); len(sc) != 1 || sc[0].(map[string]any)["schema_version"] != int64(SchemaVersion) {
						t.Errorf("start %d (%s): schema_changes %v", i+1, who, sc)
					}
					if mc := rows["migration_changes"].([]any); len(mc) != 0 {
						t.Errorf("start %d (%s): migration_changes %v", i+1, who, mc)
					}
					checkInteropRows(t, b, i+1, who)
				}
			})
		}
	}
}

// haOpen starts the pinned HA once on the database (run.sh's venv and
// environment).
func haOpen(t *testing.T, repo, target, out string) {
	t.Helper()
	haCore := envOr("HA_CORE", filepath.Join(repo, "scratch/github.com/home-assistant/core"))
	venv := envOr("VENV", filepath.Join(repo, "scratch/venv"))
	here := filepath.Join(repo, "tools/golden")
	cmd := exec.Command(filepath.Join(venv, "bin/python"), filepath.Join(here, "recorder_cases.py"), "open", target, out)
	cmd.Dir = haCore
	cmd.Env = append(os.Environ(), "PYTHONPYCACHEPREFIX="+filepath.Join(repo, "scratch/tmp-golden/pycache"), "PYTHONHASHSEED=0",
		"PYTHONPATH="+here+":"+haCore+":"+filepath.Join(haCore, "packages/pytest-homeassistant"))
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("HA: %v\n%s", err, b)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// hagoWrites starts hago's recorder on the database, records what
// recorder_cases.py's open step does (a state of sensor.interop and a
// hago_interop event), and reads back all wantCount states across HA
// and hago runs.
func hagoWrites(t *testing.T, b backend, capture *captureLog, wantCount int) bool {
	t.Helper()
	bus := core.NewBus(nil, slog.New(capture))
	states := core.NewStateMachine(bus, nil, slog.New(capture))
	r := New(Options{URL: b.url(), CommitInterval: 5, MaxRetries: 10, RetryWait: 3 * time.Second, Log: slog.New(capture), Bus: bus})
	r.Start()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	defer r.Stop(ctx)
	if !r.WaitReady(ctx) {
		return false
	}
	_ = bus.Fire(core.EventHomeAssistantStarted, nil, core.OriginLocal, nil)
	_ = states.Set("sensor.interop", strconv.FormatInt(time.Now().UnixNano(), 10), pyval.DictOf("friendly_name", "Interop"),
		core.SetOptions{})
	_ = bus.Fire("hago_interop", pyval.DictOf("x", int64(1)), core.OriginLocal, nil)
	if !r.Flush(ctx) {
		return false
	}
	hist, err := r.StateChangesDuringPeriod(ctx, time.Now().Add(-time.Hour), time.Time{}, "sensor.interop", false, false, 0, false)
	if err != nil {
		t.Errorf("start %d StateChangesDuringPeriod: %v", wantCount, err)
		return false
	}
	if len(hist["sensor.interop"]) != wantCount {
		t.Errorf("start %d StateChangesDuringPeriod count = %d, want %d", wantCount, len(hist["sensor.interop"]), wantCount)
	}
	for _, st := range hist["sensor.interop"] {
		if fn, _ := st.Attributes.GetStr("friendly_name"); fn != "Interop" {
			t.Errorf("start %d friendly_name = %v, want Interop", wantCount, fn)
		}
	}
	return true
}

// checkInteropRows: after n starts, each side's state and event share
// one states_meta, state_attributes, event_types and event_data row.
func checkInteropRows(t *testing.T, b backend, n int, who string) {
	t.Helper()
	db := b.db(t)
	defer func() { _ = db.Close() }()
	for q, want := range map[string]int{
		"SELECT COUNT(*) FROM states_meta WHERE entity_id = 'sensor.interop'":                          1,
		"SELECT COUNT(*) FROM state_attributes WHERE shared_attrs = '{\"friendly_name\":\"Interop\"}'": 1,
		"SELECT COUNT(*) FROM event_types WHERE event_type = 'hago_interop'":                           1,
		"SELECT COUNT(*) FROM event_data WHERE shared_data = '{\"x\":1}'":                              1,
		"SELECT COUNT(*) FROM states s JOIN states_meta m ON s.metadata_id = m.metadata_id " +
			"JOIN state_attributes a ON s.attributes_id = a.attributes_id WHERE m.entity_id = 'sensor.interop'": n,
		"SELECT COUNT(*) FROM events e JOIN event_types t ON e.event_type_id = t.event_type_id " +
			"JOIN event_data d ON e.data_id = d.data_id WHERE t.event_type = 'hago_interop'": n,
	} {
		var got int
		if err := db.QueryRow(q).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("start %d (%s): %s = %d, want %d", n, who, q, got, want)
		}
	}
}
