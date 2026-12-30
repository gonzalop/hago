package bootstrap

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/vacuum"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type testSegVacuum struct {
	vacuum.Entity
	segs []vacuum.Segment
}

func (v *testSegVacuum) Segments(context.Context) ([]vacuum.Segment, error) { return v.segs, nil }

func TestVacuumWS(t *testing.T) {
	t.Parallel()
	cc := newCameraClient(t, "vacuum:\n")
	c := cc.in.Entities.Component(vacuum.Domain)

	plain := &vacuum.Entity{}
	plain.Attr.Name = entity.Str("Plain")
	grp := "Living"
	withSegs := &testSegVacuum{
		segs: []vacuum.Segment{{ID: "1", Name: "Sofa", Group: &grp}, {ID: "2", Name: "Hall"}},
	}
	withSegs.Attr.Name = entity.Str("Segs")
	sf := vacuum.FeatureState | vacuum.FeatureCleanArea
	withSegs.Attr.SupportedFeatures = &sf
	if err := c.AddEntities(context.Background(), []entity.Entity{plain, withSegs}, false); err != nil {
		t.Fatal(err)
	}

	if r := cc.cmd(map[string]any{"type": "vacuum/get_segments", "entity_id": "vacuum.nope"}); r["success"] != false || wsErr(r) != "not_found: Entity vacuum.nope not found" {
		t.Errorf("not_found: %v", r)
	}
	if r := cc.cmd(map[string]any{"type": "vacuum/get_segments", "entity_id": "vacuum.plain"}); r["success"] != false || wsErr(r) != "not_supported: Entity vacuum.plain not supported" {
		t.Errorf("not_supported: %v", r)
	}
	r := cc.cmd(map[string]any{"type": "vacuum/get_segments", "entity_id": "vacuum.segs"})
	if r["success"] != true {
		t.Fatalf("get_segments failed: %v", r)
	}
	res, _ := r["result"].(map[string]any)
	segs, _ := res["segments"].([]any)
	if len(segs) != 2 {
		t.Fatalf("expected 2 segments, got %v", res)
	}
}

func TestMQTTVacuumSegments(t *testing.T) {
	t.Parallel()
	in, fake, _, _ := startMQTT(t, "", nil)
	fire := func(topic, payload string) {
		fake.Fire(topic, []byte(payload), 0, false)
		settleMQTT(in)
	}
	fire("homeassistant/vacuum/segbot/config", `{
		"name": "SegBot",
		"uniq_id": "segbot",
		"state_topic": "segbot/state",
		"command_topic": "segbot/cmd",
		"clean_segments_command_topic": "segbot/seg",
		"clean_segments_command_template": "{\"segs\":{{ value | tojson }}}"
	}`)
	fire("segbot/state", `{"state": "docked", "segments": {"1": "Kitchen", "2": "Hall"}}`)

	st := in.Hass.States.Get("vacuum.segbot")
	if st == nil {
		t.Fatal("vacuum.segbot missing")
	}
	sf, _ := st.Attributes.GetStr("supported_features")
	if sf.(int64)&vacuum.FeatureCleanArea == 0 {
		t.Fatalf("expected CLEAN_AREA feature, got %v", sf)
	}

	opts := pyval.DictOf(
		"area_mapping", pyval.DictOf("kitchen", pyval.NewList("1"), "hall", pyval.NewList("2")),
		"last_seen_segments", pyval.NewList(
			pyval.DictOf("id", "1", "name", "Kitchen", "group", nil),
			pyval.DictOf("id", "2", "name", "Hall", "group", nil),
		),
	)
	if _, err := in.Registries.Entities.UpdateEntityOptions("vacuum.segbot", vacuum.Domain, opts); err != nil {
		t.Fatal(err)
	}
	fake.Take()
	if _, err := in.Hass.Services.Call(context.Background(), vacuum.Domain, vacuum.ServiceCleanArea,
		pyval.DictOf("entity_id", "vacuum.segbot", "cleaning_area_id", pyval.NewList("kitchen", "hall")),
		core.CallOptions{Blocking: true}); err != nil {
		t.Fatal(err)
	}
	settleMQTT(in)
	pubs := fake.Take()
	if len(pubs) != 1 || pubs[0].Topic != "segbot/seg" || string(pubs[0].Payload) != `{"segs":["1", "2"]}` {
		t.Fatalf("unexpected publish: %+v", pubs)
	}

	// Changing reported segments triggers the segments_changed repair issue.
	fire("segbot/state", `{"segments": {"1": "Kitchen", "3": "Study"}}`)
	entry := in.Registries.Entities.Get("vacuum.segbot")
	if in.Registries.Issues.Get(vacuum.Domain, "segments_changed_"+entry.ID) == nil {
		t.Fatal("expected segments_changed repair issue")
	}
}
