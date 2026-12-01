package zwavejs

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/components/deviceautomation"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	// Device trigger types
	devTrigEntryControl       = "event.notification.entry_control"
	devTrigNotification       = "event.notification.notification"
	devTrigBasicValueNotif    = "event.value_notification.basic"
	devTrigCentralSceneNotif  = "event.value_notification.central_scene"
	devTrigSceneActivation    = "event.value_notification.scene_activation"
	devTrigConfigParamUpdated = "zwave_js.value_updated.config_parameter"
	devTrigValueUpdated       = "zwave_js.value_updated.value"
	devTrigNodeStatus         = "state.node_status"

	// Device condition types
	devCondNodeStatus  = "node_status"
	devCondConfigParam = "config_parameter"
	devCondValue       = "value"
)

var validNodeStatuses = map[string]bool{
	"asleep": true,
	"awake":  true,
	"dead":   true,
	"alive":  true,
}

// RegisterTriggers registers zwave_js.value_updated (and zwave_js.value) and zwave_js.event triggers.
func (z *ZWaveJS) RegisterTriggers(te *trigger.Env) {
	if te == nil {
		return
	}
	te.Register(Domain, &trigger.Platform{
		Validate: z.validateZWaveTrigger,
		Attach:   z.attachZWaveTrigger,
	})
}

// RegisterConditions registers zwave_js.value, zwave_js.node_status, and zwave_js.config_parameter conditions.
func (z *ZWaveJS) RegisterConditions(ce *condition.Env) {
	if ce == nil {
		return
	}
	ce.Register(Domain, &condition.CustomPlatform{
		Validate: z.validateZWaveCondition,
		From:     z.zwaveConditionFromConfig,
	})
}

// RegisterDeviceAutomations registers zwave_js device triggers, conditions, and actions.
func (z *ZWaveJS) RegisterDeviceAutomations(da *deviceautomation.Env) {
	if da == nil {
		return
	}
	da.RegisterIntegration(
		Domain,
		&deviceautomation.TriggerPlatformHooks{
			Validate:     z.validateDeviceTrigger,
			Attach:       z.attachDeviceTrigger,
			List:         z.listDeviceTriggers,
			Capabilities: z.deviceTriggerCapabilities,
		},
		&deviceautomation.ConditionPlatformHooks{
			Validate:     z.validateDeviceCondition,
			FromConfig:   z.deviceConditionFromConfig,
			List:         z.listDeviceConditions,
			Capabilities: z.deviceConditionCapabilities,
		},
		&deviceautomation.ActionPlatformHooks{
			Validate:     z.validateDeviceAction,
			Call:         z.callDeviceAction,
			List:         z.listDeviceActions,
			Capabilities: z.deviceActionCapabilities,
		},
	)
}

// --- Standalone triggers (zwave_js.value_updated / zwave_js.value / zwave_js.event) ---

func triggerOptionsDict(cfg *pyval.Dict) *pyval.Dict {
	if opts, ok := cfg.GetStr("options"); ok {
		if d, isDict := opts.(*pyval.Dict); isDict {
			return d
		}
	}
	return cfg
}

func (z *ZWaveJS) validateZWaveTrigger(_ *trigger.Env, cfg *pyval.Dict) (*pyval.Dict, error) {
	platRaw, _ := cfg.GetStr("platform")
	plat := pyval.Str(platRaw)
	opts := triggerOptionsDict(cfg)

	switch plat {
	case "zwave_js.value_updated", "zwave_js.value":
		if _, ok := dictInt(opts, "command_class"); !ok {
			return nil, schema.Errorf("zwave_js.value_updated requires integer command_class")
		}
		if _, has := opts.GetStr("property"); !has {
			return nil, schema.Errorf("zwave_js.value_updated requires property")
		}
		devs := extractStringSlice(opts, "device_id")
		ents := extractStringSlice(opts, "entity_id")
		if len(devs) == 0 && len(ents) == 0 {
			return nil, schema.Errorf("zwave_js.value_updated requires device_id or entity_id")
		}
		return cfg.Copy(), nil
	case "zwave_js.event":
		evSrcRaw, hasSrc := opts.GetStr("event_source")
		if !hasSrc {
			return nil, schema.Errorf("zwave_js.event requires event_source")
		}
		if _, has := opts.GetStr("event"); !has {
			return nil, schema.Errorf("zwave_js.event requires event")
		}
		evSrc := pyval.Str(evSrcRaw)
		devs := extractStringSlice(opts, "device_id")
		ents := extractStringSlice(opts, "entity_id")
		entryID := strFromDict(opts, "config_entry_id")
		switch evSrc {
		case "node":
			if len(devs) == 0 && len(ents) == 0 {
				return nil, schema.Errorf("Node event triggers must contain device_id or entity_id.")
			}
		case "controller", "driver":
			if entryID == "" {
				return nil, schema.Errorf("Non node event triggers must contain config_entry_id.")
			}
			if len(devs) > 0 || len(ents) > 0 {
				return nil, schema.Errorf("Non node event triggers must not contain device_id or entity_id.")
			}
		default:
			return nil, schema.Errorf(fmt.Sprintf("Invalid event_source %q", evSrc))
		}
		return cfg.Copy(), nil
	default:
		return nil, schema.Errorf(fmt.Sprintf("Invalid trigger %q specified", plat))
	}
}

