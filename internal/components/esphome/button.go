package esphome

import (
	"context"

	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

type esphomeButton struct {
	button.Entity
	esp *esphomeEntity
}

func newButton(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeButton{}
	initEsphomeEntity(e, &e.esp, esp, rd, button.Domain, info)
	return e
}

func (e *esphomeButton) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesButtonResponse)
	e.Attr.DeviceClass = entity.Set(tryParseDeviceClass(button.DeviceClasses, info.DeviceClass))
}

func (e *esphomeButton) applyState(proto.Message, bool) {}

func (e *esphomeButton) writeOnDeviceUpdate() bool { return true }

func (e *esphomeButton) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

func (e *esphomeButton) Press(context.Context) error {
	return e.esp.sendCommand(&pb.ButtonCommandRequest{
		Key:      e.esp.currentKey(),
		DeviceId: e.esp.deviceID,
	})
}
