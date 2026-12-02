package inputnumber

import (
	"context"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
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

func TestValidateServicesUpdateConfigAndLoadData(t *testing.T) {
	// validate: min >= max
	if _, err := validate(pyval.DictOf("min", 10.0, "max", 10.0)); err == nil {
		t.Fatal("expected error when min >= max")
	}
	// validate: initial out of range
	if _, err := validate(pyval.DictOf("min", 0.0, "max", 10.0, "initial", 12.0)); err == nil {
		t.Fatal("expected error when initial > max")
	}
	// validate: invalid unit for device_class
	if _, err := validate(pyval.DictOf("min", 0.0, "max", 10.0, "device_class", "temperature", "unit_of_measurement", "km")); err == nil || !strings.Contains(err.Error(), "not valid for device class") {
		t.Fatalf("invalid unit err = %v, want device class error", err)
	}
	// validate: valid unit for device_class
	if _, err := validate(pyval.DictOf("min", 0.0, "max", 10.0, "device_class", "temperature", "unit_of_measurement", "°C")); err != nil {
		t.Fatalf("valid unit unexpected err: %v", err)
	}

	env := platformtest.NewEnv(t)
	c := env.M.NewComponent(Domain, 0)
	e := newInputNumber(pyval.DictOf("id", "level", "name", "Level", "min", 0.0, "max", 10.0, "step", 3.0, "mode", "slider", "initial", 5.0), true).(*InputNumber)
	if err := c.AddEntities(context.Background(), []entity.Entity{e}, false); err != nil {
		t.Fatal(err)
	}

	// setValue valid + out-of-range error
	if _, err := setValue(context.Background(), e, &core.ServiceCall{Data: pyval.DictOf("value", 7.0)}); err != nil {
		t.Fatalf("setValue(7.0): %v", err)
	}
	if s := env.Hass.States.Get("input_number.level"); s == nil || s.State != "7.0" {
		t.Fatalf("state after setValue = %v, want 7.0", s)
	}
	if _, err := setValue(context.Background(), e, &core.ServiceCall{Data: pyval.DictOf("value", 15.0)}); err == nil {
		t.Fatal("expected range error for setValue(15.0)")
	}

	// step increment/decrement clamping
	e.step(1) // 7 + 3 = 10
	e.step(1) // clamped to 10
	if s := env.Hass.States.Get("input_number.level"); s == nil || s.State != "10.0" {
		t.Fatalf("state after increment clamp = %v, want 10.0", s)
	}
	e.step(-1) // 7
	e.step(-1) // 4
	e.step(-1) // 1
	e.step(-1) // clamped to 0
	if s := env.Hass.States.Get("input_number.level"); s == nil || s.State != "0.0" {
		t.Fatalf("state after decrement clamp = %v, want 0.0", s)
	}

	// UpdateConfig narrows range and clamps current value
	e.UpdateConfig(pyval.DictOf("id", "level", "name", "Level", "min", 2.0, "max", 5.0, "step", 1.0, "mode", "box"))
	if s := env.Hass.States.Get("input_number.level"); s == nil || s.State != "2.0" {
		t.Fatalf("state after UpdateConfig min clamp = %v, want 2.0", s)
	}
	_ = e.SetNativeValue(context.Background(), 5.0)
	e.UpdateConfig(pyval.DictOf("id", "level", "name", "Level", "min", 2.0, "max", 4.0, "step", 1.0, "mode", "box"))
	if s := env.Hass.States.Get("input_number.level"); s == nil || s.State != "4.0" {
		t.Fatalf("state after UpdateConfig max clamp = %v, want 4.0", s)
	}

	// loadData strips legacy "initial" field from stored items
	st := storage.New(env.Hass, 1, 1, Domain, storage.Options{})
	if err := st.Save(pyval.DictOf("items", pyval.NewList(pyval.DictOf("id", "a", "name", "A", "min", 0.0, "max", 10.0, "initial", 5.0)))); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadData(st)
	if err != nil {
		t.Fatalf("loadData: %v", err)
	}
	itemsVal, _ := loaded.(*pyval.Dict).GetStr("items")
	item := itemsVal.(*pyval.List).Items[0].(*pyval.Dict)
	if _, hasInitial := item.GetStr("initial"); hasInitial {
		t.Fatalf("loadData did not strip initial: %v", item)
	}
}
