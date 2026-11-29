package httpapi

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// DefaultBind are the addresses bound without server_host.
var DefaultBind = []string{"0.0.0.0", "::"}

// Options configure Setup and NewServer.
type Options struct {
	Log *slog.Logger
	// Auth validates tokens; nil authenticates nothing.
	Auth Auth
	// Notify creates persistent notifications for failed logins; nil
	// skips them.
	Notify Notifier
	// Issues and Config raise the SSL repair issues; both optional.
	Issues *registry.IssueRegistry
	Config *coreconfig.Config
	// YAML is the validated http: section of configuration.yaml (see
	// ConfigSchema), nil when there is none; Setup migrates it into the
	// store once.
	YAML *pyval.Dict
	// InvalidYAML is set when the http: section failed validation: the
	// store is used and nothing is migrated.
	InvalidYAML bool
	// Listen overrides server_host/server_port when non-empty. Accepts
	// "unix:///path", "unix:/path", "tcp://host:port", or "host:port".
	Listen string
	// ListenMode is the chmod mode applied to a unix:// socket (defaults
	// to 0660 when zero).
	ListenMode fs.FileMode
}

// Server is HomeAssistantHTTP.
type Server struct {
	hass       *core.Hass
	log        *slog.Logger
	conf       *ServerConfig
	listen     string
	listenMode fs.FileMode
	auth       Auth
	notify     Notifier
	bans       *banManager
	// coreConf gives get_url the internal and external URLs (optional).
	coreConf *coreconfig.Config
	// lookupAddr is the reverse DNS lookup of failed-login logs.
	lookupAddr func(ctx context.Context, addr string) ([]string, error)

	corsOrigins []string
	signSecret  string
	muxMu       sync.Mutex
	mux         atomic.Pointer[http.ServeMux]
	routes      []muxRoute
	preflights  map[string]bool
	handler     http.Handler
	tlsConfig   *tls.Config

	mu                    sync.Mutex
	contentRefreshTokenID string
	listeners             []net.Listener
	srv                   *http.Server
	serveDone             sync.WaitGroup
}

// NewServer builds the server and its middleware chain for conf; Bind and
// Start bring it up.
func NewServer(h *core.Hass, conf *ServerConfig, o Options) *Server {
	if o.Log == nil {
		o.Log = h.Log
	}
	s := &Server{
		hass: h, log: o.Log, conf: conf, listen: o.Listen, listenMode: o.ListenMode,
		auth: o.Auth, notify: o.Notify, coreConf: o.Config,
		corsOrigins: conf.CORSOrigins, signSecret: newSignSecret(),
		preflights: map[string]bool{}, lookupAddr: net.DefaultResolver.LookupAddr,
	}
	s.mux.Store(http.NewServeMux())
	// Outermost first, as HA's middleware list.
	var next http.Handler = http.HandlerFunc(s.dispatch)
	next = securityHeaders(conf.UseXFrameOptions, next)
	next = s.authMiddleware(next)
	if conf.IPBanEnabled {
		s.bans = newBanManager(h.ConfigDir, conf.LoginAttemptsThreshold, o.Log, h.Now, o.Notify)
		s.bans.load()
		next = s.banMiddleware(next)
	}
	next = forwarded(o.Log, conf.UseXForwardedFor, conf.TrustedProxies, next)
	next = securityFilter(o.Log, next)
	s.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r, _ = withInfo(r)
		next.ServeHTTP(w, r)
	})
	return s
}

// Handler returns the full handler (middlewares and routes).
func (s *Server) Handler() http.Handler { return s.handler }

// CORSOrigins returns a copy of the configured cors_allowed_origins.
func (s *Server) CORSOrigins() []string {
	return append([]string(nil), s.corsOrigins...)
}

// Port returns the configured port.
func (s *Server) Port() int { return s.conf.ServerPort }

// Hosts returns the configured bind hosts (DefaultBind when unset).
func (s *Server) Hosts() []string {
	if s.conf.ServerHost == nil {
		return DefaultBind
	}
	return s.conf.ServerHost
}

// UseSSL reports whether a certificate is configured.
func (s *Server) UseSSL() bool { return s.conf.SSLCertificate != "" }

// dispatch routes to the registered handlers; unknown paths are 404 and
// known paths with another method 405, with aiohttp's bodies.
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	mux := s.mux.Load()
	if _, pattern := mux.Handler(r); pattern != "" {
		// ServeMux answers non-canonical paths and missing trailing
		// slashes with a redirect of its own; aiohttp has no such
		// redirects, the route simply does not match.
		mux.ServeHTTP(&muxRedirectGuard{ResponseWriter: w, ri: Info(r)}, r)
		return
	}
	var allow []string
	for _, m := range []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		if m == r.Method {
			continue
		}
		r2 := r.Clone(r.Context())
		r2.Method = m
		if _, p := mux.Handler(r2); p != "" {
			allow = append(allow, m)
		}
	}
	if len(allow) == 0 {
		WriteError(w, http.StatusNotFound)
		return
	}
	(&StatusError{Code: http.StatusMethodNotAllowed, Headers: http.Header{"Allow": {strings.Join(allow, ",")}}}).write(w)
}

