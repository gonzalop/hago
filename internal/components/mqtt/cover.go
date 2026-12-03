package mqtt

// This file is HA's components/mqtt/cover.py.

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// cover are PLATFORM_SCHEMA_MODERN and DISCOVERY_SCHEMA.
func (s *schemas) cover() (yaml, discovery schema.Validator) {
	strOrNone := schema.Any(str, schema.Literal(nil))
	fields := append(append(baseFields(),
		f(optional("command_topic"), validPublishTopic),
		f(optional("device_class"), schema.Any(cover.DeviceClassesSchema, schema.Literal(nil))),
		f(optional("position_topic"), validSubscribeTopic),
		f(optional("name"), strOrNone),
		f(def("optimistic", false), schema.Boolean),
		f(def("payload_close", "CLOSE"), strOrNone),
		f(def("payload_open", "OPEN"), strOrNone),
		f(def("payload_stop", "STOP"), strOrNone),
		f(def("position_closed", int64(0)), schema.Int),
		f(def("position_open", int64(100)), schema.Int),
		f(def("retain", false), schema.Boolean),
		f(optional("set_position_template"), templateV(s.env)),
		f(optional("set_position_topic"), validPublishTopic),
		f(def("state_closed", cover.StateClosed), str),
		f(def("state_closing", cover.StateClosing), str),
		f(def("state_open", cover.StateOpen), str),
		f(def("state_opening", cover.StateOpening), str),
		f(def("state_stopped", "stopped"), str),
		f(optional("state_topic"), validSubscribeTopic),
		f(def("tilt_closed_value", int64(0)), schema.Int),
		f(optional("tilt_command_topic"), validPublishTopic),
		f(def("tilt_max", int64(100)), schema.Int),
		f(def("tilt_min", int64(0)), schema.Int),
		f(def("tilt_opened_value", int64(100)), schema.Int),
		f(def("tilt_optimistic", false), schema.Boolean),
		f(optional("tilt_status_topic"), validSubscribeTopic),
		f(optional("tilt_status_template"), templateV(s.env)),
		f(optional("value_template"), templateV(s.env)),
		f(optional("position_template"), templateV(s.env)),
		f(optional("tilt_command_template"), templateV(s.env)),
		f(def("payload_stop_tilt", "STOP"), strOrNone),
	), entityCommonFields(s.env, s.log)...)
	return platformSchemas(fields, validateCover)
}

// validateCover is validate_options: a template or set topic needs its
// topic.
func validateCover(v any) (any, error) {
	conf := v.(*pyval.Dict)
	for _, p := range [][2]string{
		{"set_position_topic", "position_topic"},
		{"value_template", "state_topic"},
		{"position_template", "position_topic"},
		{"set_position_template", "set_position_topic"},
		{"tilt_command_template", "tilt_command_topic"},
		{"tilt_status_template", "tilt_status_topic"},
	} {
		_, has := conf.GetStr(p[0])
		_, needed := conf.GetStr(p[1])
		if has && !needed {
			return nil, schema.Errorf(fmt.Sprintf("'%s' must be set together with '%s'.", p[0], p[1]))
		}
	}
	return conf, nil
}

// mqttCover is MqttCover.
type mqttCover struct {
	cover.Entity
	mqttEntity

	optimistic, tiltOptimistic   bool
	tiltClosedPct, tiltOpenPct   int64
	posRange, tiltRange          [2]float64
	valueTpl, getPosTpl, tiltTpl *valueTemplate
	setPosTpl, setTiltTpl        *commandTemplate
}

func newCover(m *MQTT, conf *pyval.Dict, entry *configentries.Entry, disc *discoveryPayload) platformEntity {
	c := &mqttCover{}
	c.init(c, m, cover.Domain, "MQTT Cover", conf, entry, disc,
		[]string{cover.AttrCurrentPosition, cover.AttrCurrentTiltPosition})
	return c
}

// cfgInt is a config int (schema.Int keeps a bool).
func cfgInt(conf *pyval.Dict, key string) int64 {
	switch v := must(conf.GetStr(key)).(type) {
	case bool:
		if v {
			return 1
		}
		return 0
	case int64:
		return v
	}
	return 0
}

func hasKey(conf *pyval.Dict, key string) bool {
	v, ok := conf.GetStr(key)
	return ok && v != nil
}

// toPercentage is ranged_value_to_percentage.
func toPercentage(r [2]float64, v float64) int64 {
	return int64(color.ScaleRangedValueToIntRange(r, [2]float64{1, 100}, v))
}

