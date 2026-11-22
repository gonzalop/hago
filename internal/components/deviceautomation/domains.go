package deviceautomation

import (
	"context"
	"sort"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/humidifier"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/number"
	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/text"
	"github.com/gonzalop/hago/internal/components/vacuum"
	"github.com/gonzalop/hago/internal/components/waterheater"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

var (
	triggerPlatforms   = map[string]*triggerPlatform{}
	conditionPlatforms = map[string]*conditionPlatform{}
	actionPlatforms    = map[string]*actionPlatform{}
)

func init() {
	initToggleAndSimple()
	initSelect()
	initAlarmControlPanel()
	initClimate()
	initCover()
	initHumidifier()
	initDeviceTracker()
	initBinarySensor()
	initSensor()
	initMQTT()
}

func initToggleAndSimple() {
	// switch
	triggerPlatforms["switch"] = toggleTriggerPlatform("switch")
	conditionPlatforms["switch"] = toggleConditionPlatform("switch")
	switchAct, _ := toggleActionValidate(nil, "switch")
	actionPlatforms["switch"] = switchAct

	// update
	triggerPlatforms["update"] = toggleTriggerPlatform("update")

	// fan
	triggerPlatforms["fan"] = toggleTriggerPlatform("fan")
	conditionPlatforms["fan"] = simpleStateConditionPlatform("fan",
		map[string]string{"is_on": "on", "is_off": "off"},
		func(_ *Env, _, _ string) []string { return []string{"is_off", "is_on"} },
	)
	fanAct, _ := toggleActionValidate(nil, "fan")
	actionPlatforms["fan"] = fanAct

	// light
	triggerPlatforms["light"] = toggleTriggerPlatform("light")
	conditionPlatforms["light"] = toggleConditionPlatform("light")
	lightActSch := actionExtend(
		f(req("entity_id"), cv.EntityIDOrUUID),
		f(req("domain"), schema.Literal(light.Domain)),
		f(req("type"), schema.In("toggle", "turn_off", "turn_on", "brightness_increase", "brightness_decrease", "flash")),
		f(opt("brightness_pct"), light.ValidBrightnessPct),
		f(opt("flash"), light.ValidFlash),
	)
	actionPlatforms["light"] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, lightActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			t := pyval.Str(mustGet(config, "type"))
			if t == "turn_off" || t == "toggle" {
				return callEntityService(ctx, e, light.Domain, t, mustGet(config, "entity_id"), nil, hctx)
			}
			extra := map[string]any{}
			switch t {
			case "brightness_increase":
				extra[light.AttrBrightnessStepPct] = int64(10)
			case "brightness_decrease":
				extra[light.AttrBrightnessStepPct] = int64(-10)
			case "flash":
				flash := any(light.FlashShort)
				if f, ok := config.GetStr("flash"); ok {
					flash = f
				}
				extra[light.AttrFlash] = flash
			default:
				if pct, ok := config.GetStr("brightness_pct"); ok {
					extra[light.AttrBrightnessPct] = pct
				}
			}
			return callEntityService(ctx, e, light.Domain, "turn_on", mustGet(config, "entity_id"), extra, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			baseAct, _ := toggleActionValidate(e, light.Domain)
			actions := baseAct.list(e, deviceID)
			actions = append(actions, listForEntities(e, deviceID, light.Domain, func(entryID, entityID string) []*pyval.Dict {
				var out []*pyval.Dict
				modes, ok, _ := light.GetSupportedColorModes(e.Hass, e.entities(), entityID)
				if ok && light.BrightnessSupported(modes) {
					out = append(out,
						pyval.DictOf("device_id", deviceID, "domain", light.Domain, "entity_id", entryID, "type", "brightness_increase"),
						pyval.DictOf("device_id", deviceID, "domain", light.Domain, "entity_id", entryID, "type", "brightness_decrease"),
					)
				}
				if entitySupportedFeatures(e, entityID)&light.FeatureFlash != 0 {
					out = append(out, pyval.DictOf("device_id", deviceID, "domain", light.Domain, "entity_id", entryID, "type", "flash"))
				}
				return out
			})...)
			return actions
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			if pyval.Str(mustGet(config, "type")) != "turn_on" {
				return nil, nil
			}
			var modes []string
			var features int64
			reg := e.entities()
			if reg != nil {
				if entry := reg.Get(pyval.Str(mustGet(config, "entity_id"))); entry != nil {
					modes, _, _ = light.GetSupportedColorModes(e.Hass, reg, entry.EntityID)
					features = entitySupportedFeatures(e, entry.EntityID)
				}
			}
			var fields []form.Field
			if light.BrightnessSupported(modes) {
				fields = append(fields, form.F(opt("brightness_pct"), form.All(form.CoerceFloat, form.Range(int64(0), int64(100)))))
			}
			if features&light.FeatureFlash != 0 {
				fields = append(fields, form.F(opt("flash"), form.In(light.FlashShort, light.FlashLong)))
			}
			if len(fields) == 0 {
				return nil, nil
			}
			return form.New(fields...), nil
		},
	}

	// button
	triggerPlatforms["button"] = &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			return triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.In("pressed")),
			)
		},
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			return attachStateTrigger(te, config, action, info, nil, nil)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, button.Domain, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("platform", "device", "device_id", deviceID, "domain", button.Domain, "entity_id", entryID, "type", "pressed"),
				}
			})
		},
	}
	btnActSch := actionExtend(
		f(req("type"), schema.In("press")),
		f(req("entity_id"), cv.EntityIDOrUUID),
	)
	actionPlatforms["button"] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, btnActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			return callEntityService(ctx, e, button.Domain, button.ServicePress, mustGet(config, "entity_id"), nil, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, button.Domain, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("device_id", deviceID, "domain", button.Domain, "entity_id", entryID, "type", "press"),
				}
			})
		},
	}

	// number
	numActSch := actionExtend(
		f(req("type"), schema.Literal("set_value")),
		f(req("entity_id"), cv.EntityIDOrUUID),
		f(req("value"), schema.CoerceFloat),
	)
	actionPlatforms["number"] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, numActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			return callEntityService(ctx, e, number.Domain, number.ServiceSetValue, mustGet(config, "entity_id"),
				map[string]any{number.AttrValue: mustGet(config, "value")}, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, number.Domain, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("device_id", deviceID, "domain", number.Domain, "entity_id", entryID, "type", "set_value"),
				}
			})
		},
		capabilities: func(_ *Env, _ *pyval.Dict) (*form.Schema, error) {
			return form.New(form.F(req("value"), form.CoerceFloat)), nil
		},
	}

	// text
	textActSch := actionExtend(
		f(req("type"), schema.Literal("set_value")),
		f(req("entity_id"), cv.EntityIDOrUUID),
		f(req("value"), schema.String),
	)
	actionPlatforms["text"] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, textActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			return callEntityService(ctx, e, text.Domain, text.ServiceSetValue, mustGet(config, "entity_id"),
				map[string]any{text.AttrValue: mustGet(config, "value")}, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, text.Domain, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("device_id", deviceID, "domain", text.Domain, "entity_id", entryID, "type", "set_value"),
				}
			})
		},
		capabilities: func(_ *Env, _ *pyval.Dict) (*form.Schema, error) {
			return form.New(form.F(req("value"), form.String)), nil
		},
	}

	// water_heater
	whActSch := actionExtend(
		f(req("type"), schema.In("turn_on", "turn_off")),
		f(req("entity_id"), cv.EntityIDOrUUID),
	)
	actionPlatforms["water_heater"] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, whActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			svc := "turn_off"
			if pyval.Str(mustGet(config, "type")) == "turn_on" {
				svc = "turn_on"
			}
			return callEntityService(ctx, e, waterheater.Domain, svc, mustGet(config, "entity_id"), nil, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, waterheater.Domain, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("device_id", deviceID, "domain", waterheater.Domain, "entity_id", entryID, "type", "turn_on"),
					pyval.DictOf("device_id", deviceID, "domain", waterheater.Domain, "entity_id", entryID, "type", "turn_off"),
				}
			})
		},
	}

	// lock
	lockTriggerTypes := map[string]string{
		"jammed": lock.StateJammed, "locked": lock.StateLocked, "locking": lock.StateLocking,
		"open": lock.StateOpen, "opening": lock.StateOpening, "unlocked": lock.StateUnlocked, "unlocking": lock.StateUnlocking,
	}
	lockTriggerOrder := sortedMapKeys(lockTriggerTypes)
	triggerPlatforms["lock"] = simpleStateTriggerPlatform(lock.Domain, lockTriggerTypes, func(_ *Env, _, _ string) []string {
		return lockTriggerOrder
	})
	lockCondTypes := map[string]string{
		"is_jammed": lock.StateJammed, "is_locked": lock.StateLocked, "is_locking": lock.StateLocking,
		"is_open": lock.StateOpen, "is_opening": lock.StateOpening, "is_unlocked": lock.StateUnlocked, "is_unlocking": lock.StateUnlocking,
	}
	lockCondOrder := sortedMapKeys(lockCondTypes)
	conditionPlatforms["lock"] = simpleStateConditionPlatform(lock.Domain, lockCondTypes, func(_ *Env, _, _ string) []string {
		return lockCondOrder
	})
	lockActSch := actionExtend(
		f(req("type"), schema.In("lock", "unlock", "open")),
		f(req("entity_id"), cv.EntityIDOrUUID),
	)
	actionPlatforms["lock"] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, lockActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			return callEntityService(ctx, e, lock.Domain, pyval.Str(mustGet(config, "type")), mustGet(config, "entity_id"), nil, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, lock.Domain, func(entryID, entityID string) []*pyval.Dict {
				out := []*pyval.Dict{
					pyval.DictOf("device_id", deviceID, "domain", lock.Domain, "entity_id", entryID, "type", "lock"),
					pyval.DictOf("device_id", deviceID, "domain", lock.Domain, "entity_id", entryID, "type", "unlock"),
				}
				if entitySupportedFeatures(e, entityID)&lock.FeatureOpen != 0 {
					out = append(out, pyval.DictOf("device_id", deviceID, "domain", lock.Domain, "entity_id", entryID, "type", "open"))
				}
				return out
			})
		},
	}

	// vacuum
	triggerPlatforms["vacuum"] = simpleStateTriggerPlatform(vacuum.Domain,
		map[string]string{"cleaning": vacuum.ActivityCleaning, "docked": vacuum.ActivityDocked},
		func(_ *Env, _, _ string) []string { return []string{"cleaning", "docked"} },
	)
	conditionPlatforms["vacuum"] = &conditionPlatform{
		schema: conditionExtend(
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req("type"), schema.In("is_cleaning", "is_docked")),
		),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			eid := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
			want := []string{vacuum.ActivityCleaning, vacuum.ActivityReturning}
			if pyval.Str(mustGet(config, "type")) == "is_docked" {
				want = []string{vacuum.ActivityDocked}
			}
			return condition.CheckerFunc(func(_ context.Context, _ map[string]any) (condition.Result, error) {
				if eid != "" && stateEntryIn(ce.Hass.States.Get(eid), want) {
					return condition.True, nil
				}
				return condition.False, nil
			}), nil
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, vacuum.Domain, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("condition", "device", "device_id", deviceID, "domain", vacuum.Domain, "entity_id", entryID, "type", "is_cleaning"),
					pyval.DictOf("condition", "device", "device_id", deviceID, "domain", vacuum.Domain, "entity_id", entryID, "type", "is_docked"),
				}
			})
		},
	}
	vacActSch := actionExtend(
		f(req("type"), schema.In("clean", "dock")),
		f(req("entity_id"), cv.EntityIDOrUUID),
	)
	actionPlatforms["vacuum"] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, vacActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			svc := vacuum.ServiceStart
			if pyval.Str(mustGet(config, "type")) == "dock" {
				svc = vacuum.ServiceReturnToBase
			}
			return callEntityService(ctx, e, vacuum.Domain, svc, mustGet(config, "entity_id"), nil, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, vacuum.Domain, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("device_id", deviceID, "domain", vacuum.Domain, "entity_id", entryID, "type", "clean"),
					pyval.DictOf("device_id", deviceID, "domain", vacuum.Domain, "entity_id", entryID, "type", "dock"),
				}
			})
		},
	}
}

