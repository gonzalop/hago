package wyzeapi

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"sync"

	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wyze"
)

func (h *hub) setupButtons(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	irrs := append([]wyze.Irrigation(nil), h.irrigations...)
	h.mu.Unlock()

	var ents []entity.Entity
	for _, irr := range irrs {
		for _, zone := range irr.Zones {
			if zone.Enabled {
				ents = append(ents, newWyzeIrrigationZoneButton(h, irr, zone))
			}
		}
		ents = append(ents, newWyzeIrrigationStopAllButton(h, irr))
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

func (h *hub) setupNumbers(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	irrs := append([]wyze.Irrigation(nil), h.irrigations...)
	h.mu.Unlock()

	var ents []entity.Entity
	for _, irr := range irrs {
		for _, zone := range irr.Zones {
			if zone.Enabled {
				n := newWyzeIrrigationDurationNumber(h, irr, zone)
				h.mu.Lock()
				h.irrNumbers[irrigationNumberKey(irr.MAC, zone.ZoneNumber)] = n
				h.mu.Unlock()
				ents = append(ents, n)
			}
		}
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

func irrigationNumberKey(mac string, zoneNum int) string {
	return fmt.Sprintf("%s-%d", mac, zoneNum)
}

func irrigationDeviceInfo(irr wyze.Irrigation) *registry.DeviceInfo {
	info := standardDeviceInfo(irr.MAC, irr.Nickname, irr.ProductModel, true)
	if irr.SN != "" {
		sn := irr.SN
		info.SerialNumber = registry.Set(&sn)
	}
	return info
}

// --- Irrigation Zone Start Button ---

type wyzeIrrigationZoneButton struct {
	button.Entity
	hub  *hub
	dev  wyze.Irrigation
	zone wyze.Zone
}

func newWyzeIrrigationZoneButton(h *hub, irr wyze.Irrigation, zone wyze.Zone) *wyzeIrrigationZoneButton {
	b := &wyzeIrrigationZoneButton{hub: h, dev: irr, zone: zone}
	uid := fmt.Sprintf("Start %s-zone-%d", irr.MAC, zone.ZoneNumber)
	name := zone.Name
	cls := button.DeviceClassRestart
	icon := "mdi:sprinkler"
	b.Attr.UniqueID = &uid
	b.Attr.HasEntityName = entity.Set(true)
	b.Attr.Name = entity.Set(&name)
	b.Attr.DeviceClass = entity.Set(&cls)
	b.Attr.Icon = entity.Set(&icon)
	b.Attr.DeviceInfo = irrigationDeviceInfo(irr)
	b.Attr.ExtraStateAttributes = entity.Set(pyval.DictOf(
		"zone_number", int64(zone.ZoneNumber),
		"zone_id", zone.ZoneID,
		"enabled", zone.Enabled,
		"quickrun_duration", int64(zone.QuickrunDuration),
	))
	return b
}

func (b *wyzeIrrigationZoneButton) Press(ctx context.Context) error {
	b.hub.mu.Lock()
	numEnt := b.hub.irrNumbers[irrigationNumberKey(b.dev.MAC, b.zone.ZoneNumber)]
	b.hub.mu.Unlock()

	durationSec := b.zone.QuickrunDuration
	if numEnt != nil {
		if mins := numEnt.currentMinutes(); mins > 0 {
			durationSec = int(math.Round(mins * 60.0))
		}
	}
	if durationSec <= 0 {
		return fmt.Errorf("wyzeapi: invalid quickrun duration for zone %s", b.zone.Name)
	}
	_, err := b.hub.client.StartIrrigationZone(ctx, b.dev, b.zone.ZoneNumber, durationSec)
	return err
}

// --- Irrigation Stop All Button ---

type wyzeIrrigationStopAllButton struct {
	button.Entity
	hub *hub
	dev wyze.Irrigation
}

func newWyzeIrrigationStopAllButton(h *hub, irr wyze.Irrigation) *wyzeIrrigationStopAllButton {
	b := &wyzeIrrigationStopAllButton{hub: h, dev: irr}
	uid := "Stop All " + irr.MAC
	name := "Stop All Zones"
	cls := button.DeviceClassRestart
	icon := "mdi:octagon"
	b.Attr.UniqueID = &uid
	b.Attr.Name = entity.Set(&name)
	b.Attr.DeviceClass = entity.Set(&cls)
	b.Attr.Icon = entity.Set(&icon)
	b.Attr.DeviceInfo = irrigationDeviceInfo(irr)
	return b
}

func (b *wyzeIrrigationStopAllButton) Press(ctx context.Context) error {
	_, err := b.hub.client.StopIrrigationSchedule(ctx, b.dev)
	return err
}

// --- Irrigation Zone Quickrun Duration Number ---

type wyzeIrrigationDurationNumber struct {
	number.Entity
	entity.Restore
	hub  *hub
	dev  wyze.Irrigation
	zone wyze.Zone
	mu   sync.Mutex
	mins float64
}

func newWyzeIrrigationDurationNumber(h *hub, irr wyze.Irrigation, zone wyze.Zone) *wyzeIrrigationDurationNumber {
	mins := float64(zone.QuickrunDuration) / 60.0
	if mins < 1.0 {
		mins = 10.0
	}
	n := &wyzeIrrigationDurationNumber{hub: h, dev: irr, zone: zone, mins: mins}
	uid := fmt.Sprintf("%s-zone-%d-quickrun-duration", irr.MAC, zone.ZoneNumber)
	name := zone.Name
	unit := "min"
	icon := "mdi:timer"
	step := 1.0
	n.Attr.UniqueID = &uid
	n.Attr.HasEntityName = entity.Set(true)
	n.Attr.Name = entity.Set(&name)
	n.Attr.Icon = entity.Set(&icon)
	n.Attr.ShouldPoll = entity.Set(false)
	n.Attr.Available = entity.Set(true)
	n.Attr.DeviceInfo = irrigationDeviceInfo(irr)
	n.AttrNativeMinValue = entity.Set(1.0)
	n.AttrNativeMaxValue = entity.Set(180.0)
	n.AttrNativeStep = entity.Set(&step)
	n.AttrMode = entity.Set(number.ModeBox)
	n.AttrNativeUnitOfMeasurement = entity.Set(&unit)
	v := mins
	n.AttrNativeValue = &v
	return n
}

func (n *wyzeIrrigationDurationNumber) currentMinutes() float64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.mins
}

func (n *wyzeIrrigationDurationNumber) AddedToHass(_ context.Context) error {
	if st := n.LastState(); st != nil && st.State != "" && st.State != entity.StateUnknown && st.State != entity.StateUnavailable {
		if f, err := strconv.ParseFloat(st.State, 64); err == nil && f >= 1.0 && f <= 180.0 {
			n.mu.Lock()
			n.mins = f
			n.mu.Unlock()
			n.Mutate(func() {
				v := f
				n.AttrNativeValue = &v
			})
		}
	}
	return nil
}

func (n *wyzeIrrigationDurationNumber) SetNativeValue(_ context.Context, value float64) error {
	n.mu.Lock()
	n.mins = value
	n.mu.Unlock()
	n.Mutate(func() {
		v := value
		n.AttrNativeValue = &v
	})
	writeStateIfAdded(n)
	return nil
}
