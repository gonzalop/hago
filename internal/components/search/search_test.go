package search

import (
	"log/slog"
	"slices"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type fakeEntries map[string]*registry.ConfigEntry

func (f fakeEntries) Get(id string) *registry.ConfigEntry { return f[id] }

func TestSearchRelatedDeviceAndEntity(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{
		ConfigEntries: fakeEntries{"entry-1": {EntryID: "entry-1", Domain: "sun"}},
	})

	floor, err := reg.Floors.Create("First Floor", registry.FloorCreate{})
	if err != nil {
		t.Fatal(err)
	}
	area, err := reg.Areas.Create("Living Room", registry.AreaCreate{FloorID: &floor.FloorID})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := reg.Devices.GetOrCreate("entry-1", registry.DeviceInfo{
		Identifiers: [][2]string{{"sun", "entry-1"}},
		Name:        registry.Set(new("Sun")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Devices.UpdateDevice(dev.ID, registry.DeviceUpdate{AreaID: registry.Set(&area.ID)}); err != nil {
		t.Fatal(err)
	}
	ent, err := reg.Entities.GetOrCreate("sensor", "sun", "entry-1-next_rising", registry.EntityCreate{
		DeviceID:      registry.Set(&dev.ID),
		ConfigEntryID: registry.Set(new("entry-1")),
	})
	if err != nil {
		t.Fatal(err)
	}

	s := &searcher{reg: reg, results: map[string]map[string]struct{}{}}
	res := s.search("device", dev.ID)

	if _, ok := res.GetStr("device"); ok {
		t.Errorf("queried device should not appear in results: %v", res)
	}
	for _, want := range []struct{ key, val string }{
		{"area", area.ID},
		{"floor", floor.FloorID},
		{"config_entry", "entry-1"},
		{"entity", ent.EntityID},
	} {
		v, ok := res.GetStr(want.key)
		if !ok {
			t.Errorf("missing %q in %v", want.key, res)
			continue
		}
		l := v.(*pyval.List)
		if len(l.Items) != 1 || pyval.Str(l.Items[0]) != want.val {
			t.Errorf("%s = %v, want [%q]", want.key, l, want.val)
		}
	}
}

type fakeRefs struct {
	entities   map[string][]string
	devices    map[string][]string
	areas      map[string][]string
	floors     map[string][]string
	labels     map[string][]string
	blueprints map[string]string
}

func (f fakeRefs) EntitiesIn(id string) []string { return f.entities[id] }
func (f fakeRefs) DevicesIn(id string) []string  { return f.devices[id] }
func (f fakeRefs) AreasIn(id string) []string    { return f.areas[id] }
func (f fakeRefs) FloorsIn(id string) []string   { return f.floors[id] }
func (f fakeRefs) LabelsIn(id string) []string   { return f.labels[id] }
func (f fakeRefs) BlueprintIn(id string) string  { return f.blueprints[id] }
func (f fakeRefs) WithEntity(id string) []string { return reverseLookup(f.entities, id) }
func (f fakeRefs) WithDevice(id string) []string { return reverseLookup(f.devices, id) }
func (f fakeRefs) WithArea(id string) []string   { return reverseLookup(f.areas, id) }
func (f fakeRefs) WithFloor(id string) []string  { return reverseLookup(f.floors, id) }
func (f fakeRefs) WithLabel(id string) []string  { return reverseLookup(f.labels, id) }
func (f fakeRefs) WithBlueprint(p string) []string {
	var out []string
	for k, v := range f.blueprints {
		if v == p {
			out = append(out, k)
		}
	}
	return out
}

func reverseLookup(m map[string][]string, target string) []string {
	var out []string
	for owner, ids := range m {
		if slices.Contains(ids, target) {
			out = append(out, owner)
		}
	}
	return out
}

type fakeMembers map[string][]string

func (f fakeMembers) EntitiesIn(id string) []string { return f[id] }
func (f fakeMembers) WithEntity(id string) []string { return reverseLookup(f, id) }

func gotStrings(d *pyval.Dict, key string) []string {
	v, ok := d.GetStr(key)
	if !ok {
		return nil
	}
	l := v.(*pyval.List)
	out := make([]string, len(l.Items))
	for i, x := range l.Items {
		out[i] = pyval.Str(x)
	}
	return out
}

func TestSearchRelatedAutomationsScriptsScenes(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{
		ConfigEntries: fakeEntries{"entry-1": {EntryID: "entry-1", Domain: "hue"}},
	})
	floor, _ := reg.Floors.Create("Upstairs", registry.FloorCreate{})
	area, _ := reg.Areas.Create("Bedroom", registry.AreaCreate{FloorID: &floor.FloorID})
	dev, _ := reg.Devices.GetOrCreate("entry-1", registry.DeviceInfo{
		Identifiers: [][2]string{{"hue", "lamp-1"}},
	})
	_, _ = reg.Devices.UpdateDevice(dev.ID, registry.DeviceUpdate{AreaID: registry.Set(&area.ID)})
	lamp, _ := reg.Entities.GetOrCreate("light", "hue", "lamp-1", registry.EntityCreate{
		DeviceID:      registry.Set(&dev.ID),
		ConfigEntryID: registry.Set(new("entry-1")),
	})

	autos := fakeRefs{
		entities: map[string][]string{
			"automation.bedtime": {lamp.EntityID, "script.dim_all", "scene.night", "group.all_lights"},
		},
		devices:    map[string][]string{"automation.bedtime": {dev.ID}},
		areas:      map[string][]string{"automation.bedtime": {area.ID}},
		floors:     map[string][]string{"automation.bedtime": {floor.FloorID}},
		labels:     map[string][]string{"automation.bedtime": {"lbl_night"}},
		blueprints: map[string]string{"automation.bedtime": "motion_light.yaml"},
	}
	scripts := fakeRefs{
		// Cycle script.dim_all -> script.sub -> script.dim_all must terminate.
		entities: map[string][]string{
			"script.dim_all": {"script.sub", "light.hall"},
			"script.sub":     {"script.dim_all"},
		},
		blueprints: map[string]string{"script.dim_all": "dim.yaml"},
	}
	scenes := fakeMembers{"scene.night": {lamp.EntityID, "light.porch"}}
	groups := fakeMembers{"group.all_lights": {"light.kitchen"}}
	persons := fakeMembers{"person.alice": {"device_tracker.alice_phone"}}

	run := func(typ, id string) *pyval.Dict {
		s := &searcher{
			reg:         reg,
			automations: autos,
			scripts:     scripts,
			scenes:      scenes,
			groups:      groups,
			persons:     persons,
			results:     map[string]map[string]struct{}{},
			seenScripts: map[string]bool{},
		}
		return s.search(typ, id)
	}

	// Searching an automation unwraps scenes, groups, and nested scripts.
	res := run("automation", "automation.bedtime")
	if got := gotStrings(res, "automation_blueprint"); len(got) != 1 || got[0] != "motion_light.yaml" {
		t.Errorf("automation_blueprint = %v, want [motion_light.yaml]", got)
	}
	if got := gotStrings(res, "script"); len(got) != 2 || got[0] != "script.dim_all" || got[1] != "script.sub" {
		t.Errorf("script = %v, want [script.dim_all script.sub]", got)
	}
	if got := gotStrings(res, "scene"); len(got) != 1 || got[0] != "scene.night" {
		t.Errorf("scene = %v, want [scene.night]", got)
	}
	if got := gotStrings(res, "group"); len(got) != 1 || got[0] != "group.all_lights" {
		t.Errorf("group = %v, want [group.all_lights]", got)
	}
	ents := gotStrings(res, "entity")
	for _, want := range []string{lamp.EntityID, "light.hall", "light.porch", "light.kitchen"} {
		found := slices.Contains(ents, want)
		if !found {
			t.Errorf("entity = %v, missing %q", ents, want)
		}
	}

	// Reverse lookup: searching by entity finds automation and scene.
	res = run("entity", lamp.EntityID)
	if got := gotStrings(res, "automation"); len(got) != 1 || got[0] != "automation.bedtime" {
		t.Errorf("entity->automation = %v, want [automation.bedtime]", got)
	}
	if got := gotStrings(res, "scene"); len(got) != 1 || got[0] != "scene.night" {
		t.Errorf("entity->scene = %v, want [scene.night]", got)
	}

	// Blueprint reverse lookup.
	res = run("automation_blueprint", "motion_light.yaml")
	if got := gotStrings(res, "automation"); len(got) != 1 || got[0] != "automation.bedtime" {
		t.Errorf("blueprint->automation = %v, want [automation.bedtime]", got)
	}
	res = run("script_blueprint", "dim.yaml")
	if got := gotStrings(res, "script"); len(got) != 1 || got[0] != "script.dim_all" {
		t.Errorf("script_blueprint->script = %v, want [script.dim_all]", got)
	}

	// Scene, group, and person searches.
	res = run("scene", "scene.night")
	if got := gotStrings(res, "automation"); len(got) != 1 || got[0] != "automation.bedtime" {
		t.Errorf("scene->automation = %v, want [automation.bedtime]", got)
	}
	res = run("person", "person.alice")
	if got := gotStrings(res, "entity"); len(got) != 1 || got[0] != "device_tracker.alice_phone" {
		t.Errorf("person->entity = %v, want [device_tracker.alice_phone]", got)
	}
}
