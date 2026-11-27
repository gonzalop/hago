package zwavejs

import (
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

// adminWS is a WebSocket connection to the zwave_js API whose messages
// are routed by id.
type adminWS struct {
	t    *testing.T
	env  *stage8fTestEnv
	conn *wsapi.Conn
	mu   sync.Mutex
	byID map[int64]chan map[string]any
	next int64
	// raw is the last raw result frame of each id.
	raw map[int64][]byte
}

func newAdminWS(t *testing.T) *adminWS {
	t.Helper()
	var ws *wsapi.API
	var am *auth.Manager
	a := &adminWS{t: t, byID: map[int64]chan map[string]any{}, raw: map[int64][]byte{}}
	a.env = setupStage8fTestEnv(t, func(o *Options) {
		var err error
		if am, err = auth.New(o.Hass, auth.Options{}); err != nil {
			t.Fatal(err)
		}
		srv := httpapi.NewServer(o.Hass, &httpapi.ServerConfig{}, httpapi.Options{})
		if ws, err = wsapi.Setup(o.Hass, wsapi.Options{Auth: am, HTTP: srv}); err != nil {
			t.Fatal(err)
		}
		o.WS = ws
	})
	admin, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.conn = ws.LocalConn(admin, func(b []byte) {
		var m map[string]any
		if json.Unmarshal(b, &m) != nil {
			return
		}
		id, _ := m["id"].(float64)
		if m["type"] == "result" {
			a.mu.Lock()
			a.raw[int64(id)] = b
			a.mu.Unlock()
		}
		a.ch(int64(id)) <- m
	})
	t.Cleanup(a.conn.CancelSubscriptions)
	return a
}

func (a *adminWS) ch(id int64) chan map[string]any {
	a.mu.Lock()
	defer a.mu.Unlock()
	c, ok := a.byID[id]
	if !ok {
		c = make(chan map[string]any, 16)
		a.byID[id] = c
	}
	return c
}

// send sends a command and returns its id.
func (a *adminWS) send(typ string, kv ...any) int64 {
	a.next++
	for i, v := range kv {
		if n, ok := v.(int); ok {
			kv[i] = int64(n) // as the WebSocket JSON decodes
		}
	}
	d := pyval.DictOf(kv...)
	_ = d.Set("type", typ)
	_ = d.Set("id", a.next)
	a.conn.Handle(d)
	return a.next
}

// recv returns the next message for id.
func (a *adminWS) recv(id int64) map[string]any {
	a.t.Helper()
	select {
	case m := <-a.ch(id):
		return m
	case <-time.After(3 * time.Second):
		a.t.Fatalf("no message for id %d", id)
		return nil
	}
}

// rawResult is the result of id as sent, keeping key order.
func (a *adminWS) rawResult(id int64) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	var frame struct {
		Result json.RawMessage `json:"result"`
	}
	_ = json.Unmarshal(a.raw[id], &frame)
	return string(frame.Result)
}

// call sends a command and returns its result, failing on an error.
func (a *adminWS) call(typ string, kv ...any) any {
	a.t.Helper()
	m := a.recv(a.send(typ, kv...))
	if m["success"] != true {
		a.t.Fatalf("%s failed: %v", typ, m)
	}
	return m["result"]
}

// callErr sends a command and returns its error code and message.
func (a *adminWS) callErr(typ string, kv ...any) (string, string) {
	a.t.Helper()
	m := a.recv(a.send(typ, kv...))
	if m["success"] != false {
		a.t.Fatalf("%s succeeded: %v", typ, m)
	}
	e, _ := m["error"].(map[string]any)
	code, _ := e["code"].(string)
	msg, _ := e["message"].(string)
	return code, msg
}

// handle answers the commands in replies (a func(req) result, a fakeFailure
// or a plain result); others get the default answer.
func (a *adminWS) handle(replies map[string]any) {
	a.env.fs.mu.Lock()
	defer a.env.fs.mu.Unlock()
	a.env.fs.customHandler = func(cmd string, req map[string]any) (any, bool) {
		r, ok := replies[cmd]
		if !ok {
			return nil, false
		}
		if fn, isFn := r.(func(map[string]any) any); isFn {
			return fn(req), true
		}
		return r, true
	}
}

func jsonEq(t *testing.T, label string, got any, want string) {
	t.Helper()
	var w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: bad want: %v", label, err)
	}
	gb, _ := json.Marshal(got)
	var g any
	_ = json.Unmarshal(gb, &g)
	if !reflect.DeepEqual(g, w) {
		t.Errorf("%s = %s, want %s", label, gb, want)
	}
}

