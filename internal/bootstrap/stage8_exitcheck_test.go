package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/miekg/dns"

	"github.com/gonzalop/hago/internal/components/zwavejs"
	"github.com/gonzalop/hago/internal/core"
)

func buildStage8TestNetwork(homeID uint32) (map[string]any, map[string]any, map[string]any) {
	ctrl := map[string]any{
		"homeId":     homeID,
		"ownNodeId":  1,
		"sdkVersion": "7.21.0",
	}
	ctrlNode := map[string]any{
		"nodeId":           1,
		"status":           4,
		"ready":            true,
		"isListening":      true,
		"isControllerNode": true,
		"deviceConfig": map[string]any{
			"manufacturer": "Aeotec Ltd.",
			"label":        "ZWA010",
			"description":  "Z-Stick 7",
		},
		"firmwareVersion": "7.21.0",
		"values":          []any{},
		"endpoints": []any{
			map[string]any{
				"nodeId": 1,
				"index":  0,
				"deviceClass": map[string]any{
					"basic":    map[string]any{"key": 2, "label": "Static Controller"},
					"generic":  map[string]any{"key": 2, "label": "Static Controller"},
					"specific": map[string]any{"key": 1, "label": "PC Controller"},
				},
			},
		},
	}
	node2 := map[string]any{
		"nodeId":      2,
		"status":      4,
		"ready":       true,
		"isListening": true,
		"name":        "Office Plug",
		"deviceConfig": map[string]any{
			"manufacturer": "Zooz",
			"label":        "ZEN04",
			"description":  "Smart Plug",
		},
		"firmwareVersion": "1.20",
		"endpoints": []any{
			map[string]any{
				"nodeId": 2,
				"index":  0,
				"deviceClass": map[string]any{
					"basic":    map[string]any{"key": 4, "label": "Routing End Node"},
					"generic":  map[string]any{"key": 16, "label": "Binary Switch"},
					"specific": map[string]any{"key": 1, "label": "Binary Power Switch"},
				},
			},
		},
		"values": []any{
			map[string]any{
				"endpoint":         0,
				"commandClass":     37,
				"commandClassName": "Binary Switch",
				"property":         "currentValue",
				"propertyName":     "currentValue",
				"value":            false,
				"metadata": map[string]any{
					"type":      "boolean",
					"readable":  true,
					"writeable": false,
					"label":     "Current value",
				},
			},
			map[string]any{
				"endpoint":         0,
				"commandClass":     37,
				"commandClassName": "Binary Switch",
				"property":         "targetValue",
				"propertyName":     "targetValue",
				"value":            false,
				"metadata": map[string]any{
					"type":      "boolean",
					"readable":  true,
					"writeable": true,
					"label":     "Target value",
				},
			},
			map[string]any{
				"endpoint":         0,
				"commandClass":     50,
				"commandClassName": "Meter",
				"property":         "value",
				"propertyName":     "value",
				"propertyKey":      66049,
				"propertyKeyName":  "Electric_W_Consumed",
				"value":            12.5,
				"metadata": map[string]any{
					"type":      "number",
					"readable":  true,
					"writeable": false,
					"label":     "Electric Consumed [W]",
					"unit":      "W",
					"ccSpecific": map[string]any{
						"meterType": 1,
						"rateType":  1,
						"scale":     2,
					},
				},
			},
			map[string]any{
				"endpoint":         0,
				"commandClass":     91,
				"commandClassName": "Central Scene",
				"property":         "scene",
				"propertyName":     "scene",
				"propertyKey":      "001",
				"propertyKeyName":  "001",
				"metadata": map[string]any{
					"type":      "number",
					"readable":  true,
					"writeable": false,
					"label":     "Scene 001",
					"states": map[string]any{
						"0": "KeyPressed",
						"3": "KeyPressed2x",
					},
					"stateful": false,
				},
			},
			map[string]any{
				"endpoint":         0,
				"commandClass":     112,
				"commandClassName": "Configuration",
				"property":         1,
				"propertyName":     "LED Indicator",
				"value":            1,
				"metadata": map[string]any{
					"type":      "number",
					"readable":  true,
					"writeable": true,
					"label":     "LED Indicator",
					"min":       0,
					"max":       3,
					"valueSize": 1,
					"format":    0,
				},
			},
		},
	}
	return ctrl, ctrlNode, node2
}

