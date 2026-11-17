package text

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenText struct {
	Entity
	rec *platformtest.Recorder
}

func (g *goldenText) SetAttr(name string, v any) bool {
	switch name {
	case "native_value":
		g.AttrNativeValue = entity.Set(platformtest.OptStr(v))
	case "mode":
		g.AttrMode = entity.Set(pyval.Str(v))
	case "native_min":
		g.AttrNativeMin = entity.Set(platformtest.Int(v))
	case "native_max":
		g.AttrNativeMax = entity.Set(platformtest.Int(v))
	case "pattern":
		g.AttrPattern = entity.Set(platformtest.OptStr(v))
	default:
		return false
	}
	return true
}

func (g *goldenText) SetValue(_ context.Context, value string) error {
	return g.rec.Invoke("async_set_value", pyval.NewList(value))
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenText{rec: rec}
		if spec.Description != nil {
			d := &Description{}
			d.Description = *platformtest.BaseDescription(t, spec.Description, func(k string, v any) bool {
				switch k {
				case "native_min":
					d.NativeMin = platformtest.Int(v)
				case "native_max":
					d.NativeMax = new(platformtest.Int(v))
				case "mode":
					d.Mode = pyval.Str(v)
				case "pattern":
					d.Pattern = platformtest.OptStr(v)
				default:
					return false
				}
				return true
			})
			g.SetDescription(d)
		}
		return g
	})
}

// rejected are the Python patterns hago refuses (see pattern.go).
var rejected = map[string]bool{
	`(?a)\w+$`: true, `(?x) a b c`: true, `\bab`: true, `a\Bb`: true, `(?=a)`: true,
	`(?!a)a`: true, `(?<=a)b`: true, `(a)\1`: true, `(?P<n>a)(?P=n)`: true, `(?>a)`: true,
	`a*+`: true, `(?#c)a`: true, `(a)?(?(1)b|c)`: true, `[[:alpha:]]`: true, `\N{DIGIT ONE}`: true,
	`a$b`: true, `a{1001}`: true,
}

