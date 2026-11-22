package vacuum

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenVacuum struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenVacuum) SetAttr(name string, v any) bool {
	switch name {
	case "activity":
		g.AttrActivity = platformtest.OptStr(v)
	case "fan_speed":
		g.AttrFanSpeed = v
	case "fan_speed_list":
		if v == nil {
			g.AttrFanSpeedList = nil
		} else if l, ok := v.(*pyval.List); ok {
			out := make([]string, len(l.Items))
			for i, it := range l.Items {
				out[i] = pyval.Str(it)
			}
			g.AttrFanSpeedList = out
		}
	default:
		return false
	}
	return true
}

func (g *goldenVacuum) call(method string, args *pyval.Dict) error {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	if !m && !r {
		return entity.ErrNotImplemented
	}
	if args == nil {
		return g.rec.Invoke(method, nil)
	}
	return g.rec.Invoke(method, args)
}

func (g *goldenVacuum) Start(context.Context) error { return g.call("async_start", nil) }
func (g *goldenVacuum) Pause(context.Context) error { return g.call("async_pause", nil) }
func (g *goldenVacuum) Stop(context.Context) error  { return g.call("async_stop", nil) }
func (g *goldenVacuum) ReturnToBase(context.Context) error {
	return g.call("async_return_to_base", nil)
}
func (g *goldenVacuum) CleanSpot(context.Context) error { return g.call("async_clean_spot", nil) }
func (g *goldenVacuum) Locate(context.Context) error    { return g.call("async_locate", nil) }
func (g *goldenVacuum) SetFanSpeed(_ context.Context, speed string) error {
	return g.call("async_set_fan_speed", pyval.DictOf("fan_speed", speed))
}
func (g *goldenVacuum) SendCommand(_ context.Context, cmd string, params any) error {
	d := pyval.DictOf("command", cmd)
	if params != nil {
		_ = d.Set("params", params)
	}
	return g.call("async_send_command", d)
}
func (g *goldenVacuum) CleanSegments(_ context.Context, ids []string) error {
	l := pyval.NewList()
	for _, id := range ids {
		l.Items = append(l.Items, id)
	}
	return g.call("async_clean_segments", pyval.DictOf("segment_ids", l))
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenVacuum{spec: spec, rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}
