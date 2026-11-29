package cv

import (
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Action types (cv.SCRIPT_ACTION_*).
const (
	ActionScene                   = "scene"
	ActionCallService             = "call_service"
	ActionCondition               = "condition"
	ActionChoose                  = "choose"
	ActionDelay                   = "delay"
	ActionDevice                  = "device"
	ActionEvent                   = "event"
	ActionIf                      = "if"
	ActionParallel                = "parallel"
	ActionRepeat                  = "repeat"
	ActionSequence                = "sequence"
	ActionSetConversationResponse = "set_conversation_response"
	ActionStop                    = "stop"
	ActionVariables               = "variables"
	ActionWaitForTrigger          = "wait_for_trigger"
	ActionWaitTemplate            = "wait_template"
)

// actionsMap is cv.ACTIONS_MAP, in its order.
var actionsMap = [][2]string{
	{"delay", ActionDelay},
	{"wait_template", ActionWaitTemplate},
	{"condition", ActionCondition},
	{"and", ActionCondition},
	{"or", ActionCondition},
	{"not", ActionCondition},
	{"event", ActionEvent},
	{"device_id", ActionDevice},
	{"scene", ActionScene},
	{"repeat", ActionRepeat},
	{"choose", ActionChoose},
	{"wait_for_trigger", ActionWaitForTrigger},
	{"variables", ActionVariables},
	{"if", ActionIf},
	{"action", ActionCallService},
	{"service", ActionCallService},
	{"service_template", ActionCallService},
	{"stop", ActionStop},
	{"parallel", ActionParallel},
	{"sequence", ActionSequence},
	{"set_conversation_response", ActionSetConversationResponse},
}

// DetermineAction is cv.determine_script_action: the action type of a
// config, the first of ACTIONS_MAP when several keys match; "" when none.
func DetermineAction(action *pyval.Dict) string {
	for _, e := range actionsMap {
		if _, ok := action.GetStr(e[0]); ok {
			return e[1]
		}
	}
	return ""
}

// builtInConditions are the keys of cv.BUILT_IN_CONDITIONS, in order.
var builtInConditions = []string{"and", "device", "not", "numeric_state", "or", "state", "template", "time", "trigger"}

// InputEntityID is cv.INPUT_ENTITY_ID.
var InputEntityID = func() *pyre.Regexp {
	re, err := pyre.Compile(`^input_(?:select|text|number|boolean|datetime)\.(?!.+__)(?!_)[\da-z_]+(?<!_)$`, 0)
	if err != nil {
		panic(err)
	}
	return re
}()

var (
	f   = schema.F
	opt = schema.Optional
	req = schema.Required
	rem = schema.Remove
)

func dict(extra schema.Extra, fields ...[]schema.Field) schema.Validator {
	var all []schema.Field
	for _, fs := range fields {
		all = append(all, fs...)
	}
	return schema.NewDict(extra, all...).Validate
}

func listOfStr(v any) (any, error) { return schema.ListOf(schema.Str)(v) }

// strOrTemplateList is probatio.All(ensure_list, [probatio.Any(dynamic_template, str)]).
func (v *V) strOrTemplateList(x any) (any, error) {
	return schema.All(schema.EnsureList, schema.ListOf(schema.Any(v.dynamicTemplate, schema.Str)))(x)
}

func (v *V) buildScript() {
	actionBase := []schema.Field{
		f(opt("alias"), schema.String),
		f(rem("note"), schema.Str),
		f(opt("continue_on_error"), schema.Boolean),
		f(opt("enabled"), schema.Any(schema.Boolean, v.template)),
	}
	conditionBase := []schema.Field{
		f(opt("alias"), schema.String),
		f(rem("note"), schema.Str),
		f(opt("enabled"), schema.Any(schema.Boolean, v.template)),
	}
	// Late-bound references for the recursive schemas.
	script := func(x any) (any, error) { return v.Script(x) }
	conditions := func(x any) (any, error) { return v.Conditions(x) }
	condition := func(x any) (any, error) { return v.Condition(x) }

	v.buildConditions(conditionBase, condition)
	v.Conditions = ListOf(condition)
	v.buildTriggers()

	ptpt := v.PositiveTimePeriodTemplate
	idList := schema.Any(schema.Literal(entity.MatchNone), v.dynamicTemplate, v.strOrTemplateList)
	entityTemplated := schema.Any(CompEntityIDsOrUUIDs, v.dynamicTemplate, schema.All(schema.IsList, v.templateComplex))
	targetFields := dict(schema.PreventExtra, []schema.Field{
		f(opt(entity.KeyEntityID), entityTemplated),
		f(opt(entity.KeyDeviceID), idList),
		f(opt(entity.KeyAreaID), idList),
		f(opt(entity.KeyFloorID), idList),
		f(opt(entity.KeyLabelID), idList),
		f(opt(entity.KeyExclude), dict(schema.PreventExtra, []schema.Field{
			f(opt(entity.KeyEntityID), schema.Any(entity.StrictEntityIDs, v.dynamicTemplate, schema.All(schema.IsList, v.templateComplex))),
			f(opt(entity.KeyDeviceID), schema.Any(v.dynamicTemplate, v.strOrTemplateList)),
			f(opt(entity.KeyAreaID), schema.Any(v.dynamicTemplate, v.strOrTemplateList)),
			f(opt(entity.KeyFloorID), schema.Any(v.dynamicTemplate, v.strOrTemplateList)),
			f(opt(entity.KeyLabelID), schema.Any(v.dynamicTemplate, v.strOrTemplateList)),
		})),
	})
	serviceData := schema.Any(v.template, schema.All(schema.IsDict, v.templateComplex))
	service := schema.All(backwardCompatService, dict(schema.PreventExtra, actionBase, []schema.Field{
		f(schema.Exclusive("action", "service name"), schema.Any(Service, v.dynamicTemplate)),
		f(schema.Exclusive("service_template", "service name"), schema.Any(Service, v.dynamicTemplate)),
		f(opt("data"), serviceData),
		f(opt("data_template"), serviceData),
		f(opt("entity_id"), CompEntityIDs),
		f(opt("target"), schema.Any(schema.All(targetFields, ExcludeRequiresTarget), v.dynamicTemplate)),
		f(opt("response_variable"), schema.Str),
		f(rem("metadata"), schema.IsDict),
	}), schema.AtLeastOneKey("action", "service_template"))

	eventData := schema.All(schema.IsDict, v.templateComplex)
	sequence := dict(schema.PreventExtra, actionBase, []schema.Field{
		f(rem("metadata"), schema.IsDict),
		f(req("sequence"), script),
	})
	parallelBranch := func(x any) (any, error) {
		if d, ok := x.(*pyval.Dict); ok {
			if _, has := d.GetStr("sequence"); has && DetermineAction(d) == ActionSequence {
				return sequence(x)
			}
		}
		seq, err := v.Script(x)
		if err != nil {
			return nil, err
		}
		return pyval.DictOf("sequence", seq), nil
	}
	schemas := map[string]schema.Validator{
		ActionScene: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("scene"), EntityDomain("scene")),
		}),
		ActionCallService: service,
		ActionCondition:   v.ConditionAction,
		ActionChoose: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("choose"), ListOf(dict(schema.PreventExtra, []schema.Field{
				f(opt("alias"), schema.String),
				f(rem("note"), schema.Str),
				f(req("conditions"), conditions),
				f(req("sequence"), script),
			}))),
			f(opt("default"), script),
		}),
		ActionDelay: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("delay"), ptpt),
		}),
		ActionDevice: dict(schema.AllowExtra, actionBase, []schema.Field{
			f(req("device_id"), schema.String),
			f(req("domain"), schema.Str),
			f(rem("metadata"), schema.IsDict),
		}),
		ActionEvent: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("event"), schema.String),
			f(opt("event_data"), eventData),
			f(opt("event_data_template"), eventData),
		}),
		ActionIf: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("if"), conditions),
			f(req("then"), script),
			f(opt("else"), script),
		}),
		ActionParallel: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("parallel"), ListOf(parallelBranch)),
		}),
		ActionRepeat: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("repeat"), schema.All(dict(schema.PreventExtra, []schema.Field{
				f(schema.Exclusive("count", "repeat"), schema.Any(schema.CoerceInt, v.template)),
				f(schema.Exclusive("for_each", "repeat"), schema.Any(v.dynamicTemplate, schema.All(schema.IsList, v.templateComplex))),
				f(schema.Exclusive("while", "repeat"), conditions),
				f(schema.Exclusive("until", "repeat"), conditions),
				f(req("sequence"), script),
			}), schema.AtLeastOneKey("count", "for_each", "while", "until"))),
		}),
		ActionSequence: sequence,
		ActionSetConversationResponse: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("set_conversation_response"), schema.Any(v.template, schema.Literal(nil))),
		}),
		ActionStop: schema.All(dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("stop"), schema.Any(schema.Literal(nil), schema.String)),
			f(opt("error"), schema.Boolean),
			f(opt("response_variable"), schema.Str),
		}), stopCheckErrorResponse),
		ActionVariables: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("variables"), v.ScriptVariables),
		}),
		ActionWaitForTrigger: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("wait_for_trigger"), v.Trigger),
			f(opt("timeout"), ptpt),
			f(opt("continue_on_timeout"), schema.Boolean),
		}),
		ActionWaitTemplate: dict(schema.PreventExtra, actionBase, []schema.Field{
			f(req("wait_template"), v.template),
			f(opt("timeout"), ptpt),
			f(opt("continue_on_timeout"), schema.Boolean),
		}),
	}
	v.Action = func(x any) (any, error) {
		d, ok := x.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("expected dictionary")
		}
		t := DetermineAction(d)
		if t == "" {
			return nil, schema.Errorf("Unable to determine action")
		}
		return schemas[t](x)
	}
	v.Script = ListOf(v.Action)
}

