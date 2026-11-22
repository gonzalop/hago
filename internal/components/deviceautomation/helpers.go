package deviceautomation

import (
	"context"
	"slices"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

var (
	f   = schema.F
	req = schema.Required
	opt = schema.Optional
	rem = schema.Remove
)

func dict(extra schema.Extra, fields ...[]schema.Field) schema.Validator {
	var all []schema.Field
	for _, fs := range fields {
		all = append(all, fs...)
	}
	return schema.NewDict(extra, all...).Validate
}

func templateOrCompiled(x any) (any, error) {
	if t, ok := x.(*cv.Template); ok {
		return t, nil
	}
	return cv.New(nil).Template(x)
}

var (
	conditionBaseFields = []schema.Field{
		f(opt("alias"), schema.String),
		f(rem("note"), schema.Str),
		f(opt("enabled"), schema.Any(schema.Boolean, templateOrCompiled)),
		f(req("condition"), schema.Literal("device")),
		f(req("device_id"), schema.Str),
		f(req("domain"), schema.Str),
		f(rem("metadata"), schema.Mapping),
	}
	conditionSchema = dict(schema.AllowExtra, conditionBaseFields)

	actionBaseFields = []schema.Field{
		f(opt("alias"), schema.String),
		f(rem("note"), schema.Str),
		f(opt("continue_on_error"), schema.Boolean),
		f(opt("enabled"), schema.Any(schema.Boolean, templateOrCompiled)),
		f(req("device_id"), schema.String),
		f(req("domain"), schema.Str),
		f(rem("metadata"), schema.Mapping),
	}
	actionSchema = dict(schema.AllowExtra, actionBaseFields)
)

func triggerBaseFields(v *cv.V) []schema.Field {
	var out []schema.Field
	for _, fld := range v.TriggerBaseFields {
		if fld.Key.Name == "platform" {
			out = append(out, f(req("platform"), schema.Literal("device")))
			continue
		}
		out = append(out, fld)
	}
	return append(out,
		f(req("domain"), schema.Str),
		f(req("device_id"), schema.Str),
		f(rem("metadata"), schema.Mapping),
	)
}

func triggerBaseSchema(v *cv.V) schema.Validator {
	return schema.NewDict(schema.AllowExtra, triggerBaseFields(v)...).Validate
}

func triggerExtend(v *cv.V, fields ...schema.Field) schema.Validator {
	return dict(schema.PreventExtra, triggerBaseFields(v), fields)
}

func conditionExtend(fields ...schema.Field) schema.Validator {
	return dict(schema.PreventExtra, conditionBaseFields, fields)
}

func actionExtend(fields ...schema.Field) schema.Validator {
	return dict(schema.PreventExtra, actionBaseFields, fields)
}

func taggedUnion(key string, cases map[string]schema.Validator, def schema.Validator) schema.Validator {
	keys := sortedMapKeys(cases)
	vals := make([]any, len(keys))
	for i, k := range keys {
		vals[i] = k
	}
	inKeys := schema.In(vals...)
	return func(x any) (any, error) {
		d, ok := x.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected a dictionary")
		}
		v, has := d.GetStr(key)
		if !has {
			if def != nil {
				return def(x)
			}
			return nil, &schema.Invalid{Msg: "required key not provided", Path: []any{key}}
		}
		s := pyval.Str(v)
		if sch, ok := cases[s]; ok {
			return sch(x)
		}
		if def != nil {
			return def(x)
		}
		if _, err := inKeys(v); err != nil {
			return nil, schema.Prepend(err, key)
		}
		return nil, &schema.Invalid{Msg: "unexpected value", Path: []any{key}}
	}
}

func positiveTimePeriodForm() form.Value {
	return form.Custom(cv.PositiveTimePeriodDict, pyval.DictOf("type", "positive_time_period_dict"))
}

var (
	positiveTimePeriodField = form.F(opt("for"), positiveTimePeriodForm())
	forCapabilitiesSchema   = form.New(positiveTimePeriodField)
	pctIntValidator         = schema.All(schema.CoerceInt, schema.Percentage)
	pctIntForm              = form.All(form.CoerceInt, form.Range(int64(0), int64(100)))
)

