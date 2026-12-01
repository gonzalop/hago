package configentries

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/coordinator"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// orderedIndex maps keys to lists, keeping the order keys were first
// added in (a dict of lists whose empty lists are deleted).
type orderedIndex[K comparable, V comparable] struct {
	keys []K
	m    map[K][]V
}

func newOrderedIndex[K comparable, V comparable]() *orderedIndex[K, V] {
	return &orderedIndex[K, V]{m: map[K][]V{}}
}

func (x *orderedIndex[K, V]) add(k K, v V) {
	if _, ok := x.m[k]; !ok {
		x.keys = append(x.keys, k)
	}
	x.m[k] = append(x.m[k], v)
}

func (x *orderedIndex[K, V]) remove(k K, v V) {
	l := slices.DeleteFunc(slices.Clone(x.m[k]), func(o V) bool { return o == v })
	if len(l) > 0 {
		x.m[k] = l
		return
	}
	delete(x.m, k)
	x.keys = slices.DeleteFunc(x.keys, func(o K) bool { return o == k })
}

func (x *orderedIndex[K, V]) get(k K) []V { return x.m[k] }

func (x *orderedIndex[K, V]) empty() bool { return len(x.keys) == 0 }

// disabledHandler is EntityRegistryDisabledHandler: entries whose entities
// were enabled again reload, RELOAD_AFTER_UPDATE_DELAY after the last such
// change.
type disabledHandler struct {
	m       *Manager
	mu      sync.Mutex
	changed []string
	cancel  func()
}

func (m *Manager) setupDisabledHandler() {
	h := &disabledHandler{m: m}
	_, _ = m.hass.Bus.Listen(registry.EventEntityRegistryUpdated, h.handle, func(d *pyval.Dict) bool {
		if a, _ := d.GetStr("action"); a != "update" {
			return false
		}
		cv, _ := d.GetStr("changes")
		changes, _ := cv.(*pyval.Dict)
		if changes == nil {
			return false
		}
		old, ok := changes.GetStr("disabled_by")
		return ok && old != registry.EntityDisabledConfigEntry
	})
}

func (h *disabledHandler) handle(ev *core.Event) {
	r := h.m.env.Registries
	if r == nil {
		return
	}
	id, _ := ev.Data.GetStr("entity_id")
	s, _ := id.(string)
	ent := r.Entities.Get(s)
	if ent == nil || ent.ConfigEntryID == nil || ent.DisabledBy != nil {
		return
	}
	e := h.m.Entry(*ent.ConfigEntryID)
	if e == nil {
		return
	}
	h.m.mu.Lock()
	supportsUnload := e.supportsUnload != nil && *e.supportsUnload
	h.m.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if !slices.Contains(h.changed, e.EntryID) && supportsUnload {
		h.changed = append(h.changed, e.EntryID)
	}
	if len(h.changed) == 0 {
		return
	}
	if h.cancel != nil {
		h.cancel()
	}
	h.cancel = h.m.hass.CallLater(ReloadAfterUpdateDelay, func(time.Time) { h.reload() })
}

func (h *disabledHandler) reload() {
	h.mu.Lock()
	h.cancel = nil
	var ids []string
	for _, id := range h.changed {
		if h.m.Entry(id) != nil {
			ids = append(ids, id)
		}
	}
	h.changed = nil
	h.mu.Unlock()
	if len(ids) == 0 {
		return
	}
	h.m.ownLog().Info("Reloading configuration entries because disabled_by changed in entity registry: " + strings.Join(ids, ", "))
	for _, id := range ids {
		_ = h.m.ScheduleReload(id)
	}
}

// cleanupDelay is device_registry.CLEANUP_DELAY.
const cleanupDelay = 10 * time.Second

// setupDeviceCleanup is device_registry.async_setup_cleanup: devices
// without a config entry or entities are removed, after start and after
// entity registry changes (debounced).
func (m *Manager) setupDeviceCleanup() {
	r := m.env.Registries
	if r == nil {
		return
	}
	deb := coordinator.NewDebouncer(m.hass, m.log, cleanupDelay, false, func(context.Context) error {
		m.cleanupDevices()
		return nil
	})
	listen := func() {
		_, _ = m.hass.Bus.Listen(registry.EventEntityRegistryUpdated, func(*core.Event) { deb.ScheduleCall() }, func(d *pyval.Dict) bool {
			switch a, _ := d.GetStr("action"); a {
			case "create":
				return false
			case "update":
				cv, _ := d.GetStr("changes")
				changes, _ := cv.(*pyval.Dict)
				if changes == nil {
					return false
				}
				_, ok := changes.GetStr("device_id")
				return ok
			}
			return true
		})
	}
	if m.hass.State() == core.StateRunning {
		listen()
	} else {
		m.hass.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
			listen()
			_ = deb.Call(context.Background())
		})
	}
	m.hass.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { deb.Cancel() })
}

// cleanupDevices is device_registry.async_cleanup.
func (m *Manager) cleanupDevices() {
	r := m.env.Registries
	ids := map[string]bool{}
	for _, id := range m.EntryIDs() {
		ids[id] = true
	}
	referenced := map[string]bool{}
	for _, e := range r.Entities.List() {
		if e.DeviceID != nil {
			referenced[*e.DeviceID] = true
		}
	}
	for _, d := range r.Devices.List() {
		if !referenced[d.ID] && !ids[d.ConfigEntryID] {
			_ = r.Devices.RemoveDevice(d.ID)
		}
	}
	// shortcut: removing the config entry of a device deletes it; the
	// pending moves of composite devices are not modelled.
	for _, d := range r.Devices.List() {
		if !ids[d.ConfigEntryID] {
			_ = r.Devices.RemoveDevice(d.ID)
		}
	}
	for _, c := range r.Devices.ListChildren() {
		switch {
		case r.Devices.Get(c.ParentDeviceID) == nil:
			m.log.Error(fmt.Sprintf("Removing child device %s: its parent device %s is not in the device registry", c.ID, c.ParentDeviceID),
				"logger", "homeassistant.helpers.device_registry")
			_ = r.Devices.RemoveDevice(c.ID)
		case !ids[c.ConfigEntryID]:
			m.log.Error(fmt.Sprintf("Removing child device %s: its config entry %s no longer exists", c.ID, c.ConfigEntryID),
				"logger", "homeassistant.helpers.device_registry")
			_ = r.Devices.RemoveDevice(c.ID)
		}
	}
	r.Devices.PurgeExpiredOrphaned()
}
