package mqtt

// This file is HA's components/mqtt/sensor.py.

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// sensorSchemas are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) sensor() (yaml, discovery schema.Validator) {
	fields := append(append(roFields(s.env), entityCommonFields(s.env, s.log)...),
		f(optional("device_class"), schema.Any(sensor.DeviceClassesSchema, schema.Literal(nil))),
		f(optional("expire_after"), schema.PositiveInt),
		f(def("force_update", false), schema.Boolean),
		f(optional("last_reset_value_template"), templateV(s.env)),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(optional("options"), schema.EnsureList),
		f(optional("suggested_display_precision"), schema.PositiveInt),
		f(optional("state_class"), schema.Any(sensor.StateClassesSchema, schema.Literal(nil))),
		f(optional("unit_of_measurement"), schema.Any(str, schema.Literal(nil))),
		f(optional("entity_category"), entityCategoryWithoutConfig),
	)
	yaml = schema.All(schema.NewDict(schema.PreventExtra, fields...).Validate, validateSensor, childDeviceHasUniqueID)
	discovery = schema.All(schema.NewDict(schema.RemoveExtra, fields...).Validate, validateSensor, childDeviceHasUniqueID)
	return yaml, discovery
}

// validateSensor is validate_sensor_state_and_device_class_config.
func validateSensor(v any) (any, error) {
	conf := v.(*pyval.Dict)
	stateClass, _ := conf.GetStr("state_class")
	if _, ok := conf.GetStr("last_reset_value_template"); ok && stateClass != sensor.StateClassTotal {
		return nil, schema.Errorf(fmt.Sprintf("The option `last_reset_value_template` cannot be used together with state class `%s`", pyval.Str(stateClass)))
	}
	if u, ok := conf.GetStr("unit_of_measurement"); ok && u != nil && trimSpace(u.(string)) == "" {
		conf.Delete("unit_of_measurement")
	}
	unit, _ := conf.GetStr("unit_of_measurement")
	deviceClass, _ := conf.GetStr("device_class")
	if o, ok := conf.GetStr("options"); ok && o != nil {
		if len(o.(*pyval.List).Items) == 0 {
			return nil, schema.Errorf("An empty options list is not allowed")
		}
		if pyval.Truthy(stateClass) || pyval.Truthy(unit) {
			return nil, schema.Errorf("Specifying `options` is not allowed together with the `state_class` or `unit_of_measurement` option")
		}
		if deviceClass != sensor.DeviceClassEnum {
			return nil, schema.Errorf(fmt.Sprintf("The option `options` must be used together with device class `enum`, got `device_class` '%s'", pyval.Str(deviceClass)))
		}
	}
	if sc, ok := stateClass.(string); ok {
		if allowed, ok := sensor.StateClassUnits[sc]; ok && !containsUnit(allowed, unit) {
			return nil, schema.Errorf(fmt.Sprintf("The unit of measurement '%s' is not valid together with state class '%s'", pyval.Str(unit), sc))
		}
	}
	if unit == nil {
		return conf, nil
	}
	u := unit.(string)
	if a, ok := sensor.AmbiguousUnits[u]; ok {
		u = a
	}
	_ = conf.Set("unit_of_measurement", u)
	dc, ok := deviceClass.(string)
	if !ok {
		return conf, nil
	}
	if allowed, ok := sensor.DeviceClassUnits[dc]; ok && !containsUnit(allowed, u) {
		return nil, schema.Errorf(fmt.Sprintf("The unit of measurement `%s` is not valid together with device class `%s`", u, dc))
	}
	return conf, nil
}

func containsUnit(units []*string, u any) bool {
	return slices.ContainsFunc(units, func(x *string) bool {
		if x == nil {
			return u == nil
		}
		s, ok := u.(string)
		return ok && s == *x
	})
}

func trimSpace(s string) string {
	for s != "" {
		r, n := utf8.DecodeRuneInString(s)
		if !isSpace(r) {
			break
		}
		s = s[n:]
	}
	for s != "" {
		r, n := utf8.DecodeLastRuneInString(s)
		if !isSpace(r) {
			break
		}
		s = s[:len(s)-n]
	}
	return s
}

