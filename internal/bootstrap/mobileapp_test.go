package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/components/mobileapp"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func httpPostJSON(t *testing.T, url string, body any, bearer string) (int, map[string]any, string) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", url, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, string(raw)
}

func TestMobileAppEndToEndAndPersistence(t *testing.T) {
	yamlCfg := "" +
		"homeassistant:\n" +
		"  latitude: 37.7749\n" +
		"  longitude: -122.4194\n" +
		"  elevation: 16\n" +
		"  unit_system: metric\n" +
		"mobile_app:\n" +
		"zone:\n" +
		"  - name: Work\n" +
		"    latitude: 37.79\n" +
		"    longitude: -122.40\n" +
		"    radius: 150\n"

	d, base := httpInstance(t, append(wsStorageKeys, "person"), yamlCfg)
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	var ownerUserID string
	for _, u := range in.Auth.Users() {
		if u.IsOwner() {
			ownerUserID = u.UserID()
			break
		}
	}
	if ownerUserID == "" {
		t.Fatal("owner user not found")
	}

	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	wsRead := func() map[string]any {
		t.Helper()
		frame, _, ok := recvFrame(ws, 5*time.Second)
		if !ok {
			t.Fatal("no ws frame")
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(frame), &m); err != nil {
			t.Fatalf("%v: %s", err, frame)
		}
		return m
	}
	wsSend := func(m map[string]any) {
		t.Helper()
		b, _ := json.Marshal(m)
		if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}
	wsRead() // auth_required
	wsSend(map[string]any{"type": "auth", "access_token": token})
	if m := wsRead(); m["type"] != "auth_ok" {
		t.Fatalf("ws auth: %v", m)
	}
	wsID := 0
	wsCall := func(typ string, kv ...any) map[string]any {
		t.Helper()
		wsID++
		m := map[string]any{"id": wsID, "type": typ}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		wsSend(m)
		return wsRead()
	}

	// 0. User-initiated config flow aborts with install_app.
	flowRes, err := in.ConfigEntries.Flows().Init(mobileapp.Domain, pyval.DictOf("source", "user"), nil)
	if err != nil {
		t.Fatalf("Flows.Init user: %v", err)
	}
	if flowRes.Reason != "install_app" {
		t.Errorf("user flow abort reason = %q, want install_app", flowRes.Reason)
	}

	// 1. Unauthenticated / invalid registration requests fail.
	if code, _, _ := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{}, ""); code != 401 {
		t.Errorf("unauth registration = %d, want 401", code)
	}
	if code, _, _ := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{"app_id": "x"}, token); code != 400 {
		t.Errorf("invalid registration = %d, want 400", code)
	}

	// 2. Plain registration with push_websocket_channel=true.
	regBody := map[string]any{
		"app_id":              "io.homeassistant.companion.ios",
		"app_name":            "Home Assistant",
		"app_version":         "2026.1",
		"device_name":         "Test Phone",
		"device_id":           "phone-1",
		"manufacturer":        "Apple",
		"model":               "iPhone 16",
		"os_name":             "iOS",
		"os_version":          "19.0",
		"supports_encryption": false,
		"app_data": map[string]any{
			"push_websocket_channel": true,
		},
	}
	code, regResp, rawResp := httpPostJSON(t, base+"/api/mobile_app/registrations", regBody, token)
	if code != 201 {
		t.Fatalf("registration status = %d, body=%s", code, rawResp)
	}
	whID, _ := regResp["webhook_id"].(string)
	if whID == "" {
		t.Fatalf("missing webhook_id: %v", regResp)
	}
	if regResp["secret"] != nil {
		t.Errorf("expected nil secret before encryption enabled, got %v", regResp["secret"])
	}

	// Check device_tracker entity and person linkage.
	if dt := in.Hass.States.Get("device_tracker.test_phone"); dt == nil {
		t.Fatal("device_tracker.test_phone not created")
	}
	if ps := in.Hass.States.All("person"); len(ps) > 0 {
		found := false
		for _, p := range ps {
			if dtAttr, ok := p.Attributes.GetStr("device_trackers"); ok {
				if l, ok := dtAttr.(*pyval.List); ok {
					for _, item := range l.Items {
						if pyval.Str(item) == "device_tracker.test_phone" {
							found = true
						}
					}
				}
			}
		}
		if !found {
			t.Error("device_tracker.test_phone not linked to person")
		}
	}

	// 3. Verify DeviceAction "notify" is listed and exposes message/title capabilities.
	maEntries := in.ConfigEntries.Entries(mobileapp.Domain, false, false)
	if len(maEntries) != 1 {
		t.Fatalf("mobile_app entries = %d, want 1", len(maEntries))
	}
	devs := in.Registries.Devices.ForConfigEntry(maEntries[0].EntryID)
	if len(devs) != 1 {
		t.Fatalf("mobile_app devices = %d, want 1", len(devs))
	}
	devID := devs[0].ID

	actList := wsCall("device_automation/action/list", "device_id", devID)
	if actList["success"] != true {
		t.Fatalf("device_automation/action/list failed: %v", actList)
	}
	actions := actList["result"].([]any)
	if len(actions) != 1 || actions[0].(map[string]any)["type"] != "notify" {
		t.Fatalf("unexpected device actions: %v", actions)
	}
	actCaps := wsCall("device_automation/action/capabilities", "action", actions[0])
	if actCaps["success"] != true {
		t.Fatalf("device_automation/action/capabilities failed: %v", actCaps)
	}
	extraFields := actCaps["result"].(map[string]any)["extra_fields"].([]any)
	if len(extraFields) != 2 {
		t.Errorf("expected 2 capability extra_fields (message, title), got %v", extraFields)
	}

	// 4. Plain webhook: update_location (GPS in Work zone, plus altitude/speed).
	code, _, rawResp = httpPostJSON(t, base+"/api/webhook/"+whID, map[string]any{
		"type": "update_location",
		"data": map[string]any{
			"gps":               []float64{37.79, -122.40},
			"gps_accuracy":      10,
			"battery":           87,
			"altitude":          42.5,
			"speed":             5,
			"course":            180,
			"vertical_accuracy": 3,
		},
	}, "")
	if code != 200 {
		t.Fatalf("update_location = %d (%s)", code, rawResp)
	}
	dtState := in.Hass.States.Get("device_tracker.test_phone")
	if dtState == nil || dtState.State != "Work" {
		t.Fatalf("device_tracker state = %v, want Work", dtState)
	}
	if alt, _ := dtState.Attributes.GetStr("altitude"); alt != 42.5 {
		t.Errorf("altitude = %v, want 42.5", alt)
	}

	// 5. enable_encryption & refuse plaintext & duplicate enable_encryption.
	code, encResp, rawResp := httpPostJSON(t, base+"/api/webhook/"+whID, map[string]any{
		"type": "enable_encryption",
	}, "")
	if code != 200 {
		t.Fatalf("enable_encryption = %d (%s)", code, rawResp)
	}
	secret, _ := encResp["secret"].(string)
	if len(secret) != 64 {
		t.Fatalf("enable_encryption secret = %q", secret)
	}
	if code, errObj, _ := httpPostJSON(t, base+"/api/webhook/"+whID, map[string]any{"type": "get_config"}, ""); code != 400 || errObj["error"].(map[string]any)["code"] != "encryption_required" {
		t.Fatalf("expected encryption_required 400, got %d %v", code, errObj)
	}

	callEnc := func(whType string, payload any, legacy bool) (int, any) {
		t.Helper()
		var encData string
		var err error
		if payload != nil {
			pb, _ := json.Marshal(payload)
			pyVal, perr := pyval.FromJSON(pb)
			if perr != nil {
				t.Fatal(perr)
			}
			encData, err = mobileapp.EncryptPayload(secret, legacy, pyVal)
			if err != nil {
				t.Fatal(err)
			}
		} else {
			encData, err = mobileapp.EncryptPayload(secret, legacy, pyval.NewDict())
			if err != nil {
				t.Fatal(err)
			}
		}
		code, respMap, raw := httpPostJSON(t, base+"/api/webhook/"+whID, map[string]any{
			"type":           whType,
			"encrypted":      true,
			"encrypted_data": encData,
		}, "")
		if encStr, ok := respMap["encrypted_data"].(string); ok {
			var dec any
			if legacy {
				dec, err = mobileapp.DecryptPayloadLegacy(secret, encStr)
			} else {
				dec, err = mobileapp.DecryptPayload(secret, encStr)
			}
			if err != nil {
				t.Fatalf("decrypt response (%s, legacy=%v): %v (raw=%s)", whType, legacy, err, raw)
			}
			return code, dec
		}
		return code, respMap
	}

	// Duplicate enable_encryption fails even when encrypted.
	if code, errBody := callEnc("enable_encryption", map[string]any{}, true); code != 400 {
		t.Fatalf("duplicate enable_encryption = %d %v, want 400", code, errBody)
	}

	// 6. Test legacy encrypted request first (while no_legacy_encryption not yet set),
	// then current hex encrypted request (which sets no_legacy_encryption=true).
	code, zonesDec := callEnc("get_zones", map[string]any{}, true)
	if code != 200 {
		t.Fatalf("get_zones = %d", code)
	}
	zList, ok := zonesDec.(*pyval.List)
	if !ok || len(zList.Items) < 2 {
		t.Fatalf("get_zones = %v", zonesDec)
	}

	code, updRegDec := callEnc("update_registration", map[string]any{
		"app_version":  "2026.2",
		"device_name":  "Test Phone Pro",
		"manufacturer": "Apple",
		"model":        "iPhone 17",
		"os_version":   "19.1",
	}, false)
	if code != 200 {
		t.Fatalf("update_registration = %d", code)
	}
	if dr, ok := updRegDec.(*pyval.Dict); !ok {
		t.Fatalf("update_registration resp = %v", updRegDec)
	} else if dn, _ := dr.GetStr("device_name"); pyval.Str(dn) != "Test Phone Pro" {
		t.Errorf("updated device_name = %v", dn)
	}

	// 7. register_sensor (sensor + binary_sensor + disabled sensor) & update_sensor_states.
	if code, _ := callEnc("register_sensor", map[string]any{
		"type":                "sensor",
		"unique_id":           "battery_level",
		"name":                "Battery Level",
		"device_class":        "battery",
		"state_class":         "measurement",
		"unit_of_measurement": "%",
		"state":               87,
		"icon":                "mdi:battery-90",
		"attributes":          map[string]any{"low_power": false},
	}, false); code != 201 {
		t.Fatalf("register_sensor = %d", code)
	}
	if code, _ := callEnc("register_sensor", map[string]any{
		"type":         "binary_sensor",
		"unique_id":    "focus_mode",
		"name":         "Focus Mode",
		"device_class": "running",
		"state":        true,
	}, false); code != 201 {
		t.Fatalf("register_binary_sensor = %d", code)
	}
	if code, _ := callEnc("register_sensor", map[string]any{
		"type":      "sensor",
		"unique_id": "disabled_metric",
		"name":      "Disabled Metric",
		"disabled":  true,
		"state":     "off",
	}, false); code != 201 {
		t.Fatalf("register_disabled_sensor = %d", code)
	}

	if st := in.Hass.States.Get("sensor.test_phone_pro_battery_level"); st == nil || st.State != "87" {
		t.Fatalf("sensor state = %v, want 87", st)
	}
	if st := in.Hass.States.Get("binary_sensor.test_phone_pro_focus_mode"); st == nil || st.State != "on" {
		t.Fatalf("binary_sensor state = %v, want on", st)
	}

	code, updStatesDec := callEnc("update_sensor_states", []any{
		map[string]any{
			"type":       "sensor",
			"unique_id":  "battery_level",
			"state":      55,
			"icon":       "mdi:battery-50",
			"attributes": map[string]any{"low_power": true},
		},
		map[string]any{
			"type":      "binary_sensor",
			"unique_id": "focus_mode",
			"state":     false,
		},
		map[string]any{
			"type":      "sensor",
			"unique_id": "disabled_metric",
			"state":     "still_disabled",
		},
		map[string]any{
			"type":      "sensor",
			"unique_id": "missing_sensor",
			"state":     1,
		},
	}, false)
	if code != 200 {
		t.Fatalf("update_sensor_states = %d", code)
	}
	usd := updStatesDec.(*pyval.Dict)
	if dis, _ := usd.GetStr("disabled_metric"); dis.(*pyval.Dict) == nil {
		t.Fatalf("missing disabled_metric resp: %v", usd)
	} else if v, _ := dis.(*pyval.Dict).GetStr("is_disabled"); v != true {
		t.Errorf("expected is_disabled=true, got %v", dis)
	}
	if miss, _ := usd.GetStr("missing_sensor"); miss.(*pyval.Dict) == nil {
		t.Fatalf("missing missing_sensor resp")
	} else if okv, _ := miss.(*pyval.Dict).GetStr("success"); okv != false {
		t.Errorf("expected success=false for unregistered sensor, got %v", miss)
	}
	if st := in.Hass.States.Get("sensor.test_phone_pro_battery_level"); st == nil || st.State != "55" {
		t.Fatalf("updated sensor state = %v, want 55", st)
	}
	if st := in.Hass.States.Get("binary_sensor.test_phone_pro_focus_mode"); st == nil || st.State != "off" {
		t.Fatalf("updated binary_sensor state = %v, want off", st)
	}

	// 8. get_config strips webhook prefix from sensor unique IDs.
	code, cfgDec := callEnc("get_config", map[string]any{}, false)
	if code != 200 {
		t.Fatalf("get_config = %d", code)
	}
	cfgMap := cfgDec.(*pyval.Dict)
	if did, _ := cfgMap.GetStr("hass_device_id"); pyval.Str(did) != devID {
		t.Errorf("hass_device_id = %v, want %s", did, devID)
	}
	entsVal, _ := cfgMap.GetStr("entities")
	entsMap := entsVal.(*pyval.Dict)
	if _, ok := entsMap.GetStr("battery_level"); !ok {
		t.Errorf("expected stripped battery_level in entities: %v", entsMap)
	}
	if dm, ok := entsMap.GetStr("disabled_metric"); !ok {
		t.Errorf("expected disabled_metric in entities: %v", entsMap)
	} else if dis, _ := dm.(*pyval.Dict).GetStr("disabled"); dis != true {
		t.Errorf("disabled_metric disabled = %v, want true", dis)
	}

	// 9. render_template
	code, tplDec := callEnc("render_template", map[string]any{
		"bat": map[string]any{
			"template":  "Battery {{ states('sensor.test_phone_pro_battery_level') }} {{ extra }}",
			"variables": map[string]any{"extra": "%"},
		},
		"bad": map[string]any{
			"template": "{{ 1 / 0 }}",
		},
	}, false)
	if code != 200 {
		t.Fatalf("render_template = %d", code)
	}
	tplDict := tplDec.(*pyval.Dict)
	if b, _ := tplDict.GetStr("bat"); pyval.Str(b) != "Battery 55 %" {
		t.Errorf("rendered template = %q", pyval.Str(b))
	}
	if bad, _ := tplDict.GetStr("bad"); bad.(*pyval.Dict) == nil {
		t.Errorf("expected error dict for bad template, got %v", bad)
	}

	// 10. fire_event & call_service & scan_tag & stream_camera stub
	fired := make(chan *core.Event, 1)
	in.Hass.Bus.ListenOnce("mobile_test_ev", func(ev *core.Event) { fired <- ev })
	if code, _ := callEnc("fire_event", map[string]any{
		"event_type": "mobile_test_ev",
		"event_data": map[string]any{"k": "v"},
	}, false); code != 200 {
		t.Fatalf("fire_event = %d", code)
	}
	select {
	case ev := <-fired:
		if ev.Context == nil || ev.Context.UserID != ownerUserID {
			t.Errorf("fire_event context UserID = %v", ev.Context)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for fire_event")
	}

	if code, _ := callEnc("call_service", map[string]any{
		"domain":       "persistent_notification",
		"service":      "create",
		"service_data": map[string]any{"message": "hi from app", "notification_id": "m1"},
	}, false); code != 200 {
		t.Fatalf("call_service = %d", code)
	}
	if code, _ := callEnc("call_service", map[string]any{
		"domain":  "nonexistent",
		"service": "nope",
	}, false); code != 400 {
		t.Errorf("invalid call_service = %d, want 400", code)
	}

	tagCh := make(chan *core.Event, 1)
	in.Hass.Bus.ListenOnce("tag_scanned", func(ev *core.Event) { tagCh <- ev })
	if code, _ := callEnc("scan_tag", map[string]any{"tag_id": "front-door-nfc"}, false); code != 200 {
		t.Fatalf("scan_tag = %d", code)
	}
	select {
	case ev := <-tagCh:
		if did, _ := ev.Data.GetStr("device_id"); pyval.Str(did) != devID {
			t.Errorf("tag_scanned device_id = %v, want %s", did, devID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for tag_scanned")
	}

	if code, stCam := callEnc("stream_camera", map[string]any{"camera_entity_id": "camera.missing"}, false); code != 400 {
		t.Errorf("missing stream_camera = %d %v, want 400", code, stCam)
	}
	_ = in.Hass.States.Set("camera.front", "idle", pyval.NewDict(), core.SetOptions{})
	code, stCamOK := callEnc("stream_camera", map[string]any{"camera_entity_id": "camera.front"}, false)
	if code != 200 {
		t.Fatalf("stream_camera = %d", code)
	}
	if scMap, ok := stCamOK.(*pyval.Dict); !ok {
		t.Fatalf("stream_camera resp = %v", stCamOK)
	} else {
		if mp, _ := scMap.GetStr("mjpeg_path"); pyval.Str(mp) != "/api/camera_proxy_stream/camera.front" {
			t.Errorf("mjpeg_path = %v", mp)
		}
		if hp, ok := scMap.GetStr("hls_path"); !ok || hp != nil {
			t.Errorf("hls_path = %v (present=%v), want nil", hp, ok)
		}
	}

	// 11. Logbook event for ios.zone_entered
	if err := in.Hass.Bus.Fire("ios.zone_entered", pyval.DictOf("zone", "zone.work", "sourceDeviceName", "Test Phone Pro"), core.OriginLocal, nil); err != nil {
		t.Fatalf("fire ios.zone_entered: %v", err)
	}

	// 12. Re-registration retires old webhook ID (410 Gone) and migrates sensors.
	oldWhID := whID
	code, regResp2, raw2 := httpPostJSON(t, base+"/api/mobile_app/registrations", regBody, token)
	if code != 201 {
		t.Fatalf("re-registration = %d (%s)", code, raw2)
	}
	whID = regResp2["webhook_id"].(string)
	if whID == oldWhID {
		t.Fatal("re-registration reused old webhook_id")
	}
	if oldCode, _, _ := httpPostJSON(t, base+"/api/webhook/"+oldWhID, map[string]any{"type": "get_config"}, ""); oldCode != 410 {
		t.Errorf("retired webhook = %d, want 410", oldCode)
	}

	// 13. Restart instance and verify restored device_tracker, sensor, binary_sensor, and retired 410 webhook.
	in.Stop(context.Background())

	in2, err := Start(Options{ConfigDir: d.dir, HTTP: true, Offline: true})
	if err != nil {
		t.Fatalf("Start restart: %v", err)
	}
	defer in2.Stop(context.Background())
	base2 := "http://" + in2.HTTP.Addrs()[0].String()

	if dt2 := in2.Hass.States.Get("device_tracker.test_phone"); dt2 == nil || dt2.State != "Work" {
		t.Errorf("restored device_tracker state = %v, want Work", dt2)
	}
	if s2 := in2.Hass.States.Get("sensor.test_phone_pro_battery_level"); s2 == nil || s2.State != "55" {
		t.Errorf("restored sensor state = %v, want 55", s2)
	} else {
		if ic, _ := s2.Attributes.GetStr("icon"); pyval.Str(ic) != "mdi:battery-50" {
			t.Errorf("restored sensor icon = %v", ic)
		}
		if lp, _ := s2.Attributes.GetStr("low_power"); lp != true {
			t.Errorf("restored sensor attribute low_power = %v", lp)
		}
	}
	if bs2 := in2.Hass.States.Get("binary_sensor.test_phone_pro_focus_mode"); bs2 == nil || bs2.State != "off" {
		t.Errorf("restored binary_sensor state = %v, want off", bs2)
	}
	if oldCode2, _, _ := httpPostJSON(t, base2+"/api/webhook/"+oldWhID, map[string]any{"type": "get_config"}, ""); oldCode2 != 410 {
		t.Errorf("retired webhook after restart = %d, want 410", oldCode2)
	}

	// Verify moved sensor still updates cleanly under new webhook_id after restart.
	code, updAfterRestart, rawUpd := httpPostJSON(t, base2+"/api/webhook/"+whID, map[string]any{
		"type": "update_sensor_states",
		"data": []any{
			map[string]any{"type": "sensor", "unique_id": "battery_level", "state": 99},
		},
	}, "")
	if code != 200 || strings.Contains(rawUpd, "not_registered") {
		t.Fatalf("update after restart failed: %d %v (%s)", code, updAfterRestart, rawUpd)
	}
	if s3 := in2.Hass.States.Get("sensor.test_phone_pro_battery_level"); s3 == nil || s3.State != "99" {
		t.Errorf("sensor after restart update = %v, want 99", s3)
	}
}

func TestMobileAppUserRemovalAndEdgeCases(t *testing.T) {
	yamlCfg := "" +
		"mobile_app:\n" +
		"zone:\n" +
		"  - name: Office\n" +
		"    latitude: 37.80\n" +
		"    longitude: -122.41\n" +
		"    radius: 100\n"
	d, base := httpInstance(t, wsStorageKeys, yamlCfg)
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")

	// Create a second non-owner user so we can remove it!
	u2, err := in.Auth.CreateUser("Mobile User", nil, nil)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	// Verify empty-slug device_name falls back to device_id and omitted device_id generates one.
	code, resp1, raw1 := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{
		"app_id":       "org.example.app",
		"app_name":     "App",
		"app_version":  "1.0",
		"device_name":  "!!!",
		"device_id":    "fallback-dev",
		"manufacturer": "Google",
		"model":        "Pixel",
		"os_name":      "Android",
	}, token)
	if code != 201 {
		t.Fatalf("reg1 = %d (%s)", code, raw1)
	}
	wh1 := resp1["webhook_id"].(string)
	if dt := in.Hass.States.Get("device_tracker.fallback_dev"); dt == nil {
		t.Fatal("expected fallback_dev tracker")
	}

	// location_name: "home" and in_zones override, date/timestamp/unavailable sensors.
	if c, _, _ := httpPostJSON(t, base+"/api/webhook/"+wh1, map[string]any{
		"type": "update_location",
		"data": map[string]any{"location_name": "home"},
	}, ""); c != 200 {
		t.Fatalf("update_location home = %d", c)
	}
	if st := in.Hass.States.Get("device_tracker.fallback_dev"); st == nil || st.State != "home" {
		t.Errorf("location_name=home state = %v", st)
	}
	if c, _, _ := httpPostJSON(t, base+"/api/webhook/"+wh1, map[string]any{
		"type": "update_location",
		"data": map[string]any{"location_name": "home", "in_zones": []string{"zone.office"}},
	}, ""); c != 200 {
		t.Fatalf("update_location in_zones = %d", c)
	}
	if st := in.Hass.States.Get("device_tracker.fallback_dev"); st == nil || st.State != "Office" {
		t.Errorf("in_zones override state = %v, want Office", st)
	}

	if c, _, r := httpPostJSON(t, base+"/api/webhook/"+wh1, map[string]any{
		"type": "register_sensor",
		"data": map[string]any{
			"type":         "sensor",
			"unique_id":    "next_alarm",
			"name":         "Next Alarm",
			"device_class": "timestamp",
			"state":        "2026-11-23T12:00:00Z",
		},
	}, ""); c != 201 {
		t.Fatalf("register timestamp sensor = %d (%s)", c, r)
	}
	if st := in.Hass.States.Get("sensor.fallback_dev_next_alarm"); st == nil || st.State != "2026-11-23T12:00:00+00:00" {
		t.Errorf("timestamp sensor = %v", st)
	}
	if c, _, _ := httpPostJSON(t, base+"/api/webhook/"+wh1, map[string]any{
		"type": "update_sensor_states",
		"data": map[string]any{"type": "sensor", "unique_id": "next_alarm", "state": "unavailable"},
	}, ""); c != 200 {
		t.Fatalf("unavailable update = %d", c)
	}
	if st := in.Hass.States.Get("sensor.fallback_dev_next_alarm"); st == nil || st.State != "unavailable" {
		t.Errorf("unavailable sensor = %v", st)
	}

	// Simulate user removal removing associated mobile_app config entry & retiring its webhook.
	entriesBefore := in.ConfigEntries.Entries(mobileapp.Domain, false, false)
	if len(entriesBefore) != 1 {
		t.Fatalf("entriesBefore = %d", len(entriesBefore))
	}
	// Re-point entry user_id to u2 via Update or create entry for u2, then remove u2.
	dataCopy := entriesBefore[0].Data().Copy()
	_ = dataCopy.Set("user_id", u2.UserID())
	if _, err := in.ConfigEntries.Update(entriesBefore[0], configentries.Update{Data: dataCopy}); err != nil {
		t.Fatalf("Update entry user_id: %v", err)
	}
	if err := in.Auth.RemoveUser(u2); err != nil {
		t.Fatalf("RemoveUser: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(in.ConfigEntries.Entries(mobileapp.Domain, false, false)) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rem := in.ConfigEntries.Entries(mobileapp.Domain, false, false); len(rem) != 0 {
		t.Fatalf("expected mobile_app entry removed after user deletion, got %d", len(rem))
	}
	if code410, _, _ := httpPostJSON(t, base+"/api/webhook/"+wh1, map[string]any{"type": "get_config"}, ""); code410 != 410 {
		t.Errorf("retired webhook after user removal = %d, want 410", code410)
	}
}
