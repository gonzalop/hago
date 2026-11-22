package mqtt

// This file is HA's components/mqtt/discovery.py.

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// topicMatcher is TOPIC_MATCHER (re.match: anchored at the start only).
var topicMatcher = regexp.MustCompile(`^(\w+)/(?:([a-zA-Z0-9_-]+)/)?([a-zA-Z0-9_-]+)/config`)

// discoveryHash is a discovery hash: the component and discovery id.
type discoveryHash struct{ component, id string }

// discoveryPayload is MQTTDiscoveryPayload with its discovery_data.
type discoveryPayload struct {
	d               *pyval.Dict
	deviceDiscovery bool
	migrate         bool
	hash            discoveryHash
	topic           string
}

func (p *discoveryPayload) empty() bool { return p.d.Len() == 0 }

// discovery is the discovery state of MqttData and async_start's closures.
// It outlives entry reloads, like HA's.
type discovery struct {
	m *MQTT

	mu      sync.Mutex
	already map[discoveryHash]bool
	// pending are the hashes being processed with their queued payloads
	// (oldest first).
	pending map[discoveryHash][]*discoveryPayload
	// updated are the MQTT_DISCOVERY_UPDATED listeners.
	updated map[discoveryHash]*listener
	unsubs  []func()
	// setupLocks are platform_setup_lock.
	setupLocks map[string]*sync.Mutex
	// unsupported are the components hago cannot set up, reported once.
	unsupported map[string]bool
}

func newDiscovery(m *MQTT) *discovery {
	return &discovery{m: m, already: map[discoveryHash]bool{}, pending: map[discoveryHash][]*discoveryPayload{},
		updated: map[discoveryHash]*listener{}, setupLocks: map[string]*sync.Mutex{},
		unsupported: map[string]bool{}}
}

// start is async_start.
//
// shortcut: no integration discovery (the mqtt matchers of manifests);
// hago has no integration discovered over MQTT.
func (d *discovery) start(prefix string, qos byte, e *configentries.Entry) {
	var topics []string
	for _, c := range supportedComponents {
		topics = append(topics, prefix+"/"+c+"/+/config")
	}
	for _, c := range supportedComponents {
		topics = append(topics, prefix+"/"+c+"/+/+/config")
	}
	topics = append(topics, prefix+"/device/+/config", prefix+"/device/+/+/config")
	var unsubs []func()
	for _, t := range topics {
		unsub, err := d.m.Subscribe(t, qos, func(msg Message) { d.received(prefix, e, msg) })
		if err == nil {
			unsubs = append(unsubs, unsub)
		}
	}
	d.mu.Lock()
	d.unsubs = unsubs
	d.mu.Unlock()
}

// stop is async_stop.
func (d *discovery) stop() {
	d.mu.Lock()
	unsubs := d.unsubs
	d.unsubs = nil
	d.mu.Unlock()
	for _, u := range unsubs {
		u()
	}
}

// clearHash is clear_discovery_hash.
func (d *discovery) clearHash(h discoveryHash) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.already, h)
}

// setHash is set_discovery_hash.
func (d *discovery) setHash(h discoveryHash) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.already[h] = true
}

// listener is an MQTT_DISCOVERY_UPDATED listener.
type listener struct{ fn func(*discoveryPayload) }

// listen connects an MQTT_DISCOVERY_UPDATED listener.
func (d *discovery) listen(h discoveryHash, fn func(*discoveryPayload)) (remove func()) {
	l := &listener{fn}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.updated[h] = l
	return func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.updated[h] == l {
			delete(d.updated, h)
		}
	}
}

// done is MQTT_DISCOVERY_DONE: the next queued payload of h is processed.
func (d *discovery) done(h discoveryHash, e *configentries.Entry) {
	d.mu.Lock()
	q, ok := d.pending[h]
	if !ok {
		d.mu.Unlock()
		return
	}
	if len(q) == 0 {
		delete(d.pending, h)
		d.mu.Unlock()
		return
	}
	p := q[0]
	d.pending[h] = q[1:]
	d.mu.Unlock()
	d.process(h, p, e)
}

