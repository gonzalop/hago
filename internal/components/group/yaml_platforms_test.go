package group

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestValidateYAMLPlatform(t *testing.T) {
	t.Run("light defaults and entity normalization", func(t *testing.T) {
		got, err := ValidatePlatform(light.Domain, pyval.DictOf(
			"platform", "group",
			"entities", pyval.NewList("light.Lamp_1", "light.lamp_2"),
		))
		if err != nil {
			t.Fatalf("ValidatePlatform: %v", err)
		}
		if name, _ := got.GetStr("name"); name != "Light Group" {
			t.Fatalf("name = %v, want Light Group", name)
		}
		ents, _ := got.GetStr(confEntities)
		ids := pyval.Strings(ents)
		if len(ids) != 2 || ids[0] != "light.lamp_1" || ids[1] != "light.lamp_2" {
			t.Fatalf("entities = %v", ids)
		}
	})

	t.Run("rejects wrong domain", func(t *testing.T) {
		if _, err := ValidatePlatform(light.Domain, pyval.DictOf(
			"platform", "group",
			"entities", pyval.NewList("switch.not_a_light"),
		)); err == nil {
			t.Fatal("expected error for switch in light group")
		}
	})

	t.Run("sensor accepts sensor, number, input_number and requires type", func(t *testing.T) {
		if _, err := ValidatePlatform(sensor.Domain, pyval.DictOf(
			"platform", "group",
			"entities", pyval.NewList("sensor.a", "number.b", "input_number.c"),
		)); err == nil {
			t.Fatal("expected error when sensor group type is missing")
		}
		got, err := ValidatePlatform(sensor.Domain, pyval.DictOf(
			"platform", "group",
			"type", "mean",
			"entities", pyval.NewList("sensor.a", "number.b", "input_number.c"),
			"device_class", "temperature",
			"state_class", "measurement",
			"unit_of_measurement", "°C",
		))
		if err != nil {
			t.Fatalf("ValidatePlatform sensor: %v", err)
		}
		if typ, _ := got.GetStr(confType); typ != "mean" {
			t.Fatalf("type = %v, want mean", typ)
		}
	})

	t.Run("binary_sensor accepts device_class and all", func(t *testing.T) {
		got, err := ValidatePlatform(binarysensor.Domain, pyval.DictOf(
			"platform", "group",
			"name", "Doors",
			"entities", "binary_sensor.front, binary_sensor.back",
			"device_class", "door",
			"all", true,
		))
		if err != nil {
			t.Fatalf("ValidatePlatform binary_sensor: %v", err)
		}
		if dc, _ := got.GetStr("device_class"); dc != "door" {
			t.Fatalf("device_class = %v, want door", dc)
		}
		if all, _ := got.GetStr(confAll); all != true {
			t.Fatalf("all = %v, want true", all)
		}
	})
}

func TestAddYAMLPlatformLightAndSensor(t *testing.T) {
	ctx := context.Background()
	env := platformtest.NewEnv(t)
	light.Setup(env.M)
	sensor.Setup(env.M)

	// Seed member states and start Hass so group listeners run.
	_ = env.Hass.States.Set("light.a", entity.StateOn, nil, core.SetOptions{})
	_ = env.Hass.States.Set("light.b", entity.StateOff, nil, core.SetOptions{})
	_ = env.Hass.States.Set("sensor.t1", "10", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	_ = env.Hass.States.Set("sensor.t2", "20", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	env.Hass.Start()

	lightCfg, err := ValidatePlatform(light.Domain, pyval.DictOf(
		"platform", "group",
		"name", "Living Room",
		"unique_id", "lr_lights",
		"entities", pyval.NewList("light.a", "light.b"),
	))
	if err != nil {
		t.Fatal(err)
	}
	if err := AddPlatform(ctx, env.M, light.Domain, lightCfg); err != nil {
		t.Fatalf("AddPlatform light: %v", err)
	}
	if st := env.Hass.States.Get("light.living_room"); st == nil || st.State != entity.StateOn {
		t.Fatalf("light.living_room = %#v, want on", st)
	}

	sensorCfg, err := ValidatePlatform(sensor.Domain, pyval.DictOf(
		"platform", "group",
		"name", "Avg Temp",
		"type", "mean",
		"entities", pyval.NewList("sensor.t1", "sensor.t2"),
	))
	if err != nil {
		t.Fatal(err)
	}
	if err := AddPlatform(ctx, env.M, sensor.Domain, sensorCfg); err != nil {
		t.Fatalf("AddPlatform sensor: %v", err)
	}
	if st := env.Hass.States.Get("sensor.avg_temp"); st == nil || st.State != "15.0" {
		t.Fatalf("sensor.avg_temp = %#v, want 15.0", st)
	}
}