func (z *ZWaveJS) attachZWaveTrigger(_ *trigger.Env, cfg *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
	platRaw, _ := cfg.GetStr("platform")
	plat := pyval.Str(platRaw)
	opts := triggerOptionsDict(cfg)

	switch plat {
	case "zwave_js.value_updated", "zwave_js.value":
		return z.attachValueUpdatedTrigger(opts, plat, action, info)
	case "zwave_js.event":
		return z.attachEventTrigger(opts, plat, action, info)
	default:
		return nil, fmt.Errorf("unsupported trigger platform %q", plat)
	}
}

func (z *ZWaveJS) attachValueUpdatedTrigger(opts *pyval.Dict, plat string, action trigger.Action, info *trigger.Info) (func(), error) {
	nodes, err := z.resolveTargetNodes(opts)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("no nodes found for given device_ids or entity_ids")
	}
	ccInt, _ := dictInt(opts, "command_class")
	propRaw, _ := opts.GetStr("property")
	propKey := toValueKey(propRaw)
	var pk *client.ValueKey
	if pkRaw, ok := opts.GetStr("property_key"); ok && pkRaw != nil {
		k := toValueKey(pkRaw)
		pk = &k
	}
	endpoint := 0
	if ep, ok := dictInt(opts, "endpoint"); ok {
		endpoint = ep
	}
	fromRaw, hasFrom := opts.GetStr("from")
	toRaw, hasTo := opts.GetStr("to")

	var unsubs []func()
	for _, rn := range nodes {
		node := rn.node
		rt := rn.rt
		vid := (client.ValueID{
			CommandClass: client.CommandClass(ccInt),
			Endpoint:     endpoint,
			Property:     propKey,
			PropertyKey:  pk,
		}).StringForNode(node.NodeID)
		devID := z.deviceIDForNode(rt, node)

		unsub := node.On("value updated", func(ev client.Event) {
			if ev.Value == nil || ev.Value.ID != vid {
				return
			}
			prevRaw := ev.Args["prevValue"]
			if prevRaw == nil {
				prevRaw = ev.Raw["prevValue"]
			}
			newRaw := ev.Args["newValue"]
			if newRaw == nil {
				newRaw = ev.Raw["newValue"]
			}
			if newRaw == nil {
				newRaw = ev.Value.Value
			}
			prevResolved := resolveStateValue(ev.Value, prevRaw)
			newResolved := resolveStateValue(ev.Value, newRaw)

			if hasFrom && !matchTriggerFilter(fromRaw, prevRaw, prevResolved) {
				return
			}
			if hasTo && !matchTriggerFilter(toRaw, newRaw, newResolved) {
				return
			}

			trigData := pyval.DictOf(
				"platform", plat,
				"device_id", devID,
				"node_id", int64(node.NodeID),
				"command_class", int64(ev.Value.CommandClass),
				"command_class_name", ev.Value.CommandClassName,
				"property", valueKeyPy(ev.Value.Property),
				"property_name", ev.Value.PropertyName,
				"endpoint", int64(ev.Value.Endpoint),
				"property_key", valueKeyPtrPy(ev.Value.PropertyKey),
				"property_key_name", nilIfEmpty(ev.Value.PropertyKeyName),
				"previous_value", goToPyval(prevResolved),
				"previous_value_raw", goToPyval(prevRaw),
				"current_value", goToPyval(newResolved),
				"current_value_raw", goToPyval(newRaw),
			)
			if info != nil && info.Data != nil {
				for i := range info.Data.Len() {
					k, v := info.Data.At(i)
					_ = trigData.Set(k, v)
				}
			}
			if info != nil && info.PlatformType != "" {
				_ = trigData.Set("platform", info.PlatformType)
			}
			action(pyval.DictOf("trigger", trigData), nil)
		})
		unsubs = append(unsubs, unsub)
	}

	return func() {
		for _, u := range unsubs {
			u()
		}
	}, nil
}

func matchEventDataFilter(raw map[string]any, filterDict *pyval.Dict, partialMatch bool) bool {
	if filterDict == nil {
		return true
	}
	for i := range filterDict.Len() {
		fk, fv := filterDict.At(i)
		k := pyval.Str(fk)
		actual, ok := raw[k]
		if !ok {
			return false
		}
		if partialMatch {
			if actualMap, ok1 := actual.(map[string]any); ok1 {
				if fvDict, ok2 := fv.(*pyval.Dict); ok2 {
					for j := range fvDict.Len() {
						k2, v2 := fvDict.At(j)
						a2, exists := actualMap[pyval.Str(k2)]
						if !exists || !looseValueEqual(a2, v2) {
							return false
						}
					}
					continue
				}
			}
		}
		if !looseValueEqual(actual, fv) {
			return false
		}
	}
	return true
}

