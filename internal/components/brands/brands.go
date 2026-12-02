// Package brands is the brands component: access token rotation and
// /api/brands/* image proxy with disk cache against brands.home-assistant.io.
package brands

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

const (
	// Domain is the brands integration domain.
	Domain = "brands"

	defaultCDNURL       = "https://brands.home-assistant.io"
	cdnTimeout          = 10 * time.Second
	cacheTTL            = 30 * 24 * time.Hour
	tokenChangeInterval = 30 * time.Minute
	placeholderDomain   = "_placeholder"
	maxImageBytes       = 4 << 20 // 4 MiB safety cap on CDN responses
	maxMemEntries       = 1024    // cap in-memory cache entries (including 404s)
)

var (
	categoryRe      = regexp.MustCompile(`^[a-z0-9_]+$`)
	hardwareImageRe = regexp.MustCompile(`^[a-z0-9_-]+\.png$`)
	allowedImages   = map[string]bool{
		"icon.png":         true,
		"logo.png":         true,
		"icon@2x.png":      true,
		"logo@2x.png":      true,
		"dark_icon.png":    true,
		"dark_logo.png":    true,
		"dark_icon@2x.png": true,
		"dark_logo@2x.png": true,
	}
)

// Options configures the optional HTTP image proxy for brands.
type Options struct {
	HTTP       *httpapi.Server
	ConfigDir  string
	Offline    bool
	CDNURL     string
	HTTPClient *http.Client
}

type cacheEntry struct {
	data      []byte // nil means cached 404
	fetchedAt time.Time
}

type service struct {
	hass     *core.Hass
	cdnURL   string
	client   *http.Client
	cacheDir string
	offline  bool

	mu         sync.RWMutex
	tokens     []string // up to 2 tokens (previous + current)
	mem        map[string]cacheEntry
	refreshing map[string]struct{}
}

// Setup registers brands/access_token, rotates the token, and when opts.HTTP
// is provided, registers the /api/brands/* image proxy views.
func Setup(h *core.Hass, ws *wsapi.API, opts ...Options) {
	setup(h, ws, opts...)
}

func setup(h *core.Hass, ws *wsapi.API, opts ...Options) *service {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	cdn := strings.TrimRight(o.CDNURL, "/")
	if cdn == "" {
		cdn = defaultCDNURL
	}
	client := o.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: cdnTimeout}
	}
	var cacheDir string
	if o.ConfigDir != "" {
		cacheDir = filepath.Join(o.ConfigDir, ".cache", Domain)
	}
	s := &service{
		hass:       h,
		cdnURL:     cdn,
		client:     client,
		cacheDir:   cacheDir,
		offline:    o.Offline,
		tokens:     []string{newToken()},
		mem:        map[string]cacheEntry{},
		refreshing: map[string]struct{}{},
	}

	h.TrackTimeInterval(tokenChangeInterval, func(time.Time) {
		s.mu.Lock()
		tok := newToken()
		if len(s.tokens) >= 2 {
			s.tokens[0] = s.tokens[1]
			s.tokens[1] = tok
		} else {
			s.tokens = append(s.tokens, tok)
		}
		s.mu.Unlock()
	})

	if ws != nil {
		ws.Register(&wsapi.Command{Type: "brands/access_token", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			c.SendResult(m.ID, pyval.DictOf("token", s.currentToken()))
			return nil
		}})
	}

	if o.HTTP != nil {
		s.registerViews(o.HTTP)
	}
	return s
}

func (s *service) currentToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.tokens[len(s.tokens)-1]
}

func (s *service) registerViews(srv *httpapi.Server) {
	views := []*httpapi.View{
		{
			URL:    "/api/brands/integration/{domain}/{image}",
			Name:   "api:brands:integration",
			NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodGet: s.handleIntegration,
			},
		},
		{
			URL:    "/api/brands/marketplace/{domain}/{image}",
			Name:   "api:brands:marketplace",
			NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodGet: s.handleMarketplace,
			},
		},
		{
			URL:    "/api/brands/hardware/{category}/{image}",
			Name:   "api:brands:hardware",
			NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodGet: s.handleHardware,
			},
		},
	}
	for _, v := range views {
		_ = srv.RegisterView(v)
	}
}

