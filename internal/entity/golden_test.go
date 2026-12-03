package entity

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

// testdata/golden/entity/cases.json is recorded by
// tools/golden/entity_cases.py from Home Assistant's own EntityPlatform.

const goldenPlatform = "hago_test"

type goldenFile map[string]struct {
	Scenario struct {
		Platforms []struct {
			Domain          string  `json:"domain"`
			ConfigEntry     bool    `json:"config_entry"`
			EntityNamespace *string `json:"entity_namespace"`
		} `json:"platforms"`
		Steps []json.RawMessage `json:"steps"`
	} `json:"scenario"`
	Records []struct {
		Step   json.RawMessage `json:"step"`
		Events []struct {
			Type string          `json:"type"`
			Data json.RawMessage `json:"data"`
		} `json:"events"`
		States json.RawMessage `json:"states"`
	} `json:"records"`
}

// goldenEntity mirrors entity_cases.py's GoldenEntity: its properties come
// from a spec.
type goldenEntity struct {
	Base
}

type goldenToggle struct {
	Toggle
}

func asStr(v any) *string {
	if v == nil {
		return nil
	}
	s := v.(string)
	return &s
}

func applySpec(t *testing.T, b *Base, isOn **bool, spec *pyval.Dict) {
	t.Helper()
	for i := range spec.Len() {
		k, v := spec.At(i)
		a := &b.Attr
		switch k.(string) {
		case "toggle":
		case "is_on":
			on := v.(bool)
			*isOn = &on
		case "entity_id":
			b.SetEntityID(v.(string))
		case "name":
			a.Name = Set(asStr(v))
		case "state":
			a.State = v
		case "unique_id":
			a.UniqueID = asStr(v)
		case "unit_of_measurement":
			a.UnitOfMeasurement = Set(asStr(v))
		case "device_class":
			a.DeviceClass = Set(asStr(v))
		case "capability_attributes":
			d, _ := v.(*pyval.Dict)
			a.CapabilityAttributes = d
		case "extra_state_attributes":
			d, _ := v.(*pyval.Dict)
			a.ExtraStateAttributes = Set(d)
		case "available":
			a.Available = Set(v.(bool))
		case "assumed_state":
			a.AssumedState = v.(bool)
		case "attribution":
			a.Attribution = asStr(v)
		case "entity_picture":
			a.EntityPicture = asStr(v)
		case "icon":
			a.Icon = Set(asStr(v))
		case "supported_features":
			n := v.(int64)
			a.SupportedFeatures = &n
		case "force_update":
			a.ForceUpdate = Set(v.(bool))
		case "has_entity_name":
			a.HasEntityName = Set(v.(bool))
		case "entity_category":
			a.EntityCategory = Set(asStr(v))
		case "entity_registry_visible_default":
			a.RegistryVisibleDefault = Set(v.(bool))
		case "entity_registry_enabled_default":
			a.RegistryEnabledDefault = Set(v.(bool))
		case "device_info":
			a.DeviceInfo = deviceInfo(v.(*pyval.Dict))
		default:
			t.Fatalf("unknown spec key %v", k)
		}
	}
}

func deviceInfo(d *pyval.Dict) *registry.DeviceInfo {
	var i registry.DeviceInfo
	for n := range d.Len() {
		k, v := d.At(n)
		switch k.(string) {
		case "identifiers", "connections":
			var pairs [][2]string
			for _, p := range v.(*pyval.List).Items {
				it := p.(*pyval.List).Items
				pairs = append(pairs, [2]string{it[0].(string), it[1].(string)})
			}
			if k == "identifiers" {
				i.Identifiers = pairs
			} else {
				i.Connections = pairs
			}
		case "name":
			i.Name = Set(asStr(v))
		case "manufacturer":
			i.Manufacturer = Set(asStr(v))
		case "suggested_area":
			i.SuggestedArea = Set(asStr(v))
		case "model":
			i.Model = Set(asStr(v))
		}
	}
	return &i
}

func makeEntity(t *testing.T, spec *pyval.Dict) Entity {
	t.Helper()
	if v, ok := spec.GetStr("toggle"); ok && v == true {
		e := &goldenToggle{}
		e.Attr.ShouldPoll = Set(false)
		applySpec(t, &e.Base, &e.AttrIsOn, spec)
		return e
	}
	e := &goldenEntity{}
	e.Attr.ShouldPoll = Set(false)
	var unused *bool
	applySpec(t, &e.Base, &unused, spec)
	return e
}

