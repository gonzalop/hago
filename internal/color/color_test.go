package color

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

type goldenCase struct {
	Fn     string          `json:"fn"`
	Args   json.RawMessage `json:"args"`
	Result json.RawMessage `json:"result"`
	Error  *string         `json:"error"`
}

// decode turns the generator's encoding into Go values: int64, float64,
// string, []any, Gamut and XYPoint.
func decode(t *testing.T, v any) any {
	t.Helper()
	switch x := v.(type) {
	case json.Number:
		n, err := x.Int64()
		if err != nil {
			t.Fatalf("number %s", x)
		}
		return n
	case map[string]any:
		if f, ok := x["f"]; ok {
			v, err := pyval.ParseFloat(f.(string))
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		if p, ok := x["point"]; ok {
			l := p.([]any)
			return XYPoint{num(decode(t, l[0])), num(decode(t, l[1]))}
		}
		if g, ok := x["gamut"]; ok {
			var pts [3]XYPoint
			for i, p := range g.([]any) {
				l := p.([]any)
				pts[i] = XYPoint{num(decode(t, l[0])), num(decode(t, l[1]))}
			}
			return Gamut{pts[0], pts[1], pts[2]}
		}
		t.Fatalf("unknown object %v", x)
	case []any:
		out := make([]any, len(x))
		for i, it := range x {
			out[i] = decode(t, it)
		}
		return out
	}
	return v
}

func num(v any) float64 {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case float64:
		return x
	case int:
		return float64(x)
	case bool:
		if x {
			return 1
		}
		return 0
	}
	panic(fmt.Sprintf("not a number: %#v", v))
}

func xy(v any) [2]float64 {
	l := v.([]any)
	return [2]float64{num(l[0]), num(l[1])}
}

func ints(v any) []any {
	var l []int
	switch x := v.(type) {
	case []int:
		l = x
	case [3]int:
		l = x[:]
	case [4]int:
		l = x[:]
	case [5]int:
		l = x[:]
	}
	var out []any
	for _, x := range l {
		out = append(out, int64(x))
	}
	return out
}

func floats(v []float64) []any {
	var out []any
	for _, x := range v {
		out = append(out, x)
	}
	return out
}

// call runs the Go port of a color.py function on decoded args.
func call(fn string, a []any) (any, error) {
	f := func(i int) float64 { return num(a[i]) }
	gamut := func(i int) (Gamut, bool) {
		if len(a) > i {
			return a[i].(Gamut), true
		}
		return Gamut{}, false
	}
	switch fn {
	case "color_name_to_rgb":
		rgb, err := NameToRGB(a[0].(string))
		return ints(rgb), err
	case "color_RGB_to_xy":
		if g, ok := gamut(3); ok {
			r, err := RGBToXYGamut(f(0), f(1), f(2), g)
			return floats(r[:]), err
		}
		r := RGBToXY(f(0), f(1), f(2))
		return floats(r[:]), nil
	case "color_RGB_to_xy_brightness":
		if g, ok := gamut(3); ok {
			x, y, b, err := RGBToXYBrightnessGamut(f(0), f(1), f(2), g)
			return []any{x, y, int64(b)}, err
		}
		x, y, b := RGBToXYBrightness(f(0), f(1), f(2))
		return []any{x, y, int64(b)}, nil
	case "color_xy_to_RGB":
		if g, ok := gamut(2); ok {
			r, err := XYToRGBGamut(f(0), f(1), g)
			return ints(r), err
		}
		return ints(XYToRGB(f(0), f(1))), nil
	case "color_xy_brightness_to_RGB":
		return ints(XYBrightnessToRGB(f(0), f(1), f(2))), nil
	case "color_xy_to_hs":
		if g, ok := gamut(2); ok {
			r, err := XYToHSGamut(f(0), f(1), g)
			return floats(r[:]), err
		}
		r := XYToHS(f(0), f(1))
		return floats(r[:]), nil
	case "color_hs_to_xy":
		if g, ok := gamut(2); ok {
			r, err := HSToXYGamut(f(0), f(1), g)
			return floats(r[:]), err
		}
		r := HSToXY(f(0), f(1))
		return floats(r[:]), nil
	case "color_hsb_to_RGB":
		return ints(HSBToRGB(f(0), f(1), f(2))), nil
	case "color_RGB_to_hsv":
		r := RGBToHSV(f(0), f(1), f(2))
		return floats(r[:]), nil
	case "color_RGB_to_hs":
		r := RGBToHS(f(0), f(1), f(2))
		return floats(r[:]), nil
	case "color_hsv_to_RGB":
		return ints(HSVToRGB(f(0), f(1), f(2))), nil
	case "color_hs_to_RGB":
		return ints(HSToRGB(f(0), f(1))), nil
	case "match_max_scale":
		in, out := a[0].([]any), a[1].([]any)
		fi, fo := make([]float64, len(in)), make([]float64, len(out))
		for i, v := range in {
			fi[i] = num(v)
		}
		for i, v := range out {
			fo[i] = num(v)
		}
		return ints(MatchMaxScale(fi, fo)), nil
	case "color_rgb_to_rgbw":
		return ints(RGBToRGBW(f(0), f(1), f(2))), nil
	case "color_rgbw_to_rgb":
		return ints(RGBWToRGB(f(0), f(1), f(2), f(3))), nil
	case "color_rgb_to_rgbww":
		r, err := RGBToRGBWW(f(0), f(1), f(2), f(3), f(4))
		return ints(r), err
	case "color_rgbww_to_rgb":
		r, err := RGBWWToRGB(f(0), f(1), f(2), f(3), f(4), f(5), f(6))
		return ints(r), err
	case "color_rgb_to_hex":
		return RGBToHex(int(f(0)), int(f(1)), int(f(2))), nil
	case "rgb_hex_to_rgb_list":
		r, err := RGBHexToRGBList(a[0].(string))
		return ints(r), err
	case "color_temperature_to_hs":
		r := TemperatureToHS(f(0))
		return floats(r[:]), nil
	case "color_temperature_to_rgb":
		r := TemperatureToRGB(f(0))
		return floats(r[:]), nil
	case "color_temperature_to_rgbww":
		r, err := TemperatureToRGBWW(f(0), f(1), f(2), f(3))
		return ints(r), err
	case "rgbww_to_color_temperature":
		l := a[0].([]any)
		var w [5]float64
		for i := range w {
			w[i] = num(l[i])
		}
		k, b, err := RGBWWToColorTemperature(w, f(1), f(2))
		return []any{int64(k), int64(b)}, err
	case "_white_levels_to_color_temperature":
		k, b, err := WhiteLevelsToColorTemperature(f(0), f(1), f(2), f(3))
		return []any{int64(k), int64(b)}, err
	case "color_xy_to_temperature":
		k, err := XYToTemperature(f(0), f(1))
		return int64(k), err
	case "color_temperature_mired_to_kelvin":
		k, err := MiredToKelvin(f(0))
		return int64(k), err
	case "color_temperature_kelvin_to_mired":
		k, err := KelvinToMired(f(0))
		return int64(k), err
	case "cross_product":
		return CrossProduct(a[0].(XYPoint), a[1].(XYPoint)), nil
	case "get_distance_between_two_points":
		return DistanceBetweenTwoPoints(a[0].(XYPoint), a[1].(XYPoint)), nil
	case "get_closest_point_to_line":
		p, err := ClosestPointToLine(a[0].(XYPoint), a[1].(XYPoint), a[2].(XYPoint))
		return p, err
	case "get_closest_point_to_point":
		g, _ := gamut(1)
		p, err := ClosestPointToPoint(xy(a[0]), g)
		return floats(p[:]), err
	case "check_point_in_lamps_reach":
		g, _ := gamut(1)
		return PointInLampsReach(xy(a[0]), g)
	case "check_valid_gamut":
		return ValidGamut(a[0].(Gamut)), nil
	case "brightness_to_value":
		return BrightnessToValue(xy(a[0]), f(1)), nil
	case "value_to_brightness":
		return int64(ValueToBrightness(xy(a[0]), f(1))), nil
	case "scale_to_ranged_value":
		return ScaleToRangedValue(xy(a[0]), xy(a[1]), f(2)), nil
	case "scale_ranged_value_to_int_range":
		return int64(ScaleRangedValueToIntRange(xy(a[0]), xy(a[1]), f(2))), nil
	case "states_in_range":
		return StatesInRange(xy(a[0])), nil
	case "int_states_in_range":
		return int64(IntStatesInRange(xy(a[0]))), nil
	}
	return nil, fmt.Errorf("unknown function %s", fn)
}

