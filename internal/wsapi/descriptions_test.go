package wsapi

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestEmbeddedTriggerAndConditionDescriptionsYAML(t *testing.T) {
	for _, file := range []string{"triggers.yaml", "conditions.yaml"} {
		count := 0
		for _, dom := range metadata.Domains() {
			yml, ok, err := metadata.YAML(dom, file)
			if !ok {
				continue
			}
			count++
			if err != nil {
				t.Fatalf("%s/%s: %v", dom, file, err)
			}
			d0, _ := yml.(*pyval.Dict)
			if d0 == nil {
				d0 = pyval.NewDict()
			}
			got, err := loadDescriptions(d0)
			if err != nil {
				t.Errorf("%s/%s: loadDescriptions: %v", dom, file, err)
				continue
			}
			if _, err := pyval.Orjson(got); err != nil {
				t.Errorf("%s/%s: Orjson: %v", dom, file, err)
			}
		}
		if count == 0 {
			t.Errorf("no embedded %s files loaded", file)
		}
	}
}

func TestSubscribeTriggerAndConditionPlatforms(t *testing.T) {
	e := newEnv(t)
	cfg := coreconfig.New(e.h, coreconfig.Options{})
	cfg.Components().Add("homeassistant")
	cfg.Components().Add("zone")
	cfg.Components().Add("mqtt")
	cfg.Components().Add("switch")
	e.api.config = cfg

	var mu sync.Mutex
	var msgs []map[string]any
	done := make(chan struct{}, 8)
	conn := e.api.LocalConn(e.user, func(b []byte) {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Errorf("invalid json: %v (%s)", err, b)
			return
		}
		mu.Lock()
		msgs = append(msgs, m)
		mu.Unlock()
		done <- struct{}{}
	})
	defer conn.CancelSubscriptions()

	conn.Handle(pyval.DictOf("id", int64(1), "type", "trigger_platforms/subscribe"))
	conn.Handle(pyval.DictOf("id", int64(2), "type", "condition_platforms/subscribe"))

	deadline := time.After(3 * time.Second)
	for range 4 {
		select {
		case <-done:
		case <-deadline:
			t.Fatal("timed out waiting for subscription result and initial event")
		}
	}

	mu.Lock()
	defer mu.Unlock()
	byID := map[int][]map[string]any{}
	for _, m := range msgs {
		id := int(m["id"].(float64))
		byID[id] = append(byID[id], m)
	}
	if len(byID[1]) != 2 || byID[1][0]["type"] != "result" || byID[1][0]["success"] != true || byID[1][1]["type"] != "event" {
		t.Fatalf("trigger_platforms/subscribe replies = %v", byID[1])
	}
	trigEv, _ := byID[1][1]["event"].(map[string]any)
	for _, want := range []string{"homeassistant.restart_required", "mqtt", "zone.entered", "switch.turned_on"} {
		if trigEv[want] == nil {
			t.Errorf("trigger_platforms/subscribe missing %q", want)
		}
	}
	for k := range trigEv {
		if strings.HasPrefix(k, ".") {
			t.Errorf("hidden YAML anchor key leaked: %q", k)
		}
	}

	if len(byID[2]) != 2 || byID[2][0]["type"] != "result" || byID[2][0]["success"] != true || byID[2][1]["type"] != "event" {
		t.Fatalf("condition_platforms/subscribe replies = %v", byID[2])
	}
	condEv, _ := byID[2][1]["event"].(map[string]any)
	for _, want := range []string{"homeassistant.restart_required", "zone.in_zone", "switch.is_on"} {
		if condEv[want] == nil {
			t.Errorf("condition_platforms/subscribe missing %q", want)
		}
	}
}

func TestIntegrationDescriptionsShape(t *testing.T) {
	v, err := integrationDescriptions()
	if err != nil {
		t.Fatalf("integrationDescriptions: %v", err)
	}
	d, ok := v.(*pyval.Dict)
	if !ok {
		t.Fatalf("got %T, want *pyval.Dict", v)
	}
	coreVal, ok := d.GetStr("core")
	if !ok {
		t.Fatal("missing core key")
	}
	coreDict, ok := coreVal.(*pyval.Dict)
	if !ok {
		t.Fatalf("core = %T, want *pyval.Dict", coreVal)
	}
	intVal, _ := coreDict.GetStr("integration")
	intDict, ok := intVal.(*pyval.Dict)
	if !ok {
		t.Fatalf("core.integration = %T, want *pyval.Dict", intVal)
	}
	for _, dom := range []string{"mqtt", "zwave_js", "sidecar"} {
		if _, ok := intDict.GetStr(dom); !ok {
			t.Errorf("core.integration missing %q", dom)
		}
	}
	customVal, ok := d.GetStr("custom")
	if !ok {
		t.Fatal("missing custom key")
	}
	customDict, ok := customVal.(*pyval.Dict)
	if !ok {
		t.Fatalf("custom = %T, want *pyval.Dict", customVal)
	}
	for _, k := range []string{"integration", "helper"} {
		if sub, ok := customDict.GetStr(k); !ok {
			t.Errorf("custom missing %q", k)
		} else if _, ok := sub.(*pyval.Dict); !ok {
			t.Errorf("custom.%s = %T, want *pyval.Dict", k, sub)
		}
	}
}

