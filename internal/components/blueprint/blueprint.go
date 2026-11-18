// Package blueprint is the blueprint component's websocket API.
package blueprint

import (
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Setup registers blueprint/list.
//
// shortcut: blueprints arrive with automations and scripts (stage 5); no
// domain has any yet.
func Setup(ws *wsapi.API) {
	ws.Register(&wsapi.Command{Type: "blueprint/list", Async: true,
		Fields: []schema.Field{schema.F(schema.Required("domain"), schema.String)},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			c.SendResult(m.ID, pyval.NewDict())
			return nil
		}})
}
