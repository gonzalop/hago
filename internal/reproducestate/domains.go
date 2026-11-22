package reproducestate

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
)

func reproduceCounter(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		if !isDigits(st.State) {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		if cur.State == st.State {
			continue
		}
		if err := callService(ctx, h, callCtx, "counter", "set_value",
			pyval.DictOf("entity_id", st.EntityID, "value", st.State)); err != nil {
			return err
		}
	}
	return nil
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func reproduceInputDatetime(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		ht, _ := attrVal(cur.Attributes, "has_time")
		hd, _ := attrVal(cur.Attributes, "has_date")
		hasTime, hasDate := ht == true, hd == true
		var valid bool
		switch {
		case hasDate && hasTime:
			_, valid = dtutil.ParseDatetime(st.State)
		case hasDate:
			_, valid = dtutil.ParseDate(st.State)
		case hasTime:
			_, valid = dtutil.ParseTime(st.State)
		}
		if !valid {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		if cur.State == st.State {
			continue
		}
		data := pyval.DictOf("entity_id", st.EntityID)
		switch {
		case hasDate && hasTime:
			_ = data.Set("datetime", st.State)
		case hasTime:
			_ = data.Set("time", st.State)
		case hasDate:
			_ = data.Set("date", st.State)
		}
		if err := callService(ctx, h, callCtx, "input_datetime", "set_datetime", data); err != nil {
			return err
		}
	}
	return nil
}

func reproduceInputSelect(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		if cur.State == st.State && attrEq(cur.Attributes, st.Attributes, "options") {
			continue
		}
		if opts, ok := attrVal(st.Attributes, "options"); ok {
			if err := callService(ctx, h, callCtx, "input_select", "set_options",
				pyval.DictOf("entity_id", st.EntityID, "options", opts)); err != nil {
				return err
			}
		}
		if err := callService(ctx, h, callCtx, "input_select", "select_option",
			pyval.DictOf("entity_id", st.EntityID, "option", st.State)); err != nil {
			return err
		}
	}
	return nil
}

func reproduceSelect(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		optsRaw, _ := attrVal(cur.Attributes, "options")
		if !inItems(st.State, optsRaw) {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		if cur.State == st.State {
			continue
		}
		if err := callService(ctx, h, callCtx, "select", "select_option",
			pyval.DictOf("entity_id", st.EntityID, "option", st.State)); err != nil {
			return err
		}
	}
	return nil
}

func inItems(target string, v any) bool {
	var items []any
	switch x := v.(type) {
	case *pyval.List:
		items = x.Items
	case pyval.Tuple:
		items = x
	case []string:
		return slices.Contains(x, target)
	}
	for _, it := range items {
		if s, ok := it.(string); ok && s == target {
			return true
		}
	}
	return false
}

func reproduceTimer(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		if st.State != "idle" && st.State != "active" && st.State != "paused" {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		if cur.State == st.State && attrEq(cur.Attributes, st.Attributes, "duration") {
			continue
		}
		data := pyval.DictOf("entity_id", st.EntityID)
		var service string
		switch st.State {
		case "active":
			service = "start"
			if dur, ok := attrVal(st.Attributes, "duration"); ok {
				_ = data.Set("duration", dur)
			}
		case "paused":
			service = "pause"
		case "idle":
			service = "cancel"
		}
		if err := callService(ctx, h, callCtx, "timer", service, data); err != nil {
			return err
		}
	}
	return nil
}

func reproduceGroupSeen(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, opts *pyval.Dict, seen map[string]bool) error {
	var expanded []*core.State
	nextSeen := maps.Clone(seen)
	if nextSeen == nil {
		nextSeen = map[string]bool{}
	}
	for _, st := range states {
		if nextSeen[st.EntityID] {
			continue
		}
		nextSeen[st.EntityID] = true
		cur := h.States.Get(st.EntityID)
		if cur == nil {
			continue
		}
		raw, _ := attrVal(cur.Attributes, "entity_id")
		for _, member := range stringSlice(raw) {
			if !core.ValidEntityID(member) {
				continue
			}
			dom, obj, _ := core.SplitEntityID(member)
			expanded = append(expanded, &core.State{
				EntityID:    member,
				Domain:      dom,
				ObjectID:    obj,
				State:       st.State,
				Attributes:  st.Attributes,
				LastChanged: st.LastChanged,
				LastUpdated: st.LastUpdated,
				Context:     st.Context,
			})
		}
	}
	if len(expanded) == 0 {
		return nil
	}
	return reproduceWithSeen(ctx, h, callCtx, expanded, opts, nextSeen)
}

