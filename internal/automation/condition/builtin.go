package condition

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

func strList(v any) []string {
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil
	}
	out := make([]string, len(l.Items))
	for i, x := range l.Items {
		out[i], _ = x.(string)
	}
	return out
}

// eachEntity is the loop of state_from_config and
// async_numeric_state_from_config: test reports whether one entity
// matches; with any, one match is enough.
func eachEntity(ctx context.Context, vars map[string]any, typ string, ids []string, matchAny bool, test func(context.Context, string) (bool, error)) (Result, error) {
	var errs []Error
	result := !matchAny
	for i, id := range ids {
		ok, err := entityStep(ctx, vars, i, func(ctx context.Context) (bool, error) { return test(ctx, id) })
		if err != nil {
			ce, isCond := err.(Error)
			if !isCond {
				return False, err
			}
			errs = append(errs, &Index{Type: typ, Index: i, Total: len(ids), Err: ce})
			continue
		}
		if ok {
			result = true
		} else if !matchAny {
			return False, nil
		}
	}
	if errs != nil {
		return False, &Container{Type: typ, Errors: errs}
	}
	return boolResult(result), nil
}

func optStr(d *pyval.Dict, key string) *string {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	s, _ := v.(string)
	return &s
}

// stateFromConfig is state_from_config.
func (e *Env) stateFromConfig(config *pyval.Dict) Checker {
	ids, _ := config.GetStr("entity_id")
	req, _ := config.GetStr("state")
	reqStates := []any{req}
	if l, ok := req.(*pyval.List); ok {
		reqStates = l.Items
	}
	forPeriod, _ := config.GetStr("for")
	attribute := optStr(config, "attribute")
	match, _ := config.GetStr("match")
	matchAny := match == "any"
	entityIDs := strList(ids)
	return CheckerFunc(func(ctx context.Context, vars map[string]any) (Result, error) {
		return eachEntity(ctx, vars, "state", entityIDs, matchAny, func(ctx context.Context, id string) (bool, error) {
			return e.State(ctx, id, reqStates, forPeriod, attribute, vars)
		})
	})
}

// State is condition.state for one entity; ctx gets the trace result.
func (e *Env) State(ctx context.Context, entityID string, reqStates []any, forPeriod any, attribute *string, vars map[string]any) (bool, error) {
	st := e.Hass.States.Get(entityID)
	if st == nil {
		return false, msgf("state", "unknown entity "+entityID)
	}
	var value any = st.State
	if attribute != nil {
		v, ok := st.Attributes.GetStr(*attribute)
		if !ok {
			trace.SetResult(ctx, "result", false, "message", "attribute '"+*attribute+"' of entity "+entityID+" does not exist")
			return false, nil
		}
		value = v
	}
	isState := false
	var want any
	for _, req := range reqStates {
		want = req
		if s, ok := req.(string); ok && cv.InputEntityID.MatchString(s) {
			ref := e.Hass.States.Get(s)
			if ref == nil {
				return false, msgf("state", "the 'state' entity "+s+" is unavailable")
			}
			want = ref.State
		}
		if isState = pyval.Equal(value, want); isState {
			break
		}
	}
	if forPeriod == nil || !isState {
		trace.SetResult(ctx, "result", isState, "state", value, "wanted_state", want)
		return isState, nil
	}
	rendered, err := cv.RenderComplex(forPeriod, vars, false)
	if err != nil {
		return false, msgf("state", "template error: "+err.Error())
	}
	period, err := cv.PositiveTimePeriod(rendered)
	if err != nil {
		return false, msgf("state", "schema error: "+err.Error())
	}
	duration := e.now().Add(-period.(pyval.TimeDelta).Duration())
	ok := duration.After(st.LastChanged)
	trace.SetResult(ctx, "result", ok, "state", value, "duration", pyval.FromInstant(duration, dtutil.Zone(time.UTC)))
	return ok, nil
}

// numericStateFromConfig is async_numeric_state_from_config.
func (e *Env) numericStateFromConfig(config *pyval.Dict) Checker {
	ids, _ := config.GetStr("entity_id")
	below, _ := config.GetStr("below")
	above, _ := config.GetStr("above")
	tpl, _ := config.GetStr("value_template")
	t, _ := tpl.(*cv.Template)
	attribute := optStr(config, "attribute")
	entityIDs := strList(ids)
	return CheckerFunc(func(ctx context.Context, vars map[string]any) (Result, error) {
		return eachEntity(ctx, vars, "numeric_state", entityIDs, false, func(ctx context.Context, id string) (bool, error) {
			return e.NumericState(ctx, id, below, above, t, vars, attribute)
		})
	})
}

func unavailable(s string) bool { return s == entity.StateUnavailable || s == entity.StateUnknown }

