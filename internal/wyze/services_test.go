package wyze

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func newServicesTestClient(t *testing.T, handler http.HandlerFunc) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	auth, err := NewAuthLib(
		WithHTTPClient(srv.Client()),
		WithBaseURLs(srv.URL, srv.URL),
		WithToken(NewToken("tok-1", "ref-1", float64(time.Now().Add(time.Hour).Unix()))),
	)
	if err != nil {
		t.Fatal(err)
	}
	c := NewClient(auth)
	c.platformURL = srv.URL
	c.deviceMgmtURL = srv.URL
	c.subscriptionURL = srv.URL
	c.lockURL = srv.URL
	c.siriusURL = srv.URL
	c.earthURL = srv.URL
	c.lockwoodURL = srv.URL
	return c, srv
}

func TestBulbService(t *testing.T) {
	var paths []string
	c, _ := newServicesTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app/v2/home_page/get_object_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"device_list": []map[string]any{
						{
							"product_type":  "Light",
							"product_model": "WLPA19",
							"mac":           "BULB1",
							"nickname":      "Fireplace left",
							"device_params": map[string]any{"ip": "192.168.1.50"},
						},
						{
							"product_type":  "MeshLight",
							"product_model": "WLPA19C",
							"mac":           "MESH1",
							"nickname":      "Outdoor Light 1",
							"device_params": map[string]any{"ip": "192.168.1.51"},
						},
					},
				},
			})
		case "/app/v2/device/get_property_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"property_list": []map[string]any{
						{"pid": "P3", "value": "1"},
						{"pid": "P5", "value": "1"},
						{"pid": "P1501", "value": "75"},
						{"pid": "P1502", "value": "3000"},
						{"pid": "P1507", "value": "ffaa00"},
						{"pid": "P1508", "value": "1"},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "1"})
		}
	})

	ctx := context.Background()
	bulbs, err := c.GetBulbs(ctx)
	if err != nil {
		t.Fatalf("GetBulbs: %v", err)
	}
	if len(bulbs) != 2 {
		t.Fatalf("got %d bulbs, want 2", len(bulbs))
	}

	b0, err := c.UpdateBulb(ctx, bulbs[0])
	if err != nil {
		t.Fatalf("UpdateBulb: %v", err)
	}
	if !b0.On || !b0.Available || b0.Brightness != 75 || b0.ColorTemp != 3000 {
		t.Fatalf("unexpected bulb state: %+v", b0)
	}

	if err := c.TurnOnBulb(ctx, b0, CreatePIDPair(PropBrightness, "50")); err != nil {
		t.Fatalf("TurnOnBulb Light: %v", err)
	}
	if err := c.TurnOffBulb(ctx, b0); err != nil {
		t.Fatalf("TurnOffBulb Light: %v", err)
	}
	if err := c.TurnOnBulb(ctx, bulbs[1], CreatePIDPair(PropSunMatch, "1"), CreatePIDPair(PropColor, "00ff00")); err != nil {
		t.Fatalf("TurnOnBulb MeshLight: %v", err)
	}

	joined := strings.Join(paths, ",")
	if !strings.Contains(joined, "/app/v2/device_list/set_property_list") {
		t.Fatalf("expected bulk device_list endpoint for Light, got %s", joined)
	}
	if !strings.Contains(joined, "/app/v2/device/set_property_list") || !strings.Contains(joined, "/app/v2/auto/run_action_list") {
		t.Fatalf("expected set_property_list + run_action_list for MeshLight sun_match, got %s", joined)
	}
}

