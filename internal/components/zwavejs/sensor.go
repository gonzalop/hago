package zwavejs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	rssiErrorNotAvailable      = 127
	rssiErrorMaxPowerSaturated = 126
	rssiErrorBelowSensitivity  = 125
)

var meterTypeNames = map[int]string{
	1: "ELECTRIC",
	2: "GAS",
	3: "WATER",
	4: "HEATING",
	5: "COOLING",
}

type sensorDesc struct {
	key            string
	name           string
	deviceClass    string
	stateClass     string
	nativeUnit     string
	entityCategory string
	enabledDefault *bool
}

type sensorDescUnitKey struct {
	key  string
	unit string
}

var sensorDescKeyUnitMap = map[sensorDescUnitKey]sensorDesc{
	{"battery_maximum_capacity", "%"}: {
		key: "battery_maximum_capacity", entityCategory: "diagnostic", stateClass: "measurement",
		nativeUnit: "%", enabledDefault: new(false),
	},
	{"battery_temperature", "°C"}: {
		key: "battery_temperature", deviceClass: "temperature", entityCategory: "diagnostic",
		stateClass: "measurement", nativeUnit: "°C", enabledDefault: new(false),
	},
	{"current", "A"}: {
		key: "current", deviceClass: "current", stateClass: "measurement", nativeUnit: "A",
	},
	{"voltage", "V"}: {
		key: "voltage", deviceClass: "voltage", stateClass: "measurement", nativeUnit: "V",
	},
	{"voltage", "mV"}: {
		key: "voltage", deviceClass: "voltage", stateClass: "measurement", nativeUnit: "mV",
	},
	{"energy_total_increasing", "kWh"}: {
		key: "energy_total_increasing", deviceClass: "energy", stateClass: "total_increasing", nativeUnit: "kWh",
	},
	{"power", "W"}: {
		key: "power", deviceClass: "power", stateClass: "measurement", nativeUnit: "W",
	},
	{"power_factor", "%"}: {
		key: "power_factor", deviceClass: "power_factor", stateClass: "measurement", nativeUnit: "%",
	},
	{"co", "ppm"}: {
		key: "co", deviceClass: "carbon_monoxide", stateClass: "measurement", nativeUnit: "ppm",
	},
	{"co2", "ppm"}: {
		key: "co2", deviceClass: "carbon_dioxide", stateClass: "measurement", nativeUnit: "ppm",
	},
	{"humidity", "%"}: {
		key: "humidity", deviceClass: "humidity", stateClass: "measurement", nativeUnit: "%",
	},
	{"illuminance", "lx"}: {
		key: "illuminance", deviceClass: "illuminance", stateClass: "measurement", nativeUnit: "lx",
	},
	{"pressure", "kPa"}: {
		key: "pressure", deviceClass: "pressure", stateClass: "measurement", nativeUnit: "kPa",
	},
	{"pressure", "psi"}: {
		key: "pressure", deviceClass: "pressure", stateClass: "measurement", nativeUnit: "psi",
	},
	{"pressure", "inHg"}: {
		key: "pressure", deviceClass: "pressure", stateClass: "measurement", nativeUnit: "inHg",
	},
	{"pressure", "mmHg"}: {
		key: "pressure", deviceClass: "pressure", stateClass: "measurement", nativeUnit: "mmHg",
	},
	{"signal_strength", "dBm"}: {
		key: "signal_strength", deviceClass: "signal_strength", entityCategory: "diagnostic",
		enabledDefault: new(false), stateClass: "measurement", nativeUnit: "dBm",
	},
	{"target_temperature", "°C"}: {
		key: "target_temperature", deviceClass: "temperature", nativeUnit: "°C",
	},
	{"target_temperature", "°F"}: {
		key: "target_temperature", deviceClass: "temperature", nativeUnit: "°F",
	},
	{"energy_production_time", "s"}: {
		key: "energy_production_time", name: "Energy production time", deviceClass: "duration", nativeUnit: "s",
	},
	{"energy_production_time", "h"}: {
		key: "energy_production_time", deviceClass: "duration", nativeUnit: "h",
	},
	{"energy_production_today", "Wh"}: {
		key: "energy_production_today", name: "Energy production today", deviceClass: "energy",
		stateClass: "total_increasing", nativeUnit: "Wh",
	},
	{"energy_production_total", "Wh"}: {
		key: "energy_production_total", name: "Energy production total", deviceClass: "energy",
		stateClass: "total_increasing", nativeUnit: "Wh",
	},
}

