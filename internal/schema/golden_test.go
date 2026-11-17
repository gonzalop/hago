package schema_test

import (
	"encoding/json"
	"math"
	"os"
	"testing"

	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	//revive:disable-next-line:dot-imports // the schemas read like probatio's
	. "github.com/gonzalop/hago/internal/schema"
)

// LightTurnOnFields is LIGHT_TURN_ON_SCHEMA, the richest stage-1 schema;
// the light package defines its own copy.
func lightTurnOn() []Field {
	transition := All(CoerceFloat, Clamp(int64(0), int64(6553)))
	brightness := All(CoerceInt, Clamp(int64(0), int64(255)))
	color := "Color descriptors"
	bytes := func(n int) Validator {
		vs := make([]Validator, n)
		for i := range vs {
			vs[i] = Byte
		}
		return All(CoerceTuple, ExactSequence(vs...))
	}
	return []Field{
		F(Exclusive("profile", color), String),
		F(Optional("transition"), transition),
		F(Exclusive("brightness", "brightness"), brightness),
		F(Exclusive("brightness_pct", "brightness"), All(CoerceFloat, Percentage)),
		F(Exclusive("brightness_step", "brightness"), All(CoerceInt, Clamp(int64(-255), int64(255)))),
		F(Exclusive("brightness_step_pct", "brightness"), All(CoerceFloat, Clamp(int64(-100), int64(100)))),
		F(Exclusive("color_name", color), String),
		F(Exclusive("color_temp_kelvin", color), PositiveInt),
		F(Exclusive("hs_color", color), All(CoerceTuple, ExactSequence(
			All(CoerceFloat, Range(RangeOpts{Min: int64(0), Max: int64(360)})),
			All(CoerceFloat, Percentage),
		))),
		F(Exclusive("rgb_color", color), bytes(3)),
		F(Exclusive("rgbw_color", color), bytes(4)),
		F(Exclusive("rgbww_color", color), bytes(5)),
		F(Exclusive("xy_color", color), All(CoerceTuple, ExactSequence(SmallFloat, SmallFloat))),
		F(Exclusive("white", color), Any(Literal(true), brightness)),
		F(Optional("flash"), InStr("short", "long")),
		F(Optional("effect"), String),
	}
}

func service(fields []Field) Validator {
	s := entity.ServiceSchema(fields, PreventExtra)
	return func(v any) (any, error) { return s(v.(*pyval.Dict)) }
}

func schemas() map[string]Validator {
	return map[string]Validator{
		"string":         String,
		"boolean":        Boolean,
		"byte":           Byte,
		"small_float":    SmallFloat,
		"positive_int":   PositiveInt,
		"positive_float": PositiveFloat,
		"bool":           Bool,
		"str":            Str,
		"int":            Int,
		"float":          Float,
		"coerce_float":   CoerceFloat,
		"coerce_int":     CoerceInt,
		"coerce_str":     CoerceStr,
		"coerce_tuple":   CoerceTuple,
		"range":          Range(RangeOpts{Min: int64(0), Max: int64(360)}),
		"range_excl":     Range(RangeOpts{Min: int64(0), Max: int64(10), MinExcluded: true, MaxExcluded: true}),
		"clamp":          All(CoerceInt, Clamp(int64(0), int64(255))),
		"percentage":     All(CoerceFloat, Percentage),
		"in":             InStr("short", "long"),
		"lower_in":       All(Lower, InStr("a", "b")),
		"any_true":       Any(Literal(true), All(CoerceInt, Clamp(int64(0), int64(255)))),
		"any_float":      Any(CoerceFloat),
		"exact":          All(CoerceTuple, ExactSequence(Byte, Byte, Byte)),
		"exact_hs": All(CoerceTuple, ExactSequence(
			All(CoerceFloat, Range(RangeOpts{Min: int64(0), Max: int64(360)})),
			All(CoerceFloat, Percentage),
		)),
		"ensure_list_nonempty": All(EnsureList, NonEmpty, ListOf(Str)),
		"list_str":             ListOf(Str),
		"dict": NewDict(PreventExtra,
			F(Required("a"), Int),
			F(Default("b", true), Bool),
			F(Optional("c"), String),
		).Validate,
		"dict_extra":  NewDict(AllowExtra, F(Required("a"), Int)).Validate,
		"dict_remove": NewDict(RemoveExtra, F(Required("a"), Int)).Validate,
		"exclusive": NewDict(PreventExtra,
			F(Exclusive("x", "g"), Int), F(Exclusive("y", "g"), Int), F(Optional("z"), Int),
		).Validate,
		"inclusive": NewDict(PreventExtra,
			F(Inclusive("lat", "loc"), Float), F(Inclusive("lon", "loc"), Float),
		).Validate,
		"at_least_one": All(
			NewDict(PreventExtra, F(Optional("x"), Int), F(Optional("y"), Int)).Validate,
			AtLeastOneKey("x", "y"),
		),
		"light_turn_on":    service(lightTurnOn()),
		"light_turn_off":   service([]Field{lightTurnOn()[1], F(Optional("flash"), InStr("short", "long"))}),
		"number_set_value": service([]Field{F(Required("value"), CoerceFloat)}),
		"select_previous":  service([]Field{F(Default("cycle", true), Bool)}),
	}
}

