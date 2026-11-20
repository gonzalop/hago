package bootstrap

import (
	"strings"
	"testing"
	"time"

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

// TestMQTTDiscoveryShortcuts covers the platforms hago lacks and child
// devices (reported, not set up) and a discovery migration.
func TestMQTTDiscoveryShortcuts(t *testing.T) {
	in, fake, logs, _ := startMQTT(t, "", nil)
	fire := func(topic, payload string) {
		fake.Fire(topic, []byte(payload), 0, false)
		settleMQTT(in)
	}
	logs.take()
	fire("homeassistant/light/lamp/config", `{"cmd_t": "lamp/set", "uniq_id": "lamp"}`)
	if !hasLog(logs, "hago does not support MQTT light discovery yet") {
		t.Error("light discovery not reported")
	}
	// Reported once, and the discovery is not left pending.
	fire("homeassistant/light/lamp/config", `{"cmd_t": "lamp/set", "uniq_id": "lamp"}`)
	if hasLog(logs, "hago does not support") {
		t.Error("light discovery reported twice")
	}

	fire("homeassistant/device/hub/config", `{"dev": {"ids": "hub", "name": "Hub"}, "o": {"name": "app"},
		"cmps": {"t": {"p": "sensor", "uniq_id": "hub_t", "stat_t": "hub/t"}},
		"child_devices": [{"ids": "kid", "cmps": {"k": {"p": "sensor", "uniq_id": "kid_t", "stat_t": "kid/t"}}}]}`)
	if !hasLog(logs, "hago does not support MQTT child devices yet") {
		t.Error("child device not reported")
	}
	if got := mqttState(in, "sensor.hub_mqtt_sensor"); got != "unknown" {
		t.Errorf("hub sensor: %s", got)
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