func isSpace(r rune) bool {
	switch r {
	case ' ', '\t', '\n', '\r', '\v', '\f', 0x1c, 0x1d, 0x1e, 0x1f, 0x85, 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

// sensorBlocked is MQTT_SENSOR_ATTRIBUTES_BLOCKED.
var sensorBlocked = []string{sensor.AttrLastReset, sensor.AttrStateClass}

// mqttSensor is MqttSensor.
type mqttSensor struct {
	sensor.RestoreEntity
	mqttEntity

	expireAfter  *int64
	expired      *bool
	expireCancel func()
	tpl          *valueTemplate
	lastResetTpl *valueTemplate
}

func newSensor(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	s := &mqttSensor{}
	s.init(s, m, sensor.Domain, "MQTT Sensor", conf, entry, disc, sensorBlocked)
	return s
}

// setupFromConfig is MqttSensor._setup_from_config.
func (s *mqttSensor) setupFromConfig(conf *pyval.Dict) {
	s.Attr.DeviceClass = entity.Set(optStr(conf, "device_class"))
	s.Attr.ForceUpdate = entity.Set(boolOr(conf, "force_update", false))
	var prec *int
	if v, ok := conf.GetStr("suggested_display_precision"); ok {
		n := int(v.(int64))
		prec = &n
	}
	s.AttrSuggestedDisplayPrecision = entity.Set(prec)
	s.AttrNativeUnitOfMeasurement = entity.Set(optStr(conf, "unit_of_measurement"))
	var options []string
	if v, ok := conf.GetStr("options"); ok && v != nil {
		options = []string{}
		for _, o := range v.(*pyval.List).Items {
			options = append(options, pyval.Str(o))
		}
	}
	s.AttrOptions = entity.Set(options)
	s.AttrStateClass = entity.Set(optStr(conf, "state_class"))
	s.expireAfter, s.expired = nil, nil
	if v, ok := conf.GetStr("expire_after"); ok {
		n := v.(int64)
		s.expireAfter = &n
		if n > 0 {
			s.expired = new(true)
		}
	}
	if t := s.newTemplate(conf, "value_template"); t != nil {
		s.tpl = t
	}
	if t := s.newTemplate(conf, "last_reset_value_template"); t != nil {
		s.lastResetTpl = t
	}
}

func (s *mqttSensor) expiring() bool { return s.expireAfter != nil && *s.expireAfter > 0 }

// updateState is _update_state; it runs with the attribute lock held.
func (s *mqttSensor) updateState(msg receiveMessage) error {
	if s.expiring() {
		s.expired = new(false)
		if s.expireCancel != nil {
			s.expireCancel()
		}
		s.expireCancel = s.m.hass.CallLater(time.Duration(*s.expireAfter)*time.Second, s.valueExpired)
	}
	payload := msg.Payload
	if s.tpl != nil {
		p, err := s.tpl.render(msg.Payload, sentinelDefault)
		if err != nil {
			return err
		}
		payload = p
	}
	if payload == sentinelDefault {
		return nil
	}
	str, ok := payload.(string)
	if !ok {
		s.m.log.Warn(fmt.Sprintf("Invalid undecoded state message '%s' received from '%s'", pyval.Str(pyPayload(payload)), msg.Topic))
		return nil
	}
	if str == payloadNone {
		s.AttrNativeValue = nil
		return nil
	}
	if s.NumericStateExpected() {
		if str == "" {
			s.m.log.Debug(fmt.Sprintf("Ignore empty state from '%s'", msg.Topic))
		} else {
			s.AttrNativeValue = str
		}
		return nil
	}
	if opts := s.Options(); opts != nil && !slices.Contains(opts, str) {
		s.m.log.Warn(fmt.Sprintf("Ignoring invalid option received on topic '%s', got '%s', allowed: %s", msg.Topic, str, joinComma(opts)))
		return nil
	}
	dc := s.DeviceClass()
	if (dc == nil || *dc == sensor.DeviceClassEnum) && !s.stateTooLong(str, msg) {
		s.AttrNativeValue = str
		return nil
	}
	dt, ok := dtutil.ParseDatetime(str)
	if !ok {
		s.m.log.Warn(fmt.Sprintf("Invalid state message '%s' from '%s'", str, msg.Topic))
		s.AttrNativeValue = nil
		return nil
	}
	if dc != nil && *dc == sensor.DeviceClassDate {
		y, mo, d := dt.Wall().Date()
		s.AttrNativeValue = pyval.Date{Year: y, Month: mo, Day: d}
		return nil
	}
	s.AttrNativeValue = dt
	return nil
}

// stateTooLong is check_state_too_long.
func (e *mqttEntity) stateTooLong(state string, msg receiveMessage) bool {
	n := utf8.RuneCountInString(state)
	if n <= maxLengthState {
		return false
	}
	short := []rune(state)
	if len(short) > 8192 {
		short = short[:8192]
	}
	e.m.log.Warn(fmt.Sprintf("Cannot update state for entity %s after processing payload on topic %s. The requested state (%d) "+
		"exceeds the maximum allowed length (%d). Fall back to unknown, failed state: %s", e.pe.EntityBase().EntityID(), msg.Topic, n, maxLengthState, string(short)))
	return true
}

func joinComma(s []string) string {
	var out strings.Builder
	for i, x := range s {
		if i > 0 {
			out.WriteString(", ")
		}
		out.WriteString(x)
	}
	return out.String()
}

// updateLastReset is _update_last_reset.
func (s *mqttSensor) updateLastReset(msg receiveMessage) error {
	payload := msg.Payload
	if s.lastResetTpl != nil {
		p, err := s.lastResetTpl.render(msg.Payload, sentinelNone)
		if err != nil {
			return err
		}
		payload = p
	}
	if !pyval.Truthy(pyPayload(payload)) {
		s.m.log.Debug(fmt.Sprintf("Ignoring empty last_reset message from '%s'", msg.Topic))
		return nil
	}
	dt, ok := dtutil.ParseDatetime(pyval.Str(pyPayload(payload)))
	if !ok {
		s.m.log.Warn(fmt.Sprintf("Invalid last_reset message '%s' from '%s'", pyval.Str(pyPayload(msg.Payload)), msg.Topic))
		return nil
	}
	s.AttrLastReset = entity.Set(&dt)
	return nil
}

func (s *mqttSensor) stateReceived(msg receiveMessage) error {
	if err := s.updateState(msg); err != nil {
		return err
	}
	if _, ok := s.conf.GetStr("last_reset_value_template"); ok {
		return s.updateLastReset(msg)
	}
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (s *mqttSensor) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	s.addSubscription(out, "state_topic", s.stateReceived, func() any {
		lr, _ := s.AttrLastReset.Get()
		var last any
		if lr != nil {
			last = *lr
		}
		var exp any
		if s.expired != nil {
			exp = *s.expired
		}
		return []any{s.AttrNativeValue, last, exp}
	})
	return out
}

// valueExpired is _value_is_expired.
func (s *mqttSensor) valueExpired(time.Time) {
	s.Mutate(func() {
		s.expireCancel = nil
		s.expired = new(true)
	})
	entity.WriteState(s)
}

// Available is MqttSensor.available.
func (s *mqttSensor) Available() bool {
	return s.available() && (s.expireAfter == nil || s.expired == nil || !*s.expired)
}

// PrepareToAddToHass implements entity.PreparingToAdd.
func (s *mqttSensor) PrepareToAddToHass(ctx context.Context) error {
	s.prepareToAdd()
	return s.RestoreEntity.PrepareToAddToHass(ctx)
}

// AddedToHass implements entity.AddedToHass.
func (s *mqttSensor) AddedToHass(ctx context.Context) error {
	if err := s.RestoreEntity.AddedToHass(ctx); err != nil {
		return err
	}
	s.addedToHass()
	s.restoreExpiring()
	return nil
}

// restoreExpiring is MqttSensor.mqtt_async_added_to_hass.
func (s *mqttSensor) restoreExpiring() {
	last := s.LastState()
	if last == nil || last.State == entity.StateUnknown || last.State == entity.StateUnavailable {
		return
	}
	data := s.LastSensorData()
	if data == nil {
		return
	}
	s.Mutate(func() {
		if !s.expiring() || s.expireCancel != nil {
			return
		}
		remain := last.LastChanged.Add(time.Duration(*s.expireAfter) * time.Second).Sub(s.m.hass.Now())
		if remain <= 0 {
			s.m.log.Debug("Skip state recovery after reload for " + s.EntityID())
			return
		}
		s.expired = new(false)
		s.AttrNativeValue = data.NativeValue
		s.expireCancel = s.m.hass.CallLater(remain, s.valueExpired)
		s.m.log.Debug(fmt.Sprintf("State recovered after reload for %s, remaining time before expiring %v", s.EntityID(), remain.Seconds()))
	})
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (s *mqttSensor) WillRemoveFromHass(context.Context) {
	s.Mutate(func() {
		if s.expireCancel != nil {
			s.m.log.Debug("Clean up expire after trigger for " + s.EntityID())
			s.expireCancel()
			s.expireCancel = nil
			s.expired = new(false)
		}
	})
	s.willRemove()
}

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (s *mqttSensor) RemovedFromRegistry(ctx context.Context) { s.removedFromRegistry(ctx) }