func (z *ZWaveJS) attachEventTrigger(opts *pyval.Dict, plat string, action trigger.Action, info *trigger.Info) (func(), error) {
	evSourceRaw, _ := opts.GetStr("event_source")
	evSource := pyval.Str(evSourceRaw)
	evNameRaw, _ := opts.GetStr("event")
	evName := pyval.Str(evNameRaw)
	evDataFilter, _ := opts.GetStr("event_data")
	filterDict, _ := evDataFilter.(*pyval.Dict)
	partialMatch, _ := dictBool(opts, "partial_dict_match")

	fire := func(ev client.Event, devID string, nodeID *int64) {
		if !matchEventDataFilter(ev.Raw, filterDict, partialMatch) {
			return
		}
		trigData := pyval.DictOf(
			"platform", plat,
			"event_source", evSource,
			"event", evName,
			"event_data", goToPyval(ev.Raw),
		)
		if devID != "" {
			_ = trigData.Set("device_id", devID)
		}
		if nodeID != nil {
			_ = trigData.Set("node_id", *nodeID)
		}
		if info != nil && info.Data != nil {
			for i := range info.Data.Len() {
				k, v := info.Data.At(i)
				_ = trigData.Set(k, v)
			}
		}
		action(pyval.DictOf("trigger", trigData), nil)
	}

	var unsubs []func()
	switch evSource {
	case "node":
		nodes, err := z.resolveTargetNodes(opts)
		if err != nil {
			return nil, err
		}
		if len(nodes) == 0 {
			return nil, fmt.Errorf("no nodes found for zwave_js.event trigger")
		}
		for _, rn := range nodes {
			node := rn.node
			rt := rn.rt
			devID := z.deviceIDForNode(rt, node)
			nid := int64(node.NodeID)
			unsubs = append(unsubs, node.On(evName, func(ev client.Event) {
				fire(ev, devID, &nid)
			}))
		}
	case "controller", "driver":
		entryID := strFromDict(opts, "config_entry_id")
		z.mu.RLock()
		rt := z.entries[entryID]
		z.mu.RUnlock()
		if rt == nil || rt.Driver() == nil {
			return nil, fmt.Errorf("config entry %q not loaded for zwave_js.event trigger", entryID)
		}
		drv := rt.Driver()
		if evSource == "controller" {
			unsubs = append(unsubs, drv.Controller.On(evName, func(ev client.Event) {
				fire(ev, "", nil)
			}))
		} else {
			unsubs = append(unsubs, drv.On(evName, func(ev client.Event) {
				fire(ev, "", nil)
			}))
		}
	default:
		return nil, fmt.Errorf("unsupported event_source %q", evSource)
	}
	return func() {
		for _, u := range unsubs {
			u()
		}
	}, nil
}

// --- Standalone conditions (zwave_js.value / zwave_js.node_status / zwave_js.config_parameter) ---

func conditionOptionsDict(cfg *pyval.Dict) *pyval.Dict {
	if opts, ok := cfg.GetStr("options"); ok {
		if d, isDict := opts.(*pyval.Dict); isDict {
			return d
		}
	}
	return cfg
}

func (z *ZWaveJS) validateZWaveCondition(_ *condition.Env, cfg *pyval.Dict) (*pyval.Dict, error) {
	condRaw, _ := cfg.GetStr("condition")
	condName := pyval.Str(condRaw)
	opts := conditionOptionsDict(cfg)

	devs := extractStringSlice(opts, "device_id")
	if len(devs) == 0 {
		return nil, schema.Errorf(fmt.Sprintf("%s requires device_id", condName))
	}
	switch condName {
	case "zwave_js.node_status":
		stRaw, _ := opts.GetStr("status")
		if !validNodeStatuses[pyval.Str(stRaw)] {
			return nil, schema.Errorf(fmt.Sprintf("invalid node status %q", pyval.Str(stRaw)))
		}
	case "zwave_js.value":
		if _, ok := dictInt(opts, "command_class"); !ok {
			return nil, schema.Errorf("zwave_js.value requires integer command_class")
		}
		if _, has := opts.GetStr("property"); !has {
			return nil, schema.Errorf("zwave_js.value requires property")
		}
		if _, has := opts.GetStr("value"); !has {
			return nil, schema.Errorf("zwave_js.value requires value")
		}
	case "zwave_js.config_parameter":
		if _, ok := dictInt(opts, "config_parameter"); !ok {
			return nil, schema.Errorf("zwave_js.config_parameter requires integer config_parameter")
		}
		if _, has := opts.GetStr("value"); !has {
			return nil, schema.Errorf("zwave_js.config_parameter requires value")
		}
	default:
		return nil, schema.Errorf(fmt.Sprintf("Invalid condition %q specified", condName))
	}
	return cfg.Copy(), nil
}

