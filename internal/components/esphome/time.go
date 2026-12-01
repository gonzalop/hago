package esphome

import (
	"context"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	timecomp "github.com/gonzalop/hago/internal/components/time"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

type esphomeTime struct {
	timecomp.Entity
	esp *esphomeEntity
}

func newTime(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeTime{}
	initEsphomeEntity(e, &e.esp, esp, rd, timecomp.Domain, info)
	return e
}

func (e *esphomeTime) applyStaticInfo(proto.Message) {}

func (e *esphomeTime) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrNativeValue = nil
		return
	}
	st := msg.(*pb.TimeStateResponse)
	if st.MissingState {
		e.AttrNativeValue = nil
		return
	}
	tv := pyval.Time{
		Hour:   int(st.Hour),
		Minute: int(st.Minute),
		Second: int(st.Second),
	}
	e.AttrNativeValue = &tv
}

func (e *esphomeTime) writeOnDeviceUpdate() bool { return false }

func (e *esphomeTime) AddedToHass(context.Context) error {
	e.esp.addedToHass()
	return nil
}

func (e *esphomeTime) SetValue(_ context.Context, value pyval.Time) error {
	return e.esp.sendCommand(&pb.TimeCommandRequest{
		Key:      e.esp.currentKey(),
		Hour:     uint32(value.Hour),
		Minute:   uint32(value.Minute),
		Second:   uint32(value.Second),
		DeviceId: e.esp.deviceID,
	})
}
