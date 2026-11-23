package recorder

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestInterop is the cross-open check: hago and the pinned HA take turns
// on one database, starting from either side; each start must be silent
// (no migration, no warning) and add one cleanly ended run. It runs real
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
						res := runHago(t, b, capture)
						logs, setup = capture.lines, res["setup"] == true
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
