package zwavejs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// The network information and maintenance commands of HA's zwave_js
// WebSocket API (api.py): neighbors, alerts, capabilities, provisioning
// and QR lookups, route rebuilding, failed node removal, raw config
// parameters, log and data collection settings, config DB updates and
// firmware update status.
//
// Inclusion and exclusion are in api_inclusion.go, SmartStart and failed
// node replacement in api_smartstart.go, NVM backup and invoke_cc_api in
// api_tools.go.
//
// shortcut: NVM restore, firmware upload and hard reset are not ported
// (they rewrite or wipe the controller; use Z-Wave JS UI).

const (
	wsErrRFToggleFailed = "rf_toggle_failed"
	// confDataCollectionOptedIn is CONF_DATA_COLLECTION_OPTED_IN.
	confDataCollectionOptedIn = "data_collection_opted_in"
	// minimumQRStringLength is MINIMUM_QR_STRING_LENGTH.
	minimumQRStringLength = 52
	// protocolLongRange is Protocols.ZWAVE_LONG_RANGE.
	protocolLongRange = 1
	// statisticsAppName is the application async_enable_statistics names.
	statisticsAppName = "Home Assistant"
)

var (
	entryIDField  = schema.F(schema.Required("entry_id"), schema.Str)
	deviceIDField = schema.F(schema.Required("device_id"), schema.Str)
)

// intEnum is probatio.Coerce of an IntEnum: v must be one of values.
func intEnum(name string, values ...int64) schema.Validator {
	parts := make([]string, len(values))
	for i, v := range values {
		parts[i] = fmt.Sprint(v)
	}
	msg := fmt.Sprintf("expected %s or one of %s", name, strings.Join(parts, ", "))
	return func(v any) (any, error) {
		n, err := schema.Int(v)
		if err == nil && slices.Contains(values, n.(int64)) {
			return n, nil
		}
		return nil, schema.Errorf(msg)
	}
}

// logLevels are the LogLevel values.
var logLevels = []string{"error", "warn", "info", "http", "verbose", "debug", "silly"}

// logConfigSchema is update_log_config's CONFIG schema.
var logConfigSchema = schema.All(
	schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("enabled"), schema.Boolean),
		schema.F(schema.Optional("level"), schema.All(schema.Str, schema.Lower, schema.CoerceEnum("LogLevel", logLevels...))),
		schema.F(schema.Optional("log_to_file"), schema.Boolean),
		schema.F(schema.Optional("filename"), schema.Str),
		schema.F(schema.Optional("force_console"), schema.Boolean),
	).Validate,
	schema.AtLeastOneKey("enabled", "filename", "force_console", "level", "log_to_file"),
	func(v any) (any, error) {
		// filename_is_present_if_logging_to_file
		d := v.(*pyval.Dict)
		toFile, _ := d.GetStr("log_to_file")
		if b, _ := toFile.(bool); b {
			if _, ok := d.GetStr("filename"); !ok {
				return nil, schema.Errorf("`filename` must be provided if logging to file")
			}
		}
		return d, nil
	},
)

