package wyzeapi

import (
	"context"
	"sync"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wyze"
)

func (h *hub) setupBinarySensors(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	sensors := append([]wyze.Sensor(nil), h.sensors...)
	h.mu.Unlock()

	var ents []entity.Entity
	for _, s := range sensors {
		switch s.Type() {
		case wyze.DeviceTypeMotionSensor, wyze.DeviceTypeContactSensor, wyze.DeviceTypeLeakSensor:
			e := newWyzeSensorBinary(s)
			h.mu.Lock()
			h.sensorEnts[s.MAC] = e
			h.mu.Unlock()
			ents = append(ents, e)
		}
	}
	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

type wyzeSensorBinary struct {
	binarysensor.Entity
	mu  sync.Mutex
	dev wyze.Sensor
}

func newWyzeSensorBinary(dev wyze.Sensor) *wyzeSensorBinary {
	s := &wyzeSensorBinary{dev: dev}
	uid := dev.MAC + "-motion"
	name := dev.Nickname
	attr := Attribution

	var dc string
	switch dev.Type() {
	case wyze.DeviceTypeMotionSensor:
		dc = binarysensor.DeviceClassMotion
	case wyze.DeviceTypeContactSensor:
		dc = binarysensor.DeviceClassDoor
	case wyze.DeviceTypeLeakSensor:
		dc = binarysensor.DeviceClassMoisture
	}

	s.Attr.UniqueID = &uid
	s.Attr.Name = entity.Set(&name)
	s.Attr.DeviceClass = entity.Set(&dc)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.Available = entity.Set(true)
	s.Attr.Attribution = &attr
	s.Attr.DeviceInfo = standardDeviceInfo(dev.MAC, dev.Nickname, dev.ProductModel, false)

	extras := pyval.NewDict()
	_ = extras.Set("device model", dev.ProductModel)
	_ = extras.Set("mac", uid)
	s.Attr.ExtraStateAttributes = entity.Set(extras)

	s.syncAttrs(dev)
	return s
}

func (s *wyzeSensorBinary) syncAttrs(dev wyze.Sensor) {
	on := dev.Detected
	s.Mutate(func() {
		s.AttrIsOn = &on
	})
}

func (s *wyzeSensorBinary) applySensor(dev wyze.Sensor) {
	s.mu.Lock()
	s.dev = dev
	s.mu.Unlock()
	s.syncAttrs(dev)
	writeStateIfAdded(s)
}
