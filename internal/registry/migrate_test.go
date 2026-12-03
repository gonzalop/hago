package registry

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/storage"
)

func writeStoreFile(t *testing.T, dir, key, content string) {
	t.Helper()
	p := filepath.Join(dir, storage.Dir, key)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

type fakeEntryLookup map[string]*ConfigEntry

func (f fakeEntryLookup) Get(id string) *ConfigEntry { return f[id] }

func TestRegistryMigrations(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})

	// Area 1.1 -> 1.9 (adds defaults + sorts by name)
	writeStoreFile(t, dir, AreaStorageKey, `{"version":1,"minor_version":1,"key":"core.area_registry","data":{"areas":[{"id":"z","name":"Zebra"},{"id":"a","name":"alpha"}]}}`)
	// Floor 1.1 -> 1.3 (adds timestamps + sorts by -level, name)
	writeStoreFile(t, dir, FloorStorageKey, `{"version":1,"minor_version":1,"key":"core.floor_registry","data":{"floors":[{"floor_id":"g","name":"Ground","level":0,"icon":null,"aliases":[]},{"floor_id":"u","name":"Upstairs","level":1,"icon":null,"aliases":[]},{"floor_id":"n","name":"None","level":null,"icon":null,"aliases":[]}]}}`)
	// Label 1.1 -> 1.2
	writeStoreFile(t, dir, LabelStorageKey, `{"version":1,"minor_version":1,"key":"core.label_registry","data":{"labels":[{"label_id":"l1","name":"L1","icon":null,"color":null,"description":null}]}}`)
	// Category 1.1 -> 1.2
	writeStoreFile(t, dir, CategoryStorageKey, `{"version":1,"minor_version":1,"key":"core.category_registry","data":{"categories":{"automation":[{"category_id":"c1","name":"C1","icon":null}]}}}`)
	// Issue 1.1 -> 1.4
	writeStoreFile(t, dir, IssueStorageKey, `{"version":1,"minor_version":1,"key":"core.issue_registry","data":{"issues":[{"domain":"test","issue_id":"i1","created":"2024-01-01T00:00:00+00:00","dismissed_version":null}]}}`)
	// Device 1.8 -> 3.4: single-entry device, composite device split across 2 entries (one disabled), MAC normalization, and self via_device_id
	writeStoreFile(t, dir, DeviceStorageKey, `{
		"version":1,"minor_version":8,"key":"core.device_registry",
		"data":{
			"devices":[
				{
					"id":"dev_single","config_entries":["e1"],"connections":[["mac","AA-BB-CC-DD-EE-FF"]],"identifiers":[["d","1"]],
					"manufacturer":"M","model":"X","model_id":null,"name":"Kitchen Lamp","name_by_user":null,"sw_version":null,"hw_version":null,"serial_number":null,
					"area_id":null,"configuration_url":null,"disabled_by":null,"entry_type":null,"via_device_id":"dev_single","labels":[],"primary_config_entry":"e1",
					"created_at":"1970-01-01T00:00:00+00:00","modified_at":"1970-01-01T00:00:00+00:00"
				},
				{
					"id":"dev_comp","config_entries":["e1","e2"],"connections":[],"identifiers":[["d","comp"]],
					"manufacturer":"M","model":"C","model_id":null,"name":"Hub","name_by_user":null,"sw_version":null,"hw_version":null,"serial_number":null,
					"area_id":null,"configuration_url":null,"disabled_by":"config_entry","entry_type":null,"via_device_id":null,"labels":[],"primary_config_entry":"e1",
					"created_at":"1970-01-01T00:00:00+00:00","modified_at":"1970-01-01T00:00:00+00:00"
				}
			],
			"deleted_devices":[]
		}
	}`)
	// Entity 1.19 -> 1.24: strips device name prefix "Kitchen Lamp" from "Kitchen Lamp brightness"
	writeStoreFile(t, dir, EntityStorageKey, `{
		"version":1,"minor_version":19,"key":"core.entity_registry",
		"data":{
			"entities":[{
				"id":"ent1","entity_id":"light.kitchen_lamp","platform":"demo","unique_id":"u1",
				"config_entry_id":"e1","config_subentry_id":null,"device_id":"dev_single","area_id":null,
				"capabilities":{},"categories":{},"device_class":null,"original_device_class":null,
				"disabled_by":null,"entity_category":null,"has_entity_name":false,"hidden_by":null,
				"icon":null,"original_icon":null,"labels":[],"aliases":[],
				"name":"Kitchen Lamp brightness","original_name":"Brightness","options":{},
				"previous_unique_id":null,"suggested_object_id":null,"supported_features":0,
				"translation_key":null,"unit_of_measurement":null,
				"created_at":"1970-01-01T00:00:00+00:00","modified_at":"1970-01-01T00:00:00+00:00"
			}],
			"deleted_entities":[]
		}
	}`)

	disabledByUser := "user"
	reg := New(h, Options{
		HAVersion: compat.PinnedVersion,
		ConfigEntries: fakeEntryLookup{
			"e1": {EntryID: "e1", Domain: "demo"},
			"e2": {EntryID: "e2", Domain: "other", DisabledBy: &disabledByUser},
		},
	})
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}

	// Areas sorted alphabetically
	areas := reg.Areas.List()
	if len(areas) != 2 || areas[0].Name != "alpha" || areas[1].Name != "Zebra" {
		t.Fatalf("areas = %+v", areas)
	}
	// Floors sorted by -level then name (Upstairs 1, Ground 0, None nil)
	floors := reg.Floors.List()
	if len(floors) != 3 || floors[0].Name != "Upstairs" || floors[1].Name != "Ground" || floors[2].Name != "None" {
		t.Fatalf("floors = %+v", floors)
	}
	// Device: self via_device_id cleared, MAC normalized, composite split into 2 with disabled_by reconciled
	single := reg.Devices.Get("dev_single")
	if single == nil {
		t.Fatal("dev_single missing")
	}
	if single.ViaDeviceID != nil {
		t.Errorf("self via_device_id not cleared: %v", *single.ViaDeviceID)
	}
	if len(single.Connections) != 1 || single.Connections[0][1] != "aa:bb:cc:dd:ee:ff" {
		t.Errorf("connections not normalized: %+v", single.Connections)
	}
	allDevs := reg.Devices.List()
	if len(allDevs) != 3 {
		t.Fatalf("expected 3 devices after composite split, got %d", len(allDevs))
	}
	for _, d := range allDevs {
		if d.CompositeDeviceID != nil && *d.CompositeDeviceID == "dev_comp" {
			if d.ConfigEntryID == "e1" && d.DisabledBy != nil {
				t.Errorf("split for enabled e1 should have disabled_by=nil, got %v", *d.DisabledBy)
			}
			if d.ConfigEntryID == "e2" && (d.DisabledBy == nil || *d.DisabledBy != "config_entry") {
				t.Errorf("split for disabled e2 should keep disabled_by=config_entry, got %v", d.DisabledBy)
			}
		}
	}
	// Entity: prefix "Kitchen Lamp" stripped from "Kitchen Lamp brightness" -> "Brightness"
	ent := reg.Entities.Get("light.kitchen_lamp")
	if ent == nil {
		t.Fatal("entity missing")
	}
	if ent.Name == nil || *ent.Name != "Brightness" {
		t.Errorf("entity name = %v, want Brightness", ent.Name)
	}
}

