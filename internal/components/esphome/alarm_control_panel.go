package esphome

import (
	"context"

	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

// ESPHome AlarmControlPanelEntityFeature bit values (aioesphomeapi).
const (
	esphomeAlarmFeatureArmHome         uint32 = 1 << 0
	esphomeAlarmFeatureArmAway         uint32 = 1 << 1
	esphomeAlarmFeatureArmNight        uint32 = 1 << 2
	esphomeAlarmFeatureTrigger         uint32 = 1 << 3
	esphomeAlarmFeatureArmCustomBypass uint32 = 1 << 4
	esphomeAlarmFeatureArmVacation     uint32 = 1 << 5
)

var alarmFeatureMap = []struct {
	espBit uint32
	haBit  int64
}{
	{esphomeAlarmFeatureArmHome, alarmcontrolpanel.FeatureArmHome},
	{esphomeAlarmFeatureArmAway, alarmcontrolpanel.FeatureArmAway},
	{esphomeAlarmFeatureArmNight, alarmcontrolpanel.FeatureArmNight},
	{esphomeAlarmFeatureTrigger, alarmcontrolpanel.FeatureTrigger},
	{esphomeAlarmFeatureArmCustomBypass, alarmcontrolpanel.FeatureArmCustomBypass},
	{esphomeAlarmFeatureArmVacation, alarmcontrolpanel.FeatureArmVacation},
}

type esphomeAlarmControlPanel struct {
	alarmcontrolpanel.Entity
	esp *esphomeEntity
}

func newAlarmControlPanel(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeAlarmControlPanel{}
	initEsphomeEntity(e, &e.esp, esp, rd, alarmcontrolpanel.Domain, info)
	return e
}

func (e *esphomeAlarmControlPanel) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesAlarmControlPanelResponse)
	var flags int64
	for _, m := range alarmFeatureMap {
		if info.SupportedFeatures&m.espBit != 0 {
			flags |= m.haBit
		}
	}
	e.Attr.SupportedFeatures = &flags
	if info.RequiresCode {
		cf := alarmcontrolpanel.CodeFormatNumber
		e.AttrCodeFormat = &cf
	} else {
		e.AttrCodeFormat = nil
	}
	e.AttrCodeArmRequired = entity.Set(info.RequiresCodeToArm)
}

func (e *esphomeAlarmControlPanel) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrAlarmState = nil
		return
	}
	st := msg.(*pb.AlarmControlPanelStateResponse)
	mapped, ok := mapAlarmState(st.State)
	if !ok {
		e.AttrAlarmState = nil
		return
	}
	e.AttrAlarmState = &mapped
}

func mapAlarmState(s pb.AlarmControlPanelState) (string, bool) {
	switch s {
	case pb.AlarmControlPanelState_ALARM_STATE_DISARMED:
		return alarmcontrolpanel.StateDisarmed, true
	case pb.AlarmControlPanelState_ALARM_STATE_ARMED_HOME:
		return alarmcontrolpanel.StateArmedHome, true
	case pb.AlarmControlPanelState_ALARM_STATE_ARMED_AWAY:
		return alarmcontrolpanel.StateArmedAway, true
	case pb.AlarmControlPanelState_ALARM_STATE_ARMED_NIGHT:
		return alarmcontrolpanel.StateArmedNight, true
	case pb.AlarmControlPanelState_ALARM_STATE_ARMED_VACATION:
		return alarmcontrolpanel.StateArmedVacation, true
	case pb.AlarmControlPanelState_ALARM_STATE_ARMED_CUSTOM_BYPASS:
		return alarmcontrolpanel.StateArmedCustomBypass, true
	case pb.AlarmControlPanelState_ALARM_STATE_PENDING:
		return alarmcontrolpanel.StatePending, true
	case pb.AlarmControlPanelState_ALARM_STATE_ARMING:
		return alarmcontrolpanel.StateArming, true
	case pb.AlarmControlPanelState_ALARM_STATE_DISARMING:
		return alarmcontrolpanel.StateDisarming, true
	case pb.AlarmControlPanelState_ALARM_STATE_TRIGGERED:
		return alarmcontrolpanel.StateTriggered, true
	default:
		return "", false
	}
}

func (e *esphomeAlarmControlPanel) writeOnDeviceUpdate() bool { return false }

func (e *esphomeAlarmControlPanel) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.esp.addedToHass()
	return nil
}

func (e *esphomeAlarmControlPanel) sendAlarmCommand(cmd pb.AlarmControlPanelStateCommand, code *string) error {
	var codeStr string
	if code != nil {
		codeStr = *code
	}
	return e.esp.sendCommand(&pb.AlarmControlPanelCommandRequest{
		Key:      e.esp.currentKey(),
		Command:  cmd,
		Code:     codeStr,
		DeviceId: e.esp.deviceID,
	})
}

func (e *esphomeAlarmControlPanel) AlarmDisarm(_ context.Context, code *string) error {
	return e.sendAlarmCommand(pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_DISARM, code)
}

func (e *esphomeAlarmControlPanel) AlarmArmHome(_ context.Context, code *string) error {
	return e.sendAlarmCommand(pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_HOME, code)
}

func (e *esphomeAlarmControlPanel) AlarmArmAway(_ context.Context, code *string) error {
	return e.sendAlarmCommand(pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_AWAY, code)
}

func (e *esphomeAlarmControlPanel) AlarmArmNight(_ context.Context, code *string) error {
	return e.sendAlarmCommand(pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_NIGHT, code)
}

func (e *esphomeAlarmControlPanel) AlarmArmVacation(_ context.Context, code *string) error {
	return e.sendAlarmCommand(pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_VACATION, code)
}

func (e *esphomeAlarmControlPanel) AlarmArmCustomBypass(_ context.Context, code *string) error {
	return e.sendAlarmCommand(pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_ARM_CUSTOM_BYPASS, code)
}

func (e *esphomeAlarmControlPanel) AlarmTrigger(_ context.Context, code *string) error {
	return e.sendAlarmCommand(pb.AlarmControlPanelStateCommand_ALARM_CONTROL_PANEL_TRIGGER, code)
}