func initSelect() {
	dom := selectcomp.Domain
	triggerPlatforms[dom] = &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			return triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.In("current_option_changed")),
				f(opt("to"), schema.CoerceStr),
				f(opt("from"), schema.CoerceStr),
				f(opt("for"), cv.PositiveTimePeriodDict),
			)
		},
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			sc := pyval.DictOf("platform", "state", "entity_id", mustGet(config, "entity_id"))
			for _, k := range []string{"to", "from", "for"} {
				if v, ok := config.GetStr(k); ok {
					_ = sc.Set(k, v)
				}
			}
			devInfo := *info
			devInfo.PlatformType = "device"
			return te.AttachConfig(sc, action, &devInfo)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "current_option_changed"),
				}
			})
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			opts := capabilityStrings(e, pyval.Str(mustGet(config, "entity_id")), selectcomp.AttrOptions)
			return form.New(
				form.F(opt("from"), form.In(opts...)),
				form.F(opt("to"), form.In(opts...)),
				positiveTimePeriodField,
			), nil
		},
	}

	conditionPlatforms[dom] = &conditionPlatform{
		schema: conditionExtend(
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req("type"), schema.In("selected_option")),
			f(req("option"), schema.Str),
			f(opt("for"), cv.PositiveTimePeriodDict),
		),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			eid := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
			option := mustGet(config, "option")
			forVal, _ := config.GetStr("for")
			return condition.CheckerFunc(func(ctx context.Context, vars map[string]any) (condition.Result, error) {
				if eid == "" || ce.Hass.States.Get(eid) == nil {
					return condition.False, nil
				}
				ok, err := ce.State(ctx, eid, []any{option}, forVal, nil, vars)
				if err != nil {
					return condition.False, err
				}
				if ok {
					return condition.True, nil
				}
				return condition.False, nil
			}), nil
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("condition", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "selected_option"),
				}
			})
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			opts := capabilityStrings(e, pyval.Str(mustGet(config, "entity_id")), selectcomp.AttrOptions)
			return form.New(
				form.F(req("option"), form.In(opts...)),
				positiveTimePeriodField,
			), nil
		},
	}

	selectActSch := taggedUnion("type", map[string]schema.Validator{
		selectcomp.ServiceSelectFirst: actionExtend(f(req("type"), schema.Literal(selectcomp.ServiceSelectFirst)), f(req("entity_id"), cv.EntityIDOrUUID)),
		selectcomp.ServiceSelectLast:  actionExtend(f(req("type"), schema.Literal(selectcomp.ServiceSelectLast)), f(req("entity_id"), cv.EntityIDOrUUID)),
		selectcomp.ServiceSelectNext: actionExtend(
			f(req("type"), schema.Literal(selectcomp.ServiceSelectNext)),
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(schema.Default(selectcomp.AttrCycle, true), schema.Boolean),
		),
		selectcomp.ServiceSelectPrevious: actionExtend(
			f(req("type"), schema.Literal(selectcomp.ServiceSelectPrevious)),
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(schema.Default(selectcomp.AttrCycle, true), schema.Boolean),
		),
		selectcomp.ServiceSelectOption: actionExtend(
			f(req("type"), schema.Literal(selectcomp.ServiceSelectOption)),
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req(selectcomp.AttrOption), schema.String),
		),
	}, nil)
	actionPlatforms[dom] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, selectActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			t := pyval.Str(mustGet(config, "type"))
			extra := map[string]any{}
			switch t {
			case selectcomp.ServiceSelectOption:
				extra[selectcomp.AttrOption] = mustGet(config, selectcomp.AttrOption)
			case selectcomp.ServiceSelectNext, selectcomp.ServiceSelectPrevious:
				extra[selectcomp.AttrCycle] = mustGet(config, selectcomp.AttrCycle)
			}
			return callEntityService(ctx, e, dom, t, mustGet(config, "entity_id"), extra, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			services := []string{
				selectcomp.ServiceSelectFirst,
				selectcomp.ServiceSelectLast,
				selectcomp.ServiceSelectNext,
				selectcomp.ServiceSelectOption,
				selectcomp.ServiceSelectPrevious,
			}
			var out []*pyval.Dict
			for _, svc := range services {
				out = append(out, listForEntities(e, deviceID, dom, func(entryID, _ string) []*pyval.Dict {
					return []*pyval.Dict{
						pyval.DictOf("device_id", deviceID, "domain", dom, "entity_id", entryID, "type", svc),
					}
				})...)
			}
			return out
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			switch pyval.Str(mustGet(config, "type")) {
			case selectcomp.ServiceSelectNext, selectcomp.ServiceSelectPrevious:
				return form.New(form.F(schema.Default(selectcomp.AttrCycle, true), form.Boolean)), nil
			case selectcomp.ServiceSelectOption:
				opts := capabilityStrings(e, pyval.Str(mustGet(config, "entity_id")), selectcomp.AttrOptions)
				return form.New(form.F(req(selectcomp.AttrOption), form.In(opts...))), nil
			}
			return nil, nil
		},
	}
}

