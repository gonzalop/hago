package httpapi

import (
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/jwt"
	"github.com/gonzalop/hago/internal/pyval"
)

// SignQueryParam carries the signature of a signed path.
const SignQueryParam = "authSig"

// safeQueryParams are left out of the signature (SAFE_QUERY_PARAMS).
var safeQueryParams = map[string]bool{"height": true, "width": true}

// HTTP auth storage (http.auth): the content user's id.
const (
	AuthStorageKey  = "http.auth"
	ContentUserName = "Home Assistant Content"
)

func newSignSecret() string {
	var b [32]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// queryItems is yarl's URL.query.items(): decoded pairs in order.
func queryItems(rawQuery string) [][2]string {
	var out [][2]string
	for part := range strings.SplitSeq(rawQuery, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		k, _ = url.QueryUnescape(k)
		v, _ = url.QueryUnescape(v)
		out = append(out, [2]string{k, v})
	}
	return out
}

// SignPath returns path with a signature that grants GET/HEAD access
// without auth until expiration, on behalf of refreshTokenID; "" signs for
// the content user (async_sign_path). Like HA it returns the decoded path
// and query.
func (s *Server) SignPath(path string, expiration time.Duration, refreshTokenID string) string {
	if refreshTokenID == "" {
		refreshTokenID = s.contentTokenID()
	}
	u, err := url.Parse(path)
	if err != nil {
		u = &url.URL{Path: path}
	}
	now := s.hass.Now().Unix()
	var params [][2]string
	for _, kv := range queryItems(u.RawQuery) {
		if !safeQueryParams[kv[0]] {
			params = append(params, kv)
		}
	}
	plist := make([]any, len(params))
	for i, kv := range params {
		plist[i] = pyval.Tuple{kv[0], kv[1]}
	}
	payload, _ := pyval.Orjson(pyval.DictOf(
		"iss", refreshTokenID, "path", u.Path, "params", pyval.NewList(plist...),
		"iat", now, "exp", now+int64(expiration/time.Second),
	))
	params = append(params, [2]string{SignQueryParam, jwt.Encode(payload, s.signSecret)})
	q := make([]string, len(params))
	for i, kv := range params {
		q[i] = kv[0] + "=" + kv[1]
	}
	return u.Path + "?" + strings.Join(q, "&")
}

func (s *Server) contentTokenID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contentRefreshTokenID
}

// SetContentRefreshToken sets the refresh token of the content user that
// signs paths for no particular user (async_setup_auth).
func (s *Server) SetContentRefreshToken(id string) {
	s.mu.Lock()
	s.contentRefreshTokenID = id
	s.mu.Unlock()
}

// validateAuthHeader is async_validate_auth_header.
func (s *Server) validateAuthHeader(r *http.Request, ri *RequestInfo) bool {
	typ, val, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || typ != "Bearer" || s.auth == nil {
		return false
	}
	id, u, ok := s.auth.ValidateAccessToken(val)
	if !ok || userNotAllowedDoAuth(u, r) != "" {
		return false
	}
	s.auth.LogAccessTokenUsage(id, ri.Remote.String())
	ri.User, ri.RefreshTokenID = u, id
	return true
}

// validateSignedRequest is async_validate_signed_request.
func (s *Server) validateSignedRequest(r *http.Request, ri *RequestInfo) bool {
	items := queryItems(r.URL.RawQuery)
	sig := ""
	for _, kv := range items {
		if kv[0] == SignQueryParam {
			sig = kv[1]
			break
		}
	}
	if sig == "" || s.auth == nil {
		return false
	}
	claims, err := jwt.Decode(sig, s.signSecret, s.hass.Now(), jwt.Options{})
	if err != nil {
		return false
	}
	if p, _ := claims["path"].(string); p != r.URL.Path {
		return false
	}
	params := []any{}
	for _, kv := range items {
		if !safeQueryParams[kv[0]] && kv[0] != SignQueryParam {
			params = append(params, []any{kv[0], kv[1]})
		}
	}
	if !reflect.DeepEqual(claims["params"], params) {
		return false
	}
	iss, _ := claims["iss"].(string)
	u, ok := s.auth.RefreshTokenUser(iss)
	if !ok || userNotAllowedDoAuth(u, r) != "" {
		return false
	}
	ri.User, ri.RefreshTokenID = u, iss
	return true
}

// authMiddleware is auth_middleware: a valid Bearer token or a signed
// GET/HEAD path authenticates the request.
func (s *Server) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ri := Info(r)
		switch {
		case r.Header.Get("Authorization") != "" && s.validateAuthHeader(r, ri):
			ri.Authenticated = true
		case (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			strings.Contains(r.URL.RawQuery, SignQueryParam) && s.validateSignedRequest(r, ri):
			ri.Authenticated = true
		}
		next.ServeHTTP(w, r)
	})
}
