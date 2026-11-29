package trigger

import (
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// ExtractDevices extracts device IDs referenced by a validated trigger config
// (trigger.async_extract_devices).
func ExtractDevices(cfg *pyval.Dict) []string {
	if cfg == nil {
		return nil
	}
	plat, _ := cfg.StrOK("platform")
	switch plat {
	case "device":
		if id, ok := cfg.StrOK("device_id"); ok && id != "" {
			return []string{id}
		}
		return nil
	case "event":
		if ed, ok := cfg.DictOK("event_data"); ok {
			if id, ok := ed.StrOK("device_id"); ok && id != "" {
				return []string{id}
			}
		}
		return nil
	case "tag":
		if v, ok := cfg.GetStr("device_id"); ok {
			return appendStrings(nil, v)
		}
		return nil
	}
	return ExtractTargets(cfg, "device_id")
}

// ExtractEntities extracts entity IDs referenced by a validated trigger config
// (trigger.async_extract_entities).
func ExtractEntities(cfg *pyval.Dict) []string {
	if cfg == nil {
		return nil
	}
	plat, _ := cfg.StrOK("platform")
	switch plat {
	case "state", "numeric_state":
		v, _ := cfg.GetStr("entity_id")
		return appendStrings(nil, v)
	case "time":
		v, _ := cfg.GetStr("at")
		l, ok := v.(*pyval.List)
		if !ok {
			return nil
		}
		var out []string
		for _, item := range l.Items {
			switch x := item.(type) {
			case string:
				if core.ValidEntityID(x) {
					out = append(out, x)
				}
			case *pyval.Dict:
				if id, ok := x.StrOK("entity_id"); ok && id != "" {
					out = append(out, id)
				}
			}
		}
		return out
	case "device":
		if id, ok := cfg.StrOK("entity_id"); ok && core.ValidEntityID(id) {
			return []string{id}
		}
		return nil
	case "calendar":
		if opts, ok := cfg.DictOK("options"); ok {
			if id, ok := opts.StrOK("entity_id"); ok && id != "" {
				return []string{id}
			}
		}
		return nil
	case "zone":
		if opts, ok := cfg.DictOK("options"); ok {
			var out []string
			v, _ := opts.GetStr("entity_id")
			out = appendStrings(out, v)
			if z, ok := opts.StrOK("zone"); ok && z != "" {
				out = append(out, z)
			}
			return out
		}
		return nil
	case "zone.entered", "zone.left":
		out := ExtractTargets(cfg, "entity_id")
		if opts, ok := cfg.DictOK("options"); ok {
			if z, ok := opts.StrOK("zone"); ok && z != "" {
				out = append(out, z)
			}
		}
		return out
	case "geo_location":
		if z, ok := cfg.StrOK("zone"); ok && z != "" {
			return []string{z}
		}
		return nil
	case "sun":
		return []string{"sun.sun"}
	case "event":
		if ed, ok := cfg.DictOK("event_data"); ok {
			if id, ok := ed.StrOK("entity_id"); ok && core.ValidEntityID(id) {
				return []string{id}
			}
		}
		return nil
	}
	return ExtractTargets(cfg, "entity_id")
}

// ExtractTargets extracts target IDs (entity_id, device_id, area_id, floor_id,
// label_id) from a trigger's target block, including exclude
// (trigger.async_extract_targets).
func ExtractTargets(cfg *pyval.Dict, key string) []string {
	if cfg == nil {
		return nil
	}
	target, ok := cfg.DictOK("target")
	if !ok {
		return nil
	}
	var out []string
	if v, ok := target.GetStr(key); ok {
		out = appendStrings(out, v)
	}
	if excl, ok := target.DictOK("exclude"); ok {
		if v, ok := excl.GetStr(key); ok {
			out = appendStrings(out, v)
		}
	}
	return out
}

func appendStrings(dst []string, v any) []string {
	switch x := v.(type) {
	case string:
		if x != "" {
			dst = append(dst, x)
		}
	case *pyval.List:
		for _, item := range x.Items {
			if s, ok := item.(string); ok && s != "" {
				dst = append(dst, s)
			}
		}
	}
	return dst
}
