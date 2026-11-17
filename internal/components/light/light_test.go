package light

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenLight struct {
	Entity
	rec *platformtest.Recorder
}

func optInt64(v any) *int64 {
	if v == nil {
		return nil
	}
	n := platformtest.Int(v)
	return &n
}

func nums(v any) []float64 {
	if v == nil {
		return nil
	}
	items, _ := pyval.ToSlice(v)
	out := make([]float64, len(items))
	for i, it := range items {
		out[i], _ = pyval.AsFloat(it)
	}
	return out
}

func strs(v any) []string {
	if v == nil {
		return nil
	}
	items, _ := pyval.ToSlice(v)
	out := []string{}
	for _, it := range items {
		out = append(out, pyval.Str(it))
	}
	return out
}

// setLightAttr sets an Entity _attr_ by name.
func setLightAttr(e *Entity, name string, v any) bool {
	f := nums(v)
	switch name {
	case "is_on":
		e.AttrIsOn = platformtest.OptBool(v)
	case "brightness":
		e.AttrBrightness = optInt64(v)
	case "color_mode":
		e.AttrColorMode = platformtest.OptStr(v)
	case "color_temp_kelvin":
		e.AttrColorTempKelvin = optInt64(v)
	case "min_color_temp_kelvin":
		e.AttrMinColorTempKelvin = optInt64(v)
	case "max_color_temp_kelvin":
		e.AttrMaxColorTempKelvin = optInt64(v)
	case "effect_list":
		e.AttrEffectList = strs(v)
	case "effect":
		e.AttrEffect = platformtest.OptStr(v)
	case "supported_color_modes":
		e.AttrSupportedColorModes = strs(v)
	case "hs_color":
		e.AttrHSColor = nil
		if f != nil {
			e.AttrHSColor = &[2]float64{f[0], f[1]}
		}
	case "xy_color":
		e.AttrXYColor = nil
		if f != nil {
			e.AttrXYColor = &[2]float64{f[0], f[1]}
		}
	case "rgb_color":
		e.AttrRGBColor = nil
		if f != nil {
			e.AttrRGBColor = &[3]int64{int64(f[0]), int64(f[1]), int64(f[2])}
		}
	case "rgbw_color":
		e.AttrRGBWColor = nil
		if f != nil {
			e.AttrRGBWColor = &[4]int64{int64(f[0]), int64(f[1]), int64(f[2]), int64(f[3])}
		}
	case "rgbww_color":
		e.AttrRGBWWColor = nil
		if f != nil {
			e.AttrRGBWWColor = &[5]int64{int64(f[0]), int64(f[1]), int64(f[2]), int64(f[3]), int64(f[4])}
		}
	default:
		return false
	}
	return true
}

func (g *goldenLight) SetAttr(name string, v any) bool { return setLightAttr(&g.Entity, name, v) }

func (g *goldenLight) TurnOn(_ context.Context, p *pyval.Dict) error {
	return g.rec.Invoke("async_turn_on", p)
}

func (g *goldenLight) TurnOff(_ context.Context, p *pyval.Dict) error {
	return g.rec.Invoke("async_turn_off", p)
}

func TestGolden(t *testing.T) {
	var hass *core.Hass
	setup := func(m *entity.Manager) *entity.Component {
		hass = m.Hass()
		return Setup(m)
	}
	platformtest.Replay(t, Domain, setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		if spec.Properties != nil {
			if csv, ok := spec.Properties.GetStr("profiles_csv"); ok {
				if err := os.WriteFile(filepath.Join(hass.ConfigDir, ProfilesFile), []byte(csv.(string)), 0o600); err != nil {
					t.Fatal(err)
				}
				GetProfiles(hass).Load()
			}
		}
		g := &goldenLight{rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}

var (
	classRe = regexp.MustCompile(`\(<class '[^']*'>\)`)
	setRe   = regexp.MustCompile(`\{<ColorMode[^}]*\}`)
)

// normalize replaces the Python type name and sorts set reprs, which
// follow string hashing in Python.
func normalize(msg string) string {
	msg = classRe.ReplaceAllString(msg, "(TYPE)")
	return setRe.ReplaceAllStringFunc(msg, func(s string) string {
		parts := strings.Split(s[1:len(s)-1], ", ")
		slices.Sort(parts)
		return "{" + strings.Join(parts, ", ") + "}"
	})
}

func TestValidationGolden(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/platform/light_validation.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Attrs json.RawMessage `json:"attrs"`
		Error *string         `json:"error"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		v, err := pyval.FromJSON(c.Attrs)
		if err != nil {
			t.Fatal(err)
		}
		attrs := v.(*pyval.Dict)
		e := &Entity{}
		e.SetEntityID("light.test")
		for i := range attrs.Len() {
			k, v := attrs.At(i)
			if !platformtest.SetBaseAttr(&e.Attr, k.(string), v) && !setLightAttr(e, k.(string), v) {
				t.Fatalf("unknown attr %v", k)
			}
		}
		got := Validate(e)
		label := string(c.Attrs)
		switch {
		case c.Error == nil && got != nil:
			t.Errorf("%s: unexpected %v", label, got)
		case c.Error != nil && got == nil:
			t.Errorf("%s: no error, want %s", label, *c.Error)
		case c.Error != nil:
			if g, w := normalize("HomeAssistantError: "+got.Error()), normalize(*c.Error); g != w {
				t.Errorf("%s:\n got %s\nwant %s", label, g, w)
			}
		}
	}
}
