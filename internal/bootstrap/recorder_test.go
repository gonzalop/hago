package bootstrap

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	_ "modernc.org/sqlite"
)

// recorderConfigDir writes a config dir with the given configuration.yaml
// and an HTTP server on a free local port.
func recorderConfigDir(t *testing.T, yaml string) string {
	t.Helper()
	dir := t.TempDir()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	yaml += fmt.Sprintf("http:\n  server_host: 127.0.0.1\n  server_port: %d\n", port)
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func recorderRuns(t *testing.T, path string) (runs, ended int) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if err := db.QueryRow(`SELECT COUNT(*), COUNT("end") FROM recorder_runs`).Scan(&runs, &ended); err != nil {
		t.Fatal(err)
	}
	return runs, ended
}

// TestRecorderSetup: default_config sets the recorder up on the default
// database; it records states, and the run ends at shutdown (final write).
func TestRecorderSetup(t *testing.T) {
	dir := recorderConfigDir(t, "default_config:\n")
	logs := &exitLogs{}
	in, err := Start(Options{ConfigDir: dir, HTTP: true, Recorder: true, Log: slog.New(logs)})
	if err != nil {
		t.Fatal(err)
	}
	if in.Recorder == nil {
		in.Stop(context.Background())
		t.Fatalf("no recorder; logs %q", logs.take(dir))
	}
	path := filepath.Join(dir, "home-assistant_v2.db")
	if runs, ended := recorderRuns(t, path); runs != 1 || ended != 0 {
		t.Errorf("running: %d runs, %d ended", runs, ended)
	}
	for _, s := range []string{"purge", "purge_entities", "enable", "disable"} {
		if !in.Hass.Services.Has("recorder", s) {
			t.Errorf("no recorder.%s", s)
		}
	}
	for _, c := range []string{"history", "logbook"} {
		if !in.Config.Components().Has(c) {
			t.Errorf("%s not loaded", c)
		}
	}
	if err := in.Hass.States.Set("sensor.recorded", "1", nil, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	in.Stop(context.Background())
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM states s JOIN states_meta m ON s.metadata_id = m.metadata_id " +
		"WHERE m.entity_id = 'sensor.recorded' AND s.state = '1'").Scan(&n); err != nil || n != 1 {
		t.Errorf("recorded state: %d rows, %v", n, err)
	}
	_ = db.Close()
	if runs, ended := recorderRuns(t, path); runs != 1 || ended != 1 {
		t.Errorf("stopped: %d runs, %d ended", runs, ended)
	}
	for _, l := range logs.take(dir) {
		t.Errorf("unexpected log: %s", l)
	}
}

// TestRecorderSetupFails: a database newer than the pinned schema fails
// the recorder's setup as in HA; the instance still starts.
func TestRecorderSetupFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "r.db")
	dir := recorderConfigDir(t, "history:\nlogbook:\nrecorder:\n  db_url: sqlite:///"+path+"\n")
	logs := &exitLogs{}
	in, err := Start(Options{ConfigDir: dir, HTTP: true, Recorder: true, Log: slog.New(logs)})
	if err != nil {
		t.Fatal(err)
	}
	in.Stop(context.Background())
	if got := logs.take(dir); len(got) != 0 {
		t.Fatalf("first start logged %q", got)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO schema_changes (schema_version, changed) VALUES (54, '2030-01-01 00:00:00.000000')"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	logs = &exitLogs{}
	in, err = Start(Options{ConfigDir: dir, HTTP: true, Recorder: true, Log: slog.New(logs)})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Stop(context.Background())
	if in.Recorder != nil {
		t.Error("recorder set up on a newer schema")
	}
	got := logs.take(dir)
	for _, want := range []string{"ERROR Setup failed for 'recorder': Integration failed to initialize.",
		"ERROR Unable to set up dependencies of 'history'. Setup failed for dependencies: ['recorder']",
		"ERROR Setup failed for 'history': Could not setup dependencies: recorder",
		"ERROR Unable to set up dependencies of 'logbook'. Setup failed for dependencies: ['recorder']",
		"ERROR Setup failed for 'logbook': Could not setup dependencies: recorder"} {
		if !slices.Contains(got, want) {
			t.Errorf("no %q in logs %q", want, got)
		}
	}
	if in.Config.Components().Has("history") {
		t.Error("history loaded without the recorder")
	}
}
