package mqtt

// This file is HA's components/mqtt/vacuum.py.

import (
	"context"
	"fmt"
	"slices"

	"github.com/gonzalop/hago/internal/components/vacuum"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

var validVacuumStates = map[string]string{
	"idle":      vacuum.ActivityIdle,
	"docked":    vacuum.ActivityDocked,
	"error":     vacuum.ActivityError,
	"paused":    vacuum.ActivityPaused,
	"returning": vacuum.ActivityReturning,
	"cleaning":  vacuum.ActivityCleaning,
}

var vacuumServiceStrings = []string{
	"start", "pause", "stop", "return_home", "fan_speed", "status", "send_command", "locate", "clean_spot",
}

var vacuumStringToFeature = map[string]int64{
	"start":        vacuum.FeatureStart,
	"pause":        vacuum.FeaturePause,
	"stop":         vacuum.FeatureStop,
	"return_home":  vacuum.FeatureReturnHome,
	"fan_speed":    vacuum.FeatureFanSpeed,
	"status":       vacuum.FeatureStatus,
	"send_command": vacuum.FeatureSendCommand,
	"locate":       vacuum.FeatureLocate,
	"clean_spot":   vacuum.FeatureCleanSpot,
}

var vacuumFeaturePayloadKey = map[int64]string{
	vacuum.FeatureStart:      "payload_start",
	vacuum.FeatureStop:       "payload_stop",
	vacuum.FeaturePause:      "payload_pause",
	vacuum.FeatureCleanSpot:  "payload_clean_spot",
	vacuum.FeatureLocate:     "payload_locate",
	vacuum.FeatureReturnHome: "payload_return_to_base",
}

var mqttVacuumBlocked = []string{vacuum.AttrFanSpeed}

// vacuumPlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) vacuumPlatform() (yaml, discovery schema.Validator) {
	tpl := templateV(s.env)
	defaultFeatures := strs([]any{"start", "stop", "return_home", "clean_spot"})
	fields := append(append(baseFields(),
		f(optional("clean_segments_command_topic"), validPublishTopic),
		f(optional("clean_segments_command_template"), tpl),
		f(def("fan_speed_list", pyval.NewList()), schema.All(schema.EnsureList, schema.ListOf(str))),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("payload_clean_spot", "clean_spot"), str),
		f(def("payload_locate", "locate"), str),
		f(def("payload_return_to_base", "return_to_base"), str),
		f(def("payload_start", "start"), str),
		f(def("payload_pause", "pause"), str),
		f(def("payload_stop", "stop"), str),
		f(optional("send_command_topic"), validPublishTopic),
		f(optional("set_fan_speed_topic"), validPublishTopic),
		f(optional("state_topic"), validSubscribeTopic),
		f(def("supported_features", defaultFeatures), schema.All(schema.EnsureList, schema.ListOf(schema.InStr(vacuumServiceStrings...)))),
		f(optional("command_topic"), validPublishTopic),
		f(def("retain", false), schema.Boolean),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields, validateVacuumCleanArea)
}

func validateVacuumCleanArea(v any) (any, error) {
	d := v.(*pyval.Dict)
	if _, ok := d.GetStr("clean_segments_command_topic"); !ok {
		return v, nil
	}
	if u, _ := d.GetStr("unique_id"); !pyval.Truthy(u) {
		return nil, schema.Errorf("Option `clean_segments_command_topic` requires `unique_id` to be configured")
	}
	return v, nil
}

// mqttVacuum is MqttStateVacuum.
type mqttVacuum struct {
	vacuum.Entity
	mqttEntity

	stateAttrs         *pyval.Dict
	segments           []vacuum.Segment
	commandTopic       string
	setFanSpeedTopic   string
	sendCommandTopic   string
	cleanSegmentsTopic string
	cleanSegmentsTpl   *commandTemplate
	payloads           map[string]string
}

func newVacuum(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	v := &mqttVacuum{stateAttrs: pyval.NewDict()}
	v.init(v, m, vacuum.Domain, "MQTT State Vacuum", conf, entry, disc, mqttVacuumBlocked)
	return v
}

