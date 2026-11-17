package switchcomp

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/pyval"
)

type goldenSwitch struct {
	Entity
	rec *platformtest.Recorder
}

func (g *goldenSwitch) SetAttr(name string, v any) bool {
	if name == "is_on" {
		g.AttrIsOn = platformtest.OptBool(v)
		return true
	}
	return false
}

func (g *goldenSwitch) TurnOn(_ context.Context, p *pyval.Dict) error {
	return g.rec.Invoke("async_turn_on", p)
}

func (g *goldenSwitch) TurnOff(_ context.Context, p *pyval.Dict) error {
	return g.rec.Invoke("async_turn_off", p)
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenSwitch{rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}

func TestDeviceClassesSchema(t *testing.T) {
	if v, err := DeviceClassesSchema("Outlet"); err != nil || v != "outlet" {
		t.Fatalf("Outlet: %v %v", v, err)
	}
	_, err := DeviceClassesSchema("outlte")
	if err == nil || err.Error() != "expected SwitchDeviceClass or one of 'outlet', 'switch', did you mean 'outlet'?" {
		t.Fatalf("typo: %v", err)
	}
}