var sensorDescKeyMap = map[string]sensorDesc{
	"battery_list_state": {
		key: "battery_list_state", deviceClass: "enum", entityCategory: "diagnostic", enabledDefault: new(false),
	},
	"co":                 {key: "co", stateClass: "measurement"},
	"energy_measurement": {key: "energy_measurement", stateClass: "measurement"},
	"humidity":           {key: "humidity", stateClass: "measurement"},
	"illuminance":        {key: "illuminance", stateClass: "measurement"},
	"power_factor":       {key: "power_factor", stateClass: "measurement"},
	"signal_strength": {
		key: "signal_strength", entityCategory: "diagnostic", enabledDefault: new(false), stateClass: "measurement",
	},
	"measurement":      {key: "measurement", stateClass: "measurement"},
	"total_increasing": {key: "total_increasing", stateClass: "total_increasing"},
	"uv_index":         {key: "uv_index", stateClass: "measurement", nativeUnit: "UV index"},
}

func resolveSensorDesc(data NumericSensorData) sensorDesc {
	if d, ok := sensorDescKeyUnitMap[sensorDescUnitKey{data.EntityDescriptionKey, data.UnitOfMeasurement}]; ok {
		return d
	}
	if d, ok := sensorDescKeyMap[data.EntityDescriptionKey]; ok {
		return d
	}
	return sensorDesc{
		key:        "base_sensor",
		nativeUnit: data.UnitOfMeasurement,
	}
}

func buildSensorEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	var data NumericSensorData
	if d, ok := info.PlatformData.(NumericSensorData); ok {
		data = d
	}
	desc := resolveSensorDesc(data)

	if info.IsNew {
		switch info.EntityClass {
		case "NewZWaveNumericSensor":
			return []entity.Entity{newNewNumericSensor(rt, info, false)}
		case "NewZWaveMeterSensor":
			return []entity.Entity{newNewNumericSensor(rt, info, true)}
		default:
			return nil
		}
	}

	switch info.PlatformHint {
	case "numeric_sensor":
		return []entity.Entity{newNumericSensor(rt, info, desc, data.UnitOfMeasurement, false)}
	case "meter":
		return []entity.Entity{newNumericSensor(rt, info, desc, "", true)}
	case "notification":
		if isValidNotificationBinarySensor(info) {
			return nil
		}
		return []entity.Entity{newListSensor(rt, info, desc, false)}
	case "list":
		return []entity.Entity{newListSensor(rt, info, desc, false)}
	case "config_parameter":
		return []entity.Entity{newListSensor(rt, info, desc, true)}
	default:
		return []entity.Entity{newBasicSensor(rt, info, desc, "")}
	}
}

func applySensorDesc(e *sensor.Entity, base *zwaveBase, desc sensorDesc, overrideUnit string) {
	if desc.name != "" {
		base.descName = desc.name
	}
	if desc.deviceClass != "" {
		e.Attr.DeviceClass = entity.Str(desc.deviceClass)
	}
	if desc.entityCategory != "" {
		e.Attr.EntityCategory = entity.Str(desc.entityCategory)
	}
	if desc.enabledDefault != nil {
		e.Attr.RegistryEnabledDefault = entity.Set(*desc.enabledDefault)
	}
	if desc.stateClass != "" {
		sc := desc.stateClass
		e.AttrStateClass = entity.Set(&sc)
	}
	unit := overrideUnit
	if unit == "" {
		unit = desc.nativeUnit
	}
	if unit != "" {
		e.AttrNativeUnitOfMeasurement = entity.Set(&unit)
	}
}