// originLog is get_origin_log_string.
func originLog(p *pyval.Dict, includeURL bool) string {
	o, ok := p.GetStr("origin")
	od, isDict := o.(*pyval.Dict)
	if !ok || !isDict {
		return ""
	}
	s := " from external application " + pyval.Str(must(od.GetStr("name")))
	if v, ok := od.GetStr("sw_version"); ok && pyval.Truthy(v) {
		s += ", version: " + pyval.Str(v)
	}
	if includeURL {
		if v, ok := od.GetStr("support_url"); ok && pyval.Truthy(v) {
			s += ", support URL: " + pyval.Str(v)
		}
	}
	return s
}

// supportURL is get_origin_support_url.
func supportURL(p *pyval.Dict) string {
	if o, ok := p.GetStr("origin"); ok {
		if od, ok := o.(*pyval.Dict); ok {
			if v, ok := od.GetStr("support_url"); ok && v != nil {
				return pyval.Str(v)
			}
		}
	}
	return ""
}

// replaceAbbreviations is _replace_abbreviations.
//
// shortcut: the expanded keys move to the end in payload order; HA moves
// them in set iteration order (string hashes), which only shows in the
// order of a logged payload.
func replaceAbbreviations(v any, table map[string]string) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return
	}
	var found []string
	for _, k := range d.Keys() {
		if s, ok := k.(string); ok {
			if _, abbr := table[s]; abbr {
				found = append(found, s)
			}
		}
	}
	for _, k := range found {
		v, _ := d.GetStr(k)
		d.Delete(k)
		_ = d.Set(table[k], v)
	}
}

// ensureList is probatio.EnsureList.
func ensureList(v any) []any {
	switch x := v.(type) {
	case nil:
		return nil
	case *pyval.List:
		return x.Items
	}
	return []any{v}
}

// replaceAllAbbreviations is _replace_all_abbreviations.
func replaceAllAbbreviations(p *pyval.Dict, componentOnly bool) {
	replaceAbbreviations(p, abbreviations)
	if v, ok := p.GetStr("availability"); ok {
		for _, a := range ensureList(v) {
			replaceAbbreviations(a, abbreviations)
		}
	}
	if componentOnly {
		return
	}
	if v, ok := p.GetStr("origin"); ok {
		replaceAbbreviations(v, originAbbreviations)
	}
	if v, ok := p.GetStr("device"); ok {
		replaceAbbreviations(v, deviceAbbreviations)
		if dd, ok := v.(*pyval.Dict); ok {
			if c, ok := dd.GetStr("child_device"); ok {
				replaceAbbreviations(c, deviceAbbreviations)
			}
		}
	}
	v, _ := p.GetStr("child_devices")
	for _, c := range ensureList(v) {
		cd, ok := c.(*pyval.Dict)
		if !ok {
			continue
		}
		replaceAbbreviations(cd, deviceAbbreviations)
		replaceAbbreviations(cd, abbreviations)
		replaceComponentAbbreviations(cd)
	}
	replaceComponentAbbreviations(p)
}

// replaceComponentAbbreviations is _replace_component_abbreviations.
func replaceComponentAbbreviations(p *pyval.Dict) {
	v, _ := p.GetStr("components")
	comps, ok := v.(*pyval.Dict)
	if !ok {
		return
	}
	for _, c := range comps.Values() {
		if cd, ok := c.(*pyval.Dict); ok {
			replaceAllAbbreviations(cd, true)
		}
	}
}