func TestGoldenPatterns(t *testing.T) {
	raw, err := os.ReadFile("../../../testdata/golden/platform/text_regex.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Pattern string  `json:"pattern"`
		Value   *string `json:"value"`
		Match   *bool   `json:"match"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range cases {
		re, err := CompilePattern(c.Pattern)
		if c.Match == nil {
			if err == nil {
				t.Errorf("%q: Python rejects it, hago compiled %s", c.Pattern, re)
			}
			continue
		}
		if err != nil {
			if !rejected[c.Pattern] {
				t.Errorf("%q: unexpected error %v", c.Pattern, err)
			}
			seen[c.Pattern] = true
			continue
		}
		if rejected[c.Pattern] {
			t.Errorf("%q: listed as rejected but compiled", c.Pattern)
		}
		if got := re.MatchString(*c.Value); got != *c.Match {
			t.Errorf("%q match %q: got %v, want %v (go %s)", c.Pattern, *c.Value, got, *c.Match, re)
		}
	}
	for p, r := range rejected {
		if r && !seen[p] {
			t.Errorf("%q: not in the golden", p)
		}
	}
}

func setup(t *testing.T, ents ...entity.Entity) *platformtest.Env {
	t.Helper()
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	if err := c.AddEntities(context.Background(), ents, false); err != nil {
		t.Fatal(err)
	}
	return env
}

type setter struct {
	Entity
	got []string
}

func (s *setter) SetValue(_ context.Context, v string) error {
	s.got = append(s.got, v)
	return nil
}

func newSetter(name string, value string) *setter {
	s := &setter{}
	s.Attr.Name = entity.Str(name)
	s.AttrNativeValue = entity.Set(&value)
	return s
}

func set(env *platformtest.Env, id, value string) error {
	_, err := env.Hass.Services.Call(context.Background(), Domain, ServiceSetValue, pyval.DictOf("entity_id", id, "value", value), core.CallOptions{Blocking: true})
	return err
}

func wantSVE(t *testing.T, err error, key string, ph map[string]string, msg string) {
	t.Helper()
	var ve *core.ServiceValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error %v, want ServiceValidationError", err)
	}
	if ve.TranslationDomain != Domain || ve.TranslationKey != key || !maps.Equal(ve.Placeholders, ph) {
		t.Fatalf("got %s %s %v, want %s %s %v", ve.TranslationDomain, ve.TranslationKey, ve.Placeholders, Domain, key, ph)
	}
	if err.Error() != msg {
		t.Fatalf("message %q, want %q", err, msg)
	}
}

func TestSetValueErrors(t *testing.T) {
	a := newSetter("A", "abc")
	a.AttrNativeMin = entity.Set[int64](2)
	a.AttrNativeMax = entity.Set[int64](4)
	p := newSetter("P", "ab")
	p.AttrPattern = entity.Set(new("^[a-z]+$"))
	bad := newSetter("Bad", "ab")
	bad.AttrPattern = entity.Set(new(`(?=a)`))
	bad.AttrNativeValue = entity.Set[*string](nil)
	env := setup(t, a, p, bad)

	wantSVE(t, set(env, "text.a", "日"), "value_too_short",
		map[string]string{"value": "日", "entity_id": "text.a", "min": "2"},
		"Value 日 for text.a is too short (minimum length 2).")
	wantSVE(t, set(env, "text.a", "abcde"), "value_too_long",
		map[string]string{"value": "abcde", "entity_id": "text.a", "max": "4"},
		"Value abcde for text.a is too long (maximum length 4).")
	wantSVE(t, set(env, "text.p", "a1"), "value_pattern_mismatch",
		map[string]string{"value": "a1", "entity_id": "text.p", "pattern": "^[a-z]+$"},
		"Value a1 for text.p doesn't match pattern ^[a-z]+$.")
	if err := set(env, "text.bad", "a"); err == nil || !strings.Contains(err.Error(), "unsupported regex syntax (?=") {
		t.Fatalf("unsupported pattern: %v", err)
	}
	if len(a.got)+len(p.got)+len(bad.got) != 0 {
		t.Fatal("value set despite the error")
	}
}

func TestInvalidStateKeepsPrevious(t *testing.T) {
	a := newSetter("A", "abc")
	a.AttrNativeMax = entity.Set[int64](3)
	env := setup(t, a)
	entity.Apply(a, func() { a.AttrNativeValue = entity.Set(new("abcd")) })
	if s := env.Hass.States.Get("text.a"); s.State != "abc" {
		t.Fatalf("state %q", s.State)
	}
	var st any
	a.Mutate(func() { st = a.State() })
	se, ok := st.(*entity.StateError)
	if !ok || se.Error() != "Entity text.a provides state abcd which is too long (maximum length 3)" {
		t.Fatalf("state %#v", st)
	}
	entity.Apply(a, func() { a.AttrPattern = entity.Set(new(`\d`)); a.AttrNativeValue = entity.Set(new("x")) })
	a.Mutate(func() { st = a.State() })
	if se, ok := st.(*entity.StateError); !ok || se.Error() != `Entity text.a provides state x which does not match expected pattern \d` {
		t.Fatalf("state %#v", st)
	}
}

// computed overrides the properties.
type computed struct {
	setter
	v string
}

func (c *computed) NativeValue() entity.Opt[*string] { return entity.Set(&c.v) }
func (c *computed) NativeMax() int64                 { return 2 }

func TestOverriddenProperties(t *testing.T) {
	c := &computed{v: "ok"}
	c.Attr.Name = entity.Str("C")
	env := setup(t, c)
	s := env.Hass.States.Get("text.c")
	if s == nil || s.State != "ok" || pyval.Str(s.Attributes) != "{'mode': 'text', 'min': 0, 'max': 2, 'pattern': None, 'friendly_name': 'C'}" {
		t.Fatalf("state %v", s)
	}
	if err := set(env, "text.c", "abc"); err == nil {
		t.Fatal("NativeMax override ignored")
	}
}

func TestExtraStoredData(t *testing.T) {
	r := &RestoreText{}
	r.AttrNativeValue = entity.Set(new("v"))
	r.AttrNativeMin = entity.Set[int64](1)
	d, err := r.ExtraRestoreStateData()
	if err != nil {
		t.Fatal(err)
	}
	if got := pyval.Str(d.AsDict()); got != "{'native_value': 'v', 'native_min': 1, 'native_max': 255}" {
		t.Fatalf("as_dict %s", got)
	}
	back := ExtraStoredDataFromDict(d.AsDict())
	if back == nil || *back.NativeValue != "v" || back.NativeMin != 1 || back.NativeMax != 255 {
		t.Fatalf("from_dict %+v", back)
	}
	if ExtraStoredDataFromDict(pyval.DictOf("native_value", nil, "native_min", int64(0))) != nil {
		t.Fatal("missing key accepted")
	}
}
