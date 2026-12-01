package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/miekg/dns"
	"google.golang.org/protobuf/proto"

	"github.com/gonzalop/hago/internal/components/esphome"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func buildStage7NoiseNode(t *testing.T, addr string, extra ...func(*espFakeNode)) *espFakeNode {
	all := make([]func(*espFakeNode), 0, 1+len(extra))
	all = append(all, func(fn *espFakeNode) {
		fn.noisePSK = espPSKValid1
		fn.entities = []proto.Message{
			&pb.ListEntitiesSwitchResponse{ObjectId: "relay", Key: 1, Name: "Relay"},
			&pb.ListEntitiesLightResponse{
				ObjectId:            "status_led",
				Key:                 2,
				Name:                "Status LED",
				SupportedColorModes: []pb.ColorMode{pb.ColorMode_COLOR_MODE_BRIGHTNESS},
			},
			&pb.ListEntitiesSensorResponse{
				ObjectId:          "room_temp",
				Key:               3,
				Name:              "Room Temp",
				UnitOfMeasurement: "°C",
				AccuracyDecimals:  1,
				DeviceClass:       "temperature",
			},
		}
		fn.initialStates = []proto.Message{
			&pb.SwitchStateResponse{Key: 1, State: false},
			&pb.LightStateResponse{Key: 2, State: false, Brightness: 0},
			&pb.SensorStateResponse{Key: 3, State: 22.0},
		}
	})
	all = append(all, extra...)
	return newESPFakeNode(t, addr, &pb.DeviceInfoResponse{
		Name:                   "noise_node",
		FriendlyName:           "Noise Node",
		MacAddress:             "AA:BB:CC:DD:EE:70",
		EsphomeVersion:         "2026.2.0",
		Model:                  "esp32-s3",
		Manufacturer:           "Espressif",
		ApiEncryptionSupported: true,
	}, all...)
}

func buildStage7SleepNode(t *testing.T, addr string) *espFakeNode {
	return newESPFakeNode(t, addr, &pb.DeviceInfoResponse{
		Name:                   "sleep_node",
		FriendlyName:           "Sleep Node",
		MacAddress:             "AA:BB:CC:DD:EE:71",
		EsphomeVersion:         "2026.2.0",
		Model:                  "esp32-c3",
		HasDeepSleep:           true,
		ApiEncryptionSupported: true,
	}, func(fn *espFakeNode) {
		fn.noisePSK = espPSKValid2
		fn.entities = []proto.Message{
			&pb.ListEntitiesSensorResponse{
				ObjectId:          "battery",
				Key:               10,
				Name:              "Battery",
				UnitOfMeasurement: "%",
				AccuracyDecimals:  1,
				DeviceClass:       "battery",
			},
		}
		fn.initialStates = []proto.Message{
			&pb.SensorStateResponse{Key: 10, State: 88.5},
		}
	})
}

