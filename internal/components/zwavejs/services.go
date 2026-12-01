package zwavejs

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	serviceSetConfigParameter             = "set_config_parameter"
	serviceBulkSetPartialConfigParameters = "bulk_set_partial_config_parameters"
	serviceSetValue                       = "set_value"
	serviceMulticastSetValue              = "multicast_set_value"
	serviceRefreshValue                   = "refresh_value"
	servicePing                           = "ping"
	serviceResetMeter                     = "reset_meter"
	serviceInvokeCCAPI                    = "invoke_cc_api"
	serviceRefreshNotifications           = "refresh_notifications"
	serviceSetLockUsercode                = "set_lock_usercode"
	serviceClearLockUsercode              = "clear_lock_usercode"
	serviceGetLockUsercode                = "get_lock_usercode"
	serviceSetLockConfiguration           = "set_lock_configuration"
)

type resolvedNode struct {
	rt   *EntryRuntime
	node *client.Node
}

// RegisterServices registers all zwave_js integration and platform entity services.
func (z *ZWaveJS) RegisterServices() {
	if z.o.Hass == nil {
		return
	}
	s := z.o.Hass.Services

	s.Register(Domain, serviceSetConfigParameter, &core.Service{
		Handler: z.svcSetConfigParameter,
	})
	s.Register(Domain, serviceBulkSetPartialConfigParameters, &core.Service{
		Handler: z.svcBulkSetPartialConfigParameters,
	})
	s.Register(Domain, serviceSetValue, &core.Service{
		Handler: z.svcSetValue,
	})
	s.Register(Domain, serviceMulticastSetValue, &core.Service{
		Handler: z.svcMulticastSetValue,
	})
	s.Register(Domain, serviceRefreshValue, &core.Service{
		Handler: z.svcRefreshValue,
	})
	s.Register(Domain, servicePing, &core.Service{
		Handler: z.svcPing,
	})
	s.Register(Domain, serviceResetMeter, &core.Service{
		Handler: z.svcResetMeter,
	})
	s.Register(Domain, serviceInvokeCCAPI, &core.Service{
		Handler: z.svcInvokeCCAPI,
	})
	s.Register(Domain, serviceRefreshNotifications, &core.Service{
		Handler: z.svcRefreshNotifications,
	})
	s.Register(Domain, serviceSetLockUsercode, &core.Service{
		Handler: z.svcSetLockUsercode,
	})
	s.Register(Domain, serviceClearLockUsercode, &core.Service{
		Handler: z.svcClearLockUsercode,
	})
	s.Register(Domain, serviceGetLockUsercode, &core.Service{
		Handler:          z.svcGetLockUsercode,
		SupportsResponse: core.ResponseOnly,
	})
	s.Register(Domain, serviceSetLockConfiguration, &core.Service{
		Handler: z.svcSetLockConfiguration,
	})
	// shortcut: User Credential CC lock services (set_user, delete_user, set_credential, etc.) are omitted.
}