// replaceTopicBase is _replace_topic_base.
func replaceTopicBase(p *pyval.Dict) {
	b, _ := p.GetStr("~")
	p.Delete("~")
	base := pyval.Str(b)
	for i := range p.Len() {
		k, v := p.At(i)
		key, _ := k.(string)
		s, ok := v.(string)
		if !ok || s == "" || !strings.HasSuffix(key, "topic") {
			continue
		}
		if s[0] == '~' {
			s = base + s[1:]
			_ = p.Set(k, s)
		}
		if s[len(s)-1] == '~' {
			_ = p.Set(k, s[:len(s)-1]+base)
		}
	}
	if v, ok := p.GetStr("availability"); ok && pyval.Truthy(v) {
		for _, a := range ensureList(v) {
			ad, ok := a.(*pyval.Dict)
			if !ok {
				continue
			}
			t, _ := ad.GetStr("topic")
			topic := pyval.Str(t)
			if topic == "" {
				continue
			}
			if topic[0] == '~' {
				topic = base + topic[1:]
				_ = ad.Set("topic", topic)
			}
			if topic[len(topic)-1] == '~' {
				_ = ad.Set("topic", topic[:len(topic)-1]+base)
			}
		}
	}
}

// processMigration is _async_process_discovery_migration.
func (d *discovery) processMigration(p *discoveryPayload) bool {
	if v, ok := p.d.GetStr("migr_discvry"); ok {
		p.d.Delete("migr_discvry")
		if pyval.Truthy(v) {
			_ = p.d.Set("migrate_discovery", v)
		}
	}
	if _, ok := p.d.GetStr("migrate_discovery"); !ok {
		return false
	}
	if _, err := migrateSchema(p.d); err != nil {
		d.m.log.Warn(err.Error())
		return false
	}
	p.migrate = true
	p.d = pyval.NewDict()
	return true
}

var migrateSchema = schema.NewDict(schema.PreventExtra, f(optional("migrate_discovery"), schema.Literal(true))).Validate

// generateDeviceConfig is _generate_device_config.
func (d *discovery) generateDeviceConfig(objectID, nodeID string, migrate bool) *discoveryPayload {
	deviceNodeID := objectID
	if nodeID != "" {
		deviceNodeID = nodeID + " " + objectID
	}
	comps := pyval.NewDict()
	d.mu.Lock()
	hashes := make([]discoveryHash, 0, len(d.already))
	for h := range d.already {
		hashes = append(hashes, h)
	}
	d.mu.Unlock()
	sort.Slice(hashes, func(i, j int) bool {
		if hashes[i].component != hashes[j].component {
			return hashes[i].component < hashes[j].component
		}
		return hashes[i].id < hashes[j].id
	})
	for _, h := range hashes {
		ids := strings.Split(h.id, " ")
		var compNodeID string
		if len(ids) > 2 {
			compNodeID = ids[1] + " " + ids[0]
			ids = ids[2:]
		} else {
			compNodeID = ids[0]
			ids = ids[1:]
		}
		if len(ids) == 0 {
			continue
		}
		if deviceNodeID == compNodeID {
			_ = comps.Set(strings.Join(ids, " "), pyval.DictOf("platform", h.component))
		}
	}
	if comps.Len() == 0 {
		return &discoveryPayload{d: pyval.NewDict(), migrate: migrate}
	}
	return &discoveryPayload{d: pyval.DictOf("device", pyval.NewDict(), "components", comps), migrate: migrate}
}

// parseDevicePayload is _parse_device_payload.
func (d *discovery) parseDevicePayload(payload, topic, objectID, nodeID string) *discoveryPayload {
	if payload == "" {
		p := d.generateDeviceConfig(objectID, nodeID, false)
		if p.empty() {
			node := "None"
			if nodeID != "" {
				node = nodeID
			}
			d.m.log.Warn(fmt.Sprintf("No device components to cleanup for %s, node_id '%s'", objectID, node))
		}
		return p
	}
	v, err := pyval.FromJSON([]byte(payload))
	dd, ok := v.(*pyval.Dict)
	if err != nil || !ok {
		d.m.log.Warn(fmt.Sprintf("Unable to parse JSON discovery payload on topic '%s': '%s'", topic, payload))
		return &discoveryPayload{d: pyval.NewDict()}
	}
	p := &discoveryPayload{d: dd}
	if d.processMigration(p) {
		return d.generateDeviceConfig(objectID, nodeID, true)
	}
	replaceAllAbbreviations(dd, false)
	// HA validates and keeps the payload as received: the components
	// check their own config, the device included.
	if _, err := d.m.schemas.deviceDiscovery(dd); err != nil {
		d.m.log.Warn(fmt.Sprintf("Invalid MQTT device discovery payload for %s, %s: '%s'", objectID, err.Error(), payload))
		return &discoveryPayload{d: pyval.NewDict()}
	}
	return p
}

