package switchasx

import (
	"context"
	"sync"

	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/siren"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// common holds the shared tracking and registry state for all switch_as_x entities.
type common struct {
	mu sync.Mutex

	hass           *core.Hass
	regs           *registry.Registries
	switchEntityID string
	invert         bool
	isNew          bool

	available bool
	stopped   bool
	unsub     func()
}

func initCommon(
	hass *core.Hass,
	regs *registry.Registries,
	base *entity.Base,
	configEntryTitle, targetDomain, switchEntityID, uniqueID string,
	invert bool,
) common {
	name := configEntryTitle
	var reg *registry.EntityRegistry
	if regs != nil {
		reg = regs.Entities
	}
	var wrapped *registry.EntityEntry
	if reg != nil {
		wrapped = reg.Get(switchEntityID)
	}
	if wrapped != nil {
		if wrapped.OriginalName != nil {
			name = *wrapped.OriginalName
		}
		if wrapped.EntityCategory != nil {
			ec := *wrapped.EntityCategory
			base.Attr.EntityCategory = entity.Set(&ec)
		}
		base.Attr.HasEntityName = entity.Set(wrapped.HasEntityName)
		if wrapped.DeviceID != nil && regs != nil && regs.Devices != nil {
			if dev := regs.Devices.Get(*wrapped.DeviceID); dev != nil {
				base.SetDeviceEntry(dev)
			}
		}
	}
	base.Attr.ShouldPoll = entity.Set(false)
	if name != "" {
		n := name
		base.Attr.Name = entity.Set(&n)
	}
	uid := uniqueID
	base.Attr.UniqueID = &uid

	isNew := reg == nil || reg.GetEntityID(targetDomain, Domain, uniqueID) == ""
	return common{
		hass:           hass,
		regs:           regs,
		switchEntityID: switchEntityID,
		invert:         invert,
		isNew:          isNew,
	}
}

func (c *common) isAvailable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.available
}

// startTracking subscribes to the wrapped switch entity and syncs registry options.
// shortcut: assistant exposed_entities settings copy on new entity is not implemented.
func (c *common) startTracking(self entity.Entity, onState func(st *core.State)) error {
	h := c.hass
	if h == nil {
		return nil
	}

	syncOne := func() {
		st := h.States.Get(c.switchEntityID)
		c.mu.Lock()
		if c.stopped {
			c.mu.Unlock()
			return
		}
		if st == nil || st.State == "unavailable" {
			c.available = false
		} else {
			c.available = true
		}
		c.mu.Unlock()
		onState(st)
	}

	unsub, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if ev.Data == nil {
			return
		}
		eid, _ := ev.Data.Value("entity_id").(string)
		if eid != c.switchEntityID {
			return
		}
		c.mu.Lock()
		if c.stopped {
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		syncOne()
		entity.WriteState(self)
	}, nil)

	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		if unsub != nil {
			unsub()
		}
		return nil
	}
	c.unsub = unsub
	c.mu.Unlock()

	syncOne()
	entity.WriteState(self)

	if c.regs != nil && c.regs.Entities != nil {
		reg := c.regs.Entities
		eid := self.EntityBase().EntityID()
		if reg.Get(eid) != nil {
			_, _ = reg.UpdateEntityOptions(eid, Domain, pyval.DictOf(
				"entity_id", c.switchEntityID,
				"invert", c.invert,
			))
		}
		if c.isNew {
			if wrapped := reg.Get(c.switchEntityID); wrapped != nil && wrapped.Name != nil {
				n := *wrapped.Name
				_, _ = reg.UpdateEntity(eid, registry.EntityUpdate{
					Name: registry.Set[*string](&n),
				})
			}
		}
	}
	return nil
}

func (c *common) stopTracking() error {
	c.mu.Lock()
	c.stopped = true
	unsub := c.unsub
	c.unsub = nil
	c.mu.Unlock()
	if unsub != nil {
		unsub()
	}
	return nil
}

func (c *common) callSwitch(ctx context.Context, turnOn bool) error {
	service := "turn_off"
	if turnOn {
		service = "turn_on"
	}
	_, err := c.hass.Services.Call(
		ctx,
		switchcomp.Domain,
		service,
		pyval.DictOf("entity_id", c.switchEntityID),
		core.CallOptions{Blocking: true},
	)
	return err
}