func stringSlice(v any) []string {
	var items []any
	switch x := v.(type) {
	case *pyval.List:
		items = x.Items
	case pyval.Tuple:
		items = x
	case string:
		return []string{x}
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if s, ok := it.(string); ok {
			out = append(out, strings.ToLower(s))
		}
	}
	return out
}

func reproduceFan(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	speedAndMode := [][3]string{
		{"percentage", "set_percentage", "percentage"},
		{"preset_mode", "set_preset_mode", "preset_mode"},
	}
	simpleAttrs := [][3]string{
		{"direction", "set_direction", "direction"},
		{"oscillating", "oscillate", "oscillating"},
	}
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		if st.State != "on" && st.State != "off" {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		type svcCall struct {
			name string
			data *pyval.Dict
		}
		var calls []svcCall
		if st.State == "on" {
			if cur.State != "on" {
				d := pyval.DictOf("entity_id", st.EntityID)
				for _, spec := range speedAndMode {
					if v, ok := attrVal(st.Attributes, spec[0]); ok && v != nil {
						_ = d.Set(spec[2], v)
					}
				}
				calls = append(calls, svcCall{"turn_on", d})
			} else {
				for _, spec := range speedAndMode {
					v, _ := attrVal(st.Attributes, spec[0])
					cv, _ := attrVal(cur.Attributes, spec[0])
					if v != nil && !pyval.Equal(v, cv) {
						calls = append(calls, svcCall{spec[1], pyval.DictOf("entity_id", st.EntityID, spec[2], v)})
					}
				}
			}
			for _, spec := range simpleAttrs {
				v, _ := attrVal(st.Attributes, spec[0])
				cv, _ := attrVal(cur.Attributes, spec[0])
				if !pyval.Equal(v, cv) {
					calls = append(calls, svcCall{spec[1], pyval.DictOf("entity_id", st.EntityID, spec[2], v)})
				}
			}
		} else if cur.State != st.State {
			calls = append(calls, svcCall{"turn_off", pyval.DictOf("entity_id", st.EntityID)})
		}
		for _, c := range calls {
			if err := callService(ctx, h, callCtx, "fan", c.name, c.data); err != nil {
				return err
			}
		}
	}
	return nil
}

func reproduceHumidifier(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		callAttrs := func(service string, attrs ...string) error {
			d := pyval.DictOf("entity_id", st.EntityID)
			for _, a := range attrs {
				if v, ok := attrVal(st.Attributes, a); ok {
					_ = d.Set(a, v)
				}
			}
			return callService(ctx, h, callCtx, "humidifier", service, d)
		}
		if st.State == "off" {
			if cur.State != "off" {
				if err := callAttrs("turn_off"); err != nil {
					return err
				}
			}
			continue
		}
		if st.State != "on" {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		if cur.State != "on" {
			if err := callAttrs("turn_on"); err != nil {
				return err
			}
			cur = currentState(h, st.EntityID)
			if cur == nil {
				continue
			}
		}
		if _, ok := attrVal(st.Attributes, "mode"); ok && !attrEq(cur.Attributes, st.Attributes, "mode") {
			if err := callAttrs("set_mode", "mode"); err != nil {
				return err
			}
		}
		if _, ok := attrVal(st.Attributes, "humidity"); ok && !attrEq(cur.Attributes, st.Attributes, "humidity") {
			if err := callAttrs("set_humidity", "humidity"); err != nil {
				return err
			}
		}
	}
	return nil
}