func TestAdminWSNetworkInfo(t *testing.T) {
	a := newAdminWS(t)
	entry := a.env.entryID

	// network_neighbors: RF off, each node's neighbors, RF back on.
	var rf []any
	a.handle(map[string]any{
		"controller.toggle_rf": func(req map[string]any) any { rf = append(rf, req["enabled"]); return map[string]any{"success": true} },
		"controller.get_node_neighbors": func(req map[string]any) any {
			if req["nodeId"] == float64(1) {
				return map[string]any{"neighbors": []int{2, 3}}
			}
			return map[string]any{"neighbors": []int{1}}
		},
	})
	jsonEq(t, "network_neighbors", a.call("zwave_js/network_neighbors", "entry_id", entry), `{"1":[2,3],"2":[1],"3":[1]}`)
	if !reflect.DeepEqual(rf, []any{false, true}) {
		t.Errorf("toggle_rf calls %v, want [false true]", rf)
	}
	a.handle(map[string]any{"controller.toggle_rf": map[string]any{"success": false}})
	if code, msg := a.callErr("zwave_js/network_neighbors", "entry_id", entry); code != "rf_toggle_failed" || msg != "Failed to disable RF" {
		t.Errorf("RF not disabled: %s %s", code, msg)
	}

	// node_capabilities: each endpoint's command classes, with is_secure.
	caps := a.call("zwave_js/node_capabilities", "device_id", a.env.node3ID)
	jsonEq(t, "node_capabilities", caps, `{"0":[{"id":37,"name":"Binary Switch","version":1,"isSecure":false,"is_secure":false}]}`)

	// node_alerts: the device config comments.
	jsonEq(t, "node_alerts", a.call("zwave_js/node_alerts", "device_id", a.env.node2ID), `{"comments":[],"is_embedded":false}`)

	// provisioning entries: dsk, securityClasses, status (default active)
	// first, requestedSecurityClasses last.
	a.handle(map[string]any{"controller.get_provisioning_entries": map[string]any{"entries": []any{
		map[string]any{"requestedSecurityClasses": []int{0}, "dsk": "1-2", "device_id": a.env.node3ID, "securityClasses": []int{1}},
	}}})
	id := a.send("zwave_js/get_provisioning_entries", "entry_id", entry)
	a.recv(id)
	if got, want := a.rawResult(id), `[{"dsk":"1-2","securityClasses":[1],"status":0,"device_id":"`+a.env.node3ID+`","requestedSecurityClasses":[0]}]`; got != want {
		t.Errorf("provisioning entries %s, want %s", got, want)
	}

	// A provisioned device without a node gets the provisioned comment.
	ghost, err := a.env.reg.Devices.GetOrCreate(entry, registry.DeviceInfo{Identifiers: [][2]string{{Domain, "3735928559-9"}}})
	if err != nil {
		t.Fatal(err)
	}
	a.handle(map[string]any{"controller.get_provisioning_entries": map[string]any{"entries": []any{
		map[string]any{"dsk": "1-2", "device_id": ghost.ID, "securityClasses": []int{1}},
	}}})
	jsonEq(t, "node_alerts provisioned", a.call("zwave_js/node_alerts", "device_id", ghost.ID),
		`{"comments":[{"level":"info","text":"This device has been provisioned but is not yet included in the network."}]}`)

	// QR codes: the schema's length, the client's prefix check, the
	// parsed information in to_dict order.
	if code, _ := a.callErr("zwave_js/parse_qr_code_string", "entry_id", entry, "qr_code_string", "90"); code != "invalid_format" {
		t.Errorf("short QR code: %s", code)
	}
	if code, _ := a.callErr("zwave_js/parse_qr_code_string", "entry_id", entry, "qr_code_string", strings.Repeat("1", 52)); code != "unknown_error" {
		t.Errorf("QR code without 90: %s", code)
	}
	a.handle(map[string]any{"utils.parse_qr_code_string": map[string]any{"qrProvisioningInformation": map[string]any{
		"dsk": "1-2", "uuid": "u", "version": 0, "securityClasses": []int{0}, "genericDeviceClass": 1, "specificDeviceClass": 2,
		"installerIconType": 3, "manufacturerId": 4, "productType": 5, "productId": 6, "applicationVersion": "1.0", "extra": true,
	}}})
	id = a.send("zwave_js/parse_qr_code_string", "entry_id", entry, "qr_code_string", "90"+strings.Repeat("1", 50))
	a.recv(id)
	if got, want := a.rawResult(id), `{"version":0,"securityClasses":[0],"dsk":"1-2","status":0,"genericDeviceClass":1,"specificDeviceClass":2,"installerIconType":3,"manufacturerId":4,"productType":5,"productId":6,"applicationVersion":"1.0","extra":true,"uuid":"u"}`; got != want {
		t.Errorf("parse_qr_code_string %s, want %s", got, want)
	}

	// lookup_device: not found without a config.
	if code, msg := a.callErr("zwave_js/lookup_device", "entry_id", entry, "manufacturer_id", 1, "product_type", 2, "product_id", 3); code != "not_found" || msg != "Device not found" {
		t.Errorf("lookup_device: %s %s", code, msg)
	}

	// supports_feature: an unknown feature fails the schema.
	if code, _ := a.callErr("zwave_js/supports_feature", "entry_id", entry, "feature", 7); code != "invalid_format" {
		t.Errorf("supports_feature 7: %s", code)
	}
	a.handle(map[string]any{"controller.supports_feature": map[string]any{"supported": true}})
	jsonEq(t, "supports_feature", a.call("zwave_js/supports_feature", "entry_id", entry, "feature", 0), `{"supported":true}`)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAdminWSMaintenance(t *testing.T) {
	a := newAdminWS(t)
	entry := a.env.entryID

	// A failed command is sent with the server's error code and the Python
	// client's message.
	zcode := 204
	a.handle(map[string]any{"controller.rebuild_node_routes": fakeFailure{code: "zwave_error", message: "Node is dead", zwaveCode: &zcode}})
	if code, msg := a.callErr("zwave_js/rebuild_node_routes", "device_id", a.env.node2ID); code != "zwave_error" || msg != "zwave_error: Z-Wave error 204 - Node is dead" {
		t.Errorf("rebuild_node_routes failure: %s %q", code, msg)
	}
	a.handle(map[string]any{"controller.rebuild_node_routes": map[string]any{"success": true}})
	if res := a.call("zwave_js/rebuild_node_routes", "device_id", a.env.node2ID); res != true {
		t.Errorf("rebuild_node_routes = %v", res)
	}

	// Rebuild progress: events forwarded, the current progress replayed to
	// a new subscriber, cleared when done.
	id := a.send("zwave_js/subscribe_rebuild_routes_progress", "entry_id", entry)
	if m := a.recv(id); m["success"] != true {
		t.Fatalf("subscribe_rebuild_routes_progress: %v", m)
	}
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "rebuild routes progress", "progress": map[string]any{"2": "pending"}})
	jsonEq(t, "progress event", a.recv(id)["event"], `{"event":"rebuild routes progress","rebuild_routes_status":{"2":"pending"}}`)
	id2 := a.send("zwave_js/subscribe_rebuild_routes_progress", "entry_id", entry)
	a.recv(id2)
	jsonEq(t, "replayed progress", a.recv(id2)["event"], `{"event":"rebuild routes progress","rebuild_routes_status":{"2":"pending"}}`)
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "rebuild routes done", "result": map[string]any{"2": "done"}})
	jsonEq(t, "done event", a.recv(id)["event"], `{"event":"rebuild routes done","rebuild_routes_status":{"2":"done"}}`)
	if p := a.env.z.Runtime(entry).Driver().Controller.RebuildRoutesStatus(); p != nil {
		t.Errorf("progress after done: %v", p)
	}

	// remove_failed_node forwards node removed.
	id = a.send("zwave_js/remove_failed_node", "device_id", a.env.node3ID)
	if m := a.recv(id); m["success"] != true {
		t.Fatalf("remove_failed_node: %v", m)
	}
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "node removed", "node": map[string]any{"nodeId": 3}, "reason": 0})
	jsonEq(t, "node removed", a.recv(id)["event"], `{"event":"node removed","node":{"node_id":3}}`)

	// refresh_node_cc_values: an unknown command class is not found.
	if code, msg := a.callErr("zwave_js/refresh_node_cc_values", "device_id", a.env.node2ID, "command_class_id", 1); code != "not_found" || msg != "Command class 1 not found" {
		t.Errorf("unknown CC: %s %s", code, msg)
	}

	// Raw config parameters.
	var setReq map[string]any
	a.handle(map[string]any{
		"endpoint.get_raw_config_parameter_value": map[string]any{"value": 7},
		"endpoint.set_raw_config_parameter_value": func(req map[string]any) any { setReq = req; return map[string]any{} },
	})
	jsonEq(t, "get_raw_config_parameter", a.call("zwave_js/get_raw_config_parameter", "device_id", a.env.node2ID, "property", 3), `{"value":7}`)
	jsonEq(t, "set_raw_config_parameter", a.call("zwave_js/set_raw_config_parameter", "device_id", a.env.node2ID,
		"property", 3, "value", 1, "value_size", 2, "value_format", 1), `{"status":"accepted"}`)
	if setReq["parameter"] != float64(3) || setReq["valueSize"] != float64(2) || setReq["valueFormat"] != float64(1) || setReq["endpoint"] != float64(0) {
		t.Errorf("set_raw_config_parameter_value request %v", setReq)
	}
	if code, _ := a.callErr("zwave_js/set_raw_config_parameter", "device_id", a.env.node2ID,
		"property", 3, "value", 1, "value_size", 5, "value_format", 1); code != "invalid_format" {
		t.Errorf("value_size 5: %s", code)
	}

	// Logs: the config schema, its camelCase form, the cached config.
	if code, _ := a.callErr("zwave_js/update_log_config", "entry_id", entry, "config", pyval.DictOf("log_to_file", true)); code != "invalid_format" {
		t.Errorf("log_to_file without filename: %s", code)
	}
	var logReq map[string]any
	a.handle(map[string]any{"driver.update_log_config": func(req map[string]any) any { logReq = req; return map[string]any{} }})
	a.call("zwave_js/update_log_config", "entry_id", entry, "config", pyval.DictOf("level", "DEBUG", "log_to_file", true, "filename", "z.log"))
	jsonEq(t, "update_log_config request", logReq["config"], `{"level":"debug","logToFile":true,"filename":"z.log"}`)
	a.env.fs.sendEvent(map[string]any{"source": "driver", "event": "log config updated", "config": map[string]any{
		"enabled": true, "level": "debug", "logToFile": true, "filename": "z.log", "forceConsole": false}})
	waitFor(t, func() bool { return a.env.z.Runtime(entry).Driver().LogConfigSnapshot().Enabled })
	jsonEq(t, "get_log_config", a.call("zwave_js/get_log_config", "entry_id", entry),
		`{"enabled":true,"level":"debug","log_to_file":true,"filename":"z.log","force_console":false}`)

	// Data collection: the entry keeps the preference, statistics follow it.
	var statsReq map[string]any
	a.handle(map[string]any{
		"driver.enable_statistics":     func(req map[string]any) any { statsReq = req; return map[string]any{} },
		"driver.is_statistics_enabled": map[string]any{"statisticsEnabled": true},
	})
	a.call("zwave_js/update_data_collection_preference", "entry_id", entry, "opted_in", true)
	if statsReq["applicationName"] != "Home Assistant" {
		t.Errorf("enable_statistics request %v", statsReq)
	}
	jsonEq(t, "data_collection_status", a.call("zwave_js/data_collection_status", "entry_id", entry), `{"opted_in":true,"enabled":true}`)

	// Firmware capabilities: "unknown" is None.
	a.handle(map[string]any{"node.get_firmware_update_capabilities": map[string]any{"capabilities": map[string]any{
		"firmwareUpgradable": true, "firmwareTargets": []int{0}, "continuesToFunction": "unknown", "supportsActivation": true}}})
	jsonEq(t, "firmware capabilities", a.call("zwave_js/get_node_firmware_update_capabilities", "device_id", a.env.node2ID),
		`{"firmware_upgradable":true,"firmware_targets":[0],"continues_to_function":null,"supports_activation":true}`)
}