func attachStateTrigger(te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info, toState any, fromStates []any) (func(), error) {
	sc := pyval.DictOf(
		"platform", "state",
		"entity_id", mustGet(config, "entity_id"),
	)
	if toState != nil {
		_ = sc.Set("to", toState)
	}
	if fromStates != nil {
		_ = sc.Set("from", pyval.NewList(fromStates...))
	}
	if f, ok := config.GetStr("for"); ok {
		_ = sc.Set("for", f)
	}
	devInfo := *info
	devInfo.PlatformType = "device"
	return te.AttachConfig(sc, action, &devInfo)
}

func attachNumericTrigger(te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info, valueTemplate string, defaultAbove, defaultBelow any) (func(), error) {
	nc := pyval.DictOf(
		"platform", "numeric_state",
		"entity_id", mustGet(config, "entity_id"),
	)
	if above, ok := config.GetStr("above"); ok {
		_ = nc.Set("above", above)
	} else if defaultAbove != nil {
		_ = nc.Set("above", defaultAbove)
	}
	if below, ok := config.GetStr("below"); ok {
		_ = nc.Set("below", below)
	} else if defaultBelow != nil {
		_ = nc.Set("below", defaultBelow)
	}
	if valueTemplate != "" {
		_ = nc.Set("value_template", valueTemplate)
	}
	if f, ok := config.GetStr("for"); ok {
		_ = nc.Set("for", f)
	}
	devInfo := *info
	devInfo.PlatformType = "device"
	return te.AttachConfig(nc, action, &devInfo)
}

func checkStateCondition(e *Env, ce *condition.Env, config *pyval.Dict, wanted any, withFor bool) (condition.Checker, error) {
	entityID := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
	var forVal any
	if withFor {
		forVal, _ = config.GetStr("for")
	}
	return condition.CheckerFunc(func(ctx context.Context, vars map[string]any) (condition.Result, error) {
		ok, err := ce.State(ctx, entityID, []any{wanted}, forVal, nil, vars)
		if err != nil {
			return condition.False, err
		}
		if ok {
			return condition.True, nil
		}
		return condition.False, nil
	}), nil
}

func checkNumericCondition(e *Env, ce *condition.Env, config *pyval.Dict, attr *string) (condition.Checker, error) {
	entityID := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
	below, _ := config.GetStr("below")
	above, _ := config.GetStr("above")
	return condition.CheckerFunc(func(ctx context.Context, vars map[string]any) (condition.Result, error) {
		ok, err := ce.NumericState(ctx, entityID, below, above, nil, vars, attr)
		if err != nil {
			return condition.False, err
		}
		if ok {
			return condition.True, nil
		}
		return condition.False, nil
	}), nil
}

func callEntityService(ctx context.Context, e *Env, domain, service string, entityID any, extra map[string]any, hctx *core.Context) error {
	data := pyval.DictOf("entity_id", entityID)
	for k, v := range extra {
		_ = data.Set(k, v)
	}
	_, err := e.Hass.Services.Call(ctx, domain, service, data, core.CallOptions{Blocking: true, Context: hctx})
	return err
}

func (e *Env) entitiesForDevice(deviceID string) []*registry.EntityEntry {
	reg := e.entities()
	if reg == nil {
		return nil
	}
	entries := reg.ForDevice(deviceID, false)
	if len(entries) > 0 {
		return entries
	}
	if devs := e.devices(); devs != nil {
		for _, sid := range devs.SplitIDs(deviceID) {
			entries = append(entries, reg.ForDevice(sid, false)...)
		}
	}
	return entries
}

func listForEntities(e *Env, deviceID, domain string, entriesFn func(entryID, entityID string) []*pyval.Dict) []*pyval.Dict {
	var out []*pyval.Dict
	for _, entry := range e.entitiesForDevice(deviceID) {
		if dom, _, _ := cutDot(entry.EntityID); dom != domain {
			continue
		}
		out = append(out, entriesFn(entry.ID, entry.EntityID)...)
	}
	return out
}

func entityCapability(e *Env, entityIDOrUUID, capKey string) (any, error) {
	reg := e.entities()
	eid := resolveEntityID(reg, entityIDOrUUID)
	if eid == "" {
		return nil, &core.HomeAssistantError{Msg: "Unknown entity " + entityIDOrUUID}
	}
	return entity.GetCapability(e.Hass, reg, eid, capKey)
}

