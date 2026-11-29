package alarmcontrolpanel

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// goldenAlarm implements every alarm_control_panel method; a method the spec
// does not define raises NotImplementedError, as AlarmControlPanelEntity's.
type goldenAlarm struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenAlarm) SetAttr(name string, v any) bool {
	switch name {
	case "alarm_state":
		g.AttrAlarmState = platformtest.OptStr(v)
	case "code_format":
		g.AttrCodeFormat = platformtest.OptStr(v)
	case "changed_by":
		g.AttrChangedBy = platformtest.OptStr(v)
	case "code_arm_required":
		if b, ok := v.(bool); ok {
			g.AttrCodeArmRequired = entity.Set(b)
		} else {
			g.AttrCodeArmRequired = entity.Opt[bool]{}
		}
	default:
		return false
	}
	return true
}

func (g *goldenAlarm) call(method string, p *pyval.Dict) error {
	_, m := g.spec.Methods[method]
	_, r := g.spec.Raise[method]
	if !m && !r {
		return entity.ErrNotImplemented
	}
	return g.rec.Invoke(method, p)
}

func (g *goldenAlarm) AlarmDisarm(_ context.Context, code *string) error {
	return g.call("async_alarm_disarm", pyval.DictOf(AttrCode, pyval.Ptr(code)))
}

func (g *goldenAlarm) AlarmArmHome(_ context.Context, code *string) error {
	return g.call("async_alarm_arm_home", pyval.DictOf(AttrCode, pyval.Ptr(code)))
}

func (g *goldenAlarm) AlarmArmAway(_ context.Context, code *string) error {
	return g.call("async_alarm_arm_away", pyval.DictOf(AttrCode, pyval.Ptr(code)))
}

func (g *goldenAlarm) AlarmArmNight(_ context.Context, code *string) error {
	return g.call("async_alarm_arm_night", pyval.DictOf(AttrCode, pyval.Ptr(code)))
}

func (g *goldenAlarm) AlarmArmVacation(_ context.Context, code *string) error {
	return g.call("async_alarm_arm_vacation", pyval.DictOf(AttrCode, pyval.Ptr(code)))
}

func (g *goldenAlarm) AlarmArmCustomBypass(_ context.Context, code *string) error {
	return g.call("async_alarm_arm_custom_bypass", pyval.DictOf(AttrCode, pyval.Ptr(code)))
}

func (g *goldenAlarm) AlarmTrigger(_ context.Context, code *string) error {
	p := pyval.NewDict()
	if code != nil {
		p = pyval.DictOf(AttrCode, *code)
	}
	return g.call("async_alarm_trigger", p)
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenAlarm{spec: spec, rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}
