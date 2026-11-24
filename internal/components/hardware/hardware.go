// Package hardware is the hardware component (homeassistant/components/hardware):
// hardware/info and hardware/subscribe_system_status.
package hardware

import (
	"maps"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the hardware integration domain.
const Domain = "hardware"

// DefaultStatusInterval is the upstream 5-second interval between system status events.
const DefaultStatusInterval = 5 * time.Second

// BoardInfo describes hardware board identity (hardware.models.BoardInfo).
type BoardInfo struct {
	HassioBoardID *string
	Manufacturer  string
	Model         *string
	Revision      *string
}

func (b *BoardInfo) toDict() *pyval.Dict {
	if b == nil {
		return nil
	}
	return pyval.DictOf(
		"hassio_board_id", optStr(b.HassioBoardID),
		"manufacturer", b.Manufacturer,
		"model", optStr(b.Model),
		"revision", optStr(b.Revision),
	)
}

// USBInfo describes a USB dongle (hardware.models.USBInfo).
type USBInfo struct {
	VID          string
	PID          string
	SerialNumber *string
	Manufacturer *string
	Description  *string
}

func (u *USBInfo) toDict() *pyval.Dict {
	if u == nil {
		return nil
	}
	return pyval.DictOf(
		"vid", u.VID,
		"pid", u.PID,
		"serial_number", optStr(u.SerialNumber),
		"manufacturer", optStr(u.Manufacturer),
		"description", optStr(u.Description),
	)
}

// Info describes a hardware device or board (hardware.models.HardwareInfo).
type Info struct {
	Name          *string
	Board         *BoardInfo
	ConfigEntries []string
	Dongle        *USBInfo
	URL           *string
}

func (h Info) toDict() *pyval.Dict {
	var ce any
	if h.ConfigEntries != nil {
		items := make([]any, len(h.ConfigEntries))
		for i, id := range h.ConfigEntries {
			items[i] = id
		}
		ce = pyval.NewList(items...)
	}
	var board any
	if h.Board != nil {
		board = h.Board.toDict()
	}
	var dongle any
	if h.Dongle != nil {
		dongle = h.Dongle.toDict()
	}
	return pyval.DictOf(
		"name", optStr(h.Name),
		"board", board,
		"config_entries", ce,
		"dongle", dongle,
		"url", optStr(h.URL),
	)
}

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// SystemStatus is a hardware/subscribe_system_status event payload.
type SystemStatus struct {
	CPUPercent        int64
	MemoryUsedPercent float64
	MemoryUsedMB      float64
	MemoryFreeMB      float64
	Timestamp         time.Time
}

func (s SystemStatus) toDict() *pyval.Dict {
	return pyval.DictOf(
		"cpu_percent", s.CPUPercent,
		"memory_used_percent", s.MemoryUsedPercent,
		"memory_used_mb", s.MemoryUsedMB,
		"memory_free_mb", s.MemoryFreeMB,
		"timestamp", s.Timestamp.UTC().Format(time.RFC3339Nano),
	)
}

// Provider supplies hardware info entries for hardware/info.
type Provider func() []Info

// Options configure the hardware integration.
type Options struct {
	Hass           *core.Hass
	WS             *wsapi.API
	StatusInterval time.Duration
	// sampleOverride replaces Linux /proc sampling (tests).
	sampleOverride func(now time.Time, prev *cpuSample) (SystemStatus, *cpuSample, error)
}

type subscriber struct {
	conn  *wsapi.Conn
	msgID int64
}

// Hardware implements the hardware WebSocket commands and system status stream.
type Hardware struct {
	interval  time.Duration
	now       func() time.Time
	sampleFn  func(now time.Time, prev *cpuSample) (SystemStatus, *cpuSample, error)
	mu        sync.Mutex
	providers []Provider
	subs      map[subscriber]struct{}
	tickerCh  chan struct{}
	closed    bool
}

// Setup registers hardware/info and hardware/subscribe_system_status on ws.
func Setup(o Options) *Hardware {
	interval := o.StatusInterval
	if interval <= 0 {
		interval = DefaultStatusInterval
	}
	now := time.Now
	if o.Hass != nil {
		now = o.Hass.Now
	}
	sampleFn := sampleSystemStatus
	if o.sampleOverride != nil {
		sampleFn = o.sampleOverride
	}
	hw := &Hardware{
		interval: interval,
		now:      now,
		sampleFn: sampleFn,
		subs:     map[subscriber]struct{}{},
	}
	if o.Hass != nil {
		o.Hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) {
			hw.Stop()
		})
	}
	if o.WS != nil {
		hw.registerWS(o.WS)
	}
	return hw
}

