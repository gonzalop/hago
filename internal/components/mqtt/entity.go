package mqtt

// This file is HA's components/mqtt/entity.py (the mixins and MqttEntity),
// subscription.py and MqttValueTemplate of models.py.

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/slug"
	"github.com/gonzalop/hago/internal/template"
)

// attributesBlocked is MQTT_ATTRIBUTES_BLOCKED.
var attributesBlocked = []string{
	"available", "device_info", "entity_category", "entity_id", "entity_registry_enabled_default",
	"extra_state_attributes", "force_update", "should_poll", "state", "unique_id",
	"assumed_state", "device_class", "entity_picture", "friendly_name", "icon", "supported_features",
	"unit_of_measurement",
}

// receiveMessage is ReceiveMessage with the decoded payload: a string, or
// []byte for an empty encoding.
type receiveMessage struct {
	Topic           string
	Payload         any
	QoS             byte
	Retain          bool
	SubscribedTopic string
	Timestamp       time.Time
}

// sentinel is PayloadSentinel.
type sentinel string

const (
	sentinelNone    sentinel = "none"
	sentinelDefault sentinel = "default"
)

// templateException is MqttValueTemplateException.
type templateException struct{ msg string }

func (e *templateException) Error() string { return e.msg }

// jinjaErrors are the jinja2.TemplateError classes (and RecursionError)
// Template.async_render_with_possible_json_value logs and absorbs.
var jinjaErrors = []string{"TemplateSyntaxError", "UndefinedError", "TemplateRuntimeError", "TemplateAssertionError",
	"SecurityError", "TemplateNotFound", "RecursionError"}

// valueTemplate is MqttValueTemplate.
type valueTemplate struct {
	t *tmpl
	m *MQTT
	e *mqttEntity // nil without an entity
	// attrs are the config_attributes.
	attrs map[string]any
}

// render is async_render_with_possible_json_value; def is a payload or
// sentinelNone.
func (v *valueTemplate) render(payload any, def any) (any, error) {
	if v == nil || v.t == nil {
		return payload, nil
	}
	v.t.renders.Add(1)
	if v.t.static {
		return v.t.src, nil
	}
	vars := map[string]any{"value": pyPayload(payload)}
	if s, ok := payload.(string); ok {
		if j, err := pyval.FromJSON([]byte(s)); err == nil {
			vars["value_json"] = j
		}
	} else if b, ok := payload.([]byte); ok {
		if j, err := pyval.FromJSON(b); err == nil {
			vars["value_json"] = j
		}
	}
	maps.Copy(vars, v.attrs)
	var entityID string
	if v.e != nil {
		entityID = v.e.pe.EntityBase().EntityID()
		vars["entity_id"] = entityID
		vars["name"] = v.e.nameValue()
		vars["this"] = v.m.o.Template.StateFromEntityID(entityID)
	}
	_, out, err := v.m.o.Template.RenderHA(v.t.src, vars, template.RenderOptions{})
	if err == nil {
		return out, nil
	}
	te := template.AsError(err)
	if slices.Contains(jinjaErrors, te.Class) {
		if def == sentinelNone {
			v.m.hass.Log.With("logger", "homeassistant.helpers.template").Error(fmt.Sprintf("Error parsing value: %s (value: %s, template: %s)", te.Msg, pyval.Str(pyPayload(payload)), v.t.src))
			return payload, nil
		}
		return def, nil
	}
	ent := ""
	if v.e != nil {
		ent = " for entity '" + entityID + "'"
	}
	dlog := ""
	if def != sentinelNone {
		dlog = ", default value: " + pyval.Str(pyPayload(def))
	}
	cls := te.Class
	if cls == "" {
		cls = "TemplateError"
	}
	return nil, &templateException{fmt.Sprintf("%s: %s rendering template%s, template: '%s'%s and payload: %s",
		cls, te.Msg, ent, v.t.src, dlog, pyval.Str(pyPayload(payload)))}
}

// pyPayload is the payload as the template and the logs see it.
func pyPayload(p any) any {
	if b, ok := p.([]byte); ok {
		return pyval.Bytes(b)
	}
	if s, ok := p.(sentinel); ok {
		return string(s)
	}
	return p
}

// subSpec is a topic subscription of an entity (EntitySubscription).
type subSpec struct {
	topic    string
	qos      byte
	encoding string
	cb       func(receiveMessage) error
	// track returns the tracked attributes; nil means no state write.
	track func() any
}

type entitySub struct {
	topic    string
	qos      byte
	encoding string
	spec     subSpec
	unsub    func()
}

// platformEntity is what an MQTT platform's entity adds to mqttEntity.
type platformEntity interface {
	entity.Entity
	mqtt() *mqttEntity
	// setupFromConfig is _setup_from_config; it runs with the attribute
	// lock held once added.
	setupFromConfig(conf *pyval.Dict)
	// prepareSubscribeTopics is _prepare_subscribe_topics.
	prepareSubscribeTopics() map[string]subSpec
}

// mqttEntity is MqttEntity with its mixins. The fields are guarded by the
// entity's attribute lock, the subscriptions by subMu.
type mqttEntity struct {
	m           *MQTT
	pe          platformEntity
	domain      string
	defaultName string
	entry       *configentries.Entry
	conf        *pyval.Dict
	disc        *discoveryPayload
	blocked     []string

	availTopics []string
	avail       map[string]*availTopic
	availMode   string
	availState  map[string]bool
	availLatest bool
	attrTpl     *valueTemplate

	subMu sync.Mutex
	subs  map[string]map[string]*entitySub // group -> key -> subscription

	removedFromHass        bool
	added                  bool
	migrate                string
	unsubUpdated           func()
	unsubConn              func()
	devSpecs               *pyval.Dict
	parentDeviceID         *string
	registeredDeviceID     *string
	mainDeviceID           *string
	previousDeviceID       *string
	updateRegistryEntityID *string
}

type availTopic struct {
	available, notAvailable string
	tpl                     *valueTemplate
}

func (e *mqttEntity) mqtt() *mqttEntity { return e }

