// Package reproducestate is homeassistant/helpers/state.py
// (async_reproduce_state) and the per-domain reproduce_state modules
// for the integrations hago supports.
package reproducestate

import (
	"context"
	"errors"
	"slices"
	"strconv"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Handler reproduces states for one integration domain.
type Handler func(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, opts *pyval.Dict) error

var handlers = map[string]Handler{
	"alarm_control_panel": reproduceStateMap("alarm_control_panel", map[string]string{
		"armed_away":          "alarm_arm_away",
		"armed_custom_bypass": "alarm_arm_custom_bypass",
		"armed_home":          "alarm_arm_home",
		"armed_night":         "alarm_arm_night",
		"armed_vacation":      "alarm_arm_vacation",
		"disarmed":            "alarm_disarm",
		"triggered":           "alarm_trigger",
	}),
	"automation":     reproduceSimpleOnOff("automation"),
	"climate":        reproduceClimate,
	"counter":        reproduceCounter,
	"cover":          reproduceCover,
	"fan":            reproduceFan,
	"humidifier":     reproduceHumidifier,
	"input_boolean":  reproduceSimpleOnOff("input_boolean"),
	"input_datetime": reproduceInputDatetime,
	"input_number":   reproduceFloatValue("input_number", true),
	"input_select":   reproduceInputSelect,
	"input_text":     reproduceTextValue("input_text"),
	"light":          reproduceLight,
	"lock": reproduceStateMap("lock", map[string]string{
		"locked":    "lock",
		"locking":   "lock",
		"open":      "open",
		"opening":   "open",
		"unlocked":  "unlock",
		"unlocking": "unlock",
	}),
	"number":       reproduceFloatValue("number", false),
	"select":       reproduceSelect,
	"switch":       reproduceSimpleOnOff("switch"),
	"text":         reproduceTextValue("text"),
	"timer":        reproduceTimer,
	"vacuum":       reproduceVacuum,
	"water_heater": reproduceWaterHeater,
}

// Reproduce reproduces states across their domains (async_reproduce_state).
func Reproduce(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, opts *pyval.Dict) error {
	return reproduceWithSeen(ctx, h, callCtx, states, opts, nil)
}

func reproduceWithSeen(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, opts *pyval.Dict, seenGroups map[string]bool) error {
	if len(states) == 0 {
		return nil
	}
	var order []string
	byDomain := map[string][]*core.State{}
	for _, st := range states {
		if _, ok := byDomain[st.Domain]; !ok {
			order = append(order, st.Domain)
		}
		byDomain[st.Domain] = append(byDomain[st.Domain], st)
	}
	for _, dom := range order {
		if !metadata.Integration(dom) {
			h.Log.Warn("Trying to reproduce state for unknown integration: " + dom)
			continue
		}
		if dom == "group" {
			if err := reproduceGroupSeen(ctx, h, callCtx, byDomain[dom], opts, seenGroups); err != nil {
				return err
			}
			continue
		}
		fn := handlers[dom]
		if fn == nil {
			h.Log.Warn("Integration " + dom + " does not support reproduce state")
			continue
		}
		if err := fn(ctx, h, callCtx, byDomain[dom], opts); err != nil {
			return err
		}
	}
	return nil
}

func callService(ctx context.Context, h *core.Hass, callCtx *core.Context, domain, service string, data *pyval.Dict) error {
	_, err := h.Services.Call(ctx, domain, service, data, core.CallOptions{Blocking: true, Context: callCtx})
	return err
}

func currentState(h *core.Hass, entityID string) *core.State {
	cur := h.States.Get(entityID)
	if cur == nil {
		h.Log.Warn("Unable to find entity " + entityID)
	}
	return cur
}

func attrVal(attrs *pyval.Dict, key string) (any, bool) {
	if attrs == nil {
		return nil, false
	}
	return attrs.GetStr(key)
}

func attrEq(a, b *pyval.Dict, key string) bool {
	av, _ := attrVal(a, key)
	bv, _ := attrVal(b, key)
	return pyval.Equal(av, bv)
}

func reproduceSimpleOnOff(domain string) Handler {
	return reproduceStateMap(domain, map[string]string{
		"on":  "turn_on",
		"off": "turn_off",
	})
}

func reproduceStateMap(domain string, valid map[string]string) Handler {
	return func(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
		for _, st := range states {
			cur := currentState(h, st.EntityID)
			if cur == nil {
				continue
			}
			svc, ok := valid[st.State]
			if !ok {
				h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
				continue
			}
			if cur.State == st.State {
				continue
			}
			if err := callService(ctx, h, callCtx, domain, svc, pyval.DictOf("entity_id", st.EntityID)); err != nil {
				return err
			}
		}
		return nil
	}
}

func reproduceTextValue(domain string) Handler {
	return func(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
		for _, st := range states {
			cur := currentState(h, st.EntityID)
			if cur == nil || cur.State == st.State {
				continue
			}
			if err := callService(ctx, h, callCtx, domain, "set_value",
				pyval.DictOf("entity_id", st.EntityID, "value", st.State)); err != nil {
				return err
			}
		}
		return nil
	}
}

func reproduceFloatValue(domain string, catchInvalid bool) Handler {
	return func(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
		for _, st := range states {
			cur := currentState(h, st.EntityID)
			if cur == nil {
				continue
			}
			if _, err := strconv.ParseFloat(st.State, 64); err != nil {
				h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
				continue
			}
			if cur.State == st.State {
				continue
			}
			err := callService(ctx, h, callCtx, domain, "set_value",
				pyval.DictOf("entity_id", st.EntityID, "value", st.State))
			if err != nil {
				if catchInvalid {
					if _, ok := errors.AsType[*schema.Invalid](err); ok {
						h.Log.Warn("Unable to reproduce state for " + st.EntityID + ": " + err.Error())
						continue
					}
				}
				return err
			}
		}
		return nil
	}
}

func inSlice(s string, xs []string) bool { return slices.Contains(xs, s) }
