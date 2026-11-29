package httpapi

import (
	"log/slog"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// securityFilters is security_filter.FILTERS. HA's atomic groups only keep
// Python's backtracking linear; RE2 is linear anyway and the existence of a
// match is the same.
var securityFilters = regexp.MustCompile(`(?i)(?:` +
	`proc/self/environ` +
	`|(?m:^[^\n]*?(?:<|%3C)[^\n]*?script[^\n]*?(?:>|%3E))` +
	`|(\.\.//?)+` +
	`|[a-zA-Z0-9_]=/([a-z0-9_.]//?)+` +
	`|(?m:^[^\n]*?union[^\n]*?select[^\n]*?\()` +
	`|(?m:^[^\n]*?union[^\n]*?all[^\n]*?select)` +
	`|(?m:^[^\n]*?concat[^\n]*?\()` +
	`)`)

// unquote is urllib.parse.unquote: valid %XX sequences are decoded (as
// UTF-8, invalid bytes replaced), anything else is kept.
func unquote(s string) string {
	if !strings.Contains(s, "%") {
		return s
	}
	var b []byte
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			b = append(b, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	return strings.ToValidUTF8(string(b), string(utf8.RuneError))
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func unhex(c byte) byte {
	switch {
	case c <= '9':
		return c - '0'
	case c >= 'a':
		return c - 'a' + 10
	}
	return c - 'A' + 10
}

// maxUnquotePasses bounds recursive percent-decoding in securityFilter so a
// crafted URI with repeated "%25" sequences cannot cause O(N^2) CPU/RAM usage.
const maxUnquotePasses = 10

// recursiveUnquote unquotes until the value no longer changes or maxUnquotePasses
// is exceeded. ok is false if the value was still changing after the cap.
func recursiveUnquote(s string) (string, bool) {
	for range maxUnquotePasses {
		u := unquote(s)
		if u == s {
			return s, true
		}
		s = u
	}
	return s, false
}

// securityFilter is security_filter_middleware: requests with unsafe bytes
// or matching common exploit patterns are refused with 400.
func securityFilter(log *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// aiohttp's request.path and query_string are decoded once.
		query := unquote(r.URL.RawQuery)
		full := r.URL.Path
		if query != "" {
			full += "?" + query
		}
		raw := r.RequestURI
		if strings.ContainsAny(full, "\t\r\n") {
			if strings.ContainsAny(query, "\t\r\n") {
				log.Warn("Filtered a request with unsafe byte query string: " + raw)
			} else {
				log.Warn("Filtered a request with an unsafe byte in path: " + raw)
			}
			WriteError(w, http.StatusBadRequest)
			return
		}
		decodedFull, ok := recursiveUnquote(full)
		if !ok {
			log.Warn("Filtered a request with excessive percent-encoding: " + raw)
			WriteError(w, http.StatusBadRequest)
			return
		}
		if securityFilters.MatchString(decodedFull) {
			decodedQuery, _ := recursiveUnquote(query)
			if securityFilters.MatchString(decodedQuery) {
				log.Warn("Filtered a request with a potential harmful query string: " + raw)
			} else {
				log.Warn("Filtered a potential harmful request to: " + raw)
			}
			WriteError(w, http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// splitHeaders joins every value of header h split on commas, reversed
// (rightmost first), as the forwarded middleware processes them.
func splitHeaders(r *http.Request, h string) []string {
	var out []string
	for _, v := range r.Header.Values(h) {
		out = append(out, strings.Split(v, ",")...)
	}
	slices.Reverse(out)
	return out
}

// forwarded is forwarded_middleware: with use_x_forwarded_for and a
// trusted peer, X-Forwarded-For/-Proto/-Host set the client address,
// scheme and host; any inconsistency is a 400.
func forwarded(log *slog.Logger, use bool, trusted []netip.Prefix, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fwdFor := r.Header.Values("X-Forwarded-For")
		if len(fwdFor) == 0 {
			next.ServeHTTP(w, r)
			return
		}
		ri := Info(r)
		connected := ri.Remote
		bad := func(msg string) {
			log.Error(msg)
			WriteError(w, http.StatusBadRequest)
		}
		if !use {
			peer := connected.String()
			if ri.UnixPeer {
				peer = "unix"
			}
			bad("A request from a reverse proxy was received from " + peer +
				", but your HTTP integration is not set-up for reverse proxies")
			return
		}
		if !ri.UnixPeer && !inAny(connected, trusted) {
			bad("Received X-Forwarded-For header from an untrusted proxy " + connected.String())
			return
		}
		var chain []netip.Addr
		for _, s := range splitHeaders(r, "X-Forwarded-For") {
			a, err := parsePyIP(strings.TrimSpace(s))
			if err != nil {
				bad("Invalid IP address in X-Forwarded-For: " + fwdFor[0])
				return
			}
			chain = append(chain, a)
		}
		idx := -1
		remote := chain[len(chain)-1]
		for i, a := range chain {
			if !inAny(a, trusted) {
				idx, remote = i, a
				break
			}
		}
		scheme := ri.Scheme
		if protoHeaders := r.Header.Values("X-Forwarded-Proto"); len(protoHeaders) > 0 {
			var protos []string
			for _, p := range splitHeaders(r, "X-Forwarded-Proto") {
				protos = append(protos, strings.TrimSpace(p))
			}
			if slices.Contains(protos, "") {
				bad("Empty item received in X-Forward-Proto header: " + protoHeaders[0])
				return
			}
			if len(protos) != 1 && len(protos) != len(chain) {
				bad("Incorrect number of elements in X-Forward-Proto. Expected 1 or " +
					strconv.Itoa(len(chain)) + ", got " + strconv.Itoa(len(protos)) + ": " + protoHeaders[0])
				return
			}
			scheme = protos[len(protos)-1]
			if len(protos) != 1 {
				// Python's index -1 when every hop was trusted.
				i := idx
				if i < 0 {
					i = len(protos) - 1
				}
				scheme = protos[i]
			}
		}
		host := ri.Host
		if len(r.Header.Values("X-Forwarded-Host")) > 0 {
			host = strings.TrimSpace(splitHeaders(r, "X-Forwarded-Host")[0])
			if host == "" {
				bad("Empty value received in X-Forward-Host header")
				return
			}
		}
		ri.Remote, ri.Scheme, ri.Host = remote, scheme, host
		r.Host = host
		next.ServeHTTP(w, r)
	})
}

// parsePyIP is ipaddress.ip_address on a string: zones allowed, brackets
// not.
func parsePyIP(s string) (netip.Addr, error) { return netip.ParseAddr(s) }

// securityHeaders is headers_middleware.
func securityHeaders(xFrame bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Content-Type-Options", "nosniff")
		if xFrame {
			h.Set("X-Frame-Options", "SAMEORIGIN")
		}
		next.ServeHTTP(w, r)
	})
}

// allowedCORSHeaders are ALLOWED_CORS_HEADERS.
var allowedCORSHeaders = []string{"Origin", "Accept", "X-Requested-With", "Content-Type", "Authorization"}

// corsMode is how a route answers cross-origin requests.
type corsMode int

const (
	corsNone corsMode = iota
	corsConfigured
	corsAll
)

// cors wraps a route handler with aiohttp_cors behaviour for actual
// (non-preflight) requests.
func (s *Server) cors(mode corsMode, next http.Handler) http.Handler {
	if mode == corsNone || (mode == corsConfigured && len(s.corsOrigins) == 0) {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if origin := r.Header.Get("Origin"); origin != "" && s.originAllowed(mode, origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) originAllowed(mode corsMode, origin string) bool {
	return mode == corsAll || slices.Contains(s.corsOrigins, origin)
}

// preflight answers an OPTIONS request on a CORS-enabled route
// (aiohttp_cors' _preflight_handler).
func (s *Server) preflight(mode corsMode) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		forbid := func(msg string) {
			(&StatusError{Code: http.StatusForbidden, Text: "CORS preflight request failed: " + msg}).write(w)
		}
		origin := r.Header.Get("Origin")
		if origin == "" {
			forbid("origin header is not specified in the request")
			return
		}
		method := r.Header.Get("Access-Control-Request-Method")
		if method == "" {
			forbid("'Access-Control-Request-Method' header is not specified")
			return
		}
		if !s.originAllowed(mode, origin) {
			forbid("origin '" + origin + "' is not allowed")
			return
		}
		var requested []string
		for h := range strings.SplitSeq(r.Header.Get("Access-Control-Request-Headers"), ",") {
			if h = strings.TrimSpace(h); h != "" {
				requested = append(requested, strings.ToUpper(h))
			}
		}
		var denied []string
		for _, h := range requested {
			if !slices.ContainsFunc(allowedCORSHeaders, func(a string) bool { return strings.EqualFold(a, h) }) {
				denied = append(denied, h)
			}
		}
		if len(denied) > 0 {
			forbid("headers are not allowed: " + strings.Join(denied, ", "))
			return
		}
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Access-Control-Allow-Methods", method)
		if len(requested) > 0 {
			h.Set("Access-Control-Allow-Headers", strings.Join(requested, ","))
		}
		w.WriteHeader(http.StatusOK)
	}
}
