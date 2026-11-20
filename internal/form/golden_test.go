package form

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// schemas are tools/golden/form_cases.py's SCHEMAS.
func schemas() map[string]*Schema {
	req, opt, def, reqDef := schema.Required, schema.Optional, schema.Default, schema.RequiredDefault
	d := pyval.DictOf
	return map[string]*Schema{
		"basic": New(
			F(req("name"), String),
			F(def("enabled", true), Boolean),
			F(opt("count"), All(CoerceInt, Range(int64(1), int64(10)))),
			F(def("ratio", 0.5), All(CoerceFloat, Range(int64(0), nil), Clamp(0.1, int64(1)))),
			F(reqDef("mode", "a"), In("a", "b")),
			F(opt("labelled"), InLabelled([2]any{"x", "Ex"}, [2]any{"y", "Why"})),
			F(opt("maybe"), Maybe(CoerceInt)),
			F(opt("plain_str"), Str),
			F(opt("plain_int"), Int),
			F(opt("plain_bool"), Bool),
			F(opt("plain_float"), Float),
			F(opt("const"), Constant("fixed")),
			F(opt("length"), All(Str, Length(2, 5))),
			F(opt("positive"), PositiveInt),
			Field{Key: opt("host"), Value: Str, Description: d("suggested_value", "localhost")},
		),
		"selectors": New(
			F(req("entities"), Sel("entity", d("domain", "sensor", "multiple", true))),
			F(def("hide_members", false), Sel("boolean", nil)),
			F(req("type"), Sel("select", d("options", pyval.NewList("min", "max", "mean"), "translation_key", "type", "mode", "dropdown"))),
			F(def("round_digits", int64(2)), Sel("number", d("min", int64(0), "max", int64(6), "mode", "box"))),
			F(opt("state"), Sel("template", nil)),
			F(opt("delay"), Sel("duration", nil)),
			F(opt("device_class"), Sel("device_class", d("domain", "sensor"))),
			F(opt("unit"), Sel("unit_of_measurement", nil)),
			F(opt("state_class"), Sel("state_class", nil)),
			F(opt("device_id"), Sel("device", nil)),
			F(opt("press"), Sel("action", nil)),
		),
		"sections": New(
			F(req("broker"), Str),
			F(def("port", int64(1883)), PositiveInt),
			F(opt("username"), Sel("text", nil)),
			Field{Key: req("password"), Value: Sel("text", d("type", "password")), Secret: true},
			F(opt("advanced"), Section(New(
				F(def("keepalive", int64(60)), All(CoerceInt, Range(int64(15), nil))),
				Field{Key: opt("client_key"), Value: Sel("file", d("accept", ".key,application/pkcs8")), Secret: true},
			), true)),
			F(req("other"), Section(New(F(def("discovery", true), Boolean)), false)),
		),
		"empty": New(),
	}
}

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

func check(t *testing.T, what string, got any, want json.RawMessage) {
	t.Helper()
	w, err := pyval.FromJSON(want)
	if err != nil {
		t.Fatal(err)
	}
	g, _ := pyval.Orjson(jsonable(got))
	wb, _ := pyval.Orjson(w)
	if string(g) != string(wb) {
		t.Errorf("%s:\n got %s\nwant %s", what, g, wb)
	}
}

// TestGolden replays tools/golden/form_cases.py.
func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/schema/form.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Schema     string          `json:"schema"`
		Serialized json.RawMessage `json:"serialized"`
		Suggested  []struct {
			Values     json.RawMessage `json:"values"`
			Serialized json.RawMessage `json:"serialized"`
		} `json:"suggested"`
		Inputs []struct {
			Input        json.RawMessage `json:"input"`
			OK           json.RawMessage `json:"ok"`
			Error        *string         `json:"error"`
			SchemaErrors json.RawMessage `json:"schema_errors"`
		} `json:"inputs"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	all := schemas()
	for _, c := range cases {
		s := all[c.Schema]
		check(t, c.Schema+" serialized", s.Serialize(), c.Serialized)
		for _, sg := range c.Suggested {
			v, _ := pyval.FromJSON(sg.Values)
			values, _ := v.(*pyval.Dict)
			check(t, c.Schema+" suggested "+string(sg.Values), s.WithSuggested(values).Serialize(), sg.Serialized)
		}
		for _, in := range c.Inputs {
			v, _ := pyval.FromJSON(in.Input)
			out, err := s.Validate(v)
			what := c.Schema + " input " + string(in.Input)
			if in.Error == nil {
				if err != nil {
					t.Errorf("%s: %v", what, err)
					continue
				}
				check(t, what, out, in.OK)
				continue
			}
			if err == nil || err.Error() != *in.Error {
				t.Errorf("%s: error %v, want %q", what, err, *in.Error)
			}
			check(t, what+" schema_errors", s.Errors(err), in.SchemaErrors)
		}
	}
}