// Register adds a hardware info provider for hardware/info.
func (h *Hardware) Register(p Provider) {
	if p == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.providers = append(h.providers, p)
}

// Info returns all registered hardware entries.
func (h *Hardware) Info() []Info {
	h.mu.Lock()
	providers := slices.Clone(h.providers)
	h.mu.Unlock()
	var out []Info
	for _, p := range providers {
		out = append(out, p()...)
	}
	return out
}

// Stop halts any active system status ticker.
func (h *Hardware) Stop() {
	h.mu.Lock()
	h.closed = true
	stopCh := h.tickerCh
	h.tickerCh = nil
	clear(h.subs)
	h.mu.Unlock()
	if stopCh != nil {
		close(stopCh)
	}
}

func (h *Hardware) registerWS(ws *wsapi.API) {
	ws.Register(&wsapi.Command{
		Type:  "hardware/info",
		Async: true,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			entries := h.Info()
			items := make([]any, 0, len(entries))
			for _, e := range entries {
				items = append(items, e.toDict())
			}
			c.SendResult(m.ID, pyval.DictOf("hardware", pyval.NewList(items...)))
			return nil
		},
	})
	ws.Register(&wsapi.Command{
		Type: "hardware/subscribe_system_status",
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			sub := subscriber{conn: c, msgID: m.ID}
			var once sync.Once
			cancel := func() {
				once.Do(func() {
					h.removeSubscriber(sub)
				})
			}
			c.Subscribe(m.ID, cancel)
			h.addSubscriber(sub)
			c.SendResult(m.ID, nil)
			return nil
		},
	})
}

func (h *Hardware) addSubscriber(sub subscriber) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	h.subs[sub] = struct{}{}
	if len(h.subs) == 1 && h.tickerCh == nil {
		stopCh := make(chan struct{})
		h.tickerCh = stopCh
		go h.runStatusLoop(stopCh)
	}
}

func (h *Hardware) removeSubscriber(sub subscriber) {
	h.mu.Lock()
	delete(h.subs, sub)
	var stopCh chan struct{}
	if len(h.subs) == 0 && h.tickerCh != nil {
		stopCh = h.tickerCh
		h.tickerCh = nil
	}
	h.mu.Unlock()
	if stopCh != nil {
		close(stopCh)
	}
}

func (h *Hardware) runStatusLoop(stopCh chan struct{}) {
	_, prev, _ := h.sampleFn(h.now(), nil)
	t := time.NewTicker(h.interval)
	defer t.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-t.C:
			var status SystemStatus
			var err error
			status, prev, err = h.sampleFn(h.now(), prev)
			if err != nil {
				continue
			}
			h.mu.Lock()
			subs := slices.Collect(maps.Keys(h.subs))
			h.mu.Unlock()
			if len(subs) == 0 {
				continue
			}
			msg := status.toDict()
			for _, sub := range subs {
				sub.conn.SendEvent(sub.msgID, msg)
			}
		}
	}
}

type cpuSample struct {
	total uint64
	idle  uint64
}

func round1(v float64) float64 {
	return math.Round(v*10) / 10
}
