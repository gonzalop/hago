package siren

import (
	"context"
	"strconv"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// intKeys gives a dict of tones int keys, as platform_siren.py does.
func intKeys(v any) any {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return v
	}
	out := pyval.NewDict()
	for i := range d.Len() {
		k, x := d.At(i)
		n, _ := strconv.ParseInt(pyval.Str(k), 10, 64)
		_ = out.Set(n, x)
	}
	return out
}

// goldenSiren implements turn_on and turn_off; a method the spec does
// not define raises NotImplementedError.
type goldenSiren struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenSiren) SetAttr(name string, v any) bool {
	switch name {
	case "is_on":
		g.AttrIsOn = platformtest.OptBool(v)
	case "available_tones":
		g.AttrAvailableTones = entity.Set(intKeys(v))
	default:
		return false
	}
	return true
}

func (g *goldenSiren) call(method string, p *pyval.Dict) error {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	if !m && !r {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, p)
}

func (g *goldenSiren) TurnOn(_ context.Context, p *pyval.Dict) error {
	return g.call("async_turn_on", p)
}

func (g *goldenSiren) TurnOff(_ context.Context, p *pyval.Dict) error {
	return g.call("async_turn_off", p)
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenSiren{spec: spec, rec: rec}
		if spec.Description != nil {
			d := &Description{}
			base := platformtest.BaseDescription(t, spec.Description, func(k string, v any) bool {
				if k != AttrAvailableTones {
					return false
				}
				d.AvailableTones = intKeys(v)
				return true
			})
			d.Description = *base
			g.SetDescription(d)
		}
		return g
	})
}
