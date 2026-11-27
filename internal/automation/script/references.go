package script

import (
	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// References holds the sets of IDs referenced by a script sequence
// (Script.referenced_entities / devices / areas / floors / labels).
type References struct {
	Entities map[string]struct{}
	Devices  map[string]struct{}
	Areas    map[string]struct{}
	Floors   map[string]struct{}
	Labels   map[string]struct{}
}

// References returns all entities, devices, areas, floors, and labels
// statically referenced by the script's sequence.
func (s *Script) References() *References {
	r := &References{
		Entities: map[string]struct{}{},
		Devices:  map[string]struct{}{},
		Areas:    map[string]struct{}{},
		Floors:   map[string]struct{}{},
		Labels:   map[string]struct{}{},
	}
	if s == nil {
		return r
	}
	r.walkSequence(s.Sequence)
	return r
}

func (r *References) walkSequence(seq []*pyval.Dict) {
	for _, step := range seq {
		if step == nil {
			continue
		}
		switch cv.DetermineAction(step) {
		case cv.ActionCallService:
			extractTargetKey(step, "entity_id", r.Entities)
			for _, key := range []string{"target", "data", "data_template"} {
				if sub, ok := dictField(step, key); ok {
					extractTargetKey(sub, "entity_id", r.Entities)
					extractTargetKey(sub, "device_id", r.Devices)
					extractTargetKey(sub, "area_id", r.Areas)
					extractTargetKey(sub, "floor_id", r.Floors)
					extractTargetKey(sub, "label_id", r.Labels)
				}
			}

		case cv.ActionCondition:
			r.addCondition(step)

		case cv.ActionWaitForTrigger:
			if v, ok := step.GetStr("wait_for_trigger"); ok {
				if l, ok := v.(*pyval.List); ok {
					for _, item := range l.Items {
						if td, ok := item.(*pyval.Dict); ok {
							r.addTrigger(td)
						}
					}
				}
			}

		case cv.ActionDevice:
			if id, ok := strField(step, "device_id"); ok && id != "" {
				r.Devices[id] = struct{}{}
			}
			if id, ok := strField(step, "entity_id"); ok && core.ValidEntityID(id) {
				r.Entities[id] = struct{}{}
			}

		case cv.ActionScene:
			if id, ok := strField(step, "scene"); ok && id != "" {
				r.Entities[id] = struct{}{}
			}

		case cv.ActionEvent:
			if ed, ok := dictField(step, "event_data"); ok {
				if id, ok := strField(ed, "device_id"); ok && id != "" {
					r.Devices[id] = struct{}{}
				}
				if id, ok := strField(ed, "entity_id"); ok && core.ValidEntityID(id) {
					r.Entities[id] = struct{}{}
				}
			}

		case cv.ActionChoose:
			if v, ok := step.GetStr("choose"); ok {
				if l, ok := v.(*pyval.List); ok {
					for _, item := range l.Items {
						choice, ok := item.(*pyval.Dict)
						if !ok {
							continue
						}
						r.addConditionList(choice, "conditions")
						r.walkListField(choice, "sequence")
					}
				}
			}
			r.walkListField(step, "default")

		case cv.ActionIf:
			r.addConditionList(step, "if")
			r.walkListField(step, "then")
			r.walkListField(step, "else")

		case cv.ActionRepeat:
			if rep, ok := dictField(step, "repeat"); ok {
				r.addConditionList(rep, "while")
				r.addConditionList(rep, "until")
				r.walkListField(rep, "sequence")
			}

		case cv.ActionParallel:
			if v, ok := step.GetStr("parallel"); ok {
				if l, ok := v.(*pyval.List); ok {
					for _, item := range l.Items {
						if branch, ok := item.(*pyval.Dict); ok {
							r.walkListField(branch, "sequence")
						}
					}
				}
			}

		case cv.ActionSequence:
			r.walkListField(step, "sequence")
		}
	}
}

func (r *References) walkListField(d *pyval.Dict, key string) {
	v, ok := d.GetStr(key)
	if !ok {
		return
	}
	l, ok := v.(*pyval.List)
	if !ok {
		return
	}
	steps := make([]*pyval.Dict, 0, len(l.Items))
	for _, item := range l.Items {
		if sub, ok := item.(*pyval.Dict); ok {
			steps = append(steps, sub)
		}
	}
	r.walkSequence(steps)
}

func (r *References) addConditionList(d *pyval.Dict, key string) {
	v, ok := d.GetStr(key)
	if !ok {
		return
	}
	l, ok := v.(*pyval.List)
	if !ok {
		return
	}
	for _, item := range l.Items {
		r.addCondition(item)
	}
}

func (r *References) addCondition(c any) {
	addAll(r.Entities, condition.ExtractEntities(c))
	addAll(r.Devices, condition.ExtractDevices(c))
	addAll(r.Areas, condition.ExtractTargets(c, "area_id"))
	addAll(r.Floors, condition.ExtractTargets(c, "floor_id"))
	addAll(r.Labels, condition.ExtractTargets(c, "label_id"))
}

func (r *References) addTrigger(t *pyval.Dict) {
	addAll(r.Entities, trigger.ExtractEntities(t))
	addAll(r.Devices, trigger.ExtractDevices(t))
	addAll(r.Areas, trigger.ExtractTargets(t, "area_id"))
	addAll(r.Floors, trigger.ExtractTargets(t, "floor_id"))
	addAll(r.Labels, trigger.ExtractTargets(t, "label_id"))
}

func extractTargetKey(d *pyval.Dict, key string, dst map[string]struct{}) {
	v, ok := d.GetStr(key)
	if !ok {
		return
	}
	switch x := v.(type) {
	case string:
		if x != "" && x != "none" && x != "all" {
			dst[x] = struct{}{}
		}
	case *pyval.List:
		for _, item := range x.Items {
			if s, ok := item.(string); ok && s != "" && s != "none" && s != "all" {
				dst[s] = struct{}{}
			}
		}
	}
}

func addAll(dst map[string]struct{}, ids []string) {
	for _, id := range ids {
		if id != "" {
			dst[id] = struct{}{}
		}
	}
}

func strField(d *pyval.Dict, k string) (string, bool) {
	v, ok := d.GetStr(k)
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func dictField(d *pyval.Dict, k string) (*pyval.Dict, bool) {
	v, ok := d.GetStr(k)
	if !ok {
		return nil, false
	}
	sub, ok := v.(*pyval.Dict)
	return sub, ok
}