func meterExtraAttrs(val *client.Value) *pyval.Dict {
	raw, ok := val.Metadata.CCSpecific["meterType"]
	if !ok {
		return nil
	}
	mt, ok := toInt(raw)
	if !ok {
		return nil
	}
	name := meterTypeNames[mt]
	if name == "" {
		name = "UNKNOWN"
	}
	d := pyval.NewDict()
	_ = d.Set(AttrMeterType, int64(mt))
	_ = d.Set(AttrMeterTypeName, name)
	return d
}

// resetMeter executes Meter CC reset on a node endpoint.
func resetMeter(ctx context.Context, rt *EntryRuntime, nodeID, endpoint int, meterType *int, targetValue *int) error {
	opts := map[string]any{}
	if meterType != nil {
		opts["type"] = *meterType
	}
	if targetValue != nil {
		opts["targetValue"] = *targetValue
	}
	var args []any
	if len(opts) > 0 {
		args = []any{opts}
	}
	if _, err := rt.client.InvokeCCAPI(ctx, nodeID, endpoint, client.CCMeter, "reset", args); err != nil {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Failed to reset meters on node %d endpoint %d: %v", nodeID, endpoint, err)}
	}
	return nil
}

type zwaveSensor struct {
	sensor.Entity
	zwaveBase

	numeric     bool
	isMeter     bool
	isList      bool
	isNewSchema bool
	scaleKey    string
	knownOpts   []string
}

func newBasicSensor(rt *EntryRuntime, info *DiscoveryInfo, desc sensorDesc, overrideUnit string) *zwaveSensor {
	e := &zwaveSensor{}
	e.initBase(&e.Base, rt, info)
	applySensorDesc(&e.Entity, &e.zwaveBase, desc, overrideUnit)
	e.Attr.ForceUpdate = entity.Set(true)
	if desc.name == "" {
		e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
	} else {
		e.Attr.Name = entity.Str(e.generateName(nameOpts{}))
	}
	e.onValueUpdate = e.syncState
	e.syncState()
	return e
}

func newNumericSensor(rt *EntryRuntime, info *DiscoveryInfo, desc sensorDesc, overrideUnit string, isMeter bool) *zwaveSensor {
	e := newBasicSensor(rt, info, desc, overrideUnit)
	e.numeric = true
	e.isMeter = isMeter
	if info.PrimaryValue.CommandClass == client.CCBasic {
		e.Attr.Name = entity.Str(e.generateName(nameOpts{
			includeValueName:   true,
			alternateValueName: "Basic",
		}))
	}
	e.onValueUpdate = func() {
		if raw, err := (NumericSensorDataTemplate{}).ResolveData(e.info.Node, e.info.PrimaryValue); err == nil {
			if d, ok := raw.(NumericSensorData); ok {
				resolved := resolveSensorDesc(d)
				applySensorDesc(&e.Entity, &e.zwaveBase, resolved, d.UnitOfMeasurement)
			}
		}
		e.syncState()
	}
	e.syncState()
	return e
}

func newNewNumericSensor(rt *EntryRuntime, info *DiscoveryInfo, isMeter bool) *zwaveSensor {
	e := &zwaveSensor{
		numeric:     true,
		isMeter:     isMeter,
		isNewSchema: true,
	}
	e.initBase(&e.Base, rt, info)
	e.Attr.ForceUpdate = entity.Set(true)

	if desc := info.EntityDescription; desc != nil {
		if desc.StateClass != "" {
			sc := desc.StateClass
			e.AttrStateClass = entity.Set(&sc)
		}
		if desc.NativeUnit != "" {
			u := desc.NativeUnit
			e.AttrNativeUnitOfMeasurement = entity.Set(&u)
		}
		if desc.Name == "" {
			e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true}))
		}
	}

	e.scaleKey = scaleSignature(info.PrimaryValue)
	e.onValueUpdate = func() {
		if sig := scaleSignature(e.info.PrimaryValue); sig != e.scaleKey {
			if e.rt.z.o.ConfigEntries != nil {
				_ = e.rt.z.o.ConfigEntries.ScheduleReload(e.rt.entry.EntryID)
			}
			return
		}
		e.syncState()
	}
	e.syncState()
	return e
}