func entityDeviceClass(e *Env, entityID string) string {
	dc, err := entity.GetDeviceClass(e.Hass, e.entities(), entityID)
	if err != nil || dc == nil || *dc == "" {
		return "none"
	}
	return *dc
}

func entitySupportedFeatures(e *Env, entityID string) int64 {
	sf, err := entity.GetSupportedFeatures(e.Hass, e.entities(), entityID)
	if err != nil {
		return 0
	}
	return sf
}

func entityUnitOfMeasurement(e *Env, entityIDOrUUID string) (*string, error) {
	reg := e.entities()
	eid := resolveEntityID(reg, entityIDOrUUID)
	if eid == "" {
		return nil, &core.HomeAssistantError{Msg: "Unknown entity " + entityIDOrUUID}
	}
	return entity.GetUnitOfMeasurement(e.Hass, reg, eid)
}

func capabilityStrings(e *Env, entityIDOrUUID, key string) []any {
	v, err := entityCapability(e, entityIDOrUUID, key)
	if err != nil || v == nil {
		return nil
	}
	items, err := pyval.ToSlice(v)
	if err != nil {
		return nil
	}
	return items
}

func cutDot(s string) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

// Shared entity/toggle builders.

func toggleTriggerSchema(domain string) func(*cv.V) schema.Validator {
	return func(v *cv.V) schema.Validator {
		types := []any{"changed_states", "turned_off", "turned_on"}
		return triggerExtend(v,
			f(req("domain"), schema.Literal(domain)),
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req("type"), schema.In(types...)),
			f(opt("for"), cv.PositiveTimePeriodDict),
		)
	}
}

func toggleAttach(te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
	var toState any
	switch pyval.Str(mustGet(config, "type")) {
	case "turned_on":
		toState = "on"
	case "turned_off":
		toState = "off"
	}
	return attachStateTrigger(te, config, action, info, toState, nil)
}

func toggleTriggerPlatform(domain string) *triggerPlatform {
	return &triggerPlatform{
		schema: toggleTriggerSchema(domain),
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			return toggleAttach(te, config, action, info)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, domain, func(entryID, _ string) []*pyval.Dict {
				out := make([]*pyval.Dict, 0, 3)
				for _, t := range []string{"changed_states", "turned_off", "turned_on"} {
					out = append(out, pyval.DictOf(
						"platform", "device",
						"device_id", deviceID,
						"domain", domain,
						"entity_id", entryID,
						"type", t,
					))
				}
				return out
			})
		},
		capabilities: func(_ *Env, _ *pyval.Dict) (*form.Schema, error) {
			return forCapabilitiesSchema, nil
		},
	}
}

func toggleConditionPlatform(domain string) *conditionPlatform {
	return &conditionPlatform{
		schema: conditionExtend(
			f(req("domain"), schema.Literal(domain)),
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req("type"), schema.In("is_off", "is_on")),
			f(opt("for"), cv.PositiveTimePeriodDict),
		),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			wanted := "off"
			if pyval.Str(mustGet(config, "type")) == "is_on" {
				wanted = "on"
			}
			return checkStateCondition(e, ce, config, wanted, true)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, domain, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("condition", "device", "device_id", deviceID, "domain", domain, "entity_id", entryID, "type", "is_off"),
					pyval.DictOf("condition", "device", "device_id", deviceID, "domain", domain, "entity_id", entryID, "type", "is_on"),
				}
			})
		},
		capabilities: func(_ *Env, _ *pyval.Dict) (*form.Schema, error) {
			return forCapabilitiesSchema, nil
		},
	}
}