func setEntity(t *testing.T, e Entity, attrs *pyval.Dict) {
	b := e.EntityBase()
	b.Mutate(func() {
		switch e := e.(type) {
		case *goldenToggle:
			applySpec(t, b, &e.AttrIsOn, attrs)
		default:
			var unused *bool
			applySpec(t, b, &unused, attrs)
		}
	})
}

type fakeEntries map[string]*registry.ConfigEntry

func (f fakeEntries) Get(id string) *registry.ConfigEntry { return f[id] }

func noTimers(time.Duration, func()) func() bool { return func() bool { return true } }

type env struct {
	hass  *core.Hass
	reg   *registry.Registries
	m     *Manager
	clock *core.ManualClock
}

func newEnv(t *testing.T, entries fakeEntries) *env {
	t.Helper()
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk})
	reg := registry.New(h, registry.Options{ConfigEntries: entries, HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: noTimers}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	h.Start()
	m := NewManager(h, reg, Options{Translator: func(string, string, string) map[string]string { return nil }})
	return &env{hass: h, reg: reg, m: m, clock: clk}
}

// recorder collects the events the golden script records.
type recorder struct {
	events []*core.Event
}

func (r *recorder) attach(h *core.Hass) {
	for _, typ := range []string{core.EventStateChanged, core.EventStateReported, registry.EventEntityRegistryUpdated, registry.EventDeviceRegistryUpdated, registry.EventAreaRegistryUpdated} {
		_, _ = h.Bus.Listen(typ, func(ev *core.Event) { r.events = append(r.events, ev) }, func(*pyval.Dict) bool { return true })
	}
}

func stateJSON(v any) any {
	s, ok := v.(*core.State)
	if !ok || s == nil {
		return nil
	}
	return pyval.DictOf("state", s.State, "attributes", s.Attributes)
}

func canon(t *testing.T, raw []byte) string {
	t.Helper()
	v, err := pyval.FromJSON(raw)
	if err != nil {
		t.Fatal(err)
	}
	return dumps(t, v)
}

