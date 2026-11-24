package zwavejs

import (
	"context"
	"errors"
	"sort"
	"strings"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

const (
	wsErrNotLoaded = "not_loaded"
)

// RegisterWS registers the Z-Wave JS operate WebSocket API commands.
func (z *ZWaveJS) RegisterWS(ws *wsapi.API) {
	if ws == nil {
		return
	}

	ws.Register(&wsapi.Command{
		Type:  "zwave_js/network_status",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Optional("device_id"), schema.Str),
			schema.F(schema.Optional("entry_id"), schema.Str),
		},
		Handler: z.wsNetworkStatus,
	})

	ws.Register(&wsapi.Command{
		Type:  "zwave_js/node_status",
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("device_id"), schema.Str),
		},
		Handler: z.wsNodeStatus,
	})

	ws.Register(&wsapi.Command{
		Type:  "zwave_js/subscribe_node_status",
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("device_id"), schema.Str),
		},
		Handler: z.wsSubscribeNodeStatus,
	})

	ws.Register(&wsapi.Command{
		Type:  "zwave_js/node_metadata",
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("device_id"), schema.Str),
		},
		Handler: z.wsNodeMetadata,
	})

	ws.Register(&wsapi.Command{
		Type:  "zwave_js/get_config_parameters",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("device_id"), schema.Str),
		},
		Handler: z.wsGetConfigParameters,
	})

	ws.Register(&wsapi.Command{
		Type:  "zwave_js/set_config_parameter",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("device_id"), schema.Str),
			schema.F(schema.Required("property"), schema.Int),
			schema.F(schema.Optional("endpoint"), schema.Int),
			schema.F(schema.Optional("property_key"), schema.Int),
			schema.F(schema.Required("value"), schema.Any(schema.Int, schema.Str)),
		},
		Handler: z.wsSetConfigParameter,
	})

	ws.Register(&wsapi.Command{
		Type:  "zwave_js/refresh_node_info",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("device_id"), schema.Str),
		},
		Handler: z.wsRefreshNodeInfo,
	})

	ws.Register(&wsapi.Command{
		Type:  "zwave_js/refresh_node_values",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("device_id"), schema.Str),
		},
		Handler: z.wsRefreshNodeValues,
	})
	// shortcut: network administration WS commands (inclusion/exclusion, S2/SmartStart, NVM backup/restore,
	// OTW/OTA upload, heal/rebuild routes, provisioning, log streaming, RF region) are deferred.
}

func (z *ZWaveJS) wsResolveNode(c *wsapi.Conn, msg *wsapi.Msg) (*EntryRuntime, *client.Node, bool) {
	rt, node, err := z.runtimeAndNodeForDevice(msg.Str("device_id"))
	if err != nil {
		code := wsapi.ErrNotFound
		if strings.Contains(err.Error(), "loaded") || strings.Contains(err.Error(), "not ready") {
			code = wsErrNotLoaded
		}
		c.SendError(msg.ID, code, err.Error())
		return nil, nil, false
	}
	return rt, node, true
}

func (z *ZWaveJS) wsResolveEntry(c *wsapi.Conn, msg *wsapi.Msg, entryID string) (*EntryRuntime, bool) {
	if z.o.ConfigEntries == nil {
		c.SendError(msg.ID, wsapi.ErrNotFound, "Config entries unavailable")
		return nil, false
	}
	entry := z.o.ConfigEntries.Get(entryID)
	if entry == nil {
		c.SendError(msg.ID, wsapi.ErrNotFound, "Config entry not found")
		return nil, false
	}
	rt := z.Runtime(entryID)
	if rt == nil || rt.Driver() == nil {
		c.SendError(msg.ID, wsErrNotLoaded, "Config entry is not loaded")
		return nil, false
	}
	return rt, true
}

