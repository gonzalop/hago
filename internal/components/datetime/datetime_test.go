package datetime

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenDateTime struct {
	Entity
	rec *platformtest.Recorder
	t   *testing.T
}

func (g *goldenDateTime) SetAttr(name string, v any) bool {
	if name != "native_value" {
		return false
	}
	if v == nil {
		g.AttrNativeValue = entity.Set[*pyval.DateTime](nil)
		return true
	}
	dt, ok := dtutil.ParseDatetime(pyval.Str(v))
	if !ok {
		g.t.Fatalf("bad datetime %v", v)
	}
	g.AttrNativeValue = entity.Set(&dt)
	return true
}

func (g *goldenDateTime) SetValue(_ context.Context, value pyval.DateTime) error {
	return g.rec.Invoke("async_set_value", pyval.NewList(value))
}

// bare has no async_set_value (DateTimeEntity.set_value's
// NotImplementedError).
type bare struct{ goldenDateTime }

func (*bare) SetValue(context.Context, pyval.DateTime) error { return entity.ErrNotImplemented }

func TestGolden(t *testing.T) {
	pacific, err := time.LoadLocation("US/Pacific")
	if err != nil {
		t.Skip(err)
	}
	setup := func(m *entity.Manager) *entity.Component {
		m.Hass().SetTimeZone(pacific) // HA's test instance zone
		return Setup(m)
	}
	platformtest.Replay(t, Domain, setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		_, m := spec.Methods["async_set_value"]
		_, r := spec.Raise["async_set_value"]
		if !m && !r {
			return &bare{goldenDateTime{rec: rec, t: t}}
		}
		return &goldenDateTime{rec: rec, t: t}
	})
}