// TestStage7ExitCheck verifies ESPHome end-to-end across full hago:
// mDNS zeroconf discovery, Noise_NNpsk0_25519_ChaChaPoly_SHA256 encrypted API,
// Lovelace dashboard & WS control/live events, unexpected disconnect/reconnect,
// and deep-sleep state preservation across full hago restart.
func TestStage7ExitCheck(t *testing.T) {
	t.Parallel()
	d, base := httpInstance(t, wsStorageKeys, "zeroconf:\n")
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	ws := dialStage5WS(t, base, token)

	noiseNode := buildStage7NoiseNode(t, "127.0.0.1:0")
	nh, np := noiseNode.hostPort()

	// 1. mDNS zeroconf discovery -> zeroconf/subscribe_discovery + config_entries/flow/subscribe.
	ws.call(t, "zeroconf/subscribe_discovery", nil)
	ws.call(t, "config_entries/flow/subscribe", nil)

	in.Zeroconf.SimulateMessage(&dns.Msg{
		Response: true, Authoritative: true,
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_esphomelib._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: "noise_node._esphomelib._tcp.local.",
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: "noise_node._esphomelib._tcp.local.", Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   uint16(np),
				Target: "noise_node.local.",
			},
			&dns.TXT{
				Hdr: dns.RR_Header{Name: "noise_node._esphomelib._tcp.local.", Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120},
				Txt: []string{
					"mac=aabbccddee70",
					"friendly_name=Noise Node",
					"api_encryption=Noise_NNpsk0_25519_ChaChaPoly_SHA256",
				},
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: "noise_node.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.ParseIP(nh),
			},
		},
	})

	// Wait for discovery flow to appear in config_entries/flow/progress.
	var flowID string
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		res, _ := ws.call(t, "config_entries/flow/progress", nil).([]any)
		for _, it := range res {
			m, _ := it.(map[string]any)
			if m["handler"] == esphome.Domain && m["step_id"] == "discovery_confirm" {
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
		t.Fatal("zeroconf mDNS announcement did not trigger ESPHome discovery flow")
	}

	// Confirm discovery -> Noise PSK step -> create Noise entry.
	_, stepEnc := espFlowHTTP(t, base, token, "POST", "flow/"+flowID, map[string]any{})
	if stepEnc["step_id"] != "encryption_key" {
		t.Fatalf("after discovery_confirm: step_id = %v, want encryption_key", stepEnc["step_id"])
	}
	_, stepDone := espFlowHTTP(t, base, token, "POST", "flow/"+flowID, map[string]any{"noise_psk": espPSKValid1})
	if stepDone["type"] != "create_entry" {
		t.Fatalf("after encryption_key: %v", stepDone)
	}

	waitState(t, in, "sensor.noise_node_room_temp", "22.0")
	waitState(t, in, "switch.noise_node_relay", "off")
	waitState(t, in, "light.noise_node_status_led", "off")

	// 2. Add second Noise device with HasDeepSleep=true via user HTTP flow.
	sleepNode := buildStage7SleepNode(t, "127.0.0.1:0")
	sh, sp := sleepNode.hostPort()
	_, u0 := espFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": esphome.Domain})
	ufid := u0["flow_id"].(string)
	_, u1 := espFlowHTTP(t, base, token, "POST", "flow/"+ufid, map[string]any{"host": sh, "port": sp})
	if u1["step_id"] != "encryption_key" {
		t.Fatalf("sleep node step_id = %v, want encryption_key", u1["step_id"])
	}
	_, u2 := espFlowHTTP(t, base, token, "POST", "flow/"+ufid, map[string]any{"noise_psk": espPSKValid2})
	if u2["type"] != "create_entry" {
		t.Fatalf("sleep node create_entry: %v", u2)
	}
	waitState(t, in, "sensor.sleep_node_battery", "88.5")

	// 3. Lovelace dashboard & WS control over Noise API.
	llCfg := map[string]any{
		"title": "ESPHome Stage 7",
		"views": []any{
			map[string]any{
				"title": "Devices",
				"cards": []any{
					map[string]any{
						"type": "entities",
						"entities": []any{
							"switch.noise_node_relay",
							"light.noise_node_status_led",
							"sensor.noise_node_room_temp",
							"sensor.sleep_node_battery",
						},
					},
				},
			},
		},
	}
	ws.call(t, "lovelace/config/save", map[string]any{"config": llCfg})
	gotLL, _ := json.Marshal(ws.call(t, "lovelace/config", nil))
	if !strings.Contains(string(gotLL), "switch.noise_node_relay") || !strings.Contains(string(gotLL), "sensor.sleep_node_battery") {
		t.Fatalf("lovelace/config missing ESPHome entities: %s", gotLL)
	}

	// WS subscribe_entities + call_service switch.turn_on & light.turn_on.
	ctrlWS := dialStage5WS(t, base, token)
	ctrlWS.call(t, "subscribe_entities", nil)

	noiseNode.takeReceived()
	ctrlWS.call(t, "call_service", map[string]any{
		"domain":  "switch",
		"service": "turn_on",
		"target":  map[string]any{"entity_id": "switch.noise_node_relay"},
	})
	swCmd := noiseNode.waitMsg(t, func(m proto.Message) bool {
		c, ok := m.(*pb.SwitchCommandRequest)
		return ok && c.Key == 1 && c.State
	}).(*pb.SwitchCommandRequest)
	if !swCmd.State {
		t.Fatal("expected SwitchCommandRequest state=true")
	}
	noiseNode.sendLatest(&pb.SwitchStateResponse{Key: 1, State: true})
	waitState(t, in, "switch.noise_node_relay", "on")

	ctrlWS.call(t, "call_service", map[string]any{
		"domain":       "light",
		"service":      "turn_on",
		"target":       map[string]any{"entity_id": "light.noise_node_status_led"},
		"service_data": map[string]any{"brightness": 180},
	})
	ltCmd := noiseNode.waitMsg(t, func(m proto.Message) bool {
		c, ok := m.(*pb.LightCommandRequest)
		return ok && c.Key == 2 && c.HasState && c.State && c.HasBrightness
	}).(*pb.LightCommandRequest)
	if ltCmd.Brightness <= 0.65 || ltCmd.Brightness >= 0.75 {
		t.Fatalf("LightCommandRequest brightness = %v, want ~0.706", ltCmd.Brightness)
	}
	noiseNode.sendLatest(&pb.LightStateResponse{Key: 2, State: true, Brightness: ltCmd.Brightness})
	waitState(t, in, "light.noise_node_status_led", "on")

	// Live sensor push over Noise -> reflected in state.
	noiseNode.sendLatest(&pb.SensorStateResponse{Key: 3, State: 24.5})
	waitState(t, in, "sensor.noise_node_room_temp", "24.5")

	// 4. Unexpected disconnect -> unavailable, then automatic Noise reconnect -> restored.
	noiseNode.dropConnections()
	waitState(t, in, "switch.noise_node_relay", "unavailable")
	waitState(t, in, "sensor.noise_node_room_temp", "unavailable")

	noiseNode.waitMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.SubscribeHomeAssistantStatesRequest)
		return ok
	})
	noiseNode.sendLatest(&pb.SensorStateResponse{Key: 3, State: 25.0})
	waitState(t, in, "sensor.noise_node_room_temp", "25.0")
	waitState(t, in, "switch.noise_node_relay", "off")

	// 5. Deep-sleep disconnect + full hago restart while both nodes are offline.
	sleepNode.sendLatest(&pb.DisconnectRequest{})
	time.Sleep(150 * time.Millisecond)
	if st := in.Hass.States.Get("sensor.sleep_node_battery"); st == nil || st.State != "88.5" {
		t.Fatalf("after expected deep-sleep disconnect: battery = %v, want 88.5", st)
	}
	sleepNode.close()
	noiseAddr := fmt.Sprintf("%s:%d", nh, np)
	noiseNode.close()

	// Ensure config entries & esphome storage flushed, then stop and restart hago.
	in.Stop(context.Background())

	restarted, err := Start(Options{ConfigDir: d.dir, HTTP: true, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("restart Start: %v", err)
	}
	defer restarted.Stop(context.Background())

	// Sleep node must boot from cached snapshot with battery=88.5 despite being unreachable.
	waitState(t, restarted, "sensor.sleep_node_battery", "88.5")
	// Non-deep-sleep node must boot unavailable while offline.
	waitState(t, restarted, "sensor.noise_node_room_temp", "unavailable")

	// Bring noiseNode back on same port -> reconnects over Noise and resumes Lovelace control.
	revived := buildStage7NoiseNode(t, noiseAddr, func(fn *espFakeNode) {
		fn.initialStates = []proto.Message{
			&pb.SwitchStateResponse{Key: 1, State: false},
			&pb.LightStateResponse{Key: 2, State: false, Brightness: 0},
			&pb.SensorStateResponse{Key: 3, State: 26.0},
		}
	})
	revived.waitMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.SubscribeHomeAssistantStatesRequest)
		return ok
	})
	waitState(t, restarted, "sensor.noise_node_room_temp", "26.0")

	revWS := dialStage5WS(t, base, token)
	revWS.call(t, "call_service", map[string]any{
		"domain":  "switch",
		"service": "turn_on",
		"target":  map[string]any{"entity_id": "switch.noise_node_relay"},
	})
	revived.waitMsg(t, func(m proto.Message) bool {
		c, ok := m.(*pb.SwitchCommandRequest)
		return ok && c.Key == 1 && c.State
	})
}

