package wyze

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientObjectListAndCaching(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/app/v2/home_page/get_object_list" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		calls.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": "1",
			"data": map[string]any{
				"device_list": []map[string]any{
					{
						"product_type":  "Plug",
						"product_model": "WLPP1",
						"mac":           "PLUG01",
						"nickname":      "Tuner plug",
						"device_params": map[string]any{"switch_state": float64(1)},
					},
				},
			},
		})
	}))
	defer srv.Close()

	now := time.Unix(1_700_000_000, 0)
	auth, err := NewAuthLib(
		WithHTTPClient(srv.Client()),
		WithBaseURLs(srv.URL, srv.URL),
		WithToken(NewToken("tok", "ref", float64(now.Unix()+3600))),
		WithNow(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatal(err)
	}
	client := NewClient(auth)

	devs, err := client.GetCachedDevices(context.Background())
	if err != nil {
		t.Fatalf("GetCachedDevices: %v", err)
	}
	if len(devs) != 1 || devs[0].MAC != "PLUG01" || devs[0].Type() != DeviceTypePlug {
		t.Fatalf("unexpected devices: %#v", devs)
	}

	// Second call within minUpdateInterval should use cache.
	params, err := client.GetUpdatedParams(context.Background(), "PLUG01")
	if err != nil {
		t.Fatalf("GetUpdatedParams: %v", err)
	}
	if params["switch_state"] != float64(1) {
		t.Fatalf("unexpected params: %#v", params)
	}
	if calls.Load() != 1 {
		t.Fatalf("get_object_list called %d times, want 1", calls.Load())
	}

	// Advance past 300s; GetUpdatedParams should re-fetch.
	now = now.Add(301 * time.Second)
	if _, err := client.GetUpdatedParams(context.Background(), "PLUG01"); err != nil {
		t.Fatalf("GetUpdatedParams(stale): %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("get_object_list called %d times after 301s, want 2", calls.Load())
	}
}

func TestClientPropertyAndLockEndpoints(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/app/v2/device/get_property_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": "1",
				"data": map[string]any{
					"property_list": []map[string]any{
						{"pid": "P3", "value": "1"},
						{"pid": "P_UNKNOWN", "value": "x"},
					},
				},
			})
		case "/app/v2/device/set_property",
			"/app/v2/device/set_property_list",
			"/app/v2/device_list/set_property_list",
			"/app/v2/auto/run_action",
			"/app/v2/auto/run_action_list":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": "1"})
		case "/openapi/lock/v1/info":
			if r.URL.Query().Get("uuid") != "LOCKUUID" || r.URL.Query().Get("sign") == "" {
				t.Errorf("bad lock info query: %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ErrNo": 0, "device": map[string]any{"locker_status": map[string]any{"hardlock": 1}}})
		case "/openapi/lock/v1/control":
			_ = json.NewEncoder(w).Encode(map[string]any{"ErrNo": 0})
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	now := time.Unix(1_700_000_000, 0)
	auth, _ := NewAuthLib(
		WithHTTPClient(srv.Client()),
		WithBaseURLs(srv.URL, srv.URL),
		WithToken(NewToken("tok", "ref", float64(now.Unix()+3600))),
		WithNow(func() time.Time { return now }),
	)
	client := NewClient(auth)
	client.lockURL = srv.URL

	dev := Device{MAC: "YD.LO1.LOCKUUID", ProductModel: "YD.LO1"}

	props, err := client.GetPropertyList(context.Background(), dev)
	if err != nil {
		t.Fatalf("GetPropertyList: %v", err)
	}
	if len(props) != 1 || props[0].PID != PropOn || props[0].Value != "1" {
		t.Fatalf("unexpected props: %#v", props)
	}

	if err := client.SetProperty(context.Background(), dev, string(PropOn), "1"); err != nil {
		t.Fatalf("SetProperty: %v", err)
	}
	if err := client.SetPropertyList(context.Background(), dev, []PIDPair{CreatePIDPair(PropOn, "1")}); err != nil {
		t.Fatalf("SetPropertyList: %v", err)
	}
	if err := client.SetDeviceListPropertyList(context.Background(), dev, []PIDPair{CreatePIDPair(PropOn, "1")}); err != nil {
		t.Fatalf("SetDeviceListPropertyList: %v", err)
	}
	if err := client.RunAction(context.Background(), dev, "power_on"); err != nil {
		t.Fatalf("RunAction: %v", err)
	}
	if err := client.RunActionList(context.Background(), dev, []PIDPair{CreatePIDPair(PropOn, "1")}); err != nil {
		t.Fatalf("RunActionList: %v", err)
	}

	info, err := client.GetLockInfo(context.Background(), dev)
	if err != nil {
		t.Fatalf("GetLockInfo: %v", err)
	}
	if info["device"] == nil {
		t.Fatalf("expected device in lock info: %#v", info)
	}
	if err := client.LockControl(context.Background(), dev, "remoteLock"); err != nil {
		t.Fatalf("LockControl: %v", err)
	}
}