// validOrigin is _valid_origin_info.
func (d *discovery) validOrigin(p *pyval.Dict) bool {
	o, ok := p.GetStr("origin")
	if !ok {
		return true
	}
	if _, err := originSchema(o); err != nil {
		d.m.log.Warn(fmt.Sprintf("Unable to parse origin information from discovery message: %s, got %s", err.Error(), pyval.Repr(o)))
		return false
	}
	return true
}

// component is MqttComponentConfig.
type component struct {
	component, objectID, nodeID string
	payload                     *discoveryPayload
}

// received is async_discovery_message_received.
func (d *discovery) received(prefix string, e *configentries.Entry, msg Message) {
	if c := d.m.currentClient(); c != nil {
		c.MarkDiscovery()
	}
	topic := msg.Topic
	payload, ok := decode(msg.Payload, defaultEncoding)
	if !ok {
		d.m.log.Warn(fmt.Sprintf("Can't decode payload %s on %s with encoding utf-8 (for discovery)", pyval.Repr(msg.Payload), topic))
		return
	}
	trimmed := strings.Replace(topic, prefix+"/", "", 1)
	match := topicMatcher.FindStringSubmatch(trimmed)
	if match == nil {
		if strings.HasSuffix(trimmed, "config") {
			d.m.log.Warn(fmt.Sprintf("Received message on illegal discovery topic '%s'. The topic contains non allowed characters. "+
				"For more information see https://www.home-assistant.io/integrations/mqtt/#discovery-topic", topic))
		}
		return
	}
	comp, nodeID, objectID := match[1], match[2], match[3]
	var found []component
	if comp == "device" {
		dp := d.parseDevicePayload(payload, topic, objectID, nodeID)
		if dp.empty() {
			return
		}
		found = d.deviceComponents(dp, objectID, nodeID)
	} else {
		dd := pyval.NewDict()
		if payload != "" {
			v, err := pyval.FromJSON([]byte(payload))
			var isDict bool
			dd, isDict = v.(*pyval.Dict)
			if err != nil || !isDict {
				d.m.log.Warn(fmt.Sprintf("Unable to parse JSON discovery payload on topic '%s': '%s'", topic, payload))
				return
			}
		}
		p := &discoveryPayload{d: dd}
		if !d.processMigration(p) {
			replaceAllAbbreviations(dd, false)
			if !d.validOrigin(dd) {
				return
			}
		}
		found = append(found, component{comp, objectID, nodeID, p})
	}
	for _, c := range found {
		p := c.payload
		if _, ok := p.d.GetStr("~"); ok {
			replaceTopicBase(p.d)
		}
		id := c.objectID
		if c.nodeID != "" {
			id = c.nodeID + " " + c.objectID
		}
		p.hash = discoveryHash{c.component, id}
		p.topic = topic
		d.mu.Lock()
		if q, ok := d.pending[p.hash]; ok {
			d.pending[p.hash] = append(q, p)
			d.mu.Unlock()
			d.m.log.Debug(fmt.Sprintf("Component has already been discovered: %s %s, queuing update", c.component, id))
			// HA returns here, the remaining components of a device
			// payload are dropped.
			return
		}
		d.mu.Unlock()
		d.process(p.hash, p, e)
	}
}