func toggleActionValidate(_ *Env, domain string) (*actionPlatform, schema.Validator) {
	sch := actionExtend(
		f(req("domain"), schema.Literal(domain)),
		f(req("entity_id"), cv.EntityIDOrUUID),
		f(req("type"), schema.In("toggle", "turn_off", "turn_on")),
	)
	return &actionPlatform{
		validate: func(e *Env, config *pyval.Dict) (*pyval.Dict, error) {
			return validateEntitySchema(e, config, sch)
		},
		call: func(ctx context.Context, e *Env, config *pyval.Dict, _ map[string]any, hctx *core.Context) error {
			svc := "toggle"
			switch pyval.Str(mustGet(config, "type")) {
			case "turn_on":
				svc = "turn_on"
			case "turn_off":
				svc = "turn_off"
			}
			return callEntityService(ctx, e, domain, svc, mustGet(config, "entity_id"), nil, hctx)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, domain, func(entryID, _ string) []*pyval.Dict {
				return []*pyval.Dict{
					pyval.DictOf("device_id", deviceID, "domain", domain, "entity_id", entryID, "type", "turn_off"),
					pyval.DictOf("device_id", deviceID, "domain", domain, "entity_id", entryID, "type", "turn_on"),
					pyval.DictOf("device_id", deviceID, "domain", domain, "entity_id", entryID, "type", "toggle"),
				}
			})
		},
	}, sch
}

func simpleStateTriggerPlatform(domain string, statesByType map[string]string, listTypes func(e *Env, entryID, entityID string) []string) *triggerPlatform {
	types := make([]any, 0, len(statesByType))
	for _, k := range sortedMapKeys(statesByType) {
		types = append(types, k)
	}
	return &triggerPlatform{
		schema: func(v *cv.V) schema.Validator {
			return triggerExtend(v,
				f(req("entity_id"), cv.EntityIDOrUUID),
				f(req("type"), schema.In(types...)),
				f(opt("for"), cv.PositiveTimePeriodDict),
			)
		},
		attach: func(_ *Env, te *trigger.Env, config *pyval.Dict, action trigger.Action, info *trigger.Info) (func(), error) {
			toState := statesByType[pyval.Str(mustGet(config, "type"))]
			return attachStateTrigger(te, config, action, info, toState, nil)
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, domain, func(entryID, entityID string) []*pyval.Dict {
				ts := listTypes(e, entryID, entityID)
				out := make([]*pyval.Dict, 0, len(ts))
				for _, t := range ts {
					out = append(out, pyval.DictOf(
						"platform", "device",
						"device_id", deviceID,
						"domain", domain,
						"entity_id", entryID,
						"type", t,
					))
				}
				return out
			})
		},
		capabilities: func(_ *Env, _ *pyval.Dict) (*form.Schema, error) {
			return forCapabilitiesSchema, nil
		},
	}
}

func simpleStateConditionPlatform(domain string, statesByType map[string]string, listTypes func(e *Env, entryID, entityID string) []string) *conditionPlatform {
	types := make([]any, 0, len(statesByType))
	for _, k := range sortedMapKeys(statesByType) {
		types = append(types, k)
	}
	return &conditionPlatform{
		schema: conditionExtend(
			f(req("entity_id"), cv.EntityIDOrUUID),
			f(req("type"), schema.In(types...)),
		),
		fromConfig: func(e *Env, ce *condition.Env, config *pyval.Dict) (condition.Checker, error) {
			eid := resolveEntityID(e.entities(), pyval.Str(mustGet(config, "entity_id")))
			wanted := statesByType[pyval.Str(mustGet(config, "type"))]
			return condition.CheckerFunc(func(_ context.Context, _ map[string]any) (condition.Result, error) {
				if eid == "" {
					return condition.False, nil
				}
				st := ce.Hass.States.Get(eid)
				if st != nil && st.State == wanted {
					return condition.True, nil
				}
				return condition.False, nil
			}), nil
		},
		list: func(e *Env, deviceID string) []*pyval.Dict {
			return listForEntities(e, deviceID, domain, func(entryID, entityID string) []*pyval.Dict {
				ts := listTypes(e, entryID, entityID)
				out := make([]*pyval.Dict, 0, len(ts))
				for _, t := range ts {
					out = append(out, pyval.DictOf(
						"condition", "device",
						"device_id", deviceID,
						"domain", domain,
						"entity_id", entryID,
						"type", t,
					))
				}
				return out
			})
		},
	}
}

func stateEntryIn(st *core.State, values []string) bool {
	return st != nil && slices.Contains(values, st.State)
}

func suffixDescription(unit *string) *pyval.Dict {
	if unit == nil || *unit == "" {
		return nil
	}
	return pyval.DictOf("suffix", *unit)
}
