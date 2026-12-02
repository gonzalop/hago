package sidecar_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/sidecar"
	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

func setupBasicFakeSidecar(fs *client.FakeServer) {
	fs.OnWS("config/area_registry/list", func(map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/device_registry/list", func(map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("config/entity_registry/list", func(map[string]any) (any, *client.FakeWSError) { return []any{}, nil })
	fs.OnWS("get_services", func(map[string]any) (any, *client.FakeWSError) { return map[string]any{}, nil })
	fs.OnSubscribe("subscribe_events", func(int64, map[string]any) ([]any, *client.FakeWSError) { return nil, nil })
	fs.OnSubscribe("subscribe_entities", func(int64, map[string]any) ([]any, *client.FakeWSError) { return []any{map[string]any{}}, nil })
}

func TestSidecarRemoveDoesNotDeleteUnmirroredNativeEntity(t *testing.T) {
	h := newTestHarness(t, "")

	// Pre-populate a native entity in hago's registry that the sidecar does NOT mirror.
	if _, err := h.reg.Entities.GetOrCreate("sensor", "native_integ", "native-uid", registry.EntityCreate{
		SuggestedObjectID: registry.Str("native_only"),
	}); err != nil {
		t.Fatalf("GetOrCreate native entity: %v", err)
	}
	if h.reg.Entities.Get("sensor.native_only") == nil {
		t.Fatal("expected sensor.native_only in registry")
	}

	fs := client.NewFakeServer("rm-tok")
	t.Cleanup(fs.Close)
	setupBasicFakeSidecar(fs)
	fs.OnWS("config/entity_registry/list", func(map[string]any) (any, *client.FakeWSError) {
		return []any{
			map[string]any{"entity_id": "sensor.mirrored_temp", "unique_id": "sc-temp-1", "platform": "hue", "original_name": "Mirrored Temp"},
		}, nil
	})
	fs.OnSubscribe("subscribe_entities", func(int64, map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{
			"a": map[string]any{
				"sensor.mirrored_temp": map[string]any{"s": "21", "a": map[string]any{"friendly_name": "Mirrored Temp"}},
			},
		}}, nil
	})

	uid := "rm_uid"
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain: sidecar.Domain, Title: "Remove Sidecar", UniqueID: &uid,
		Version: sidecar.ConfigFlowVersion, MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(sidecar.ConfURL, fs.URL(), sidecar.ConfToken, "rm-tok", sidecar.ConfVerifySSL, false),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	t.Cleanup(func() { _, _ = h.entries.Unload(context.Background(), entry.EntryID) })

	waitFor(t, 2*time.Second, "mirrored entity registered", func() bool {
		return h.reg.Entities.Get("sensor.mirrored_temp") != nil
	})

	// Emit remove for unmirrored native entity, followed by remove for mirrored entity to synchronize.
	fs.EmitEvent("subscribe_events", map[string]any{
		"action":    "remove",
		"entity_id": "sensor.native_only",
	})
	fs.EmitEvent("subscribe_events", map[string]any{
		"action":    "remove",
		"entity_id": "sensor.mirrored_temp",
	})

	waitFor(t, 2*time.Second, "mirrored entity removed", func() bool {
		return h.reg.Entities.Get("sensor.mirrored_temp") == nil
	})
	if h.reg.Entities.Get("sensor.native_only") == nil {
		t.Fatal("unmirrored native entity sensor.native_only was deleted by sidecar remove event")
	}
}

func TestCustomIntegrationDescriptionsFiltering(t *testing.T) {
	h := newTestHarness(t, "")
	fs := client.NewFakeServer("desc-tok")
	t.Cleanup(fs.Close)
	setupBasicFakeSidecar(fs)
	fs.OnWS("integration/descriptions", func(map[string]any) (any, *client.FakeWSError) {
		return map[string]any{
			"custom": map[string]any{
				"integration": map[string]any{
					"hacs":  map[string]any{"name": "HACS"},
					"light": map[string]any{"name": "Excluded Native Light"},
				},
				"helper": map[string]any{
					"my_helper": map[string]any{"name": "My Helper"},
					"timer":     map[string]any{"name": "Excluded Timer"},
				},
			},
		}, nil
	})

	uid := "desc_uid"
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain: sidecar.Domain, Title: "Desc Sidecar", UniqueID: &uid,
		Version: sidecar.ConfigFlowVersion, MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(
			sidecar.ConfURL, fs.URL(),
			sidecar.ConfToken, "desc-tok",
			sidecar.ConfVerifySSL, false,
			sidecar.ConfExcludeDomains, pyval.NewList("light", "timer"),
		),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	t.Cleanup(func() { _, _ = h.entries.Unload(context.Background(), entry.EntryID) })

	desc, err := h.sc.CustomIntegrationDescriptions(context.Background())
	if err != nil {
		t.Fatalf("CustomIntegrationDescriptions: %v", err)
	}
	integVal, _ := desc.GetStr("integration")
	integ := integVal.(*pyval.Dict)
	if _, ok := integ.GetStr("hacs"); !ok {
		t.Fatalf("expected allowed custom integration hacs, got %v", integ)
	}
	if _, ok := integ.GetStr("light"); ok {
		t.Fatalf("excluded domain light should have been filtered out: %v", integ)
	}
	helperVal, _ := desc.GetStr("helper")
	helper := helperVal.(*pyval.Dict)
	if _, ok := helper.GetStr("my_helper"); !ok {
		t.Fatalf("expected allowed custom helper my_helper, got %v", helper)
	}
	if _, ok := helper.GetStr("timer"); ok {
		t.Fatalf("excluded domain timer should have been filtered out: %v", helper)
	}
}

func TestConfigEntryAndFlowEventsAndProxyMethods(t *testing.T) {
	h := newTestHarness(t, "")
	fs := client.NewFakeServer("cf-tok")
	t.Cleanup(fs.Close)
	setupBasicFakeSidecar(fs)

	var mu sync.Mutex
	getSingleUnknown := false
	fs.OnSubscribe("config_entries/subscribe", func(int64, map[string]any) ([]any, *client.FakeWSError) {
		return []any{[]any{
			map[string]any{"type": nil, "entry": map[string]any{"entry_id": "ce1", "domain": "hue", "title": "Hue Bridge", "state": "loaded"}},
		}}, nil
	})
	fs.OnSubscribe("config_entries/flow/subscribe", func(int64, map[string]any) ([]any, *client.FakeWSError) {
		return []any{[]any{}}, nil
	})
	fs.OnWS("config_entries/get_single", func(args map[string]any) (any, *client.FakeWSError) {
		mu.Lock()
		unk := getSingleUnknown
		mu.Unlock()
		if unk {
			return nil, &client.FakeWSError{Code: "unknown_command", Message: "Unknown command"}
		}
		return map[string]any{
			"config_entry": map[string]any{"entry_id": args["entry_id"], "domain": "hue", "title": "Hue Single", "state": "loaded"},
		}, nil
	})
	fs.OnWS("config_entries/update", func(args map[string]any) (any, *client.FakeWSError) {
		return map[string]any{
			"config_entry":    map[string]any{"entry_id": args["entry_id"], "domain": "hue", "title": args["title"], "state": "loaded"},
			"require_restart": false,
		}, nil
	})
	fs.OnWS("config_entries/disable", func(map[string]any) (any, *client.FakeWSError) {
		return map[string]any{"require_restart": false}, nil
	})
	fs.OnWS("config_entries/subentries/list", func(map[string]any) (any, *client.FakeWSError) {
		return []any{map[string]any{"subentry_id": "sub1", "title": "Sub 1"}}, nil
	})
	fs.OnWS("config_entries/subentries/update", func(map[string]any) (any, *client.FakeWSError) {
		return map[string]any{}, nil
	})
	fs.OnWS("config_entries/subentries/delete", func(map[string]any) (any, *client.FakeWSError) {
		return map[string]any{}, nil
	})
	fs.OnWS("config_entries/ignore_flow", func(map[string]any) (any, *client.FakeWSError) {
		return map[string]any{}, nil
	})
	fs.OnHTTP(http.MethodPost, "/api/config/config_entries/entry/ce1/reload", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"require_restart":false}`))
	})
	fs.OnHTTP(http.MethodDelete, "/api/config/config_entries/entry/ce1", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"require_restart":false}`))
	})
	fs.OnHTTP(http.MethodPost, "/api/config/config_entries/options/flow", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"form","flow_id":"opt-flow-1","handler":"ce1"}`))
	})
	fs.OnHTTP(http.MethodDelete, "/api/config/config_entries/options/flow/opt-flow-1", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	fs.OnHTTP(http.MethodPost, "/api/config/config_entries/subentries/flow", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"type":"abort","flow_id":"sub-flow-1","reason":"already_configured"}`))
	})
	fs.OnHTTP(http.MethodPost, "/api/config/config_entries/flow", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"message":"bad handler"}`))
	})

	var entryEvents []string
	var flowEvents []string
	unsubEntry := h.sc.SubscribeEntries(context.Background(), nil, func(change configentries.Change, entry *pyval.Dict) {
		mu.Lock()
		entryEvents = append(entryEvents, string(change)+":"+entry.Str("entry_id"))
		mu.Unlock()
	})
	defer unsubEntry()
	unsubFlow := h.sc.SubscribeFlows(func(evType, flowID string, _ *pyval.Dict) {
		mu.Lock()
		flowEvents = append(flowEvents, evType+":"+flowID)
		mu.Unlock()
	})
	defer unsubFlow()

	uid := "cf_uid"
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain: sidecar.Domain, Title: "CF Sidecar", UniqueID: &uid,
		Version: sidecar.ConfigFlowVersion, MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(sidecar.ConfURL, fs.URL(), sidecar.ConfToken, "cf-tok", sidecar.ConfVerifySSL, false),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	t.Cleanup(func() { _, _ = h.entries.Unload(context.Background(), entry.EntryID) })

	// Wait for initial snapshot ce1.
	waitFor(t, 2*time.Second, "ce1 snapshot cached", func() bool {
		_, err := h.sc.GetEntry(context.Background(), "ce1")
		return err == nil
	})

	// Emit config_entries/subscribe incremental events (added, updated, removed).
	fs.EmitEvent("config_entries/subscribe", []any{
		map[string]any{"type": "added", "entry": map[string]any{"entry_id": "ce2", "domain": "hue", "title": "Hue 2"}},
		map[string]any{"type": "updated", "entry": map[string]any{"entry_id": "ce2", "domain": "hue", "title": "Hue 2 Updated"}},
	})
	waitFor(t, 2*time.Second, "ce2 added/updated", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(entryEvents) >= 2
	})
	fs.EmitEvent("config_entries/subscribe", []any{
		map[string]any{"type": "removed", "entry": map[string]any{"entry_id": "ce2", "domain": "hue", "title": "Hue 2 Updated"}},
	})
	waitFor(t, 2*time.Second, "ce2 removed", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(entryEvents) >= 3 && entryEvents[len(entryEvents)-1] == "removed:ce2"
	})

	// Emit config_entries/flow/subscribe events (added, updated).
	fs.EmitEvent("config_entries/flow/subscribe", []any{
		map[string]any{"type": "added", "flow_id": "disc1", "flow": map[string]any{"flow_id": "disc1", "handler": "hue", "context": map[string]any{"source": "zeroconf"}}},
		map[string]any{"type": "updated", "flow_id": "disc1", "flow": map[string]any{"flow_id": "disc1", "handler": "hue", "context": map[string]any{"source": "zeroconf", "title_placeholders": map[string]any{"name": "Lamp"}}}},
	})
	waitFor(t, 2*time.Second, "disc1 flow added", func() bool {
		return len(h.sc.ProgressFlows(context.Background())) == 1
	})

	// IgnoreFlow removes disc1 and notifies flow subscribers.
	if err := h.sc.IgnoreFlow(context.Background(), "disc1", "Ignored Lamp"); err != nil {
		t.Fatalf("IgnoreFlow: %v", err)
	}
	if len(h.sc.ProgressFlows(context.Background())) != 0 {
		t.Fatal("expected disc1 to be removed after IgnoreFlow")
	}
	if err := h.sc.IgnoreFlow(context.Background(), "missing_flow", "X"); err == nil {
		t.Fatal("expected not_found error for unknown flow")
	}

	// GetEntry success + unknown_command cache fallback + not_found.
	got, err := h.sc.GetEntry(context.Background(), "ce1")
	if err != nil || got == nil {
		t.Fatalf("GetEntry = (%v, %v)", got, err)
	}
	mu.Lock()
	getSingleUnknown = true
	mu.Unlock()
	gotFallback, err := h.sc.GetEntry(context.Background(), "ce1")
	if err != nil || gotFallback == nil {
		t.Fatalf("GetEntry fallback = (%v, %v)", gotFallback, err)
	}
	if _, err := h.sc.GetEntry(context.Background(), "unknown_ce"); err == nil {
		t.Fatal("expected not_found error for unknown_ce")
	}

	// UpdateEntry, DisableEntry, ReloadEntry, Subentries CRUD.
	if _, err := h.sc.UpdateEntry(context.Background(), pyval.DictOf("entry_id", "ce1", "title", "Hue Renamed")); err != nil {
		t.Fatalf("UpdateEntry: %v", err)
	}
	if _, err := h.sc.DisableEntry(context.Background(), "ce1", "user"); err != nil {
		t.Fatalf("DisableEntry: %v", err)
	}
	if _, err := h.sc.ReloadEntry(context.Background(), "ce1"); err != nil {
		t.Fatalf("ReloadEntry: %v", err)
	}
	subs, err := h.sc.ListSubentries(context.Background(), "ce1")
	if err != nil || len(subs.Items) != 1 {
		t.Fatalf("ListSubentries = (%v, %v)", subs, err)
	}
	newTitle := "Sub Renamed"
	if err := h.sc.UpdateSubentry(context.Background(), "ce1", "sub1", &newTitle); err != nil {
		t.Fatalf("UpdateSubentry: %v", err)
	}
	if err := h.sc.RemoveSubentry(context.Background(), "ce1", "sub1"); err != nil {
		t.Fatalf("RemoveSubentry: %v", err)
	}

	// Options flow init + DELETE abort cleanup.
	code, body, err := h.sc.InitFlow(context.Background(), "options", pyval.DictOf("handler", "ce1"))
	if err != nil || code != http.StatusOK || !strings.Contains(string(body), "opt-flow-1") {
		t.Fatalf("InitFlow(options) = (%d, %q, %v)", code, body, err)
	}
	delCode, _, err := h.sc.StepFlow(context.Background(), "options", "opt-flow-1", http.MethodDelete, nil)
	if err != nil || delCode != http.StatusOK {
		t.Fatalf("StepFlow(DELETE options) = (%d, %v)", delCode, err)
	}

	// Subentries flow init returning abort.
	subCode, subBody, err := h.sc.InitFlow(context.Background(), "subentries", pyval.DictOf("handler", pyval.NewList("ce1", "sensor")))
	if err != nil || subCode != http.StatusOK || !strings.Contains(string(subBody), "abort") {
		t.Fatalf("InitFlow(subentries) = (%d, %q, %v)", subCode, subBody, err)
	}

	// REST error mapping on 400.
	_, _, err = h.sc.InitFlow(context.Background(), "flow", pyval.DictOf("handler", "hue"))
	if err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("InitFlow 400 = %v, want 400 error", err)
	}

	// RemoveEntry evicts ce1 from local cache.
	if _, err := h.sc.RemoveEntry(context.Background(), "ce1"); err != nil {
		t.Fatalf("RemoveEntry: %v", err)
	}
	if _, err := h.sc.GetEntry(context.Background(), "ce1"); err == nil {
		t.Fatal("expected ce1 to be evicted after RemoveEntry")
	}
}

func TestServiceMatchAllAndErrorMapping(t *testing.T) {
	h := newTestHarness(t, "")
	fs := client.NewFakeServer("svc-tok")
	t.Cleanup(fs.Close)
	setupBasicFakeSidecar(fs)
	fs.OnWS("config/entity_registry/list", func(map[string]any) (any, *client.FakeWSError) {
		return []any{
			map[string]any{"entity_id": "sonos.living", "unique_id": "s-1", "platform": "sonos", "original_name": "Living"},
			map[string]any{"entity_id": "sonos.bedroom", "unique_id": "s-2", "platform": "sonos", "original_name": "Bedroom"},
		}, nil
	})
	fs.OnSubscribe("subscribe_entities", func(int64, map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{
			"a": map[string]any{
				"sonos.living":  map[string]any{"s": "idle", "a": map[string]any{}},
				"sonos.bedroom": map[string]any{"s": "idle", "a": map[string]any{}},
			},
		}}, nil
	})
	fs.OnWS("get_services", func(map[string]any) (any, *client.FakeWSError) {
		return map[string]any{
			"sonos": map[string]any{
				"play": map[string]any{
					"name": "Play", "target": map[string]any{"entity": []any{map[string]any{"domain": []any{"sonos"}}}},
					"response": map[string]any{"optional": true},
				},
				"err_case": map[string]any{"name": "Err"},
			},
		}, nil
	})

	var mu sync.Mutex
	var gotTargets []any
	fs.OnWS("call_service", func(args map[string]any) (any, *client.FakeWSError) {
		if args["service"] == "play" {
			if tgt, ok := args["target"].(map[string]any); ok {
				if eids, ok := tgt["entity_id"].([]any); ok {
					mu.Lock()
					gotTargets = append([]any(nil), eids...)
					mu.Unlock()
				}
			}
			return map[string]any{"response": map[string]any{"ok": true}}, nil
		}
		sd, _ := args["service_data"].(map[string]any)
		code, _ := sd["code"].(string)
		return nil, &client.FakeWSError{Code: code, Message: "err-" + code}
	})

	uid := "svc_uid"
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain: sidecar.Domain, Title: "Svc Sidecar", UniqueID: &uid,
		Version: sidecar.ConfigFlowVersion, MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(sidecar.ConfURL, fs.URL(), sidecar.ConfToken, "svc-tok", sidecar.ConfVerifySSL, false),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	t.Cleanup(func() { _, _ = h.entries.Unload(context.Background(), entry.EntryID) })

	waitFor(t, 2*time.Second, "sonos.play registered", func() bool {
		return h.hass.Services.Has("sonos", "play")
	})

	// entity_id: "all" expands to mirrored sonos entities.
	if _, err := h.hass.Services.Call(context.Background(), "sonos", "play",
		pyval.DictOf("entity_id", "all"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("Call(entity_id=all): %v", err)
	}
	mu.Lock()
	b, _ := json.Marshal(gotTargets)
	mu.Unlock()
	if !strings.Contains(string(b), "sonos.living") || !strings.Contains(string(b), "sonos.bedroom") {
		t.Fatalf("entity_id=all targets = %s, want both sonos entities", b)
	}

	// Empty/unmatched target with return_response=true must return an error.
	if _, err := h.hass.Services.Call(context.Background(), "sonos", "play",
		pyval.DictOf("entity_id", "sonos.nonexistent"), core.CallOptions{Blocking: true, ReturnResponse: true}); err == nil {
		t.Fatal("expected error for empty matched target with return_response=true")
	}

	// mapSidecarServiceError codes.
	for _, tc := range []struct {
		code  string
		check func(error) bool
	}{
		{"not_found", func(err error) bool { var x *core.ServiceNotFound; return errors.As(err, &x) }},
		{"invalid_format", func(err error) bool { var x *schema.Invalid; return errors.As(err, &x) }},
		{"unauthorized", func(err error) bool { var x *core.Unauthorized; return errors.As(err, &x) }},
		{"home_assistant_error", func(err error) bool { var x *core.HomeAssistantError; return errors.As(err, &x) }},
		{"unknown_code", func(err error) bool { var x *core.HomeAssistantError; return errors.As(err, &x) }},
	} {
		_, err := h.hass.Services.Call(context.Background(), "sonos", "err_case",
			pyval.DictOf("code", tc.code), core.CallOptions{Blocking: true})
		if !tc.check(err) {
			t.Fatalf("code %q: got err %T (%v)", tc.code, err, err)
		}
	}
}

func TestValidateAndCallDeviceActionErrors(t *testing.T) {
	h := newTestHarness(t, "")
	fs := client.NewFakeServer("da-err-tok")
	t.Cleanup(fs.Close)
	setupBasicFakeSidecar(fs)
	fs.OnWS("config/device_registry/list", func(map[string]any) (any, *client.FakeWSError) {
		return []any{map[string]any{"id": "sc_dev_err", "name": "Err Dev", "identifiers": []any{[]any{"hue", "err-1"}}}}, nil
	})
	fs.OnWS("config/entity_registry/list", func(map[string]any) (any, *client.FakeWSError) {
		return []any{map[string]any{"entity_id": "light.err_lamp", "unique_id": "err-l1", "platform": "hue", "device_id": "sc_dev_err"}}, nil
	})
	fs.OnSubscribe("subscribe_entities", func(int64, map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{"a": map[string]any{"light.err_lamp": map[string]any{"s": "on", "a": map[string]any{}}}}}, nil
	})
	fs.OnWS("validate_config", func(map[string]any) (any, *client.FakeWSError) {
		return nil, &client.FakeWSError{Code: "invalid_format", Message: "bad action schema"}
	})
	fs.OnWS("execute_script", func(map[string]any) (any, *client.FakeWSError) {
		return nil, &client.FakeWSError{Code: "home_assistant_error", Message: "script failed"}
	})

	uid := "da_err_uid"
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain: sidecar.Domain, Title: "DA Err Sidecar", UniqueID: &uid,
		Version: sidecar.ConfigFlowVersion, MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(sidecar.ConfURL, fs.URL(), sidecar.ConfToken, "da-err-tok", sidecar.ConfVerifySSL, false),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	t.Cleanup(func() { _, _ = h.entries.Unload(context.Background(), entry.EntryID) })

	rt := h.sc.ActiveRuntime()
	hagoDevID, ok := rt.HagoDeviceID("sc_dev_err")
	if !ok {
		t.Fatal("missing hagoDevID")
	}
	act := pyval.DictOf("device_id", hagoDevID, "domain", "hue", "type", "turn_on")

	// WS error from validate_config maps to schema.Invalid.
	if _, handled, err := h.sc.ValidateDeviceAction(context.Background(), act); !handled || err == nil {
		t.Fatalf("ValidateDeviceAction WS err = (%v, %v), want handled + error", handled, err)
	}

	// DeadlineExceeded context falls back gracefully and returns (cfg, true, nil).
	expiredCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	gotCfg, handled, err := h.sc.ValidateDeviceAction(expiredCtx, act)
	if !handled || err != nil || gotCfg == nil {
		t.Fatalf("ValidateDeviceAction timeout fallback = (%v, %v, %v), want (cfg, true, nil)", gotCfg, handled, err)
	}

	// CallDeviceAction WS error maps to HomeAssistantError.
	if handled, err := h.sc.CallDeviceAction(context.Background(), act, nil, nil); !handled || err == nil {
		t.Fatalf("CallDeviceAction WS err = (%v, %v), want handled + error", handled, err)
	}
}

func TestServeHTTPProxy304And502(t *testing.T) {
	h := newTestHarness(t, "")
	fs := client.NewFakeServer("proxy304-tok")
	t.Cleanup(fs.Close)
	setupBasicFakeSidecar(fs)
	fs.OnWS("config/entity_registry/list", func(map[string]any) (any, *client.FakeWSError) {
		return []any{
			map[string]any{"entity_id": "media_player.den", "unique_id": "mp-den", "platform": "sonos", "original_name": "Den"},
		}, nil
	})
	fs.OnSubscribe("subscribe_entities", func(int64, map[string]any) ([]any, *client.FakeWSError) {
		return []any{map[string]any{
			"a": map[string]any{
				"media_player.den": map[string]any{"s": "playing", "a": map[string]any{"friendly_name": "Den"}},
			},
		}}, nil
	})
	fs.OnHTTP(http.MethodGet, "/api/media_player_proxy/media_player.den", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"etag-v1"` {
			w.Header().Set("ETag", `"etag-v1"`)
			w.Header().Set("Cache-Control", "public, max-age=60")
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	})

	uid := "proxy304_uid"
	entry, err := h.entries.Add(context.Background(), configentries.NewEntry{
		Domain: sidecar.Domain, Title: "Proxy304 Sidecar", UniqueID: &uid,
		Version: sidecar.ConfigFlowVersion, MinorVersion: sidecar.ConfigFlowMinorVersion,
		Data: pyval.DictOf(sidecar.ConfURL, fs.URL(), sidecar.ConfToken, "proxy304-tok", sidecar.ConfVerifySSL, false),
	})
	if err != nil {
		t.Fatalf("Add: %v", err)
	}
	t.Cleanup(func() { _, _ = h.entries.Unload(context.Background(), entry.EntryID) })

	waitFor(t, 2*time.Second, "media_player.den mirrored", func() bool {
		return h.hass.States.Get("media_player.den") != nil
	})

	srv := httpapi.NewServer(h.hass, &httpapi.ServerConfig{}, httpapi.Options{Auth: fakeHTTPAuth{tok: "hago-tok"}})
	h.sc.RegisterHTTP(srv)

	// Conditional GET returning 304 must preserve ETag/Cache-Control and send an empty body.
	req304 := httptest.NewRequest(http.MethodGet, "/api/media_player_proxy/media_player.den", nil)
	req304.Header.Set("Authorization", "Bearer hago-tok")
	req304.Header.Set("If-None-Match", `"etag-v1"`)
	rec304 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("304 proxy status = %d, want 304 (body=%q)", rec304.Code, rec304.Body.String())
	}
	if rec304.Header().Get("ETag") != `"etag-v1"` || rec304.Header().Get("Cache-Control") != "public, max-age=60" {
		t.Fatalf("304 proxy headers = %v", rec304.Header())
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("304 proxy body = %q, want empty", rec304.Body.String())
	}

	// Upstream 401 auth failure maps to 502 Bad Gateway.
	req502 := httptest.NewRequest(http.MethodGet, "/api/media_player_proxy/media_player.den", nil)
	req502.Header.Set("Authorization", "Bearer hago-tok")
	rec502 := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec502, req502)
	if rec502.Code != http.StatusBadGateway {
		t.Fatalf("upstream auth err status = %d, want 502", rec502.Code)
	}
}
