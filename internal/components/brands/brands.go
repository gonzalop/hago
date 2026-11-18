// Package brands is the brands component's access token: the frontend
// adds it to /api/brands image URLs.
package brands

import (
	"crypto/rand"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

// tokenChangeInterval is TOKEN_CHANGE_INTERVAL.
const tokenChangeInterval = 30 * time.Minute

// Setup registers brands/access_token and rotates the token.
//
// shortcut: the /api/brands image proxy (fetching brands.home-assistant.io,
// network egress) is not served yet, so integration logos do not load.
func Setup(h *core.Hass, ws *wsapi.API) {
	var mu sync.Mutex
	token := newToken()
	h.TrackTimeInterval(tokenChangeInterval, func(time.Time) {
		mu.Lock()
		token = newToken()
		mu.Unlock()
	})
	ws.Register(&wsapi.Command{Type: "brands/access_token", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		mu.Lock()
		t := token
		mu.Unlock()
		c.SendResult(m.ID, pyval.DictOf("token", t))
		return nil
	}})
}

// newToken is hex(getrandbits(256))[2:]: no leading zeros.
func newToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return strings.TrimLeft(hex.EncodeToString(b), "0")
}
