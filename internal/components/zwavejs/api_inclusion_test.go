package zwavejs

import (
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// TestAdminWSAddNode follows HA's test_add_node: the inclusion events, the
// node's interview events, the device registered for it and the
// begin_inclusion options.
func TestAdminWSAddNode(t *testing.T) {
	a := newAdminWS(t)
	entry := a.env.entryID

	var opts []any
	a.handle(map[string]any{"controller.begin_inclusion": func(req map[string]any) any {
		opts = append(opts, req["options"])
		return map[string]any{"success": true}
	}})

	id := a.send("zwave_js/add_node", "entry_id", entry, "inclusion_strategy", 0)
	if m := a.recv(id); m["success"] != true || m["result"] != true {
		t.Fatalf("add_node: %v", m)
	}
	jsonEq(t, "default options", opts[0], `{"strategy":0}`)

	news := a.send("zwave_js/subscribe_new_devices", "entry_id", entry)
	a.recv(news)

	fs := a.env.fs
	fs.sendEvent(map[string]any{"source": "controller", "event": "inclusion started", "strategy": 2})
	jsonEq(t, "inclusion started", a.recv(id)["event"], `{"event":"inclusion started"}`)
	fs.sendEvent(map[string]any{"source": "controller", "event": "node found", "node": map[string]any{"nodeId": 67}})
	jsonEq(t, "node found", a.recv(id)["event"], `{"event":"node found","node":{"node_id":67}}`)
	fs.sendEvent(map[string]any{"source": "controller", "event": "grant security classes",
		"requested": map[string]any{"securityClasses": []int{0, 1, 2, 7}, "clientSideAuth": false}})
	jsonEq(t, "grant", a.recv(id)["event"], `{"event":"grant security classes","requested_grant":{"securityClasses":[0,1,2,7],"clientSideAuth":false}}`)
	fs.sendEvent(map[string]any{"source": "controller", "event": "validate dsk and enter pin", "dsk": "test"})
	jsonEq(t, "dsk", a.recv(id)["event"], `{"event":"validate dsk and enter pin","dsk":"test"}`)

	// node added: the device is registered when the node is added, before
	// its interview.
	fs.sendEvent(map[string]any{"source": "controller", "event": "node added",
		"node":   map[string]any{"nodeId": 67, "status": 0, "ready": false, "isSecure": true},
		"result": map[string]any{"lowSecurity": false}})
	var gotAdded, gotDevice bool
	for range 2 {
		ev, _ := a.recv(id)["event"].(map[string]any)
		switch ev["event"] {
		case "node added":
			gotAdded = true
			jsonEq(t, "node added", ev, `{"event":"node added","node":{"node_id":67,"status":0,"ready":false,"low_security":false,"low_security_reason":null}}`)
		case "device registered":
			gotDevice = true
			dev, _ := ev["device"].(map[string]any)
			if dev["name"] != "Node 67" || dev["id"] == "" {
				t.Errorf("device registered %v", ev)
			}
		default:
			t.Fatalf("unexpected event %v", ev)
		}
	}
	if !gotAdded || !gotDevice {
		t.Fatalf("node added %v, device registered %v", gotAdded, gotDevice)
	}
	if ev, _ := a.recv(news)["event"].(map[string]any); ev["event"] != "device registered" {
		t.Errorf("subscribe_new_devices event %v", ev)
	}

	fs.sendEvent(map[string]any{"source": "node", "event": "interview started", "nodeId": 67})
	jsonEq(t, "interview started", a.recv(id)["event"], `{"event":"interview started"}`)
	fs.sendEvent(map[string]any{"source": "node", "event": "interview stage completed", "stageName": "NodeInfo", "nodeId": 67})
	jsonEq(t, "stage", a.recv(id)["event"], `{"event":"interview stage completed","stage":"NodeInfo"}`)
	fs.sendEvent(map[string]any{"source": "node", "event": "interview progress", "nodeId": 67,
		"stage": "CommandClasses", "progress": 42.5, "endpoint": 0, "commandClass": 112})
	jsonEq(t, "progress", a.recv(id)["event"], `{"event":"interview progress","stage":"CommandClasses","progress":42.5}`)
	fs.sendEvent(map[string]any{"source": "node", "event": "interview completed", "nodeId": 67})
	jsonEq(t, "completed", a.recv(id)["event"], `{"event":"interview completed"}`)

	// S2 options.
	a.call("zwave_js/add_node", "entry_id", entry, "inclusion_strategy", 4,
		"planned_provisioning_entry", pyval.DictOf("dsk", "test", "securityClasses", pyval.NewList(int64(0))))
	jsonEq(t, "planned", opts[1], `{"strategy":4,"provisioning":{"dsk":"test","securityClasses":[0],"status":0}}`)
	qr := func(version int64, extra ...any) *pyval.Dict {
		d := pyval.DictOf("version", version, "securityClasses", pyval.NewList(int64(0)), "dsk", "test",
			"genericDeviceClass", int64(1), "specificDeviceClass", int64(1), "installerIconType", int64(1),
			"manufacturerId", int64(1), "productType", int64(1), "productId", int64(1), "applicationVersion", "test")
		for i := 0; i < len(extra); i += 2 {
			_ = d.Set(extra[i], extra[i+1])
		}
		return d
	}
	a.call("zwave_js/add_node", "entry_id", entry, "inclusion_strategy", 4,
		"qr_provisioning_information", qr(0, "status", int64(1), "requestedSecurityClasses", pyval.NewList(int64(0))))
	jsonEq(t, "qr info", opts[2], `{"strategy":4,"provisioning":{"version":0,"securityClasses":[0],"dsk":"test","status":1,
		"genericDeviceClass":1,"specificDeviceClass":1,"installerIconType":1,"manufacturerId":1,"productType":1,"productId":1,
		"applicationVersion":"test","requestedSecurityClasses":[0]}}`)
	qrString := "90" + strings.Repeat("test", 13)
	a.call("zwave_js/add_node", "entry_id", entry, "inclusion_strategy", 4, "qr_code_string", qrString)
	jsonEq(t, "qr string", opts[3], `{"strategy":4,"provisioning":"`+qrString+`"}`)
	a.call("zwave_js/add_node", "entry_id", entry, "inclusion_strategy", 4, "dsk", "test_dsk")
	jsonEq(t, "dsk option", opts[4], `{"strategy":4,"dsk":"test_dsk"}`)

	// Invalid combinations fail without a command.
	for _, kv := range [][]any{
		{"inclusion_strategy", 4, "qr_provisioning_information", qr(1)},
		{"inclusion_strategy", 3, "qr_provisioning_information", qr(1)},
		{"inclusion_strategy", 0, "qr_code_string", qrString},
		{"inclusion_strategy", 1},
		{"dsk", "a", "qr_code_string", qrString},
	} {
		if code, _ := a.callErr("zwave_js/add_node", append([]any{"entry_id", entry}, kv...)...); code != "invalid_format" {
			t.Errorf("add_node %v: %s", kv, code)
		}
	}
	if len(opts) != 5 {
		t.Errorf("begin_inclusion sent %d times, want 5", len(opts))
	}

	// A failed command.
	zcode := 1
	a.handle(map[string]any{"controller.begin_inclusion": fakeFailure{code: "zwave_error", message: "error message", zwaveCode: &zcode}})
	if code, msg := a.callErr("zwave_js/add_node", "entry_id", entry); code != "zwave_error" || msg != "zwave_error: Z-Wave error 1 - error message" {
		t.Errorf("failed add_node: %s %q", code, msg)
	}

	// Inclusion already in progress: no command, the nodes not yet ready
	// are replayed.
	fs.sendEvent(map[string]any{"source": "controller", "event": "inclusion state changed", "state": 1})
	waitFor(t, func() bool { return a.env.z.Runtime(entry).Driver().Controller.InclusionStateSnapshot() == 1 })
	id = a.send("zwave_js/add_node", "entry_id", entry)
	if m := a.recv(id); m["success"] != true || m["result"] != true {
		t.Fatalf("add_node in progress: %v", m)
	}
	ev, _ := a.recv(id)["event"].(map[string]any)
	node, _ := ev["node"].(map[string]any)
	if ev["event"] != "node added" || node["node_id"] != float64(67) || node["low_security"] != false {
		t.Errorf("replayed node %v", ev)
	}
}

func TestAdminWSInclusionCommands(t *testing.T) {
	a := newAdminWS(t)
	entry := a.env.entryID
	reqs := map[string]map[string]any{}
	rec := func(cmd string, res any) func(map[string]any) any {
		return func(req map[string]any) any { reqs[cmd] = req; return res }
	}
	a.handle(map[string]any{
		"controller.grant_security_classes":     rec("grant", map[string]any{}),
		"controller.validate_dsk_and_enter_pin": rec("pin", map[string]any{}),
		"controller.stop_inclusion":             map[string]any{"success": true},
		"controller.stop_exclusion":             map[string]any{"success": true},
		"controller.cancel_secure_bootstrap_s2": map[string]any{},
		"controller.begin_exclusion":            rec("exclude", map[string]any{"success": true}),
	})

	a.call("zwave_js/grant_security_classes", "entry_id", entry, "securityClasses", pyval.NewList(int64(0)), "clientSideAuth", false)
	jsonEq(t, "grant", reqs["grant"]["inclusionGrant"], `{"securityClasses":[0],"clientSideAuth":false}`)
	if code, _ := a.callErr("zwave_js/grant_security_classes", "entry_id", entry, "securityClasses", pyval.NewList(int64(5))); code != "invalid_format" {
		t.Errorf("security class 5: %s", code)
	}
	a.call("zwave_js/validate_dsk_and_enter_pin", "entry_id", entry, "pin", "test")
	if reqs["pin"]["pin"] != "test" {
		t.Errorf("pin request %v", reqs["pin"])
	}
	if a.call("zwave_js/stop_inclusion", "entry_id", entry) != true || a.call("zwave_js/stop_exclusion", "entry_id", entry) != true {
		t.Error("stop inclusion/exclusion not true")
	}
	a.call("zwave_js/cancel_secure_bootstrap_s2", "entry_id", entry)

	// subscribe_s2_inclusion grants what is requested and forwards the DSK.
	id := a.send("zwave_js/subscribe_s2_inclusion", "entry_id", entry)
	a.recv(id)
	delete(reqs, "grant")
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "grant security classes",
		"requested": map[string]any{"securityClasses": []int{1, 7}, "clientSideAuth": true}})
	waitFor(t, func() bool { a.env.fs.mu.Lock(); defer a.env.fs.mu.Unlock(); return reqs["grant"] != nil })
	jsonEq(t, "auto grant", reqs["grant"]["inclusionGrant"], `{"securityClasses":[1,7],"clientSideAuth":true}`)
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "validate dsk and enter pin", "dsk": "1-2"})
	jsonEq(t, "s2 dsk", a.recv(id)["event"], `{"event":"validate dsk and enter pin","dsk":"1-2"}`)

	// remove_node: the strategy, the exclusion events, the removed node
	// and its device.
	id = a.send("zwave_js/remove_node", "entry_id", entry)
	if m := a.recv(id); m["result"] != true {
		t.Fatalf("remove_node: %v", m)
	}
	if _, ok := reqs["exclude"]["options"]; ok {
		t.Errorf("begin_exclusion without strategy sent options: %v", reqs["exclude"])
	}
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "exclusion started"})
	jsonEq(t, "exclusion started", a.recv(id)["event"], `{"event":"exclusion started"}`)
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "node removed", "node": map[string]any{"nodeId": 3}, "reason": 0})
	jsonEq(t, "node removed", a.recv(id)["event"], `{"event":"node removed","node":{"node_id":3,"reason":0}}`)
	waitFor(t, func() bool { return a.env.reg.Devices.Get(a.env.node3ID) == nil })

	a.call("zwave_js/remove_node", "entry_id", entry, "strategy", 0)
	jsonEq(t, "exclude only", reqs["exclude"]["options"], `{"strategy":0}`)
	if code, _ := a.callErr("zwave_js/remove_node", "entry_id", entry, "strategy", 3); code != "invalid_format" {
		t.Errorf("strategy 3: %s", code)
	}
}

