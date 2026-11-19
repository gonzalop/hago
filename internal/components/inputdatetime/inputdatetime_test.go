package inputdatetime

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// The last state is restored in the entity's format unless the config
// sets an initial value; a state that does not parse is midnight.
func TestRestore(t *testing.T) {
	for _, tc := range []struct {
		name, state      string
		hasDate, hasTime bool
		initial          any
		want             string
	}{
		{"datetime", "2021-03-04 05:06:07", true, true, nil, "2021-03-04 05:06:07"},
		{"date", "2021-03-04", true, false, nil, "2021-03-04"},
		{"time", "5:06", false, true, nil, "05:06:00"},
		{"bad time", "unknown", false, true, nil, "00:00:00"},
		{"initial", "2021-03-04", true, false, "2020-01-01", "2020-01-01"},
		{"aware initial", "unknown", true, true, "2020-01-01T10:00:00+02:00", "2020-01-01 08:00:00"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := platformtest.RestoreEnv(t, "input_datetime.when", tc.state, "{}", "null")
			c := env.M.NewComponent(Domain, 0)
			item := pyval.DictOf("id", "when", "name", "When", "has_date", tc.hasDate, "has_time", tc.hasTime)
			if tc.initial != nil {
				_ = item.Set("initial", tc.initial)
			}
			if err := c.AddEntities(context.Background(), []entity.Entity{newInputDatetime(env.Hass, item, true)}, false); err != nil {
				t.Fatal(err)
			}
			if s := env.Hass.States.Get("input_datetime.when"); s == nil || s.State != tc.want {
				t.Fatalf("state %v, want %s", s, tc.want)
			}
		})
	}
}