func initAlarmControlPanel() {
	dom := alarmcontrolpanel.Domain
	trigStates := map[string]string{
		"triggered":      alarmcontrolpanel.StateTriggered,
		"disarmed":       alarmcontrolpanel.StateDisarmed,
		"arming":         alarmcontrolpanel.StateArming,
		"armed_home":     alarmcontrolpanel.StateArmedHome,
		"armed_away":     alarmcontrolpanel.StateArmedAway,
		"armed_night":    alarmcontrolpanel.StateArmedNight,
		"armed_vacation": alarmcontrolpanel.StateArmedVacation,
	}
	triggerPlatforms[dom] = simpleStateTriggerPlatform(dom, trigStates, func(e *Env, _, entityID string) []string {
		sf := entitySupportedFeatures(e, entityID)
		out := []string{"arming", "disarmed", "triggered"}
		if sf&alarmcontrolpanel.FeatureArmHome != 0 {
			out = append(out, "armed_home")
		}
		if sf&alarmcontrolpanel.FeatureArmAway != 0 {
			out = append(out, "armed_away")
		}
		if sf&alarmcontrolpanel.FeatureArmNight != 0 {
			out = append(out, "armed_night")
		}
		if sf&alarmcontrolpanel.FeatureArmVacation != 0 {
			out = append(out, "armed_vacation")
		}
		return out
	})

	condStates := map[string]string{
		"is_triggered":           alarmcontrolpanel.StateTriggered,
		"is_disarmed":            alarmcontrolpanel.StateDisarmed,
		"is_armed_home":          alarmcontrolpanel.StateArmedHome,
		"is_armed_away":          alarmcontrolpanel.StateArmedAway,
		"is_armed_night":         alarmcontrolpanel.StateArmedNight,
		"is_armed_vacation":      alarmcontrolpanel.StateArmedVacation,
		"is_armed_custom_bypass": alarmcontrolpanel.StateArmedCustomBypass,
	}
	conditionPlatforms[dom] = simpleStateConditionPlatform(dom, condStates, func(e *Env, _, entityID string) []string {
		sf := entitySupportedFeatures(e, entityID)
		out := []string{"is_disarmed", "is_triggered"}
		if sf&alarmcontrolpanel.FeatureArmHome != 0 {
			out = append(out, "is_armed_home")
		}
		if sf&alarmcontrolpanel.FeatureArmAway != 0 {
			out = append(out, "is_armed_away")
		}
		if sf&alarmcontrolpanel.FeatureArmNight != 0 {
			out = append(out, "is_armed_night")
		}
		if sf&alarmcontrolpanel.FeatureArmVacation != 0 {
			out = append(out, "is_armed_vacation")
		}
		if sf&alarmcontrolpanel.FeatureArmCustomBypass != 0 {
			out = append(out, "is_armed_custom_bypass")
		}
		return out
	})

	acpActSch := actionExtend(
		f(req("type"), schema.In("arm_away", "arm_home", "arm_night", "arm_vacation", "disarm", "trigger")),
		f(req("entity_id"), cv.EntityIDOrUUID),
		f(opt("code"), schema.String),
	)
	acpServices := map[string]string{
		"arm_away":     alarmcontrolpanel.ServiceAlarmArmAway,
		"arm_home":     alarmcontrolpanel.ServiceAlarmArmHome,
		"arm_night":    alarmcontrolpanel.ServiceAlarmArmNight,
		"arm_vacation": alarmcontrolpanel.ServiceAlarmArmVacation,
		"disarm":       alarmcontrolpanel.ServiceAlarmDisarm,
		"trigger":      alarmcontrolpanel.ServiceAlarmTrigger,
	}
	actionPlatforms[dom] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, acpActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			var extra map[string]any
			if code, ok := config.GetStr("code"); ok {
				extra = map[string]any{alarmcontrolpanel.AttrCode: code}
			}
			svc := acpServices[pyval.Str(mustGet(config, "type"))]
			return callEntityService(ctx, e, dom, svc, mustGet(config, "entity_id"), extra, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				sf := entitySupportedFeatures(e, entityID)
				var out []*pyval.Dict
				add := func(t string) {
					out = append(out, pyval.DictOf("device_id", deviceID, "domain", dom, "entity_id", entryID, "type", t))
				}
				if sf&alarmcontrolpanel.FeatureArmAway != 0 {
					add("arm_away")
				}
				if sf&alarmcontrolpanel.FeatureArmHome != 0 {
					add("arm_home")
				}
				if sf&alarmcontrolpanel.FeatureArmNight != 0 {
					add("arm_night")
				}
				if sf&alarmcontrolpanel.FeatureArmVacation != 0 {
					add("arm_vacation")
				}
				add("disarm")
				if sf&alarmcontrolpanel.FeatureTrigger != 0 {
					add("trigger")
				}
				return out
			})
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			eid := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
			codeReq := false
			if eid != "" {
				if st := e.Hass.States.Get(eid); st != nil {
					v, _ := st.Attributes.GetStr(alarmcontrolpanel.AttrCodeArmRequired)
					codeReq = pyval.Truthy(v)
				}
			}
			t := pyval.Str(mustGet(config, "type"))
			if t == "trigger" || (t != "disarm" && !codeReq) {
				return nil, nil
			}
			return form.New(form.F(opt("code"), form.Str)), nil
		},
	}
}

