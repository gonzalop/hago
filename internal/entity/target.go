package entity

import (
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// IDSet is a set of ids.
type IDSet = map[string]struct{}

func union(a, b IDSet) IDSet {
	out := maps.Clone(a)
	if out == nil {
		out = IDSet{}
	}
	maps.Copy(out, b)
	return out
}

func sorted(s IDSet) []string {
	out := slices.Collect(maps.Keys(s))
	slices.Sort(out)
	return out
}

// TargetSelection is helpers/target.py TargetSelection.
type TargetSelection struct {
	EntityIDs, DeviceIDs, AreaIDs, FloorIDs, LabelIDs IDSet
	Exclude                                           *TargetSelection
}

// NewTargetSelection extracts the target ids from (validated) service data.
func NewTargetSelection(d *pyval.Dict) *TargetSelection {
	ids := func(key string) IDSet {
		v, ok := d.GetStr(key)
		if !ok || v == nil || v == MatchNone {
			return IDSet{}
		}
		s := IDSet{}
		for _, it := range ensureList(v) {
			if str, ok := it.(string); ok {
				s[str] = struct{}{}
			}
		}
		return s
	}
	t := &TargetSelection{
		EntityIDs: ids(KeyEntityID), DeviceIDs: ids(KeyDeviceID), AreaIDs: ids(KeyAreaID),
		FloorIDs: ids(KeyFloorID), LabelIDs: ids(KeyLabelID),
	}
	if ex, ok := d.GetStr(KeyExclude); ok {
		if exd, ok := ex.(*pyval.Dict); ok && exd.Len() > 0 {
			if e := NewTargetSelection(exd); e.HasAnyTarget() {
				t.Exclude = e
			}
		}
	}
	return t
}

// HasAnyTarget ignores the exclude block.
func (t *TargetSelection) HasAnyTarget() bool {
	return len(t.EntityIDs)+len(t.DeviceIDs)+len(t.AreaIDs)+len(t.FloorIDs)+len(t.LabelIDs) > 0
}

// SelectedEntities is helpers/target.py SelectedEntities.
type SelectedEntities struct {
	Referenced           IDSet // explicitly mentioned entity ids
	IndirectlyReferenced IDSet // via device / area / floor / label
	MissingDevices       IDSet
	MissingAreas         IDSet
	MissingFloors        IDSet
	MissingLabels        IDSet
	ReferencedDevices    IDSet
	ReferencedAreas      IDSet
}

func newSelected() *SelectedEntities {
	return &SelectedEntities{
		Referenced: IDSet{}, IndirectlyReferenced: IDSet{}, MissingDevices: IDSet{},
		MissingAreas: IDSet{}, MissingFloors: IDSet{}, MissingLabels: IDSet{},
		ReferencedDevices: IDSet{}, ReferencedAreas: IDSet{},
	}
}

// All is Referenced | IndirectlyReferenced.
func (s *SelectedEntities) All() IDSet { return union(s.Referenced, s.IndirectlyReferenced) }

// LogMissing logs the referenced items that do not exist (log_missing).
func (s *SelectedEntities) LogMissing(missingEntities IDSet, log *slog.Logger) {
	var parts []string
	for _, p := range []struct {
		label string
		items IDSet
	}{
		{"floors", s.MissingFloors}, {"areas", s.MissingAreas}, {"devices", s.MissingDevices},
		{"entities", missingEntities}, {"labels", s.MissingLabels},
	} {
		if len(p.items) > 0 {
			parts = append(parts, p.label+" "+strings.Join(sorted(p.items), ", "))
		}
	}
	if len(parts) == 0 {
		return
	}
	log.Warn("Referenced " + strings.Join(parts, ", ") + " are missing or not currently available")
}

// ExpandEntityIDs is group.expand_entity_ids: group entity ids (old-style
// group.* states with an entity_id attribute) are replaced by their
// members, recursively; includeGroups keeps the group ids as well.
func (m *Manager) ExpandEntityIDs(ids []string, includeGroups bool) []string {
	var found []string
	m.expand(ids, includeGroups, &found, map[string]struct{}{}, map[string]bool{})
	return found
}

func (m *Manager) expand(ids []string, includeGroups bool, found *[]string, emitted map[string]struct{}, seen map[string]bool) {
	for _, id := range ids {
		if id == MatchNone || id == MatchAll {
			continue
		}
		id = strings.ToLower(id)
		members, isGroup := m.groupMembers(id)
		if !isGroup {
			if _, ok := emitted[id]; !ok {
				emitted[id] = struct{}{}
				*found = append(*found, id)
			}
			continue
		}
		if includeGroups {
			if _, ok := emitted[id]; !ok {
				emitted[id] = struct{}{}
				*found = append(*found, id)
			}
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		members = slices.DeleteFunc(slices.Clone(members), func(s string) bool { return s == id })
		m.expand(members, includeGroups, found, emitted, seen)
	}
}

// GenericGroup is an entity backed by helpers/group.py's GenericGroup
// (such as group.LockGroup): target expansion replaces its entity_id with
// its member entity IDs.
type GenericGroup interface {
	GroupMemberEntityIDs() []string
}

func (m *Manager) groupMembers(id string) ([]string, bool) {
	if m.opts.GroupMembers != nil {
		if members, ok := m.opts.GroupMembers(id); ok {
			return members, true
		}
	}
	if g, ok := m.Entity(id).(GenericGroup); ok {
		return g.GroupMemberEntityIDs(), true
	}
	if !strings.HasPrefix(id, "group.") {
		return nil, false
	}
	st := m.hass.States.Get(id)
	if st == nil {
		return nil, true
	}
	v, ok := st.Attributes.GetStr("entity_id")
	if !ok {
		return nil, true
	}
	var out []string
	for _, it := range ensureList(v) {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out, true
}

// ExtractReferenced is async_extract_referenced_entity_ids.
func (m *Manager) ExtractReferenced(t *TargetSelection, expandGroup, primaryOnly bool) *SelectedEntities {
	sel := m.extractReferenced(t, expandGroup, primaryOnly, false, false)
	if t.Exclude == nil || !t.HasAnyTarget() {
		return sel
	}
	ex := m.extractReferenced(t.Exclude, expandGroup, false, true, true)
	excluded := ex.All()
	for id := range excluded {
		delete(sel.Referenced, id)
		delete(sel.IndirectlyReferenced, id)
	}
	for id := range ex.ReferencedDevices {
		delete(sel.ReferencedDevices, id)
	}
	for id := range ex.ReferencedAreas {
		delete(sel.ReferencedAreas, id)
	}
	return sel
}

// ExtractExcluded is async_extract_excluded_entity_ids.
func (m *Manager) ExtractExcluded(t *TargetSelection, expandGroup bool) IDSet {
	if t.Exclude == nil {
		return IDSet{}
	}
	return m.extractReferenced(t.Exclude, expandGroup, false, true, true).All()
}

func (m *Manager) addReferencedDevice(id string, sel *SelectedEntities) {
	sel.ReferencedDevices[id] = struct{}{}
	for _, c := range m.reg.Devices.Children(id) {
		sel.ReferencedDevices[c.ID] = struct{}{}
	}
}

func (m *Manager) extractReferenced(t *TargetSelection, expandGroup, primaryOnly, includeHidden, includeGroups bool) *SelectedEntities {
	sel := newSelected()
	if !t.HasAnyTarget() {
		return sel
	}
	ids := sorted(t.EntityIDs)
	if expandGroup {
		ids = m.ExpandEntityIDs(ids, includeGroups)
	}
	for _, id := range ids {
		sel.Referenced[id] = struct{}{}
	}
	if len(t.DeviceIDs)+len(t.AreaIDs)+len(t.FloorIDs)+len(t.LabelIDs) == 0 {
		return sel
	}
	reg := m.reg
	for id := range t.FloorIDs {
		if reg.Floors.Get(id) == nil {
			sel.MissingFloors[id] = struct{}{}
		}
	}
	for id := range t.AreaIDs {
		if reg.Areas.Get(id) == nil {
			sel.MissingAreas[id] = struct{}{}
		}
	}
	for id := range t.DeviceIDs {
		if reg.Devices.Get(id) == nil {
			sel.MissingDevices[id] = struct{}{}
			sel.ReferencedDevices[id] = struct{}{}
		} else {
			m.addReferencedDevice(id, sel)
		}
	}
	for id := range t.LabelIDs {
		if reg.Labels.Get(id) == nil {
			sel.MissingLabels[id] = struct{}{}
		}
		for _, e := range reg.Entities.ForLabel(id) {
			if includeHidden || e.HiddenBy == nil {
				sel.IndirectlyReferenced[e.EntityID] = struct{}{}
			}
		}
		for _, d := range reg.Devices.ForLabel(id) {
			m.addReferencedDevice(d.ID, sel)
		}
		for _, a := range reg.Areas.ForLabel(id) {
			sel.ReferencedAreas[a.ID] = struct{}{}
		}
	}
	for id := range t.FloorIDs {
		for _, a := range reg.Areas.ForFloor(id) {
			sel.ReferencedAreas[a.ID] = struct{}{}
		}
	}
	maps.Copy(sel.ReferencedAreas, t.AreaIDs)
	if len(sel.ReferencedAreas) == 0 && len(sel.ReferencedDevices) == 0 {
		return sel
	}
	include := func(e *registry.EntityEntry) bool {
		if !includeHidden && e.HiddenBy != nil {
			return false
		}
		return !primaryOnly || e.EntityCategory == nil
	}
	for id := range sel.ReferencedDevices {
		for _, e := range reg.Entities.ForDevice(id, false) {
			if include(e) {
				sel.IndirectlyReferenced[e.EntityID] = struct{}{}
			}
		}
	}
	byArea := IDSet{}
	for id := range sel.ReferencedAreas {
		for _, d := range reg.Devices.EntriesForArea(id) {
			byArea[d.ID] = struct{}{}
		}
	}
	maps.Copy(sel.ReferencedDevices, byArea)
	for id := range sel.ReferencedAreas {
		for _, e := range reg.Entities.ForArea(id) {
			if include(e) {
				sel.IndirectlyReferenced[e.EntityID] = struct{}{}
			}
		}
	}
	for id := range byArea {
		for _, e := range reg.Entities.ForDevice(id, false) {
			if include(e) && e.AreaID == nil {
				sel.IndirectlyReferenced[e.EntityID] = struct{}{}
			}
		}
	}
	return sel
}

// ExtractEntityIDs is service.async_extract_entity_ids.
func (m *Manager) ExtractEntityIDs(data *pyval.Dict, expandGroup bool) IDSet {
	return m.ExtractReferenced(NewTargetSelection(data), expandGroup, true).All()
}

// ExtractEntities is service.async_extract_entities: the available
// entities among candidates that the call targets.
func (m *Manager) ExtractEntities(candidates []Entity, data *pyval.Dict, expandGroup bool) []Entity {
	t := NewTargetSelection(data)
	sortByAdd(candidates)
	if v, _ := data.GetStr(KeyEntityID); v == MatchAll {
		excluded := m.ExtractExcluded(t, expandGroup)
		var out []Entity
		for _, e := range candidates {
			if _, ex := excluded[e.EntityBase().EntityID()]; !ex && available(e) {
				out = append(out, e)
			}
		}
		return out
	}
	ref := m.ExtractReferenced(t, expandGroup, true)
	combined := ref.All()
	var found []Entity
	for _, e := range candidates {
		id := e.EntityBase().EntityID()
		if _, ok := combined[id]; !ok {
			continue
		}
		delete(combined, id)
		if available(e) {
			found = append(found, e)
		}
	}
	missing := IDSet{}
	for id := range ref.Referenced {
		if _, ok := combined[id]; ok {
			missing[id] = struct{}{}
		}
	}
	ref.LogMissing(missing, m.log)
	return found
}

func available(e Entity) bool {
	b := e.EntityBase()
	b.attrMu.Lock()
	defer b.attrMu.Unlock()
	return e.Available()
}

// sortByAdd orders entities as HA's dicts do: by when they were added.
func sortByAdd(es []Entity) {
	slices.SortStableFunc(es, func(a, b Entity) int {
		return int(a.EntityBase().addSeq() - b.EntityBase().addSeq())
	})
}

// TargetItemEntities is one item in a TargetExplanation (TargetItemEntities).
type TargetItemEntities struct {
	Type              string
	ID                string
	Entities          IDSet
	ReferencedAreas   IDSet
	ReferencedDevices IDSet
}

// TargetExcludeExplanation is one exclude item in a TargetExplanation.
type TargetExcludeExplanation struct {
	Type    string
	ID      string
	Removed []TargetItemEntities
}

// TargetExplanation is TargetExplanation from helpers/target.py.
type TargetExplanation struct {
	Includes []TargetItemEntities
	Excludes []TargetExcludeExplanation
}

// ExplainTarget explains which entities each target item includes and excludes
// (async_explain_target).
func (m *Manager) ExplainTarget(t *TargetSelection, expandGroup, primaryOnly bool) *TargetExplanation {
	out := &TargetExplanation{}
	if t == nil || !t.HasAnyTarget() {
		return out
	}
	resolveOne := func(typ, id string, sub *TargetSelection, prim, includeHidden, includeGroups bool) TargetItemEntities {
		sel := m.extractReferenced(sub, expandGroup, prim, includeHidden, includeGroups)
		return TargetItemEntities{
			Type:              typ,
			ID:                id,
			Entities:          sel.All(),
			ReferencedAreas:   sel.ReferencedAreas,
			ReferencedDevices: sel.ReferencedDevices,
		}
	}
	addItems := func(src *TargetSelection, prim, includeHidden, includeGroups bool) []TargetItemEntities {
		var items []TargetItemEntities
		for _, id := range sorted(src.FloorIDs) {
			items = append(items, resolveOne("floor", id, &TargetSelection{FloorIDs: IDSet{id: {}}}, prim, includeHidden, includeGroups))
		}
		for _, id := range sorted(src.AreaIDs) {
			items = append(items, resolveOne("area", id, &TargetSelection{AreaIDs: IDSet{id: {}}}, prim, includeHidden, includeGroups))
		}
		for _, id := range sorted(src.DeviceIDs) {
			items = append(items, resolveOne("device", id, &TargetSelection{DeviceIDs: IDSet{id: {}}}, prim, includeHidden, includeGroups))
		}
		for _, id := range sorted(src.LabelIDs) {
			items = append(items, resolveOne("label", id, &TargetSelection{LabelIDs: IDSet{id: {}}}, prim, includeHidden, includeGroups))
		}
		for _, id := range sorted(src.EntityIDs) {
			items = append(items, resolveOne("entity", id, &TargetSelection{EntityIDs: IDSet{id: {}}}, prim, includeHidden, includeGroups))
		}
		return items
	}

	out.Includes = addItems(t, primaryOnly, false, false)
	if t.Exclude != nil && t.Exclude.HasAnyTarget() {
		exItems := addItems(t.Exclude, false, true, true)
		for _, ex := range exItems {
			exExp := TargetExcludeExplanation{Type: ex.Type, ID: ex.ID}
			for i := range out.Includes {
				inc := &out.Includes[i]
				removed := IDSet{}
				for eid := range ex.Entities {
					if _, ok := inc.Entities[eid]; ok {
						removed[eid] = struct{}{}
						delete(inc.Entities, eid)
					}
				}
				for aid := range ex.ReferencedAreas {
					delete(inc.ReferencedAreas, aid)
				}
				for did := range ex.ReferencedDevices {
					delete(inc.ReferencedDevices, did)
				}
				if len(removed) > 0 {
					exExp.Removed = append(exExp.Removed, TargetItemEntities{
						Type:     inc.Type,
						ID:       inc.ID,
						Entities: removed,
					})
				}
			}
			out.Excludes = append(out.Excludes, exExp)
		}
	}
	return out
}
