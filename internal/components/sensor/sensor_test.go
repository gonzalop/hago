package sensor

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

type goldenSensor struct {
	Entity
	t *testing.T
}

func (g *goldenSensor) PyClass() string { return "<class 'abc.GoldenSensorEntity'>" }

// decode converts the golden's tagged values.
func decode(t *testing.T, v any) any {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return v
	}
	if x, ok := d.GetStr("__dt"); ok {
		dt, ok := dtutil.ParseDatetime(x.(string))
		if !ok {
			t.Fatalf("bad datetime %v", x)
		}
		return dt
	}
	if x, ok := d.GetStr("__date"); ok {
		dd, ok := dtutil.ParseDate(x.(string))
		if !ok {
			t.Fatalf("bad date %v", x)
		}
		return dd
	}
	if x, ok := d.GetStr("__dec"); ok {
		return Decimal(x.(string))
	}
	return v
}

func strList(v any) []string {
	l, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := []string{}
	for _, x := range l.Items {
		out = append(out, x.(string))
	}
	return out
}

func optInt(v any) *int {
	if v == nil {
		return nil
	}
	n := int(platformtest.Int(v))
	return &n
}

func optDT(t *testing.T, v any) *pyval.DateTime {
	if v == nil {
		return nil
	}
	dt := decode(t, v).(pyval.DateTime)
	return &dt
}

func newGolden(t *testing.T, spec platformtest.Spec) platformtest.Settable {
	g := &goldenSensor{}
	g.t = t
	if spec.Description != nil {
		d := &Description{}
		base := platformtest.BaseDescription(t, spec.Description, func(k string, v any) bool {
			switch k {
			case "native_unit_of_measurement":
				d.NativeUnitOfMeasurement = platformtest.OptStr(v)
			case "state_class":
				d.StateClass = platformtest.OptStr(v)
			case "suggested_display_precision":
				d.SuggestedDisplayPrecision = optInt(v)
			case "suggested_unit_of_measurement":
				d.SuggestedUnitOfMeasurement = platformtest.OptStr(v)
			case "options":
				d.Options = strList(v)
			case "last_reset":
				d.LastReset = optDT(t, v)
			default:
				return false
			}
			return true
		})
		d.Description = *base
		g.SetDescription(d)
	}
	return g
}

func (g *goldenSensor) SetAttr(name string, v any) bool {
	switch name {
	case "native_value":
		g.AttrNativeValue = decode(g.t, v)
	case "native_unit_of_measurement":
		g.AttrNativeUnitOfMeasurement = entity.Set(platformtest.OptStr(v))
	case "state_class":
		g.AttrStateClass = entity.Set(platformtest.OptStr(v))
	case "suggested_display_precision":
		g.AttrSuggestedDisplayPrecision = entity.Set(optInt(v))
	case "suggested_unit_of_measurement":
		g.AttrSuggestedUnitOfMeasurement = entity.Set(platformtest.OptStr(v))
	case "options":
		if v == nil {
			g.AttrOptions = entity.Set[[]string](nil)
		} else {
			g.AttrOptions = entity.Set(strList(v))
		}
	case "last_reset":
		g.AttrLastReset = entity.Set(optDT(g.t, v))
	default:
		return false
	}
	return true
}

func unitSystem(env *platformtest.Env, key string, update bool) {
	s, err := units.SystemFor(key)
	if err != nil {
		panic(err)
	}
	units.SetFor(env.Hass, s)
	if update {
		UpdateSuggestedUnits(env.Reg.Entities)
	}
}

func TestGolden(t *testing.T) {
	platformtest.ReplayExt(t, "sensor", Domain, Setup, func(t *testing.T, spec platformtest.Spec, _ *platformtest.Recorder) platformtest.Settable {
		return newGolden(t, spec)
	}, platformtest.ExtOptions{UnitSystem: unitSystem})
}

func TestStoredData(t *testing.T) {
	var g struct {
		StoredData struct {
			AsDict   []json.RawMessage    `json:"as_dict"`
			FromDict [][2]json.RawMessage `json:"from_dict"`
		} `json:"stored_data"`
	}
	platformtest.LoadExt(t, "sensor", &g)
	values := []any{nil, int64(5), 1.5, "abc", true}
	for _, s := range []string{"2026-06-15T10:30:15.5+02:00", "2026-06-15T10:30:15"} {
		dt, _ := dtutil.ParseDatetime(s)
		values = append(values, dt)
	}
	d, _ := dtutil.ParseDate("2026-06-15")
	values = append(values, d, Decimal("1.50"))
	i := 0
	for _, v := range values {
		for _, u := range []*string{nil, new("W")} {
			got := encode((&ExtraStoredData{v, u}).AsDict())
			want, _ := pyval.FromJSON(g.StoredData.AsDict[i])
			gb, _ := pyval.Orjson(got)
			wb, _ := pyval.Orjson(want)
			if string(gb) != string(wb) {
				t.Errorf("as_dict %d: got %s want %s", i, gb, wb)
			}
			i++
		}
	}
	for _, c := range g.StoredData.FromDict {
		in, _ := pyval.FromJSON(c[0])
		r := ExtraStoredDataFromDict(in.(*pyval.Dict))
		var got any
		if r != nil {
			got = encode(pyval.NewList(r.NativeValue, pyval.Ptr(r.NativeUnitOfMeasurement)))
		}
		want, _ := pyval.FromJSON(c[1])
		gb, _ := pyval.Orjson(got)
		wb, _ := pyval.Orjson(want)
		if string(gb) != string(wb) {
			t.Errorf("from_dict %s: got %s want %s", c[0], gb, wb)
		}
	}
}

