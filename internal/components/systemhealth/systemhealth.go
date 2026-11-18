// Package systemhealth is the system_health component: the system
// information page's data.
package systemhealth

import (
	"maps"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/systeminfo"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Info returns an integration's system health info.
type Info func() (*pyval.Dict, error)

type registration struct {
	info      Info
	manageURL string
}

// SystemHealth holds the integrations' registrations.
type SystemHealth struct {
	log  func(msg string, args ...any)
	mu   sync.Mutex
	regs map[string]registration
}

// Register is SystemHealthRegistration.async_register_info; manageURL may
// be empty.
func (s *SystemHealth) Register(domain, manageURL string, info Info) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.regs[domain] = registration{info, manageURL}
}

// data is _registered_domain_data: each integration's info, by domain.
//
// shortcut: info callbacks run in turn, with no timeout and no pending
// values (hago's are all immediate).
func (s *SystemHealth) data() *pyval.Dict {
	s.mu.Lock()
	regs := maps.Clone(s.regs)
	s.mu.Unlock()
	out := pyval.NewDict()
	for _, domain := range slices.Sorted(maps.Keys(regs)) {
		r := regs[domain]
		info, err := r.info()
		if err != nil {
			s.log("Error fetching info", "err", err)
			info = pyval.DictOf("error", pyval.DictOf("type", "failed", "error", "unknown"))
		}
		d := pyval.DictOf("info", info)
		if r.manageURL != "" {
			_ = d.Set("manage_url", r.manageURL)
		}
		_ = out.Set(domain, d)
	}
	return out
}

// Setup registers system_health/info and homeassistant's info.
func Setup(h *core.Hass, cfg *coreconfig.Config, ws *wsapi.API) *SystemHealth {
	s := &SystemHealth{log: h.Log.With("component", "system_health").Error, regs: map[string]registration{}}
	s.Register("homeassistant", "", func() (*pyval.Dict, error) {
		info := systeminfo.Info(cfg.TimeZone())
		get := func(k string) any { v, _ := info.GetStr(k); return v }
		return pyval.DictOf(
			"version", "core-"+pyval.Str(get("version")), "installation_type", get("installation_type"),
			"dev", get("dev"), "hassio", get("hassio"), "docker", get("docker"), "container_arch", get("container_arch"),
			"user", get("user"), "virtualenv", get("virtualenv"), "python_version", get("python_version"),
			"os_name", get("os_name"), "os_version", get("os_version"), "arch", get("arch"),
			"timezone", get("timezone"), "config_dir", h.ConfigDir,
		), nil
	})
	ws.Register(&wsapi.Command{Type: "system_health/info", Async: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		data := s.data()
		c.Subscribe(m.ID, func() {})
		c.SendResult(m.ID, nil)
		c.SendEvent(m.ID, pyval.DictOf("type", "initial", "data", data))
		c.SendEvent(m.ID, pyval.DictOf("type", "finish"))
		return nil
	}})
	return s
}
