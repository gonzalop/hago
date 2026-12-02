package deviceautomation

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
)

func TestCompositeDeviceResolution(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Pre-populate core.device_registry with two split devices sharing
	// composite_device_id "comp_1".
	devRegJSON := `{
		"version": 3,
		"minor_version": 4,
		"key": "core.device_registry",
		"data": {
			"devices": [
				{
					"id": "split_sw",
					"area_id": null,
					"config_entry_id": "ce_sw",
					"config_subentry_id": null,
					"configuration_url": null,
					"connections": [],
					"created_at": "2026-01-01T00:00:00+00:00",
					"disabled_by": null,
					"entry_type": null,
					"hw_version": null,
					"identifiers": [["sw_int", "n1"]],
					"labels": [],
					"composite_device_id": "comp_1",
					"composite_primary_config_entry": "ce_sw",
					"split_at": null,
					"manufacturer": null,
					"model": null,
					"model_id": null,
					"modified_at": "2026-01-01T00:00:00+00:00",
					"name_by_user": null,
					"name": "Composite Switch",
					"has_composite_identifiers": false,
					"primary_config_entry": "ce_sw",
					"serial_number": null,
					"sw_version": null,
					"via_device_id": null
				},
				{
					"id": "split_sens",
					"area_id": null,
					"config_entry_id": "ce_sens",
					"config_subentry_id": null,
					"configuration_url": null,
					"connections": [],
					"created_at": "2026-01-01T00:00:00+00:00",
					"disabled_by": null,
					"entry_type": null,
					"hw_version": null,
					"identifiers": [["sens_int", "n1"]],
					"labels": [],
					"composite_device_id": "comp_1",
					"composite_primary_config_entry": "ce_sw",
					"split_at": null,
					"manufacturer": null,
					"model": null,
					"model_id": null,
					"modified_at": "2026-01-01T00:00:00+00:00",
					"name_by_user": null,
					"name": "Composite Sensor",
					"has_composite_identifiers": false,
					"primary_config_entry": "ce_sens",
					"serial_number": null,
					"sw_version": null,
					"via_device_id": null
				}
			],
			"child_devices": [],
			"deleted_devices": []
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, ".storage", "core.device_registry"), []byte(devRegJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	entries := fakeConfigEntries{
		"ce_sw":   {EntryID: "ce_sw", Domain: "switch"},
		"ce_sens": {EntryID: "ce_sens", Domain: "sensor"},
	}
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}

	if got := reg.Devices.ResolveDomain("comp_1", "switch"); got != "split_sw" {
		t.Fatalf("ResolveDomain(switch) = %q, want split_sw", got)
	}
	if got := reg.Devices.ResolveDomain("comp_1", "sensor"); got != "split_sens" {
		t.Fatalf("ResolveDomain(sensor) = %q, want split_sens", got)
	}
	if got := reg.Devices.ResolveDomain("comp_1", "light"); got != "comp_1" {
		t.Fatalf("ResolveDomain(light) = %q, want comp_1", got)
	}
	d, ce := reg.Devices.ForDomain("comp_1", "sensor")
	if d == nil || d.ID != "split_sens" || ce == nil || ce.EntryID != "ce_sens" {
		t.Fatalf("ForDomain(sensor) = (%v, %v), want split_sens/ce_sens", d, ce)
	}
	if got := reg.Devices.SplitIDs("comp_1"); !slices.Equal(got, []string{"split_sw", "split_sens"}) {
		t.Fatalf("SplitIDs = %v, want [split_sw split_sens]", got)
	}

	swID := "split_sw"
	sensID := "split_sens"
	swEnt, err := reg.Entities.GetOrCreate("switch", "sw_int", "s1", registry.EntityCreate{
		SuggestedObjectID: registry.Str("comp_s1"),
		ConfigEntryID:     registry.Str("ce_sw"),
		DeviceID:          registry.Set(&swID),
	})
	if err != nil {
		t.Fatal(err)
	}
	sensEnt, err := reg.Entities.GetOrCreate("sensor", "sens_int", "t1", registry.EntityCreate{
		SuggestedObjectID: registry.Str("comp_temp"),
		ConfigEntryID:     registry.Str("ce_sens"),
		DeviceID:          registry.Set(&sensID),
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = h.States.Set(swEnt.EntityID, "off", nil, core.SetOptions{})
	_ = h.States.Set(sensEnt.EntityID, "20", pyval.DictOf("device_class", "temperature", "unit_of_measurement", "°C"), core.SetOptions{})

	mgr := entity.NewManager(h, reg, entity.Options{})
	tplEnv := template.NewProductionEnv(h, goldenConfig{}, mgr)
	v := cv.New(tplEnv)
	eng := script.NewEngine(h, v, reg.Entities)
	da := &Env{
		Hass:          h,
		Registries:    func() *registry.Registries { return reg },
		ConfigEntries: entries,
		Cond:          eng.Cond,
		Trig:          eng.Trig,
		CV:            func() *cv.V { return v },
	}
	Setup(da, nil)

	// ValidateTrigger with pre-split composite device_id resolves to the
	// domain's split device ID.
	val, err := da.ValidateTrigger(pyval.DictOf(
		"platform", "device",
		"domain", "switch",
		"device_id", "comp_1",
		"entity_id", swEnt.ID,
		"type", "turned_on",
	))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := val.GetStr("device_id"); got != "split_sw" {
		t.Fatalf("validated device_id = %v, want split_sw", got)
	}

	// List against composite device_id returns triggers from both split devices.
	listed, err := da.List("trigger", "comp_1")
	if err != nil {
		t.Fatal(err)
	}
	var domains []string
	for _, it := range listed.Items {
		d, _ := it.(*pyval.Dict).GetStr("domain")
		domains = append(domains, pyval.Str(d))
	}
	if !slices.Contains(domains, "switch") || !slices.Contains(domains, "sensor") {
		t.Fatalf("List composite domains = %v, want switch and sensor", domains)
	}
}

type fakeSidecarProxy struct {
	proxyDevices map[string]bool
	validateDev  string
	callDev      string
	capDev       string
	listDev      string
	callHandled  bool
}

func (f *fakeSidecarProxy) CanProxyDevice(deviceID string) bool {
	return f.proxyDevices[deviceID]
}

func (f *fakeSidecarProxy) ListDeviceAutomations(_ context.Context, _ string, deviceID string) (*pyval.List, bool, error) {
	f.listDev = deviceID
	return pyval.NewList(pyval.DictOf("domain", "sidecar_dom", "device_id", deviceID, "type", "ping")), true, nil
}

func (f *fakeSidecarProxy) DeviceAutomationCapabilities(_ context.Context, _ string, cfg *pyval.Dict) (*pyval.Dict, bool, error) {
	f.capDev = pyval.Str(cfg.Value("device_id"))
	return pyval.DictOf("extra_fields", pyval.NewList()), true, nil
}

func (f *fakeSidecarProxy) ValidateDeviceAction(_ context.Context, cfg *pyval.Dict) (*pyval.Dict, bool, error) {
	f.validateDev = pyval.Str(cfg.Value("device_id"))
	return cfg, true, nil
}

func (f *fakeSidecarProxy) CallDeviceAction(_ context.Context, cfg *pyval.Dict, _ map[string]any, _ *core.Context) (bool, error) {
	f.callDev = pyval.Str(cfg.Value("device_id"))
	return f.callHandled, nil
}

func TestSidecarProxyResolvedDeviceID(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	devRegJSON := `{
		"version": 3, "minor_version": 4, "key": "core.device_registry",
		"data": {
			"devices": [{
				"id": "split_sc", "area_id": null, "config_entry_id": "ce_sc",
				"config_subentry_id": null, "configuration_url": null, "connections": [],
				"created_at": "2026-01-01T00:00:00+00:00", "disabled_by": null, "entry_type": null,
				"hw_version": null, "identifiers": [["sidecar_dom", "d1"]], "labels": [],
				"composite_device_id": "comp_sc", "composite_primary_config_entry": "ce_sc",
				"split_at": null, "manufacturer": null, "model": null, "model_id": null,
				"modified_at": "2026-01-01T00:00:00+00:00", "name_by_user": null,
				"name": "Sidecar Dev", "has_composite_identifiers": false,
				"primary_config_entry": "ce_sc", "serial_number": null,
				"sw_version": null, "via_device_id": null
			}],
			"child_devices": [], "deleted_devices": []
		}
	}`
	if err := os.WriteFile(filepath.Join(dir, ".storage", "core.device_registry"), []byte(devRegJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	entries := fakeConfigEntries{"ce_sc": {EntryID: "ce_sc", Domain: "sidecar_dom"}}
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	sc := &fakeSidecarProxy{
		proxyDevices: map[string]bool{"split_sc": true},
		callHandled:  true,
	}
	da := &Env{
		Hass:          h,
		Registries:    func() *registry.Registries { return reg },
		ConfigEntries: entries,
		Sidecar:       sc,
	}

	rawCfg := pyval.DictOf("domain", "sidecar_dom", "device_id", "comp_sc", "type", "ping")
	out, err := da.ValidateAction(rawCfg)
	if err != nil {
		t.Fatalf("ValidateAction: %v", err)
	}
	if sc.validateDev != "split_sc" || pyval.Str(out.Value("device_id")) != "split_sc" {
		t.Fatalf("ValidateAction resolved = (%q, %v), want split_sc", sc.validateDev, out.Value("device_id"))
	}

	if err := da.CallAction(context.Background(), rawCfg, nil, nil); err != nil {
		t.Fatalf("CallAction: %v", err)
	}
	if sc.callDev != "split_sc" {
		t.Fatalf("CallAction sidecar device_id = %q, want split_sc", sc.callDev)
	}
	if got := pyval.Str(rawCfg.Value("device_id")); got != "comp_sc" {
		t.Fatalf("CallAction mutated caller config device_id = %q", got)
	}

	sc.callHandled = false
	if err := da.CallAction(context.Background(), rawCfg, nil, nil); err == nil {
		t.Fatal("CallAction with disconnected sidecar should fail")
	}

	caps := da.Capabilities("action", rawCfg)
	if sc.capDev != "split_sc" || caps == nil {
		t.Fatalf("Capabilities sidecar device_id = %q, caps = %v", sc.capDev, caps)
	}

	listed, err := da.List("action", "split_sc")
	if err != nil || sc.listDev != "split_sc" || len(listed.Items) != 1 {
		t.Fatalf("List = (%v, %v), listDev = %q", listed, err, sc.listDev)
	}
}
