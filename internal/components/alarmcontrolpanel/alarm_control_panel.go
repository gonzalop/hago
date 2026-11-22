// Package alarmcontrolpanel is Home Assistant's alarm_control_panel component
// (AlarmControlPanelEntity, states, code options and services).
package alarmcontrolpanel

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain, attributes, states, code formats, features and services for alarm_control_panel.
const (
	Domain       = "alarm_control_panel"
	ScanInterval = 30 * time.Second

	AttrCode            = "code"
	AttrCodeFormat      = "code_format"
	AttrChangedBy       = "changed_by"
	AttrCodeArmRequired = "code_arm_required"
	ConfDefaultCode     = "default_code"

	StateDisarmed          = "disarmed"
	StateArmedHome         = "armed_home"
	StateArmedAway         = "armed_away"
	StateArmedNight        = "armed_night"
	StateArmedVacation     = "armed_vacation"
	StateArmedCustomBypass = "armed_custom_bypass"
	StatePending           = "pending"
	StateArming            = "arming"
	StateDisarming         = "disarming"
	StateTriggered         = "triggered"

	CodeFormatText   = "text"
	CodeFormatNumber = "number"

	FeatureArmHome         int64 = 1
	FeatureArmAway         int64 = 2
	FeatureArmNight        int64 = 4
	FeatureTrigger         int64 = 8
	FeatureArmCustomBypass int64 = 16
	FeatureArmVacation     int64 = 32

	ServiceAlarmDisarm          = "alarm_disarm"
	ServiceAlarmArmHome         = "alarm_arm_home"
	ServiceAlarmArmAway         = "alarm_arm_away"
	ServiceAlarmArmNight        = "alarm_arm_night"
	ServiceAlarmArmVacation     = "alarm_arm_vacation"
	ServiceAlarmArmCustomBypass = "alarm_arm_custom_bypass"
	ServiceAlarmTrigger         = "alarm_trigger"
)

// Panel is the interface implemented by entities embedding Entity.
type Panel interface {
	entity.Entity
	AlarmControlPanelEntity() *Entity
	AlarmState() *string
	CodeFormat() *string
	ChangedBy() *string
	CodeArmRequired() bool
}

// Disarmer handles alarm_disarm.
type Disarmer interface {
	AlarmDisarm(ctx context.Context, code *string) error
}

// HomeArmer handles alarm_arm_home.
type HomeArmer interface {
	AlarmArmHome(ctx context.Context, code *string) error
}

// AwayArmer handles alarm_arm_away.
type AwayArmer interface {
	AlarmArmAway(ctx context.Context, code *string) error
}

// NightArmer handles alarm_arm_night.
type NightArmer interface {
	AlarmArmNight(ctx context.Context, code *string) error
}

// VacationArmer handles alarm_arm_vacation.
type VacationArmer interface {
	AlarmArmVacation(ctx context.Context, code *string) error
}

// CustomBypassArmer handles alarm_arm_custom_bypass.
type CustomBypassArmer interface {
	AlarmArmCustomBypass(ctx context.Context, code *string) error
}

// Triggerer handles alarm_trigger.
type Triggerer interface {
	AlarmTrigger(ctx context.Context, code *string) error
}

// Entity is AlarmControlPanelEntity.
type Entity struct {
	entity.Base
	AttrAlarmState      *string
	AttrChangedBy       *string
	AttrCodeFormat      *string
	AttrCodeArmRequired entity.Opt[bool]

	// defaultCode is _alarm_control_panel_option_default_code.
	defaultCode string
}

// AlarmControlPanelEntity returns e so embedded entities satisfy Panel.
func (e *Entity) AlarmControlPanelEntity() *Entity { return e }

// AlarmState is _attr_alarm_state.
func (e *Entity) AlarmState() *string { return e.AttrAlarmState }

// ChangedBy is _attr_changed_by.
func (e *Entity) ChangedBy() *string { return e.AttrChangedBy }

// CodeFormat is _attr_code_format.
func (e *Entity) CodeFormat() *string { return e.AttrCodeFormat }

// CodeArmRequired is _attr_code_arm_required (defaults to true).
func (e *Entity) CodeArmRequired() bool {
	if v, ok := e.AttrCodeArmRequired.Get(); ok {
		return v
	}
	return true
}

func (e *Entity) self() Panel {
	if p, ok := e.Self().(Panel); ok && p.AlarmControlPanelEntity() == e {
		return p
	}
	return e
}

// SupportedFeatures returns _attr_supported_features, defaulting to 0.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

// State is the alarm state string or nil.
func (e *Entity) State() any {
	if s := e.self().AlarmState(); s != nil {
		return *s
	}
	return nil
}

