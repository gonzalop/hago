package bootstrap

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func dictGet(t *testing.T, d *pyval.Dict, k string) any {
	t.Helper()
	v, ok := d.GetStr(k)
	if !ok {
		t.Fatalf("missing key %q in %v", k, d)
	}
	return v
}

func TestAutomationAndTargetWSCommands(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg := fmt.Sprintf("http:\n  server_host: 127.0.0.1\n  server_port: %d\n", freePort(t))
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	in, err := Start(Options{ConfigDir: dir, HTTP: true, Offline: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer in.Stop(context.Background())

	if err := in.Hass.States.Set("light.lamp", "off", nil, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := in.Hass.States.Set("light.desk", "on", nil, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}

	user, err := in.Auth.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var sent []*pyval.Dict
	ch := make(chan *pyval.Dict, 32)
	conn := in.WS.LocalConn(user, func(b []byte) {
		if v, err := pyval.FromJSON(b); err == nil {
			if d, ok := v.(*pyval.Dict); ok {
				mu.Lock()
				sent = append(sent, d)
				mu.Unlock()
				ch <- d
			}
		}
	})
	defer conn.CancelSubscriptions()

	call := func(msg *pyval.Dict) *pyval.Dict {
		t.Helper()
		wantID, _ := msg.GetStr("id")
		conn.Handle(msg)
		deadline := time.After(2 * time.Second)
		for {
			select {
			case d := <-ch:
				typ, _ := d.GetStr("type")
				id, _ := d.GetStr("id")
				if typ == "result" && id == wantID {
					return d
				}
			case <-deadline:
				t.Fatalf("timed out waiting for result of %v", msg)
			}
		}
	}

	// 1. explain_target
	res := call(pyval.DictOf(
		"id", int64(1),
		"type", "explain_target",
		"target", pyval.DictOf("entity_id", pyval.NewList("light.lamp", "light.desk")),
	))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("explain_target failed: %v", res)
	}
	expDict := dictGet(t, res, "result").(*pyval.Dict)
	inc := dictGet(t, expDict, "includes").(*pyval.List)
	if len(inc.Items) != 2 {
		t.Fatalf("explain_target includes len = %d, want 2", len(inc.Items))
	}

	// 2. test_condition (false)
	res = call(pyval.DictOf(
		"id", int64(2),
		"type", "test_condition",
		"condition", pyval.DictOf("condition", "state", "entity_id", "light.lamp", "state", "on"),
	))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("test_condition failed: %v", res)
	}
	if got := dictGet(t, dictGet(t, res, "result").(*pyval.Dict), "result"); got != false {
		t.Fatalf("test_condition = %v, want false", got)
	}

	// 3. subscribe_condition: initial false, then true when light.lamp turns on.
	res = call(pyval.DictOf(
		"id", int64(3),
		"type", "subscribe_condition",
		"condition", pyval.DictOf("condition", "state", "entity_id", "light.lamp", "state", "on"),
	))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("subscribe_condition failed: %v", res)
	}

	// 4. subscribe_trigger: fires when light.lamp -> on.
	res = call(pyval.DictOf(
		"id", int64(4),
		"type", "subscribe_trigger",
		"trigger", pyval.DictOf("trigger", "state", "entity_id", "light.lamp", "to", "on"),
	))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("subscribe_trigger failed: %v", res)
	}

	mu.Lock()
	beforeEvents := len(sent)
	mu.Unlock()
	if err := in.Hass.States.Set("light.lamp", "on", nil, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	in.Hass.BlockTillDone()

	var gotCondTrue, gotTrigEvent bool
	mu.Lock()
	for _, m := range sent[beforeEvents:] {
		if typ, _ := m.GetStr("type"); typ != "event" {
			continue
		}
		id, _ := m.GetStr("id")
		ev, _ := m.GetStr("event")
		evDict, _ := ev.(*pyval.Dict)
		if id == int64(3) && evDict != nil {
			if r, _ := evDict.GetStr("result"); r == true {
				gotCondTrue = true
			}
		}
		if id == int64(4) && evDict != nil {
			if _, ok := evDict.GetStr("variables"); ok {
				gotTrigEvent = true
			}
		}
	}
	mu.Unlock()
	if !gotCondTrue {
		t.Fatal("subscribe_condition did not emit result=true on state change")
	}
	if !gotTrigEvent {
		t.Fatal("subscribe_trigger did not emit trigger event on state change")
	}

	// 5. execute_script
	var fired bool
	_, _ = in.Hass.Bus.Listen("test_ws_script_ev", func(*core.Event) { fired = true }, nil)
	res = call(pyval.DictOf(
		"id", int64(5),
		"type", "execute_script",
		"sequence", pyval.NewList(pyval.DictOf("event", "test_ws_script_ev")),
	))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("execute_script failed: %v", res)
	}
	if !fired {
		t.Fatal("execute_script did not fire test_ws_script_ev")
	}

	// 6. validate_config (valid trigger + invalid condition + valid action)
	res = call(pyval.DictOf(
		"id", int64(6),
		"type", "validate_config",
		"triggers", pyval.DictOf("trigger", "state", "entity_id", "light.lamp", "to", "on"),
		"conditions", pyval.DictOf("condition", "state", "entity_id", "not_an_entity"),
		"actions", pyval.NewList(pyval.DictOf("event", "ev_ok")),
	))
	if ok, _ := res.GetStr("success"); ok != true {
		t.Fatalf("validate_config failed: %v", res)
	}
	valRes := dictGet(t, res, "result").(*pyval.Dict)
	if v := dictGet(t, dictGet(t, valRes, "triggers").(*pyval.Dict), "valid"); v != true {
		t.Fatalf("triggers valid = %v, want true (%v)", v, valRes)
	}
	if v := dictGet(t, dictGet(t, valRes, "conditions").(*pyval.Dict), "valid"); v != false {
		t.Fatalf("conditions valid = %v, want false (%v)", v, valRes)
	}
	if v := dictGet(t, dictGet(t, valRes, "actions").(*pyval.Dict), "valid"); v != true {
		t.Fatalf("actions valid = %v, want true (%v)", v, valRes)
	}
}