func TestMigrateDevicesViaDeviceRemapAndDeletedSplit(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	writeStoreFile(t, dir, DeviceStorageKey, `{
		"version":1,"minor_version":8,"key":"core.device_registry",
		"data":{
			"devices":[
				{
					"id":"comp_hub","config_entries":["e1","e2"],"connections":[],"identifiers":[["d","hub"]],
					"manufacturer":"M","model":"Hub","model_id":null,"name":"Hub","name_by_user":null,"sw_version":null,"hw_version":null,"serial_number":null,
					"area_id":null,"configuration_url":null,"disabled_by":null,"entry_type":null,"via_device_id":null,"labels":[],"primary_config_entry":"e1",
					"created_at":"1970-01-01T00:00:00+00:00","modified_at":"1970-01-01T00:00:00+00:00"
				},
				{
					"id":"child_same_entry","config_entries":["e2"],"connections":[],"identifiers":[["d","c1"]],
					"manufacturer":"M","model":"C1","model_id":null,"name":"C1","name_by_user":null,"sw_version":null,"hw_version":null,"serial_number":null,
					"area_id":null,"configuration_url":null,"disabled_by":null,"entry_type":null,"via_device_id":"comp_hub","labels":[],"primary_config_entry":"e2",
					"created_at":"1970-01-01T00:00:00+00:00","modified_at":"1970-01-01T00:00:00+00:00"
				},
				{
					"id":"child_dangling","config_entries":["e1"],"connections":[],"identifiers":[["d","c2"]],
					"manufacturer":"M","model":"C2","model_id":null,"name":"C2","name_by_user":null,"sw_version":null,"hw_version":null,"serial_number":null,
					"area_id":null,"configuration_url":null,"disabled_by":null,"entry_type":null,"via_device_id":"nonexistent","labels":[],"primary_config_entry":"e1",
					"created_at":"1970-01-01T00:00:00+00:00","modified_at":"1970-01-01T00:00:00+00:00"
				}
			],
			"deleted_devices":[
				{
					"id":"del_comp","config_entries":["e1","e2"],"connections":[],"identifiers":[["d","old"]],
					"orphaned_timestamp":null,"created_at":"1970-01-01T00:00:00+00:00","modified_at":"1970-01-01T00:00:00+00:00"
				}
			]
		}
	}`)
	reg := New(h, Options{
		HAVersion: compat.PinnedVersion,
		ConfigEntries: fakeEntryLookup{
			"e1": {EntryID: "e1", Domain: "dom_a"},
			"e2": {EntryID: "e2", Domain: "dom_b"},
		},
	})
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	var e2HubID string
	for _, d := range reg.Devices.List() {
		if d.CompositeDeviceID != nil && *d.CompositeDeviceID == "comp_hub" && d.ConfigEntryID == "e2" {
			e2HubID = d.ID
		}
	}
	if e2HubID == "" {
		t.Fatal("missing split hub for e2")
	}
	c1 := reg.Devices.Get("child_same_entry")
	if c1 == nil || c1.ViaDeviceID == nil || *c1.ViaDeviceID != e2HubID {
		t.Fatalf("child_same_entry via_device_id = %v, want %s", c1.ViaDeviceID, e2HubID)
	}
	c2 := reg.Devices.Get("child_dangling")
	if c2 == nil || c2.ViaDeviceID != nil {
		t.Fatalf("child_dangling via_device_id = %v, want nil", c2.ViaDeviceID)
	}
	deleted := reg.Devices.ListDeleted()
	if len(deleted) != 2 {
		t.Fatalf("expected 2 split deleted_devices, got %d", len(deleted))
	}
}