// init is MqttEntity.__init__.
func (e *mqttEntity) init(pe platformEntity, m *MQTT, domain, defaultName string, conf *pyval.Dict,
	entry *configentries.Entry, disc *discoveryPayload, blocked []string) {
	e.pe, e.m, e.domain, e.defaultName, e.conf, e.entry, e.disc = pe, m, domain, defaultName, conf, entry, disc
	e.blocked = blocked
	e.subs = map[string]map[string]*entitySub{}
	b := pe.EntityBase()
	if uid, ok := conf.GetStr("unique_id"); ok {
		s := pyval.Str(uid)
		b.Attr.UniqueID = &s
	}
	b.Attr.HasEntityName = entity.Set(true)
	b.Attr.ShouldPoll = entity.Set(false)
	b.Attr.ForceUpdate = entity.Set(false)
	pe.setupFromConfig(conf)
	e.setupCommonAttributes(conf)
	e.initRegistry()
	e.setupAvailability(conf)
	e.setupAttributes(conf)
	e.devSpecs = e.deviceSpecs(conf)
	e.ensureViaDevice(e.devSpecs)
}

// initRegistry is _init_entity_registry.
func (e *mqttEntity) initRegistry() {
	b := e.pe.EntityBase()
	if v, ok := e.conf.GetStr("default_entity_id"); ok && pyval.Str(v) != "" {
		domain, objectID, _ := strings.Cut(pyval.Str(v), ".")
		if objectID != "" && domain != e.domain {
			e.m.log.Warn(fmt.Sprintf("The default_entity_id %s of a %s entity has the %s domain; using %s.%s as the default instead",
				pyval.Str(v), e.domain, domain, e.domain, objectID))
		}
		if objectID == "" {
			objectID = domain
		}
		b.SetEntityID(e.generateEntityID(objectID))
	}
	if b.Attr.UniqueID == nil {
		return
	}
	uid := *b.Attr.UniqueID
	er := e.m.o.Entities.Registries().Entities
	if regID := er.GetEntityID(e.domain, Domain, uid); regID != "" {
		if existing := er.Get(regID); existing != nil {
			e.previousDeviceID = existing.DeviceID
		}
	}
	del := er.GetDeleted(e.domain, Domain, uid)
	if del != nil && b.EntityID() != "" && del.EntityID != b.EntityID() {
		id := b.EntityID()
		e.updateRegistryEntityID = &id
	}
	enabledDef := boolOr(e.conf, "enabled_by_default", true)
	visibleDef := boolOr(e.conf, "visible_by_default", true)
	reenable := del != nil && enabledDef && del.DisabledBy != nil && *del.DisabledBy == registry.EntityDisabledIntegration
	unhide := del != nil && visibleDef && del.HiddenBy != nil
	if reenable || unhide {
		userHidden := del.HiddenBy != nil && *del.HiddenBy == registry.EntityHiddenUser
		if userHidden && visibleDef {
			e.m.log.Info(fmt.Sprintf("Restored entity %s was configured as visible by default, but was hidden by the user before, and will remain hidden",
				b.EntityID()))
		}
		var hiddenBy *string
		if userHidden {
			s := registry.EntityHiddenUser
			hiddenBy = &s
		} else if !visibleDef {
			s := registry.EntityHiddenIntegration
			hiddenBy = &s
		}
		if recreated, err := er.GetOrCreate(e.domain, Domain, uid, registry.EntityCreate{}); err == nil {
			u := registry.EntityUpdate{HiddenBy: registry.Set(hiddenBy)}
			if reenable {
				u.DisabledBy = registry.Set[*string](nil)
			}
			_, _ = er.UpdateEntity(recreated.EntityID, u)
		}
	}
	if e.disc == nil {
		return
	}
	existingID := er.GetEntityID(e.domain, Domain, uid)
	var existing *registry.EntityEntry
	if existingID != "" {
		existing = er.Get(existingID)
	}
	if (existingID == "" && !enabledDef) || (existing != nil && existing.Disabled()) {
		e.m.disc.setDisabled(e.disc.hash, registryKey{e.domain, Domain, uid}, e.disc)
	}
}

// generateEntityID is async_generate_entity_id without a current id.
func (e *mqttEntity) generateEntityID(objectID string) string {
	base := e.domain + "." + slug.Slugify(objectID, "_")
	id := base
	for n := 2; e.m.hass.States.Get(id) != nil; n++ {
		id = fmt.Sprintf("%s_%d", base, n)
	}
	return id
}

// setupCommonAttributes is _setup_common_attributes_from_config.
func (e *mqttEntity) setupCommonAttributes(conf *pyval.Dict) {
	b := e.pe.EntityBase()
	b.Attr.EntityCategory = entity.Set(optStr(conf, "entity_category"))
	b.Attr.RegistryEnabledDefault = entity.Set(boolOr(conf, "enabled_by_default", true))
	b.Attr.RegistryVisibleDefault = entity.Set(boolOr(conf, "visible_by_default", true))
	b.Attr.Icon = entity.Set(optStr(conf, "icon"))
	b.Attr.EntityPicture = optStr(conf, "entity_picture")
	e.setName(conf)
}

// setName is _set_entity_name.
func (e *mqttEntity) setName(conf *pyval.Dict) {
	b := e.pe.EntityBase()
	if v, ok := conf.GetStr("name"); ok {
		b.Attr.Name = entity.Set(nilStr(v))
	} else if n, ok := e.pe.(entity.DeviceClassNamer); !ok || !n.DefaultToDeviceClassName() {
		// An empty default name is None.
		var n *string
		if e.defaultName != "" {
			n = &e.defaultName
		}
		b.Attr.Name = entity.Set(n)
	} else {
		b.Attr.Name = entity.Opt[*string]{}
	}
	if dev, ok := conf.GetStr("device"); ok {
		if _, named := dev.(*pyval.Dict).GetStr("name"); !named {
			e.m.log.Info(fmt.Sprintf("MQTT device information always needs to include a name, got %s, if device information is "+
				"shared between multiple entities, the device name must be included in each entity's device configuration", pyval.Repr(conf)))
		}
	}
}

// nameValue is the name template variable.
//
// shortcut: the configured name, not the entity's computed name (a
// device class name is not used).
func (e *mqttEntity) nameValue() any {
	if v, ok := e.pe.EntityBase().Attr.Name.Get(); ok && v != nil {
		return *v
	}
	return nil
}

