// Package search implements the Home Assistant search integration's
// search/related WebSocket command.
package search

import (
	"slices"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the search integration domain.
const Domain = "search"

var validItemTypes = []any{
	"area",
	"automation",
	"automation_blueprint",
	"config_entry",
	"device",
	"entity",
	"floor",
	"group",
	"integration",
	"label",
	"person",
	"scene",
	"script",
	"script_blueprint",
}

var existAsEntity = map[string]bool{
	"automation": true,
	"group":      true,
	"person":     true,
	"scene":      true,
	"script":     true,
}

var searchRelatedFields = []schema.Field{
	schema.F(schema.Required("item_type"), schema.In(validItemTypes...)),
	schema.F(schema.Required("item_id"), schema.Str),
	schema.F(schema.Default("include_disabled_entities", false), schema.Bool),
}

// RefSource provides forward and reverse reference lookups for automations or scripts.
type RefSource interface {
	EntitiesIn(entityID string) []string
	DevicesIn(entityID string) []string
	AreasIn(entityID string) []string
	FloorsIn(entityID string) []string
	LabelsIn(entityID string) []string
	BlueprintIn(entityID string) string
	WithEntity(entityID string) []string
	WithDevice(deviceID string) []string
	WithArea(areaID string) []string
	WithFloor(floorID string) []string
	WithLabel(labelID string) []string
	WithBlueprint(path string) []string
}

// EntityMembers provides forward and reverse entity membership lookups
// for scenes, groups, and persons.
type EntityMembers interface {
	WithEntity(entityID string) []string
	EntitiesIn(entityID string) []string
}

// Options configures the search integration.
type Options struct {
	Registries    *registry.Registries
	ConfigEntries *configentries.Manager
	WS            *wsapi.API
	Automations   RefSource
	Scripts       RefSource
	Scenes        EntityMembers
	Groups        EntityMembers
	Persons       EntityMembers
}

// Setup registers the search/related WebSocket command.
func Setup(o Options) {
	if o.WS == nil {
		return
	}
	o.WS.Register(&wsapi.Command{
		Type:   "search/related",
		Fields: searchRelatedFields,
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			itemType, _ := m.Data.GetStr("item_type")
			itemID, _ := m.Data.GetStr("item_id")
			incDisabled, _ := m.Data.GetStr("include_disabled_entities")
			inc, _ := incDisabled.(bool)
			s := &searcher{
				reg:             o.Registries,
				entries:         o.ConfigEntries,
				automations:     o.Automations,
				scripts:         o.Scripts,
				scenes:          o.Scenes,
				groups:          o.Groups,
				persons:         o.Persons,
				includeDisabled: inc,
				results:         map[string]map[string]struct{}{},
				seenScripts:     map[string]bool{},
			}
			c.SendResult(m.ID, s.search(pyval.Str(itemType), pyval.Str(itemID)))
			return nil
		},
	})
}

type searcher struct {
	reg              *registry.Registries
	entries          *configentries.Manager
	automations      RefSource
	scripts          RefSource
	scenes           EntityMembers
	groups           EntityMembers
	persons          EntityMembers
	includeDisabled  bool
	results          map[string]map[string]struct{}
	seenScripts      map[string]bool
	entitiesLoaded   bool
	allEntities      []*registry.EntityEntry
	entitiesByArea   map[string][]*registry.EntityEntry
	entitiesByDevice map[string][]*registry.EntityEntry
}

func (s *searcher) loadEntities() {
	if s.entitiesLoaded {
		return
	}
	s.entitiesLoaded = true
	if s.reg == nil || s.reg.Entities == nil {
		return
	}
	s.allEntities = s.reg.Entities.List()
	s.entitiesByArea = make(map[string][]*registry.EntityEntry)
	s.entitiesByDevice = make(map[string][]*registry.EntityEntry)
	for _, e := range s.allEntities {
		if e.AreaID != nil {
			s.entitiesByArea[*e.AreaID] = append(s.entitiesByArea[*e.AreaID], e)
		}
		if e.DeviceID != nil {
			s.entitiesByDevice[*e.DeviceID] = append(s.entitiesByDevice[*e.DeviceID], e)
		}
	}
}

func (s *searcher) entities() []*registry.EntityEntry {
	s.loadEntities()
	return s.allEntities
}

func (s *searcher) entitiesForArea(areaID string) []*registry.EntityEntry {
	s.loadEntities()
	return s.entitiesByArea[areaID]
}

func (s *searcher) entitiesForDevice(deviceID string) []*registry.EntityEntry {
	s.loadEntities()
	return s.entitiesByDevice[deviceID]
}

func (s *searcher) add(typ, id string) {
	if id == "" {
		return
	}
	set := s.results[typ]
	if set == nil {
		set = map[string]struct{}{}
		s.results[typ] = set
	}
	set[id] = struct{}{}
}

