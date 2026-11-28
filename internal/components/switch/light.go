package switchcomp

import (
	"context"
	"fmt"
	"strings"

	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// DefaultLightSwitchName is switch/light.py's DEFAULT_NAME.
const DefaultLightSwitchName = "Light Switch"

// HasPlatform reports whether switch provides a YAML platform for domain.
func HasPlatform(domain string) bool { return domain == light.Domain }

// switchEntityDomainValidator is cv.entity_domain("switch").
func switchEntityDomainValidator(v any) (any, error) {
	s, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	id := strings.ToLower(s.(string))
	if !core.ValidEntityID(id) {
		return nil, schema.Errorf(fmt.Sprintf("Entity ID %s is an invalid entity ID", id))
	}
	dom, _, _ := core.SplitEntityID(id)
	if dom != Domain {
		return nil, schema.Errorf(fmt.Sprintf("Entity ID %s does not belong to domain %s", id, Domain))
	}
	return id, nil
}

// ValidateLightPlatform validates a `light: - platform: switch` entry
// (switch/light.py's PLATFORM_SCHEMA).
func ValidateLightPlatform(cfg *pyval.Dict) (*pyval.Dict, error) {
	sch := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("platform"), schema.String),
		schema.F(schema.Optional("entity_namespace"), schema.String),
		schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
		schema.F(schema.Default("name", DefaultLightSwitchName), schema.String),
		schema.F(schema.Required("entity_id"), switchEntityDomainValidator),
	)
	v, err := sch.Validate(cfg)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// AddLightPlatform sets up a validated `light: - platform: switch` entry
// (switch/light.py's async_setup_platform).
func AddLightPlatform(ctx context.Context, m *entity.Manager, cfg *pyval.Dict) error {
	nameRaw, _ := cfg.GetStr("name")
	name, _ := nameRaw.(string)
	if name == "" {
		name = DefaultLightSwitchName
	}
	eidRaw, _ := cfg.GetStr("entity_id")
	switchEntityID, _ := eidRaw.(string)

	var uniqueID *string
	if reg := m.Registries(); reg != nil && reg.Entities != nil {
		if wrapped := reg.Entities.Get(switchEntityID); wrapped != nil && wrapped.UniqueID != "" {
			uid := wrapped.UniqueID
			uniqueID = &uid
		}
	}

	var ns *string
	if nsRaw, ok := cfg.GetStr("entity_namespace"); ok {
		if s, ok := nsRaw.(string); ok && s != "" {
			ns = &s
		}
	}

	comp := m.Component(light.Domain)
	if comp == nil {
		comp = light.Setup(m)
	}
	plat := comp.YAMLPlatform(Domain, 0, ns, nil)
	return plat.AddEntities(ctx, []entity.Entity{NewLightSwitch(name, switchEntityID, uniqueID)}, false, nil)
}

// LightSwitch wraps a switch entity as a light entity (switch/light.py's
// LightSwitch).
type LightSwitch struct {
	light.Entity
	switchEntityID string
}

// NewLightSwitch constructs a LightSwitch for switchEntityID.
func NewLightSwitch(name, switchEntityID string, uniqueID *string) *LightSwitch {
	e := &LightSwitch{switchEntityID: switchEntityID}
	e.Attr.Name = entity.Set(&name)
	e.Attr.UniqueID = uniqueID
	e.Attr.ShouldPoll = entity.Set(false)
	e.AttrColorMode = new(light.ColorModeOnOff)
	e.AttrSupportedColorModes = []string{light.ColorModeOnOff}
	return e
}

// TurnOn forwards light.turn_on to switch.turn_on.
func (e *LightSwitch) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	_, err := e.Hass().Services.Call(ctx, Domain, entity.ServiceTurnOn,
		pyval.DictOf(entity.KeyEntityID, e.switchEntityID),
		core.CallOptions{Blocking: true, Context: e.Context()})
	return err
}

// TurnOff forwards light.turn_off to switch.turn_off.
func (e *LightSwitch) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	_, err := e.Hass().Services.Call(ctx, Domain, entity.ServiceTurnOff,
		pyval.DictOf(entity.KeyEntityID, e.switchEntityID),
		core.CallOptions{Blocking: true, Context: e.Context()})
	return err
}

// AddedToHass tracks the wrapped switch's state changes and initializes state.
func (e *LightSwitch) AddedToHass(context.Context) error {
	e.OnRemove(e.Hass().TrackStateChangeEvent([]string{e.switchEntityID}, func(ev *core.Event) {
		e.syncState(true, ev.Context)
	}))
	e.syncState(false, nil)
	return nil
}

func (e *LightSwitch) syncState(write bool, evCtx *core.Context) {
	st := e.Hass().States.Get(e.switchEntityID)
	update := func() {
		if st == nil || st.State == entity.StateUnavailable {
			e.Attr.Available = entity.Set(false)
			return
		}
		e.Attr.Available = entity.Set(true)
		on := st.State == entity.StateOn
		e.AttrIsOn = &on
	}
	if !write {
		e.Mutate(update)
		return
	}
	if evCtx != nil {
		e.SetContext(evCtx)
	}
	entity.Apply(e, update)
}