func (z *ZWaveJS) wsNetworkStatus(c *wsapi.Conn, msg *wsapi.Msg) error {
	hasEntry := msg.Has("entry_id")
	hasDev := msg.Has("device_id")
	if hasEntry == hasDev {
		c.SendError(msg.ID, wsapi.ErrInvalidFormat, "Must specify either device_id or entry_id")
		return nil
	}

	var rt *EntryRuntime
	if hasEntry {
		var ok bool
		rt, ok = z.wsResolveEntry(c, msg, msg.Str("entry_id"))
		if !ok {
			return nil
		}
	} else {
		var ok bool
		rt, _, ok = z.wsResolveNode(c, msg)
		if !ok {
			return nil
		}
	}

	drv := rt.Driver()
	ctrl := drv.Controller
	// Best-effort refresh from server; fall back to cached state if unsupported or empty.
	if fresh, err := rt.client.GetControllerState(context.Background()); err == nil && fresh != nil && fresh.HomeID != 0 {
		ctrl.State = *fresh
	}
	st := ctrl.State

	clientState := "disconnected"
	if rt.client.Connected() {
		clientState = "connected"
	}
	var driverVer, serverVer string
	if vi := rt.client.Version(); vi != nil {
		driverVer = vi.DriverVersion
		serverVer = vi.ServerVersion
	}

	allNodes := ctrl.AllNodes()
	sort.Slice(allNodes, func(i, j int) bool { return allNodes[i].NodeID < allNodes[j].NodeID })
	nodesList := pyval.NewList()
	for _, n := range allNodes {
		nodesList.Items = append(nodesList.Items, nodeStatusDict(n, st.OwnNodeID))
	}

	funcTypes := pyval.NewList()
	for _, ft := range st.SupportedFunctionTypes {
		funcTypes.Items = append(funcTypes.Items, int64(ft))
	}

	var rfRegion any
	if st.RFRegion != nil {
		rfRegion = int64(*st.RFRegion)
	}

	var wsURL string
	if u, ok := rt.entry.Data().GetStr(ConfURL); ok {
		wsURL = pyval.Str(u)
	}

	ctrlDict := pyval.DictOf(
		"home_id", int64(st.HomeID),
		"sdk_version", st.SDKVersion,
		"type", int64(st.Type),
		"own_node_id", int64(st.OwnNodeID),
		"is_primary", !st.IsSecondary,
		"is_using_home_id_from_other_network", st.IsUsingHomeIDFromOtherNetwork,
		"is_sis_present", st.IsSISPresent,
		"was_real_primary", st.WasRealPrimary,
		"is_suc", st.IsStaticUpdateController,
		"node_type", int64(st.Type),
		"firmware_version", st.SerialAPIVersion,
		"manufacturer_id", int64(st.ManufacturerID),
		"product_id", int64(st.ProductID),
		"product_type", int64(st.ProductType),
		"supported_function_types", funcTypes,
		"suc_node_id", int64(st.SUCNodeID),
		"supports_timers", st.SupportsTimers,
		"supports_long_range", st.SupportsLongRange,
		"is_rebuilding_routes", st.IsHealNetworkActive,
		"inclusion_state", int64(st.InclusionState),
		"rf_region", rfRegion,
		"status", int64(st.Status),
		"nodes", nodesList,
	)

	clientDict := pyval.DictOf(
		"ws_server_url", wsURL,
		"state", clientState,
		"driver_version", driverVer,
		"server_version", serverVer,
		"server_logging_enabled", false,
	)

	c.SendResult(msg.ID, pyval.DictOf("client", clientDict, "controller", ctrlDict))
	return nil
}

func nodeStatusDict(node *client.Node, ownNodeID int) *pyval.Dict {
	d := pyval.NewDict()
	_ = d.Set("node_id", int64(node.NodeID))
	if node.IsRouting != nil {
		_ = d.Set("is_routing", *node.IsRouting)
	} else {
		_ = d.Set("is_routing", nil)
	}
	_ = d.Set("status", int64(node.Status))
	if node.IsSecure.IsSet {
		_ = d.Set("is_secure", node.IsSecure.Bool)
	} else {
		_ = d.Set("is_secure", nil)
	}
	_ = d.Set("ready", node.Ready)
	_ = d.Set("zwave_plus_version", nil)
	if node.HighestSecurityClass != nil {
		_ = d.Set("highest_security_class", int64(*node.HighestSecurityClass))
	} else {
		_ = d.Set("highest_security_class", nil)
	}
	_ = d.Set("is_controller_node", node.NodeID == ownNodeID)
	hasFW := false
	for _, ep := range node.Endpoints {
		for _, cc := range ep.CommandClasses {
			if cc.ID == client.CCFirmwareUpdateMD {
				hasFW = true
				break
			}
		}
		if hasFW {
			break
		}
	}
	_ = d.Set("has_firmware_update_cc", hasFW)
	return d
}

