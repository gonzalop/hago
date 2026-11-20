package bootstrap

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// mqttEntry writes core.config_entries with one mqtt entry.
func mqttEntry(version, minor int, data, options map[string]any) func(dir string) {
	return func(dir string) {
		e := map[string]any{"created_at": "2026-11-17T01:29:27.074478+00:00", "data": data, "disabled_by": nil,
			"discovery_keys": map[string]any{}, "domain": "mqtt", "entry_id": "01MQTTENTRY0000000000000000",
			"minor_version": minor, "modified_at": "2026-11-17T01:29:27.074479+00:00", "options": options,
			"pref_disable_new_entities": false, "pref_disable_polling": false, "source": "user", "subentries": []any{},
			"title": "broker", "unique_id": nil, "version": version}
		b, _ := json.Marshal(map[string]any{"version": 1, "minor_version": 5, "key": "core.config_entries",
			"data": map[string]any{"entries": []any{e}}})
		if err := os.WriteFile(filepath.Join(dir, ".storage", "core.config_entries"), b, 0o600); err != nil {
			panic(err)
		}
	}
}

// closedPort is a localhost port nothing listens on.
func closedPort(t *testing.T) int {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return p
}

func mqttCall(in *Instance, service string, data *pyval.Dict) error {
	_, err := in.Hass.Services.Call(context.Background(), "mqtt", service, data, core.CallOptions{Blocking: true})
	return err
}

// TestMQTTEntryOffline sets up a 1.1 entry whose broker is down: the entry
// migrates to 2.1, the protocol 5 migration issue is raised, the services
// are there and publish reports the missing connection.
func TestMQTTEntryOffline(t *testing.T) {
	port := closedPort(t)
	d, _ := httpInstance(t, wsStorageKeys, "mqtt:\n  - sensor:\n      - name: x\n        state_topic: a\n",
		mqttEntry(1, 1, map[string]any{"broker": "127.0.0.1", "port": port, "discovery": true,
			"birth_message": map[string]any{}, "will_message": map[string]any{}}, map[string]any{}))
	in := d.in
	e := in.ConfigEntries.Entry("01MQTTENTRY0000000000000000")
	if st, _ := e.State(); st != configentries.Loaded {
		t.Fatalf("state %v", st)
	}
	if v, minor := e.Version(); v != 2 || minor != 1 {
		t.Errorf("version %d.%d", v, minor)
	}
	if got := pyval.Repr(e.Data()); got != "{'broker': '127.0.0.1', 'port': "+strconv.Itoa(port)+"}" {
		t.Errorf("data %s", got)
	}
	if got := pyval.Repr(e.Options()); got != "{'discovery': True, 'birth_message': {}, 'will_message': {}}" {
		t.Errorf("options %s", got)
	}
	if in.Registries.Issues.Get("mqtt", "protocol_5_migration") == nil {
		t.Error("no protocol_5_migration issue")
	}
	if in.Registries.Issues.Get("mqtt", "yaml_setup_without_active_setup") != nil {
		t.Error("yaml issue with an entry")
	}
	err := mqttCall(in, "publish", pyval.DictOf("topic", "hago/test", "payload", "x"))
	if err == nil || err.Error() != "Error talking to MQTT: The client is not currently connected." {
		t.Errorf("publish: %v", err)
	}
	if err := mqttCall(in, "publish", pyval.DictOf("topic", "hago/#")); err == nil ||
		!strings.Contains(err.Error(), "Wildcards cannot be used in topic names") {
		t.Errorf("publish wildcard: %v", err)
	}
	if err := mqttCall(in, "reload", nil); err != nil {
		t.Errorf("reload: %v", err)
	}
	if ok, err := in.ConfigEntries.Unload(context.Background(), e.EntryID); !ok || err != nil {
		t.Errorf("unload: %v %v", ok, err)
	}
}