// same compares numbers by value (bit-exact for floats; an int and a float
// of the same value are equal, as Python mixes them freely here).
func same(got, want any) bool {
	switch w := want.(type) {
	case []any:
		var g []any
		switch x := got.(type) {
		case []any:
			g = x
		case XYPoint:
			g = []any{x.X, x.Y}
		default:
			return false
		}
		if len(g) != len(w) {
			return false
		}
		for i := range w {
			if !same(g[i], w[i]) {
				return false
			}
		}
		return true
	case map[string]any:
		return false
	case XYPoint:
		return same(got, []any{w.X, w.Y})
	case int64, float64:
		switch got.(type) {
		case int64, float64:
		default:
			return false
		}
		a, b := num(got), num(want)
		if math.IsNaN(a) || math.IsNaN(b) {
			return math.IsNaN(a) && math.IsNaN(b)
		}
		return math.Float64bits(a) == math.Float64bits(b) || (a == 0 && b == 0)
	}
	return got == want
}

func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/platform/color.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var cases []goldenCase
	if err := dec.Decode(&cases); err != nil {
		t.Fatal(err)
	}
	parse := func(r json.RawMessage) any {
		d := json.NewDecoder(bytes.NewReader(r))
		d.UseNumber()
		var v any
		if err := d.Decode(&v); err != nil {
			t.Fatal(err)
		}
		return decode(t, v)
	}
	fails := 0
	for _, c := range cases {
		args := parse(c.Args).([]any)
		got, err := call(c.Fn, args)
		label := fmt.Sprintf("%s%s", c.Fn, strings.TrimPrefix(string(c.Args), ""))
		if c.Error != nil {
			var pe *Error
			if !errors.As(err, &pe) || pe.Kind+": "+pe.Msg != *c.Error {
				fails++
				t.Errorf("%s: error %v, want %s", label, err, *c.Error)
			}
			continue
		}
		if err != nil {
			fails++
			t.Errorf("%s: unexpected error %v", label, err)
			continue
		}
		if want := parse(c.Result); !same(got, want) {
			fails++
			t.Errorf("%s: got %v, want %v", label, got, want)
		}
		if fails > 50 {
			t.Fatal("too many failures")
		}
	}
	t.Logf("%d cases", len(cases))
}
