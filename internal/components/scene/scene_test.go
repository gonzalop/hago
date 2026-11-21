package scene

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenScene struct {
	Entity
	rec *platformtest.Recorder
	// activate is false for a spec without async_activate (Scene's
	// NotImplementedError).
	activate bool
}

func (g *goldenScene) SetAttr(string, any) bool { return false }

func (g *goldenScene) Activate(_ context.Context, params *pyval.Dict) error {
	if !g.activate {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke("async_activate", params)
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(_ *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		_, m := spec.Methods["async_activate"]
		_, r := spec.Raise["async_activate"]
		return &goldenScene{rec: rec, activate: m || r}
	})
}

type plain struct{ Entity }

// TestRestore restores the last activation unless it was unavailable.
func TestRestore(t *testing.T) {
	for _, tc := range []struct{ stored, want string }{
		{"2026-06-14T10:00:00+00:00", "2026-06-14T10:00:00+00:00"},
		{"unavailable", "unknown"},
	} {
		t.Run(tc.stored, func(t *testing.T) {
			env := platformtest.RestoreEnv(t, "scene.s", tc.stored, `{}`, "null")
			c := Setup(env.M)
			s := &plain{}
			s.Attr.Name = entity.Str("S")
			if err := c.AddEntities(context.Background(), []entity.Entity{s}, false); err != nil {
				t.Fatal(err)
			}
			if st := env.Hass.States.Get("scene.s"); st == nil || st.State != tc.want {
				t.Fatalf("state %v", st)
			}
			if s.ShouldPoll() {
				t.Fatal("scenes do not poll by default")
			}
		})
	}
}