func initClimate() {
	dom := climate.Domain
	hvacModes := make([]any, len(climate.HVACModes))
	for i, m := range climate.HVACModes {
		hvacModes[i] = m
	}
	inHVACModes := schema.In(hvacModes...)
	triggerPlatforms[dom] = &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			hvacSch := triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.Literal("hvac_mode_changed")),
				f(req("to"), inHVACModes),
				f(opt("for"), cv.PositiveTimePeriodDict),
			)
			curSch := schema.All(triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.In("current_temperature_changed", "current_humidity_changed")),
				f(opt("below"), schema.CoerceFloat),
				f(opt("above"), schema.CoerceFloat),
				f(opt("for"), cv.PositiveTimePeriodDict),
			), schema.AtLeastOneKey("below", "above"))
			return taggedUnion("type", map[string]schema.Validator{
				"hvac_mode_changed":           hvacSch,
				"current_temperature_changed": curSch,
				"current_humidity_changed":    curSch,
			}, nil)
		},
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			t := pyval.Str(mustGet(config, "type"))
			if t == "hvac_mode_changed" {
				toMode := pyval.Str(mustGet(config, "to"))
				var fromModes []any
				for _, m := range climate.HVACModes {
					if m != toMode {
						fromModes = append(fromModes, m)
					}
				}
				return attachStateTrigger(te, config, action, info, toMode, fromModes)
			}
			tpl := "{{ state.attributes.current_humidity }}"
			if t == "current_temperature_changed" {
				tpl = "{{ state.attributes.current_temperature }}"
			}
			return attachNumericTrigger(te, config, action, info, tpl, nil, nil)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				out := []*pyval.Dict{
					pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "hvac_mode_changed"),
				}
				if st := e.Hass.States.Get(entityID); st != nil {
					if _, ok := st.Attributes.GetStr(climate.AttrCurrentTemperature); ok {
						out = append(out, pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "current_temperature_changed"))
					}
					if _, ok := st.Attributes.GetStr(climate.AttrCurrentHumidity); ok {
						out = append(out, pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "current_humidity_changed"))
					}
				}
				return out
			})
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			t := pyval.Str(mustGet(config, "type"))
			switch t {
			case "hvac_action_changed":
				return nil, nil
			case "hvac_mode_changed":
				return form.New(
					form.F(req("to"), form.In(hvacModes...)),
					positiveTimePeriodField,
				), nil
			}
			var unit *string
			if t == "current_temperature_changed" {
				v, err := entityCapability(e, pyval.Str(mustGet(config, "entity_id")), climate.AttrTemperatureUnit)
				if err == nil && v != nil {
					s := pyval.Str(v)
					unit = &s
				}
			} else {
				pct := "%"
				unit = &pct
			}
			desc := suffixDescription(unit)
			return form.New(
				form.Field{Key: opt("above"), Value: form.CoerceFloat, Description: desc},
				form.Field{Key: opt("below"), Value: form.CoerceFloat, Description: desc},
				positiveTimePeriodField,
			), nil
		},
	}

	conditionPlatforms[dom] = &conditionPlatform{
		schema: taggedUnion("type", map[string]schema.Validator{
			"is_hvac_mode": conditionExtend(
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.Literal("is_hvac_mode")),
				f(req(climate.AttrHVACMode), inHVACModes),
			),
			"is_preset_mode": conditionExtend(
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.Literal("is_preset_mode")),
				f(req(climate.AttrPresetMode), schema.Str),
			),
		}, nil),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			eid := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
			t := pyval.Str(mustGet(config, "type"))
			return condition.CheckerFunc(func(_ context.Context, _ map[string]any) (condition.Result, error) {
				if eid == "" {
					return condition.False, nil
				}
				st := ce.Hass.States.Get(eid)
				if st == nil {
					return condition.False, nil
				}
				if t == "is_hvac_mode" {
					if st.State == pyval.Str(mustGet(config, climate.AttrHVACMode)) {
						return condition.True, nil
					}
					return condition.False, nil
				}
				v, _ := st.Attributes.GetStr(climate.AttrPresetMode)
				if pyval.Equal(v, mustGet(config, climate.AttrPresetMode)) {
					return condition.True, nil
				}
				return condition.False, nil
			}), nil
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				out := []*pyval.Dict{
					pyval.DictOf("condition", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "is_hvac_mode"),
				}
				if entitySupportedFeatures(e, entityID)&climate.FeaturePresetMode != 0 {
					out = append(out, pyval.DictOf("condition", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "is_preset_mode"))
				}
				return out
			})
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			eid := pyval.Str(mustGet(config, "entity_id"))
			switch pyval.Str(mustGet(config, "type")) {
			case "is_hvac_mode":
				return form.New(form.F(req(climate.AttrHVACMode), form.In(capabilityStrings(e, eid, climate.AttrHVACModes)...))), nil
			case "is_preset_mode":
				return form.New(form.F(req(climate.AttrPresetMode), form.In(capabilityStrings(e, eid, climate.AttrPresetModes)...))), nil
			}
			return form.New(), nil
		},
	}

	climActSch := taggedUnion("type", map[string]schema.Validator{
		"set_hvac_mode": actionExtend(
			f(req("type"), schema.Literal("set_hvac_mode")),
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req(climate.AttrHVACMode), inHVACModes),
		),
		"set_preset_mode": actionExtend(
			f(req("type"), schema.Literal("set_preset_mode")),
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req(climate.AttrPresetMode), schema.String),
		),
	}, nil)
	actionPlatforms[dom] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, climActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			if pyval.Str(mustGet(config, "type")) == "set_hvac_mode" {
				return callEntityService(ctx, e, dom, climate.ServiceSetHVACMode, mustGet(config, "entity_id"),
					map[string]any{climate.AttrHVACMode: mustGet(config, climate.AttrHVACMode)}, hctx)
			}
			return callEntityService(ctx, e, dom, climate.ServiceSetPresetMode, mustGet(config, "entity_id"),
				map[string]any{climate.AttrPresetMode: mustGet(config, climate.AttrPresetMode)}, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				out := []*pyval.Dict{
					pyval.DictOf("device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "set_hvac_mode"),
				}
				if entitySupportedFeatures(e, entityID)&climate.FeaturePresetMode != 0 {
					out = append(out, pyval.DictOf("device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "set_preset_mode"))
				}
				return out
			})
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			eid := pyval.Str(mustGet(config, "entity_id"))
			switch pyval.Str(mustGet(config, "type")) {
			case "set_hvac_mode":
				return form.New(form.F(req(climate.AttrHVACMode), form.In(capabilityStrings(e, eid, climate.AttrHVACModes)...))), nil
			case "set_preset_mode":
				return form.New(form.F(req(climate.AttrPresetMode), form.In(capabilityStrings(e, eid, climate.AttrPresetModes)...))), nil
			}
			return form.New(), nil
		},
	}
}

