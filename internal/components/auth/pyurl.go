package auth

import (
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/gonzalop/hago/internal/pyval"
)

// Python's urllib.parse (3.14) as indieauth uses it: urlsplit/urlparse
// semantics differ enough from net/url (no validation, lazy port parsing,
// params) that client id checks need the original.

const whatwgC0OrSpace = "\x00\x01\x02\x03\x04\x05\x06\x07\x08\t\n\x0b\x0c\r\x0e\x0f\x10\x11\x12\x13\x14\x15\x16\x17\x18\x19\x1a\x1b\x1c\x1d\x1e\x1f "

const schemeChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789+-."

var (
	usesParams   = set("", "ftp", "hdl", "prospero", "http", "imap", "https", "shttp", "rtsp", "rtsps", "rtspu", "sip", "sips", "mms", "sftp", "tel")
	usesRelative = set("", "ftp", "http", "gopher", "nntp", "imap", "wais", "file", "https", "shttp", "mms", "prospero", "rtsp", "rtsps", "rtspu", "sftp", "svn", "svn+ssh", "ws", "wss")
	usesNetloc   = set("", "ftp", "http", "gopher", "nntp", "telnet", "imap", "wais", "file", "mms", "https", "shttp", "snews", "prospero", "rtsp", "rtsps", "rtspu", "rsync", "svn", "svn+ssh", "sftp", "nfs", "git", "git+ssh", "ws", "wss", "itms-services")
)

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// opt is a Python str-or-None.
type opt struct {
	s  string
	ok bool
}

func some(s string) opt { return opt{s, true} }

// pyURL is urlparse's ParseResult (Params is empty for urlsplit).
type pyURL struct {
	Scheme, Netloc, Path, Params, Query, Fragment string
}

var ipvFuture = regexp.MustCompile(`\A[vV][a-fA-F0-9]+\..+\z`)

func checkBracketedHost(h string) error {
	if strings.HasPrefix(h, "v") || strings.HasPrefix(h, "V") {
		if !ipvFuture.MatchString(h) {
			return errors.New("IPvFuture address is invalid")
		}
		return nil
	}
	a, err := pyIPAddress(h)
	if err != nil {
		return err
	}
	if a.Is4() {
		return errors.New("An IPv4 address cannot be in brackets")
	}
	return nil
}

func checkBracketedNetloc(netloc string) error {
	_, hp := rpartition(netloc, "@")
	before, bracketed, open := strings.Cut(hp, "[")
	var host string
	if open {
		if before != "" {
			return errors.New("Invalid IPv6 URL")
		}
		var port string
		host, port, _ = strings.Cut(bracketed, "]")
		if port != "" && !strings.HasPrefix(port, ":") {
			return errors.New("Invalid IPv6 URL")
		}
	} else {
		host, _, _ = strings.Cut(hp, ":")
	}
	return checkBracketedHost(host)
}

