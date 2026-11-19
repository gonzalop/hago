package number

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/units"
)

type goldenNumber struct {
	Entity
}

func (g *goldenNumber) PyClass() string { return "<class 'abc.GoldenNumberEntity'>" }

// goldenSetter implements async_set_native_value.
type goldenSetter struct {
	goldenNumber
	rec *platformtest.Recorder
}

func (g *goldenSetter) SetNativeValue(_ context.Context, v float64) error {
	return g.rec.Invoke("async_set_native_value", pyval.NewList(v))
}

func jsonF(v any) *float64 { return platformtest.OptFloat(v) }

func (g *goldenNumber) SetAttr(name string, v any) bool {
	switch name {
	case "native_value":
		g.AttrNativeValue = jsonF(v)
	case "native_min_value":
		g.AttrNativeMinValue = entity.Set(*jsonF(v))
	case "native_max_value":
		g.AttrNativeMaxValue = entity.Set(*jsonF(v))
	case "native_step":
		g.AttrNativeStep = entity.Set(jsonF(v))
	case "mode":
		g.AttrMode = entity.Set(v.(string))
	case "native_unit_of_measurement":
		g.AttrNativeUnitOfMeasurement = entity.Set(platformtest.OptStr(v))
	default:
		return false
	}
	return true
}

func factory(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
	var e platformtest.Settable
	var base *goldenNumber
	_, hasSet := spec.Methods["async_set_native_value"]
	_, raises := spec.Raise["async_set_native_value"]
	if hasSet || raises {
		g := &goldenSetter{rec: rec}
		e, base = g, &g.goldenNumber
	} else {
		g := &goldenNumber{}
		e, base = g, g
	}
	if spec.Description != nil {
		d := &Description{}
		b := platformtest.BaseDescription(t, spec.Description, func(k string, v any) bool {
			switch k {
			case "native_min_value":
				d.NativeMinValue = jsonF(v)
			case "native_max_value":
				d.NativeMaxValue = jsonF(v)
			case "native_step":
				d.NativeStep = jsonF(v)
			case "mode":
				d.Mode = platformtest.OptStr(v)
			case "native_unit_of_measurement":
				d.NativeUnitOfMeasurement = platformtest.OptStr(v)
			default:
				return false
			}
			return true
		})
		d.Description = *b
		base.SetDescription(d)
	}
	return e
}

func TestGolden(t *testing.T) {
	platformtest.ReplayExt(t, "number", Domain, Setup, factory, platformtest.ExtOptions{
		UnitSystem: func(env *platformtest.Env, key string, _ bool) {
			s, err := units.SystemFor(key)
			if err != nil {
				t.Fatal(err)
			}
			units.SetFor(env.Hass, s)
		},
	})
}

func TestExtraGolden(t *testing.T) {
	var g struct {
		StoredData struct {
			AsDict   []json.RawMessage    `json:"as_dict"`
			FromDict [][2]json.RawMessage `json:"from_dict"`
		} `json:"stored_data"`
		Decimals [][4]float64 `json:"decimals"`
	}
	platformtest.LoadExt(t, "number", &g)
	f := func(x float64) *float64 { return &x }
	data := []*ExtraStoredData{
		{NativeMaxValue: f(100), NativeMinValue: f(0)},
		{NativeMaxValue: f(10.5), NativeMinValue: f(-1), NativeStep: f(0.5), NativeUnitOfMeasurement: new("W"), NativeValue: f(3.25)},
	}
	check := func(label string, got any, want json.RawMessage) {
		wv, _ := pyval.FromJSON(want)
		gb, _ := pyval.Orjson(got)
		wb, _ := pyval.Orjson(wv)
		if string(gb) != string(wb) {
			t.Errorf("%s: got %s want %s", label, gb, wb)
		}
	}
	for i, d := range data {
		check("as_dict", d.AsDict(), g.StoredData.AsDict[i])
	}
	for _, c := range g.StoredData.FromDict {
		in, _ := pyval.FromJSON(c[0])
		var got any
		if r := ExtraStoredDataFromDict(in.(*pyval.Dict)); r != nil {
			got = r.AsDict()
		}
		check("from_dict "+string(c[0]), got, c[1])
	}
	for _, c := range g.Decimals {
		p := int(c[1])
		if got := FloorDecimal(c[0], p); got != c[2] {
			t.Errorf("floor_decimal(%v, %d) = %v, want %v", c[0], p, got, c[2])
		}
		if got := CeilDecimal(c[0], p); got != c[3] {
			t.Errorf("ceil_decimal(%v, %d) = %v, want %v", c[0], p, got, c[3])
		}
	}
}

func TestDeviceClassesSchema(t *testing.T) {
	if v, err := DeviceClassesSchema("Temperature"); err != nil || pyval.Repr(v) != "<NumberDeviceClass.TEMPERATURE: 'temperature'>" {
		t.Fatal(v, err)
	}
}

func TestRestoreEntityExtraData(t *testing.T) {
	e := &RestoreEntity{}
	v := 3.0
	e.AttrNativeValue = &v
	e.AttrNativeMaxValue = entity.Set(10.0)
	x, err := e.ExtraRestoreStateData()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := pyval.Orjson(x.AsDict())
	if string(b) != `{"native_max_value":10.0,"native_min_value":0.0,"native_step":null,"native_unit_of_measurement":null,"native_value":3.0}` {
		t.Fatal(string(b))
	}
	if e.LastNumberData() != nil {
		t.Fatal("not added: no last data")
	}
}