func TestSwitchAndWallSwitchService(t *testing.T) {
	c, _ := newServicesTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app/v2/home_page/get_object_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"device_list": []map[string]any{
						{"product_type": "Plug", "product_model": "WLPP1", "mac": "PLUG1", "nickname": "Tuner"},
						{"product_type": "Common", "product_model": "LD_SS1", "mac": "WALL1", "nickname": "TV room"},
					},
				},
			})
		case "/app/v2/device/get_property_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"property_list": []map[string]any{
						{"pid": "P3", "value": "1"},
						{"pid": "P5", "value": "1"},
					},
				},
			})
		case "//plugin/sirius/get_iot_prop", "/plugin/sirius/get_iot_prop":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{
					"props": map[string]any{
						"iot_state":         "connected",
						"switch-power":      true,
						"switch-iot":        false,
						"single_press_type": 1,
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1})
		}
	})

	ctx := context.Background()
	switches, err := c.GetSwitches(ctx)
	if err != nil || len(switches) != 1 {
		t.Fatalf("GetSwitches: len=%d err=%v", len(switches), err)
	}
	sw, err := c.UpdateSwitch(ctx, switches[0])
	if err != nil || !sw.On || !sw.Available {
		t.Fatalf("UpdateSwitch: %+v err=%v", sw, err)
	}
	if err := c.TurnOffSwitch(ctx, sw); err != nil {
		t.Fatalf("TurnOffSwitch: %v", err)
	}

	walls, err := c.GetWallSwitches(ctx)
	if err != nil || len(walls) != 1 {
		t.Fatalf("GetWallSwitches: len=%d err=%v", len(walls), err)
	}
	ws, err := c.UpdateWallSwitch(ctx, walls[0])
	if err != nil || !ws.On() || !ws.Available {
		t.Fatalf("UpdateWallSwitch: %+v err=%v", ws, err)
	}
	if err := c.TurnOnWallSwitch(ctx, ws); err != nil {
		t.Fatalf("TurnOnWallSwitch: %v", err)
	}
}

func TestCameraService(t *testing.T) {
	c, _ := newServicesTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app/v2/home_page/get_object_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"device_list": []map[string]any{
						{"product_type": "Camera", "product_model": "WYZE_CAKP2JFUS", "mac": "CAM1", "nickname": "Garage cam"},
						{"product_type": "Camera", "product_model": "LD_CFP", "mac": "CAM2", "nickname": "Floodlight Pro"},
					},
				},
			})
		case "/app/v2/device/get_event_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"event_list": []map[string]any{
						{"event_id": "e1", "device_mac": "CAM1", "event_ts": float64(1700000000000)},
					},
				},
			})
		case "/app/v2/device/get_property_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"property_list": []map[string]any{
						{"pid": "P5", "value": "1"},
						{"pid": "P3", "value": "1"},
						{"pid": "P1049", "value": "1"},
						{"pid": "P1056", "value": "1"},
						{"pid": "P1", "value": "1"},
						{"pid": "P1047", "value": "1"},
					},
				},
			})
		case "/device-management/api/device-property/get_iot_prop":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{
					"capabilities": []map[string]any{
						{"name": "camera", "properties": map[string]any{"motion-detect-recording": true}},
						{"name": "floodlight", "properties": map[string]any{"on": true}},
						{"name": "siren", "properties": map[string]any{"state": false}},
						{"name": "iot-device", "properties": map[string]any{"push-switch": true, "iot-power": true, "iot-state": true}},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1})
		}
	})

	ctx := context.Background()
	cams, err := c.GetCameras(ctx)
	if err != nil || len(cams) != 2 {
		t.Fatalf("GetCameras: len=%d err=%v", len(cams), err)
	}
	c0, err := c.UpdateCamera(ctx, cams[0], nil)
	if err != nil {
		t.Fatalf("UpdateCamera legacy: %v", err)
	}
	if !c0.Available || !c0.On || !c0.Siren || !c0.Floodlight || !c0.Notify || !c0.Motion || c0.LastEvent == nil {
		t.Fatalf("unexpected legacy cam state: %+v", c0)
	}
	c1, err := c.UpdateCamera(ctx, cams[1], []Event{})
	if err != nil {
		t.Fatalf("UpdateCamera devicemgmt: %v", err)
	}
	if !c1.Available || !c1.On || !c1.Floodlight || !c1.Notify || !c1.Motion || c1.Siren {
		t.Fatalf("unexpected devicemgmt cam state: %+v", c1)
	}
}

