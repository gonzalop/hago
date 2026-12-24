package mqtt

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
)

func setupSensorDiscoveryTest(t *testing.T) (*core.Hass, *MQTT, *FakeBroker, *registry.Registries) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfgEntriesJSON := `{
		"version": 1,
		"minor_version": 5,
		"key": "core.config_entries",
		"data": {
			"entries": [
				{
					"entry_id": "mqtt_entry_1",
					"version": 2,
					"minor_version": 1,
					"domain": "mqtt",
					"title": "MQTT",
					"data": {"broker": "127.0.0.1", "port": 1883},
					"options": {},
					"pref_disable_new_entities": false,
					"pref_disable_polling": false,
					"source": "user",
					"unique_id": null,
					"disabled_by": null,
					"created_at": "2026-01-01T00:00:00Z",
					"modified_at": "2026-01-01T00:00:00Z",
					"discovery_keys": {},
					"subentries": []
				}
			]
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, ".storage", "core.config_entries"), []byte(cfgEntriesJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte("homeassistant:\n  name: Test\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("logs:\n%s", logBuf.String())
		}
	})
	entries := configentries.New(h, configentries.Options{})
	if err := entries.Load(); err != nil {
		t.Fatal(err)
	}
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	mgr := entity.NewManager(h, reg, entity.Options{})
	sensorComp := sensor.Setup(mgr)
	entries.Attach(configentries.Env{
		Registries: reg,
		Entities:   mgr,
		Component: func(d string) *entity.Component {
			if d == "sensor" {
				return sensorComp
			}
			return nil
		},
	})
	am, err := auth.New(h, auth.Options{Lookup: auth.RegistryLookup(reg)})
	if err != nil {
		t.Fatal(err)
	}
	yamlCfg, err := config.Load(dir, h.Log)
	if err != nil {
		t.Fatal(err)
	}
	tpl := template.NewProductionEnv(h, testTemplateConfig{}, mgr)

	fake := &FakeBroker{}
	mq := Register(Options{
		Entities:      mgr,
		Auth:          am,
		ConfigEntries: entries,
		Issues:        reg.Issues,
		Config:        yamlCfg,
		Load:          func() (*config.Config, error) { return config.Load(dir, h.Log) },
		Template:      tpl,
		Fake:          fake,
	})
	if !mq.Setup() {
		t.Fatal("mqtt.Setup failed")
	}
	entries.SetupAll(context.Background())
	h.Start()
	t.Cleanup(func() { h.Stop(context.Background()) })
	entries.Wait()
	mq.Settle()
	return h, mq, fake, reg
}

func TestChildDeviceDiscoveryAndCleanup(t *testing.T) {
	h, mq, fake, reg := setupSensorDiscoveryTest(t)

	// 1. Device-based discovery with both a parent component and a child_devices entry.
	devTopic := "homeassistant/device/hub1/config"
	devPayload := `{
		"dev": {"ids": ["hub_parent"], "name": "Hub Parent"},
		"o": {"name": "testapp"},
		"cdevs": [{
			"ids": ["child_1"],
			"name": "Child One",
			"cmps": {
				"child_temp": {
					"p": "sensor",
					"unique_id": "uid_child_temp",
					"state_topic": "hub/child1/temp",
					"name": "Temp"
				}
			}
		}],
		"cmps": {
			"hub_rssi": {
				"p": "sensor",
				"unique_id": "uid_hub_rssi",
				"state_topic": "hub/rssi",
				"name": "RSSI"
			}
		}
	}`
	fake.Fire(devTopic, []byte(devPayload), 0, true)
	mq.Settle()

	parent := reg.Devices.GetDeviceByIdentifier([2]string{Domain, "hub_parent"}, "mqtt_entry_1")
	if parent == nil {
		t.Fatal("parent device not created")
	}
	child := reg.Devices.GetChildDeviceByIdentifier([2]string{Domain, "child_1"}, "mqtt_entry_1")
	if child == nil {
		t.Fatal("child device not created")
	}
	if child.ParentDeviceID != parent.ID {
		t.Fatalf("child ParentDeviceID = %q, want %q", child.ParentDeviceID, parent.ID)
	}
	if child.Name == nil || *child.Name != "Child One" {
		t.Fatalf("child Name = %v, want Child One", child.Name)
	}

	childEntID := reg.Entities.GetEntityID("sensor", Domain, "uid_child_temp")
	if childEntID == "" {
		t.Fatal("child sensor not registered")
	}
	childEnt := reg.Entities.Get(childEntID)
	if childEnt.DeviceID == nil || *childEnt.DeviceID != child.ID {
		t.Fatalf("child entity DeviceID = %v, want %q", childEnt.DeviceID, child.ID)
	}
	parentEntID := reg.Entities.GetEntityID("sensor", Domain, "uid_hub_rssi")
	if parentEntID == "" {
		t.Fatal("parent sensor not registered")
	}
	parentEnt := reg.Entities.Get(parentEntID)
	if parentEnt.DeviceID == nil || *parentEnt.DeviceID != parent.ID {
		t.Fatalf("parent entity DeviceID = %v, want %q", parentEnt.DeviceID, parent.ID)
	}

	// Verify state updates work on the child device entity.
	fake.Fire("hub/child1/temp", []byte("21.5"), 0, false)
	mq.Settle()
	if st := h.States.Get(childEntID); st == nil || st.State != "21.5" {
		t.Fatalf("child sensor state = %v, want 21.5", st)
	}

	// 2. Empty device discovery payload removes both entities, child device, and parent device.
	fake.Fire(devTopic, []byte(""), 0, false)
	mq.Settle()

	if reg.Entities.GetEntityID("sensor", Domain, "uid_child_temp") != "" {
		t.Error("child entity still in registry after empty device payload")
	}
	if reg.Entities.GetEntityID("sensor", Domain, "uid_hub_rssi") != "" {
		t.Error("parent entity still in registry after empty device payload")
	}
	if reg.Devices.Get(child.ID) != nil {
		t.Error("child device still in registry after removal")
	}
	if reg.Devices.Get(parent.ID) != nil {
		t.Error("parent device still in registry after cascading child removal")
	}

	// 3. Single-component discovery with device.child_device, then update moving to parent.
	compTopic := "homeassistant/sensor/child_only/config"
	fake.Fire(compTopic, []byte(`{
		"name": "Voltage",
		"unique_id": "uid_child_only",
		"state_topic": "child/voltage",
		"device": {
			"identifiers": ["single_parent"],
			"name": "Single Parent",
			"child_device": {"identifiers": ["single_child"], "name": "Single Child"}
		}
	}`), 0, true)
	mq.Settle()

	p2 := reg.Devices.GetDeviceByIdentifier([2]string{Domain, "single_parent"}, "mqtt_entry_1")
	c2 := reg.Devices.GetChildDeviceByIdentifier([2]string{Domain, "single_child"}, "mqtt_entry_1")
	if p2 == nil || c2 == nil {
		t.Fatalf("single-component parent=%v child=%v", p2, c2)
	}
	e2ID := reg.Entities.GetEntityID("sensor", Domain, "uid_child_only")
	if e2 := reg.Entities.Get(e2ID); e2 == nil || e2.DeviceID == nil || *e2.DeviceID != c2.ID {
		t.Fatalf("e2 device = %v, want %q", e2, c2.ID)
	}

	// Update discovery to remove child_device: entity moves to parent and child device is cleaned up.
	fake.Fire(compTopic, []byte(`{
		"name": "Voltage",
		"unique_id": "uid_child_only",
		"state_topic": "child/voltage",
		"device": {
			"identifiers": ["single_parent"],
			"name": "Single Parent"
		}
	}`), 0, false)
	mq.Settle()

	if e2 := reg.Entities.Get(e2ID); e2 == nil || e2.DeviceID == nil || *e2.DeviceID != p2.ID {
		t.Fatalf("updated e2 device = %v, want %q", e2, p2.ID)
	}
	if reg.Devices.Get(c2.ID) != nil {
		t.Error("old child device was not cleaned up when entity moved to parent")
	}
}

func TestDisabledEntityTrackingAndRemoval(t *testing.T) {
	h, mq, fake, reg := setupSensorDiscoveryTest(t)

	topic1 := "homeassistant/sensor/dis_node/s1/config"
	fake.Fire(topic1, []byte(`{
		"name": "Disabled Sensor",
		"unique_id": "uid_dis_1",
		"state_topic": "dis/s1",
		"enabled_by_default": false,
		"device": {"identifiers": ["dis_dev"], "name": "Disabled Dev"}
	}`), 0, true)
	mq.Settle()

	entID := reg.Entities.GetEntityID("sensor", Domain, "uid_dis_1")
	if entID == "" {
		t.Fatal("disabled sensor not registered in entity registry")
	}
	en := reg.Entities.Get(entID)
	if !en.Disabled() {
		t.Fatal("expected sensor to be disabled")
	}
	if h.States.Get(entID) != nil {
		t.Fatal("disabled sensor should not have a state")
	}
	dev := reg.Devices.GetDeviceByIdentifier([2]string{Domain, "dis_dev"}, "mqtt_entry_1")
	if dev == nil {
		t.Fatal("device for disabled sensor not created")
	}

	// Duplicate unique_id from another topic must be ignored.
	fake.Fire("homeassistant/sensor/other_node/s2/config", []byte(`{
		"name": "Steal Sensor",
		"unique_id": "uid_dis_1",
		"state_topic": "dis/s2"
	}`), 0, true)
	mq.Settle()
	if h.States.Get(entID) != nil {
		t.Fatal("duplicate unique_id should not have loaded disabled sensor")
	}

	// Empty payload on a different topic with same hash is ignored (only topic1 matches).
	fake.Fire("homeassistant/sensor/dis_node/s1/config", []byte(""), 0, false)
	mq.Settle()

	if reg.Entities.GetEntityID("sensor", Domain, "uid_dis_1") != "" {
		t.Error("disabled entity was not removed by empty discovery payload")
	}
	if reg.Devices.Get(dev.ID) != nil {
		t.Error("device was not cleaned up after removing its only disabled entity")
	}

	// Device-based discovery with a disabled component: empty device payload removes it.
	devTopic := "homeassistant/device/dis_hub/config"
	fake.Fire(devTopic, []byte(`{
		"dev": {"ids": ["dis_hub_dev"], "name": "Dis Hub"},
		"o": {"name": "testapp"},
		"cmps": {
			"diag": {
				"p": "sensor",
				"unique_id": "uid_dis_hub_diag",
				"state_topic": "dis_hub/diag",
				"enabled_by_default": false
			}
		}
	}`), 0, true)
	mq.Settle()

	if reg.Entities.GetEntityID("sensor", Domain, "uid_dis_hub_diag") == "" {
		t.Fatal("device-discovered disabled entity not registered")
	}
	hubDev := reg.Devices.GetDeviceByIdentifier([2]string{Domain, "dis_hub_dev"}, "mqtt_entry_1")
	if hubDev == nil {
		t.Fatal("device-discovered hub device not created")
	}

	fake.Fire(devTopic, []byte(""), 0, false)
	mq.Settle()

	if reg.Entities.GetEntityID("sensor", Domain, "uid_dis_hub_diag") != "" {
		t.Error("device-discovered disabled entity was not removed by empty device payload")
	}
	if reg.Devices.Get(hubDev.ID) != nil {
		t.Error("device-discovered hub device was not cleaned up")
	}
}

func TestDeletedEntityRestoreReenableAndUnhide(t *testing.T) {
	h, mq, fake, reg := setupSensorDiscoveryTest(t)

	topic := "homeassistant/sensor/rest_node/s1/config"
	// 1. Discover disabled + hidden by integration, then remove it to create a tombstone.
	fake.Fire(topic, []byte(`{
		"name": "Restore Sensor",
		"unique_id": "uid_rest_1",
		"state_topic": "rest/s1",
		"enabled_by_default": false,
		"visible_by_default": false
	}`), 0, true)
	mq.Settle()

	entID := reg.Entities.GetEntityID("sensor", Domain, "uid_rest_1")
	if entID == "" {
		t.Fatal("sensor not registered")
	}
	en := reg.Entities.Get(entID)
	if !en.Disabled() || en.HiddenBy == nil || *en.HiddenBy != registry.EntityHiddenIntegration {
		t.Fatalf("unexpected initial flags: disabled=%v hiddenBy=%v", en.Disabled(), en.HiddenBy)
	}
	// Remove via empty discovery payload (creates deleted tombstone).
	fake.Fire(topic, []byte(""), 0, false)
	mq.Settle()
	if reg.Entities.GetDeleted("sensor", Domain, "uid_rest_1") == nil {
		t.Fatal("expected deleted tombstone")
	}

	// Re-discover with enabled_by_default=true and visible_by_default=true -> re-enabled & unhidden.
	fake.Fire(topic, []byte(`{
		"name": "Restore Sensor",
		"unique_id": "uid_rest_1",
		"state_topic": "rest/s1",
		"enabled_by_default": true,
		"visible_by_default": true
	}`), 0, false)
	mq.Settle()

	en = reg.Entities.Get(entID)
	if en == nil {
		t.Fatal("restored sensor missing from registry")
	}
	if en.Disabled() {
		t.Fatalf("restored sensor still disabled: %v", en.DisabledBy)
	}
	if en.HiddenBy != nil {
		t.Fatalf("restored sensor still hidden: %q", *en.HiddenBy)
	}
	if h.States.Get(entID) == nil {
		t.Fatal("restored sensor not loaded into state machine")
	}

	// 2. Hide by user, remove, and re-discover with visible_by_default=true -> remains user-hidden.
	userHidden := registry.EntityHiddenUser
	if _, err := reg.Entities.UpdateEntity(entID, registry.EntityUpdate{HiddenBy: registry.Set(&userHidden)}); err != nil {
		t.Fatal(err)
	}
	fake.Fire(topic, []byte(""), 0, false)
	mq.Settle()

	fake.Fire(topic, []byte(`{
		"name": "Restore Sensor",
		"unique_id": "uid_rest_1",
		"state_topic": "rest/s1",
		"enabled_by_default": true,
		"visible_by_default": true
	}`), 0, false)
	mq.Settle()

	en = reg.Entities.Get(entID)
	if en == nil || en.HiddenBy == nil || *en.HiddenBy != registry.EntityHiddenUser {
		t.Fatalf("user-hidden flag not preserved on restore: %v", en)
	}
}

func TestMQTT2026122Fixes(t *testing.T) {
	t.Run("keep device while disabled entity remains", func(t *testing.T) {
		_, mq, fake, reg := setupSensorDiscoveryTest(t)

		enabledTopic := "homeassistant/sensor/keep_dev/en/config"
		disabledTopic := "homeassistant/sensor/keep_dev/dis/config"
		fake.Fire(enabledTopic, []byte(`{
			"name": "Enabled Sensor",
			"unique_id": "uid_keep_en",
			"state_topic": "keep/en",
			"device": {"identifiers": ["keep_dev_1"], "name": "Keep Dev"}
		}`), 0, true)
		fake.Fire(disabledTopic, []byte(`{
			"name": "Disabled Sensor",
			"unique_id": "uid_keep_dis",
			"state_topic": "keep/dis",
			"enabled_by_default": false,
			"device": {"identifiers": ["keep_dev_1"], "name": "Keep Dev"}
		}`), 0, true)
		mq.Settle()

		dev := reg.Devices.GetDeviceByIdentifier([2]string{Domain, "keep_dev_1"}, "mqtt_entry_1")
		if dev == nil {
			t.Fatal("device not created")
		}

		// Removing the only enabled entity must keep the device while the disabled entity exists.
		fake.Fire(enabledTopic, []byte(""), 0, false)
		mq.Settle()
		if reg.Devices.Get(dev.ID) == nil {
			t.Fatal("device was removed even though it still has a disabled entity")
		}

		// Removing the disabled entity cleans up the device.
		fake.Fire(disabledTopic, []byte(""), 0, false)
		mq.Settle()
		if reg.Devices.Get(dev.ID) != nil {
			t.Fatal("device was not removed after its last disabled entity was removed")
		}
	})

	t.Run("untrack disabled entity deleted from registry", func(t *testing.T) {
		_, mq, fake, reg := setupSensorDiscoveryTest(t)

		topic1 := "homeassistant/sensor/del_dis/s1/config"
		fake.Fire(topic1, []byte(`{
			"name": "Disabled Sensor",
			"unique_id": "uid_del_dis",
			"state_topic": "del/s1",
			"enabled_by_default": false
		}`), 0, true)
		mq.Settle()

		entID := reg.Entities.GetEntityID("sensor", Domain, "uid_del_dis")
		if entID == "" {
			t.Fatal("disabled sensor not registered")
		}
		h := discoveryHash{"sensor", "del_dis s1"}
		if mq.disc.getDisabled(h) == nil {
			t.Fatal("expected disabled sensor to be tracked")
		}

		reg.Entities.Remove(entID)
		mq.Settle()

		if mq.disc.getDisabled(h) != nil {
			t.Fatal("deleted disabled entity is still tracked in discovery.disabled")
		}
	})

	t.Run("device discovery does not skip remaining components after queued update", func(t *testing.T) {
		_, mq, fake, reg := setupSensorDiscoveryTest(t)

		// Simulate an in-flight update for component c1 so c1 gets queued.
		mq.disc.mu.Lock()
		mq.disc.pending[discoveryHash{"sensor", "dev_q c1"}] = nil
		mq.disc.mu.Unlock()

		fake.Fire("homeassistant/device/dev_q/config", []byte(`{
			"dev": {"ids": ["dev_q_1"], "name": "Queued Dev"},
			"o": {"name": "testapp"},
			"cmps": {
				"c1": {"p": "sensor", "name": "C1", "unique_id": "uid_q_1", "state_topic": "q/1"},
				"c2": {"p": "sensor", "name": "C2", "unique_id": "uid_q_2", "state_topic": "q/2"}
			}
		}`), 0, true)
		mq.Settle()

		if reg.Entities.GetEntityID("sensor", Domain, "uid_q_2") == "" {
			t.Fatal("component c2 was skipped after c1 update was queued")
		}
	})

	t.Run("debug discovery payload unchanged when update is rejected", func(t *testing.T) {
		_, mq, fake, reg := setupSensorDiscoveryTest(t)

		topic := "homeassistant/sensor/dbg_rej/s1/config"
		fake.Fire(topic, []byte(`{
			"name": "Good Sensor",
			"unique_id": "uid_dbg_rej",
			"state_topic": "dbg/good"
		}`), 0, true)
		mq.Settle()

		entID := reg.Entities.GetEntityID("sensor", Domain, "uid_dbg_rej")
		if entID == "" {
			t.Fatal("sensor not registered")
		}

		// Invalid schema update (missing required state_topic) must be rejected without
		// overwriting debug_info's stored discovery payload.
		fake.Fire(topic, []byte(`{
			"name": "Bad Sensor",
			"unique_id": "uid_dbg_rej"
		}`), 0, true)
		mq.Settle()

		mq.debug.mu.Lock()
		info := mq.debug.entities[entID]
		var gotName string
		if info != nil {
			if d, ok := info.discoveryPayload.(*pyval.Dict); ok {
				gotName = d.Str("name")
			}
		}
		mq.debug.mu.Unlock()
		if gotName != "Good Sensor" {
			t.Fatalf("debug discovery payload name = %q, want %q", gotName, "Good Sensor")
		}
	})

	t.Run("removed disabled entity unsubscribes registry hook", func(t *testing.T) {
		_, mq, fake, reg := setupSensorDiscoveryTest(t)

		topic := "homeassistant/sensor/rm_hook/s1/config"
		fake.Fire(topic, []byte(`{
			"name": "Disabled Hook Sensor",
			"unique_id": "uid_rm_hook",
			"state_topic": "rm/hook",
			"enabled_by_default": false
		}`), 0, true)
		mq.Settle()

		entID := reg.Entities.GetEntityID("sensor", Domain, "uid_rm_hook")
		if entID == "" {
			t.Fatal("disabled sensor not registered")
		}
		h := discoveryHash{"sensor", "rm_hook s1"}
		mq.disc.mu.Lock()
		_, hasHook := mq.disc.registryHooks[h]
		mq.disc.mu.Unlock()
		if !hasHook {
			t.Fatal("expected registry hook to be registered for disabled discovered entity")
		}

		reg.Entities.Remove(entID)
		mq.Settle()

		mq.disc.mu.Lock()
		_, stillHasHook := mq.disc.registryHooks[h]
		mq.disc.mu.Unlock()
		if stillHasHook {
			t.Fatal("expected registry hook to be unsubscribed after entity removal")
		}
	})
}