// NumericState is condition.async_numeric_state for one entity; below and
// above are nil, a float64 or an entity id.
func (e *Env) NumericState(ctx context.Context, entityID string, below, above any, tpl *cv.Template, vars map[string]any, attribute *string) (bool, error) {
	st := e.Hass.States.Get(entityID)
	if st == nil {
		return false, msgf("numeric_state", "unknown entity "+entityID)
	}
	return e.numericState(ctx, st, e.stateVar(tpl, entityID), below, above, tpl, vars, attribute)
}

func (e *Env) stateVar(tpl *cv.Template, entityID string) any {
	if tpl == nil {
		return nil
	}
	return tpl.Env().StateFromEntityID(entityID)
}

// NumericStateOf is condition.async_numeric_state with a State object:
// value_template sees it as state.
func (e *Env) NumericStateOf(ctx context.Context, st *core.State, below, above any, tpl *cv.Template, vars map[string]any, attribute *string) (bool, error) {
	return e.numericState(ctx, st, st, below, above, tpl, vars, attribute)
}

func (e *Env) numericState(ctx context.Context, st *core.State, stateVar, below, above any, tpl *cv.Template, vars map[string]any, attribute *string) (bool, error) {
	const typ = "numeric_state"
	entityID := st.EntityID
	if attribute != nil {
		if _, ok := st.Attributes.GetStr(*attribute); !ok {
			trace.SetResult(ctx, "result", false, "message", "attribute '"+*attribute+"' of entity "+entityID+" does not exist")
			return false, nil
		}
	}
	var value any
	switch {
	case tpl != nil:
		v := make(map[string]any, len(vars)+1)
		maps.Copy(v, vars)
		v["state"] = stateVar
		out, err := tpl.Render(v)
		if err != nil {
			return false, msgf(typ, "template error: "+err.Error())
		}
		value = out
	case attribute != nil:
		value, _ = st.Attributes.GetStr(*attribute)
	default:
		value = st.State
	}
	if value == nil || pyval.Equal(value, entity.StateUnavailable) || pyval.Equal(value, entity.StateUnknown) {
		trace.SetResult(ctx, "result", false, "message", "value '"+pyval.Str(value)+"' is non-numeric and treated as False")
		return false, nil
	}
	f, err := pyval.PyFloat(value)
	if err != nil {
		return false, msgf(typ, "entity "+entityID+" state '"+pyval.Str(value)+"' cannot be processed as a number")
	}
	bound := func(which string, limit any, fails func(f, b float64) bool) (bool, error) {
		var wanted any
		var bf float64
		switch b := limit.(type) {
		case nil:
			return true, nil
		case string:
			ref := e.Hass.States.Get(b)
			if ref == nil {
				return false, msgf(typ, "unknown '"+which+"' entity "+b)
			}
			if unavailable(ref.State) {
				return false, nil
			}
			var err error
			if bf, err = pyval.PyFloat(ref.State); err != nil {
				return false, msgf(typ, "the '"+which+"' entity "+b+" state '"+ref.State+"' cannot be processed as a number")
			}
			wanted = bf
		default:
			bf, _ = pyval.AsFloat(b)
			wanted = b
		}
		if fails(f, bf) {
			trace.SetResult(ctx, "result", false, "state", f, "wanted_state_"+which, wanted)
			return false, nil
		}
		return true, nil
	}
	if ok, err := bound("below", below, func(f, b float64) bool { return f >= b }); !ok || err != nil {
		return false, err
	}
	if ok, err := bound("above", above, func(f, b float64) bool { return f <= b }); !ok || err != nil {
		return false, err
	}
	trace.SetResult(ctx, "result", true, "state", f)
	return true, nil
}

// Template is condition.async_template(trace_result=False): whether tpl
// renders "true".
func Template(tpl *cv.Template, vars map[string]any) (bool, error) {
	out, err := tpl.RenderString(vars)
	if err != nil {
		return false, msgf("template", err.Error())
	}
	return strings.ToLower(out) == "true", nil
}

// templateTraced is condition.async_template: the result and the
// entities the render read go to the trace (entities sorted; HA's come
// from a set).
func templateTraced(ctx context.Context, tpl *cv.Template, vars map[string]any) (bool, error) {
	if trace.Top(ctx) == nil {
		return Template(tpl, vars)
	}
	info, rendered := tpl.Env().RenderToInfo(tpl.Src, vars, template.RenderOptions{})
	if info.Err != nil {
		return false, msgf("template", template.AsError(info.Err).Error())
	}
	ok := strings.ToLower(rendered) == "true"
	ents := pyval.NewList()
	for _, id := range slices.Sorted(maps.Keys(info.Entities)) {
		ents.Items = append(ents.Items, id)
	}
	trace.SetResult(ctx, "result", ok, "entities", ents)
	return ok, nil
}