// newTemplate wraps a template option of conf.
func (e *mqttEntity) newTemplate(conf *pyval.Dict, key string) *valueTemplate {
	v, ok := conf.GetStr(key)
	t, isT := v.(*tmpl)
	if !ok || !isT {
		return nil
	}
	return &valueTemplate{t: t, m: e.m, e: e}
}

// Availability (MqttAvailabilityMixin).

// setupAvailability is _availability_setup_from_config.
func (e *mqttEntity) setupAvailability(conf *pyval.Dict) {
	e.avail = map[string]*availTopic{}
	e.availTopics = nil
	add := func(topic string, at *availTopic) {
		if _, ok := e.avail[topic]; !ok {
			e.availTopics = append(e.availTopics, topic)
		}
		e.avail[topic] = at
	}
	if t, ok := conf.GetStr("availability_topic"); ok {
		add(pyval.Str(t), &availTopic{getStr(conf, "payload_available", defaultPayloadAvail),
			getStr(conf, "payload_not_available", defaultPayloadNotAvail), e.newTemplate(conf, "availability_template")})
	}
	if v, ok := conf.GetStr("availability"); ok {
		for _, a := range v.(*pyval.List).Items {
			ad := a.(*pyval.Dict)
			add(getStr(ad, "topic", ""), &availTopic{getStr(ad, "payload_available", defaultPayloadAvail),
				getStr(ad, "payload_not_available", defaultPayloadNotAvail), e.newTemplate(ad, "value_template")})
		}
	}
	e.availMode = getStr(conf, "availability_mode", availabilityLatest)
	old := e.availState
	e.availState = map[string]bool{}
	for _, t := range e.availTopics {
		e.availState[t] = old[t]
	}
}

func (e *mqttEntity) availabilitySubs() map[string]subSpec {
	out := map[string]subSpec{}
	qos, enc := e.qosEncoding(e.conf)
	for _, t := range e.availTopics {
		out["availability_"+t] = subSpec{topic: t, qos: qos, encoding: enc, cb: e.availabilityReceived,
			track: func() any { return e.available() }}
	}
	return out
}

// availabilityReceived is _availability_message_received.
func (e *mqttEntity) availabilityReceived(msg receiveMessage) error {
	at := e.avail[msg.Topic]
	if at == nil {
		return nil
	}
	payload, err := at.tpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	switch {
	case pyval.Equal(payload, at.available):
		e.availState[msg.Topic] = true
		e.availLatest = true
	case pyval.Equal(payload, at.notAvailable):
		e.availState[msg.Topic] = false
		e.availLatest = false
	}
	return nil
}

// available is MqttAvailabilityMixin.available.
func (e *mqttEntity) available() bool {
	if c := e.m.currentClient(); (c == nil || !c.Connected()) && !stopping(e.m.hass) {
		return false
	}
	if len(e.availTopics) == 0 {
		return true
	}
	switch e.availMode {
	case availabilityAll:
		for _, t := range e.availTopics {
			if !e.availState[t] {
				return false
			}
		}
		return true
	case availabilityAny:
		for _, t := range e.availTopics {
			if e.availState[t] {
				return true
			}
		}
		return false
	}
	return e.availLatest
}

func stopping(h *core.Hass) bool {
	s := h.State()
	return s == core.StateStopping || s == core.StateFinalWrite
}

// JSON attributes (MqttAttributesMixin).

// setupAttributes is the template part of
// _attributes_prepare_subscribe_topics.
//
// shortcut: the group option (IntegrationSpecificGroup) is accepted but
// no group entities attribute is set.
func (e *mqttEntity) setupAttributes(conf *pyval.Dict) {
	e.attrTpl = e.newTemplate(conf, "json_attributes_template")
}

// attributesProcessor is a platform's _process_update_extra_state_attributes.
type attributesProcessor interface {
	processExtraStateAttributes(attrs *pyval.Dict)
	// attributesTracked are the other attributes the hook sets, for the
	// write check.
	attributesTracked() any
}

func (e *mqttEntity) attributesSubs() map[string]subSpec {
	t, ok := e.conf.GetStr("json_attributes_topic")
	if !ok {
		return nil
	}
	qos, enc := e.qosEncoding(e.conf)
	b := e.pe.EntityBase()
	return map[string]subSpec{"json_attributes_topic": {topic: pyval.Str(t), qos: qos, encoding: enc, cb: e.attributesReceived,
		track: func() any {
			v, _ := b.Attr.ExtraStateAttributes.Get()
			if p, ok := e.pe.(attributesProcessor); ok {
				return pyval.NewList(v, p.attributesTracked())
			}
			return v
		}}}
}

// attributesReceived is _attributes_message_received.
func (e *mqttEntity) attributesReceived(msg receiveMessage) error {
	payload, err := e.attrTpl.render(msg.Payload, sentinelNone)
	if err != nil {
		return err
	}
	s, isStr := payload.(string)
	var parsed any
	if isStr {
		v, err := pyval.FromJSON([]byte(s))
		if err != nil {
			e.m.log.Warn("Erroneous JSON: " + s)
			return nil
		}
		parsed = v
	}
	d, ok := parsed.(*pyval.Dict)
	if !ok {
		e.m.log.Warn("JSON result was not a dictionary")
		return nil
	}
	out := pyval.NewDict()
	for i := range d.Len() {
		k, v := d.At(i)
		ks := pyval.Str(k)
		if slices.Contains(attributesBlocked, ks) || slices.Contains(e.blocked, ks) {
			continue
		}
		_ = out.Set(k, v)
	}
	if p, ok := e.pe.(attributesProcessor); ok {
		p.processExtraStateAttributes(out)
		return nil
	}
	e.pe.EntityBase().Attr.ExtraStateAttributes = entity.Set(out)
	return nil
}

// Subscriptions (subscription.py and MqttEntity._message_callback).

func (e *mqttEntity) qosEncoding(conf *pyval.Dict) (byte, string) {
	return byte(getInt(conf, "qos", 0)), getStr(conf, "encoding", defaultEncoding)
}

// addSubscription is add_subscription.
func (e *mqttEntity) addSubscription(out map[string]subSpec, key string, cb func(receiveMessage) error, track func() any) {
	v, ok := e.conf.GetStr(key)
	if !ok || v == nil {
		return
	}
	qos, enc := e.qosEncoding(e.conf)
	out[key] = subSpec{topic: pyval.Str(v), qos: qos, encoding: enc, cb: cb, track: track}
}

