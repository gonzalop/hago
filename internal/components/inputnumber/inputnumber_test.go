package inputnumber

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// The value comes from the initial config, else the saved number data,
// else the saved state; a value out of range falls back to the minimum.
func TestRestore(t *testing.T) {
	extra := func(v string) string {
		return `{"native_max_value":10.0,"native_min_value":0.0,"native_step":1.0,"native_unit_of_measurement":null,"native_value":` + v + `}`
	}
	for _, tc := range []struct {
		name, state, extra string
		initial            any
		want               string
	}{
		{"state", "7.5", "null", nil, "7.5"},
		{"out of range", "50", "null", nil, "0.0"},
		{"not a number", "abc", "null", nil, "0.0"},
		{"number data", "7.5", extra("3.0"), nil, "3.0"},
		{"number data without value", "7.5", extra("null"), nil, "0.0"},
		{"initial", "7.5", "null", 2.0, "2.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := platformtest.RestoreEnv(t, "input_number.vol", tc.state, "{}", tc.extra)
			c := env.M.NewComponent(Domain, 0)
			item := pyval.DictOf("id", "vol", "name", "Vol", "min", 0.0, "max", 10.0, "step", 1.0, "mode", "slider")
			if tc.initial != nil {
				_ = item.Set("initial", tc.initial)
			}
			if err := c.AddEntities(context.Background(), []entity.Entity{newInputNumber(item, true)}, false); err != nil {
				t.Fatal(err)
			}
			if s := env.Hass.States.Get("input_number.vol"); s == nil || s.State != tc.want {
				t.Fatalf("state %v, want %s", s, tc.want)
			}
		})
	}
}