// fromPercentage is round(percentage_to_ranged_value(r, pct)).
func fromPercentage(r [2]float64, pct int64) int64 {
	return int64(math.RoundToEven(color.ScaleToRangedValue([2]float64{1, 100}, r, float64(pct))))
}

// setupFromConfig is MqttCover._setup_from_config.
//
// shortcut: equal tilt_min and tilt_max (or position_closed and
// position_open) make an empty range; HA fails to set the entity up with
// a ZeroDivisionError, hago gets meaningless percentages.
func (c *mqttCover) setupFromConfig(conf *pyval.Dict) {
	c.posRange = [2]float64{float64(cfgInt(conf, "position_closed") + 1), float64(cfgInt(conf, "position_open"))}
	c.tiltRange = [2]float64{float64(cfgInt(conf, "tilt_min") + 1), float64(cfgInt(conf, "tilt_max"))}
	c.tiltClosedPct = min(max(toPercentage(c.tiltRange, float64(cfgInt(conf, "tilt_closed_value"))), 0), 100)
	c.tiltOpenPct = min(max(toPercentage(c.tiltRange, float64(cfgInt(conf, "tilt_opened_value"))), 0), 100)
	// shortcut: MQTT cover open_tilt_position/closed_tilt_positions/tilt_start_angle/tilt_end_angle config options are not yet supported; legacy tilt_opened_value/tilt_closed_value are mapped to capability attributes.
	closedAtEnd := c.tiltClosedPct == 0 || c.tiltClosedPct == 100
	var closedPositions []int64
	if closedAtEnd {
		closedPositions = []int64{c.tiltClosedPct}
	} else if c.tiltOpenPct == 0 {
		closedPositions = []int64{100}
	} else {
		closedPositions = []int64{0}
	}
	consistent := !slices.Contains(closedPositions, c.tiltOpenPct)
	if consistent {
		openPos := c.tiltOpenPct
		c.AttrOpenTiltPosition = &openPos
	} else {
		c.AttrOpenTiltPosition = nil
	}
	if consistent && closedAtEnd {
		c.AttrClosedTiltPositions = closedPositions
	} else {
		c.AttrClosedTiltPositions = nil
	}
	c.AttrTiltStartAngle = nil
	c.AttrTiltEndAngle = nil
	set, get := hasKey(conf, "set_position_topic"), hasKey(conf, "position_topic")
	cmd, state := hasKey(conf, "command_topic"), hasKey(conf, "state_topic")
	tiltCmd, tiltStatus := hasKey(conf, "tilt_command_topic"), hasKey(conf, "tilt_status_topic")
	noPosition, optimisticPosition := !set && !get, set && !get
	noState, optimisticState := !cmd && !state, cmd && !state
	noTilt, optimisticTilt := !tiltCmd && !tiltStatus, tiltCmd && !tiltStatus
	c.optimistic = conf.BoolOr("optimistic", false) ||
		((noPosition || optimisticPosition) && (noState || optimisticState) && (noTilt || optimisticTilt))
	c.Attr.AssumedState = c.optimistic
	c.tiltOptimistic = conf.BoolOr("tilt_optimistic", false) || !tiltStatus

	attrs := map[string]any{
		"position_open":   must(conf.GetStr("position_open")),
		"position_closed": must(conf.GetStr("position_closed")),
		"tilt_min":        must(conf.GetStr("tilt_min")),
		"tilt_max":        must(conf.GetStr("tilt_max")),
	}
	c.valueTpl = c.newValueTemplate(conf, "value_template", nil)
	c.setPosTpl = c.newCommandTemplate(conf, "set_position_template")
	c.getPosTpl = c.newValueTemplate(conf, "position_template", attrs)
	c.setTiltTpl = c.newCommandTemplate(conf, "tilt_command_template")
	c.tiltTpl = c.newValueTemplate(conf, "tilt_status_template", attrs)
	c.Attr.DeviceClass = entity.Set(optStr(conf, "device_class"))

	var sf int64
	if cmd {
		if hasKey(conf, "payload_open") {
			sf |= cover.FeatureOpen
		}
		if hasKey(conf, "payload_close") {
			sf |= cover.FeatureClose
		}
		if hasKey(conf, "payload_stop") {
			sf |= cover.FeatureStop
		}
	}
	if set {
		sf |= cover.FeatureSetPosition
	}
	if tiltCmd {
		sf |= cover.FeatureOpenTilt | cover.FeatureCloseTilt | cover.FeatureStopTilt | cover.FeatureSetTiltPosition
	}
	c.Attr.SupportedFeatures = &sf
}