func (z *ZWaveJS) registerAdminWS(ws *wsapi.API) {
	reg := func(typ string, admin bool, h wsapi.Handler, fields ...schema.Field) {
		ws.Register(&wsapi.Command{Type: typ, Admin: admin, Async: true, Fields: fields, Handler: h})
	}
	reg("zwave_js/network_neighbors", true, z.wsNetworkNeighbors, entryIDField)
	reg("zwave_js/node_alerts", false, z.wsNodeAlerts, deviceIDField)
	reg("zwave_js/node_capabilities", false, z.wsNodeCapabilities, deviceIDField)
	reg("zwave_js/get_provisioning_entries", true, z.wsGetProvisioningEntries, entryIDField)
	reg("zwave_js/parse_qr_code_string", true, z.wsParseQRCodeString, entryIDField,
		schema.F(schema.Required("qr_code_string"), schema.All(schema.Str, schema.Length(minimumQRStringLength, -1))))
	reg("zwave_js/try_parse_dsk_from_qr_code_string", true, z.wsTryParseDSK, entryIDField,
		schema.F(schema.Required("qr_code_string"), schema.Str))
	reg("zwave_js/lookup_device", true, z.wsLookupDevice, entryIDField,
		schema.F(schema.Required("manufacturer_id"), schema.Int),
		schema.F(schema.Required("product_type"), schema.Int),
		schema.F(schema.Required("product_id"), schema.Int),
		schema.F(schema.Optional("application_version"), schema.Str))
	reg("zwave_js/supports_feature", true, z.wsSupportsFeature, entryIDField,
		schema.F(schema.Required("feature"), intEnum("ZwaveFeature", 0)))

	z.registerInclusionWS(reg)
	z.registerSmartStartWS(reg)
	z.registerToolsWS(reg)

	reg("zwave_js/remove_failed_node", true, z.wsRemoveFailedNode, deviceIDField)
	reg("zwave_js/begin_rebuilding_routes", true, z.wsBeginRebuildingRoutes, entryIDField)
	reg("zwave_js/subscribe_rebuild_routes_progress", true, z.wsSubscribeRebuildRoutesProgress, entryIDField)
	reg("zwave_js/stop_rebuilding_routes", true, z.wsStopRebuildingRoutes, entryIDField)
	reg("zwave_js/rebuild_node_routes", true, z.wsRebuildNodeRoutes, deviceIDField)
	reg("zwave_js/refresh_node_cc_values", true, z.wsRefreshNodeCCValues, deviceIDField,
		schema.F(schema.Required("command_class_id"), schema.Int))

	reg("zwave_js/get_raw_config_parameter", true, z.wsGetRawConfigParameter, deviceIDField,
		schema.F(schema.Required("property"), schema.Int))
	reg("zwave_js/set_raw_config_parameter", true, z.wsSetRawConfigParameter, deviceIDField,
		schema.F(schema.Required("property"), schema.Int),
		schema.F(schema.Required("value"), schema.Int),
		schema.F(schema.Required("value_size"), schema.All(schema.CoerceInt, schema.Range(schema.RangeOpts{Min: int64(1), Max: int64(4)}))),
		schema.F(schema.Required("value_format"), intEnum("ConfigurationValueFormat", 0, 1, 2, 3)))
	reg("zwave_js/subscribe_config_parameter_updates", true, z.wsSubscribeConfigParameterUpdates, deviceIDField)

	reg("zwave_js/subscribe_log_updates", true, z.wsSubscribeLogUpdates, entryIDField)
	reg("zwave_js/update_log_config", true, z.wsUpdateLogConfig, entryIDField,
		schema.F(schema.Required("config"), logConfigSchema))
	reg("zwave_js/get_log_config", true, z.wsGetLogConfig, entryIDField)
	reg("zwave_js/update_data_collection_preference", true, z.wsUpdateDataCollectionPreference, entryIDField,
		schema.F(schema.Required("opted_in"), schema.Bool))
	reg("zwave_js/data_collection_status", true, z.wsDataCollectionStatus, entryIDField)
	reg("zwave_js/check_for_config_updates", true, z.wsCheckForConfigUpdates, entryIDField)
	reg("zwave_js/install_config_update", true, z.wsInstallConfigUpdate, entryIDField)

	reg("zwave_js/abort_firmware_update", true, z.wsAbortFirmwareUpdate, deviceIDField)
	reg("zwave_js/is_node_firmware_update_in_progress", true, z.wsIsNodeFirmwareUpdateInProgress, deviceIDField)
	reg("zwave_js/subscribe_firmware_update_status", true, z.wsSubscribeFirmwareUpdateStatus, deviceIDField)
	reg("zwave_js/get_node_firmware_update_capabilities", true, z.wsGetNodeFirmwareUpdateCapabilities, deviceIDField)
	reg("zwave_js/is_any_ota_firmware_update_in_progress", true, z.wsIsAnyOTAFirmwareUpdateInProgress, entryIDField)

	reg("zwave_js/subscribe_controller_statistics", true, z.wsSubscribeControllerStatistics, entryIDField)
	reg("zwave_js/subscribe_node_statistics", true, z.wsSubscribeNodeStatistics, deviceIDField)
}

