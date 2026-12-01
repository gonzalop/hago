package esphome

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/components/datetime"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

type esphomeDateTime struct {
	datetime.Entity
	esp *esphomeEntity
}

func newDateTime(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeDateTime{}
	initEsphomeEntity(e, &e.esp, esp, rd, datetime.Domain, info)
	return e
}

func (e *esphomeDateTime) applyStaticInfo(proto.Message) {}

func (e *esphomeDateTime) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrNativeValue = entity.Set[*pyval.DateTime](nil)
		return
	}
	st := msg.(*pb.DateTimeStateResponse)
	if st.MissingState {
		e.AttrNativeValue = entity.Set[*pyval.DateTime](nil)
		return
	}
	dt := pyval.FromInstant(time.Unix(int64(st.EpochSeconds), 0).UTC(), pyval.UTC)
	e.AttrNativeValue = entity.Set(&dt)
}

func (e *esphomeDateTime) writeOnDeviceUpdate() bool { return false }

func (e *esphomeDateTime) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

func (e *esphomeDateTime) SetValue(_ context.Context, value pyval.DateTime) error {
	epoch := max(value.Instant().Unix(), 0)
	return e.esp.sendCommand(&pb.DateTimeCommandRequest{
		Key:          e.esp.currentKey(),
		EpochSeconds: uint32(epoch),
		DeviceId:     e.esp.deviceID,
	})
}
