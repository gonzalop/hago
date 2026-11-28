package homekitcontroller

import (
	"testing"

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/pyval"
)

// ecobeeThermostat is the thermostat service of the user's ecobee (limits
// and iids from its pairing's entity map), in the given target mode.
func ecobeeThermostat(mode, curMode, fanState int) *hkThermostat {
	f := func(v float64) *float64 { return &v }
	ch := func(iid int, typ string, v any, lo, hi, step float64) Characteristic {
		return Characteristic{IID: iid, Type: typ, Value: v, Format: "float", Perms: []string{"pr", "pw", "ev"},
			MinValue: f(lo), MaxValue: f(hi), MinStep: f(step)}
	}
	svc := Service{IID: 16, Type: "0000004A-0000-1000-8000-0026BB765291", Characteristics: []Characteristic{
		{IID: 17, Type: CharCurrentHeatingCooling, Value: curMode, Format: "uint8", Perms: []string{"pr", "ev"}, ValidValues: []int{0, 1, 2}},
		{IID: 18, Type: CharTargetHeatingCooling, Value: mode, Format: "uint8", Perms: []string{"pr", "pw", "ev"}, ValidValues: []int{0, 1, 2, 3}},
		ch(19, CharCurrentTemperature, 23.4, 0, 40, 0.1),
		ch(20, CharTargetTemperature, 20.6, 7.2, 33.3, 0.1),
		ch(22, CharCoolingThresholdTemp, 23.3, 18.3, 33.3, 0.1),
		ch(23, CharHeatingThresholdTemp, 20.5, 7.2, 26.1, 0.1),
		ch(25, CharTargetRelativeHumidity, 36.0, 0, 100, 1),
		{IID: 76, Type: CharCurrentFanState, Value: fanState, Format: "uint8", Perms: []string{"pr", "ev"}},
	}}
	return newHKThermostat(&hkDevice{uniqueID: "AA:BB"}, Accessory{AID: 1, Services: []Service{svc}}, svc, nil)
}

