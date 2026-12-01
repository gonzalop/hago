package mqtt

// This file is HA's components/mqtt/device_automation.py and
// components/mqtt/device_trigger.py.

import (
	"fmt"
	"slices"

	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

type mqttTriggerInstance struct {
	trig   *mqttDeviceTrigger
	te     *trigger.Env
	action trigger.Action
	info   *trigger.Info
	remove func()
}

type mqttDeviceTrigger struct {
	m             *MQTT
	triggerID     string
	deviceID      string
	discoveryID   string
	disc          *discoveryPayload
	unsubUpdated  func()
	typ           string
	subtype       string
	topic         *string
	payload       *string
	qos           *int64
	valueTemplate *string
	instances     []*mqttTriggerInstance
}

var (
	deviceAutomationDiscoverySchema = schema.NewDict(schema.AllowExtra, append(baseFields(),
		f(schema.Required("automation_type"), schema.InStr("trigger")),
	)...).Validate
)

func (m *MQTT) deviceTriggerDiscoverySchema() schema.Validator {
	return schema.NewDict(schema.RemoveExtra, append(baseFields(),
		f(schema.Required("automation_type"), schema.String),
		f(schema.Required("device"), deviceInfoSchema(false, m.log)),
		f(schema.Default("payload", nil), schema.Any(schema.Literal(nil), schema.String)),
		f(schema.Required("subtype"), schema.String),
		f(schema.Required("topic"), schema.String),
		f(schema.Required("type"), schema.String),
		f(schema.Default("value_template", nil), schema.Any(schema.Literal(nil), schema.String)),
	)...).Validate
}

func optStrPtr(d *pyval.Dict, key string) *string {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	s := pyval.Str(v)
	return &s
}

func (m *MQTT) ensureDeviceForSpec(e *configentries.Entry, devSpec *pyval.Dict) (string, error) {
	if via, ok := devSpec.GetStr("via_device"); ok && via != nil {
		devices := m.o.Entities.Registries().Devices
		id := [2]string{Domain, pyval.Str(via)}
		if devices.GetDeviceByIdentifier(id, e.EntryID) == nil {
			if _, err := devices.GetOrCreate(e.EntryID, registry.DeviceInfo{Identifiers: [][2]string{id}}); err != nil {
				m.log.Warn("Unable to register MQTT device: " + err.Error())
			}
		}
	}
	info := deviceInfoFrom(devSpec)
	if info == nil {
		return "", fmt.Errorf("missing device info")
	}
	devices := m.o.Entities.Registries().Devices
	if via, ok := devSpec.GetStr("via_device"); ok && via != nil {
		if vd := devices.GetDeviceByIdentifier([2]string{Domain, pyval.Str(via)}, e.EntryID); vd != nil {
			self := false
			for _, d := range devices.GetDevices(info.Identifiers, info.Connections, &e.EntryID) {
				if d.ID == vd.ID {
					self = true
					break
				}
			}
			if !self {
				info.ViaDeviceID = registry.Set(&vd.ID)
			}
		}
	}
	dev, err := devices.GetOrCreate(e.EntryID, *info)
	if err != nil {
		return "", err
	}
	return dev.ID, nil
}

func (inst *mqttTriggerInstance) attach() error {
	if inst.remove != nil {
		inst.remove()
		inst.remove = nil
	}
	t := inst.trig
	if t.topic == nil {
		return nil
	}
	mc := pyval.DictOf(
		"platform", Domain,
		"topic", *t.topic,
		"encoding", defaultEncoding,
		"qos", int64(0),
	)
	if t.qos != nil {
		_ = mc.Set("qos", *t.qos)
	}
	if t.payload != nil && *t.payload != "" {
		_ = mc.Set("payload", *t.payload)
	}
	if t.valueTemplate != nil && *t.valueTemplate != "" {
		_ = mc.Set("value_template", *t.valueTemplate)
	}
	rem, err := inst.te.AttachConfig(mc, inst.action, inst.info)
	if err != nil {
		return err
	}
	inst.remove = rem
	return nil
}

func (t *mqttDeviceTrigger) detach() {
	t.topic = nil
	for _, inst := range t.instances {
		if inst.remove != nil {
			inst.remove()
			inst.remove = nil
		}
	}
}

func equalPtr[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (t *mqttDeviceTrigger) update(conf *pyval.Dict) {
	t.typ = pyval.Str(must(conf.GetStr("type")))
	t.subtype = pyval.Str(must(conf.GetStr("subtype")))
	newPayload := optStrPtr(conf, "payload")
	var newQoS *int64
	if q, ok := conf.GetStr("qos"); ok && q != nil {
		qv := q.(int64)
		newQoS = &qv
	}
	newTopic := pyval.Str(must(conf.GetStr("topic")))
	newTpl := optStrPtr(conf, "value_template")
	changed := t.topic == nil || *t.topic != newTopic ||
		!equalPtr(t.payload, newPayload) ||
		!equalPtr(t.qos, newQoS) ||
		!equalPtr(t.valueTemplate, newTpl)
	t.payload = newPayload
	t.qos = newQoS
	t.topic = &newTopic
	t.valueTemplate = newTpl
	if changed {
		for _, inst := range t.instances {
			_ = inst.attach()
		}
	}
}

func (m *MQTT) handleDeviceAutomationDiscovery(p *discoveryPayload, e *configentries.Entry) {
	defer m.disc.done(p.hash, e)
	if _, err := deviceAutomationDiscoverySchema(p.d); err != nil {
		m.log.Warn(fmt.Sprintf("Invalid MQTT device automation discovery payload on %s: %s", p.topic, err.Error()))
		return
	}
	v, err := m.deviceTriggerDiscoverySchema()(p.d)
	if err != nil {
		m.log.Warn(fmt.Sprintf("Invalid MQTT device trigger discovery payload on %s: %s", p.topic, err.Error()))
		return
	}
	conf := v.(*pyval.Dict)
	devSpec, _ := conf.GetStr("device")
	deviceID, err := m.ensureDeviceForSpec(e, devSpec.(*pyval.Dict))
	if err != nil {
		m.log.Warn("Unable to register MQTT device: " + err.Error())
		return
	}
	discoveryID := p.hash.id
	typ := pyval.Str(must(conf.GetStr("type")))
	subtype := pyval.Str(must(conf.GetStr("subtype")))
	triggerID := deviceID + "_" + typ + "_" + subtype

	m.dtMu.Lock()
	if existing, ok := m.deviceTriggers[triggerID]; ok && existing.disc != nil {
		m.dtMu.Unlock()
		m.log.Error(fmt.Sprintf("Config for device trigger %s conflicts with existing device trigger, cannot set up trigger, got: %s",
			discoveryID, pyval.Repr(conf)))
		m.disc.clearHash(p.hash)
		return
	}
	for tid, trig := range m.deviceTriggers {
		if trig.discoveryID == discoveryID {
			triggerID = tid
			break
		}
	}
	trig := m.deviceTriggers[triggerID]
	if trig == nil {
		var qosPtr *int64
		if q, ok := conf.GetStr("qos"); ok && q != nil {
			qv := q.(int64)
			qosPtr = &qv
		}
		topic := pyval.Str(must(conf.GetStr("topic")))
		trig = &mqttDeviceTrigger{
			m:             m,
			triggerID:     triggerID,
			deviceID:      deviceID,
			discoveryID:   discoveryID,
			disc:          p,
			typ:           typ,
			subtype:       subtype,
			topic:         &topic,
			payload:       optStrPtr(conf, "payload"),
			qos:           qosPtr,
			valueTemplate: optStrPtr(conf, "value_template"),
		}
		m.deviceTriggers[triggerID] = trig
	} else {
		trig.disc = p
		trig.update(conf)
	}
	if trig.unsubUpdated != nil {
		trig.unsubUpdated()
	}
	trig.unsubUpdated = m.disc.listen(p.hash, func(upd *discoveryPayload) {
		m.handleDeviceTriggerUpdate(trig, upd, e)
	})
	m.dtMu.Unlock()
	m.debug.setTriggerDiscovery(p.hash, deviceID, p.topic, p.d)
}

func (m *MQTT) handleDeviceTriggerUpdate(trig *mqttDeviceTrigger, upd *discoveryPayload, e *configentries.Entry) {
	defer m.disc.done(upd.hash, e)
	if upd.empty() {
		m.dtMu.Lock()
		trig.disc = nil
		if trig.unsubUpdated != nil {
			trig.unsubUpdated()
			trig.unsubUpdated = nil
		}
		trig.detach()
		m.dtMu.Unlock()
		m.debug.removeTrigger(upd.hash)
		m.disc.clearHash(upd.hash)
		return
	}
	v, err := m.deviceTriggerDiscoverySchema()(upd.d)
	if err != nil {
		m.log.Warn(fmt.Sprintf("Invalid MQTT device trigger update on %s: %s", upd.topic, err.Error()))
		return
	}
	conf := v.(*pyval.Dict)
	devSpec, _ := conf.GetStr("device")
	if _, err := m.ensureDeviceForSpec(e, devSpec.(*pyval.Dict)); err != nil {
		m.log.Warn("Unable to register MQTT device: " + err.Error())
		return
	}
	typ := pyval.Str(must(conf.GetStr("type")))
	subtype := pyval.Str(must(conf.GetStr("subtype")))
	newTriggerID := trig.deviceID + "_" + typ + "_" + subtype

	m.dtMu.Lock()
	defer m.dtMu.Unlock()
	if newTriggerID != trig.triggerID {
		if _, dup := m.deviceTriggers[newTriggerID]; dup {
			m.log.Error(fmt.Sprintf("Cannot update device trigger %s due to an existing duplicate device trigger with the same device_id, type and subtype. Got: %s",
				upd.hash.id, pyval.Repr(conf)))
			return
		}
		delete(m.deviceTriggers, trig.triggerID)
		trig.triggerID = newTriggerID
		m.deviceTriggers[newTriggerID] = trig
	}
	trig.disc = upd
	trig.update(conf)
	m.debug.updateTriggerDiscovery(upd.hash, upd.d)
}

func (m *MQTT) removeDeviceTriggers(deviceID string) {
	m.dtMu.Lock()
	defer m.dtMu.Unlock()
	for id, trig := range m.deviceTriggers {
		if trig.deviceID != deviceID {
			continue
		}
		if trig.unsubUpdated != nil {
			trig.unsubUpdated()
		}
		trig.detach()
		delete(m.deviceTriggers, id)
	}
}

// ListDeviceTriggers is mqtt.device_trigger.async_get_triggers.
func (m *MQTT) ListDeviceTriggers(deviceID string) []*pyval.Dict {
	m.dtMu.Lock()
	defer m.dtMu.Unlock()
	var out []*pyval.Dict
	for _, trig := range m.deviceTriggers {
		if trig.deviceID == deviceID && trig.topic != nil {
			out = append(out, pyval.DictOf(
				"platform", "device",
				"domain", Domain,
				"device_id", deviceID,
				"type", trig.typ,
				"subtype", trig.subtype,
			))
		}
	}
	return out
}

// AttachDeviceTrigger is mqtt.device_trigger.async_attach_trigger.
func (m *MQTT) AttachDeviceTrigger(te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
	deviceID := pyval.Str(must(config.GetStr("device_id")))
	typ := pyval.Str(must(config.GetStr("type")))
	subtype := pyval.Str(must(config.GetStr("subtype")))
	discoveryID := ""
	if v, ok := config.GetStr("discovery_id"); ok && v != nil {
		discoveryID = pyval.Str(v)
	}

	m.dtMu.Lock()
	var triggerID string
	if discoveryID != "" {
		for id, trig := range m.deviceTriggers {
			if trig.discoveryID == discoveryID {
				triggerID = id
				break
			}
		}
	}
	if triggerID == "" {
		triggerID = deviceID + "_" + typ + "_" + subtype
	}
	trig := m.deviceTriggers[triggerID]
	if trig == nil {
		trig = &mqttDeviceTrigger{
			m:           m,
			triggerID:   triggerID,
			deviceID:    deviceID,
			discoveryID: discoveryID,
			typ:         typ,
			subtype:     subtype,
		}
		m.deviceTriggers[triggerID] = trig
	}
	inst := &mqttTriggerInstance{trig: trig, te: te, action: action, info: info}
	trig.instances = append(trig.instances, inst)
	err := inst.attach()
	m.dtMu.Unlock()
	if err != nil {
		m.dtMu.Lock()
		trig.instances = slices.DeleteFunc(trig.instances, func(x *mqttTriggerInstance) bool { return x == inst })
		m.dtMu.Unlock()
		return nil, err
	}
	return func() {
		m.dtMu.Lock()
		defer m.dtMu.Unlock()
		if !slices.Contains(trig.instances, inst) {
			return
		}
		if inst.remove != nil {
			inst.remove()
			inst.remove = nil
		}
		trig.instances = slices.DeleteFunc(trig.instances, func(x *mqttTriggerInstance) bool { return x == inst })
	}, nil
}
