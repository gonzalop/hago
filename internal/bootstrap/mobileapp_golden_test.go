package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/mobileapp"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func addGoldenKidUser(t *testing.T, in *Instance) {
	t.Helper()
	am := in.Auth
	prov, err := auth.HassProviderOf(am)
	if err != nil {
		t.Fatal(err)
	}
	if err := prov.AddAuth("kid", "kid-golden-password"); err != nil {
		t.Fatal(err)
	}
	kid, err := am.CreateUser("Kid", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := prov.GetOrCreateCredentials(pyval.DictOf("username", "kid"))
	if err != nil {
		t.Fatal(err)
	}
	if err := am.LinkUser(kid, cred); err != nil {
		t.Fatal(err)
	}
}

func snapshotHagoState(in *Instance, entityID string) map[string]any {
	st := in.Hass.States.Get(entityID)
	if st == nil {
		return nil
	}
	raw, err := pyval.Orjson(st.Attributes)
	if err != nil {
		return nil
	}
	var attrs map[string]any
	_ = json.Unmarshal(raw, &attrs)
	return map[string]any{
		"entity_id":  st.EntityID,
		"state":      st.State,
		"attributes": attrs,
	}
}

func jsonNormalize(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	_ = json.Unmarshal(b, &out)
	return out
}

