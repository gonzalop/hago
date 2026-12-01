package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

const stage5ConfigYAML = `homeassistant:
  name: Stage 5 Exit
  latitude: 40.4168
  longitude: -3.7038
  elevation: 650
  unit_system: metric
  time_zone: UTC

input_boolean:
  entry:
    name: Entry
  bp_in:
    name: Blueprint in
  bp_out:
    name: Blueprint out

input_number:
  level:
    name: Level
    min: 0
    max: 100
    initial: 10

input_text:
  status:
    name: Status
    initial: idle
    max: 100

counter:
  runs:
    name: Runs
    initial: 0

automation: !include automations.yaml
script: !include scripts.yaml
scene: !include scenes.yaml
template: !include templates.yaml
`

var stage5FixtureFiles = map[string]string{
	".storage/core.config_entries": `{
  "version": 1,
  "minor_version": 5,
  "key": "core.config_entries",
  "data": {
    "entries": [
      {
        "created_at": "2026-10-01T10:00:00.000000+00:00",
        "data": {},
        "disabled_by": null,
        "discovery_keys": {},
        "domain": "group",
        "entry_id": "01JSTAGE5ENTRY000000000001",
        "minor_version": 1,
        "modified_at": "2026-10-01T10:00:00.000000+00:00",
        "options": {
          "name": "Desk group",
          "group_type": "switch",
          "entities": ["switch.desk"],
          "hide_members": false,
          "all": false
        },
        "pref_disable_new_entities": false,
        "pref_disable_polling": false,
        "source": "user",
        "subentries": [],
        "title": "Desk group",
        "unique_id": null,
        "version": 1
      }
    ]
  }
}`,
	".storage/core.device_registry": `{
  "version": 3,
  "minor_version": 4,
  "key": "core.device_registry",
  "data": {
    "devices": [
      {
        "area_id": null,
        "config_entry_id": "01JSTAGE5ENTRY000000000001",
        "config_subentry_id": null,
        "configuration_url": null,
        "connections": [],
        "created_at": "2026-11-17T01:29:27.085468+00:00",
        "disabled_by": null,
        "entry_type": null,
        "hw_version": null,
        "id": "440b8df307128456f2530bc111acb63d",
        "identifiers": [["stage5", "desk"]],
        "labels": [],
        "composite_device_id": null,
        "composite_primary_config_entry": null,
        "split_at": null,
        "manufacturer": "hago",
        "model": "Desk Switch",
        "model_id": null,
        "modified_at": "2026-11-17T01:29:27.085515+00:00",
        "name_by_user": null,
        "name": "Desk",
        "has_composite_identifiers": false,
        "primary_config_entry": "01JSTAGE5ENTRY000000000001",
        "serial_number": null,
        "sw_version": null,
        "via_device_id": null
      }
    ],
    "child_devices": [],
    "deleted_devices": []
  }
}`,
	".storage/core.entity_registry": `{
  "version": 1,
  "minor_version": 24,
  "key": "core.entity_registry",
  "data": {
    "entities": [
      {
        "aliases": [],
        "aliases_v2": [null],
        "area_id": null,
        "categories": {},
        "capabilities": null,
        "compat_name": null,
        "config_entry_id": null,
        "config_subentry_id": null,
        "created_at": "2026-11-17T01:29:26.735006+00:00",
        "device_class": null,
        "device_id": "440b8df307128456f2530bc111acb63d",
        "disabled_by": null,
        "entity_category": null,
        "entity_id": "switch.desk",
        "hidden_by": null,
        "icon": null,
        "id": "58e9477abff93b0edcf8fe498d8bb66f",
        "has_entity_name": false,
        "labels": [],
        "modified_at": "2026-11-17T01:29:27.080986+00:00",
        "name": null,
        "object_id_base": "Desk",
        "options": {"conversation": {"should_expose": false}},
        "original_device_class": null,
        "original_icon": null,
        "original_name": "Desk",
        "platform": "template",
        "suggested_object_id": null,
        "supported_features": 0,
        "translation_key": null,
        "unique_id": "desk_switch",
        "previous_unique_id": null,
        "unit_of_measurement": null
      }
    ],
    "deleted_entities": [],
    "settings": {"entity_id_parts": null}
  }
}`,
	"blueprints/automation/sync_bool.yaml": `blueprint:
  name: Sync Boolean
  domain: automation
  input:
    src:
      selector:
        entity: {}
    dst:
      selector:
        entity: {}

triggers:
  - trigger: state
    entity_id: !input src
    to: "on"

actions:
  - action: input_boolean.turn_on
    target:
      entity_id: !input dst
`,
	"blueprints/script/set_status.yaml": `blueprint:
  name: Set Status
  domain: script
  input:
    text_value:
      default: from_bp
      selector:
        text: {}

variables:
  val: !input text_value

sequence:
  - action: input_text.set_value
    target:
      entity_id: input_text.status
    data:
      value: "{{ val }}"
`,
	"blueprints/template/scaled_num.yaml": `blueprint:
  name: Scaled Number
  domain: template
  input:
    source:
      selector:
        entity: {}
    factor:
      default: 2
      selector:
        number:
          min: 1
          max: 10

variables:
  src: !input source
  k: !input factor

sensor:
  state: "{{ (states(src) | int(0)) * k }}"
`,
	"automations.yaml": `- id: main_flow
  alias: Main flow
  trace:
    stored_traces: 3
  triggers:
    - trigger: state
      entity_id: input_boolean.entry
      to: "on"
  conditions:
    - condition: numeric_state
      entity_id: input_number.level
      above: 5
  actions:
    - action: script.record_run
      data:
        note: activated
      response_variable: script_res
    - action: scene.turn_on
      target:
        entity_id: scene.stage_5_active
    - event: stage5_done
      event_data:
        tag: "{{ script_res.status }}"
- id: bp_flow
  alias: Blueprint flow
  use_blueprint:
    path: sync_bool.yaml
    input:
      src: input_boolean.bp_in
      dst: input_boolean.bp_out
- id: dev_flow
  alias: Device flow
  triggers:
    - trigger: device
      domain: switch
      device_id: 440b8df307128456f2530bc111acb63d
      entity_id: 58e9477abff93b0edcf8fe498d8bb66f
      type: turned_on
  actions:
    - action: counter.increment
      target:
        entity_id: counter.runs
`,
	"scripts.yaml": `record_run:
  alias: Record run
  fields:
    note:
      selector:
        text: {}
  variables:
    out_note: "run:{{ note | default('none') }}"
  sequence:
    - action: input_text.set_value
      target:
        entity_id: input_text.status
      data:
        value: "{{ out_note }}"
    - variables:
        reply:
          status: "{{ note }}"
    - stop: done
      response_variable: reply
bp_script:
  alias: BP Script
  use_blueprint:
    path: set_status.yaml
    input:
      text_value: bp_ok
`,
	"scenes.yaml": `- id: stage5_active
  name: Stage 5 Active
  entities:
    input_number.level: "42"
`,
	"templates.yaml": `- triggers:
    - trigger: event
      event_type: stage5_done
  trigger_variables:
    kind: flow
  variables:
    tag: "{{ trigger.event.data.tag }}"
  actions:
    - variables:
        badge: "{{ kind }}-{{ tag }}"
  sensor:
    - name: Stage5 badge
      unique_id: stage5_badge
      state: "{{ badge }}"
  binary_sensor:
    - name: Stage5 pulse
      unique_id: stage5_pulse
      state: "{{ tag == 'activated' }}"
      auto_off: "00:05:00"
- switch:
    - name: Desk
      unique_id: desk_switch
      turn_on: []
      turn_off: []
- use_blueprint:
    path: scaled_num.yaml
    input:
      source: input_number.level
      factor: 2
  name: Stage5 scaled
  unique_id: stage5_scaled
`,
}

