package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func mqttState(in *Instance, id string) string {
	if s := in.Hass.States.Get(id); s != nil {
		return s.State
	}
	return "<none>"
}

func hasLog(logs *mqttLogs, sub string) bool {
	for _, it := range logs.take().Items {
		if strings.Contains(pyval.Repr(it), sub) {
			return true
		}
	}
	return false
}

// TestMQTTTimers covers expire_after and off_delay, which the golden
// cannot (its time is real).
func TestMQTTTimers(t *testing.T) {
	t.Parallel()
	clk := core.NewManualClock(time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC))
	in, fake, _, _ := startMQTT(t, `mqtt:
  - sensor:
      - name: Expiring
        state_topic: exp
        expire_after: 10
  - binary_sensor:
      - name: Pir
        state_topic: pir
        off_delay: 5
      - name: Stale
        state_topic: stale
        expire_after: 3
`, clk)
	fire := func(topic, payload string) {
		fake.Fire(topic, []byte(payload), 0, false)
		settleMQTT(in)
	}
	if got := mqttState(in, "sensor.expiring"); got != "unavailable" {
		t.Fatalf("expiring before a message: %s", got)
	}
	fire("exp", "1")
	if got := mqttState(in, "sensor.expiring"); got != "1" {
		t.Fatalf("expiring: %s", got)
	}
	clk.Advance(9 * time.Second)
	fire("exp", "2")
	clk.Advance(9 * time.Second)
	if got := mqttState(in, "sensor.expiring"); got != "2" {
		t.Fatalf("expiring rearmed: %s", got)
	}
	clk.Advance(2 * time.Second)
	if got := mqttState(in, "sensor.expiring"); got != "unavailable" {
		t.Fatalf("expired: %s", got)
	}

	fire("pir", "ON")
	if got := mqttState(in, "binary_sensor.pir"); got != "on" {
		t.Fatalf("pir: %s", got)
	}
	clk.Advance(4 * time.Second)
	fire("pir", "ON")
	clk.Advance(4 * time.Second)
	if got := mqttState(in, "binary_sensor.pir"); got != "on" {
		t.Fatalf("pir delay restarted: %s", got)
	}
	clk.Advance(2 * time.Second)
	if got := mqttState(in, "binary_sensor.pir"); got != "off" {
		t.Fatalf("pir off delay: %s", got)
	}

	fire("stale", "ON")
	clk.Advance(4 * time.Second)
	if got := mqttState(in, "binary_sensor.stale"); got != "unavailable" {
		t.Fatalf("stale: %s", got)
	}
}