// TestStage8ExitCheck verifies Z-Wave JS end-to-end across full hago:
// mDNS zeroconf discovery, HTTP config flow setup, Lovelace dashboard & WS
// subscribe_entities / call_service control, live value & Central Scene
// notification events, operate WS API commands, and disconnect/reconnect recovery.
func TestStage8ExitCheck(t *testing.T) {
	t.Parallel()
	const homeID uint32 = 0xCAFE1234
	ctrl, ctrlNode, node2 := buildStage8TestNetwork(homeID)
	srv := newZWaveFakeServer(t, homeID, ctrl, ctrlNode, node2)

	d, base := httpInstance(t, wsStorageKeys, "zeroconf:\n")
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	ws := dialStage5WS(t, base, token)

	// 1. mDNS zeroconf discovery -> config_entries/flow/progress -> confirm.
	ws.call(t, "zeroconf/subscribe_discovery", nil)
	ws.call(t, "config_entries/flow/subscribe", nil)

	hp := strings.TrimPrefix(srv.wsURL(), "ws://")
	zh, zpStr, _ := net.SplitHostPort(hp)
	zp, _ := strconv.Atoi(zpStr)

	in.Zeroconf.SimulateMessage(&dns.Msg{
		Response: true, Authoritative: true,
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_zwave-js-server._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: "zwavejs._zwave-js-server._tcp.local.",
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: "zwavejs._zwave-js-server._tcp.local.", Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   uint16(zp),
				Target: "zwavejs.local.",
			},
			&dns.TXT{
				Hdr: dns.RR_Header{Name: "zwavejs._zwave-js-server._tcp.local.", Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120},
				Txt: []string{"homeId=" + strconv.FormatUint(uint64(homeID), 10)},
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: "zwavejs.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.ParseIP(zh),
			},
		},
	})

	var flowID string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		res, _ := ws.call(t, "config_entries/flow/progress", nil).([]any)
		for _, it := range res {
			m, _ := it.(map[string]any)
			if m["handler"] == zwavejs.Domain && m["step_id"] == "zeroconf_confirm" {
				flowID, _ = m["flow_id"].(string)
				break
			}
		}
		if flowID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if flowID == "" {
		t.Fatal("zeroconf mDNS announcement did not trigger Z-Wave JS discovery flow")
	}

	_, stepDone := zwaveFlowHTTP(t, base, token, "POST", "flow/"+flowID, map[string]any{})
	if stepDone["type"] != "create_entry" {
		t.Fatalf("zeroconf_confirm failed: %v", stepDone)
	}
	entryID := stepDone["result"].(map[string]any)["entry_id"].(string)

	// Wait for Z-Wave JS entities to register and find the switch & meter sensor.
	var switchID, sensorID string
	waitDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(waitDeadline) {
		for _, st := range in.Hass.States.All() {
			if strings.HasPrefix(st.EntityID, "switch.") {
				switchID = st.EntityID
			}
			if strings.HasPrefix(st.EntityID, "sensor.") && strings.Contains(st.EntityID, "electric") {
				sensorID = st.EntityID
			}
		}
		if switchID != "" && sensorID != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if switchID == "" || sensorID == "" {
		var ids []string
		for _, st := range in.Hass.States.All() {
			ids = append(ids, st.EntityID+"="+st.State)
		}
		t.Fatalf("expected switch and electric sensor; got states: %v", ids)
	}
	waitState(t, in, switchID, "off")
	waitState(t, in, sensorID, "12.5")

	// 2. Lovelace dashboard & WS subscribe_entities + call_service control.
	llCfg := map[string]any{
		"title": "Z-Wave JS Stage 8",
		"views": []any{
			map[string]any{
				"title": "Z-Wave",
				"cards": []any{
					map[string]any{
						"type": "entities",
						"entities": []any{
							switchID,
							sensorID,
						},
					},
				},
			},
		},
	}
	ws.call(t, "lovelace/config/save", map[string]any{"config": llCfg})
	saved := ws.call(t, "lovelace/config", nil)
	if saved == nil {
		t.Fatal("lovelace/config returned nil")
	}

	ws.call(t, "subscribe_entities", map[string]any{
		"entity_ids": []string{switchID, sensorID},
	})

	srv.takeCommands()
	ws.call(t, "call_service", map[string]any{
		"domain":  "switch",
		"service": "turn_on",
		"target":  map[string]any{"entity_id": switchID},
	})
	cmd := srv.waitCommand(t, func(m map[string]any) bool {
		return m["command"] == "node.set_value" && m["value"] == true
	})
	if int(cmd["nodeId"].(float64)) != 2 {
		t.Fatalf("switch.turn_on nodeId = %v, want 2", cmd["nodeId"])
	}

	// 3. Live value updated event -> state propagates.
	srv.sendEvent(map[string]any{
		"source": "node",
		"event":  "value updated",
		"nodeId": 2,
		"args": map[string]any{
			"commandClass":     37,
			"commandClassName": "Binary Switch",
			"endpoint":         0,
			"property":         "currentValue",
			"propertyName":     "currentValue",
			"prevValue":        false,
			"newValue":         true,
		},
	})
	waitState(t, in, switchID, "on")

	// 4. Live Central Scene value notification -> bus event + event entity update.
	notifCh := make(chan *core.Event, 4)
	unsub, _ := in.Hass.Bus.Listen("zwave_js_value_notification", func(ev *core.Event) {
		notifCh <- ev
	}, nil)
	defer unsub()

	srv.sendEvent(map[string]any{
		"source": "node",
		"event":  "value notification",
		"nodeId": 2,
		"args": map[string]any{
			"commandClass":     91,
			"commandClassName": "Central Scene",
			"endpoint":         0,
			"property":         "scene",
			"propertyName":     "scene",
			"propertyKey":      "001",
			"propertyKeyName":  "001",
			"value":            3,
		},
	})
	select {
	case ev := <-notifCh:
		if v, _ := ev.Data.Get("value"); v != "KeyPressed2x" {
			t.Fatalf("zwave_js_value_notification value = %v, want KeyPressed2x", v)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for zwave_js_value_notification event")
	}

	// 5. Operate WS API commands.
	netSt, _ := ws.call(t, "zwave_js/network_status", map[string]any{"entry_id": entryID}).(map[string]any)
	ctrlMap, _ := netSt["controller"].(map[string]any)
	if uint32(ctrlMap["home_id"].(float64)) != homeID {
		t.Fatalf("zwave_js/network_status home_id = %v, want %d", ctrlMap["home_id"], homeID)
	}
	var node2DevID string
	wantIdent := fmt.Sprintf("%d-2", homeID)
	for _, dev := range in.Registries.Devices.ForConfigEntry(entryID) {
		for _, id := range dev.Identifiers {
			if len(id) >= 2 && id[0] == zwavejs.Domain && id[1] == wantIdent {
				node2DevID = dev.ID
				break
			}
		}
	}
	if node2DevID == "" {
		t.Fatalf("device registry entry for %s not found", wantIdent)
	}
	nodeSt, _ := ws.call(t, "zwave_js/node_status", map[string]any{"device_id": node2DevID}).(map[string]any)
	if nodeSt["ready"] != true {
		t.Fatalf("zwave_js/node_status ready = %v, want true", nodeSt["ready"])
	}
	params, _ := ws.call(t, "zwave_js/get_config_parameters", map[string]any{"device_id": node2DevID}).(map[string]any)
	if len(params) == 0 {
		t.Fatal("zwave_js/get_config_parameters returned empty map")
	}

	// 6. Unexpected server disconnect -> unavailable -> automatic ConfigEntryNotReady retry -> recovers.
	srv.setRejecting(true)
	srv.dropConnections()
	waitState(t, in, switchID, "unavailable")
	srv.setRejecting(false)
	recDeadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(recDeadline) {
		if st := in.Hass.States.Get(switchID); st != nil && st.State == "off" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if st := in.Hass.States.Get(switchID); st == nil || st.State != "off" {
		t.Fatalf("%s did not recover after reconnect: %v", switchID, st)
	}
}

// TestStage8ExitCheckChrome verifies Z-Wave JS entities render and can be
// controlled in the real HA Lovelace frontend via headless Chrome when
// HAGO_CHROME_TEST=1.
func TestStage8ExitCheckChrome(t *testing.T) {
	t.Parallel()
	if os.Getenv("HAGO_CHROME_TEST") == "" {
		t.Skip("set HAGO_CHROME_TEST=1 to run headless Chrome Stage 8 exit check")
	}
	chromeBin, err := exec.LookPath("google-chrome")
	if err != nil {
		chromeBin, err = exec.LookPath("chromium")
		if err != nil {
			t.Skip("chrome/chromium not found in PATH")
		}
	}

	const homeID uint32 = 0xCAFE5678
	ctrl, ctrlNode, node2 := buildStage8TestNetwork(homeID)
	srv := newZWaveFakeServer(t, homeID, ctrl, ctrlNode, node2)

	d, base := httpInstance(t, wsStorageKeys, "")
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	ws := dialStage5WS(t, base, token)

	_, s0 := zwaveFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": zwavejs.Domain})
	_, s1 := zwaveFlowHTTP(t, base, token, "POST", "flow/"+s0["flow_id"].(string), map[string]any{"url": srv.wsURL()})
	if s1["type"] != "create_entry" {
		t.Fatalf("create_entry failed: %v", s1)
	}
	waitState(t, in, "switch.office_plug", "off")

	ws.call(t, "lovelace/config/save", map[string]any{
		"config": map[string]any{
			"title": "Z-Wave Chrome",
			"views": []any{
				map[string]any{
					"title": "Home",
					"cards": []any{
						map[string]any{
							"type":     "entities",
							"entities": []any{"switch.office_plug"},
						},
					},
				},
			},
		},
	})

	cdpPort := freePort(t)

	profile := t.TempDir()
	cmd := exec.Command(chromeBin, "--headless=new", "--no-sandbox", "--no-first-run",
		fmt.Sprintf("--remote-debugging-port=%d", cdpPort),
		"--user-data-dir="+profile, "--lang=en-US", "--window-size=1280,900", "about:blank")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()

	wsURL := waitStage5ChromeCDP(t, cdpPort)
	ctx := context.Background()
	cdp, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cdp.CloseNow()
	cdp.SetReadLimit(16 << 20)

	var pageExceptions []string
	nextID := 0
	cdpCall := func(method string, params map[string]any) map[string]any {
		nextID++
		id := nextID
		b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if err := cdp.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		for {
			_, rb, err := cdp.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var msg map[string]any
			if json.Unmarshal(rb, &msg) != nil {
				continue
			}
			if msg["method"] == "Runtime.exceptionThrown" && !isKnownRecorderInfoRejection(msg) {
				pageExceptions = append(pageExceptions, string(rb))
			}
			if rid, ok := msg["id"].(float64); ok && int(rid) == id {
				res, _ := msg["result"].(map[string]any)
				return res
			}
		}
	}
	eval := func(expr string) any {
		res := cdpCall("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
		r, _ := res["result"].(map[string]any)
		return r["value"]
	}

	tokJSON, _ := json.Marshal(map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   1800,
		"hassUrl":      base,
		"clientId":     base + "/",
		"expires":      time.Now().UnixMilli() + 1800*1000,
	})
	cdpCall("Page.enable", nil)
	cdpCall("Runtime.enable", nil)
	cdpCall("Page.navigate", map[string]any{"url": base + "/"})
	deadlineOrigin := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadlineOrigin) {
		if orig, _ := eval("location.origin").(string); orig == base {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	eval(fmt.Sprintf("localStorage.setItem('hassTokens', %s)", strconv.Quote(string(tokJSON))))
	cdpCall("Page.navigate", map[string]any{"url": base + "/lovelace/0"})

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if ok, _ := eval(`Boolean(document.querySelector('home-assistant')?.hass?.states?.['switch.office_plug'])`).(bool); ok {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if ok, _ := eval(`Boolean(document.querySelector('home-assistant')?.hass?.states?.['switch.office_plug'])`).(bool); !ok {
		t.Fatal("Lovelace frontend did not load switch.office_plug")
	}

	srv.takeCommands()
	eval(`document.querySelector('home-assistant').hass.callService('switch', 'turn_on', {entity_id: 'switch.office_plug'})`)
	srv.waitCommand(t, func(m map[string]any) bool {
		return m["command"] == "node.set_value" && m["value"] == true
	})
	if len(pageExceptions) > 0 {
		t.Fatalf("unexpected Chrome page exceptions: %v", pageExceptions)
	}
}

// TestStage8ExitCheckLive connects to a live zwave-js-server when
// HAGO_ZWAVE_JS_URL is set (e.g. ws://127.0.0.1:3000).
func TestStage8ExitCheckLive(t *testing.T) {
	wsURL := os.Getenv("HAGO_ZWAVE_JS_URL")
	if wsURL == "" {
		t.Skip("set HAGO_ZWAVE_JS_URL to test against a live zwave-js-server")
	}
	d, base := httpInstance(t, wsStorageKeys, "")
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	_, s0 := zwaveFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": zwavejs.Domain})
	_, s1 := zwaveFlowHTTP(t, base, token, "POST", "flow/"+s0["flow_id"].(string), map[string]any{"url": wsURL})
	if s1["type"] != "create_entry" {
		t.Fatalf("unexpected flow completion for %s: %v", wsURL, s1)
	}

	deadline := time.Now().Add(15 * time.Second)
	var count int
	for time.Now().Before(deadline) {
		count = 0
		for _, st := range in.Hass.States.All() {
			if st.EntityID != "zone.home" && st.State != "unavailable" {
				count++
			}
		}
		if count > 0 {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if count == 0 {
		t.Fatalf("no available states received from live zwave-js-server %s", wsURL)
	}
}