// applySubs is async_prepare_subscribe_topics + async_subscribe_topics: a
// subscription whose topic, QoS and encoding are unchanged is kept.
func (e *mqttEntity) applySubs(group string, specs map[string]subSpec) {
	e.subMu.Lock()
	cur := e.subs[group]
	next := map[string]*entitySub{}
	var drop []func()
	var dropTopics []string
	var add []*entitySub
	for k, s := range specs {
		if old, ok := cur[k]; ok && old.topic == s.topic && old.qos == s.qos && old.encoding == s.encoding {
			old.spec = s
			next[k] = old
			delete(cur, k)
			continue
		}
		ns := &entitySub{topic: s.topic, qos: s.qos, encoding: s.encoding, spec: s}
		next[k] = ns
		add = append(add, ns)
	}
	for _, old := range cur {
		if old.unsub != nil {
			drop = append(drop, old.unsub)
			dropTopics = append(dropTopics, old.topic)
		}
	}
	e.subs[group] = next
	e.subMu.Unlock()
	entityID := e.pe.EntityBase().EntityID()
	for i, u := range drop {
		u()
		e.m.debug.removeSubscription(entityID, dropTopics[i])
	}
	for _, ns := range add {
		unsub, err := e.m.Subscribe(ns.topic, ns.qos, func(msg Message) { e.received(ns, msg) })
		if err != nil {
			e.m.log.Warn(err.Error())
			continue
		}
		e.subMu.Lock()
		kept := false
		if e.subs[group][keyOf(e.subs[group], ns)] == ns {
			ns.unsub = unsub
			unsub = nil
			kept = true
		}
		e.subMu.Unlock()
		if unsub != nil {
			unsub()
		} else if kept {
			e.m.debug.addSubscription(entityID, ns.topic)
		}
	}
}

func keyOf(m map[string]*entitySub, s *entitySub) string {
	for k, v := range m {
		if v == s {
			return k
		}
	}
	return ""
}

// unsubscribeAll is async_unsubscribe_topics for every group.
func (e *mqttEntity) unsubscribeAll() {
	e.subMu.Lock()
	var drop []func()
	var dropTopics []string
	for _, g := range e.subs {
		for _, s := range g {
			if s.unsub != nil {
				drop = append(drop, s.unsub)
				dropTopics = append(dropTopics, s.topic)
			}
		}
	}
	e.subs = map[string]map[string]*entitySub{}
	e.subMu.Unlock()
	entityID := e.pe.EntityBase().EntityID()
	for i, u := range drop {
		u()
		e.m.debug.removeSubscription(entityID, dropTopics[i])
	}
}

// received decodes a message and runs _message_callback.
func (e *mqttEntity) received(s *entitySub, msg Message) {
	e.subMu.Lock()
	spec := s.spec
	subTopic := s.topic
	e.subMu.Unlock()
	e.m.debug.logReceived(e.pe.EntityBase().EntityID(), subTopic, msg, e.m.hass.Now())
	var payload any = msg.Payload
	if spec.encoding != "" {
		p, ok := decode(msg.Payload, spec.encoding)
		if !ok {
			e.m.log.Warn(fmt.Sprintf("Can't decode payload %s on %s with encoding %s (for %s)",
				pyval.Repr(pyval.Bytes(msg.Payload)), msg.Topic, spec.encoding, e.pe.EntityBase().EntityID()))
			return
		}
		payload = p
	}
	rm := receiveMessage{Topic: msg.Topic, Payload: payload, QoS: msg.QoS, Retain: msg.Retain,
		SubscribedTopic: msg.SubscribedTopic, Timestamp: msg.Timestamp}
	var write bool
	var failed error
	b := e.pe.EntityBase()
	b.Mutate(func() {
		var before any
		if spec.track != nil {
			before = spec.track()
		}
		if err := spec.cb(rm); err != nil {
			failed = err
			return
		}
		if spec.track != nil {
			force, _ := b.Attr.ForceUpdate.Get()
			write = force || !reflect.DeepEqual(before, spec.track())
		}
	})
	if failed != nil {
		e.m.log.Warn(failed.Error())
		return
	}
	if write {
		entity.WriteState(e.pe)
	}
}

// subscribeAll (re)subscribes the state, attribute and availability
// topics.
func (e *mqttEntity) subscribeAll() {
	var state, attrs, avail map[string]subSpec
	e.pe.EntityBase().Mutate(func() {
		state = e.pe.prepareSubscribeTopics()
		attrs = e.attributesSubs()
		avail = e.availabilitySubs()
	})
	e.applySubs("attributes", attrs)
	e.applySubs("availability", avail)
	e.applySubs("state", state)
	// The rest of the platform's _subscribe_topics (restoring the
	// optimistic state).
	if s, ok := e.pe.(interface{ subscribed() }); ok {
		s.subscribed()
	}
}

// Device info (MqttEntityDeviceInfo).

// deviceSpecs is _device_specifications_from_config.
func (e *mqttEntity) deviceSpecs(conf *pyval.Dict) *pyval.Dict {
	if e.pe.EntityBase().Attr.UniqueID == nil {
		return nil
	}
	v, _ := conf.GetStr("device")
	d, _ := v.(*pyval.Dict)
	return d
}

// deviceInfoFrom is device_info_from_specifications.
func deviceInfoFrom(spec *pyval.Dict) *registry.DeviceInfo {
	if spec == nil || spec.Len() == 0 {
		return nil
	}
	info := &registry.DeviceInfo{Identifiers: [][2]string{}, Connections: [][2]string{}}
	for _, id := range strList(spec, "identifiers") {
		info.Identifiers = append(info.Identifiers, [2]string{Domain, id})
	}
	if v, ok := spec.GetStr("connections"); ok {
		for _, c := range v.(*pyval.List).Items {
			l := c.(*pyval.List).Items
			info.Connections = append(info.Connections, [2]string{pyval.Str(l[0]), pyval.Str(l[1])})
		}
	}
	set := func(key string, o *registry.Opt[*string]) {
		if v, ok := spec.GetStr(key); ok {
			s := pyval.Str(v)
			*o = registry.Set(&s)
		}
	}
	set("manufacturer", &info.Manufacturer)
	set("model", &info.Model)
	set("model_id", &info.ModelID)
	set("name", &info.Name)
	set("hw_version", &info.HWVersion)
	set("serial_number", &info.SerialNumber)
	set("sw_version", &info.SWVersion)
	set("suggested_area", &info.SuggestedArea)
	set("configuration_url", &info.ConfigurationURL)
	return info
}

