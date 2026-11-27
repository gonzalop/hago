// Package httpws is the http integration's websocket commands
// (components/http/websocket_api.py).
package httpws

import (
	"context"
	"slices"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

const (
	errBindFailed = "bind_failed"
	errNotRunning = "not_running"
)

// Register adds http/config, http/config/configure and http/config/promote.
func Register(ws *wsapi.API, store *httpapi.ConfigStore, srv *httpapi.Server, h *core.Hass) {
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
	ws.Register(&wsapi.Command{Type: "http/config/configure", Admin: true, Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("config"), schema.Any(schema.Literal(nil), httpapi.StorageSchema)),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			if st := h.State(); st != core.StateRunning {
				c.SendError(m.ID, errNotRunning,
					"The HTTP configuration can only be changed while Home Assistant is running, current state: "+string(st))
				return nil
			}
			var conf *pyval.Dict
			if raw := m.Get("config"); raw != nil {
				conf = raw.(*pyval.Dict)
			}
			if conf != nil {
				portV, _ := conf.GetStr(httpapi.ConfServerPort)
				port := int(portV.(int64))
				hosts := httpapi.DefaultBind
				if hv, ok := conf.GetStr(httpapi.ConfServerHost); ok && hv != nil {
					lst := hv.(*pyval.List)
					hosts = make([]string, len(lst.Items))
					for i, it := range lst.Items {
						hosts[i] = it.(string)
					}
				}
				var probeErr error
				if port != srv.Port() {
					probeErr = httpapi.VerifyCanBind(h, conf)
				} else if !slices.Equal(hosts, srv.Hosts()) {
					probeErr = httpapi.VerifyHostsDistinct(hosts)
				}
				if probeErr != nil {
					c.SendError(m.ID, errBindFailed, probeErr.Error())
					return nil
				}
			}
			prevPending := store.Pending()
			if err := store.SetPending(conf); err != nil {
				return err
			}
			newPending := store.Pending()
			restart := !pendingEqual(newPending, prevPending)
			c.SendResult(m.ID, pyval.DictOf("restart", restart))
			if restart {
				if h.Services.Has("homeassistant", "restart") {
					_, _ = h.Services.Call(context.Background(), "homeassistant", "restart", nil, core.CallOptions{})
				} else if store.Restart != nil {
					store.Restart()
				}
			}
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

func pendingEqual(a, b *pyval.Dict) bool {
	if a == nil || b == nil {
		return a == b
	}
	return pyval.Equal(a, b)
}
