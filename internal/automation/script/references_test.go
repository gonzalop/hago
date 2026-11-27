package script

import (
	"testing"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestScriptReferences(t *testing.T) {
	s := &Script{
		Sequence: []*pyval.Dict{
			pyval.DictOf(
				"action", "light.turn_on",
				"target", pyval.DictOf(
					"entity_id", pyval.NewList("light.living", "all"),
					"device_id", "dev-1",
					"area_id", "living_room",
					"floor_id", "ground",
					"label_id", "evening",
				),
			),
			pyval.DictOf("scene", "scene.movie"),
			pyval.DictOf("device_id", "dev-2", "entity_id", "switch.tv", "type", "turn_on"),
			pyval.DictOf(
				"if", pyval.NewList(
					pyval.DictOf("condition", "state", "entity_id", "binary_sensor.motion", "state", "on"),
				),
				"then", pyval.NewList(
					pyval.DictOf("action", "script.notify", "entity_id", "script.notify"),
				),
				"else", pyval.NewList(
					pyval.DictOf("wait_for_trigger", pyval.NewList(
						pyval.DictOf("platform", "state", "entity_id", pyval.NewList("sensor.door")),
					)),
				),
			),
		},
	}

	refs := s.References()
	for _, id := range []string{"light.living", "scene.movie", "switch.tv", "binary_sensor.motion", "script.notify", "sensor.door"} {
		if _, ok := refs.Entities[id]; !ok {
			t.Errorf("missing entity %q in %v", id, refs.Entities)
		}
	}
	if _, ok := refs.Entities["all"]; ok {
		t.Errorf("special target \"all\" should not be included in %v", refs.Entities)
	}
	for _, id := range []string{"dev-1", "dev-2"} {
		if _, ok := refs.Devices[id]; !ok {
			t.Errorf("missing device %q in %v", id, refs.Devices)
		}
	}
	if _, ok := refs.Areas["living_room"]; !ok {
		t.Errorf("missing area living_room in %v", refs.Areas)
	}
	if _, ok := refs.Floors["ground"]; !ok {
		t.Errorf("missing floor ground in %v", refs.Floors)
	}
	if _, ok := refs.Labels["evening"]; !ok {
		t.Errorf("missing label evening in %v", refs.Labels)
	}
}

func TestTriggerAndConditionExtraction(t *testing.T) {
	trig := pyval.DictOf("platform", "sun", "event", "sunset")
	if got := trigger.ExtractEntities(trig); len(got) != 1 || got[0] != "sun.sun" {
		t.Errorf("sun trigger entities = %v, want [sun.sun]", got)
	}
	devTrig := pyval.DictOf("platform", "device", "device_id", "dev-9", "entity_id", "binary_sensor.btn")
	if got := trigger.ExtractDevices(devTrig); len(got) != 1 || got[0] != "dev-9" {
		t.Errorf("device trigger devices = %v, want [dev-9]", got)
	}
	if got := trigger.ExtractEntities(devTrig); len(got) != 1 || got[0] != "binary_sensor.btn" {
		t.Errorf("device trigger entities = %v, want [binary_sensor.btn]", got)
	}

	cond := pyval.DictOf("condition", "and", "conditions", pyval.NewList(
		pyval.DictOf("condition", "time", "after", "input_datetime.start"),
		pyval.DictOf("condition", "device", "device_id", "dev-8"),
		pyval.DictOf("condition", "state", "target", pyval.DictOf("area_id", "kitchen")),
	))
	if got := condition.ExtractEntities(cond); len(got) != 1 || got[0] != "input_datetime.start" {
		t.Errorf("condition entities = %v, want [input_datetime.start]", got)
	}
	if got := condition.ExtractDevices(cond); len(got) != 1 || got[0] != "dev-8" {
		t.Errorf("condition devices = %v, want [dev-8]", got)
	}
	if got := condition.ExtractTargets(cond, "area_id"); len(got) != 1 || got[0] != "kitchen" {
		t.Errorf("condition areas = %v, want [kitchen]", got)
	}
}
