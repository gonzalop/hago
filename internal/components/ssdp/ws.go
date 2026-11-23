package ssdp

import (
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func (s *SSDP) registerWS(ws *wsapi.API) {
	if ws == nil {
		return
	}
	ws.Register(&wsapi.Command{
		Type:  "ssdp/subscribe_discovery",
		Admin: true,
		Async: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			unsub := s.scanner.subscribe(func(info ServiceInfo, ch Change) {
				if ch == ByeBye {
					c.SendEvent(m.ID, pyval.DictOf(
						"remove", pyval.NewList(pyval.DictOf(
							"ssdp_st", info.SSDPST,
							"ssdp_location", info.SSDPLocation,
						)),
					))
					return
				}
				c.SendEvent(m.ID, pyval.DictOf("add", pyval.NewList(info.WSJSON())))
			})
			c.Subscribe(m.ID, unsub)
			c.SendResult(m.ID, nil)
			for _, info := range s.scanner.listServices(time.Now()) {
				c.SendEvent(m.ID, pyval.DictOf("add", pyval.NewList(info.WSJSON())))
			}
			return nil
		},
	})
}
