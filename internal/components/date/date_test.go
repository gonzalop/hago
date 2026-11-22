package date

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenDate struct {
	Entity
	rec *platformtest.Recorder
	t   *testing.T
}

func (g *goldenDate) SetAttr(name string, v any) bool {
	if name != "native_value" {
		return false
	}
	if v == nil {
		g.AttrNativeValue = entity.Set[*pyval.Date](nil)
		return true
	}
	d, ok := dtutil.ParseDate(pyval.Str(v))
	if !ok {
		g.t.Fatalf("bad date %v", v)
	}
	g.AttrNativeValue = entity.Set(&d)
	return true
}

func (g *goldenDate) SetValue(_ context.Context, value pyval.Date) error {
	return g.rec.Invoke("async_set_value", pyval.NewList(value))
}

// bare has no async_set_value (DateEntity.set_value's NotImplementedError).
type bare struct{ goldenDate }

func (*bare) SetValue(context.Context, pyval.Date) error { return entity.ErrNotImplemented }

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		_, m := spec.Methods["async_set_value"]
		_, r := spec.Raise["async_set_value"]
		if !m && !r {
			return &bare{goldenDate{rec: rec, t: t}}
		}
		return &goldenDate{rec: rec, t: t}
	})
}
