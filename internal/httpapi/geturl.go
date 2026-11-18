package httpapi

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
)

// ErrNoURLAvailable is NoURLAvailableError.
var ErrNoURLAvailable = errors.New("no URL available")

var (
	sourceIPOnce sync.Once
	sourceIP     netip.Addr
)

// localIP is network.async_get_source_ip: the address a socket would use
// towards a public, then the mDNS, then the loopback address.
func localIP() netip.Addr {
	sourceIPOnce.Do(func() {
		for _, target := range []string{"8.8.8.8:1", "224.0.0.251:1", "127.0.0.1:1"} {
			c, err := net.Dial("udp4", target)
			if err != nil {
				continue
			}
			ap, err := netip.ParseAddrPort(c.LocalAddr().String())
			_ = c.Close()
			if err == nil {
				sourceIP = ap.Addr().Unmap()
				return
			}
		}
	})
	return sourceIP
}

// requestHostPort is _get_request_host_port: the Host header's host and
// port (the scheme's default when absent); ok false when unusable.
func requestHostPort(r *http.Request) (string, int, bool) {
	host := r.Host
	if host == "" {
		return "", 0, false
	}
	var h, p string
	switch {
	case strings.Contains(host, "["):
		_, rest, _ := strings.Cut(host, "[")
		h, p, _ = strings.Cut(rest, "]")
		p = strings.TrimLeft(p, ":")
	case strings.Contains(host, ":"):
		h, p, _ = strings.Cut(host, ":")
	default:
		h = host
	}
	if p == "" {
		if Info(r).Scheme == "https" {
			return h, 443, true
		}
		return h, 80, true
	}
	n, err := strconv.Atoi(strings.TrimSpace(p))
	if err != nil {
		return "", 0, false
	}
	return h, n, true
}

func defaultPort(scheme string) int {
	switch scheme {
	case "http", "ws":
		return 80
	case "https", "wss":
		return 443
	}
	return 0
}

// matchRequest is _match_request_host_port.
func matchRequest(u *url.URL, r *http.Request) bool {
	h, p, ok := requestHostPort(r)
	if !ok {
		return false
	}
	port := defaultPort(u.Scheme)
	if ps := u.Port(); ps != "" {
		port, _ = strconv.Atoi(ps)
	}
	return strings.EqualFold(u.Hostname(), h) && port == p
}

// buildURL is yarl.URL.build(scheme, host, port) normalized: no default
// port, IPv6 hosts in brackets.
func buildURL(scheme, host string, port int) string {
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port == defaultPort(scheme) {
		return scheme + "://" + host
	}
	return scheme + "://" + host + ":" + strconv.Itoa(port)
}

// NormalizeURL is util.network.normalize_url.
func NormalizeURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	if u.RawQuery == "" && u.Fragment == "" {
		s = strings.TrimRight(s, "/")
		if u, err = url.Parse(s); err != nil {
			return s
		}
	}
	if u.IsAbs() && u.Port() != "" && u.Port() == strconv.Itoa(defaultPort(u.Scheme)) {
		u.Host = u.Hostname()
		if strings.Contains(u.Host, ":") {
			u.Host = "[" + u.Host + "]"
		}
		return u.String()
	}
	return s
}

// CurrentRequestURL is get_url(hass, require_current_request=True) with
// the defaults: the configured internal URL, the detected local IP, the
// external URL, then a loopback or localhost request host.
func (s *Server) CurrentRequestURL(r *http.Request) (string, error) {
	if s.coreConf != nil {
		if in := s.coreConf.InternalURL(); in != nil {
			if u, err := url.Parse(*in); err == nil && matchRequest(u, r) {
				return NormalizeURL(*in), nil
			}
		}
	}
	if s.conf.SSLCertificate == "" {
		if ip := localIP(); ip.IsValid() && !ip.IsLoopback() {
			u := &url.URL{Scheme: "http", Host: net.JoinHostPort(ip.String(), strconv.Itoa(s.conf.ServerPort))}
			if matchRequest(u, r) {
				return buildURL("http", ip.String(), s.conf.ServerPort), nil
			}
		}
	}
	if s.coreConf != nil {
		if ex := s.coreConf.ExternalURL(); ex != nil {
			if u, err := url.Parse(*ex); err == nil && matchRequest(u, r) {
				return NormalizeURL(*ex), nil
			}
		}
	}
	h, _, ok := requestHostPort(r)
	if !ok {
		return "", ErrNoURLAvailable
	}
	scheme := "http"
	if s.UseSSL() {
		scheme = "https"
	}
	if a, err := netip.ParseAddr(h); (err == nil && a.IsLoopback()) || h == "localhost" {
		return buildURL(scheme, h, s.conf.ServerPort), nil
	}
	return "", ErrNoURLAvailable
}

func isIP(host string) bool {
	_, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return err == nil
}

// InternalURL is get_url(allow_external=False, allow_cloud=False): the
// configured internal URL, else the detected local IP (plain HTTP only).
func (s *Server) InternalURL() (string, error) {
	allowIP := !s.UseSSL()
	if s.coreConf != nil {
		if in := s.coreConf.InternalURL(); in != nil {
			if u, err := url.Parse(*in); err == nil && (allowIP || !isIP(u.Hostname())) {
				return NormalizeURL(*in), nil
			}
		}
	}
	if allowIP {
		if ip := localIP(); ip.IsValid() && !ip.IsLoopback() {
			return buildURL("http", ip.String(), s.conf.ServerPort), nil
		}
	}
	return "", ErrNoURLAvailable
}

// ExternalURL is get_url(allow_internal=False, prefer_external=True)
// without a cloud URL: the configured external URL.
func (s *Server) ExternalURL() (string, error) {
	if s.coreConf != nil {
		if ex := s.coreConf.ExternalURL(); ex != nil {
			if u, err := url.Parse(*ex); err == nil && (!s.UseSSL() || !isIP(u.Hostname())) {
				return NormalizeURL(*ex), nil
			}
		}
	}
	return "", ErrNoURLAvailable
}
