package mqtt

// This file is HA's components/mqtt/select.py.

import (
	"context"
	"fmt"
	"slices"
	"strings"

	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// selectPlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) selectPlatform() (yaml, discovery schema.Validator) {
	fields := append(append(rwFields(), entityCommonFields(s.env, s.log)...),
		f(optional("command_template"), templateV(s.env)),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(schema.Required("options"), schema.EnsureList),
		f(optional("value_template"), templateV(s.env)),
	)
	return platformSchemas(fields)
}

// mqttSelect is MqttSelect.
type mqttSelect struct {
	selectcomp.Entity
	entity.Restore
	mqttEntity

	cmd *commandTemplate
	tpl *valueTemplate
}

func newSelect(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	s := &mqttSelect{}
	s.init(s, m, selectcomp.Domain, "MQTT Select", conf, entry, disc, []string{selectcomp.AttrOptions})
	return s
}

// setupFromConfig is MqttSelect._setup_from_config.
//
// shortcut: the options are kept as their str(); HA compares the payload
// with the options as configured, so a non-string option never matches.
func (s *mqttSelect) setupFromConfig(conf *pyval.Dict) {
	s.Attr.AssumedState = boolOr(conf, "optimistic", false)
	s.AttrOptions = []string{}
	if l, ok := must(conf.GetStr("options")).(*pyval.List); ok {
		for _, o := range l.Items {
			s.AttrOptions = append(s.AttrOptions, pyval.Str(o))
		}
	}
	s.cmd = s.newCommandTemplate(conf, "command_template")
	s.tpl = s.newValueTemplate(conf, "value_template", nil)
}

// messageReceived is _message_received.
func (s *mqttSelect) messageReceived(msg receiveMessage) error {
	p, err := s.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyval.Str(pyPayload(p))
	if trimSpace(payload) == "" {
		s.m.log.Debug(fmt.Sprintf("Ignoring empty payload '%s' after rendering for topic %s", payload, msg.Topic))
		return nil
	}
	if strings.ToLower(payload) == "none" {
		s.AttrCurrentOption = nil
		return nil
	}
	if !slices.Contains(s.AttrOptions, payload) {
		s.m.log.Error(fmt.Sprintf("Invalid option for %s: '%s' (valid options: %s)",
			s.EntityID(), payload, pyval.Repr(optionsList(s.AttrOptions))))
		return nil
	}
	s.AttrCurrentOption = &payload
	return nil
}

func optionsList(o []string) *pyval.List {
	l := pyval.NewList()
	for _, s := range o {
		l.Items = append(l.Items, s)
	}
	return l
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (s *mqttSelect) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	s.addSubscription(out, "state_topic", s.messageReceived, func() any { return nilStrAny(s.AttrCurrentOption) })
	if len(out) == 0 {
		s.Attr.AssumedState = true
	}
	return out
}

func nilStrAny(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// subscribed is the rest of _subscribe_topics.
func (s *mqttSelect) subscribed() {
	s.Mutate(func() {
		if !s.Attr.AssumedState {
			return
		}
		if last := s.LastState(); last != nil {
			st := last.State
			s.AttrCurrentOption = &st
		}
	})
}

// SelectOption is async_select_option.
func (s *mqttSelect) SelectOption(ctx context.Context, option string) error {
	var conf *pyval.Dict
	var cmd *commandTemplate
	s.Mutate(func() { conf, cmd = s.conf, s.cmd })
	payload, err := cmd.render(option)
	if err != nil {
		return err
	}
	var assumed bool
	s.Mutate(func() {
		if assumed = s.Attr.AssumedState; assumed {
			s.AttrCurrentOption = &option
		}
	})
	if assumed {
		entity.WriteState(s)
	}
	return s.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload)
}

// Available implements entity.Entity.
func (s *mqttSelect) Available() bool { return s.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (s *mqttSelect) PrepareToAddToHass(context.Context) error {
	s.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (s *mqttSelect) AddedToHass(ctx context.Context) error {
	if err := s.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	s.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (s *mqttSelect) WillRemoveFromHass(context.Context) { s.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (s *mqttSelect) RemovedFromRegistry(ctx context.Context) { s.removedFromRegistry(ctx) }
