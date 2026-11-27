package zwavejs

import (
	"encoding/json"
	"slices"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// SmartStart provisioning and failed node replacement of HA's zwave_js
// WebSocket API (api.py), and the adoption of a pre-provisioned device by
// its node (async_check_pre_provisioned_device).

// qrCodeVersionS2 is QRCodeVersion.S2.
const qrCodeVersionS2 = 0

// qrKnownKeys are the keys QRProvisioningInformation.from_dict keeps out of
// additional_properties.
var qrKnownKeys = []string{"version", "securityClasses", "requestedSecurityClasses", "dsk", "genericDeviceClass",
	"specificDeviceClass", "installerIconType", "manufacturerId", "productType", "productId", "applicationVersion",
	"maxInclusionRequestInterval", "uuid", "supportedProtocols", "status"}

func (z *ZWaveJS) registerSmartStartWS(reg func(typ string, admin bool, h wsapi.Handler, fields ...schema.Field)) {
	replace := append([]schema.Field{deviceIDField, inclusionStrategyField,
		schema.F(schema.Optional("force_security"), schema.Bool)}, provisioningFields...)
	reg("zwave_js/replace_failed_node", true, z.wsReplaceFailedNode, replace...)
	reg("zwave_js/provision_smart_start_node", true, z.wsProvisionSmartStartNode, entryIDField,
		schema.F(schema.Required("qr_provisioning_information"), qrProvisioningInformationSchema),
		schema.F(schema.Optional("protocol"), protocolsEnum),
		schema.F(schema.Optional("device_name"), schema.Str),
		schema.F(schema.Optional("area_id"), schema.Str))
	reg("zwave_js/unprovision_smart_start_node", true, z.wsUnprovisionSmartStartNode, entryIDField,
		schema.F(schema.Exclusive("dsk", "input"), schema.Str),
		schema.F(schema.Exclusive("node_id", "input"), schema.Int))
}

// provisionIdentifier is the device identifier of a pre-provisioned device.
func provisionIdentifier(dsk string) [2]string { return [2]string{Domain, "provision_" + dsk} }

// --- replace_failed_node ---

func (z *ZWaveJS) wsReplaceFailedNode(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	ctrl := rt.Driver().Controller
	id := msg.ID
	fw := eventForwarder{c, id}
	subs := &unsubs{}
	c.Subscribe(id, subs.cancel)
	subs.add(z.inclusionListeners(ctrl, fw)...)
	subs.add(
		ctrl.On("node removed", func(ev client.Event) {
			c.SendEvent(id, pyval.DictOf("event", "node removed", "node", pyval.DictOf("node_id", int64(ev.NodeID))))
		}),
		ctrl.On("node added", func(ev client.Event) {
			n := ev.Node
			if n == nil {
				return
			}
			subs.add(fw.interview(n)...)
			c.SendEvent(id, pyval.DictOf("event", "node added", "node", pyval.DictOf(
				"node_id", int64(n.NodeID),
				"status", int64(n.Status),
				"ready", n.Ready,
			)))
		}),
	)
	options, err := inclusionOptions(msg, true)
	if err != nil {
		c.Unsubscribe(id)
		c.SendError(id, wsapi.ErrInvalidFormat, err.Error())
		return nil
	}
	res, err := rt.client.ReplaceFailedNode(bg(), node.NodeID, options)
	if err != nil {
		return failed(c, id, err)
	}
	c.SendResult(id, res)
	return nil
}

// --- provision_smart_start_node ---

func (z *ZWaveJS) wsProvisionSmartStartNode(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	qr, _ := msg.Get("qr_provisioning_information").(*pyval.Dict)
	if v, _ := qr.GetStr("version"); v == int64(qrCodeVersionS2) {
		c.SendError(msg.ID, wsapi.ErrInvalidFormat, "QR code version S2 is not supported for this command")
		return nil
	}
	dsk, _ := qr.GetStr("dsk")
	additional := pyval.NewDict()
	for i := range qr.Len() {
		k, v := qr.At(i)
		if s, _ := k.(string); !slices.Contains(qrKnownKeys, s) {
			_ = additional.Set(k, v)
		}
	}

	var device *registry.DeviceEntry
	if name := msg.Str("device_name"); name != "" && z.o.Registries != nil {
		info := registry.DeviceInfo{
			Identifiers: [][2]string{provisionIdentifier(pyval.Str(dsk))},
			Name:        registry.Str(name),
		}
		num := func(k string) int { n, _ := qr.GetStr(k); i, _ := n.(int64); return int(i) }
		cfg, err := rt.client.LookupDevice(bg(), num("manufacturerId"), num("productType"), num("productId"), nil)
		if err != nil {
			return failed(c, msg.ID, err)
		}
		if cfg != nil {
			var dc struct {
				Manufacturer *string `json:"manufacturer"`
				Label        *string `json:"label"`
			}
			_ = json.Unmarshal(cfg, &dc)
			info.Manufacturer = registry.Set(dc.Manufacturer)
			info.Model = registry.Set(dc.Label)
		}
		devReg := z.o.Registries.Devices
		if own := rt.Driver().Controller.OwnNode(); own != nil {
			if ctrlDev := devReg.GetDeviceByIdentifier(GetDeviceIdentifier(rt.Driver().Controller.State.HomeID, own.NodeID), rt.entry.EntryID); ctrlDev != nil {
				info.ViaDeviceID = registry.Str(ctrlDev.ID)
			}
		}
		if device, err = devReg.GetOrCreate(rt.entry.EntryID, info); err != nil {
			return err
		}
		var area *string
		if a, ok := msg.Get("area_id").(string); ok {
			area = &a
		}
		if device, err = devReg.UpdateDevice(device.ID, registry.DeviceUpdate{
			AreaID: registry.Set(area), NameByUser: registry.Str(name),
		}); err != nil {
			return err
		}
		_ = additional.Set("device_id", device.ID)
	}

	// ProvisioningEntry(dsk, security_classes, requested_security_classes,
	// protocol, additional_properties).to_dict()
	entry := pyval.DictOf("dsk", dsk, "securityClasses", must(qr.GetStr("securityClasses")), "status", int64(0))
	for i := range additional.Len() {
		k, v := additional.At(i)
		_ = entry.Set(k, v)
	}
	if req, ok := qr.GetStr("requestedSecurityClasses"); ok && pyval.Truthy(req) {
		_ = entry.Set("requestedSecurityClasses", req)
	}
	if p, ok := msg.Data.GetStr("protocol"); ok {
		_ = entry.Set("protocol", p)
	}
	m, _ := pyvalToGo(entry).(map[string]any)
	if err := rt.client.ProvisionSmartStartNode(bg(), m); err != nil {
		return failed(c, msg.ID, err)
	}
	if device != nil {
		c.SendResult(msg.ID, device.ID)
	} else {
		c.SendResult(msg.ID, nil)
	}
	return nil
}

// must drops the presence flag of a dict lookup.
func must(v any, _ bool) any { return v }

// --- unprovision_smart_start_node ---

func (z *ZWaveJS) wsUnprovisionSmartStartNode(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	if !msg.Has("dsk") && !msg.Has("node_id") {
		// probatio.AtLeastOne's Invalid has no message (args[0] is None).
		e := wsapi.ErrorMessage(msg.ID, wsapi.ErrInvalidFormat, "", nil)
		if ed, ok := e.GetStr("error"); ok {
			_ = ed.(*pyval.Dict).Set("message", nil)
		}
		c.Send(e)
		return nil
	}
	// dsk_or_node_id = msg.get(DSK) or msg[NODE_ID]
	var dskOrNodeID any
	if d := msg.Str("dsk"); d != "" {
		dskOrNodeID = d
	} else if n, ok := msg.Get("node_id").(int64); ok {
		dskOrNodeID = int(n)
	} else {
		dskOrNodeID = msg.Get("node_id")
	}
	raw, err := rt.client.GetProvisioningEntry(bg(), dskOrNodeID)
	if err != nil {
		return failed(c, msg.ID, err)
	}
	if devID, dsk := provisionedDeviceOf(raw); devID != "" && z.o.Registries != nil {
		devReg := z.o.Registries.Devices
		// Only remove the device if nothing else has claimed it.
		if dev := devReg.Get(devID); dev != nil && len(dev.Identifiers) == 1 && dev.Identifiers[0] == provisionIdentifier(dsk) {
			_ = devReg.RemoveDevice(devID)
		}
	}
	if err := rt.client.UnprovisionSmartStartNode(bg(), dskOrNodeID); err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, nil)
	return nil
}