// updateState is _update_state; "" resets the state to unknown.
func (c *mqttCover) updateState(state string) {
	if state == "" {
		c.AttrIsClosed = nil
	} else {
		c.AttrIsClosed = new(state == cover.StateClosed)
	}
	c.AttrIsOpening = new(state == cover.StateOpening)
	c.AttrIsClosing = new(state == cover.StateClosing)
}

// tiltReceived is _tilt_message_received.
func (c *mqttCover) tiltReceived(msg receiveMessage) error {
	p, err := c.tiltTpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(pyPayload(p)) {
		c.m.log.Debug(fmt.Sprintf("Ignoring empty tilt message from '%s'", msg.Topic))
		return nil
	}
	return c.tiltPayloadReceived(pyPayload(p))
}

// stateReceived is _state_message_received.
func (c *mqttCover) stateReceived(msg receiveMessage) error {
	p, err := c.valueTpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	if !pyval.Truthy(pyPayload(p)) {
		c.m.log.Debug(fmt.Sprintf("Ignoring empty state message from '%s'", msg.Topic))
		return nil
	}
	payload, isStr := p.(string)
	conf := c.conf
	var state string
	switch {
	case !isStr:
		c.m.log.Warn("Payload is not supported (e.g. open, closed, opening, closing, stopped): " + pyval.Str(pyPayload(p)))
		return nil
	case payload == getStr(conf, "state_stopped", ""):
		var closed bool
		if hasKey(conf, "position_topic") {
			closed = pyval.Equal(c.AttrCurrentCoverPosition, int64(0))
		} else {
			st := c.Entity.State()
			closed = st == cover.StateClosed || st == cover.StateClosing
		}
		state = cover.StateOpen
		if closed {
			state = cover.StateClosed
		}
	case payload == getStr(conf, "state_opening", ""):
		state = cover.StateOpening
	case payload == getStr(conf, "state_closing", ""):
		state = cover.StateClosing
	case payload == getStr(conf, "state_open", ""):
		state = cover.StateOpen
	case payload == getStr(conf, "state_closed", ""):
		state = cover.StateClosed
	case payload == payloadNone:
	default:
		c.m.log.Warn("Payload is not supported (e.g. open, closed, opening, closing, stopped): " + payload)
		return nil
	}
	c.updateState(state)
	return nil
}

// pyFloat is float(v); ok is false (with the warning logged) on a
// ValueError, the other errors are returned.
func (c *mqttCover) pyFloat(v any) (float64, bool, error) {
	x, err := pyval.PyFloat(v)
	if err == nil {
		return x, true, nil
	}
	if pe, isPy := err.(*pyval.Error); isPy && pe.Kind == "ValueError" {
		c.m.log.Warn(fmt.Sprintf("Payload '%s' is not numeric", pyval.Str(v)))
		return 0, false, nil
	}
	return 0, false, err
}

// positionReceived is _position_message_received.
//
// shortcut: a payload float() raises other than ValueError for (None, a
// list, an infinite tilt) is logged as a warning; HA's callback raises.
func (c *mqttCover) positionReceived(msg receiveMessage) error {
	p, err := c.getPosTpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	payload := pyPayload(p)
	if !pyval.Truthy(payload) {
		c.m.log.Debug(fmt.Sprintf("Ignoring empty position message from '%s'", msg.Topic))
		return nil
	}
	var raw []byte
	switch x := payload.(type) {
	case string:
		raw = []byte(x)
	case pyval.Bytes:
		raw = x
	}
	if j, err := pyval.FromJSON(raw); err == nil {
		if d, ok := j.(*pyval.Dict); ok && d.Len() > 0 {
			pos, ok := d.GetStr("position")
			if !ok {
				c.m.log.Warn("Template (position_template) returned JSON without position attribute")
				return nil
			}
			if tilt, ok := d.GetStr("tilt_position"); ok {
				if !c.conf.BoolOr("tilt_optimistic", false) {
					c.tiltOptimistic = false
				}
				if err := c.tiltPayloadReceived(tilt); err != nil {
					return err
				}
			}
			payload = pos
		}
	}
	x, ok, err := c.pyFloat(payload)
	if !ok {
		return err
	}
	pos := min(100, max(0, toPercentage(c.posRange, x)))
	c.AttrCurrentCoverPosition = pos
	if !hasKey(c.conf, "state_topic") {
		state := cover.StateOpen
		if pos == 0 {
			state = cover.StateClosed
		}
		c.updateState(state)
	}
	return nil
}