func (s *searcher) addAll(typ string, ids []string) {
	for _, id := range ids {
		s.add(typ, id)
	}
}

func (s *searcher) search(itemType, itemID string) *pyval.Dict {
	switch itemType {
	case "area":
		s.searchArea(itemID, true)
	case "automation":
		s.searchAutomation(itemID)
	case "automation_blueprint":
		s.searchAutomationBlueprint(itemID)
	case "floor":
		s.searchFloor(itemID)
	case "device":
		s.searchDevice(itemID, true)
	case "entity":
		s.searchEntity(itemID, true)
	case "config_entry":
		s.searchConfigEntry(itemID)
	case "integration":
		s.searchIntegration(itemID)
	case "label":
		s.searchLabel(itemID)
	case "group":
		s.searchGroup(itemID)
	case "person":
		s.searchPerson(itemID)
	case "scene":
		s.searchScene(itemID)
	case "script":
		s.searchScript(itemID, true)
	case "script_blueprint":
		s.searchScriptBlueprint(itemID)
	}

	if set := s.results[itemType]; set != nil {
		delete(set, itemID)
	}
	out := pyval.NewDict()
	for typ, set := range s.results {
		if len(set) == 0 {
			continue
		}
		ids := make([]string, 0, len(set))
		for id := range set {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		l := pyval.NewList()
		for _, id := range ids {
			l.Items = append(l.Items, id)
		}
		out.Set(typ, l)
	}
	return out
}

func (s *searcher) resolveUpArea(areaID string) *registry.AreaEntry {
	if s.reg == nil || s.reg.Areas == nil {
		return nil
	}
	a := s.reg.Areas.Get(areaID)
	if a == nil {
		return nil
	}
	if a.FloorID != nil {
		s.add("floor", *a.FloorID)
	}
	return a
}

func (s *searcher) resolveUpDevice(deviceID string) *registry.DeviceEntry {
	if s.reg == nil || s.reg.Devices == nil {
		return nil
	}
	d := s.reg.Devices.Get(deviceID)
	if d == nil {
		return nil
	}
	if d.ConfigEntryID != "" {
		s.add("config_entry", d.ConfigEntryID)
		if s.entries != nil {
			if ce := s.entries.Get(d.ConfigEntryID); ce != nil {
				s.add("integration", ce.Domain)
			}
		}
	}
	if d.AreaID != nil {
		s.add("area", *d.AreaID)
		s.resolveUpArea(*d.AreaID)
	}
	return d
}

func (s *searcher) resolveUpEntity(entityID string) *registry.EntityEntry {
	if s.reg == nil || s.reg.Entities == nil {
		return nil
	}
	e := s.reg.Entities.Get(entityID)
	if e == nil {
		return nil
	}
	if e.ConfigEntryID != nil {
		s.add("config_entry", *e.ConfigEntryID)
		if s.entries != nil {
			if ce := s.entries.Get(*e.ConfigEntryID); ce != nil {
				s.add("integration", ce.Domain)
			}
		}
	}
	if e.AreaID != nil {
		s.add("area", *e.AreaID)
		s.resolveUpArea(*e.AreaID)
	}
	if e.DeviceID != nil {
		s.add("device", *e.DeviceID)
		s.resolveUpDevice(*e.DeviceID)
	}
	return e
}

func (s *searcher) searchFloor(floorID string) {
	if s.automations != nil {
		s.addAll("automation", s.automations.WithFloor(floorID))
	}
	if s.scripts != nil {
		s.addAll("script", s.scripts.WithFloor(floorID))
	}
	if s.reg == nil || s.reg.Areas == nil {
		return
	}
	for _, a := range s.reg.Areas.List() {
		if a.FloorID != nil && *a.FloorID == floorID {
			s.add("area", a.ID)
			s.searchArea(a.ID, false)
		}
	}
}

func (s *searcher) searchArea(areaID string, entryPoint bool) {
	a := s.resolveUpArea(areaID)
	if a == nil {
		return
	}
	if entryPoint {
		s.addAll("label", a.Labels)
	}
	if s.automations != nil {
		s.addAll("automation", s.automations.WithArea(areaID))
	}
	if s.scripts != nil {
		s.addAll("script", s.scripts.WithArea(areaID))
	}
	var entEntries []*registry.EntityEntry
	entEntries = append(entEntries, s.entitiesForArea(areaID)...)
	if s.reg.Devices != nil {
		for _, d := range s.reg.Devices.EntriesForArea(areaID) {
			s.add("device", d.ID)
			if d.ConfigEntryID != "" {
				s.add("config_entry", d.ConfigEntryID)
			}
			s.addRefsForDevice(d.ID)
			for _, e := range s.entitiesForDevice(d.ID) {
				if !s.includeDisabled && e.DisabledBy != nil {
					continue
				}
				if e.AreaID != nil {
					continue
				}
				entEntries = append(entEntries, e)
			}
		}
	}
	for _, e := range entEntries {
		s.add("entity", e.EntityID)
		if dom, _, err := core.SplitEntityID(e.EntityID); err == nil && existAsEntity[dom] {
			s.add(dom, e.EntityID)
		}
		s.addRefsForEntity(e.EntityID)
		if e.ConfigEntryID != nil {
			s.add("config_entry", *e.ConfigEntryID)
		}
	}
}

func (s *searcher) addRefsForDevice(deviceID string) {
	if s.automations != nil {
		s.addAll("automation", s.automations.WithDevice(deviceID))
	}
	if s.scripts != nil {
		s.addAll("script", s.scripts.WithDevice(deviceID))
	}
}

func (s *searcher) addRefsForEntity(entityID string) {
	if s.automations != nil {
		s.addAll("automation", s.automations.WithEntity(entityID))
	}
	if s.scripts != nil {
		s.addAll("script", s.scripts.WithEntity(entityID))
	}
	if s.groups != nil {
		s.addAll("group", s.groups.WithEntity(entityID))
	}
	if s.persons != nil {
		s.addAll("person", s.persons.WithEntity(entityID))
	}
	if s.scenes != nil {
		s.addAll("scene", s.scenes.WithEntity(entityID))
	}
}

func (s *searcher) searchDevice(deviceID string, entryPoint bool) {
	d := s.resolveUpDevice(deviceID)
	if d == nil {
		return
	}
	if entryPoint {
		s.addAll("label", d.Labels)
	}
	s.addRefsForDevice(deviceID)
	for _, e := range s.entitiesForDevice(deviceID) {
		if !s.includeDisabled && e.DisabledBy != nil {
			continue
		}
		s.add("entity", e.EntityID)
		s.searchEntity(e.EntityID, false)
	}
	if s.reg.Devices != nil {
		for _, child := range s.reg.Devices.ListChildren() {
			if child.ParentDeviceID == deviceID {
				s.add("device", child.ID)
				s.searchDevice(child.ID, false)
			}
		}
	}
}

func (s *searcher) searchEntity(entityID string, entryPoint bool) {
	e := s.resolveUpEntity(entityID)
	if e != nil && entryPoint {
		s.addAll("label", e.Labels)
	}
	if !entryPoint {
		if dom, _, err := core.SplitEntityID(entityID); err == nil && existAsEntity[dom] {
			s.add(dom, entityID)
		}
	}
	s.addRefsForEntity(entityID)
}

func (s *searcher) searchConfigEntry(entryID string) {
	if s.reg == nil {
		return
	}
	if s.reg.Devices != nil {
		for _, d := range s.reg.Devices.List() {
			if d.ConfigEntryID == entryID {
				s.add("device", d.ID)
				s.searchDevice(d.ID, false)
			}
		}
		for _, d := range s.reg.Devices.ListChildren() {
			if d.ConfigEntryID == entryID {
				s.add("device", d.ID)
				s.searchDevice(d.ID, false)
			}
		}
	}
	for _, e := range s.entities() {
		if e.ConfigEntryID != nil && *e.ConfigEntryID == entryID {
			s.add("entity", e.EntityID)
			s.searchEntity(e.EntityID, false)
		}
	}
}

func (s *searcher) searchIntegration(domain string) {
	if s.entries != nil {
		for _, e := range s.entries.Entries(domain, true, true) {
			s.add("config_entry", e.EntryID)
			s.searchConfigEntry(e.EntryID)
		}
	}
	for _, e := range s.entities() {
		if e.Platform == domain {
			s.add("entity", e.EntityID)
			s.searchEntity(e.EntityID, false)
		}
	}
}

func (s *searcher) searchLabel(labelID string) {
	if s.reg != nil {
		if s.reg.Areas != nil {
			for _, a := range s.reg.Areas.List() {
				if slices.Contains(a.Labels, labelID) {
					s.add("area", a.ID)
					s.resolveUpArea(a.ID)
				}
			}
		}
		if s.reg.Devices != nil {
			for _, d := range s.reg.Devices.List() {
				if slices.Contains(d.Labels, labelID) {
					s.add("device", d.ID)
					s.resolveUpDevice(d.ID)
				}
			}
		}
		for _, e := range s.entities() {
			if slices.Contains(e.Labels, labelID) {
				s.add("entity", e.EntityID)
				s.resolveUpEntity(e.EntityID)
				if dom, _, err := core.SplitEntityID(e.EntityID); err == nil && existAsEntity[dom] {
					s.add(dom, e.EntityID)
				}
			}
		}
	}
	if s.automations != nil {
		s.addAll("automation", s.automations.WithLabel(labelID))
	}
	if s.scripts != nil {
		s.addAll("script", s.scripts.WithLabel(labelID))
	}
}

func (s *searcher) searchAutomation(entityID string) {
	if e := s.resolveUpEntity(entityID); e != nil {
		s.addAll("label", e.Labels)
	}
	if s.automations == nil {
		return
	}
	s.add("automation_blueprint", s.automations.BlueprintIn(entityID))
	s.addAll("label", s.automations.LabelsIn(entityID))
	s.addAll("floor", s.automations.FloorsIn(entityID))
	for _, area := range s.automations.AreasIn(entityID) {
		s.add("area", area)
		s.resolveUpArea(area)
	}
	for _, dev := range s.automations.DevicesIn(entityID) {
		s.add("device", dev)
		s.resolveUpDevice(dev)
	}
	s.addReferencedEntities(s.automations.EntitiesIn(entityID))
}

func (s *searcher) searchAutomationBlueprint(path string) {
	if s.automations != nil {
		s.addAll("automation", s.automations.WithBlueprint(path))
	}
}

func (s *searcher) searchScript(entityID string, entryPoint bool) {
	if s.seenScripts[entityID] {
		return
	}
	s.seenScripts[entityID] = true
	e := s.resolveUpEntity(entityID)
	if e != nil && entryPoint {
		s.addAll("label", e.Labels)
	}
	if s.scripts == nil {
		return
	}
	s.add("script_blueprint", s.scripts.BlueprintIn(entityID))
	s.addAll("label", s.scripts.LabelsIn(entityID))
	s.addAll("floor", s.scripts.FloorsIn(entityID))
	for _, area := range s.scripts.AreasIn(entityID) {
		s.add("area", area)
		s.resolveUpArea(area)
	}
	for _, dev := range s.scripts.DevicesIn(entityID) {
		s.add("device", dev)
		s.resolveUpDevice(dev)
	}
	s.addReferencedEntities(s.scripts.EntitiesIn(entityID))
}

func (s *searcher) searchScriptBlueprint(path string) {
	if s.scripts != nil {
		s.addAll("script", s.scripts.WithBlueprint(path))
	}
}

func (s *searcher) addReferencedEntities(entityIDs []string) {
	for _, id := range entityIDs {
		s.add("entity", id)
		s.resolveUpEntity(id)
		dom, _, err := core.SplitEntityID(id)
		if err != nil {
			continue
		}
		if existAsEntity[dom] {
			s.add(dom, id)
		}
		switch dom {
		case "group":
			if s.groups != nil {
				for _, member := range s.groups.EntitiesIn(id) {
					s.add("entity", member)
					s.resolveUpEntity(member)
				}
			}
		case "scene":
			if s.scenes != nil {
				for _, member := range s.scenes.EntitiesIn(id) {
					s.add("entity", member)
					s.resolveUpEntity(member)
				}
			}
		case "script":
			s.searchScript(id, false)
		}
	}
}

func (s *searcher) searchGroup(entityID string) {
	if s.automations != nil {
		s.addAll("automation", s.automations.WithEntity(entityID))
	}
	if s.scripts != nil {
		s.addAll("script", s.scripts.WithEntity(entityID))
	}
	if s.scenes != nil {
		s.addAll("scene", s.scenes.WithEntity(entityID))
	}
	if s.groups != nil {
		for _, member := range s.groups.EntitiesIn(entityID) {
			s.add("entity", member)
			s.resolveUpEntity(member)
		}
	}
}

func (s *searcher) searchPerson(entityID string) {
	if e := s.resolveUpEntity(entityID); e != nil {
		s.addAll("label", e.Labels)
	}
	if s.automations != nil {
		s.addAll("automation", s.automations.WithEntity(entityID))
	}
	if s.scripts != nil {
		s.addAll("script", s.scripts.WithEntity(entityID))
	}
	if s.persons != nil {
		for _, member := range s.persons.EntitiesIn(entityID) {
			s.add("entity", member)
			s.resolveUpEntity(member)
		}
	}
}

func (s *searcher) searchScene(entityID string) {
	if e := s.resolveUpEntity(entityID); e != nil {
		s.addAll("label", e.Labels)
	}
	if s.automations != nil {
		s.addAll("automation", s.automations.WithEntity(entityID))
	}
	if s.scripts != nil {
		s.addAll("script", s.scripts.WithEntity(entityID))
	}
	if s.scenes != nil {
		for _, member := range s.scenes.EntitiesIn(entityID) {
			s.add("entity", member)
			s.resolveUpEntity(member)
		}
	}
}
