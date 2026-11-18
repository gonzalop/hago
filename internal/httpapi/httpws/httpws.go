// Package httpws is the http integration's websocket commands
// (components/http/websocket_api.py).
package httpws

import (
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Register adds http/config and http/config/promote.
//
// shortcut: http/config/configure waits for HTTP_STORAGE_SCHEMA, the bind
// probes and a restart service; until then the network settings page can
// show the config but not change it.
func Register(ws *wsapi.API, store *httpapi.ConfigStore) {
	ws.Register(&wsapi.Command{Type: "http/config", Admin: true, Async: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			var pending, revert any
			if p := store.Pending(); p != nil {
				pending = p
			}
			if t := store.RevertDeadline(); !t.IsZero() {
				revert = t
			}
			c.SendResult(m.ID, pyval.DictOf(
				"stable", store.Stable(), "pending", pending, "revert_at", revert,
				"active_config_type", string(store.ActiveType()), "default", store.Default(),
			))
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "http/config/promote", Admin: true, Async: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if err := store.Promote(); err != nil {
				if _, ok := err.(*core.HomeAssistantError); !ok {
					return err
				}
				c.SendError(m.ID, wsapi.ErrNotAllowed, err.Error())
				return nil
			}
			c.SendResult(m.ID, nil)
			return nil
		}})
}
