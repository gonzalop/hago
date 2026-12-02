package migratecheck

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExitCheckFixture(t *testing.T) {
	rep, err := Run(context.Background(), Options{
		Dir: "../../testdata/exitcheck/config",
	})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Storage.Counts.Error != 0 || rep.Storage.Counts.Diff != 0 {
		t.Fatalf("unexpected storage issues: %+v", rep.Storage)
	}
	if rep.Templates.CompileErrors != 0 {
		t.Fatalf("unexpected compile errors: %+v", rep.Templates)
	}
	if rep.Validation.BlueprintsChecked != 3 || len(rep.Validation.BlueprintErrors) != 0 {
		t.Fatalf("unexpected blueprint results: %+v", rep.Validation)
	}
	if rep.Templates.Total < 30 {
		t.Fatalf("expected >=30 extracted templates, got %d", rep.Templates.Total)
	}
}

func TestClassifyAndUnsupportedItems(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, ".HA_VERSION"), "2026.12.0")

	// custom_components/my_custom
	mustWrite(t, filepath.Join(dir, "custom_components", "my_custom", "manifest.json"),
		`{"domain":"my_custom","name":"My Custom","version":"1.2.3"}`)
	// a custom component hago ports natively
	mustWrite(t, filepath.Join(dir, "custom_components", "wyzeapi", "manifest.json"),
		`{"domain":"wyzeapi","name":"Wyze","version":"0.1.41"}`)

	// .storage/core.config_entries
	mustWrite(t, filepath.Join(dir, ".storage", "core.config_entries"), `{
  "version": 1,
  "minor_version": 5,
  "key": "core.config_entries",
  "data": {
    "entries": [
      {"created_at":"2026-01-01T00:00:00+00:00","data":{},"discovery_keys":{},"domain":"mqtt","entry_id":"e1","minor_version":1,"modified_at":"2026-01-01T00:00:00+00:00","options":{},"pref_disable_new_entities":false,"pref_disable_polling":false,"source":"user","subentries":[],"title":"MQTT","unique_id":null,"version":1},
      {"created_at":"2026-01-01T00:00:00+00:00","data":{},"discovery_keys":{},"domain":"sonos","entry_id":"e2","minor_version":1,"modified_at":"2026-01-01T00:00:00+00:00","options":{},"pref_disable_new_entities":false,"pref_disable_polling":false,"source":"user","subentries":[],"title":"Sonos","unique_id":null,"version":1},
      {"created_at":"2026-01-01T00:00:00+00:00","data":{},"discovery_keys":{},"domain":"group","entry_id":"e3","minor_version":1,"modified_at":"2026-01-01T00:00:00+00:00","options":{"group_type":"lock","name":"All locks"},"pref_disable_new_entities":false,"pref_disable_polling":false,"source":"user","subentries":[],"title":"All locks","unique_id":null,"version":1}
    ]
  }
}`)

	// .storage/backup with third-party agent
	mustWrite(t, filepath.Join(dir, ".storage", "backup"), `{
  "version": 1,
  "minor_version": 9,
  "key": "backup",
  "data": {
    "backups": [],
    "config": {
      "create_backup": {"agent_ids": ["backup.local", "cloud.cloud"]}
    }
  }
}`)

	// blueprint error
	mustWrite(t, filepath.Join(dir, "blueprints", "automation", "bad.yaml"), "invalid: true\n")

	// custom_templates compile error
	mustWrite(t, filepath.Join(dir, "custom_templates", "broken.jinja"), "{% if %}")

	// configuration.yaml
	yamlCfg := `
default_config:
recorder:
  db_url: postgresql://user:pass@localhost/ha
mqtt:
  infrared:
    - name: IR Blaster
      command_topic: ir/cmd
rest:
  - resource: http://example.com
sensor:
  - platform: statistics
    name: Flow Stats
    entity_id: sensor.flow
    state_characteristic: mean
    sampling_size: 20
  - platform: scrape
    name: Uptime
    resource: http://example.com
    select: ".uptime"
input_boolean:
  flag:
    name: Flag
    initial: true
automation:
  - alias: Unsupported Mix
    triggers:
      - trigger: calendar
        event: start
        entity_id: calendar.home
    conditions:
      - condition: state
        entity_id: input_boolean.flag
        state: "on"
      - condition: media_player.is_playing
        target:
          entity_id: media_player.tv
    actions:
      - choose:
          - conditions:
              - condition: template
                value_template: "{{ trigger.entity_id == 'calendar.home' }}"
            sequence:
              - action: wake_on_lan.send_magic_packet
              - device_id: dev1
                domain: media_player
                type: turn_on
script:
  bad_notify:
    sequence:
      - action: notify.smtp_alerts
        data:
          message: "{{ 1 + }}"
      - action: notify.persistent_notification
        data:
          message: "{{ 'ok' if is_state('input_boolean.flag', 'on') else 'no' }}"
`
	mustWrite(t, filepath.Join(dir, "configuration.yaml"), yamlCfg)

	rep, err := Run(context.Background(), Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}

	byDom := map[string]IntegrationStatus{}
	for _, it := range rep.Integrations.Items {
		byDom[it.Domain] = it
	}
	wantStatus := map[string]string{
		"my_custom":      StatusCustomComponent,
		"sonos":          StatusUnsupported,
		"wyzeapi":        StatusSupported,
		"rest":           StatusSupported,
		"statistics":     StatusSupported,
		"scrape":         StatusUnsupported,
		"sensor":         StatusPartial,
		"default_config": StatusPartial,
		"recorder":       StatusPartial,
		"mqtt":           StatusPartial,
		"group":          StatusPartial,
		"backup":         StatusPartial,
		"automation":     StatusPartial,
		"script":         StatusPartial,
		"input_boolean":  StatusSupported,
	}
	for dom, want := range wantStatus {
		got, ok := byDom[dom]
		if !ok {
			t.Errorf("missing domain %s", dom)
			continue
		}
		if got.Status != want {
			t.Errorf("%s status = %q, want %q (details=%v)", dom, got.Status, want, got.Details)
		}
	}

	if len(rep.Validation.BlueprintErrors) != 1 {
		t.Fatalf("expected 1 blueprint error, got %+v", rep.Validation.BlueprintErrors)
	}
	if len(rep.Validation.UnsupportedTriggers) != 1 || rep.Validation.UnsupportedTriggers[0].Specifier != "calendar" {
		t.Fatalf("unexpected unsupported triggers: %+v", rep.Validation.UnsupportedTriggers)
	}
	if len(rep.Validation.UnsupportedConditions) != 1 || rep.Validation.UnsupportedConditions[0].Specifier != "media_player.is_playing" {
		t.Fatalf("unexpected unsupported conditions: %+v", rep.Validation.UnsupportedConditions)
	}
	if len(rep.Validation.UnsupportedActions) != 3 {
		t.Fatalf("expected 3 unsupported actions (wake_on_lan, device:media_player, notify.smtp_alerts), got %+v", rep.Validation.UnsupportedActions)
	}
	if rep.Templates.CompileErrors != 1 {
		t.Fatalf("expected 1 template compile error, got %+v", rep.Templates)
	}
	if rep.Templates.NeedsContext != 1 {
		t.Fatalf("expected 1 needs_context template, got %+v", rep.Templates)
	}
	if rep.Templates.OK != 1 {
		t.Fatalf("expected 1 ok template, got %+v", rep.Templates)
	}
	if len(rep.Templates.CustomTemplateErrors) != 1 {
		t.Fatalf("expected 1 custom_templates error, got %+v", rep.Templates.CustomTemplateErrors)
	}
	if rep.Summary.Status != "blocked" {
		t.Fatalf("summary status = %q, want blocked", rep.Summary.Status)
	}
}

