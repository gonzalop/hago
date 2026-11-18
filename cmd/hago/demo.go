package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/gonzalop/hago/internal/bootstrap"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/number"
	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/text"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// demoPlatform is the integration name the demo entities are registered
// under.
const demoPlatform = "hago_demo"

// Demo entities. Each is an integration-side entity as a real integration
// would write it: it implements the domain's service methods and writes its
// state after changing it.

type demoSwitch struct {
	switchcomp.Entity
	entity.Restore
}

func (s *demoSwitch) AddedToHass(context.Context) error {
	if last := s.LastState(); last != nil {
		on := last.State == entity.StateOn
		s.AttrIsOn = &on
	}
	return nil
}

func (s *demoSwitch) TurnOn(context.Context, *pyval.Dict) error {
	entity.Apply(s, func() { s.AttrIsOn = new(true) })
	return nil
}

func (s *demoSwitch) TurnOff(context.Context, *pyval.Dict) error {
	entity.Apply(s, func() { s.AttrIsOn = new(false) })
	return nil
}

type demoLight struct {
	light.Entity
}

func (l *demoLight) TurnOn(_ context.Context, p *pyval.Dict) error {
	entity.Apply(l, func() {
		l.AttrIsOn = new(true)
		if v, ok := p.GetStr(light.AttrBrightness); ok {
			n, _ := pyval.AsIndex(v)
			l.AttrBrightness = new(int64(n))
		}
		if v, ok := p.GetStr(light.AttrHSColor); ok {
			xs, _ := pyval.ToSlice(v)
			var hs [2]float64
			for i := range hs {
				hs[i], _ = pyval.AsFloat(xs[i])
			}
			l.AttrHSColor = &hs
		}
	})
	return nil
}

func (l *demoLight) TurnOff(context.Context, *pyval.Dict) error {
	entity.Apply(l, func() { l.AttrIsOn = new(false) })
	return nil
}

type demoNumber struct {
	number.RestoreEntity
}

func (n *demoNumber) AddedToHass(ctx context.Context) error {
	if err := n.RestoreEntity.AddedToHass(ctx); err != nil {
		return err
	}
	if last := n.LastNumberData(); last != nil && last.NativeValue != nil {
		n.AttrNativeValue = last.NativeValue
	}
	return nil
}

func (n *demoNumber) SetNativeValue(_ context.Context, v float64) error {
	entity.Apply(n, func() { n.AttrNativeValue = &v })
	return nil
}

type demoSelect struct {
	selectcomp.Entity
}

func (s *demoSelect) SelectOption(_ context.Context, option string) error {
	entity.Apply(s, func() { s.AttrCurrentOption = &option })
	return nil
}

type demoText struct {
	text.RestoreText
}

func (t *demoText) SetValue(_ context.Context, v string) error {
	entity.Apply(t, func() { t.AttrNativeValue = entity.Set(&v) })
	return nil
}

type demoButton struct {
	button.Entity
	presses int
}

func (b *demoButton) Press(context.Context) error {
	b.presses++
	return nil
}

func named[T interface{ EntityBase() *entity.Base }](e T, name, uniqueID string) T {
	b := e.EntityBase()
	b.Attr.Name = entity.Str(name)
	b.Attr.UniqueID = &uniqueID
	b.Attr.ShouldPoll = entity.Set(false)
	return e
}

// runDemo runs hago on configDir: it creates registry content and entities
// of every ported domain, calls their services and stops, persisting
// .storage as Home Assistant would.
func runDemo(configDir string) error {
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	in, err := bootstrap.Start(bootstrap.Options{ConfigDir: configDir, Log: log, Setup: setupDemo})
	if err != nil {
		return err
	}
	ctx := context.Background()

	// Service calls.
	calls := []struct {
		domain, service string
		data            map[string]any
	}{
		{"switch", "toggle", map[string]any{"entity_id": "switch.coffee_maker"}},
		{"light", "turn_on", map[string]any{"entity_id": "light.desk_lamp", "brightness_pct": int64(40), "hs_color": pyval.NewList(int64(30), int64(80))}},
		{"number", "set_value", map[string]any{"entity_id": "number.volume", "value": 55.5}},
		{"select", "select_next", map[string]any{"entity_id": "select.mode"}},
		{"text", "set_value", map[string]any{"entity_id": "text.note", "value": "written by hago"}},
		{"button", "press", map[string]any{"entity_id": "button.doorbell"}},
	}
	for _, c := range calls {
		data := pyval.NewDict()
		for k, v := range c.data {
			_ = data.Set(k, v)
		}
		if _, err := in.Hass.Services.Call(ctx, c.domain, c.service, data, core.CallOptions{Blocking: true}); err != nil {
			return fmt.Errorf("%s.%s: %w", c.domain, c.service, err)
		}
	}
	for _, s := range in.Hass.States.All() {
		fmt.Printf("%s = %s %s\n", s.EntityID, s.State, pyval.Repr(s.Attributes))
	}

	stopCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	in.Stop(stopCtx)
	return nil
}