// ensureViaDevice is ensure_via_device_exists.
func (e *mqttEntity) ensureViaDevice(spec *pyval.Dict) {
	if spec == nil || e.entry == nil {
		return
	}
	via, ok := spec.GetStr("via_device")
	if !ok {
		return
	}
	devices := e.m.o.Entities.Registries().Devices
	id := [2]string{Domain, pyval.Str(via)}
	if devices.GetDeviceByIdentifier(id, e.entry.EntryID) != nil {
		return
	}
	e.m.log.Debug(fmt.Sprintf("Device identifier %s referenced as via_device not found in the Device Registry, creating new entry", pyval.Repr(pyval.Tuple{id[0], id[1]})))
	if _, err := devices.GetOrCreate(e.entry.EntryID, registry.DeviceInfo{Identifiers: [][2]string{id}}); err != nil {
		e.m.log.Warn("Unable to register MQTT device: " + err.Error())
	}
}

// mainDeviceInfo is _main_device_info with _resolve_via_device_id.
func (e *mqttEntity) mainDeviceInfo(spec *pyval.Dict) *registry.DeviceInfo {
	info := deviceInfoFrom(spec)
	if info == nil || e.entry == nil {
		return info
	}
	via, ok := spec.GetStr("via_device")
	if !ok {
		return info
	}
	devices := e.m.o.Entities.Registries().Devices
	vd := devices.GetDeviceByIdentifier([2]string{Domain, pyval.Str(via)}, e.entry.EntryID)
	if vd == nil {
		return info
	}
	for _, d := range devices.GetDevices(info.Identifiers, info.Connections, &e.entry.EntryID) {
		if d.ID == vd.ID {
			e.m.log.Warn(fmt.Sprintf("The device with identifiers %s and connections %s has via_device '%s' that references the device "+
				"itself, the via_device is ignored. A device can not be its own via device, update the device configuration to remove "+
				"or correct via_device", pyval.Repr(must(spec.GetStr("identifiers"))), pyval.Repr(must(spec.GetStr("connections"))), pyval.Str(via)))
			return info
		}
	}
	info.ViaDeviceID = registry.Set(&vd.ID)
	return info
}

// childDeviceInfo is _child_device_info.
func childDeviceInfo(spec *pyval.Dict, parentDeviceID string) registry.ChildDeviceInfo {
	v, _ := spec.GetStr("child_device")
	cd := v.(*pyval.Dict)
	info := registry.ChildDeviceInfo{
		Identifiers:    [][2]string{},
		ParentDeviceID: parentDeviceID,
	}
	for _, id := range strList(cd, "identifiers") {
		info.Identifiers = append(info.Identifiers, [2]string{Domain, id})
	}
	if name, ok := cd.GetStr("name"); ok {
		s := pyval.Str(name)
		info.Name = registry.Set(&s)
	}
	return info
}

// registerDevice is async_register_device. It registers the main device and,
// when child_device is configured, the child device under it.
func (e *mqttEntity) registerDevice(spec *pyval.Dict, configEntryID string, subentry *string) (*registry.DeviceEntry, error) {
	info := e.mainDeviceInfo(spec)
	if info == nil {
		e.pe.EntityBase().Mutate(func() {
			e.devSpecs = spec
			e.parentDeviceID = nil
			e.registeredDeviceID = nil
		})
		return nil, nil
	}
	i := *info
	if !i.ConfigSubentryID.IsSet() {
		i.ConfigSubentryID = registry.Set(subentry)
	}
	devices := e.m.o.Entities.Registries().Devices
	dev, err := devices.GetOrCreate(configEntryID, i)
	if err != nil {
		return nil, err
	}
	if _, hasChild := spec.GetStr("child_device"); !hasChild {
		id := dev.ID
		e.pe.EntityBase().Mutate(func() {
			e.devSpecs = spec
			e.parentDeviceID = nil
			e.registeredDeviceID = &id
			e.mainDeviceID = &id
		})
		return dev, nil
	}
	cinfo := childDeviceInfo(spec, dev.ID)
	if !cinfo.ConfigSubentryID.IsSet() {
		cinfo.ConfigSubentryID = registry.Set(subentry)
	}
	childDev, err := devices.GetOrCreateChild(configEntryID, cinfo)
	if err != nil {
		parentID := dev.ID
		cleanupDevice(e.m, &parentID, configEntryID, true)
		return nil, err
	}
	parentID := dev.ID
	childID := childDev.ID
	e.pe.EntityBase().Mutate(func() {
		e.devSpecs = spec
		e.parentDeviceID = &parentID
		e.mainDeviceID = &parentID
		e.registeredDeviceID = &childID
	})
	return childDev, nil
}

// RegisterDevice implements entity.DeviceRegistrar.
func (e *mqttEntity) RegisterDevice(configEntryID string, subentry *string) (*registry.DeviceEntry, error) {
	var spec *pyval.Dict
	e.pe.EntityBase().Mutate(func() {
		spec = e.devSpecs
	})
	return e.registerDevice(spec, configEntryID, subentry)
}

// DeviceInfo implements entity.Entity.
func (e *mqttEntity) DeviceInfo() *registry.DeviceInfo {
	return e.mainDeviceInfo(e.deviceSpecs(e.conf))
}

// cleanupDevice is async_cleanup_device_registry.
func cleanupDevice(m *MQTT, deviceID *string, entryID string, includeDisabled bool) {
	if deviceID == nil {
		return
	}
	reg := m.o.Entities.Registries()
	d := reg.Devices.Get(*deviceID)
	if d == nil || d.ConfigEntryID != entryID || len(reg.Devices.Children(d.ID)) > 0 {
		return
	}
	for _, en := range reg.Entities.ForDevice(d.ID, true) {
		if !en.Disabled() || includeDisabled || m.disc.isDeviceDiscoveredDisabled(registryKey{en.Domain(), en.Platform, en.UniqueID}) {
			return
		}
	}
	_ = reg.Devices.RemoveDevice(d.ID)
	if d.ParentDeviceID != "" {
		parentID := d.ParentDeviceID
		cleanupDevice(m, &parentID, entryID, includeDisabled)
	}
}