func (s *service) authenticate(w http.ResponseWriter, r *http.Request) bool {
	if httpapi.Info(r).Authenticated {
		return true
	}
	if q := r.URL.Query().Get("token"); q != "" {
		s.mu.RLock()
		var match int
		qb := []byte(q)
		for _, tok := range s.tokens {
			match |= subtle.ConstantTimeCompare([]byte(tok), qb)
		}
		s.mu.RUnlock()
		if match == 1 {
			return true
		}
	}
	if r.Header.Get("Authorization") != "" {
		httpapi.WriteError(w, http.StatusUnauthorized)
		return false
	}
	httpapi.WriteError(w, http.StatusForbidden)
	return false
}

func (s *service) handleIntegration(w http.ResponseWriter, r *http.Request) error {
	if !s.authenticate(w, r) {
		return nil
	}
	domain := r.PathValue("domain")
	image := r.PathValue("image")
	if !core.ValidDomain(domain) || !allowedImages[image] {
		httpapi.WriteError(w, http.StatusNotFound)
		return nil
	}
	usePlaceholder := r.URL.Query().Get("placeholder") != "no"
	s.serveFromCacheOrCDN(w, r, "brands/"+domain+"/"+image, "integrations/"+domain+"/"+image, image, usePlaceholder)
	return nil
}

func (s *service) handleMarketplace(w http.ResponseWriter, r *http.Request) error {
	if !s.authenticate(w, r) {
		return nil
	}
	domain := r.PathValue("domain")
	image := r.PathValue("image")
	if !core.ValidDomain(domain) || !allowedImages[image] {
		httpapi.WriteError(w, http.StatusNotFound)
		return nil
	}
	usePlaceholder := r.URL.Query().Get("placeholder") != "no"
	if data := s.getImageData(r, domain+"/"+image, "integrations/"+domain+"/"+image); data != nil {
		writePNG(w, data)
		return nil
	}
	s.serveFromCacheOrCDN(w, r, "marketplace/"+domain+"/"+image, "marketplace/"+domain+"/"+image, image, usePlaceholder)
	return nil
}

func (s *service) handleHardware(w http.ResponseWriter, r *http.Request) error {
	if !s.authenticate(w, r) {
		return nil
	}
	category := r.PathValue("category")
	image := r.PathValue("image")
	if !categoryRe.MatchString(category) || !hardwareImageRe.MatchString(image) {
		httpapi.WriteError(w, http.StatusNotFound)
		return nil
	}
	sub := "hardware/" + category + "/" + image
	s.serveFromCacheOrCDN(w, r, sub, sub, image, false)
	return nil
}

func (s *service) serveFromCacheOrCDN(w http.ResponseWriter, r *http.Request, cdnPath, cacheSubpath, image string, fallbackPlaceholder bool) {
	data := s.getImageData(r, cdnPath, cacheSubpath)
	if data == nil && fallbackPlaceholder && allowedImages[image] {
		data = s.getImageData(r, "_/"+placeholderDomain+"/"+image, "integrations/"+placeholderDomain+"/"+image)
	}
	if data == nil {
		httpapi.WriteError(w, http.StatusNotFound)
		return
	}
	writePNG(w, data)
}

func (s *service) getImageData(r *http.Request, cdnPath, cacheSubpath string) []byte {
	now := time.Now()
	if data, fetchedAt, ok := s.readCache(cacheSubpath); ok {
		if !s.offline && now.Sub(fetchedAt) > cacheTTL {
			s.startRefresh(cdnPath, cacheSubpath)
		}
		return data
	}
	if s.offline {
		return nil
	}
	return s.fetchAndCacheCtx(r, cdnPath, cacheSubpath)
}

