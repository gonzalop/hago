package esphome

import (
	"context"
	"math"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

type esphomeValve struct {
	valve.Entity
	esp *esphomeEntity
}

func newValve(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeValve{}
	initEsphomeEntity(e, &e.esp, esp, rd, valve.Domain, info)
	return e
}

func (e *esphomeValve) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesValveResponse)
	flags := valve.FeatureOpen | valve.FeatureClose
	if info.SupportsStop {
		flags |= valve.FeatureStop
	}
	if info.SupportsPosition {
		flags |= valve.FeatureSetPosition
	}
	e.Attr.SupportedFeatures = &flags
	e.Attr.DeviceClass = entity.Set(tryParseDeviceClass(valve.DeviceClasses, info.DeviceClass))
	e.Attr.AssumedState = info.AssumedState
	e.AttrReportsPosition = new(info.SupportsPosition)
}

func (e *esphomeValve) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrIsClosed = nil
		e.AttrIsOpening = nil
		e.AttrIsClosing = nil
		e.AttrCurrentValvePosition = nil
		return
	}
	st := msg.(*pb.ValveStateResponse)
	e.AttrIsClosed = new(st.Position == 0.0)
	e.AttrIsOpening = new(st.CurrentOperation == pb.ValveOperation_VALVE_OPERATION_IS_OPENING)
	e.AttrIsClosing = new(st.CurrentOperation == pb.ValveOperation_VALVE_OPERATION_IS_CLOSING)
	e.AttrCurrentValvePosition = new(int64(math.Round(float64(st.Position) * 100.0)))
}

func (e *esphomeValve) writeOnDeviceUpdate() bool { return false }

func (e *esphomeValve) AddedToHass(context.Context) error {
	e.esp.addedToHass()
	return nil
}

func (e *esphomeValve) OpenValve(context.Context) error {
	return e.esp.sendCommand(&pb.ValveCommandRequest{
		Key: e.esp.currentKey(), DeviceId: e.esp.deviceID, HasPosition: true, Position: 1.0,
	})
}

func (e *esphomeValve) CloseValve(context.Context) error {
	return e.esp.sendCommand(&pb.ValveCommandRequest{
		Key: e.esp.currentKey(), DeviceId: e.esp.deviceID, HasPosition: true, Position: 0.0,
	})
}

func (e *esphomeValve) StopValve(context.Context) error {
	return e.esp.sendCommand(&pb.ValveCommandRequest{
		Key: e.esp.currentKey(), DeviceId: e.esp.deviceID, Stop: true,
	})
}

func (e *esphomeValve) SetValvePosition(_ context.Context, position int64) error {
	return e.esp.sendCommand(&pb.ValveCommandRequest{
		Key: e.esp.currentKey(), DeviceId: e.esp.deviceID, HasPosition: true, Position: float32(float64(position) / 100.0),
	})
}
