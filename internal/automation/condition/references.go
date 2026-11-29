package condition

import (
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// ExtractEntities extracts entity IDs referenced by a validated condition config
// (condition.async_extract_entities). Non-dict configs (such as raw templates)
// are skipped.
func ExtractEntities(cfg any) []string {
	var out []string
	queue := []any{cfg}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		d, ok := cur.(*pyval.Dict)
		if !ok {
			continue
		}
		cond, _ := d.StrOK("condition")
		if cond == "and" || cond == "or" || cond == "not" {
			if sub, ok := d.GetStr("conditions"); ok {
				if l, ok := sub.(*pyval.List); ok {
					queue = append(queue, l.Items...)
				}
			}
			continue
		}
		if cond == "time" {
			for _, k := range []string{"after", "before"} {
				if s, ok := d.StrOK(k); ok && core.ValidEntityID(s) {
					out = append(out, s)
				}
			}
			continue
		}
		if cond == "zone" {
			if opts, ok := d.DictOK("options"); ok {
				out = appendStrings(out, opts.Value("entity_id"))
				out = appendStrings(out, opts.Value("zone"))
			}
		} else if cond == "zone.in_zone" || cond == "zone.not_in_zone" ||
			cond == "zone.occupancy_is_detected" || cond == "zone.occupancy_is_not_detected" {
			if opts, ok := d.DictOK("options"); ok {
				if z, ok := opts.StrOK("zone"); ok && z != "" {
					out = append(out, z)
				}
			}
		}
		out = appendStrings(out, d.Value("entity_id"))
		out = append(out, extractTargets(d, "entity_id")...)
	}
	return out
}

// ExtractDevices extracts device IDs referenced by a validated condition config
// (condition.async_extract_devices).
func ExtractDevices(cfg any) []string {
	var out []string
	queue := []any{cfg}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		d, ok := cur.(*pyval.Dict)
		if !ok {
			continue
		}
		cond, _ := d.StrOK("condition")
		if cond == "and" || cond == "or" || cond == "not" {
			if sub, ok := d.GetStr("conditions"); ok {
				if l, ok := sub.(*pyval.List); ok {
					queue = append(queue, l.Items...)
				}
			}
			continue
		}
		if cond == "device" {
			if id, ok := d.StrOK("device_id"); ok && id != "" {
				out = append(out, id)
			}
			continue
		}
		out = append(out, extractTargets(d, "device_id")...)
	}
	return out
}

// ExtractTargets extracts target IDs (area_id, floor_id, label_id) referenced
// by a validated condition config (condition.async_extract_targets).
func ExtractTargets(cfg any, targetKey string) []string {
	var out []string
	queue := []any{cfg}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		d, ok := cur.(*pyval.Dict)
		if !ok {
			continue
		}
		cond, _ := d.StrOK("condition")
		if cond == "and" || cond == "or" || cond == "not" {
			if sub, ok := d.GetStr("conditions"); ok {
				if l, ok := sub.(*pyval.List); ok {
					queue = append(queue, l.Items...)
				}
			}
			continue
		}
		out = append(out, extractTargets(d, targetKey)...)
	}
	return out
}

func extractTargets(d *pyval.Dict, key string) []string {
	target, ok := d.DictOK("target")
	if !ok {
		return nil
	}
	var out []string
	out = appendStrings(out, target.Value(key))
	if excl, ok := target.DictOK("exclude"); ok {
		out = appendStrings(out, excl.Value(key))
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
