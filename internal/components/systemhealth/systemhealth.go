// Package systemhealth is the system_health component: the system
// information page's data.
package systemhealth

import (
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/systeminfo"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Setup registers system_health/info.
//
// shortcut: only homeassistant reports system health yet; other
// integrations' system_health platforms come with them.
func Setup(h *core.Hass, cfg *coreconfig.Config, ws *wsapi.API) {
	ws.Register(&wsapi.Command{Type: "system_health/info", Async: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		info := systeminfo.Info(cfg.TimeZone())
		get := func(k string) any { v, _ := info.GetStr(k); return v }
		ha := pyval.DictOf(
			"version", "core-"+pyval.Str(get("version")), "installation_type", get("installation_type"),
			"dev", get("dev"), "hassio", get("hassio"), "docker", get("docker"), "container_arch", get("container_arch"),
			"user", get("user"), "virtualenv", get("virtualenv"), "python_version", get("python_version"),
			"os_name", get("os_name"), "os_version", get("os_version"), "arch", get("arch"),
			"timezone", get("timezone"), "config_dir", h.ConfigDir,
		)
		c.Subscribe(m.ID, func() {})
		c.SendResult(m.ID, nil)
		c.SendEvent(m.ID, pyval.DictOf("type", "initial", "data", pyval.DictOf("homeassistant", pyval.DictOf("info", ha))))
		c.SendEvent(m.ID, pyval.DictOf("type", "finish"))
		return nil
	}})
}
