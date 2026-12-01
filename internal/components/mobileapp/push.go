package mobileapp

import (
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

const (
	pushConfirmTimeout = 10 * time.Second

	wsCmdPushChannel = "mobile_app/push_notification_channel"
	wsCmdPushConfirm = "mobile_app/push_notification_confirm"
)

type pendingPush struct {
	stop     func() bool
	fallback func()
}

type pushChannel struct {
	m              *MobileApp
	webhookID      string
	supportConfirm bool
	send           func(*pyval.Dict)

	mu      sync.Mutex
	closed  bool
	pending map[string]*pendingPush
}

func newPushChannel(m *MobileApp, webhookID string, supportConfirm bool, send func(*pyval.Dict)) *pushChannel {
	return &pushChannel{
		m:              m,
		webhookID:      webhookID,
		supportConfirm: supportConfirm,
		send:           send,
		pending:        make(map[string]*pendingPush),
	}
}

func (ch *pushChannel) sendNotification(payload *pyval.Dict, fallback func(*pyval.Dict)) {
	wsMsg := payload.Copy()
	if !ch.supportConfirm {
		ch.send(wsMsg)
		return
	}

	confirmID, _ := generateHexSecret()
	_ = wsMsg.Set("hass_confirm_id", confirmID)

	var fallbackMsg *pyval.Dict
	if fallback != nil {
		fallbackMsg = payload.Copy()
	}

	ch.mu.Lock()
	if ch.closed {
		ch.mu.Unlock()
		if fallback != nil {
			fallback(fallbackMsg)
		}
		return
	}
	stop := ch.m.afterFunc(pushConfirmTimeout, func() {
		ch.failPending(confirmID)
	})
	ch.pending[confirmID] = &pendingPush{
		stop: stop,
		fallback: func() {
			if fallback != nil {
				fallback(fallbackMsg)
			}
		},
	}
	ch.mu.Unlock()

	ch.send(wsMsg)
}

func (ch *pushChannel) failPending(confirmID string) {
	ch.mu.Lock()
	p := ch.pending[confirmID]
	delete(ch.pending, confirmID)
	ch.mu.Unlock()
	if p == nil {
		return
	}
	ch.teardown()
	if p.fallback != nil {
		p.fallback()
	}
}

func (ch *pushChannel) confirm(confirmID string) bool {
	ch.mu.Lock()
	p := ch.pending[confirmID]
	delete(ch.pending, confirmID)
	ch.mu.Unlock()
	if p == nil {
		return false
	}
	if p.stop != nil {
		p.stop()
	}
	return true
}

func (ch *pushChannel) teardown() {
	ch.mu.Lock()
	if ch.closed {
		ch.mu.Unlock()
		return
	}
	ch.closed = true
	fallbacks := make([]func(), 0, len(ch.pending))
	for id, p := range ch.pending {
		if p.stop != nil {
			p.stop()
		}
		if p.fallback != nil {
			fallbacks = append(fallbacks, p.fallback)
		}
		delete(ch.pending, id)
	}
	ch.mu.Unlock()

	ch.m.unregisterPushChannel(ch.webhookID, ch)
	for _, fb := range fallbacks {
		go fb()
	}
}

func (m *MobileApp) afterFunc(d time.Duration, f func()) func() bool {
	if m.o.Hass != nil && m.o.Hass.Timers != nil {
		return m.o.Hass.Timers.AfterFunc(d, f)
	}
	t := time.AfterFunc(d, f)
	return t.Stop
}

func (m *MobileApp) registerPushChannel(webhookID string, ch *pushChannel) *pushChannel {
	m.pushMu.Lock()
	if m.pushChannels == nil {
		m.pushChannels = make(map[string]*pushChannel)
	}
	prev := m.pushChannels[webhookID]
	m.pushChannels[webhookID] = ch
	m.pushMu.Unlock()
	return prev
}

func (m *MobileApp) unregisterPushChannel(webhookID string, ch *pushChannel) {
	m.pushMu.Lock()
	if m.pushChannels != nil && m.pushChannels[webhookID] == ch {
		delete(m.pushChannels, webhookID)
	}
	m.pushMu.Unlock()
}

func (m *MobileApp) pushChannelForWebhook(webhookID string) *pushChannel {
	m.pushMu.Lock()
	ch := m.pushChannels[webhookID]
	m.pushMu.Unlock()
	return ch
}

func (m *MobileApp) registerWSCommands(ws *wsapi.API) {
	if ws == nil {
		return
	}
	ws.Register(&wsapi.Command{
		Type: wsCmdPushConfirm,
		Fields: []schema.Field{
			schema.F(schema.Required(confWebhook), schema.String),
			schema.F(schema.Required("confirm_id"), schema.String),
		},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			whID, _ := msg.Data.GetStr(confWebhook)
			webhookID := pyval.Str(whID)
			if !m.ensureWebhookAccess(c, msg.ID, webhookID) {
				return nil
			}
			ch := m.pushChannelForWebhook(webhookID)
			if ch == nil {
				c.SendError(msg.ID, wsapi.ErrNotFound, "Push notification channel not found")
				return nil
			}
			cid, _ := msg.Data.GetStr("confirm_id")
			if ch.confirm(pyval.Str(cid)) {
				c.SendResult(msg.ID, nil)
			} else {
				c.SendError(msg.ID, wsapi.ErrNotFound, "Push notification channel not found")
			}
			return nil
		},
	})
	ws.Register(&wsapi.Command{
		Type:  wsCmdPushChannel,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required(confWebhook), schema.String),
			schema.F(schema.Default("support_confirm", false), schema.Bool),
		},
		Handler: func(c *wsapi.Conn, msg *wsapi.Msg) error {
			whID, _ := msg.Data.GetStr(confWebhook)
			webhookID := pyval.Str(whID)
			if !m.ensureWebhookAccess(c, msg.ID, webhookID) {
				return nil
			}
			sc, _ := msg.Data.GetStr("support_confirm")
			supportConfirm, _ := sc.(bool)

			ch := newPushChannel(m, webhookID, supportConfirm, func(data *pyval.Dict) {
				c.SendEvent(msg.ID, data)
			})
			c.Subscribe(msg.ID, ch.teardown)
			c.SendResult(msg.ID, nil)
			if prev := m.registerPushChannel(webhookID, ch); prev != nil {
				prev.teardown()
			}
			return nil
		},
	})
}

func (m *MobileApp) ensureWebhookAccess(c *wsapi.Conn, id int64, webhookID string) bool {
	rt := m.runtimeForWebhook(webhookID)
	if rt == nil {
		c.SendError(id, wsapi.ErrNotFound, "Webhook ID not found")
		return false
	}
	if c.User == nil || strField(rt.entry.Data(), confUserID) != c.User.UserID() {
		c.SendError(id, wsapi.ErrUnauthorized, "User not linked to this webhook ID")
		return false
	}
	return true
}