func (z *ZWaveJS) resolveTargetNodes(data *pyval.Dict) ([]resolvedNode, error) {
	if data == nil {
		return nil, nil
	}
	seen := map[string]resolvedNode{}
	addDevice := func(deviceID string) error {
		rt, node, err := z.runtimeAndNodeForDevice(deviceID)
		if err != nil {
			if strings.Contains(err.Error(), "Driver is not ready") {
				return &core.HomeAssistantError{Msg: err.Error()}
			}
			return nil
		}
		key := fmt.Sprintf("%s:%d", rt.entry.EntryID, node.NodeID)
		seen[key] = resolvedNode{rt: rt, node: node}
		return nil
	}

	if z.o.Registries != nil {
		for _, areaID := range extractStringSlice(data, "area_id") {
			for _, dev := range z.o.Registries.Devices.List() {
				if dev.AreaID != nil && *dev.AreaID == areaID {
					if err := addDevice(dev.ID); err != nil {
						return nil, err
					}
				}
			}
			for _, ent := range z.o.Registries.Entities.List() {
				if ent.Platform == Domain && ent.AreaID != nil && *ent.AreaID == areaID && ent.DeviceID != nil {
					if err := addDevice(*ent.DeviceID); err != nil {
						return nil, err
					}
				}
			}
		}
		for _, devID := range extractStringSlice(data, "device_id") {
			if err := addDevice(devID); err != nil {
				return nil, err
			}
		}
		for _, entID := range z.expandEntityIDs(extractStringSlice(data, "entity_id")) {
			ent := z.o.Registries.Entities.Get(entID)
			if ent == nil || ent.Platform != Domain {
				continue
			}
			if ent.DeviceID != nil {
				if err := addDevice(*ent.DeviceID); err != nil {
					return nil, err
				}
			}
		}
	}

	out := make([]resolvedNode, 0, len(seen))
	for _, rn := range seen {
		out = append(out, rn)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].rt.entry.EntryID != out[j].rt.entry.EntryID {
			return out[i].rt.entry.EntryID < out[j].rt.entry.EntryID
		}
		return out[i].node.NodeID < out[j].node.NodeID
	})
	return out, nil
}

func (z *ZWaveJS) requireTargetNodes(data *pyval.Dict) ([]resolvedNode, error) {
	nodes, err := z.resolveTargetNodes(data)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "no_nodes_found",
			Message:           "No Z-Wave nodes found for the given targets",
		}
	}
	return nodes, nil
}

func (z *ZWaveJS) runtimeAndNodeForDevice(deviceID string) (*EntryRuntime, *client.Node, error) {
	if z.o.Registries == nil {
		return nil, nil, fmt.Errorf("device registry unavailable")
	}
	dev, ce := z.o.Registries.Devices.ForDomain(deviceID, Domain)
	if dev == nil {
		return nil, nil, fmt.Errorf("Device ID %s is not valid", deviceID)
	}
	if ce == nil {
		return nil, nil, fmt.Errorf("Device %s is not from an existing zwave_js config entry", deviceID)
	}
	rt := z.Runtime(ce.EntryID)
	if rt == nil {
		return nil, nil, fmt.Errorf("Device %s config entry is not loaded", deviceID)
	}
	drv := rt.Driver()
	if drv == nil {
		return nil, nil, fmt.Errorf("Driver is not ready.")
	}
	_, nodeID, ok := GetHomeAndNodeIDFromDevice(dev)
	if !ok {
		return nil, nil, fmt.Errorf("Node for device %s can't be found", deviceID)
	}
	node := drv.Controller.Node(nodeID)
	if node == nil {
		return nil, nil, fmt.Errorf("Node for device %s can't be found", deviceID)
	}
	return rt, node, nil
}

func (z *ZWaveJS) expandEntityIDs(ids []string) []string {
	if z.o.Entities != nil && len(ids) > 0 {
		return z.o.Entities.ExpandEntityIDs(ids, true)
	}
	return ids
}

func (z *ZWaveJS) resolveTargetEntities(data *pyval.Dict, domainFilter string) []entity.Entity {
	if z.o.Entities == nil || data == nil {
		return nil
	}
	var ids []string
	if set := z.o.Entities.ExtractEntityIDs(data, true); len(set) > 0 {
		for id := range set {
			ids = append(ids, id)
		}
	} else {
		ids = z.expandEntityIDs(extractStringSlice(data, "entity_id"))
	}
	sort.Strings(ids)
	var out []entity.Entity
	for _, id := range ids {
		if domainFilter != "" && !strings.HasPrefix(id, domainFilter+".") {
			continue
		}
		if ent := z.o.Entities.Entity(id); ent != nil {
			out = append(out, ent)
		}
	}
	return out
}

