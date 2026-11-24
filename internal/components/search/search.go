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

// Options configures the search integration.
type Options struct {
	Registries    *registry.Registries
	ConfigEntries *configentries.Manager
	WS            *wsapi.API
}

// Setup registers the search/related WebSocket command.
//
// shortcut: resolves registry relationships (areas, floors, devices, entities,
// config entries, integrations, labels) without deep automation/script/scene
// reference graph indexing.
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
				includeDisabled: inc,
				results:         map[string]map[string]struct{}{},
			}
			c.SendResult(m.ID, s.search(pyval.Str(itemType), pyval.Str(itemID)))
			return nil
		},
	})
}

type searcher struct {
	reg             *registry.Registries
	entries         *configentries.Manager
	includeDisabled bool
	results         map[string]map[string]struct{}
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
	case "automation", "script", "scene", "group", "person":
		s.searchEntity(itemID, true)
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
	var entEntries []*registry.EntityEntry
	if s.reg.Entities != nil {
		for _, e := range s.reg.Entities.List() {
			if e.AreaID != nil && *e.AreaID == areaID {
				entEntries = append(entEntries, e)
			}
		}
	}
	if s.reg.Devices != nil {
		for _, d := range s.reg.Devices.EntriesForArea(areaID) {
			s.add("device", d.ID)
			if d.ConfigEntryID != "" {
				s.add("config_entry", d.ConfigEntryID)
			}
			if s.reg.Entities != nil {
				for _, e := range s.reg.Entities.List() {
					if e.DeviceID == nil || *e.DeviceID != d.ID {
						continue
					}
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
	}
	for _, e := range entEntries {
		s.add("entity", e.EntityID)
		if dom, _, err := core.SplitEntityID(e.EntityID); err == nil && existAsEntity[dom] {
			s.add(dom, e.EntityID)
		}
		if e.ConfigEntryID != nil {
			s.add("config_entry", *e.ConfigEntryID)
		}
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
	if s.reg.Entities != nil {
		for _, e := range s.reg.Entities.List() {
			if e.DeviceID == nil || *e.DeviceID != deviceID {
				continue
			}
			if !s.includeDisabled && e.DisabledBy != nil {
				continue
			}
			s.add("entity", e.EntityID)
			s.searchEntity(e.EntityID, false)
		}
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
	if s.reg.Entities != nil {
		for _, e := range s.reg.Entities.List() {
			if e.ConfigEntryID != nil && *e.ConfigEntryID == entryID {
				s.add("entity", e.EntityID)
				s.searchEntity(e.EntityID, false)
			}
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
	if s.reg != nil && s.reg.Entities != nil {
		for _, e := range s.reg.Entities.List() {
			if e.Platform == domain {
				s.add("entity", e.EntityID)
				s.searchEntity(e.EntityID, false)
			}
		}
	}
}

func (s *searcher) searchLabel(labelID string) {
	if s.reg == nil {
		return
	}
	if s.reg.Areas != nil {
		for _, a := range s.reg.Areas.List() {
			if slices.Contains(a.Labels, labelID) {
				s.add("area", a.ID)
				s.searchArea(a.ID, false)
			}
		}
	}
	if s.reg.Devices != nil {
		for _, d := range s.reg.Devices.List() {
			if slices.Contains(d.Labels, labelID) {
				s.add("device", d.ID)
				s.searchDevice(d.ID, false)
			}
		}
	}
	if s.reg.Entities != nil {
		for _, e := range s.reg.Entities.List() {
			if slices.Contains(e.Labels, labelID) {
				s.add("entity", e.EntityID)
				s.searchEntity(e.EntityID, false)
			}
		}
	}
}
