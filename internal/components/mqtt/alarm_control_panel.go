package mqtt

// This file is HA's components/mqtt/alarm_control_panel.py.

import (
	"context"
	"fmt"
	"slices"
	"unicode"

	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

var (
	alarmControlPanelFeatures = map[string]int64{
		"arm_home":          alarmcontrolpanel.FeatureArmHome,
		"arm_away":          alarmcontrolpanel.FeatureArmAway,
		"arm_night":         alarmcontrolpanel.FeatureArmNight,
		"arm_vacation":      alarmcontrolpanel.FeatureArmVacation,
		"arm_custom_bypass": alarmcontrolpanel.FeatureArmCustomBypass,
		"trigger":           alarmcontrolpanel.FeatureTrigger,
	}
	alarmControlPanelFeatureKeys = []any{"arm_home", "arm_away", "arm_night", "arm_vacation", "arm_custom_bypass", "trigger"}
	validAlarmStates             = []string{
		alarmcontrolpanel.StateDisarmed,
		alarmcontrolpanel.StateArmedHome,
		alarmcontrolpanel.StateArmedAway,
		alarmcontrolpanel.StateArmedNight,
		alarmcontrolpanel.StateArmedVacation,
		alarmcontrolpanel.StateArmedCustomBypass,
		alarmcontrolpanel.StatePending,
		alarmcontrolpanel.StateArming,
		alarmcontrolpanel.StateDisarming,
		alarmcontrolpanel.StateTriggered,
	}
)

// alarmControlPanel are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) alarmControlPanel() (yaml, discovery schema.Validator) {
	fields := append(append(baseFields(),
		f(def("supported_features", pyval.NewList(alarmControlPanelFeatureKeys...)), schema.ListOf(schema.In(alarmControlPanelFeatureKeys...))),
		f(optional("code"), str),
		f(def("code_arm_required", true), schema.Boolean),
		f(def("code_disarm_required", true), schema.Boolean),
		f(def("code_trigger_required", true), schema.Boolean),
		f(def("command_template", "{{action}}"), templateV(s.env)),
		f(schema.Required("command_topic"), validPublishTopic),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("payload_arm_away", "ARM_AWAY"), str),
		f(def("payload_arm_home", "ARM_HOME"), str),
		f(def("payload_arm_night", "ARM_NIGHT"), str),
		f(def("payload_arm_vacation", "ARM_VACATION"), str),
		f(def("payload_arm_custom_bypass", "ARM_CUSTOM_BYPASS"), str),
		f(def("payload_disarm", "DISARM"), str),
		f(def("payload_trigger", "TRIGGER"), str),
		f(def("retain", false), schema.Boolean),
		f(schema.Required("state_topic"), validSubscribeTopic),
		f(optional("value_template"), templateV(s.env)),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

type mqttAlarm struct {
	alarmcontrolpanel.Entity
	mqttEntity

	cmd *commandTemplate
	tpl *valueTemplate
}

func newAlarmControlPanel(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	a := &mqttAlarm{}
	a.init(a, m, alarmcontrolpanel.Domain, "MQTT Alarm", conf, entry, disc, []string{
		alarmcontrolpanel.AttrChangedBy,
		alarmcontrolpanel.AttrCodeArmRequired,
		alarmcontrolpanel.AttrCodeFormat,
	})
	return a
}

func (a *mqttAlarm) setupFromConfig(conf *pyval.Dict) {
	a.tpl = a.newValueTemplate(conf, "value_template", nil)
	a.cmd = a.newCommandTemplate(conf, "command_template")
	var sf int64
	if a.Attr.SupportedFeatures != nil {
		sf = *a.Attr.SupportedFeatures
	}
	if feats, ok := conf.GetStr("supported_features"); ok {
		if l, ok := feats.(*pyval.List); ok {
			for _, it := range l.Items {
				sf |= alarmControlPanelFeatures[pyval.Str(it)]
			}
		}
	}
	a.Attr.SupportedFeatures = &sf
	if code, ok := conf.GetStr("code"); !ok || code == nil {
		a.AttrCodeFormat = nil
	} else if s := pyval.Str(code); s == "REMOTE_CODE" || isPythonDigits(s) {
		cf := alarmcontrolpanel.CodeFormatNumber
		a.AttrCodeFormat = &cf
	} else {
		cf := alarmcontrolpanel.CodeFormatText
		a.AttrCodeFormat = &cf
	}
	a.AttrCodeArmRequired = entity.Set(boolOr(conf, "code_arm_required", true))
}

// shortcut: unicode.IsDigit matches category Nd only; Python's str.isdigit also accepts superscripts and other Unicode digits.
func isPythonDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func (a *mqttAlarm) messageReceived(msg receiveMessage) error {
	p, err := a.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyval.Str(pyPayload(p))
	if trimSpace(payload) == "" {
		a.m.log.Debug(fmt.Sprintf("Ignoring empty payload '%s' after rendering for topic %s", payload, msg.Topic))
		return nil
	}
	if payload == payloadNone {
		a.AttrAlarmState = nil
		return nil
	}
	if !slices.Contains(validAlarmStates, payload) {
		a.m.log.Warn(fmt.Sprintf("Received unexpected payload: %s", pyval.Str(pyPayload(msg.Payload))))
		return nil
	}
	a.AttrAlarmState = &payload
	return nil
}

func (a *mqttAlarm) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	a.addSubscription(out, "state_topic", a.messageReceived, func() any { return strOrNil(a.AttrAlarmState) })
	return out
}

func (a *mqttAlarm) AlarmDisarm(ctx context.Context, code *string) error {
	return a.command(ctx, "code_disarm_required", "payload_disarm", "disarming", code)
}

func (a *mqttAlarm) AlarmArmHome(ctx context.Context, code *string) error {
	return a.command(ctx, "code_arm_required", "payload_arm_home", "arming home", code)
}

func (a *mqttAlarm) AlarmArmAway(ctx context.Context, code *string) error {
	return a.command(ctx, "code_arm_required", "payload_arm_away", "arming away", code)
}

func (a *mqttAlarm) AlarmArmNight(ctx context.Context, code *string) error {
	return a.command(ctx, "code_arm_required", "payload_arm_night", "arming night", code)
}

func (a *mqttAlarm) AlarmArmVacation(ctx context.Context, code *string) error {
	return a.command(ctx, "code_arm_required", "payload_arm_vacation", "arming vacation", code)
}

func (a *mqttAlarm) AlarmArmCustomBypass(ctx context.Context, code *string) error {
	return a.command(ctx, "code_arm_required", "payload_arm_custom_bypass", "arming custom bypass", code)
}

func (a *mqttAlarm) AlarmTrigger(ctx context.Context, code *string) error {
	return a.command(ctx, "code_trigger_required", "payload_trigger", "triggering", code)
}

func (a *mqttAlarm) command(ctx context.Context, reqKey, payloadKey, state string, code *string) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	a.Mutate(func() { conf, cmd = a.conf, a.cmd })
	if boolOr(conf, reqKey, true) && !a.validateCode(conf, code, state) {
		return nil
	}
	action := getStr(conf, payloadKey, "")
	payload, err := cmd.renderVars(nil, map[string]any{"action": action, "code": strOrNil(code)})
	if err != nil {
		return err
	}
	return a.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload)
}

func (a *mqttAlarm) validateCode(conf *pyval.Dict, code *string, state string) bool {
	v, ok := conf.GetStr("code")
	if !ok || v == nil {
		return true
	}
	confCode := pyval.Str(v)
	if code != nil && (*code == confCode || ((confCode == "REMOTE_CODE" || confCode == "REMOTE_CODE_TEXT") && *code != "")) {
		return true
	}
	a.m.log.Warn(fmt.Sprintf("Wrong code entered for %s", state))
	return false
}

// Available implements entity.Entity.
func (a *mqttAlarm) Available() bool { return a.available() }

func (a *mqttAlarm) PrepareToAddToHass(context.Context) error {
	a.prepareToAdd()
	return nil
}

func (a *mqttAlarm) AddedToHass(ctx context.Context) error {
	if err := a.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	a.addedToHass()
	return nil
}

func (a *mqttAlarm) WillRemoveFromHass(context.Context) { a.willRemove() }

func (a *mqttAlarm) RemovedFromRegistry(ctx context.Context) { a.removedFromRegistry(ctx) }
