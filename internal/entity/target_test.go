package entity

import (
	"encoding/json"
	"os"
	"slices"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// testdata/golden/entity/target.json is recorded by
// tools/golden/target_cases.py; schema.json by entity_schema_cases.py.

type targetGolden struct {
	Fixture struct {
		Floors []string `json:"floors"`
		Labels []string `json:"labels"`
		Areas  []struct {
			Name    string   `json:"name"`
			FloorID *string  `json:"floor_id"`
			Labels  []string `json:"labels"`
		} `json:"areas"`
		Devices []struct {
			Name   string   `json:"name"`
			AreaID *string  `json:"area_id"`
			Labels []string `json:"labels"`
		} `json:"devices"`
		Entities []struct {
			EntityID       string   `json:"entity_id"`
			Device         string   `json:"device"`
			EntityCategory *string  `json:"entity_category"`
			HiddenBy       *string  `json:"hidden_by"`
			DisabledBy     *string  `json:"disabled_by"`
			AreaID         *string  `json:"area_id"`
			Labels         []string `json:"labels"`
		} `json:"entities"`
		States map[string][]string `json:"states"`
	} `json:"fixture"`
	Cases []struct {
		Target              json.RawMessage     `json:"target"`
		ExpandGroup         *bool               `json:"expand_group"`
		PrimaryEntitiesOnly *bool               `json:"primary_entities_only"`
		Result              map[string][]string `json:"result"`
	} `json:"cases"`
}

func TestGoldenTargetExpansion(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/entity/target.json")
	if err != nil {
		t.Fatal(err)
	}
	var g targetGolden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	ce := &registry.ConfigEntry{EntryID: "e1", Domain: "demo"}
	e := newEnv(t, fakeEntries{"e1": ce})
	reg := e.reg
	fx := g.Fixture
	for _, n := range fx.Floors {
		if _, err := reg.Floors.Create(n, registry.FloorCreate{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range fx.Labels {
		if _, err := reg.Labels.Create(n, registry.LabelCreate{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range fx.Areas {
		if _, err := reg.Areas.Create(a.Name, registry.AreaCreate{FloorID: a.FloorID, Labels: a.Labels}); err != nil {
			t.Fatal(err)
		}
	}
	devices := map[string]string{}
	names := map[string]string{}
	for _, d := range fx.Devices {
		dev, err := reg.Devices.GetOrCreate("e1", registry.DeviceInfo{Identifiers: [][2]string{{"demo", d.Name}}, Name: Str(d.Name)})
		if err != nil {
			t.Fatal(err)
		}
		labels := d.Labels
		if labels == nil {
			labels = []string{}
		}
		if _, err := reg.Devices.UpdateDevice(dev.ID, registry.DeviceUpdate{AreaID: registry.Set(d.AreaID), Labels: registry.Set(labels)}); err != nil {
			t.Fatal(err)
		}
		devices[d.Name] = dev.ID
		names[dev.ID] = d.Name
	}
	for i, en := range fx.Entities {
		domain, obj, _ := splitEntityID(en.EntityID)
		var devID *string
		if en.Device != "" {
			devID = new(devices[en.Device])
		}
		var disabled Opt[*string]
		if en.DisabledBy != nil {
			disabled = Set(en.DisabledBy)
		}
		entry, err := reg.Entities.GetOrCreate(domain, "demo", "u"+pyval.Str(int64(i)), registry.EntityCreate{
			ConfigEntryID:  Set(new("e1")),
			DeviceID:       Set(devID),
			EntityCategory: Set(en.EntityCategory),
			HiddenBy:       en.HiddenBy,
			DisabledBy:     disabled,
		})
		if err != nil {
			t.Fatal(err)
		}
		labels := en.Labels
		if labels == nil {
			labels = []string{}
		}
		if _, err := reg.Entities.UpdateEntity(entry.EntityID, registry.EntityUpdate{
			NewEntityID: Set(en.EntityID), Name: Str(obj), AreaID: Set(en.AreaID), Labels: Set(labels),
		}); err != nil {
			t.Fatal(err)
		}
	}
	for id, members := range fx.States {
		l := make([]any, len(members))
		for i, m := range members {
			l[i] = m
		}
		if err := e.hass.States.Set(id, "on", pyval.DictOf("entity_id", pyval.NewList(l...)), coreSetOptions()); err != nil {
			t.Fatal(err)
		}
	}

	for _, c := range g.Cases {
		tv, err := pyval.FromJSON(c.Target)
		if err != nil {
			t.Fatal(err)
		}
		tgt := tv.(*pyval.Dict)
		if v, ok := tgt.GetStr(KeyDeviceID); ok {
			if l, ok := v.(*pyval.List); ok {
				for i, it := range l.Items {
					if id, ok := devices[it.(string)]; ok {
						l.Items[i] = id
					}
				}
			}
		}
		expand, primary := true, true
		if c.ExpandGroup != nil {
			expand = *c.ExpandGroup
		}
		if c.PrimaryEntitiesOnly != nil {
			primary = *c.PrimaryEntitiesOnly
		}
		sel := e.m.ExtractReferenced(NewTargetSelection(tgt), expand, primary)
		got := map[string]IDSet{
			"referenced": sel.Referenced, "indirectly_referenced": sel.IndirectlyReferenced,
			"missing_devices": sel.MissingDevices, "missing_areas": sel.MissingAreas,
			"missing_floors": sel.MissingFloors, "missing_labels": sel.MissingLabels,
			"referenced_devices": sel.ReferencedDevices, "referenced_areas": sel.ReferencedAreas,
		}
		for k, want := range c.Result {
			var have []string
			for id := range got[k] {
				if n, ok := names[id]; ok {
					id = n
				}
				have = append(have, id)
			}
			slices.Sort(have)
			if want == nil {
				want = []string{}
			}
			if have == nil {
				have = []string{}
			}
			if !slices.Equal(have, want) {
				t.Errorf("%s %s: got %v, want %v", c.Target, k, have, want)
			}
		}
	}
}

func TestGoldenEntityServiceSchema(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/entity/schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Data   json.RawMessage `json:"data"`
		Schema string          `json:"schema"`
		OK     json.RawMessage `json:"ok"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	schemas := map[string]func(*pyval.Dict) (*pyval.Dict, error){
		"base":       ServiceSchema(nil, schema.PreventExtra),
		"brightness": ServiceSchema([]schema.Field{schema.F(schema.Optional("brightness"), schema.Int)}, schema.PreventExtra),
		"option": ServiceSchema([]schema.Field{
			schema.F(schema.Required("option"), schema.String),
			schema.F(schema.Default("cycle", true), schema.Boolean),
		}, schema.PreventExtra),
		"extra": ServiceSchema(nil, schema.AllowExtra),
	}
	for _, c := range cases {
		dv, err := pyval.FromJSON(c.Data)
		if err != nil {
			t.Fatal(err)
		}
		out, err := schemas[c.Schema](dv.(*pyval.Dict))
		name := string(c.Data) + " " + c.Schema
		if c.Error != "" {
			if err == nil || err.Error() != c.Error {
				t.Errorf("%s: got %v, want error %q", name, err, c.Error)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got, want := dumps(t, out), canon(t, c.OK); got != want {
			t.Errorf("%s: got %s, want %s", name, got, want)
		}
	}
}