func (z *ZWaveJS) zwaveConditionFromConfig(_ *condition.Env, cfg *pyval.Dict) (condition.Checker, error) {
	condRaw, _ := cfg.GetStr("condition")
	condName := pyval.Str(condRaw)
	opts := conditionOptionsDict(cfg)
	devIDs := extractStringSlice(opts, "device_id")
	behavior := "any"
	if bRaw, ok := opts.GetStr("behavior"); ok && bRaw != nil {
		behavior = pyval.Str(bRaw)
	}

	return condition.CheckerFunc(func(_ context.Context, _ map[string]any) (condition.Result, error) {
		var nodes []*client.Node
		for _, id := range devIDs {
			_, node, err := z.runtimeAndNodeForDevice(id)
			if err == nil && node != nil {
				nodes = append(nodes, node)
			}
		}
		if len(nodes) == 0 {
			return condition.False, nil
		}
		matched := 0
		for _, node := range nodes {
			var ok bool
			switch condName {
			case "zwave_js.node_status":
				stRaw, _ := opts.GetStr("status")
				ok = nodeStatusMatches(node, pyval.Str(stRaw))
			case "zwave_js.value":
				ok = nodeValueMatchesConfig(node, opts)
			case "zwave_js.config_parameter":
				ok = nodeConfigParamMatchesConfig(node, opts)
			}
			if ok {
				matched++
			}
		}
		if behavior == "all" {
			if matched == len(nodes) {
				return condition.True, nil
			}
			return condition.False, nil
		}
		if matched > 0 {
			return condition.True, nil
		}
		return condition.False, nil
	}), nil
}

// --- Device Triggers ---

func (z *ZWaveJS) validateDeviceTrigger(_ *cv.V, cfg *pyval.Dict) (*pyval.Dict, error) {
	typRaw, _ := cfg.GetStr("type")
	typ := pyval.Str(typRaw)
	switch typ {
	case devTrigCentralSceneNotif, devTrigBasicValueNotif, devTrigSceneActivation:
		if _, ok := dictInt(cfg, "command_class"); !ok {
			return nil, schema.Errorf(fmt.Sprintf("device trigger %s requires command_class", typ))
		}
		if _, has := cfg.GetStr("property"); !has {
			return nil, schema.Errorf(fmt.Sprintf("device trigger %s requires property", typ))
		}
	case devTrigNotification, devTrigEntryControl:
		if _, ok := dictInt(cfg, "command_class"); !ok {
			return nil, schema.Errorf(fmt.Sprintf("device trigger %s requires command_class", typ))
		}
	case devTrigNodeStatus:
		if _, has := cfg.GetStr("entity_id"); !has {
			return nil, schema.Errorf(fmt.Sprintf("device trigger %s requires entity_id", typ))
		}
	case devTrigValueUpdated:
		if _, ok := dictInt(cfg, "command_class"); !ok {
			return nil, schema.Errorf(fmt.Sprintf("device trigger %s requires command_class", typ))
		}
		if _, has := cfg.GetStr("property"); !has {
			return nil, schema.Errorf(fmt.Sprintf("device trigger %s requires property", typ))
		}
	case devTrigConfigParamUpdated:
		if _, has := cfg.GetStr("value_id"); !has {
			return nil, schema.Errorf(fmt.Sprintf("device trigger %s requires value_id", typ))
		}
	default:
		return nil, schema.Errorf(fmt.Sprintf("unknown zwave_js device trigger type %q", typ))
	}
	return cfg.Copy(), nil
}