// failed is async_handle_failed_command: a zwave-js-server failure is sent
// with its error code and the Python client's message (and the command's
// subscription, if any, is dropped); any other error goes to the API's
// exception handling.
func failed(c *wsapi.Conn, id int64, err error) error {
	if fc, ok := errors.AsType[*client.FailedCommandError](err); ok {
		c.Unsubscribe(id)
		c.SendError(id, fc.ErrorCode, fc.HAMessage())
		return nil
	}
	c.Unsubscribe(id)
	return err
}

// fromJSON converts a raw server payload to pyval values, keeping key order.
func fromJSON(raw []byte) any {
	if len(raw) == 0 {
		return nil
	}
	v, err := pyval.FromJSON(raw)
	if err != nil {
		return nil
	}
	return v
}

func (z *ZWaveJS) entryOf(c *wsapi.Conn, msg *wsapi.Msg) (*EntryRuntime, bool) {
	return z.wsResolveEntry(c, msg, msg.Str("entry_id"))
}

func bg() context.Context { return context.Background() }

// --- Network information ---

func (z *ZWaveJS) wsNetworkNeighbors(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	// Reading the routing table can wedge older controllers when the radio
	// is on or reads overlap, so reads are serialized and done with RF off.
	// The read runs to the end even if the connection closes meanwhile.
	type result struct {
		disabled, restored bool
		neighbors          *pyval.Dict
	}
	done := make(chan result, 1)
	go func() {
		rt.neighborsMu.Lock()
		defer rt.neighborsMu.Unlock()
		var r result
		r.neighbors = pyval.NewDict()
		defer func() { done <- r }()
		disabled, err := rt.client.ToggleRF(bg(), false)
		r.disabled = err == nil && disabled
		if r.disabled {
			nodes := rt.Driver().Controller.AllNodes()
			slices.SortFunc(nodes, func(a, b *client.Node) int { return a.NodeID - b.NodeID })
			for _, n := range nodes {
				if n.Protocol != nil && *n.Protocol == protocolLongRange {
					continue // long range nodes are not part of the mesh
				}
				ids, err := rt.client.GetNodeNeighbors(bg(), n.NodeID)
				if err != nil {
					continue
				}
				l := pyval.NewList()
				for _, id := range ids {
					l.Items = append(l.Items, int64(id))
				}
				_ = r.neighbors.Set(int64(n.NodeID), l)
			}
		}
		restored, err := rt.client.ToggleRF(bg(), true)
		r.restored = err == nil && restored
		if !r.restored {
			z.log.Error(fmt.Sprintf("Failed to re-enable RF after reading the neighbors of the nodes of config entry %s", rt.entry.EntryID))
		}
	}()
	r := <-done
	switch {
	case !r.disabled:
		c.SendError(msg.ID, wsErrRFToggleFailed, "Failed to disable RF")
	case !r.restored:
		c.SendError(msg.ID, wsErrRFToggleFailed, "Failed to re-enable RF")
	default:
		c.SendResult(msg.ID, r.neighbors)
	}
	return nil
}

func (z *ZWaveJS) wsNodeAlerts(c *wsapi.Conn, msg *wsapi.Msg) error {
	deviceID := msg.Str("device_id")
	_, node, err := z.runtimeAndNodeForDevice(deviceID)
	if err != nil {
		if !strings.Contains(err.Error(), "can't be found") {
			c.SendError(msg.ID, wsErrNotLoaded, err.Error())
			return nil
		}
		// async_get_provisioning_entry_from_device_id
		if z.provisionedDevice(deviceID) {
			c.SendResult(msg.ID, pyval.DictOf("comments", pyval.NewList(pyval.DictOf(
				"level", "info",
				"text", "This device has been provisioned but is not yet included in the network.",
			))))
			return nil
		}
		c.SendError(msg.ID, wsapi.ErrNotFound, err.Error())
		return nil
	}
	comments := pyval.NewList()
	var embedded any
	if dc := node.DeviceConfig; dc != nil {
		embedded = dc.IsEmbedded
		if dc.Metadata != nil {
			switch cm := goToPyval(dc.Metadata.Comments).(type) {
			case *pyval.List:
				comments.Items = append(comments.Items, cm.Items...)
			case *pyval.Dict:
				comments.Items = append(comments.Items, cm)
			}
		}
	}
	if inInterview(node) {
		comments.Items = append(comments.Items, pyval.DictOf(
			"level", "warning",
			"text", "This device is currently being interviewed and may not be fully operational.",
		))
	}
	c.SendResult(msg.ID, pyval.DictOf("comments", comments, "is_embedded", embedded))
	return nil
}