func reproduceVacuum(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	stateToService := map[string]string{
		"cleaning":  "start",
		"docked":    "return_to_base",
		"returning": "return_to_base",
		"idle":      "stop",
		"paused":    "pause",
	}
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		svc, ok := stateToService[st.State]
		if !ok {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		if cur.State == st.State && attrEq(cur.Attributes, st.Attributes, "fan_speed") {
			continue
		}
		if cur.State != st.State {
			if err := callService(ctx, h, callCtx, "vacuum", svc, pyval.DictOf("entity_id", st.EntityID)); err != nil {
				return err
			}
		}
		if !attrEq(cur.Attributes, st.Attributes, "fan_speed") {
			fs, _ := attrVal(st.Attributes, "fan_speed")
			if err := callService(ctx, h, callCtx, "vacuum", "set_fan_speed",
				pyval.DictOf("entity_id", st.EntityID, "fan_speed", fs)); err != nil {
				return err
			}
		}
	}
	return nil
}

func reproduceWaterHeater(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	valid := []string{"eco", "electric", "gas", "heat_pump", "high_demand", "off", "on", "performance"}
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		if !inSlice(st.State, valid) {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		if cur.State == st.State &&
			attrEq(cur.Attributes, st.Attributes, "temperature") &&
			attrEq(cur.Attributes, st.Attributes, "away_mode") {
			continue
		}
		if st.State != cur.State {
			data := pyval.DictOf("entity_id", st.EntityID)
			var svc string
			switch st.State {
			case "on":
				svc = "turn_on"
			case "off":
				svc = "turn_off"
			default:
				svc = "set_operation_mode"
				_ = data.Set("operation_mode", st.State)
			}
			if err := callService(ctx, h, callCtx, "water_heater", svc, data); err != nil {
				return err
			}
		}
		if temp, _ := attrVal(st.Attributes, "temperature"); temp != nil && !attrEq(cur.Attributes, st.Attributes, "temperature") {
			if err := callService(ctx, h, callCtx, "water_heater", "set_temperature",
				pyval.DictOf("entity_id", st.EntityID, "temperature", temp)); err != nil {
				return err
			}
		}
		if away, _ := attrVal(st.Attributes, "away_mode"); away != nil && !attrEq(cur.Attributes, st.Attributes, "away_mode") {
			if err := callService(ctx, h, callCtx, "water_heater", "set_away_mode",
				pyval.DictOf("entity_id", st.EntityID, "away_mode", away)); err != nil {
				return err
			}
		}
	}
	return nil
}