func fp(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func TestThermostatModeAttributes(t *testing.T) {
	cases := []struct {
		mode              int
		target, low, high any
		minT, maxT        float64
		minSet, maxSet    bool
	}{
		{1, 20.6, nil, nil, 7.2, 33.3, true, true},  // heat
		{2, 20.6, nil, nil, 7.2, 33.3, true, true},  // cool
		{3, nil, 20.5, 23.3, 7.2, 33.3, true, true}, // heat_cool: thresholds
		{0, nil, nil, nil, 0, 0, false, false},      // off: defaults
	}
	for _, c := range cases {
		e := ecobeeThermostat(c.mode, 0, 0)
		if got := fp(e.AttrNativeTargetTemperature); got != c.target {
			t.Errorf("mode %d: target = %v, want %v", c.mode, got, c.target)
		}
		if got := fp(e.AttrNativeTargetTemperatureLow); got != c.low {
			t.Errorf("mode %d: low = %v, want %v", c.mode, got, c.low)
		}
		if got := fp(e.AttrNativeTargetTemperatureHigh); got != c.high {
			t.Errorf("mode %d: high = %v, want %v", c.mode, got, c.high)
		}
		if v, ok := e.AttrMinTemp.Get(); ok != c.minSet || v != c.minT {
			t.Errorf("mode %d: min_temp = %v,%v, want %v,%v", c.mode, v, ok, c.minT, c.minSet)
		}
		if v, ok := e.AttrMaxTemp.Get(); ok != c.maxSet || v != c.maxT {
			t.Errorf("mode %d: max_temp = %v,%v, want %v,%v", c.mode, v, ok, c.maxT, c.maxSet)
		}
	}
	// heat_cool min/max come from the thresholds: heating min, cooling max.
	e := ecobeeThermostat(3, 0, 0)
	e.heatMin, e.coolMax = new(10.0), new(30.0)
	e.derive()
	if lo, _ := e.AttrMinTemp.Get(); lo != 10 {
		t.Errorf("heat_cool min_temp = %v, want 10", lo)
	}
	if hi, _ := e.AttrMaxTemp.Get(); hi != 30 {
		t.Errorf("heat_cool max_temp = %v, want 30", hi)
	}
	// Switching mode re-derives.
	e = ecobeeThermostat(1, 0, 0)
	e.applyValues(map[CharID]any{{AID: 1, IID: 18}: 3})
	if e.AttrNativeTargetTemperature != nil || fp(e.AttrNativeTargetTemperatureLow) != 20.5 {
		t.Errorf("after heat_cool: target %v low %v", fp(e.AttrNativeTargetTemperature), fp(e.AttrNativeTargetTemperatureLow))
	}
}

func TestThermostatHVACAction(t *testing.T) {
	cases := []struct {
		mode, cur, fan int
		want           string
	}{
		{1, 1, 0, "heating"},
		{2, 2, 0, "cooling"},
		{1, 0, 0, "idle"},
		{1, 0, 2, "fan"}, // idle with the fan blowing
		{1, 1, 2, "heating"},
		{0, 0, 0, "idle"}, // off is idle, not "off"
		{0, 1, 0, "idle"}, // off overrides a stale heating
		{0, 0, 2, "fan"},
	}
	for _, c := range cases {
		e := ecobeeThermostat(c.mode, c.cur, c.fan)
		if e.AttrHVACAction == nil || *e.AttrHVACAction != c.want {
			t.Errorf("mode %d cur %d fan %d: hvac_action = %v, want %q", c.mode, c.cur, c.fan, e.AttrHVACAction, c.want)
		}
	}
}

func TestThermostatTemperatureUpdates(t *testing.T) {
	type upd = map[int]any
	cases := []struct {
		name string
		mode int
		kw   *pyval.Dict
		want upd
	}{
		{"heat target", 1, pyval.DictOf(climate.AttrTemperature, 21.0), upd{20: 21.0}},
		{"heat ignores range", 1, pyval.DictOf(climate.AttrTargetTempLow, 19.0, climate.AttrTargetTempHigh, 24.0), upd{}},
		{"heat_cool range+midpoint", 3, pyval.DictOf(climate.AttrTargetTempLow, 19.0, climate.AttrTargetTempHigh, 24.0),
			upd{23: 19.0, 22: 24.0, 20: 21.5}},
		{"heat_cool range+target", 3, pyval.DictOf(climate.AttrTargetTempLow, 19.0, climate.AttrTargetTempHigh, 24.0, climate.AttrTemperature, 22.0),
			upd{23: 19.0, 22: 24.0, 20: 22.0}},
		{"heat_cool target only", 3, pyval.DictOf(climate.AttrTemperature, 22.0), upd{20: 22.0}},
		{"mode change to heat_cool", 1, pyval.DictOf(climate.AttrHVACMode, climate.HVACHeatCool,
			climate.AttrTargetTempLow, 19.0, climate.AttrTargetTempHigh, 24.0), upd{18: 3, 23: 19.0, 22: 24.0, 20: 21.5}},
		{"same mode not written", 1, pyval.DictOf(climate.AttrHVACMode, climate.HVACHeat, climate.AttrTemperature, 21.0), upd{20: 21.0}},
	}
	for _, c := range cases {
		got := upd{}
		for _, u := range ecobeeThermostat(c.mode, 0, 0).temperatureUpdates(c.kw) {
			got[u.IID] = u.Value
		}
		if len(got) != len(c.want) {
			t.Errorf("%s: updates %v, want %v", c.name, got, c.want)
			continue
		}
		for k, v := range c.want {
			if got[k] != v {
				t.Errorf("%s: updates %v, want %v", c.name, got, c.want)
				break
			}
		}
	}
}

// TestThermostatNoStep: like HomeKitClimateEntity, the thermostat keeps the
// default target_temperature_step (not the characteristic's minStep).
func TestThermostatNoStep(t *testing.T) {
	if e := ecobeeThermostat(3, 0, 0); e.AttrTargetTemperatureStep != nil {
		t.Errorf("target_temperature_step = %v, want unset", *e.AttrTargetTemperatureStep)
	}
}

func TestThermostatTargetHumidity(t *testing.T) {
	e := ecobeeThermostat(1, 0, 0)
	if e.AttrTargetHumidity != 36.0 {
		t.Errorf("target_humidity = %v, want 36", e.AttrTargetHumidity)
	}
	if v, _ := e.AttrMinHumidity.Get(); v != 0 {
		t.Errorf("min_humidity = %v, want 0", v)
	}
	if v, _ := e.AttrMaxHumidity.Get(); v != 100 {
		t.Errorf("max_humidity = %v, want 100", v)
	}
	if *e.Attr.SupportedFeatures&climate.FeatureTargetHumidity == 0 {
		t.Error("TARGET_HUMIDITY not supported")
	}
	e.applyValues(map[CharID]any{{AID: 1, IID: 25}: 45})
	if e.AttrTargetHumidity != 45.0 {
		t.Errorf("target_humidity after update = %v, want 45", e.AttrTargetHumidity)
	}
}
