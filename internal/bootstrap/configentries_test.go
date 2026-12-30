package bootstrap

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestConfigEntriesAPI drives the config entry commands and views on the
// pinned entries (analytics, marketplace, backup and two template
// helpers); hago sets up the template ones, and the others' replies
// follow components/config/config_entries.py for entries of integrations
// that do not load.
//
// shortcut: compared with HA by hand; a transcript against HA needs
// entries both sides set up, which come with the flows (stage 4b).
func TestConfigEntriesAPI(t *testing.T) {
	t.Parallel()
	_, base := httpInstance(t, append(wsStorageKeys, "core.config_entries"), "")
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	read := func() map[string]any {
		t.Helper()
		frame, _, ok := recvFrame(ws, 5*time.Second)
		if !ok {
			t.Fatal("no frame")
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(frame), &m); err != nil {
			t.Fatalf("%v: %s", err, frame)
		}
		return m
	}
	send := func(m map[string]any) {
		t.Helper()
		b, _ := json.Marshal(m)
		if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}
	read() // auth_required
	send(map[string]any{"type": "auth", "access_token": token})
	if m := read(); m["type"] != "auth_ok" {
		t.Fatalf("auth: %v", m)
	}
	id := 0
	call := func(typ string, kv ...any) map[string]any {
		t.Helper()
		id++
		m := map[string]any{"id": id, "type": typ}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		send(m)
		return read()
	}
	entryOf := func(r map[string]any) map[string]any {
		return r["result"].(map[string]any)["config_entry"].(map[string]any)
	}

	r := call("config_entries/get", "domain", "template")
	list := r["result"].([]any)
	if len(list) != 2 {
		t.Fatalf("template entries: %v", r)
	}
	first := list[0].(map[string]any)
	eid := first["entry_id"].(string)
	if first["state"] != "loaded" || first["supports_unload"] != true || first["num_subentries"] != 0.0 {
		t.Errorf("entry %v", first)
	}
	backup := call("config_entries/get", "domain", "backup")["result"].([]any)[0].(map[string]any)
	if backup["state"] != "loaded" || backup["supports_unload"] != true {
		t.Errorf("backup entry %v", backup)
	}
	marketplace := call("config_entries/get", "domain", "marketplace")["result"].([]any)[0].(map[string]any)
	if marketplace["state"] != "not_loaded" || marketplace["supports_unload"] != false {
		t.Errorf("marketplace entry %v", marketplace)
	}
	// The helper filter drops entries of integrations HA does not have;
	// others keep them.
	if r := call("config_entries/get", "type_filter", "helper"); len(r["result"].([]any)) != 2 {
		t.Errorf("helpers: %v", r)
	}
	if r := call("config_entries/get", "type_filter", []any{"service", "system"}); len(r["result"].([]any)) != 3 {
		t.Errorf("service/system: %v", r)
	}

	if r := call("config_entries/get_single", "entry_id", "nope"); r["success"] != false ||
		r["error"].(map[string]any)["code"] != "not_found" || r["error"].(map[string]any)["message"] != "Config entry not found" {
		t.Errorf("get_single unknown: %v", r)
	}
	if e := entryOf(call("config_entries/get_single", "entry_id", eid)); e["entry_id"] != eid {
		t.Errorf("get_single: %v", e)
	}

	subID := id + 1
	call("config_entries/subscribe", "type_filter", "helper") // the result
	if ev := read()["event"].([]any); len(ev) != 2 || ev[0].(map[string]any)["type"] != nil {
		t.Errorf("subscribe initial: %v", ev)
	}
	r = call("config_entries/update", "entry_id", eid, "title", "Renamed", "pref_disable_polling", true)
	// The change event comes first: it is sent while updating.
	if r["type"] != "event" || r["id"] != float64(subID) {
		t.Fatalf("update event: %v", r)
	}
	if ev := r["event"].([]any)[0].(map[string]any); ev["type"] != "updated" || ev["entry"].(map[string]any)["title"] != "Renamed" {
		t.Errorf("update event: %v", ev)
	}
	// A loaded entry reloads for the polling preference: its state
	// events come before the result.
	r = read()
	for r["type"] == "event" {
		r = read()
	}
	res := r["result"].(map[string]any)
	if res["require_restart"] != false || res["config_entry"].(map[string]any)["pref_disable_polling"] != true {
		t.Errorf("update: %v", r)
	}

	// Disabling an entry that does not load: the reload fails, so a
	// restart is required.
	r = call("config_entries/disable", "entry_id", marketplace["entry_id"], "disabled_by", "user")
	for r["type"] == "event" {
		r = read()
	}
	if r["result"].(map[string]any)["require_restart"] != true {
		t.Errorf("disable: %v", r)
	}
	// Disabling backup unloads cleanly without restart.
	r = call("config_entries/disable", "entry_id", backup["entry_id"], "disabled_by", "user")
	for r["type"] == "event" {
		r = read()
	}
	if r["result"].(map[string]any)["require_restart"] != false {
		t.Errorf("disable backup: %v", r)
	}
	if r := call("config_entries/disable", "entry_id", eid, "disabled_by", "integration"); r["success"] != false {
		t.Errorf("disable by integration: %v", r)
	}
	if r := call("config_entries/subentries/list", "entry_id", eid); len(r["result"].([]any)) != 0 {
		t.Errorf("subentries: %v", r)
	}
	if r := call("config_entries/subentries/delete", "entry_id", eid, "subentry_id", "nope"); r["error"].(map[string]any)["message"] != "Config subentry not found" {
		t.Errorf("subentry delete: %v", r)
	}
	call("unsubscribe_events", "subscription", subID)

	do := func(method, path string) (int, map[string]any) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out any
		_ = json.NewDecoder(resp.Body).Decode(&out)
		if m, ok := out.(map[string]any); ok {
			return resp.StatusCode, m
		}
		return resp.StatusCode, map[string]any{"list": out}
	}
	if code, body := do("GET", "/api/config/config_entries/entry?domain=backup"); code != 200 || len(body["list"].([]any)) != 1 {
		t.Errorf("GET entries: %d %v", code, body)
	}
	if code, body := do("POST", "/api/config/config_entries/entry/nope/reload"); code != 404 || body["message"] != "Invalid entry specified" {
		t.Errorf("reload unknown: %d %v", code, body)
	}
	if code, body := do("POST", "/api/config/config_entries/entry/"+eid+"/reload"); code != 200 || body["require_restart"] != false {
		t.Errorf("reload: %d %v", code, body)
	}
	if code, body := do("DELETE", "/api/config/config_entries/entry/"+eid); code != 200 || body["require_restart"] != false {
		t.Errorf("delete: %d %v", code, body)
	}
	if code, _ := do("DELETE", "/api/config/config_entries/entry/"+eid); code != 404 {
		t.Errorf("delete again: %d", code)
	}
	if r := call("config_entries/get", "domain", "template"); len(r["result"].([]any)) != 1 {
		t.Errorf("after delete: %v", r)
	}
}