func (z *ZWaveJS) svcSetConfigParameter(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	nodes, err := z.requireTargetNodes(call.Data)
	if err != nil {
		return nil, err
	}
	endpoint := 0
	if v, ok := dictInt(call.Data, "endpoint"); ok {
		endpoint = v
	}
	paramRaw, hasParam := call.Data.GetStr("parameter")
	if !hasParam {
		return nil, &core.ServiceValidationError{Message: "missing required parameter"}
	}
	var param any
	if n, ok := coerceInt(paramRaw); ok {
		param = n
	} else {
		param = pyval.Str(paramRaw)
	}
	var bitmask *int
	if bmRaw, ok := call.Data.GetStr("bitmask"); ok && bmRaw != nil {
		bm, err := parseBitmask(bmRaw)
		if err != nil {
			return nil, &core.ServiceValidationError{Message: err.Error()}
		}
		if _, isStr := param.(string); isStr {
			return nil, &core.ServiceValidationError{Message: "Don't include a bitmask when a parameter name is specified"}
		}
		bitmask = &bm
	}
	valRaw, hasVal := call.Data.GetStr("value")
	if !hasVal {
		return nil, &core.ServiceValidationError{Message: "missing required value"}
	}
	var newVal any
	if n, ok := coerceInt(valRaw); ok {
		newVal = n
	} else if bm, err := parseBitmask(valRaw); err == nil {
		newVal = bm
	} else {
		newVal = pyval.Str(valRaw)
	}

	valueSize, hasSize := dictInt(call.Data, "value_size")
	valueFormat, hasFormat := dictInt(call.Data, "value_format")
	if hasSize != hasFormat {
		return nil, &core.ServiceValidationError{Message: "value_size and value_format must be provided together"}
	}
	if hasSize && bitmask != nil {
		return nil, &core.ServiceValidationError{Message: "bitmask and value_size cannot be specified together"}
	}
	if hasSize && valueSize != 1 && valueSize != 2 && valueSize != 4 {
		return nil, &core.ServiceValidationError{Message: "value_size must be 1, 2, or 4"}
	}

	var errs []string
	var matched int
	for _, rn := range nodes {
		if _, hasEP := rn.node.GetEndpoint(endpoint); !hasEP && endpoint != 0 {
			continue
		}
		matched++
		if hasSize {
			paramInt, ok := param.(int)
			if !ok {
				errs = append(errs, fmt.Sprintf("node %d: raw config parameter requires integer parameter", rn.node.NodeID))
				continue
			}
			valInt, ok := newVal.(int)
			if !ok {
				errs = append(errs, fmt.Sprintf("node %d: raw config parameter requires integer value", rn.node.NodeID))
				continue
			}
			if err := rn.rt.client.SetRawConfigParameter(ctx, rn.node.NodeID, endpoint, paramInt, valInt, valueSize, client.ConfigurationValueFormat(valueFormat)); err != nil {
				errs = append(errs, fmt.Sprintf("node %d: %v", rn.node.NodeID, err))
			}
			continue
		}
		if _, res, err := rn.rt.client.SetConfigParameterEndpoint(ctx, rn.node.NodeID, endpoint, param, newVal, bitmask); err != nil {
			errs = append(errs, fmt.Sprintf("node %d: %v", rn.node.NodeID, err))
		} else if res != nil && !res.Status.Success() {
			errs = append(errs, fmt.Sprintf("node %d: set_config_parameter failed (%d %s)", rn.node.NodeID, res.Status, res.Message))
		}
	}
	if matched == 0 {
		return nil, &core.HomeAssistantError{Msg: "None of the specified nodes have the specified endpoint"}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil, nil
}

func (z *ZWaveJS) svcBulkSetPartialConfigParameters(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	nodes, err := z.requireTargetNodes(call.Data)
	if err != nil {
		return nil, err
	}
	endpoint := 0
	if v, ok := dictInt(call.Data, "endpoint"); ok {
		endpoint = v
	}
	param, ok := dictInt(call.Data, "parameter")
	if !ok {
		return nil, &core.ServiceValidationError{Message: "missing required integer parameter"}
	}
	valRaw, hasVal := call.Data.GetStr("value")
	if !hasVal {
		return nil, &core.ServiceValidationError{Message: "missing required value"}
	}

	var parsedVal any
	if n, ok := coerceInt(valRaw); ok {
		parsedVal = n
	} else if d, ok := valRaw.(*pyval.Dict); ok {
		m := make(map[int]any, d.Len())
		for i := range d.Len() {
			k, v := d.At(i)
			bm, err := parseBitmask(k)
			if err != nil {
				return nil, &core.ServiceValidationError{Message: fmt.Sprintf("invalid bitmask %v: %v", k, err)}
			}
			if n, ok := coerceInt(v); ok {
				m[bm] = n
			} else if bmVal, err := parseBitmask(v); err == nil {
				m[bm] = bmVal
			} else {
				m[bm] = pyval.Str(v)
			}
		}
		parsedVal = m
	} else {
		return nil, &core.ServiceValidationError{Message: "value must be an integer or a mapping of bitmasks to values"}
	}

	var errs []string
	for _, rn := range nodes {
		if err := rn.rt.client.BulkSetPartialConfigParameters(ctx, rn.node.NodeID, endpoint, param, parsedVal); err != nil {
			errs = append(errs, fmt.Sprintf("node %d: %v", rn.node.NodeID, err))
		}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil, nil
}

func (z *ZWaveJS) svcSetValue(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	nodes, err := z.requireTargetNodes(call.Data)
	if err != nil {
		return nil, err
	}
	return nil, z.setValueOnNodes(ctx, call.Data, nodes)
}

func (z *ZWaveJS) setValueOnNodes(ctx context.Context, data *pyval.Dict, nodes []resolvedNode) error {
	ccInt, ok := dictInt(data, "command_class")
	if !ok {
		return &core.ServiceValidationError{Message: "missing required command_class"}
	}
	propRaw, hasProp := data.GetStr("property")
	if !hasProp {
		return &core.ServiceValidationError{Message: "missing required property"}
	}
	propKey := toValueKey(propRaw)
	var pk *client.ValueKey
	if pkRaw, ok := data.GetStr("property_key"); ok && pkRaw != nil {
		k := toValueKey(pkRaw)
		pk = &k
	}
	endpoint := 0
	if ep, ok := dictInt(data, "endpoint"); ok {
		endpoint = ep
	}
	newValRaw, hasVal := data.GetStr("value")
	if !hasVal {
		return &core.ServiceValidationError{Message: "missing required value"}
	}
	newVal := pyvalToGo(newValRaw)
	opts := dictToStringMap(data, "options")

	vid := client.ValueID{
		CommandClass: client.CommandClass(ccInt),
		Endpoint:     endpoint,
		Property:     propKey,
		PropertyKey:  pk,
	}

	waitForResult := true
	if waitVal, ok := dictBool(data, "wait_for_result"); ok {
		waitForResult = waitVal
	}

	var errs []string
	for _, rn := range nodes {
		valForNode := newVal
		vidStr := vid.StringForNode(rn.node.NodeID)
		if existing, exists := rn.node.GetValue(vidStr); exists && existing.Metadata.Type == "string" {
			if _, isStr := valForNode.(string); !isStr {
				valForNode = fmt.Sprint(valForNode)
			}
		}
		if !waitForResult {
			nodeID := rn.node.NodeID
			cli := rn.rt.client
			go func() {
				if _, err := cli.SetValue(context.Background(), nodeID, vid, valForNode, opts); err != nil {
					z.log.Debug("zwave_js.set_value fire-and-forget failed", "node_id", nodeID, "error", err)
				}
			}()
			continue
		}
		res, err := rn.rt.client.SetValue(ctx, rn.node.NodeID, vid, valForNode, opts)
		if err != nil {
			errs = append(errs, fmt.Sprintf("node %d: %v", rn.node.NodeID, err))
			continue
		}
		if res != nil && !res.Status.Success() {
			errs = append(errs, fmt.Sprintf("node %d: %d %s", rn.node.NodeID, res.Status, res.Message))
		}
	}
	if len(errs) > 0 {
		return &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil
}

func (z *ZWaveJS) svcMulticastSetValue(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	broadcast, _ := dictBool(call.Data, "broadcast")
	var nodes []resolvedNode
	var err error
	if broadcast {
		nodes, err = z.resolveTargetNodes(call.Data)
	} else {
		nodes, err = z.requireTargetNodes(call.Data)
	}
	if err != nil {
		return nil, err
	}

	var rt *EntryRuntime
	if len(nodes) == 0 {
		// Broadcast without explicit targets requires exactly one config entry.
		z.mu.RLock()
		nEntries := len(z.entries)
		for _, r := range z.entries {
			rt = r
		}
		z.mu.RUnlock()
		if nEntries != 1 || rt == nil {
			return nil, &core.ServiceValidationError{
				TranslationDomain: Domain,
				TranslationKey:    "multicast_broadcast_requires_target",
				Message:           "Must specify a target when broadcasting with multiple Z-Wave networks",
			}
		}
	} else {
		rt = nodes[0].rt
		homeID := rt.Driver().Controller.State.HomeID
		for _, rn := range nodes[1:] {
			if rn.rt.Driver().Controller.State.HomeID != homeID {
				return nil, &core.ServiceValidationError{
					TranslationDomain: Domain,
					TranslationKey:    "multicast_different_networks",
					Message:           "Cannot multicast across different Z-Wave networks",
				}
			}
		}
	}

	if !broadcast && len(nodes) == 1 {
		return nil, z.setValueOnNodes(ctx, call.Data, nodes)
	}

	ccInt, ok := dictInt(call.Data, "command_class")
	if !ok {
		return nil, &core.ServiceValidationError{Message: "missing required command_class"}
	}
	propRaw, hasProp := call.Data.GetStr("property")
	if !hasProp {
		return nil, &core.ServiceValidationError{Message: "missing required property"}
	}
	var pk *client.ValueKey
	if pkRaw, ok := call.Data.GetStr("property_key"); ok && pkRaw != nil {
		k := toValueKey(pkRaw)
		pk = &k
	}
	endpoint := 0
	if ep, ok := dictInt(call.Data, "endpoint"); ok {
		endpoint = ep
	}
	newValRaw, hasVal := call.Data.GetStr("value")
	if !hasVal {
		return nil, &core.ServiceValidationError{Message: "missing required value"}
	}
	newVal := pyvalToGo(newValRaw)
	opts := dictToStringMap(call.Data, "options")

	vid := client.ValueID{
		CommandClass: client.CommandClass(ccInt),
		Endpoint:     endpoint,
		Property:     toValueKey(propRaw),
		PropertyKey:  pk,
	}

	var res *client.SetValueResult
	if broadcast {
		res, err = rt.client.BroadcastSetValue(ctx, vid, newVal, opts)
	} else {
		nodeIDs := make([]int, len(nodes))
		for i, rn := range nodes {
			nodeIDs[i] = rn.node.NodeID
		}
		res, err = rt.client.MulticastSetValue(ctx, nodeIDs, vid, newVal, opts)
	}
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("Unable to set value via multicast: %v", err)}
	}
	if res != nil && !res.Status.Success() {
		return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("Unable to set value via multicast: %d %s", res.Status, res.Message)}
	}
	return nil, nil
}

