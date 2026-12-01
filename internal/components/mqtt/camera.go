package mqtt

// This file is HA's components/mqtt/camera.py.

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// camera are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) camera() (yaml, discovery schema.Validator) {
	fields := append(append(baseFields(),
		f(optional("name"), schema.Any(str, schema.Literal(nil))),
		f(schema.Required("topic"), validSubscribeTopic),
		f(optional("image_encoding"), schema.Literal("b64")),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields)
}

// mqttCamera is MqttCamera.
type mqttCamera struct {
	camera.Entity
	mqttEntity

	b64       bool
	lastImage atomic.Pointer[[]byte]
}

func newCamera(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	c := &mqttCamera{}
	c.init(c, m, camera.Domain, "MQTT Camera", conf, entry, disc,
		[]string{camera.AttrAccessToken, camera.AttrBrand, camera.AttrModelName, camera.AttrMotionDetection})
	return c
}

// setupFromConfig is MqttCamera._setup_from_config.
func (c *mqttCamera) setupFromConfig(conf *pyval.Dict) {
	_, c.b64 = conf.GetStr("image_encoding")
}

// b64val is the base64 alphabet's value of c.
func b64val(c byte) (byte, bool) {
	switch {
	case c >= 'A' && c <= 'Z':
		return c - 'A', true
	case c >= 'a' && c <= 'z':
		return c - 'a' + 26, true
	case c >= '0' && c <= '9':
		return c - '0' + 52, true
	case c == '+':
		return 62, true
	case c == '/':
		return 63, true
	}
	return 0, false
}

// b64decode is base64.b64decode without validate (binascii.a2b_base64,
// not strict): characters outside the alphabet are dropped, padding only
// counts at the end.
func b64decode(p []byte) ([]byte, error) {
	var out []byte
	if n := len(p) / 4 * 3; n > 0 {
		out = make([]byte, 0, n)
	}
	quad, pads := 0, 0
	var left byte
	for _, c := range p {
		if c == '=' {
			pads++
			continue
		}
		v, ok := b64val(c)
		if !ok {
			continue
		}
		pads = 0
		switch quad {
		case 0:
			left, quad = v, 1
		case 1:
			out = append(out, left<<2|v>>4)
			left, quad = v&0xf, 2
		case 2:
			out = append(out, left<<4|v>>2)
			left, quad = v&3, 3
		case 3:
			out = append(out, left<<6|v)
			quad = 0
		}
	}
	switch {
	case quad == 1:
		return nil, fmt.Errorf("Invalid base64-encoded string: number of data characters (%d) cannot be 1 more than a multiple of 4",
			len(out)/3*4+1)
	case quad != 0 && quad+pads < 4:
		return nil, errors.New("Incorrect padding")
	}
	return out, nil
}

// imageReceived is _image_received.
func (c *mqttCamera) imageReceived(msg receiveMessage) error {
	raw, _ := msg.Payload.([]byte)
	img := raw
	if c.b64 {
		var err error
		if img, err = b64decode(raw); err != nil {
			// binascii.Error escapes the callback.
			// shortcut: the message without the traceback.
			c.m.log.Error(fmt.Sprintf("Exception in _image_received when handling msg on '%s': '%s'",
				msg.Topic, pyval.Str(pyPayload(msg.Payload))))
			return nil
		}
	}
	c.lastImage.Store(&img)
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics: the payload is
// bytes (disable_encoding) and the state is never written.
func (c *mqttCamera) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	c.addSubscription(out, "topic", c.imageReceived, nil)
	if s, ok := out["topic"]; ok {
		s.encoding = ""
		out["topic"] = s
	}
	return out
}

// CameraImage implements camera.Camera: the last image received.
func (c *mqttCamera) CameraImage(context.Context, *int, *int) ([]byte, error) {
	if p := c.lastImage.Load(); p != nil {
		return *p, nil
	}
	return nil, nil
}

// Available implements entity.Entity.
func (c *mqttCamera) Available() bool { return c.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (c *mqttCamera) PrepareToAddToHass(context.Context) error {
	c.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (c *mqttCamera) AddedToHass(context.Context) error {
	c.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (c *mqttCamera) WillRemoveFromHass(context.Context) { c.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (c *mqttCamera) RemovedFromRegistry(ctx context.Context) { c.removedFromRegistry(ctx) }