// TestMQTTDiscoveryShortcuts covers the platforms hago lacks, child
// devices, and a discovery migration.
func TestMQTTDiscoveryShortcuts(t *testing.T) {
	t.Parallel()
	in, fake, logs, _ := startMQTT(t, "", nil)
	fire := func(topic, payload string) {
		fake.Fire(topic, []byte(payload), 0, false)
		settleMQTT(in)
	}
	logs.take()
	fire("homeassistant/infrared/horn/config", `{"cmd_t": "horn/set", "uniq_id": "horn"}`)
	if !hasLog(logs, "hago does not support MQTT infrared discovery yet") {
		t.Error("infrared discovery not reported")
	}
	// Reported once, and the discovery is not left pending.
	fire("homeassistant/infrared/horn/config", `{"cmd_t": "horn/set", "uniq_id": "horn"}`)
	if hasLog(logs, "hago does not support") {
		t.Error("infrared discovery reported twice")
	}

	fire("homeassistant/device/hub/config", `{"dev": {"ids": "hub", "name": "Hub"}, "o": {"name": "app"},
		"cmps": {"t": {"p": "sensor", "uniq_id": "hub_t", "stat_t": "hub/t"}},
		"child_devices": [{"ids": "kid", "cmps": {"k": {"p": "sensor", "uniq_id": "kid_t", "stat_t": "kid/t"}}}]}`)
	if hasLog(logs, "hago does not support MQTT child devices yet") {
		t.Error("unexpected child device shortcut warning")
	}
	if got := mqttState(in, "sensor.hub_mqtt_sensor"); got != "unknown" {
		t.Errorf("hub sensor: %s", got)
	}
	kidID := in.Registries.Entities.GetEntityID("sensor", "mqtt", "kid_t")
	if kidID == "" {
		t.Fatal("child device sensor not registered")
	}
	fire("kid/t", "42")
	if got := mqttState(in, kidID); got != "42" {
		t.Errorf("child sensor: %s", got)
	}

	// Migration from a single component topic to a device topic.
	old := "homeassistant/sensor/mig/config"
	fire(old, `{"stat_t": "mig", "uniq_id": "mig1", "name": "Mig", "dev": {"ids": "migdev", "name": "Mig dev"}}`)
	if got := mqttState(in, "sensor.mig_dev_mig"); got != "unknown" {
		t.Fatalf("migrated sensor before: %s", got)
	}
	fire(old, `{"migrate_discovery": true}`)
	if got := mqttState(in, "sensor.mig_dev_mig"); got != "<none>" {
		t.Fatalf("migrating sensor still loaded: %s", got)
	}
	if in.Registries.Entities.Get("sensor.mig_dev_mig") == nil {
		t.Fatal("migration removed the registry entry")
	}
	fire("homeassistant/device/migdev/config", `{"dev": {"ids": "migdev", "name": "Mig dev"}, "o": {"name": "app"},
		"cmps": {"mig": {"p": "sensor", "uniq_id": "mig1", "stat_t": "mig", "name": "Mig"}}}`)
	fire("mig", "3")
	if got := mqttState(in, "sensor.mig_dev_mig"); got != "3" {
		t.Fatalf("migrated sensor: %s", got)
	}
	if len(fake.Take()) != 0 {
		t.Error("migration published")
	}
}

// TestMQTTCommands covers the command platforms: published payloads,
// optimistic mode and state topics.
func TestMQTTCommands(t *testing.T) {
	t.Parallel()
	in, fake, logs, _ := startMQTT(t, `mqtt:
  - switch:
      - name: Opt
        command_topic: opt/set
      - name: Lamp
        command_topic: lamp/set
        state_topic: lamp
        command_template: "{{ value | lower }}"
        qos: 1
        retain: true
  - button:
      - name: Bell
        command_topic: bell
        payload_press: ring
  - number:
      - name: Level
        command_topic: level/set
        state_topic: level
        min: 0
        max: 10
  - select:
      - name: Mode
        command_topic: mode/set
        optimistic: true
        options: [eco, comfort]
`, nil)
	call := func(domain, service, id string, kv ...any) {
		t.Helper()
		data := pyval.DictOf(append([]any{"entity_id", id}, kv...)...)
		if _, err := in.Hass.Services.Call(context.Background(), domain, service, data, core.CallOptions{Blocking: true}); err != nil {
			t.Fatalf("%s.%s: %v", domain, service, err)
		}
		settleMQTT(in)
	}
	fire := func(topic, payload string) {
		fake.Fire(topic, []byte(payload), 0, false)
		settleMQTT(in)
	}
	sent := func() string {
		var out []string
		for _, m := range fake.Take() {
			out = append(out, fmt.Sprintf("%s=%s q%d r%v", m.Topic, m.Payload, m.QoS, m.Retain))
		}
		return strings.Join(out, ",")
	}
	logs.take()

	call("switch", "turn_on", "switch.opt")
	if got := sent(); got != "opt/set=ON q0 rfalse" {
		t.Errorf("opt published %s", got)
	}
	if got := mqttState(in, "switch.opt"); got != "on" {
		t.Errorf("optimistic switch: %s", got)
	}
	call("switch", "turn_on", "switch.lamp")
	if got := sent(); got != "lamp/set=on q1 rtrue" {
		t.Errorf("lamp published %s", got)
	}
	if got := mqttState(in, "switch.lamp"); got != "unknown" {
		t.Errorf("lamp not optimistic: %s", got)
	}
	fire("lamp", "ON")
	if got := mqttState(in, "switch.lamp"); got != "on" {
		t.Errorf("lamp state: %s", got)
	}

	call("button", "press", "button.bell")
	if got := sent(); got != "bell=ring q0 rfalse" {
		t.Errorf("bell published %s", got)
	}

	call("number", "set_value", "number.level", "value", int64(3))
	if got := sent(); got != "level/set=3 q0 rfalse" {
		t.Errorf("level published %s", got)
	}
	fire("level", "7")
	if got := mqttState(in, "number.level"); got != "7" {
		t.Errorf("level: %s", got)
	}
	fire("level", "2.5")
	if got := mqttState(in, "number.level"); got != "2.5" {
		t.Errorf("level float: %s", got)
	}
	fire("level", "11")
	if !hasLog(logs, "Invalid value for number.level: 11 (range 0.0 - 10.0)") {
		t.Error("out of range not logged")
	}

	call("select", "select_option", "select.mode", "option", "comfort")
	if got := sent(); got != "mode/set=comfort q0 rfalse" {
		t.Errorf("mode published %s", got)
	}
	if got := mqttState(in, "select.mode"); got != "comfort" {
		t.Errorf("mode: %s", got)
	}
}