// inInterview is Node.in_interview: not ready, not awaiting a manual
// interview and not failed.
func inInterview(n *client.Node) bool {
	_, ready := n.GetStatus()
	stage := n.InterviewStageSnapshot()
	return !ready && stage != "" && stage != "None" && stage != "Failed"
}

// provisionedDevice reports whether a provisioning entry of the device's
// config entry names the device (its device_id property).
func (z *ZWaveJS) provisionedDevice(deviceID string) bool {
	if z.o.Registries == nil {
		return false
	}
	_, ce := z.o.Registries.Devices.ForDomain(deviceID, Domain)
	if ce == nil {
		return false
	}
	rt := z.Runtime(ce.EntryID)
	if rt == nil || rt.Driver() == nil {
		return false
	}
	entries, err := rt.client.GetProvisioningEntries(bg())
	if err != nil {
		return false
	}
	for _, raw := range entries {
		if d, ok := fromJSON(raw).(*pyval.Dict); ok {
			if v, _ := d.GetStr("device_id"); v == deviceID {
				return true
			}
		}
	}
	return false
}

func (z *ZWaveJS) wsNodeCapabilities(c *wsapi.Conn, msg *wsapi.Msg) error {
	_, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	idxs := make([]int, 0, len(node.Endpoints))
	for idx := range node.Endpoints {
		idxs = append(idxs, idx)
	}
	slices.Sort(idxs)
	out := pyval.NewDict()
	for _, idx := range idxs {
		l := pyval.NewList()
		for _, cc := range node.Endpoints[idx].CommandClasses {
			// consumers expect the snake_case is_secure next to isSecure
			l.Items = append(l.Items, pyval.DictOf(
				"id", int64(cc.ID), "name", cc.Name, "version", int64(cc.Version),
				"isSecure", cc.IsSecure, "is_secure", cc.IsSecure))
		}
		_ = out.Set(int64(idx), l)
	}
	c.SendResult(msg.ID, out)
	return nil
}

// --- Provisioning and device lookups ---

// provisioningEntry is ProvisioningEntry.from_dict(...).to_dict(): dsk,
// securityClasses and status (default active) first, the other properties
// in the server's order, then requestedSecurityClasses when not empty.
func provisioningEntry(d *pyval.Dict) *pyval.Dict {
	out := pyval.NewDict()
	dsk, _ := d.GetStr("dsk")
	sec, _ := d.GetStr("securityClasses")
	status, ok := d.GetStr("status")
	if !ok {
		status = int64(0)
	}
	_ = out.Set("dsk", dsk)
	_ = out.Set("securityClasses", sec)
	_ = out.Set("status", status)
	for i := range d.Len() {
		k, v := d.At(i)
		switch k {
		case "dsk", "securityClasses", "requestedSecurityClasses", "status":
			continue
		}
		_ = out.Set(k, v)
	}
	if req, ok := d.GetStr("requestedSecurityClasses"); ok && pyval.Truthy(req) {
		_ = out.Set("requestedSecurityClasses", req)
	}
	return out
}

func (z *ZWaveJS) wsGetProvisioningEntries(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	entries, err := rt.client.GetProvisioningEntries(bg())
	if err != nil {
		return failed(c, msg.ID, err)
	}
	out := pyval.NewList()
	for _, raw := range entries {
		if d, ok := fromJSON(raw).(*pyval.Dict); ok {
			out.Items = append(out.Items, provisioningEntry(d))
		}
	}
	c.SendResult(msg.ID, out)
	return nil
}

// qrKeys are the leading keys of QRProvisioningInformation.to_dict.
var qrKeys = []string{"version", "securityClasses", "dsk", "status", "genericDeviceClass", "specificDeviceClass",
	"installerIconType", "manufacturerId", "productType", "productId", "applicationVersion"}

