package mqtt

import (
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

const debugStoredMessages = 10

type debugMessage struct {
	topic   string
	payload string
	qos     byte
	retain  bool
	ts      time.Time
}

type debugSub struct {
	count    int
	messages []debugMessage
}

type debugEntityInfo struct {
	subscriptions    map[string]*debugSub
	transmitted      map[string][]debugMessage
	discoveryTopic   string
	discoveryPayload any
}

type debugTriggerInfo struct {
	deviceID         string
	discoveryTopic   string
	discoveryPayload any
}

type debugInfo struct {
	mu       sync.Mutex
	entities map[string]*debugEntityInfo
	triggers map[discoveryHash]*debugTriggerInfo
}

func newDebugInfo() *debugInfo {
	return &debugInfo{
		entities: map[string]*debugEntityInfo{},
		triggers: map[discoveryHash]*debugTriggerInfo{},
	}
}

func (d *debugInfo) entityLocked(entityID string) *debugEntityInfo {
	info := d.entities[entityID]
	if info == nil {
		info = &debugEntityInfo{
			subscriptions: map[string]*debugSub{},
			transmitted:   map[string][]debugMessage{},
		}
		d.entities[entityID] = info
	}
	return info
}

func formatDebugPayload(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	return pyval.Repr(pyval.Bytes(b))
}

func appendCapped(dst []debugMessage, m debugMessage) []debugMessage {
	if len(dst) >= debugStoredMessages {
		copy(dst, dst[len(dst)-debugStoredMessages+1:])
		dst[debugStoredMessages-1] = m
		return dst[:debugStoredMessages]
	}
	return append(dst, m)
}

func (d *debugInfo) logTransmitted(entityID, topic string, payload []byte, qos byte, retain bool, ts time.Time) {
	if d == nil || entityID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	info := d.entityLocked(entityID)
	info.transmitted[topic] = appendCapped(info.transmitted[topic], debugMessage{
		topic:   topic,
		payload: formatDebugPayload(payload),
		qos:     qos,
		retain:  retain,
		ts:      ts.UTC(),
	})
}

func (d *debugInfo) addSubscription(entityID, topic string) {
	if d == nil || entityID == "" || topic == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	info := d.entityLocked(entityID)
	sub := info.subscriptions[topic]
	if sub == nil {
		info.subscriptions[topic] = &debugSub{count: 1}
	} else {
		sub.count++
	}
}

func (d *debugInfo) removeSubscription(entityID, topic string) {
	if d == nil || entityID == "" || topic == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	info := d.entities[entityID]
	if info == nil {
		return
	}
	sub := info.subscriptions[topic]
	if sub == nil {
		return
	}
	sub.count--
	if sub.count <= 0 {
		delete(info.subscriptions, topic)
	}
}

func (d *debugInfo) logReceived(entityID, subTopic string, msg Message, ts time.Time) {
	if d == nil || entityID == "" || subTopic == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	info := d.entities[entityID]
	if info == nil {
		return
	}
	sub := info.subscriptions[subTopic]
	if sub == nil {
		return
	}
	sub.messages = appendCapped(sub.messages, debugMessage{
		topic:   msg.Topic,
		payload: formatDebugPayload(msg.Payload),
		qos:     msg.QoS,
		retain:  msg.Retain,
		ts:      ts.UTC(),
	})
}

func (d *debugInfo) setEntityDiscovery(entityID, topic string, payload any) {
	if d == nil || entityID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	info := d.entityLocked(entityID)
	info.discoveryTopic = topic
	info.discoveryPayload = payload
}

func (d *debugInfo) updateEntityDiscovery(entityID string, payload any) {
	if d == nil || entityID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if info := d.entities[entityID]; info != nil {
		info.discoveryPayload = payload
	}
}

func (d *debugInfo) removeEntity(entityID string) {
	if d == nil || entityID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.entities, entityID)
}

func (d *debugInfo) renameEntity(oldID, newID string) {
	if d == nil || oldID == "" || newID == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if info, ok := d.entities[oldID]; ok {
		d.entities[newID] = info
		delete(d.entities, oldID)
	}
}

func (d *debugInfo) setTriggerDiscovery(h discoveryHash, deviceID, topic string, payload any) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.triggers[h] = &debugTriggerInfo{
		deviceID:         deviceID,
		discoveryTopic:   topic,
		discoveryPayload: payload,
	}
}

func (d *debugInfo) updateTriggerDiscovery(h discoveryHash, payload any) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if tr := d.triggers[h]; tr != nil {
		tr.discoveryPayload = payload
	}
}

func (d *debugInfo) removeTrigger(h discoveryHash) {
	if d == nil {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.triggers, h)
}

func debugMessagesList(msgs []debugMessage) *pyval.List {
	l := pyval.NewList()
	for _, m := range msgs {
		l.Items = append(l.Items, pyval.DictOf(
			"payload", m.payload,
			"qos", int64(m.qos),
			"retain", m.retain,
			"time", core.IsoFormat(m.ts),
			"topic", m.topic,
		))
	}
	return l
}

func (d *debugInfo) entityDictLocked(entityID string, info *debugEntityInfo) *pyval.Dict {
	subTopics := make([]string, 0, len(info.subscriptions))
	for t := range info.subscriptions {
		subTopics = append(subTopics, t)
	}
	slices.Sort(subTopics)
	subs := pyval.NewList()
	for _, t := range subTopics {
		subs.Items = append(subs.Items, pyval.DictOf(
			"topic", t,
			"messages", debugMessagesList(info.subscriptions[t].messages),
		))
	}

	txTopics := make([]string, 0, len(info.transmitted))
	for t := range info.transmitted {
		txTopics = append(txTopics, t)
	}
	slices.Sort(txTopics)
	tx := pyval.NewList()
	for _, t := range txTopics {
		tx.Items = append(tx.Items, pyval.DictOf(
			"topic", t,
			"messages", debugMessagesList(info.transmitted[t]),
		))
	}

	payload := info.discoveryPayload
	if payload == nil {
		payload = ""
	}
	discData := pyval.DictOf("topic", info.discoveryTopic, "payload", payload)
	return pyval.DictOf(
		"entity_id", entityID,
		"subscriptions", subs,
		"discovery_data", discData,
		"transmitted", tx,
	)
}

// infoForDevice is debug_info.info_for_device.
func (d *debugInfo) infoForDevice(ents *registry.EntityRegistry, deviceID string) *pyval.Dict {
	entities := pyval.NewList()
	triggers := pyval.NewList()
	if d == nil {
		return pyval.DictOf("entities", entities, "triggers", triggers)
	}
	d.mu.Lock()
	defer d.mu.Unlock()

	if ents != nil {
		for _, entry := range ents.ForDevice(deviceID, true) {
			if info, ok := d.entities[entry.EntityID]; ok {
				entities.Items = append(entities.Items, d.entityDictLocked(entry.EntityID, info))
			}
		}
	}
	for h, tr := range d.triggers {
		if tr.deviceID != deviceID {
			continue
		}
		var discData any
		if tr.discoveryTopic != "" || tr.discoveryPayload != nil {
			payload := tr.discoveryPayload
			if payload == nil {
				payload = ""
			}
			discData = pyval.DictOf("topic", tr.discoveryTopic, "payload", payload)
		}
		triggers.Items = append(triggers.Items, pyval.DictOf(
			"discovery_data", discData,
			"trigger_key", pyval.NewList(h.component, h.id),
		))
	}
	return pyval.DictOf("entities", entities, "triggers", triggers)
}
