package bootstrap

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/gonzalop/mq"

	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type mqttExitResult struct {
	Time     string                     `json:"time"`
	States   map[string]json.RawMessage `json:"states"`
	Entities []json.RawMessage          `json:"entities"`
	Devices  []json.RawMessage          `json:"devices"`
	Logs     [][3]string                `json:"logs"`
}

type mqttSnapMsg struct {
	Topic   string
	Payload []byte
	QoS     byte
	Retain  bool
}

const (
	mqttExitFixtureDir  = "../../testdata/mqtt_exitcheck/config"
	mqttExitFixtureSnap = "../../testdata/mqtt_exitcheck/snapshot.jsonl"
	mqttExitGoldenPath  = "../../testdata/golden/mqtt_exitcheck/result.json"
)

func loadMQTTSnapshot(t *testing.T, path, prefix string) []mqttSnapMsg {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []mqttSnapMsg
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(strings.TrimLeft(line, " \t"), "{") {
			var obj struct {
				Topic      string `json:"topic"`
				Payload    any    `json:"payload"`
				PayloadB64 string `json:"payload_b64"`
				QoS        *int   `json:"qos"`
				Retain     *bool  `json:"retain"`
			}
			if err := json.Unmarshal([]byte(line), &obj); err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			qos := byte(1)
			if obj.QoS != nil {
				qos = byte(*obj.QoS)
			}
			retain := true
			if obj.Retain != nil {
				retain = *obj.Retain
			}
			var payload []byte
			if obj.PayloadB64 != "" {
				payload, err = base64.StdEncoding.DecodeString(obj.PayloadB64)
				if err != nil {
					t.Fatalf("%s: %v", path, err)
				}
			} else if s, ok := obj.Payload.(string); ok {
				payload = []byte(strings.ReplaceAll(s, "{prefix}", prefix))
			} else if obj.Payload != nil {
				b, _ := json.Marshal(obj.Payload)
				payload = []byte(strings.ReplaceAll(string(b), "{prefix}", prefix))
			}
			out = append(out, mqttSnapMsg{
				Topic:   strings.ReplaceAll(obj.Topic, "{prefix}", prefix),
				Payload: payload,
				QoS:     qos,
				Retain:  retain,
			})
			continue
		}
		parts := strings.SplitN(line, "\t", 4)
		if len(parts) != 4 {
			t.Fatalf("%s: expected 4 tab fields in %q", path, line)
		}
		q, err := strconv.Atoi(parts[1])
		if err != nil {
			t.Fatalf("%s: bad qos %q: %v", path, parts[1], err)
		}
		payload, err := hex.DecodeString(parts[2])
		if err != nil {
			t.Fatalf("%s: bad hex %q: %v", path, parts[2], err)
		}
		out = append(out, mqttSnapMsg{
			Topic:   strings.ReplaceAll(parts[3], "{prefix}", prefix),
			Payload: payload,
			QoS:     byte(q),
			Retain:  parts[0] == "1",
		})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// prepareMQTTExitConfig copies src to dst and configures HTTP on a free local
// port and (when brokerAddr != "") points the mqtt config entry at brokerAddr.
func prepareMQTTExitConfig(t *testing.T, src, dst, brokerAddr, prefix string, stripBirthWill bool) int {
	t.Helper()
	copyConfig(t, src, dst)
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	sd := filepath.Join(dst, ".storage")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	httpConf := fmt.Sprintf(`{"version":3,"minor_version":1,"key":"http","data":{"stable":{"server_port":%d,`+
		`"server_host":["127.0.0.1"],"cors_allowed_origins":["https://cast.home-assistant.io"],`+
		`"login_attempts_threshold":-1,"ip_ban_enabled":true,"ssl_profile":"intermediate_v6",`+
		`"use_x_frame_options":true,"created_at":null,"error":null,"error_message":null},`+
		`"pending":null,"yaml_migration_done":true}}`, port)
	if err := os.WriteFile(filepath.Join(sd, "http"), []byte(httpConf), 0o600); err != nil {
		t.Fatal(err)
	}
	// Substitute {prefix} in YAML files.
	_ = filepath.WalkDir(dst, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || (!strings.HasSuffix(p, ".yaml") && !strings.HasSuffix(p, ".yml")) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte("{prefix}")) {
			return os.WriteFile(p, bytes.ReplaceAll(b, []byte("{prefix}"), []byte(prefix)), 0o600)
		}
		return nil
	})
	cePath := filepath.Join(sd, "core.config_entries")
	if b, err := os.ReadFile(cePath); err == nil {
		text := strings.ReplaceAll(string(b), "{prefix}", prefix)
		var ce map[string]any
		if err := json.Unmarshal([]byte(text), &ce); err != nil {
			t.Fatal(err)
		}
		data, _ := ce["data"].(map[string]any)
		entries, _ := data["entries"].([]any)
		for _, item := range entries {
			entry, _ := item.(map[string]any)
			if entry["domain"] != "mqtt" {
				continue
			}
			ed, _ := entry["data"].(map[string]any)
			if ed == nil {
				ed = map[string]any{}
				entry["data"] = ed
			}
			if brokerAddr != "" {
				host, portStr, _ := net.SplitHostPort(brokerAddr)
				bp, _ := strconv.Atoi(portStr)
				ed["broker"] = host
				ed["port"] = bp
				for _, k := range []string{"username", "password", "certificate", "client_key", "client_cert", "tls_insecure"} {
					delete(ed, k)
				}
			}
			opts, _ := entry["options"].(map[string]any)
			if opts == nil {
				opts = map[string]any{}
				entry["options"] = opts
			}
			if prefix != "" {
				dp, _ := opts["discovery_prefix"].(string)
				if dp == "" {
					dp = "homeassistant"
				}
				if !strings.HasPrefix(dp, prefix) {
					opts["discovery_prefix"] = prefix + dp
				}
			}
			if stripBirthWill {
				opts["birth_message"] = map[string]any{}
				opts["will_message"] = map[string]any{}
			}
		}
		out, _ := json.MarshalIndent(ce, "", "  ")
		if err := os.WriteFile(cePath, out, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return port
}

func waitMQTTReconnect(t *testing.T, in *Instance) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if in.MQTT.Connected() && in.MQTT.PendingSubscribes() == 0 {
			settleMQTT(in)
			if in.MQTT.PendingSubscribes() == 0 {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("MQTT did not reconnect and resubscribe (connected=%v pending=%d)", in.MQTT.Connected(), in.MQTT.PendingSubscribes())
}

func exitStateDigest(in *Instance) string {
	all := in.Hass.States.All()
	lines := make([]string, len(all))
	for i, s := range all {
		lines[i] = s.EntityID + "=" + s.State
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func waitMQTTExitSettled(t *testing.T, in *Instance, live bool) {
	t.Helper()
	if live && in.MQTT != nil {
		deadline := time.Now().Add(10 * time.Second)
		for !in.MQTT.Connected() && time.Now().Before(deadline) {
			time.Sleep(25 * time.Millisecond)
		}
		if !in.MQTT.Connected() {
			t.Fatal("MQTT client did not connect")
		}
	}
	settleMQTT(in)
	if !live {
		return
	}
	// Retained discovery messages trigger debounced subscriptions whose
	// retained state/availability payloads arrive asynchronously. Wait until
	// pending subscriptions drain and entities, devices and states stay
	// unchanged for 700ms.
	lastKey := ""
	stableSince := time.Now()
	deadline := stableSince.Add(30 * time.Second)
	for time.Now().Before(deadline) {
		settleMQTT(in)
		if in.MQTT != nil && in.MQTT.PendingSubscribes() > 0 {
			stableSince = time.Now()
			time.Sleep(50 * time.Millisecond)
			continue
		}
		key := fmt.Sprintf("%d:%d:%s", len(in.Registries.Entities.List()), len(in.Registries.Devices.List()), exitStateDigest(in))
		if key != lastKey {
			lastKey = key
			stableSince = time.Now()
		} else if time.Since(stableSince) >= 1200*time.Millisecond {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func exitDeviceKey(d *registry.DeviceEntry) string {
	if len(d.Identifiers) > 0 {
		ids := pairsToLists(d.Identifiers)
		b, _ := pyval.JSONDumps(ids, pyval.JSONOptions{Indent: -1, Orjson: true})
		return "id:" + b
	}
	if len(d.Connections) > 0 {
		conns := pairsToLists(d.Connections)
		b, _ := pyval.JSONDumps(conns, pyval.JSONOptions{Indent: -1, Orjson: true})
		return "conn:" + b
	}
	return d.ID
}

func pairsToLists(ps [][2]string) *pyval.List {
	s := slices.Clone(ps)
	slices.SortFunc(s, func(a, b [2]string) int {
		if c := strings.Compare(a[0], b[0]); c != 0 {
			return c
		}
		return strings.Compare(a[1], b[1])
	})
	out := pyval.NewList()
	for _, p := range s {
		out.Items = append(out.Items, pyval.NewList(p[0], p[1]))
	}
	return out
}

func stripExitPrefix(v any, prefix string) any {
	if prefix == "" {
		return v
	}
	switch x := v.(type) {
	case string:
		return strings.ReplaceAll(x, prefix, "")
	case *pyval.List:
		out := pyval.NewList()
		for _, it := range x.Items {
			out.Items = append(out.Items, stripExitPrefix(it, prefix))
		}
		return out
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(k, stripExitPrefix(val, prefix))
		}
		return out
	}
	return v
}

func normalizeExitState(s *core.State, prefix string) *pyval.Dict {
	st := s.State
	domain, _, _ := strings.Cut(s.EntityID, ".")
	if st != "unknown" && st != "unavailable" {
		switch domain {
		case "button":
			st = "{pressed}"
		case "scene":
			st = "{activated}"
		case "event":
			st = "{triggered}"
		case "notify":
			st = "{notified}"
		case "image":
			st = "{updated}"
		}
	}
	attrs := jsonRoundTrip(s.Attributes).(*pyval.Dict)
	if domain == "camera" || domain == "image" {
		if _, ok := attrs.GetStr("access_token"); ok {
			_ = attrs.Set("access_token", "{token}")
		}
		if p, ok := attrs.GetStr("entity_picture"); ok {
			_ = attrs.Set("entity_picture", cameraTokenRE.ReplaceAllString(p.(string), "token={token}"))
		}
	}
	return stripExitPrefix(pyval.DictOf("state", st, "attributes", attrs), prefix).(*pyval.Dict)
}

func stringPtrList(ps []*string) *pyval.List {
	var ss []string
	for _, p := range ps {
		if p != nil {
			ss = append(ss, *p)
		}
	}
	slices.Sort(ss)
	out := pyval.NewList()
	for _, s := range ss {
		out.Items = append(out.Items, s)
	}
	return out
}

func stringList(ss []string) *pyval.List {
	c := slices.Clone(ss)
	slices.Sort(c)
	out := pyval.NewList()
	for _, s := range c {
		out.Items = append(out.Items, s)
	}
	return out
}

func collectMQTTExitRecords(t *testing.T, in *Instance, prefix string) (map[string]*pyval.Dict, map[string]*pyval.Dict, map[string]*pyval.Dict) {
	t.Helper()
	devKeys := map[string]string{}
	for _, d := range in.Registries.Devices.List() {
		devKeys[d.ID] = exitDeviceKey(d)
	}

	states := map[string]*pyval.Dict{}
	for _, s := range in.Hass.States.All() {
		states[s.EntityID] = normalizeExitState(s, prefix)
	}

	entities := map[string]*pyval.Dict{}
	for _, e := range in.Registries.Entities.List() {
		if e.Platform != mqtt.Domain {
			continue
		}
		var dev any
		if e.DeviceID != nil {
			dev = devKeys[*e.DeviceID]
		}
		var caps any
		if e.Capabilities != nil {
			caps = jsonRoundTrip(e.Capabilities)
		}
		rec := stripExitPrefix(pyval.DictOf(
			"entity_id", e.EntityID,
			"unique_id", e.UniqueID,
			"device", dev,
			"name", optAny(e.Name),
			"original_name", optAny(e.OriginalName),
			"has_entity_name", e.HasEntityName,
			"disabled_by", optAny(e.DisabledBy),
			"hidden_by", optAny(e.HiddenBy),
			"entity_category", optAny(e.EntityCategory),
			"original_icon", optAny(e.OriginalIcon),
			"original_device_class", optAny(e.OriginalDeviceClass),
			"capabilities", caps,
			"supported_features", e.SupportedFeatures,
			"translation_key", optAny(e.TranslationKey),
			"unit_of_measurement", optAny(e.UnitOfMeasurement),
			"area_id", optAny(e.AreaID),
			"aliases", stringPtrList(e.Aliases),
			"labels", stringList(e.Labels),
		), prefix).(*pyval.Dict)
		entities[e.EntityID] = rec
	}

	entryID := mqttEntryID(t, in)
	devices := map[string]*pyval.Dict{}
	for _, d := range in.Registries.Devices.ForConfigEntry(entryID) {
		key := strings.ReplaceAll(exitDeviceKey(d), prefix, "")
		var via any
		if d.ViaDeviceID != nil {
			via = devKeys[*d.ViaDeviceID]
		}
		rec := stripExitPrefix(pyval.DictOf(
			"key", key,
			"identifiers", pairsToLists(d.Identifiers),
			"connections", pairsToLists(d.Connections),
			"name", optAny(d.Name),
			"name_by_user", optAny(d.NameByUser),
			"manufacturer", optAny(d.Manufacturer),
			"model", optAny(d.Model),
			"model_id", optAny(d.ModelID),
			"sw_version", optAny(d.SWVersion),
			"hw_version", optAny(d.HWVersion),
			"serial_number", optAny(d.SerialNumber),
			"configuration_url", optAny(d.ConfigurationURL),
			"via_device", via,
			"area_id", optAny(d.AreaID),
			"disabled_by", optAny(d.DisabledBy),
		), prefix).(*pyval.Dict)
		devices[key] = rec
	}
	return states, entities, devices
}

func compareDictMaps(t *testing.T, kind string, got map[string]*pyval.Dict, wantRaw map[string]json.RawMessage) {
	t.Helper()
	var keys []string
	for k := range wantRaw {
		keys = append(keys, k)
	}
	for k := range got {
		if _, ok := wantRaw[k]; !ok {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	failed := 0
	for _, k := range keys {
		wr, inHA := wantRaw[k]
		g, inHago := got[k]
		switch {
		case !inHago:
			failed++
			t.Errorf("%s %s: missing (in HA)", kind, k)
		case !inHA:
			failed++
			t.Errorf("%s %s: extra (not in HA): %s", kind, k, pyval.Repr(g))
		default:
			wv, err := pyval.FromJSON(wr)
			if err != nil {
				t.Fatal(err)
			}
			if pyval.Repr(g) != pyval.Repr(wv) {
				failed++
				t.Errorf("%s %s:\n got %s\nwant %s", kind, k, pyval.Repr(g), pyval.Repr(wv))
			}
		}
		if failed > 20 {
			t.Fatalf("too many %s differences", kind)
		}
	}
}

func rawSliceToMap(t *testing.T, items []json.RawMessage, keyField string) map[string]json.RawMessage {
	t.Helper()
	out := make(map[string]json.RawMessage, len(items))
	for _, raw := range items {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatal(err)
		}
		k, _ := m[keyField].(string)
		out[k] = raw
	}
	return out
}

func compareMQTTExitResult(t *testing.T, in *Instance, logs *exitLogs, dir, prefix string, want mqttExitResult) {
	t.Helper()
	gotStates, gotEntities, gotDevices := collectMQTTExitRecords(t, in, prefix)
	t.Run("states", func(t *testing.T) {
		compareDictMaps(t, "state", gotStates, want.States)
	})
	t.Run("entities", func(t *testing.T) {
		compareDictMaps(t, "entity", gotEntities, rawSliceToMap(t, want.Entities, "entity_id"))
	})
	t.Run("devices", func(t *testing.T) {
		compareDictMaps(t, "device", gotDevices, rawSliceToMap(t, want.Devices, "key"))
	})
	t.Run("logs", func(t *testing.T) {
		var wantLogs []string
		for _, l := range want.Logs {
			if !exitNoise.MatchString(l[2]) &&
				!strings.Contains(l[2], "Error loading libturbojpeg") &&
				!strings.Contains(l[2], "We found a custom integration") &&
				!strings.Contains(l[2], "tasmota") {
				wantLogs = append(wantLogs, l[0]+" "+l[2])
			}
		}
		var got []string
		for _, l := range logs.take(dir) {
			if !strings.Contains(l, "hago does not support") {
				if prefix != "" {
					l = strings.ReplaceAll(l, prefix, "")
				}
				got = append(got, l)
			}
		}
		slices.Sort(got)
		slices.Sort(wantLogs)
		for _, d := range listDiff(got, wantLogs) {
			t.Error(d)
		}
	})
}

func readMQTTExitResult(t *testing.T, path string) (mqttExitResult, time.Time) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want mqttExitResult
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339, want.Time)
	if err != nil {
		t.Fatal(err)
	}
	return want, at
}

// TestMQTTExitCheck is the stage 4 exit check: hago on a config dir against
// what the pinned HA made of it (tools/golden/mqtt_exitcheck.py) with MQTT
// discovery and entity platforms active. With HAGO_MQTT_EXITCHECK=<config
// dir>:<result json>:<snapshot>:<broker>, checks another config dir and live
// mosquitto replay (tools/golden/mqtt_exitcheck.sh).
func TestMQTTExitCheck(t *testing.T) {
	t.Parallel()
	if env := os.Getenv("HAGO_MQTT_EXITCHECK"); env != "" {
		parts := strings.SplitN(env, ":", 4)
		if len(parts) != 4 {
			t.Fatalf("HAGO_MQTT_EXITCHECK must be <config>:<result.json>:<snapshot>:<broker>, got %q", env)
		}
		src, golden, snapPath, broker := parts[0], parts[1], parts[2], parts[3]
		want, at := readMQTTExitResult(t, golden)
		msgs := loadMQTTSnapshot(t, snapPath, "")
		p := dialHostBroker(t, broker)
		for _, m := range msgs {
			if err := p.Publish(context.Background(), m.Topic, m.Payload, mq.WithQoS(mq.QoS(m.QoS)), mq.WithRetain(m.Retain)).Wait(context.Background()); err != nil {
				t.Fatal(err)
			}
		}
		dir := filepath.Join(t.TempDir(), "config")
		prepareMQTTExitConfig(t, src, dir, broker, "", false)
		logs := &exitLogs{}
		clk := core.NewManualClock(at)
		in, err := Start(Options{ConfigDir: dir, HTTP: true, Log: slog.New(logs), Clock: clk, Timers: clk})
		if err != nil {
			t.Fatal(err)
		}
		defer in.Stop(context.Background())
		waitMQTTExitSettled(t, in, true)
		compareMQTTExitResult(t, in, logs, dir, "", want)
		return
	}

	if _, err := os.Stat(mqttExitGoldenPath); os.IsNotExist(err) {
		t.Skip("no mqtt exit check golden recorded")
	}
	want, at := readMQTTExitResult(t, mqttExitGoldenPath)
	msgs := loadMQTTSnapshot(t, mqttExitFixtureSnap, "")
	dir := filepath.Join(t.TempDir(), "config")
	prepareMQTTExitConfig(t, mqttExitFixtureDir, dir, "", "", false)
	logs := &exitLogs{}
	clk := core.NewManualClock(at)
	fake := &mqtt.FakeBroker{}
	in, err := Start(Options{ConfigDir: dir, HTTP: true, Log: slog.New(logs), Clock: clk, Timers: clk, MQTTFake: fake})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Stop(context.Background())
	for _, m := range msgs {
		if strings.HasSuffix(m.Topic, "/config") {
			fake.Fire(m.Topic, m.Payload, m.QoS, m.Retain)
		}
	}
	settleMQTT(in)
	for _, m := range msgs {
		if !strings.HasSuffix(m.Topic, "/config") {
			fake.Fire(m.Topic, m.Payload, m.QoS, m.Retain)
		}
	}
	waitMQTTExitSettled(t, in, false)
	compareMQTTExitResult(t, in, logs, dir, "", want)
}

// TestMQTTExitCheckFixture exercises the Zigbee2MQTT-style committed fixture on
// FakeBroker (offline sandbox safe) so discovery, via_device links,
// multi-topic availability, entity/device registries, names and Lovelace cards
// are always verified in `make test`.
func TestMQTTExitCheckFixture(t *testing.T) {
	t.Parallel()
	msgs := loadMQTTSnapshot(t, mqttExitFixtureSnap, "")
	dir := filepath.Join(t.TempDir(), "config")
	prepareMQTTExitConfig(t, mqttExitFixtureDir, dir, "", "", false)
	logs := &exitLogs{}
	fake := &mqtt.FakeBroker{}
	in, err := Start(Options{ConfigDir: dir, HTTP: true, Log: slog.New(logs), MQTTFake: fake})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Stop(context.Background())
	for _, m := range msgs {
		if strings.HasSuffix(m.Topic, "/config") {
			fake.Fire(m.Topic, m.Payload, m.QoS, m.Retain)
		}
	}
	settleMQTT(in)
	for _, m := range msgs {
		if !strings.HasSuffix(m.Topic, "/config") {
			fake.Fire(m.Topic, m.Payload, m.QoS, m.Retain)
		}
	}
	waitMQTTExitSettled(t, in, false)
	for _, l := range logs.take(dir) {
		t.Errorf("unexpected log: %s", l)
	}

	checks := []struct {
		id, state, name string
	}{
		{"switch.office_plug", "off", "Office Plug"},
		{"sensor.office_plug_power", "0.0", "Office Plug Power"},
		{"light.desk_lamp", "on", "Desk Lamp"},
		{"sensor.desk_lamp_linkquality", "132", "Desk Lamp Linkquality"},
		{"select.desk_lamp_effect", "okay", "Desk Lamp Effect"},
		{"update.desk_lamp", "on", "Desk Lamp"},
		{"climate.study_radiator", "heat", "Study Radiator"},
		{"binary_sensor.study_radiator_window_detection", "off", "Study Radiator Window detection"},
		{"cover.living_blind", "open", "Living Blind"},
		{"sensor.living_blind_battery", "88", "Living Blind Battery"},
		{"lock.front_lock", "locked", "Front Lock"},
		{"sensor.environment_station_pm2_5", "8", "Environment Station PM2.5"},
		{"valve.garden_controller_garden_valve", "open", "Garden Controller Garden Valve"},
		{"alarm_control_panel.security_panel_house_alarm", "armed_home", "Security Panel House Alarm"},
		{"lawn_mower.backyard_mower", "docked", "Backyard Mower"},
		{"vacuum.robovac", "docked", "Robovac"},
		{"water_heater.boiler", "eco", "Boiler"},
		{"sensor.offline_temp", "unavailable", "Offline Temp"},
		{"sensor.yaml_room_temp", "22.5", "Yaml Room Temp"},
		{"binary_sensor.yaml_front_door", "off", "Yaml Front Door"},
	}
	for _, c := range checks {
		st := in.Hass.States.Get(c.id)
		if st == nil {
			t.Errorf("%s: missing state", c.id)
			continue
		}
		if st.State != c.state {
			t.Errorf("%s: state %q, want %q", c.id, st.State, c.state)
		}
		if fn, _ := st.Attributes.GetStr("friendly_name"); fn != c.name {
			t.Errorf("%s: friendly_name %q, want %q", c.id, fn, c.name)
		}
	}
	entryID := mqttEntryID(t, in)
	bridge := in.Registries.Devices.GetDeviceByIdentifier([2]string{mqtt.Domain, "zigbee2mqtt_bridge_0x00124b0018e1abcd"}, entryID)
	plug := in.Registries.Devices.GetDeviceByIdentifier([2]string{mqtt.Domain, "zigbee2mqtt_0x00158d0001a00001"}, entryID)
	if bridge == nil || plug == nil || plug.ViaDeviceID == nil || *plug.ViaDeviceID != bridge.ID {
		t.Errorf("via_device link missing: bridge=%v plug=%v", bridge, plug)
	}
}

func hostBrokerAddr(t *testing.T) string {
	t.Helper()
	addr := os.Getenv("HAGO_MQTT_BROKER")
	if addr == "" {
		addr = "127.0.0.1:1883"
	}
	c, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Skipf("no MQTT broker at %s: %v", addr, err)
	}
	_ = c.Close()
	p, err := mq.Dial("tcp://"+addr, mq.WithAutoReconnect(false), mq.WithClientID(fmt.Sprintf("hago-probe-%d", time.Now().UnixNano())))
	if err != nil {
		t.Skipf("no anonymous MQTT broker at %s: %v", addr, err)
	}
	_ = p.Disconnect(context.Background())
	return addr
}

func dialHostBroker(t *testing.T, addr string) *mq.Client {
	t.Helper()
	p, err := mq.Dial("tcp://"+addr, mq.WithClientID(fmt.Sprintf("hago-exit-%d", time.Now().UnixNano())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Disconnect(context.Background()) })
	return p
}

func publishSnapshotToHost(t *testing.T, addr string, msgs []mqttSnapMsg) *mq.Client {
	t.Helper()
	p := dialHostBroker(t, addr)
	retained := make([]string, 0, len(msgs))
	seen := map[string]bool{}
	for _, m := range msgs {
		if err := p.Publish(context.Background(), m.Topic, m.Payload, mq.WithQoS(mq.QoS(m.QoS)), mq.WithRetain(m.Retain)).Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
		if m.Retain && !seen[m.Topic] {
			seen[m.Topic] = true
			retained = append(retained, m.Topic)
		}
	}
	t.Cleanup(func() {
		// Clean up every retained topic under our prefix.
		clean, err := mq.Dial("tcp://"+addr, mq.WithClientID(fmt.Sprintf("hago-clean-%d", time.Now().UnixNano())))
		if err != nil {
			return
		}
		defer clean.Disconnect(context.Background())
		for _, topic := range retained {
			_ = clean.Publish(context.Background(), topic, nil, mq.WithQoS(1), mq.WithRetain(true)).Wait(context.Background())
		}
	})
	return p
}

func randomExitPrefix() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return "hagotest/" + hex.EncodeToString(b) + "/"
}

// mqttRestartProxy forwards TCP connections from an ephemeral localhost port
// to targetAddr so tests can drop all broker connections and restart the
// listener on the same host:port.
type mqttRestartProxy struct {
	addr   string
	target string

	mu     sync.Mutex
	ln     net.Listener
	conns  map[net.Conn]struct{}
	closed bool
}

func newMQTTRestartProxy(t *testing.T, target string) *mqttRestartProxy {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	px := &mqttRestartProxy{
		addr:   ln.Addr().String(),
		target: target,
		ln:     ln,
		conns:  map[net.Conn]struct{}{},
	}
	t.Cleanup(px.DropAndStop)
	go px.acceptLoop(ln)
	return px
}

func (px *mqttRestartProxy) Addr() string { return px.addr }

func (px *mqttRestartProxy) acceptLoop(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		up, err := net.DialTimeout("tcp", px.target, 2*time.Second)
		if err != nil {
			_ = c.Close()
			continue
		}
		px.mu.Lock()
		if px.closed || px.ln != ln {
			px.mu.Unlock()
			_ = c.Close()
			_ = up.Close()
			return
		}
		px.conns[c] = struct{}{}
		px.conns[up] = struct{}{}
		px.mu.Unlock()
		go px.pipe(c, up)
		go px.pipe(up, c)
	}
}

func (px *mqttRestartProxy) pipe(dst, src net.Conn) {
	_, _ = io.Copy(dst, src)
	px.mu.Lock()
	delete(px.conns, dst)
	delete(px.conns, src)
	px.mu.Unlock()
	_ = dst.Close()
	_ = src.Close()
}

func (px *mqttRestartProxy) DropAndStop() {
	px.mu.Lock()
	if px.ln != nil {
		_ = px.ln.Close()
		px.ln = nil
	}
	for c := range px.conns {
		_ = c.Close()
	}
	px.conns = map[net.Conn]struct{}{}
	px.mu.Unlock()
}

func (px *mqttRestartProxy) Restart(t *testing.T) {
	t.Helper()
	ln, err := net.Listen("tcp4", px.addr)
	if err != nil {
		t.Fatal(err)
	}
	px.mu.Lock()
	px.ln = ln
	px.mu.Unlock()
	go px.acceptLoop(ln)
}

// simZ2MResponder listens for Zigbee2MQTT & YAML switch commands on brokerAddr
// and echoes retained state updates so dashboard actions round-trip like real
// devices.
type simZ2MResponder struct {
	client *mq.Client
	prefix string

	mu       sync.Mutex
	commands map[string][]string
	notifyCh chan struct{}
}

func startSimZ2MResponder(t *testing.T, brokerAddr, prefix string) *simZ2MResponder {
	t.Helper()
	r := &simZ2MResponder{
		prefix:   prefix,
		commands: map[string][]string{},
		notifyCh: make(chan struct{}, 64),
	}
	c, err := mq.Dial("tcp://"+brokerAddr, mq.WithClientID(fmt.Sprintf("hago-z2m-%d", time.Now().UnixNano())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Disconnect(context.Background()) })
	r.client = c

	lampState := map[string]any{"state": "ON", "brightness": 180, "color_mode": "color_temp", "color_temp": 4000, "effect": "okay", "linkquality": 132}
	trvState := map[string]any{"local_temperature": 20.5, "current_heating_setpoint": 21.5, "system_mode": "heat", "preset": "manual", "local_temperature_calibration": -0.5, "window_detection": "OFF"}

	h := func(_ *mq.Client, msg mq.Message) {
		rel := strings.TrimPrefix(msg.Topic, prefix)
		pay := string(msg.Payload)
		r.mu.Lock()
		r.commands[rel] = append(r.commands[rel], pay)
		r.mu.Unlock()
		select {
		case r.notifyCh <- struct{}{}:
		default:
		}
		pub := func(topic, val string) {
			_ = c.Publish(context.Background(), prefix+topic, []byte(val), mq.WithQoS(1), mq.WithRetain(true)).Wait(context.Background())
		}
		switch rel {
		case "zigbee2mqtt/office_plug/set":
			var m map[string]any
			if json.Unmarshal(msg.Payload, &m) == nil {
				if st, ok := m["state"].(string); ok {
					pub("zigbee2mqtt/office_plug", fmt.Sprintf(`{"state":%q,"power":18.5,"energy":12.4,"linkquality":144}`, st))
				}
			}
		case "zigbee2mqtt/desk_lamp/set":
			var m map[string]any
			if json.Unmarshal(msg.Payload, &m) == nil {
				r.mu.Lock()
				maps.Copy(lampState, m)
				b, _ := json.Marshal(lampState)
				r.mu.Unlock()
				pub("zigbee2mqtt/desk_lamp", string(b))
			}
		case "zigbee2mqtt/study_trv/set/current_heating_setpoint":
			if f, err := strconv.ParseFloat(pay, 64); err == nil {
				r.mu.Lock()
				trvState["current_heating_setpoint"] = f
				b, _ := json.Marshal(trvState)
				r.mu.Unlock()
				pub("zigbee2mqtt/study_trv", string(b))
			}
		case "zigbee2mqtt/living_blind/set/position":
			pub("zigbee2mqtt/living_blind", fmt.Sprintf(`{"position":%s,"battery":88}`, pay))
		case "yaml/porch/set":
			pub("yaml/porch/state", pay)
		}
	}
	for _, filter := range []string{prefix + "zigbee2mqtt/#", prefix + "yaml/porch/set"} {
		if err := c.Subscribe(context.Background(), filter, mq.QoS(1), h).Wait(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func (r *simZ2MResponder) waitCommand(t *testing.T, relTopic string, wantSubstr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r.mu.Lock()
		for _, cmd := range r.commands[relTopic] {
			if strings.Contains(cmd, wantSubstr) {
				r.mu.Unlock()
				return
			}
		}
		r.mu.Unlock()
		select {
		case <-r.notifyCh:
		case <-time.After(50 * time.Millisecond):
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	t.Fatalf("did not receive %q on %s (got %v)", wantSubstr, relTopic, r.commands[relTopic])
}

func dialTestWS(t *testing.T, base string) (func(map[string]any), func(time.Duration) map[string]any, func()) {
	t.Helper()
	token := wsLogin(t, base, base+"/", "owner", "golden-owner-password")
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	frames := make(chan string, 128)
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
		select {
		case f, ok := <-frames:
			if !ok {
				return nil
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(f), &m); err != nil {
				t.Fatalf("%v: %s", err, f)
			}
			return m
		case <-time.After(timeout):
			return nil
		}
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
	return send, read, func() { _ = ws.CloseNow() }
}

func waitEntityState(t *testing.T, in *Instance, entityID, wantState string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if st := in.Hass.States.Get(entityID); st != nil && st.State == wantState {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	st := in.Hass.States.Get(entityID)
	t.Fatalf("%s state = %v, want %q", entityID, st, wantState)
}

var ownerUser = map[string]any{
	"name": "Golden Owner", "username": "owner", "password": "golden-owner-password", "language": "en",
}

// TestMQTTExitCheckHost runs against the host's local mosquitto broker
// (HAGO_MQTT_BROKER, default 127.0.0.1:1883, skipped when unreachable):
// replays the Zigbee2MQTT-style committed fixture under a random topic prefix
// through a local restartable proxy, checks parity against HA's recorded
// golden (if present) plus entity/device registries and names, drives the
// Lovelace dashboard entities over WebSocket, and survives a broker restart.
func TestMQTTExitCheckHost(t *testing.T) {
	broker := hostBrokerAddr(t)
	prefix := randomExitPrefix()
	px := newMQTTRestartProxy(t, broker)
	msgs := loadMQTTSnapshot(t, mqttExitFixtureSnap, prefix)
	peer := publishSnapshotToHost(t, broker, msgs)
	z2m := startSimZ2MResponder(t, broker, prefix)

	dir := filepath.Join(t.TempDir(), "config")
	port := prepareMQTTExitConfig(t, mqttExitFixtureDir, dir, px.Addr(), prefix, true)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	logs := &exitLogs{}
	in, err := Start(Options{ConfigDir: dir, HTTP: true, Log: slog.New(logs)})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Stop(context.Background())

	waitMQTTExitSettled(t, in, true)

	// Verify states, entity registry, device registry and names.
	if raw, err := os.ReadFile(mqttExitGoldenPath); err == nil {
		var want mqttExitResult
		if err := json.Unmarshal(raw, &want); err != nil {
			t.Fatal(err)
		}
		compareMQTTExitResult(t, in, logs, dir, prefix, want)
	}
	st := in.Hass.States.Get("switch.office_plug")
	if st == nil || st.State != "off" {
		t.Fatalf("office plug initial state: %+v", st)
	}
	if fn, _ := st.Attributes.GetStr("friendly_name"); fn != "Office Plug" {
		t.Fatalf("office plug friendly_name: %v", fn)
	}
	if st := in.Hass.States.Get("sensor.offline_temp"); st == nil || st.State != "unavailable" {
		t.Fatalf("offline sensor initial state: %+v", st)
	}

	// Verify Lovelace dashboard references these entities and controls them over WS.
	browserOnboard(t, base, ownerUser)
	send, read, closeWS := dialTestWS(t, base)
	defer closeWS()

	send(map[string]any{"id": 1, "type": "lovelace/config"})
	llReply := read(5 * time.Second)
	if llReply == nil || llReply["success"] != true {
		t.Fatalf("lovelace/config: %v", llReply)
	}
	llBytes, _ := json.Marshal(llReply["result"])
	if !strings.Contains(string(llBytes), "switch.office_plug") || !strings.Contains(string(llBytes), "light.desk_lamp") {
		t.Fatalf("lovelace dashboard missing fixture entities: %s", llBytes)
	}

	send(map[string]any{"id": 2, "type": "subscribe_entities"})
	if m := read(5 * time.Second); m == nil || m["success"] != true {
		t.Fatalf("subscribe_entities: %v", m)
	}

	// Drive controls through WS call_service (as dashboard cards do).
	call := func(id int, domain, service string, data map[string]any) {
		send(map[string]any{"id": id, "type": "call_service", "domain": domain, "service": service, "service_data": data})
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			m := read(time.Second)
			if m != nil && m["type"] == "result" && int(m["id"].(float64)) == id {
				if m["success"] != true {
					t.Fatalf("%s.%s failed: %v", domain, service, m)
				}
				return
			}
		}
		t.Fatalf("%s.%s timed out", domain, service)
	}
	call(3, "switch", "turn_on", map[string]any{"entity_id": "switch.office_plug"})
	z2m.waitCommand(t, "zigbee2mqtt/office_plug/set", `"ON"`)
	waitEntityState(t, in, "switch.office_plug", "on")

	call(4, "light", "turn_on", map[string]any{"entity_id": "light.desk_lamp", "brightness": 100})
	z2m.waitCommand(t, "zigbee2mqtt/desk_lamp/set", `"brightness":100`)

	call(5, "climate", "set_temperature", map[string]any{"entity_id": "climate.study_radiator", "temperature": 23.0})
	z2m.waitCommand(t, "zigbee2mqtt/study_trv/set/current_heating_setpoint", "23")

	call(6, "cover", "set_cover_position", map[string]any{"entity_id": "cover.living_blind", "position": 40})
	z2m.waitCommand(t, "zigbee2mqtt/living_blind/set/position", "40")

	call(7, "switch", "turn_on", map[string]any{"entity_id": "switch.yaml_porch_switch"})
	z2m.waitCommand(t, "yaml/porch/set", "ON")
	waitEntityState(t, in, "switch.yaml_porch_switch", "on")

	// Simulate broker restart: close active connections & listener, then restart
	// on the exact same port.
	px.DropAndStop()
	deadline := time.Now().Add(5 * time.Second)
	for in.MQTT.Connected() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if in.MQTT.Connected() {
		t.Fatal("MQTT still reports connected after broker drop")
	}

	px.Restart(t)
	waitMQTTReconnect(t, in)
	waitMQTTExitSettled(t, in, true)

	// Publish a post-restart telemetry update and issue another dashboard command.
	if err := peer.Publish(context.Background(), prefix+"zigbee2mqtt/office_plug",
		[]byte(`{"state":"ON","power":42.5,"energy":12.5,"linkquality":144}`), mq.WithQoS(1), mq.WithRetain(true)).Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitEntityState(t, in, "sensor.office_plug_power", "42.5")

	call(8, "switch", "turn_off", map[string]any{"entity_id": "switch.office_plug"})
	z2m.waitCommand(t, "zigbee2mqtt/office_plug/set", `"OFF"`)
	waitEntityState(t, in, "switch.office_plug", "off")

	// Confirm WS subscriber received post-restart state event.
	gotOffEvent := false
	evDeadline := time.Now().Add(5 * time.Second)
	for !gotOffEvent && time.Now().Before(evDeadline) {
		m := read(500 * time.Millisecond)
		if m != nil && m["type"] == "event" {
			b, _ := json.Marshal(m["event"])
			if strings.Contains(string(b), "switch.office_plug") && strings.Contains(string(b), `"off"`) {
				gotOffEvent = true
			}
		}
	}
	if !gotOffEvent {
		t.Error("WS subscriber did not receive post-restart state update for switch.office_plug")
	}
}

func findChromeBinary() string {
	if c := os.Getenv("CHROME"); c != "" {
		if _, err := exec.LookPath(c); err == nil {
			return c
		}
	}
	for _, name := range []string{"google-chrome", "chromium", "chromium-browser"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// TestMQTTExitCheckBrowser drives the real embedded frontend Lovelace dashboard
// in headless Chrome against hago and a live local mosquitto broker, toggling
// an entity from the UI before and after a simulated broker restart.
func TestMQTTExitCheckBrowser(t *testing.T) {
	t.Parallel()
	chromeBin := findChromeBinary()
	if chromeBin == "" {
		t.Skip("no headless Chrome binary found")
	}
	broker := hostBrokerAddr(t)
	prefix := randomExitPrefix()
	px := newMQTTRestartProxy(t, broker)
	msgs := loadMQTTSnapshot(t, mqttExitFixtureSnap, prefix)
	publishSnapshotToHost(t, broker, msgs)
	z2m := startSimZ2MResponder(t, broker, prefix)

	dir := filepath.Join(t.TempDir(), "config")
	port := prepareMQTTExitConfig(t, mqttExitFixtureDir, dir, px.Addr(), prefix, true)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	in, err := Start(Options{ConfigDir: dir, HTTP: true, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	defer in.Stop(context.Background())
	waitMQTTExitSettled(t, in, true)

	tokens := browserOnboard(t, base, ownerUser)
	// HA's frontend expects hassUrl, clientId and expires in localStorage's
	// hassTokens entry (as onboarding_transcript / browser_transcript.py set).
	expSec, _ := tokens["expires_in"].(float64)
	if expSec == 0 {
		expSec = 1800
	}
	tokens["hassUrl"] = base
	tokens["clientId"] = base + "/"
	tokens["expires"] = time.Now().UnixMilli() + int64(expSec)*1000
	tokJSON, _ := json.Marshal(tokens)

	cdpListener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cdpPort := cdpListener.Addr().(*net.TCPAddr).Port
	_ = cdpListener.Close()

	profile := t.TempDir()
	cmd := exec.Command(chromeBin, "--headless=new", "--no-sandbox", "--no-first-run",
		fmt.Sprintf("--remote-debugging-port=%d", cdpPort),
		"--user-data-dir="+profile, "--lang=en-US", "--window-size=1280,900", "about:blank")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		// Kill Chrome's entire process group so helper processes stop writing
		// to profile before t.TempDir() cleanup runs.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()

	var wsURL string
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/json", cdpPort))
		if err == nil {
			var targets []struct {
				Type                 string `json:"type"`
				WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&targets)
			_ = resp.Body.Close()
			for _, tgt := range targets {
				if tgt.Type == "page" && tgt.WebSocketDebuggerURL != "" {
					wsURL = tgt.WebSocketDebuggerURL
					break
				}
			}
		}
		if wsURL != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if wsURL == "" {
		t.Fatal("Chrome CDP did not become ready")
	}

	ctx := context.Background()
	cdp, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cdp.CloseNow()
	cdp.SetReadLimit(-1) // CDP events carry whole WebSocket frames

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
			if rid, ok := msg["id"].(float64); ok && int(rid) == id {
				if e, hasErr := msg["error"]; hasErr {
					t.Fatalf("CDP %s error: %v", method, e)
				}
				res, _ := msg["result"].(map[string]any)
				return res
			}
		}
	}
	eval := func(expr string) any {
		t.Helper()
		res := cdpCall("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
		r, _ := res["result"].(map[string]any)
		return r["value"]
	}

	cdpCall("Page.enable", nil)
	cdpCall("Runtime.enable", nil)
	cdpCall("Page.navigate", map[string]any{"url": base + "/"})
	time.Sleep(300 * time.Millisecond)
	eval(fmt.Sprintf("localStorage.setItem('hassTokens', %s)", strconv.Quote(string(tokJSON))))
	cdpCall("Page.navigate", map[string]any{"url": base + "/"})

	// Wait until the Lovelace card renders switch.office_plug's toggle row in shadow DOM.
	findAndClickToggle := `(function(){
		function walk(root){
			if (!root) return null;
			for (const el of root.querySelectorAll('*')) {
				if (el.tagName === 'HA-ENTITY-TOGGLE' && el.stateObj && el.stateObj.entity_id === 'switch.office_plug') {
					const sw = el.shadowRoot && el.shadowRoot.querySelector('ha-switch');
					if (sw && !sw.disabled) {
						const target = (sw.shadowRoot && sw.shadowRoot.querySelector('input,[role="switch"],label')) || sw;
						target.click();
						return true;
					}
				}
				if (el.shadowRoot) {
					const r = walk(el.shadowRoot);
					if (r) return r;
				}
			}
			return null;
		}
		return walk(document);
	})()`
	readUIState := `document.querySelector('home-assistant')?.hass?.states?.['switch.office_plug']?.state || ''`

	deadline = time.Now().Add(15 * time.Second)
	clicked := false
	for time.Now().Before(deadline) {
		if eval(findAndClickToggle) == true {
			clicked = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !clicked {
		t.Fatalf("dashboard did not render switch.office_plug toggle (url=%v state=%v)", eval("location.href"), eval(readUIState))
	}
	z2m.waitCommand(t, "zigbee2mqtt/office_plug/set", `"ON"`)
	waitEntityState(t, in, "switch.office_plug", "on")

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if eval(readUIState) == "on" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st := eval(readUIState); st != "on" {
		t.Fatalf("UI hass state = %v, want on", st)
	}

	// Simulate broker restart and toggle back OFF from the dashboard in Chrome.
	px.DropAndStop()
	deadline = time.Now().Add(5 * time.Second)
	for in.MQTT.Connected() && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	px.Restart(t)
	waitMQTTReconnect(t, in)
	waitMQTTExitSettled(t, in, true)

	if ok := eval(findAndClickToggle); ok != true {
		t.Fatalf("post-restart dashboard toggle click returned %v", ok)
	}
	z2m.waitCommand(t, "zigbee2mqtt/office_plug/set", `"OFF"`)
	waitEntityState(t, in, "switch.office_plug", "off")

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if eval(readUIState) == "off" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if st := eval(readUIState); st != "off" {
		t.Fatalf("post-restart UI hass state = %v, want off", st)
	}
}