// Lifecycle.

// prepareToAdd is async_prepare_to_add_to_hass: the discovery is torn
// down and unused devices are cleaned up if the add is aborted.
func (e *mqttEntity) prepareToAdd() {
	b := e.pe.EntityBase()
	b.OnRemove(func() {
		var (
			disc      *discoveryPayload
			added     bool
			mainDevID *string
			regDevID  *string
			prevDevID *string
			entryID   string
			regEntry  = b.RegistryEntry()
			entityID  = b.EntityID()
		)
		b.Mutate(func() {
			added = e.added
			mainDevID = e.mainDeviceID
			regDevID = e.registeredDeviceID
			prevDevID = e.previousDeviceID
			if e.entry != nil {
				entryID = e.entry.EntryID
			}
			if e.disc != nil {
				disc = e.disc
				e.cleanupDiscovery()
			}
		})
		if disc != nil && regEntry != nil && (!added || regEntry.Disabled()) {
			if regEntry.Disabled() {
				e.m.disc.setDisabled(disc.hash, registryKey{regEntry.Domain(), Domain, regEntry.UniqueID}, disc)
			}
			hookMain := mainDevID
			if hookMain == nil {
				hookMain = regEntry.DeviceID
			}
			targetID := entityID
			unsub, err := e.m.hass.Bus.Listen(registry.EventEntityRegistryUpdated, func(ev *core.Event) {
				if a, _ := ev.Data.GetStr("action"); a != "remove" {
					return
				}
				removedID, _ := ev.Data.GetStr("entity_id")
				e.m.goTask(func() {
					removeEntityDiscoveryPayload(context.Background(), e.m, pyval.Str(removedID), disc, regEntry, hookMain)
				})
			}, func(d *pyval.Dict) bool {
				a, _ := d.GetStr("action")
				id, _ := d.GetStr("entity_id")
				return a == "remove" && id == targetID
			})
			if err == nil {
				e.m.disc.setRegistryHook(disc.hash, unsub)
			}
		}
		if !added && entryID != "" {
			var unused *string
			if regEntry == nil {
				unused = regDevID
			} else if !ptrEq(prevDevID, regEntry.DeviceID) {
				unused = prevDevID
			}
			if unused != nil {
				e.m.goTask(func() { cleanupDevice(e.m, unused, entryID, true) })
			}
		}
	})
}

// addedToHass is MqttEntity.async_added_to_hass.
func (e *mqttEntity) addedToHass() {
	b := e.pe.EntityBase()
	var (
		newEntityID *string
		prevDevID   *string
	)
	b.Mutate(func() {
		newEntityID = e.updateRegistryEntityID
		e.updateRegistryEntityID = nil
		prevDevID = e.previousDeviceID
		e.previousDeviceID = nil
	})
	if newEntityID != nil {
		er := e.m.o.Entities.Registries().Entities
		_, _ = er.UpdateEntity(b.EntityID(), registry.EntityUpdate{NewEntityID: registry.Set(*newEntityID)})
	}
	if prevDevID != nil {
		if en := b.RegistryEntry(); en != nil && !ptrEq(prevDevID, en.DeviceID) && en.ConfigEntryID != nil {
			cleanupDevice(e.m, prevDevID, *en.ConfigEntryID, false)
		}
	}
	e.unsubConn = e.m.onConnection(func(bool) {
		if !stopping(e.m.hass) {
			entity.WriteState(e.pe)
		}
	})
	b.OnRemove(e.unsubConn)
	if e.disc != nil {
		h := e.disc.hash
		e.m.disc.setHash(h)
		e.m.disc.deleteDisabled(h)
		if unsub := e.m.disc.popRegistryHook(h); unsub != nil {
			unsub()
		}
		e.m.debug.setEntityDiscovery(b.EntityID(), e.disc.topic, e.disc.d)
		b.Mutate(func() {
			e.removedFromHass = false
			e.unsubUpdated = e.m.disc.listen(h, e.discoveryCallback)
		})
	}
	if f, ok := e.pe.(interface{ finishUpdateConfig() }); ok {
		f.finishUpdateConfig()
	}
	e.subscribeAll()
	b.Mutate(func() { e.added = true })
}

// willRemove is async_will_remove_from_hass of the mixins.
func (e *mqttEntity) willRemove() {
	e.unsubscribeAll()
	e.m.debug.removeEntity(e.pe.EntityBase().EntityID())
	e.pe.EntityBase().Mutate(func() { e.cleanupDiscovery() })
}

// cleanupDiscovery is _cleanup_discovery_on_remove; it runs with the
// attribute lock held.
func (e *mqttEntity) cleanupDiscovery() {
	if e.disc == nil || e.removedFromHass {
		return
	}
	if e.unsubUpdated != nil {
		e.unsubUpdated()
		e.unsubUpdated = nil
	}
	e.m.disc.clearHash(e.disc.hash)
	e.removedFromHass = true
}

// removedFromRegistry is async_removed_from_registry.
func (e *mqttEntity) removedFromRegistry(ctx context.Context) {
	var (
		disc      *discoveryPayload
		mainDevID *string
	)
	b := e.pe.EntityBase()
	b.Mutate(func() {
		if !e.removedFromHass && e.disc != nil {
			disc = e.disc
			mainDevID = e.mainDeviceID
			e.cleanupDiscovery()
		}
	})
	if disc == nil {
		return
	}
	entry := b.RegistryEntry()
	if mainDevID == nil && entry != nil {
		mainDevID = entry.DeviceID
	}
	removeEntityDiscoveryPayload(ctx, e.m, b.EntityID(), disc, entry, mainDevID)
}

