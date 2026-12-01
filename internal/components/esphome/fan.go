package esphome

import (
	"context"
	"math"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

//lint:ignore SA1019 legacy fan speed list compat
var orderedNamedFanSpeeds = []pb.FanSpeed{
	pb.FanSpeed_FAN_SPEED_LOW,
	pb.FanSpeed_FAN_SPEED_MEDIUM,
	pb.FanSpeed_FAN_SPEED_HIGH,
}

type esphomeFan struct {
	fan.Entity
	esp                 *esphomeEntity
	supportsSpeedLevels bool
	speedCount          int64
	attrIsOn            *bool
}

func newFan(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeFan{}
	initEsphomeEntity(e, &e.esp, esp, rd, fan.Domain, info)
	return e
}

func (e *esphomeFan) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesFanResponse)
	e.esp.rd.mu.RLock()
	av := e.esp.rd.APIVersion
	e.esp.rd.mu.RUnlock()

	supportsSpeedLevels := av.Major == 0 || (av.Major == 1 && av.Minor > 3) || av.Major > 1
	e.supportsSpeedLevels = supportsSpeedLevels

	flags := fan.FeatureTurnOff | fan.FeatureTurnOn
	if info.SupportsOscillation {
		flags |= fan.FeatureOscillate
	}
	if info.SupportsSpeed {
		flags |= fan.FeatureSetSpeed
	}
	if info.SupportsDirection {
		flags |= fan.FeatureDirection
	}
	if len(info.SupportedPresetModes) > 0 {
		flags |= fan.FeaturePresetMode
		e.AttrPresetModes = append([]string(nil), info.SupportedPresetModes...)
	} else {
		e.AttrPresetModes = nil
	}
	e.Attr.SupportedFeatures = &flags

	if !supportsSpeedLevels {
		e.speedCount = int64(len(orderedNamedFanSpeeds))
	} else {
		e.speedCount = int64(info.SupportedSpeedCount)
	}
	e.AttrSpeedCount = e.speedCount
}

func (e *esphomeFan) SpeedCount() int64 {
	if e.speedCount > 0 {
		return e.speedCount
	}
	return e.Entity.SpeedCount()
}

func (e *esphomeFan) IsOn() *bool { return e.attrIsOn }

func (e *esphomeFan) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.attrIsOn = nil
		e.AttrPercentage = nil
		e.AttrOscillating = nil
		e.AttrCurrentDirection = nil
		e.AttrPresetMode = nil
		return
	}
	st := msg.(*pb.FanStateResponse)
	e.attrIsOn = new(st.State)
	e.AttrOscillating = new(st.Oscillating)
	dir := fan.DirectionForward
	if st.Direction == pb.FanDirection_FAN_DIRECTION_REVERSE {
		dir = fan.DirectionReverse
	}
	e.AttrCurrentDirection = &dir
	e.AttrPresetMode = optStrPtr(st.PresetMode)

	var pct int64
	if !e.supportsSpeedLevels {
		for idx, s := range orderedNamedFanSpeeds {
			//lint:ignore SA1019 legacy fan speed compat
			if st.Speed == s {
				pct = int64((idx + 1) * 100 / len(orderedNamedFanSpeeds))
				break
			}
		}
	} else if st.SpeedLevel > 0 && e.speedCount > 0 {
		pct = int64(color.ScaleRangedValueToIntRange([2]float64{1, float64(e.speedCount)}, [2]float64{1, 100}, float64(st.SpeedLevel)))
	}
	e.AttrPercentage = &pct
}

func (e *esphomeFan) writeOnDeviceUpdate() bool { return false }

func (e *esphomeFan) AddedToHass(context.Context) error {
	e.esp.addedToHass()
	return nil
}

func (e *esphomeFan) setPercentageAndPreset(pct *int64, preset *string) error {
	if pct != nil && *pct == 0 {
		return e.TurnOff(context.Background(), nil)
	}
	var (
		key                 uint32
		supportsSpeedLevels bool
		count               int64
	)
	e.Mutate(func() {
		key = e.esp.key
		supportsSpeedLevels = e.supportsSpeedLevels
		count = e.SpeedCount()
	})
	req := &pb.FanCommandRequest{
		Key:      key,
		DeviceId: e.esp.deviceID,
		HasState: true,
		State:    true,
	}
	if pct != nil {
		if supportsSpeedLevels {
			if count <= 0 {
				count = 100
			}
			lvl := int32(math.Ceil(color.ScaleToRangedValue([2]float64{1, 100}, [2]float64{1, float64(count)}, float64(*pct))))
			req.HasSpeedLevel = true
			req.SpeedLevel = lvl
		} else {
			idx := color.ScaleRangedValueToIntRange([2]float64{1, 100}, [2]float64{1, float64(len(orderedNamedFanSpeeds))}, float64(*pct)) - 1
			idx = max(0, min(len(orderedNamedFanSpeeds)-1, idx))
			//lint:ignore SA1019 legacy fan speed compat
			req.HasSpeed = true
			//lint:ignore SA1019 legacy fan speed compat
			req.Speed = orderedNamedFanSpeeds[idx]
		}
	}
	if preset != nil {
		req.HasPresetMode = true
		req.PresetMode = *preset
	}
	return e.esp.sendCommand(req)
}

func (e *esphomeFan) SetPercentage(_ context.Context, pct int64) error {
	return e.setPercentageAndPreset(&pct, nil)
}

func (e *esphomeFan) TurnOn(_ context.Context, params *pyval.Dict) error {
	var pct *int64
	var preset *string
	if params != nil {
		if v, ok := params.GetStr(fan.AttrPercentage); ok && v != nil {
			f, _ := pyval.AsFloat(v)
			n := int64(f)
			pct = &n
		}
		if v, ok := params.GetStr(fan.AttrPresetMode); ok && v != nil {
			s := pyval.Str(v)
			preset = &s
		}
	}
	return e.setPercentageAndPreset(pct, preset)
}

func (e *esphomeFan) TurnOff(context.Context, *pyval.Dict) error {
	return e.esp.sendCommand(&pb.FanCommandRequest{
		Key:      e.esp.currentKey(),
		DeviceId: e.esp.deviceID,
		HasState: true,
		State:    false,
	})
}

func (e *esphomeFan) Oscillate(_ context.Context, oscillating bool) error {
	return e.esp.sendCommand(&pb.FanCommandRequest{
		Key:            e.esp.currentKey(),
		DeviceId:       e.esp.deviceID,
		HasOscillating: true,
		Oscillating:    oscillating,
	})
}

func (e *esphomeFan) SetDirection(_ context.Context, direction string) error {
	d := pb.FanDirection_FAN_DIRECTION_FORWARD
	if direction == fan.DirectionReverse {
		d = pb.FanDirection_FAN_DIRECTION_REVERSE
	}
	return e.esp.sendCommand(&pb.FanCommandRequest{
		Key:          e.esp.currentKey(),
		DeviceId:     e.esp.deviceID,
		HasDirection: true,
		Direction:    d,
	})
}

func (e *esphomeFan) SetPresetMode(_ context.Context, mode string) error {
	return e.esp.sendCommand(&pb.FanCommandRequest{
		Key:           e.esp.currentKey(),
		DeviceId:      e.esp.deviceID,
		HasPresetMode: true,
		PresetMode:    mode,
	})
}
