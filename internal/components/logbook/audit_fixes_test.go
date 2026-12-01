package logbook

import (
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestEventToRowNilNewState(t *testing.T) {
	ev := &core.Event{
		Type:      core.EventStateChanged,
		Data:      pyval.DictOf("entity_id", "sensor.removed", "old_state", nil, "new_state", nil),
		TimeFired: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Context:   core.NewContext("", ""),
	}
	r := eventToRow(ev)
	if r == nil {
		t.Fatal("eventToRow returned nil")
	}
	if r.state != nil || r.entityID != nil {
		t.Fatalf("expected nil state/entityID for removed entity, got state=%v entityID=%v", r.state, r.entityID)
	}
	if r.timeFired == nil {
		t.Fatal("expected non-nil timeFired")
	}
}