var weekdays = [...]string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

func timeOf(t time.Time) pyval.Time {
	return pyval.Time{Hour: t.Hour(), Minute: t.Minute(), Second: t.Second(), Micro: t.Nanosecond() / 1000}
}

func micros(t pyval.Time) int64 {
	return ((int64(t.Hour)*60+int64(t.Minute))*60+int64(t.Second))*1_000_000 + int64(t.Micro)
}

// strptimeHMS is datetime.strptime(s, "%H:%M:%S").time().
func strptimeHMS(s string) (pyval.Time, bool) {
	parts := strings.Split(s, ":")
	if len(parts) != 3 {
		return pyval.Time{}, false
	}
	var n [3]int
	for i, p := range parts {
		if len(p) < 1 || len(p) > 2 {
			return pyval.Time{}, false
		}
		v, err := strconv.Atoi(p)
		if err != nil || v < 0 {
			return pyval.Time{}, false
		}
		n[i] = v
	}
	if n[0] > 23 || n[1] > 59 || n[2] > 61 {
		return pyval.Time{}, false
	}
	return pyval.Time{Hour: n[0], Minute: n[1], Second: min(n[2], 59)}, true
}

func attrInt(attrs *pyval.Dict, key string, def int) int {
	v, ok := attrs.GetStr(key)
	if !ok {
		return def
	}
	f, _ := pyval.AsFloat(v)
	return int(f)
}

// timeBound is the before/after entity lookup of condition.time; ok is
// false when the condition is false.
func (e *Env) timeBound(which string, v any, loc *time.Location) (t pyval.Time, ok bool, err error) {
	id, isStr := v.(string)
	if !isStr {
		t, _ = v.(pyval.Time)
		return t, true, nil
	}
	st := e.Hass.States.Get(id)
	if st == nil {
		return t, false, msgf("time", "unknown '"+which+"' entity "+id)
	}
	dc, _ := st.Attributes.GetStr(entity.AttrDeviceClass)
	switch {
	case st.Domain == "input_datetime":
		return pyval.Time{Hour: attrInt(st.Attributes, "hour", 23), Minute: attrInt(st.Attributes, "minute", 59), Second: attrInt(st.Attributes, "second", 59)}, true, nil
	case st.Domain == "time" && (which == "before" || !unavailable(st.State)):
		t, ok := strptimeHMS(st.State)
		if !ok && which == "after" {
			return t, false, pyval.ValueError("time data %s does not match format '%%H:%%M:%%S'", pyval.Repr(st.State))
		}
		return t, ok, nil
	case (dc == "timestamp" || dc == "uptime") && !unavailable(st.State):
		dt, ok := dtutil.ParseDatetime(st.State)
		if !ok {
			return t, false, nil
		}
		inst := dt.Instant()
		if dt.Naive() {
			inst = time.Date(dt.Wall().Year(), dt.Wall().Month(), dt.Wall().Day(), dt.Wall().Hour(), dt.Wall().Minute(), dt.Wall().Second(), dt.Wall().Nanosecond(), time.UTC)
		}
		return timeOf(inst.In(loc)), true, nil
	}
	return t, false, nil
}

// Time is condition.time: before and after are nil, a pyval.Time or an
// entity id; weekday is nil, a string or a list.
func (e *Env) Time(ctx context.Context, before, after, weekday any) (bool, error) {
	loc := e.location()
	now := e.now().In(loc)
	nowTime := micros(timeOf(now))
	a := pyval.Time{}
	if after != nil {
		t, ok, err := e.timeBound("after", after, loc)
		if !ok || err != nil {
			return false, err
		}
		a = t
	}
	b := pyval.Time{Hour: 23, Minute: 59, Second: 59, Micro: 999999}
	if before != nil {
		t, ok, err := e.timeBound("before", before, loc)
		if !ok || err != nil {
			return false, err
		}
		b = t
	}
	am, bm := micros(a), micros(b)
	trace.UpdateResult(ctx, "after", a, "now_time", timeOf(now), "before", b)
	if am < bm {
		if !(am <= nowTime && nowTime < bm) {
			return false, nil
		}
	} else if bm <= nowTime && nowTime < am {
		return false, nil
	}
	if weekday != nil {
		day := weekdays[(int(now.Weekday())+6)%7]
		trace.UpdateResult(ctx, "weekday", weekday, "now_weekday", day)
		if s, ok := weekday.(string); ok && s != day {
			return false, nil
		}
		if in, _ := pyval.Contains(weekday, day); !in {
			return false, nil
		}
	}
	return true, nil
}