// setupFromConfig is MqttStateVacuum._setup_from_config.
func (v *mqttVacuum) setupFromConfig(conf *pyval.Dict) {
	sf := vacuum.FeatureState
	if list, ok := conf.GetStr("supported_features"); ok {
		for _, it := range list.(*pyval.List).Items {
			sf |= vacuumStringToFeature[pyval.Str(it)]
		}
	}
	if hasKey(conf, "clean_segments_command_topic") && v.Attr.SupportedFeatures != nil && *v.Attr.SupportedFeatures&vacuum.FeatureCleanArea != 0 {
		sf |= vacuum.FeatureCleanArea
	}
	v.Attr.SupportedFeatures = &sf

	v.cleanSegmentsTopic = getStr(conf, "clean_segments_command_topic", "")
	v.cleanSegmentsTpl = v.newCommandTemplate(conf, "clean_segments_command_template")
	v.AttrFanSpeedList = listStrs(must(conf.GetStr("fan_speed_list")))
	v.commandTopic = getStr(conf, "command_topic", "")
	v.setFanSpeedTopic = getStr(conf, "set_fan_speed_topic", "")
	v.sendCommandTopic = getStr(conf, "send_command_topic", "")

	v.payloads = map[string]string{}
	for _, k := range vacuumFeaturePayloadKey {
		v.payloads[k] = getStr(conf, k, "")
	}
}

// stateMessageReceived is MqttStateVacuum._state_message_received.
func (v *mqttVacuum) stateMessageReceived(msg receiveMessage) error {
	var raw []byte
	switch p := msg.Payload.(type) {
	case string:
		raw = []byte(p)
	case pyval.Bytes:
		raw = p
	}
	j, err := pyval.FromJSON(raw)
	payload, ok := j.(*pyval.Dict)
	if err != nil || !ok {
		// json_loads_object's ValueError escapes the callback.
		// shortcut: the message without the traceback.
		v.m.log.Error(fmt.Sprintf("Exception in _state_message_received when handling msg on '%s': '%s'",
			msg.Topic, pyval.Str(pyPayload(msg.Payload))))
		return nil
	}

	if st, hasState := payload.GetStr("state"); hasState {
		if st == nil {
			v.AttrActivity = nil
			payload.Delete("state")
		} else if s, ok := st.(string); ok {
			if act, ok := validVacuumStates[s]; ok {
				v.AttrActivity = &act
				payload.Delete("state")
			}
		}
	}

	segRaw, hasSeg := payload.GetStr("segments")
	if hasSeg {
		payload.Delete("segments")
	}
	if segDict, ok := segRaw.(*pyval.Dict); ok && segDict.Len() > 0 && v.cleanSegmentsTopic != "" {
		segs := make([]vacuum.Segment, 0, segDict.Len())
		for i := range segDict.Len() {
			k, val := segDict.At(i)
			segs = append(segs, vacuum.Segment{ID: pyval.Str(k), Name: pyval.Str(val)})
		}
		v.segments = segs
		sf := *v.Attr.SupportedFeatures | vacuum.FeatureCleanArea
		v.Attr.SupportedFeatures = &sf
		if lastSeen, err := v.LastSeenSegments(); err == nil && lastSeen != nil && !segmentsEqual(lastSeen, segs) {
			_ = v.CreateSegmentsIssue()
		}
	}

	for i := range payload.Len() {
		k, val := payload.At(i)
		_ = v.stateAttrs.Set(k, val)
	}
	if fs, ok := v.stateAttrs.GetStr(vacuum.AttrFanSpeed); ok {
		v.AttrFanSpeed = fs
	} else {
		v.AttrFanSpeed = int64(0)
	}
	return nil
}

func segmentsEqual(a, b []vacuum.Segment) bool {
	if len(a) != len(b) {
		return false
	}
	am := make(map[string]vacuum.Segment, len(a))
	for _, s := range a {
		am[s.ID] = s
	}
	for _, s := range b {
		got, ok := am[s.ID]
		if !ok || got.Name != s.Name || !ptrStrEq(got.Group, s.Group) {
			return false
		}
	}
	return true
}

func ptrStrEq(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// prepareSubscribeTopics is MqttStateVacuum._prepare_subscribe_topics.
func (v *mqttVacuum) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	v.addSubscription(out, "state_topic", v.stateMessageReceived, func() any {
		return pyval.NewList(v.AttrFanSpeed, pyval.Ptr(v.AttrActivity))
	})
	return out
}

