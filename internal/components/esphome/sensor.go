package esphome

import (
	"context"
	"math"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

type esphomeSensor struct {
	sensor.Entity
	esp *esphomeEntity
}

func newSensor(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeSensor{}
	initEsphomeEntity(e, &e.esp, esp, rd, sensor.Domain, info)
	return e
}

func (e *esphomeSensor) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesSensorResponse)
	e.Attr.ForceUpdate = entity.Set(info.ForceUpdate)
	e.AttrNativeUnitOfMeasurement = entity.Set(optStrPtr(info.UnitOfMeasurement))
	acc := int(info.AccuracyDecimals)
	e.AttrSuggestedDisplayPrecision = entity.Set(&acc)
	e.Attr.DeviceClass = entity.Set(tryParseDeviceClass(sensor.DeviceClasses, info.DeviceClass))
	e.AttrStateClass = entity.Set(mapSensorStateClass(info))
}

func mapSensorStateClass(info *pb.ListEntitiesSensorResponse) *string {
	if info.StateClass == pb.SensorStateClass_STATE_CLASS_NONE {
		return nil
	}
	//lint:ignore SA1019 legacy last_reset_type=auto maps to total_increasing for old firmware
	if info.StateClass == pb.SensorStateClass_STATE_CLASS_MEASUREMENT && info.LegacyLastResetType == pb.SensorLastResetType_LAST_RESET_AUTO {
		s := sensor.StateClassTotalIncreasing
		return &s
	}
	var s string
	switch info.StateClass {
	case pb.SensorStateClass_STATE_CLASS_MEASUREMENT:
		s = sensor.StateClassMeasurement
	case pb.SensorStateClass_STATE_CLASS_TOTAL_INCREASING:
		s = sensor.StateClassTotalIncreasing
	case pb.SensorStateClass_STATE_CLASS_TOTAL:
		s = sensor.StateClassTotal
	case pb.SensorStateClass_STATE_CLASS_MEASUREMENT_ANGLE:
		s = sensor.StateClassMeasurementAngle
	default:
		return nil
	}
	return &s
}

func (e *esphomeSensor) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrNativeValue = nil
		return
	}
	st := msg.(*pb.SensorStateResponse)
	if st.MissingState {
		e.AttrNativeValue = nil
		return
	}
	f := float64(st.State)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		e.AttrNativeValue = nil
		return
	}
	dc := e.DeviceClass()
	if dc != nil && (*dc == sensor.DeviceClassTimestamp || *dc == sensor.DeviceClassUptime) {
		if dt, err := pyval.FromTimestamp(f, pyval.UTC); err == nil {
			e.AttrNativeValue = dt
		} else {
			e.AttrNativeValue = nil
		}
		return
	}
	e.AttrNativeValue = f
}

func (e *esphomeSensor) writeOnDeviceUpdate() bool { return false }

func (e *esphomeSensor) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

type esphomeTextSensor struct {
	sensor.Entity
	esp *esphomeEntity
}

func newTextSensor(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeTextSensor{}
	initEsphomeEntity(e, &e.esp, esp, rd, sensor.Domain, info)
	return e
}

func (e *esphomeTextSensor) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesTextSensorResponse)
	e.Attr.DeviceClass = entity.Set(tryParseDeviceClass(sensor.DeviceClasses, info.DeviceClass))
}

func (e *esphomeTextSensor) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrNativeValue = nil
		return
	}
	st := msg.(*pb.TextSensorStateResponse)
	if st.MissingState {
		e.AttrNativeValue = nil
		return
	}
	s := st.State
	dc := e.DeviceClass()
	if dc != nil && *dc == sensor.DeviceClassTimestamp {
		if dt, ok := dtutil.ParseDatetime(s); ok {
			e.AttrNativeValue = dt
		} else {
			e.AttrNativeValue = nil
		}
		return
	}
	if dc != nil && *dc == sensor.DeviceClassDate {
		if dt, ok := dtutil.ParseDatetime(s); ok {
			w := dt.Wall()
			e.AttrNativeValue = pyval.Date{Year: w.Year(), Month: w.Month(), Day: w.Day()}
		} else {
			e.AttrNativeValue = nil
		}
		return
	}
	e.AttrNativeValue = s
}

func (e *esphomeTextSensor) writeOnDeviceUpdate() bool { return false }

func (e *esphomeTextSensor) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}
