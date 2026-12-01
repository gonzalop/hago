package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"

	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
)

// maxFetchBytes limits reads of a client_id page.
const maxFetchBytes = 10240

var defaultPorts = map[string]int{"http": 80, "https": 443}

// parseURL is _parse_url: urlparse canonicalized per IndieAuth 3.2.
func parseURL(s string) (pyURL, error) {
	u, err := urlparse(s)
	if err != nil {
		return u, err
	}
	u.Netloc = strings.ToLower(u.Netloc)
	if u.Path == "" {
		u.Path = "/"
	}
	return u, nil
}

type ipNetloc struct {
	scheme   string
	username *string
	addr     netip.Addr
	port     int
	hasPort  bool
}

func (a ipNetloc) equal(b ipNetloc) bool {
	return a.scheme == b.scheme && pyval.PtrEqual(a.username, b.username) && a.addr == b.addr &&
		a.hasPort == b.hasPort && a.port == b.port
}

func portOrDefault(scheme string, p *int) (int, bool) {
	if p != nil {
		return *p, true
	}
	d, ok := defaultPorts[scheme]
	return d, ok
}

// normalizeIPNetloc is _normalize_ip_netloc.
func normalizeIPNetloc(scheme, netloc string) (ipNetloc, bool) {
	u, err := urlsplit(scheme + "://" + netloc)
	if err != nil {
		return ipNetloc{}, false
	}
	host := u.Hostname()
	user, _ := u.userinfo()
	port, err := u.Port()
	if err != nil || host == nil {
		return ipNetloc{}, false
	}
	a, err := pyIPAddress(*host)
	if err != nil {
		return ipNetloc{}, false
	}
	p, ok := portOrDefault(u.Scheme, port)
	return ipNetloc{u.Scheme, user, a, p, ok}, true
}

var errInvalidClientID = errors.New("invalid client id")

// parseClientID is _parse_client_id: a valid client id URL whose host is a
// name, a local address or the request's own scheme and netloc.
func parseClientID(clientID, reqScheme, reqNetloc string) (pyURL, error) {
	u, err := parseURL(clientID)
	if err != nil {
		return u, err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return u, errInvalidClientID
	}
	for seg := range strings.SplitSeq(u.Path, "/") {
		if seg == "." || seg == ".." {
			return u, errInvalidClientID
		}
	}
	if u.Fragment != "" {
		return u, errInvalidClientID
	}
	if user, pw := u.userinfo(); user != nil || pw != nil {
		return u, errInvalidClientID
	}
	port, err := u.Port()
	if err != nil {
		return u, err
	}
	host := u.Hostname()
	if host == nil {
		return u, errInvalidClientID
	}
	a, err := pyIPAddress(*host)
	if err != nil || httpapi.IsLocal(a) {
		return u, nil
	}
	if req, ok := normalizeIPNetloc(reqScheme, reqNetloc); ok {
		p, hasPort := portOrDefault(u.Scheme, port)
		if req.equal(ipNetloc{u.Scheme, nil, a, p, hasPort}) {
			return u, nil
		}
	}
	return u, errInvalidClientID
}

// VerifyClientID is verify_client_id.
func VerifyClientID(clientID, reqScheme, reqNetloc string) bool {
	_, err := parseClientID(clientID, reqScheme, reqNetloc)
	return err == nil
}

// withoutLoopbackPort is _without_loopback_port: the URI without its port
// when it is an http loopback redirect URI, "" (None) otherwise.
func withoutLoopbackPort(uri string) (string, bool) {
	u, err := urlparse(uri)
	if err != nil {
		return "", false
	}
	port, err := u.Port()
	if err != nil {
		return "", false
	}
	host := u.Hostname()
	user, _ := u.userinfo()
	if u.Scheme != "http" || host == nil || (*host != "127.0.0.1" && *host != "::1" && *host != "localhost") ||
		user != nil || strings.Contains(uri, "#") || (port != nil && *port == 0) {
		return "", false
	}
	if len(uri) < len(u.Scheme) {
		return "", false
	}
	scheme := uri[:len(u.Scheme)]
	prefix := scheme + "://" + u.Netloc
	if !strings.HasPrefix(uri, prefix) {
		return "", false
	}
	if port == nil {
		return uri, true
	}
	host2, _ := rpartition(u.Netloc, ":")
	return scheme + "://" + host2 + uri[len(prefix):], true
}

