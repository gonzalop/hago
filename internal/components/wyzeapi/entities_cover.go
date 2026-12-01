package wyzeapi

import (
	"context"
	"fmt"
	"sync"

	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wyze"
)

const garageDoorDongleModel = "HL_CGDC"

func (h *hub) setupCovers(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	cams := append([]wyze.Camera(nil), h.cameras...)
	h.mu.Unlock()

	var ents []entity.Entity
	for _, cam := range cams {
		if fmt.Sprint(cam.DeviceParams["dongle_product_model"]) == garageDoorDongleModel {
			e := newWyzeGarageDoor(h, cam)
			h.addCameraListener(cam.MAC, e.applyCamera)
			ents = append(ents, e)
		}
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

type wyzeGarageDoor struct {
	cover.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.Camera
}

func newWyzeGarageDoor(h *hub, cam wyze.Camera) *wyzeGarageDoor {
	g := &wyzeGarageDoor{hub: h, dev: cam}
	uid := cam.MAC + "_GarageDoor"
	name := "Garage Door"
	dc := "garage"
	feat := cover.FeatureOpen | cover.FeatureClose
	attr := Attribution

	g.Attr.UniqueID = &uid
	g.Attr.Name = entity.Set(&name)
	g.Attr.HasEntityName = entity.Set(true)
	g.Attr.DeviceClass = entity.Set(&dc)
	g.Attr.SupportedFeatures = &feat
	g.Attr.ShouldPoll = entity.Set(false)
	g.Attr.Attribution = &attr
	g.Attr.DeviceInfo = standardDeviceInfo(cam.MAC, cam.Nickname, cam.ProductModel, true)
	g.syncAttrs(cam)
	return g
}

func (g *wyzeGarageDoor) syncAttrs(cam wyze.Camera) {
	closed := !cam.Garage
	extras := pyval.NewDict()
	_ = extras.Set("device model", fmt.Sprintf("%s.%s", cam.ProductModel, garageDoorDongleModel))
	g.Mutate(func() {
		g.Attr.Available = entity.Set(cam.Available)
		g.AttrIsClosed = &closed
		g.Attr.ExtraStateAttributes = entity.Set(extras)
	})
}

func (g *wyzeGarageDoor) applyCamera(cam wyze.Camera) {
	g.mu.Lock()
	g.dev = cam
	g.mu.Unlock()
	g.syncAttrs(cam)
	writeStateIfAdded(g)
}

func (g *wyzeGarageDoor) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	g.mu.Lock()
	cam := g.dev
	g.mu.Unlock()

	if err := g.hub.client.CameraGarageDoorTrigger(ctx, cam); err != nil {
		return fmt.Errorf("wyzeapi: open garage door: %w", err)
	}
	g.mu.Lock()
	cam = g.dev
	cam.Garage = true
	g.dev = cam
	g.mu.Unlock()
	g.syncAttrs(cam)
	writeStateIfAdded(g)
	return nil
}

func (g *wyzeGarageDoor) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	g.mu.Lock()
	cam := g.dev
	g.mu.Unlock()

	if err := g.hub.client.CameraGarageDoorTrigger(ctx, cam); err != nil {
		return fmt.Errorf("wyzeapi: close garage door: %w", err)
	}
	g.mu.Lock()
	cam = g.dev
	cam.Garage = false
	g.dev = cam
	g.mu.Unlock()
	g.syncAttrs(cam)
	writeStateIfAdded(g)
	return nil
}
