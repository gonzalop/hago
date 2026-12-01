package esphome

import (
	"context"
	"math"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

type esphomeNumber struct {
	number.Entity
	esp *esphomeEntity
}

func newNumber(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeNumber{}
	initEsphomeEntity(e, &e.esp, esp, rd, number.Domain, info)
	return e
}

func (e *esphomeNumber) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesNumberResponse)
	e.Attr.DeviceClass = entity.Set(tryParseDeviceClass(number.DeviceClasses, info.DeviceClass))
	e.AttrNativeMinValue = entity.Set(float64(info.MinValue))
	e.AttrNativeMaxValue = entity.Set(float64(info.MaxValue))
	step := float64(info.Step)
	e.AttrNativeStep = entity.Set(&step)
	e.AttrNativeUnitOfMeasurement = entity.Set(optStrPtr(info.UnitOfMeasurement))
	e.AttrMode = entity.Set(mapNumberMode(info.Mode))
}

func mapNumberMode(mode pb.NumberMode) string {
	switch mode {
	case pb.NumberMode_NUMBER_MODE_BOX:
		return number.ModeBox
	case pb.NumberMode_NUMBER_MODE_SLIDER:
		return number.ModeSlider
	default:
		return number.ModeAuto
	}
}

func (e *esphomeNumber) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrNativeValue = nil
		return
	}
	st := msg.(*pb.NumberStateResponse)
	if st.MissingState {
		e.AttrNativeValue = nil
		return
	}
	f := float64(st.State)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		e.AttrNativeValue = nil
		return
	}
	e.AttrNativeValue = &f
}

func (e *esphomeNumber) writeOnDeviceUpdate() bool { return false }

func (e *esphomeNumber) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

func (e *esphomeNumber) SetNativeValue(_ context.Context, value float64) error {
	return e.esp.sendCommand(&pb.NumberCommandRequest{
		Key:      e.esp.currentKey(),
		State:    float32(value),
		DeviceId: e.esp.deviceID,
	})
}
