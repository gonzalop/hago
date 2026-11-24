package wsapi

import (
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
