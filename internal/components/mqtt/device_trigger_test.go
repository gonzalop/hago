package mqtt

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
	"github.com/gonzalop/hago/internal/units"
)

type testTemplateConfig struct{}

func (testTemplateConfig) Location() (float64, float64) { return 0, 0 }
func (testTemplateConfig) Elevation() float64           { return 0 }
func (testTemplateConfig) Units() *units.System         { return units.Metric }
func (testTemplateConfig) TimeZone() string             { return "UTC" }

func setupDeviceTriggerTest(t *testing.T) (*core.Hass, *MQTT, *FakeBroker, *registry.Registries, *configentries.Manager, *trigger.Env) {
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
	am, err := auth.New(h, auth.Options{Lookup: auth.RegistryLookup(reg)})
	if err != nil {
		t.Fatal(err)
	}
	yamlCfg, err := config.Load(dir, h.Log)
	if err != nil {
		t.Fatal(err)
	}
	tpl := template.NewProductionEnv(h, testTemplateConfig{}, mgr)
	eng := script.NewEngine(h, cv.New(tpl), reg.Entities)
	te := eng.Trig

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
	te.Register(Domain, mq.TriggerPlatform())
	if !mq.Setup() {
		t.Fatal("mqtt.Setup failed")
	}
	entries.SetupAll(context.Background())
	h.Start()
	t.Cleanup(func() { h.Stop(context.Background()) })
	entries.Wait()
	mq.Settle()
	return h, mq, fake, reg, entries, te
}

func TestDeviceTriggerLifecycle(t *testing.T) {
	h, mq, fake, reg, entries, te := setupDeviceTriggerTest(t)

	// 1. Discover a device_automation trigger.
	discTopic := "homeassistant/device_automation/btn_node/press_short/config"
	discPayload := `{
		"automation_type": "trigger",
		"topic": "zigbee/btn1/action",
		"payload": "single",
		"type": "button_short_press",
		"subtype": "button_1",
		"device": {"identifiers": ["btn_dev_1"], "name": "Button"}
	}`
	fake.Fire(discTopic, []byte(discPayload), 0, true)
	mq.Settle()

	dev := reg.Devices.GetDeviceByIdentifier([2]string{Domain, "btn_dev_1"}, "mqtt_entry_1")
	if dev == nil {
		t.Fatal("device not created from discovery")
	}
	listed := mq.ListDeviceTriggers(dev.ID)
	if len(listed) != 1 {
		t.Fatalf("ListDeviceTriggers len = %d, want 1", len(listed))
	}
	if typ, _ := listed[0].GetStr("type"); typ != "button_short_press" {
		t.Fatalf("type = %v, want button_short_press", typ)
	}
	if sub, _ := listed[0].GetStr("subtype"); sub != "button_1" {
		t.Fatalf("subtype = %v, want button_1", sub)
	}

	// 2. Attach and fire trigger via MQTT message.
	var fired []*pyval.Dict
	trigCfg := pyval.DictOf(
		"platform", "device",
		"domain", Domain,
		"device_id", dev.ID,
		"type", "button_short_press",
		"subtype", "button_1",
		"discovery_id", "btn_node press_short",
	)
	unsub, err := mq.AttachDeviceTrigger(te, trigCfg, func(vars *pyval.Dict, _ *core.Context) {
		if tv, ok := vars.GetStr("trigger"); ok {
			if td, ok := tv.(*pyval.Dict); ok {
				fired = append(fired, td)
			}
		}
	}, &trigger.Info{Data: pyval.DictOf("id", "dt1"), PlatformType: "device"})
	if err != nil {
		t.Fatal(err)
	}
	defer unsub()

	fake.Fire("zigbee/btn1/action", []byte("double"), 0, false)
	h.BlockTillDone()
	if len(fired) != 0 {
		t.Fatalf("fired on non-matching payload: %d", len(fired))
	}

	fake.Fire("zigbee/btn1/action", []byte("single"), 0, false)
	h.BlockTillDone()
	if len(fired) != 1 {
		t.Fatalf("fired = %d, want 1", len(fired))
	}
	if p, _ := fired[0].GetStr("platform"); p != "mqtt" {
		t.Fatalf("trigger.platform = %v, want mqtt", p)
	}

	// 3. Update discovery topic -> attached trigger re-subscribes to the new topic.
	updPayload := `{
		"automation_type": "trigger",
		"topic": "zigbee/btn1/action_v2",
		"payload": "single",
		"type": "button_short_press",
		"subtype": "button_1",
		"device": {"identifiers": ["btn_dev_1"], "name": "Button"}
	}`
	fake.Fire(discTopic, []byte(updPayload), 0, false)
	mq.Settle()

	fake.Fire("zigbee/btn1/action", []byte("single"), 0, false)
	h.BlockTillDone()
	if len(fired) != 1 {
		t.Fatalf("old topic still fired after update: %d", len(fired))
	}
	fake.Fire("zigbee/btn1/action_v2", []byte("single"), 0, false)
	h.BlockTillDone()
	if len(fired) != 2 {
		t.Fatalf("new topic did not fire after update: %d", len(fired))
	}

	// 4. Empty payload clears the trigger from ListDeviceTriggers and detaches.
	fake.Fire(discTopic, []byte(""), 0, false)
	mq.Settle()
	if got := mq.ListDeviceTriggers(dev.ID); len(got) != 0 {
		t.Fatalf("ListDeviceTriggers after empty clear = %d, want 0", len(got))
	}
	fake.Fire("zigbee/btn1/action_v2", []byte("single"), 0, false)
	h.BlockTillDone()
	if len(fired) != 2 {
		t.Fatalf("detached trigger still fired: %d", len(fired))
	}

	// 5. Re-discover and remove the device -> device triggers removed.
	fake.Fire(discTopic, []byte(discPayload), 0, false)
	mq.Settle()
	if got := mq.ListDeviceTriggers(dev.ID); len(got) != 1 {
		t.Fatalf("ListDeviceTriggers after rediscover = %d, want 1", len(got))
	}
	if err := entries.RemoveConfigEntryDevice(context.Background(), "mqtt_entry_1", dev.ID); err != nil {
		t.Fatal(err)
	}
	if err := reg.Devices.RemoveDevice(dev.ID); err != nil {
		t.Fatal(err)
	}
	h.BlockTillDone()
	if got := mq.ListDeviceTriggers(dev.ID); len(got) != 0 {
		t.Fatalf("ListDeviceTriggers after device removal = %d, want 0", len(got))
	}
}