// qrInformation is QRProvisioningInformation.from_dict(...).to_dict().
func qrInformation(d *pyval.Dict) *pyval.Dict {
	out := pyval.NewDict()
	for _, k := range qrKeys {
		v, ok := d.GetStr(k)
		if !ok && k == "status" {
			v = int64(0)
		}
		_ = out.Set(k, v)
	}
	trailing := []string{"requestedSecurityClasses", "maxInclusionRequestInterval", "uuid", "supportedProtocols"}
	for i := range d.Len() {
		k, v := d.At(i)
		if s, _ := k.(string); slices.Contains(qrKeys, s) || slices.Contains(trailing, s) {
			continue
		}
		_ = out.Set(k, v)
	}
	if v, ok := d.GetStr("requestedSecurityClasses"); ok && pyval.Truthy(v) {
		_ = out.Set("requestedSecurityClasses", v)
	}
	for _, k := range trailing[1:] {
		if v, ok := d.GetStr(k); ok && v != nil {
			_ = out.Set(k, v)
		}
	}
	return out
}

func (z *ZWaveJS) wsParseQRCodeString(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	qr := msg.Str("qr_code_string")
	if !strings.HasPrefix(qr, "90") {
		// the client's ValueError, which HA does not handle
		return fmt.Errorf("QR code string must be at least %d characters long and start with `90`", minimumQRStringLength)
	}
	raw, err := rt.client.ParseQRCodeString(bg(), qr)
	if err != nil {
		return failed(c, msg.ID, err)
	}
	d, _ := fromJSON(raw).(*pyval.Dict)
	if d == nil {
		d = pyval.NewDict()
	}
	c.SendResult(msg.ID, qrInformation(d))
	return nil
}

func (z *ZWaveJS) wsTryParseDSK(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	dsk, err := rt.client.TryParseDSKFromQRCodeString(bg(), msg.Str("qr_code_string"))
	if err != nil {
		return failed(c, msg.ID, err)
	}
	var out any
	if dsk != nil {
		out = *dsk
	}
	c.SendResult(msg.ID, out)
	return nil
}

func (z *ZWaveJS) wsLookupDevice(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	var appVer *string
	if msg.Has("application_version") {
		s := msg.Str("application_version")
		appVer = &s
	}
	num := func(k string) int { n, _ := msg.Get(k).(int64); return int(n) }
	raw, err := rt.client.LookupDevice(bg(), num("manufacturer_id"), num("product_type"), num("product_id"), appVer)
	if err != nil {
		return failed(c, msg.ID, err)
	}
	if raw == nil {
		c.SendError(msg.ID, wsapi.ErrNotFound, "Device not found")
		return nil
	}
	c.SendResult(msg.ID, fromJSON(raw))
	return nil
}

func (z *ZWaveJS) wsSupportsFeature(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	feature, _ := msg.Get("feature").(int64)
	supported, err := rt.client.SupportsFeature(bg(), int(feature))
	if err != nil {
		return failed(c, msg.ID, err)
	}
	var out any
	if supported != nil {
		out = *supported
	}
	c.SendResult(msg.ID, pyval.DictOf("supported", out))
	return nil
}

// --- Routes and failed nodes ---

func (z *ZWaveJS) wsRemoveFailedNode(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	id := msg.ID
	unsub := rt.Driver().Controller.On("node removed", func(ev client.Event) {
		c.SendEvent(id, pyval.DictOf("event", "node removed", "node", pyval.DictOf("node_id", int64(ev.NodeID))))
	})
	c.Subscribe(id, unsub)
	if err := rt.client.RemoveFailedNode(bg(), node.NodeID); err != nil {
		return failed(c, id, err)
	}
	c.SendResult(id, nil)
	return nil
}

func (z *ZWaveJS) wsBeginRebuildingRoutes(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	res, err := rt.client.BeginRebuildingRoutes(bg())
	if err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, res)
	return nil
}