func reproduceClimate(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	hvacModes := []string{"off", "heat", "cool", "heat_cool", "auto", "dry", "fan_only"}
	attrToArg := map[string]string{
		"temperature":           "temperature",
		"target_temp_high":      "target_temp_high",
		"target_temp_low":       "target_temp_low",
		"preset_mode":           "preset_mode",
		"swing_mode":            "swing_mode",
		"swing_horizontal_mode": "swing_horizontal_mode",
		"fan_mode":              "fan_mode",
		"humidity":              "humidity",
	}
	for _, st := range states {
		callAttrs := func(service string, attrs []string, extra *pyval.Dict) error {
			d := pyval.NewDict()
			if extra != nil {
				for i := range extra.Len() {
					k, v := extra.At(i)
					_ = d.Set(k, v)
				}
			}
			_ = d.Set("entity_id", st.EntityID)
			for _, a := range attrs {
				if v, ok := attrVal(st.Attributes, a); ok && v != nil {
					_ = d.Set(attrToArg[a], v)
				}
			}
			return callService(ctx, h, callCtx, "climate", service, d)
		}
		if inSlice(st.State, hvacModes) {
			if err := callAttrs("set_hvac_mode", nil, pyval.DictOf("hvac_mode", st.State)); err != nil {
				return err
			}
		}
		if v1, _ := attrVal(st.Attributes, "temperature"); v1 != nil ||
			func() bool { v, _ := attrVal(st.Attributes, "target_temp_high"); return v != nil }() ||
			func() bool { v, _ := attrVal(st.Attributes, "target_temp_low"); return v != nil }() {
			if err := callAttrs("set_temperature", []string{"temperature", "target_temp_high", "target_temp_low"}, nil); err != nil {
				return err
			}
		}
		for _, spec := range [][2]string{
			{"preset_mode", "set_preset_mode"},
			{"swing_mode", "set_swing_mode"},
			{"swing_horizontal_mode", "set_swing_horizontal_mode"},
			{"fan_mode", "set_fan_mode"},
		} {
			if v, ok := attrVal(st.Attributes, spec[0]); ok && v != nil {
				if err := callAttrs(spec[1], []string{spec[0]}, nil); err != nil {
					return err
				}
			}
		}
		if _, ok := attrVal(st.Attributes, "humidity"); ok {
			if err := callAttrs("set_humidity", []string{"humidity"}, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func reproduceLight(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, opts *pyval.Dict) error {
	attrGroup := [][2]string{{"brightness", "brightness"}, {"effect", "effect"}}
	colorGroup := [][2]string{
		{"hs_color", "hs_color"},
		{"color_temp_kelvin", "color_temp_kelvin"},
		{"rgb_color", "rgb_color"},
		{"rgbw_color", "rgbw_color"},
		{"rgbww_color", "rgbww_color"},
		{"xy_color", "xy_color"},
	}
	colorModeAttr := map[string][2]string{
		"color_temp": {"color_temp_kelvin", "color_temp_kelvin"},
		"hs":         {"hs_color", "hs_color"},
		"rgb":        {"rgb_color", "rgb_color"},
		"rgbw":       {"rgbw_color", "rgbw_color"},
		"rgbww":      {"rgbww_color", "rgbww_color"},
		"white":      {"white", "brightness"},
		"xy":         {"xy_color", "xy_color"},
	}
	colorModeSame := func(cur, st *core.State) bool {
		saved, _ := attrVal(st.Attributes, "color_mode")
		if saved == nil || saved == "unknown" {
			return true
		}
		cm, _ := attrVal(cur.Attributes, "color_mode")
		if cm == nil {
			cm = "unknown"
		}
		return pyval.Equal(cm, saved)
	}
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		if st.State != "on" && st.State != "off" {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		same := cur.State == st.State && colorModeSame(cur, st)
		if same {
			for _, pair := range append(attrGroup, colorGroup...) {
				if !attrEq(cur.Attributes, st.Attributes, pair[0]) {
					same = false
					break
				}
			}
		}
		if same {
			continue
		}
		data := pyval.DictOf("entity_id", st.EntityID)
		if opts != nil {
			if tr, ok := opts.GetStr("transition"); ok {
				_ = data.Set("transition", tr)
			}
		}
		var service string
		if st.State == "on" {
			service = "turn_on"
			for _, pair := range attrGroup {
				if v, _ := attrVal(st.Attributes, pair[0]); v != nil {
					_ = data.Set(pair[1], v)
				}
			}
			cm, _ := attrVal(st.Attributes, "color_mode")
			if cm != nil && cm != "unknown" {
				if cmStr, ok := cm.(string); ok {
					if spec, ok := colorModeAttr[cmStr]; ok {
						v, _ := attrVal(st.Attributes, spec[1])
						if v == nil {
							h.Log.Warn("Color mode " + cmStr + " specified but attribute " + spec[1] + " missing for: " + st.EntityID)
							continue
						}
						_ = data.Set(spec[0], v)
					}
				}
			} else {
				for _, pair := range colorGroup {
					if v, _ := attrVal(st.Attributes, pair[0]); v != nil {
						_ = data.Set(pair[1], v)
						break
					}
				}
			}
		} else {
			service = "turn_off"
		}
		if err := callService(ctx, h, callCtx, "light", service, data); err != nil {
			return err
		}
	}
	return nil
}

func reproduceCover(ctx context.Context, h *core.Hass, callCtx *core.Context, states []*core.State, _ *pyval.Dict) error {
	const (
		featOpen            = 1
		featClose           = 2
		featSetPosition     = 4
		featOpenTilt        = 16
		featCloseTilt       = 32
		featSetTiltPosition = 128
		fullOpen            = 100
		fullClose           = 0
	)
	determineFeatures := func(attrs *pyval.Dict) int {
		var f int
		if _, ok := attrVal(attrs, "current_position"); ok {
			f |= featSetPosition | featOpen | featClose
		}
		if _, ok := attrVal(attrs, "current_tilt_position"); ok {
			f |= featSetTiltPosition | featOpenTilt | featCloseTilt
		}
		if f == 0 {
			f = featOpen | featClose
		}
		return f
	}
	coverCall := func(service string, data *pyval.Dict) error {
		return callService(ctx, h, callCtx, "cover", service, data)
	}
	withExtra := func(entityID, k string, v any) *pyval.Dict {
		return pyval.DictOf("entity_id", entityID, k, v)
	}
	for _, st := range states {
		cur := currentState(h, st.EntityID)
		if cur == nil {
			continue
		}
		opening := st.State == "opening" || st.State == "open"
		closing := st.State == "closing" || st.State == "closed"
		if !opening && !closing {
			h.Log.Warn("Invalid state specified for " + st.EntityID + ": " + st.State)
			continue
		}
		if cur.State == st.State &&
			attrEq(cur.Attributes, st.Attributes, "current_position") &&
			attrEq(cur.Attributes, st.Attributes, "current_tilt_position") {
			continue
		}
		var features int
		if sf, ok := attrVal(cur.Attributes, "supported_features"); ok {
			if n, ok := pyval.AsIndex(sf); ok {
				features = n
			} else {
				h.Log.Warn("Supported features is not set for " + st.EntityID)
				features = determineFeatures(cur.Attributes)
			}
		} else {
			h.Log.Warn("Supported features is not set for " + st.EntityID)
			features = determineFeatures(cur.Attributes)
		}

		base := pyval.DictOf("entity_id", st.EntityID)
		setPos := false
		if tp, _ := attrVal(st.Attributes, "current_position"); tp != nil {
			pos, _ := pyval.AsIndex(tp)
			switch {
			case features&featSetPosition != 0:
				if err := coverCall("set_cover_position", withExtra(st.EntityID, "position", tp)); err != nil {
					return err
				}
				setPos = true
			case pos == fullClose && features&featClose != 0:
				if err := coverCall("close_cover", base); err != nil {
					return err
				}
				setPos = true
			case pos == fullOpen && features&featOpen != 0:
				if err := coverCall("open_cover", base); err != nil {
					return err
				}
				setPos = true
			}
		}
		setTilt := false
		if tt, _ := attrVal(st.Attributes, "current_tilt_position"); tt != nil {
			tilt, _ := pyval.AsIndex(tt)
			switch {
			case features&featSetTiltPosition != 0:
				if err := coverCall("set_cover_tilt_position", withExtra(st.EntityID, "tilt_position", tt)); err != nil {
					return err
				}
				setTilt = true
			case tilt == fullClose && features&featCloseTilt != 0:
				if err := coverCall("close_cover_tilt", base); err != nil {
					return err
				}
				setTilt = true
			case tilt == fullOpen && features&featOpenTilt != 0:
				if err := coverCall("open_cover_tilt", base); err != nil {
					return err
				}
				setTilt = true
			}
		}
		coverDir := func(done bool, svc string, featSvc int, setSvc string, featSet int, arg string, val int) error {
			if done {
				return nil
			}
			if features&featSvc != 0 {
				return coverCall(svc, base)
			}
			if features&featSet != 0 {
				return coverCall(setSvc, withExtra(st.EntityID, arg, int64(val)))
			}
			return nil
		}
		if closing {
			if err := coverDir(setPos, "close_cover", featClose, "set_cover_position", featSetPosition, "position", fullClose); err != nil {
				return err
			}
			if err := coverDir(setTilt, "close_cover_tilt", featCloseTilt, "set_cover_tilt_position", featSetTiltPosition, "tilt_position", fullClose); err != nil {
				return err
			}
		} else {
			if err := coverDir(setPos, "open_cover", featOpen, "set_cover_position", featSetPosition, "position", fullOpen); err != nil {
				return err
			}
			if err := coverDir(setTilt, "open_cover_tilt", featOpenTilt, "set_cover_tilt_position", featSetTiltPosition, "tilt_position", fullOpen); err != nil {
				return err
			}
		}
	}
	return nil
}