// provisionedDeviceOf is a provisioning entry's device_id property and dsk
// ("" when there is none).
func provisionedDeviceOf(raw json.RawMessage) (deviceID, dsk string) {
	if raw == nil {
		return "", ""
	}
	var e struct {
		DSK      string `json:"dsk"`
		DeviceID any    `json:"device_id"`
	}
	if json.Unmarshal(raw, &e) != nil {
		return "", ""
	}
	id, _ := e.DeviceID.(string)
	return id, e.DSK
}

// --- Pre-provisioned devices ---

// adoptPreProvisionedDevice is async_check_pre_provisioned_device: when the
// node's provisioning entry names a pre-provisioned device, that device
// takes the node's identifiers (or is removed when the node already has a
// device).
//
// shortcut: only nodes added while hago runs are checked; HA also checks
// every node at setup (a round trip per node).
func (r *EntryRuntime) adoptPreProvisionedDevice(node *client.Node) {
	if r.z.o.Registries == nil {
		return
	}
	raw, err := r.client.GetProvisioningEntry(bg(), node.NodeID)
	if err != nil {
		return
	}
	devID, dsk := provisionedDeviceOf(raw)
	if devID == "" {
		return
	}
	devReg := r.z.o.Registries.Devices
	pre := devReg.Get(devID)
	dskID := provisionIdentifier(dsk)
	if pre == nil || !hasIdentifier(pre.Identifiers, dskID) {
		return
	}
	homeID := r.driver.Controller.State.HomeID
	nodeID := GetDeviceIdentifier(homeID, node.NodeID)
	extID, hasExt := GetDeviceIdentifierExt(homeID, node)
	ids := append(removeIdentifier(pre.Identifiers, dskID), nodeID)
	if hasExt {
		ids = append(ids, extID)
	}
	if devReg.GetDeviceByIdentifier(nodeID, r.entry.EntryID) != nil ||
		(hasExt && devReg.GetDeviceByIdentifier(extID, r.entry.EntryID) != nil) {
		_ = devReg.RemoveDevice(pre.ID)
		return
	}
	_, _ = devReg.UpdateDevice(pre.ID, registry.DeviceUpdate{NewIdentifiers: registry.Set(ids)})
}
