package recorder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// dialect is what differs between the database engines the recorder
// talks to (HA's SupportedDialect plus SQLAlchemy's dialect).
type dialect interface {
	// name is the SQLAlchemy dialect name ("sqlite", "mysql").
	name() string
	// open returns the pool; every new connection gets the per-connection
	// settings of setup_connection_for_dialect.
	open() (*sql.DB, error)
	// firstConnection runs the first-connection part of
	// setup_connection_for_dialect (WAL, the server version check).
	firstConnection(ctx context.Context, db *sql.DB) error
	// tables lists the existing tables.
	tables(ctx context.Context, db *sql.DB) (map[string]bool, error)
	// eventsHasTimeFiredIndex is the index test of _initialize_database.
	eventsHasTimeFiredIndex(ctx context.Context, db *sql.DB) (bool, error)
	ddl() []tableDDL
	// timeValue is a DATETIME_TYPE value as SQLAlchemy binds it.
	timeValue(t time.Time) any
	// quote quotes a column name that is a reserved word ("end").
	quote(col string) string
}

// errUnsupported is UnsupportedDialect: the recorder gives up without
// retrying.
var errUnsupported = errors.New("unsupported dialect")

// The minimum versions of util.py.
var (
	minSQLite  = []int{3, 40, 1}
	minMariaDB = []int{10, 3, 0}
	minMySQL   = []int{8, 0, 0}
)

var versionRe = regexp.MustCompile(`\d+(?:\.\d+)*`)

// parseVersion is _extract_version_from_server_response: the first
// dotted number in the server's answer.
func parseVersion(s string) []int {
	m := versionRe.FindString(s)
	if m == "" {
		return nil
	}
	var out []int
	for _, p := range strings.Split(m, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		out = append(out, n)
	}
	return out
}

func versionLess(a, b []int) bool {
	for i := range max(len(a), len(b)) {
		var x, y int
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			return x < y
		}
	}
	return false
}

func versionString(v []int) string {
	parts := make([]string, len(v))
	for i, n := range v {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ".")
}

// unsupportedVersion is _raise_if_version_unsupported.
func (r *Recorder) unsupportedVersion(server, engine string, minimum []int) error {
	// HA prints the version it parsed, else the server's answer.
	if v := parseVersion(server); v != nil {
		server = versionString(v)
	}
	r.log.Error(fmt.Sprintf("Version %s of %s is not supported; minimum supported version is %s. "+
		"Starting with Home Assistant 2022.6 this prevents the recorder from starting. "+
		"Please upgrade your database software", server, engine, versionString(minimum)), "logger", loggerUtil)
	return errUnsupported
}

// unsupportedDialect is _fail_unsupported_dialect.
func (r *Recorder) unsupportedDialect(name string) error {
	r.log.Error(fmt.Sprintf("Database %s is not supported; Home Assistant supports %s. "+
		"Starting with Home Assistant 2022.6 this prevents the recorder from starting. "+
		"Please migrate your database to a supported software",
		name, "MariaDB ≥ 10.3, MySQL ≥ 8.0, PostgreSQL ≥ 12, SQLite ≥ 3.31.0"), "logger", loggerUtil)
	return errUnsupported
}

// sqlTime is the text SQLAlchemy's SQLite DATETIME stores (and MySQL's
// DATETIME(6) shows): UTC, microseconds, no offset.
func sqlTime(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04:05.000000")
}

// parseSQLTime reads a DATETIME_TYPE value as a driver returns it.
func parseSQLTime(v any) (time.Time, bool) {
	switch x := v.(type) {
	case time.Time:
		return x.UTC(), true
	case string:
		return parseTimeText(x)
	case []byte:
		return parseTimeText(string(x))
	}
	return time.Time{}, false
}

func parseTimeText(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05.999999999Z07:00", time.RFC3339Nano} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), true
		}
	}
	return time.Time{}, false
}
