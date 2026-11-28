package homekitcontroller

import "testing"

func TestConvertValue(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	// Ecobee TargetTemperature: 7.2..33.3 step 0.1.
	tgt := Characteristic{Format: "float", MinValue: f(7.2), MaxValue: f(33.3), MinStep: f(0.1)}
	intCh := Characteristic{Format: "uint8", MinValue: f(0), MaxValue: f(3), MinStep: f(1)}
	half := Characteristic{Format: "float", MinValue: f(10), MaxValue: f(38), MinStep: f(0.5)}
	cases := []struct {
		ch   Characteristic
		in   any
		want any
	}{
		{tgt, (70.0 - 32) * 5 / 9, 21.1}, // 70°F
		{tgt, (72.0 - 32) * 5 / 9, 22.2}, // 72°F
		{tgt, 50.0, 33.3},                // clamped high
		{tgt, 0.0, 7.2},                  // clamped low
		{half, 21.25, 21.5},              // half rounds up
		{intCh, 2.0, 2},                  // integer format
		{intCh, 9, 3},                    // clamped int
		{Characteristic{Format: "bool"}, true, 1},
		{Characteristic{Format: "bool"}, false, 0},
		{Characteristic{Format: "string"}, "x", "x"},
	}
	for _, c := range cases {
		if got := convertValue(c.ch, c.in); got != c.want {
			t.Errorf("convertValue(%+v, %v) = %#v, want %#v", c.ch, c.in, got, c.want)
		}
	}
}