func newListSensor(rt *EntryRuntime, info *DiscoveryInfo, desc sensorDesc, isConfigParam bool) *zwaveSensor {
	e := newBasicSensor(rt, info, desc, "")
	e.isList = true

	pv := info.PrimaryValue
	switch {
	case isConfigParam:
		e.Attr.EntityCategory = entity.Str("diagnostic")
		var extra []string
		if pv.PropertyKeyName != "" {
			extra = []string{pv.PropertyKeyName}
		}
		e.Attr.Name = entity.Str(e.generateName(nameOpts{
			alternateValueName: pv.PropertyName,
			additionalInfo:     extra,
		}))
	case info.PlatformHint == "notification":
		alt := pv.PropertyKeyName
		if alt == "" {
			alt = pv.Metadata.Label
		}
		if alt == "" {
			alt = pv.PropertyName
		}
		e.Attr.Name = entity.Str(e.generateName(nameOpts{alternateValueName: alt}))
	default:
		e.Attr.Name = entity.Str(e.generateName(nameOpts{
			alternateValueName: pv.PropertyName,
			additionalInfo:     []string{pv.PropertyKeyName},
		}))
	}

	if len(pv.Metadata.States) > 0 {
		e.Attr.DeviceClass = entity.Str("enum")
		opts := sortedStateValues(pv.Metadata.States, nil)
		e.knownOpts = opts
		e.AttrOptions = entity.Set(opts)
	}
	e.shouldRediscover = func() bool {
		cur := sortedStateValues(e.info.PrimaryValue.Metadata.States, nil)
		return !slices.Equal(cur, e.knownOpts)
	}
	e.syncState()
	return e
}

func scaleSignature(val *client.Value) string {
	switch val.CommandClass {
	case client.CCMeter:
		return fmt.Sprintf("m:%v:%v", val.Metadata.CCSpecific["meterType"], val.Metadata.CCSpecific["scale"])
	case client.CCSensorMultilevel:
		return fmt.Sprintf("s:%v:%v", val.Metadata.CCSpecific["sensorType"], val.Metadata.CCSpecific["scale"])
	case client.CCEnergyProduction:
		return fmt.Sprintf("e:%v:%v", val.Metadata.CCSpecific["parameter"], val.Metadata.CCSpecific["scale"])
	default:
		return ""
	}
}

func (e *zwaveSensor) syncState() {
	pv := e.info.PrimaryValue

	if !e.isNewSchema {
		if u, ok := e.AttrNativeUnitOfMeasurement.Get(); !ok || u == nil || *u == "" {
			if pv.Metadata.Unit != "" {
				unit := pv.Metadata.Unit
				e.AttrNativeUnitOfMeasurement = entity.Set(&unit)
			}
		}
	}

	if e.numeric {
		if pv.Value == nil {
			e.AttrNativeValue = nil
		} else if f, ok := toFloat64(pv.Value); ok {
			e.AttrNativeValue = f
		} else {
			e.AttrNativeValue = nil
		}
	} else {
		if pv.Value == nil {
			e.AttrNativeValue = nil
		} else {
			key := formatValueKeyString(pv.Value)
			if label, ok := pv.Metadata.States[key]; ok {
				e.AttrNativeValue = label
			} else {
				e.AttrNativeValue = pv.Value
			}
		}
	}

	if e.isMeter {
		if attrs := meterExtraAttrs(pv); attrs != nil {
			e.Attr.ExtraStateAttributes = entity.Set(attrs)
		}
	} else if e.isList {
		if pv.Value == nil {
			e.Attr.ExtraStateAttributes = entity.Set[*pyval.Dict](nil)
		} else {
			attrs := pyval.NewDict()
			_ = attrs.Set(AttrValue, pv.Value)
			e.Attr.ExtraStateAttributes = entity.Set(attrs)
		}
	}
}