// TestAdminWSSmartStart follows HA's test_provision_smart_start_node and
// test_unprovision_smart_start_node, then includes the provisioned node.
func TestAdminWSSmartStart(t *testing.T) {
	a := newAdminWS(t)
	entry := a.env.entryID
	var sent []map[string]any
	var provEntry any
	rec := func(res any) func(map[string]any) any {
		return func(req map[string]any) any { sent = append(sent, req); return res }
	}
	a.handle(map[string]any{
		"controller.provision_smart_start_node":   rec(map[string]any{}),
		"controller.unprovision_smart_start_node": rec(map[string]any{}),
		"config_manager.lookup_device":            rec(map[string]any{"config": map[string]any{"manufacturer": "Acme", "label": "ZS1"}}),
		"controller.get_provisioning_entry": func(req map[string]any) any {
			sent = append(sent, req)
			if provEntry == nil {
				return map[string]any{}
			}
			return map[string]any{"entry": provEntry}
		},
	})
	qrInfo := func(version int64) *pyval.Dict {
		return pyval.DictOf("version", version, "securityClasses", pyval.NewList(int64(0)), "dsk", "test",
			"genericDeviceClass", int64(1), "specificDeviceClass", int64(1), "installerIconType", int64(1),
			"manufacturerId", int64(1), "productType", int64(1), "productId", int64(1), "applicationVersion", "test",
			"name", "test")
	}

	if res := a.call("zwave_js/provision_smart_start_node", "entry_id", entry, "qr_provisioning_information", qrInfo(1)); res != nil {
		t.Errorf("provision without a name = %v", res)
	}
	jsonEq(t, "provision", sent[0], `{"command":"controller.provision_smart_start_node","messageId":"`+sent[0]["messageId"].(string)+`",
		"entry":{"dsk":"test","securityClasses":[0],"status":0,"name":"test"}}`)

	// With a name and an area: a device for the DSK, named after the
	// device database.
	sent = nil
	devID, _ := a.call("zwave_js/provision_smart_start_node", "entry_id", entry, "qr_provisioning_information", qrInfo(1),
		"protocol", 1, "device_name", "test_name", "area_id", "test_area").(string)
	dev := a.env.reg.Devices.GetDeviceByIdentifier([2]string{Domain, "provision_test"}, entry)
	if dev == nil || dev.ID != devID || *dev.Name != "test_name" || dev.AreaID == nil || *dev.AreaID != "test_area" ||
		*dev.Manufacturer != "Acme" || *dev.Model != "ZS1" || dev.ViaDeviceID == nil {
		t.Fatalf("provisioned device %+v (result %q)", dev, devID)
	}
	if sent[0]["command"] != "config_manager.lookup_device" || sent[0]["manufacturerId"] != float64(1) {
		t.Errorf("lookup request %v", sent[0])
	}
	jsonEq(t, "provision with device", sent[1]["entry"], `{"dsk":"test","securityClasses":[0],"status":0,"name":"test","device_id":"`+devID+`","protocol":1}`)

	if code, msg := a.callErr("zwave_js/provision_smart_start_node", "entry_id", entry, "qr_provisioning_information", qrInfo(0)); code != "invalid_format" ||
		msg != "QR code version S2 is not supported for this command" {
		t.Errorf("S2 QR: %s %s", code, msg)
	}

	// unprovision: by node id or DSK, at least one of them.
	sent = nil
	a.call("zwave_js/unprovision_smart_start_node", "entry_id", entry, "node_id", 1)
	jsonEq(t, "unprovision by node", []any{sent[0]["dskOrNodeId"], sent[1]["command"], sent[1]["dskOrNodeId"]},
		`[1,"controller.unprovision_smart_start_node",1]`)
	m := a.recv(a.send("zwave_js/unprovision_smart_start_node", "entry_id", entry))
	jsonEq(t, "unprovision without input", m["error"], `{"code":"invalid_format","message":null}`)

	// The node included for the provisioning entry adopts the device.
	provEntry = map[string]any{"dsk": "test", "securityClasses": []int{0}, "device_id": devID}
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "node added",
		"node": map[string]any{"nodeId": 9, "status": 0, "ready": false}, "result": map[string]any{}})
	waitFor(t, func() bool {
		d := a.env.reg.Devices.Get(devID)
		return d != nil && hasIdentifier(d.Identifiers, GetDeviceIdentifier(3735928559, 9))
	})
	if d := a.env.reg.Devices.Get(devID); hasIdentifier(d.Identifiers, [2]string{Domain, "provision_test"}) {
		t.Errorf("adopted device keeps the DSK identifier: %v", d.Identifiers)
	}

	// unprovision removes a device only it claims.
	ghost, err := a.env.reg.Devices.GetOrCreate(entry, registry.DeviceInfo{Identifiers: [][2]string{{Domain, "provision_other"}}})
	if err != nil {
		t.Fatal(err)
	}
	provEntry = map[string]any{"dsk": "other", "securityClasses": []int{0}, "device_id": ghost.ID}
	a.call("zwave_js/unprovision_smart_start_node", "entry_id", entry, "dsk", "other")
	if a.env.reg.Devices.Get(ghost.ID) != nil {
		t.Error("unprovisioned device not removed")
	}
}

