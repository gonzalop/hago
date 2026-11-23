package esphome

import (
	"context"
	"slices"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

type esphomeEvent struct {
	event.Entity
	esp   *esphomeEntity
	added bool
}

func newEvent(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeEvent{}
	initEsphomeEntity(e, &e.esp, esp, rd, event.Domain, info)
	return e
}

func (e *esphomeEvent) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesEventResponse)
	if len(info.EventTypes) > 0 {
		e.AttrEventTypes = append([]string(nil), info.EventTypes...)
	} else {
		e.AttrEventTypes = nil
	}
	if slices.Contains(event.DeviceClasses, info.DeviceClass) {
		dc := info.DeviceClass
		e.Attr.DeviceClass = entity.Set(&dc)
	} else {
		e.Attr.DeviceClass = entity.Set[*string](nil)
	}
}

func (e *esphomeEvent) applyState(msg proto.Message, hasState bool) {
	// Events are momentary: ignore cached/missing state during setup/add and only
	// trigger on live state pushes after AddedToHass.
	if !e.added || !hasState {
		return
	}
	st := msg.(*pb.EventResponse)
	if st.EventType == "" {
		return
	}
	_ = e.TriggerEvent(st.EventType, nil)
}

func (e *esphomeEvent) writeOnDeviceUpdate() bool { return true }

func (e *esphomeEvent) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	e.Mutate(func() { e.added = true })
	return nil
}