// deviceComponents is the device branch of async_discovery_message_received.
//
// shortcut: the components of child devices are not set up (hago's device
// registry cannot create child devices yet); they are reported.
func (d *discovery) deviceComponents(dp *discoveryPayload, objectID, nodeID string) []component {
	device, _ := dp.d.GetStr("device")
	origin, _ := dp.d.GetStr("origin")
	var out []component
	if v, ok := dp.d.GetStr("child_devices"); ok {
		for _, c := range ensureList(v) {
			cd := c.(*pyval.Dict)
			d.m.log.Warn("hago does not support MQTT child devices yet; the components of child device " +
				pyval.Repr(must(cd.GetStr("identifiers"))) + " are not set up")
		}
	}
	v, _ := dp.d.GetStr("components")
	comps, _ := v.(*pyval.Dict)
	if comps == nil {
		comps = pyval.NewDict()
	}
	for i := range comps.Len() {
		k, cv := comps.At(i)
		conf := cv.(*pyval.Dict)
		plat, _ := conf.GetStr("platform")
		conf.Delete("platform")
		objID := k.(string)
		if nodeID != "" {
			objID = nodeID + " " + objID
		}
		p := &discoveryPayload{d: conf, deviceDiscovery: true, migrate: dp.migrate}
		if conf.Len() > 0 {
			_ = conf.Set("device", device)
			_ = conf.Set("origin", origin)
			for _, o := range sharedOptions {
				if sv, ok := dp.d.GetStr(o); ok {
					if _, has := conf.GetStr(o); !has {
						_ = conf.Set(o, sv)
					}
				}
			}
		}
		out = append(out, component{pyval.Str(plat), objID, objectID, p})
	}
	return out
}

// process is async_process_discovery_payload.
func (d *discovery) process(h discoveryHash, p *discoveryPayload, e *configentries.Entry) {
	d.mu.Lock()
	already := d.already[h]
	if _, pending := d.pending[h]; (already || !p.empty()) && !pending {
		d.pending[h] = nil
	}
	upd := d.updated[h]
	d.mu.Unlock()
	switch {
	case !d.m.platformLoaded(h.component) && !p.empty():
		d.m.goTask(func() { d.componentSetup(h.component, p, e) })
	case already:
		d.m.log.Debug(fmt.Sprintf("Component has already been discovered: %s %s, sending update", h.component, h.id))
		if upd != nil {
			upd.fn(p)
		}
	case !p.empty():
		d.addComponent(p, e)
	default:
		d.done(h, e)
	}
}

// componentSetup is _async_component_setup.
func (d *discovery) componentSetup(comp string, p *discoveryPayload, e *configentries.Entry) {
	if !slices.Contains(hagoPlatforms, comp) {
		d.mu.Lock()
		report := !d.unsupported[comp]
		d.unsupported[comp] = true
		d.mu.Unlock()
		if report {
			d.m.log.Warn("hago does not support MQTT " + comp + " discovery yet; it is not set up")
		}
		d.done(p.hash, e)
		return
	}
	d.mu.Lock()
	l := d.setupLocks[comp]
	if l == nil {
		l = &sync.Mutex{}
		d.setupLocks[comp] = l
	}
	d.mu.Unlock()
	l.Lock()
	if !d.m.platformLoaded(comp) {
		d.m.forwardPlatforms(context.Background(), e, []string{comp})
	}
	l.Unlock()
	d.addComponent(p, e)
}

// addComponent is _async_add_component.
func (d *discovery) addComponent(p *discoveryPayload, e *configentries.Entry) {
	d.m.log.Debug(fmt.Sprintf("Found new component: %s %s%s", p.hash.component, p.hash.id, originLog(p.d, true)))
	d.setHash(p.hash)
	if p.hash.component == "device_automation" {
		d.m.handleDeviceAutomationDiscovery(p, e)
		return
	}
	if pl := d.m.platformHelper(p.hash.component); pl != nil {
		pl.discovered(p)
		return
	}
	d.done(p.hash, e)
}