func TestMigrateEntitiesV1_21AndCompatName(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	writeStoreFile(t, dir, DeviceStorageKey, `{
		"version":1,"minor_version":8,"key":"core.device_registry",
		"data":{
			"devices":[{
				"id":"dev1","config_entries":["e1"],"connections":[],"identifiers":[["d","1"]],
				"manufacturer":"M","model":"X","model_id":null,"name":"Lamp","name_by_user":null,"sw_version":null,"hw_version":null,"serial_number":null,
				"area_id":null,"configuration_url":null,"disabled_by":null,"entry_type":null,"via_device_id":null,"labels":[],"primary_config_entry":"e1",
				"created_at":"1970-01-01T00:00:00+00:00","modified_at":"1970-01-01T00:00:00+00:00"
			}],
			"deleted_devices":[]
		}
	}`)
	// v1.21 -> v1.24:
	// - ent1 has name_v2 != name -> becomes "Lamp Desk", then area_id!=nil keeps compat_name="Lamp Desk" and sets aliases_v2[0]="Lamp Desk" for exposed conversation entity.
	writeStoreFile(t, dir, EntityStorageKey, `{
		"version":1,"minor_version":21,"key":"core.entity_registry",
		"data":{
			"entities":[{
				"id":"ent1","entity_id":"light.lamp_desk","platform":"demo","unique_id":"u1",
				"config_entry_id":"e1","config_subentry_id":null,"device_id":"dev1","area_id":"area1",
				"capabilities":{},"categories":{},"device_class":null,"original_device_class":null,
				"disabled_by":null,"entity_category":null,"has_entity_name":false,"hidden_by":null,
				"icon":null,"original_icon":null,"labels":[],"aliases":["My Lamp"],
				"name":"Old Name","name_v2":"Desk","original_name":"Desk",
				"options":{"conversation":{"should_expose":true}},
				"previous_unique_id":null,"suggested_object_id":null,"supported_features":0,
				"translation_key":null,"unit_of_measurement":null,
				"created_at":"1970-01-01T00:00:00+00:00","modified_at":"1970-01-01T00:00:00+00:00"
			}],
			"deleted_entities":[]
		}
	}`)
	reg := New(h, Options{
		HAVersion:     compat.PinnedVersion,
		ConfigEntries: fakeEntryLookup{"e1": {EntryID: "e1", Domain: "demo"}},
	})
	if err := reg.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	ent := reg.Entities.Get("light.lamp_desk")
	if ent == nil {
		t.Fatal("entity missing")
	}
	if ent.Name == nil || *ent.Name != "Lamp Desk" {
		t.Errorf("ent.Name = %v, want Lamp Desk", ent.Name)
	}
	if ent.CompatName == nil || *ent.CompatName != "Lamp Desk" {
		t.Errorf("ent.CompatName = %v, want Lamp Desk", ent.CompatName)
	}
	if len(ent.Aliases) == 0 || ent.Aliases[0] == nil || *ent.Aliases[0] != "Lamp Desk" {
		t.Errorf("ent.Aliases = %v, want first alias 'Lamp Desk'", ent.Aliases)
	}
}