func (s *service) startRefresh(cdnPath, cacheSubpath string) {
	s.mu.Lock()
	if _, ok := s.refreshing[cacheSubpath]; ok {
		s.mu.Unlock()
		return
	}
	if s.refreshing == nil {
		s.refreshing = map[string]struct{}{}
	}
	s.refreshing[cacheSubpath] = struct{}{}
	s.mu.Unlock()
	go func() {
		defer func() {
			s.mu.Lock()
			delete(s.refreshing, cacheSubpath)
			s.mu.Unlock()
		}()
		s.fetchAndCache(cdnPath, cacheSubpath)
	}()
}

func (s *service) readCache(cacheSubpath string) (data []byte, fetchedAt time.Time, ok bool) {
	s.mu.RLock()
	if e, found := s.mem[cacheSubpath]; found {
		s.mu.RUnlock()
		return e.data, e.fetchedAt, true
	}
	s.mu.RUnlock()

	if s.cacheDir == "" {
		return nil, time.Time{}, false
	}
	p := filepath.Join(s.cacheDir, filepath.FromSlash(cacheSubpath))
	fi, err := os.Stat(p)
	if err != nil || fi.IsDir() {
		return nil, time.Time{}, false
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, time.Time{}, false
	}
	if len(raw) == 0 {
		raw = nil // empty file is a cached 404 marker
	}
	s.mu.Lock()
	s.putMemLocked(cacheSubpath, cacheEntry{data: raw, fetchedAt: fi.ModTime()})
	s.mu.Unlock()
	return raw, fi.ModTime(), true
}

func (s *service) putMemLocked(key string, entry cacheEntry) {
	if _, exists := s.mem[key]; !exists && len(s.mem) >= maxMemEntries {
		var oldestKey string
		var oldestTime time.Time
		first := true
		for k, v := range s.mem {
			if first || v.fetchedAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = v.fetchedAt
				first = false
			}
		}
		if !first {
			delete(s.mem, oldestKey)
		}
	}
	s.mem[key] = entry
}

func (s *service) writeCache(cacheSubpath string, data []byte) {
	s.mu.Lock()
	s.putMemLocked(cacheSubpath, cacheEntry{data: data, fetchedAt: time.Now()})
	s.mu.Unlock()

	// Do not persist 404 markers to disk so arbitrary invalid requests cannot
	// exhaust filesystem inodes under .cache/brands.
	if s.cacheDir == "" || len(data) == 0 {
		return
	}
	p := filepath.Join(s.cacheDir, filepath.FromSlash(cacheSubpath))
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".brand-*.tmp")
	if err != nil {
		return
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return
	}
	_ = os.Chmod(tmpName, 0o644)
	if err := os.Rename(tmpName, p); err != nil {
		_ = os.Remove(tmpName)
	}
}

func (s *service) fetchAndCache(cdnPath, cacheSubpath string) {
	s.fetchAndCacheCtx(nil, cdnPath, cacheSubpath)
}

func (s *service) fetchAndCacheCtx(r *http.Request, cdnPath, cacheSubpath string) []byte {
	url := s.cdnURL + "/" + cdnPath
	var req *http.Request
	var err error
	if r != nil {
		req, err = http.NewRequestWithContext(r.Context(), http.MethodGet, url, nil)
	} else {
		req, err = http.NewRequest(http.MethodGet, url, nil)
	}
	if err != nil {
		return nil
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode == http.StatusNotFound {
		s.writeCache(cacheSubpath, nil)
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil || len(data) == 0 || len(data) > maxImageBytes {
		return nil
	}
	s.writeCache(cacheSubpath, data)
	return data
}

func writePNG(w http.ResponseWriter, data []byte) {
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// newToken is hex(getrandbits(256))[2:]: no leading zeros.
func newToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return strings.TrimLeft(hex.EncodeToString(b), "0")
}