func (v *mqttVacuum) publishFeatureCommand(ctx context.Context, feature int64) error {
	var topic, payload string
	v.Mutate(func() {
		topic = v.commandTopic
		payload = v.payloads[vacuumFeaturePayloadKey[feature]]
	})
	if topic == "" {
		return nil
	}
	if err := v.publishWithConfig(ctx, topic, payload); err != nil {
		return err
	}
	entity.WriteState(v)
	return nil
}

// Start is async_start.
func (v *mqttVacuum) Start(ctx context.Context) error {
	return v.publishFeatureCommand(ctx, vacuum.FeatureStart)
}

// Pause is async_pause.
func (v *mqttVacuum) Pause(ctx context.Context) error {
	return v.publishFeatureCommand(ctx, vacuum.FeaturePause)
}

// Stop is async_stop.
func (v *mqttVacuum) Stop(ctx context.Context) error {
	return v.publishFeatureCommand(ctx, vacuum.FeatureStop)
}

// ReturnToBase is async_return_to_base.
func (v *mqttVacuum) ReturnToBase(ctx context.Context) error {
	return v.publishFeatureCommand(ctx, vacuum.FeatureReturnHome)
}

// CleanSpot is async_clean_spot.
func (v *mqttVacuum) CleanSpot(ctx context.Context) error {
	return v.publishFeatureCommand(ctx, vacuum.FeatureCleanSpot)
}

// Locate is async_locate.
func (v *mqttVacuum) Locate(ctx context.Context) error {
	return v.publishFeatureCommand(ctx, vacuum.FeatureLocate)
}

// SetFanSpeed is async_set_fan_speed.
func (v *mqttVacuum) SetFanSpeed(ctx context.Context, fanSpeed string) error {
	var topic string
	var supported bool
	v.Mutate(func() {
		topic = v.setFanSpeedTopic
		supported = topic != "" && v.Attr.SupportedFeatures != nil &&
			(*v.Attr.SupportedFeatures&vacuum.FeatureFanSpeed != 0) &&
			slices.Contains(v.AttrFanSpeedList, fanSpeed)
	})
	if !supported {
		return nil
	}
	return v.publishWithConfig(ctx, topic, fanSpeed)
}

// SendCommand is async_send_command.
func (v *mqttVacuum) SendCommand(ctx context.Context, command string, params any) error {
	var topic string
	var supported bool
	v.Mutate(func() {
		topic = v.sendCommandTopic
		supported = topic != "" && v.Attr.SupportedFeatures != nil &&
			(*v.Attr.SupportedFeatures&vacuum.FeatureSendCommand != 0)
	})
	if !supported {
		return nil
	}
	payload := command
	if d, ok := params.(*pyval.Dict); ok {
		msg := pyval.DictOf("command", command)
		for i := range d.Len() {
			k, val := d.At(i)
			_ = msg.Set(k, val)
		}
		b, err := pyval.Orjson(msg)
		if err != nil {
			return err
		}
		payload = string(b)
	}
	return v.publishWithConfig(ctx, topic, payload)
}

// Segments is async_get_segments.
func (v *mqttVacuum) Segments(context.Context) ([]vacuum.Segment, error) {
	var out []vacuum.Segment
	v.Mutate(func() { out = slices.Clone(v.segments) })
	return out, nil
}

// CleanSegments is async_clean_segments.
func (v *mqttVacuum) CleanSegments(ctx context.Context, segmentIDs []string) error {
	var topic string
	var tpl *commandTemplate
	v.Mutate(func() {
		topic = v.cleanSegmentsTopic
		tpl = v.cleanSegmentsTpl
	})
	list := pyval.NewList()
	for _, id := range segmentIDs {
		list.Items = append(list.Items, id)
	}
	dumped, err := pyval.Orjson(list)
	if err != nil {
		return err
	}
	payload, err := tpl.renderVars(string(dumped), map[string]any{"value": list})
	if err != nil {
		return err
	}
	return v.publishWithConfig(ctx, topic, payload)
}

// Available implements entity.Entity.
func (v *mqttVacuum) Available() bool { return v.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (v *mqttVacuum) PrepareToAddToHass(context.Context) error {
	v.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (v *mqttVacuum) AddedToHass(context.Context) error {
	v.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (v *mqttVacuum) WillRemoveFromHass(context.Context) { v.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (v *mqttVacuum) RemovedFromRegistry(ctx context.Context) { v.removedFromRegistry(ctx) }