// StateAttributes returns code_format, changed_by and code_arm_required.
func (e *Entity) StateAttributes() *pyval.Dict {
	p := e.self()
	return pyval.DictOf(
		AttrCodeFormat, optStr(p.CodeFormat()),
		AttrChangedBy, optStr(p.ChangedBy()),
		AttrCodeArmRequired, p.CodeArmRequired(),
	)
}

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// AddedToHass reads default_code from the entity registry options.
func (e *Entity) AddedToHass(context.Context) error {
	e.readEntityOptions()
	return nil
}

// RegistryEntryUpdated refreshes default_code from the entity registry options.
func (e *Entity) RegistryEntryUpdated() { e.readEntityOptions() }

func (e *Entity) readEntityOptions() {
	entry := e.RegistryEntry()
	if entry == nil {
		return
	}
	if entry.Options != nil {
		opts, _ := entry.Options.GetStr(Domain)
		if d, ok := opts.(*pyval.Dict); ok {
			if v, _ := d.GetStr(ConfDefaultCode); pyval.Truthy(v) {
				e.Mutate(func() { e.defaultCode = pyval.Str(v) })
				return
			}
		}
	}
	e.Mutate(func() { e.defaultCode = "" })
}

func codeOrDefault(p Panel, code *string) *string {
	if code != nil && *code != "" {
		return code
	}
	var def string
	p.EntityBase().Mutate(func() { def = p.AlarmControlPanelEntity().defaultCode })
	if def == "" {
		return nil
	}
	return &def
}

func checkCodeArmRequired(p Panel, code *string) (*string, error) {
	resolved := codeOrDefault(p, code)
	var req bool
	p.EntityBase().Mutate(func() { req = p.CodeArmRequired() })
	if (resolved == nil || *resolved == "") && req {
		return nil, &core.ServiceValidationError{
			TranslationDomain: Domain,
			TranslationKey:    "code_arm_required",
			Placeholders:      map[string]string{"entity_id": p.EntityBase().EntityID()},
		}
	}
	return resolved, nil
}

func codeFromCall(call *core.ServiceCall) *string {
	if call.Data == nil {
		return nil
	}
	v, ok := call.Data.GetStr(AttrCode)
	if !ok {
		return nil
	}
	s := pyval.Str(v)
	return &s
}

// Setup registers the alarm_control_panel component and its entity services.
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	fields := []schema.Field{schema.F(schema.Optional(AttrCode), schema.String)}
	regArm := func(name string, feature int64, method func(entity.Entity) func(context.Context, *string) error) {
		c.RegisterEntityService(name, entity.Service{
			Fields:           fields,
			RequiredFeatures: []int64{feature},
			Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
				p, ok := e.(Panel)
				if !ok {
					return nil, entity.ErrNotImplemented
				}
				code, err := checkCodeArmRequired(p, codeFromCall(call))
				if err != nil {
					return nil, err
				}
				fn := method(e)
				if fn == nil {
					return nil, entity.ErrNotImplemented
				}
				return nil, fn(ctx, code)
			},
		})
	}

	c.RegisterEntityService(ServiceAlarmDisarm, entity.Service{
		Fields: fields,
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			p, ok := e.(Panel)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			code := codeOrDefault(p, codeFromCall(call))
			d, ok := e.(Disarmer)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, d.AlarmDisarm(ctx, code)
		},
	})
	regArm(ServiceAlarmArmHome, FeatureArmHome, func(e entity.Entity) func(context.Context, *string) error {
		if a, ok := e.(HomeArmer); ok {
			return a.AlarmArmHome
		}
		return nil
	})
	regArm(ServiceAlarmArmAway, FeatureArmAway, func(e entity.Entity) func(context.Context, *string) error {
		if a, ok := e.(AwayArmer); ok {
			return a.AlarmArmAway
		}
		return nil
	})
	regArm(ServiceAlarmArmNight, FeatureArmNight, func(e entity.Entity) func(context.Context, *string) error {
		if a, ok := e.(NightArmer); ok {
			return a.AlarmArmNight
		}
		return nil
	})
	regArm(ServiceAlarmArmVacation, FeatureArmVacation, func(e entity.Entity) func(context.Context, *string) error {
		if a, ok := e.(VacationArmer); ok {
			return a.AlarmArmVacation
		}
		return nil
	})
	regArm(ServiceAlarmArmCustomBypass, FeatureArmCustomBypass, func(e entity.Entity) func(context.Context, *string) error {
		if a, ok := e.(CustomBypassArmer); ok {
			return a.AlarmArmCustomBypass
		}
		return nil
	})
	c.RegisterEntityService(ServiceAlarmTrigger, entity.Service{
		Fields:           fields,
		RequiredFeatures: []int64{FeatureTrigger},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			t, ok := e.(Triggerer)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, t.AlarmTrigger(ctx, codeFromCall(call))
		},
	})
	return c
}
