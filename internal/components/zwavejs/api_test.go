package zwavejs

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestOperateWSAPI(t *testing.T) {
	var ws *wsapi.API
	var am *auth.Manager
	env := setupStage8fTestEnv(t, func(o *Options) {
		var err error
		am, err = auth.New(o.Hass, auth.Options{})
		if err != nil {
			t.Fatalf("auth.New: %v", err)
		}
		srv := httpapi.NewServer(o.Hass, &httpapi.ServerConfig{}, httpapi.Options{})
		ws, err = wsapi.Setup(o.Hass, wsapi.Options{Auth: am, HTTP: srv})
		if err != nil {
			t.Fatalf("wsapi.Setup: %v", err)
		}
		o.WS = ws
	})

	adminUser, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatalf("CreateUser admin: %v", err)
	}
	regularUser, err := am.CreateUser("User", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatalf("CreateUser user: %v", err)
	}

	msgCh := make(chan map[string]any, 32)
	send := func(b []byte) {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			return
		}
		msgCh <- m
	}

	conn := ws.LocalConn(adminUser, send)
	defer conn.CancelSubscriptions()

	callWS := func(c *wsapi.Conn, id int64, msg *pyval.Dict) map[string]any {
		t.Helper()
		_ = msg.Set("id", id)
		c.Handle(msg)
		select {
		case resp := <-msgCh:
			return resp
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for WS response for id=%d", id)
			return nil
		}
	}

	assertSuccess := func(resp map[string]any, label string) map[string]any {
		t.Helper()
		if resp["success"] != true {
			t.Fatalf("%s failed: %v", label, resp)
		}
		m, _ := resp["result"].(map[string]any)
		return m
	}

	// 1. zwave_js/network_status by entry_id and by device_id
	res := assertSuccess(callWS(conn, 1, pyval.DictOf("type", "zwave_js/network_status", "entry_id", env.entryID)), "network_status(entry_id)")
	ctrlMap := res["controller"].(map[string]any)
	if ctrlMap["home_id"] != float64(0xdeadbeef) {
		t.Fatalf("home_id = %v, want %d", ctrlMap["home_id"], 0xdeadbeef)
	}
	assertSuccess(callWS(conn, 2, pyval.DictOf("type", "zwave_js/network_status", "device_id", env.node2ID)), "network_status(device_id)")

	// Non-admin rejected on network_status
	nonAdminConn := ws.LocalConn(regularUser, send)
	resp := callWS(nonAdminConn, 3, pyval.DictOf("type", "zwave_js/network_status", "entry_id", env.entryID))
	if resp["success"] != false {
		t.Fatalf("expected non-admin rejection, got %v", resp)
	}

	// 2. zwave_js/node_status
	ns := assertSuccess(callWS(conn, 4, pyval.DictOf("type", "zwave_js/node_status", "device_id", env.node2ID)), "node_status")
	if ns["node_id"] != float64(2) {
		t.Fatalf("node_status node_id = %v, want 2", ns["node_id"])
	}
	if ns["has_firmware_update_cc"] != true {
		t.Fatalf("has_firmware_update_cc = %v, want true", ns["has_firmware_update_cc"])
	}

	// 3. zwave_js/subscribe_node_status
	assertSuccess(callWS(conn, 5, pyval.DictOf("type", "zwave_js/subscribe_node_status", "device_id", env.node2ID)), "subscribe_node_status")
	env.fs.sendEvent(map[string]any{
		"source": "node",
		"event":  "dead",
		"nodeId": 2,
	})
	select {
	case evMsg := <-msgCh:
		evMap := evMsg["event"].(map[string]any)
		if evMap["event"] != "dead" {
			t.Fatalf("subscribe_node_status event = %v, want dead", evMap["event"])
		}
		if evMap["status"] != float64(client.NodeStatusDead) {
			t.Fatalf("subscribe_node_status status = %v, want %d", evMap["status"], client.NodeStatusDead)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for node status event")
	}

	// 4. zwave_js/node_metadata
	meta := assertSuccess(callWS(conn, 6, pyval.DictOf("type", "zwave_js/node_metadata", "device_id", env.node2ID)), "node_metadata")
	if meta["inclusion"] != "Press include" {
		t.Fatalf("node_metadata inclusion = %v, want Press include", meta["inclusion"])
	}
	if meta["device_database_url"] != "https://devices.zwave-js.io/node2" {
		t.Fatalf("device_database_url = %v", meta["device_database_url"])
	}

	// 5. zwave_js/get_config_parameters
	cfgParams := assertSuccess(callWS(conn, 7, pyval.DictOf("type", "zwave_js/get_config_parameters", "device_id", env.node2ID)), "get_config_parameters")
	if len(cfgParams) < 3 {
		t.Fatalf("get_config_parameters len = %d, want >= 3", len(cfgParams))
	}

	// 6. zwave_js/set_config_parameter
	setRes := assertSuccess(callWS(conn, 8, pyval.DictOf(
		"type", "zwave_js/set_config_parameter",
		"device_id", env.node2ID,
		"property", int64(1),
		"value", int64(0),
	)), "set_config_parameter")
	if setRes["status"] != "accepted" {
		t.Fatalf("set_config_parameter status = %v, want accepted", setRes["status"])
	}
	env.fs.waitCmd("node.set_value")

	// 7. zwave_js/refresh_node_info
	assertSuccess(callWS(conn, 9, pyval.DictOf("type", "zwave_js/refresh_node_info", "device_id", env.node2ID)), "refresh_node_info")
	env.fs.waitCmd("node.refresh_info")
	env.fs.sendEvent(map[string]any{
		"source":    "node",
		"event":     "interview stage completed",
		"nodeId":    2,
		"stageName": "CommandClasses",
	})
	select {
	case evMsg := <-msgCh:
		evMap := evMsg["event"].(map[string]any)
		if evMap["stage"] != "CommandClasses" {
			t.Fatalf("refresh_node_info stage = %v, want CommandClasses", evMap["stage"])
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for interview stage event")
	}

	// 8. zwave_js/refresh_node_values
	assertSuccess(callWS(conn, 10, pyval.DictOf("type", "zwave_js/refresh_node_values", "device_id", env.node2ID)), "refresh_node_values")
	env.fs.waitCmd("node.refresh_values")
}
