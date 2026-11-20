package selector

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// jsonable is the recorder's jsonable: non-finite floats as their repr.
func jsonable(v any) any {
	switch x := v.(type) {
	case *pyval.List:
		out := pyval.NewList()
		for _, i := range x.Items {
			out.Items = append(out.Items, jsonable(i))
		}
		return out
	case pyval.Tuple:
		return jsonable(pyval.NewList(x...))
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(k, jsonable(val))
		}
		return out
	case float64:
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return pyval.Repr(x)
		}
	}
	return v
}

func sameJSON(t *testing.T, got any, want json.RawMessage) bool {
	t.Helper()
	w, err := pyval.FromJSON(want)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := pyval.Orjson(jsonable(got))
	wb, _ := pyval.Orjson(w)
	return string(g) == string(wb)
}

// TestGolden replays HA's tests/helpers/test_selector.py cases
// (tools/golden/selector_cases.py) for the ported selector types.
func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/schema/selector.json")
	if err != nil {
		t.Fatal(err)
	}
	type sel struct {
		Value json.RawMessage `json:"value"`
		OK    json.RawMessage `json:"ok"`
		Error *string         `json:"error"`
	}
	var cases []struct {
		Test        string          `json:"test"`
		Type        string          `json:"type"`
		Config      json.RawMessage `json:"config"`
		ConfigError *string         `json:"config_error"`
		Normalized  json.RawMessage `json:"normalized"`
		Serialized  json.RawMessage `json:"serialized"`
		Valid       []sel           `json:"valid"`
		Invalid     []sel           `json:"invalid"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range cases {
		cfg, err := pyval.FromJSON(c.Config)
		if err != nil {
			t.Fatal(err)
		}
		name := c.Test + " " + string(c.Config)
		norm, err := Validate(pyval.DictOf(c.Type, cfg))
		n++
		if c.ConfigError != nil {
			if err == nil || err.Error() != *c.ConfigError {
				t.Errorf("%s: config error %v, want %q", name, err, *c.ConfigError)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: config error %v", name, err)
			continue
		}
		if !sameJSON(t, norm, c.Normalized) {
			t.Errorf("%s: normalized %s, want %s", name, pyval.Repr(norm), c.Normalized)
		}
		s, err := New(pyval.DictOf(c.Type, cfg))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !sameJSON(t, s.Serialize(), c.Serialized) {
			t.Errorf("%s: serialized %s, want %s", name, pyval.Repr(s.Serialize()), c.Serialized)
		}
		d := schema.NewDict(schema.PreventExtra, schema.F(schema.Required("selection"), s.Validate))
		for _, x := range append(c.Valid, c.Invalid...) {
			n++
			v, err := pyval.FromJSON(x.Value)
			if err != nil {
				t.Fatal(err)
			}
			out, verr := d.Validate(pyval.DictOf("selection", v))
			what := name + " selection " + string(x.Value)
			if x.Error != nil {
				switch {
				case verr == nil:
					t.Errorf("%s: no error, want %q", what, *x.Error)
				case c.Type == "unit_of_measurement" && strings.HasPrefix(*x.Error, "value must be one of ["):
					// shortcut: HA lists unit enum members by repr
					// (<UnitOfTemperature.CELSIUS: '°C'>) in set order;
					// only the kind of error is compared.
					if !strings.HasPrefix(verr.Error(), "value must be one of [") {
						t.Errorf("%s: error %v, want %q", what, verr, *x.Error)
					}
				case verr.Error() != *x.Error:
					t.Errorf("%s: error %v, want %q", what, verr, *x.Error)
				}
				continue
			}
			if verr != nil {
				t.Errorf("%s: unexpected error %v", what, verr)
				continue
			}
			got, _ := out.(*pyval.Dict).GetStr("selection")
			if !sameJSON(t, got, x.OK) {
				t.Errorf("%s: got %s, want %s", what, pyval.Repr(got), x.OK)
			}
		}
	}
	t.Logf("%d checks", n)
}
