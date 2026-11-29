package mqtt

// This file is HA's components/mqtt/lock.py.

import (
	"context"
	"fmt"
	"slices"

	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// lockStateKeys is STATE_CONFIG_KEYS.
var lockStateKeys = []string{"state_jammed", "state_locked", "state_locking", "state_open", "state_opening",
	"state_unlocked", "state_unlocking"}

// lock are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) lock() (yaml, discovery schema.Validator) {
	fields := append(append(rwFields(),
		f(optional("code_format"), isRegex),
		f(optional("command_template"), templateV(s.env)),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(def("payload_lock", "LOCK"), str),
		f(def("payload_unlock", "UNLOCK"), str),
		f(optional("payload_open"), str),
		f(def("payload_reset", "None"), str),
		f(def("state_jammed", "JAMMED"), str),
		f(def("state_locked", "LOCKED"), str),
		f(def("state_locking", "LOCKING"), str),
		f(def("state_open", "OPEN"), str),
		f(def("state_opening", "OPENING"), str),
		f(def("state_unlocked", "UNLOCKED"), str),
		f(def("state_unlocking", "UNLOCKING"), str),
		f(optional("value_template"), templateV(s.env)),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// mqttLock is MqttLock.
type mqttLock struct {
	lock.Entity
	mqttEntity

	optimistic  bool
	validStates []string
	cmd         *commandTemplate
	tpl         *valueTemplate
}

func newLock(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	l := &mqttLock{}
	l.init(l, m, lock.Domain, "MQTT Lock", conf, entry, disc, []string{lock.AttrChangedBy, lock.AttrCodeFormat})
	return l
}

// setupFromConfig is MqttLock._setup_from_config.
func (l *mqttLock) setupFromConfig(conf *pyval.Dict) {
	_, hasState := conf.GetStr("state_topic")
	l.optimistic = boolOr(conf, "optimistic", false) || !hasState
	if l.optimistic {
		l.AttrIsLocked = new(false)
	}
	l.Attr.AssumedState = l.optimistic
	l.AttrCodeFormat = optStr(conf, "code_format")
	l.cmd = l.newCommandTemplate(conf, "command_template")
	l.tpl = l.newValueTemplate(conf, "value_template", nil)
	sf := int64(0)
	if _, ok := conf.GetStr("payload_open"); ok {
		sf |= lock.FeatureOpen
	}
	l.Attr.SupportedFeatures = &sf
	l.validStates = nil
	for _, k := range lockStateKeys {
		l.validStates = append(l.validStates, getStr(conf, k, ""))
	}
}

// messageReceived is _message_received.
func (l *mqttLock) messageReceived(msg receiveMessage) error {
	p, err := l.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyval.Str(pyPayload(p))
	if trimSpace(payload) == "" {
		l.m.log.Debug(fmt.Sprintf("Ignoring empty payload '%s' after rendering for topic %s", payload, msg.Topic))
		return nil
	}
	is := func(key string) *bool { return new(payload == getStr(l.conf, key, "")) }
	switch {
	case payload == getStr(l.conf, "payload_reset", ""):
		l.AttrIsLocked, l.AttrIsLocking, l.AttrIsUnlocking = nil, nil, nil
		l.AttrIsOpen, l.AttrIsOpening, l.AttrIsJammed = nil, nil, nil
	case slices.Contains(l.validStates, payload):
		l.AttrIsLocked = is("state_locked")
		l.AttrIsLocking = is("state_locking")
		l.AttrIsOpen = is("state_open")
		l.AttrIsOpening = is("state_opening")
		l.AttrIsUnlocking = is("state_unlocking")
		l.AttrIsJammed = is("state_jammed")
	}
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (l *mqttLock) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	l.addSubscription(out, "state_topic", l.messageReceived, func() any {
		return [6]any{pyval.Ptr(l.AttrIsJammed), pyval.Ptr(l.AttrIsLocked), pyval.Ptr(l.AttrIsLocking),
			pyval.Ptr(l.AttrIsOpen), pyval.Ptr(l.AttrIsOpening), pyval.Ptr(l.AttrIsUnlocking)}
	})
	return out
}

// Lock is async_lock.
func (l *mqttLock) Lock(ctx context.Context, p *pyval.Dict) error {
	return l.command(ctx, "payload_lock", p, func() { l.AttrIsLocked = new(true) })
}

// Unlock is async_unlock.
func (l *mqttLock) Unlock(ctx context.Context, p *pyval.Dict) error {
	return l.command(ctx, "payload_unlock", p, func() { l.AttrIsLocked = new(false) })
}

// Open is async_open.
func (l *mqttLock) Open(ctx context.Context, p *pyval.Dict) error {
	return l.command(ctx, "payload_open", p, func() { l.AttrIsOpen = new(true) })
}

// command publishes the payload of key rendered with the code, then
// applies optimistic under the attribute lock when optimistic.
func (l *mqttLock) command(ctx context.Context, key string, p *pyval.Dict, optimistic func()) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	l.Mutate(func() { conf, cmd = l.conf, l.cmd })
	code, _ := p.GetStr(lock.AttrCode)
	payload, err := cmd.renderVars(must(conf.GetStr(key)), map[string]any{lock.AttrCode: code})
	if err != nil {
		return err
	}
	if err := l.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload); err != nil {
		return err
	}
	var opt bool
	l.Mutate(func() {
		if opt = l.optimistic; opt {
			optimistic()
		}
	})
	if opt {
		entity.WriteState(l)
	}
	return nil
}

// Available implements entity.Entity.
func (l *mqttLock) Available() bool { return l.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (l *mqttLock) PrepareToAddToHass(context.Context) error {
	l.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (l *mqttLock) AddedToHass(ctx context.Context) error {
	if err := l.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	l.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (l *mqttLock) WillRemoveFromHass(context.Context) { l.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (l *mqttLock) RemovedFromRegistry(ctx context.Context) { l.removedFromRegistry(ctx) }
