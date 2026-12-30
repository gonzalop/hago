package bootstrap

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"
)

// TestTemplateHelperSetsUpTemplate: without template YAML or entries the
// template integration is not set up; the first template helper a flow
// creates sets it up (its component and template.reload), as HA's flow
// start does.
func TestTemplateHelperSetsUpTemplate(t *testing.T) {
	t.Parallel()
	d, base := httpInstance(t, wsStorageKeys, "")
	in := d.in
	if in.Config.Components().Has("template") || in.Hass.Services.Has("template", "reload") {
		t.Fatal("template set up at start")
	}
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	post := func(path string, body map[string]any) map[string]any {
		t.Helper()
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("POST", base+"/api/config/config_entries/"+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return out
	}
	id := post("flow", map[string]any{"handler": "template"})["flow_id"].(string)
	post("flow/"+id, map[string]any{"next_step_id": "sensor"})
	if r := post("flow/"+id, map[string]any{"name": "Two", "state": "{{ 1 + 1 }}"}); r["type"] != "create_entry" {
		t.Fatalf("create: %v", r)
	}
	in.ConfigEntries.Wait()
	for _, c := range []string{"template", "template.sensor", "sensor"} {
		if !in.Config.Components().Has(c) {
			t.Errorf("component %s missing", c)
		}
	}
	if !in.Hass.Services.Has("template", "reload") {
		t.Error("no template.reload")
	}
	if st := in.Hass.States.Get("sensor.two"); st == nil || st.State != "2" {
		t.Errorf("sensor.two: %v", st)
	}
}
