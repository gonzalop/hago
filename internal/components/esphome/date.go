package esphome

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/components/date"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

type esphomeDate struct {
	date.Entity
	esp *esphomeEntity
}

func newDate(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeDate{}
	initEsphomeEntity(e, &e.esp, esp, rd, date.Domain, info)
	return e
}

func (e *esphomeDate) applyStaticInfo(proto.Message) {}

func (e *esphomeDate) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrNativeValue = entity.Set[*pyval.Date](nil)
		return
	}
	st := msg.(*pb.DateStateResponse)
	if st.MissingState || st.Year == 0 || st.Month == 0 || st.Day == 0 {
		e.AttrNativeValue = entity.Set[*pyval.Date](nil)
		return
	}
	d := pyval.Date{
		Year:  int(st.Year),
		Month: time.Month(st.Month),
		Day:   int(st.Day),
	}
	e.AttrNativeValue = entity.Set(&d)
}

func (e *esphomeDate) writeOnDeviceUpdate() bool { return false }

func (e *esphomeDate) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

func (e *esphomeDate) SetValue(_ context.Context, value pyval.Date) error {
	return e.esp.sendCommand(&pb.DateCommandRequest{
		Key:      e.esp.currentKey(),
		Year:     uint32(value.Year),
		Month:    uint32(value.Month),
		Day:      uint32(value.Day),
		DeviceId: e.esp.deviceID,
	})
}