type muxRoute struct {
	pattern string
	handler http.Handler
}

// handle registers h for method on url with CORS handling; a CORS route
// also answers OPTIONS preflights.
func (s *Server) handle(method, url string, mode corsMode, h http.Handler) (err error) {
	if strings.HasSuffix(url, "/") {
		url += "{$}"
	}
	s.muxMu.Lock()
	defer s.muxMu.Unlock()

	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("registering %s %s: %v", method, url, p)
		}
	}()

	next := http.NewServeMux()
	for _, rt := range s.routes {
		next.Handle(rt.pattern, rt.handler)
	}
	added := []muxRoute{{pattern: method + " " + url, handler: routed(s.cors(mode, h))}}
	next.Handle(added[0].pattern, added[0].handler)
	addPreflight := ""
	if mode != corsNone && (mode == corsAll || len(s.corsOrigins) > 0) {
		if pattern := "OPTIONS " + url; !s.preflights[pattern] {
			addPreflight = pattern
			pf := muxRoute{pattern: pattern, handler: routed(s.preflight(mode))}
			next.Handle(pf.pattern, pf.handler)
			added = append(added, pf)
		}
	}
	if addPreflight != "" {
		s.preflights[addPreflight] = true
	}
	s.routes = append(s.routes, added...)
	s.mux.Store(next)
	return nil
}

// routed marks requests that reached a registered handler.
func routed(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Info(r).routed = true
		h.ServeHTTP(w, r)
	})
}

// muxRedirectGuard turns responses ServeMux writes by itself (no
// registered handler ran) into aiohttp's 404.
type muxRedirectGuard struct {
	http.ResponseWriter
	ri       *RequestInfo
	replaced bool
}

