package mqtt

// This file is HA's components/mqtt/image.py.

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/gonzalop/hago/internal/components/image"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// imagePlatform are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) imagePlatform() (yaml, discovery schema.Validator) {
	fields := append(append(baseFields(),
		f(optional("content_type"), str),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(schema.Exclusive("url_topic", "image_topic"), validSubscribeTopic),
		f(schema.Exclusive("image_topic", "image_topic"), validSubscribeTopic),
		f(optional("image_encoding"), schema.In("b64", "raw")),
		f(optional("url_template"), templateV(s.env)),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields, validateImageTopicRequired)
}

func validateImageTopicRequired(v any) (any, error) {
	d := v.(*pyval.Dict)
	_, hasImg := d.GetStr("image_topic")
	_, hasURL := d.GetStr("url_topic")
	if !hasImg && !hasURL {
		return nil, schema.Errorf("Expected one of [`image_topic`, `url_topic`], got none")
	}
	if _, hasCT := d.GetStr("content_type"); hasCT && hasURL {
		return nil, schema.Errorf("Option `content_type` can not be used together with `url_topic`")
	}
	return v, nil
}

// mqttImage is MqttImage.
type mqttImage struct {
	image.Entity
	mqttEntity

	hasImageTopic atomic.Bool
	b64           bool
	lastImage     atomic.Pointer[[]byte]
	urlTpl        *valueTemplate
	writeSeq      int
}

func newImage(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	i := &mqttImage{}
	i.init(i, m, image.Domain, "MQTT Image", conf, entry, disc, nil)
	return i
}

// setupFromConfig is MqttImage._setup_from_config.
func (i *mqttImage) setupFromConfig(conf *pyval.Dict) {
	_, hasImg := conf.GetStr("image_topic")
	i.hasImageTopic.Store(hasImg)
	if hasImg {
		i.SetContentType(getStr(conf, "content_type", image.DefaultContentType))
	}
	if _, hasURL := conf.GetStr("url_topic"); hasURL {
		i.SetImageURL(entity.Set[*string](nil))
	} else {
		i.SetImageURL(entity.Opt[*string]{})
	}
	i.b64 = getStr(conf, "image_encoding", "") == "b64"
	i.urlTpl = i.newValueTemplate(conf, "url_template", nil)
}

// imageDataReceived is MqttImage._image_data_received.
func (i *mqttImage) imageDataReceived(msg receiveMessage) error {
	raw, _ := msg.Payload.([]byte)
	img := raw
	if i.b64 {
		var err error
		if img, err = b64decode(raw); err != nil {
			i.m.log.Error(fmt.Sprintf("Error processing image data received at topic %s: %s",
				msg.Topic, err))
			i.lastImage.Store(nil)
			i.SetImageLastUpdated(i.m.hass.Now())
			i.writeSeq++
			return nil
		}
	}
	i.lastImage.Store(&img)
	i.SetImageLastUpdated(i.m.hass.Now())
	i.writeSeq++
	return nil
}

// imageURLReceived is MqttImage._image_from_url_request_received.
func (i *mqttImage) imageURLReceived(msg receiveMessage) error {
	rendered, err := i.urlTpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	validURL, verr := schema.URL(rendered)
	if verr != nil {
		// Mirror cv.url validation failure without aborting state timestamp update.
		i.m.log.Error(fmt.Sprintf("Invalid image URL '%s' received at topic %s",
			strings.TrimSpace(pyval.Str(pyPayload(msg.Payload))), msg.Topic))
	} else {
		u := pyval.Str(validURL)
		i.SetImageURL(entity.Set(&u))
	}
	i.SetImageLastUpdated(i.m.hass.Now())
	i.ClearCachedImage()
	i.writeSeq++
	return nil
}

// prepareSubscribeTopics is MqttImage._prepare_subscribe_topics.
func (i *mqttImage) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	track := func() any { return i.writeSeq }
	i.addSubscription(out, "image_topic", i.imageDataReceived, track)
	if s, ok := out["image_topic"]; ok {
		s.encoding = ""
		out["image_topic"] = s
	}
	i.addSubscription(out, "url_topic", i.imageURLReceived, track)
	return out
}

// AsyncImage overrides image.Entity.AsyncImage to return cached bytes when
// configured with image_topic.
func (i *mqttImage) AsyncImage(ctx context.Context) ([]byte, error) {
	if i.hasImageTopic.Load() {
		if p := i.lastImage.Load(); p != nil {
			return *p, nil
		}
		return nil, nil
	}
	return i.Entity.AsyncImage(ctx)
}

// Available implements entity.Entity.
func (i *mqttImage) Available() bool { return i.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (i *mqttImage) PrepareToAddToHass(context.Context) error {
	i.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (i *mqttImage) AddedToHass(context.Context) error {
	i.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (i *mqttImage) WillRemoveFromHass(context.Context) { i.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (i *mqttImage) RemovedFromRegistry(ctx context.Context) { i.removedFromRegistry(ctx) }