// --- Cover ---

type coverSwitch struct {
	cover.Entity
	c        common
	isClosed *bool
}

func newCoverSwitch(hass *core.Hass, regs *registry.Registries, title, switchEntityID, uniqueID string, invert bool) *coverSwitch {
	e := &coverSwitch{}
	e.c = initCommon(hass, regs, &e.Base, title, cover.Domain, switchEntityID, uniqueID, invert)
	e.Attr.SupportedFeatures = new(cover.FeatureOpen | cover.FeatureClose)
	return e
}

func (e *coverSwitch) Available() bool { return e.c.isAvailable() }

func (e *coverSwitch) IsClosed() *bool {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	if e.isClosed == nil {
		return nil
	}
	v := *e.isClosed
	return &v
}

func (e *coverSwitch) AddedToHass(_ context.Context) error {
	return e.c.startTracking(e, func(st *core.State) {
		e.c.mu.Lock()
		defer e.c.mu.Unlock()
		if !e.c.available || st == nil {
			return
		}
		var closed bool
		if e.c.invert {
			closed = st.State == "on"
		} else {
			closed = st.State != "on"
		}
		e.isClosed = &closed
	})
}

func (e *coverSwitch) WillRemoveFromHass(_ context.Context) error { return e.c.stopTracking() }

func (e *coverSwitch) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, !e.c.invert)
}

func (e *coverSwitch) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, e.c.invert)
}

// --- Fan ---

type fanSwitch struct {
	fan.Entity
	c    common
	isOn *bool
}

func newFanSwitch(hass *core.Hass, regs *registry.Registries, title, switchEntityID, uniqueID string) *fanSwitch {
	e := &fanSwitch{}
	e.c = initCommon(hass, regs, &e.Base, title, fan.Domain, switchEntityID, uniqueID, false)
	e.Attr.SupportedFeatures = new(fan.FeatureTurnOff | fan.FeatureTurnOn)
	return e
}

func (e *fanSwitch) Available() bool { return e.c.isAvailable() }

func (e *fanSwitch) IsOn() *bool {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	if e.isOn == nil {
		return nil
	}
	v := *e.isOn
	return &v
}

func (e *fanSwitch) AddedToHass(_ context.Context) error {
	return e.c.startTracking(e, func(st *core.State) {
		e.c.mu.Lock()
		defer e.c.mu.Unlock()
		if !e.c.available || st == nil {
			return
		}
		on := st.State == "on"
		e.isOn = &on
	})
}

func (e *fanSwitch) WillRemoveFromHass(_ context.Context) error { return e.c.stopTracking() }

func (e *fanSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, true)
}

func (e *fanSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, false)
}

// --- Light ---

type lightSwitch struct {
	light.Entity
	c    common
	isOn *bool
}

func newLightSwitch(hass *core.Hass, regs *registry.Registries, title, switchEntityID, uniqueID string) *lightSwitch {
	e := &lightSwitch{}
	e.c = initCommon(hass, regs, &e.Base, title, light.Domain, switchEntityID, uniqueID, false)
	cm := light.ColorModeOnOff
	e.AttrColorMode = &cm
	e.AttrSupportedColorModes = []string{light.ColorModeOnOff}
	return e
}

func (e *lightSwitch) Available() bool { return e.c.isAvailable() }

func (e *lightSwitch) IsOn() *bool {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	if e.isOn == nil {
		return nil
	}
	v := *e.isOn
	return &v
}

func (e *lightSwitch) AddedToHass(_ context.Context) error {
	return e.c.startTracking(e, func(st *core.State) {
		e.c.mu.Lock()
		defer e.c.mu.Unlock()
		if !e.c.available || st == nil {
			return
		}
		on := st.State == "on"
		e.isOn = &on
	})
}

func (e *lightSwitch) WillRemoveFromHass(_ context.Context) error { return e.c.stopTracking() }

func (e *lightSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, true)
}

func (e *lightSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, false)
}

// --- Lock ---

type lockSwitch struct {
	lock.Entity
	c        common
	isLocked *bool
}