func (g *muxRedirectGuard) WriteHeader(code int) {
	if !g.ri.routed {
		g.replaced = true
		h := g.ResponseWriter.Header()
		h.Del("Location")
		WriteError(g.ResponseWriter, http.StatusNotFound)
		return
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *muxRedirectGuard) Write(b []byte) (int, error) {
	if !g.ri.routed {
		if !g.replaced {
			g.WriteHeader(http.StatusOK)
		}
		return len(b), nil
	}
	return g.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection.
func (g *muxRedirectGuard) Unwrap() http.ResponseWriter { return g.ResponseWriter }

// RegisterView registers a view on its URLs (HomeAssistantView.register).
func (s *Server) RegisterView(v *View) error {
	if v.URL == "" {
		return fmt.Errorf("%s missing required attribute \"url\"", v.Name)
	}
	mode := corsConfigured
	if v.CORSAllowed {
		mode = corsAll
	}
	for _, url := range append([]string{v.URL}, v.ExtraURLs...) {
		for _, m := range []string{"GET", "POST", "DELETE", "PUT", "PATCH", "HEAD", "OPTIONS"} {
			if h := v.Methods[m]; h != nil {
				if err := s.handle(m, url, mode, s.wrap(v, h)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// RegisterRedirect answers GET url with a redirect to target: code is
// http.StatusMovedPermanently (register_redirect's default) or
// http.StatusFound.
func (s *Server) RegisterRedirect(url, target string, code int) error {
	return s.handle(http.MethodGet, url, corsConfigured, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", target)
		WriteError(w, code)
	}))
}

// ParseListenAddr parses a --listen value into a net.Listen network ("unix"
// or "tcp") and address. Accepted forms: "unix:///path", "unix:/path",
// "tcp://host:port", or plain "host:port".
func ParseListenAddr(addr string) (network, target string, err error) {
	switch {
	case strings.HasPrefix(addr, "unix://"):
		target = strings.TrimPrefix(addr, "unix://")
		if target == "" {
			return "", "", fmt.Errorf("invalid listen address %q: empty unix socket path", addr)
		}
		return "unix", target, nil
	case strings.HasPrefix(addr, "unix:"):
		target = strings.TrimPrefix(addr, "unix:")
		if target == "" {
			return "", "", fmt.Errorf("invalid listen address %q: empty unix socket path", addr)
		}
		return "unix", target, nil
	case strings.HasPrefix(addr, "tcp://"):
		target = strings.TrimPrefix(addr, "tcp://")
	case strings.Contains(addr, "://"):
		return "", "", fmt.Errorf("invalid listen address %q: unsupported scheme (use unix:// or tcp://)", addr)
	default:
		target = addr
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		return "", "", fmt.Errorf("invalid listen address %q: %w", addr, err)
	}
	return "tcp", target, nil
}

// Bind creates the TLS config and binds every listen address, so an
// unusable config fails before it is applied (async_bind). TLS errors are
// HomeAssistantErrors, bind errors plain errors.
func (s *Server) Bind() error {
	if s.conf.SSLCertificate != "" {
		cfg, err := serverTLSConfig(s.conf)
		if err != nil {
			return &core.HomeAssistantError{Msg: err.Error()}
		}
		s.tlsConfig = cfg
	}
	var lc net.ListenConfig
	if s.listen != "" {
		network, target, err := ParseListenAddr(s.listen)
		if err != nil {
			return err
		}
		if network == "unix" {
			if fi, err := os.Lstat(target); err == nil {
				if fi.Mode().Type() != fs.ModeSocket {
					return fmt.Errorf("listen path %q exists and is not a socket", target)
				}
				if err := os.Remove(target); err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
			l, err := lc.Listen(context.Background(), "unix", target)
			if err != nil {
				return err
			}
			mode := s.listenMode
			if mode == 0 {
				mode = 0o660
			}
			if err := os.Chmod(target, mode); err != nil {
				_ = l.Close()
				return err
			}
			s.listeners = append(s.listeners, l)
			return nil
		}
		l, err := lc.Listen(context.Background(), network, target)
		if err != nil {
			return err
		}
		s.listeners = append(s.listeners, l)
		return nil
	}
	hosts := s.conf.ServerHost
	if hosts == nil {
		hosts = DefaultBind
	}
	var addrs []netip.Addr
	for _, host := range hosts {
		if a, err := netip.ParseAddr(host); err == nil {
			addrs = append(addrs, a)
			continue
		}
		ips, err := net.DefaultResolver.LookupNetIP(context.Background(), "ip", host)
		if err != nil {
			return &core.HomeAssistantError{Msg: fmt.Sprintf("Cannot resolve listen address %s: %v", pyval.Repr(host), err)}
		}
		addrs = append(addrs, ips...)
	}
	for _, a := range addrs {
		network := "tcp6" // with IPV6_V6ONLY, as asyncio binds several hosts
		if a.Is4() || a.Is4In6() {
			network, a = "tcp4", a.Unmap()
		}
		l, err := lc.Listen(context.Background(), network, netip.AddrPortFrom(a, uint16(s.conf.ServerPort)).String())
		if err != nil {
			s.closeListeners()
			return err
		}
		s.listeners = append(s.listeners, l)
	}
	return nil
}

func (s *Server) closeListeners() {
	for _, l := range s.listeners {
		_ = l.Close()
	}
	s.listeners = nil
}

// Start serves on the bound listeners.
func (s *Server) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.srv != nil {
		return
	}
	s.srv = &http.Server{
		Handler:           s.handler,
		TLSConfig:         s.tlsConfig,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          slog.NewLogLogger(s.log.Handler(), slog.LevelDebug),
	}
	for _, l := range s.listeners {
		if s.tlsConfig != nil {
			l = tls.NewListener(l, s.tlsConfig)
		}
		s.serveDone.Go(func() {
			if err := s.srv.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.log.Error("HTTP server stopped", "err", err)
			}
		})
	}
	if s.listen != "" && len(s.listeners) > 0 {
		addr := s.listeners[0].Addr()
		if addr.Network() == "unix" {
			s.log.Info("Now listening on unix://" + addr.String())
		} else {
			s.log.Info("Now listening on " + addr.String())
		}
	} else {
		s.log.Info("Now listening on port " + strconv.Itoa(s.conf.ServerPort))
	}
}

// Addrs returns the bound addresses.
func (s *Server) Addrs() []net.Addr {
	out := make([]net.Addr, len(s.listeners))
	for i, l := range s.listeners {
		out[i] = l.Addr()
	}
	return out
}

// Stop stops listening and waits (up to ctx) for requests in flight.
func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	s.mu.Unlock()
	if srv == nil {
		s.closeListeners()
		return nil
	}
	err := srv.Shutdown(ctx)
	if err != nil {
		_ = srv.Close()
	}
	s.serveDone.Wait()
	return err
}

// Setup is the http integration's async_setup: load the config (LoadConfig),
// bind with fallback from pending to stable, raise the SSL issues and stop
// with the instance. The caller registers views, then calls Start.
func Setup(h *core.Hass, o Options) (*Server, *ConfigStore, error) {
	if o.Listen != "" {
		if _, _, err := ParseListenAddr(o.Listen); err != nil {
			return nil, nil, err
		}
	}
	store, err := LoadConfigStore(h)
	if err != nil {
		return nil, nil, err
	}
	conf := store.LoadConfig(o.YAML, o.InvalidYAML, o.Issues)
	var srv *Server
	for {
		sc, err := ParseServerConfig(conf)
		if err == nil {
			srv = NewServer(h, sc, o)
			err = srv.Bind()
			if err == nil {
				break
			}
			if o.Listen != "" {
				return nil, nil, err
			}
		}
		if conf, err = store.Fallback(err); err != nil {
			return nil, nil, err
		}
	}
	srv.raiseSSLIssues(o)
	// Bus listeners must not block, and Fire may return before the stop
	// listener runs (another goroutine is dispatching): the shutdown starts
	// at homeassistant_stop or, at the latest, at final write, which waits
	// for it.
	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = srv.Stop(ctx)
				close(done)
			}()
		})
	}
	h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { stop() })
	h.OnFinalWrite(func(ctx context.Context) {
		stop()
		select {
		case <-done:
		case <-ctx.Done():
		}
	})
	return srv, store, nil
}

