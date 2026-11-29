package units

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

type goldenPair struct {
	From      *string           `json:"from"`
	To        *string           `json:"to"`
	Error     *string           `json:"error"`
	Values    []string          `json:"values"`
	Results   []json.RawMessage `json:"results"`
	AllowNone []json.RawMessage `json:"allow_none"`
	Ratio     json.RawMessage   `json:"ratio"`
	Floored   json.RawMessage   `json:"floored_log_ratio"`
	Shift     json.RawMessage   `json:"precision_shift"`
}

type goldenConverter struct {
	Name       string       `json:"name"`
	UnitClass  string       `json:"unit_class"`
	ValidUnits []*string    `json:"valid_units"`
	Ratios     [][2]*string `json:"ratios"`
	Inverses   []string     `json:"inverses"`
	Pairs      []goldenPair `json:"pairs"`
}

type goldenSystem struct {
	Name        string            `json:"name"`
	AsDict      map[string]string `json:"as_dict"`
	Conversions [][3]*string      `json:"conversions"`
}

type golden struct {
	Converters   []goldenConverter    `json:"converters"`
	Systems      []goldenSystem       `json:"systems"`
	SystemErrors [][2]json.RawMessage `json:"system_errors"`
}

func loadGolden(t *testing.T) golden {
	raw, err := os.ReadFile("../../testdata/golden/platform/units.json")
	if err != nil {
		t.Fatal(err)
	}
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

// want decodes a recorded result: a repr string or {"error": msg}.
func want(raw json.RawMessage) (repr string, errMsg string) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, ""
	}
	var e struct{ Error string }
	_ = json.Unmarshal(raw, &e)
	return "", e.Error
}

func errString(err error) string {
	return fmt.Sprintf("%T", err)[len("*core."):] + ": " + err.Error()
}

func reprFloat(f float64) string { return pyval.Repr(f) }

func us2(u *string) string {
	if u == nil {
		return "None"
	}
	return *u
}

func TestConvertersGolden(t *testing.T) {
	g := loadGolden(t)
	byName := map[string]*Converter{}
	for _, c := range Converters {
		byName[c.Name] = c
	}
	if len(g.Converters) != len(Converters) {
		t.Errorf("%d converters, want %d", len(Converters), len(g.Converters))
	}
	for _, gc := range g.Converters {
		c := byName[gc.Name]
		if c == nil {
			t.Errorf("missing converter %s", gc.Name)
			continue
		}
		t.Run(gc.Name, func(t *testing.T) { checkConverter(t, c, gc) })
	}
}