// backwardCompatService is _backward_compat_service_schema: service is
// renamed to action (moved last, as the dict pop and set do).
func backwardCompatService(x any) (any, error) {
	d, ok := x.(*pyval.Dict)
	if !ok {
		return x, nil
	}
	s, has := d.GetStr("service")
	if !has {
		return x, nil
	}
	if _, both := d.GetStr("action"); both {
		return nil, schema.Errorf("Cannot specify both 'service' and 'action'. Please use 'action' only.")
	}
	out := d.Copy()
	out.Delete("service")
	_ = out.Set("action", s)
	return out, nil
}

// ExcludeRequiresTarget is cv.exclude_requires_target.
func ExcludeRequiresTarget(x any) (any, error) {
	d := x.(*pyval.Dict)
	if _, ok := d.GetStr(entity.KeyExclude); !ok {
		return x, nil
	}
	for _, k := range []string{entity.KeyEntityID, entity.KeyDeviceID, entity.KeyAreaID, entity.KeyFloorID, entity.KeyLabelID} {
		if val, ok := d.GetStr(k); ok && pyval.Truthy(val) {
			return x, nil
		}
	}
	return nil, schema.Errorf("an exclude block requires a target to exclude from")
}

// stopCheckErrorResponse is _stop_action_check_error_response.
func stopCheckErrorResponse(x any) (any, error) {
	d := x.(*pyval.Dict)
	e, _ := d.GetStr("error")
	if _, has := d.GetStr("response_variable"); has && pyval.Truthy(e) {
		return nil, schema.Errorf("not allowed to add a response to an error stop action")
	}
	return x, nil
}

