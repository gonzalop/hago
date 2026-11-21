package valve

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// goldenValve implements every valve method; a method the spec does not
// define raises NotImplementedError, as ValveEntity's.
type goldenValve struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func optInt(v any) *int64 {
	if v == nil {
		return nil
	}
	n := platformtest.Int(v)
	return &n
}

func (g *goldenValve) SetAttr(name string, v any) bool {
	switch name {
	case "reports_position":
		g.AttrReportsPosition = platformtest.OptBool(v)
	case "current_valve_position":
		g.AttrCurrentValvePosition = optInt(v)
	case "is_opening":
		g.AttrIsOpening = platformtest.OptBool(v)
	case "is_closing":
		g.AttrIsClosing = platformtest.OptBool(v)
	case "is_closed":
		g.AttrIsClosed = platformtest.OptBool(v)
	default:
		return false
	}
	return true
}

func (g *goldenValve) call(method string, kv ...any) error {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	if !m && !r {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, pyval.DictOf(kv...))
}

func (g *goldenValve) OpenValve(context.Context) error  { return g.call("async_open_valve") }
func (g *goldenValve) CloseValve(context.Context) error { return g.call("async_close_valve") }
func (g *goldenValve) StopValve(context.Context) error  { return g.call("async_stop_valve") }
func (g *goldenValve) SetValvePosition(_ context.Context, p int64) error {
	return g.call("async_set_valve_position", "position", p)
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenValve{spec: spec, rec: rec}
		if spec.Description != nil {
			d := &Description{}
			d.Description = *platformtest.BaseDescription(t, spec.Description, func(k string, v any) bool {
				if k == "reports_position" {
					d.ReportsPosition = pyval.Truthy(v)
					return true
				}
				return false
			})
			g.SetDescription(d)
		}
		return g
	})
}

func TestReportsPositionUnset(t *testing.T) {
	e := &Entity{}
	se, ok := e.State().(*entity.StateError)
	if !ok || se.Err.Error() != "'reports_position' not set for ." {
		t.Fatalf("state %v", e.State())
	}
}