// tiltPayloadReceived is tilt_payload_received.
func (c *mqttCover) tiltPayloadReceived(v any) error {
	x, ok, err := c.pyFloat(v)
	if !ok {
		return err
	}
	if math.IsNaN(x) {
		// round() raises ValueError.
		c.m.log.Warn(fmt.Sprintf("Payload '%s' is not numeric", pyval.Str(v)))
		return nil
	}
	if math.IsInf(x, 0) {
		return pyval.Errorf("OverflowError", "cannot convert float infinity to integer")
	}
	payload := int64(math.RoundToEven(x))
	lo, hi := cfgInt(c.conf, "tilt_min"), cfgInt(c.conf, "tilt_max")
	if (lo <= payload && payload <= hi) || (hi <= payload && payload <= lo) {
		c.AttrCurrentCoverTiltPosition = toPercentage(c.tiltRange, float64(payload))
		return nil
	}
	c.m.log.Warn(fmt.Sprintf("Payload '%d' is out of range, must be between '%s' and '%s' inclusive",
		payload, pyval.Str(must(c.conf.GetStr("tilt_min"))), pyval.Str(must(c.conf.GetStr("tilt_max")))))
	return nil
}

// prepareSubscribeTopics is _prepare_subscribe_topics.
func (c *mqttCover) prepareSubscribeTopics() map[string]subSpec {
	out := map[string]subSpec{}
	state := func() any {
		return []any{pyval.Ptr(c.AttrIsClosed), pyval.Ptr(c.AttrIsClosing), pyval.Ptr(c.AttrIsOpening)}
	}
	c.addSubscription(out, "position_topic", c.positionReceived, func() any {
		return []any{c.AttrCurrentCoverPosition, c.AttrCurrentCoverTiltPosition, state()}
	})
	c.addSubscription(out, "state_topic", c.stateReceived, state)
	c.addSubscription(out, "tilt_status_topic", c.tiltReceived, func() any { return c.AttrCurrentCoverTiltPosition })
	return out
}

// snapshot returns the config under the attribute lock.
func (c *mqttCover) snapshot() (conf *pyval.Dict) {
	c.Mutate(func() { conf = c.conf })
	return conf
}

// optimisticWrite runs fn under the attribute lock when cond holds and
// writes the state.
func (c *mqttCover) optimisticWrite(cond func() bool, fn func()) {
	var ok bool
	c.Mutate(func() {
		if ok = cond(); ok {
			fn()
		}
	})
	if ok {
		entity.WriteState(c)
	}
}

func (c *mqttCover) isOptimistic() bool     { return c.optimistic }
func (c *mqttCover) isTiltOptimistic() bool { return c.tiltOptimistic }

// openClose is async_open_cover and async_close_cover.
func (c *mqttCover) openClose(ctx context.Context, open bool) error {
	conf := c.snapshot()
	key, state, pos := "payload_close", cover.StateClosed, int64(0)
	if open {
		key, state, pos = "payload_open", cover.StateOpen, 100
	}
	if err := c.publishWithConfig(ctx, getStr(conf, "command_topic", ""), must(conf.GetStr(key))); err != nil {
		return err
	}
	c.optimisticWrite(c.isOptimistic, func() {
		c.updateState(state)
		if getStr(conf, "position_topic", "") != "" {
			c.AttrCurrentCoverPosition = pos
		}
	})
	return nil
}

// OpenCover is async_open_cover.
func (c *mqttCover) OpenCover(ctx context.Context, _ *pyval.Dict) error {
	return c.openClose(ctx, true)
}

// CloseCover is async_close_cover.
func (c *mqttCover) CloseCover(ctx context.Context, _ *pyval.Dict) error {
	return c.openClose(ctx, false)
}

// StopCover is async_stop_cover.
func (c *mqttCover) StopCover(ctx context.Context, _ *pyval.Dict) error {
	conf := c.snapshot()
	return c.publishWithConfig(ctx, getStr(conf, "command_topic", ""), must(conf.GetStr("payload_stop")))
}

// templateVars are the variables of the set position and tilt templates.
func (c *mqttCover) templateVars(conf *pyval.Dict, key string, value any) map[string]any {
	return map[string]any{
		key:               value,
		"entity_id":       c.EntityID(),
		"position_open":   must(conf.GetStr("position_open")),
		"position_closed": must(conf.GetStr("position_closed")),
		"tilt_min":        must(conf.GetStr("tilt_min")),
		"tilt_max":        must(conf.GetStr("tilt_max")),
	}
}

