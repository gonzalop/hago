package tasmota

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/registry"
)

type discoveredEntity struct {
	domain string
	entity entity.Entity
	update func(cfg *tasmotaConfig)
}

type discoveredDevice struct {
	mac        string
	cfg        *tasmotaConfig
	sensorsMsg *tasmotaSensorsMsg
	// entities keyed by unique_id.
	configEntities map[string]*discoveredEntity
	sensorEntities map[string]*discoveredEntity
}

type discovery struct {
	ctx       context.Context
	cancel    context.CancelFunc
	hass      *core.Hass
	mqtt      *mqtt.MQTT
	reg       *registry.Registries
	entry     *configentries.Entry
	prefix    string
	log       *slog.Logger
	platforms map[string]*entity.Platform

	opMu    sync.Mutex // serializes applyEntitySet and stop entity teardown
	mu      sync.Mutex
	stopped bool
	unsub   func()
	devices map[string]*discoveredDevice // keyed by MAC
	poller  *pollDeduper
}

func newDiscovery(
	h *core.Hass,
	m *mqtt.MQTT,
	reg *registry.Registries,
	entry *configentries.Entry,
	prefix string,
	platforms map[string]*entity.Platform,
	log *slog.Logger,
) *discovery {
	if log == nil {
		log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &discovery{
		ctx:       ctx,
		cancel:    cancel,
		hass:      h,
		mqtt:      m,
		reg:       reg,
		entry:     entry,
		prefix:    strings.TrimSuffix(prefix, "/"),
		log:       log,
		platforms: platforms,
		devices:   map[string]*discoveredDevice{},
		poller:    newPollDeduper(),
	}
}

func (d *discovery) start() error {
	topic := d.prefix + "/#"
	unsub, err := d.mqtt.Subscribe(topic, 0, d.handleMessage)
	if err != nil {
		return err
	}
	d.mu.Lock()
	d.unsub = unsub
	d.mu.Unlock()
	return nil
}

func (d *discovery) stop() {
	d.mu.Lock()
	d.stopped = true
	unsub := d.unsub
	d.unsub = nil
	d.mu.Unlock()

	if unsub != nil {
		unsub()
	}

	// Wait for any in-flight applyEntitySet to finish adding entities before
	// collecting and removing them, so newly added entities cannot leak.
	d.opMu.Lock()
	defer d.opMu.Unlock()

	d.mu.Lock()
	var toRemove []map[string]*discoveredEntity
	for _, dev := range d.devices {
		if len(dev.configEntities) > 0 {
			toRemove = append(toRemove, dev.configEntities)
			dev.configEntities = map[string]*discoveredEntity{}
		}
		if len(dev.sensorEntities) > 0 {
			toRemove = append(toRemove, dev.sensorEntities)
			dev.sensorEntities = map[string]*discoveredEntity{}
		}
	}
	d.devices = map[string]*discoveredDevice{}
	d.mu.Unlock()

	for _, m := range toRemove {
		d.removeEntityMap(m)
	}
	d.cancel()
}

func (d *discovery) handleMessage(msg mqtt.Message) {
	prefixSlash := d.prefix + "/"
	if !strings.HasPrefix(msg.Topic, prefixSlash) {
		return
	}
	rest := strings.TrimPrefix(msg.Topic, prefixSlash)
	parts := strings.Split(rest, "/")
	if len(parts) != 2 {
		return
	}
	mac, kind := parts[0], parts[1]
	if mac == "" {
		return
	}

	switch kind {
	case "config":
		d.handleConfig(mac, msg.Payload)
	case "sensors":
		d.handleSensors(mac, msg.Payload)
	}
}

func (d *discovery) handleConfig(mac string, payload []byte) {
	trimmed := strings.TrimSpace(string(payload))
	if trimmed == "" {
		d.removeDevice(mac)
		return
	}
	var cfg tasmotaConfig
	if err := json.Unmarshal(payload, &cfg); err != nil {
		d.log.Warn("tasmota: invalid config discovery payload", "mac", mac, "err", err)
		return
	}
	if cfg.MAC == "" {
		cfg.MAC = mac
	}
	if cfg.Topic == "" {
		d.log.Warn("tasmota: ignoring config without topic", "mac", mac)
		return
	}

	d.upsertDeviceRegistry(&cfg)

	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	dev, ok := d.devices[mac]
	if !ok {
		dev = &discoveredDevice{
			mac:            mac,
			configEntities: map[string]*discoveredEntity{},
			sensorEntities: map[string]*discoveredEntity{},
		}
		d.devices[mac] = dev
	}
	dev.cfg = &cfg
	pendingSensors := dev.sensorsMsg
	d.mu.Unlock()

	d.reconcileConfigEntities(dev, &cfg)
	if pendingSensors != nil {
		d.reconcileSensorEntities(dev, &cfg, pendingSensors)
	}
}

func (d *discovery) handleSensors(mac string, payload []byte) {
	trimmed := strings.TrimSpace(string(payload))
	if trimmed == "" {
		d.mu.Lock()
		dev := d.devices[mac]
		var old map[string]*discoveredEntity
		if dev != nil {
			dev.sensorsMsg = nil
			old = dev.sensorEntities
			dev.sensorEntities = map[string]*discoveredEntity{}
		}
		d.mu.Unlock()
		d.removeEntityMap(old)
		return
	}

	var sm tasmotaSensorsMsg
	if err := json.Unmarshal(payload, &sm); err != nil || sm.SN == nil {
		d.log.Warn("tasmota: invalid sensors discovery payload", "mac", mac, "err", err)
		return
	}

	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		return
	}
	dev, ok := d.devices[mac]
	if !ok {
		dev = &discoveredDevice{
			mac:            mac,
			configEntities: map[string]*discoveredEntity{},
			sensorEntities: map[string]*discoveredEntity{},
		}
		d.devices[mac] = dev
	}
	dev.sensorsMsg = &sm
	cfg := dev.cfg
	d.mu.Unlock()

	if cfg != nil {
		d.reconcileSensorEntities(dev, cfg, &sm)
	}
}