func TestFilterIntegrationDescriptions(t *testing.T) {
	v, err := integrationDescriptions()
	if err != nil {
		t.Fatalf("integrationDescriptions: %v", err)
	}
	baseCore, ok := v.(*pyval.Dict).DictOK("core")
	if !ok {
		t.Fatal("missing core dict")
	}
	baseInt, _ := baseCore.DictOK("integration")
	baseCount := baseInt.Len()

	native := map[string]bool{
		"esphome":            true,
		"homekit_controller": true,
		"local_calendar":     true,
		"mqtt":               true,
		"sidecar":            true,
		"template":           true,
	}

	// Standalone (no sidecar): filtered down to native integrations + helpers,
	// plus the "hago" brand grouping native config-flow integrations.
	standalone := filterIntegrationDescriptions(baseCore, native, true)
	stInt, ok := standalone.DictOK("integration")
	if !ok {
		t.Fatal("standalone missing integration")
	}
	for _, want := range []string{"esphome", "apollo_automation", "local_calendar", "sidecar", "mqtt", "apple", "hago"} {
		if !stInt.HasStr(want) {
			t.Errorf("standalone integration missing %q", want)
		}
	}
	if stInt.HasStr("abode") {
		t.Error("standalone integration should filter out non-native abode")
	}
	// Nested brand ("apple") should only retain native sub-integrations.
	apple, _ := stInt.DictOK("apple")
	appleSubs, _ := apple.DictOK("integrations")
	if !appleSubs.HasStr("homekit_controller") || appleSubs.HasStr("apple_tv") {
		t.Errorf("apple sub-integrations = %v, want only homekit_controller", appleSubs.Keys())
	}
	// "hago" brand should contain native config_flow integrations from both
	// top-level and nested brands.
	hagoBrand, _ := stInt.DictOK("hago")
	if name, _ := hagoBrand.StrOK("name"); name != "hago (Native)" {
		t.Errorf("hago brand name = %q, want %q", name, "hago (Native)")
	}
	hagoSubs, _ := hagoBrand.DictOK("integrations")
	for _, want := range []string{"esphome", "homekit_controller", "local_calendar", "mqtt", "sidecar"} {
		if !hagoSubs.HasStr(want) {
			t.Errorf("hago brand missing %q", want)
		}
	}
	// Helpers: keep storage helpers (config_flow=false) + native config_flow helpers,
	// drop unsupported config_flow helpers.
	stHelper, _ := standalone.DictOK("helper")
	if !stHelper.HasStr("input_boolean") || !stHelper.HasStr("template") {
		t.Error("standalone helper missing input_boolean or template")
	}
	if stHelper.HasStr("compensation") {
		t.Error("standalone helper should filter out non-native compensation")
	}

	// With sidecar active: keep all upstream entries AND still include "hago" brand.
	withSidecar := filterIntegrationDescriptions(baseCore, native, false)
	scInt, _ := withSidecar.DictOK("integration")
	if !scInt.HasStr("abode") || !scInt.HasStr("hago") {
		t.Error("with-sidecar integration should have both abode and hago brand")
	}
	scHelper, _ := withSidecar.DictOK("helper")
	if !scHelper.HasStr("compensation") {
		t.Error("with-sidecar helper should keep compensation")
	}

	// Cached base dict must not have been mutated.
	if baseInt.Len() != baseCount || baseInt.HasStr("hago") {
		t.Errorf("cached base integration dict was mutated (len=%d, want %d)", baseInt.Len(), baseCount)
	}
}

func TestHandleIntegrationDescriptionsWS(t *testing.T) {
	e := newEnv(t)
	hasSidecar := false
	e.api.nativeFlowDomains = func() []string { return []string{"esphome", "local_calendar", "sidecar"} }
	e.api.hasSidecar = func() bool { return hasSidecar }
	e.api.customIntegrationDescriptions = func(context.Context) (*pyval.Dict, error) {
		if !hasSidecar {
			return nil, nil
		}
		return pyval.DictOf(
			"integration", pyval.DictOf("hacs", pyval.DictOf("name", "HACS", "config_flow", true)),
			"helper", pyval.NewDict(),
		), nil
	}

	replies := make(chan map[string]any, 4)
	conn := e.api.LocalConn(e.user, func(b []byte) {
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Errorf("invalid json: %v", err)
			return
		}
		replies <- m
	})
	defer conn.CancelSubscriptions()

	call := func(id int64) map[string]any {
		t.Helper()
		conn.Handle(pyval.DictOf("id", id, "type", "integration/descriptions"))
		select {
		case msg := <-replies:
			if msg["success"] != true {
				t.Fatalf("id=%d failed: %v", id, msg)
			}
			return msg["result"].(map[string]any)
		case <-time.After(3 * time.Second):
			t.Fatalf("id=%d timed out", id)
			return nil
		}
	}

	// Standalone: filtered to native + hago brand, empty custom.
	res := call(1)
	coreInt := res["core"].(map[string]any)["integration"].(map[string]any)
	if coreInt["abode"] != nil {
		t.Error("standalone WS reply should filter out abode")
	}
	if coreInt["esphome"] == nil || coreInt["hago"] == nil {
		t.Error("standalone WS reply missing esphome or hago brand")
	}
	customInt := res["custom"].(map[string]any)["integration"].(map[string]any)
	if len(customInt) != 0 {
		t.Errorf("standalone WS custom integrations = %v, want empty", customInt)
	}

	// Sidecar active: full core + hago brand + merged custom integrations.
	hasSidecar = true
	res = call(2)
	coreInt = res["core"].(map[string]any)["integration"].(map[string]any)
	if coreInt["abode"] == nil || coreInt["hago"] == nil {
		t.Error("sidecar WS reply missing abode or hago brand")
	}
	customInt = res["custom"].(map[string]any)["integration"].(map[string]any)
	if customInt["hacs"] == nil {
		t.Errorf("sidecar WS custom integrations missing hacs: %v", customInt)
	}
}