func TestLockAirPurifierAndIrrigationServices(t *testing.T) {
	c, _ := newServicesTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/app/v2/home_page/get_object_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"device_list": []map[string]any{
						{"product_type": "Lock", "product_model": "YD.LO1", "mac": "YD.LO1.LOCK1", "nickname": "Front Door lock"},
						{"product_type": "Common", "product_model": "CO_AP1", "mac": "AP1", "nickname": "Air Purifier"},
						{"product_type": "Common", "product_model": "BS_WK1", "mac": "IRR1", "nickname": "Sprinkler"},
					},
				},
			})
		case "/openapi/lock/v1/info":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ErrNo": 0,
				"device": map[string]any{
					"onoff_line":       1,
					"door_open_status": 0,
					"trash_mode":       0,
					"power":            85,
					"keypad":           map[string]any{"power": 92},
					"locker_status":    map[string]any{"hardlock": 1},
				},
			})
		case "/openapi/lock/v1/control":
			_ = json.NewEncoder(w).Encode(map[string]any{"ErrNo": 0})
		case "/app/v2/device/get_property_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{"property_list": []map[string]any{{"pid": "P3", "value": "1"}, {"pid": "P5", "value": "1"}}},
			})
		case "/plugin/earth/get_iot_prop":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{"props": map[string]any{"iot_state": "connected", "fan_mode": "auto"}},
			})
		case "/plugin/earth/get_air_prop":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{"settings": map[string]any{"aqi": 12}},
			})
		case "/plugin/earth/query_air_history":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": []map[string]any{{"max_aqi": 18, "avg": 10}},
			})
		case "/plugin/irrigation/get_iot_prop":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{"props": map[string]any{"iot_state": "connected", "RSSI": -55, "IP": "10.0.0.5", "ssid": "HomeWiFi", "sn": "SN1"}},
			})
		case "/plugin/irrigation/zone":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 1,
				"data": map[string]any{
					"zones": []map[string]any{
						{"zone_number": 1, "name": "Front Yard", "enabled": true, "zone_id": "z1", "smart_duration": 300},
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 1})
		}
	})

	ctx := context.Background()

	locks, err := c.GetLocks(ctx)
	if err != nil || len(locks) != 1 {
		t.Fatalf("GetLocks: len=%d err=%v", len(locks), err)
	}
	lk, err := c.UpdateLock(ctx, locks[0])
	if err != nil || !lk.Available || lk.Unlocked {
		t.Fatalf("UpdateLock: %+v err=%v", lk, err)
	}
	if err := c.LockDoor(ctx, lk); err != nil {
		t.Fatalf("LockDoor: %v", err)
	}

	aps, err := c.GetAirPurifiers(ctx)
	if err != nil || len(aps) != 1 {
		t.Fatalf("GetAirPurifiers: len=%d err=%v", len(aps), err)
	}
	ap, err := c.UpdateAirPurifier(ctx, aps[0])
	if err != nil || !ap.Available || !ap.On || ap.FanMode != "auto" || ap.AQI == nil || *ap.AQI != 12 || ap.MaxHourlyAQI == nil || *ap.MaxHourlyAQI != 18 {
		t.Fatalf("UpdateAirPurifier: %+v err=%v", ap, err)
	}

	irrs, err := c.GetIrrigations(ctx)
	if err != nil || len(irrs) != 1 {
		t.Fatalf("GetIrrigations: len=%d err=%v", len(irrs), err)
	}
	irr, err := c.UpdateIrrigation(ctx, irrs[0])
	if err != nil || !irr.Available || irr.RSSI != -55 || irr.IP != "10.0.0.5" || len(irr.Zones) != 1 || irr.Zones[0].Name != "Front Yard" {
		t.Fatalf("UpdateIrrigation: %+v err=%v", irr, err)
	}
}