// jsonable mirrors the generator: tuples as lists, NaN/inf as strings.
func jsonable(v any) any {
	switch x := v.(type) {
	case pyval.Tuple:
		return pyval.NewList(jsonableAll(x)...)
	case *pyval.List:
		return pyval.NewList(jsonableAll(x.Items)...)
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(k, jsonable(val))
		}
		return out
	case float64:
		switch {
		case math.IsNaN(x):
			return "NaN"
		case math.IsInf(x, 1):
			return "Infinity"
		case math.IsInf(x, -1):
			return "-Infinity"
		}
	}
	return v
}

func jsonableAll(xs []any) []any {
	out := make([]any, len(xs))
	for i, x := range xs {
		out[i] = jsonable(x)
	}
	return out
}

func TestGoldenProbatio(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/schema/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Schema string          `json:"schema"`
		Value  json.RawMessage `json:"value"`
		OK     json.RawMessage `json:"ok"`
		Error  *string         `json:"error"`
		Path   []any           `json:"path"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	all := schemas()
	failed := 0
	for _, c := range cases {
		in, err := pyval.FromJSON(c.Value)
		if err != nil {
			t.Fatal(err)
		}
		out, verr := all[c.Schema](in)
		name := c.Schema + " " + string(c.Value)
		if c.Error != nil {
			if verr == nil || verr.Error() != *c.Error {
				failed++
				t.Errorf("%s: error %v, want %q", name, verr, *c.Error)
			}
			continue
		}
		if verr != nil {
			failed++
			t.Errorf("%s: unexpected error %v", name, verr)
			continue
		}
		want, _ := pyval.FromJSON(c.OK)
		g, _ := pyval.Orjson(jsonable(out))
		w, _ := pyval.Orjson(want)
		if string(g) != string(w) {
			failed++
			t.Errorf("%s: got %s, want %s", name, g, w)
		}
	}
	t.Logf("%d/%d cases match", len(cases)-failed, len(cases))
}

func TestCloseMatches(t *testing.T) {
	// difflib.get_close_matches with probatio's 0.7 cutoff.
	cases := []struct {
		word string
		pool []string
		want []string
	}{
		{"Short", []string{"short", "long"}, []string{"short"}},
		{"brigthness", []string{"brightness", "brightness_pct", "transition"}, []string{"brightness", "brightness_pct"}},
		{"nmae", []string{"name"}, []string{"name"}},
		{"rid", []string{"red"}, nil},
	}
	for _, c := range cases {
		got := CloseMatchesForTest(c.word, c.pool)
		if len(got) != len(c.want) {
			t.Errorf("%s: %v want %v", c.word, got, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%s: %v want %v", c.word, got, c.want)
			}
		}
	}
}