// raiseSSLIssues creates or clears ssl_profile_outdated and, at start,
// ssl_configured_without_configured_urls.
func (s *Server) raiseSSLIssues(o Options) {
	if o.Issues == nil {
		return
	}
	c := s.conf
	if c.SSLCertificate == "" || c.SSLProfile == SSLIntermediateV6 || c.SSLProfile == SSLModernV6 {
		o.Issues.Delete("http", "ssl_profile_outdated")
	} else {
		_, _ = o.Issues.GetOrCreate("http", "ssl_profile_outdated", registry.IssueCreate{
			IsFixable: true, Severity: registry.SeverityWarning, TranslationKey: "ssl_profile_outdated",
			TranslationPlaceholders: pyval.DictOf("profile", c.SSLProfile),
		})
	}
	if c.SSLCertificate == "" || o.Config == nil {
		return
	}
	cfg := o.Config
	s.hass.Bus.ListenOnce(core.EventHomeAssistantStart, func(*core.Event) {
		if cfg.ExternalURL() == nil && cfg.InternalURL() == nil {
			_, _ = o.Issues.GetOrCreate("http", "ssl_configured_without_configured_urls", registry.IssueCreate{
				Severity: registry.SeverityError, TranslationKey: "ssl_configured_without_configured_urls",
			})
		}
	})
}

// TrustedProxies returns the configured trusted proxy networks.
func (s *Server) TrustedProxies() []netip.Prefix { return s.conf.TrustedProxies }

// VerifyHostsDistinct checks that all hosts resolve and none mix a wildcard
// address (0.0.0.0 / ::) with another address of the same family
// (async_verify_hosts_distinct).
func VerifyHostsDistinct(hosts []string) error {
	seen4 := map[netip.Addr]string{}
	seen6 := map[netip.Addr]string{}
	hasWildcard := func(m map[netip.Addr]string) bool {
		for a := range m {
			if a.IsUnspecified() {
				return true
			}
		}
		return false
	}
	firstHost := func(m map[netip.Addr]string) string {
		for _, h := range m {
			return h
		}
		return ""
	}
	for _, host := range hosts {
		var ips []netip.Addr
		if a, err := netip.ParseAddr(host); err == nil {
			ips = []netip.Addr{a}
		} else {
			resolved, err := net.DefaultResolver.LookupNetIP(context.Background(), "ip", host)
			if err != nil {
				return &core.HomeAssistantError{Msg: fmt.Sprintf("Cannot resolve listen address %s: %v", pyval.Repr(host), err)}
			}
			ips = resolved
		}
		for _, a := range ips {
			m := seen6
			if a.Is4() || a.Is4In6() {
				m, a = seen4, a.Unmap()
			}
			if _, ok := m[a]; ok {
				continue
			}
			if len(m) > 0 && (a.IsUnspecified() || hasWildcard(m)) {
				return &core.HomeAssistantError{
					Msg: fmt.Sprintf("Listen addresses %s and %s overlap: both cannot listen on the same port",
						pyval.Repr(firstHost(m)), pyval.Repr(host)),
				}
			}
			m[a] = host
		}
	}
	return nil
}

// VerifyCanBind checks that a storage config's SSL settings are valid and its
// configured hosts/port can be bound (async_verify_can_bind).
func VerifyCanBind(h *core.Hass, conf *pyval.Dict) error {
	sc, err := ParseServerConfig(conf)
	if err != nil {
		return &core.HomeAssistantError{Msg: err.Error()}
	}
	hosts := sc.ServerHost
	if hosts == nil {
		hosts = DefaultBind
	}
	if err := VerifyHostsDistinct(hosts); err != nil {
		return err
	}
	probe := NewServer(h, sc, Options{})
	defer probe.closeListeners()
	if err := probe.Bind(); err != nil {
		if he, ok := errors.AsType[*core.HomeAssistantError](err); ok {
			return he
		}
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Failed to create HTTP server at port %d: %v", sc.ServerPort, err)}
	}
	return nil
}