func initCover() {
	dom := cover.Domain
	coverStates := map[string]string{
		"opened": cover.StateOpen, "closed": cover.StateClosed,
		"opening": cover.StateOpening, "closing": cover.StateClosing,
	}
	triggerPlatforms[dom] = &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			posSch := schema.All(triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.In("position", "tilt_position")),
				f(opt("above"), pctIntValidator),
				f(opt("below"), pctIntValidator),
			), schema.AtLeastOneKey("below", "above"))
			stateSch := triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.In("opened", "closed", "opening", "closing")),
				f(opt("for"), cv.PositiveTimePeriodDict),
			)
			return taggedUnion("type", map[string]schema.Validator{
				"position": posSch, "tilt_position": posSch,
				"opened": stateSch, "closed": stateSch, "opening": stateSch, "closing": stateSch,
			}, nil)
		},
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			t := pyval.Str(mustGet(config, "type"))
			if to, ok := coverStates[t]; ok {
				return attachStateTrigger(te, config, action, info, to, nil)
			}
			attr := "current_position"
			if t == "tilt_position" {
				attr = "current_tilt_position"
			}
			return attachNumericTrigger(te, config, action, info, "{{ state.attributes."+attr+" }}", int64(-1), int64(101))
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				sf := entitySupportedFeatures(e, entityID)
				var out []*pyval.Dict
				if sf&(cover.FeatureOpen|cover.FeatureClose) != 0 {
					for _, t := range []string{"opened", "closed", "opening", "closing"} {
						out = append(out, pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", t))
					}
				}
				if sf&cover.FeatureSetPosition != 0 {
					out = append(out, pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "position"))
				}
				if sf&cover.FeatureSetTiltPosition != 0 {
					out = append(out, pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "tilt_position"))
				}
				return out
			})
		},
		capabilities: func(_ *Env, config *pyval.Dict) (*form.Schema, error) {
			t := pyval.Str(mustGet(config, "type"))
			if t != "position" && t != "tilt_position" {
				return forCapabilitiesSchema, nil
			}
			return form.New(
				form.F(schema.Default("above", int64(0)), pctIntForm),
				form.F(schema.Default("below", int64(100)), pctIntForm),
			), nil
		},
	}

	coverCondPosSch := schema.All(conditionExtend(
		f(req("entity_id"), cv.EntityIDOrUUID),
		f(req("type"), schema.In("is_position", "is_tilt_position")),
		f(opt("above"), pctIntValidator),
		f(opt("below"), pctIntValidator),
	), schema.AtLeastOneKey("below", "above"))
	coverCondStateSch := conditionExtend(
		f(req("entity_id"), cv.EntityIDOrUUID),
		f(req("type"), schema.In("is_open", "is_closed", "is_opening", "is_closing")),
	)
	coverCondStates := map[string]string{
		"is_open": cover.StateOpen, "is_closed": cover.StateClosed,
		"is_opening": cover.StateOpening, "is_closing": cover.StateClosing,
	}
	conditionPlatforms[dom] = &conditionPlatform{
		schema: taggedUnion("type", map[string]schema.Validator{
			"is_position": coverCondPosSch, "is_tilt_position": coverCondPosSch,
			"is_open": coverCondStateSch, "is_closed": coverCondStateSch,
			"is_opening": coverCondStateSch, "is_closing": coverCondStateSch,
		}, nil),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			t := pyval.Str(mustGet(config, "type"))
			eid := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
			if want, ok := coverCondStates[t]; ok {
				return condition.CheckerFunc(func(_ context.Context, _ map[string]any) (condition.Result, error) {
					if eid != "" {
						if st := ce.Hass.States.Get(eid); st != nil && st.State == want {
							return condition.True, nil
						}
					}
					return condition.False, nil
				}), nil
			}
			attr := "current_position"
			if t == "is_tilt_position" {
				attr = "current_tilt_position"
			}
			return checkNumericCondition(e, ce, config, &attr)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				sf := entitySupportedFeatures(e, entityID)
				var out []*pyval.Dict
				if sf&(cover.FeatureOpen|cover.FeatureClose) != 0 {
					for _, t := range []string{"is_open", "is_closed", "is_opening", "is_closing"} {
						out = append(out, pyval.DictOf("condition", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", t))
					}
				}
				if sf&cover.FeatureSetPosition != 0 {
					out = append(out, pyval.DictOf("condition", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "is_position"))
				}
				if sf&cover.FeatureSetTiltPosition != 0 {
					out = append(out, pyval.DictOf("condition", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "is_tilt_position"))
				}
				return out
			})
		},
		capabilities: func(_ *Env, config *pyval.Dict) (*form.Schema, error) {
			t := pyval.Str(mustGet(config, "type"))
			if t != "is_position" && t != "is_tilt_position" {
				return nil, nil
			}
			return form.New(
				form.F(schema.Default("above", int64(0)), pctIntForm),
				form.F(schema.Default("below", int64(100)), pctIntForm),
			), nil
		},
	}

	cmdActSch := actionExtend(
		f(req("type"), schema.In("open", "close", "stop", "open_tilt", "close_tilt")),
		f(req("entity_id"), cv.EntityIDOrUUID),
	)
	posActSch := actionExtend(
		f(req("type"), schema.In("set_position", "set_tilt_position")),
		f(req("entity_id"), cv.EntityIDOrUUID),
		f(schema.Default("position", int64(0)), pctIntValidator),
	)
	coverActSch := taggedUnion("type", map[string]schema.Validator{
		"open": cmdActSch, "close": cmdActSch, "stop": cmdActSch,
		"open_tilt": cmdActSch, "close_tilt": cmdActSch,
		"set_position": posActSch, "set_tilt_position": posActSch,
	}, nil)
	coverServices := map[string]string{
		"open":              cover.ServiceOpen,
		"close":             cover.ServiceClose,
		"stop":              cover.ServiceStop,
		"open_tilt":         cover.ServiceOpenTilt,
		"close_tilt":        cover.ServiceCloseTilt,
		"set_position":      cover.ServiceSetPosition,
		"set_tilt_position": cover.ServiceSetTiltPosition,
	}
	actionPlatforms[dom] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, coverActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			t := pyval.Str(mustGet(config, "type"))
			var extra map[string]any
			switch t {
			case "set_position":
				extra = map[string]any{cover.AttrPosition: mustGet(config, "position")}
			case "set_tilt_position":
				extra = map[string]any{cover.AttrTiltPosition: mustGet(config, "position")}
			}
			return callEntityService(ctx, e, dom, coverServices[t], mustGet(config, "entity_id"), extra, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				sf := entitySupportedFeatures(e, entityID)
				var out []*pyval.Dict
				add := func(t string) {
					out = append(out, pyval.DictOf("device_id", deviceID, "domain", dom, "entity_id", entryID, "type", t))
				}
				if sf&cover.FeatureSetPosition != 0 {
					add("set_position")
				}
				if sf&cover.FeatureOpen != 0 {
					add("open")
				}
				if sf&cover.FeatureClose != 0 {
					add("close")
				}
				if sf&cover.FeatureStop != 0 {
					add("stop")
				}
				if sf&cover.FeatureSetTiltPosition != 0 {
					add("set_tilt_position")
				}
				if sf&cover.FeatureOpenTilt != 0 {
					add("open_tilt")
				}
				if sf&cover.FeatureCloseTilt != 0 {
					add("close_tilt")
				}
				return out
			})
		},
		capabilities: func(_ *Env, config *pyval.Dict) (*form.Schema, error) {
			t := pyval.Str(mustGet(config, "type"))
			if t != "set_position" && t != "set_tilt_position" {
				return nil, nil
			}
			return form.New(form.F(schema.Default("position", int64(0)), pctIntForm)), nil
		},
	}
}

