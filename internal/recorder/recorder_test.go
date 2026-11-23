package recorder

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseURL(t *testing.T) {
	str := func(s string) *string { return &s }
	for _, c := range []struct {
		in   string
		want URL
		back string
		drv  string
	}{
		{in: "sqlite:////config/home-assistant_v2.db", want: URL{Drivername: "sqlite", Database: str("/config/home-assistant_v2.db")},
			back: "sqlite", drv: "pysqlite"},
		{in: "mysql://hago:p%40ss@db.lan:3307/ha?charset=utf8mb4",
			want: URL{Drivername: "mysql", Username: str("hago"), Password: str("p@ss"), Host: "db.lan", Port: 3307, Database: str("ha"),
				Query: [][2]string{{"charset", "utf8mb4"}}}, back: "mysql", drv: "mysqldb"},
		{in: "mysql+pymysql://u@[::1]/ha?unix_socket=/run/mysqld/mysqld.sock",
			want: URL{Drivername: "mysql+pymysql", Username: str("u"), Host: "::1", Database: str("ha"),
				Query: [][2]string{{"unix_socket", "/run/mysqld/mysqld.sock"}}}, back: "mysql", drv: "pymysql"},
		{in: "postgresql://h/db", want: URL{Drivername: "postgresql", Host: "h", Database: str("db")}, back: "postgresql", drv: "psycopg2"},
	} {
		u, err := ParseURL(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if got, want := urlString(u), urlString(&c.want); got != want {
			t.Errorf("%s:\n got %s\nwant %s", c.in, got, want)
		}
		if u.Backend() != c.back || u.Driver() != c.drv {
			t.Errorf("%s: backend/driver %s/%s", c.in, u.Backend(), u.Driver())
		}
	}
	for _, bad := range []string{"not a url", "mysql://u@h:abc/db", "://x"} {
		if _, err := ParseURL(bad); err == nil {
			t.Errorf("%s: parsed", bad)
		}
	}
}

func urlString(u *URL) string {
	p := func(s *string) string {
		if s == nil {
			return "<nil>"
		}
		return *s
	}
	var q []string
	for _, kv := range u.Query {
		q = append(q, kv[0]+"="+kv[1])
	}
	return strings.Join([]string{u.Drivername, p(u.Username), p(u.Password), u.Host, strconv.Itoa(u.Port),
		p(u.Database), strings.Join(q, "&")}, "|")
}

func TestVersion(t *testing.T) {
	for _, c := range []struct {
		server string
		min    []int
		less   bool
	}{
		{"11.4.4-MariaDB-ubu2404", minMariaDB, false},
		{"10.2.44-MariaDB", minMariaDB, true},
		{"10.3.0-MariaDB", minMariaDB, false},
		{"3.40.0", minSQLite, true},
		{"3.51.2", minSQLite, false},
		{"8.0.36", minMySQL, false},
		{"5.7.44-log", minMySQL, true},
	} {
		if got := versionLess(parseVersion(c.server), c.min); got != c.less {
			t.Errorf("%s < %v = %v", c.server, c.min, got)
		}
	}
}

func TestStatisticsStartTime(t *testing.T) {
	now := time.Date(2026, 11, 22, 10, 7, 31, 5000, time.UTC)
	if got := statisticsStartTime(now); !got.Equal(time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("got %v", got)
	}
}

func start(t *testing.T, o Options) (*Recorder, *captureLog, *[]string, bool) {
	t.Helper()
	capture := &captureLog{}
	var notes []string
	o.Log = slog.New(capture)
	o.Notify = func(message, _ string) { notes = append(notes, message) }
	r := New(o)
	r.Start()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ok := r.WaitReady(ctx)
	r.Stop(ctx)
	return r, capture, &notes, ok
}

func TestRetriesThenGivesUp(t *testing.T) {
	// Nothing listens on port 1.
	_, capture, notes, ok := start(t, Options{URL: "mysql://u:p@127.0.0.1:1/db", MaxRetries: 2, RetryWait: 10 * time.Millisecond})
	if ok {
		t.Fatal("ready without a server")
	}
	var msgs []string
	for _, l := range capture.lines {
		msgs = append(msgs, l[2])
	}
	want := []string{"Error during connection setup: (retrying in 0 seconds)", "Error during connection setup: (retrying in 0 seconds)",
		"Recorder setup failed, recorder shutting down"}
	if strings.Join(msgs, "\n") != strings.Join(want, "\n") {
		t.Errorf("logs %q", msgs)
	}
	if len(*notes) != 1 || !strings.Contains((*notes)[0], "The recorder could not start") {
		t.Errorf("notifications %q", *notes)
	}
}

func TestUnsupportedDialect(t *testing.T) {
	for url, msg := range map[string]string{
		"postgresql://u@h/db":        "hago does not support PostgreSQL yet",
		"mssql+pyodbc://u@h/db":      "Database mssql is not supported",
		"sqlite+pysqlcipher:///x.db": "Database sqlite+pysqlcipher is not supported",
	} {
		_, capture, _, ok := start(t, Options{URL: url, MaxRetries: 3, RetryWait: time.Hour})
		if ok || len(capture.lines) != 2 || !strings.HasPrefix(capture.lines[0][2], msg) ||
			capture.lines[1][2] != "Recorder setup failed, recorder shutting down" {
			t.Errorf("%s: ok=%v logs %q", url, ok, capture.lines)
		}
	}
}

func TestPendingDataMigrations(t *testing.T) {
	path := filepath.Join(t.TempDir(), DefaultDBFile)
	url := "sqlite:///" + path
	if _, _, _, ok := start(t, Options{URL: url}); !ok {
		t.Fatal("fresh database not ready")
	}
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	// A database created at schema 30 and upgraded, whose live
	// event_id_post_migration has not finished.
	for _, q := range []string{"UPDATE schema_changes SET schema_version = 30",
		"INSERT INTO schema_changes (schema_version, changed) VALUES (53, '2026-01-01 00:00:00.000000')",
		"INSERT INTO migration_changes VALUES ('state_context_id_as_binary', 2), ('event_context_id_as_binary', 2), " +
			"('event_type_id_migration', 1), ('entity_id_migration', 1), ('entity_id_post_migration', 1), ('event_id_post_migration', 1)"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	_, capture, _, ok := start(t, Options{URL: url})
	if ok || len(capture.lines) != 1 || !strings.Contains(capture.lines[0][2], "unfinished data migrations (event_id_post_migration)") {
		t.Errorf("ok=%v logs %q", ok, capture.lines)
	}
}