// Verifier checks redirect URIs, fetching client pages when needed.
type Verifier struct {
	Client *http.Client
	Log    *slog.Logger
}

func isPublicIndieAuthIP(ip net.IP) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	addr = addr.Unmap()
	return addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsLoopback() &&
		!addr.IsLinkLocalUnicast() && !addr.IsLinkLocalMulticast() && !addr.IsMulticast() && !addr.IsUnspecified()
}

var defaultIndieAuthClient = &http.Client{
	Timeout: 5 * time.Second,
	Transport: &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			dialer := &net.Dialer{Timeout: 5 * time.Second}
			var lastErr error
			for _, ipAddr := range ips {
				if !isPublicIndieAuthIP(ipAddr.IP) {
					return nil, errors.New("indieauth blocked non-public address")
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ipAddr.IP.String(), port))
				if err == nil {
					return conn, nil
				}
				lastErr = err
			}
			if lastErr != nil {
				return nil, lastErr
			}
			return nil, errors.New("indieauth: no addresses for host")
		},
	},
}

func (v *Verifier) client() *http.Client {
	if v.Client != nil {
		return v.Client
	}
	return defaultIndieAuthClient
}

func (v *Verifier) log() *slog.Logger {
	if v.Log != nil {
		return v.Log
	}
	return slog.Default()
}

// VerifyRedirectURI is verify_redirect_uri.
func (v *Verifier) VerifyRedirectURI(ctx context.Context, clientID, redirectURI string, allowLoopbackPortChange bool, reqScheme, reqNetloc string) bool {
	cp, err := parseClientID(clientID, reqScheme, reqNetloc)
	if err != nil {
		return false
	}
	rp, err := parseURL(redirectURI)
	if err != nil {
		return false
	}
	if cp.Scheme == rp.Scheme && cp.Netloc == rp.Netloc {
		return true
	}
	if clientID == "https://home-assistant.io/iOS" && redirectURI == "homeassistant://auth-callback" {
		return true
	}
	if clientID == "https://home-assistant.io/android" && (redirectURI == "homeassistant://auth-callback" ||
		redirectURI == "https://wear.googleapis.com/3p_auth/io.homeassistant.companion.android" ||
		redirectURI == "https://wear.googleapis-cn.com/3p_auth/io.homeassistant.companion.android") {
		return true
	}
	uris := v.FetchRedirectURIs(ctx, clientID)
	if slices.Contains(uris, redirectURI) {
		return true
	}
	if allowLoopbackPortChange {
		if lb, ok := withoutLoopbackPort(redirectURI); ok {
			for _, u := range uris {
				if r, ok := withoutLoopbackPort(u); ok && r == lb {
					return true
				}
			}
		}
	}
	v.log().Debug("redirect_uri is not among the advertised redirect uris", "redirect_uri", redirectURI, "redirect_uris", uris, "client_id", clientID)
	return false
}

// FetchRedirectURIs is fetch_redirect_uris: <link rel="redirect_uri">
// tags in the first 10 kB of the client_id page, else a client ID metadata
// document.
func (v *Verifier) FetchRedirectURIs(ctx context.Context, url string) []string {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		v.log().Error("Unknown error while looking up redirect_uri " + url)
		return nil
	}
	redirected := false
	c := *v.client()
	inner := c.CheckRedirect
	c.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		redirected = true
		if r.URL.Scheme != "http" && r.URL.Scheme != "https" {
			return errors.New("unsupported redirect scheme")
		}
		if inner != nil {
			return inner(r, via)
		}
		if len(via) >= 10 {
			return errors.New("too many redirects")
		}
		return nil
	}
	resp, err := c.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			v.log().Error("Timeout while looking up redirect_uri " + url)
		} else {
			v.log().Error("Unknown error while looking up redirect_uri " + url)
		}
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := readChunks(resp.Body)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			v.log().Error("Timeout while looking up redirect_uri " + url)
		} else {
			v.log().Error("Unknown error while looking up redirect_uri " + url)
		}
		return nil
	}
	if uris := linkTagRedirectURIs(url, body); len(uris) > 0 {
		return uris
	}
	return v.metadataRedirectURIs(url, body, resp.StatusCode, redirected)
}