func initHumidifier() {
	dom := humidifier.Domain
	pctDesc := pyval.DictOf("suffix", "%")
	triggerPlatforms[dom] = &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			curSch := schema.All(triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.Literal("current_humidity_changed")),
				f(opt("below"), schema.CoerceFloat),
				f(opt("above"), schema.CoerceFloat),
				f(opt("for"), cv.PositiveTimePeriodDict),
			), schema.AtLeastOneKey("below", "above"))
			tgtSch := schema.All(triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.Literal("target_humidity_changed")),
				f(opt("below"), schema.CoerceInt),
				f(opt("above"), schema.CoerceInt),
				f(opt("for"), cv.PositiveTimePeriodDict),
			), schema.AtLeastOneKey("below", "above"))
			return taggedUnion("type", map[string]schema.Validator{
				"current_humidity_changed": curSch,
				"target_humidity_changed":  tgtSch,
			}, toggleTriggerSchema(dom)(v))
		},
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			switch pyval.Str(mustGet(config, "type")) {
			case "target_humidity_changed":
				return attachNumericTrigger(te, config, action, info, "{{ state.attributes.humidity }}", nil, nil)
			case "current_humidity_changed":
				return attachNumericTrigger(te, config, action, info, "{{ state.attributes.current_humidity }}", nil, nil)
			}
			return toggleAttach(te, config, action, info)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			out := toggleTriggerPlatform(dom).list(e, deviceID)
			out = append(out, listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				items := []*pyval.Dict{
					pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "target_humidity_changed"),
				}
				if st := e.Hass.States.Get(entityID); st != nil {
					if _, ok := st.Attributes.GetStr(humidifier.AttrCurrentHumidity); ok {
						items = append(items, pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "current_humidity_changed"))
					}
				}
				return items
			})...)
			return out
		},
		capabilities: func(_ *Env, config *pyval.Dict) (*form.Schema, error) {
			t := pyval.Str(mustGet(config, "type"))
			if t == "current_humidity_changed" || t == "target_humidity_changed" {
				return form.New(
					form.Field{Key: opt("above"), Value: form.CoerceInt, Description: pctDesc},
					form.Field{Key: opt("below"), Value: form.CoerceInt, Description: pctDesc},
					positiveTimePeriodField,
				), nil
			}
			return forCapabilitiesSchema, nil
		},
	}

	humToggleCond := toggleConditionPlatform(dom)
	conditionPlatforms[dom] = &conditionPlatform{
		schema: taggedUnion("type", map[string]schema.Validator{
			"is_off": humToggleCond.schema,
			"is_on":  humToggleCond.schema,
			"is_mode": conditionExtend(
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.Literal("is_mode")),
				f(req(humidifier.AttrMode), schema.Str),
			),
		}, nil),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			if pyval.Str(mustGet(config, "type")) != "is_mode" {
				return humToggleCond.fromConfig(e, ce, config)
			}
			eid := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
			want := mustGet(config, humidifier.AttrMode)
			return condition.CheckerFunc(func(_ context.Context, _ map[string]any) (condition.Result, error) {
				if eid != "" {
					if st := ce.Hass.States.Get(eid); st != nil {
						v, _ := st.Attributes.GetStr(humidifier.AttrMode)
						if pyval.Equal(v, want) {
							return condition.True, nil
						}
					}
				}
				return condition.False, nil
			}), nil
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			out := humToggleCond.list(e, deviceID)
			out = append(out, listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				if entitySupportedFeatures(e, entityID)&humidifier.FeatureModes != 0 {
					return []*pyval.Dict{
						pyval.DictOf("condition", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "is_mode"),
					}
				}
				return nil
			})...)
			return out
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			if pyval.Str(mustGet(config, "type")) == "is_mode" {
				modes := capabilityStrings(e, pyval.Str(mustGet(config, "entity_id")), humidifier.AttrAvailableModes)
				return form.New(form.F(req(humidifier.AttrMode), form.In(modes...))), nil
			}
			return forCapabilitiesSchema, nil
		},
	}

	humToggleAct, humToggleSch := toggleActionValidate(nil, dom)
	humActSch := taggedUnion("type", map[string]schema.Validator{
		"set_humidity": actionExtend(
			f(req("type"), schema.Literal("set_humidity")),
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req(humidifier.AttrHumidity), schema.CoerceInt),
		),
		"set_mode": actionExtend(
			f(req("type"), schema.Literal("set_mode")),
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req(humidifier.AttrMode), schema.String),
		),
		"toggle":   humToggleSch,
		"turn_off": humToggleSch,
		"turn_on":  humToggleSch,
	}, nil)
	actionPlatforms[dom] = &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, humActSch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, vars map[string]any, hctx *core.Context) error {
			switch pyval.Str(mustGet(config, "type")) {
			case "set_humidity":
				return callEntityService(ctx, e, dom, humidifier.ServiceSetHumidity, mustGet(config, "entity_id"),
					map[string]any{humidifier.AttrHumidity: mustGet(config, humidifier.AttrHumidity)}, hctx)
			case "set_mode":
				return callEntityService(ctx, e, dom, humidifier.ServiceSetMode, mustGet(config, "entity_id"),
					map[string]any{humidifier.AttrMode: mustGet(config, humidifier.AttrMode)}, hctx)
			}
			return humToggleAct.call(ctx, e, config, vars, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			out := humToggleAct.list(e, deviceID)
			out = append(out, listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				items := []*pyval.Dict{
					pyval.DictOf("device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "set_humidity"),
				}
				if entitySupportedFeatures(e, entityID)&humidifier.FeatureModes != 0 {
					items = append(items, pyval.DictOf("device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "set_mode"))
				}
				return items
			})...)
			return out
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			switch pyval.Str(mustGet(config, "type")) {
			case "set_humidity":
				return form.New(form.F(req(humidifier.AttrHumidity), form.CoerceInt)), nil
			case "set_mode":
				modes := capabilityStrings(e, pyval.Str(mustGet(config, "entity_id")), humidifier.AttrAvailableModes)
				return form.New(form.F(req(humidifier.AttrMode), form.In(modes...))), nil
			}
			return nil, nil
		},
	}
}

