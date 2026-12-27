// Package systemhealth is the system_health component: the system
// information page's data.
package systemhealth

import (
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/systeminfo"
	"github.com/gonzalop/hago/internal/wsapi"
)

// InfoCallbackTimeout matches HA's INFO_CALLBACK_TIMEOUT (5 seconds).
const InfoCallbackTimeout = 5 * time.Second

// Info returns an integration's system health info.
type Info func() (*pyval.Dict, error)

// InfoContext returns an integration's system health info with cancellation
// and timeout propagation.
type InfoContext func(context.Context) (*pyval.Dict, error)

type registration struct {
	info      InfoContext
	manageURL string
}

// SystemHealth holds the integrations' registrations.
type SystemHealth struct {
	log     func(msg string, args ...any)
	mu      sync.Mutex
	timeout time.Duration
	regs    map[string]registration
}

// Register is SystemHealthRegistration.async_register_info; manageURL may
// be empty.
func (s *SystemHealth) Register(domain, manageURL string, info Info) {
	s.RegisterContext(domain, manageURL, func(context.Context) (*pyval.Dict, error) {
		return info()
	})
}

// RegisterContext registers a context-aware info callback for domain.
func (s *SystemHealth) RegisterContext(domain, manageURL string, info InfoContext) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.regs[domain] = registration{info: info, manageURL: manageURL}
}

// SetTimeout overrides the per-callback timeout (tests).
func (s *SystemHealth) SetTimeout(d time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.timeout = d
}

// formatValue mirrors HA's _format_value (dates serialized with type: "date").
func formatValue(v any) any {
	if t, ok := v.(time.Time); ok {
		return pyval.DictOf("value", t.UTC().Format(time.RFC3339Nano), "type", "date")
	}
	return v
}

func (s *SystemHealth) fetchOne(ctx context.Context, timeout time.Duration, r registration) *pyval.Dict {
	type result struct {
		info *pyval.Dict
		err  error
	}
	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ch := make(chan result, 1)
	go func() {
		info, err := r.info(tctx)
		ch <- result{info: info, err: err}
	}()

	var info *pyval.Dict
	select {
	case res := <-ch:
		if res.err != nil {
			if tctx.Err() != nil {
				info = pyval.DictOf("error", pyval.DictOf("type", "failed", "error", "timeout"))
			} else {
				s.log("Error fetching info", "err", res.err)
				info = pyval.DictOf("error", pyval.DictOf("type", "failed", "error", "unknown"))
			}
		} else {
			info = pyval.NewDict()
			if res.info != nil {
				for i := range res.info.Len() {
					k, v := res.info.At(i)
					_ = info.Set(k, formatValue(v))
				}
			}
		}
	case <-tctx.Done():
		if ctx.Err() != nil {
			info = pyval.DictOf("error", pyval.DictOf("type", "failed", "error", "unknown"))
		} else {
			info = pyval.DictOf("error", pyval.DictOf("type", "failed", "error", "timeout"))
		}
	}

	d := pyval.DictOf("info", info)
	if r.manageURL != "" {
		_ = d.Set("manage_url", r.manageURL)
	}
	return d
}

// data runs all registered info callbacks concurrently with per-callback timeouts.
//
// shortcut: individual keys do not yield pending coroutines (only async_check_can_reach_url
// upstream uses per-key pending tasks).
func (s *SystemHealth) data(ctx context.Context) *pyval.Dict {
	s.mu.Lock()
	regs := maps.Clone(s.regs)
	timeout := s.timeout
	s.mu.Unlock()
	if timeout <= 0 {
		timeout = InfoCallbackTimeout
	}

	domains := slices.Sorted(maps.Keys(regs))
	results := make([]*pyval.Dict, len(domains))
	var wg sync.WaitGroup
	wg.Add(len(domains))
	for i, domain := range domains {
		go func(idx int, r registration) {
			defer wg.Done()
			results[idx] = s.fetchOne(ctx, timeout, r)
		}(i, regs[domain])
	}
	wg.Wait()

	out := pyval.NewDict()
	for i, domain := range domains {
		_ = out.Set(domain, results[i])
	}
	return out
}

// Setup registers system_health/info and homeassistant's info.
func Setup(h *core.Hass, cfg *coreconfig.Config, ws *wsapi.API, hagoVersion string) *SystemHealth {
	s := &SystemHealth{
		log:     h.Log.With("component", "system_health").Error,
		timeout: InfoCallbackTimeout,
		regs:    map[string]registration{},
	}
	if hagoVersion == "" {
		hagoVersion = "dev"
	}
	installType := "hago (" + hagoVersion + ")"
	s.Register("homeassistant", "", func() (*pyval.Dict, error) {
		info := systeminfo.Info(cfg.TimeZone())
		get := func(k string) any { v, _ := info.GetStr(k); return v }
		return pyval.DictOf(
			"version", "core-"+pyval.Str(get("version")), "installation_type", installType,
			"dev", get("dev"), "hassio", get("hassio"), "docker", get("docker"), "container_arch", get("container_arch"),
			"user", get("user"), "virtualenv", get("virtualenv"), "python_version", get("python_version"),
			"os_name", get("os_name"), "os_version", get("os_version"), "arch", get("arch"),
			"timezone", get("timezone"), "config_dir", h.ConfigDir,
		), nil
	})
	ws.Register(&wsapi.Command{Type: "system_health/info", Async: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// Keep subscription registered until the client sends unsubscribe_events (HA frontend parity).
		c.Subscribe(m.ID, cancel)
		data := s.data(ctx)
		c.SendResult(m.ID, nil)
		c.SendEvent(m.ID, pyval.DictOf("type", "initial", "data", data))
		c.SendEvent(m.ID, pyval.DictOf("type", "finish"))
		return nil
	}})
	return s
}