// tiltTo is async_open_cover_tilt and async_close_cover_tilt.
func (c *mqttCover) tiltTo(ctx context.Context, open bool) error {
	var (
		conf       *pyval.Dict
		setTiltTpl *commandTemplate
	)
	c.Mutate(func() {
		conf = c.conf
		setTiltTpl = c.setTiltTpl
	})
	key := "tilt_closed_value"
	if open {
		key = "tilt_opened_value"
	}
	value := must(conf.GetStr(key))
	payload, err := setTiltTpl.renderVars(value, c.templateVars(conf, "tilt_position", value))
	if err != nil {
		return err
	}
	if err := c.publishWithConfig(ctx, getStr(conf, "tilt_command_topic", ""), payload); err != nil {
		return err
	}
	c.optimisticWrite(c.isTiltOptimistic, func() {
		c.AttrCurrentCoverTiltPosition = c.tiltClosedPct
		if open {
			c.AttrCurrentCoverTiltPosition = c.tiltOpenPct
		}
	})
	return nil
}

// OpenCoverTilt is async_open_cover_tilt.
func (c *mqttCover) OpenCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	return c.tiltTo(ctx, true)
}

// CloseCoverTilt is async_close_cover_tilt.
func (c *mqttCover) CloseCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	return c.tiltTo(ctx, false)
}

// SetCoverTiltPosition is async_set_cover_tilt_position.
func (c *mqttCover) SetCoverTiltPosition(ctx context.Context, params *pyval.Dict) error {
	var (
		conf       *pyval.Dict
		setTiltTpl *commandTemplate
		tiltRange  [2]float64
	)
	c.Mutate(func() {
		conf = c.conf
		setTiltTpl = c.setTiltTpl
		tiltRange = c.tiltRange
	})
	pct := must(params.GetStr(cover.AttrTiltPosition)).(int64)
	payload, err := setTiltTpl.renderVars(fromPercentage(tiltRange, pct), c.templateVars(conf, "tilt_position", pct))
	if err != nil {
		return err
	}
	if err := c.publishWithConfig(ctx, getStr(conf, "tilt_command_topic", ""), payload); err != nil {
		return err
	}
	c.optimisticWrite(c.isTiltOptimistic, func() {
		c.m.log.Debug("Set tilt value optimistic")
		c.AttrCurrentCoverTiltPosition = pct
	})
	return nil
}

// StopCoverTilt is async_stop_cover_tilt.
func (c *mqttCover) StopCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	conf := c.snapshot()
	return c.publishWithConfig(ctx, getStr(conf, "tilt_command_topic", ""), must(conf.GetStr("payload_stop_tilt")))
}

// SetCoverPosition is async_set_cover_position.
func (c *mqttCover) SetCoverPosition(ctx context.Context, params *pyval.Dict) error {
	var (
		conf      *pyval.Dict
		setPosTpl *commandTemplate
		posRange  [2]float64
	)
	c.Mutate(func() {
		conf = c.conf
		setPosTpl = c.setPosTpl
		posRange = c.posRange
	})
	pct := must(params.GetStr(cover.AttrPosition)).(int64)
	payload, err := setPosTpl.renderVars(fromPercentage(posRange, pct), c.templateVars(conf, "position", pct))
	if err != nil {
		return err
	}
	if err := c.publishWithConfig(ctx, getStr(conf, "set_position_topic", ""), payload); err != nil {
		return err
	}
	c.optimisticWrite(c.isOptimistic, func() {
		state := cover.StateOpen
		if pct <= cfgInt(conf, "position_closed") {
			state = cover.StateClosed
		}
		c.updateState(state)
		c.AttrCurrentCoverPosition = pct
	})
	return nil
}

// ToggleCoverTilt is async_toggle_tilt.
func (c *mqttCover) ToggleCoverTilt(ctx context.Context, _ *pyval.Dict) error {
	var closed bool
	c.Mutate(func() {
		p, ok := c.AttrCurrentCoverTiltPosition.(int64)
		closed = ok && p <= c.tiltClosedPct
	})
	return c.tiltTo(ctx, closed)
}

// Available implements entity.Entity.
func (c *mqttCover) Available() bool { return c.available() }

// PrepareToAddToHass implements entity.PreparingToAdd.
func (c *mqttCover) PrepareToAddToHass(context.Context) error {
	c.prepareToAdd()
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (c *mqttCover) AddedToHass(context.Context) error {
	c.addedToHass()
	return nil
}

// WillRemoveFromHass implements entity.WillRemoveFromHass.
func (c *mqttCover) WillRemoveFromHass(context.Context) { c.willRemove() }

// RemovedFromRegistry implements entity.RemovedFromRegistry.
func (c *mqttCover) RemovedFromRegistry(ctx context.Context) { c.removedFromRegistry(ctx) }