func (d *discovery) upsertDeviceRegistry(cfg *tasmotaConfig) {
	if d.reg == nil || d.reg.Devices == nil {
		return
	}
	name := cfg.DeviceName
	if name == "" {
		name = cfg.Hostname
	}
	if name == "" {
		name = "Tasmota"
	}
	mfg := "Tasmota"
	info := registry.DeviceInfo{
		Connections:  [][2]string{{"mac", normalizeMAC(cfg.MAC)}},
		Name:         registry.Set(&name),
		Manufacturer: registry.Set(&mfg),
	}
	if cfg.Model != "" {
		m := cfg.Model
		info.Model = registry.Set(&m)
	}
	if cfg.SWVersion != "" {
		sw := cfg.SWVersion
		info.SWVersion = registry.Set(&sw)
	}
	if cfg.IP != "" {
		u := "http://" + cfg.IP + "/"
		info.ConfigurationURL = registry.Set(&u)
	}
	if _, err := d.reg.Devices.GetOrCreate(d.entry.EntryID, info); err != nil {
		d.log.Warn("tasmota: failed to register device", "mac", cfg.MAC, "err", err)
	}
}

func (d *discovery) removeDevice(mac string) {
	d.mu.Lock()
	dev := d.devices[mac]
	delete(d.devices, mac)
	var cfgEnts, snsEnts map[string]*discoveredEntity
	if dev != nil {
		cfgEnts = dev.configEntities
		snsEnts = dev.sensorEntities
		dev.configEntities = map[string]*discoveredEntity{}
		dev.sensorEntities = map[string]*discoveredEntity{}
	}
	d.mu.Unlock()

	d.removeEntityMap(cfgEnts)
	d.removeEntityMap(snsEnts)
	if d.reg != nil && d.reg.Devices != nil {
		if de := d.reg.Devices.GetDeviceByConnection([2]string{"mac", normalizeMAC(mac)}, d.entry.EntryID); de != nil {
			_ = d.reg.Devices.RemoveDevice(de.ID)
		}
	}
}

// clearDiscoveryTopic clears retained MQTT discovery topics for a discovered
// Tasmota device when removed via the device registry.
func (d *discovery) clearDiscoveryTopic(ctx context.Context, mac string) {
	norm := normalizeMAC(mac)
	d.mu.Lock()
	var rawMAC string
	for k := range d.devices {
		if normalizeMAC(k) == norm {
			rawMAC = k
			break
		}
	}
	d.mu.Unlock()
	if rawMAC == "" || d.mqtt == nil {
		return
	}
	_ = d.mqtt.Publish(ctx, d.prefix+"/"+rawMAC+"/config", nil, 0, true, nil)
	_ = d.mqtt.Publish(ctx, d.prefix+"/"+rawMAC+"/sensors", nil, 0, true, nil)
}

