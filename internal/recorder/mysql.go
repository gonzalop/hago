package recorder

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// mysqlDialect is MariaDB and MySQL (SQLAlchemy's "mysql" dialect).
type mysqlDialect struct {
	cfg    *mysql.Config
	tlsErr error
	// slowDependentSubquery is DatabaseOptimizer.slow_dependent_subquery:
	// MySQL, not MariaDB.
	slowDependentSubquery bool
}

// newMySQL maps a mysql:// or mariadb:// URL (any driver) to the driver
// config. HA's per-connection settings are part of it: utf8mb4,
// wait_timeout and the UTC session time zone.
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
	host := u.Host
	if host == "" {
		host = "localhost"
	}
	if sock, ok := u.Param("unix_socket"); ok {
		cfg.Net, cfg.Addr = "unix", sock
	} else {
		port := u.Port
		if port == 0 {
			port = 3306
		}
		cfg.Net, cfg.Addr = "tcp", net.JoinHostPort(host, strconv.Itoa(port))
	}
	_ = cfg.Apply(mysql.Charset("utf8mb4", ""))
	cfg.ParseTime = true
	cfg.Loc = time.UTC
	cfg.Params = map[string]string{"wait_timeout": "28800", "time_zone": "'+00:00'"}
	tlsErr := configureMySQLTLS(cfg, u, host)
	return &mysqlDialect{cfg: cfg, tlsErr: tlsErr}
}

func parseMySQLBool(v string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

func configureMySQLTLS(cfg *mysql.Config, u *URL, host string) error {
	if raw, ok := u.Param("ssl_disabled"); ok {
		if b, valid := parseMySQLBool(raw); valid && b {
			cfg.TLSConfig = "false"
			cfg.TLS = nil
			return nil
		}
	}

	var requireTLS, preferred bool
	var verifyCert, verifyIdentity bool
	var verifyCertSet, verifyIdentitySet bool

	if mode, ok := u.Param("ssl_mode"); ok {
		switch strings.ToUpper(strings.TrimSpace(mode)) {
		case "DISABLED":
			cfg.TLSConfig = "false"
			cfg.TLS = nil
			return nil
		case "PREFERRED":
			requireTLS = true
			preferred = true
		case "REQUIRED":
			requireTLS = true
		case "VERIFY_CA":
			requireTLS = true
			verifyCert, verifyCertSet = true, true
		case "VERIFY_IDENTITY":
			requireTLS = true
			verifyCert, verifyCertSet = true, true
			verifyIdentity, verifyIdentitySet = true, true
		default:
			return fmt.Errorf("recorder: unsupported mysql ssl_mode %q", mode)
		}
	}

	if tlsParam, ok := u.Param("tls"); ok {
		switch strings.ToLower(strings.TrimSpace(tlsParam)) {
		case "false", "0":
			cfg.TLSConfig = "false"
			cfg.TLS = nil
			return nil
		case "true", "1":
			requireTLS = true
			verifyCert, verifyCertSet = true, true
			verifyIdentity, verifyIdentitySet = true, true
		case "skip-verify":
			requireTLS = true
			verifyCert, verifyCertSet = false, true
			verifyIdentity, verifyIdentitySet = false, true
		case "preferred":
			requireTLS = true
			preferred = true
		default:
			return fmt.Errorf("recorder: unsupported mysql tls %q", tlsParam)
		}
	}

	if raw, ok := u.Param("ssl"); ok {
		if b, valid := parseMySQLBool(raw); valid {
			if !b {
				cfg.TLSConfig = "false"
				cfg.TLS = nil
				return nil
			}
			requireTLS = true
			if !verifyCertSet {
				verifyCert = true
			}
			if !verifyIdentitySet {
				verifyIdentity = true
			}
		}
	}

	caPath, hasCA := u.Param("ssl_ca")
	certPath, hasCert := u.Param("ssl_cert")
	keyPath, hasKey := u.Param("ssl_key")
	if hasCA || hasCert || hasKey {
		requireTLS = true
	}
	if hasCA && !verifyCertSet {
		verifyCert = true
	}

	if raw, ok := u.Param("ssl_verify_cert"); ok {
		if b, valid := parseMySQLBool(raw); valid {
			requireTLS = true
			verifyCert = b
			verifyCertSet = true
		}
	}
	if raw, ok := u.Param("ssl_verify_identity"); ok {
		if b, valid := parseMySQLBool(raw); valid {
			requireTLS = true
			verifyIdentity = b
			verifyIdentitySet = true
			if b && !verifyCertSet {
				verifyCert = true
			}
		}
	}
	_ = verifyIdentitySet

	if !requireTLS && !preferred {
		return nil
	}

	tlsCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: host,
	}
	if hasCA && caPath != "" {
		pemBytes, err := os.ReadFile(caPath)
		if err != nil {
			return fmt.Errorf("recorder: reading mysql ssl_ca %q: %w", caPath, err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pemBytes) {
			return fmt.Errorf("recorder: parsing mysql ssl_ca %q: no valid PEM certificates", caPath)
		}
		tlsCfg.RootCAs = pool
	}
	if hasCert || hasKey {
		if certPath == "" || keyPath == "" {
			return errors.New("recorder: mysql ssl_cert and ssl_key must both be set")
		}
		pair, err := tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return fmt.Errorf("recorder: loading mysql client cert/key: %w", err)
		}
		tlsCfg.Certificates = []tls.Certificate{pair}
	}

	switch {
	case !verifyCert:
		tlsCfg.InsecureSkipVerify = true
	case !verifyIdentity:
		// VERIFY_CA: verify the chain against RootCAs (or system roots)
		// without matching the server hostname.
		roots := tlsCfg.RootCAs
		tlsCfg.InsecureSkipVerify = true
		tlsCfg.VerifyConnection = func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("recorder: mysql server presented no certificate")
			}
			opts := x509.VerifyOptions{
				Roots:         roots,
				Intermediates: x509.NewCertPool(),
			}
			for _, ic := range cs.PeerCertificates[1:] {
				opts.Intermediates.AddCert(ic)
			}
			_, err := cs.PeerCertificates[0].Verify(opts)
			return err
		}
	default:
		// VERIFY_IDENTITY: standard Go TLS verification (chain + ServerName).
		tlsCfg.InsecureSkipVerify = false
	}

	cfg.TLS = tlsCfg
	cfg.AllowFallbackToPlaintext = preferred
	return nil
}

func (d *mysqlDialect) name() string { return "mysql" }

func (d *mysqlDialect) open() (*sql.DB, error) {
	if d.tlsErr != nil {
		return nil, d.tlsErr
	}
	c, err := mysql.NewConnector(d.cfg)
	if err != nil {
		return nil, err
	}
	db := sql.OpenDB(c)
	// SQLAlchemy's default QueuePool, which HA uses for MySQL: pool_size 5
	// plus max_overflow 10. Bursts of frontend queries wait for a
	// connection instead of exhausting the server's max_connections.
	db.SetMaxOpenConns(mysqlPoolSize + mysqlMaxOverflow)
	db.SetMaxIdleConns(mysqlPoolSize)
	return db, nil
}

const (
	mysqlPoolSize    = 5
	mysqlMaxOverflow = 10
)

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
