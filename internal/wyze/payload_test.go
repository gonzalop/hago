package wyze

import (
	"errors"
	"testing"
)

func TestPayloadFactories(t *testing.T) {
	const ts = int64(1234567890123)

	ford := FordCreatePayload("test_access_token", map[string]string{"param1": "value1"}, "/test/path", "POST", ts)
	if ford["access_token"] != "test_access_token" || ford["key"] != FordAppKey || ford["timestamp"] != "1234567890123" || len(ford["sign"]) != 32 {
		t.Errorf("unexpected FordCreatePayload: %#v", ford)
	}

	oliveGet := OliveCreateGetPayload("test_mac", "key1,key2", ts)
	if oliveGet["did"] != "test_mac" || oliveGet["keys"] != "key1,key2" || oliveGet["nonce"] != ts {
		t.Errorf("unexpected OliveCreateGetPayload: %#v", oliveGet)
	}

	airProp := OliveCreateGetAirPropPayload("test_mac", "CO_AP1", "aqi", ts)
	if airProp["deviceId"] != "test_mac" || airProp["deviceModel"] != "CO_AP1" || airProp["propNames"] != "aqi" || airProp["nonce"] != ts {
		t.Errorf("unexpected OliveCreateGetAirPropPayload: %#v", airProp)
	}

	airHist := OliveCreateQueryAirHistoryPayload("test_mac", 1000, 2000)
	if airHist["device_id"] != "test_mac" || airHist["begin_time"] != "1000" || airHist["last_time"] != "2000" {
		t.Errorf("unexpected OliveCreateQueryAirHistoryPayload: %#v", airHist)
	}

	olivePost := OliveCreatePostPayload("test_mac", "test_model", "test_prop", "test_value", ts)
	if olivePost["did"] != "test_mac" || olivePost["model"] != "test_model" || olivePost["is_sub_device"] != 0 || olivePost["nonce"] != "1234567890123" {
		t.Errorf("unexpected OliveCreatePostPayload: %#v", olivePost)
	}

	hms := OliveCreateHMSPayload(ts)
	if hms["group_id"] != "hms" || hms["nonce"] != "1234567890123" {
		t.Errorf("unexpected OliveCreateHMSPayload: %#v", hms)
	}

	if u := OliveCreateUserInfoPayload(ts); u["nonce"] != "1234567890123" {
		t.Errorf("unexpected OliveCreateUserInfoPayload: %#v", u)
	}

	if g := OliveCreateHMSGetPayload("hms1", ts); g["hms_id"] != "hms1" || g["nonce"] != "1234567890123" {
		t.Errorf("unexpected OliveCreateHMSGetPayload: %#v", g)
	}

	if p := OliveCreateHMSPatchPayload("hms1"); p["hms_id"] != "hms1" {
		t.Errorf("unexpected OliveCreateHMSPatchPayload: %#v", p)
	}
}

func TestDeviceMgmtPayloads(t *testing.T) {
	for _, tc := range []struct {
		typ  string
		name string
	}{
		{"floodlight", "floodlight"},
		{"spotlight", "spotlight"},
		{"power", "iot-device"},
		{"siren", "siren"},
	} {
		got, err := DeviceMgmtCreateCapabilitiesPayload(tc.typ, "on")
		if err != nil {
			t.Fatalf("DeviceMgmtCreateCapabilitiesPayload(%q): %v", tc.typ, err)
		}
		if got["name"] != tc.name {
			t.Errorf("type %q name = %v, want %q", tc.typ, got["name"], tc.name)
		}
	}
	if _, err := DeviceMgmtCreateCapabilitiesPayload("unsupported", "val"); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("unsupported type err = %v, want ErrNotImplemented", err)
	}

	for _, model := range []string{"LD_CFP", "AN_RSCW", "GW_GC1", "HL_PAN4"} {
		props, err := DeviceMgmtGetIoTPropsList(model)
		if err != nil {
			t.Fatalf("DeviceMgmtGetIoTPropsList(%q): %v", model, err)
		}
		if len(props) == 0 || props[0]["name"] != "camera" {
			t.Errorf("model %q unexpected props: %#v", model, props)
		}
	}
	if _, err := DeviceMgmtGetIoTPropsList("UNKNOWN_MODEL"); !errors.Is(err, ErrNotImplemented) {
		t.Errorf("unknown model err = %v, want ErrNotImplemented", err)
	}
}

func TestTypesHelpers(t *testing.T) {
	p := CreatePIDPair(PropOn, "1")
	if p.PID != "P3" || p.PValue != "1" {
		t.Errorf("CreatePIDPair = %#v", p)
	}

	dev := DeviceFromMap(map[string]any{
		"product_type":  "Camera",
		"product_model": "WYZE_CAKP2JFUS",
		"mac":           "AA11BB22",
		"nickname":      "Porch",
		"device_params": map[string]any{"ip": "192.168.1.5", "rssi": float64(-42)},
	})
	if dev.Type() != DeviceTypeCamera {
		t.Errorf("dev.Type() = %q, want Camera", dev.Type())
	}
	if dev.ParamString("ip") != "192.168.1.5" {
		t.Errorf("ParamString(ip) = %q", dev.ParamString("ip"))
	}
	if rssi, ok := dev.ParamInt("rssi"); !ok || rssi != -42 {
		t.Errorf("ParamInt(rssi) = %d, %v", rssi, ok)
	}

	unknown := DeviceFromMap(map[string]any{"product_type": "NotAType"})
	if unknown.Type() != DeviceTypeUnknown {
		t.Errorf("unknown.Type() = %q, want Unknown", unknown.Type())
	}

	ev := EventFromMap(map[string]any{"event_id": "e1", "device_mac": "AA11BB22"})
	if got := ReturnEventForDevice(dev, []Event{ev}); got == nil || got.EventID != "e1" {
		t.Errorf("ReturnEventForDevice = %#v", got)
	}
	if got := ReturnEventForDevice(Device{MAC: "OTHER"}, []Event{ev}); got != nil {
		t.Errorf("ReturnEventForDevice(other) = %#v, want nil", got)
	}

	img := FileFromMap(map[string]any{"file_id": "f1", "type": float64(1)})
	vid := FileFromMap(map[string]any{"file_id": "f2", "type": float64(2)})
	if img.Type != "Image" || vid.Type != "Video" {
		t.Errorf("File.Type = %q, %q", img.Type, vid.Type)
	}
}