// encode is the golden's out_value.
func encode(v any) any {
	switch x := v.(type) {
	case pyval.DateTime:
		return pyval.DictOf("__dt", x.IsoFormat("T"))
	case pyval.Date:
		return pyval.DictOf("__date", x.PyStr())
	case Decimal:
		return pyval.DictOf("__dec", string(x))
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			_ = out.Set(k, encode(val))
		}
		return out
	case *pyval.List:
		out := pyval.NewList()
		for _, it := range x.Items {
			out.Items = append(out.Items, encode(it))
		}
		return out
	}
	return v
}

func TestSchemas(t *testing.T) {
	if v, err := DeviceClassesSchema("Temperature"); err != nil || v != "temperature" {
		t.Fatal(v, err)
	}
	if v, err := StateClassesSchema("TOTAL"); err != nil || v != "total" {
		t.Fatal(v, err)
	}
}

type warnLog struct{ msgs [][2]string }

func (w *warnLog) Warn(msg string, _ ...any) { w.msgs = append(w.msgs, [2]string{"WARNING", msg}) }

func TestHelpersGolden(t *testing.T) {
	var g struct {
		Rounded [][3]any             `json:"rounded"`
		Parse   [][4]json.RawMessage `json:"parse"`
	}
	platformtest.LoadExt(t, "sensor", &g)
	env := platformtest.NewEnv(t)
	er := env.Reg.Entities
	entry, err := er.GetOrCreate(Domain, "x", "u", registryCreate())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range g.Rounded {
		p := int64(c[1].(float64))
		if _, err := er.UpdateEntityOptions(entry.EntityID, Domain, pyval.DictOf("suggested_display_precision", p)); err != nil {
			t.Fatal(err)
		}
		if got := RoundedState(er, entry.EntityID, c[0].(string)); got != c[2] {
			t.Errorf("rounded %v: got %q", c, got)
		}
	}
	if _, err := er.UpdateEntityOptions(entry.EntityID, Domain, nil); err != nil {
		t.Fatal(err)
	}
	if got := RoundedState(er, entry.EntityID, "1.234"); got != "1.234" {
		t.Errorf("no precision: %q", got)
	}
	for _, c := range g.Parse {
		var dc *string
		_ = json.Unmarshal(c[0], &dc)
		var value string
		_ = json.Unmarshal(c[1], &value)
		w := &warnLog{}
		r := ParseDateDatetime(w, value, "sensor.x", dc)
		var got any
		if r != nil {
			got = encode(r)
		}
		gb, _ := pyval.Orjson(got)
		wv, _ := pyval.FromJSON(c[2])
		wb, _ := pyval.Orjson(wv)
		if string(gb) != string(wb) {
			t.Errorf("parse %s %s: got %s want %s", c[0], value, gb, wb)
		}
		var logs [][2]string
		_ = json.Unmarshal(c[3], &logs)
		if fmt.Sprint(w.msgs) != fmt.Sprint(logs) {
			t.Errorf("parse %s %s: logs %v want %v", c[0], value, w.msgs, logs)
		}
	}
}

func registryCreate() registry.EntityCreate { return registry.EntityCreate{} }

func TestRestoreEntityExtraData(t *testing.T) {
	e := &RestoreEntity{}
	e.AttrNativeValue = Decimal("2.50")
	e.AttrNativeUnitOfMeasurement = entity.Set(new("kWh"))
	x, err := e.ExtraRestoreStateData()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := pyval.Orjson(x.AsDict())
	if string(b) != `{"native_value":{"__type":"<class 'decimal.Decimal'>","decimal_str":"2.50"},"native_unit_of_measurement":"kWh"}` {
		t.Fatal(string(b))
	}
	back := ExtraStoredDataFromDict(x.AsDict())
	if back.NativeValue != Decimal("2.50") || *back.NativeUnitOfMeasurement != "kWh" {
		t.Fatal(back)
	}
	if e.LastSensorData() != nil {
		t.Fatal("not added: no last data")
	}
}
