package wyzeapi

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wyze"
)

var (
	orderedAirPurifierSpeeds = []string{
		string(wyze.AirPurifierMin),
		string(wyze.AirPurifierMid),
		string(wyze.AirPurifierMax),
		string(wyze.AirPurifierTurbo),
	}
	airPurifierPresets = []string{
		string(wyze.AirPurifierAuto),
		string(wyze.AirPurifierSleep),
	}
)

func (h *hub) setupLocks(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	locks := append([]wyze.Lock(nil), h.locks...)
	h.mu.Unlock()

	var ents []entity.Entity
	for _, lk := range locks {
		if lk.ProductModel == "YD_BT1" {
			// shortcut: Wyze Lock Bolt (YD_BT1) requires local BLE GATT, not implemented.
			continue
		}
		e := newWyzeLock(h, lk)
		h.addLockListener(lk.MAC, e.applyLock)
		ents = append(ents, e)
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

func (h *hub) setupFans(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	aps := append([]wyze.AirPurifier(nil), h.airPurifiers...)
	h.mu.Unlock()

	var ents []entity.Entity
	for _, ap := range aps {
		e := newWyzeAirPurifierFan(h, ap)
		h.addAirPurifierListener(ap.MAC, e.applyAirPurifier)
		ents = append(ents, e)
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

// --- Wyze Lock ---

type wyzeLock struct {
	lock.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.Lock
}

func newWyzeLock(h *hub, lk wyze.Lock) *wyzeLock {
	e := &wyzeLock{hub: h, dev: lk}
	uid := lk.MAC
	name := lk.Nickname
	e.Attr.UniqueID = &uid
	e.Attr.Name = entity.Set(&name)
	e.Attr.ShouldPoll = entity.Set(false)
	e.Attr.Available = entity.Set(lk.Available)
	e.Attr.DeviceInfo = standardDeviceInfo(lk.MAC, lk.Nickname, lk.ProductModel, true)
	locked := !lk.Unlocked
	e.AttrIsLocked = &locked
	return e
}

func (e *wyzeLock) applyLock(lk wyze.Lock) {
	e.mu.Lock()
	e.dev = lk
	e.mu.Unlock()
	e.Mutate(func() {
		e.Attr.Available = entity.Set(lk.Available)
		locked := !lk.Unlocked
		e.AttrIsLocked = &locked
		extras := pyval.DictOf(
			"attribution", Attribution,
			"door_open", lk.DoorOpen,
		)
		if p, ok := lk.Raw["power"]; ok && p != nil {
			_ = extras.Set("lock_battery", fmt.Sprint(p))
		}
		if kp, ok := lk.Raw["keypad"].(map[string]any); ok {
			if p, ok := kp["power"]; ok && p != nil {
				_ = extras.Set("keypad_battery", fmt.Sprint(p))
			}
		}
		e.Attr.ExtraStateAttributes = entity.Set(extras)
	})
	writeStateIfAdded(e)
}

func (e *wyzeLock) Lock(ctx context.Context, _ *pyval.Dict) error {
	e.mu.Lock()
	lk := e.dev
	e.mu.Unlock()
	if err := e.hub.client.LockDoor(ctx, lk); err != nil {
		return err
	}
	lk.Unlocked = false
	e.applyLock(lk)
	return nil
}

func (e *wyzeLock) Unlock(ctx context.Context, _ *pyval.Dict) error {
	e.mu.Lock()
	lk := e.dev
	e.mu.Unlock()
	if err := e.hub.client.UnlockDoor(ctx, lk); err != nil {
		return err
	}
	lk.Unlocked = true
	e.applyLock(lk)
	return nil
}

// --- Wyze Air Purifier Fan ---

type wyzeAirPurifierFan struct {
	fan.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.AirPurifier
}

func newWyzeAirPurifierFan(h *hub, ap wyze.AirPurifier) *wyzeAirPurifierFan {
	f := &wyzeAirPurifierFan{hub: h, dev: ap}
	uid := ap.MAC + "-fan"
	attr := Attribution
	feat := fan.FeaturePresetMode | fan.FeatureSetSpeed | fan.FeatureTurnOff | fan.FeatureTurnOn
	f.Attr.UniqueID = &uid
	f.Attr.HasEntityName = entity.Set(true)
	f.Attr.Name = entity.Set[*string](nil)
	f.Attr.Attribution = &attr
	f.Attr.ShouldPoll = entity.Set(false)
	f.Attr.Available = entity.Set(ap.Available)
	f.Attr.SupportedFeatures = &feat
	f.Attr.DeviceInfo = airPurifierDeviceInfo(ap)
	f.AttrPresetModes = append([]string(nil), airPurifierPresets...)
	f.AttrSpeedCount = int64(len(orderedAirPurifierSpeeds))
	f.syncLocked(ap)
	return f
}

func airPurifierDeviceInfo(ap wyze.AirPurifier) *registry.DeviceInfo {
	info := standardDeviceInfo(ap.MAC, ap.Nickname, ap.ProductModel, false)
	if ap.AppVersion != "" {
		sw := ap.AppVersion
		info.SWVersion = registry.Set(&sw)
	}
	if ap.SN != "" {
		sn := ap.SN
		info.SerialNumber = registry.Set(&sn)
	}
	if ap.WiFiMAC != "" {
		info.Connections = [][2]string{{registry.ConnectionNetworkMAC, ap.WiFiMAC}}
	}
	return info
}

func (f *wyzeAirPurifierFan) syncLocked(ap wyze.AirPurifier) {
	f.Attr.Available = entity.Set(ap.Available)
	on := ap.On
	f.AttrIsOn = &on
	if !ap.On {
		zero := int64(0)
		f.AttrPercentage = &zero
		f.AttrPresetMode = nil
		return
	}
	if idx := slices.Index(orderedAirPurifierSpeeds, ap.FanMode); idx >= 0 {
		pct := int64(math.Round(float64(idx+1) * 100.0 / float64(len(orderedAirPurifierSpeeds))))
		f.AttrPercentage = &pct
		f.AttrPresetMode = nil
		return
	}
	if slices.Contains(airPurifierPresets, ap.FanMode) {
		pm := ap.FanMode
		f.AttrPresetMode = &pm
		f.AttrPercentage = nil
		return
	}
	f.AttrPercentage = nil
	f.AttrPresetMode = nil
}

func (f *wyzeAirPurifierFan) applyAirPurifier(ap wyze.AirPurifier) {
	f.mu.Lock()
	f.dev = ap
	f.mu.Unlock()
	f.Mutate(func() {
		f.syncLocked(ap)
	})
	writeStateIfAdded(f)
}

func (f *wyzeAirPurifierFan) TurnOn(ctx context.Context, params *pyval.Dict) error {
	if params != nil {
		if rawPct, ok := params.GetStr(fan.AttrPercentage); ok && rawPct != nil {
			if pct, ok := pyFloat(rawPct); ok {
				return f.SetPercentage(ctx, int64(math.Round(pct)))
			}
		}
		if rawPM, ok := params.GetStr(fan.AttrPresetMode); ok && rawPM != nil {
			if pm, ok := rawPM.(string); ok && pm != "" {
				return f.SetPresetMode(ctx, pm)
			}
		}
	}
	f.mu.Lock()
	ap := f.dev
	f.mu.Unlock()
	if err := f.hub.client.TurnOnAirPurifier(ctx, ap); err != nil {
		return err
	}
	ap.On = true
	f.applyAirPurifier(ap)
	return nil
}

func (f *wyzeAirPurifierFan) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	f.mu.Lock()
	ap := f.dev
	f.mu.Unlock()
	if err := f.hub.client.TurnOffAirPurifier(ctx, ap); err != nil {
		return err
	}
	ap.On = false
	f.applyAirPurifier(ap)
	return nil
}

func (f *wyzeAirPurifierFan) SetPercentage(ctx context.Context, percentage int64) error {
	if percentage <= 0 {
		return f.TurnOff(ctx, nil)
	}
	idx := max(int(math.Ceil(float64(percentage)*float64(len(orderedAirPurifierSpeeds))/100.0))-1, 0)
	if idx >= len(orderedAirPurifierSpeeds) {
		idx = len(orderedAirPurifierSpeeds) - 1
	}
	mode := orderedAirPurifierSpeeds[idx]

	f.mu.Lock()
	ap := f.dev
	f.mu.Unlock()
	if !ap.On {
		if err := f.hub.client.TurnOnAirPurifier(ctx, ap); err != nil {
			return err
		}
	}
	if err := f.hub.client.SetAirPurifierFanMode(ctx, ap, mode); err != nil {
		return err
	}
	ap.On = true
	ap.FanMode = mode
	f.applyAirPurifier(ap)
	return nil
}

func (f *wyzeAirPurifierFan) SetPresetMode(ctx context.Context, mode string) error {
	if !slices.Contains(airPurifierPresets, mode) {
		return fmt.Errorf("wyzeapi: unsupported air purifier preset mode %q", mode)
	}
	f.mu.Lock()
	ap := f.dev
	f.mu.Unlock()
	if !ap.On {
		if err := f.hub.client.TurnOnAirPurifier(ctx, ap); err != nil {
			return err
		}
	}
	if err := f.hub.client.SetAirPurifierFanMode(ctx, ap, mode); err != nil {
		return err
	}
	ap.On = true
	ap.FanMode = mode
	f.applyAirPurifier(ap)
	return nil
}
