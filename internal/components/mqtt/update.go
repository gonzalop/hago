package mqtt

// This file is HA's components/mqtt/update.py.

import (
	"context"
	"fmt"

	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// update are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) update() (yaml, discovery schema.Validator) {
	fields := append(append(roFields(s.env),
		f(optional("command_topic"), validPublishTopic),
		f(optional("device_class"), schema.Any(update.DeviceClassesSchema, schema.Literal(nil))),
		f(def("display_precision", int64(0)), schema.PositiveInt),
		f(optional("latest_version_template"), templateV(s.env)),
		f(optional("latest_version_topic"), validSubscribeTopic),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(optional("payload_install"), str),
		f(optional("release_summary"), str),
		f(optional("release_url"), str),
		f(def("retain", false), schema.Boolean),
		f(optional("title"), str),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// updateJSONSchema is MQTT_JSON_UPDATE_SCHEMA.
var updateJSONSchema = schema.NewDict(schema.PreventExtra,
	f(optional("installed_version"), str),
	f(optional("latest_version"), str),
	f(optional("title"), str),
	f(optional("release_summary"), str),
	f(optional("release_url"), schema.URL),
	f(optional("entity_picture"), schema.URL),
	f(optional("in_progress"), schema.Boolean),
	f(optional("update_percentage"), schema.Any(schema.Range(schema.RangeOpts{Min: int64(0), Max: int64(100)}),
		schema.Literal(nil))),
).Validate

// mqttUpdate is MqttUpdate.
type mqttUpdate struct {
	update.Entity
	mqttEntity

	tpl, latestTpl *valueTemplate
}

func newUpdate(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	u := &mqttUpdate{}
	u.init(u, m, update.Domain, "MQTT Update", conf, entry, disc, nil)
	return u
}

// EntityPicture is _attr_entity_picture (not the brand icon).
func (u *mqttUpdate) EntityPicture() *string { return u.Attr.EntityPicture }

// setupFromConfig is MqttUpdate._setup_from_config.
func (u *mqttUpdate) setupFromConfig(conf *pyval.Dict) {
	u.Attr.DeviceClass = entity.Set(optStr(conf, "device_class"))
	p := cfgInt(conf, "display_precision")
	u.AttrDisplayPrecision = &p
	u.AttrReleaseSummary = optStr(conf, "release_summary")
	u.AttrReleaseURL = optStr(conf, "release_url")
	u.AttrTitle = optStr(conf, "title")
	u.tpl = u.newValueTemplate(conf, "value_template", nil)
	u.latestTpl = u.newValueTemplate(conf, "latest_version_template", nil)
	sf := update.FeatureProgress
	if v, ok := conf.GetStr("command_topic"); ok && v != nil {
		sf |= update.FeatureInstall
	}
	u.Attr.SupportedFeatures = &sf
}

// stateReceived is _handle_state_message_received.
func (u *mqttUpdate) stateReceived(msg receiveMessage) error {
	p, err := u.tpl.render(msg.Payload, sentinelDefault)
	if err != nil {
		return err
	}
	if p == sentinelDefault {
		u.m.log.Warn(fmt.Sprintf("Unable to process payload '%s' for topic %s, with value template '%s'",
			pyval.Str(pyPayload(msg.Payload)), msg.Topic, u.tpl.t))
		return nil
	}
	payload := pyPayload(p)
	if !pyval.Truthy(payload) || payload == "{}" {
		u.m.log.Debug(fmt.Sprintf("Ignoring empty payload '%s' after rendering for topic %s", pyval.Str(payload), msg.Topic))
		return nil
	}
	var raw []byte
	switch x := payload.(type) {
	case string:
		raw = []byte(x)
	case pyval.Bytes:
		raw = x
	}
	data := pyval.NewDict()
	if j, err := pyval.FromJSON(raw); err != nil {
		u.m.log.Debug(fmt.Sprintf("No valid (JSON) payload detected after processing payload '%s' on topic '%s' for entity '%s'",
			pyval.Str(payload), msg.Topic, u.EntityID()))
		_ = data.Set("installed_version", pyval.Str(payload))
	} else if d, ok := j.(*pyval.Dict); ok {
		v, err := updateJSONSchema(d)
		if err != nil {
			u.m.log.Warn(fmt.Sprintf("Schema violation after processing payload '%s' on topic '%s' for entity '%s': %s",
				pyval.Str(payload), msg.Topic, u.EntityID(), err))
			return nil
		}
		data = v.(*pyval.Dict)
	} else {
		_ = data.Set("installed_version", pyval.Str(payload))
	}
	setStr := func(key string, dst **string) {
		if v, ok := data.GetStr(key); ok {
			*dst = nilStr(v)
		}
	}
	setStr("installed_version", &u.AttrInstalledVersion)
	setStr("latest_version", &u.AttrLatestVersion)
	setStr("title", &u.AttrTitle)
	setStr("release_summary", &u.AttrReleaseSummary)
	setStr("release_url", &u.AttrReleaseURL)
	setStr("entity_picture", &u.Attr.EntityPicture)
	if v, ok := data.GetStr("update_percentage"); ok {
		u.AttrUpdatePercentage = v
		u.AttrInProgress = entity.Set(new(v != nil))
	}
	if v, ok := data.GetStr("in_progress"); ok {
		b, _ := v.(bool)
		u.AttrInProgress = entity.Set(&b)
	}
	return nil
}

// latestReceived is _handle_latest_version_received.
func (u *mqttUpdate) latestReceived(msg receiveMessage) error {
	v, err := u.latestTpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if s, ok := pyPayload(v).(string); ok && s != "" {
		u.AttrLatestVersion = &s
	}
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (u *mqttUpdate) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	u.addSubscription(out, "state_topic", u.stateReceived, func() any {
		ip, _ := u.AttrInProgress.Get()
		return [8]any{pyval.Ptr(u.Attr.EntityPicture), pyval.Ptr(ip), pyval.Ptr(u.AttrInstalledVersion),
			pyval.Ptr(u.AttrLatestVersion), pyval.Ptr(u.AttrTitle), pyval.Ptr(u.AttrReleaseSummary),
			pyval.Ptr(u.AttrReleaseURL), u.AttrUpdatePercentage}
	})
	u.addSubscription(out, "latest_version_topic", u.latestReceived, func() any { return pyval.Ptr(u.AttrLatestVersion) })
	return out
}

// Install is async_install.
func (u *mqttUpdate) Install(ctx context.Context, _ *string, _ bool) error {
	var conf *pyval.Dict
	u.Mutate(func() { conf = u.conf })
	payload, ok := conf.GetStr("payload_install")
	if !ok {
		// shortcut: the KeyError text, not Python's traceback.
		return pyval.Errorf("KeyError", "'payload_install'")
	}
	return u.publishWithConfig(ctx, getStr(conf, "command_topic", ""), payload)
}

// Available implements entity.Entity.
func (u *mqttUpdate) Available() bool { return u.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (u *mqttUpdate) PrepareToAddToHass(context.Context) error {
	u.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (u *mqttUpdate) AddedToHass(ctx context.Context) error {
	if err := u.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	u.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (u *mqttUpdate) WillRemoveFromHass(context.Context) { u.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (u *mqttUpdate) RemovedFromRegistry(ctx context.Context) { u.removedFromRegistry(ctx) }