func rebuildStatusDict(m map[int]string) *pyval.Dict {
	ids := make([]int, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	d := pyval.NewDict()
	for _, id := range ids {
		_ = d.Set(int64(id), m[id])
	}
	return d
}

func (z *ZWaveJS) wsSubscribeRebuildRoutesProgress(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	ctrl := rt.Driver().Controller
	id := msg.ID
	forward := func(key string) client.EventHandler {
		return func(ev client.Event) {
			c.SendEvent(id, pyval.DictOf("event", ev.Type, "rebuild_routes_status", goToPyval(ev.Raw[key])))
		}
	}
	unsubs := []func(){
		ctrl.On("rebuild routes progress", forward("progress")),
		ctrl.On("rebuild routes done", forward("result")),
	}
	c.Subscribe(id, func() {
		for _, u := range unsubs {
			u()
		}
	})
	c.SendResult(id, nil)
	if p := ctrl.RebuildRoutesStatus(); len(p) > 0 {
		c.SendEvent(id, pyval.DictOf("event", "rebuild routes progress", "rebuild_routes_status", rebuildStatusDict(p)))
	}
	return nil
}

func (z *ZWaveJS) wsStopRebuildingRoutes(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	res, err := rt.client.StopRebuildingRoutes(bg())
	if err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, res)
	return nil
}

func (z *ZWaveJS) wsRebuildNodeRoutes(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	res, err := rt.client.RebuildNodeRoutes(bg(), node.NodeID)
	if err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, res)
	return nil
}

func (z *ZWaveJS) wsRefreshNodeCCValues(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	ccID, _ := msg.Get("command_class_id").(int64)
	if !client.KnownCommandClass(int(ccID)) {
		c.SendError(msg.ID, wsapi.ErrNotFound, fmt.Sprintf("Command class %d not found", ccID))
		return nil
	}
	// The Python client sends it without waiting for the result.
	nodeID := node.NodeID
	go func() { _ = rt.client.RefreshCCValues(bg(), nodeID, client.CommandClass(ccID)) }()
	c.SendResult(msg.ID, nil)
	return nil
}

// --- Configuration parameters ---

func (z *ZWaveJS) wsGetRawConfigParameter(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	prop, _ := msg.Get("property").(int64)
	v, err := rt.client.GetRawConfigParameterValue(bg(), node.NodeID, int(prop))
	if err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, pyval.DictOf("value", goToPyval(v)))
	return nil
}

// commandStatus values (CommandStatus).
const (
	commandStatusAccepted = "accepted"
	commandStatusQueued   = "queued"
)

func (z *ZWaveJS) wsSetRawConfigParameter(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	num := func(k string) int { n, _ := msg.Get(k).(int64); return int(n) }
	nodeID, value, prop, size, format := node.NodeID, num("value"), num("property"), num("value_size"), num("value_format")
	set := func() error {
		_, err := rt.client.SetRawConfigParameterValue(bg(), nodeID, value, prop, size, format)
		return err
	}
	// wait_for_result=None: a sleeping node's command is queued, not
	// waited for.
	if status, _ := node.GetStatus(); status == client.NodeStatusAsleep {
		go func() { _ = set() }()
		c.SendResult(msg.ID, pyval.DictOf("status", commandStatusQueued))
		return nil
	}
	if err := set(); err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, pyval.DictOf("status", commandStatusAccepted))
	return nil
}

func (z *ZWaveJS) wsSubscribeConfigParameterUpdates(c *wsapi.Conn, msg *wsapi.Msg) error {
	_, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	id := msg.ID
	unsub := node.On("value updated", func(ev client.Event) {
		v := ev.Value
		if v == nil || v.CommandClass != client.CCConfiguration {
			return
		}
		c.SendEvent(id, pyval.DictOf("id", v.ID, "value", goToPyval(v.Value)))
	})
	c.Subscribe(id, unsub)
	c.SendResult(id, nil)
	return nil
}

// --- Logs, data collection and config DB ---

// logConfigDict is dataclasses.asdict(LogConfig).
func logConfigDict(lc client.LogConfig) *pyval.Dict {
	var level any
	if lc.Level != "" {
		level = string(lc.Level)
	}
	return pyval.DictOf("enabled", lc.Enabled, "level", level, "log_to_file", lc.LogToFile,
		"filename", lc.Filename, "force_console", lc.ForceConsole)
}

// messageLines is _process_message: a message as its lines.
func messageLines(v any) *pyval.List {
	l := pyval.NewList()
	switch m := v.(type) {
	case []any:
		for _, s := range m {
			l.Items = append(l.Items, strings.TrimRight(pyval.Str(s), "\n"))
		}
	case nil:
	default:
		for s := range strings.SplitSeq(strings.ReplaceAll(pyval.Str(m), "\r\n", "\n"), "\n") {
			l.Items = append(l.Items, s)
		}
		if n := len(l.Items); n > 0 && l.Items[n-1] == "" {
			l.Items = l.Items[:n-1]
		}
	}
	return l
}

