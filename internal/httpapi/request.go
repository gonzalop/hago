// Package httpapi is the HTTP server (components/http): config store,
// middlewares (security filter, forwarded headers, IP bans, auth, security
// headers, CORS), views and static files.
package httpapi

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/gonzalop/hago/internal/core"
)

// User is what the HTTP layer needs to know about an authenticated user.
type User interface {
	UserID() string
	IsActive() bool
	IsAdmin() bool
	LocalOnly() bool
}

// Auth is the auth manager as the HTTP layer uses it.
type Auth interface {
	// ValidateAccessToken returns the refresh token id and user of a valid
	// access token (async_validate_access_token).
	ValidateAccessToken(token string) (refreshTokenID string, u User, ok bool)
	// RefreshTokenUser returns the user of a refresh token, by id.
	RefreshTokenUser(refreshTokenID string) (User, bool)
	// LogAccessTokenUsage records the last use of a refresh token.
	LogAccessTokenUsage(refreshTokenID, remoteIP string)
}

// RequestInfo is the per-request state the middlewares fill in (aiohttp's
// request.remote/scheme/host overrides and the hass_user keys).
type RequestInfo struct {
	// Remote is the client address, after X-Forwarded-For processing.
	Remote netip.Addr
	// UnixPeer is true when the request arrived over a UNIX domain socket.
	UnixPeer bool
	// Scheme and Host after X-Forwarded-Proto/-Host processing.
	Scheme string
	Host   string

	Authenticated  bool
	User           User
	RefreshTokenID string

	// unauthorized is set when the request was refused with 401 by the
	// view layer (HA's HTTPUnauthorized), which the ban middleware counts.
	unauthorized bool
	// routed is set once a registered handler runs.
	routed bool
}

type infoKey struct{}

// Info returns the request's RequestInfo; never nil inside the server.
func Info(r *http.Request) *RequestInfo {
	if ri, ok := r.Context().Value(infoKey{}).(*RequestInfo); ok {
		return ri
	}
	return &RequestInfo{}
}

func withInfo(r *http.Request) (*http.Request, *RequestInfo) {
	ri := &RequestInfo{Scheme: "http", Host: r.Host}
	if r.TLS != nil {
		ri.Scheme = "https"
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	if a, err := netip.ParseAddr(host); err == nil {
		ri.Remote = a
	} else if r.RemoteAddr == "@" || strings.HasPrefix(r.RemoteAddr, "/") {
		ri.UnixPeer = true
	}
	return WithInfo(r, ri), ri
}

// WithInfo returns r carrying ri, for requests built outside the server
// (HA's MockRequest).
func WithInfo(r *http.Request, ri *RequestInfo) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), infoKey{}, ri))
}

// Context returns the context of a request: the user's id when
// authenticated (HomeAssistantView.context).
func Context(r *http.Request) *core.Context {
	if u := Info(r).User; u != nil {
		return core.NewContext(u.UserID(), "")
	}
	return core.NewContext("", "")
}

var (
	loopbackNetworks = []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("::ffff:127.0.0.0/104"),
	}
	privateNetworks = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("::ffff:10.0.0.0/104"),
		netip.MustParsePrefix("::ffff:172.16.0.0/108"),
		netip.MustParsePrefix("::ffff:192.168.0.0/112"),
	}
	linkLocalNetworks = []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("::ffff:169.254.0.0/112"),
	}
)

func inAny(a netip.Addr, nets []netip.Prefix) bool {
	for _, n := range nets {
		if n.Contains(a) {
			return true
		}
	}
	return false
}

// IsLocal reports whether a is loopback, private or link-local
// (util/network.is_local).
func IsLocal(a netip.Addr) bool {
	return inAny(a, loopbackNetworks) || inAny(a, privateNetworks) || inAny(a, linkLocalNetworks)
}

// UserNotAllowedDoAuth is async_user_not_allowed_do_auth: the reason a user
// may not authenticate from this request, "" when allowed.
func UserNotAllowedDoAuth(u User, r *http.Request) string {
	if !u.IsActive() {
		return "User is not active"
	}
	if !u.LocalOnly() {
		return ""
	}
	if r == nil {
		return "No request available to validate local access"
	}
	remote := Info(r).Remote
	if !remote.IsValid() {
		return "Invalid remote IP"
	}
	if IsLocal(remote) {
		return ""
	}
	return "User cannot authenticate remotely"
}