func TestAdminWSStatistics(t *testing.T) {
	a := newAdminWS(t)

	id := a.send("zwave_js/subscribe_controller_statistics", "entry_id", a.env.entryID)
	a.recv(id)
	jsonEq(t, "controller statistics", a.recv(id)["event"], `{"event":"statistics updated","source":"controller",
		"messages_tx":0,"messages_rx":0,"messages_dropped_tx":0,"messages_dropped_rx":0,"nak":0,"can":0,
		"timeout_ack":0,"timeout_response":0,"timeout_callback":0}`)

	// Node statistics: the route's repeaters become device ids.
	id = a.send("zwave_js/subscribe_node_statistics", "device_id", a.env.node2ID)
	a.recv(id)
	a.recv(id) // the current (empty) statistics
	a.env.fs.sendEvent(map[string]any{"source": "node", "event": "statistics updated", "nodeId": 2, "statistics": map[string]any{
		"commandsTX": 1, "commandsRX": 2, "commandsDroppedTX": 0, "commandsDroppedRX": 0, "timeoutResponse": 0, "rtt": 30, "rssi": -60,
		"lwr": map[string]any{"protocolDataRate": 3, "repeaters": []int{3}, "rssi": -55, "repeaterRSSI": []int{-50}},
	}})
	jsonEq(t, "node statistics", a.recv(id)["event"], `{"event":"statistics updated","source":"node","node_id":2,
		"commands_tx":1,"commands_rx":2,"commands_dropped_tx":0,"commands_dropped_rx":0,"timeout_response":0,"rtt":30,"rssi":-60,
		"lwr":{"protocol_data_rate":3,"repeaters":["`+a.env.node3ID+`"],"rssi":-55,"repeater_rssi":[-50],"route_failed_between":null},
		"nlwr":null}`)
}
