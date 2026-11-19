package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCheckConfig checks the script's output layout (dump_dict) and exit
// codes; internal/checkconfig has the HA goldens for the messages.
func TestCheckConfig(t *testing.T) {
	dir := t.TempDir()
	yaml := "group:\n  g:\n    entities: 5\n    platform: x\n  h:\n    entities: [a.b]\n"
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "configuration.yaml")
	src := func(line string) string { return "[source " + path + ":" + line + "]" }
	var out bytes.Buffer
	if code := runCheckConfig([]string{dir}, &out); code != 0 {
		t.Errorf("exit code %d, want 0 (component errors are warnings)", code)
	}
	want := strings.Join([]string{
		"Testing configuration at " + dir,
		"Incorrect config",
		"  group:",
		"    - Invalid config for 'group' at configuration.yaml, line 3: Entity IDs must be a string or a list " +
			"for dictionary value 'group->g->entities', got 5",
		"Invalid config for 'group' at configuration.yaml, line 4: 'platform' is an invalid option for 'group', check: group->g->platform",
		"    - g: " + src("3"),
		"        platform: x " + src("4"),
		"        entities: 5 " + src("3"),
		"      h: " + src("6"),
		"        entities: " + src("6"),
		"          - a.b",
		"",
		"Successful config (partial)",
		"  group:",
		"",
	}, "\n")
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}

	out.Reset()
	if code := runCheckConfig([]string{"-json", "-fail-on-warnings", dir}, &out); code != 1 {
		t.Errorf("-fail-on-warnings exit code %d, want 1", code)
	}
	var res struct {
		TotalWarnings int      `json:"total_warnings"`
		Components    []string `json:"components"`
	}
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if res.TotalWarnings != 2 || len(res.Components) != 1 || res.Components[0] != "homeassistant" {
		t.Errorf("json = %+v, want 2 warnings (message and config) and only homeassistant", res)
	}

	out.Reset()
	if code := runCheckConfig([]string{t.TempDir()}, &out); code != 1 {
		t.Errorf("missing configuration.yaml: exit code %d, want 1", code)
	}
	if !strings.Contains(out.String(), "    - File configuration.yaml not found.") {
		t.Errorf("missing configuration.yaml output:\n%s", out.String())
	}
}