// readChunks reads 1 kB chunks until at least maxFetchBytes were read.
func readChunks(r io.Reader) ([]byte, error) {
	var body []byte
	buf := make([]byte, 1024)
	for len(body) < maxFetchBytes {
		n, err := r.Read(buf)
		body = append(body, buf[:n]...)
		if errors.Is(err, io.EOF) {
			return body, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

// linkTagRedirectURIs is _parse_link_tag_redirect_uris.
func linkTagRedirectURIs(base string, body []byte) []string {
	var out []string
	z := html.NewTokenizer(bytes.NewReader([]byte(strings.ToValidUTF8(string(body), "�"))))
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return out
		}
		if tt != html.StartTagToken && tt != html.SelfClosingTagToken {
			continue
		}
		name, _ := z.TagName()
		if string(name) != "link" {
			continue
		}
		// dict(attrs): the last occurrence of an attribute wins; the
		// tokenizer drops repeated attributes, so read the raw tag.
		var rel, href *string
		for _, a := range rawAttrs(z.Raw()) {
			v := a[1]
			switch a[0] {
			case "rel":
				rel = &v
			case "href":
				href = &v
			}
		}
		if rel == nil || *rel != "redirect_uri" || href == nil || *href == "" {
			continue
		}
		if j, err := urljoin(base, *href); err == nil {
			out = append(out, j)
		}
	}
}

func validMetadataClientID(url string) bool {
	u, err := urlparse(url)
	if err != nil {
		return false
	}
	if _, err := u.Port(); err != nil {
		return false
	}
	return u.Scheme == "https" && u.Path != "" && !strings.Contains(url, "#")
}

func validMetadataRedirectURI(uri string) bool {
	u, err := urlparse(uri)
	if err != nil {
		return false
	}
	if _, err := u.Port(); err != nil {
		return false
	}
	return u.Scheme != "" && !strings.Contains(uri, "#")
}

// metadataRedirectURIs is _parse_metadata_document_redirect_uris.
func (v *Verifier) metadataRedirectURIs(url string, body []byte, status int, redirected bool) []string {
	if len(body) >= maxFetchBytes || status != http.StatusOK || redirected || !validMetadataClientID(url) {
		v.log().Debug("Not treating client_id as a client ID metadata document", "url", url,
			"length", len(body), "status", status, "redirected", redirected)
		return nil
	}
	if !utf8.Valid(body) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	var doc any
	if err := dec.Decode(&doc); err != nil || dec.More() {
		return nil
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil
	}
	m, ok := doc.(map[string]any)
	if !ok {
		return nil
	}
	if cid, _ := m["client_id"].(string); cid != url {
		return nil
	}
	list, ok := m["redirect_uris"].([]any)
	if !ok {
		return nil
	}
	out := []string{}
	for _, item := range list {
		s, ok := item.(string)
		if !ok || !validMetadataRedirectURI(s) {
			return nil
		}
		out = append(out, s)
	}
	return out
}

func isHTMLSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r' }

// rawAttrs parses the attributes of a raw start tag ("<name ...>") in
// order, duplicates included: names lowercased, values unescaped.
func rawAttrs(raw []byte) [][2]string {
	s := string(raw)
	i := 1
	for i < len(s) && !isHTMLSpace(s[i]) && s[i] != '/' && s[i] != '>' {
		i++
	}
	var out [][2]string
	for i < len(s) {
		for i < len(s) && (isHTMLSpace(s[i]) || s[i] == '/') {
			i++
		}
		if i >= len(s) || s[i] == '>' {
			break
		}
		start := i
		i++ // a leading '=' is part of the name
		for i < len(s) && !isHTMLSpace(s[i]) && s[i] != '/' && s[i] != '>' && s[i] != '=' {
			i++
		}
		key := strings.ToLower(s[start:i])
		for i < len(s) && isHTMLSpace(s[i]) {
			i++
		}
		val := ""
		if i < len(s) && s[i] == '=' {
			i++
			for i < len(s) && isHTMLSpace(s[i]) {
				i++
			}
			if i < len(s) && (s[i] == '"' || s[i] == '\'') {
				q := s[i]
				i++
				vs := i
				for i < len(s) && s[i] != q {
					i++
				}
				val = s[vs:i]
				if i < len(s) {
					i++
				}
			} else {
				vs := i
				for i < len(s) && !isHTMLSpace(s[i]) && s[i] != '>' {
					i++
				}
				val = s[vs:i]
			}
		}
		out = append(out, [2]string{key, html.UnescapeString(val)})
	}
	return out
}
