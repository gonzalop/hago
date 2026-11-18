// Package network is the network component's network/url command.
package network

import (
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Setup registers network/url.
//
// shortcut: network adapters (network, network/configure) come with
// discovery integrations; hago has no Home Assistant Cloud URL.
func Setup(srv *httpapi.Server, ws *wsapi.API) {
	ws.Register(&wsapi.Command{Type: "network/url", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		opt := func(s string, err error) any {
			if err != nil {
				return nil
			}
			return s
		}
		c.SendResult(m.ID, pyval.DictOf("internal", opt(srv.InternalURL()), "external", opt(srv.ExternalURL()), "cloud", nil))
		return nil
	}})
}