func (e *zwaveSensor) Available() bool { return e.available() }

func (e *zwaveSensor) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

// ResetMeter resets the meter on this sensor's node/endpoint (for zwave_js.reset_meter).
func (e *zwaveSensor) ResetMeter(ctx context.Context, meterType, targetValue *int) error {
	return resetMeter(ctx, e.rt, e.info.Node.NodeID, e.primaryValue().Endpoint, meterType, targetValue)
}

// Node status sensor.
type nodeStatusSensor struct {
	sensor.Entity
	zwaveNodeBase
}

func newNodeStatusSensor(rt *EntryRuntime, node *client.Node) *nodeStatusSensor {
	e := &nodeStatusSensor{}
	e.initNodeBase(&e.Base, rt, node)
	e.Attr.EntityCategory = entity.Str("diagnostic")
	e.Attr.TranslationKey = entity.Str("node_status")
	uid := e.baseUniqueID + ".node_status"
	e.Attr.UniqueID = &uid
	status, _ := node.GetStatus()
	e.AttrNativeValue = status.String()
	return e
}

func (e *nodeStatusSensor) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	for _, evt := range []string{"wake up", "sleep", "dead", "alive"} {
		e.OnRemove(e.node.On(evt, func(_ client.Event) {
			status, _ := e.node.GetStatus()
			e.Mutate(func() {
				e.AttrNativeValue = status.String()
			})
			entity.WriteState(e)
		}))
	}
	status, _ := e.node.GetStatus()
	e.Mutate(func() {
		e.AttrNativeValue = status.String()
	})
	return nil
}

// Controller status sensor.
type controllerStatusSensor struct {
	sensor.Entity
	zwaveNodeBase
}

func newControllerStatusSensor(rt *EntryRuntime, node *client.Node) *controllerStatusSensor {
	e := &controllerStatusSensor{}
	e.initNodeBase(&e.Base, rt, node)
	e.Attr.EntityCategory = entity.Str("diagnostic")
	e.Attr.TranslationKey = entity.Str("controller_status")
	uid := e.baseUniqueID + ".controller_status"
	e.Attr.UniqueID = &uid
	e.AttrNativeValue = rt.driver.Controller.StateSnapshot().Status.String()
	return e
}

func (e *controllerStatusSensor) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	e.OnRemove(e.rt.driver.Controller.On("status changed", func(_ client.Event) {
		st := e.rt.driver.Controller.StateSnapshot().Status.String()
		e.Mutate(func() {
			e.AttrNativeValue = st
		})
		entity.WriteState(e)
	}))
	st := e.rt.driver.Controller.StateSnapshot().Status.String()
	e.Mutate(func() {
		e.AttrNativeValue = st
	})
	return nil
}

// Statistics sensors (controller & node).
type statsSensorDesc struct {
	key            string
	jsonPath       string
	translationKey string
	placeholders   map[string]string
	deviceClass    string
	stateClass     string
	nativeUnit     string
	isRSSI         bool
	isTimestamp    bool
}

