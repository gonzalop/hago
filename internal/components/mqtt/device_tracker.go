package mqtt

// This file is HA's components/mqtt/device_tracker.py.

import (
	"context"
	"fmt"
	"strings"

	"github.com/gonzalop/hago/internal/components/devicetracker"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// deviceTracker are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) deviceTracker() (yaml, discovery schema.Validator) {
	fields := append(append(baseFields(),
		f(optional("state_topic"), validSubscribeTopic),
		f(optional("value_template"), templateV(s.env)),
		f(optional("name"), schema.Any(schema.Literal(nil), str)),
		f(def("payload_home", devicetracker.StateHome), str),
		f(def("payload_not_home", devicetracker.StateNotHome), str),
		f(def("payload_reset", payloadNone), str),
		f(def("source_type", pyval.StrEnum{Class: "SourceType", Name: "GPS", Value: devicetracker.SourceGPS}),
			schema.CoerceStrEnum("SourceType", nil, devicetracker.SourceTypes...)),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields, validTrackerConfig)
}

// validTrackerConfig is valid_config.
func validTrackerConfig(v any) (any, error) {
	conf := v.(*pyval.Dict)
	_, state := conf.GetStr("state_topic")
	_, attrs := conf.GetStr("json_attributes_topic")
	if !state && !attrs {
		return nil, schema.Errorf("Invalid device tracker config, missing state_topic or json_attributes_topic, got: " +
			pyval.Repr(conf))
	}
	return conf, nil
}

// mqttDeviceTracker is MqttDeviceTracker.
type mqttDeviceTracker struct {
	devicetracker.TrackerEntity
	mqttEntity

	tpl *valueTemplate
}

func newDeviceTracker(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	t := &mqttDeviceTracker{}
	t.init(t, m, devicetracker.Domain, "", conf, entry, disc, nil)
	return t
}

// setupFromConfig is MqttDeviceTracker._setup_from_config.
func (t *mqttDeviceTracker) setupFromConfig(conf *pyval.Dict) {
	t.tpl = t.newValueTemplate(conf, "value_template", nil)
	src, _ := conf.GetStr("source_type")
	if e, ok := src.(pyval.StrEnum); ok {
		t.AttrSourceType = e.Value
	} else {
		t.AttrSourceType = pyval.Str(src)
	}
}

// trackerReceived is _tracker_message_received.
func (t *mqttDeviceTracker) trackerReceived(msg receiveMessage) error {
	p, err := t.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyPayload(p)
	var blank bool
	switch x := payload.(type) {
	case string:
		blank = strings.TrimSpace(x) == ""
	case pyval.Bytes:
		blank = strings.TrimSpace(string(x)) == ""
	}
	if blank {
		t.m.log.Debug(fmt.Sprintf("Ignoring empty payload '%s' after rendering for topic %s", pyval.Str(payload), msg.Topic))
		return nil
	}
	home, _ := t.conf.GetStr("payload_home")
	nh, _ := t.conf.GetStr("payload_not_home")
	reset, _ := t.conf.GetStr("payload_reset")
	switch {
	case pyval.Equal(payload, home):
		s := devicetracker.StateHome
		t.AttrLocationName = &s
	case pyval.Equal(payload, nh):
		s := devicetracker.StateNotHome
		t.AttrLocationName = &s
	case pyval.Equal(payload, reset):
		t.AttrLocationName = nil
	default:
		// The received payload, not the rendered one.
		s := pyval.Str(pyPayload(msg.Payload))
		t.AttrLocationName = &s
	}
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (t *mqttDeviceTracker) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	t.addSubscription(out, "state_topic", t.trackerReceived, func() any { return t.AttrLocationName })
	return out
}

// isNumber is isinstance(v, (int, float)).
func isNumber(v any) bool {
	switch v.(type) {
	case int64, float64, bool:
		return true
	}
	return false
}

// processExtraStateAttributes is _process_update_extra_state_attributes:
// the location comes from the latitude, longitude and gps_accuracy
// attributes.
func (t *mqttDeviceTracker) processExtraStateAttributes(attrs *pyval.Dict) {
	lat, hasLat := attrs.GetStr(devicetracker.AttrLatitude)
	lon, hasLon := attrs.GetStr(devicetracker.AttrLongitude)
	if hasLat || hasLon {
		topic, _ := t.conf.GetStr("json_attributes_topic")
		tpl, _ := t.conf.GetStr("json_attributes_template")
		if isNumber(lat) && isNumber(lon) {
			t.AttrLatitude, t.AttrLongitude = lat, lon
		} else {
			t.AttrLatitude, t.AttrLongitude = nil, nil
			t.m.log.Warn(fmt.Sprintf("Extra state attributes received at %s and template %s contain invalid or "+
				"incomplete location info. Got %s", pyval.Str(topic), pyval.Str(tpl), pyval.Repr(attrs)))
		}
		if acc, ok := attrs.GetStr(devicetracker.AttrGPSAccuracy); ok {
			if isNumber(acc) {
				t.AttrLocationAccuracy = acc
			} else {
				t.m.log.Warn(fmt.Sprintf("Extra state attributes received at %s and template %s contain invalid GPS "+
					"accuracy setting, gps_accuracy was set to 0 as the default. Got %s",
					pyval.Str(topic), pyval.Str(tpl), pyval.Repr(attrs)))
				t.AttrLocationAccuracy = int64(0)
			}
		} else {
			t.AttrLocationAccuracy = int64(0)
		}
	}
	extra := pyval.NewDict()
	for i := range attrs.Len() {
		k, v := attrs.At(i)
		switch k {
		case devicetracker.AttrGPSAccuracy, devicetracker.AttrLatitude, devicetracker.AttrLongitude:
			continue
		}
		_ = extra.Set(k, v)
	}
	t.Attr.ExtraStateAttributes = entity.Set(extra)
}

// attributesTracked are _attr_location_accuracy, _attr_latitude,
// _attr_location_name and _attr_longitude.
func (t *mqttDeviceTracker) attributesTracked() any {
	return []any{t.AttrLocationAccuracy, t.AttrLatitude, t.AttrLocationName, t.AttrLongitude}
}

// Available implements entity.Entity.
func (t *mqttDeviceTracker) Available() bool { return t.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (t *mqttDeviceTracker) PrepareToAddToHass(context.Context) error {
	t.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (t *mqttDeviceTracker) AddedToHass(context.Context) error {
	t.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (t *mqttDeviceTracker) WillRemoveFromHass(context.Context) { t.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (t *mqttDeviceTracker) RemovedFromRegistry(ctx context.Context) { t.removedFromRegistry(ctx) }