// removeEntityDiscoveryPayload is async_remove_entity_discovery_payload.
func removeEntityDiscoveryPayload(ctx context.Context, m *MQTT, entityID string, disc *discoveryPayload, entry *registry.EntityEntry, mainDevice *string) {
	devices := m.o.Entities.Registries().Devices
	if disc.deviceDiscovery && entry != nil && entry.ConfigEntryID != nil && mainDevice != nil && devices.Get(*mainDevice) != nil {
		app := ""
		if o, ok := disc.d.GetStr("origin"); ok {
			app = pyval.Str(must(o.(*pyval.Dict).GetStr("name")))
		}
		m.log.Warn(fmt.Sprintf("Although entity %s was removed from Home Assistant, it will be added again when a new MQTT discovery "+
			"config is received from %s on topic %s. To prevent this, disable the entity instead, or configure %s to no longer send this entity",
			entityID, app, disc.topic, app))
		cleanupDevice(m, entry.DeviceID, *entry.ConfigEntryID, false)
		cleanupDevice(m, mainDevice, *entry.ConfigEntryID, false)
		return
	}
	if err := m.Publish(ctx, disc.topic, nil, 0, true, nil); err != nil {
		m.log.Warn(err.Error())
	}
	if entry != nil && mainDevice != nil && !ptrEq(mainDevice, entry.DeviceID) && entry.ConfigEntryID != nil {
		cleanupDevice(m, mainDevice, *entry.ConfigEntryID, false)
	}
}

// discoveryCallback is _async_discovery_callback.
func (e *mqttEntity) discoveryCallback(p *discoveryPayload) {
	var action func()
	b := e.pe.EntityBase()
	b.Mutate(func() {
		if p.migrate && e.migrate == "" && e.disc.topic == p.topic {
			if b.Attr.UniqueID == nil || e.deviceSpecs(e.conf) == nil {
				e.m.log.Error(fmt.Sprintf("Discovery migration is not possible for for entity %s on topic %s. A unique_id and device "+
					"context is required, got unique_id: %s, device: %s", b.EntityID(), e.disc.topic,
					pyval.Repr(pyStrPtr(b.Attr.UniqueID)), pyval.Repr(deviceRepr(e.deviceSpecs(e.conf)))))
				action = e.sendDone
				return
			}
			e.migrate = e.disc.topic
			action2 := "Migration"
			kind := "device"
			if p.deviceDiscovery {
				action2, kind = "Rollback", "platform"
			}
			e.m.log.Info(fmt.Sprintf("%s to MQTT %s discovery schema started for entity %s%s on topic %s. To complete %s, publish a %s "+
				"discovery message with %s entity '%s'. After completed %s, publish an empty (retained) payload to %s",
				action2, kind, b.EntityID(), originLog(e.disc.d, false), e.migrate, strings.ToLower(action2), kind,
				e.disc.hash.component, e.disc.hash.id, strings.ToLower(action2), e.migrate))
		}
		if e.disc.topic != p.topic {
			get := "for documentation on migration to device schema or rollback to discovery schema, visit " +
				"https://www.home-assistant.io/integrations/mqtt/#migration-from-single-component-to-device-based-discovery"
			if u := supportURL(p.d); u != "" {
				get = "for support visit " + u
			}
			e.m.log.Warn(fmt.Sprintf("Received a conflicting MQTT discovery message for entity %s; the entity was previously discovered "+
				"on topic %s%s; the conflicting discovery message was received on topic %s%s; %s",
				b.EntityID(), e.disc.topic, originLog(e.disc.d, false), p.topic, originLog(p.d, false), get))
			action = e.sendDone
			return
		}
		old := e.disc.d
		e.disc.d = p.d
		switch {
		case p.empty():
			if e.migrate == "" {
				e.m.log.Info("Removing component: " + b.EntityID())
			} else {
				e.m.log.Info("Unloading component: " + b.EntityID())
			}
			action = func() { e.m.goTask(e.updateAndRemove) }
		case !pyval.Equal(old, p.d):
			e.m.log.Info("Updating component: " + b.EntityID())
			e.m.debug.updateEntityDiscovery(b.EntityID(), p.d)
			action = func() {
				e.m.goTask(func() {
					defer e.sendDone()
					e.discoveryUpdate(p)
				})
			}
		default:
			e.m.log.Debug("Ignoring unchanged update for: " + b.EntityID())
			action = e.sendDone
		}
	})
	if action != nil {
		action()
	}
}

func (e *mqttEntity) sendDone() { e.m.disc.done(e.disc.hash, e.m.currentEntry()) }

// updateAndRemove is _async_process_discovery_update_and_remove.
func (e *mqttEntity) updateAndRemove() {
	b := e.pe.EntityBase()
	var migrating bool
	b.Mutate(func() {
		e.cleanupDiscovery()
		migrating = e.migrate != ""
	})
	ctx := context.Background()
	if !migrating {
		// _async_remove_state_and_registry_entry
		er := e.m.o.Entities.Registries().Entities
		if en := er.Get(b.EntityID()); en != nil {
			er.Remove(b.EntityID())
			if en.ConfigEntryID != nil {
				cleanupDevice(e.m, en.DeviceID, *en.ConfigEntryID, false)
			}
		} else {
			entity.Remove(ctx, e.pe, true)
		}
	} else {
		entity.Remove(ctx, e.pe, true)
	}
	e.sendDone()
}

// discoveryUpdate is MqttEntity.discovery_update.
func (e *mqttEntity) discoveryUpdate(p *discoveryPayload) {
	h := e.m.platformHelper(e.domain)
	if h == nil {
		return
	}
	validate := h.discoverySchema
	if cs, ok := e.pe.(interface{ discoverySchema() schema.Validator }); ok {
		validate = cs.discoverySchema()
	}
	out, err := validate(p.d)
	if h.raised(p, err) {
		return
	}
	if err != nil {
		e.m.log.Error(fmt.Sprintf("Error '%s' when processing MQTT discovery message topic: '%s', message: '%s'",
			err.Error(), p.topic, pyval.Repr(p.d)))
		return
	}
	conf := out.(*pyval.Dict)
	b := e.pe.EntityBase()
	e.deviceInfoUpdate(conf)
	b.Mutate(func() {
		e.conf = conf
		e.pe.setupFromConfig(conf)
		e.setupCommonAttributes(conf)
		e.setupAttributes(conf)
		e.setupAvailability(conf)
	})
	if f, ok := e.pe.(interface{ finishUpdateConfig() }); ok {
		f.finishUpdateConfig()
	}
	e.subscribeAll()
	entity.WriteState(e.pe)
}

