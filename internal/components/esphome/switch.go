package esphome

import (
	"context"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

type esphomeSwitch struct {
	switchcomp.Entity
	esp *esphomeEntity
}

func newSwitch(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeSwitch{}
	initEsphomeEntity(e, &e.esp, esp, rd, switchcomp.Domain, info)
	return e
}

func (e *esphomeSwitch) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesSwitchResponse)
	e.Attr.AssumedState = info.AssumedState
	e.Attr.DeviceClass = entity.Set(tryParseDeviceClass(switchcomp.DeviceClasses, info.DeviceClass))
}

func (e *esphomeSwitch) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrIsOn = nil
		return
	}
	st := msg.(*pb.SwitchStateResponse)
	if st.MissingState {
		e.AttrIsOn = nil
		return
	}
	v := st.State
	e.AttrIsOn = &v
}

func (e *esphomeSwitch) writeOnDeviceUpdate() bool { return false }

func (e *esphomeSwitch) AddedToHass(context.Context) error {
	e.esp.addedToHass()
	return nil
}

func (e *esphomeSwitch) TurnOn(_ context.Context, _ *pyval.Dict) error {
	return e.esp.sendCommand(&pb.SwitchCommandRequest{
		Key:      e.esp.currentKey(),
		State:    true,
		DeviceId: e.esp.deviceID,
	})
}

func (e *esphomeSwitch) TurnOff(_ context.Context, _ *pyval.Dict) error {
	return e.esp.sendCommand(&pb.SwitchCommandRequest{
		Key:      e.esp.currentKey(),
		State:    false,
		DeviceId: e.esp.deviceID,
	})
}