// setupDemo creates the demo registry content (once) and adds one entity
// of every ported domain on platform hago_demo.
func setupDemo(in *bootstrap.Instance) error {
	ctx := context.Background()
	reg := in.Registries
	var err error

	// Core config, as onboarding would set it.
	if in.Config.Source() == coreconfig.SourceDefault {
		if err := in.Config.Update(pyval.DictOf(
			"location_name", "hago demo", "latitude", 52.3731, "longitude", 4.8922, "elevation", int64(2),
			"time_zone", "Europe/Amsterdam", "country", "NL", "currency", "EUR",
		)); err != nil {
			return err
		}
	}

	// Registries: a floor with an area, a label and a category.
	floor := reg.Floors.GetByName("Ground floor")
	if floor == nil {
		if floor, err = reg.Floors.Create("Ground floor", registry.FloorCreate{Level: new(int64(0)), Icon: new("mdi:home-floor-0")}); err != nil {
			return err
		}
	}
	area := reg.Areas.GetByName("Study")
	if area == nil {
		if area, err = reg.Areas.Create("Study", registry.AreaCreate{FloorID: &floor.FloorID, Aliases: []string{"Office"}}); err != nil {
			return err
		}
	}
	label := reg.Labels.GetByName("Demo")
	if label == nil {
		if label, err = reg.Labels.Create("Demo", registry.LabelCreate{Color: new("indigo"), Icon: new("mdi:flask")}); err != nil {
			return err
		}
	}
	if len(reg.Categories.List("automation")) == 0 {
		if _, err := reg.Categories.Create("automation", "Lighting", new("mdi:lightbulb")); err != nil {
			return err
		}
	}
	if _, err := reg.Issues.GetOrCreate(demoPlatform, "demo_issue", registry.IssueCreate{
		Severity: "warning", TranslationKey: "demo_issue", IsPersistent: true,
	}); err != nil {
		return err
	}

	// Entities of every ported domain.
	sw := named(&demoSwitch{}, "Coffee maker", "switch_coffee")
	sw.Attr.DeviceClass = entity.Set(new(switchcomp.DeviceClassOutlet))
	lamp := named(&demoLight{}, "Desk lamp", "light_desk")
	lamp.AttrIsOn = new(false)
	lamp.AttrSupportedColorModes = []string{light.ColorModeHS}
	lamp.AttrColorMode = new(light.ColorModeHS)
	temp := named(&sensor.RestoreEntity{}, "Study temperature", "sensor_temp")
	temp.Attr.DeviceClass = entity.Set(new(sensor.DeviceClassTemperature))
	temp.AttrStateClass = entity.Set(new(sensor.StateClassMeasurement))
	temp.AttrNativeUnitOfMeasurement = entity.Set(new("°C"))
	temp.AttrNativeValue = 21.5
	vol := named(&demoNumber{}, "Volume", "number_volume")
	vol.AttrNativeMinValue = entity.Set(0.0)
	vol.AttrNativeMaxValue = entity.Set(100.0)
	vol.AttrNativeValue = new(30.0)
	mode := named(&demoSelect{}, "Mode", "select_mode")
	mode.AttrOptions = []string{"eco", "comfort", "boost"}
	mode.AttrCurrentOption = new("eco")
	note := named(&demoText{}, "Note", "text_note")
	note.AttrNativeValue = entity.Set(new("hello"))
	bell := named(&demoButton{}, "Doorbell", "button_bell")

	adds := []struct {
		setup func(*entity.Manager) *entity.Component
		e     entity.Entity
	}{
		{switchcomp.Setup, sw}, {light.Setup, lamp}, {sensor.Setup, temp},
		{number.Setup, vol}, {selectcomp.Setup, mode}, {text.Setup, note}, {button.Setup, bell},
	}
	for _, a := range adds {
		comp := a.setup(in.Entities)
		p := in.Entities.NewPlatform(comp.Domain(), demoPlatform, entity.PlatformOptions{})
		if err := p.AddEntities(ctx, []entity.Entity{a.e}, false, nil); err != nil {
			return fmt.Errorf("adding %s entity: %w", comp.Domain(), err)
		}
	}

	// Registry customization of the entities.
	for _, id := range []string{"switch.coffee_maker", "light.desk_lamp", "sensor.study_temperature"} {
		if _, err := reg.Entities.UpdateEntity(id, registry.EntityUpdate{
			AreaID: registry.Set(&area.ID), Labels: registry.Set([]string{label.LabelID}),
		}); err != nil {
			return err
		}
	}
	return nil
}