var controllerStatsDescs = []statsSensorDesc{
	{key: "messages_tx", jsonPath: "messagesTX", translationKey: "successful_messages", placeholders: map[string]string{"direction": "TX"}, stateClass: "total"},
	{key: "messages_rx", jsonPath: "messagesRX", translationKey: "successful_messages", placeholders: map[string]string{"direction": "RX"}, stateClass: "total"},
	{key: "messages_dropped_tx", jsonPath: "messagesDroppedTX", translationKey: "messages_dropped", placeholders: map[string]string{"direction": "TX"}, stateClass: "total"},
	{key: "messages_dropped_rx", jsonPath: "messagesDroppedRX", translationKey: "messages_dropped", placeholders: map[string]string{"direction": "RX"}, stateClass: "total"},
	{key: "nak", jsonPath: "NAK", translationKey: "nak", stateClass: "total"},
	{key: "can", jsonPath: "CAN", translationKey: "can", stateClass: "total"},
	{key: "timeout_ack", jsonPath: "timeoutAck", translationKey: "timeout_ack", stateClass: "total"},
	{key: "timeout_response", jsonPath: "timeoutResponse", translationKey: "timeout_response", stateClass: "total"},
	{key: "timeout_callback", jsonPath: "timeoutCallback", translationKey: "timeout_callback", stateClass: "total"},
	{key: "background_rssi.channel_0.average", jsonPath: "backgroundRSSI.channel0.average", translationKey: "avg_signal_noise", placeholders: map[string]string{"channel": "0"}, nativeUnit: "dBm", deviceClass: "signal_strength", isRSSI: true},
	{key: "background_rssi.channel_0.current", jsonPath: "backgroundRSSI.channel0.current", translationKey: "signal_noise", placeholders: map[string]string{"channel": "0"}, nativeUnit: "dBm", deviceClass: "signal_strength", stateClass: "measurement", isRSSI: true},
	{key: "background_rssi.channel_1.average", jsonPath: "backgroundRSSI.channel1.average", translationKey: "avg_signal_noise", placeholders: map[string]string{"channel": "1"}, nativeUnit: "dBm", deviceClass: "signal_strength", isRSSI: true},
	{key: "background_rssi.channel_1.current", jsonPath: "backgroundRSSI.channel1.current", translationKey: "signal_noise", placeholders: map[string]string{"channel": "1"}, nativeUnit: "dBm", deviceClass: "signal_strength", stateClass: "measurement", isRSSI: true},
	{key: "background_rssi.channel_2.average", jsonPath: "backgroundRSSI.channel2.average", translationKey: "avg_signal_noise", placeholders: map[string]string{"channel": "2"}, nativeUnit: "dBm", deviceClass: "signal_strength", isRSSI: true},
	{key: "background_rssi.channel_2.current", jsonPath: "backgroundRSSI.channel2.current", translationKey: "signal_noise", placeholders: map[string]string{"channel": "2"}, nativeUnit: "dBm", deviceClass: "signal_strength", stateClass: "measurement", isRSSI: true},
	{key: "background_rssi.channel_3.average", jsonPath: "backgroundRSSI.channel3.average", translationKey: "avg_signal_noise", placeholders: map[string]string{"channel": "3"}, nativeUnit: "dBm", deviceClass: "signal_strength", isRSSI: true},
	{key: "background_rssi.channel_3.current", jsonPath: "backgroundRSSI.channel3.current", translationKey: "signal_noise", placeholders: map[string]string{"channel": "3"}, nativeUnit: "dBm", deviceClass: "signal_strength", stateClass: "measurement", isRSSI: true},
}

var nodeStatsDescs = []statsSensorDesc{
	{key: "commands_rx", jsonPath: "commandsRX", translationKey: "successful_commands", placeholders: map[string]string{"direction": "RX"}, stateClass: "total"},
	{key: "commands_tx", jsonPath: "commandsTX", translationKey: "successful_commands", placeholders: map[string]string{"direction": "TX"}, stateClass: "total"},
	{key: "commands_dropped_rx", jsonPath: "commandsDroppedRX", translationKey: "commands_dropped", placeholders: map[string]string{"direction": "RX"}, stateClass: "total"},
	{key: "commands_dropped_tx", jsonPath: "commandsDroppedTX", translationKey: "commands_dropped", placeholders: map[string]string{"direction": "TX"}, stateClass: "total"},
	{key: "timeout_response", jsonPath: "timeoutResponse", translationKey: "timeout_response", stateClass: "total"},
	{key: "rtt", jsonPath: "rtt", translationKey: "rtt", nativeUnit: "ms", deviceClass: "duration", stateClass: "measurement"},
	{key: "rssi", jsonPath: "rssi", nativeUnit: "dBm", deviceClass: "signal_strength", stateClass: "measurement", isRSSI: true},
	{key: "last_seen", jsonPath: "lastSeen", translationKey: "last_seen", deviceClass: "timestamp", isTimestamp: true},
}