func (v *V) buildConditions(base []schema.Field, condition schema.Validator) {
	list := ListOf(condition)
	threshold := schema.Any(schema.CoerceFloat, schema.All(schema.Str, EntityDomain("input_number", "number", "sensor", "zone")))
	timeValue := schema.Any(schema.Time, schema.All(schema.Str, EntityDomain("input_datetime", "time", "sensor")))
	stateBase := []schema.Field{
		f(req("condition"), schema.Literal("state")),
		f(req("entity_id"), EntityIDsOrUUIDs),
		f(schema.Default("match", entity.MatchAll), schema.All(schema.Lower, schema.In(entity.MatchAll, "any"))),
		f(opt("attribute"), schema.Str),
		f(opt("for"), v.PositiveTimePeriodTemplate),
	}
	stateState := dict(schema.PreventExtra, base, stateBase, []schema.Field{
		f(req("state"), schema.Any(schema.Str, listOfStr)),
	})
	stateAttr := dict(schema.PreventExtra, base, stateBase, []schema.Field{
		f(req("state"), MatchAll),
	})
	forDep := KeyDependency("for", "state")
	state := func(x any) (any, error) {
		d, ok := x.(*pyval.Dict)
		if !ok {
			return nil, schema.Errorf("Expected a dictionary")
		}
		var out any
		var err error
		if _, has := d.GetStr("attribute"); has {
			out, err = stateAttr(x)
		} else {
			out, err = stateState(x)
		}
		if err != nil {
			return nil, err
		}
		if out, err = forDep(out); err != nil {
			return nil, err
		}
		vd := out.(*pyval.Dict)
		if _, has := vd.GetStr("for"); has {
			if _, attr := vd.GetStr("attribute"); attr {
				return nil, schema.Errorf("Cannot use 'for' with an attribute")
			}
			st, _ := vd.GetStr("state")
			states := []any{st}
			if l, ok := st.(*pyval.List); ok {
				states = l.Items
			}
			for _, s := range states {
				if str, ok := s.(string); ok && InputEntityID.MatchString(str) {
					return nil, schema.Errorf("Cannot use 'for' with a state referencing an entity")
				}
			}
		}
		return out, nil
	}
	logical := func(name, shorthand string) (schema.Validator, schema.Validator) {
		return dict(schema.PreventExtra, base, []schema.Field{
				f(req("condition"), schema.Literal(name)),
				f(req("conditions"), list),
			}), dict(schema.PreventExtra, base, []schema.Field{
				f(req(shorthand), list),
			})
	}
	andS, andShort := logical("and", "and")
	orS, orShort := logical("or", "or")
	notS, notShort := logical("not", "not")
	_, listShort := logical("and", "condition")
	builtIn := map[string]schema.Validator{
		"and": andS,
		"device": dict(schema.AllowExtra, base, []schema.Field{
			f(req("condition"), schema.Literal("device")),
			f(req("device_id"), schema.Str),
			f(req("domain"), schema.Str),
			f(rem("metadata"), schema.IsDict),
		}),
		"not": notS,
		"numeric_state": schema.All(dict(schema.PreventExtra, base, []schema.Field{
			f(req("condition"), schema.Literal("numeric_state")),
			f(req("entity_id"), EntityIDsOrUUIDs),
			f(opt("attribute"), schema.Str),
			f(opt("below"), threshold),
			f(opt("above"), threshold),
			f(opt("value_template"), v.template),
		}), schema.AtLeastOneKey("below", "above")),
		"or":    orS,
		"state": state,
		"template": dict(schema.PreventExtra, base, []schema.Field{
			f(req("condition"), schema.Literal("template")),
			f(req("value_template"), v.template),
		}),
		"time": schema.All(dict(schema.PreventExtra, base, []schema.Field{
			f(req("condition"), schema.Literal("time")),
			f(opt("before"), timeValue),
			f(opt("after"), timeValue),
			f(opt("weekday"), Weekdays),
		}), schema.AtLeastOneKey("before", "after", "weekday")),
		"trigger": dict(schema.PreventExtra, base, []schema.Field{
			f(req("condition"), schema.Literal("trigger")),
			f(req("id"), schema.All(schema.EnsureList, schema.ListOf(schema.String))),
		}),
	}
	notBuiltIn := make([]any, len(builtInConditions))
	for i, c := range builtInConditions {
		notBuiltIn[i] = c
	}
	baseCheck := dict(schema.AllowExtra, base, []schema.Field{
		f(req("condition"), schema.All(schema.Str, schema.NotIn(notBuiltIn...))),
	})
	baseCondition := func(x any) (any, error) {
		if _, err := baseCheck(x); err != nil {
			return nil, err
		}
		return x, nil
	}
	shorthand := func(x any) (key, cond string, s schema.Validator, ok bool) {
		d, isDict := x.(*pyval.Dict)
		if !isDict {
			return "", "", nil, false
		}
		if _, has := d.GetStr("conditions"); has {
			return "", "", nil, false
		}
		if c, has := d.GetStr("condition"); has {
			if _, isList := c.(*pyval.List); isList {
				return "condition", "and", listShort, true
			}
			return "", "", nil, false
		}
		for _, e := range []struct {
			key string
			s   schema.Validator
		}{{"and", andShort}, {"or", orShort}, {"not", notShort}} {
			if _, has := d.GetStr(e.key); has {
				return e.key, e.key, e.s, true
			}
		}
		return "", "", nil, false
	}
	conditionValidator := func(def schema.Validator) schema.Validator {
		kv := KeyValueSchemas("condition", builtInConditions, builtIn, def, "a condition, a list of conditions or a valid template", false)
		return func(x any) (any, error) {
			key, cond, s, ok := shorthand(x)
			if !ok {
				return kv(x)
			}
			out, err := s(x)
			if err != nil {
				return nil, err
			}
			vd := out.(*pyval.Dict)
			children, _ := vd.GetStr(key)
			res := pyval.DictOf("condition", cond, "conditions", children)
			for i := range vd.Len() {
				k, val := vd.At(i)
				if k != key {
					_ = res.Set(k, val)
				}
			}
			return res, nil
		}
	}
	dynamicCondition := schema.All(v.dynamicTemplate, func(x any) (any, error) {
		return pyval.DictOf("value_template", x, "condition", "template"), nil
	})
	v.Condition = schema.Any(conditionValidator(baseCondition), dynamicCondition)
	dynamicConditionAction := schema.All(dict(schema.PreventExtra, base, []schema.Field{
		f(req("condition"), v.dynamicTemplate),
	}), func(x any) (any, error) {
		d := x.(*pyval.Dict).Copy()
		t, _ := d.GetStr("condition")
		_ = d.Set("value_template", t)
		_ = d.Set("condition", "template")
		return d, nil
	})
	v.ConditionAction = conditionValidator(schema.Any(dynamicConditionAction, baseCondition))
}

