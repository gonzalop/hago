package automation

import (
	"slices"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/automation/trigger"
	"github.com/gonzalop/hago/internal/pyval"
)

func (e *Entity) references() *script.References {
	r := e.script.References()
	if e.triggers != nil {
		for _, item := range e.triggers.Items {
			td, ok := item.(*pyval.Dict)
			if !ok {
				continue
			}
			addRef(r.Entities, trigger.ExtractEntities(td))
			addRef(r.Devices, trigger.ExtractDevices(td))
			addRef(r.Areas, trigger.ExtractTargets(td, "area_id"))
			addRef(r.Floors, trigger.ExtractTargets(td, "floor_id"))
			addRef(r.Labels, trigger.ExtractTargets(td, "label_id"))
		}
	}
	if e.conditions != nil {
		for _, item := range e.conditions.Items {
			addRef(r.Entities, condition.ExtractEntities(item))
			addRef(r.Devices, condition.ExtractDevices(item))
			addRef(r.Areas, condition.ExtractTargets(item, "area_id"))
			addRef(r.Floors, condition.ExtractTargets(item, "floor_id"))
			addRef(r.Labels, condition.ExtractTargets(item, "label_id"))
		}
	}
	return r
}

func addRef(dst map[string]struct{}, ids []string) {
	for _, id := range ids {
		if id != "" {
			dst[id] = struct{}{}
		}
	}
}

func sortedKeys(m map[string]struct{}) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func (a *Automations) entityByID(entityID string) baseEntity {
	if a == nil || a.comp == nil {
		return nil
	}
	e, ok := a.comp.Entity(entityID).(baseEntity)
	if !ok {
		return nil
	}
	return e
}

// EntitiesIn returns entity IDs referenced by the automation (entities_in_automation).
func (a *Automations) EntitiesIn(entityID string) []string {
	if e := a.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Entities)
	}
	return nil
}

// DevicesIn returns device IDs referenced by the automation (devices_in_automation).
func (a *Automations) DevicesIn(entityID string) []string {
	if e := a.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Devices)
	}
	return nil
}

// AreasIn returns area IDs referenced by the automation (areas_in_automation).
func (a *Automations) AreasIn(entityID string) []string {
	if e := a.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Areas)
	}
	return nil
}

// FloorsIn returns floor IDs referenced by the automation (floors_in_automation).
func (a *Automations) FloorsIn(entityID string) []string {
	if e := a.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Floors)
	}
	return nil
}

// LabelsIn returns label IDs referenced by the automation (labels_in_automation).
func (a *Automations) LabelsIn(entityID string) []string {
	if e := a.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Labels)
	}
	return nil
}

// BlueprintIn returns the blueprint path used by the automation (blueprint_in_automation).
func (a *Automations) BlueprintIn(entityID string) string {
	if e := a.entityByID(entityID); e != nil {
		return e.referencedBlueprint()
	}
	return ""
}

func (a *Automations) withRef(id string, pick func(*script.References) map[string]struct{}) []string {
	if a == nil {
		return nil
	}
	var out []string
	for _, e := range a.entities() {
		if _, ok := pick(e.references())[id]; ok {
			out = append(out, e.EntityBase().EntityID())
		}
	}
	return out
}

// WithEntity returns automations referencing entityID (automations_with_entity).
func (a *Automations) WithEntity(entityID string) []string {
	return a.withRef(entityID, func(r *script.References) map[string]struct{} { return r.Entities })
}

// WithDevice returns automations referencing deviceID (automations_with_device).
func (a *Automations) WithDevice(deviceID string) []string {
	return a.withRef(deviceID, func(r *script.References) map[string]struct{} { return r.Devices })
}

// WithArea returns automations referencing areaID (automations_with_area).
func (a *Automations) WithArea(areaID string) []string {
	return a.withRef(areaID, func(r *script.References) map[string]struct{} { return r.Areas })
}

// WithFloor returns automations referencing floorID (automations_with_floor).
func (a *Automations) WithFloor(floorID string) []string {
	return a.withRef(floorID, func(r *script.References) map[string]struct{} { return r.Floors })
}

// WithLabel returns automations referencing labelID (automations_with_label).
func (a *Automations) WithLabel(labelID string) []string {
	return a.withRef(labelID, func(r *script.References) map[string]struct{} { return r.Labels })
}

// WithBlueprint returns automations using blueprint path (automations_with_blueprint).
func (a *Automations) WithBlueprint(path string) []string {
	if a == nil || path == "" {
		return nil
	}
	var out []string
	for _, e := range a.entities() {
		if e.referencedBlueprint() == path {
			out = append(out, e.EntityBase().EntityID())
		}
	}
	return out
}