func (z *ZWaveJS) svcRefreshValue(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	if z.o.Registries == nil {
		return nil, &core.ServiceValidationError{Message: "entity registry unavailable"}
	}
	refreshAll, _ := dictBool(call.Data, "refresh_all_values")
	entIDs := z.expandEntityIDs(extractStringSlice(call.Data, "entity_id"))
	var entries []*registry.EntityEntry
	for _, id := range entIDs {
		ent := z.o.Registries.Entities.Get(id)
		if ent == nil || ent.Platform != Domain {
			continue
		}
		entries = append(entries, ent)
	}
	if len(entries) == 0 {
		return nil, &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "no_entities_found",
			Message:           "No Z-Wave entities found",
		}
	}
	for _, ent := range entries {
		if ent.ConfigEntryID == nil {
			continue
		}
		rt := z.Runtime(*ent.ConfigEntryID)
		if rt == nil {
			continue
		}
		rt.mu.Lock()
		cb := rt.pollCallbacks[ent.UniqueID]
		rt.mu.Unlock()
		if cb != nil {
			cb(ctx, refreshAll)
		}
	}
	return nil, nil
}

func (z *ZWaveJS) svcPing(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	nodes, err := z.requireTargetNodes(call.Data)
	if err != nil {
		return nil, err
	}
	var errs []string
	for _, rn := range nodes {
		if _, err := rn.rt.client.Ping(ctx, rn.node.NodeID); err != nil {
			errs = append(errs, fmt.Sprintf("node %d: %v", rn.node.NodeID, err))
		}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil, nil
}

func (z *ZWaveJS) svcResetMeter(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	ents := z.resolveTargetEntities(call.Data, "sensor")
	var meterType, targetVal *int
	if v, ok := dictInt(call.Data, "meter_type"); ok {
		meterType = &v
	}
	if v, ok := dictInt(call.Data, "value"); ok {
		targetVal = &v
	}
	var errs []string
	for _, e := range ents {
		s, ok := e.(*zwaveSensor)
		if !ok || !s.isMeter {
			continue
		}
		if err := s.ResetMeter(ctx, meterType, targetVal); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil, nil
}

func (z *ZWaveJS) svcInvokeCCAPI(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	ccInt, ok := dictInt(call.Data, "command_class")
	if !ok {
		return nil, &core.ServiceValidationError{Message: "missing required command_class"}
	}
	methodRaw, hasMethod := call.Data.GetStr("method_name")
	if !hasMethod {
		return nil, &core.ServiceValidationError{Message: "missing required method_name"}
	}
	method := pyval.Str(methodRaw)
	paramsRaw, hasParams := call.Data.GetStr("parameters")
	if !hasParams {
		return nil, &core.ServiceValidationError{Message: "missing required parameters"}
	}
	var params []any
	if lst, ok := paramsRaw.(*pyval.List); ok {
		params = make([]any, len(lst.Items))
		for i, it := range lst.Items {
			params[i] = pyvalToGo(it)
		}
	} else {
		return nil, &core.ServiceValidationError{Message: "parameters must be a list"}
	}

	nodes, err := z.requireTargetNodes(call.Data)
	if err != nil {
		return nil, err
	}

	type targetEP struct {
		rt       *EntryRuntime
		nodeID   int
		endpoint int
	}
	var targets []targetEP
	if ep, hasEP := dictInt(call.Data, "endpoint"); hasEP {
		for _, rn := range nodes {
			targets = append(targets, targetEP{rt: rn.rt, nodeID: rn.node.NodeID, endpoint: ep})
		}
	} else {
		seen := map[string]bool{}
		addTarget := func(rt *EntryRuntime, nodeID, ep int) {
			key := fmt.Sprintf("%s:%d:%d", rt.entry.EntryID, nodeID, ep)
			if !seen[key] {
				seen[key] = true
				targets = append(targets, targetEP{rt: rt, nodeID: nodeID, endpoint: ep})
			}
		}
		for _, rn := range nodes {
			addTarget(rn.rt, rn.node.NodeID, 0)
		}
		// If entity_ids were given, also target each entity's primary value endpoint.
		if z.o.Registries != nil {
			for _, id := range z.expandEntityIDs(extractStringSlice(call.Data, "entity_id")) {
				ent := z.o.Registries.Entities.Get(id)
				if ent == nil || ent.Platform != Domain || ent.DeviceID == nil {
					continue
				}
				rt, node, err := z.runtimeAndNodeForDevice(*ent.DeviceID)
				if err != nil {
					continue
				}
				if vid := GetValueIDFromUniqueID(ent.UniqueID); vid != "" {
					if val, exists := node.GetValue(vid); exists {
						addTarget(rt, node.NodeID, val.Endpoint)
					}
				}
			}
		}
	}

	var errs []string
	for _, t := range targets {
		if _, err := t.rt.client.InvokeCCAPI(ctx, t.nodeID, t.endpoint, client.CommandClass(ccInt), method, params); err != nil {
			errs = append(errs, fmt.Sprintf("node %d endpoint %d: %v", t.nodeID, t.endpoint, err))
		}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil, nil
}

func (z *ZWaveJS) svcRefreshNotifications(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	nodes, err := z.requireTargetNodes(call.Data)
	if err != nil {
		return nil, err
	}
	notifType, ok := dictInt(call.Data, "notification_type")
	if !ok {
		return nil, &core.ServiceValidationError{Message: "missing required notification_type"}
	}
	param := map[string]any{"notificationType": notifType}
	if notifEvent, ok := dictInt(call.Data, "notification_event"); ok {
		param["notificationEvent"] = notifEvent
	}
	var errs []string
	for _, rn := range nodes {
		if _, err := rn.rt.client.InvokeCCAPI(ctx, rn.node.NodeID, 0, client.CCNotification, "get", []any{param}); err != nil {
			errs = append(errs, fmt.Sprintf("node %d: %v", rn.node.NodeID, err))
		}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil, nil
}

func (z *ZWaveJS) svcSetLockUsercode(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	slot, ok := dictInt(call.Data, "code_slot")
	if !ok {
		return nil, &core.ServiceValidationError{Message: "missing required code_slot"}
	}
	codeRaw, hasCode := call.Data.GetStr("usercode")
	if !hasCode {
		return nil, &core.ServiceValidationError{Message: "missing required usercode"}
	}
	code := pyval.Str(codeRaw)
	var errs []string
	for _, e := range z.resolveTargetEntities(call.Data, "lock") {
		l, ok := e.(*zwaveLock)
		if !ok {
			continue
		}
		if err := l.SetLockUsercode(ctx, slot, code); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil, nil
}

func (z *ZWaveJS) svcClearLockUsercode(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	slot, ok := dictInt(call.Data, "code_slot")
	if !ok {
		return nil, &core.ServiceValidationError{Message: "missing required code_slot"}
	}
	var errs []string
	for _, e := range z.resolveTargetEntities(call.Data, "lock") {
		l, ok := e.(*zwaveLock)
		if !ok {
			continue
		}
		if err := l.ClearLockUsercode(ctx, slot); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil, nil
}

func (z *ZWaveJS) svcGetLockUsercode(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	var codeSlot *int
	if slot, ok := dictInt(call.Data, "code_slot"); ok {
		codeSlot = &slot
	}
	out := pyval.NewDict()
	for _, e := range z.resolveTargetEntities(call.Data, "lock") {
		l, ok := e.(*zwaveLock)
		if !ok {
			continue
		}
		entResp := pyval.NewDict()
		if codeSlot != nil {
			slot, err := l.GetLockUsercode(*codeSlot)
			if err != nil {
				return nil, &core.HomeAssistantError{Msg: err.Error()}
			}
			_ = entResp.Set(strconv.Itoa(slot.CodeSlot), lockSlotDict(*slot))
		} else {
			for _, slot := range l.GetAllLockUsercodes() {
				_ = entResp.Set(strconv.Itoa(slot.CodeSlot), lockSlotDict(slot))
			}
		}
		_ = out.Set(l.EntityID(), entResp)
	}
	return out, nil
}

func lockSlotDict(s LockUsercodeSlot) *pyval.Dict {
	d := pyval.NewDict()
	_ = d.Set("usercode", goToPyval(s.Usercode))
	if s.InUse != nil {
		_ = d.Set("in_use", *s.InUse)
	} else {
		_ = d.Set("in_use", nil)
	}
	return d
}

func (z *ZWaveJS) svcSetLockConfiguration(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	opRaw, hasOp := call.Data.GetStr("operation_type")
	if !hasOp {
		return nil, &core.ServiceValidationError{Message: "missing required operation_type"}
	}
	opType := strings.ToUpper(pyval.Str(opRaw))
	var opCode int
	switch opType {
	case "CONSTANT":
		opCode = 1
	case "TIMED":
		opCode = 2
	default:
		return nil, &core.ServiceValidationError{Message: "operation_type must be TIMED or CONSTANT"}
	}
	cfg := map[string]any{
		"operationType": opCode,
	}
	if v, ok := dictInt(call.Data, "lock_timeout"); ok {
		cfg["lockTimeoutConfiguration"] = v
	}
	if v, ok := dictInt(call.Data, "auto_relock_time"); ok {
		cfg["autoRelockTime"] = v
	}
	if v, ok := dictInt(call.Data, "hold_and_release_time"); ok {
		cfg["holdAndReleaseTime"] = v
	}
	if v, ok := dictBool(call.Data, "twist_assist"); ok {
		cfg["twistAssist"] = v
	}
	if v, ok := dictBool(call.Data, "block_to_block"); ok {
		cfg["blockToBlock"] = v
	}
	var errs []string
	for _, e := range z.resolveTargetEntities(call.Data, "lock") {
		l, ok := e.(*zwaveLock)
		if !ok {
			continue
		}
		if err := l.SetLockConfiguration(ctx, cfg); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if len(errs) > 0 {
		return nil, &core.HomeAssistantError{Msg: strings.Join(errs, "\n")}
	}
	return nil, nil
}

// --- Value & dict coercion helpers ---

func extractStringSlice(d *pyval.Dict, key string) []string {
	if d == nil {
		return nil
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case string:
		if x == "" {
			return nil
		}
		return []string{x}
	case *pyval.List:
		out := make([]string, 0, len(x.Items))
		for _, it := range x.Items {
			if s := pyval.Str(it); s != "" {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return x
	}
	return nil
}

func dictInt(d *pyval.Dict, key string) (int, bool) {
	if d == nil {
		return 0, false
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return 0, false
	}
	return coerceInt(v)
}

func dictBool(d *pyval.Dict, key string) (bool, bool) {
	if d == nil {
		return false, false
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return false, false
	}
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		b, err := strconv.ParseBool(x)
		return b, err == nil
	default:
		return false, false
	}
}

func coerceInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		if float64(int(x)) == x {
			return int(x), true
		}
		return 0, false
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		return n, err == nil
	default:
		return 0, false
	}
}

func parseBitmask(v any) (int, error) {
	if n, ok := coerceInt(v); ok {
		return n, nil
	}
	s := strings.TrimSpace(pyval.Str(v))
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		n, err := strconv.ParseInt(s[2:], 16, 64)
		if err != nil {
			return 0, err
		}
		return int(n), nil
	}
	return 0, &schema.Invalid{Msg: fmt.Sprintf("invalid bitmask %q", s)}
}

func toValueKey(v any) client.ValueKey {
	if n, ok := coerceInt(v); ok {
		return client.IntKey(n)
	}
	return client.StringKey(pyval.Str(v))
}

func dictToStringMap(d *pyval.Dict, key string) map[string]any {
	if d == nil {
		return nil
	}
	raw, ok := d.GetStr(key)
	if !ok || raw == nil {
		return nil
	}
	sub, ok := raw.(*pyval.Dict)
	if !ok {
		return nil
	}
	out := make(map[string]any, sub.Len())
	for i := range sub.Len() {
		k, v := sub.At(i)
		out[pyval.Str(k)] = pyvalToGo(v)
	}
	return out
}

func pyvalToGo(v any) any {
	switch x := v.(type) {
	case *pyval.Dict:
		m := make(map[string]any, x.Len())
		for i := range x.Len() {
			k, val := x.At(i)
			m[pyval.Str(k)] = pyvalToGo(val)
		}
		return m
	case *pyval.List:
		out := make([]any, len(x.Items))
		for i, it := range x.Items {
			out[i] = pyvalToGo(it)
		}
		return out
	case int64:
		return int(x)
	default:
		return v
	}
}
