package inputtext

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// A valid initial value wins; else the last state when it is valid.
func TestRestore(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		initial     any
		want        string
	}{
		{"state", "hello", nil, "hello"},
		{"too long", "toolongvalue", nil, "unknown"},
		{"pattern", "ABC", nil, "unknown"},
		{"initial", "hello", "abc", "abc"},
		{"invalid initial", "hello", "A", "hello"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := platformtest.RestoreEnv(t, "input_text.note", tc.state, "{}", "null")
			c := env.M.NewComponent(Domain, 0)
			item := pyval.DictOf("id", "note", "name", "Note", "min", int64(2), "max", int64(10),
				"pattern", "[a-z]+", "mode", "text")
			if tc.initial != nil {
				_ = item.Set("initial", tc.initial)
			}
			if err := c.AddEntities(context.Background(), []entity.Entity{newInputText(item, true)}, false); err != nil {
				t.Fatal(err)
			}
			if s := env.Hass.States.Get("input_text.note"); s == nil || s.State != tc.want {
				t.Fatalf("state %v, want %s", s, tc.want)
			}
		})
	}
}