// deviceInfoUpdate is device_info_discovery_update.
func (e *mqttEntity) deviceInfoUpdate(conf *pyval.Dict) {
	if e.entry == nil {
		return
	}
	b := e.pe.EntityBase()
	var spec *pyval.Dict
	if b.Attr.UniqueID != nil {
		v, _ := conf.GetStr("device")
		spec, _ = v.(*pyval.Dict)
	}
	e.ensureViaDevice(spec)
	dev, err := e.registerDevice(spec, e.entry.EntryID, nil)
	if err != nil {
		e.m.log.Warn("Unable to register MQTT device: " + err.Error())
		return
	}
	var newID *string
	if dev != nil {
		id := dev.ID
		newID = &id
	}
	entry := b.RegistryEntry()
	if entry == nil || ptrEq(entry.DeviceID, newID) {
		return
	}
	old := entry.DeviceID
	if _, err := e.m.o.Entities.Registries().Entities.UpdateEntity(b.EntityID(), registry.EntityUpdate{DeviceID: registry.Set(newID)}); err != nil {
		e.m.log.Warn(err.Error())
		return
	}
	cleanupDevice(e.m, old, e.entry.EntryID, true)
}

// Helpers.

func ptrEq(a, b *string) bool { return a == b || (a != nil && b != nil && *a == *b) }

func pyStrPtr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func deviceRepr(d *pyval.Dict) any {
	if d == nil {
		return nil
	}
	return d
}

func optStr(d *pyval.Dict, key string) *string {
	v, ok := d.GetStr(key)
	if !ok {
		return nil
	}
	return nilStr(v)
}

func nilStr(v any) *string {
	if v == nil {
		return nil
	}
	s := pyval.Str(v)
	return &s
}

func boolOr(d *pyval.Dict, key string, def bool) bool {
	if v, ok := d.GetStr(key); ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return def
}

// platformHelper is async_setup_entity_entry_helper for one platform: the
// YAML items and the discovered entities of the entry platform.
type platformHelper struct {
	m               *MQTT
	domain          string
	entry           *configentries.Entry
	p               *entity.Platform
	discoverySchema schema.Validator
	yamlSchema      schema.Validator
	newEntity       func(conf *pyval.Dict, disc *discoveryPayload) platformEntity
}

// isUniqueIDOfOtherDisabledEntity is _async_is_unique_id_of_other_disabled_entity.
func isUniqueIDOfOtherDisabledEntity(m *MQTT, domain string, conf *pyval.Dict, p *discoveryPayload) bool {
	uidVal, ok := conf.GetStr("unique_id")
	if !ok || uidVal == nil {
		return false
	}
	uid := pyval.Str(uidVal)
	key := registryKey{domain, Domain, uid}
	otherHash, other, ok := m.disc.disabledByRegistryKey(key)
	if !ok || otherHash == p.hash {
		return false
	}
	er := m.o.Entities.Registries().Entities
	entityID := er.GetEntityID(domain, Domain, uid)
	if entityID == "" {
		return false
	}
	en := er.Get(entityID)
	if en == nil || !en.Disabled() {
		return false
	}
	m.log.Error(fmt.Sprintf("Ignoring discovered %s on topic %s%s, unique ID '%s' is already used by disabled entity %s which was discovered on topic %s%s; "+
		"to resolve the duplicate unique ID, publish an empty retained payload to at least one of these discovery topics",
		domain, p.topic, originLog(p.d, false), uid, entityID, other.payload.topic, originLog(other.payload.d, false)))
	return true
}

// discovered is _async_setup_entity_entry_from_discovery.
//
// shortcut: no subentry migration repair.
func (h *platformHelper) discovered(p *discoveryPayload) {
	if !h.m.enabled() {
		h.m.log.Warn(fmt.Sprintf("MQTT integration is disabled, skipping setup of discovered item MQTT %s, payload %s", h.domain, pyval.Repr(p.d)))
		return
	}
	out, err := h.discoverySchema(p.d)
	if h.raised(p, err) {
		return
	}
	if err != nil {
		h.m.disc.clearHash(p.hash)
		h.m.disc.done(p.hash, h.entry)
		h.m.log.Error(fmt.Sprintf("Error '%s' when processing MQTT discovery message topic: '%s', message: '%s'",
			err.Error(), p.topic, pyval.Repr(p.d)))
		return
	}
	conf := out.(*pyval.Dict)
	if isUniqueIDOfOtherDisabledEntity(h.m, h.domain, conf, p) {
		h.m.disc.clearHash(p.hash)
		h.m.disc.done(p.hash, h.entry)
		return
	}
	e := h.newEntity(conf, p)
	h.m.goTask(func() {
		defer h.m.disc.done(p.hash, h.entry)
		_ = h.p.AddEntities(context.Background(), []entity.Entity{e}, false, nil)
	})
}

// raised logs a validation exception other than probatio.Invalid, which
// HA's dispatcher logs: the discovery hash is neither cleared nor done.
func (h *platformHelper) raised(p *discoveryPayload, err error) bool {
	var r *raisedError
	if !errors.As(err, &r) {
		return false
	}
	h.m.hass.Log.With("logger", "homeassistant.helpers.dispatcher").Error(
		fmt.Sprintf("Exception processing MQTT discovery message topic: '%s': %s", p.topic, r.Error()))
	return true
}

// setupYAML is _async_setup_entities for the YAML items.
func (h *platformHelper) setupYAML(ctx context.Context) {
	var entities []entity.Entity
	for _, item := range h.m.yamlItems(h.domain) {
		out, err := h.yamlSchema(item)
		if err != nil {
			h.m.invalidYAML(h.domain, item, err)
			continue
		}
		entities = append(entities, h.newEntity(out.(*pyval.Dict), nil))
	}
	if len(entities) > 0 {
		_ = h.p.AddEntities(ctx, entities, false, nil)
	}
}

// removeYAML removes the platform's YAML entities (the reload service).
func (h *platformHelper) removeYAML(ctx context.Context) {
	for _, en := range h.p.Entities() {
		if pe, ok := en.(platformEntity); ok && pe.mqtt().disc == nil {
			entity.Remove(ctx, en, false)
		}
	}
}
