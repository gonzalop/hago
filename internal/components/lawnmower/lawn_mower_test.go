package lawnmower

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
)

type goldenMower struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenMower) SetAttr(name string, v any) bool {
	if name == "activity" {
		g.AttrActivity = platformtest.OptStr(v)
		return true
	}
	return false
}

func (g *goldenMower) call(method string) error {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	if !m && !r {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, nil)
}

func (g *goldenMower) StartMowing(context.Context) error { return g.call("async_start_mowing") }
func (g *goldenMower) Pause(context.Context) error       { return g.call("async_pause") }
func (g *goldenMower) Dock(context.Context) error        { return g.call("async_dock") }
func (g *goldenMower) Stop(context.Context) error        { return g.call("async_stop") }

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenMower{spec: spec, rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}
