package inputboolean

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// The state comes from the initial config, else the saved state.
func TestRestore(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		initial     any
		want        string
	}{
		{"on", "on", nil, "on"},
		{"unavailable", "unavailable", nil, "off"},
		{"initial", "on", false, "off"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := platformtest.RestoreEnv(t, "input_boolean.b", tc.state, "{}", "null")
			c := env.M.NewComponent(Domain, 0)
			item := pyval.DictOf("id", "b", "name", "B")
			if tc.initial != nil {
				_ = item.Set("initial", tc.initial)
			}
			if err := c.AddEntities(context.Background(), []entity.Entity{newInputBoolean(item, true)}, false); err != nil {
				t.Fatal(err)
			}
			if s := env.Hass.States.Get("input_boolean.b"); s == nil || s.State != tc.want {
				t.Fatalf("state %v, want %s", s, tc.want)
			}
		})
	}
}