func (z *ZWaveJS) attachDeviceTrigger(_ *deviceautomation.Env, te *trigger.Env, cfg *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
	typRaw, _ := cfg.GetStr("type")
	typ := pyval.Str(typRaw)
	devIDRaw, _ := cfg.GetStr("device_id")
	devID := pyval.Str(devIDRaw)

	switch typ {
	case devTrigCentralSceneNotif, devTrigBasicValueNotif, devTrigSceneActivation:
		return z.attachBusEventDeviceTrigger(EventValueNotification, cfg, devID, action, info)
	case devTrigNotification, devTrigEntryControl:
		return z.attachBusEventDeviceTrigger(EventNotification, cfg, devID, action, info)
	case devTrigNodeStatus:
		entIDRaw, _ := cfg.GetStr("entity_id")
		stCfg := pyval.DictOf(
			"platform", "state",
			"entity_id", pyval.Str(entIDRaw),
		)
		if v, ok := cfg.GetStr("from"); ok && v != nil {
			_ = stCfg.Set("from", v)
		}
		if v, ok := cfg.GetStr("to"); ok && v != nil {
			_ = stCfg.Set("to", v)
		}
		if v, ok := cfg.GetStr("for"); ok && v != nil {
			_ = stCfg.Set("for", v)
		}
		di := info
		if di == nil {
			di = &trigger.Info{PlatformType: "device"}
		} else {
			cp := *di
			cp.PlatformType = "device"
			di = &cp
		}
		return te.AttachConfig(stCfg, action, di)
	case devTrigValueUpdated:
		di := &trigger.Info{PlatformType: "device"}
		if info != nil {
			cp := *info
			cp.PlatformType = "device"
			di = &cp
		}
		return z.attachValueUpdatedTrigger(cfg, "zwave_js.value_updated", action, di)
	case devTrigConfigParamUpdated:
		vidRaw, _ := cfg.GetStr("value_id")
		vid := pyval.Str(vidRaw)
		_, node, err := z.runtimeAndNodeForDevice(devID)
		if err != nil {
			return nil, err
		}
		val, ok := node.GetValue(vid)
		if !ok {
			return nil, fmt.Errorf("config parameter value %s not found on device %s", vid, devID)
		}
		opts := pyval.DictOf(
			"device_id", devID,
			"command_class", int64(val.CommandClass),
			"property", valueKeyPy(val.Property),
			"endpoint", int64(val.Endpoint),
		)
		if val.PropertyKey != nil {
			_ = opts.Set("property_key", valueKeyPy(*val.PropertyKey))
		}
		if v, has := cfg.GetStr("from"); has && v != nil {
			_ = opts.Set("from", v)
		}
		if v, has := cfg.GetStr("to"); has && v != nil {
			_ = opts.Set("to", v)
		}
		di := &trigger.Info{PlatformType: "device"}
		if info != nil {
			cp := *info
			cp.PlatformType = "device"
			di = &cp
		}
		return z.attachValueUpdatedTrigger(opts, "zwave_js.value_updated", action, di)
	default:
		return nil, fmt.Errorf("unsupported zwave_js device trigger type %q", typ)
	}
}

func (z *ZWaveJS) attachBusEventDeviceTrigger(eventType string, cfg *pyval.Dict, devID string, action trigger.Action, info *trigger.Info) (func(), error) {
	if z.o.Hass == nil {
		return nil, fmt.Errorf("hass unavailable")
	}
	unsub, err := z.o.Hass.Bus.Listen(eventType, func(ev *core.Event) {
		if ev == nil || ev.Data == nil {
			return
		}
		evDev, _ := ev.Data.GetStr("device_id")
		if pyval.Str(evDev) != devID {
			return
		}
		for _, k := range []string{"command_class", "property", "property_key", "endpoint", "value_raw", "type", "label", "event", "event_label", "event_type", "data_type"} {
			cfgKey := k
			switch k {
			case "value_raw":
				cfgKey = "value"
			case "type":
				cfgKey = "type."
			}
			if want, ok := cfg.GetStr(cfgKey); ok && want != nil {
				got, has := ev.Data.GetStr(k)
				if !has || !looseValueEqual(got, want) {
					return
				}
			}
		}
		trigData := pyval.DictOf(
			"platform", "device",
			"event", pyval.DictOf("event_type", ev.Type, "data", ev.Data),
		)
		if info != nil && info.Data != nil {
			for i := range info.Data.Len() {
				k, v := info.Data.At(i)
				_ = trigData.Set(k, v)
			}
		}
		action(pyval.DictOf("trigger", trigData), ev.Context)
	}, nil)
	return unsub, err
}