func (z *ZWaveJS) wsSubscribeLogUpdates(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	drv := rt.Driver()
	id := msg.ID
	unsubs := []func(){
		drv.On("logging", func(ev client.Event) {
			c.SendEvent(id, pyval.DictOf("type", "log_message", "log_message", pyval.DictOf(
				"timestamp", ev.Raw["timestamp"],
				"level", ev.Raw["level"],
				"primary_tags", ev.Raw["primaryTags"],
				"message", messageLines(ev.Raw["formattedMessage"]),
			)))
		}),
		drv.On("log config updated", func(client.Event) {
			c.SendEvent(id, pyval.DictOf("type", "log_config", "log_config", logConfigDict(drv.LogConfigSnapshot())))
		}),
	}
	c.Subscribe(id, func() {
		go func() { _ = rt.client.StopListeningLogs(bg()) }()
		for _, u := range unsubs {
			u()
		}
	})
	if err := rt.client.StartListeningLogs(bg()); err != nil {
		return failed(c, id, err)
	}
	c.SendResult(id, nil)
	return nil
}

func (z *ZWaveJS) wsUpdateLogConfig(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	cfg, _ := msg.Get("config").(*pyval.Dict)
	// LogConfig.to_dict: camelCase, unset keys left out
	out := map[string]any{}
	for _, k := range [][2]string{{"enabled", "enabled"}, {"level", "level"}, {"log_to_file", "logToFile"},
		{"filename", "filename"}, {"force_console", "forceConsole"}} {
		if v, ok := cfg.GetStr(k[0]); ok && v != nil {
			out[k[1]] = v
		}
	}
	if err := rt.client.UpdateLogConfig(bg(), out); err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, nil)
	return nil
}

func (z *ZWaveJS) wsGetLogConfig(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	c.SendResult(msg.ID, logConfigDict(rt.Driver().LogConfigSnapshot()))
	return nil
}

// applyDataCollection is async_enable_statistics/async_disable_statistics
// for the entry's data collection preference (nothing when unset).
func (rt *EntryRuntime) applyDataCollection(ctx context.Context, optedIn any) error {
	switch optedIn {
	case true:
		return rt.client.EnableStatistics(ctx, statisticsAppName, compat.HAVersion)
	case false:
		return rt.client.DisableStatistics(ctx)
	}
	return nil
}

func (z *ZWaveJS) wsUpdateDataCollectionPreference(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	optedIn, _ := msg.Get("opted_in").(bool)
	data := rt.entry.Data()
	if cur, _ := data.GetStr(confDataCollectionOptedIn); cur != optedIn && z.o.ConfigEntries != nil {
		next := data.Copy()
		_ = next.Set(confDataCollectionOptedIn, optedIn)
		if _, err := z.o.ConfigEntries.Update(rt.entry, configentries.Update{Data: next}); err != nil {
			return err
		}
	}
	if err := rt.applyDataCollection(bg(), optedIn); err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, nil)
	return nil
}

func (z *ZWaveJS) wsDataCollectionStatus(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	enabled, err := rt.client.IsStatisticsEnabled(bg())
	if err != nil {
		return failed(c, msg.ID, err)
	}
	optedIn, _ := rt.entry.Data().GetStr(confDataCollectionOptedIn)
	c.SendResult(msg.ID, pyval.DictOf("opted_in", optedIn, "enabled", enabled))
	return nil
}

func (z *ZWaveJS) wsCheckForConfigUpdates(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	available, version, err := rt.client.CheckForConfigUpdates(bg())
	if err != nil {
		return failed(c, msg.ID, err)
	}
	var v any
	if version != nil {
		v = *version
	}
	c.SendResult(msg.ID, pyval.DictOf("update_available", available, "new_version", v))
	return nil
}

func (z *ZWaveJS) wsInstallConfigUpdate(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	res, err := rt.client.InstallConfigUpdate(bg())
	if err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, res)
	return nil
}

// --- Firmware update status ---

