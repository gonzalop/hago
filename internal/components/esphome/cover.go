package esphome

import (
	"context"
	"math"

	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

type esphomeCover struct {
	cover.Entity
	esp              *esphomeEntity
	supportsPosition bool
	supportsTilt     bool
}

func newCover(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeCover{}
	initEsphomeEntity(e, &e.esp, esp, rd, cover.Domain, info)
	return e
}

func (e *esphomeCover) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesCoverResponse)
	e.esp.rd.mu.RLock()
	av := e.esp.rd.APIVersion
	e.esp.rd.mu.RUnlock()

	e.supportsPosition = info.SupportsPosition
	e.supportsTilt = info.SupportsTilt

	flags := cover.FeatureOpen | cover.FeatureClose
	if apiVersionLessThan(av, 1, 8) || info.SupportsStop {
		flags |= cover.FeatureStop
	}
	if info.SupportsPosition {
		flags |= cover.FeatureSetPosition
	}
	if info.SupportsTilt {
		flags |= cover.FeatureOpenTilt | cover.FeatureCloseTilt | cover.FeatureSetTiltPosition
	}
	if info.SupportsStopTilt {
		flags |= cover.FeatureStopTilt
	}
	e.Attr.SupportedFeatures = &flags
	e.Attr.DeviceClass = entity.Set(tryParseDeviceClass(cover.DeviceClasses, info.DeviceClass))
	e.Attr.AssumedState = info.AssumedState
}

func (e *esphomeCover) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrIsClosed = nil
		e.AttrIsOpening = nil
		e.AttrIsClosing = nil
		e.AttrCurrentCoverPosition = nil
		e.AttrCurrentCoverTiltPosition = nil
		return
	}
	st := msg.(*pb.CoverStateResponse)
	e.esp.rd.mu.RLock()
	av := e.esp.rd.APIVersion
	e.esp.rd.mu.RUnlock()

	var closed bool
	if apiVersionLessThan(av, 1, 1) {
		//lint:ignore SA1019 legacy pre-1.1 cover state compat
		closed = st.LegacyState == pb.LegacyCoverState_LEGACY_COVER_STATE_CLOSED
	} else {
		closed = st.Position == 0.0
	}
	e.AttrIsClosed = &closed
	opening := st.CurrentOperation == pb.CoverOperation_COVER_OPERATION_IS_OPENING
	closing := st.CurrentOperation == pb.CoverOperation_COVER_OPERATION_IS_CLOSING
	e.AttrIsOpening = &opening
	e.AttrIsClosing = &closing

	if e.supportsPosition {
		e.AttrCurrentCoverPosition = int64(math.Round(float64(st.Position) * 100.0))
	} else {
		e.AttrCurrentCoverPosition = nil
	}
	if e.supportsTilt {
		e.AttrCurrentCoverTiltPosition = int64(math.Round(float64(st.Tilt) * 100.0))
	} else {
		e.AttrCurrentCoverTiltPosition = nil
	}
}

func (e *esphomeCover) writeOnDeviceUpdate() bool { return false }

func (e *esphomeCover) AddedToHass(context.Context) error {
	e.esp.addedToHass()
	return nil
}

func (e *esphomeCover) isLegacyCmd() bool {
	e.esp.rd.mu.RLock()
	av := e.esp.rd.APIVersion
	e.esp.rd.mu.RUnlock()
	return apiVersionLessThan(av, 1, 1)
}

func (e *esphomeCover) OpenCover(context.Context, *pyval.Dict) error {
	if e.isLegacyCmd() {
		return e.esp.sendCommand(&pb.CoverCommandRequest{
			Key: e.esp.key, DeviceId: e.esp.deviceID,
			//lint:ignore SA1019 legacy pre-1.1 cover command compat
			HasLegacyCommand: true,
			//lint:ignore SA1019 legacy pre-1.1 cover command compat
			LegacyCommand: pb.LegacyCoverCommand_LEGACY_COVER_COMMAND_OPEN,
		})
	}
	return e.esp.sendCommand(&pb.CoverCommandRequest{
		Key: e.esp.key, DeviceId: e.esp.deviceID, HasPosition: true, Position: 1.0,
	})
}

func (e *esphomeCover) CloseCover(context.Context, *pyval.Dict) error {
	if e.isLegacyCmd() {
		return e.esp.sendCommand(&pb.CoverCommandRequest{
			Key: e.esp.key, DeviceId: e.esp.deviceID,
			//lint:ignore SA1019 legacy pre-1.1 cover command compat
			HasLegacyCommand: true,
			//lint:ignore SA1019 legacy pre-1.1 cover command compat
			LegacyCommand: pb.LegacyCoverCommand_LEGACY_COVER_COMMAND_CLOSE,
		})
	}
	return e.esp.sendCommand(&pb.CoverCommandRequest{
		Key: e.esp.key, DeviceId: e.esp.deviceID, HasPosition: true, Position: 0.0,
	})
}

func (e *esphomeCover) StopCover(context.Context, *pyval.Dict) error {
	if e.isLegacyCmd() {
		return e.esp.sendCommand(&pb.CoverCommandRequest{
			Key: e.esp.key, DeviceId: e.esp.deviceID,
			//lint:ignore SA1019 legacy pre-1.1 cover command compat
			HasLegacyCommand: true,
			//lint:ignore SA1019 legacy pre-1.1 cover command compat
			LegacyCommand: pb.LegacyCoverCommand_LEGACY_COVER_COMMAND_STOP,
		})
	}
	return e.esp.sendCommand(&pb.CoverCommandRequest{
		Key: e.esp.key, DeviceId: e.esp.deviceID, Stop: true,
	})
}

func (e *esphomeCover) SetCoverPosition(_ context.Context, params *pyval.Dict) error {
	pos, _ := pyval.AsFloat(mustGet(params, cover.AttrPosition))
	return e.esp.sendCommand(&pb.CoverCommandRequest{
		Key: e.esp.key, DeviceId: e.esp.deviceID, HasPosition: true, Position: float32(pos / 100.0),
	})
}

func (e *esphomeCover) OpenCoverTilt(context.Context, *pyval.Dict) error {
	return e.esp.sendCommand(&pb.CoverCommandRequest{
		Key: e.esp.key, DeviceId: e.esp.deviceID, HasTilt: true, Tilt: 1.0,
	})
}

func (e *esphomeCover) CloseCoverTilt(context.Context, *pyval.Dict) error {
	return e.esp.sendCommand(&pb.CoverCommandRequest{
		Key: e.esp.key, DeviceId: e.esp.deviceID, HasTilt: true, Tilt: 0.0,
	})
}

func (e *esphomeCover) StopCoverTilt(context.Context, *pyval.Dict) error {
	return e.esp.sendCommand(&pb.CoverCommandRequest{
		Key: e.esp.key, DeviceId: e.esp.deviceID, StopTilt: true,
	})
}

func (e *esphomeCover) SetCoverTiltPosition(_ context.Context, params *pyval.Dict) error {
	tilt, _ := pyval.AsFloat(mustGet(params, cover.AttrTiltPosition))
	return e.esp.sendCommand(&pb.CoverCommandRequest{
		Key: e.esp.key, DeviceId: e.esp.deviceID, HasTilt: true, Tilt: float32(tilt / 100.0),
	})
}

func mustGet(d *pyval.Dict, key string) any {
	if d == nil {
		return nil
	}
	v, _ := d.GetStr(key)
	return v
}
