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
	common
	scripts map[string]bool
}

// resultOn and resultOff are RESULT_ON and RESULT_OFF.
var resultOn, resultOff = []string{"1", "true", "yes", "on", "enable"}, []string{"0", "false", "no", "off", "disable"}

func newSwitch(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string) *Switch {
	s := &Switch{scripts: map[string]bool{}}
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
	for _, k := range []string{"turn_on", "turn_off"} {
		if v, _ := conf.GetStr(k); v != nil {
			s.scripts[k] = true
		}
	}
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
// shortcut: the actions need the script engine (stage 5); a switch with
// them fails the call instead of running them.
func (s *Switch) turn(_ context.Context, script string, on bool) error {
	if s.scripts[script] {
		return &core.HomeAssistantError{Msg: "hago does not run template switch actions yet (" + script + ")"}
	}
	var assumed bool
	s.Mutate(func() { assumed = s.assumedState })
	if assumed {
		entity.Apply(s, func() { s.AttrIsOn = &on })
	}
	return nil
}

// AddedToHass implements entity.AddedToHass.
func (s *Switch) AddedToHass(context.Context) error {
	s.addedToHass()
	return nil
}

// EntityIDChanged implements entity.IDChanged.
func (s *Switch) EntityIDChanged(string) { s.entityIDChanged() }
