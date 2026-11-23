package recorder

import (
	"database/sql"
	"os"
	"regexp"
	"slices"
	"testing"
)

// The MariaDB tests need a throwaway server: HAGO_MARIADB_URL names it
// without a database (mysql://root:pw@127.0.0.1:3306); the database
// hago_golden on it is dropped and recreated per scenario, as
// tools/golden/recorder_cases.py does.

const mariadbTestDB = "hago_golden"

type mariadbBackend struct {
	server string
}

func mariadbServer(t *testing.T) string {
	t.Helper()
	s := os.Getenv("HAGO_MARIADB_URL")
	if s == "" {
		t.Skip("HAGO_MARIADB_URL not set (a throwaway MariaDB server, mysql://root:pw@127.0.0.1:3306)")
	}
	return s
}

func (b *mariadbBackend) url() string { return b.server + "/" + mariadbTestDB + "?charset=utf8mb4" }

func (b *mariadbBackend) open(t *testing.T, db string) *sql.DB {
	t.Helper()
	u, err := ParseURL(b.server + "/" + db)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := newMySQL(u).open()
	if err != nil {
		t.Fatal(err)
	}
	return conn
}

func (b *mariadbBackend) reset(t *testing.T) {
	t.Helper()
	db := b.open(t, "")
	defer func() { _ = db.Close() }()
	for _, q := range []string{"DROP DATABASE IF EXISTS " + mariadbTestDB,
		"CREATE DATABASE " + mariadbTestDB + " CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func (b *mariadbBackend) db(t *testing.T) *sql.DB { return b.open(t, mariadbTestDB) }

func (b *mariadbBackend) d() dialect { return &mysqlDialect{} }

var autoIncrementRe = regexp.MustCompile(` AUTO_INCREMENT=\d+`)

func (b *mariadbBackend) schema(t *testing.T) any {
	t.Helper()
	db := b.db(t)
	defer func() { _ = db.Close() }()
	names, err := queryNames(t.Context(), db, "SHOW TABLES")
	if err != nil {
		t.Fatal(err)
	}
	var sorted []string
	for n := range names {
		sorted = append(sorted, n)
	}
	slices.Sort(sorted)
	tables := map[string]any{}
	for _, n := range sorted {
		var name, ddl string
		if err := db.QueryRow("SHOW CREATE TABLE `"+n+"`").Scan(&name, &ddl); err != nil {
			t.Fatal(err)
		}
		tables[n] = autoIncrementRe.ReplaceAllString(ddl, "")
	}
	return map[string]any{"tables": tables}
}

func (b *mariadbBackend) files(*testing.T) []string { return nil }

func TestGoldenMariaDB(t *testing.T) {
	server := mariadbServer(t)
	g := loadGolden(t, "mariadb")
	checkDDL(t, g, &mysqlDialect{})
	replay(t, &mariadbBackend{server: server}, g, []string{"fresh", "reopen", "unclean", "newer", "older"})
}

func TestGoldenWriterMariaDB(t *testing.T) {
	replayWriter(t, &mariadbBackend{server: mariadbServer(t)}, "mariadb")
}
