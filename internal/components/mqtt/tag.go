package mqtt

// This file is HA's components/mqtt/tag.py.

import (
	"fmt"
	"strings"

	"github.com/gonzalop/hago/internal/components/tag"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

type mqttTagScanner struct {
	m            *MQTT
	hash         discoveryHash
	deviceID     string
	topic        string
	qos          byte
	tpl          *valueTemplate
	unsubTopic   func()
	unsubUpdated func()
	tornDown     bool
}

func (m *MQTT) tagDiscoverySchema() schema.Validator {
	return schema.NewDict(schema.RemoveExtra, append(baseFields(),
		f(optional("device"), deviceInfoSchema(false, m.log)),
		f(schema.Required("topic"), validSubscribeTopic),
		f(optional("value_template"), templateV(m.o.Template)),
	)...).Validate
}

func (m *MQTT) handleTagDiscovery(p *discoveryPayload, e *configentries.Entry) {
	defer m.disc.done(p.hash, e)
	v, err := m.tagDiscoverySchema()(p.d)
	if err != nil {
		m.log.Warn(fmt.Sprintf("Invalid MQTT tag discovery payload on %s: %s", p.topic, err.Error()))
		return
	}
	conf := v.(*pyval.Dict)

	var deviceID string
	if devSpec, ok := conf.GetStr("device"); ok && devSpec != nil {
		id, err := m.ensureDeviceForSpec(e, devSpec.(*pyval.Dict))
		if err != nil {
			m.log.Warn("Unable to register MQTT device: " + err.Error())
			return
		}
		deviceID = id
	}

	s := &mqttTagScanner{
		m:        m,
		hash:     p.hash,
		deviceID: deviceID,
	}
	s.applyConfig(conf)

	m.tagMu.Lock()
	if old, ok := m.tags[p.hash]; ok {
		old.tearDown()
	}
	m.tags[p.hash] = s
	s.unsubUpdated = m.disc.listen(p.hash, func(upd *discoveryPayload) {
		m.handleTagUpdate(s, upd, e)
	})
	m.tagMu.Unlock()

	s.subscribe()
}

func (m *MQTT) handleTagUpdate(s *mqttTagScanner, upd *discoveryPayload, e *configentries.Entry) {
	defer m.disc.done(upd.hash, e)
	if upd.empty() {
		m.tagMu.Lock()
		delete(m.tags, upd.hash)
		s.tearDown()
		m.tagMu.Unlock()
		m.disc.clearHash(upd.hash)
		return
	}
	v, err := m.tagDiscoverySchema()(upd.d)
	if err != nil {
		m.log.Warn(fmt.Sprintf("Invalid MQTT tag discovery update on %s: %s", upd.topic, err.Error()))
		return
	}
	conf := v.(*pyval.Dict)
	if devSpec, ok := conf.GetStr("device"); ok && devSpec != nil {
		id, err := m.ensureDeviceForSpec(e, devSpec.(*pyval.Dict))
		if err != nil {
			m.log.Warn("Unable to register MQTT device: " + err.Error())
			return
		}
		m.tagMu.Lock()
		s.deviceID = id
		m.tagMu.Unlock()
	}
	m.tagMu.Lock()
	s.applyConfig(conf)
	m.tagMu.Unlock()
	s.subscribe()
}

func (s *mqttTagScanner) applyConfig(conf *pyval.Dict) {
	s.topic = pyval.Str(must(conf.GetStr("topic")))
	s.qos = 0
	if q, ok := conf.GetStr("qos"); ok && q != nil {
		if qv, ok := q.(int64); ok && qv >= 0 && qv <= 2 {
			s.qos = byte(qv)
		}
	}
	s.tpl = nil
	if tv, ok := conf.GetStr("value_template"); ok && tv != nil {
		if t, ok := tv.(*tmpl); ok {
			s.tpl = &valueTemplate{t: t, m: s.m}
		}
	}
}

func (s *mqttTagScanner) subscribe() {
	s.m.tagMu.Lock()
	if s.tornDown {
		s.m.tagMu.Unlock()
		return
	}
	old := s.unsubTopic
	s.unsubTopic = nil
	topic := s.topic
	qos := s.qos
	s.m.tagMu.Unlock()

	if old != nil {
		old()
	}
	if topic == "" {
		return
	}
	unsub, err := s.m.Subscribe(topic, qos, s.handleMessage)
	if err != nil {
		return
	}
	s.m.tagMu.Lock()
	if s.tornDown || s.m.tags[s.hash] != s || s.topic != topic || s.qos != qos {
		s.m.tagMu.Unlock()
		unsub()
		return
	}
	replaced := s.unsubTopic
	s.unsubTopic = unsub
	s.m.tagMu.Unlock()
	if replaced != nil {
		replaced()
	}
}

func (s *mqttTagScanner) handleMessage(msg Message) {
	s.m.tagMu.Lock()
	tpl := s.tpl
	deviceID := s.deviceID
	s.m.tagMu.Unlock()

	var raw any = string(msg.Payload)
	if tpl != nil {
		out, err := tpl.render(raw, "")
		if err != nil {
			s.m.log.Warn(err.Error())
			return
		}
		raw = out
	}
	tagID := strings.TrimSpace(pyval.Str(raw))
	if tagID == "" {
		return
	}
	if err := tag.ScanTag(s.m.hass, tagID, deviceID); err != nil {
		s.m.log.Warn("Failed to scan MQTT tag: " + err.Error())
	}
}

func (s *mqttTagScanner) tearDown() {
	s.tornDown = true
	if s.unsubTopic != nil {
		s.unsubTopic()
		s.unsubTopic = nil
	}
	if s.unsubUpdated != nil {
		s.unsubUpdated()
		s.unsubUpdated = nil
	}
}

func (m *MQTT) removeDeviceTags(deviceID string) {
	m.tagMu.Lock()
	defer m.tagMu.Unlock()
	for h, s := range m.tags {
		if s.deviceID != deviceID {
			continue
		}
		s.tearDown()
		delete(m.tags, h)
	}
}

func (m *MQTT) removeAllTags() {
	m.tagMu.Lock()
	defer m.tagMu.Unlock()
	for h, s := range m.tags {
		s.tearDown()
		delete(m.tags, h)
	}
}
