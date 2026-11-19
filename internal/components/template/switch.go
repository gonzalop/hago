package templatecomp

import (
	"context"
	"strings"

	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Switch is StateSwitchEntity.
type Switch struct {
	switchcomp.Entity
	entity.Restore
	common
}

// resultOn and resultOff are RESULT_ON and RESULT_OFF.
var resultOn, resultOff = []string{"1", "true", "yes", "on", "enable"}, []string{"0", "false", "no", "off", "disable"}

func newSwitch(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string) *Switch {
	s := &Switch{}
	s.init(s, env, h, conf, switchcomp.Domain, []string{"device_class"}, true, "state")
	s.Attr.UniqueID = uid
	s.Attr.ShouldPoll = entity.Set(false)
	s.setupStateTemplate("_attr_is_on", s.boolean, nil, func(v any) {
		b, ok := v.(bool)
		if !ok {
			s.AttrIsOn = nil
			return
		}
		s.AttrIsOn = &b
	})
	s.scripts = scriptOptions(conf, "turn_on", "turn_off")
	return s
}

// boolean is tcv.boolean for the state.
func (s *Switch) boolean(res any) any {
	if res == nil {
		return nil
	}
	if b, ok := res.(bool); ok {
		return b
	}
	if v, err := schema.Boolean(res); err == nil {
		return v
	}
	s.logResultError("state", res, "expected one of "+strings.Join(append(append([]string{}, resultOn...), resultOff...), ", "))
	return nil
}

// TurnOn implements entity.TurnOner.
func (s *Switch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	return s.turn(ctx, "turn_on", true)
}

// TurnOff implements entity.TurnOffer.
func (s *Switch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	return s.turn(ctx, "turn_off", false)
}

// turn is async_turn_on and async_turn_off.
func (s *Switch) turn(_ context.Context, script string, on bool) error {
	if err := s.runScript(script); err != nil {
		return err
	}
	var assumed bool
	s.Mutate(func() { assumed = s.assumedState })
	if assumed {
		entity.Apply(s, func() { s.AttrIsOn = &on })
	}
	return nil
}

func (s *Switch) restoredSet() bool { return s.AttrIsOn != nil }
func (s *Switch) restoreLastStateState(last *core.State) bool {
	on := last.State == entity.StateOn
	s.AttrIsOn = &on
	return true
}

// AddedToHass implements entity.AddedToHass.
func (s *Switch) AddedToHass(context.Context) error {
	s.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (s *Switch) EntityIDChanged(string) { s.entityIDChanged() }