func (z *ZWaveJS) wsAbortFirmwareUpdate(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	// The Python client sends it without waiting for the result.
	nodeID := node.NodeID
	go func() { _ = rt.client.AbortFirmwareUpdate(bg(), nodeID) }()
	c.SendResult(msg.ID, nil)
	return nil
}

func (z *ZWaveJS) wsIsNodeFirmwareUpdateInProgress(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	res, err := rt.client.IsFirmwareUpdateInProgress(bg(), node.NodeID)
	if err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, res)
	return nil
}

// firmwareProgressDict is _get_node_firmware_update_progress_dict (and the
// driver one, whose update is always one file).
func firmwareProgressDict(p map[string]any, driver bool) *pyval.Dict {
	cur, total := goToPyval(p["currentFile"]), goToPyval(p["totalFiles"])
	if driver {
		cur, total = int64(1), int64(1)
	}
	return pyval.DictOf("current_file", cur, "total_files", total,
		"sent_fragments", goToPyval(p["sentFragments"]), "total_fragments", goToPyval(p["totalFragments"]),
		"progress", goToPyval(p["progress"]))
}

func withEvent(event string, d *pyval.Dict) *pyval.Dict {
	out := pyval.DictOf("event", event)
	for i := range d.Len() {
		k, v := d.At(i)
		_ = out.Set(k, v)
	}
	return out
}

func (z *ZWaveJS) wsSubscribeFirmwareUpdateStatus(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	drv := rt.Driver()
	id := msg.ID
	isController := node.NodeID == drv.Controller.State.OwnNodeID
	progress := func(driver bool) client.EventHandler {
		return func(ev client.Event) {
			p, _ := ev.Raw["progress"].(map[string]any)
			c.SendEvent(id, withEvent(ev.Type, firmwareProgressDict(p, driver)))
		}
	}
	finished := func(driver bool) client.EventHandler {
		return func(ev client.Event) {
			r, _ := ev.Raw["result"].(map[string]any)
			d := pyval.DictOf("event", ev.Type, "status", goToPyval(r["status"]), "success", goToPyval(r["success"]))
			if !driver {
				_ = d.Set("wait_time", goToPyval(r["waitTime"]))
				_ = d.Set("reinterview", goToPyval(r["reInterview"]))
			}
			c.SendEvent(id, d)
		}
	}
	var unsubs []func()
	if isController {
		unsubs = []func(){drv.On("firmware update progress", progress(true)), drv.On("firmware update finished", finished(true))}
	} else {
		unsubs = []func(){node.On("firmware update progress", progress(false)), node.On("firmware update finished", finished(false))}
	}
	c.Subscribe(id, func() {
		for _, u := range unsubs {
			u()
		}
	})
	c.SendResult(id, nil)
	if isController {
		if p := drv.FirmwareProgress(); p != nil {
			c.SendEvent(id, withEvent("firmware update progress", firmwareProgressDict(p, true)))
		}
	} else if p := node.FirmwareProgress(); p != nil {
		c.SendEvent(id, withEvent("firmware update progress", firmwareProgressDict(p, false)))
	}
	return nil
}

func (z *ZWaveJS) wsGetNodeFirmwareUpdateCapabilities(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	caps, err := rt.client.GetFirmwareUpdateCapabilities(bg(), node.NodeID)
	if err != nil {
		return failed(c, msg.ID, err)
	}
	// NodeFirmwareUpdateCapabilities.to_dict; "unknown" is None
	upgradable, _ := caps["firmwareUpgradable"].(bool)
	out := pyval.DictOf("firmware_upgradable", upgradable)
	if upgradable {
		unknown := func(k string) any {
			if v, ok := caps[k]; ok && v != "unknown" {
				return v
			}
			return nil
		}
		_ = out.Set("firmware_targets", goToPyval(caps["firmwareTargets"]))
		_ = out.Set("continues_to_function", unknown("continuesToFunction"))
		_ = out.Set("supports_activation", unknown("supportsActivation"))
	}
	c.SendResult(msg.ID, out)
	return nil
}

func (z *ZWaveJS) wsIsAnyOTAFirmwareUpdateInProgress(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	res, err := rt.client.IsAnyOTAFirmwareUpdateInProgress(bg())
	if err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, res)
	return nil
}
