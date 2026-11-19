package schedule

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// The state follows the ranges as the clock moves, with the range's data
// as attributes; "24:00" ends at the next midnight. The clock starts on
// Monday 2026-06-15 12:00 UTC.
func TestTransitions(t *testing.T) {
	env := platformtest.NewEnv(t)
	r := func(from, to string, data *pyval.Dict) *pyval.Dict {
		d := pyval.DictOf("from", from, "to", to)
		if data != nil {
			_ = d.Set("data", data)
		}
		return d
	}
	item := pyval.DictOf("id", "week", "name", "Week",
		"monday", pyval.NewList(r("07:00:00", "13:00:00", pyval.DictOf("mode", "eco"))),
		"tuesday", pyval.NewList(r("22:00:00", "24:00:00", nil)))
	c := env.M.NewComponent(Domain, 0)
	if err := c.AddEntities(context.Background(), []entity.Entity{newSchedule(item, true)}, false); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		advance          time.Duration
		state, next, eco string
	}{
		{0, "on", "2026-06-15T13:00:00+00:00", "eco"},
		{time.Hour, "off", "2026-06-16T22:00:00+00:00", ""},
		{33 * time.Hour, "on", "2026-06-17T00:00:00+00:00", ""},
		{2 * time.Hour, "off", "2026-06-22T07:00:00+00:00", ""},
	} {
		env.Clock.Advance(step.advance)
		s := env.Hass.States.Get("schedule.week")
		next, _ := s.Attributes.GetStr("next_event")
		mode, _ := s.Attributes.GetStr("mode")
		got := [3]string{s.State, next.(pyval.DateTime).IsoFormat("T"), ""}
		if mode != nil {
			got[2] = pyval.Str(mode)
		}
		if want := [3]string{step.state, step.next, step.eco}; got != want {
			t.Fatalf("after %v: got %v, want %v", step.advance, got, want)
		}
	}
}