// TestMQTTLightRestore covers the optimistic light attributes restored
// after a restart, which the golden cannot.
func TestMQTTLightRestore(t *testing.T) {
	t.Parallel()
	in, _, _, dir := startMQTT(t, `mqtt:
  - light:
      - name: Basic
        command_topic: b/set
        rgb_command_topic: b/rgb/set
        brightness_command_topic: b/bri/set
      - name: Json
        schema: json
        command_topic: j/set
        brightness: true
        supported_color_modes: [hs]
      - name: Tpl
        schema: template
        command_topic: t/set
        command_on_template: "on"
        command_off_template: "off"
        brightness_template: "{{ value }}"
`, nil)
	call := func(id string, kv ...any) {
		t.Helper()
		data := pyval.DictOf(append([]any{"entity_id", id}, kv...)...)
		if _, err := in.Hass.Services.Call(context.Background(), "light", "turn_on", data, core.CallOptions{Blocking: true}); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		settleMQTT(in)
	}
	call("light.basic", "rgb_color", pyval.NewList(int64(255), int64(0), int64(0)), "brightness", int64(100))
	call("light.json", "hs_color", pyval.NewList(30.0, 50.0), "brightness", int64(80))
	call("light.tpl", "brightness", int64(40))
	attrs := func(in *Instance, id string) string {
		s := in.Hass.States.Get(id)
		if s == nil {
			return "<none>"
		}
		var out []string
		for _, k := range []string{"color_mode", "brightness", "rgb_color", "hs_color"} {
			v, _ := s.Attributes.GetStr(k)
			out = append(out, k+"="+pyval.Repr(v))
		}
		return s.State + " " + strings.Join(out, " ")
	}
	ids := []string{"light.basic", "light.json", "light.tpl"}
	want := map[string]string{}
	for _, id := range ids {
		want[id] = attrs(in, id)
	}
	if !strings.Contains(want["light.basic"], "rgb_color=(255, 0, 0)") || !strings.Contains(want["light.json"], "hs_color=(30.0, 50.0)") {
		t.Fatalf("before restart: %v", want)
	}
	in.Stop(context.Background())

	var records [][2]string
	again, err := Start(Options{ConfigDir: dir, HTTP: true, Log: slog.New(&mqttLogs{records: &records}), MQTTFake: &mqtt.FakeBroker{}})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Stop(context.Background())
	settleMQTT(again)
	for _, id := range ids {
		if got := attrs(again, id); got != want[id] {
			t.Errorf("%s restored as %s, want %s", id, got, want[id])
		}
	}
}
