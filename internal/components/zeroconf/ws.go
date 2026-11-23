package zeroconf

import (
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func (z *Zeroconf) registerWS(ws *wsapi.API) {
	if ws == nil {
		return
	}
	ws.Register(&wsapi.Command{
		Type:  "zeroconf/subscribe_discovery",
		Admin: true,
		Async: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			unsub := z.b.subscribe(
				func(info ServiceInfo) {
					if !z.b.watched(info.Type) {
						return
					}
					c.SendEvent(m.ID, pyval.DictOf("add", pyval.NewList(info.WSJSON())))
				},
				func(name string) {
					c.SendEvent(m.ID, pyval.DictOf("remove", pyval.NewList(pyval.DictOf("name", name))))
				},
			)
			c.Subscribe(m.ID, unsub)
			c.SendResult(m.ID, nil)
			for _, info := range z.Services() {
				if z.b.watched(info.Type) {
					c.SendEvent(m.ID, pyval.DictOf("add", pyval.NewList(info.WSJSON())))
				}
			}
			return nil
		},
	})
}
