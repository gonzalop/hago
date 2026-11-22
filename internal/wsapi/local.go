package wsapi

import (
	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/pyval"
)

// LocalConn returns an in-process connection of user, without a socket:
// what it sends goes to send. Tests and in-process clients use it.
func (a *API) LocalConn(user *auth.User, send func([]byte)) *Conn {
	return &Conn{API: a, Hass: a.hass, User: user, Log: a.log, local: send, subs: map[any]func(){}, features: pyval.NewDict()}
}

// Handle handles one command message as the socket's reader does. Calls
// must not overlap.
func (c *Conn) Handle(msg *pyval.Dict) { c.handle(msg) }

// CancelSubscriptions cancels every subscription of the connection, as a
// disconnect does, but keeps it open.
func (c *Conn) CancelSubscriptions() { c.unsubscribeAll(nil) }
