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
		cond, _ := getStr(d, "condition")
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
				if s, ok := getStr(d, k); ok && core.ValidEntityID(s) {
					out = append(out, s)
				}
			}
			continue
		}
		if cond == "zone" {
			if opts, ok := getDict(d, "options"); ok {
				out = appendStrings(out, getVal(opts, "entity_id"))
				out = appendStrings(out, getVal(opts, "zone"))
			}
		} else if cond == "zone.in_zone" || cond == "zone.not_in_zone" ||
			cond == "zone.occupancy_is_detected" || cond == "zone.occupancy_is_not_detected" {
			if opts, ok := getDict(d, "options"); ok {
				if z, ok := getStr(opts, "zone"); ok && z != "" {
					out = append(out, z)
				}
			}
		}
		out = appendStrings(out, getVal(d, "entity_id"))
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
		cond, _ := getStr(d, "condition")
		if cond == "and" || cond == "or" || cond == "not" {
			if sub, ok := d.GetStr("conditions"); ok {
				if l, ok := sub.(*pyval.List); ok {
					queue = append(queue, l.Items...)
				}
			}
			continue
		}
		if cond == "device" {
			if id, ok := getStr(d, "device_id"); ok && id != "" {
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
		cond, _ := getStr(d, "condition")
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
	target, ok := getDict(d, "target")
	if !ok {
		return nil
	}
	var out []string
	out = appendStrings(out, getVal(target, key))
	if excl, ok := getDict(target, "exclude"); ok {
		out = appendStrings(out, getVal(excl, key))
	}
	return out
}

func getVal(d *pyval.Dict, k string) any {
	v, _ := d.GetStr(k)
	return v
}

func getStr(d *pyval.Dict, k string) (string, bool) {
	v, ok := d.GetStr(k)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func getDict(d *pyval.Dict, k string) (*pyval.Dict, bool) {
	v, ok := d.GetStr(k)
	if !ok {
		return nil, false
	}
	sub, ok := v.(*pyval.Dict)
	return sub, ok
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
