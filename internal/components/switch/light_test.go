package switchcomp

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestValidateLightPlatform(t *testing.T) {
	t.Run("defaults", func(t *testing.T) {
		got, err := ValidateLightPlatform(pyval.DictOf(
			"platform", "switch",
			"entity_id", "switch.Desk_Lamp",
		))
		if err != nil {
			t.Fatalf("ValidateLightPlatform: %v", err)
		}
		if name, _ := got.GetStr("name"); name != DefaultLightSwitchName {
			t.Fatalf("name = %v, want %q", name, DefaultLightSwitchName)
		}
		if eid, _ := got.GetStr("entity_id"); eid != "switch.desk_lamp" {
			t.Fatalf("entity_id = %v, want switch.desk_lamp", eid)
		}
	})

	t.Run("rejects non-switch domain", func(t *testing.T) {
		if _, err := ValidateLightPlatform(pyval.DictOf(
			"platform", "switch",
			"entity_id", "light.other",
		)); err == nil {
			t.Fatal("expected error for non-switch entity_id")
		}
	})

	t.Run("rejects missing entity_id", func(t *testing.T) {
		if _, err := ValidateLightPlatform(pyval.DictOf(
			"platform", "switch",
			"name", "Lamp",
		)); err == nil {
			t.Fatal("expected error for missing entity_id")
		}
	})

	t.Run("rejects extra key", func(t *testing.T) {
		if _, err := ValidateLightPlatform(pyval.DictOf(
			"platform", "switch",
			"entity_id", "switch.lamp",
			"bogus", true,
		)); err == nil {
			t.Fatal("expected error for extra key")
		}
	})
}

type fakeSwitch struct {
	Entity
	onCalls  int
	offCalls int
}

func (s *fakeSwitch) TurnOn(context.Context, *pyval.Dict) error {
	s.onCalls++
	on := true
	entity.Apply(s, func() { s.AttrIsOn = &on })
	return nil
}

func (s *fakeSwitch) TurnOff(context.Context, *pyval.Dict) error {
	s.offCalls++
	on := false
	entity.Apply(s, func() { s.AttrIsOn = &on })
	return nil
}

func TestLightSwitchLifecycle(t *testing.T) {
	ctx := context.Background()
	env := platformtest.NewEnv(t)
	swComp := Setup(env.M)
	light.Setup(env.M)

	// Add LightSwitch before the wrapped switch exists: starts unavailable.
	cfg, err := ValidateLightPlatform(pyval.DictOf(
		"platform", "switch",
		"name", "Christmas Tree Lights",
		"entity_id", "switch.tree",
	))
	if err != nil {
		t.Fatalf("ValidateLightPlatform: %v", err)
	}
	if err := AddLightPlatform(ctx, env.M, cfg); err != nil {
		t.Fatalf("AddLightPlatform: %v", err)
	}
	st := env.Hass.States.Get("light.christmas_tree_lights")
	if st == nil || st.State != entity.StateUnavailable {
		t.Fatalf("initial state = %#v, want unavailable", st)
	}

	// Add the wrapped switch (off); light becomes off and available.
	sw := &fakeSwitch{}
	sw.Attr.Name = entity.Str("Tree")
	off := false
	sw.AttrIsOn = &off
	if err := swComp.AddEntities(ctx, []entity.Entity{sw}, false); err != nil {
		t.Fatalf("add switch: %v", err)
	}
	st = env.Hass.States.Get("light.christmas_tree_lights")
	if st == nil || st.State != entity.StateOff {
		t.Fatalf("state after switch added = %#v, want off", st)
	}
	if cm, _ := st.Attributes.GetStr(light.AttrColorMode); cm != nil {
		t.Fatalf("color_mode when off = %v, want nil", cm)
	}

	// light.turn_on forwards to switch.turn_on and updates light state to on.
	if _, err := env.Hass.Services.Call(ctx, light.Domain, entity.ServiceTurnOn,
		pyval.DictOf(entity.KeyEntityID, "light.christmas_tree_lights"),
		core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("light.turn_on: %v", err)
	}
	if sw.onCalls != 1 {
		t.Fatalf("switch onCalls = %d, want 1", sw.onCalls)
	}
	st = env.Hass.States.Get("light.christmas_tree_lights")
	if st == nil || st.State != entity.StateOn {
		t.Fatalf("state after turn_on = %#v, want on", st)
	}
	if cm, _ := st.Attributes.GetStr(light.AttrColorMode); cm != light.ColorModeOnOff {
		t.Fatalf("color_mode when on = %v, want %q", cm, light.ColorModeOnOff)
	}

	// light.turn_off forwards to switch.turn_off and updates light state to off.
	if _, err := env.Hass.Services.Call(ctx, light.Domain, entity.ServiceTurnOff,
		pyval.DictOf(entity.KeyEntityID, "light.christmas_tree_lights"),
		core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("light.turn_off: %v", err)
	}
	if sw.offCalls != 1 {
		t.Fatalf("switch offCalls = %d, want 1", sw.offCalls)
	}
	st = env.Hass.States.Get("light.christmas_tree_lights")
	if st == nil || st.State != entity.StateOff {
		t.Fatalf("state after turn_off = %#v, want off", st)
	}

	// Switch becoming unavailable marks the light unavailable.
	entity.Apply(sw, func() { sw.Attr.Available = entity.Set(false) })
	st = env.Hass.States.Get("light.christmas_tree_lights")
	if st == nil || st.State != entity.StateUnavailable {
		t.Fatalf("state after switch unavailable = %#v, want unavailable", st)
	}
}

func TestLightSwitchInheritsUniqueID(t *testing.T) {
	ctx := context.Background()
	env := platformtest.NewEnv(t)
	swComp := Setup(env.M)
	light.Setup(env.M)

	sw := &fakeSwitch{}
	sw.Attr.Name = entity.Str("Lamp")
	sw.Attr.UniqueID = new("sw-uid-42")
	on := true
	sw.AttrIsOn = &on
	if err := swComp.AddEntities(ctx, []entity.Entity{sw}, false); err != nil {
		t.Fatalf("add switch: %v", err)
	}

	cfg, err := ValidateLightPlatform(pyval.DictOf(
		"platform", "switch",
		"name", "Lamp Light",
		"entity_id", "switch.lamp",
	))
	if err != nil {
		t.Fatalf("ValidateLightPlatform: %v", err)
	}
	if err := AddLightPlatform(ctx, env.M, cfg); err != nil {
		t.Fatalf("AddLightPlatform: %v", err)
	}
	entry := env.M.Registries().Entities.Get("light.lamp_light")
	if entry == nil || entry.UniqueID != "sw-uid-42" {
		t.Fatalf("registry entry = %#v, want unique_id sw-uid-42", entry)
	}
	st := env.Hass.States.Get("light.lamp_light")
	if st == nil || st.State != entity.StateOn {
		t.Fatalf("state = %#v, want on", st)
	}
}
