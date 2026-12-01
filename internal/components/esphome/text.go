package esphome

import (
	"context"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/text"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

type esphomeText struct {
	text.Entity
	esp *esphomeEntity
}

func newText(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeText{}
	initEsphomeEntity(e, &e.esp, esp, rd, text.Domain, info)
	return e
}

func (e *esphomeText) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesTextResponse)
	e.AttrNativeMin = entity.Set(int64(info.MinLength))
	e.AttrNativeMax = entity.Set(int64(info.MaxLength))
	pat := info.Pattern
	e.AttrPattern = entity.Set(&pat)
	mode := text.ModeText
	if info.Mode == pb.TextMode_TEXT_MODE_PASSWORD {
		mode = text.ModePassword
	}
	e.AttrMode = entity.Set(mode)
}

func (e *esphomeText) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrNativeValue = entity.Set[*string](nil)
		return
	}
	st := msg.(*pb.TextStateResponse)
	if st.MissingState {
		e.AttrNativeValue = entity.Set[*string](nil)
		return
	}
	v := st.State
	e.AttrNativeValue = entity.Set(&v)
}

func (e *esphomeText) writeOnDeviceUpdate() bool { return false }

func (e *esphomeText) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

func (e *esphomeText) SetValue(_ context.Context, value string) error {
	var key uint32
	e.Mutate(func() {
		key = e.esp.key
	})
	return e.esp.sendCommand(&pb.TextCommandRequest{
		Key:      key,
		State:    value,
		DeviceId: e.esp.deviceID,
	})
}
