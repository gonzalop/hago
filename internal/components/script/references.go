package script

import (
	"slices"

	"github.com/gonzalop/hago/internal/automation/script"
)

func (e *Entity) references() *script.References {
	return e.script.References()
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

func (s *Scripts) entityByID(entityID string) baseEntity {
	if s == nil || s.comp == nil {
		return nil
	}
	e, ok := s.comp.Entity(entityID).(baseEntity)
	if !ok {
		return nil
	}
	return e
}

func (s *Scripts) baseEntities() []baseEntity {
	if s == nil || s.comp == nil {
		return nil
	}
	var out []baseEntity
	for _, e := range s.comp.Entities() {
		if b, ok := e.(baseEntity); ok {
			out = append(out, b)
		}
	}
	return out
}

// EntitiesIn returns entity IDs referenced by the script (entities_in_script).
func (s *Scripts) EntitiesIn(entityID string) []string {
	if e := s.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Entities)
	}
	return nil
}

// DevicesIn returns device IDs referenced by the script (devices_in_script).
func (s *Scripts) DevicesIn(entityID string) []string {
	if e := s.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Devices)
	}
	return nil
}

// AreasIn returns area IDs referenced by the script (areas_in_script).
func (s *Scripts) AreasIn(entityID string) []string {
	if e := s.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Areas)
	}
	return nil
}

// FloorsIn returns floor IDs referenced by the script (floors_in_script).
func (s *Scripts) FloorsIn(entityID string) []string {
	if e := s.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Floors)
	}
	return nil
}

// LabelsIn returns label IDs referenced by the script (labels_in_script).
func (s *Scripts) LabelsIn(entityID string) []string {
	if e := s.entityByID(entityID); e != nil {
		return sortedKeys(e.references().Labels)
	}
	return nil
}

// BlueprintIn returns the blueprint path used by the script (blueprint_in_script).
func (s *Scripts) BlueprintIn(entityID string) string {
	if e := s.entityByID(entityID); e != nil {
		return e.referencedBlueprint()
	}
	return ""
}

func (s *Scripts) withRef(id string, pick func(*script.References) map[string]struct{}) []string {
	var out []string
	for _, e := range s.baseEntities() {
		if _, ok := pick(e.references())[id]; ok {
			out = append(out, e.EntityBase().EntityID())
		}
	}
	return out
}

// WithEntity returns scripts referencing entityID (scripts_with_entity).
func (s *Scripts) WithEntity(entityID string) []string {
	return s.withRef(entityID, func(r *script.References) map[string]struct{} { return r.Entities })
}

// WithDevice returns scripts referencing deviceID (scripts_with_device).
func (s *Scripts) WithDevice(deviceID string) []string {
	return s.withRef(deviceID, func(r *script.References) map[string]struct{} { return r.Devices })
}

// WithArea returns scripts referencing areaID (scripts_with_area).
func (s *Scripts) WithArea(areaID string) []string {
	return s.withRef(areaID, func(r *script.References) map[string]struct{} { return r.Areas })
}

// WithFloor returns scripts referencing floorID (scripts_with_floor).
func (s *Scripts) WithFloor(floorID string) []string {
	return s.withRef(floorID, func(r *script.References) map[string]struct{} { return r.Floors })
}

// WithLabel returns scripts referencing labelID (scripts_with_label).
func (s *Scripts) WithLabel(labelID string) []string {
	return s.withRef(labelID, func(r *script.References) map[string]struct{} { return r.Labels })
}

// WithBlueprint returns scripts using blueprint path (scripts_with_blueprint).
func (s *Scripts) WithBlueprint(path string) []string {
	if path == "" {
		return nil
	}
	var out []string
	for _, e := range s.baseEntities() {
		if e.referencedBlueprint() == path {
			out = append(out, e.EntityBase().EntityID())
		}
	}
	return out
}
