// Package logger is the logger component's websocket commands.
package logger

import (
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

// levelInfo is logging.INFO, hago's log level.
const levelInfo = 20

// Setup registers logger/log_info.
//
// shortcut: per-integration levels (logger/integration_log_level, the
// logger: YAML and set_level service) are not supported yet; every
// integration logs at INFO.
func Setup(cfg *coreconfig.Config, ws *wsapi.API) {
	ws.Register(&wsapi.Command{Type: "logger/log_info", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		out := pyval.NewList()
		for _, d := range cfg.Components().All() {
			out.Items = append(out.Items, pyval.DictOf("domain", d, "level", int64(levelInfo)))
		}
		c.SendResult(m.ID, out)
		return nil
	}})
}