func (d *discovery) removeEntityMap(m map[string]*discoveredEntity) {
	for _, de := range m {
		if p := d.platforms[de.domain]; p != nil {
			if eid := de.entity.EntityBase().EntityID(); eid != "" {
				p.RemoveEntity(d.ctx, eid)
			}
		}
	}
}

func (d *discovery) reconcileConfigEntities(dev *discoveredDevice, cfg *tasmotaConfig) {
	desired := d.buildConfigEntities(cfg)
	d.applyEntitySet(dev, true, desired, cfg)
}

func (d *discovery) reconcileSensorEntities(dev *discoveredDevice, cfg *tasmotaConfig, sm *tasmotaSensorsMsg) {
	desired := d.buildSensorEntities(cfg, sm)
	d.applyEntitySet(dev, false, desired, cfg)
}

func (d *discovery) applyEntitySet(dev *discoveredDevice, isConfig bool, desired map[string]*discoveredEntity, cfg *tasmotaConfig) {
	d.opMu.Lock()
	defer d.opMu.Unlock()

	d.mu.Lock()
	if d.stopped || d.devices[dev.mac] != dev {
		d.mu.Unlock()
		return
	}
	var current map[string]*discoveredEntity
	if isConfig {
		current = dev.configEntities
	} else {
		current = dev.sensorEntities
	}

	var toRemove []*discoveredEntity
	for uid, old := range current {
		if _, keep := desired[uid]; !keep {
			toRemove = append(toRemove, old)
			delete(current, uid)
		}
	}

	toAdd := map[string][]entity.Entity{}
	var toUpdate []*discoveredEntity
	for uid, want := range desired {
		if existing, ok := current[uid]; ok {
			toUpdate = append(toUpdate, existing)
		} else {
			current[uid] = want
			toAdd[want.domain] = append(toAdd[want.domain], want.entity)
		}
	}
	d.mu.Unlock()

	for _, old := range toRemove {
		if p := d.platforms[old.domain]; p != nil {
			if eid := old.entity.EntityBase().EntityID(); eid != "" {
				p.RemoveEntity(d.ctx, eid)
			}
		}
	}
	for _, existing := range toUpdate {
		if existing.update != nil {
			existing.update(cfg)
		}
	}
	for domain, list := range toAdd {
		if p := d.platforms[domain]; p != nil && len(list) > 0 {
			if err := p.AddEntities(d.ctx, list, false, nil); err != nil {
				d.log.Warn("tasmota: failed to add entities", "domain", domain, "err", err)
			}
		}
	}
}