func checkNetloc(netloc string) error {
	if netloc == "" || isASCII(netloc) {
		return nil
	}
	n := strings.NewReplacer("@", "", ":", "", "#", "", "?", "").Replace(netloc)
	n2 := norm.NFKC.String(n)
	if n == n2 {
		return nil
	}
	if strings.ContainsAny(n2, "/?#@:") {
		return fmt.Errorf("netloc '%s' contains invalid characters under NFKC normalization", netloc)
	}
	return nil
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

func rpartition(s, sep string) (string, string) {
	if i := strings.LastIndex(s, sep); i >= 0 {
		return s[:i], s[i+len(sep):]
	}
	return "", s
}

// urlsplitOpt is _urlsplit: None components stay unset.
func urlsplitOpt(url string) (scheme, netloc opt, path string, query, fragment opt, err error) {
	url = strings.TrimLeft(url, whatwgC0OrSpace)
	url = strings.NewReplacer("\t", "", "\r", "", "\n", "").Replace(url)
	if i := strings.IndexByte(url, ':'); i > 0 && url[0] < utf8.RuneSelf && isAlpha(url[0]) {
		ok := true
		for _, c := range url[:i] {
			if !strings.ContainsRune(schemeChars, c) {
				ok = false
				break
			}
		}
		if ok {
			scheme, url = some(strings.ToLower(url[:i])), url[i+1:]
		}
	}
	if strings.HasPrefix(url, "//") {
		delim := len(url)
		for _, c := range "/?#" {
			if w := strings.IndexRune(url[2:], c); w >= 0 && w+2 < delim {
				delim = w + 2
			}
		}
		netloc, url = some(url[2:delim]), url[delim:]
		hasOpen, hasClose := strings.Contains(netloc.s, "["), strings.Contains(netloc.s, "]")
		if hasOpen != hasClose {
			return scheme, netloc, "", query, fragment, errors.New("Invalid IPv6 URL")
		}
		if hasOpen {
			if err := checkBracketedNetloc(netloc.s); err != nil {
				return scheme, netloc, "", query, fragment, err
			}
		}
	}
	if before, after, ok := strings.Cut(url, "#"); ok {
		url, fragment = before, some(after)
	}
	if before, after, ok := strings.Cut(url, "?"); ok {
		url, query = before, some(after)
	}
	if err := checkNetloc(netloc.s); err != nil {
		return scheme, netloc, "", query, fragment, err
	}
	return scheme, netloc, url, query, fragment, nil
}

func isAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

// urlsplit is urllib.parse.urlsplit.
func urlsplit(url string) (pyURL, error) {
	s, n, p, q, f, err := urlsplitOpt(url)
	return pyURL{Scheme: s.s, Netloc: n.s, Path: p, Query: q.s, Fragment: f.s}, err
}

// urlparse is urllib.parse.urlparse.
func urlparse(url string) (pyURL, error) {
	u, err := urlsplit(url)
	if err != nil {
		return u, err
	}
	if usesParams[u.Scheme] && strings.Contains(u.Path, ";") {
		var i int
		if strings.Contains(u.Path, "/") {
			last := strings.LastIndex(u.Path, "/")
			i = strings.Index(u.Path[last:], ";")
			if i < 0 {
				return u, nil
			}
			i += last
		} else {
			i = strings.Index(u.Path, ";")
		}
		u.Path, u.Params = u.Path[:i], u.Path[i+1:]
	}
	return u, nil
}

// userinfo returns username and password (nil for None).
func (u pyURL) userinfo() (*string, *string) {
	ui, _ := rpartition(u.Netloc, "@")
	if !strings.Contains(u.Netloc, "@") {
		return nil, nil
	}
	user, pw, has := strings.Cut(ui, ":")
	if !has {
		return &user, nil
	}
	return &user, &pw
}

func (u pyURL) hostinfo() (host string, port *string) {
	_, hi := rpartition(u.Netloc, "@")
	_, bracketed, open := strings.Cut(hi, "[")
	var p string
	if open {
		host, p, _ = strings.Cut(bracketed, "]")
		_, p, _ = strings.Cut(p, ":")
	} else {
		host, p, _ = strings.Cut(hi, ":")
	}
	if p == "" {
		return host, nil
	}
	return host, &p
}

// Hostname is .hostname (nil for None): lowercased, zone kept.
func (u pyURL) Hostname() *string {
	h, _ := u.hostinfo()
	if h == "" {
		return nil
	}
	name, zone, has := strings.Cut(h, "%")
	out := strings.ToLower(name)
	if has {
		out += "%" + zone
	}
	return &out
}

// Port is .port: nil when absent, an error when not a valid port.
func (u pyURL) Port() (*int, error) {
	_, p := u.hostinfo()
	if p == nil {
		return nil, nil
	}
	for _, r := range *p {
		if r < '0' || r > '9' {
			return nil, fmt.Errorf("Port could not be cast to integer value as %s", pyval.Repr(*p))
		}
	}
	n, err := strconv.Atoi(*p)
	if err != nil || n < 0 || n > 65535 {
		return nil, errors.New("Port out of range 0-65535")
	}
	return &n, nil
}

func urlunsplit(scheme opt, netloc opt, url string, query, fragment opt) string {
	if netloc.ok {
		if url != "" && url[0] != '/' {
			url = "/" + url
		}
		url = "//" + netloc.s + url
	} else if strings.HasPrefix(url, "//") {
		url = "//" + url
	}
	if scheme.s != "" {
		url = scheme.s + ":" + url
	}
	if query.ok {
		url += "?" + query.s
	}
	if fragment.ok {
		url += "#" + fragment.s
	}
	return url
}

// urljoin is urllib.parse.urljoin; invalid input raises as in Python.
func urljoin(base, url string) (string, error) {
	if base == "" {
		return url, nil
	}
	if url == "" {
		return base, nil
	}
	bscheme, bnetloc, bpath, bquery, bfragment, err := urlsplitOpt(base)
	if err != nil {
		return "", err
	}
	scheme, netloc, path, query, fragment, err := urlsplitOpt(url)
	if err != nil {
		return "", err
	}
	if !scheme.ok {
		scheme = bscheme
	}
	if scheme.s != bscheme.s || (scheme.s != "" && !usesRelative[scheme.s]) {
		return url, nil
	}
	if scheme.s == "" || usesNetloc[scheme.s] {
		if netloc.s != "" {
			return urlunsplit(scheme, netloc, path, query, fragment), nil
		}
		netloc = bnetloc
	}
	if path == "" {
		path = bpath
		if !query.ok {
			query = bquery
			if !fragment.ok {
				fragment = bfragment
			}
		}
		return urlunsplit(scheme, netloc, path, query, fragment), nil
	}
	baseParts := strings.Split(bpath, "/")
	if baseParts[len(baseParts)-1] != "" {
		baseParts = baseParts[:len(baseParts)-1]
	}
	var segments []string
	if strings.HasPrefix(path, "/") {
		segments = strings.Split(path, "/")
	} else {
		segments = append(append([]string(nil), baseParts...), strings.Split(path, "/")...)
		if len(segments) > 2 {
			mid := []string{segments[0]}
			for _, s := range segments[1 : len(segments)-1] {
				if s != "" {
					mid = append(mid, s)
				}
			}
			segments = append(mid, segments[len(segments)-1])
		}
	}
	var resolved []string
	for _, seg := range segments {
		switch seg {
		case "..":
			if len(resolved) > 0 {
				resolved = resolved[:len(resolved)-1]
			}
		case ".":
		default:
			resolved = append(resolved, seg)
		}
	}
	if last := segments[len(segments)-1]; last == "." || last == ".." {
		resolved = append(resolved, "")
	}
	p := strings.Join(resolved, "/")
	if p == "" {
		p = "/"
	}
	return urlunsplit(scheme, netloc, p, query, fragment), nil
}

// pyIPAddress is ipaddress.ip_address of a string: no zones, no leading
// zeros in IPv4 octets.
func pyIPAddress(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("%s does not appear to be an IPv4 or IPv6 address", pyval.Repr(s))
	}
	return a, nil
}
