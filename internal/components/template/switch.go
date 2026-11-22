package templatecomp

import (
	"context"

	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// Switch is StateSwitchEntity and TriggerSwitchEntity.
type Switch struct {
	switchcomp.Entity
	entity.Restore
	common
}

func newSwitch(env *template.Env, h *core.Hass, conf *pyval.Dict, uid *string, coord *coordinator) *Switch {
	s := &Switch{}
	s.init(s, env, h, conf, switchcomp.Domain, []string{"device_class"}, true, "state", coord)
	s.Attr.UniqueID = uid
	s.Attr.ShouldPoll = entity.Set(false)
	s.setupStateTemplate("_attr_is_on", func(v any) any { return s.boolean("state", v) }, nil, func(v any) {
		b, ok := v.(bool)
		if !ok {
			s.AttrIsOn = nil
			return
		}
		s.AttrIsOn = &b
	})
	s.scripts = s.addScripts(conf, "turn_on", "turn_off")
	return s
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
func (s *Switch) turn(ctx context.Context, script string, on bool) error {
	if err := s.runScript(ctx, script, nil); err != nil {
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