func initDeviceTracker() {
	dom := "device_tracker"
	triggerPlatforms[dom] = &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			return triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.In("enters", "leaves")),
				f(req("zone"), cv.EntityDomain("zone")),
			)
		},
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			event := "enter"
			if pyval.Str(mustGet(config, "type")) == "leaves" {
				event = "leave"
			}
			zc := pyval.DictOf(
				"platform", "zone",
				"entity_id", pyval.NewList(mustGet(config, "entity_id")),
				"zone", mustGet(config, "zone"),
				"event", event,
			)
			devInfo := *info
			devInfo.PlatformType = "device"
			return te.AttachConfig(zc, action, &devInfo)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "enters"),
					pyval.DictOf("platform", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "leaves"),
				}
			})
		},
		capabilities: func(e *Env, _ *pyval.Dict) (*form.Schema, error) {
			zones := e.Hass.States.All("zone")
			sort.Slice(zones, func(i, j int) bool { return zones[i].Name() < zones[j].Name() })
			pairs := make([][2]any, len(zones))
			for i, z := range zones {
				pairs[i] = [2]any{z.EntityID, z.Name()}
			}
			return form.New(form.F(req("zone"), form.InLabelled(pairs...))), nil
		},
	}

	conditionPlatforms[dom] = &conditionPlatform{
		schema: conditionExtend(
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req("type"), schema.In("is_home", "is_not_home")),
		),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			eid := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
			reverse := pyval.Str(mustGet(config, "type")) == "is_not_home"
			return condition.CheckerFunc(func(_ context.Context, _ map[string]any) (condition.Result, error) {
				st := ce.Hass.States.Get(eid)
				res := st != nil && st.State == "home"
				if reverse {
					res = !res
				}
				if res {
					return condition.True, nil
				}
				return condition.False, nil
			}), nil
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("condition", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "is_home"),
					pyval.DictOf("condition", "device", "device_id", deviceID, "domain", dom, "entity_id", entryID, "type", "is_not_home"),
				}
			})
		},
	}
}

func initBinarySensor() {
	dom := binarysensor.Domain
	type bsSpec struct {
		trigOn, trigOff string
		condOn, condOff string
		condReversed    bool // lock condition lists is_locked before is_not_locked
	}
	bsClasses := map[string]bsSpec{
		binarysensor.DeviceClassBattery:         {"bat_low", "not_bat_low", "is_bat_low", "is_not_bat_low", false},
		binarysensor.DeviceClassBatteryCharging: {"charging", "not_charging", "is_charging", "is_not_charging", false},
		binarysensor.DeviceClassCO:              {"co", "no_co", "is_co", "is_no_co", false},
		binarysensor.DeviceClassCold:            {"cold", "not_cold", "is_cold", "is_not_cold", false},
		binarysensor.DeviceClassConnectivity:    {"connected", "not_connected", "is_connected", "is_not_connected", false},
		binarysensor.DeviceClassDoor:            {"opened", "not_opened", "is_open", "is_not_open", false},
		binarysensor.DeviceClassGarageDoor:      {"opened", "not_opened", "is_open", "is_not_open", false},
		binarysensor.DeviceClassGas:             {"gas", "no_gas", "is_gas", "is_no_gas", false},
		binarysensor.DeviceClassGlassBreak:      {"glass_break", "no_glass_break", "is_glass_break", "is_no_glass_break", false},
		binarysensor.DeviceClassHeat:            {"hot", "not_hot", "is_hot", "is_not_hot", false},
		binarysensor.DeviceClassLight:           {"light", "no_light", "is_light", "is_no_light", false},
		binarysensor.DeviceClassLock:            {"not_locked", "locked", "is_not_locked", "is_locked", true},
		binarysensor.DeviceClassMoisture:        {"moist", "not_moist", "is_moist", "is_not_moist", false},
		binarysensor.DeviceClassMotion:          {"motion", "no_motion", "is_motion", "is_no_motion", false},
		binarysensor.DeviceClassMoving:          {"moving", "not_moving", "is_moving", "is_not_moving", false},
		binarysensor.DeviceClassOccupancy:       {"occupied", "not_occupied", "is_occupied", "is_not_occupied", false},
		binarysensor.DeviceClassOpening:         {"opened", "not_opened", "is_open", "is_not_open", false},
		binarysensor.DeviceClassPlug:            {"plugged_in", "not_plugged_in", "is_plugged_in", "is_not_plugged_in", false},
		binarysensor.DeviceClassPower:           {"powered", "not_powered", "is_powered", "is_not_powered", false},
		binarysensor.DeviceClassPresence:        {"present", "not_present", "is_present", "is_not_present", false},
		binarysensor.DeviceClassProblem:         {"problem", "no_problem", "is_problem", "is_no_problem", false},
		binarysensor.DeviceClassRunning:         {"running", "not_running", "is_running", "is_not_running", false},
		binarysensor.DeviceClassSafety:          {"unsafe", "not_unsafe", "is_unsafe", "is_not_unsafe", false},
		binarysensor.DeviceClassSmoke:           {"smoke", "no_smoke", "is_smoke", "is_no_smoke", false},
		binarysensor.DeviceClassSound:           {"sound", "no_sound", "is_sound", "is_no_sound", false},
		binarysensor.DeviceClassTamper:          {"tampered", "not_tampered", "is_tampered", "is_not_tampered", false},
		binarysensor.DeviceClassUpdate:          {"update", "no_update", "is_update", "is_no_update", false},
		binarysensor.DeviceClassVibration:       {"vibration", "no_vibration", "is_vibration", "is_no_vibration", false},
		binarysensor.DeviceClassWindow:          {"opened", "not_opened", "is_open", "is_not_open", false},
		"none":                                  {"turned_on", "turned_off", "is_on", "is_off", false},
	}
	trigState := map[string]string{}
	condState := map[string]string{}
	for _, s := range bsClasses {
		trigState[s.trigOn] = "on"
		trigState[s.trigOff] = "off"
		condState[s.condOn] = "on"
		condState[s.condOff] = "off"
	}
	trigTypes := make([]any, 0, len(trigState))
	for _, k := range sortedMapKeys(trigState) {
		trigTypes = append(trigTypes, k)
	}
	condTypes := make([]any, 0, len(condState))
	for _, k := range sortedMapKeys(condState) {
		condTypes = append(condTypes, k)
	}
	triggerPlatforms[dom] = &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			return triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.In(trigTypes...)),
				f(opt("for"), cv.PositiveTimePeriodDict),
			)
		},
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			toState := trigState[pyval.Str(mustGet(config, "type"))]
			return attachStateTrigger(te, config, action, info, toState, nil)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				s, ok := bsClasses[entityDeviceClass(e, entityID)]
				if !ok {
					s = bsClasses["none"]
				}
				return []*pyval.Dict{
					pyval.DictOf("type", s.trigOn, "platform", "device", "device_id", deviceID, "entity_id", entryID, "domain", dom),
					pyval.DictOf("type", s.trigOff, "platform", "device", "device_id", deviceID, "entity_id", entryID, "domain", dom),
				}
			})
		},
		capabilities: func(_ *Env, _ *pyval.Dict) (*form.Schema, error) {
			return forCapabilitiesSchema, nil
		},
	}

	conditionPlatforms[dom] = &conditionPlatform{
		schema: conditionExtend(
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req("type"), schema.In(condTypes...)),
			f(opt("for"), cv.PositiveTimePeriodDict),
		),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			wanted := condState[pyval.Str(mustGet(config, "type"))]
			return checkStateCondition(e, ce, config, wanted, true)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				s, ok := bsClasses[entityDeviceClass(e, entityID)]
				if !ok {
					s = bsClasses["none"]
				}
				first, second := s.condOn, s.condOff
				if s.condReversed {
					first, second = second, first
				}
				return []*pyval.Dict{
					pyval.DictOf("type", first, "condition", "device", "device_id", deviceID, "entity_id", entryID, "domain", dom),
					pyval.DictOf("type", second, "condition", "device", "device_id", deviceID, "entity_id", entryID, "domain", dom),
				}
			})
		},
		capabilities: func(_ *Env, _ *pyval.Dict) (*form.Schema, error) {
			return forCapabilitiesSchema, nil
		},
	}
}

