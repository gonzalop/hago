package recorder

import (
	"context"
	"database/sql"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// mysqlDialect is MariaDB and MySQL (SQLAlchemy's "mysql" dialect).
type mysqlDialect struct {
	cfg *mysql.Config
	// slowDependentSubquery is DatabaseOptimizer.slow_dependent_subquery:
	// MySQL, not MariaDB.
	slowDependentSubquery bool
}

// newMySQL maps a mysql:// or mariadb:// URL (any driver) to the driver
// config. HA's per-connection settings are part of it: utf8mb4,
// wait_timeout and the UTC session time zone.
//
// shortcut: of the URL's query only charset (always utf8mb4 here) and
// unix_socket are understood; ssl options and the like are ignored.
func newMySQL(u *URL) *mysqlDialect {
	cfg := mysql.NewConfig()
	if u.Username != nil {
		cfg.User = *u.Username
	}
	if u.Password != nil {
		cfg.Passwd = *u.Password
	}
	if u.Database != nil {
		cfg.DBName = *u.Database
	}
	if sock, ok := u.Param("unix_socket"); ok {
		cfg.Net, cfg.Addr = "unix", sock
	} else {
		host, port := u.Host, u.Port
		if host == "" {
			host = "localhost"
		}
		if port == 0 {
			port = 3306
		}
		cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(host, strconv.Itoa(port))
	}
	_ = cfg.Apply(mysql.Charset("utf8mb4", ""))
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Params = map[string]string{"wait_timeout": "28800", "time_zone": "'+00:00'"}
	return &mysqlDialect{cfg: cfg}
}

func (d *mysqlDialect) name() string { return "mysql" }

func (d *mysqlDialect) open() (*sql.DB, error) {
	c, err := mysql.NewConnector(d.cfg)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(c), nil
}

func (d *mysqlDialect) firstConnection(ctx context.Context, db *sql.DB) error {
	var v string
	if err := db.QueryRowContext(ctx, "SELECT VERSION()").Scan(&v); err != nil {
		return err
	}
	ver := parseVersion(v)
	// shortcut: the LTS support and MariaDB range index regression repair
	// issues are not raised.
	if strings.Contains(strings.ToLower(v), "mariadb") {
		if ver == nil || versionLess(ver, minMariaDB) {
			return errVersion{v, "MariaDB", minMariaDB}
		}
		return nil
	}
	if ver == nil || versionLess(ver, minMySQL) {
		return errVersion{v, "MySQL", minMySQL}
	}
	d.slowDependentSubquery = true
	return nil
}

func (d *mysqlDialect) tables(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	return queryNames(ctx, db, "SHOW TABLES")
}

func (d *mysqlDialect) eventsHasTimeFiredIndex(ctx context.Context, db *sql.DB) (bool, error) {
	rows, err := db.QueryContext(ctx, "SELECT index_name, column_name FROM information_schema.statistics "+
		"WHERE table_schema = DATABASE() AND table_name = 'events' AND index_name <> 'PRIMARY' "+
		"ORDER BY index_name, seq_in_index")
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	cols := map[string][]string{}
	for rows.Next() {
		var idx, col string
		if err := rows.Scan(&idx, &col); err != nil {
			return false, err
		}
		cols[idx] = append(cols[idx], col)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, c := range cols {
		if slices.Equal(c, []string{"time_fired"}) || slices.Equal(c, []string{"time_fired_ts"}) {
			return true, nil
		}
	}
	return false, nil
}

func (d *mysqlDialect) ddl() []tableDDL { return mysqlDDL }

var mysqlDDL = parseDDL(schemaMySQL)

func (d *mysqlDialect) timeValue(t time.Time) any { return t.UTC().Truncate(time.Microsecond) }

func (d *mysqlDialect) quote(col string) string { return "`" + col + "`" }