// TestMQTTYAMLWithoutEntry raises yaml_setup_without_active_setup.
func TestMQTTYAMLWithoutEntry(t *testing.T) {
	d, _ := httpInstance(t, wsStorageKeys, "mqtt:\n  sensor:\n    - name: x\n      state_topic: a\n")
	if d.in.Registries.Issues.Get("mqtt", "yaml_setup_without_active_setup") == nil {
		t.Error("no yaml_setup_without_active_setup issue")
	}
	err := mqttCall(d.in, "publish", pyval.DictOf("topic", "hago/test"))
	if err == nil || err.Error() != `Cannot publish to topic "hago/test", make sure MQTT is set up correctly` {
		t.Errorf("publish: %v", err)
	}
}

// TestMQTTBroker runs against the local broker (HAGO_MQTT_BROKER, default
// 127.0.0.1:1883, skipped when unreachable): the 3.1.1 entry moves to MQTT
// 5, and mqtt/subscribe, publish, dump and reload work end to end. Birth,
// will and discovery are off and the topics are under a random prefix.
func TestMQTTBroker(t *testing.T) {
	addr := os.Getenv("HAGO_MQTT_BROKER")
	if addr == "" {
		addr = "127.0.0.1:1883"
	}
	if c, err := net.DialTimeout("tcp", addr, time.Second); err != nil {
		t.Skipf("no MQTT broker at %s: %v", addr, err)
	} else {
		_ = c.Close()
	}
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	prefix := "hagotest/" + hex.EncodeToString(b) + "/"

	d, base := httpInstance(t, wsStorageKeys, "", mqttEntry(2, 1,
		map[string]any{"broker": host, "port": port, "protocol": "3.1.1"},
		// Discovery off: the broker may hold a real house's discovery
		// topics.
		map[string]any{"birth_message": map[string]any{}, "will_message": map[string]any{}, "discovery": false}))
	in := d.in
	e := in.ConfigEntries.Entry("01MQTTENTRY0000000000000000")
	if p, _ := e.Data().GetStr("protocol"); p != "5" {
		t.Errorf("protocol %v", p)
	}
	if in.Registries.Issues.Get("mqtt", "protocol_5_migration") != nil {
		t.Error("protocol_5_migration issue")
	}

	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	// One reader: a Read whose context expires closes the connection, so
	// the waits below time out on the channel instead.
	frames := make(chan string, 64)
	go func() {
		defer close(frames)
		for {
			typ, b, err := ws.Read(context.Background())
			if err != nil || typ != websocket.MessageText {
				return
			}
			frames <- string(b)
		}
	}()
	read := func(timeout time.Duration) map[string]any {
		t.Helper()
		var frame string
		select {
		case f, ok := <-frames:
			if !ok {
				t.Fatal("websocket closed")
			}
			frame = f
		case <-time.After(timeout):
			return nil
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
	read(5 * time.Second)
	send(map[string]any{"type": "auth", "access_token": token})
	if m := read(5 * time.Second); m["type"] != "auth_ok" {
		t.Fatalf("auth: %v", m)
	}
	send(map[string]any{"id": 1, "type": "mqtt/subscribe", "topic": prefix + "#", "qos": 1})
	if m := read(5 * time.Second); m["success"] != true {
		t.Fatalf("subscribe: %v", m)
	}
	send(map[string]any{"id": 2, "type": "mqtt/subscribe", "topic": prefix + "a/+/b+"})
	if m := read(5 * time.Second); m["success"] != false || !strings.Contains(m["error"].(map[string]any)["message"].(string),
		"Single-level wildcard must occupy an entire level of the filter") {
		t.Errorf("bad filter: %v", m)
	}

	if err := mqttCall(in, "dump", pyval.DictOf("topic", prefix+"#", "duration", int64(2))); err != nil {
		t.Fatal(err)
	}
	// The broker gets the SUBSCRIBE after the debounce: publish until the
	// event arrives.
	var ev map[string]any
	deadline := time.Now().Add(10 * time.Second)
	for ev == nil && time.Now().Before(deadline) {
		_ = mqttCall(in, "publish", pyval.DictOf("topic", prefix+"x", "payload", "b'\\xff'", "evaluate_payload", true))
		_ = mqttCall(in, "publish", pyval.DictOf("topic", prefix+"y", "payload", "line1\nline2", "qos", "1"))
		for m := read(300 * time.Millisecond); m != nil; m = read(300 * time.Millisecond) {
			if m["type"] == "event" && m["event"].(map[string]any)["topic"] == prefix+"y" {
				ev = m["event"].(map[string]any)
			}
		}
	}
	if ev == nil {
		t.Fatal("no mqtt/subscribe event")
	}
	if ev["payload"] != "line1\nline2" || ev["qos"] != 1.0 || ev["retain"] != false {
		t.Errorf("event %v", ev)
	}
	// A payload that is not UTF-8 arrives as its repr.
	_ = mqttCall(in, "publish", pyval.DictOf("topic", prefix+"x", "payload", "b'\\xff'", "evaluate_payload", true))
	var raw any
	for m := read(2 * time.Second); m != nil && raw == nil; m = read(2 * time.Second) {
		if m["type"] == "event" && m["event"].(map[string]any)["topic"] == prefix+"x" {
			raw = m["event"].(map[string]any)["payload"]
		}
	}
	if raw != `b'\xff'` {
		t.Errorf("raw payload %v", raw)
	}

	time.Sleep(2500 * time.Millisecond)
	dump, err := os.ReadFile(filepath.Join(d.dir, "mqtt_dump.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dump), prefix+"y,line1line2\n") || strings.Contains(string(dump), prefix+"x,") {
		t.Errorf("dump %q", dump)
	}

	reloaded := make(chan struct{}, 1)
	remove, _ := in.Hass.Bus.Listen("event_mqtt_reloaded", func(*core.Event) { reloaded <- struct{}{} }, nil)
	defer remove()
	if err := mqttCall(in, "reload", nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-reloaded:
	case <-time.After(5 * time.Second):
		t.Error("no event_mqtt_reloaded")
	}

	// The subscription moves to the new client when the entry reloads.
	if ok, err := in.ConfigEntries.Reload(ctx, e.EntryID); !ok || err != nil {
		t.Fatalf("reload entry: %v %v", ok, err)
	}
	ev = nil
	deadline = time.Now().Add(10 * time.Second)
	for ev == nil && time.Now().Before(deadline) {
		_ = mqttCall(in, "publish", pyval.DictOf("topic", prefix+"z", "payload", "again"))
		for m := read(300 * time.Millisecond); m != nil; m = read(300 * time.Millisecond) {
			if m["type"] == "event" && m["event"].(map[string]any)["topic"] == prefix+"z" {
				ev = m["event"].(map[string]any)
			}
		}
	}
	if ev == nil {
		t.Error("no event after the entry reload")
	}
}

// TestFileUpload posts, reads and deletes /api/file_upload files.
func TestFileUpload(t *testing.T) {
	_, base := httpInstance(t, wsStorageKeys, "")
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	do := func(method, ctype string, body io.Reader) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+"/api/file_upload", body)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", ctype)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	post := func(field, name string) (int, string) {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		fw, _ := mw.CreateFormFile(field, name)
		_, _ = fw.Write([]byte("data"))
		_ = mw.Close()
		return do("POST", mw.FormDataContentType(), &buf)
	}
	if code, body := post("other", "a.pem"); code != 400 || body != "400: Bad Request" {
		t.Errorf("wrong field: %d %s", code, body)
	}
	if code, _ := post("file", "../a.pem"); code != 400 {
		t.Errorf("unsafe name: %d", code)
	}
	code, body := post("file", "a.pem")
	var r struct {
		FileID string `json:"file_id"`
	}
	if err := json.Unmarshal([]byte(body), &r); code != 200 || err != nil || len(r.FileID) != 32 {
		t.Fatalf("upload: %d %s", code, body)
	}
	if code, body := do("DELETE", "application/json", strings.NewReader(`{"file_id": "nope"}`)); code != 404 {
		t.Errorf("delete unknown: %d %s", code, body)
	}
	if code, body := do("DELETE", "application/json", strings.NewReader(`{"file_id": "`+r.FileID+`"}`)); code != 200 ||
		body != `{"message":"File deleted"}` {
		t.Errorf("delete: %d %s", code, body)
	}
}
