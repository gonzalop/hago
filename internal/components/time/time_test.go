package timecomp

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenTime struct {
	Entity
	rec *platformtest.Recorder
	t   *testing.T
}

// parseISO is time.fromisoformat for HH:MM:SS[.ffffff][+HH:MM].
func parseISO(t *testing.T, s string) *pyval.Time {
	t.Helper()
	for _, layout := range []string{"15:04:05.999999Z07:00", "15:04:05.999999"} {
		if p, err := time.Parse(layout, s); err == nil {
			out := &pyval.Time{Hour: p.Hour(), Minute: p.Minute(), Second: p.Second(), Micro: p.Nanosecond() / 1000}
			if layout[len(layout)-1] == '0' {
				_, off := p.Zone()
				out.TZ = pyval.FixedTZ(off)
			}
			return out
		}
	}
	t.Fatalf("bad time %q", s)
	return nil
}

func (g *goldenTime) SetAttr(name string, v any) bool {
	if name != "native_value" {
		return false
	}
	g.AttrNativeValue = nil
	if v != nil {
		g.AttrNativeValue = parseISO(g.t, pyval.Str(v))
	}
	return true
}

func (g *goldenTime) SetValue(_ context.Context, value pyval.Time) error {
	return g.rec.Invoke("async_set_value", pyval.NewList(value))
}

// bare has no async_set_value (TimeEntity.set_value's NotImplementedError).
type bare struct{ goldenTime }

func (*bare) SetValue(context.Context, pyval.Time) error { return entity.ErrNotImplemented }

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		_, m := spec.Methods["async_set_value"]
		_, r := spec.Raise["async_set_value"]
		if !m && !r {
			return &bare{goldenTime{rec: rec, t: t}}
		}
		return &goldenTime{rec: rec, t: t}
	})
}
