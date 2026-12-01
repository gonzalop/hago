package esphome

import (
	"context"
	"fmt"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/waterheater"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

const (
	whFeatureSupportsAway  uint32 = 1 << 3
	whFeatureSupportsOnOff uint32 = 1 << 4

	whStateFlagAway uint32 = 1 << 0
	whStateFlagOn   uint32 = 1 << 1
)

var (
	whModesToHA = map[pb.WaterHeaterMode]string{
		pb.WaterHeaterMode_WATER_HEATER_MODE_OFF:         "off",
		pb.WaterHeaterMode_WATER_HEATER_MODE_ECO:         waterheater.StateEco,
		pb.WaterHeaterMode_WATER_HEATER_MODE_ELECTRIC:    waterheater.StateElectric,
		pb.WaterHeaterMode_WATER_HEATER_MODE_PERFORMANCE: waterheater.StatePerformance,
		pb.WaterHeaterMode_WATER_HEATER_MODE_HIGH_DEMAND: waterheater.StateHighDemand,
		pb.WaterHeaterMode_WATER_HEATER_MODE_HEAT_PUMP:   waterheater.StateHeatPump,
		pb.WaterHeaterMode_WATER_HEATER_MODE_GAS:         waterheater.StateGas,
	}
	haToWHModes = invertMap(whModesToHA)
)

type esphomeWaterHeater struct {
	waterheater.Entity
	esp *esphomeEntity
}

func newWaterHeater(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeWaterHeater{}
	initEsphomeEntity(e, &e.esp, esp, rd, waterheater.Domain, info)
	return e
}

func (e *esphomeWaterHeater) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesWaterHeaterResponse)
	e.AttrPrecision = entity.Set(waterheater.PrecisionTenths)
	e.AttrNativeTemperatureUnit = mapTemperatureUnit(info.TemperatureUnit)
	e.AttrMinTemp = entity.Set(float64(info.MinTemperature))
	e.AttrMaxTemp = entity.Set(float64(info.MaxTemperature))
	step := float64(info.TargetTemperatureStep)
	e.AttrTargetTemperatureStep = &step

	sf := waterheater.FeatureTargetTemperature
	if len(info.SupportedModes) > 0 {
		sf |= waterheater.FeatureOperationMode
		ops := make([]string, 0, len(info.SupportedModes))
		for _, m := range info.SupportedModes {
			if ha, ok := whModesToHA[m]; ok {
				ops = append(ops, ha)
			}
		}
		e.AttrOperationList = ops
	} else {
		e.AttrOperationList = nil
	}
	if info.SupportedFeatures&whFeatureSupportsOnOff != 0 {
		sf |= waterheater.FeatureOnOff
	}
	if info.SupportedFeatures&whFeatureSupportsAway != 0 {
		sf |= waterheater.FeatureAwayMode
	}
	e.Attr.SupportedFeatures = &sf
}

func (e *esphomeWaterHeater) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrNativeCurrentTemperature = nil
		e.AttrNativeTargetTemperature = nil
		e.AttrCurrentOperation = nil
		e.AttrIsAwayModeOn = nil
		return
	}
	st := msg.(*pb.WaterHeaterStateResponse)
	if st.MissingState {
		e.applyState(nil, false)
		return
	}
	e.AttrNativeCurrentTemperature = finitePtr(st.CurrentTemperature)
	e.AttrNativeTargetTemperature = finitePtr(st.TargetTemperature)
	if m, ok := whModesToHA[st.Mode]; ok {
		e.AttrCurrentOperation = &m
	} else {
		e.AttrCurrentOperation = nil
	}
	e.AttrIsAwayModeOn = new(st.State&whStateFlagAway != 0)
}

func (e *esphomeWaterHeater) writeOnDeviceUpdate() bool { return false }

func (e *esphomeWaterHeater) AddedToHass(context.Context) error {
	e.esp.addedToHass()
	return nil
}

func (e *esphomeWaterHeater) SetTemperature(_ context.Context, kwargs *pyval.Dict) error {
	req := &pb.WaterHeaterCommandRequest{
		Key:      e.esp.currentKey(),
		DeviceId: e.esp.deviceID,
	}
	if kwargs != nil {
		if v, ok := kwargs.GetStr(waterheater.AttrTargetTemperature); ok && v != nil {
			t, _ := pyval.AsFloat(v)
			req.HasFields |= uint32(pb.WaterHeaterCommandHasField_WATER_HEATER_COMMAND_HAS_TARGET_TEMPERATURE)
			req.TargetTemperature = float32(t)
		}
	}
	return e.esp.sendCommand(req)
}

func (e *esphomeWaterHeater) SetOperationMode(_ context.Context, mode string) error {
	m, ok := haToWHModes[mode]
	if !ok {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Unsupported operation mode %q", mode)}
	}
	return e.esp.sendCommand(&pb.WaterHeaterCommandRequest{
		Key:       e.esp.currentKey(),
		DeviceId:  e.esp.deviceID,
		HasFields: uint32(pb.WaterHeaterCommandHasField_WATER_HEATER_COMMAND_HAS_MODE),
		Mode:      m,
	})
}

func (e *esphomeWaterHeater) TurnOn(context.Context) error {
	return e.esp.sendCommand(&pb.WaterHeaterCommandRequest{
		Key:       e.esp.currentKey(),
		DeviceId:  e.esp.deviceID,
		HasFields: uint32(pb.WaterHeaterCommandHasField_WATER_HEATER_COMMAND_HAS_ON_STATE),
		State:     whStateFlagOn,
	})
}

func (e *esphomeWaterHeater) TurnOff(context.Context) error {
	return e.esp.sendCommand(&pb.WaterHeaterCommandRequest{
		Key:       e.esp.currentKey(),
		DeviceId:  e.esp.deviceID,
		HasFields: uint32(pb.WaterHeaterCommandHasField_WATER_HEATER_COMMAND_HAS_ON_STATE),
		State:     0,
	})
}

func (e *esphomeWaterHeater) TurnAwayModeOn(context.Context) error {
	return e.esp.sendCommand(&pb.WaterHeaterCommandRequest{
		Key:       e.esp.currentKey(),
		DeviceId:  e.esp.deviceID,
		HasFields: uint32(pb.WaterHeaterCommandHasField_WATER_HEATER_COMMAND_HAS_AWAY_STATE),
		State:     whStateFlagAway,
	})
}

func (e *esphomeWaterHeater) TurnAwayModeOff(context.Context) error {
	return e.esp.sendCommand(&pb.WaterHeaterCommandRequest{
		Key:       e.esp.currentKey(),
		DeviceId:  e.esp.deviceID,
		HasFields: uint32(pb.WaterHeaterCommandHasField_WATER_HEATER_COMMAND_HAS_AWAY_STATE),
		State:     0,
	})
}
