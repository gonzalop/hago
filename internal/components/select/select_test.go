package selectcomp

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

func strs(t *testing.T, v any) []string {
	t.Helper()
	l, ok := v.(*pyval.List)
	if !ok {
		t.Fatalf("not a list: %#v", v)
	}
	out := []string{}
	for _, it := range l.Items {
		out = append(out, it.(string))
	}
	return out
}

type goldenSelect struct {
	Entity
	t   *testing.T
	rec *platformtest.Recorder
}

func (g *goldenSelect) SetAttr(name string, v any) bool {
	switch name {
	case "options":
		g.AttrOptions = strs(g.t, v)
	case "current_option":
		g.AttrCurrentOption = platformtest.OptStr(v)
	default:
		return false
	}
	return true
}

func (g *goldenSelect) SelectOption(_ context.Context, option string) error {
	return g.rec.Invoke("async_select_option", pyval.NewList(option))
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenSelect{t: t, rec: rec}
		if spec.Description != nil {
			d := &Description{}
			d.Description = *platformtest.BaseDescription(t, spec.Description, func(k string, v any) bool {
				if k == "options" {
					d.Options = strs(t, v)
					return true
				}
				return false
			})
			g.SetDescription(d)
		}
		return g
	})
}

// sel records the selected option.
type sel struct {
	Entity
	got []string
}

func (s *sel) SelectOption(_ context.Context, option string) error {
	s.got = append(s.got, option)
	return nil
}

// dyn overrides the properties.
type dyn struct {
	sel
	cur string
}

func (d *dyn) Options() []string      { return []string{"x", "y", "z"} }
func (d *dyn) CurrentOption() *string { return &d.cur }

func setup(t *testing.T, ents ...entity.Entity) *platformtest.Env {
	t.Helper()
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	if err := c.AddEntities(context.Background(), ents, false); err != nil {
		t.Fatal(err)
	}
	return env
}

func call(env *platformtest.Env, service string, data *pyval.Dict) error {
	_, err := env.Hass.Services.Call(context.Background(), Domain, service, data, core.CallOptions{Blocking: true})
	return err
}

func wantSVE(t *testing.T, err error, key string, ph map[string]string) {
	t.Helper()
	var ve *core.ServiceValidationError
	if !errors.As(err, &ve) {
		t.Fatalf("error %v, want ServiceValidationError", err)
	}
	if ve.TranslationDomain != Domain || ve.TranslationKey != key || !maps.Equal(ve.Placeholders, ph) {
		t.Fatalf("got %s %s %v, want %s %s %v", ve.TranslationDomain, ve.TranslationKey, ve.Placeholders, Domain, key, ph)
	}
}

func TestValidationErrors(t *testing.T) {
	s := &sel{}
	s.Attr.Name = entity.Str("S")
	s.AttrOptions = []string{"a", "b"}
	e := &sel{}
	e.Attr.Name = entity.Str("E")
	e.AttrOptions = []string{}
	env := setup(t, s, e)

	err := call(env, ServiceSelectOption, pyval.DictOf("entity_id", "select.s", "option", int64(5)))
	wantSVE(t, err, "not_valid_option", map[string]string{"entity_id": "select.s", "option": "5", "options": "a, b"})
	if err.Error() != "Option 5 is not valid for entity select.s, valid options are: a, b." {
		t.Fatalf("message %q", err)
	}
	err = call(env, ServiceSelectOption, pyval.DictOf("entity_id", "select.e", "option", "a"))
	wantSVE(t, err, "not_valid_option", map[string]string{"entity_id": "select.e", "option": "a", "options": ""})
	for _, svc := range []string{ServiceSelectFirst, ServiceSelectLast, ServiceSelectNext, ServiceSelectPrevious} {
		err = call(env, svc, pyval.DictOf("entity_id", "select.e"))
		wantSVE(t, err, "no_options", map[string]string{"entity_id": "select.e"})
	}
	if err.Error() != "Entity select.e has no options to select from." {
		t.Fatalf("message %q", err)
	}
	if len(s.got)+len(e.got) != 0 {
		t.Fatalf("selected %v %v", s.got, e.got)
	}
}

func TestOverriddenProperties(t *testing.T) {
	d := &dyn{cur: "z"}
	d.Attr.Name = entity.Str("D")
	env := setup(t, d)
	st := env.Hass.States.Get("select.d")
	if st.State != "z" || pyval.Str(st.Attributes) != "{'options': ['x', 'y', 'z'], 'friendly_name': 'D'}" {
		t.Fatalf("state %v %v", st.State, pyval.Str(st.Attributes))
	}
	if err := call(env, ServiceSelectNext, pyval.DictOf("entity_id", "select.d")); err != nil {
		t.Fatal(err)
	}
	if err := call(env, ServiceSelectPrevious, pyval.DictOf("entity_id", "select.d", "cycle", false)); err != nil {
		t.Fatal(err)
	}
	if err := call(env, ServiceSelectOption, pyval.DictOf("entity_id", "select.d", "option", "y")); err != nil {
		t.Fatal(err)
	}
	if want := []string{"x", "y", "y"}; !slices.Equal(d.got, want) {
		t.Fatalf("selected %v, want %v", d.got, want)
	}
}

type noSelect struct{ Entity }

func TestNotImplementedAndNoOptions(t *testing.T) {
	n := &noSelect{}
	n.Attr.Name = entity.Str("N")
	n.AttrOptions = []string{"a"}
	unset := &noSelect{}
	unset.Attr.Name = entity.Str("U")
	env := setup(t, n, unset)
	if err := call(env, ServiceSelectFirst, pyval.DictOf("entity_id", "select.n")); !errors.Is(err, entity.ErrNotImplemented) {
		t.Fatalf("err %v", err)
	}
	// Options unset: HA's options property raises, so no state is written.
	if s := env.Hass.States.Get("select.u"); s != nil {
		t.Fatalf("state written for an entity without options: %v", s)
	}
}

func TestPymod(t *testing.T) {
	for _, c := range [][3]int{{-1, 3, 2}, {3, 3, 0}, {-4, 3, 2}, {1, 3, 1}} {
		if got := pymod(c[0], c[1]); got != c[2] {
			t.Errorf("%d %% %d = %d, want %d", c[0], c[1], got, c[2])
		}
	}
}