func (d *discovery) buildConfigEntities(cfg *tasmotaConfig) map[string]*discoveredEntity {
	out := map[string]*discoveredEntity{}

	// Count total relays/lights for single-channel POWER vs POWER1 naming.
	activeRelays := 0
	for _, r := range cfg.Relays {
		if r == rlRelay || r == rlLight {
			activeRelays++
		}
	}
	singleRelay := activeRelays == 1
	so30 := cfg.setOption("30") == 1

	// Relays & Lights.
	for i, r := range cfg.Relays {
		switch r {
		case rlRelay:
			if so30 {
				l := newTasmotaLight(d.mqtt, cfg, i, singleRelay, lightTypeNone)
				l.base.setPoll("STATE", "", d.poller)
				uid := l.base.uniqueID
				idx := i
				out[uid] = &discoveredEntity{
					domain: light.Domain,
					entity: l,
					update: func(c *tasmotaConfig) {
						l.base.updateConfig(c, c.friendlyName(idx, fmt.Sprintf("Light %d", idx+1)))
					},
				}
			} else {
				sw := newTasmotaSwitch(d.mqtt, cfg, i, singleRelay)
				sw.base.setPoll("STATE", "", d.poller)
				uid := sw.base.uniqueID
				idx := i
				out[uid] = &discoveredEntity{
					domain: switchcomp.Domain,
					entity: sw,
					update: func(c *tasmotaConfig) {
						sw.base.updateConfig(c, c.friendlyName(idx, fmt.Sprintf("Switch %d", idx+1)))
					},
				}
			}
		case rlLight:
			ltype := cfg.LightSubType
			if ltype == lightTypeNone {
				ltype = lightTypeDimmer
			}
			l := newTasmotaLight(d.mqtt, cfg, i, singleRelay, ltype)
			l.base.setPoll("STATE", "", d.poller)
			uid := l.base.uniqueID
			idx := i
			out[uid] = &discoveredEntity{
				domain: light.Domain,
				entity: l,
				update: func(c *tasmotaConfig) {
					lt := c.LightSubType
					if lt == lightTypeNone {
						lt = lightTypeDimmer
					}
					l.configureCapabilities(c, lt)
					l.base.updateConfig(c, c.friendlyName(idx, fmt.Sprintf("Light %d", idx+1)))
				},
			}
		}
	}

	// Shutters (pairs of rl == 3).
	shutterCount := countShutters(cfg.Relays)
	for i := range shutterCount {
		c := newTasmotaCover(d.mqtt, cfg, i)
		c.base.setPoll("STATUS", "10", d.poller)
		uid := c.base.uniqueID
		out[uid] = &discoveredEntity{
			domain: cover.Domain,
			entity: c,
			update: func(nc *tasmotaConfig) {
				c.configureFromConfig(nc)
				c.base.updateConfig(nc, "")
			},
		}
	}

	// Binary sensors (Tasmota switches: swc[i] >= 0, excluding mode 15=FOLLOW_INV? No, hatasmota creates binary_sensor for swc >= 0 except detached/unused -1).
	for i, mode := range cfg.Switches {
		if mode < 0 {
			continue
		}
		bs := newTasmotaBinarySensor(d.mqtt, cfg, i)
		bs.base.setPoll("STATUS", "10", d.poller)
		uid := bs.base.uniqueID
		idx := i
		out[uid] = &discoveredEntity{
			domain: binarysensor.Domain,
			entity: bs,
			update: func(nc *tasmotaConfig) {
				bs.configureFromConfig(nc)
				bs.base.updateConfig(nc, nc.switchName(idx))
			},
		}
	}

	// Fan (iFan02/iFan03).
	if cfg.IFan == 1 {
		f := newTasmotaFan(d.mqtt, cfg)
		f.base.setPoll("STATE", "", d.poller)
		out[f.base.uniqueID] = &discoveredEntity{
			domain: fan.Domain,
			entity: f,
			update: func(nc *tasmotaConfig) {
				f.base.updateConfig(nc, "")
			},
		}
	}

	// Diagnostic status sensors.
	for _, def := range statusSensorDefs {
		spec := tasmotaSensorSpec{
			uniqueID:        fmt.Sprintf("%s_status_sensor_status_sensor_%s", cfg.MAC, def.key),
			name:            def.name,
			path:            def.telePath,
			statPath:        def.statPath,
			statusTopic:     def.statusTopic,
			deviceClass:     def.deviceClass,
			stateClass:      def.stateClass,
			icon:            def.icon,
			unit:            def.unit,
			entityCategory:  "diagnostic",
			disabledDefault: def.disabledDefault,
			isRestartTime:   def.isRestartTime,
		}
		s := newTasmotaSensor(d.mqtt, cfg, spec)
		s.base.setPoll("STATUS", strconv.Itoa(def.statusTopic), d.poller)
		out[spec.uniqueID] = &discoveredEntity{
			domain: sensor.Domain,
			entity: s,
			update: func(nc *tasmotaConfig) {
				s.base.updateConfig(nc, "")
			},
		}
	}

	return out
}

// countShutters counts Tasmota shutters from the rl array (each pair of rl==3 is
// one shutter; an odd count of rl==3 is invalid per hatasmota).
func countShutters(relays []int) int {
	n := 0
	for _, r := range relays {
		if r == rlShutter {
			n++
		}
	}
	if n == 0 || n%2 != 0 {
		return 0
	}
	return n / 2
}

type snUnits struct {
	temp     string
	pressure string
	speed    string
}