func (z *ZWaveJS) listDeviceTriggers(_ *deviceautomation.Env, deviceID string) []*pyval.Dict {
	rt, node, err := z.runtimeAndNodeForDevice(deviceID)
	if err != nil || node == nil {
		return nil
	}
	var out []*pyval.Dict
	// Generic value_updated trigger
	out = append(out, pyval.DictOf(
		"platform", "device",
		"domain", Domain,
		"device_id", deviceID,
		"type", devTrigValueUpdated,
	))

	// Node status trigger if status sensor entity exists
	if statusEntID := z.nodeStatusSensorEntityID(rt, node); statusEntID != "" {
		out = append(out, pyval.DictOf(
			"platform", "device",
			"domain", Domain,
			"device_id", deviceID,
			"entity_id", statusEntID,
			"type", devTrigNodeStatus,
		))
	}

	// Central Scene / Basic / Scene Activation / Notification / Entry Control triggers
	hasNotifCC := false
	hasEntryControlCC := false
	for _, ep := range node.EndpointsSnapshot() {
		for _, cc := range ep.CommandClasses {
			switch cc.ID {
			case client.CCNotification:
				hasNotifCC = true
			case client.CCEntryControl:
				hasEntryControlCC = true
			}
		}
	}
	if hasNotifCC {
		out = append(out, pyval.DictOf(
			"platform", "device",
			"domain", Domain,
			"device_id", deviceID,
			"type", devTrigNotification,
			"command_class", int64(client.CCNotification),
		))
	}
	if hasEntryControlCC {
		out = append(out, pyval.DictOf(
			"platform", "device",
			"domain", Domain,
			"device_id", deviceID,
			"type", devTrigEntryControl,
			"command_class", int64(client.CCEntryControl),
		))
	}

	for _, val := range node.AllValues() {
		if val.CommandClass == client.CCCentralScene && val.Property.Str == "scene" {
			sub := fmt.Sprintf("Endpoint %d Scene %s", val.Endpoint, valueKeyString(val.PropertyKey))
			d := pyval.DictOf(
				"platform", "device",
				"domain", Domain,
				"device_id", deviceID,
				"type", devTrigCentralSceneNotif,
				"command_class", int64(val.CommandClass),
				"property", valueKeyPy(val.Property),
				"endpoint", int64(val.Endpoint),
				"subtype", sub,
			)
			if val.PropertyKey != nil {
				_ = d.Set("property_key", valueKeyPy(*val.PropertyKey))
			}
			out = append(out, d)
		}
	}

	// Config parameter value_updated triggers
	cfgValues := node.ConfigurationValues()
	ids := make([]string, 0, len(cfgValues))
	for id := range cfgValues {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, vid := range ids {
		cv := cfgValues[vid]
		out = append(out, pyval.DictOf(
			"platform", "device",
			"domain", Domain,
			"device_id", deviceID,
			"type", devTrigConfigParamUpdated,
			"value_id", vid,
			"subtype", configParamSubtype(cv),
		))
	}
	return out
}

func (z *ZWaveJS) deviceTriggerCapabilities(_ *deviceautomation.Env, _ *pyval.Dict) (*form.Schema, error) {
	return nil, nil
}

// --- Device Conditions ---

func (z *ZWaveJS) validateDeviceCondition(cfg *pyval.Dict) (*pyval.Dict, error) {
	typRaw, _ := cfg.GetStr("type")
	typ := pyval.Str(typRaw)
	switch typ {
	case devCondNodeStatus:
		stRaw, _ := cfg.GetStr("status")
		if !validNodeStatuses[pyval.Str(stRaw)] {
			return nil, schema.Errorf(fmt.Sprintf("invalid node status %q", pyval.Str(stRaw)))
		}
	case devCondValue:
		if _, ok := dictInt(cfg, "command_class"); !ok {
			return nil, schema.Errorf("device condition value requires command_class")
		}
		if _, has := cfg.GetStr("property"); !has {
			return nil, schema.Errorf("device condition value requires property")
		}
		if _, has := cfg.GetStr("value"); !has {
			return nil, schema.Errorf("device condition value requires value")
		}
	case devCondConfigParam:
		if _, has := cfg.GetStr("value_id"); !has {
			return nil, schema.Errorf("device condition config_parameter requires value_id")
		}
	default:
		return nil, schema.Errorf(fmt.Sprintf("unknown zwave_js device condition type %q", typ))
	}
	return cfg.Copy(), nil
}

func (z *ZWaveJS) deviceConditionFromConfig(_ *deviceautomation.Env, _ *condition.Env, cfg *pyval.Dict) (condition.Checker, error) {
	typRaw, _ := cfg.GetStr("type")
	typ := pyval.Str(typRaw)
	devIDRaw, _ := cfg.GetStr("device_id")
	devID := pyval.Str(devIDRaw)

	return condition.CheckerFunc(func(_ context.Context, _ map[string]any) (condition.Result, error) {
		_, node, err := z.runtimeAndNodeForDevice(devID)
		if err != nil || node == nil {
			return condition.False, nil
		}
		var ok bool
		switch typ {
		case devCondNodeStatus:
			stRaw, _ := cfg.GetStr("status")
			ok = nodeStatusMatches(node, pyval.Str(stRaw))
		case devCondValue:
			ok = nodeValueMatchesConfig(node, cfg)
		case devCondConfigParam:
			vidRaw, _ := cfg.GetStr("value_id")
			val, exists := node.GetValue(pyval.Str(vidRaw))
			if exists {
				want, _ := cfg.GetStr("value")
				ok = valueMatchesState(val, want)
			}
		}
		if ok {
			return condition.True, nil
		}
		return condition.False, nil
	}), nil
}

func (z *ZWaveJS) listDeviceConditions(_ *deviceautomation.Env, deviceID string) []*pyval.Dict {
	_, node, err := z.runtimeAndNodeForDevice(deviceID)
	if err != nil || node == nil {
		return nil
	}
	out := []*pyval.Dict{
		pyval.DictOf("condition", "device", "domain", Domain, "device_id", deviceID, "type", devCondNodeStatus),
		pyval.DictOf("condition", "device", "domain", Domain, "device_id", deviceID, "type", devCondValue),
	}
	cfgValues := node.ConfigurationValues()
	ids := make([]string, 0, len(cfgValues))
	for id := range cfgValues {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, vid := range ids {
		cv := cfgValues[vid]
		out = append(out, pyval.DictOf(
			"condition", "device",
			"domain", Domain,
			"device_id", deviceID,
			"type", devCondConfigParam,
			"value_id", vid,
			"subtype", configParamSubtype(cv),
		))
	}
	return out
}

func (z *ZWaveJS) deviceConditionCapabilities(_ *deviceautomation.Env, _ *pyval.Dict) (*form.Schema, error) {
	return nil, nil
}

// --- Device Actions ---

func (z *ZWaveJS) validateDeviceAction(_ *deviceautomation.Env, cfg *pyval.Dict) (*pyval.Dict, error) {
	typRaw, _ := cfg.GetStr("type")
	typ := pyval.Str(typRaw)
	switch typ {
	case servicePing, serviceSetValue, serviceSetConfigParameter, serviceRefreshValue, serviceResetMeter, serviceSetLockUsercode, serviceClearLockUsercode:
		return cfg.Copy(), nil
	default:
		return nil, schema.Errorf(fmt.Sprintf("unknown zwave_js device action type %q", typ))
	}
}

func (z *ZWaveJS) callDeviceAction(ctx context.Context, _ *deviceautomation.Env, cfg *pyval.Dict, _ map[string]any, hctx *core.Context) error {
	if z.o.Hass == nil {
		return &core.HomeAssistantError{Msg: "hass unavailable"}
	}
	typRaw, _ := cfg.GetStr("type")
	typ := pyval.Str(typRaw)
	data := pyval.NewDict()
	for i := range cfg.Len() {
		fk, fv := cfg.At(i)
		k := pyval.Str(fk)
		if k == "domain" || k == "type" || k == "subtype" || k == "metadata" {
			continue
		}
		_ = data.Set(k, fv)
	}
	_, err := z.o.Hass.Services.Call(ctx, Domain, typ, data, core.CallOptions{Blocking: true, Context: hctx})
	return err
}

func (z *ZWaveJS) listDeviceActions(_ *deviceautomation.Env, deviceID string) []*pyval.Dict {
	_, node, err := z.runtimeAndNodeForDevice(deviceID)
	if err != nil || node == nil {
		return nil
	}
	out := []*pyval.Dict{
		pyval.DictOf("domain", Domain, "device_id", deviceID, "type", servicePing),
		pyval.DictOf("domain", Domain, "device_id", deviceID, "type", serviceSetValue),
	}
	cfgValues := node.ConfigurationValues()
	ids := make([]string, 0, len(cfgValues))
	for id := range cfgValues {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, vid := range ids {
		cv := cfgValues[vid]
		if !cv.Metadata.Writeable {
			continue
		}
		var bm any
		if cv.PropertyKey != nil && cv.PropertyKey.IsInt {
			bm = int64(cv.PropertyKey.Int)
		}
		out = append(out, pyval.DictOf(
			"domain", Domain,
			"device_id", deviceID,
			"type", serviceSetConfigParameter,
			"endpoint", int64(cv.Endpoint),
			"parameter", valueKeyPy(cv.Property),
			"bitmask", bm,
			"subtype", configParamSubtype(cv),
		))
	}
	if z.o.Registries != nil {
		for _, ent := range z.o.Registries.Entities.ForDevice(deviceID, false) {
			if ent.Platform != Domain {
				continue
			}
			out = append(out, pyval.DictOf(
				"domain", Domain,
				"device_id", deviceID,
				"entity_id", ent.EntityID,
				"type", serviceRefreshValue,
			))
			if strings.HasPrefix(ent.EntityID, "lock.") {
				out = append(out,
					pyval.DictOf("domain", Domain, "device_id", deviceID, "entity_id", ent.EntityID, "type", serviceSetLockUsercode),
					pyval.DictOf("domain", Domain, "device_id", deviceID, "entity_id", ent.EntityID, "type", serviceClearLockUsercode),
				)
			}
			if strings.HasPrefix(ent.EntityID, "sensor.") && z.o.Entities != nil {
				if e, ok := z.o.Entities.Entity(ent.EntityID).(*zwaveSensor); ok && e.isMeter {
					out = append(out, pyval.DictOf(
						"domain", Domain,
						"device_id", deviceID,
						"entity_id", ent.EntityID,
						"type", serviceResetMeter,
					))
				}
			}
		}
	}
	return out
}

func (z *ZWaveJS) deviceActionCapabilities(_ *deviceautomation.Env, _ *pyval.Dict) (*form.Schema, error) {
	return nil, nil
}

// --- Shared automation helpers ---

func (z *ZWaveJS) deviceIDForNode(rt *EntryRuntime, node *client.Node) string {
	if z.o.Registries == nil || rt == nil || rt.Driver() == nil || node == nil {
		return ""
	}
	ident := GetDeviceIdentifier(rt.Driver().Controller.State.HomeID, node.NodeID)
	if len(ident) == 2 {
		if dev := z.o.Registries.Devices.GetDeviceByIdentifier([2]string{ident[0], ident[1]}, rt.entry.EntryID); dev != nil {
			return dev.ID
		}
	}
	return ""
}

func (z *ZWaveJS) nodeStatusSensorEntityID(rt *EntryRuntime, node *client.Node) string {
	if z.o.Registries == nil || rt == nil || rt.Driver() == nil || node == nil {
		return ""
	}
	uid := fmt.Sprintf("%d.%d.node_status", rt.Driver().Controller.State.HomeID, node.NodeID)
	return z.o.Registries.Entities.GetEntityID("sensor", Domain, uid)
}

func configParamSubtype(cv client.ConfigurationValue) string {
	label := cv.Metadata.Label
	if label == "" {
		label = fmt.Sprintf("Parameter %s", valueKeyString(&cv.Property))
	}
	return fmt.Sprintf("%s (%s) on endpoint %d", label, valueKeyString(&cv.Property), cv.Endpoint)
}

func nodeStatusMatches(node *client.Node, want string) bool {
	if node == nil {
		return false
	}
	st, ok := node.GetStatus()
	if !ok {
		return false
	}
	return strings.EqualFold(st.String(), want)
}

func nodeValueMatchesConfig(node *client.Node, cfg *pyval.Dict) bool {
	ccInt, ok := dictInt(cfg, "command_class")
	if !ok {
		return false
	}
	propRaw, has := cfg.GetStr("property")
	if !has {
		return false
	}
	var pk *client.ValueKey
	if pkRaw, hasPK := cfg.GetStr("property_key"); hasPK && pkRaw != nil {
		k := toValueKey(pkRaw)
		pk = &k
	}
	ep := 0
	if e, hasEP := dictInt(cfg, "endpoint"); hasEP {
		ep = e
	}
	vid := (client.ValueID{
		CommandClass: client.CommandClass(ccInt),
		Endpoint:     ep,
		Property:     toValueKey(propRaw),
		PropertyKey:  pk,
	}).StringForNode(node.NodeID)
	val, exists := node.GetValue(vid)
	if !exists {
		return false
	}
	want, _ := cfg.GetStr("value")
	return valueMatchesState(val, want)
}

func nodeConfigParamMatchesConfig(node *client.Node, cfg *pyval.Dict) bool {
	param, ok := dictInt(cfg, "config_parameter")
	if !ok {
		return false
	}
	var pk *client.ValueKey
	if bmRaw, hasBM := cfg.GetStr("config_parameter_bitmask"); hasBM && bmRaw != nil {
		if bm, err := parseBitmask(bmRaw); err == nil {
			k := client.IntKey(bm)
			pk = &k
		}
	}
	ep := 0
	if e, hasEP := dictInt(cfg, "endpoint"); hasEP {
		ep = e
	}
	vid := (client.ValueID{
		CommandClass: client.CCConfiguration,
		Endpoint:     ep,
		Property:     client.IntKey(param),
		PropertyKey:  pk,
	}).StringForNode(node.NodeID)
	val, exists := node.GetValue(vid)
	if !exists {
		return false
	}
	want, _ := cfg.GetStr("value")
	return valueMatchesState(val, want)
}

func valueMatchesState(val *client.Value, want any) bool {
	if val == nil {
		return false
	}
	if looseValueEqual(val.Value, want) {
		return true
	}
	resolved := resolveStateValue(val, val.Value)
	return looseValueEqual(resolved, want)
}

func resolveStateValue(val *client.Value, raw any) any {
	if val == nil || len(val.Metadata.States) == 0 || raw == nil {
		return raw
	}
	key := formatStateKey(raw)
	if label, ok := val.Metadata.States[key]; ok {
		return label
	}
	return raw
}

func matchTriggerFilter(filter any, raw any, resolved any) bool {
	if filter == nil {
		return true
	}
	if s, ok := filter.(string); ok && s == "*" {
		return true
	}
	if lst, ok := filter.(*pyval.List); ok {
		for _, it := range lst.Items {
			if looseValueEqual(raw, it) || looseValueEqual(resolved, it) {
				return true
			}
		}
		return false
	}
	return looseValueEqual(raw, filter) || looseValueEqual(resolved, filter)
}

func looseValueEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if ai, okA := toFloatLoose(a); okA {
		if bi, okB := toFloatLoose(b); okB {
			return ai == bi
		}
	}
	if ab, okA := a.(bool); okA {
		if bb, okB := b.(bool); okB {
			return ab == bb
		}
	}
	return fmt.Sprint(a) == fmt.Sprint(b)
}

func toFloatLoose(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func valueKeyPy(k client.ValueKey) any {
	if k.IsInt {
		return int64(k.Int)
	}
	return k.Str
}

func valueKeyPtrPy(k *client.ValueKey) any {
	if k == nil {
		return nil
	}
	return valueKeyPy(*k)
}

func valueKeyString(k *client.ValueKey) string {
	if k == nil {
		return ""
	}
	if k.IsInt {
		return strconv.Itoa(k.Int)
	}
	return k.Str
}