func checkConverter(t *testing.T, c *Converter, gc goldenConverter) {
	if c.UnitClass != gc.UnitClass {
		t.Errorf("unit class %q, want %q", c.UnitClass, gc.UnitClass)
	}
	var valid []string
	for _, u := range c.ValidUnits {
		valid = append(valid, pyval.Repr(ptrAny(u)))
	}
	var wantValid []string
	for _, u := range gc.ValidUnits {
		wantValid = append(wantValid, pyval.Repr(ptrAny(u)))
	}
	sort.Strings(valid)
	sort.Strings(wantValid)
	if fmt.Sprint(valid) != fmt.Sprint(wantValid) {
		t.Errorf("valid units %v, want %v", valid, wantValid)
	}
	if len(c.order) != len(gc.Ratios) {
		t.Errorf("%d ratios, want %d", len(c.order), len(gc.Ratios))
	}
	for i, gr := range gc.Ratios {
		if i >= len(c.order) {
			break
		}
		r, _ := c.Ratio(gr[0])
		wr, _ := strconv.ParseFloat(*gr[1], 64)
		if !pyval.PtrEqual(c.order[i], gr[0]) || r != wr {
			t.Errorf("ratio %d: %s=%s, want %s=%s", i, us2(c.order[i]), reprFloat(r), us2(gr[0]), *gr[1])
		}
	}
	var inv []string
	for u := range c.inverses {
		inv = append(inv, u)
	}
	sort.Strings(inv)
	if fmt.Sprint(inv) != fmt.Sprint(gc.Inverses) && len(inv)+len(gc.Inverses) > 0 {
		t.Errorf("inverses %v, want %v", inv, gc.Inverses)
	}
	for _, p := range gc.Pairs {
		label := us2(p.From) + "->" + us2(p.To)
		fn, err := c.Factory(p.From, p.To)
		if p.Error != nil {
			if err == nil || errString(err) != *p.Error {
				t.Errorf("%s: error %v, want %s", label, err, *p.Error)
			}
			if _, err := c.FactoryAllowNone(p.From, p.To); err == nil || errString(err) != *p.Error {
				t.Errorf("%s: allow_none error %v, want %s", label, err, *p.Error)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: unexpected error %v", label, err)
			continue
		}
		identity := pyval.PtrEqual(p.From, p.To)
		for i, vs := range p.Values {
			v, _ := strconv.ParseFloat(vs, 64)
			w, werr := want(p.Results[i])
			if werr != "" {
				if _, err := fn(v); err == nil || err.Error() != werr {
					t.Errorf("%s(%s): error %v, want %s", label, vs, err, werr)
				}
				continue
			}
			if identity {
				if w != vs {
					t.Errorf("%s(%s): identity %s", label, vs, w)
				}
				continue
			}
			out, _ := fn(v)
			if got := reprFloat(out); got != w {
				t.Errorf("%s(%s) = %s, want %s", label, vs, got, w)
			}
		}
		an, err := c.FactoryAllowNone(p.From, p.To)
		if err != nil {
			t.Errorf("%s: allow_none error %v", label, err)
			continue
		}
		for i, in := range []*float64{nil, new(0.0), new(2.0)} {
			w, _ := want(p.AllowNone[i])
			out := an(in)
			got := "None"
			if out != nil {
				got = reprFloat(*out)
			}
			if identity && in != nil {
				continue
			}
			if got != w {
				t.Errorf("%s allow_none(%v) = %s, want %s", label, in, got, w)
			}
		}
		checkNum := func(what string, raw json.RawMessage, got float64, err error, asInt bool) {
			w, werr := want(raw)
			if werr != "" || err != nil {
				if err == nil || errString(err) != werr {
					t.Errorf("%s %s: error %v, want %s", label, what, err, werr)
				}
				return
			}
			g := reprFloat(got)
			if wf, err := strconv.ParseFloat(w, 64); err == nil && wf == got {
				g = w
			}
			if asInt {
				g = strconv.FormatInt(int64(got), 10)
			}
			if g != w {
				t.Errorf("%s %s = %s, want %s", label, what, g, w)
			}
		}
		ratio, rerr := c.UnitRatio(p.From, p.To)
		checkNum("ratio", p.Ratio, ratio, rerr, false)
		fl, ferr := c.FlooredLogRatio(p.From, p.To)
		checkNum("floored_log_ratio", p.Floored, fl, ferr, true)
		var shift float64
		if rerr == nil {
			l := Log10(ratio)
			if l > 0 {
				shift = math.Floor(l)
			} else {
				shift = math.Ceil(l)
			}
		}
		checkNum("precision_shift", p.Shift, shift, rerr, true)
	}
}

func ptrAny(u *string) any {
	if u == nil {
		return nil
	}
	return *u
}

func TestSystemsGolden(t *testing.T) {
	g := loadGolden(t)
	for i, s := range []*System{Metric, USCustomary} {
		gs := g.Systems[i]
		if s.Name != gs.Name {
			t.Errorf("name %s, want %s", s.Name, gs.Name)
		}
		for _, kv := range s.AsDict() {
			if gs.AsDict[kv[0]] != kv[1] {
				t.Errorf("%s %s = %s, want %s", s.Name, kv[0], kv[1], gs.AsDict[kv[0]])
			}
		}
		if len(s.conversions) != len(gs.Conversions) {
			t.Errorf("%s: %d conversions, want %d", s.Name, len(s.conversions), len(gs.Conversions))
		}
		for _, c := range gs.Conversions {
			got := s.ConvertedUnit(c[0], c[1])
			if got == nil || *got != *c[2] {
				t.Errorf("%s (%s, %s) = %v, want %s", s.Name, us2(c[0]), us2(c[1]), got, *c[2])
			}
		}
	}
	for _, e := range g.SystemErrors {
		var kw map[string]string
		_ = json.Unmarshal(e[0], &kw)
		var msg *string
		_ = json.Unmarshal(e[1], &msg)
		s := System{AccumulatedPrecipitation: "mm", Area: "m²", Length: "km", Mass: "g", Pressure: "Pa",
			Temperature: "°C", Volume: "L", WindSpeed: "m/s"}
		for k, v := range kw {
			switch k {
			case "temperature":
				s.Temperature = v
			case "length":
				s.Length = v
			case "mass":
				s.Mass = v
			case "wind_speed":
				s.WindSpeed = v
			case "pressure":
				s.Pressure = v
			case "volume":
				s.Volume = v
			}
		}
		_, err := NewSystem("x", s, nil)
		switch {
		case msg == nil && err != nil:
			t.Errorf("%v: unexpected %v", kw, err)
		case msg != nil && (err == nil || err.Error() != *msg):
			t.Errorf("%v: error %v, want %s", kw, err, *msg)
		}
	}
}

func TestSystemFor(t *testing.T) {
	if s, _ := SystemFor("metric"); s != Metric {
		t.Fatal("metric")
	}
	if _, err := SystemFor("x"); err == nil || err.Error() != "`x` is not a valid unit system key" {
		t.Fatal(err)
	}
	if v, ok := ValidateSystem("Imperial"); !ok || v != SystemUSCustomary {
		t.Fatal(v)
	}
}
