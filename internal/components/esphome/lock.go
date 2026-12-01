package esphome

import (
	"context"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

type esphomeLock struct {
	lock.Entity
	esp *esphomeEntity
}

func newLock(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeLock{}
	initEsphomeEntity(e, &e.esp, esp, rd, lock.Domain, info)
	return e
}

func (e *esphomeLock) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesLockResponse)
	e.Attr.AssumedState = info.AssumedState
	var flags int64
	if info.SupportsOpen {
		flags |= lock.FeatureOpen
	}
	e.Attr.SupportedFeatures = &flags
	if info.RequiresCode {
		cf := info.CodeFormat
		e.AttrCodeFormat = &cf
	} else {
		e.AttrCodeFormat = nil
	}
}

func (e *esphomeLock) applyState(msg proto.Message, hasState bool) {
	e.AttrIsLocked = nil
	e.AttrIsLocking = nil
	e.AttrIsUnlocking = nil
	e.AttrIsOpen = nil
	e.AttrIsOpening = nil
	e.AttrIsJammed = nil
	if !hasState {
		return
	}
	st := msg.(*pb.LockStateResponse)
	switch st.State {
	case pb.LockState_LOCK_STATE_LOCKED:
		e.AttrIsLocked = new(true)
	case pb.LockState_LOCK_STATE_UNLOCKED:
		e.AttrIsLocked = new(false)
	case pb.LockState_LOCK_STATE_LOCKING:
		e.AttrIsLocking = new(true)
	case pb.LockState_LOCK_STATE_UNLOCKING:
		e.AttrIsUnlocking = new(true)
	case pb.LockState_LOCK_STATE_OPEN:
		e.AttrIsOpen = new(true)
	case pb.LockState_LOCK_STATE_OPENING:
		e.AttrIsOpening = new(true)
	case pb.LockState_LOCK_STATE_JAMMED:
		e.AttrIsJammed = new(true)
	}
}

func (e *esphomeLock) writeOnDeviceUpdate() bool { return false }

func (e *esphomeLock) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

func (e *esphomeLock) Lock(context.Context, *pyval.Dict) error {
	return e.esp.sendCommand(&pb.LockCommandRequest{
		Key: e.esp.currentKey(), DeviceId: e.esp.deviceID, Command: pb.LockCommand_LOCK_LOCK,
	})
}

func (e *esphomeLock) Unlock(_ context.Context, params *pyval.Dict) error {
	req := &pb.LockCommandRequest{
		Key: e.esp.currentKey(), DeviceId: e.esp.deviceID, Command: pb.LockCommand_LOCK_UNLOCK,
	}
	if params != nil {
		if code, ok := params.GetStr(lock.AttrCode); ok && code != nil {
			req.HasCode = true
			req.Code = pyval.Str(code)
		}
	}
	return e.esp.sendCommand(req)
}

func (e *esphomeLock) Open(context.Context, *pyval.Dict) error {
	return e.esp.sendCommand(&pb.LockCommandRequest{
		Key: e.esp.currentKey(), DeviceId: e.esp.deviceID, Command: pb.LockCommand_LOCK_OPEN,
	})
}