func initSensor() {
	dom := sensor.Domain
	sensorTypeByClass := map[string]string{
		sensor.DeviceClassBattery:       "battery_level",
		sensor.DeviceClassEnergyStorage: "energy",
		sensor.DeviceClassVolumeStorage: "volume",
		"none":                          "value",
	}
	trigTypes := make([]any, 0, len(sensor.DeviceClasses)+1)
	condTypes := make([]any, 0, len(sensor.DeviceClasses)+1)
	seenTrig := map[string]bool{}
	addType := func(t string) {
		if t == "" || seenTrig[t] {
			return
		}
		seenTrig[t] = true
		trigTypes = append(trigTypes, t)
		condTypes = append(condTypes, "is_"+t)
	}
	for _, dc := range sensor.DeviceClasses {
		if sensor.NonNumericDeviceClasses[dc] {
			continue
		}
		if t, ok := sensorTypeByClass[dc]; ok {
			addType(t)
			continue
		}
		sensorTypeByClass[dc] = dc
		addType(dc)
	}
	addType("value")

	trigTypeFor := func(e *Env, entityID string) string {
		if t, ok := sensorTypeByClass[entityDeviceClass(e, entityID)]; ok {
			return t
		}
		return "value"
	}
	hasUnitOrStateClass := func(e *Env, entityID string) bool {
		unit, _ := entityUnitOfMeasurement(e, entityID)
		sc, _ := entityCapability(e, entityID, sensor.AttrStateClass)
		return (unit != nil && *unit != "") || (sc != nil && pyval.Truthy(sc))
	}

	triggerPlatforms[dom] = &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			return schema.All(triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.In(trigTypes...)),
				f(opt("below"), schema.CoerceFloat),
				f(opt("above"), schema.CoerceFloat),
				f(opt("for"), cv.PositiveTimePeriodDict),
			), schema.AtLeastOneKey("below", "above"))
		},
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			return attachNumericTrigger(te, config, action, info, "", nil, nil)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				if !hasUnitOrStateClass(e, entityID) {
					return nil
				}
				return []*pyval.Dict{
					pyval.DictOf("type", trigTypeFor(e, entityID), "platform", "device", "device_id", deviceID, "entity_id", entryID, "domain", dom),
				}
			})
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			eid := pyval.Str(mustGet(config, "entity_id"))
			unit, err := entityUnitOfMeasurement(e, eid)
			if err != nil || unit == nil || *unit == "" {
				return nil, &core.InvalidDeviceAutomationConfig{Msg: "No unit of measurement found for trigger entity " + eid}
			}
			desc := suffixDescription(unit)
			return form.New(
				form.Field{Key: opt("above"), Value: form.CoerceFloat, Description: desc},
				form.Field{Key: opt("below"), Value: form.CoerceFloat, Description: desc},
				positiveTimePeriodField,
			), nil
		},
	}

	conditionPlatforms[dom] = &conditionPlatform{
		schema: schema.All(conditionExtend(
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req("type"), schema.In(condTypes...)),
			f(opt("below"), schema.CoerceFloat),
			f(opt("above"), schema.CoerceFloat),
		), schema.AtLeastOneKey("below", "above")),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			return checkNumericCondition(e, ce, config, nil)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, dom, func(entryID, entityID string) []*pyval.Dict {
				if !hasUnitOrStateClass(e, entityID) {
					return nil
				}
				return []*pyval.Dict{
					pyval.DictOf("type", "is_"+trigTypeFor(e, entityID), "condition", "device", "device_id", deviceID, "entity_id", entryID, "domain", dom),
				}
			})
		},
		capabilities: func(e *Env, config *pyval.Dict) (*form.Schema, error) {
			eid := pyval.Str(mustGet(config, "entity_id"))
			unit, err := entityUnitOfMeasurement(e, eid)
			if err != nil || unit == nil || *unit == "" {
				return nil, &core.InvalidDeviceAutomationConfig{Msg: "No unit of measurement found for condition entity " + eid}
			}
			desc := suffixDescription(unit)
			return form.New(
				form.Field{Key: opt("above"), Value: form.CoerceFloat, Description: desc},
				form.Field{Key: opt("below"), Value: form.CoerceFloat, Description: desc},
			), nil
		},
	}
}

func initMQTT() {
	dom := "mqtt"
	triggerPlatforms[dom] = &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			return triggerExtend(v,
				f(req("platform"), schema.Literal("device")),
				f(req("domain"), schema.Literal(dom)),
				f(req("device_id"), schema.Str),
				f(opt("discovery_id"), schema.Str),
				f(req("type"), schema.String),
				f(req("subtype"), schema.String),
			)
		},
		attach: func(e *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			h := e.mqttHooks()
			if h == nil || h.Attach == nil {
				return nil, &core.HomeAssistantError{Msg: "mqtt device triggers require mqtt to be set up"}
			}
			return h.Attach(te, config, action, info)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			h := e.mqttHooks()
			if h == nil || h.List == nil {
				return nil
			}
			return h.List(deviceID)
		},
	}
}
