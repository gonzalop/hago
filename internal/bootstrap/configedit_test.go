package bootstrap

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestConfigEditorAPI drives the automation and script editor views over
// HTTP: an admin token is needed, saves land in automations.yaml and
// scripts.yaml, and the reload (or the registry removal) that follows
// makes the entities appear and go.
//
// The views' replies and files are compared with HA in
// internal/components/automation's golden (editor case).
func TestConfigEditorAPI(t *testing.T) {
	t.Parallel()
	d, base := httpInstance(t, wsStorageKeys, "automation: !include automations.yaml\nscript: !include scripts.yaml\n",
		func(dir string) {
			for name, content := range map[string]string{"automations.yaml": "[]\n", "scripts.yaml": "{}\n"} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		})
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	do := func(method, path, body, auth string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		if auth != "" {
			req.Header.Set("Authorization", "Bearer "+auth)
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
	waitState := func(entityID string, present bool) {
		t.Helper()
		for range 200 {
			if (d.in.Hass.States.Get(entityID) != nil) == present {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("%s present=%v never", entityID, !present)
	}
	if code, _ := do("GET", "/api/config/automation/config/new", "", ""); code != http.StatusUnauthorized {
		t.Errorf("no token: %d", code)
	}
	if code, body := do("GET", "/api/config/automation/config/new", "", token); code != http.StatusNotFound || body["message"] != "Resource not found" {
		t.Errorf("GET missing: %d %v", code, body)
	}
	if code, body := do("POST", "/api/config/automation/config/new", `{"alias": "New", "triggers": [], "actions": []}`, token); code != 200 || body["result"] != "ok" {
		t.Fatalf("POST: %d %v", code, body)
	}
	waitState("automation.new", true)
	if code, body := do("GET", "/api/config/automation/config/new", "", token); code != 200 || body["alias"] != "New" || body["id"] != "new" {
		t.Errorf("GET: %d %v", code, body)
	}
	if code, body := do("POST", "/api/config/automation/config/new", `{"alias": "Broken"}`, token); code != 400 ||
		body["message"] != "Message malformed: required key not provided at 'triggers'" {
		t.Errorf("POST invalid: %d %v", code, body)
	}
	if code, body := do("POST", "/api/config/script/config/greet", `{"sequence": []}`, token); code != 200 || body["result"] != "ok" {
		t.Fatalf("POST script: %d %v", code, body)
	}
	waitState("script.greet", true)
	b, err := os.ReadFile(filepath.Join(d.dir, "scripts.yaml"))
	if err != nil || string(b) != "greet:\n  sequence: []\n" {
		t.Errorf("scripts.yaml: %q %v", b, err)
	}
	if code, _ := do("DELETE", "/api/config/automation/config/new", "", token); code != 200 {
		t.Errorf("DELETE: %d", code)
	}
	waitState("automation.new", false)
	if code, _ := do("DELETE", "/api/config/script/config/greet", "", token); code != 200 {
		t.Errorf("DELETE script: %d", code)
	}
	waitState("script.greet", false)
}
