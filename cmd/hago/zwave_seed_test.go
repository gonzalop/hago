package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestZwaveSeedImportsKeys(t *testing.T) {
	cfgDir := t.TempDir()
	storeDir := filepath.Join(t.TempDir(), "zwave-js-ui")

	storageDir := filepath.Join(cfgDir, ".storage")
	if err := os.MkdirAll(storageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries := `{
  "version": 1,
  "minor_version": 4,
  "key": "core.config_entries",
  "data": {
    "entries": [
      {"domain": "sun", "data": {}},
      {
        "domain": "zwave_js",
        "data": {
          "url": "ws://core-zwave-js:3000",
          "s0_legacy_key": "00112233445566778899AABBCCDDEEFF",
          "s2_access_control_key": "11112222333344445555666677778888",
          "s2_authenticated_key": "22223333444455556666777788889999",
          "s2_unauthenticated_key": "33334444555566667777888899990000",
          "lr_s2_access_control_key": "44445555666677778888999900001111",
          "lr_s2_authenticated_key": "55556666777788889999000011112222"
        }
      }
    ]
  }
}`
	if err := os.WriteFile(filepath.Join(storageDir, "core.config_entries"), []byte(entries), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := runZwaveSeed([]string{cfgDir, storeDir}, &out); err != nil {
		t.Fatalf("runZwaveSeed: %v", err)
	}
	if !strings.Contains(out.String(), "imported 6 security key(s)") {
		t.Fatalf("unexpected output: %q", out.String())
	}
	if strings.Contains(out.String(), "00112233445566778899AABBCCDDEEFF") {
		t.Fatalf("output leaked security key: %q", out.String())
	}

	dst := filepath.Join(storeDir, "settings.json")
	info, err := os.Stat(dst)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("settings.json mode = %o, want 0600", perm)
	}

	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	var got zwaveUISettings
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal settings.json: %v", err)
	}
	if !got.MQTT.Disabled || got.Gateway.HassDiscovery {
		t.Fatalf("mqtt/gateway = %+v / %+v", got.MQTT, got.Gateway)
	}
	if !got.Zwave.Enabled || got.Zwave.Port != "/dev/zwave" || !got.Zwave.ServerEnabled || got.Zwave.ServerPort != 3000 || !got.Zwave.ServerServiceDiscoveryDisabled {
		t.Fatalf("zwave = %+v", got.Zwave)
	}
	if got.Zwave.SecurityKeys.S0Legacy != "00112233445566778899AABBCCDDEEFF" ||
		got.Zwave.SecurityKeys.S2AccessControl != "11112222333344445555666677778888" ||
		got.Zwave.SecurityKeys.S2Authenticated != "22223333444455556666777788889999" ||
		got.Zwave.SecurityKeys.S2Unauthenticated != "33334444555566667777888899990000" ||
		got.Zwave.SecurityKeysLongRange.S2AccessControl != "44445555666677778888999900001111" ||
		got.Zwave.SecurityKeysLongRange.S2Authenticated != "55556666777788889999000011112222" {
		t.Fatalf("keys = %+v / %+v", got.Zwave.SecurityKeys, got.Zwave.SecurityKeysLongRange)
	}

	// Second run without -force must not overwrite.
	if err := os.WriteFile(dst, []byte(`{"sentinel":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := runZwaveSeed([]string{cfgDir, storeDir}, &out); err != nil {
		t.Fatalf("second runZwaveSeed: %v", err)
	}
	if !strings.Contains(out.String(), "already exists") {
		t.Fatalf("unexpected second output: %q", out.String())
	}
	after, _ := os.ReadFile(dst)
	if string(after) != `{"sentinel":true}` {
		t.Fatalf("existing settings.json was overwritten: %s", after)
	}

	// With -force and custom -port, overwrites.
	out.Reset()
	if err := runZwaveSeed([]string{"-force", "-port", "/dev/ttyACM0", cfgDir, storeDir}, &out); err != nil {
		t.Fatalf("forced runZwaveSeed: %v", err)
	}
	raw, err = os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Zwave.Port != "/dev/ttyACM0" {
		t.Fatalf("port = %q, want /dev/ttyACM0", got.Zwave.Port)
	}
}

func TestZwaveSeedLegacyNetworkKeyAndMissingConfig(t *testing.T) {
	cfgDir := t.TempDir()
	storeDir := t.TempDir()

	// Legacy network_key fallback with 0x/comma formatting.
	storageDir := filepath.Join(cfgDir, ".storage")
	if err := os.MkdirAll(storageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries := `{"data":{"entries":[{"domain":"zwave_js","data":{"network_key":"0x01, 0x02, 0xAB, 0xCD"}}]}}`
	if err := os.WriteFile(filepath.Join(storageDir, "core.config_entries"), []byte(entries), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := runZwaveSeed([]string{cfgDir, storeDir}, &out); err != nil {
		t.Fatalf("runZwaveSeed: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(storeDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got zwaveUISettings
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Zwave.SecurityKeys.S0Legacy != "0102ABCD" {
		t.Fatalf("S0Legacy = %q, want 0102ABCD", got.Zwave.SecurityKeys.S0Legacy)
	}

	// Missing core.config_entries still seeds settings.json with WS server enabled.
	emptyCfg := t.TempDir()
	emptyStore := t.TempDir()
	out.Reset()
	if err := runZwaveSeed([]string{emptyCfg, emptyStore}, &out); err != nil {
		t.Fatalf("runZwaveSeed empty: %v", err)
	}
	if !strings.Contains(out.String(), "no zwave_js security keys found") {
		t.Fatalf("unexpected output: %q", out.String())
	}
}
