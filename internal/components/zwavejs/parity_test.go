package zwavejs

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestFirmwareAPIKeyAndControllerSDKCheck(t *testing.T) {
	const wantKey = "2e39d98fc56386389fbb35e5a98fa1b44b9fdd8f971460303587cff408430d4cfcde6134"
	if apiKeyFirmwareUpdateService != wantKey {
		t.Fatalf("apiKeyFirmwareUpdateService = %q, want %q", apiKeyFirmwareUpdateService, wantKey)
	}

	ctrlNode := &client.Node{NodeID: 1}
	cases := []struct {
		sdk  string
		want bool
	}{
		{"", false},
		{"6.49.9", false},
		{"6.50.0", true},
		{"6.82.01", true},
		{"7.17.2", true},
	}
	for _, tc := range cases {
		rt := &EntryRuntime{
			driver: &client.Driver{
				Controller: &client.Controller{
					State: client.ControllerState{
						OwnNodeID:  1,
						SDKVersion: tc.sdk,
					},
				},
			},
		}
		if got := nodeSupportsFirmwareUpdate(rt, ctrlNode); got != tc.want {
			t.Fatalf("SDK %q: nodeSupportsFirmwareUpdate = %v, want %v", tc.sdk, got, tc.want)
		}
	}
}

func TestValidateURLUpperSchemaBound(t *testing.T) {
	z := &ZWaveJS{
		o: Options{
			GetServerVersion: func(_ context.Context, _ string) (*client.VersionInfo, error) {
				return &client.VersionInfo{
					MinSchemaVersion: client.DefaultMaxSchemaVersion + 1,
					MaxSchemaVersion: client.DefaultMaxSchemaVersion + 2,
				}, nil
			},
		},
	}
	f := &configFlow{z: z}
	if _, errKey := f.validateURL("ws://127.0.0.1:3000"); errKey != "invalid_server_version" {
		t.Fatalf("validateURL upper bound errKey = %q, want invalid_server_version", errKey)
	}
}

func TestEventTriggerValidationAndPartialDictMatch(t *testing.T) {
	z := &ZWaveJS{}

	// Node event without device_id/entity_id must fail.
	if _, err := z.validateZWaveTrigger(nil, pyval.DictOf(
		"platform", "zwave_js.event",
		"event_source", "node",
		"event", "notification",
	)); err == nil {
		t.Fatal("expected error for node event without device_id/entity_id")
	}

	// Controller event without config_entry_id must fail.
	if _, err := z.validateZWaveTrigger(nil, pyval.DictOf(
		"platform", "zwave_js.event",
		"event_source", "controller",
		"event", "inclusion started",
	)); err == nil {
		t.Fatal("expected error for controller event without config_entry_id")
	}

	// Controller event with device_id must fail.
	if _, err := z.validateZWaveTrigger(nil, pyval.DictOf(
		"platform", "zwave_js.event",
		"event_source", "controller",
		"event", "inclusion started",
		"config_entry_id", "entry_1",
		"device_id", "dev_1",
	)); err == nil {
		t.Fatal("expected error for controller event with device_id")
	}

	// Controller event with config_entry_id succeeds.
	if _, err := z.validateZWaveTrigger(nil, pyval.DictOf(
		"platform", "zwave_js.event",
		"event_source", "controller",
		"event", "inclusion started",
		"config_entry_id", "entry_1",
	)); err != nil {
		t.Fatalf("unexpected error for valid controller event: %v", err)
	}

	// Partial dict match.
	raw := map[string]any{
		"parameters": map[string]any{"userId": 1, "extra": "abc"},
	}
	filter := pyval.DictOf("parameters", pyval.DictOf("userId", int64(1)))
	if matchEventDataFilter(raw, filter, false) {
		t.Fatal("expected strict match to fail on extra dict keys")
	}
	if !matchEventDataFilter(raw, filter, true) {
		t.Fatal("expected partial_dict_match=true to match subset")
	}
}