func writeStage5Fixture(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(stage5ConfigYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	for rel, content := range stage5FixtureFiles {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

type stage5WS struct {
	ws     *websocket.Conn
	nextID int
}

func dialStage5WS(t *testing.T, base, token string) *stage5WS {
	t.Helper()
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(-1)
	c := &stage5WS{ws: ws}
	_ = c.read(t) // auth_required
	c.send(t, map[string]any{"type": "auth", "access_token": token})
	if m := c.read(t); m["type"] != "auth_ok" {
		t.Fatalf("ws auth: %v", m)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	return c
}

func (c *stage5WS) send(t *testing.T, msg map[string]any) {
	t.Helper()
	b, _ := json.Marshal(msg)
	if err := c.ws.Write(context.Background(), websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
}

func (c *stage5WS) read(t *testing.T) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := c.ws.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func (c *stage5WS) call(t *testing.T, typ string, fields map[string]any) any {
	t.Helper()
	c.nextID++
	id := c.nextID
	req := map[string]any{"id": id, "type": typ}
	maps.Copy(req, fields)
	c.send(t, req)
	for {
		m := c.read(t)
		if rid, ok := m["id"].(float64); ok && int(rid) == id && m["type"] == "result" {
			if m["success"] != true {
				t.Fatalf("ws %s failed: %v", typ, m)
			}
			return m["result"]
		}
	}
}

func stage5HTTP(t *testing.T, method, url, token, body string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func waitState(t *testing.T, in *Instance, entityID, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := in.Hass.States.Get(entityID); st != nil && st.State == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s state = %v, want %q", entityID, in.Hass.States.Get(entityID), want)
}

func waitPresence(t *testing.T, in *Instance, entityID string, want bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if (in.Hass.States.Get(entityID) != nil) == want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("%s present = %v, want %v", entityID, !want, want)
}

func callEntityService(t *testing.T, in *Instance, domain, service, entityID string) {
	t.Helper()
	if _, err := in.Hass.Services.Call(context.Background(), domain, service,
		nil, core.CallOptions{Blocking: true, Target: pyval.DictOf("entity_id", entityID)}); err != nil {
		t.Fatalf("%s.%s(%s): %v", domain, service, entityID, err)
	}
}

// TestStage5ExitCheck exercises the integrated Stage 5 stack end to end:
// blueprints, device automation, automations, scripts, scenes, traces,
// trigger-based template entities, config editor REST API, and restart restore.
func TestStage5ExitCheck(t *testing.T) {
	t.Parallel()
	d, base := httpInstance(t, wsStorageKeys, "", func(dir string) { writeStage5Fixture(t, dir) })
	if _, err := d.in.Registries.Entities.UpdateEntity("switch.desk", registry.EntityUpdate{DeviceID: registry.Str("440b8df307128456f2530bc111acb63d")}); err != nil {
		t.Fatal(err)
	}
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	ws := dialStage5WS(t, base, token)

	// 1. Blueprints: custom blueprints across automation/script/template + substitution.
	bpList, _ := ws.call(t, "blueprint/list", map[string]any{"domain": "automation"}).(map[string]any)
	if bpList["sync_bool.yaml"] == nil {
		t.Fatalf("unexpected automation blueprint/list: %v", bpList)
	}
	if sbp, _ := ws.call(t, "blueprint/list", map[string]any{"domain": "script"}).(map[string]any); sbp["set_status.yaml"] == nil {
		t.Fatalf("unexpected script blueprint/list: %v", sbp)
	}
	if tbp, _ := ws.call(t, "blueprint/list", map[string]any{"domain": "template"}).(map[string]any); tbp["scaled_num.yaml"] == nil {
		t.Fatalf("unexpected template blueprint/list: %v", tbp)
	}
	subRes, _ := ws.call(t, "blueprint/substitute", map[string]any{
		"domain": "automation",
		"path":   "sync_bool.yaml",
		"input":  map[string]any{"src": "input_boolean.bp_in", "dst": "input_boolean.bp_out"},
	}).(map[string]any)
	if !strings.Contains(fmt.Sprint(subRes["substituted_config"]), "input_boolean.bp_out") {
		t.Fatalf("unexpected blueprint/substitute: %v", subRes)
	}

	// 2. Device automation: list triggers/conditions/actions for 440b8df307128456f2530bc111acb63d.
	for _, kind := range []string{"trigger", "condition", "action"} {
		res, _ := ws.call(t, "device_automation/"+kind+"/list", map[string]any{"device_id": "440b8df307128456f2530bc111acb63d"}).([]any)
		if len(res) == 0 {
			t.Fatalf("device_automation/%s/list returned empty", kind)
		}
	}

	// 3. Runtime chain: automation -> script -> scene -> event -> trigger template.
	callEntityService(t, d.in, "input_boolean", "turn_on", "input_boolean.entry")
	d.in.Hass.BlockTillDone()
	waitState(t, d.in, "input_text.status", "run:activated")
	waitState(t, d.in, "input_number.level", "42.0")
	waitState(t, d.in, "sensor.stage5_badge", "flow-activated")
	waitState(t, d.in, "binary_sensor.stage5_pulse", "on")
	waitState(t, d.in, "sensor.stage5_scaled", "84")

	// Blueprint automation & device-trigger automation.
	callEntityService(t, d.in, "input_boolean", "turn_on", "input_boolean.bp_in")
	d.in.Hass.BlockTillDone()
	waitState(t, d.in, "input_boolean.bp_out", "on")

	callEntityService(t, d.in, "switch", "turn_off", "switch.desk")
	callEntityService(t, d.in, "switch", "turn_on", "switch.desk")
	d.in.Hass.BlockTillDone()
	waitState(t, d.in, "counter.runs", "1")

	// 4. Traces: list, get, and child link to script.record_run.
	traces, _ := ws.call(t, "trace/list", map[string]any{"domain": "automation", "item_id": "main_flow"}).([]any)
	if len(traces) != 1 {
		t.Fatalf("automation main_flow trace count = %d, want 1", len(traces))
	}
	runID := traces[0].(map[string]any)["run_id"].(string)
	tr, _ := ws.call(t, "trace/get", map[string]any{"domain": "automation", "item_id": "main_flow", "run_id": runID}).(map[string]any)
	if tr["script_execution"] != "finished" {
		t.Fatalf("trace script_execution = %v", tr["script_execution"])
	}
	steps, _ := tr["trace"].(map[string]any)
	actionSteps, _ := steps["action/0"].([]any)
	if len(actionSteps) == 0 || actionSteps[0].(map[string]any)["child_id"] == nil {
		t.Fatalf("expected child_id on action/0 trace step, got %v", actionSteps)
	}
	ctxs, _ := ws.call(t, "trace/contexts", nil).(map[string]any)
	if len(ctxs) == 0 {
		t.Fatal("expected non-empty trace/contexts")
	}

	// 5. Config editor REST API: create, trigger+trace, edit, delete automation, script, scene.
	code, body := stage5HTTP(t, "POST", base+"/api/config/automation/config/ui_auto", token,
		`{"alias":"UI Auto","triggers":[{"trigger":"state","entity_id":"input_boolean.bp_in"}],"actions":[{"action":"counter.increment","target":{"entity_id":"counter.runs"}}],"trace":{"stored_traces":2}}`)
	if code != http.StatusOK || body["result"] != "ok" {
		t.Fatalf("create ui_auto: %d %v", code, body)
	}
	waitPresence(t, d.in, "automation.ui_auto", true)

	callEntityService(t, d.in, "automation", "trigger", "automation.ui_auto")
	waitState(t, d.in, "counter.runs", "2")
	uiTraces, _ := ws.call(t, "trace/list", map[string]any{"domain": "automation", "item_id": "ui_auto"}).([]any)
	if len(uiTraces) != 1 {
		t.Fatalf("ui_auto trace count = %d, want 1", len(uiTraces))
	}

	code, body = stage5HTTP(t, "POST", base+"/api/config/automation/config/ui_auto", token,
		`{"alias":"UI Auto Edited","triggers":[{"trigger":"state","entity_id":"input_boolean.bp_in"}],"actions":[{"action":"input_text.set_value","target":{"entity_id":"input_text.status"},"data":{"value":"ui_edited"}}],"trace":{"stored_traces":2}}`)
	if code != http.StatusOK || body["result"] != "ok" {
		t.Fatalf("edit ui_auto: %d %v", code, body)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if st := d.in.Hass.States.Get("automation.ui_auto"); st != nil {
			if fn, _ := st.Attributes.GetStr("friendly_name"); fn == "UI Auto Edited" {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	callEntityService(t, d.in, "automation", "trigger", "automation.ui_auto")
	waitState(t, d.in, "input_text.status", "ui_edited")

	if code, _ = stage5HTTP(t, "DELETE", base+"/api/config/automation/config/ui_auto", token, ""); code != http.StatusOK {
		t.Fatalf("delete ui_auto: %d", code)
	}
	waitPresence(t, d.in, "automation.ui_auto", false)

	// Script & scene editor CRUD.
	if code, _ = stage5HTTP(t, "POST", base+"/api/config/script/config/ui_script", token, `{"sequence":[{"delay":0}]}`); code != http.StatusOK {
		t.Fatalf("create ui_script: %d", code)
	}
	waitPresence(t, d.in, "script.ui_script", true)
	if code, _ = stage5HTTP(t, "DELETE", base+"/api/config/script/config/ui_script", token, ""); code != http.StatusOK {
		t.Fatalf("delete ui_script: %d", code)
	}
	waitPresence(t, d.in, "script.ui_script", false)

	if code, _ = stage5HTTP(t, "POST", base+"/api/config/scene/config/ui_scene", token,
		`{"name":"UI Scene","entities":{"input_number.level":"15"}}`); code != http.StatusOK {
		t.Fatalf("create ui_scene: %d", code)
	}
	waitPresence(t, d.in, "scene.ui_scene", true)
	if code, _ = stage5HTTP(t, "DELETE", base+"/api/config/scene/config/ui_scene", token, ""); code != http.StatusOK {
		t.Fatalf("delete ui_scene: %d", code)
	}
	waitPresence(t, d.in, "scene.ui_scene", false)

	// 6. Restart persistence: traces, automation last_triggered, and trigger binary_sensor auto_off.
	savedTrig, _ := d.in.Hass.States.Get("automation.main_flow").Attributes.GetStr("last_triggered")
	d.in.Stop(context.Background())

	restarted, err := Start(Options{ConfigDir: d.dir, HTTP: true, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatalf("restart Start: %v", err)
	}
	t.Cleanup(func() { restarted.Stop(context.Background()) })

	st := restarted.Hass.States.Get("automation.main_flow")
	if st == nil {
		t.Fatal("restarted automation.main_flow is nil")
	}
	gotTrig, _ := st.Attributes.GetStr("last_triggered")
	if fmt.Sprint(gotTrig) != fmt.Sprint(savedTrig) {
		t.Fatalf("restarted automation.main_flow last_triggered = %v, want %v", gotTrig, savedTrig)
	}
	waitState(t, restarted, "binary_sensor.stage5_pulse", "on")
	if restarted.Hass.States.Get("automation.ui_auto") != nil {
		t.Fatal("deleted ui_auto reappeared after restart")
	}
	wsRestarted := dialStage5WS(t, base, token)
	restoredTraces, _ := wsRestarted.call(t, "trace/list", map[string]any{
		"domain": "automation", "item_id": "main_flow",
	}).([]any)
	if len(restoredTraces) != 1 {
		t.Fatalf("restored trace/list = %v, want 1 trace", restoredTraces)
	}
}

// TestStage5ExitCheckBrowser verifies the embedded frontend's automation,
// editor, trace, script, scene and blueprint views load in headless Chrome
// with zero runtime exceptions (skipped when no Chrome binary is found).
func TestStage5ExitCheckBrowser(t *testing.T) {
	t.Parallel()
	chromeBin := findChromeBinary()
	if chromeBin == "" {
		t.Skip("no headless Chrome binary found")
	}
	d, base := httpInstance(t, wsStorageKeys, "", func(dir string) { writeStage5Fixture(t, dir) })
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	callEntityService(t, d.in, "input_boolean", "turn_on", "input_boolean.entry")

	// Launch Chrome CDP.
	cdpPort := freePort(t)
	profile := t.TempDir()
	cmd := exec.Command(chromeBin, "--headless=new", "--no-sandbox", "--no-first-run",
		fmt.Sprintf("--remote-debugging-port=%d", cdpPort),
		"--user-data-dir="+profile, "--lang=en-US", "--window-size=1280,900", "about:blank")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()

	wsURL := waitStage5ChromeCDP(t, cdpPort)
	ctx := context.Background()
	cdp, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cdp.CloseNow()
	cdp.SetReadLimit(-1) // CDP events carry whole WebSocket frames

	knownUnknownWS := map[string]bool{
		"recorder/info":       true, // stage 6
		"search/related":      true, // search not implemented yet (browserMissing)
		"subscribe_condition": true, // condition live change tracking shortcut (5b/5i)
	}
	var pageExceptions []string
	var wsErrors []string
	sentWS := map[int64]string{}
	handleCDPEvent := func(msg map[string]any) {
		p, _ := msg["params"].(map[string]any)
		switch msg["method"] {
		case "Runtime.exceptionThrown":
			if !isKnownRecorderInfoRejection(msg) {
				pageExceptions = append(pageExceptions, fmt.Sprint(p["exceptionDetails"]))
			}
		case "Network.webSocketFrameSent", "Network.webSocketFrameReceived":
			resp, _ := p["response"].(map[string]any)
			raw, _ := resp["payloadData"].(string)
			var frames []map[string]any
			if strings.HasPrefix(raw, "[") {
				_ = json.Unmarshal([]byte(raw), &frames)
			} else if strings.HasPrefix(raw, "{") {
				var single map[string]any
				if json.Unmarshal([]byte(raw), &single) == nil {
					frames = []map[string]any{single}
				}
			}
			for _, f := range frames {
				id, ok := f["id"].(float64)
				if !ok {
					continue
				}
				if msg["method"] == "Network.webSocketFrameSent" {
					sentWS[int64(id)] = fmt.Sprint(f["type"])
				} else if f["type"] == "result" && f["success"] == false {
					cmdType := sentWS[int64(id)]
					errObj, _ := f["error"].(map[string]any)
					if errObj["code"] == "unknown_command" && knownUnknownWS[cmdType] {
						continue
					}
					wsErrors = append(wsErrors, fmt.Sprintf("%s -> %v", cmdType, f["error"]))
				}
			}
		}
	}
	nextID := 0
	cdpCall := func(method string, params map[string]any) map[string]any {
		t.Helper()
		nextID++
		id := nextID
		req := map[string]any{"id": id, "method": method, "params": params}
		b, _ := json.Marshal(req)
		if err := cdp.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		for {
			_, rb, err := cdp.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var msg map[string]any
			if err := json.Unmarshal(rb, &msg); err != nil {
				continue
			}
			if _, isEvent := msg["method"].(string); isEvent {
				handleCDPEvent(msg)
			}
			if rid, ok := msg["id"].(float64); ok && int(rid) == id {
				res, _ := msg["result"].(map[string]any)
				return res
			}
		}
	}
	eval := func(expr string) any {
		res := cdpCall("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
		r, _ := res["result"].(map[string]any)
		return r["value"]
	}

	tokJSON, _ := json.Marshal(map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   1800,
		"hassUrl":      base,
		"clientId":     base + "/",
		"expires":      time.Now().UnixMilli() + 1800*1000,
	})
	cdpCall("Page.enable", nil)
	cdpCall("Runtime.enable", nil)
	cdpCall("Network.enable", nil)
	cdpCall("Page.navigate", map[string]any{"url": base + "/"})
	deadlineOrigin := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadlineOrigin) {
		if orig, _ := eval("location.origin").(string); orig == base {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	eval(fmt.Sprintf("localStorage.setItem('hassTokens', %s)", strconv.Quote(string(tokJSON))))

	for _, path := range []string{
		"/config/automation/dashboard",
		"/config/automation/edit/main_flow",
		"/config/automation/trace/main_flow",
		"/config/script/dashboard",
		"/config/script/edit/record_run",
		"/config/scene/dashboard",
		"/config/scene/edit/stage5_active",
		"/config/blueprint/dashboard",
	} {
		cdpCall("Page.navigate", map[string]any{"url": base + path})
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if ok, _ := eval(`Boolean(document.querySelector('home-assistant')?.hass?.states?.['automation.main_flow'])`).(bool); ok {
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		time.Sleep(500 * time.Millisecond)
		_ = eval("1")
	}
	if len(wsErrors) > 0 {
		t.Errorf("unexpected Chrome WS errors: %v", wsErrors)
	}
	if len(pageExceptions) > 0 {
		t.Fatalf("unexpected Chrome page exceptions: %v", pageExceptions)
	}
}

// isKnownRecorderInfoRejection matches the upstream HA frontend's
// preloadWindow.recorderInfoProm unhandled rejection race (core.ts fires
// recorder/info before home-assistant.ts attaches .catch() for unknown_command)
// in browser tests where Recorder is not enabled.
func isKnownRecorderInfoRejection(msg map[string]any) bool {
	p, _ := msg["params"].(map[string]any)
	ed, _ := p["exceptionDetails"].(map[string]any)
	if ed["text"] != "Uncaught (in promise)" {
		return false
	}
	u, _ := ed["url"].(string)
	if !strings.Contains(u, "/frontend_latest/core.") {
		return false
	}
	ex, _ := ed["exception"].(map[string]any)
	prev, _ := ex["preview"].(map[string]any)
	props, _ := prev["properties"].([]any)
	for _, raw := range props {
		prop, _ := raw.(map[string]any)
		if prop["name"] == "code" && prop["value"] == "unknown_command" {
			return true
		}
	}
	return false
}

func waitStage5ChromeCDP(t *testing.T, port int) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json", port))
		if err == nil {
			var targets []struct {
				Type                 string `json:"type"`
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&targets)
			_ = resp.Body.Close()
			for _, tgt := range targets {
				if tgt.Type == "page" && tgt.WebSocketDebuggerURL != "" {
					return tgt.WebSocketDebuggerURL
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("Chrome CDP did not become ready")
	return ""
}