func (d *discovery) buildSensorEntities(cfg *tasmotaConfig, sm *tasmotaSensorsMsg) map[string]*discoveredEntity {
	out := map[string]*discoveredEntity{}
	if sm == nil || sm.SN == nil {
		return out
	}
	u := snUnits{
		temp:     "°C",
		pressure: "hPa",
	}
	if raw, ok := sm.SN["TempUnit"].(string); ok && raw != "" {
		u.temp = mapTempUnit(raw)
	}
	if raw, ok := sm.SN["PressureUnit"].(string); ok && raw != "" {
		u.pressure = mapPressureUnit(raw)
	}
	if raw, ok := sm.SN["SpeedUnit"].(string); ok && raw != "" {
		u.speed = mapSpeedUnit(raw)
	}

	keys := make([]string, 0, len(sm.SN))
	for k := range sm.SN {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		if skipTopLevelSensorKey(k) {
			continue
		}
		d.walkSensorNode(cfg, u, []string{k}, sm.SN[k], out)
	}
	return out
}

func skipTopLevelSensorKey(k string) bool {
	switch k {
	case "Time", "TempUnit", "PressureUnit", "SpeedUnit":
		return true
	}
	if strings.HasPrefix(k, "Switch") || strings.HasPrefix(k, "Shutter") {
		return true
	}
	return false
}

func (d *discovery) walkSensorNode(
	cfg *tasmotaConfig,
	u snUnits,
	path []string,
	val any,
	out map[string]*discoveredEntity,
) {
	switch node := val.(type) {
	case map[string]any:
		keys := make([]string, 0, len(node))
		for k := range node {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if k == "Id" && len(path) == 1 {
				// Sensor hardware IDs (e.g. DS18B20 Id) are metadata, not sensors.
				continue
			}
			next := append(append([]string(nil), path...), k)
			d.walkSensorNode(cfg, u, next, node[k], out)
		}
	case []any:
		for i, item := range node {
			next := append(append([]string(nil), path...), strconv.Itoa(i))
			d.walkSensorNode(cfg, u, next, item, out)
		}
	default:
		spec := buildTelemetrySensorSpec(cfg.MAC, u, path, val)
		s := newTasmotaSensor(d.mqtt, cfg, spec)
		s.base.setPoll("STATUS", "10", d.poller)
		out[spec.uniqueID] = &discoveredEntity{
			domain: sensor.Domain,
			entity: s,
			update: func(nc *tasmotaConfig) {
				s.base.updateConfig(nc, "")
			},
		}
	}
}

func buildTelemetrySensorSpec(mac string, u snUnits, path []string, sample any) tasmotaSensorSpec {
	uid := fmt.Sprintf("%s_sensor_sensor_%s", mac, strings.Join(path, "_"))
	name := strings.Join(path, " ")

	// Determine the quantity key: normally the last non-numeric path segment.
	qty := ""
	for _, p := range slices.Backward(path) {
		if _, err := strconv.Atoi(p); err != nil {
			qty = p
			break
		}
	}

	meta, ok := sensorQuantityMeta[qty]
	if !ok {
		meta = sensorQuantityMeta[stripTrailingDigits(qty)]
	}
	unit := meta.unit
	dc := meta.deviceClass
	sc := meta.stateClass
	icon := meta.icon

	// Apply dynamic units from TempUnit / PressureUnit / SpeedUnit.
	baseQty := stripTrailingDigits(qty)
	switch {
	case baseQty == "Temperature" || baseQty == "DewPoint":
		unit = u.temp
	case baseQty == "Pressure" || baseQty == "SeaPressure":
		unit = u.pressure
	case len(path) >= 2 && path[len(path)-2] == "Speed" && u.speed != "":
		unit = u.speed
	}

	// If unknown sensor has a numeric sample value (e.g., COUNTER.C1 = 0),
	// match HA tasmota/sensor.py: set state_class = measurement.
	if dc == "" && sc == "" && unit == "" && isJSONNumeric(sample) {
		sc = "measurement"
	}

	return tasmotaSensorSpec{
		uniqueID:    uid,
		name:        name,
		path:        path,
		statusTopic: -1,
		deviceClass: dc,
		stateClass:  sc,
		icon:        icon,
		unit:        unit,
	}
}

func isJSONNumeric(v any) bool {
	switch v.(type) {
	case float64, int, int64, json.Number:
		return true
	default:
		return false
	}
}
