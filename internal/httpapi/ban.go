package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/gonzalop/hago/internal/core"
)

// IPBansFile is the ban list in the config dir (ban.IP_BANS_FILE).
const IPBansFile = "ip_bans.yaml"

// Persistent notification ids of failed logins and bans.
const (
	NotificationIDBan   = "ip-ban"
	NotificationIDLogin = "http-login"
)

// reverseDNSTimeout bounds the lookup that only feeds the log message.
const reverseDNSTimeout = time.Second

// Notifier creates a persistent notification (message, title, id).
type Notifier func(message, title, id string)

// banManager is IpBanManager plus the failed-login counters.
type banManager struct {
	path      string
	log       *slog.Logger
	now       func() time.Time
	threshold int
	notify    Notifier

	mu     sync.Mutex
	bans   map[netip.Addr]time.Time
	failed map[netip.Addr]int
	fileMu sync.Mutex
}

func newBanManager(configDir string, threshold int, log *slog.Logger, now func() time.Time, notify Notifier) *banManager {
	return &banManager{
		path: filepath.Join(configDir, IPBansFile), log: log, now: now, threshold: threshold, notify: notify,
		bans: map[netip.Addr]time.Time{}, failed: map[netip.Addr]int{},
	}
}

// load reads ip_bans.yaml; bad entries are logged and skipped.
func (b *banManager) load() {
	raw, err := os.ReadFile(b.path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	if err != nil {
		b.log.Error(fmt.Sprintf("Unable to load %s: %v", b.path, err))
		return
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		b.log.Error(fmt.Sprintf("Unable to load %s: %v", b.path, err))
		return
	}
	bans := map[netip.Addr]time.Time{}
	if len(doc.Content) == 1 && doc.Content[0].Kind == yaml.MappingNode {
		m := doc.Content[0]
		for i := 0; i+1 < len(m.Content); i += 2 {
			key, val := m.Content[i], m.Content[i+1]
			at, ok := banEntry(val)
			if !ok {
				b.log.Error(fmt.Sprintf("Failed to load IP ban %s: expected a dictionary", val.Value))
				continue
			}
			a, err := parsePyIP(key.Value)
			if err != nil {
				b.log.Error("Failed to load IP ban: invalid IP address " + key.Value)
				continue
			}
			if at.IsZero() {
				at = b.now()
			}
			bans[a] = at
		}
	}
	b.mu.Lock()
	b.bans = bans
	b.mu.Unlock()
}

// banEntry validates {banned_at: datetime | null}; a missing or null
// banned_at is the zero time.
func banEntry(n *yaml.Node) (time.Time, bool) {
	if n.Kind != yaml.MappingNode {
		return time.Time{}, false
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value != "banned_at" {
			continue
		}
		v := n.Content[i+1]
		if v.Tag == "!!null" {
			return time.Time{}, true
		}
		t, ok := core.ParseDatetime(v.Value)
		return t, ok
	}
	return time.Time{}, true
}

func (b *banManager) banned(a netip.Addr) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.bans[a]
	return ok
}

// addBan bans a and appends it to ip_bans.yaml (async_add_ban).
func (b *banManager) addBan(a netip.Addr) {
	b.mu.Lock()
	if _, ok := b.bans[a]; ok {
		b.mu.Unlock()
		return
	}
	at := b.now()
	b.bans[a] = at
	b.mu.Unlock()
	entry := fmt.Sprintf("\n%s:\n  banned_at: '%s'\n", a, core.IsoFormat(at))
	b.fileMu.Lock()
	defer b.fileMu.Unlock()
	f, err := os.OpenFile(b.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		_, err = f.WriteString(entry)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		// The ban still applies until restart.
		b.log.Error(fmt.Sprintf("Unable to save the ban of %s: %v", a, err))
	}
}

// countWrongLogin counts a failed login and reports whether it banned a
// (_async_count_wrong_login).
func (b *banManager) countWrongLogin(a netip.Addr) bool {
	if b.threshold < 1 {
		return false
	}
	b.mu.Lock()
	b.failed[a]++
	n := b.failed[a]
	b.mu.Unlock()
	if n < b.threshold {
		return false
	}
	b.addBan(a)
	return true
}

// ProcessWrongLogin records a failed login or a request with invalid
// authentication from r's client: count, maybe ban, log and notify
// (ban.process_wrong_login). Views that log in call it on failures.
func (s *Server) ProcessWrongLogin(r *http.Request) {
	ri := Info(r)
	remote := ri.Remote
	banned := false
	if s.bans != nil && remote.IsValid() {
		banned = s.bans.countWrongLogin(remote)
	}
	host := remote.String()
	if remote.IsValid() {
		ctx, cancel := context.WithTimeout(r.Context(), reverseDNSTimeout)
		if names, err := s.lookupAddr(ctx, host); err == nil && len(names) > 0 {
			host = trimDot(names[0])
		}
		cancel()
	}
	base := fmt.Sprintf("Login attempt or request with invalid authentication from %s (%s).", host, remote)
	s.log.Warn(fmt.Sprintf("%s Requested URL: '%s'. (%s)", base, r.URL.RequestURI(), pyNone(r.Header.Get("User-Agent"))))
	if s.notify != nil {
		s.notify(base+" See the log for details.", "Login attempt failed", NotificationIDLogin)
	}
	if banned {
		s.log.Warn(fmt.Sprintf("Banned IP %s for too many login attempts", remote))
		if s.notify != nil {
			s.notify("Too many login attempts from "+remote.String(), "Banning IP address", NotificationIDBan)
		}
	}
}

// ProcessSuccessLogin resets the failed-login counter of r's client.
func (s *Server) ProcessSuccessLogin(r *http.Request) {
	if s.bans == nil || s.bans.threshold < 1 {
		return
	}
	s.bans.mu.Lock()
	delete(s.bans.failed, Info(r).Remote)
	s.bans.mu.Unlock()
}

func trimDot(s string) string {
	if len(s) > 1 && s[len(s)-1] == '.' {
		return s[:len(s)-1]
	}
	return s
}

func pyNone(s string) string {
	if s == "" {
		return "None"
	}
	return s
}

// banMiddleware refuses banned clients with 403 and counts requests the
// view layer refused with 401 as failed logins.
func (s *Server) banMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ri := Info(r)
		if s.bans.banned(ri.Remote) {
			WriteError(w, http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
		if ri.unauthorized {
			s.ProcessWrongLogin(r)
		}
	})
}
