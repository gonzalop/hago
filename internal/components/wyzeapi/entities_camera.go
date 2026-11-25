package wyzeapi

import (
	"context"
	"sync"

	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/siren"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wyze"
)

func (h *hub) setupCameras(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	cams := append([]wyze.Camera(nil), h.cameras...)
	h.mu.Unlock()

	var ents []entity.Entity
	for _, cam := range cams {
		e := newWyzeCamera(h, cam)
		h.addCameraListener(cam.MAC, e.applyCamera)
		ents = append(ents, e)
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

func (h *hub) setupSirens(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	cams := append([]wyze.Camera(nil), h.cameras...)
	h.mu.Unlock()

	var ents []entity.Entity
	for _, cam := range cams {
		if sirenUnsupported[cam.ProductModel] {
			continue
		}
		e := newWyzeCameraSiren(h, cam)
		h.addCameraListener(cam.MAC, e.applyCamera)
		ents = append(ents, e)
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

// --- Wyze Camera ---
// shortcut: WebRTC KVS live streaming awaits native camera/webrtc support in hago;
// wyze.Client.GetCameraStreamInfo is already implemented for when camera/webrtc lands.

type wyzeCamera struct {
	camera.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.Camera
}

func newWyzeCamera(h *hub, cam wyze.Camera) *wyzeCamera {
	c := &wyzeCamera{hub: h, dev: cam}
	uid := cam.MAC
	name := cam.Nickname
	brand := "Wyze"
	model := cam.ProductModel
	feat := int64(camera.FeatureStream | camera.FeatureOnOff)
	c.Attr.UniqueID = &uid
	c.Attr.Name = entity.Set(&name)
	c.Attr.ShouldPoll = entity.Set(false)
	c.Attr.Available = entity.Set(cam.Available)
	c.Attr.SupportedFeatures = &feat
	c.Attr.DeviceInfo = standardDeviceInfo(cam.MAC, cam.Nickname, cam.ProductModel, false)
	c.AttrBrand = &brand
	c.AttrModel = &model
	c.AttrIsOn = entity.Set(cam.On)
	c.AttrIsStreaming = cam.On
	c.AttrMotionDetectionEnabled = cam.Motion
	return c
}

func (c *wyzeCamera) applyCamera(cam wyze.Camera) {
	c.mu.Lock()
	c.dev = cam
	c.mu.Unlock()
	c.Mutate(func() {
		c.Attr.Available = entity.Set(cam.Available)
		c.AttrIsOn = entity.Set(cam.On)
		c.AttrIsStreaming = cam.On
		c.AttrMotionDetectionEnabled = cam.Motion
	})
	writeStateIfAdded(c)
}

func (c *wyzeCamera) TurnOn(ctx context.Context) error {
	c.mu.Lock()
	cam := c.dev
	c.mu.Unlock()
	if err := c.hub.client.TurnOnCamera(ctx, cam); err != nil {
		return err
	}
	cam.On = true
	c.applyCamera(cam)
	return nil
}

func (c *wyzeCamera) TurnOff(ctx context.Context) error {
	c.mu.Lock()
	cam := c.dev
	c.mu.Unlock()
	if err := c.hub.client.TurnOffCamera(ctx, cam); err != nil {
		return err
	}
	cam.On = false
	c.applyCamera(cam)
	return nil
}

func (c *wyzeCamera) EnableMotionDetection(ctx context.Context) error {
	c.mu.Lock()
	cam := c.dev
	c.mu.Unlock()
	if err := c.hub.client.CameraMotionDetectionOn(ctx, cam); err != nil {
		return err
	}
	cam.Motion = true
	c.applyCamera(cam)
	return nil
}

func (c *wyzeCamera) DisableMotionDetection(ctx context.Context) error {
	c.mu.Lock()
	cam := c.dev
	c.mu.Unlock()
	if err := c.hub.client.CameraMotionDetectionOff(ctx, cam); err != nil {
		return err
	}
	cam.Motion = false
	c.applyCamera(cam)
	return nil
}

// --- Wyze Camera Siren ---

type wyzeCameraSiren struct {
	siren.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.Camera
}

func newWyzeCameraSiren(h *hub, cam wyze.Camera) *wyzeCameraSiren {
	s := &wyzeCameraSiren{hub: h, dev: cam}
	uid := cam.MAC + "-siren"
	name := cam.Nickname + " Siren"
	feat := siren.FeatureTurnOn | siren.FeatureTurnOff
	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(cam.Available)
	s.Attr.SupportedFeatures = &feat
	s.Attr.DeviceInfo = standardDeviceInfo(cam.MAC, cam.Nickname, cam.ProductModel, false)
	on := cam.Siren
	s.AttrIsOn = &on
	return s
}

func (s *wyzeCameraSiren) applyCamera(cam wyze.Camera) {
	s.mu.Lock()
	s.dev = cam
	s.mu.Unlock()
	s.Mutate(func() {
		s.Attr.Available = entity.Set(cam.Available)
		on := cam.Siren
		s.AttrIsOn = &on
	})
	writeStateIfAdded(s)
}

func (s *wyzeCameraSiren) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	cam := s.dev
	s.mu.Unlock()
	if err := s.hub.client.CameraSirenOn(ctx, cam); err != nil {
		return err
	}
	cam.Siren = true
	s.applyCamera(cam)
	return nil
}

func (s *wyzeCameraSiren) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	s.mu.Lock()
	cam := s.dev
	s.mu.Unlock()
	if err := s.hub.client.CameraSirenOff(ctx, cam); err != nil {
		return err
	}
	cam.Siren = false
	s.applyCamera(cam)
	return nil
}
