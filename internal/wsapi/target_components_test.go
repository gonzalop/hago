package wsapi

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type stubTargetEntity struct {
	entity.Base
	state string
}

func (s *stubTargetEntity) StateValue() any { return s.state }

type fakeConfigEntries map[string]*registry.ConfigEntry

func (f fakeConfigEntries) Get(id string) *registry.ConfigEntry { return f[id] }
func (f fakeConfigEntries) All() []*registry.ConfigEntry {
	out := make([]*registry.ConfigEntry, 0, len(f))
	for _, ce := range f {
		out = append(out, ce)
	}
	return out
}

func TestTargetComponentsWSCommands(t *testing.T) {
	e := newEnv(t)
	cfg := coreconfig.New(e.h, coreconfig.Options{})
	for _, dom := range []string{"door", "window", "battery", "light", "binary_sensor"} {
		cfg.Components().Add(dom)
	}
	e.api.config = cfg

	ce := &registry.ConfigEntry{EntryID: "entry1", Domain: "zwave_js", Title: "Z-Wave JS"}
	reg := registry.New(e.h, registry.Options{ConfigEntries: fakeConfigEntries{"entry1": ce}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	em := entity.NewManager(e.h, reg, entity.Options{})
	e.api.entities = em

	dev, err := reg.Devices.GetOrCreate("entry1", registry.DeviceInfo{
		Identifiers: [][2]string{{"zwave_js", "node_1"}},
		Name:        registry.Str("Closet Sensor"),
	})
	if err != nil {
		t.Fatal(err)
	}

	bsPlat := em.NewPlatform("binary_sensor", "zwave_js", entity.PlatformOptions{ConfigEntry: ce})

	door := &stubTargetEntity{state: "off"}
	door.Attr.UniqueID = new("door_1")
	door.Attr.DeviceClass = entity.Set(new("door"))
	door.Attr.DeviceInfo = &registry.DeviceInfo{Identifiers: [][2]string{{"zwave_js", "node_1"}}}

	diag := &stubTargetEntity{state: "off"}
	diag.Attr.UniqueID = new("batt_1")
	diag.Attr.DeviceClass = entity.Set(new("battery"))
	diag.Attr.EntityCategory = entity.Set(new("diagnostic"))
	diag.Attr.DeviceInfo = &registry.DeviceInfo{Identifiers: [][2]string{{"zwave_js", "node_1"}}}

	diagWin := &stubTargetEntity{state: "off"}
	diagWin.Attr.UniqueID = new("win_diag_1")
	diagWin.Attr.DeviceClass = entity.Set(new("window"))
	diagWin.Attr.EntityCategory = entity.Set(new("diagnostic"))
	diagWin.Attr.DeviceInfo = &registry.DeviceInfo{Identifiers: [][2]string{{"zwave_js", "node_1"}}}

	if err := bsPlat.AddEntities(context.Background(), []entity.Entity{door, diag, diagWin}, false, nil); err != nil {
		t.Fatal(err)
	}

	lightPlat := em.NewPlatform("light", "demo", entity.PlatformOptions{})
	lt := &stubTargetEntity{state: "off"}
	lt.Attr.UniqueID = new("light_1")
	if err := lightPlat.AddEntities(context.Background(), []entity.Entity{lt}, false, nil); err != nil {
		t.Fatal(err)
	}
	e.h.Services.Register("light", "turn_on", &core.Service{Handler: func(context.Context, *core.ServiceCall) (*pyval.Dict, error) { return nil, nil }})

	call := func(msg *pyval.Dict) []string {
		t.Helper()
		ch := make(chan map[string]any, 1)
		conn := e.api.LocalConn(e.user, func(b []byte) {
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Errorf("unmarshal: %v", err)
				return
			}
			ch <- m
		})
		defer conn.CancelSubscriptions()
		conn.Handle(msg)
		select {
		case m := <-ch:
			if m["success"] != true {
				t.Fatalf("command failed: %v", m)
			}
			raw, _ := m["result"].([]any)
			out := make([]string, 0, len(raw))
			for _, item := range raw {
				out = append(out, item.(string))
			}
			return out
		case <-time.After(3 * time.Second):
			t.Fatal("timeout waiting for WS reply")
			return nil
		}
	}

	// Device target: matches door triggers and battery (primary_entities_only: false),
	// excludes diagnostic window entity (primary_entities_only: true by default).
	trigs := call(pyval.DictOf("id", int64(1), "type", "get_triggers_for_target",
		"target", pyval.DictOf("device_id", dev.ID)))
	if !slices.Contains(trigs, "door.opened") || !slices.Contains(trigs, "door.closed") {
		t.Fatalf("get_triggers_for_target(device) = %v, want door.opened and door.closed", trigs)
	}
	if !slices.Contains(trigs, "battery.became_low") {
		t.Fatalf("get_triggers_for_target(device) = %v, want battery.became_low (primary_entities_only: false)", trigs)
	}
	if slices.Contains(trigs, "window.opened") {
		t.Fatalf("get_triggers_for_target(device) unexpectedly matched diagnostic window entity: %v", trigs)
	}

	// Direct entity target on diagnostic window entity: matches window trigger.
	diagTrigs := call(pyval.DictOf("id", int64(2), "type", "get_triggers_for_target",
		"target", pyval.DictOf("entity_id", diagWin.EntityID())))
	if !slices.Contains(diagTrigs, "window.opened") {
		t.Fatalf("get_triggers_for_target(diag window entity) = %v, want window.opened", diagTrigs)
	}

	// Conditions for device target.
	conds := call(pyval.DictOf("id", int64(3), "type", "get_conditions_for_target",
		"target", pyval.DictOf("device_id", dev.ID)))
	if !slices.Contains(conds, "door.is_open") || !slices.Contains(conds, "door.is_closed") {
		t.Fatalf("get_conditions_for_target(device) = %v, want door.is_open and door.is_closed", conds)
	}

	// Services for light entity target.
	svcs := call(pyval.DictOf("id", int64(4), "type", "get_services_for_target",
		"target", pyval.DictOf("entity_id", lt.EntityID())))
	if !slices.Contains(svcs, "light.turn_on") {
		t.Fatalf("get_services_for_target(light) = %v, want light.turn_on", svcs)
	}
}