func newLockSwitch(hass *core.Hass, regs *registry.Registries, title, switchEntityID, uniqueID string, invert bool) *lockSwitch {
	e := &lockSwitch{}
	e.c = initCommon(hass, regs, &e.Base, title, lock.Domain, switchEntityID, uniqueID, invert)
	return e
}

func (e *lockSwitch) Available() bool { return e.c.isAvailable() }

func (e *lockSwitch) IsLocked() *bool {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	if e.isLocked == nil {
		return nil
	}
	v := *e.isLocked
	return &v
}

func (e *lockSwitch) AddedToHass(_ context.Context) error {
	return e.c.startTracking(e, func(st *core.State) {
		e.c.mu.Lock()
		defer e.c.mu.Unlock()
		if !e.c.available || st == nil {
			return
		}
		var locked bool
		if e.c.invert {
			locked = st.State == "on"
		} else {
			locked = st.State != "on"
		}
		e.isLocked = &locked
	})
}

func (e *lockSwitch) WillRemoveFromHass(_ context.Context) error { return e.c.stopTracking() }

func (e *lockSwitch) Lock(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, e.c.invert)
}

func (e *lockSwitch) Unlock(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, !e.c.invert)
}

// --- Siren ---

type sirenSwitch struct {
	siren.Entity
	c    common
	isOn *bool
}

func newSirenSwitch(hass *core.Hass, regs *registry.Registries, title, switchEntityID, uniqueID string) *sirenSwitch {
	e := &sirenSwitch{}
	e.c = initCommon(hass, regs, &e.Base, title, siren.Domain, switchEntityID, uniqueID, false)
	e.Attr.SupportedFeatures = new(siren.FeatureTurnOn | siren.FeatureTurnOff)
	return e
}

func (e *sirenSwitch) Available() bool { return e.c.isAvailable() }

func (e *sirenSwitch) IsOn() *bool {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	if e.isOn == nil {
		return nil
	}
	v := *e.isOn
	return &v
}

func (e *sirenSwitch) AddedToHass(_ context.Context) error {
	return e.c.startTracking(e, func(st *core.State) {
		e.c.mu.Lock()
		defer e.c.mu.Unlock()
		if !e.c.available || st == nil {
			return
		}
		on := st.State == "on"
		e.isOn = &on
	})
}

func (e *sirenSwitch) WillRemoveFromHass(_ context.Context) error { return e.c.stopTracking() }

func (e *sirenSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, true)
}

func (e *sirenSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	return e.c.callSwitch(ctx, false)
}

// --- Valve ---

type valveSwitch struct {
	valve.Entity
	c        common
	isClosed *bool
}

func newValveSwitch(hass *core.Hass, regs *registry.Registries, title, switchEntityID, uniqueID string, invert bool) *valveSwitch {
	e := &valveSwitch{}
	e.c = initCommon(hass, regs, &e.Base, title, valve.Domain, switchEntityID, uniqueID, invert)
	e.Attr.SupportedFeatures = new(valve.FeatureOpen | valve.FeatureClose)
	rp := false
	e.AttrReportsPosition = &rp
	return e
}

func (e *valveSwitch) Available() bool { return e.c.isAvailable() }

func (e *valveSwitch) IsClosed() *bool {
	e.c.mu.Lock()
	defer e.c.mu.Unlock()
	if e.isClosed == nil {
		return nil
	}
	v := *e.isClosed
	return &v
}

func (e *valveSwitch) AddedToHass(_ context.Context) error {
	return e.c.startTracking(e, func(st *core.State) {
		e.c.mu.Lock()
		defer e.c.mu.Unlock()
		if !e.c.available || st == nil {
			return
		}
		var closed bool
		if e.c.invert {
			closed = st.State == "on"
		} else {
			closed = st.State != "on"
		}
		e.isClosed = &closed
	})
}

func (e *valveSwitch) WillRemoveFromHass(_ context.Context) error { return e.c.stopTracking() }

func (e *valveSwitch) OpenValve(ctx context.Context) error {
	return e.c.callSwitch(ctx, !e.c.invert)
}

func (e *valveSwitch) CloseValve(ctx context.Context) error {
	return e.c.callSwitch(ctx, e.c.invert)
}
