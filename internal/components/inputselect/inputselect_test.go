package inputselect

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// The initial option wins; else the last state when it is an option; else
// the first option.
func TestRestore(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		initial     any
		want        string
	}{
		{"state", "b", nil, "b"},
		{"not an option", "z", nil, "a"},
		{"initial", "b", "c", "c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := platformtest.RestoreEnv(t, "input_select.mode", tc.state, "{}", "null")
			c := env.M.NewComponent(Domain, 0)
			item := pyval.DictOf("id", "mode", "name", "Mode", "options", pyval.NewList("a", "b", "c"))
			if tc.initial != nil {
				_ = item.Set("initial", tc.initial)
			}
			if err := c.AddEntities(context.Background(), []entity.Entity{newInputSelect(item, true)}, false); err != nil {
				t.Fatal(err)
			}
			if s := env.Hass.States.Get("input_select.mode"); s == nil || s.State != tc.want {
				t.Fatalf("state %v, want %s", s, tc.want)
			}
		})
	}
}
