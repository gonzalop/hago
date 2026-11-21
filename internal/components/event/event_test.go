package event

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenEvent struct{ Entity }

func strList(v any) []string {
	out := []string{}
	for _, x := range v.(*pyval.List).Items {
		out = append(out, x.(string))
	}
	return out
}

func (g *goldenEvent) SetAttr(name string, v any) bool {
	if name != "event_types" {
		return false
	}
	g.AttrEventTypes = strList(v)
	return true
}

func (g *goldenEvent) CallMethod(name string, args []any) error {
	if name != "_trigger_event" {
		return pyval.Errorf("AttributeError", "%s", name)
	}
	attrs, _ := args[1].(*pyval.Dict)
	return g.TriggerEvent(args[0].(string), attrs)
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, _ *platformtest.Recorder) platformtest.Settable {
		g := &goldenEvent{}
		if spec.Description != nil {
			d := &Description{}
			base := platformtest.BaseDescription(t, spec.Description, func(k string, v any) bool {
				if k != "event_types" {
					return false
				}
				d.EventTypes = strList(v)
				return true
			})
			d.Description = *base
			g.SetDescription(d)
		}
		return g
	})
}

func newEvent(name string, types ...string) *Entity {
	e := &Entity{AttrEventTypes: types}
	e.Attr.Name = entity.Str(name)
	e.Attr.ShouldPoll = entity.Set(false)
	return e
}

// TestRestore restores the last event and its offset
// (async_internal_added_to_hass); a timestamp without an offset is
// dropped with its type and attributes kept, and extra data without the
// keys restores nothing.
func TestRestore(t *testing.T) {
	for _, tc := range []struct {
		name, state, extra, wantState string
		wantType                      any
	}{
		{"aware", "2026-06-16T10:00:00.123+02:00", `{"last_event_type":"a","last_event_attributes":{"n":1}}`,
			"2026-06-16T10:00:00.123+02:00", "a"},
		{"naive", "2026-06-14T10:00:00.123", `{"last_event_type":"a","last_event_attributes":null}`,
			"unknown", "a"},
		{"no keys", "2026-06-14T10:00:00.123+00:00", `{"last_event_type":"a"}`, "unknown", nil},
		{"no extra", "2026-06-14T10:00:00.123+00:00", "null", "unknown", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := platformtest.RestoreEnv(t, "event.ev", tc.state, `{}`, tc.extra)
			c := Setup(env.M)
			e := newEvent("Ev", "a")
			if err := c.AddEntities(context.Background(), []entity.Entity{e}, false); err != nil {
				t.Fatal(err)
			}
			s := env.Hass.States.Get("event.ev")
			typ, _ := s.Attributes.GetStr(AttrEventType)
			if s.State != tc.wantState || typ != tc.wantType {
				t.Fatalf("state %q type %v", s.State, typ)
			}
			if tc.name == "aware" {
				if n, _ := s.Attributes.GetStr("n"); n != int64(1) {
					t.Fatalf("attributes %v", s.Attributes)
				}
				// The next event is 1 ms after the restored one, which is
				// after the clock (2026-06-15 12:00 UTC).
				e.Mutate(func() { _ = e.TriggerEvent("a", nil) })
				entity.WriteState(e)
				if s := env.Hass.States.Get("event.ev"); s.State != "2026-06-16T10:00:00.124+02:00" {
					t.Fatalf("next %q", s.State)
				}
			}
			x, _ := e.ExtraRestoreStateData()
			if d := x.AsDict(); d.Len() != 2 {
				t.Fatalf("extra %v", d)
			}
		})
	}
}
