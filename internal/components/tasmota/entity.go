package tasmota

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/registry"
)

type pollKey struct {
	topic   string
	payload string
}

// pollDeduper deduplicates concurrent status polls from multiple entities of
// the same Tasmota device when LWT Online arrives.
type pollDeduper struct {
	mu   sync.Mutex
	last map[pollKey]time.Time
}

func newPollDeduper() *pollDeduper {
	return &pollDeduper{last: map[pollKey]time.Time{}}
}

func (p *pollDeduper) shouldPoll(topic, payload string) bool {
	if p == nil {
		return true
	}
	now := time.Now()
	key := pollKey{topic: topic, payload: payload}
	p.mu.Lock()
	defer p.mu.Unlock()
	if t, ok := p.last[key]; ok && now.Sub(t) < 100*time.Millisecond {
		return false
	}
	p.last[key] = now
	return true
}

func (p *pollDeduper) resetTopicPrefix(prefix string) {
	if p == nil || prefix == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for k := range p.last {
		if strings.HasPrefix(k.topic, prefix) {
			delete(p.last, k)
		}
	}
}

// tasmotaBase holds shared MQTT, device, and availability state for all
// Tasmota entities.
type tasmotaBase struct {
	mqtt     *mqtt.MQTT
	mac      string
	uniqueID string
	name     string

	mu          sync.Mutex
	stopped     bool
	cfg         *tasmotaConfig
	lwtOnline   bool
	mqttOnline  bool
	unsubs      []func()
	connUnsub   func()
	writeState  func()
	resubscribe func()
	pollCmd     string
	pollPayload string
	poller      *pollDeduper
}

func newTasmotaBase(m *mqtt.MQTT, cfg *tasmotaConfig, uniqueID, name string) tasmotaBase {
	return tasmotaBase{
		mqtt:       m,
		mac:        cfg.MAC,
		uniqueID:   uniqueID,
		name:       name,
		cfg:        cfg,
		mqttOnline: m != nil && m.Connected(),
	}
}

func (b *tasmotaBase) setPoll(cmd, payload string, poller *pollDeduper) {
	b.mu.Lock()
	b.pollCmd = cmd
	b.pollPayload = payload
	b.poller = poller
	b.mu.Unlock()
}

func (b *tasmotaBase) pollStatus() {
	b.mu.Lock()
	cfg := b.cfg
	cmd := b.pollCmd
	payload := b.pollPayload
	poller := b.poller
	b.mu.Unlock()
	if b.mqtt == nil || cfg == nil || cmd == "" {
		return
	}
	topic := cfg.topicCommand(cmd)
	if !poller.shouldPoll(topic, payload) {
		return
	}
	_ = b.mqtt.Publish(context.Background(), topic, []byte(payload), 0, false, nil)
}

func (b *tasmotaBase) deviceInfo() *registry.DeviceInfo {
	return &registry.DeviceInfo{
		Connections: [][2]string{{"mac", normalizeMAC(b.mac)}},
	}
}

func (b *tasmotaBase) available() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.mqttOnline {
		return false
	}
	if b.cfg != nil && b.cfg.DeepSleep > 0 {
		return true
	}
	return b.lwtOnline
}

func (b *tasmotaBase) config() *tasmotaConfig {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cfg
}

func (b *tasmotaBase) updateConfig(cfg *tasmotaConfig, name string) {
	b.mu.Lock()
	b.cfg = cfg
	if name != "" {
		b.name = name
	}
	resub := b.resubscribe
	ws := b.writeState
	b.mu.Unlock()
	if resub != nil {
		resub()
	}
	if ws != nil {
		ws()
	}
}

func (b *tasmotaBase) currentName() entity.Opt[*string] {
	b.mu.Lock()
	n := b.name
	b.mu.Unlock()
	if n == "" {
		return entity.Opt[*string]{}
	}
	return entity.Set(&n)
}

func (b *tasmotaBase) startAvailability(writeState func(), extraSubs func(cfg *tasmotaConfig) []func()) {
	b.mu.Lock()
	b.stopped = false
	b.writeState = writeState
	b.mqttOnline = b.mqtt != nil && b.mqtt.Connected()
	b.resubscribe = func() {
		b.replaceSubs(extraSubs)
	}
	if b.connUnsub == nil && b.mqtt != nil {
		b.connUnsub = b.mqtt.OnConnectionChange(func(connected bool) {
			b.mu.Lock()
			changed := b.mqttOnline != connected
			b.mqttOnline = connected
			ws := b.writeState
			cfg := b.cfg
			poller := b.poller
			b.mu.Unlock()
			if !connected && cfg != nil {
				poller.resetTopicPrefix(cfg.topicBase(0))
			}
			if changed && ws != nil {
				ws()
			}
		})
	}
	cfg := b.cfg
	b.mu.Unlock()
	b.replaceSubs(extraSubs)
	if cfg != nil && cfg.DeepSleep > 0 {
		b.pollStatus()
	}
}

func (b *tasmotaBase) replaceSubs(extraSubs func(cfg *tasmotaConfig) []func()) {
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}
	old := b.unsubs
	b.unsubs = nil
	cfg := b.cfg
	b.mu.Unlock()

	for _, fn := range old {
		if fn != nil {
			fn()
		}
	}
	if b.mqtt == nil || cfg == nil {
		return
	}

	var next []func()
	if cfg.DeepSleep == 0 {
		if unsub, err := b.mqtt.Subscribe(cfg.topicTeleWill(), 0, b.handleLWT); err == nil {
			next = append(next, unsub)
		}
	}
	if extraSubs != nil {
		next = append(next, extraSubs(cfg)...)
	}

	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		for _, fn := range next {
			if fn != nil {
				fn()
			}
		}
		return
	}
	prev := b.unsubs
	b.unsubs = next
	b.mu.Unlock()
	for _, fn := range prev {
		if fn != nil {
			fn()
		}
	}
}

func (b *tasmotaBase) handleLWT(msg mqtt.Message) {
	payload := strings.TrimSpace(string(msg.Payload))
	b.mu.Lock()
	cfg := b.cfg
	online := b.lwtOnline
	gotOnline := false
	gotOffline := false
	if cfg != nil {
		switch payload {
		case cfg.stateOnline():
			online = true
			gotOnline = true
		case cfg.stateOffline():
			online = false
			gotOffline = true
		}
	}
	changed := online != b.lwtOnline
	b.lwtOnline = online
	ws := b.writeState
	poller := b.poller
	b.mu.Unlock()
	if gotOffline && cfg != nil {
		poller.resetTopicPrefix(cfg.topicBase(0))
	}
	if gotOnline {
		b.pollStatus()
	}
	if changed && ws != nil {
		ws()
	}
}

func (b *tasmotaBase) stopAll() {
	b.mu.Lock()
	b.stopped = true
	old := b.unsubs
	b.unsubs = nil
	cu := b.connUnsub
	b.connUnsub = nil
	b.mu.Unlock()

	if cu != nil {
		cu()
	}
	for _, fn := range old {
		if fn != nil {
			fn()
		}
	}
}

func (b *tasmotaBase) publish(ctx context.Context, cmd, payload string) error {
	cfg := b.config()
	if b.mqtt == nil || cfg == nil {
		return nil
	}
	return b.mqtt.Publish(ctx, cfg.topicCommand(cmd), []byte(payload), 0, false, nil)
}

// writeEntityState safely writes an entity's state if it is currently registered.
func writeEntityState(e entity.Entity) {
	base := e.EntityBase()
	if base.EntityID() != "" && base.Hass() != nil {
		entity.WriteState(e)
	}
}
