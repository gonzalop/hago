package esphome

import (
	"context"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

type esphomeBinarySensor struct {
	binarysensor.Entity
	esp      *esphomeEntity
	isStatus bool
}

func newBinarySensor(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeBinarySensor{}
	initEsphomeEntity(e, &e.esp, esp, rd, binarysensor.Domain, info)
	return e
}

func (e *esphomeBinarySensor) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesBinarySensorResponse)
	e.isStatus = info.IsStatusBinarySensor
	e.Attr.DeviceClass = entity.Set(tryParseDeviceClass(binarysensor.DeviceClasses, info.DeviceClass))
}

func (e *esphomeBinarySensor) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrIsOn = nil
		return
	}
	st := msg.(*pb.BinarySensorStateResponse)
	if st.MissingState {
		e.AttrIsOn = nil
		return
	}
	v := st.State
	e.AttrIsOn = &v
}

func (e *esphomeBinarySensor) writeOnDeviceUpdate() bool { return e.isStatus }

func (e *esphomeBinarySensor) Available() bool {
	return e.isStatus || e.Entity.Available()
}

func (e *esphomeBinarySensor) IsOn() *bool {
	if e.isStatus {
		e.esp.rd.mu.RLock()
		avail := e.esp.rd.Available
		e.esp.rd.mu.RUnlock()
		return &avail
	}
	return e.Entity.IsOn()
}

func (e *esphomeBinarySensor) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}