func mustJSONBytes(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func assertGoldenEqual(t *testing.T, name string, got, want any) {
	t.Helper()
	gn := jsonNormalize(got)
	wn := jsonNormalize(want)
	if !reflect.DeepEqual(gn, wn) {
		gb, _ := json.MarshalIndent(gn, "", "  ")
		wb, _ := json.MarshalIndent(wn, "", "  ")
		t.Errorf("%s mismatch:\n got: %s\nwant: %s", name, gb, wb)
	}
}

// TestMobileAppGolden replays tools/golden/mobile_app_cases.py against hago.
func TestMobileAppGolden(t *testing.T) {
	t.Parallel()
	rawGolden, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "mobile_app", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(rawGolden, &want); err != nil {
		t.Fatal(err)
	}

	yamlCfg := `
homeassistant:
  auth_mfa_modules: []
  name: Golden Mobile
  latitude: 37.7749
  longitude: -122.4194
  elevation: 16
  unit_system: metric
  time_zone: UTC
zone:
  - name: Work
    latitude: 37.79
    longitude: -122.40
    radius: 150
mobile_app:
notify:
persistent_notification:
tag:
device_automation:
input_boolean:
  test_switch:
    name: Test Switch
`
	d, base := httpInstance(t, append(wsStorageKeys, "person"), yamlCfg)
	in := d.in
	addGoldenKidUser(t, in)

	ownerTok := wsLogin(t, base, "http://127.0.0.1:8123/", "owner", "hago-golden-password")
	kidTok := wsLogin(t, base, "http://127.0.0.1:8123/", "kid", "kid-golden-password")

	var evMu sync.Mutex
	var capturedEvents []map[string]any
	for _, evType := range []string{"golden_mobile_event", "tag_scanned", "mobile_app_notification_action"} {
		typ := evType
		unsub, _ := in.Hass.Bus.Listen(typ, func(ev *core.Event) {
			b, _ := pyval.Orjson(ev.Data)
			var m map[string]any
			_ = json.Unmarshal(b, &m)
			delete(m, "device_id")
			evMu.Lock()
			capturedEvents = append(capturedEvents, map[string]any{
				"event_type": typ,
				"data":       m,
			})
			evMu.Unlock()
		}, nil)
		defer unsub()
	}

	// 1. Invalid & unauthenticated registration
	stInv, bodyInv, _ := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{"app_id": "x"}, ownerTok)
	if stInv != int(want["register_invalid"].([]any)[0].(float64)) || bodyInv["message"] == nil {
		t.Errorf("register_invalid = %d %v, want %v", stInv, bodyInv, want["register_invalid"])
	}
	stUnauth, _, _ := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{"app_id": "x"}, "")
	if stUnauth != int(want["register_unauth"].([]any)[0].(float64)) {
		t.Errorf("register_unauth = %d, want %v", stUnauth, want["register_unauth"])
	}

	// 2. Cleartext registration
	stClear, clearReg, rawClear := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{
		"app_id":              "io.hago.mobile_golden",
		"app_name":            "Golden App",
		"app_version":         "1.0.0",
		"device_name":         "Clear Phone",
		"manufacturer":        "Google",
		"model":               "Pixel 7",
		"device_id":           "clear-dev-1",
		"os_name":             "Android",
		"os_version":          "13",
		"supports_encryption": false,
		"app_data":            map[string]any{"foo": "bar"},
	}, ownerTok)
	if stClear != http.StatusCreated {
		t.Fatalf("register_clear = %d %s", stClear, rawClear)
	}
	in.Hass.BlockTillDone()
	whClear := clearReg["webhook_id"].(string)
	clearKeys := make([]string, 0, len(clearReg))
	for k := range clearReg {
		clearKeys = append(clearKeys, k)
	}
	sort.Strings(clearKeys)
	assertGoldenEqual(t, "register_clear", map[string]any{
		"status":        stClear,
		"keys":          clearKeys,
		"cloudhook_url": clearReg["cloudhook_url"],
		"remote_ui_url": clearReg["remote_ui_url"],
		"secret":        clearReg["secret"],
		"tracker_state": snapshotHagoState(in, "device_tracker.clear_phone"),
	}, want["register_clear"])

	// 3. Encrypted registration + push_websocket_channel
	stEnc, encReg, rawEnc := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{
		"app_id":              "io.hago.mobile_golden",
		"app_name":            "Golden App",
		"app_version":         "1.0.0",
		"device_name":         "Pixel Phone",
		"manufacturer":        "Google",
		"model":               "Pixel 8",
		"device_id":           "enc-dev-1",
		"os_name":             "Android",
		"os_version":          "14",
		"supports_encryption": true,
		"app_data":            map[string]any{"push_websocket_channel": true},
	}, ownerTok)
	if stEnc != http.StatusCreated {
		t.Fatalf("register_enc = %d %s", stEnc, rawEnc)
	}
	in.Hass.BlockTillDone()
	whEnc := encReg["webhook_id"].(string)
	secretEnc := encReg["secret"].(string)
	encKeys := make([]string, 0, len(encReg))
	for k := range encReg {
		encKeys = append(encKeys, k)
	}
	sort.Strings(encKeys)
	encEntry := in.ConfigEntries.EntryForUniqueID(mobileapp.Domain, "io.hago.mobile_golden-enc-dev-1")
	if encEntry == nil {
		t.Fatal("config entry for enc-dev-1 not found")
	}
	devEnc := in.Registries.Devices.GetDeviceByIdentifier([2]string{mobileapp.Domain, "enc-dev-1"}, encEntry.EntryID)
	if devEnc == nil {
		t.Fatal("device enc-dev-1 not registered")
	}
	assertGoldenEqual(t, "register_enc", map[string]any{
		"status":        stEnc,
		"keys":          encKeys,
		"secret_len":    len(secretEnc),
		"cloudhook_url": encReg["cloudhook_url"],
		"remote_ui_url": encReg["remote_ui_url"],
		"device": map[string]any{
			"manufacturer": devEnc.Manufacturer,
			"model":        devEnc.Model,
			"name":         devEnc.Name,
			"sw_version":   devEnc.SWVersion,
		},
		"notify_service_registered": in.Hass.Services.Has("notify", "mobile_app_pixel_phone"),
		"notify_entity":             snapshotHagoState(in, "notify.pixel_phone"),
		"tracker_state":             snapshotHagoState(in, "device_tracker.pixel_phone"),
	}, want["register_enc"])

	callEnc := func(wh, sec, typ string, data any) (int, any) {
		t.Helper()
		inner := any(map[string]any{})
		if data != nil {
			inner = data
		}
		pv, err := pyval.FromJSON(mustJSONBytes(t, inner))
		if err != nil {
			t.Fatal(err)
		}
		encStr, err := mobileapp.EncryptPayload(sec, false, pv)
		if err != nil {
			t.Fatal(err)
		}
		stCode, bodyMap, raw := httpPostJSON(t, base+"/api/webhook/"+wh, map[string]any{
			"type":           typ,
			"encrypted":      true,
			"encrypted_data": encStr,
		}, "")
		if bodyMap != nil {
			if isEnc, _ := bodyMap["encrypted"].(bool); isEnc {
				dec, err := mobileapp.DecryptPayload(sec, bodyMap["encrypted_data"].(string))
				if err != nil {
					dec, err = mobileapp.DecryptPayloadLegacy(sec, bodyMap["encrypted_data"].(string))
				}
				if err != nil {
					t.Fatalf("%s decrypt response: %v (%s)", typ, err, raw)
				}
				b, _ := pyval.Orjson(dec)
				var out any
				_ = json.Unmarshal(b, &out)
				return stCode, out
			}
			return stCode, bodyMap
		}
		var rawAny any
		_ = json.Unmarshal([]byte(raw), &rawAny)
		return stCode, rawAny
	}

	// 4. Unencrypted call to encrypted webhook rejected
	stUnenc, bodyUnenc, _ := httpPostJSON(t, base+"/api/webhook/"+whEnc, map[string]any{"type": "get_config"}, "")
	assertGoldenEqual(t, "wh_unencrypted_rejected", []any{stUnenc, bodyUnenc}, want["wh_unencrypted_rejected"])

	// 5. get_config & get_zones
	stCfg, cfgRaw := callEnc(whEnc, secretEnc, "get_config", nil)
	cfgMap, _ := cfgRaw.(map[string]any)
	comps, _ := cfgMap["components"].([]any)
	hasCore := true
	for _, c := range []string{"mobile_app", "webhook", "person", "zone"} {
		if !slices.Contains(comps, any(c)) {
			hasCore = false
		}
	}
	assertGoldenEqual(t, "wh_get_config", []any{
		stCfg,
		map[string]any{
			"elevation":           cfgMap["elevation"],
			"latitude":            cfgMap["latitude"],
			"longitude":           cfgMap["longitude"],
			"location_name":       cfgMap["location_name"],
			"time_zone":           cfgMap["time_zone"],
			"unit_system":         cfgMap["unit_system"],
			"theme_color":         cfgMap["theme_color"],
			"has_core_components": hasCore,
			"entities":            cfgMap["entities"],
		},
	}, want["wh_get_config"])

	stZ, zRaw := callEnc(whEnc, secretEnc, "get_zones", nil)
	zList, _ := zRaw.([]any)
	sort.Slice(zList, func(i, j int) bool {
		return zList[i].(map[string]any)["entity_id"].(string) < zList[j].(map[string]any)["entity_id"].(string)
	})
	zOut := make([]any, 0, len(zList))
	for _, item := range zList {
		m := item.(map[string]any)
		zOut = append(zOut, map[string]any{
			"entity_id":  m["entity_id"],
			"state":      m["state"],
			"attributes": m["attributes"],
		})
	}
	assertGoldenEqual(t, "wh_get_zones", []any{stZ, zOut}, want["wh_get_zones"])

	// 6. update_registration & enable_encryption
	stUpdReg, updRegBody := callEnc(whEnc, secretEnc, "update_registration", map[string]any{
		"app_data":     map[string]any{"push_websocket_channel": true},
		"app_version":  "2.0.0",
		"device_name":  "Pixel Phone",
		"manufacturer": "Google",
		"model":        "Pixel 8 Pro",
		"os_version":   "15",
	})
	assertGoldenEqual(t, "wh_update_registration", []any{stUpdReg, updRegBody}, want["wh_update_registration"])
	in.Hass.BlockTillDone()
	devUpd := in.Registries.Devices.GetDeviceByIdentifier([2]string{mobileapp.Domain, "enc-dev-1"}, encEntry.EntryID)
	assertGoldenEqual(t, "device_after_update", map[string]any{
		"model":      devUpd.Model,
		"sw_version": devUpd.SWVersion,
	}, want["device_after_update"])

	stEn1, en1Body, _ := httpPostJSON(t, base+"/api/webhook/"+whClear, map[string]any{"type": "enable_encryption"}, "")
	secClear, _ := en1Body["secret"].(string)
	assertGoldenEqual(t, "wh_enable_encryption_first", map[string]any{
		"status":     stEn1,
		"has_secret": secClear != "",
	}, want["wh_enable_encryption_first"])
	stEn2, en2Body := callEnc(whClear, secClear, "enable_encryption", nil)
	assertGoldenEqual(t, "wh_enable_encryption_second", []any{stEn2, en2Body}, want["wh_enable_encryption_second"])

	// 7. Location updates
	stLW, bodyLW := callEnc(whEnc, secretEnc, "update_location", map[string]any{
		"gps":          []float64{37.79, -122.40},
		"gps_accuracy": 10,
		"battery":      87,
	})
	assertGoldenEqual(t, "wh_location_work", []any{stLW, bodyLW}, want["wh_location_work"])
	in.Hass.BlockTillDone()
	assertGoldenEqual(t, "tracker_work", snapshotHagoState(in, "device_tracker.pixel_phone"), want["tracker_work"])

	stLA, bodyLA := callEnc(whEnc, secretEnc, "update_location", map[string]any{
		"gps":          []float64{37.70, -122.30},
		"gps_accuracy": 15,
	})
	assertGoldenEqual(t, "wh_location_away", []any{stLA, bodyLA}, want["wh_location_away"])
	in.Hass.BlockTillDone()
	assertGoldenEqual(t, "tracker_away", snapshotHagoState(in, "device_tracker.pixel_phone"), want["tracker_away"])

	// 8. Sensor & binary_sensor registration + updates
	stRS, bodyRS := callEnc(whEnc, secretEnc, "register_sensor", map[string]any{
		"unique_id":           "bat_level",
		"name":                "Battery Level",
		"type":                "sensor",
		"state":               85,
		"device_class":        "battery",
		"unit_of_measurement": "%",
		"state_class":         "measurement",
		"entity_category":     "diagnostic",
		"icon":                "mdi:battery-80",
		"attributes":          map[string]any{"charging": true},
	})
	assertGoldenEqual(t, "wh_register_sensor", []any{stRS, bodyRS}, want["wh_register_sensor"])
	stRBS, bodyRBS := callEnc(whEnc, secretEnc, "register_sensor", map[string]any{
		"unique_id":    "is_charging",
		"name":         "Is Charging",
		"type":         "binary_sensor",
		"state":        true,
		"device_class": "battery_charging",
	})
	assertGoldenEqual(t, "wh_register_binary_sensor", []any{stRBS, bodyRBS}, want["wh_register_binary_sensor"])
	in.Hass.BlockTillDone()
	assertGoldenEqual(t, "sensor_initial", snapshotHagoState(in, "sensor.pixel_phone_battery_level"), want["sensor_initial"])
	assertGoldenEqual(t, "binary_sensor_initial", snapshotHagoState(in, "binary_sensor.pixel_phone_is_charging"), want["binary_sensor_initial"])

	stUS, bodyUS := callEnc(whEnc, secretEnc, "update_sensor_states", []any{
		map[string]any{"unique_id": "bat_level", "type": "sensor", "state": 62, "icon": "mdi:battery-60", "attributes": map[string]any{"charging": false}},
		map[string]any{"unique_id": "is_charging", "type": "binary_sensor", "state": false},
		map[string]any{"unique_id": "nope", "type": "sensor", "state": 1},
	})
	assertGoldenEqual(t, "wh_update_sensors", []any{stUS, bodyUS}, want["wh_update_sensors"])
	in.Hass.BlockTillDone()
	assertGoldenEqual(t, "sensor_updated", snapshotHagoState(in, "sensor.pixel_phone_battery_level"), want["sensor_updated"])
	assertGoldenEqual(t, "binary_sensor_updated", snapshotHagoState(in, "binary_sensor.pixel_phone_is_charging"), want["binary_sensor_updated"])

	// 9. fire_event, scan_tag, call_service, render_template
	evMu.Lock()
	capturedEvents = nil
	evMu.Unlock()

	stFE, bodyFE := callEnc(whEnc, secretEnc, "fire_event", map[string]any{
		"event_type": "golden_mobile_event",
		"event_data": map[string]any{"hello": "world"},
	})
	assertGoldenEqual(t, "wh_fire_event", []any{stFE, bodyFE}, want["wh_fire_event"])
	stST, bodyST := callEnc(whEnc, secretEnc, "scan_tag", map[string]any{"tag_id": "tag-42"})
	assertGoldenEqual(t, "wh_scan_tag", []any{stST, bodyST}, want["wh_scan_tag"])
	stCS, bodyCS := callEnc(whEnc, secretEnc, "call_service", map[string]any{
		"domain":       "input_boolean",
		"service":      "turn_on",
		"service_data": map[string]any{"entity_id": "input_boolean.test_switch"},
	})
	assertGoldenEqual(t, "wh_call_service", []any{stCS, bodyCS}, want["wh_call_service"])
	in.Hass.BlockTillDone()

	evMu.Lock()
	evCopy := slices.Clone(capturedEvents)
	evMu.Unlock()
	assertGoldenEqual(t, "events_captured", evCopy, want["events_captured"])
	assertGoldenEqual(t, "test_switch_after_call", snapshotHagoState(in, "input_boolean.test_switch"), want["test_switch_after_call"])

	stRT, bodyRT := callEnc(whEnc, secretEnc, "render_template", map[string]any{
		"ok":  map[string]any{"template": "{{ states('input_boolean.test_switch') }}"},
		"var": map[string]any{"template": "{{ x + 1 }}", "variables": map[string]any{"x": 4}},
		"bad": map[string]any{"template": "{{ now() 3 }}"},
	})
	assertGoldenEqual(t, "wh_render_template", []any{stRT, bodyRT}, want["wh_render_template"])

	// 10. WebSocket push channel + notify + confirm + device_automation/action/list
	ctx := context.Background()
	dialWS := func(tok string) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadLimit(-1)
		readOne := func() map[string]any {
			f, _, ok := recvFrame(c, 5*time.Second)
			if !ok {
				t.Fatal("ws timeout")
			}
			var m map[string]any
			_ = json.Unmarshal([]byte(f), &m)
			return m
		}
		readOne() // auth_required
		_ = c.Write(ctx, websocket.MessageText, mustJSONBytes(t, map[string]any{"type": "auth", "access_token": tok}))
		if r := readOne(); r["type"] != "auth_ok" {
			t.Fatalf("ws auth: %v", r)
		}
		return c
	}
	wsOwner := dialWS(ownerTok)
	defer wsOwner.CloseNow()
	wsKid := dialWS(kidTok)
	defer wsKid.CloseNow()

	wsCall := func(c *websocket.Conn, id int, msg map[string]any) map[string]any {
		msg["id"] = id
		if err := c.Write(ctx, websocket.MessageText, mustJSONBytes(t, msg)); err != nil {
			t.Fatal(err)
		}
		f, _, ok := recvFrame(c, 5*time.Second)
		if !ok {
			t.Fatalf("timeout waiting for ws reply id=%d", id)
		}
		var out map[string]any
		_ = json.Unmarshal([]byte(f), &out)
		return out
	}

	assertGoldenEqual(t, "ws_kid_push_unauth", wsCall(wsKid, 1, map[string]any{"type": "mobile_app/push_notification_channel", "webhook_id": whEnc}), want["ws_kid_push_unauth"])
	assertGoldenEqual(t, "ws_missing_push", wsCall(wsOwner, 1, map[string]any{"type": "mobile_app/push_notification_channel", "webhook_id": "missing"}), want["ws_missing_push"])

	actRes := wsCall(wsOwner, 2, map[string]any{"type": "device_automation/action/list", "device_id": devEnc.ID})
	if resList, ok := actRes["result"].([]any); ok {
		for _, item := range resList {
			if m, ok := item.(map[string]any); ok {
				if _, has := m["device_id"]; has {
					m["device_id"] = "{device_id}"
				}
			}
		}
	}
	assertGoldenEqual(t, "ws_device_actions", actRes, want["ws_device_actions"])

	assertGoldenEqual(t, "ws_push_sub", wsCall(wsOwner, 3, map[string]any{
		"type":            "mobile_app/push_notification_channel",
		"webhook_id":      whEnc,
		"support_confirm": true,
	}), want["ws_push_sub"])

	if _, err := in.Hass.Services.Call(ctx, "notify", "mobile_app_pixel_phone", pyval.DictOf(
		"message", "Hello mobile",
		"title", "Alert",
		"data", pyval.DictOf("tag", "t1"),
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("notify.mobile_app_pixel_phone: %v", err)
	}
	fLeg, _, ok := recvFrame(wsOwner, 5*time.Second)
	if !ok {
		t.Fatal("missing ws_push_event_legacy")
	}
	var evLeg map[string]any
	_ = json.Unmarshal([]byte(fLeg), &evLeg)
	evLegData := evLeg["event"].(map[string]any)
	cid1 := fmt.Sprint(evLegData["hass_confirm_id"])
	evLegData["hass_confirm_id"] = "{confirm_id}"
	assertGoldenEqual(t, "ws_push_event_legacy", evLeg, want["ws_push_event_legacy"])

	assertGoldenEqual(t, "ws_push_confirm_ok", wsCall(wsOwner, 4, map[string]any{
		"type":       "mobile_app/push_notification_confirm",
		"webhook_id": whEnc,
		"confirm_id": cid1,
	}), want["ws_push_confirm_ok"])
	assertGoldenEqual(t, "ws_push_confirm_missing", wsCall(wsOwner, 5, map[string]any{
		"type":       "mobile_app/push_notification_confirm",
		"webhook_id": whEnc,
		"confirm_id": "nonexistent",
	}), want["ws_push_confirm_missing"])

	if _, err := in.Hass.Services.Call(ctx, "notify", "send_message", pyval.DictOf(
		"entity_id", "notify.pixel_phone",
		"message", "Hello entity",
		"title", "EntTitle",
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("notify.send_message: %v", err)
	}
	fEnt, _, ok := recvFrame(wsOwner, 5*time.Second)
	if !ok {
		t.Fatal("missing ws_push_event_entity")
	}
	var evEnt map[string]any
	_ = json.Unmarshal([]byte(fEnt), &evEnt)
	evEntData := evEnt["event"].(map[string]any)
	cid2 := fmt.Sprint(evEntData["hass_confirm_id"])
	evEntData["hass_confirm_id"] = "{confirm_id}"
	assertGoldenEqual(t, "ws_push_event_entity", evEnt, want["ws_push_event_entity"])
	_ = wsCall(wsOwner, 6, map[string]any{
		"type":       "mobile_app/push_notification_confirm",
		"webhook_id": whEnc,
		"confirm_id": cid2,
	})

	// 11. Re-registration preserves customizations
	_ = wsCall(wsOwner, 7, map[string]any{
		"type":      "config/entity_registry/update",
		"entity_id": "sensor.pixel_phone_battery_level",
		"name":      "My Battery",
	})
	_ = wsCall(wsOwner, 8, map[string]any{
		"type":         "config/device_registry/update",
		"device_id":    devEnc.ID,
		"name_by_user": "My Phone",
	})
	stRe, reReg, rawRe := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{
		"app_id":              "io.hago.mobile_golden",
		"app_name":            "Golden App",
		"app_version":         "2.1.0",
		"device_name":         "Pixel Phone",
		"manufacturer":        "Google",
		"model":               "Pixel 8 Pro",
		"device_id":           "enc-dev-1",
		"os_name":             "Android",
		"os_version":          "15",
		"supports_encryption": true,
		"app_data":            map[string]any{"push_websocket_channel": true},
	}, ownerTok)
	if stRe != http.StatusCreated {
		t.Fatalf("reregister = %d %s", stRe, rawRe)
	}
	in.Hass.BlockTillDone()
	devAfter := in.Registries.Devices.GetDeviceByIdentifier([2]string{mobileapp.Domain, "enc-dev-1"}, encEntry.EntryID)
	entAfter := in.Registries.Entities.Get("sensor.pixel_phone_battery_level")
	assertGoldenEqual(t, "reregister", map[string]any{
		"status":              stRe,
		"webhook_changed":     reReg["webhook_id"] != whEnc,
		"device_name_by_user": devAfter.NameByUser,
		"entity_name":         entAfter.Name,
		"entry_count":         len(in.ConfigEntries.Entries(mobileapp.Domain, false, false)),
	}, want["reregister"])
}