func TestStorageRoundTrip(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, ".HA_VERSION"), "2026.12.0")
	mustWrite(t, filepath.Join(dir, "configuration.yaml"), "homeassistant:\n")

	// Valid core.uuid store
	mustWrite(t, filepath.Join(dir, ".storage", "core.uuid"),
		"{\n  \"version\": 1,\n  \"minor_version\": 1,\n  \"key\": \"core.uuid\",\n  \"data\": {\n    \"uuid\": \"1234567890abcdef1234567890abcdef\"\n  }\n}")
	// Differing core.area_registry (extra whitespace triggers diff)
	mustWrite(t, filepath.Join(dir, ".storage", "core.area_registry"),
		`{"version":1,"minor_version":9,"key":"core.area_registry","data":{"areas":[],"deleted_areas":[]}}`)
	// Older minor in repairs.issue_registry (1.3 -> 1.4) migrates cleanly
	mustWrite(t, filepath.Join(dir, ".storage", "repairs.issue_registry"),
		`{"version":1,"minor_version":3,"key":"repairs.issue_registry","data":{"issues":[]}}`)
	// Newer unsupported major version in core.label_registry (2.1 > 1.2) errors
	mustWrite(t, filepath.Join(dir, ".storage", "core.label_registry"),
		`{"version":2,"minor_version":1,"key":"core.label_registry","data":{"labels":[]}}`)
	// Unowned integration storage
	mustWrite(t, filepath.Join(dir, ".storage", "sonos.favorites"), `{"data":{}}`)

	rep, err := Run(context.Background(), Options{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Storage.Counts.OK != 2 || rep.Storage.Counts.Diff != 1 || rep.Storage.Counts.Error != 1 || rep.Storage.Counts.Ignored != 1 {
		t.Fatalf("unexpected storage counts: %+v (files=%+v)", rep.Storage.Counts, rep.Storage.Files)
	}
	if rep.Summary.Status != "blocked" {
		t.Fatalf("summary = %q, want blocked", rep.Summary.Status)
	}
}

func TestTemplateComparisonWithMockHAPython(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "configuration.yaml"), `
input_boolean:
  lamp:
    initial: true
template:
  - sensor:
      - name: Match
        state: "{{ is_state('input_boolean.lamp', 'on') }}"
      - name: Diff
        state: "{{ 2 + 2 }}"
`)
	// Mock python interpreter that receives [scriptPath, config_dir, out_path, at_iso, ...] and stdin templates.
	mockPy := filepath.Join(t.TempDir(), "mock-ha-python")
	mustWriteExec(t, mockPy, `#!/usr/bin/env python3
import json, sys
out_path = sys.argv[3]
tpls = json.loads(sys.stdin.read())
out = []
for s in tpls:
    if "2 + 2" in s:
        out.append({"template": s, "result": 99})
    else:
        out.append({"template": s, "result": True})
with open(out_path, "w") as f:
    json.dump({"templates": out}, f)
`)

	rep, err := Run(context.Background(), Options{
		Dir:      dir,
		HAPython: mockPy,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Templates.HAChecked {
		t.Fatal("expected HAChecked=true")
	}
	if rep.Templates.OK != 1 || rep.Templates.HADiffs != 1 {
		t.Fatalf("unexpected template results: %+v", rep.Templates)
	}
	if rep.Summary.Status != "blocked" {
		t.Fatalf("summary status = %q, want blocked", rep.Summary.Status)
	}

	var buf bytes.Buffer
	if err := rep.WriteJSON(&buf); err != nil {
		t.Fatal(err)
	}
	var decoded Report
	if err := json.Unmarshal(buf.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Templates.HADiffs != 1 {
		t.Fatalf("JSON round-trip HADiffs = %d, want 1", decoded.Templates.HADiffs)
	}

	var textBuf bytes.Buffer
	rep.WriteText(&textBuf)
	if !strings.Contains(textBuf.String(), "HA_DIFF") || !strings.Contains(textBuf.String(), "BLOCKED") {
		t.Fatalf("unexpected text report:\n%s", textBuf.String())
	}
}

func TestMockHACompileErrorDiffNotDoubleCounted(t *testing.T) {
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "configuration.yaml"), `homeassistant:
template:
  - sensor:
      - name: BadCompile
        state: "{{ 1 + }}"
`)
	mockPy := filepath.Join(t.TempDir(), "mock-ha-python")
	mustWriteExec(t, mockPy, `#!/usr/bin/env python3
import json, sys
out_path = sys.argv[3]
tpls = json.loads(sys.stdin.read())
out = [{"template": s, "result": "ok"} for s in tpls]
with open(out_path, "w") as f:
    json.dump({"templates": out}, f)
`)
	rep, err := Run(context.Background(), Options{Dir: dir, HAPython: mockPy})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Templates.CompileErrors != 0 || rep.Templates.HADiffs != 1 {
		t.Fatalf("CompileErrors=%d HADiffs=%d, want 0 and 1", rep.Templates.CompileErrors, rep.Templates.HADiffs)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func mustWriteExec(t *testing.T, path, content string) {
	t.Helper()
	mustWrite(t, path, content)
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}
}