func dumps(t *testing.T, v any) string {
	t.Helper()
	b, err := pyval.Orjson(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type normalizer struct {
	reg *registry.Registries
	ids map[string]string
}

func (n *normalizer) refresh() {
	for _, d := range n.reg.Devices.List() {
		if _, ok := n.ids[d.ID]; !ok {
			n.ids[d.ID] = fmt.Sprintf("device#%d", len(n.ids)+1)
		}
	}
}

func (n *normalizer) norm(v any) any {
	switch v := v.(type) {
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range v.Len() {
			k, val := v.At(i)
			_ = out.Set(k, n.norm(val))
		}
		return out
	case *pyval.List:
		out := make([]any, len(v.Items))
		for i, it := range v.Items {
			out[i] = n.norm(it)
		}
		return pyval.NewList(out...)
	case []any:
		out := make([]any, len(v))
		for i, it := range v {
			out[i] = n.norm(it)
		}
		return pyval.NewList(out...)
	case string:
		if id, ok := n.ids[v]; ok {
			return id
		}
	}
	return v
}

func TestGoldenEntityPlatform(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/entity/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var gf goldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(gf))
	for n := range gf {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, name := range names {
		c := gf[name]
		t.Run(name, func(t *testing.T) {
			ce := &registry.ConfigEntry{EntryID: "golden_entry", Domain: goldenPlatform, Title: "Golden"}
			e := newEnv(t, fakeEntries{ce.EntryID: ce})
			rec := &recorder{}
			rec.attach(e.hass)
			var platforms []*Platform
			for _, ps := range c.Scenario.Platforms {
				o := PlatformOptions{EntityNamespace: ps.EntityNamespace}
				if ps.ConfigEntry {
					o.ConfigEntry = ce
				}
				platforms = append(platforms, e.m.NewPlatform(ps.Domain, goldenPlatform, o))
			}
			var specs []*pyval.Dict
			var entities []Entity
			n := &normalizer{reg: e.reg, ids: map[string]string{}}
			ctx := context.Background()
			for i, rawStep := range c.Scenario.Steps {
				sv, err := pyval.FromJSON(rawStep)
				if err != nil {
					t.Fatal(err)
				}
				step := sv.(*pyval.Dict)
				op := step.Str("op")
				p := platforms[0]
				idx := func() int {
					v, _ := step.GetStr("entity")
					return int(v.(int64))
				}
				switch op {
				case "add":
					l, _ := step.GetStr("entities")
					var batch []Entity
					for _, s := range l.(*pyval.List).Items {
						specs = append(specs, s.(*pyval.Dict))
						batch = append(batch, makeEntity(t, s.(*pyval.Dict)))
					}
					entities = append(entities, batch...)
					if err := p.AddEntities(ctx, batch, false, nil); err != nil {
						t.Fatal(err)
					}
				case "set":
					a, _ := step.GetStr("attrs")
					ent := entities[idx()]
					setEntity(t, ent, a.(*pyval.Dict))
					WriteState(ent)
				case "registry_update":
					ch, _ := step.GetStr("changes")
					u := entityUpdate(ch.(*pyval.Dict))
					if _, err := e.reg.Entities.UpdateEntity(entities[idx()].EntityBase().EntityID(), u); err != nil {
						t.Fatal(err)
					}
				case "registry_remove":
					e.reg.Entities.Remove(entities[idx()].EntityBase().EntityID())
				case "device_update":
					ch, _ := step.GetStr("changes")
					nbu, _ := ch.(*pyval.Dict).GetStr("name_by_user")
					dev := entities[idx()].EntityBase().DeviceEntry()
					if _, err := e.reg.Devices.UpdateDevice(dev.ID, registry.DeviceUpdate{NameByUser: registry.Set(asStr(nbu))}); err != nil {
						t.Fatal(err)
					}
				case "remove":
					Remove(ctx, entities[idx()], false)
				case "add_again":
					a, _ := step.GetStr("attrs")
					spec := specs[idx()].Copy()
					mergeInto(spec, a.(*pyval.Dict))
					ent := makeEntity(t, spec)
					entities = append(entities, ent)
					if err := p.AddEntities(ctx, []Entity{ent}, false, nil); err != nil {
						t.Fatal(err)
					}
				default:
					t.Fatalf("unknown op %s", op)
				}

				want := c.Records[i]
				n.refresh()
				var got []string
				for _, ev := range rec.events {
					data := ev.Data
					if ev.Type == core.EventStateChanged || ev.Type == core.EventStateReported {
						nd := pyval.DictOf("entity_id", data.Str("entity_id"))
						for _, k := range []string{"old_state", "new_state"} {
							if v, ok := data.GetStr(k); ok {
								_ = nd.Set(k, stateJSON(v))
							}
						}
						data = nd
					}
					got = append(got, ev.Type+" "+dumps(t, n.norm(data)))
				}
				rec.events = nil
				var exp []string
				for _, ev := range want.Events {
					exp = append(exp, ev.Type+" "+canon(t, ev.Data))
				}
				if !slices.Equal(got, exp) {
					t.Errorf("step %d %s: events differ\n got:\n  %s\nwant:\n  %s", i, op, strings.Join(got, "\n  "), strings.Join(exp, "\n  "))
				}
				states := pyval.NewDict()
				all := e.hass.States.All()
				slices.SortFunc(all, func(a, b *core.State) int { return strings.Compare(a.EntityID, b.EntityID) })
				for _, s := range all {
					_ = states.Set(s.EntityID, stateJSON(s))
				}
				if g, w := dumps(t, n.norm(states)), canon(t, want.States); g != w {
					t.Errorf("step %d %s: states differ\n got: %s\nwant: %s", i, op, g, w)
				}
			}
		})
	}
}

func entityUpdate(ch *pyval.Dict) registry.EntityUpdate {
	var u registry.EntityUpdate
	for i := range ch.Len() {
		k, v := ch.At(i)
		switch k.(string) {
		case "name":
			u.Name = Set(asStr(v))
		case "icon":
			u.Icon = Set(asStr(v))
		case "device_class":
			u.DeviceClass = Set(asStr(v))
		case "new_entity_id":
			u.NewEntityID = Set(v.(string))
		case "disabled_by":
			u.DisabledBy = Set(asStr(v))
		}
	}
	return u
}

func coreSetOptions() core.SetOptions { return core.SetOptions{} }