func (v *V) buildTriggers() {
	v.TriggerBaseFields = []schema.Field{
		f(opt("alias"), schema.Str),
		f(req("platform"), schema.Str),
		f(opt("id"), schema.Str),
		f(opt("variables"), v.ScriptVariables),
		f(opt("enabled"), schema.Any(schema.Boolean, v.template)),
		f(rem("note"), schema.Str),
	}
	v.TriggerBase = dict(schema.PreventExtra, v.TriggerBaseFields)
	baseCheck := dict(schema.AllowExtra, []schema.Field{
		f(opt("alias"), schema.Str),
		f(req("platform"), schema.Str),
		f(opt("id"), schema.Str),
		f(opt("variables"), v.ScriptVariables),
		f(opt("enabled"), schema.Any(schema.Boolean, v.template)),
		f(rem("note"), schema.Str),
	})
	item := func(x any) (any, error) {
		d, ok := x.(*pyval.Dict)
		if ok {
			if t, has := d.GetStr("trigger"); has {
				if _, both := d.GetStr("platform"); both {
					return nil, schema.Errorf("Cannot specify both 'platform' and 'trigger'. Please use 'trigger' only.")
				}
				d = d.Copy()
				d.Delete("trigger")
				_ = d.Set("platform", t)
				x = d
			} else if _, has := d.GetStr("platform"); !has {
				return nil, &schema.Invalid{Msg: "required key not provided", Path: []any{"trigger"}}
			}
		}
		if _, err := baseCheck(x); err != nil {
			return nil, err
		}
		return x, nil
	}
	sublist := dict(schema.PreventExtra, []schema.Field{f(req("triggers"), ListOf(item))})
	listItem := func(x any) (any, error) {
		if d, ok := x.(*pyval.Dict); ok && d.Len() == 1 {
			if _, has := d.GetStr("triggers"); has {
				out, err := sublist(x)
				if err != nil {
					return nil, err
				}
				l, _ := out.(*pyval.Dict).GetStr("triggers")
				return l, nil
			}
		}
		out, err := item(x)
		if err != nil {
			return nil, err
		}
		return pyval.NewList(out), nil
	}
	v.Trigger = schema.All(ListOf(listItem), func(x any) (any, error) {
		out := pyval.NewList()
		for _, sub := range x.(*pyval.List).Items {
			out.Items = append(out.Items, sub.(*pyval.List).Items...)
		}
		return out, nil
	})
}