// TestStage7ExitCheckBrowser drives the Lovelace UI in headless Chrome against a
// Noise-encrypted ESPHome node (skipped when no Chrome binary is found).
func TestStage7ExitCheckBrowser(t *testing.T) {
	t.Parallel()
	chromeBin := findChromeBinary()
	if chromeBin == "" {
		t.Skip("no headless Chrome binary found")
	}

	noiseNode := buildStage7NoiseNode(t, "127.0.0.1:0")
	nh, np := noiseNode.hostPort()
	entryJSON := fmt.Sprintf(`{
  "version": 1,
  "minor_version": 5,
  "key": "core.config_entries",
  "data": {
    "entries": [{
      "created_at": "2026-10-01T10:00:00.000000+00:00",
      "data": {"host": %q, "port": %d, "noise_psk": %q, "password": "", "device_name": "noise_node"},
      "disabled_by": null,
      "discovery_keys": {},
      "domain": "esphome",
      "entry_id": "01JSTAGE7BROWSER0000000001",
      "minor_version": 1,
      "modified_at": "2026-10-01T10:00:00.000000+00:00",
      "options": {"allow_service_calls": false},
      "pref_disable_new_entities": false,
      "pref_disable_polling": false,
      "source": "user",
      "subentries": [],
      "title": "Noise Node",
      "unique_id": "aa:bb:cc:dd:ee:70",
      "version": 1
    }]
  }
}`, nh, np, espPSKValid1)

	d, base := httpInstance(t, wsStorageKeys, "", func(dir string) {
		_ = os.WriteFile(filepath.Join(dir, ".storage", "core.config_entries"), []byte(entryJSON), 0o600)
	})
	in := d.in
	waitState(t, in, "sensor.noise_node_room_temp", "22.0")

	token := wsLogin(t, base, base+"/", "owner", "hago-golden-password")
	ws := dialStage5WS(t, base, token)
	ws.call(t, "lovelace/config/save", map[string]any{
		"config": map[string]any{
			"title": "ESPHome Browser",
			"views": []any{
				map[string]any{
					"title": "Main",
					"cards": []any{
						map[string]any{
							"type":     "entities",
							"entities": []any{"switch.noise_node_relay", "sensor.noise_node_room_temp"},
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
		if ok, _ := eval(`Boolean(document.querySelector('home-assistant')?.hass?.states?.['switch.noise_node_relay'])`).(bool); ok {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if ok, _ := eval(`Boolean(document.querySelector('home-assistant')?.hass?.states?.['switch.noise_node_relay'])`).(bool); !ok {
		t.Fatal("Lovelace frontend did not load switch.noise_node_relay")
	}

	eval(`document.querySelector('home-assistant').hass.callService('switch', 'turn_on', {entity_id: 'switch.noise_node_relay'})`)
	noiseNode.waitMsg(t, func(m proto.Message) bool {
		c, ok := m.(*pb.SwitchCommandRequest)
		return ok && c.Key == 1 && c.State
	})
	if len(pageExceptions) > 0 {
		t.Fatalf("unexpected Chrome page exceptions: %v", pageExceptions)
	}
}

// TestStage7ExitCheckHost connects to a live ESPHome device when
// HAGO_ESPHOME_HOST is set (optional HAGO_ESPHOME_PORT, HAGO_ESPHOME_PSK).
func TestStage7ExitCheckHost(t *testing.T) {
	host := os.Getenv("HAGO_ESPHOME_HOST")
	if host == "" {
		t.Skip("set HAGO_ESPHOME_HOST to test against a live or host-mode ESPHome device")
	}
	port := int64(esphome.DefaultPort)
	if p := os.Getenv("HAGO_ESPHOME_PORT"); p != "" {
		if v, err := strconv.Atoi(p); err == nil && v > 0 {
			port = int64(v)
		}
	}
	psk := os.Getenv("HAGO_ESPHOME_PSK")

	d, base := httpInstance(t, wsStorageKeys, "")
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	_, s0 := espFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": esphome.Domain})
	fid := s0["flow_id"].(string)
	_, s1 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"host": host, "port": port})
	if s1["step_id"] == "encryption_key" {
		if psk == "" {
			t.Fatal("device requires Noise PSK; set HAGO_ESPHOME_PSK")
		}
		_, s1 = espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"noise_psk": psk})
	}
	if s1["type"] != "create_entry" {
		t.Fatalf("unexpected flow completion for %s:%d: %v", host, port, s1)
	}

	deadline := time.Now().Add(10 * time.Second)
	var ents []*pyval.Dict
	_ = ents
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
		time.Sleep(100 * time.Millisecond)
	}
	if count == 0 {
		t.Fatalf("no available states received from live ESPHome device %s:%d", host, port)
	}
	_ = http.StatusOK
	_ = core.SetOptions{}
}
