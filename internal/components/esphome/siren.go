package esphome

import (
	"context"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/siren"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

type esphomeSiren struct {
	siren.Entity
	esp *esphomeEntity
}

func newSiren(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeSiren{}
	initEsphomeEntity(e, &e.esp, esp, rd, siren.Domain, info)
	return e
}

func (e *esphomeSiren) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesSirenResponse)
	flags := siren.FeatureTurnOn | siren.FeatureTurnOff
	if len(info.Tones) > 0 {
		flags |= siren.FeatureTones
		items := make([]any, 0, len(info.Tones))
		for _, t := range info.Tones {
			items = append(items, t)
		}
		e.AttrAvailableTones = entity.Set[any](pyval.NewList(items...))
	} else {
		e.AttrAvailableTones = entity.Opt[any]{}
	}
	if info.SupportsVolume {
		flags |= siren.FeatureVolumeSet
	}
	if info.SupportsDuration {
		flags |= siren.FeatureDuration
	}
	e.Attr.SupportedFeatures = &flags
}

func (e *esphomeSiren) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrIsOn = nil
		return
	}
	st := msg.(*pb.SirenStateResponse)
	e.AttrIsOn = new(st.State)
}

func (e *esphomeSiren) writeOnDeviceUpdate() bool { return false }

func (e *esphomeSiren) AddedToHass(context.Context) error {
	e.esp.addedToHass()
	return nil
}

func (e *esphomeSiren) TurnOn(_ context.Context, params *pyval.Dict) error {
	req := &pb.SirenCommandRequest{
		Key:      e.esp.currentKey(),
		HasState: true,
		State:    true,
		DeviceId: e.esp.deviceID,
	}
	if params != nil {
		if v, ok := params.GetStr(siren.AttrTone); ok && v != nil {
			if tone, ok := pyval.AsStr(v); ok {
				req.HasTone = true
				req.Tone = tone
			}
		}
		if v, ok := params.Get(siren.AttrDuration); ok {
			if f, ok := pyval.AsFloat(v); ok {
				req.HasDuration = true
				req.Duration = uint32(f)
			}
		}
		if v, ok := params.Get(siren.AttrVolumeLevel); ok {
			if f, ok := pyval.AsFloat(v); ok {
				req.HasVolume = true
				req.Volume = float32(f)
			}
		}
	}
	return e.esp.sendCommand(req)
}

func (e *esphomeSiren) TurnOff(context.Context, *pyval.Dict) error {
	return e.esp.sendCommand(&pb.SirenCommandRequest{
		Key:      e.esp.currentKey(),
		HasState: true,
		State:    false,
		DeviceId: e.esp.deviceID,
	})
}
