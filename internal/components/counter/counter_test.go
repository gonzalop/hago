package counter

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// The last state is restored within the bounds, unless restore is off; a
// state that is not an int fails the add, as int() raises in HA.
func TestRestore(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		restore     bool
		want        string // "" when the add fails
	}{
		{"state", "4", true, "4"},
		{"above maximum", "9", true, "6"},
		{"python int", " +1_0 ", true, "6"},
		{"no restore", "4", false, "1"},
		{"not an int", "unknown", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := platformtest.RestoreEnv(t, "counter.visits", tc.state, "{}", "null")
			c := env.M.NewComponent(Domain, 0)
			item := pyval.DictOf("id", "visits", "name", "Visits", "initial", int64(1), "step", int64(1),
				"minimum", int64(0), "maximum", int64(6), "restore", tc.restore)
			_ = c.AddEntities(context.Background(), []entity.Entity{newCounter(item, true)}, false)
			s := env.Hass.States.Get("counter.visits")
			switch {
			case tc.want == "" && s != nil:
				t.Fatalf("state %v, want no entity", s)
			case tc.want != "" && (s == nil || s.State != tc.want):
				t.Fatalf("state %v, want %s", s, tc.want)
			}
		})
	}
}