type statisticsSensor struct {
	sensor.Entity
	zwaveNodeBase

	desc         statsSensorDesc
	isController bool

	mu        sync.Mutex
	available bool
}

func newStatisticsSensors(rt *EntryRuntime, node *client.Node, isController bool) []entity.Entity {
	descs := nodeStatsDescs
	if isController {
		descs = controllerStatsDescs
	}
	out := make([]entity.Entity, len(descs))
	for i, d := range descs {
		out[i] = newStatisticsSensor(rt, node, isController, d)
	}
	return out
}

func newStatisticsSensor(rt *EntryRuntime, node *client.Node, isController bool, desc statsSensorDesc) *statisticsSensor {
	e := &statisticsSensor{
		desc:         desc,
		isController: isController,
		available:    true,
	}
	e.initNodeBase(&e.Base, rt, node)
	e.Attr.EntityCategory = entity.Str("diagnostic")
	e.Attr.RegistryEnabledDefault = entity.Set(false)
	if desc.translationKey != "" {
		e.Attr.TranslationKey = entity.Str(desc.translationKey)
	}
	if len(desc.placeholders) > 0 {
		e.Attr.TranslationPlaceholders = entity.Set(desc.placeholders)
	}
	if desc.deviceClass != "" {
		e.Attr.DeviceClass = entity.Str(desc.deviceClass)
	}
	if desc.stateClass != "" {
		sc := desc.stateClass
		e.AttrStateClass = entity.Set(&sc)
	}
	if desc.nativeUnit != "" {
		u := desc.nativeUnit
		e.AttrNativeUnitOfMeasurement = entity.Set(&u)
	}
	uid := e.baseUniqueID + ".statistics_" + desc.key
	e.Attr.UniqueID = &uid

	if isController {
		e.applyStats(rt.driver.Controller.StatisticsSnapshot())
	} else {
		e.applyStats(node.StatisticsSnapshot())
	}
	return e
}

func lookupNestedStat(stats map[string]any, path string) any {
	if stats == nil {
		return nil
	}
	var cur any = stats
	rem := path
	for {
		p, rest, hasDot := strings.Cut(rem, ".")
		m, ok := cur.(map[string]any)
		if !ok || m == nil {
			return nil
		}
		cur = m[p]
		if !hasDot {
			return cur
		}
		rem = rest
	}
}

func (e *statisticsSensor) applyStats(stats map[string]any) {
	raw := lookupNestedStat(stats, e.desc.jsonPath)
	avail := true
	var val any
	updateVal := true

	if e.desc.isRSSI {
		if n, ok := toInt(raw); ok {
			switch n {
			case rssiErrorNotAvailable:
				avail = false
				updateVal = false
			case rssiErrorMaxPowerSaturated, rssiErrorBelowSensitivity:
				val = nil
			default:
				val = raw
			}
		} else {
			val = raw
		}
	} else if raw != nil {
		if e.desc.isTimestamp {
			if s, ok := raw.(string); ok && s != "" {
				if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
					val = pyval.FromInstant(t, pyval.FixedTZ(0))
				}
			}
		} else {
			val = raw
		}
	}

	e.mu.Lock()
	e.available = avail
	e.mu.Unlock()
	if updateVal {
		e.Mutate(func() {
			e.AttrNativeValue = val
		})
	}
}

func (e *statisticsSensor) Available() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.available
}

func (e *statisticsSensor) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	if e.isController {
		e.OnRemove(e.rt.driver.Controller.On("statistics updated", func(ev client.Event) {
			if stats, ok := ev.Args["statistics"].(map[string]any); ok {
				e.applyStats(stats)
			} else {
				e.applyStats(e.rt.driver.Controller.StatisticsSnapshot())
			}
			entity.WriteState(e)
		}))
	} else {
		e.OnRemove(e.node.On("statistics updated", func(ev client.Event) {
			if stats, ok := ev.Args["statistics"].(map[string]any); ok {
				e.applyStats(stats)
			} else {
				e.applyStats(e.node.StatisticsSnapshot())
			}
			entity.WriteState(e)
		}))
	}
	return nil
}
