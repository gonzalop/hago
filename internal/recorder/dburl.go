package recorder

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// URL is a parsed SQLAlchemy database URL (sqlalchemy.engine.URL).
type URL struct {
	// Drivername is "backend" or "backend+driver".
	Drivername string
	Username   *string
	Password   *string
	Host       string
	Port       int // 0: none
	Database   *string
	Query      [][2]string
}

// urlPattern is _parse_url's pattern (matched at the start, like re.match).
var urlPattern = regexp.MustCompile(`^(?P<name>[\p{L}\p{N}_+]+)://` +
	`(?:(?P<username>[^:/]*)(?::(?P<password>[^@]*))?@)?` +
	`(?:(?:\[(?P<ipv6host>[^/?]+)\]|(?P<ipv4host>[^/:?]+))?(?::(?P<port>[^/?]*))?)?` +
	`(?:/(?P<database>[^?]*))?` +
	`(?:\?(?P<query>.*))?`)

// errURLParse is ArgumentError("Could not parse SQLAlchemy URL from given URL string").
var errURLParse = errors.New("Could not parse SQLAlchemy URL from given URL string") //nolint:staticcheck // SQLAlchemy's message

// ParseURL is sqlalchemy.make_url for a string.
func ParseURL(s string) (*URL, error) {
	m := urlPattern.FindStringSubmatchIndex(s)
	if m == nil {
		return nil, errURLParse
	}
	group := func(name string) (string, bool) {
		i := urlPattern.SubexpIndex(name)
		if m[2*i] < 0 {
			return "", false
		}
		return s[m[2*i]:m[2*i+1]], true
	}
	u := &URL{}
	u.Drivername, _ = group("name")
	opt := func(name string) *string {
		if v, ok := group(name); ok {
			v = unquote(v)
			return &v
		}
		return nil
	}
	u.Username, u.Password, u.Database = opt("username"), opt("password"), opt("database")
	if h, ok := group("ipv4host"); ok && h != "" {
		u.Host = h
	} else if h, ok := group("ipv6host"); ok {
		u.Host = h
	}
	if p, ok := group("port"); ok && p != "" {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return nil, err
		}
		u.Port = n
	}
	if q, ok := group("query"); ok {
		u.Query = parseQSL(q)
	}
	return u, nil
}

// Backend is get_backend_name.
func (u *URL) Backend() string {
	b, _, _ := strings.Cut(u.Drivername, "+")
	return b
}

// Driver is get_driver_name: the "+driver" part, else the dialect's
// default driver.
func (u *URL) Driver() string {
	if _, d, ok := strings.Cut(u.Drivername, "+"); ok {
		return d
	}
	switch u.Backend() {
	case "sqlite":
		return "pysqlite"
	case "mysql", "mariadb":
		return "mysqldb"
	case "postgresql":
		return "psycopg2"
	}
	return ""
}

// Param returns the last value of a query parameter.
func (u *URL) Param(key string) (string, bool) {
	v, ok := "", false
	for _, kv := range u.Query {
		if kv[0] == key {
			v, ok = kv[1], true
		}
	}
	return v, ok
}

// isFileSQLite is is_file_sqlite_url.
func (u *URL) isFileSQLite() bool {
	if u.Backend() != "sqlite" || u.Database == nil || *u.Database == "" {
		return false
	}
	return !strings.Contains(*u.Database, ":memory:")
}

// ValidateURL is validate_db_url: "" is allowed (the default database);
// the error is the probatio.Invalid message.
func ValidateURL(s string) error {
	if s == "" {
		return nil
	}
	u, err := ParseURL(s)
	if err != nil {
		return errors.New("Invalid database URL") //nolint:staticcheck // HA's message
	}
	if u.Backend() == "sqlite" && u.Driver() == "pysqlite" &&
		(u.Username != nil || u.Password != nil || u.Host != "" || u.Port != 0) {
		return errors.New("Invalid database URL") //nolint:staticcheck // HA's message
	}
	if u.Backend() == "sqlite" && !u.isFileSQLite() {
		return errors.New("In-memory SQLite database is not supported") //nolint:staticcheck // HA's message
	}
	return nil
}

// unquote is urllib.parse.unquote: %XX escapes are decoded, malformed ones
// are kept.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+3], 16, 8); err == nil {
				b.WriteByte(byte(n))
				i += 2
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// parseQSL is urllib.parse.parse_qsl(q) (blank values dropped).
func parseQSL(q string) [][2]string {
	var out [][2]string
	for field := range strings.SplitSeq(q, "&") {
		if field == "" {
			continue
		}
		k, v, ok := strings.Cut(field, "=")
		if !ok || v == "" {
			continue
		}
		dec := func(s string) string { return unquote(strings.ReplaceAll(s, "+", " ")) }
		out = append(out, [2]string{dec(k), dec(v)})
	}
	return out
}