// TestAdminWSReplaceFailedNode follows HA's test_replace_failed_node.
func TestAdminWSReplaceFailedNode(t *testing.T) {
	a := newAdminWS(t)
	var req map[string]any
	a.handle(map[string]any{"controller.replace_failed_node": func(r map[string]any) any { req = r; return map[string]any{"success": true} }})

	id := a.send("zwave_js/replace_failed_node", "device_id", a.env.node3ID)
	if m := a.recv(id); m["result"] != true {
		t.Fatalf("replace_failed_node: %v", m)
	}
	jsonEq(t, "request", []any{req["nodeId"], req["options"]}, `[3,{"strategy":0}]`)

	fs := a.env.fs
	fs.sendEvent(map[string]any{"source": "controller", "event": "inclusion started", "strategy": 2})
	jsonEq(t, "inclusion started", a.recv(id)["event"], `{"event":"inclusion started"}`)
	fs.sendEvent(map[string]any{"source": "controller", "event": "node removed", "node": map[string]any{"nodeId": 3}, "reason": 4})
	jsonEq(t, "node removed", a.recv(id)["event"], `{"event":"node removed","node":{"node_id":3}}`)
	fs.sendEvent(map[string]any{"source": "controller", "event": "node added",
		"node": map[string]any{"nodeId": 3, "status": 0, "ready": false}, "result": map[string]any{}})
	for range 2 {
		ev, _ := a.recv(id)["event"].(map[string]any)
		if ev["event"] == "node added" {
			jsonEq(t, "node added", ev, `{"event":"node added","node":{"node_id":3,"status":0,"ready":false}}`)
		} else if ev["event"] != "device registered" {
			t.Errorf("unexpected event %v", ev)
		}
	}
	fs.sendEvent(map[string]any{"source": "node", "event": "interview completed", "nodeId": 3})
	jsonEq(t, "interview completed", a.recv(id)["event"], `{"event":"interview completed"}`)

	// A SmartStart QR code is accepted (no check), a provisioning option
	// needs S2.
	qr := "90" + strings.Repeat("test", 13)
	if code, _ := a.callErr("zwave_js/replace_failed_node", "device_id", a.env.node2ID, "qr_code_string", qr); code != "invalid_format" {
		t.Errorf("QR without S2: %s", code)
	}
	a.call("zwave_js/replace_failed_node", "device_id", a.env.node2ID, "inclusion_strategy", 4, "qr_code_string", qr)
	jsonEq(t, "qr request", req["options"], `{"strategy":4,"provisioning":"`+qr+`"}`)
}