func (z *ZWaveJS) wsNodeStatus(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	c.SendResult(msg.ID, nodeStatusDict(node, rt.Driver().Controller.State.OwnNodeID))
	return nil
}

func (z *ZWaveJS) wsSubscribeNodeStatus(c *wsapi.Conn, msg *wsapi.Msg) error {
	_, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	msgID := msg.ID
	forward := func(ev client.Event) {
		status, _ := node.GetStatus()
		c.SendEvent(msgID, pyval.DictOf(
			"event", ev.Type,
			"status", int64(status),
			"ready", node.Ready,
		))
	}
	events := []string{"alive", "dead", "sleep", "wake up", "ready"}
	unsubs := make([]func(), 0, len(events))
	for _, evName := range events {
		unsubs = append(unsubs, node.On(evName, forward))
	}
	c.Subscribe(msgID, func() {
		for _, u := range unsubs {
			u()
		}
	})
	c.SendResult(msgID, nil)
	return nil
}

func (z *ZWaveJS) wsNodeMetadata(c *wsapi.Conn, msg *wsapi.Msg) error {
	_, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	var exclusion, inclusion, manual, wakeup, reset any
	if node.DeviceConfig != nil && node.DeviceConfig.Metadata != nil {
		m := node.DeviceConfig.Metadata
		exclusion = nilIfEmpty(m.Exclusion)
		inclusion = nilIfEmpty(m.Inclusion)
		manual = nilIfEmpty(m.Manual)
		wakeup = nilIfEmpty(m.Wakeup)
		reset = nilIfEmpty(m.Reset)
	}
	c.SendResult(msg.ID, pyval.DictOf(
		"node_id", int64(node.NodeID),
		"exclusion", exclusion,
		"inclusion", inclusion,
		"manual", manual,
		"wakeup", wakeup,
		"reset", reset,
		"device_database_url", nilIfEmpty(node.DeviceDatabaseURL),
	))
	return nil
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (z *ZWaveJS) wsGetConfigParameters(c *wsapi.Conn, msg *wsapi.Msg) error {
	_, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	cfgValues := node.ConfigurationValues()
	ids := make([]string, 0, len(cfgValues))
	for id := range cfgValues {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	result := pyval.NewDict()
	for _, vid := range ids {
		cv := cfgValues[vid]
		meta := pyval.DictOf(
			"description", nilIfEmpty(cv.Metadata.Description),
			"label", nilIfEmpty(cv.Metadata.Label),
			"type", nilIfEmpty(cv.Metadata.Type),
			"min", floatPtrToAny(cv.Metadata.Min),
			"max", floatPtrToAny(cv.Metadata.Max),
			"unit", nilIfEmpty(cv.Metadata.Unit),
			"writeable", cv.Metadata.Writeable,
			"readable", cv.Metadata.Readable,
			"default", goToPyval(cv.Metadata.Default),
		)
		if len(cv.Metadata.States) > 0 {
			states := pyval.NewDict()
			for _, k := range sortedNumericStateKeys(cv.Metadata.States) {
				_ = states.Set(k, cv.Metadata.States[k])
			}
			_ = meta.Set("states", states)
		}
		var propKey any
		if cv.PropertyKey != nil {
			if cv.PropertyKey.IsInt {
				propKey = int64(cv.PropertyKey.Int)
			} else {
				propKey = cv.PropertyKey.Str
			}
		}
		var prop any
		if cv.Property.IsInt {
			prop = int64(cv.Property.Int)
		} else {
			prop = cv.Property.Str
		}
		entry := pyval.DictOf(
			"property", prop,
			"property_key", propKey,
			"endpoint", int64(cv.Endpoint),
			"configuration_value_type", string(cv.ConfigurationValueType()),
			"metadata", meta,
			"value", goToPyval(cv.Value.Value),
		)
		_ = result.Set(vid, entry)
	}
	c.SendResult(msg.ID, result)
	return nil
}

func floatPtrToAny(p *float64) any {
	if p == nil {
		return nil
	}
	if float64(int64(*p)) == *p {
		return int64(*p)
	}
	return *p
}

func goToPyval(v any) any {
	switch x := v.(type) {
	case int:
		return int64(x)
	case float64:
		if float64(int64(x)) == x {
			return int64(x)
		}
		return x
	case map[string]any:
		d := pyval.NewDict()
		for k, val := range x {
			_ = d.Set(k, goToPyval(val))
		}
		return d
	case []any:
		l := pyval.NewList()
		for _, it := range x {
			l.Items = append(l.Items, goToPyval(it))
		}
		return l
	default:
		return v
	}
}

func (z *ZWaveJS) wsSetConfigParameter(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	prop := int(msg.Get("property").(int64))
	endpoint := 0
	if msg.Has("endpoint") {
		if ep, ok := msg.Get("endpoint").(int64); ok {
			endpoint = int(ep)
		}
	}
	var propKey *int
	if msg.Has("property_key") {
		if pk, ok := msg.Get("property_key").(int64); ok {
			v := int(pk)
			propKey = &v
		}
	}
	valRaw := msg.Get("value")
	var newVal any
	if n, ok := coerceInt(valRaw); ok {
		newVal = n
	} else if bm, err := parseBitmask(valRaw); err == nil {
		newVal = bm
	} else {
		c.SendError(msg.ID, wsapi.ErrInvalidFormat, "value must be an integer or hex bitmask")
		return nil
	}

	vid, res, err := rt.client.SetConfigParameterEndpoint(context.Background(), node.NodeID, endpoint, prop, newVal, propKey)
	if err != nil {
		code := wsapi.ErrUnknownError
		if _, ok := errors.AsType[*client.NotFoundError](err); ok {
			code = wsapi.ErrNotFound
		} else if _, ok := errors.AsType[*client.InvalidNewValueError](err); ok {
			code = wsapi.ErrNotSupported
		}
		c.SendError(msg.ID, code, err.Error())
		return nil
	}
	status := "accepted"
	if res != nil && res.Status == client.SetValueStatusWorking {
		status = "queued"
	}
	c.SendResult(msg.ID, pyval.DictOf("value_id", vid, "status", status))
	return nil
}

func (z *ZWaveJS) wsRefreshNodeInfo(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	msgID := msg.ID
	forwardSimple := func(ev client.Event) {
		c.SendEvent(msgID, pyval.DictOf("event", ev.Type))
	}
	forwardStage := func(ev client.Event) {
		c.SendEvent(msgID, pyval.DictOf("event", ev.Type, "stage", ev.Raw["stageName"]))
	}
	forwardProgress := func(ev client.Event) {
		c.SendEvent(msgID, pyval.DictOf(
			"event", ev.Type,
			"stage", ev.Raw["stage"],
			"progress", goToPyval(ev.Raw["progress"]),
		))
	}
	unsubs := []func(){
		node.On("interview started", forwardSimple),
		node.On("interview completed", forwardSimple),
		node.On("interview stage completed", forwardStage),
		node.On("interview progress", forwardProgress),
		node.On("interview failed", forwardSimple),
	}
	c.Subscribe(msgID, func() {
		for _, u := range unsubs {
			u()
		}
	})
	if err := rt.client.RefreshInfo(context.Background(), node.NodeID, false, false); err != nil {
		c.Unsubscribe(msgID)
		c.SendError(msgID, wsapi.ErrUnknownError, err.Error())
		return nil
	}
	c.SendResult(msgID, nil)
	return nil
}

func (z *ZWaveJS) wsRefreshNodeValues(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	if err := rt.client.RefreshValues(context.Background(), node.NodeID); err != nil {
		c.SendError(msg.ID, wsapi.ErrUnknownError, err.Error())
		return nil
	}
	c.SendResult(msg.ID, nil)
	return nil
}
