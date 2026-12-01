package esphome

import (
	"context"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

// shortcut: AssistPipelineSelect / VAD / wake-word selects are not ported.
type esphomeSelect struct {
	selectcomp.Entity
	esp *esphomeEntity
}

func newSelect(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeSelect{}
	initEsphomeEntity(e, &e.esp, esp, rd, selectcomp.Domain, info)
	return e
}

func (e *esphomeSelect) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesSelectResponse)
	opts := make([]string, len(info.Options))
	copy(opts, info.Options)
	e.AttrOptions = opts
}

func (e *esphomeSelect) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrCurrentOption = nil
		return
	}
	st := msg.(*pb.SelectStateResponse)
	if st.MissingState {
		e.AttrCurrentOption = nil
		return
	}
	v := st.State
	e.AttrCurrentOption = &v
}

func (e *esphomeSelect) writeOnDeviceUpdate() bool { return false }

func (e *esphomeSelect) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

func (e *esphomeSelect) SelectOption(_ context.Context, option string) error {
	return e.esp.sendCommand(&pb.SelectCommandRequest{
		Key:      e.esp.currentKey(),
		State:    option,
		DeviceId: e.esp.deviceID,
	})
}
