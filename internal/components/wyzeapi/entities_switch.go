package wyzeapi

import (
	"context"
	"fmt"
	"strings"
	"sync"

	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wyze"
)

func (h *hub) setupSwitches(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	plugs := append([]wyze.Switch(nil), h.switches...)
	walls := append([]wyze.WallSwitch(nil), h.wallSwitches...)
	cams := append([]wyze.Camera(nil), h.cameras...)
	bulbs := append([]wyze.Bulb(nil), h.bulbs...)
	h.mu.Unlock()

	var ents []entity.Entity

	for _, sw := range plugs {
		if sw.ProductModel == outdoorPlugParentModel {
			continue
		}
		e := newWyzePlugSwitch(h, sw)
		h.mu.Lock()
		h.plugEnts[sw.MAC] = e
		h.mu.Unlock()
		ents = append(ents, e)
	}

	for _, ws := range walls {
		e := newWyzeWallSwitch(h, ws)
		h.mu.Lock()
		h.wallEnts[ws.MAC] = e
		h.mu.Unlock()
		ents = append(ents, e)
	}

	for _, cam := range cams {
		if !notificationSwitchUnsupported[cam.ProductModel] {
			ns := newWyzeCameraNotificationSwitch(h, cam)
			h.addCameraListener(cam.MAC, ns.applyCamera)
			ents = append(ents, ns)
		}
		if !powerSwitchUnsupported[cam.ProductModel] {
			ps := newWyzeCameraPowerSwitch(h, cam)
			h.addCameraListener(cam.MAC, ps.applyCamera)
			ents = append(ents, ps)
		}
		if !motionSwitchUnsupported[cam.ProductModel] {
			ms := newWyzeCameraMotionSwitch(h, cam)
			h.addCameraListener(cam.MAC, ms.applyCamera)
			ents = append(ents, ms)
		}
	}

	notif := newWyzeNotificationsSwitch(h)
	h.mu.Lock()
	h.notifSwitch = notif
	h.mu.Unlock()
	ents = append(ents, notif)

	for _, b := range bulbs {
		if b.Type() == wyze.DeviceTypeLightStrip {
			ms := newWyzeLightstripMusicSwitch(h, b)
			h.mu.Lock()
			h.bulbMusicEnt[b.MAC] = ms
			h.mu.Unlock()
			ents = append(ents, ms)
		}
	}

	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

// --- Account-wide Wyze Notifications switch ---

type wyzeNotificationsSwitch struct {
	switchcomp.Entity
	hub *hub
}

func newWyzeNotificationsSwitch(h *hub) *wyzeNotificationsSwitch {
	s := &wyzeNotificationsSwitch{hub: h}
	uid := WyzeNotificationToggle
	name := "Wyze Notifications"
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(true)
	s.Attr.DeviceInfo = standardDeviceInfo(uid, name, "WyzeNotificationToggle", false)
	off := false
	s.AttrIsOn = &off
	return s
}

func (s *wyzeNotificationsSwitch) applyState(on bool) {
	s.Mutate(func() {
		s.Attr.Available = entity.Set(true)
		v := on
		s.AttrIsOn = &v
	})
	writeStateIfAdded(s)
}

func (s *wyzeNotificationsSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	if err := s.hub.client.EnableNotifications(ctx); err != nil {
		return err
	}
	s.applyState(true)
	return nil
}

func (s *wyzeNotificationsSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if err := s.hub.client.DisableNotifications(ctx); err != nil {
		return err
	}
	s.applyState(false)
	return nil
}

// --- Wyze Plug / Outdoor Plug switch ---

type wyzePlugSwitch struct {
	switchcomp.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.Switch
}

func newWyzePlugSwitch(h *hub, dev wyze.Switch) *wyzePlugSwitch {
	s := &wyzePlugSwitch{hub: h, dev: dev}
	uid := dev.MAC + "-switch"
	name := dev.Nickname
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(dev.Available)
	if dev.ProductModel == outdoorPlugSubModel {
		mac, _, _ := strings.Cut(dev.MAC, "-")
		mfr := "WyzeLabs"
		dname := "Outdoor Plug " + mac
		mod := dev.ProductModel
		s.Attr.DeviceInfo = &registry.DeviceInfo{
			Identifiers:  [][2]string{{Domain, mac}},
			Connections:  [][2]string{{registry.ConnectionNetworkMAC, mac}},
			Name:         registry.Set(&dname),
			Manufacturer: registry.Set(&mfr),
			Model:        registry.Set(&mod),
		}
	} else {
		s.Attr.DeviceInfo = standardDeviceInfo(dev.MAC, dev.Nickname, dev.ProductModel, true)
	}
	on := dev.On
	s.AttrIsOn = &on
	return s
}

func (s *wyzePlugSwitch) applySwitch(dev wyze.Switch) {
	s.mu.Lock()
	s.dev = dev
	s.mu.Unlock()
	s.Mutate(func() {
		s.Attr.Available = entity.Set(dev.Available)
		on := dev.On
		s.AttrIsOn = &on
		s.Attr.ExtraStateAttributes = entity.Set(deviceParamsExtraAttrs(dev.DeviceParams))
	})
	writeStateIfAdded(s)
}

func (s *wyzePlugSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	dev := s.dev
	s.mu.Unlock()
	if err := s.hub.client.TurnOnSwitch(ctx, dev); err != nil {
		return err
	}
	dev.On = true
	s.applySwitch(dev)
	return nil
}

func (s *wyzePlugSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	dev := s.dev
	s.mu.Unlock()
	if err := s.hub.client.TurnOffSwitch(ctx, dev); err != nil {
		return err
	}
	dev.On = false
	s.applySwitch(dev)
	return nil
}

// --- Wyze Wall Switch (LD_SS1) ---

type wyzeWallSwitch struct {
	switchcomp.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.WallSwitch
}

func newWyzeWallSwitch(h *hub, dev wyze.WallSwitch) *wyzeWallSwitch {
	s := &wyzeWallSwitch{hub: h, dev: dev}
	uid := dev.MAC + "-switch"
	name := dev.Nickname
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(dev.Available)
	s.Attr.DeviceInfo = standardDeviceInfo(dev.MAC, dev.Nickname, dev.ProductModel, true)
	on := dev.On()
	s.AttrIsOn = &on
	return s
}

func (s *wyzeWallSwitch) applyWallSwitch(dev wyze.WallSwitch) {
	s.mu.Lock()
	s.dev = dev
	s.mu.Unlock()
	s.Mutate(func() {
		s.Attr.Available = entity.Set(dev.Available)
		on := dev.On()
		s.AttrIsOn = &on
		s.Attr.ExtraStateAttributes = entity.Set(deviceParamsExtraAttrs(dev.DeviceParams))
	})
	writeStateIfAdded(s)
}

func (s *wyzeWallSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	dev := s.dev
	s.mu.Unlock()
	if err := s.hub.client.TurnOnWallSwitch(ctx, dev); err != nil {
		return err
	}
	dev.SetOn(true)
	s.applyWallSwitch(dev)
	return nil
}

func (s *wyzeWallSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	dev := s.dev
	s.mu.Unlock()
	if err := s.hub.client.TurnOffWallSwitch(ctx, dev); err != nil {
		return err
	}
	dev.SetOn(false)
	s.applyWallSwitch(dev)
	return nil
}

// --- Camera Power Switch ---

type wyzeCameraPowerSwitch struct {
	switchcomp.Entity
	hub        *hub
	mu         sync.Mutex
	dev        wyze.Camera
	oldEventTS int64
}

func newWyzeCameraPowerSwitch(h *hub, dev wyze.Camera) *wyzeCameraPowerSwitch {
	s := &wyzeCameraPowerSwitch{hub: h, dev: dev}
	uid := dev.MAC + "-switch"
	name := dev.Nickname + " Power"
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(dev.Available)
	s.Attr.DeviceInfo = standardDeviceInfo(dev.MAC, dev.Nickname, dev.ProductModel, true)
	on := dev.On
	s.AttrIsOn = &on
	return s
}

func (s *wyzeCameraPowerSwitch) applyCamera(cam wyze.Camera) {
	s.mu.Lock()
	oldTS := s.oldEventTS
	s.dev = cam
	s.oldEventTS = cam.LastEventTS
	s.mu.Unlock()

	s.Mutate(func() {
		s.Attr.Available = entity.Set(cam.Available)
		on := cam.On
		s.AttrIsOn = &on
		s.Attr.ExtraStateAttributes = entity.Set(deviceParamsExtraAttrs(cam.DeviceParams))
	})
	writeStateIfAdded(s)

	if oldTS > 0 && oldTS != cam.LastEventTS && cam.LastEvent != nil && s.hub.hass != nil {
		ev := cam.LastEvent
		var screenshotURL, videoURL any
		aiTags := pyval.NewList()
		for _, f := range ev.FileList {
			if rawTags, ok := f["ai_tag_list"].([]any); ok {
				for _, tag := range rawTags {
					aiTags.Items = append(aiTags.Items, fmt.Sprint(tag))
				}
			}
			var ftype int
			switch t := f["type"].(type) {
			case float64:
				ftype = int(t)
			case int:
				ftype = t
			}
			switch ftype {
			case 1:
				screenshotURL = f["url"]
			case 2:
				videoURL = f["url"]
			}
		}
		tags := pyval.NewList()
		tags.Items = append(tags.Items, ev.TagList...)
		_ = s.hub.hass.Bus.Fire(WyzeCameraEvent, pyval.DictOf(
			"device_name", cam.Nickname,
			"device_mac", cam.MAC,
			"ai_tag_list", aiTags,
			"tag_list", tags,
			"event_screenshot", screenshotURL,
			"event_video", videoURL,
		), core.OriginLocal, nil)
	}
}

func (s *wyzeCameraPowerSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	cam := s.dev
	s.mu.Unlock()
	if err := s.hub.client.TurnOnCamera(ctx, cam); err != nil {
		return err
	}
	cam.On = true
	s.applyCamera(cam)
	return nil
}

func (s *wyzeCameraPowerSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	cam := s.dev
	s.mu.Unlock()
	if err := s.hub.client.TurnOffCamera(ctx, cam); err != nil {
		return err
	}
	cam.On = false
	s.applyCamera(cam)
	return nil
}

// --- Camera Notifications Switch ---

type wyzeCameraNotificationSwitch struct {
	switchcomp.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.Camera
}

func newWyzeCameraNotificationSwitch(h *hub, dev wyze.Camera) *wyzeCameraNotificationSwitch {
	s := &wyzeCameraNotificationSwitch{hub: h, dev: dev}
	uid := dev.MAC + "-notification_switch"
	name := dev.Nickname + " Notifications"
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(dev.Available)
	s.Attr.DeviceInfo = standardDeviceInfo(dev.MAC, dev.Nickname, dev.ProductModel, false)
	return s
}

func (s *wyzeCameraNotificationSwitch) applyCamera(cam wyze.Camera) {
	s.mu.Lock()
	s.dev = cam
	s.mu.Unlock()
	s.Mutate(func() {
		s.Attr.Available = entity.Set(cam.Available)
		v := cam.Notify
		s.AttrIsOn = &v
	})
	writeStateIfAdded(s)
}

func (s *wyzeCameraNotificationSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	cam := s.dev
	s.mu.Unlock()
	if err := s.hub.client.CameraNotificationsOn(ctx, cam); err != nil {
		return err
	}
	cam.Notify = true
	s.applyCamera(cam)
	return nil
}

func (s *wyzeCameraNotificationSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	cam := s.dev
	s.mu.Unlock()
	if err := s.hub.client.CameraNotificationsOff(ctx, cam); err != nil {
		return err
	}
	cam.Notify = false
	s.applyCamera(cam)
	return nil
}

// --- Camera Motion Detection Switch ---

type wyzeCameraMotionSwitch struct {
	switchcomp.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.Camera
}

func newWyzeCameraMotionSwitch(h *hub, dev wyze.Camera) *wyzeCameraMotionSwitch {
	s := &wyzeCameraMotionSwitch{hub: h, dev: dev}
	uid := dev.MAC + "-motion_switch"
	name := dev.Nickname + " Motion Detection"
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(dev.Available)
	s.Attr.DeviceInfo = standardDeviceInfo(dev.MAC, dev.Nickname, dev.ProductModel, false)
	return s
}

func (s *wyzeCameraMotionSwitch) applyCamera(cam wyze.Camera) {
	s.mu.Lock()
	s.dev = cam
	s.mu.Unlock()
	s.Mutate(func() {
		s.Attr.Available = entity.Set(cam.Available)
		v := cam.Motion
		s.AttrIsOn = &v
	})
	writeStateIfAdded(s)
}

func (s *wyzeCameraMotionSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	cam := s.dev
	s.mu.Unlock()
	if err := s.hub.client.CameraMotionDetectionOn(ctx, cam); err != nil {
		return err
	}
	cam.Motion = true
	s.applyCamera(cam)
	return nil
}

func (s *wyzeCameraMotionSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	cam := s.dev
	s.mu.Unlock()
	if err := s.hub.client.CameraMotionDetectionOff(ctx, cam); err != nil {
		return err
	}
	cam.Motion = false
	s.applyCamera(cam)
	return nil
}

// --- Lightstrip Music Mode Switch ---

type wyzeLightstripMusicSwitch struct {
	switchcomp.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.Bulb
}

func newWyzeLightstripMusicSwitch(h *hub, dev wyze.Bulb) *wyzeLightstripMusicSwitch {
	s := &wyzeLightstripMusicSwitch{hub: h, dev: dev}
	uid := dev.MAC + "-music_mode"
	name := dev.Nickname + " Music Mode for Effects"
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(dev.Available)
	s.Attr.DeviceInfo = standardDeviceInfo(dev.MAC, dev.Nickname, dev.ProductModel, false)
	return s
}

func (s *wyzeLightstripMusicSwitch) applyBulb(b wyze.Bulb) {
	s.mu.Lock()
	s.dev = b
	s.mu.Unlock()
	s.Mutate(func() {
		s.Attr.Available = entity.Set(b.Available)
		v := b.MusicMode
		s.AttrIsOn = &v
	})
	writeStateIfAdded(s)
}

func (s *wyzeLightstripMusicSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	b := s.dev
	s.mu.Unlock()
	if err := s.hub.client.SetBulbMusicMode(ctx, b, true); err != nil {
		return err
	}
	b.MusicMode = true
	s.applyBulb(b)
	return nil
}

func (s *wyzeLightstripMusicSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	b := s.dev
	s.mu.Unlock()
	if err := s.hub.client.SetBulbMusicMode(ctx, b, false); err != nil {
		return err
	}
	b.MusicMode = false
	s.applyBulb(b)
	return nil
}

func deviceParamsExtraAttrs(params map[string]any) *pyval.Dict {
	d := pyval.NewDict()
	if v, ok := params["electricity"]; ok && v != nil && fmt.Sprint(v) != "" {
		_ = d.Set("Battery", fmt.Sprint(v)+"%")
	}
	if v, ok := params["ip"]; ok && v != nil && fmt.Sprint(v) != "" {
		_ = d.Set("IP", fmt.Sprint(v))
	}
	if v, ok := params["rssi"]; ok && v != nil && fmt.Sprint(v) != "" {
		_ = d.Set("RSSI", fmt.Sprint(v))
	}
	if v, ok := params["ssid"]; ok && v != nil && fmt.Sprint(v) != "" {
		_ = d.Set("SSID", fmt.Sprint(v))
	}
	return d
}
